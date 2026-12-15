package api

import (
	"errors"
	"net"
	"net/http"
	"strconv"

	"panel/internal/httpx"
	"panel/internal/selfcert"
	"panel/internal/store"
)

/* Phones (1.130.0; design/appliances.md, decisions 169-174).
 *
 * # PAIRING
 *
 * The app signs in as a browser does, with "device": {"name": ...} added.
 * The answer is the browser's, plus "phone": {id, name, token}: the token
 * once, kept by the app in its keychain. Signing in pairs the phone; the
 * password (and the second factor, if the account has one) is all it asks.
 *
 * # A SESSION FROM THE TOKEN
 *
 * POST /api/session/device {"token"} answers as signing in does: the
 * cookie, the CSRF token, who you are. The session is an ordinary one, for
 * session_ttl, so everything past the door is as it is for a browser --
 * and the panel's own pages, opened in the app, share it. The app asks for
 * another when one runs out. The second factor is not asked again: the
 * token is what was given for passing it.
 *
 * # THE LIST
 *
 * GET /api/phones: one's own phones; every account's to somebody who may
 * read the Panels page, where they are listed. DELETE /api/phones/{id}:
 * one's own, or anybody's with core.fleet.pair, the permission that
 * revokes a paired panel. Revoking ends the phone's sessions at once.
 */

type phoneRequest struct {
	Name string `json:"name"`
}

type phoneSessionRequest struct {
	Token string `json:"token"`
}

/* phoneAddresses are the addresses this panel has, for the app to try when
 * the one it used last does not answer: the LAN's, the tunnel's, any
 * other. Not names: the app pins the certificate, so it needs no name the
 * certificate covers, and a name is one more thing to resolve away from
 * home. Read now, not when the certificate was made: a tunnel that came up
 * since has an address the certificate does not list. */
func phoneAddresses() []string {
	out := []string{}
	for _, h := range selfcert.LocalHosts() {
		ip := net.ParseIP(h)
		if ip == nil || ip.IsLoopback() {
			continue
		}
		out = append(out, h)
	}
	return out
}

// phoneRow is how a phone is shown: never its token.
func phoneRow(p store.Phone, current int64) map[string]any {
	return map[string]any{
		"id": p.ID, "name": p.Name, "username": p.Username,
		"created_at": p.CreatedAt.UTC(), "last_seen": p.LastSeen.UTC(), "last_addr": p.LastAddr,
		"this": current != 0 && p.ID == current,
	}
}

func (s *Server) handlePhoneSession(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	// The sign-in's limit, shared with it: a token is guessed no faster
	// than a password.
	if !s.logins.allow(ip) {
		s.audit(r.Context(), store.AuditEntry{
			Action: "core.session.login", Result: store.ResultDenied,
			Detail: "phone: rate limited", RemoteAddr: ip, RequestID: httpx.RequestID(r.Context()),
		})
		httpx.FailHint(w, http.StatusTooManyRequests, "rate_limited",
			"Too many sign-in attempts from this address.",
			"Wait a minute before trying again.")
		return
	}
	var req phoneSessionRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	p, user, err := s.cfg.Store.PhoneByToken(ctx, req.Token)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.cfg.Logger.Printf("phone lookup: %v", err)
			httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not check this phone.")
			return
		}
		s.audit(ctx, store.AuditEntry{
			Action: "core.session.login", Result: store.ResultDenied,
			Detail: "phone: not paired", RemoteAddr: ip, RequestID: httpx.RequestID(ctx),
		})
		// From outside, a token guessed counts as a sign-in failed (decision 250).
		if fromOutside(r) {
			s.relayFailed(ip)
		}
		/* One answer for a token never given, one revoked, and one whose
		 * account is disabled: the app's next step is the same for all
		 * three, and telling them apart would tell a guesser which. */
		httpx.FailHint(w, http.StatusUnauthorized, "phone_not_paired",
			"This phone is no longer paired with this panel.",
			"Sign in again to pair it.")
		return
	}
	/* From outside, a phone paired by a sign-in a second factor proved
	 * (1.151.1, decision 244); one paired without is asked to sign in
	 * again, with one. */
	if fromOutside(r) && !p.SecondFactor {
		s.audit(ctx, store.AuditEntry{
			Actor: user.Username, ActorID: &user.ID,
			Action: "core.session.login", Result: store.ResultDenied,
			Detail: "phone: " + p.Name + ", from outside, paired without a second factor", RemoteAddr: ip, RequestID: httpx.RequestID(ctx),
		})
		httpx.Fail(w, http.StatusForbidden, "second_factor_needed", secondFactorWords)
		return
	}
	sess, err := s.cfg.Store.CreatePhoneSession(ctx, user.ID, p.ID, s.cfg.SessionTTL,
		ip, truncate(r.UserAgent(), 200))
	if err != nil {
		s.cfg.Logger.Printf("create phone session: %v", err)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not start a session.")
		return
	}
	if p.SecondFactor {
		s.cfg.Store.MarkSecondFactor(ctx, sess)
	}
	s.cfg.Store.NotePhoneSeen(ctx, p.ID, ip)
	s.setSessionCookie(w, sess)
	s.audit(ctx, store.AuditEntry{
		Actor: user.Username, ActorID: &user.ID,
		Action: "core.session.login", Result: store.ResultOK,
		Detail: "phone: " + p.Name, RemoteAddr: ip, RequestID: httpx.RequestID(ctx),
	})
	grants, _ := s.cfg.Store.GrantsOf(ctx, user.ID)
	httpx.JSON(w, http.StatusOK, map[string]any{
		"user":       user,
		"grants":     grantsOrEmpty(grants),
		"csrf":       sess.CSRF,
		"expires_at": sess.ExpiresAt,
		"server":     s.serverInfo(),
		"phone":      map[string]any{"id": p.ID, "name": p.Name},
		"addresses":  phoneAddresses(),
	})
}

func (s *Server) handlePhones(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var of int64 // everybody's
	if !httpx.Grants(ctx).Can("core.fleet.read") {
		of = httpx.User(ctx).ID
	}
	phones, err := s.cfg.Store.Phones(ctx, of)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "phones_failed", "The phones could not be read.")
		return
	}
	current := httpx.Session(ctx).PhoneID
	rows := make([]map[string]any, 0, len(phones))
	for _, p := range phones {
		rows = append(rows, phoneRow(p, current))
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"phones": rows})
}

func (s *Server) handlePhoneRevoke(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.Fail(w, http.StatusBadRequest, "bad_id", "That is not a valid phone id.")
		return
	}
	u := httpx.User(ctx)
	p, err := s.cfg.Store.Phone(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such phone.")
		return
	}
	if err != nil {
		s.cfg.Logger.Printf("phone %d: %v", id, err)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "The phone could not be read.")
		return
	}
	if p.UserID != u.ID && !httpx.Grants(ctx).Can("core.fleet.pair") {
		s.denied(ctx, r, "core.fleet.pair")
		httpx.FailHint(w, http.StatusForbidden, "forbidden",
			"Your account may revoke only its own phones.",
			"Required permission: core.fleet.pair")
		return
	}
	if err := s.cfg.Store.DeletePhone(ctx, id); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "revoke_failed", "The phone could not be revoked.")
		return
	}
	s.audit(ctx, store.AuditEntry{
		Actor: u.Username, ActorID: &u.ID,
		Action: "core.phone.revoke", Target: p.Username, Result: store.ResultOK,
		Detail: "revoked " + p.Name, RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(ctx),
	})
	s.phonesChanged()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// phonesChanged has an open Panels page read its lists again.
func (s *Server) phonesChanged() {
	_ = s.cfg.Hub.Publish(fleetChannel, "changed", map[string]any{})
}
