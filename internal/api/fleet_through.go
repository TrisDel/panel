package api

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/fleet"
	"panel/internal/store"
)

/* Panels seen through another (1.177.0; design/appliances.md, decisions
 * 334-336).
 *
 * # WHO SEES WHOM (334)
 *
 * Any pairing, down the whole chain: A paired with B and B with C, and A
 * and C see each other. Each panel asks each one paired with it which
 * panels it sees (GET /fleet/v1/panels): those paired with it, and those it
 * sees through others in turn, with each one's key -- the paired panel
 * vouches for it, as it vouches for accounts when they are shared
 * (decision 86). Not told back is what it sees through the panel asking
 * (that panel knows better), nor anything more than throughMaxHops away:
 * a ring of panels forgetting one of them is then forgotten within that
 * many tellings, not kept going round.
 *
 * What it sees is "see": the facts and the cards, nothing more. Accounts,
 * managing and releases stay with a pairing of its own.
 *
 * # REACHING ONE (335)
 *
 * Itself, at the address it was told of, or where it answers now, with its
 * key pinned -- it knows this panel the same way, through the same chain,
 * and answers (fleetSees). Where it cannot be reached, through the panel
 * that told of it: GET /fleet/v1/via/<its key>/facts or /cards, which that
 * panel answers by asking it in turn, itself or through its own teller.
 * Each step spends one of a budget (headerHops), so a request cannot go
 * round.
 *
 * # WHEN IT ENDS (336)
 *
 * With the chain: what a paired panel tells of is replaced whole at each
 * telling and taken away when it is unpaired (store.SetThrough). A panel
 * whose list changes tells those paired with it at once
 * (POST /fleet/v1/panels/changed), and they ask it again; otherwise every
 * minute. A paired panel that does not answer keeps what it last told of:
 * the chain is there while the pairing is.
 */

const (
	// throughMaxHops is the farthest a panel is told of: 8 panels away.
	throughMaxHops = 8
	// maxThrough is the most panels one telling may name.
	maxThrough = 256
	// throughEvery is how often each paired panel is asked anyway.
	throughEvery = time.Minute
	// headerHops is how many panels a request through others may still pass.
	headerHops = "X-Fleet-Hops"
	// headerFor is the panel a request through others is for, to tell its
	// streams apart from the carrier's own (handleFleetCards).
	headerFor = "X-Fleet-For"
)

type throughState struct {
	mu   sync.Mutex
	kick chan struct{}
	told string // a digest of what this panel tells, as last told to its peers
}

func (s *Server) through() *throughState {
	s.thrOnce.Do(func() {
		s.thrS = &throughState{kick: make(chan struct{}, 1)}
	})
	return s.thrS
}

// throughKick asks for a telling soon: a pairing was made or ended, or a
// paired panel said what it sees changed.
func (s *Server) throughKick() {
	select {
	case s.through().kick <- struct{}{}:
	default:
	}
}

func (s *Server) throughLoop(ctx context.Context, f *fleetState) {
	t := time.NewTicker(throughEvery)
	defer t.Stop()
	s.refreshThrough(ctx, f)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.through().kick:
			// A moment, so several changes are one asking.
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		case <-t.C:
		}
		s.refreshThrough(ctx, f)
	}
}

/* seenPeers is every panel this one sees: those paired with it, then those
 * seen through them. */
func (s *Server) seenPeers(ctx context.Context) ([]store.Peer, error) {
	peers, err := s.cfg.Store.Peers(ctx)
	if err != nil {
		return nil, err
	}
	far, err := s.cfg.Store.ThroughPeers(ctx)
	if err != nil {
		return peers, nil // the paired ones still
	}
	return append(peers, far...), nil
}

// seenPeer is one panel this one sees, paired or through another.
func (s *Server) seenPeer(ctx context.Context, fp string) (store.Peer, error) {
	if p, err := s.cfg.Store.Peer(ctx, fp); err == nil {
		return p, nil
	}
	return s.cfg.Store.ThroughPeer(ctx, fp)
}

// --- what this panel tells -------------------------------------------------

// throughWire is a panel as told of over the fleet.
type throughWire struct {
	Fingerprint string `json:"fingerprint"`
	Cert        []byte `json:"cert"` // DER; base64 in JSON
	Name        string `json:"name"`
	Address     string `json:"address,omitempty"`
	Hops        int    `json:"hops"`
}

/* telling is what this panel tells a paired one (asking: its fingerprint,
 * left out with what is seen through it), or -- asking empty -- everything,
 * for the digest that says whether it changed. */
func (s *Server) telling(ctx context.Context, asking string) ([]store.Through, error) {
	peers, err := s.cfg.Store.Peers(ctx)
	if err != nil {
		return nil, err
	}
	out := []store.Through{}
	for _, p := range peers {
		if p.Fingerprint == asking {
			continue
		}
		out = append(out, store.Through{Fingerprint: p.Fingerprint, Cert: p.Cert, Name: p.Name, Address: p.Address, Hops: 1})
	}
	far, err := s.cfg.Store.ThroughPeers(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range far {
		if p.Fingerprint == asking || p.Via == asking || p.Hops >= throughMaxHops {
			continue
		}
		out = append(out, store.Through{Fingerprint: p.Fingerprint, Cert: p.Cert, Name: p.Name, Address: p.Address, Hops: p.Hops})
	}
	if len(out) > maxThrough {
		out = out[:maxThrough]
	}
	return out, nil
}

// handleFleetPanels is GET /fleet/v1/panels: the panels this one sees.
func (s *Server) handleFleetPanels(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	list, err := s.telling(r.Context(), p.Fingerprint)
	if err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "store", "The panels could not be read.")
		return
	}
	out := make([]throughWire, 0, len(list))
	for _, t := range list {
		out = append(out, throughWire{Fingerprint: t.Fingerprint, Cert: t.Cert, Name: t.Name, Address: t.Address, Hops: t.Hops})
	}
	writeJSONOK(w, map[string]any{"panels": out})
}

// handleFleetPanelsChanged is POST /fleet/v1/panels/changed: ask again.
func (s *Server) handleFleetPanelsChanged(w http.ResponseWriter, r *http.Request) {
	s.throughKick()
	writeJSONOK(w, map[string]any{"ok": true})
}

// errNotTelling is a paired panel from before 1.177.0: it tells of none.
var errNotTelling = errors.New("it does not tell which panels it sees")

/* refreshThrough asks each paired panel which panels it sees, keeps what
 * is fit to keep, and -- if what this panel tells changed -- tells those
 * paired with it so. */
func (s *Server) refreshThrough(ctx context.Context, f *fleetState) {
	peers, err := s.cfg.Store.Peers(ctx)
	if err != nil {
		return
	}
	before := s.seenDigest(ctx)
	var wg sync.WaitGroup
	for _, p := range peers {
		wg.Add(1)
		go func(p store.Peer) {
			defer wg.Done()
			list, err := s.askThrough(ctx, f, p)
			if errors.Is(err, errNotTelling) {
				list, err = nil, nil
			}
			if err != nil {
				return // not answering: what it told of stands (336)
			}
			s.cfg.Store.SetThrough(context.WithoutCancel(ctx), p.Fingerprint, list)
		}(p)
	}
	wg.Wait()
	if s.seenDigest(ctx) != before {
		s.fleetChanged()
		s.endUnseenStreams(ctx)
	}
	now, err := s.telling(ctx, "")
	if err != nil {
		return
	}
	d := throughDigest(now)
	th := s.through()
	th.mu.Lock()
	changed := d != th.told
	th.told = d
	th.mu.Unlock()
	if !changed {
		return
	}
	for _, p := range peers {
		go func(p store.Peer) {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			s.askPeer(cctx, f, p, http.MethodPost, "/fleet/v1/panels/changed", map[string]any{}, nil)
		}(p)
	}
}

// askThrough asks one paired panel which panels it sees, and checks them.
func (s *Server) askThrough(ctx context.Context, f *fleetState, p store.Peer) ([]store.Through, error) {
	var got struct {
		Panels []throughWire `json:"panels"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.askPeer(cctx, f, p, http.MethodGet, "/fleet/v1/panels", nil, &got); err != nil {
		if strings.Contains(err.Error(), "404") {
			return nil, errNotTelling
		}
		return nil, err
	}
	return checkThrough(got.Panels, f.id.Fingerprint), nil
}

/* checkThrough keeps of what a paired panel told what is fit to keep: a
 * key that is the fingerprint it is named by, not this panel's own, at a
 * distance in range, once each, the nearest telling; at most maxThrough. */
func checkThrough(in []throughWire, self string) []store.Through {
	best := map[string]store.Through{}
	for _, w := range in {
		if len(best) >= maxThrough {
			break
		}
		if w.Fingerprint == self || w.Hops < 1 || w.Hops >= throughMaxHops {
			continue
		}
		c, err := x509.ParseCertificate(w.Cert)
		if err != nil || fleet.Fingerprint(c) != w.Fingerprint {
			continue
		}
		t := store.Through{Fingerprint: w.Fingerprint, Cert: c.Raw, Name: cleanName(w.Name),
			Address: cleanAddress(w.Address), Hops: w.Hops}
		if had, ok := best[t.Fingerprint]; ok && had.Hops <= t.Hops {
			continue
		}
		best[t.Fingerprint] = t
	}
	out := make([]store.Through, 0, len(best))
	for _, t := range best {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Fingerprint < out[j].Fingerprint })
	return out
}

/* cleanAddress is an address another panel gave: host:port, or the relay's
 * name for a panel; anything else is none. */
func cleanAddress(a string) string {
	if len(a) > 300 {
		return ""
	}
	if name, ok := strings.CutPrefix(a, relayAddrPrefix); ok {
		if cleanText(name, 64) != name || name == "" {
			return ""
		}
		return a
	}
	host, port, err := net.SplitHostPort(a)
	if err != nil || host == "" {
		return ""
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return ""
	}
	return a
}

// throughDigest says what a telling holds, to tell whether it changed.
func throughDigest(list []store.Through) string {
	keys := make([]string, 0, len(list))
	for _, t := range list {
		keys = append(keys, t.Fingerprint+":"+strconv.Itoa(t.Hops))
	}
	sort.Strings(keys)
	h := sha256.Sum256([]byte(strings.Join(keys, ",")))
	return hex.EncodeToString(h[:])
}

// seenDigest says which panels are seen through others, and through whom.
func (s *Server) seenDigest(ctx context.Context) string {
	far, err := s.cfg.Store.ThroughPeers(ctx)
	if err != nil {
		return ""
	}
	keys := make([]string, 0, len(far))
	for _, p := range far {
		keys = append(keys, p.Fingerprint+"<"+p.Via+":"+strconv.Itoa(p.Hops))
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// --- being seen ------------------------------------------------------------

/* fleetSees lets through a panel this one sees: paired, or through another
 * -- for what "see" is, its facts and its cards. */
func (s *Server) fleetSees(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fp := fleet.Fingerprint(r.TLS.PeerCertificates[0])
		p, err := s.seenPeer(r.Context(), fp)
		if err != nil || string(p.Cert) != string(r.TLS.PeerCertificates[0].Raw) {
			http.Error(w, "not seen", http.StatusForbidden)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), peerCtxKey{}, p)))
	}
}

/* endUnseenStreams ends the card streams of panels this one no longer
 * sees: an introduction ended (336). (A stream also checks every 15
 * seconds; this is at once.) */
func (s *Server) endUnseenStreams(ctx context.Context) {
	seen, err := s.seenPeers(ctx)
	if err != nil {
		return
	}
	still := map[string]bool{}
	for _, p := range seen {
		still[p.Fingerprint] = true
	}
	p := s.peerHome()
	p.mu.Lock()
	var gone []*peerStream
	for key, st := range p.serving {
		fp, _, _ := strings.Cut(key, "|")
		if !still[fp] {
			gone = append(gone, st)
			delete(p.serving, key)
		}
	}
	p.mu.Unlock()
	for _, st := range gone {
		st.cancel()
	}
}

/* handleFleetVia is GET /fleet/v1/via/{fp}/{what}: a paired panel asking,
 * through this one, for the facts or cards of a panel it sees through this
 * one (335). Asked in turn, itself or through its own teller. */
func (s *Server) handleFleetVia(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	asking := r.Context().Value(peerCtxKey{}).(store.Peer)
	fp, what := r.PathValue("fp"), r.PathValue("what")
	if what != "facts" && what != "cards" {
		http.NotFound(w, r)
		return
	}
	budget := throughMaxHops
	if v := r.Header.Get(headerHops); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n < budget {
			budget = n
		}
	}
	if budget <= 0 {
		writeFleetErr(w, http.StatusLoopDetected, "too_far", "That panel is too far away.")
		return
	}
	if fp == asking.Fingerprint || fp == f.id.Fingerprint {
		writeFleetErr(w, http.StatusBadRequest, "self", "Not through here.")
		return
	}
	target, err := s.seenPeer(r.Context(), fp)
	if err != nil {
		writeFleetErr(w, http.StatusNotFound, "not_seen", "This panel does not see that one.")
		return
	}
	forFP := asking.Fingerprint
	if v := r.Header.Get(headerFor); v != "" && len(v) == 64 {
		forFP = v
	}
	resp, _, err := s.seenOpen(r.Context(), f, target, "/fleet/v1/"+what, budget-1, forFP)
	if err != nil {
		writeFleetErr(w, http.StatusBadGateway, "unreachable", target.Name+" could not be reached: "+err.Error())
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	// Line by line, as it comes: the cards are a stream.
	br := bufio.NewReader(io.LimitReader(resp.Body, 1<<40))
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, werr := w.Write(line); werr != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// --- seeing ----------------------------------------------------------------

/* seenOpen opens a GET of a panel this one sees: a paired one where it is;
 * one seen through another, itself if it can be reached, else through the
 * panel that told of it, with budget panels still to pass. It says where
 * the panel itself answered ("" when it came through another). */
func (s *Server) seenOpen(ctx context.Context, f *fleetState, p store.Peer, path string, budget int, forFP string) (*http.Response, string, error) {
	tries := []string{}
	add := func(a string) {
		if a != "" && !containsStr(tries, a) {
			tries = append(tries, a)
		}
	}
	add(p.Address)
	for _, fd := range f.mdns.Found() {
		if fd.Fingerprint == p.Fingerprint {
			add(fd.Addr)
		}
	}
	for _, rp := range s.relayPanels() {
		if rp.Fingerprint == p.Fingerprint {
			add(relayAddrPrefix + rp.Name)
		}
	}
	hdr := map[string]string{}
	if forFP != "" && forFP != f.id.Fingerprint {
		hdr[headerFor] = forFP
	}
	var last error = errors.New("its address is not known")
	for _, addr := range tries {
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		conn, _, err := s.dialFleet(cctx, f, addr, p.Fingerprint)
		cancel()
		if err != nil {
			last = err
			continue
		}
		resp, err := fleetGet(ctx, conn, path, hdr)
		if err != nil {
			last = err
			continue
		}
		return resp, addr, nil
	}
	// Through the teller: it refuses when the budget is spent (handleFleetVia).
	if p.Via == "" {
		return nil, "", last
	}
	via, err := s.cfg.Store.Peer(ctx, p.Via)
	if err != nil {
		return nil, "", last
	}
	what := strings.TrimPrefix(path, "/fleet/v1/")
	hdr[headerHops] = strconv.Itoa(budget)
	if forFP == "" {
		hdr[headerFor] = f.id.Fingerprint
	}
	viaTries := []string{}
	if via.Address != "" {
		viaTries = append(viaTries, via.Address)
	}
	for _, fd := range f.mdns.Found() {
		if fd.Fingerprint == via.Fingerprint && fd.Addr != via.Address {
			viaTries = append(viaTries, fd.Addr)
		}
	}
	for _, addr := range viaTries {
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		conn, _, err := s.dialFleet(cctx, f, addr, via.Fingerprint)
		cancel()
		if err != nil {
			last = err
			continue
		}
		resp, err := fleetGet(ctx, conn, "/fleet/v1/via/"+p.Fingerprint+"/"+what, hdr)
		if err != nil {
			last = err
			continue
		}
		return resp, "", nil
	}
	return nil, "", fmt.Errorf("not itself, nor through %s: %w", via.Name, last)
}

func containsStr(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// fleetGet opens a GET over a fleet connection, with headers of its own.
func fleetGet(ctx context.Context, conn *tls.Conn, path string, hdr map[string]string) (*http.Response, error) {
	used := false
	tr := &http.Transport{
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			if used {
				return nil, errors.New("one request per connection")
			}
			used = true
			return conn, nil
		},
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+fleet.ServerName+path, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			return nil, errors.New(cleanText(e.Error.Message, 200))
		}
		return nil, errors.New("the other panel answered " + resp.Status)
	}
	return resp, nil
}

/* readFar asks a panel seen through another for its facts, and keeps
 * them -- and where it answered, when it answered itself. */
func (s *Server) readFar(ctx context.Context, f *fleetState, p store.Peer) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, addr, err := s.seenOpen(cctx, f, p, "/fleet/v1/facts", throughMaxHops, "")
	if err != nil {
		f.mu.Lock()
		f.failed[p.Fingerprint] = time.Now()
		f.mu.Unlock()
		return
	}
	defer resp.Body.Close()
	var fa Facts
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&fa); err != nil || fa.Fingerprint != p.Fingerprint {
		f.mu.Lock()
		f.failed[p.Fingerprint] = time.Now()
		f.mu.Unlock()
		return
	}
	b, _ := json.Marshal(fa)
	wasOnline := !p.LastSeen.IsZero() && time.Since(p.LastSeen) < 90*time.Second
	s.cfg.Store.FarSeen(context.WithoutCancel(ctx), p.Fingerprint, addr, string(b), time.Now())
	if !wasOnline || !sameFacts(p.Facts, fa) {
		s.fleetChanged()
	}
}
