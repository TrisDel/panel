package api

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"panel/internal/cards"
	"panel/internal/fleet"
	"panel/internal/httpx"
	"panel/internal/relay"
	"panel/internal/store"
)

/* The relay (1.151.0; design/appliances.md, decisions 234-243; package
 * relay): this panel joins one with a join code, stays connected to it,
 * and through it is reached from outside -- while From outside is on --
 * and reaches, and is reached by, the other panels that joined it.
 *
 * Kept beside the fleet identity, which is how the relay knows this
 * panel: relay.json says which relay, and whether from outside. The card
 * is on Maintenance, an administrator's (decision 243). */

type relayConf struct {
	Relay   string    `json:"relay"`
	Outside bool      `json:"outside"`
	Joined  time.Time `json:"joined"`
}

// RelayOptions is what StartRelay needs from main.
type RelayOptions struct {
	// Dir is where relay.json is kept: the fleet's.
	Dir string
	// Name is the panel's name (Its name), "" if it has none.
	Name func() string
	// Put serves a connection the relay passed on.
	Put func(net.Conn)
	// Roots and Dial are tests'.
	Roots *x509.CertPool
	Dial  func(ctx context.Context, network, addr string) (net.Conn, error)
}

type relayState struct {
	opt RelayOptions
	ctx context.Context

	mu       sync.Mutex
	conf     *relayConf
	client   *relay.Client
	stop     context.CancelFunc
	panels   []relay.Peer
	panelsAt time.Time
	asking   bool
	// Failed sign-ins from outside, per address, this last hour; and the
	// addresses blocked at the relay for it (decision 250).
	fails  map[string][]time.Time
	blocks map[string]relayBlock
	// And probes for what the panel does not have, this last hour (1.199.2).
	junk map[string][]time.Time
}

type relayBlock struct {
	until time.Time
	times int // how often it was blocked: each next time twice as long
}

const (
	// relayBlockAfter failed sign-ins from one address in an hour block it at the relay.
	relayBlockAfter = 10
	relayBlockFirst = time.Hour
	relayBlockMost  = 24 * time.Hour

	/* (1.188.0) How long a block is remembered after it ends, so the next
	 * one is longer; and the most addresses either map holds. They are
	 * addresses on the internet, chosen by whoever is guessing: an address
	 * that failed once was kept until it failed again, and a block ended was
	 * kept for ever, so a guesser with many addresses grew both for as long
	 * as the panel ran. The relay holds the blocks themselves; what is kept
	 * here is only the count, and how often. */
	relayBlockMemory = 7 * 24 * time.Hour
	relayKeepMost    = 10000

	/* relayJunkAfter probes from outside for paths the panel does not
	 * have, from one address in an hour, block it at the relay (1.199.2):
	 * a scanner asking for /admin, /login, /actions. The panel's own pages
	 * never ask for one -- its places are after the #. Twice the sign-ins'
	 * ten, for somebody who mistyped an address. */
	relayJunkAfter = 20
)

/* pruneLocked forgets failures more than an hour old and blocks ended more
 * than relayBlockMemory ago. rs.mu is held. */
func (rs *relayState) pruneLocked(now time.Time) {
	for _, m := range []map[string][]time.Time{rs.fails, rs.junk} {
		for h, ts := range m {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= time.Hour {
				delete(m, h)
			}
		}
	}
	for h, b := range rs.blocks {
		if now.Sub(b.until) >= relayBlockMemory {
			delete(rs.blocks, h)
		}
	}
}

/* roomLocked makes room for one more address in the maps, at the most:
 * what is old is forgotten first, then the address whose last failure is
 * longest ago, and the block that ended (or ends) soonest. rs.mu is held. */
func (rs *relayState) roomLocked(now time.Time) {
	if len(rs.fails) < relayKeepMost && len(rs.junk) < relayKeepMost && len(rs.blocks) < relayKeepMost {
		return
	}
	rs.pruneLocked(now)
	for _, m := range []map[string][]time.Time{rs.fails, rs.junk} {
		for len(m) >= relayKeepMost {
			oldest, at := "", now
			for h, ts := range m {
				var last time.Time // none kept: the oldest of all
				if len(ts) > 0 {
					last = ts[len(ts)-1]
				}
				if oldest == "" || last.Before(at) {
					oldest, at = h, last
				}
			}
			delete(m, oldest)
		}
	}
	for len(rs.blocks) >= relayKeepMost {
		soonest, at := "", time.Time{}
		for h, b := range rs.blocks {
			if soonest == "" || b.until.Before(at) {
				soonest, at = h, b.until
			}
		}
		delete(rs.blocks, soonest)
	}
}

// relayPrune is the ten-minute tick's: what the relay's sign-ins kept, aged.
func (s *Server) relayPrune(now time.Time) {
	rs := s.relayReady()
	if rs == nil {
		return
	}
	rs.mu.Lock()
	rs.pruneLocked(now)
	rs.mu.Unlock()
}

/* relayFailed counts a failed sign-in from outside against its address
 * (1.153.0, decision 250): ten in an hour, and the relay drops that
 * address for an hour -- twice as long each time after, up to a day. So
 * an address guessing slowly, under the per-minute limit, still runs out;
 * and what is dropped never reaches home. */
func (s *Server) relayFailed(addr string) { s.relayStrike(addr, false) }

/* relayProbed counts a probe from outside for something the panel does not
 * have (1.199.2): twenty in an hour, and the address is dropped as for
 * failed sign-ins, the same block growing the same way. */
func (s *Server) relayProbed(addr string) { s.relayStrike(addr, true) }

// relayStrike counts one of either against addr, and blocks it at the relay at the count.
func (s *Server) relayStrike(addr string, probe bool) {
	rs := s.relayReady()
	ip := net.ParseIP(addr)
	if rs == nil || ip == nil {
		return
	}
	host := ip.String()
	now := time.Now()
	rs.mu.Lock()
	if rs.fails == nil {
		rs.fails, rs.blocks = map[string][]time.Time{}, map[string]relayBlock{}
	}
	if rs.junk == nil {
		rs.junk = map[string][]time.Time{}
	}
	counts, after, why := rs.fails, relayBlockAfter, "failed sign-ins"
	if probe {
		counts, after, why = rs.junk, relayJunkAfter, "asks for pages panel doesn’t have"
	}
	/* Already blocked (1.199.6): what was in flight before the relay took
	 * the block counts for nothing. A scanner sends a hundred asks in the
	 * second it takes, and each twenty was a block again -- four the same
	 * minute on the Activity page, and the block doubled each time. */
	if b, ok := rs.blocks[host]; ok && b.until.After(now) {
		rs.mu.Unlock()
		return
	}
	_, counted := counts[host]
	_, blocked := rs.blocks[host]
	if !counted || !blocked {
		rs.roomLocked(now)
	}
	kept := counts[host][:0]
	for _, t := range counts[host] {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	kept = append(kept, now)
	counts[host] = kept
	if len(kept) < after {
		rs.mu.Unlock()
		return
	}
	delete(counts, host)
	b := rs.blocks[host]
	b.times++
	d := relayBlockFirst << (b.times - 1)
	if d > relayBlockMost || d <= 0 {
		d = relayBlockMost
	}
	b.until = now.Add(d)
	rs.blocks[host] = b
	cl := rs.client
	rs.mu.Unlock()
	if cl != nil {
		cl.Block(host, b.until)
	}
	s.cfg.Logger.Printf("relay: %s blocked until %s after %d %s from outside", host, b.until.Format("15:04"), after, why)
	s.audit(context.Background(), store.AuditEntry{Actor: "-", Action: "core.relay.block", Target: host, Result: store.ResultOK,
		Detail:     "blocked at the relay until " + b.until.Format("2 Jan 2006 15:04") + " after repeated " + why + " from outside",
		RemoteAddr: host})
	s.addMoment(context.Background(), store.Moment{Source: "core", Kind: "relay", Level: cards.LevelWarn,
		Text: host + " blocked at the relay", Detail: "repeated " + why + " from outside"})
}

/* probeWatch counts, for a request from outside, whether it asked for
 * something the panel does not have (1.199.2): an answer of 404 or 405,
 * or a page path that is no file and so gets the shell (staticHandler
 * marks it). Not a missing favicon, robots.txt or anything under
 * /.well-known, which browsers and polite crawlers ask for themselves; and
 * not from anybody signed in. At home nothing is counted. */
func (s *Server) probeWatch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !fromOutside(r) {
			next.ServeHTTP(w, r)
			return
		}
		mark := new(bool)
		pw := &probeWriter{ResponseWriter: w}
		next.ServeHTTP(pw, r.WithContext(context.WithValue(r.Context(), probeKey{}, mark)))
		if !*mark && pw.status != http.StatusNotFound && pw.status != http.StatusMethodNotAllowed {
			return
		}
		p := r.URL.Path
		if p == "/favicon.ico" || p == "/robots.txt" || strings.HasPrefix(p, "/.well-known/") || strings.HasPrefix(p, "/apple-touch-icon") {
			return
		}
		if c, err := r.Cookie(s.cfg.CookieName); err == nil && c.Value != "" {
			if _, _, err := s.cfg.Store.LookupSession(r.Context(), c.Value); err == nil {
				return
			}
		}
		s.relayProbed(s.clientIP(r))
	})
}

type probeKey struct{}

// markProbe says a request asked for a page the panel does not have.
func markProbe(r *http.Request) {
	if m, ok := r.Context().Value(probeKey{}).(*bool); ok {
		*m = true
	}
}

// probeWriter keeps the status; a stream still flushes through it.
type probeWriter struct {
	http.ResponseWriter
	status int
}

func (p *probeWriter) WriteHeader(code int) {
	if p.status == 0 {
		p.status = code
	}
	p.ResponseWriter.WriteHeader(code)
}

func (p *probeWriter) Write(b []byte) (int, error) {
	if p.status == 0 {
		p.status = http.StatusOK
	}
	return p.ResponseWriter.Write(b)
}

func (p *probeWriter) Flush() {
	if f, ok := p.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (p *probeWriter) Unwrap() http.ResponseWriter { return p.ResponseWriter }

func (s *Server) relayReady() *relayState {
	s.fleetMu.Lock()
	defer s.fleetMu.Unlock()
	return s.relayS
}

/* StartRelay reads relay.json and, if this panel has joined a relay,
 * connects to it. Needs the fleet's identity: StartFleet first. */
func (s *Server) StartRelay(ctx context.Context, opt RelayOptions) {
	rs := &relayState{opt: opt, ctx: ctx}
	if b, err := os.ReadFile(rs.path()); err == nil {
		var c relayConf
		if json.Unmarshal(b, &c) == nil && relay.ValidName(c.Relay) {
			rs.conf = &c
		}
	}
	s.fleetMu.Lock()
	s.relayS = rs
	s.fleetMu.Unlock()
	if rs.conf != nil {
		s.relayConnect(rs)
	}
}

func (rs *relayState) path() string { return filepath.Join(rs.opt.Dir, "relay.json") }

func (rs *relayState) save() error {
	if rs.conf == nil {
		err := os.Remove(rs.path())
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	b, _ := json.MarshalIndent(rs.conf, "", "  ")
	tmp := rs.path() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, rs.path())
}

func (s *Server) relayClient(rs *relayState, relayName string) *relay.Client {
	f := s.fleetReady()
	return &relay.Client{Relay: relayName, Identity: f.id.Cert, Roots: rs.opt.Roots, Dial: rs.opt.Dial,
		Logger: s.cfg.Logger}
}

// relayConnect starts staying connected; with rs.mu not held.
func (s *Server) relayConnect(rs *relayState) {
	if s.fleetReady() == nil {
		return
	}
	rs.mu.Lock()
	if rs.stop != nil {
		rs.stop()
	}
	cl := s.relayClient(rs, rs.conf.Relay)
	ctx, stop := context.WithCancel(rs.ctx)
	rs.client, rs.stop = cl, stop
	rs.mu.Unlock()
	outside := func() bool {
		rs.mu.Lock()
		defer rs.mu.Unlock()
		return rs.conf != nil && rs.conf.Outside
	}
	go cl.Run(ctx, rs.opt.Name, outside, func(c *relay.Conn) {
		/* From outside only while it is on here too: the relay says so,
		 * and this does not rely on it. */
		if c.Kind == relay.KindOutside && !outside() {
			c.Close()
			return
		}
		rs.opt.Put(c)
	})
	go s.fleetChanged()
}

// relayDisconnect stops it; with rs.mu held.
func (rs *relayState) disconnect() {
	if rs.stop != nil {
		rs.stop()
	}
	rs.client, rs.stop, rs.panels = nil, nil, nil
}

/* relayPanels is the other panels connected to the relay: as last asked,
 * and asked again in the background when older than half a minute. */
func (s *Server) relayPanels() []relay.Peer {
	rs := s.relayReady()
	if rs == nil {
		return nil
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	cl := rs.client
	if cl != nil && !rs.asking && time.Since(rs.panelsAt) > 30*time.Second {
		rs.asking = true
		go func() {
			ctx, cancel := context.WithTimeout(rs.ctx, 15*time.Second)
			got, err := cl.Panels(ctx)
			cancel()
			rs.mu.Lock()
			rs.asking = false
			changed := false
			if err == nil && rs.client == cl {
				changed = !samePeers(rs.panels, got)
				rs.panels, rs.panelsAt = got, time.Now()
			}
			rs.mu.Unlock()
			if changed {
				s.fleetChanged()
			}
		}()
	}
	return append([]relay.Peer(nil), rs.panels...)
}

func samePeers(a, b []relay.Peer) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

/* fromOutside says a request came from outside through the relay
 * (decision 240): from outside, only a second factor's sessions are let
 * in (decision 244). */
func fromOutside(r *http.Request) bool {
	la, ok := r.Context().Value(http.LocalAddrContextKey).(relay.Addr)
	return ok && la.Kind == relay.KindOutside
}

// secondFactorWords is what is said to an account refused from outside for want of one.
const secondFactorWords = "From outside, signing in needs a second factor. Set one up on your account at home (or through your VPN), then sign in here with it."

// relayAddrPrefix marks a panel reached through the relay: "relay:<name>".
const relayAddrPrefix = "relay:"

// dialRelay is a connection to another panel through the relay.
func (s *Server) dialRelay(ctx context.Context, name string) (net.Conn, error) {
	rs := s.relayReady()
	if rs == nil {
		return nil, errors.New("this panel has not joined a relay")
	}
	rs.mu.Lock()
	cl := rs.client
	rs.mu.Unlock()
	if cl == nil {
		return nil, errors.New("this panel has not joined a relay")
	}
	return cl.DialPanel(ctx, name)
}

// --- the page ---------------------------------------------------------------

func (s *Server) relayView() map[string]any {
	out := map[string]any{"joined": false}
	f := s.fleetReady()
	rs := s.relayReady()
	if f == nil || rs == nil {
		out["problem"] = "This panel has no fleet identity, which is how a relay knows it."
		return out
	}
	out["key"] = fleet.Short(f.id.Fingerprint)
	out["name"] = rs.opt.Name()
	/* Who cannot sign in from outside, wanting a second factor
	 * (decision 244): said on the card, before somebody finds out there. */
	without := []string{}
	if users, err := s.cfg.Store.ListUsers(context.Background()); err == nil {
		for _, u := range users {
			if !u.Disabled && !u.TOTPEnabled {
				without = append(without, u.Username)
			}
		}
	}
	out["without_second_factor"] = without
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.conf == nil {
		return out
	}
	out["joined"] = true
	out["relay"] = rs.conf.Relay
	blocked := []map[string]any{}
	for h, b := range rs.blocks {
		if time.Now().Before(b.until) {
			blocked = append(blocked, map[string]any{"address": h, "until": b.until.UTC()})
		}
	}
	sort.Slice(blocked, func(i, j int) bool { return blocked[i]["address"].(string) < blocked[j]["address"].(string) })
	out["blocked"] = blocked
	out["joined_at"] = rs.conf.Joined
	out["outside"] = rs.conf.Outside
	if rs.client != nil {
		st := rs.client.Status()
		out["connected"] = st.Connected
		if st.Connected {
			out["since"] = st.Since
		}
		if st.Problem != "" && !st.Connected {
			out["problem"] = st.Problem
		}
		if st.Held != "" {
			out["held"] = st.Held
		}
	}
	return out
}

func (s *Server) handleRelay(w http.ResponseWriter, r *http.Request) {
	httpx.JSON(w, http.StatusOK, s.relayView())
}

func (s *Server) relayAudit(r *http.Request, action, target string, result string, detail string) {
	who := "-"
	if u := httpx.User(r.Context()); u != nil {
		who = u.Username
	}
	s.audit(r.Context(), store.AuditEntry{Actor: who, Action: action, Target: target, Result: result, Detail: detail,
		RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(r.Context())})
}

/* splitJoinCode reads what panel-relay code prints: the relay's name, a
 * slash, the code. */
func splitJoinCode(s string) (relayName, code string, ok bool) {
	s = strings.TrimSpace(s)
	i := strings.LastIndexByte(s, '/')
	if i <= 0 {
		return "", "", false
	}
	relayName, code = relay.CleanName(s[:i]), relay.NormalizeCode(s[i+1:])
	return relayName, code, relay.ValidName(relayName) && len(code) == 16
}

func (s *Server) handleRelayJoin(w http.ResponseWriter, r *http.Request) {
	rs := s.relayReady()
	if rs == nil || s.fleetReady() == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "no_fleet", "This panel has no fleet identity, which is how a relay knows it.")
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	relayName, code, ok := splitJoinCode(req.Code)
	if !ok {
		httpx.Fail(w, http.StatusBadRequest, "bad_code", "A join code is what panel-relay code prints, like relay.example.com/K7QM-2XWD-9FPA-ZT3R.")
		return
	}
	name := rs.opt.Name()
	if name == "" {
		httpx.Fail(w, http.StatusConflict, "no_name", "Give the panel a name first (Its name): the relay knows it by its name.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := s.relayClient(rs, relayName).Join(ctx, code, name); err != nil {
		s.relayAudit(r, "core.relay.join", relayName, store.ResultError, err.Error())
		httpx.Fail(w, http.StatusBadGateway, "refused", relayName+": "+err.Error())
		return
	}
	rs.mu.Lock()
	rs.disconnect()
	rs.conf = &relayConf{Relay: relayName, Joined: time.Now().UTC()}
	err := rs.save()
	rs.mu.Unlock()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", "Joined, but it could not be kept here: "+err.Error())
		return
	}
	s.relayConnect(rs)
	s.relayAudit(r, "core.relay.join", relayName, store.ResultOK, "joined the relay "+relayName+" as "+name)
	s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "relay", Level: cards.LevelGood,
		Text: "Joined the relay " + relayName})
	s.relayWait(rs, func(v map[string]any) bool { return v["connected"] == true || v["problem"] != nil })
	httpx.JSON(w, http.StatusOK, s.relayView())
}

// relayWait waits a little for the connection to say how it went.
func (s *Server) relayWait(rs *relayState, done func(map[string]any) bool) {
	for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if done(s.relayView()) {
			return
		}
	}
}

/* handleRelayOutside switches From outside: the relay is asked again with
 * it, and points the name or takes it away (decision 242). Refused there
 * -- Cloudflare would not make the record -- it is put back off, so the
 * panel stays connected for the other panels, and the page says why. */
func (s *Server) handleRelayOutside(w http.ResponseWriter, r *http.Request) {
	rs := s.relayReady()
	var req struct {
		On bool `json:"on"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if rs == nil {
		httpx.Fail(w, http.StatusConflict, "not_joined", "This panel has not joined a relay.")
		return
	}
	rs.mu.Lock()
	if rs.conf == nil || rs.client == nil {
		rs.mu.Unlock()
		httpx.Fail(w, http.StatusConflict, "not_joined", "This panel has not joined a relay.")
		return
	}
	relayName, was := rs.conf.Relay, rs.conf.Outside
	rs.conf.Outside = req.On
	err := rs.save()
	cl := rs.client
	rs.mu.Unlock()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", "It could not be kept: "+err.Error())
		return
	}
	cl.Kick()
	// Waited for until the relay has answered with it, or refused it.
	var problem string
	for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		st := cl.Status()
		if st.Connected && st.Outside == req.On {
			break
		}
		/* Held by the relay's keeper (1.166.0): said, and the switch put
		 * back. (Switching off is answered above: held is off.) */
		if st.Connected && st.Held != "" {
			problem = st.Held
			break
		}
		if st.Problem != "" && !strings.Contains(st.Problem, "making it again") {
			problem = st.Problem
			break
		}
		if r.Context().Err() != nil {
			break
		}
	}
	what := "switched From outside on: its name now points at the relay"
	if !req.On {
		what = "switched From outside off"
	}
	if problem != "" {
		rs.mu.Lock()
		rs.conf.Outside = was
		rs.save()
		rs.mu.Unlock()
		cl.Kick()
		s.relayAudit(r, "core.relay.outside", relayName, store.ResultError, problem)
		httpx.Fail(w, http.StatusBadGateway, "refused", problem)
		return
	}
	s.relayAudit(r, "core.relay.outside", relayName, store.ResultOK, what)
	httpx.JSON(w, http.StatusOK, s.relayView())
}

/* handleRelayLeave tells the relay this panel is gone, and forgets it.
 * A relay that cannot be told is forgotten here anyway, and the page says
 * how to take the panel away there. */
func (s *Server) handleRelayLeave(w http.ResponseWriter, r *http.Request) {
	rs := s.relayReady()
	if rs == nil {
		httpx.Fail(w, http.StatusConflict, "not_joined", "This panel has not joined a relay.")
		return
	}
	rs.mu.Lock()
	if rs.conf == nil {
		rs.mu.Unlock()
		httpx.Fail(w, http.StatusConflict, "not_joined", "This panel has not joined a relay.")
		return
	}
	relayName := rs.conf.Relay
	rs.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	err := s.relayClient(rs, relayName).Leave(ctx)
	cancel()
	rs.mu.Lock()
	rs.disconnect()
	rs.conf = nil
	serr := rs.save()
	rs.mu.Unlock()
	if serr != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", "It could not be forgotten here: "+serr.Error())
		return
	}
	s.fleetChanged()
	out := s.relayView()
	if err != nil {
		out["note"] = relayName + " could not be told (" + err.Error() + "). On the relay: panel-relay remove " + rs.opt.Name()
		s.relayAudit(r, "core.relay.leave", relayName, store.ResultOK, "left the relay "+relayName+"; it could not be told: "+err.Error())
	} else {
		s.relayAudit(r, "core.relay.leave", relayName, store.ResultOK, "left the relay "+relayName)
	}
	httpx.JSON(w, http.StatusOK, out)
}

// handleRelayUnblock lets a blocked address through again: an administrator's, for somebody blocked by mistake.
func (s *Server) handleRelayUnblock(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	rs := s.relayReady()
	ip := net.ParseIP(strings.TrimSpace(req.Address))
	if rs == nil || ip == nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_address", "Which address?")
		return
	}
	host := ip.String()
	rs.mu.Lock()
	_, was := rs.blocks[host]
	delete(rs.blocks, host)
	delete(rs.fails, host)
	delete(rs.junk, host)
	cl := rs.client
	rs.mu.Unlock()
	if !was {
		httpx.Fail(w, http.StatusConflict, "not_blocked", host+" is not blocked.")
		return
	}
	if cl != nil {
		cl.Unblock(host)
	}
	s.relayAudit(r, "core.relay.unblock", host, store.ResultOK, "let "+host+" through the relay again")
	httpx.JSON(w, http.StatusOK, s.relayView())
}
