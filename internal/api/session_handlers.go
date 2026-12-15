package api

import (
	"context"
	"errors"
	"net/http"
	"panel/internal/houseclock"
	"time"

	"panel/internal/httpx"
	"panel/internal/store"
)

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	TOTP     string `json:"totp,omitempty"`
	// Device pairs the phone signing in (1.130.0, phones.go).
	Device *phoneRequest `json:"device,omitempty"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if !s.logins.allow(ip) {
		s.audit(r.Context(), store.AuditEntry{
			Action: "core.session.login", Result: store.ResultDenied,
			Detail: "rate limited", RemoteAddr: ip, RequestID: httpx.RequestID(r.Context()),
		})
		httpx.FailHint(w, http.StatusTooManyRequests, "rate_limited",
			"Too many sign-in attempts from this address.",
			"Wait a minute before trying again.")
		return
	}

	var req loginRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}

	outside := fromOutside(r)
	user, err := s.cfg.Store.AuthenticateFrom(r.Context(), req.Username, req.Password, req.TOTP, outside)
	if err != nil {
		s.auditLoginFailure(r, req.Username, err)
		// From outside, a failure counts towards blocking its address at the relay (decision 250).
		if outside && !errors.Is(err, store.ErrTOTPRequired) {
			s.relayFailed(ip)
		}

		switch {
		case errors.Is(err, store.ErrTOTPRequired):
			httpx.Fail(w, http.StatusUnauthorized, "totp_required", "Enter the code from your authenticator.")
		case errors.Is(err, store.ErrTOTPInvalid):
			httpx.Fail(w, http.StatusUnauthorized, "totp_invalid", "That code is not right. Try the next one.")
		case errors.Is(err, store.ErrTOTPUsed):
			httpx.Fail(w, http.StatusUnauthorized, "totp_used", "That code has been used already. Wait for the next one your authenticator shows.")
		case errors.Is(err, store.ErrAccountLocked) && outside:
			httpx.FailHint(w, http.StatusUnauthorized, "locked",
				"From outside, this account is locked for a while after repeated failed sign-ins.",
				"At home it signs in as usual; from outside, try again in a quarter of an hour.")
		case errors.Is(err, store.ErrAccountLocked):
			httpx.FailHint(w, http.StatusUnauthorized, "locked",
				"This account is locked after repeated failed sign-ins.",
				"It unlocks automatically, or an admin can reset the password.")
		default:
			// Disabled and wrong-password are reported identically so the form
			// cannot be used to enumerate accounts.
			httpx.Fail(w, http.StatusUnauthorized, "bad_credentials", "That username and password do not match.")
		}
		return
	}

	/* From outside, through the relay, only an account with a second
	 * factor (1.151.1, decision 244) -- said once the password is right,
	 * so it tells a guesser nothing about which accounts have one. */
	if fromOutside(r) && !user.TOTPEnabled {
		s.audit(r.Context(), store.AuditEntry{
			Actor: user.Username, ActorID: &user.ID,
			Action: "core.session.login", Result: store.ResultDenied,
			Detail: "from outside, without a second factor", RemoteAddr: ip, RequestID: httpx.RequestID(r.Context()),
		})
		httpx.Fail(w, http.StatusForbidden, "second_factor_needed", secondFactorWords)
		return
	}

	/* A phone signing in is paired by it (1.130.0, phones.go): its token
	 * first, so the session is made for it and ends when it is revoked. */
	var (
		phone      *store.Phone
		phoneToken string
	)
	if req.Device != nil {
		phone, phoneToken, err = s.cfg.Store.CreatePhone(r.Context(), user.ID, req.Device.Name, ip)
		if errors.Is(err, store.ErrAccountOff) {
			// Disabled since the password was checked (1.130.3).
			httpx.Fail(w, http.StatusUnauthorized, "bad_credentials", "That username and password do not match.")
			return
		}
		if errors.Is(err, store.ErrTooManyPhones) {
			httpx.FailHint(w, http.StatusConflict, "too_many_phones",
				"This account has as many phones as it may.",
				"Revoke one on the Panels page, then sign in again.")
			return
		}
		if err != nil {
			s.cfg.Logger.Printf("pair phone: %v", err)
			httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not pair this phone.")
			return
		}
	}
	var phoneID int64
	if phone != nil {
		phoneID = phone.ID
		// Authenticate asked for it, if the account has one (1.151.1).
		if user.TOTPEnabled {
			s.cfg.Store.MarkPhoneSecondFactor(r.Context(), phone)
		}
	}
	sess, err := s.cfg.Store.CreatePhoneSession(r.Context(), user.ID, phoneID, s.cfg.SessionTTL,
		ip, truncate(r.UserAgent(), 200))
	if err != nil {
		s.cfg.Logger.Printf("create session: %v", err)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not start a session.")
		return
	}
	if user.TOTPEnabled {
		s.cfg.Store.MarkSecondFactor(r.Context(), sess)
	}
	s.setSessionCookie(w, sess)

	s.audit(r.Context(), store.AuditEntry{
		Actor: user.Username, ActorID: &user.ID,
		Action: "core.session.login", Result: store.ResultOK,
		RemoteAddr: ip, RequestID: httpx.RequestID(r.Context()),
	})
	/* The Linux password for sudo, if it has never been set: an account
	 * made before 1.93.0, made by panelctl, or taken over. Only until it
	 * is set once; afterwards a change of password carries it. In the
	 * background, so signing in never waits on chpasswd. */
	go s.sshPassword(context.Background(), *user, req.Password, true)

	grants, _ := s.cfg.Store.GrantsOf(r.Context(), user.ID)
	out := map[string]any{
		"user":       user,
		"grants":     grantsOrEmpty(grants),
		"csrf":       sess.CSRF,
		"expires_at": sess.ExpiresAt,
		"server":     s.serverInfo(),
	}
	if phone != nil {
		s.audit(r.Context(), store.AuditEntry{
			Actor: user.Username, ActorID: &user.ID,
			Action: "core.phone.pair", Target: user.Username, Result: store.ResultOK,
			Detail: "paired " + phone.Name, RemoteAddr: ip, RequestID: httpx.RequestID(r.Context()),
		})
		s.phonesChanged()
		// The token, this once: only its fingerprint is kept.
		out["phone"] = map[string]any{"id": phone.ID, "name": phone.Name, "token": phoneToken}
		out["addresses"] = phoneAddresses()
	}
	httpx.JSON(w, http.StatusOK, out)
}

// setSessionCookie hands a browser -- or a phone -- its session.
func (s *Server) setSessionCookie(w http.ResponseWriter, sess *store.Session) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.CookieName,
		Value:    sess.Token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteStrictMode,
		Expires:  sess.ExpiresAt,
	})
}

func (s *Server) auditLoginFailure(r *http.Request, username string, cause error) {
	detail := "bad credentials"
	switch {
	case errors.Is(cause, store.ErrAccountOff):
		detail = "account disabled"
	case errors.Is(cause, store.ErrAccountLocked):
		detail = "account locked"
	case errors.Is(cause, store.ErrTOTPRequired):
		detail = "second factor not supplied"
	case errors.Is(cause, store.ErrTOTPInvalid):
		detail = "second factor incorrect"
	case errors.Is(cause, store.ErrTOTPUsed):
		detail = "second factor code used again"
	}
	s.audit(r.Context(), store.AuditEntry{
		Actor:      truncate(username, 64),
		Action:     "core.session.login",
		Result:     store.ResultDenied,
		Detail:     detail,
		RemoteAddr: s.clientIP(r),
		RequestID:  httpx.RequestID(r.Context()),
	})
}

func (s *Server) handleWhoami(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess := httpx.Session(ctx)
	httpx.JSON(w, http.StatusOK, map[string]any{
		"user":       httpx.User(ctx),
		"grants":     grantsOrEmpty(httpx.Grants(ctx)),
		"csrf":       sess.CSRF,
		"expires_at": sess.ExpiresAt,
		"server":     s.serverInfo(),
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	if c, err := r.Cookie(s.cfg.CookieName); err == nil {
		_ = s.cfg.Store.DeleteSession(ctx, c.Value)
	}
	s.clearCookie(w)
	s.audit(ctx, store.AuditEntry{
		Actor: u.Username, ActorID: &u.ID,
		Action: "core.session.logout", Result: store.ResultOK,
		RemoteAddr: s.clientIP(r),
		RequestID:  httpx.RequestID(ctx),
	})
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

type changePasswordRequest struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

func (s *Server) handleChangeOwnPassword(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)

	var req changePasswordRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if _, err := s.cfg.Store.Authenticate(ctx, u.Username, req.Current, ""); err != nil {
		// A TOTP-enrolled user still authenticates here on password alone,
		// because the second factor was already proven for this session.
		if !errors.Is(err, store.ErrTOTPRequired) {
			httpx.Fail(w, http.StatusForbidden, "bad_credentials", "Your current password is not right.")
			return
		}
	}
	/* A new password has to be new (1.92.2). For an account made to
	 * change the published one, "changing" it to itself would clear the
	 * flag and leave the door as open as before. */
	if req.New == req.Current || req.New == store.PublishedPassword {
		httpx.Fail(w, http.StatusBadRequest, "same_password",
			"Choose a password other than the current one and the one the panel ships with.")
		return
	}
	if err := s.cfg.Store.SetPassword(ctx, u.ID, req.New); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "weak_password",
			"That password was not accepted: "+err.Error())
		return
	}
	s.audit(ctx, store.AuditEntry{
		Actor: u.Username, ActorID: &u.ID,
		Action: "core.user.password", Target: u.Username, Result: store.ResultOK,
		Detail: "changed own password", RemoteAddr: s.clientIP(r),
		RequestID: httpx.RequestID(ctx),
	})
	if nu, err := s.cfg.Store.GetUser(ctx, u.ID); err == nil {
		s.sshPassword(context.Background(), *nu, req.New, false)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// serverInfo is returned by both signing in and asking who you are. Building
// it in one place is what stops the two from drifting: when only the second
// carried it, the version and uptime were blank until the page was reloaded.
func (s *Server) serverInfo() map[string]any {
	return map[string]any{
		"version": s.cfg.Version,
		"uptime":  int64(time.Since(s.started).Seconds()),
		"dev":     s.cfg.DevMode,
		/* The house's time zone (1.207.0): every time the pages show is
		 * said in it, not the browser's -- from abroad, Activity's 15:18
		 * sat beside an outage "17:16 to 17:18". */
		"zone": houseclock.Name(),
	}
}

func (s *Server) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
