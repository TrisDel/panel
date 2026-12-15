package api

import (
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"panel/internal/httpx"
	"panel/internal/qr"
	"panel/internal/secret"
	"panel/internal/store"
)

/* A second factor, set up from the page (1.152.0; design/appliances.md,
 * decisions 245-247). Until now only `panelctl user totp` set one up, and
 * from outside one is needed (decision 244).
 *
 * Each person sets up their own (245): the key is made here, shown once as
 * a QR code and as text, and kept only when a code from it is typed back
 * -- so a key nobody's authenticator holds is never kept. An administrator
 * may remove someone's, for a lost phone (246), and never sees or sets it.
 * Nobody is made to have one; from outside it is needed (247, 244). */

// totpSetupFor is how long a key shown may be confirmed.
const totpSetupFor = 10 * time.Minute

type totpPending struct {
	secret string
	until  time.Time
}

type totpSetups struct {
	mu sync.Mutex
	m  map[int64]totpPending
}

func (t *totpSetups) put(id int64, p totpPending) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[int64]totpPending{}
	}
	t.m[id] = p
}

func (t *totpSetups) get(id int64) (totpPending, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p, ok := t.m[id]
	return p, ok
}

func (t *totpSetups) drop(id int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, id)
}

/* totpIssuer is what an authenticator lists the account under: the panel's
 * name (Its name) if it has one, else the machine's. */
func (s *Server) totpIssuer() string {
	if rs := s.relayReady(); rs != nil && rs.opt.Name != nil {
		if n := rs.opt.Name(); n != "" {
			return n
		}
	}
	if h, _ := os.Hostname(); h != "" {
		return h
	}
	return "panel"
}

// groupKey is a key as a person types it: in fours.
func groupKey(k string) string {
	var parts []string
	for len(k) > 4 {
		parts = append(parts, k[:4])
		k = k[4:]
	}
	return strings.Join(append(parts, k), " ")
}

// handleTOTPBegin makes a key for the account signed in, to be confirmed.
func (s *Server) handleTOTPBegin(w http.ResponseWriter, r *http.Request) {
	u := httpx.User(r.Context())
	if u.TOTPEnabled {
		httpx.Fail(w, http.StatusConflict, "already", "This account has a second factor already.")
		return
	}
	key, err := secret.NewTOTPSecret()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "A key could not be made.")
		return
	}
	issuer := s.totpIssuer()
	uri := secret.TOTPURI(issuer, u.Username, key)
	code, err := qr.Encode(uri)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Its QR code could not be made.")
		return
	}
	s.totpSetups.put(u.ID, totpPending{secret: key, until: time.Now().Add(totpSetupFor)})
	httpx.JSON(w, http.StatusOK, map[string]any{"key": groupKey(key), "uri": uri, "qr": code.Rows(),
		"issuer": issuer, "account": u.Username})
}

/* handleTOTPConfirm keeps the key shown once a code from it is typed back.
 * The session it is done in has now been proved by it. */
func (s *Server) handleTOTPConfirm(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	var req struct {
		Code string `json:"code"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	p, ok := s.totpSetups.get(u.ID)
	if !ok || time.Now().After(p.until) {
		httpx.Fail(w, http.StatusConflict, "expired", "That key is no longer waiting; start again.")
		return
	}
	step, ok := secret.CheckTOTPStep(p.secret, req.Code, time.Now())
	if !ok {
		httpx.Fail(w, http.StatusBadRequest, "totp_invalid", "That code is not right. Try the next one your authenticator shows.")
		return
	}
	if err := s.cfg.Store.EnrolTOTP(ctx, u.ID, p.secret); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "It could not be kept.")
		return
	}
	// The code that confirmed it is used: not good for signing in after (decision 249).
	s.cfg.Store.NoteTOTPStep(ctx, u.ID, step)
	s.totpSetups.drop(u.ID)
	if sess := httpx.Session(ctx); sess != nil {
		s.cfg.Store.MarkSecondFactor(ctx, sess)
	}
	s.auditAdmin(r, "core.user.totp", u.Username, store.ResultOK, "set up a second factor")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTOTPRemoveOwn takes the account's own away, with a code from it.
func (s *Server) handleTOTPRemoveOwn(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	var req struct {
		Code string `json:"code"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if !u.TOTPEnabled {
		httpx.Fail(w, http.StatusConflict, "none", "This account has no second factor.")
		return
	}
	if !s.cfg.Store.CheckUserTOTP(ctx, u.ID, req.Code) {
		httpx.Fail(w, http.StatusBadRequest, "totp_invalid", "That code is not right. Without the phone, an administrator can remove it.")
		return
	}
	if err := s.cfg.Store.RemoveTOTP(ctx, u.ID); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "It could not be removed.")
		return
	}
	s.auditAdmin(r, "core.user.totp", u.Username, store.ResultOK, "removed their second factor")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTOTPRemove is an administrator's: someone's, for a lost phone (decision 246).
func (s *Server) handleTOTPRemove(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	target, err := s.cfg.Store.GetUser(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	if !target.TOTPEnabled {
		httpx.Fail(w, http.StatusConflict, "none", target.Username+" has no second factor.")
		return
	}
	if err := s.cfg.Store.RemoveTOTP(r.Context(), id); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "It could not be removed.")
		return
	}
	s.auditAdmin(r, "core.user.totp", target.Username, store.ResultOK, "second factor removed by an administrator")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}
