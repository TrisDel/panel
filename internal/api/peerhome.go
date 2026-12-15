package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"panel/internal/cards"
	"panel/internal/fleet"
	"panel/internal/homecards"
	"panel/internal/store"
)

/* Other panels on Home, step 4c (1.102.0; design/appliances.md, decisions
 * 48-52).
 *
 * # THE PANEL BEING SEEN
 *
 * GET /fleet/v1/cards, to a paired panel only: first its catalog and the
 * newest of each card, then each card as it changes, one JSON object a
 * line. It is Home's own machinery -- the stream subscribes to the same
 * channels a Home does, so the cards are asked for at their pace, and
 * only while somebody, here or on a paired panel, is watching. Not the
 * traffic chart (decision 49), and not a card that needs the audit
 * permission: pairing is "see". One stream per paired panel; revoking the
 * pairing ends it at once.
 *
 * # THE PANEL SEEING
 *
 * While a Home is open that may read the Panels page, one stream to each
 * paired panel. What comes is checked, kept and passed on, under keys of
 * its own ("peer:<key>/dns/dns"), on home.cards.core.fleet.read. Each
 * paired panel also has a card of this panel's making (decision 48): its
 * name, its status line -- summed from its cards as Home sums them -- and
 * whether it answers. A panel that stops answering, or is no longer
 * followed, keeps its last cards, marked not reporting.
 *
 * # WHAT ANOTHER PANEL IS TRUSTED WITH
 *
 * Its cards are its word, and its word is bounded: at most maxPeerCards
 * cards of maxPeerCard bytes each, keys of the shape a panel makes,
 * passed on at most every peerCoalesce, and never in this panel's own
 * status line except through the card this panel makes for it.
 */

const (
	peerPerm     = "core.fleet.read"
	peerPrefix   = "peer:"
	maxPeerCards = 64
	maxPeerCard  = 16 << 10
	peerCoalesce = 200 * time.Millisecond
)

// peerKeyRE is a card's key as a panel makes them: "dns/dns".
var peerKeyRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}/[a-z][a-z0-9_-]{0,31}$`)

// peerOffered is what a paired panel may see of this one's cards.
func (s *Server) peerOffered() []homeEntry {
	out := []homeEntry{}
	for _, e := range s.homeCatalog() {
		if e.Private || e.Type == cards.TypeChart || auditCard(e.Perm) {
			continue
		}
		out = append(out, e)
	}
	return out
}

/* homeSnapshot is the newest of each card: those nobody has asked for
 * lately are asked for now, for a second at most. */
func (s *Server) homeSnapshot(ctx context.Context, entries []homeEntry) map[string]json.RawMessage {
	h := s.home()
	var missing []homeEntry
	h.mu.Lock()
	for _, e := range entries {
		if _, ok := h.last[e.Key]; !ok {
			missing = append(missing, e)
		}
	}
	h.mu.Unlock()
	if len(missing) > 0 {
		select {
		case <-s.dispatch(context.WithoutCancel(ctx), h, missing):
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
	out := map[string]json.RawMessage{}
	h.mu.Lock()
	for _, e := range entries {
		if b, ok := h.last[e.Key]; ok {
			out[e.Key] = b
		}
	}
	h.mu.Unlock()
	return out
}

// peerLine is one line of GET /fleet/v1/cards. Catalog is set (empty or
// not) on the first line and whenever the catalog changed.
type peerLine struct {
	Catalog *[]homeEntry               `json:"catalog,omitempty"`
	Cards   map[string]json.RawMessage `json:"cards,omitempty"`
}

func catalogKeys(es []homeEntry) string {
	var ks []string
	for _, e := range es {
		ks = append(ks, e.Key+":"+e.Type)
	}
	sort.Strings(ks)
	return strings.Join(ks, ",")
}

/* endPeerStreams ends the streams a panel has open here: its pairing was
 * revoked (1.102.0, review: checked only when a stream began, a revoked
 * panel went on being sent cards). */
func (s *Server) endPeerStreams(fp string) {
	p := s.peerHome()
	p.mu.Lock()
	var gone []*peerStream
	for key, st := range p.serving {
		if key == fp || strings.HasPrefix(key, fp+"|") {
			gone = append(gone, st)
			delete(p.serving, key)
		}
	}
	p.mu.Unlock()
	for _, st := range gone {
		st.cancel()
	}
}

// maxCarried is the most streams one paired panel may carry here for others.
const maxCarried = 32

// handleFleetCards is GET /fleet/v1/cards, for a paired panel.
func (s *Server) handleFleetCards(w http.ResponseWriter, r *http.Request) {
	peer, _ := r.Context().Value(peerCtxKey{}).(store.Peer)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	/* One stream per panel seeing: a new one ends the old. A paired panel
	 * carrying the stream for another (1.177.0, decision 335) says which,
	 * and that one's is told apart from its own. */
	key := peer.Fingerprint
	if fo := r.Header.Get(headerFor); fo != "" && peer.Via == "" && len(fo) == 64 && fo != peer.Fingerprint {
		key += "|" + fo
	}
	p := s.peerHome()
	mine := &peerStream{cancel: cancel}
	p.mu.Lock()
	if old := p.serving[key]; old != nil {
		old.cancel()
	} else if key != peer.Fingerprint {
		carried := 0
		for k := range p.serving {
			if strings.HasPrefix(k, peer.Fingerprint+"|") {
				carried++
			}
		}
		if carried >= maxCarried {
			p.mu.Unlock()
			http.Error(w, "too many", http.StatusTooManyRequests)
			return
		}
	}
	p.serving[key] = mine
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		// Only its own entry: a newer stream may have replaced it.
		if p.serving[key] == mine {
			delete(p.serving, key)
		}
		p.mu.Unlock()
	}()

	entries := s.peerOffered()
	h := s.home()
	allowed := map[string]bool{}
	chans := map[string]bool{}
	for _, e := range entries {
		allowed[e.Key] = true
		chans[s.ensureChannel(h, e.Perm)] = true
	}
	names := make([]string, 0, len(chans))
	for n := range chans {
		names = append(names, n)
	}
	// Subscribed before the snapshot, so nothing between is missed.
	var subEvents <-chan json.RawMessage
	takeGaps := func() bool { return false }
	if len(names) > 0 {
		sub, err := s.cfg.Hub.Subscribe(names)
		if err != nil {
			http.Error(w, "cards unavailable", http.StatusServiceUnavailable)
			return
		}
		defer sub.Close()
		takeGaps = func() bool { return len(sub.TakeGaps()) > 0 }
		ch := make(chan json.RawMessage)
		go func() {
			defer close(ch)
			for {
				select {
				case e, ok := <-sub.Events():
					if !ok {
						return
					}
					select {
					case ch <- e.Data:
					case <-ctx.Done():
						return
					}
				case <-sub.Done():
					return
				case <-ctx.Done():
					return
				}
			}
		}()
		subEvents = ch
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	send := func(v any) bool {
		rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if enc.Encode(v) != nil {
			return false
		}
		return rc.Flush() == nil
	}
	snapshot := func() map[string]json.RawMessage {
		out := map[string]json.RawMessage{}
		for k, b := range s.homeSnapshot(ctx, entries) {
			if allowed[k] {
				out[k] = b
			}
		}
		return out
	}
	if !send(peerLine{Catalog: &entries, Cards: snapshot()}) {
		return
	}
	shape := catalogKeys(entries)
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdown:
			return
		case <-t.C:
			// Still seen, with the same key: or the stream ends.
			now, err := s.seenPeer(ctx, peer.Fingerprint)
			if err != nil || !bytes.Equal(now.Cert, peer.Cert) {
				return
			}
			/* What this panel offers changed -- a module switched on or
			 * off: the stream ends, and the other panel, coming back,
			 * is sent the new catalog. */
			if catalogKeys(s.peerOffered()) != shape {
				return
			}
			// Events dropped for a slow reader: all of it again.
			if takeGaps() {
				if !send(peerLine{Cards: snapshot()}) {
					return
				}
				continue
			}
			if !send(struct{}{}) {
				return
			}
		case data, ok := <-subEvents:
			if !ok {
				return
			}
			var d struct {
				Cards map[string]json.RawMessage `json:"cards"`
			}
			if json.Unmarshal(data, &d) != nil {
				continue
			}
			out := map[string]json.RawMessage{}
			for k, c := range d.Cards {
				if allowed[k] {
					out[k] = c
				}
			}
			if takeGaps() {
				out = snapshot()
			}
			if len(out) > 0 && !send(peerLine{Cards: out}) {
				return
			}
		}
	}
}

type peerStream struct{ cancel context.CancelFunc }

// --- the panel seeing ------------------------------------------------------

type peerView struct {
	name    string
	short   string // the key's first 16 hex: the cards' keys
	catalog []homeEntry
	cards   map[string]json.RawMessage // by the other panel's own key
	state   string                     // "checking", "online", "gone"
	heard   time.Time                  // last line from it
	pending map[string]json.RawMessage // to pass on, coalesced
	timer   *time.Timer
}

type peerHomeState struct {
	mu        sync.Mutex
	followers map[string]context.CancelFunc // fingerprint -> following it
	serving   map[string]*peerStream        // fingerprint -> its stream here
	views     map[string]*peerView
	listing   bool
	listedAt  time.Time
	summaries map[string][]byte // key -> the summary card as last sent
}

func (s *Server) peerHome() *peerHomeState {
	s.peerOnce.Do(func() {
		s.peerS = &peerHomeState{followers: map[string]context.CancelFunc{}, serving: map[string]*peerStream{},
			views: map[string]*peerView{}, summaries: map[string][]byte{}}
	})
	return s.peerS
}

func peerKey(short, key string) string { return peerPrefix + short + "/" + key }

/* peerTick is PublishHome's, four times a second: while a Home that may
 * read Panels is open, a stream to each paired panel; otherwise none. The
 * list of paired panels is read beside the loop, not in it: a busy
 * database must not hold up this panel's own cards. */
func (s *Server) peerTick(ctx context.Context) {
	f := s.fleetReady()
	if f == nil {
		return
	}
	p := s.peerHome()
	watching := s.cfg.Hub.Listeners(homeChannel(peerPerm)) > 0
	p.mu.Lock()
	if !watching {
		if len(p.followers) > 0 {
			for fp, cancel := range p.followers {
				cancel()
				delete(p.followers, fp)
			}
			/* Not followed any more: what was last heard is not current,
			 * and the next Home to open is not shown it as if it were. */
			for _, v := range p.views {
				v.markStale()
				v.state = "checking"
			}
		}
		p.mu.Unlock()
		return
	}
	due := !p.listing && time.Since(p.listedAt) > 2*time.Second
	if due {
		p.listing, p.listedAt = true, time.Now()
	}
	p.mu.Unlock()
	if !due {
		return
	}
	go func() {
		lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		peers, err := s.seenPeers(lctx) // through another too (1.177.0)
		cancel()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.listing = false
		if err != nil || ctx.Err() != nil || s.cfg.Hub.Listeners(homeChannel(peerPerm)) == 0 {
			return
		}
		paired := map[string]store.Peer{}
		for _, pr := range peers {
			paired[pr.Fingerprint] = pr
		}
		for fp, cancel := range p.followers {
			if _, ok := paired[fp]; !ok {
				cancel()
				delete(p.followers, fp)
			}
		}
		for fp, v := range p.views {
			if _, ok := paired[fp]; !ok {
				delete(p.views, fp)
				delete(p.summaries, peerKey(v.short, "panel"))
			}
		}
		for fp, pr := range paired {
			if _, ok := p.followers[fp]; ok {
				continue
			}
			fctx, cancel := context.WithCancel(ctx)
			p.followers[fp] = cancel
			go s.followPeer(fctx, f, pr)
		}
	}()
}

// markStale marks every card not reporting (the caller holds the lock).
func (v *peerView) markStale() {
	for k, b := range v.cards {
		var c cards.Card
		if json.Unmarshal(b, &c) != nil || c.Note == "not reporting" {
			continue
		}
		if nc, ok := homecards.NotReporting(c.Type, "", &c, 1); ok {
			nb, _ := json.Marshal(nc)
			v.cards[k] = nb
		}
	}
}

// followPeer keeps one paired panel's cards coming while Home is open.
func (s *Server) followPeer(ctx context.Context, f *fleetState, pr store.Peer) {
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := s.streamPeer(ctx, f, pr)
		if ctx.Err() != nil {
			return
		}
		s.peerGone(ctx, pr, err)
		if time.Since(start) > time.Minute {
			backoff = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
		// Where it is now may have been learnt meanwhile (readPeer).
		if np, err := s.seenPeer(context.WithoutCancel(ctx), pr.Fingerprint); err == nil {
			pr = np
		}
	}
}

func (s *Server) streamPeer(ctx context.Context, f *fleetState, pr store.Peer) error {
	var resp *http.Response
	if pr.Via != "" {
		// Seen through another (1.177.0): itself, or through that one.
		r, _, err := s.seenOpen(ctx, f, pr, "/fleet/v1/cards", throughMaxHops, "")
		if err != nil {
			return err
		}
		resp = r
	} else {
		if pr.Address == "" {
			return errors.New("no address")
		}
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		conn, _, err := s.dialFleet(cctx, f, pr.Address, pr.Fingerprint)
		cancel()
		if err != nil {
			return err
		}
		resp, err = fleetStream(ctx, conn, "/fleet/v1/cards")
		if err != nil {
			return err
		}
	}
	defer resp.Body.Close()
	done := make(chan struct{})
	defer close(done)
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		// A line is a catalog and at most maxPeerCards cards of maxPeerCard.
		sc.Buffer(make([]byte, 64<<10), maxPeerCards*maxPeerCard+(256<<10))
		for sc.Scan() {
			select {
			case lines <- append([]byte(nil), sc.Bytes()...):
			case <-done:
				return
			}
		}
		readErr <- sc.Err()
	}()
	quiet := time.NewTimer(45 * time.Second)
	defer quiet.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-readErr:
			if err == nil {
				err = errors.New("the stream ended")
			}
			return err
		case <-quiet.C:
			return errors.New("no heartbeat")
		case b := <-lines:
			quiet.Reset(45 * time.Second)
			var l peerLine
			if json.Unmarshal(b, &l) != nil {
				continue
			}
			s.peerHeard(ctx, pr, l)
		}
	}
}

// fleetStream opens a streaming GET over a fleet connection.
func fleetStream(ctx context.Context, conn *tls.Conn, path string) (*http.Response, error) {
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
		ResponseHeaderTimeout: 10 * time.Second,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+fleet.ServerName+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, errors.New("the other panel answered " + resp.Status)
	}
	return resp, nil
}

/* following says whether pr is followed now, and its view (made if need
 * be). A line or an end that arrives after the panel stopped being
 * followed -- it was unpaired, or Home closed -- is not kept. The caller
 * holds the lock. */
func (p *peerHomeState) following(ctx context.Context, pr store.Peer) *peerView {
	if ctx.Err() != nil || p.followers[pr.Fingerprint] == nil {
		return nil
	}
	v := p.views[pr.Fingerprint]
	if v == nil {
		v = &peerView{short: pr.Fingerprint[:16], cards: map[string]json.RawMessage{}, state: "checking"}
		p.views[pr.Fingerprint] = v
	}
	v.name = cleanName(pr.Name)
	return v
}

// peerHeard takes a line from a paired panel and passes on what changed.
func (s *Server) peerHeard(ctx context.Context, pr store.Peer, l peerLine) {
	p := s.peerHome()
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.following(ctx, pr)
	if v == nil {
		return
	}
	v.heard = time.Now()
	wasOnline := v.state == "online"
	v.state = "online"
	out := map[string]json.RawMessage{}
	catalogChanged := false
	if l.Catalog != nil {
		var cat []homeEntry
		keep := map[string]bool{}
		for _, e := range *l.Catalog {
			// Trusted no further than its shape: another panel's word.
			if e.Type == cards.TypeChart || !peerKeyRE.MatchString(e.Key) ||
				auditCard(e.Perm) || len(cat) >= maxPeerCards {
				continue
			}
			cat = append(cat, e)
			keep[e.Key] = true
		}
		catalogChanged = catalogKeys(cat) != catalogKeys(v.catalog)
		v.catalog = cat
		// What it no longer offers is forgotten.
		for k := range v.cards {
			if !keep[k] {
				delete(v.cards, k)
			}
		}
	}
	known := map[string]string{}
	for _, e := range v.catalog {
		known[e.Key] = e.Type
	}
	for k, b := range l.Cards {
		typ, ok := known[k]
		var c cards.Card
		if !ok || len(b) > maxPeerCard || json.Unmarshal(b, &c) != nil || c.Type != typ || c.Validate() != nil {
			continue
		}
		c.Msg = cleanText(c.Msg, 120)
		c.Note = cleanText(c.Note, 60)
		/* Another panel's card is for looking (1.108.0): its buttons
		 * would act on that panel, and across panels requests are
		 * proposals, never actions. The page draws none either. */
		if c.List != nil {
			for i := range c.List.Rows {
				c.List.Rows[i].Actions = nil
			}
		}
		clean, _ := json.Marshal(c)
		if len(clean) > maxPeerCard || bytes.Equal(v.cards[k], clean) {
			continue
		}
		v.cards[k] = clean
		out[peerKey(v.short, k)] = clean
	}
	if sk, sb, changed := p.summaryLocked(v); changed || !wasOnline {
		out[sk] = sb
	}
	/* A card the page has not been offered yet tells it the catalog
	 * changed: it asks for Home again. */
	if catalogChanged {
		for _, e := range v.catalog {
			if b, ok := v.cards[e.Key]; ok {
				out[peerKey(v.short, e.Key)] = b
			}
		}
	}
	s.queuePeerLocked(v, out)
}

/* peerGone: the stream ended. Its cards stay, marked not reporting; its own
 * card says since when. */
func (s *Server) peerGone(ctx context.Context, pr store.Peer, err error) {
	p := s.peerHome()
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.following(ctx, pr)
	if v == nil {
		return
	}
	v.markStale()
	v.state = "gone"
	out := map[string]json.RawMessage{}
	for k, b := range v.cards {
		out[peerKey(v.short, k)] = b
	}
	if sk, sb, changed := p.summaryLocked(v); changed {
		out[sk] = sb
	}
	s.queuePeerLocked(v, out)
}

/* queuePeerLocked passes cards on, at most every peerCoalesce per panel:
 * a panel sending line after line is one event, not a flood into every
 * open page. The caller holds the lock. */
func (s *Server) queuePeerLocked(v *peerView, out map[string]json.RawMessage) {
	if len(out) == 0 {
		return
	}
	if v.pending == nil {
		v.pending = map[string]json.RawMessage{}
	}
	for k, b := range out {
		v.pending[k] = b
	}
	if v.timer != nil {
		return
	}
	v.timer = time.AfterFunc(peerCoalesce, func() {
		p := s.peerHome()
		p.mu.Lock()
		send := v.pending
		v.pending, v.timer = nil, nil
		p.mu.Unlock()
		s.publishPeer(send)
	})
}

func (s *Server) publishPeer(out map[string]json.RawMessage) {
	if len(out) == 0 {
		return
	}
	s.ensureChannel(s.home(), peerPerm)
	_ = s.cfg.Hub.Publish(homeChannel(peerPerm), "cards", map[string]any{"cards": out})
}

/* peerStatus is a paired panel's status line from its cards, as Home sums
 * its own: a problem for each that is bad. */
func peerStatus(v *peerView) FactStatus {
	st := FactStatus{Level: cards.LevelGood, Title: "Everything is working"}
	var keys []string
	for k := range v.cards {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var c cards.Card
		if json.Unmarshal(v.cards[k], &c) != nil || c.Level != cards.LevelBad {
			continue
		}
		msg := cleanText(c.Msg, 120)
		if msg == "" {
			msg = k
		}
		st.Problems = append(st.Problems, msg)
	}
	return withTitle(st)
}

func withTitle(st FactStatus) FactStatus {
	if len(st.Problems) > 8 {
		st.Problems = st.Problems[:8]
	}
	if n := len(st.Problems); n > 0 {
		st.Level = cards.LevelBad
		st.Title = "One thing needs attention"
		if n > 1 {
			st.Title = itoa(int64(n)) + " things need attention"
		}
	}
	return st
}

/* summaryCard is this panel's card for a paired one (decision 48): what it
 * says of itself while it answers; "checking" until it has; and when it
 * does not, a warning, which the status line leaves alone (decision 50). */
func summaryCard(name, state string, v *peerView, stored *FactStatus, lastSeen time.Time) cards.Card {
	c := cards.Card{Type: cards.TypeStatus, Level: cards.LevelGood, Status: &cards.Status{}}
	heard := lastSeen
	if v != nil && v.heard.After(heard) {
		heard = v.heard
	}
	switch state {
	case "gone":
		c.Level = cards.LevelWarn
		c.Status.Text = "Not answering"
		if !heard.IsZero() {
			c.Status.Detail = "Last heard " + heard.Local().Format("2 Jan 2006, 15:04")
		}
		c.Note = "not answering"
		return c
	case "checking":
		c.Status.Text = "Checking"
		if stored != nil {
			c.Status.Detail = "Last said: " + stored.Title
		}
		c.Note = "checking"
		return c
	}
	var st FactStatus
	if v != nil && len(v.cards) > 0 {
		st = peerStatus(v)
	} else if stored != nil {
		st = *stored
	} else {
		st = FactStatus{Level: cards.LevelGood, Title: "Everything is working"}
	}
	c.Status.Text = cleanText(st.Title, 80)
	if len(st.Problems) > 0 {
		c.Level = cards.LevelBad
		c.Status.Detail = strings.Join(st.Problems, " · ")
		c.Msg = name + ": " + st.Problems[0]
		if len(st.Problems) > 1 {
			c.Msg += " (and " + itoa(int64(len(st.Problems)-1)) + " more)"
		}
	}
	return c
}

// storedStatus is what a panel last said of itself, cleaned.
func storedStatus(pr store.Peer) *FactStatus {
	var fa Facts
	if pr.Facts == "" || json.Unmarshal([]byte(pr.Facts), &fa) != nil {
		return nil
	}
	st := FactStatus{Level: cards.LevelGood, Title: "Everything is working"}
	for _, p := range fa.Status.Problems {
		st.Problems = append(st.Problems, cleanText(p, 120))
	}
	st = withTitle(st)
	return &st
}

func (p *peerHomeState) summaryLocked(v *peerView) (string, json.RawMessage, bool) {
	c := summaryCard(v.name, v.state, v, nil, time.Time{})
	b, _ := json.Marshal(c)
	k := peerKey(v.short, "panel")
	if bytes.Equal(p.summaries[k], b) {
		return k, b, false
	}
	p.summaries[k] = b
	return k, b, true
}

/* peerCatalog is what Home is offered of the paired panels, and the newest
 * of each: a card for each panel, and each panel's own cards as last
 * heard. */
func (s *Server) peerCatalog(ctx context.Context) ([]homeEntry, map[string]json.RawMessage) {
	peers, err := s.seenPeers(ctx) // through another too (1.177.0)
	if err != nil || len(peers) == 0 {
		return nil, nil
	}
	p := s.peerHome()
	var entries []homeEntry
	cs := map[string]json.RawMessage{}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pr := range peers {
		v := p.views[pr.Fingerprint]
		short := pr.Fingerprint[:16]
		name := cleanName(pr.Name)
		entries = append(entries, homeEntry{Key: peerKey(short, "panel"), Module: "peer", Panel: name,
			Decl: cards.Decl{ID: "panel", Type: cards.TypeStatus, Title: name, Link: "panels",
				Default: true, Every: 60, Perm: peerPerm}})
		state := "checking"
		if v != nil {
			state = v.state
		}
		sc := summaryCard(name, state, v, storedStatus(pr), pr.LastSeen)
		b, _ := json.Marshal(sc)
		cs[peerKey(short, "panel")] = b
		if v == nil {
			continue
		}
		for _, e := range v.catalog {
			pe := homeEntry{Key: peerKey(short, e.Key), Module: "peer", Panel: name, Decl: e.Decl}
			pe.ID = e.ID
			pe.Title = name + " · " + cleanText(e.Title, 60)
			pe.Link, pe.Default, pe.When, pe.Perm, pe.Option = "", false, "", peerPerm, nil
			entries = append(entries, pe)
			if b, ok := v.cards[e.Key]; ok {
				cs[pe.Key] = b
			}
		}
	}
	return entries, cs
}

/* auditCard is a card read with the audit trail's permission, or Activity's
 * (its own since 1.171.0): neither is offered from another panel, whose
 * record names its own people (decision 49). */
func auditCard(perm string) bool {
	return strings.HasPrefix(perm, "core.audit") || perm == "core.activity.read"
}
