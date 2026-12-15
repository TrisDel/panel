package relay

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"sort"
	"sync"
	"time"

	"panel/internal/fleet"
)

/* Records puts a panel's name in the public DNS, pointing at the relay
 * (decision 242), and takes it away. Nil: the relay makes no records. */
type Records interface {
	Point(ctx context.Context, name string) error
	Unpoint(ctx context.Context, name string) error
}

// Server is the relay.
type Server struct {
	// Name is the relay's own: a connection asking for it is a panel's.
	Name string
	// Certificate is the relay's, for Name.
	Certificate func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	Store       *Store
	Records     Records
	Logger      *log.Logger
	// Ping is how often a connected panel is pinged, and checked to be
	// still admitted; a test's to shorten.
	Ping time.Duration
	// PerAddress is how many connections from outside one address may
	// have waiting for a panel at once.
	PerAddress int
	// PerMinute is how many new connections from outside one address may
	// make in a minute (1.153.0, decision 251); 0, 120.
	PerMinute int
	// Now is a test's clock; nil, time.Now.
	Now func() time.Time

	wg       sync.WaitGroup
	ln       net.Listener
	mu       sync.Mutex
	closed   bool
	panels   map[string]*connected // by name
	pending  map[string]*waiting   // by id
	fromAddr map[string]int
	// rate: new connections from outside per address, this minute.
	rate map[string]*rateCount
	// blocked: per panel's name, the addresses it asked to be dropped, and until when.
	blocked map[string]map[string]time.Time
}

type rateCount struct {
	n     int
	since time.Time
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

/* admit says a new connection from outside, from host, for the panel
 * name, may go on: not blocked by that panel, and within its address's
 * rate this minute. With s.mu held. */
func (s *Server) admit(name, host string) bool {
	now := s.now()
	if until, ok := s.blocked[name][host]; ok {
		if now.Before(until) {
			return false
		}
		delete(s.blocked[name], host)
	}
	per := s.PerMinute
	if per <= 0 {
		per = 120
	}
	rc := s.rate[host]
	if rc == nil || now.Sub(rc.since) >= time.Minute {
		if len(s.rate) > 50000 { // a flood of addresses: forget the old minutes
			for h, x := range s.rate {
				if now.Sub(x.since) >= time.Minute {
					delete(s.rate, h)
				}
			}
		}
		rc = &rateCount{since: now}
		s.rate[host] = rc
	}
	rc.n++
	return rc.n <= per
}

// Blocked is the addresses a panel asked to be dropped, and until when: a test's, and the log's.
func (s *Server) Blocked(name string) map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]time.Time{}
	for h, t := range s.blocked[CleanName(name)] {
		out[h] = t
	}
	return out
}

type connected struct {
	panel Panel
	conn  *lineConn
	wmu   sync.Mutex
	gone  chan struct{}
}

func (c *connected) send(v any) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.conn.SetWriteDeadline(time.Now().Add(deadline))
	return writeJSON(c.conn, v)
}

type waiting struct {
	fp string
	ch chan net.Conn
}

func (s *Server) logf(format string, args ...any) {
	if s.Logger != nil {
		s.Logger.Printf(format, args...)
	}
}

// Serve answers ln until it closes.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.panels == nil {
		s.panels, s.pending, s.fromAddr = map[string]*connected{}, map[string]*waiting{}, map[string]int{}
		s.rate, s.blocked = map[string]*rateCount{}, map[string]map[string]time.Time{}
	}
	s.ln = ln
	s.mu.Unlock()
	// Who is connected, said again every half minute, so list can tell a relay that stopped.
	s.sayNow()
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				s.sayNow()
			}
		}
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			c.Close()
			return net.ErrClosed
		}
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			s.handle(c)
		}()
	}
}

/* Close stops answering, drops the panels connected, and waits for what
 * it was doing to finish. */
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	ln := s.ln
	var all []*connected
	for _, p := range s.panels {
		all = append(all, p)
	}
	s.mu.Unlock()
	if ln != nil {
		ln.Close()
	}
	for _, p := range all {
		p.conn.Close()
	}
	s.wg.Wait()
}

// Connected is the names of the panels connected now.
func (s *Server) Connected() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for n := range s.panels {
		out[n] = true
	}
	return out
}

func (s *Server) handle(c net.Conn) {
	c.SetDeadline(time.Now().Add(deadline))
	name, hello, err := peekName(c)
	if err != nil {
		c.Close()
		return
	}
	if name == CleanName(s.Name) {
		s.panelConn(withReplay(c, hello))
		return
	}
	s.outside(c, name, hello)
}

/* outside passes a browser's connection to the panel it asked for, if
 * that panel is connected and reached from outside. */
func (s *Server) outside(c net.Conn, name string, hello []byte) {
	host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	limit := s.PerAddress
	if limit <= 0 {
		limit = 16
	}
	s.mu.Lock()
	p := s.panels[name]
	if p == nil || !p.panel.Outside || s.fromAddr[host] >= limit || !s.admit(name, host) {
		s.mu.Unlock()
		c.Close()
		return
	}
	s.fromAddr[host]++
	s.mu.Unlock()
	data, err := s.open(p, KindOutside, c.RemoteAddr().String())
	s.mu.Lock()
	if s.fromAddr[host]--; s.fromAddr[host] <= 0 {
		delete(s.fromAddr, host)
	}
	s.mu.Unlock()
	if err != nil {
		c.Close()
		return
	}
	c.SetDeadline(time.Time{})
	if _, err := data.Write(hello); err != nil {
		data.Close()
		c.Close()
		return
	}
	splice(c, data)
}

/* open asks a connected panel for a data connection, and waits for it. */
func (s *Server) open(p *connected, kind, from string) (net.Conn, error) {
	b := make([]byte, 16)
	rand.Read(b)
	id := hex.EncodeToString(b)
	w := &waiting{fp: p.panel.Fingerprint, ch: make(chan net.Conn, 1)}
	s.mu.Lock()
	s.pending[id] = w
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
		// One that came as this gave up is not left open.
		select {
		case d := <-w.ch:
			if d != nil {
				d.Close()
			}
		default:
		}
	}()
	if err := p.send(Open{Open: id, Kind: kind, From: from}); err != nil {
		return nil, err
	}
	select {
	case d := <-w.ch:
		w.ch <- nil // taken: the deferred drain finds nothing to close
		return d, nil
	case <-p.gone:
		return nil, errors.New("the panel went")
	case <-time.After(deadline):
		return nil, errors.New("the panel did not answer")
	}
}

func (s *Server) panelConn(c net.Conn) {
	tc := tls.Server(c, &tls.Config{
		GetCertificate:         s.Certificate,
		ClientAuth:             tls.RequireAnyClientCert,
		MinVersion:             tls.VersionTLS13,
		NextProtos:             []string{ALPN},
		SessionTicketsDisabled: true,
	})
	if err := tc.Handshake(); err != nil || tc.ConnectionState().NegotiatedProtocol != ALPN {
		tc.Close()
		return
	}
	fp := fleet.Fingerprint(tc.ConnectionState().PeerCertificates[0])
	lc := newLineConn(tc)
	var h Hello
	if err := lc.readJSON(&h); err != nil {
		tc.Close()
		return
	}
	reply := func(r Reply) error {
		lc.SetWriteDeadline(time.Now().Add(deadline))
		return writeJSON(lc, r)
	}
	switch h.Op {
	case "join":
		p, err := s.Store.JoinUnless(h.Code, fp, h.Name, s.connectedAs)
		if err != nil {
			s.logf("join refused (%s, %s): %v", fleet.Short(fp), CleanName(h.Name), err)
			reply(Reply{Problem: err.Error()})
		} else {
			s.logf("%s joined (%s)", p.Name, fleet.Short(fp))
			reply(Reply{OK: true, Name: p.Name})
		}
		tc.Close()
	case "leave":
		p, ok := s.Store.ByFingerprint(fp)
		if ok {
			s.Store.Remove(fp)
			if p.Outside && s.Records != nil {
				s.Records.Unpoint(context.Background(), p.Name)
			}
			s.drop(p.Name, nil)
			s.logf("%s left", p.Name)
		}
		reply(Reply{OK: true})
		tc.Close()
	case "control":
		s.control(lc, fp, h, reply)
	case "data":
		lc.SetDeadline(time.Time{})
		/* Handed over under the lock: open's giving up takes the lock
		 * before it looks for one to close, so none is left open. */
		s.mu.Lock()
		w := s.pending[h.ID]
		if w != nil && w.fp == fp {
			delete(s.pending, h.ID)
			w.ch <- lc
		} else {
			w = nil
		}
		s.mu.Unlock()
		if w == nil {
			tc.Close()
		}
	case "dial":
		s.dial(lc, fp, h, reply)
	case "panels":
		if me, ok := s.Store.ByFingerprint(fp); !ok {
			reply(Reply{Problem: ErrNotJoined.Error()})
		} else {
			out := []Peer{}
			s.mu.Lock()
			// Its own group's alone (decision 282).
			for name, p := range s.panels {
				if p.panel.Fingerprint != fp && p.panel.Group == me.Group {
					out = append(out, Peer{Name: name, Fingerprint: p.panel.Fingerprint})
				}
			}
			s.mu.Unlock()
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			reply(Reply{OK: true, Panels: out})
		}
		tc.Close()
	default:
		reply(Reply{Problem: "not a thing this relay does"})
		tc.Close()
	}
}

/* control keeps a panel connected: its outside switch applied first, then
 * pings, until it goes, or is no longer admitted. */
func (s *Server) control(lc *lineConn, fp string, h Hello, reply func(Reply) error) {
	p, ok := s.Store.ByFingerprint(fp)
	if !ok {
		reply(Reply{Problem: ErrNotJoined.Error() + "; join it again with a join code"})
		lc.Close()
		return
	}
	if name := CleanName(h.Name); name != p.Name {
		reply(Reply{Problem: "this panel joined as " + p.Name + " and is now called " + name + "; join again with a new code"})
		lc.Close()
		return
	}
	/* Held by the relay's keeper (decision 284): connected, but not
	 * reached from outside, and told why. */
	held := ""
	if p.Held {
		h.Outside, held = false, HeldWords
	}
	if h.Outside != p.Outside {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		var err error
		if s.Records != nil {
			if h.Outside {
				err = s.Records.Point(ctx, p.Name)
			} else {
				err = s.Records.Unpoint(ctx, p.Name)
			}
		}
		cancel()
		if err != nil && h.Outside {
			reply(Reply{Problem: "the name could not be pointed at the relay: " + err.Error()})
			lc.Close()
			return
		}
		if err != nil {
			s.logf("WARNING: %s: its record could not be taken away: %v", p.Name, err)
		}
		s.Store.SetOutside(fp, h.Outside)
		p.Outside = h.Outside
	}
	me := &connected{panel: p, conn: lc, gone: make(chan struct{})}
	s.drop(p.Name, me)
	if err := reply(Reply{OK: true, Name: p.Name, Held: held}); err != nil {
		s.drop(p.Name, nil)
		return
	}
	lc.SetReadDeadline(time.Time{})
	s.sayNow()
	s.logf("%s connected (from outside: %v)", p.Name, p.Outside)
	every := s.Ping
	if every == 0 {
		every = 25 * time.Second
	}
	stop := make(chan struct{})
	pinged := make(chan struct{})
	go func() {
		defer close(pinged)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				now, ok := s.Store.ByFingerprint(fp)
				if !ok || now.Name != p.Name {
					s.logf("%s is no longer admitted", p.Name)
					lc.Close()
					return
				}
				/* What the keeper changed while it was connected: its
				 * group; and From outside held off or let be (decision
				 * 284), after which it is closed, so the panel connects
				 * again and is told. (Nothing else switches From outside
				 * off in the store under a connected panel: a rename and
				 * a removal close it above.) */
				s.mu.Lock()
				changed := me.panel.Held != now.Held
				me.panel.Group, me.panel.Held = now.Group, now.Held
				s.mu.Unlock()
				if changed {
					s.logf("%s: From outside held off on the relay: %v", p.Name, now.Held)
					lc.Close()
					return
				}
				if me.send(Open{Ping: true}) != nil {
					lc.Close()
					return
				}
			}
		}
	}()
	for {
		lc.SetReadDeadline(time.Now().Add(3*every + deadline))
		var say Say
		if err := lc.readJSON(&say); err != nil {
			break
		}
		/* An address this panel wants dropped (decision 250): for it
		 * alone, and never for longer than a day. */
		if h := net.ParseIP(say.Block); h != nil {
			until := time.Unix(say.Until, 0)
			if max := s.now().Add(24 * time.Hour); until.After(max) {
				until = max
			}
			s.mu.Lock()
			if s.blocked[p.Name] == nil {
				s.blocked[p.Name] = map[string]time.Time{}
			}
			s.blocked[p.Name][h.String()] = until
			s.mu.Unlock()
			s.logf("%s: %s blocked until %s", p.Name, h, until.Format("15:04"))
		}
		if h := net.ParseIP(say.Unblock); h != nil {
			s.mu.Lock()
			delete(s.blocked[p.Name], h.String())
			s.mu.Unlock()
			s.logf("%s: %s unblocked", p.Name, h)
		}
	}
	close(stop)
	<-pinged
	s.mu.Lock()
	if s.panels[p.Name] == me {
		delete(s.panels, p.Name)
		close(me.gone)
	}
	s.mu.Unlock()
	lc.Close()
	s.sayNow()
	s.logf("%s disconnected", p.Name)
}

// sayNow writes who is connected now, for `panel-relay list`.
func (s *Server) sayNow() {
	s.mu.Lock()
	names := make([]string, 0, len(s.panels))
	for name := range s.panels {
		names = append(names, name)
	}
	s.mu.Unlock()
	if err := s.Store.WriteNow(names); err != nil {
		s.logf("WARNING: who is connected could not be written: %v", err)
	}
}

// connectedAs is the name a key is connected as now, or "".
func (s *Server) connectedAs(fp string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, c := range s.panels {
		if c.panel.Fingerprint == fp {
			return name
		}
	}
	return ""
}

// drop replaces the panel connected as name with me (nil: none).
func (s *Server) drop(name string, me *connected) {
	s.mu.Lock()
	old := s.panels[name]
	if me != nil {
		s.panels[name] = me
	} else {
		delete(s.panels, name)
	}
	if old != nil {
		close(old.gone)
	}
	s.mu.Unlock()
	if old != nil {
		old.conn.Close()
	}
}

/* dial joins a panel to another, both admitted, for their fleet. */
func (s *Server) dial(lc *lineConn, fp string, h Hello, reply func(Reply) error) {
	me, ok := s.Store.ByFingerprint(fp)
	if !ok {
		reply(Reply{Problem: ErrNotJoined.Error()})
		lc.Close()
		return
	}
	name := CleanName(h.Name)
	s.mu.Lock()
	p := s.panels[name]
	// Another group's panel is not there, as far as this one can tell (decision 282).
	if p != nil && p.panel.Group != me.Group {
		p = nil
	}
	s.mu.Unlock()
	if p == nil || name == me.Name {
		reply(Reply{Problem: name + " is not connected to this relay"})
		lc.Close()
		return
	}
	data, err := s.open(p, KindSite, me.Name)
	if err != nil {
		reply(Reply{Problem: name + ": " + err.Error()})
		lc.Close()
		return
	}
	if err := reply(Reply{OK: true, Name: name}); err != nil {
		data.Close()
		lc.Close()
		return
	}
	lc.SetDeadline(time.Time{})
	splice(lc, data)
}
