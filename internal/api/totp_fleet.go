package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"panel/internal/store"
)

/* Two-factor across the fleet (1.177.0; design/appliances.md, decisions
 * 337-338; the store's side is internal/store/totp_fleet.go).
 *
 * A code used at a sign-in here, or a wrong one given, is news for every
 * panel this one shares accounts with -- and, as the accounts reach
 * through them (decision 86), for those they share with in turn. Each
 * piece of news has an id; a panel takes it once, and passes it on to
 * those it shares with but the one it came from.
 *
 * At once, not at the next exchange of accounts: a code seen over a
 * shoulder and typed on another panel is typed within its 30 seconds.
 * A panel not answering misses it; the code is spent by then anyway. */

// totpNewsKept is how many ids of news taken are remembered.
const totpNewsKept = 512

type totpNews struct {
	mu    sync.Mutex
	seen  map[string]time.Time
	again int // news told again, already taken: for the tests
}

// first says whether the news with id is new, and remembers it.
func (t *totpNews) first(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = map[string]time.Time{}
	}
	if _, ok := t.seen[id]; ok {
		t.again++
		return false
	}
	if len(t.seen) >= totpNewsKept {
		// The oldest half goes: news is minutes old at most.
		cut := time.Now().Add(-10 * time.Minute)
		for k, at := range t.seen {
			if at.Before(cut) || len(t.seen) >= totpNewsKept {
				delete(t.seen, k)
			}
		}
	}
	t.seen[id] = time.Now()
	return true
}

type totpWire struct {
	ID    string          `json:"id"`
	Event store.TOTPEvent `json:"event"`
}

// startTOTPNews has the store tell this panel of codes, to pass them on.
func (s *Server) startTOTPNews(ctx context.Context, f *fleetState) {
	s.cfg.Store.OnTOTP(func(e store.TOTPEvent) {
		var b [12]byte
		rand.Read(b[:])
		w := totpWire{ID: hex.EncodeToString(b[:]), Event: e}
		s.totpNews.first(w.ID)
		go s.passTOTP(context.WithoutCancel(ctx), f, w, "")
	})
}

// passTOTP tells every panel sharing accounts with this one but from.
func (s *Server) passTOTP(ctx context.Context, f *fleetState, w totpWire, from string) {
	peers, err := s.cfg.Store.Peers(ctx)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, p := range peers {
		if p.Share != "accounts" || p.Fingerprint == from {
			continue
		}
		wg.Add(1)
		go func(p store.Peer) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := s.askPeer(cctx, f, p, http.MethodPost, "/fleet/v1/totp", w, nil); err != nil {
				s.cfg.Logger.Printf("fleet: %s was not told of a two-factor code: %v", p.Name, err)
			}
		}(p)
	}
	wg.Wait()
}

/* handleFleetTOTP is POST /fleet/v1/totp: a panel sharing accounts with
 * this one says a code was used there, or a wrong one given. */
func (s *Server) handleFleetTOTP(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	if p.Share != "accounts" {
		writeFleetErr(w, http.StatusForbidden, "not_sharing", "This panel does not share accounts with that one.")
		return
	}
	var in totpWire
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.ID) != 24 || !store.ValidUsername(in.Event.Username) {
		writeFleetErr(w, http.StatusBadRequest, "bad_request", "That is not news of a code.")
		return
	}
	// A step is a time: one not within a day of now is not a code's.
	if st := in.Event.Step; st != 0 && (st*30 < time.Now().Add(-24*time.Hour).Unix() || st*30 > time.Now().Add(24*time.Hour).Unix()) {
		writeFleetErr(w, http.StatusBadRequest, "bad_step", "That is not a code's time.")
		return
	}
	if !s.totpNews.first(in.ID) {
		writeJSONOK(w, map[string]any{"ok": true, "had": true})
		return
	}
	e := in.Event
	e.At = time.Now()
	if s.cfg.Store.TOTPElsewhere(r.Context(), e) && e.Wrong {
		where := "at home"
		if e.Outside {
			where = "from outside"
		}
		s.audit(r.Context(), store.AuditEntry{Actor: e.Username, Action: "core.session.login",
			Result: store.ResultDenied, Detail: "a wrong two-factor code on " + p.Name + ", " + where + "; counted here too"})
	}
	if f := s.fleetReady(); f != nil {
		go s.passTOTP(context.WithoutCancel(r.Context()), f, in, p.Fingerprint)
	}
	writeJSONOK(w, map[string]any{"ok": true})
}
