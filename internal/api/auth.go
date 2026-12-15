package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"panel/internal/httpx"
	"panel/internal/rbac"
	"panel/internal/store"
)

// authed wraps a handler with the three checks every authenticated route
// needs, in order: who are you, is this request forged, and may you do this.
//
// perm may be empty for routes that only require a valid session.
func (s *Server) authed(perm string, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, ok := s.resolveSession(w, r)
		if !ok {
			return
		}
		if !s.checkCSRF(w, r, ctx) {
			return
		}
		if perm != "" && !httpx.Grants(ctx).Can(perm) {
			s.denied(ctx, r, perm)
			httpx.FailHint(w, http.StatusForbidden, "forbidden",
				"Your account does not have permission for that.",
				"Required permission: "+perm)
			return
		}
		h(w, r.WithContext(ctx))
	})
}

/* authedAny is authed for a route more than one permission opens: the
 * people at home are the Accounts page's and the household's (1.171.0,
 * decision 304). A refusal names the first. */
func (s *Server) authedAny(perms []string, h http.HandlerFunc) http.Handler {
	// authed with no permission of its own: the session and CSRF checked there, as for every route.
	return s.authed("", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		g := httpx.Grants(ctx)
		for _, p := range perms {
			if g.Can(p) {
				h(w, r)
				return
			}
		}
		s.denied(ctx, r, perms[0])
		httpx.FailHint(w, http.StatusForbidden, "forbidden",
			"Your account does not have permission for that.",
			"Required permission: "+strings.Join(perms, " or "))
	})
}

// authedModule guards the proxied module namespace. The permission required is
// derived from the module id, so installing a module does not silently widen
// anyone's access: an admin still has to grant <id>.** to a role.
func (s *Server) authedModule() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Identify the caller before revealing anything about the module
		// inventory: status codes would otherwise let an anonymous client
		// enumerate which modules are installed.
		ctx, ok := s.resolveSession(w, r)
		if !ok {
			return
		}
		if !s.checkCSRF(w, r, ctx) {
			return
		}

		id := r.PathValue("id")
		// Paths under "_" carry core-to-module traffic, such as the event
		// stream the hub reads. A browser has no business reaching them.
		if strings.Contains(r.URL.Path, "/_") {
			httpx.Fail(w, http.StatusNotFound, "not_found", "No such endpoint.")
			return
		}
		mod, ok := s.cfg.Modules.Get(id)
		if !ok {
			httpx.Fail(w, http.StatusNotFound, "no_module", "No module named "+id+" is installed.")
			return
		}

		perm := id + ".access"
		if !httpx.Grants(ctx).Can(perm) {
			s.denied(ctx, r, perm)
			httpx.FailHint(w, http.StatusForbidden, "forbidden",
				"Your account does not have access to "+mod.Name+".",
				"Required permission: "+perm)
			return
		}
		/* Before availability: a disabled module's daemon is not running
		 * on purpose, and "not running" would send somebody looking for a
		 * fault (1.92.0). */
		if !mod.Enabled {
			httpx.Fail(w, http.StatusConflict, "module_not_enabled",
				mod.Name+" is disabled on this device.")
			return
		}
		/* Asked again before refusing: a module enabled a second ago is
		 * running before the next thirty-second recheck says so. */
		if !mod.Available && s.cfg.Modules.RecheckOne(id) {
			mod.Available = true
		}
		if !mod.Available {
			httpx.FailHint(w, http.StatusServiceUnavailable, "module_unavailable",
				mod.Name+" is installed but its daemon is not running.",
				"panel-masterd starts it; /var/log/panel/panel.log says why it is not running")
			return
		}

		proxy, ok := s.cfg.Modules.Proxy(id)
		if !ok {
			httpx.Fail(w, http.StatusNotFound, "no_module", "No module named "+id+" is installed.")
			return
		}

		// Tell the module who is calling. These headers were stripped from the
		// inbound request by StripActorHeaders, so they cannot be forged.
		u := httpx.User(ctx)
		r = r.WithContext(ctx)
		r.Header.Set("X-Panel-User", u.Username)
		r.Header.Set("X-Panel-User-Id", itoa(u.ID))
		r.Header.Set("X-Panel-Request-Id", httpx.RequestID(ctx))
		r.Header.Set("X-Panel-Grants", strings.Join(httpx.Grants(ctx).Grants(), " "))
		// So a module can answer questions about the person asking rather than
		// about itself -- the firewall needs to know whose access a candidate
		// ruleset would cut off.
		r.Header.Set("X-Panel-Remote", s.clientIP(r))

		/* A request that changes something is recorded here.
		 *
		 * The broker keeps its own append-only trail of the privileged verbs it
		 * ran, which is the authoritative record of what happened. But that file
		 * is not what the Audit page reads, so changing a firewall rule or a
		 * resolver setting left no trace anywhere a person would look -- the
		 * page showed sign-ins and broker pings and nothing that mattered.
		 *
		 * What is recorded here is the request: who asked for what, from where,
		 * and what they were told. That is a different fact from the verb the
		 * broker eventually ran, and both are worth having. */
		if !readOnlyMethod(r.Method) {
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			proxy.ServeHTTP(rec, r)

			/* The module says what it did.
			 *
			 * Whether a request changed anything is not something the core can
			 * tell from the method: a preview is a POST because it carries a
			 * body, and recording those fills the trail with things nobody did.
			 * So the module answers with X-Panel-Change -- "none" for a request
			 * that changed nothing, or a short description of what it did.
			 *
			 * The default is to record. A module that forgets the header leaves
			 * a vague entry in the trail, which is the right way round: a
			 * missing description is a nuisance, and a missing record of a
			 * change is the thing this page exists to prevent. */
			change := rec.Header().Get("X-Panel-Change")
			/* A change in a module whose changes wait to be confirmed: a
			 * client following core.pending asks again (1.130.2,
			 * pending.go). Any request that was taken, not one name: a
			 * commit starts from many of a module's endpoints. Not one
			 * refused, nor one that says it changed nothing (1.130.3). */
			if isPendingSubject(id) && rec.status < 400 && change != "none" {
				s.pendingChanged()
			}
			if change == "none" {
				return
			}

			result := store.ResultOK
			switch {
			case rec.status == http.StatusForbidden || rec.status == http.StatusUnauthorized:
				result = store.ResultDenied
			case rec.status >= 400:
				result = store.ResultError
			}
			detail := change
			if detail == "" {
				detail = r.Method + " " + itoa(int64(rec.status))
			}
			s.audit(ctx, store.AuditEntry{
				Actor:      u.Username,
				ActorID:    &u.ID,
				Action:     moduleAction(id, r.URL.Path),
				Target:     id,
				Result:     result,
				Detail:     detail,
				RemoteAddr: s.clientIP(r),
				RequestID:  httpx.RequestID(ctx),
			})
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// readOnlyMethod reports whether a request can be assumed not to change
// anything. Anything else is recorded, including methods nobody has used yet:
// a module that invents one should not thereby escape the trail.
func readOnlyMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

/* moduleAction names the request the way the broker names its verbs, so the two
 * trails read alike: /api/m/pf/model/commit becomes pf.model.commit. */
func moduleAction(id, path string) string {
	rest := path
	if i := strings.Index(rest, "/api/m/"+id); i >= 0 {
		rest = rest[i+len("/api/m/"+id):]
	}
	rest = strings.Trim(rest, "/")
	if rest == "" {
		return id + ".request"
	}
	parts := strings.Split(rest, "/")
	// A path segment that is an identifier rather than an endpoint name would
	// make every record unique and the trail unreadable, so only the first two
	// are used.
	if len(parts) > 2 {
		parts = parts[:2]
	}
	return id + "." + strings.Join(parts, ".")
}

// statusRecorder remembers the status a proxied response carried, so the trail
// can say whether the change was accepted.
type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.written {
		r.status = code
		r.written = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.written = true
	return r.ResponseWriter.Write(b)
}

// Flush keeps streaming responses working through the wrapper.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// resolveSession loads the principal from the session cookie.
func (s *Server) resolveSession(w http.ResponseWriter, r *http.Request) (context.Context, bool) {
	// Carried here by a panel sharing accounts (fleet_manage.go, 1.114.0).
	if v := vouchedOf(r); v != nil {
		return s.resolveVouched(w, r, v)
	}
	c, err := r.Cookie(s.cfg.CookieName)
	if err != nil || c.Value == "" {
		httpx.Fail(w, http.StatusUnauthorized, "no_session", "Sign in to continue.")
		return nil, false
	}
	sess, user, err := s.cfg.Store.LookupSession(r.Context(), c.Value)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.clearCookie(w)
			httpx.Fail(w, http.StatusUnauthorized, "no_session", "Your session has expired. Sign in again.")
			return nil, false
		}
		s.cfg.Logger.Printf("session lookup: %v", err)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not verify your session.")
		return nil, false
	}
	s.slideSession(w, r, sess, c.Value)
	/* From outside, through the relay, only a session a second factor
	 * proved (1.151.1, decision 244): one made at home without is asked
	 * to sign in again -- and kept, for home. Here, where every
	 * authenticated route passes, so none can forget. */
	if fromOutside(r) && !sess.SecondFactor {
		httpx.Fail(w, http.StatusUnauthorized, "second_factor_needed", secondFactorWords)
		return nil, false
	}
	grants, err := s.cfg.Store.GrantsOf(r.Context(), user.ID)
	if err != nil {
		s.cfg.Logger.Printf("grant resolution: %v", err)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not resolve your permissions.")
		return nil, false
	}
	/* An account still using a published password may do three things:
	 * say who it is, sign out, and choose a new password (1.92.2).
	 * Everything else -- every page, every module, the event stream -- is
	 * refused until it has. Here, where every authenticated route passes,
	 * rather than route by route, so a route added later cannot forget. */
	if user.MustChangePassword && !mayWhileChangingPassword(r) {
		httpx.FailHint(w, http.StatusForbidden, "password_change_required",
			"Choose a new password before doing anything else.",
			"This account still uses the password the panel ships with.")
		return nil, false
	}
	return httpx.WithPrincipal(r.Context(), user, sess, grants), true
}

// mayWhileChangingPassword is the whole of what such a session may reach.
func mayWhileChangingPassword(r *http.Request) bool {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/session", "DELETE /api/session", "POST /api/session/password":
		return true
	}
	return false
}

// checkCSRF enforces the double-submit token on anything that is not a safe
// method. SameSite=Strict already blocks the common case; this covers the rest.
func (s *Server) checkCSRF(w http.ResponseWriter, r *http.Request, ctx context.Context) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	// Checked by the panel that carried it, against its own session.
	if vouchedOf(r) != nil {
		return true
	}
	sess := httpx.Session(ctx)
	if sess == nil || !sess.CheckCSRF(r.Header.Get("X-CSRF-Token")) {
		httpx.FailHint(w, http.StatusForbidden, "csrf",
			"That request could not be verified.",
			"Reload the page and try again.")
		return false
	}
	return true
}

func (s *Server) denied(ctx context.Context, r *http.Request, perm string) {
	u := httpx.User(ctx)
	name, id := "-", int64(0)
	if u != nil {
		name, id = u.Username, u.ID
	}
	s.audit(ctx, store.AuditEntry{
		Actor:      name,
		ActorID:    &id,
		Action:     "core.access.denied",
		Target:     perm,
		Result:     store.ResultDenied,
		Detail:     r.Method + " " + r.URL.Path,
		RemoteAddr: s.clientIP(r),
		RequestID:  httpx.RequestID(ctx),
	})
}

// audit records an entry, logging rather than propagating a storage failure:
// a caller must never be able to suppress its own audit record by arranging
// for the write to fail.
func (s *Server) audit(ctx context.Context, e store.AuditEntry) {
	if e.TS.IsZero() {
		e.TS = time.Now()
	}
	// "robin, via raspberrypi" (decision 92).
	if v, ok := ctx.Value(vouchedKey{}).(*vouched); ok && (e.RemoteAddr == v.addr || e.RemoteAddr == "") {
		e.RemoteAddr = "via " + v.via + " (" + v.addr + ")"
	}
	if id, err := s.cfg.Store.AuditID(context.WithoutCancel(ctx), e); err != nil {
		s.cfg.Logger.Printf("AUDIT WRITE FAILED action=%s actor=%s: %v", e.Action, e.Actor, err)
	} else {
		e.ID = id // the Activity card's line opens it (1.120.0)
	}
	// Anyone holding core.audit.read sees the record appear immediately.
	// Publication failure is not worth a log line on every write: the durable
	// copy is already in the database.
	_ = s.cfg.Hub.Publish("core.audit", "entry", e)
	// Home's Recent changes at once, and the Activity card's line if the
	// record is one it shows (1.100.0).
	s.nudgeHome("core/changes")
	if m, ok := auditMoment(e); ok {
		s.addMoment(ctx, m)
	}
}

// clientIP attributes a request to an address, believing X-Forwarded-For only
// when the immediate peer is a configured trusted_proxy.
func (s *Server) clientIP(r *http.Request) string {
	/* The address the carrying panel reaches this one from: what the
	 * broker's checks against cutting off the person making a change must
	 * keep reachable (review, 1.114.0: "via ..." here parsed as no address,
	 * and those checks let a change through that cut the link). The audit
	 * trail adds "via <panel>" itself (audit). */
	if v := vouchedOf(r); v != nil {
		return v.addr
	}
	return s.cfg.Proxies.ClientIP(r)
}

func grantsOrEmpty(g *rbac.Set) []string {
	if g == nil {
		return []string{}
	}
	return g.Grants()
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

/* SessionMaxAge is the most a session lasts, however much it is used
 * (1.177.0, decision 339): then its owner signs in again. */
const SessionMaxAge = 30 * 24 * time.Hour

/* slideSession keeps a session in use going (1.177.0, decisions 339-341):
 * it ends SessionTTL after it was last used, not after it was made, and
 * never later than SessionMaxAge after it was made -- at home and from
 * outside alike. Used is any request it makes, an open page's own asking
 * included. Moved at most once a minute, and the browser's cookie with it,
 * so the cookie does not run out first. */
func (s *Server) slideSession(w http.ResponseWriter, r *http.Request, sess *store.Session, token string) {
	want := time.Now().Add(s.cfg.SessionTTL)
	if limit := sess.CreatedAt.Add(SessionMaxAge); want.After(limit) {
		want = limit
	}
	if !want.After(sess.ExpiresAt.Add(time.Minute)) {
		return
	}
	if err := s.cfg.Store.ExtendSession(r.Context(), sess.TokenFP, want); err != nil {
		return
	}
	sess.ExpiresAt = want
	if sess.PhoneID == 0 {
		sess.Token = token
		s.setSessionCookie(w, sess)
		sess.Token = ""
	}
}
