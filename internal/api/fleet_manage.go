package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	pathpkg "path"
	"slices"
	"strings"
	"sync"
	"time"

	"panel/internal/httpx"
	"panel/internal/store"
)

/* Managing another panel through this one (1.114.0; design/appliances.md,
 * decisions 89-92).
 *
 * # THE WAY THROUGH
 *
 * The browser talks only to the panel it is signed in to (A). Its pages
 * for another panel (B) ask A at /peer/<B's fingerprint>/api/... and
 * /peer/<fp>/modules/...; A checks the session and its CSRF token as for
 * any request of its own, and carries the request over the paired link to
 * B's /fleet/v1/proxy/..., saying whose it is (X-Panel-As).
 *
 * # WHAT B BELIEVES
 *
 * B takes A's word for who is asking only from a panel it shares accounts
 * with (decision 89) -- the same trust by which A could already make that
 * account on B -- and only for an account B has and that is not disabled.
 * The request then runs as that account on B, with B's own roles for it
 * (decision 92): nothing A holds is carried, only the name. B's audit trail
 * gives the address as "via <A>". Not answered for such a request: signing
 * in or out on B (A's session is the session), and going on through B to
 * a third panel.
 */

// FeatureManage is what a panel that can be managed through another says
// in its facts (1.114.1).
const FeatureManage = "manage"

/* headerAs names the account A vouches for. Not X-Panel-*: those are
 * stripped from every request as it arrives (httpx.StripActorHeaders), and
 * this one is read only on a pinned fleet connection, from a panel sharing
 * accounts; A sets it itself, over whatever a browser sent. */
const headerAs = "X-Fleet-As"

type vouchedKey struct{}

// vouched is a request another panel carried here, for an account of ours.
type vouched struct {
	user *store.User
	via  string // the panel it came through, by name
	fp   string // and its fingerprint
	addr string // and its address
}

func vouchedOf(r *http.Request) *vouched {
	v, _ := r.Context().Value(vouchedKey{}).(*vouched)
	return v
}

/* resolveVouched is resolveSession for a request another panel carried:
 * the account it named, with this panel's grants for it. */
func (s *Server) resolveVouched(w http.ResponseWriter, r *http.Request, v *vouched) (context.Context, bool) {
	grants, err := s.cfg.Store.GrantsOf(r.Context(), v.user.ID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not resolve your permissions.")
		return nil, false
	}
	if v.user.MustChangePassword && !mayWhileChangingPassword(r) {
		httpx.FailHint(w, http.StatusForbidden, "password_change_required",
			"Choose a new password before doing anything else.",
			"This account still uses the password the panel ships with.")
		return nil, false
	}
	// A session of its own for the request's length: what the handlers
	// that name one (the broker's actor, the page's "who am I") read.
	sess := &store.Session{TokenFP: "via-" + v.fp, UserID: v.user.ID,
		CreatedAt: time.Now(), LastSeen: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
		RemoteAddr: "via " + v.via}
	return httpx.WithPrincipal(r.Context(), v.user, sess, grants), true
}

// --- B: the other panel's side ---------------------------------------------

/* handleFleetProxy runs a request another panel carried here, as the
 * account it names. */
func (s *Server) handleFleetProxy(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := peerOf(r)
		if p.Share != "accounts" {
			writeFleetErr(w, http.StatusForbidden, "not_sharing",
				"This panel does not share accounts with "+p.Name+", so it cannot be managed from there.")
			return
		}
		name := r.Header.Get(headerAs)
		u := s.userNamed(r.Context(), name)
		if u == nil || u.Disabled {
			writeFleetErr(w, http.StatusForbidden, "no_account",
				"There is no account "+name+" on this panel that may sign in.")
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/fleet/v1/proxy")
		if !peerPathAllowed(r.Method, rest, strings.TrimPrefix(r.URL.EscapedPath(), "/fleet/v1/proxy")) {
			http.NotFound(w, r)
			return
		}
		remote, _, _ := net.SplitHostPort(r.RemoteAddr)
		v := &vouched{user: u, via: p.Name, fp: p.Fingerprint, addr: remote}
		r2 := r.Clone(context.WithValue(r.Context(), vouchedKey{}, v))
		r2.URL.Path, r2.URL.RawPath, r2.RequestURI = rest, "", ""
		r2.Header.Del(headerAs)
		r2.Header.Del("Cookie")
		next.ServeHTTP(w, r2)
	}
}

func (s *Server) userNamed(ctx context.Context, name string) *store.User {
	if !store.ValidUsername(name) {
		return nil
	}
	us, err := s.cfg.Store.ListUsers(ctx)
	if err != nil {
		return nil
	}
	for i := range us {
		if us[i].Username == name {
			return &us[i]
		}
	}
	return nil
}

/* peerPathAllowed is what may be asked of a panel through another: its
 * API and its modules' pages -- so not on through it to a third, whose
 * way is /peer/ -- and not signing in or out there: the session is the
 * other panel's. */
func peerPathAllowed(method, path, escaped string) bool {
	/* A path as it is, or nothing: no "..", no "//", no escaped slash or
	 * dot for the mux to make into something else (review, 1.114.0). */
	low := strings.ToLower(escaped)
	if pathpkg.Clean(path) != path || strings.Contains(low, "%2f") || strings.Contains(low, "%2e") ||
		strings.Contains(low, "%5c") || strings.Contains(path, "\\") {
		return false
	}
	if !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/modules/") {
		return false
	}
	/* Not a phone's token either (1.130.3): a session is made on the
	 * panel it is asked of, and through here it would only spend that
	 * panel's sign-in limit, for everybody it is carried for. */
	if path == "/api/session/device" {
		return false
	}
	return path != "/api/session" || method == http.MethodGet
}

// --- A: the panel the browser is signed in to ------------------------------

type peerProxies struct {
	mu sync.Mutex
	by map[string]*peerWay
}

// peerWay is the way through to one panel, and what ends it.
type peerWay struct {
	px     *httputil.ReverseProxy
	ctx    context.Context
	cancel context.CancelFunc
}

/* handlePeer is /peer/{fp}/...: the request, carried to that panel over
 * the paired link. The session and its CSRF token are this panel's,
 * checked by authed() before this. */
func (s *Server) handlePeer(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	if f == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "no_fleet", "This panel has no fleet identity.")
		return
	}
	fp := r.PathValue("fp")
	p, err := s.cfg.Store.Peer(r.Context(), fp)
	if err != nil || p.Share != "accounts" {
		httpx.Fail(w, http.StatusNotFound, "not_managed",
			"That panel is not one this panel shares accounts with, so it cannot be managed from here.")
		return
	}
	/* A panel too old to be managed says so, by its facts, before anything
	 * is carried: it would answer with a 404 of its own, which the page
	 * could only report as unreadable (1.114.1, seen on the operator's
	 * Pis). */
	var fa Facts
	if p.Facts != "" && json.Unmarshal([]byte(p.Facts), &fa) == nil && !slices.Contains(fa.Features, FeatureManage) {
		// Asked again now: one upgraded since is let through at once.
		go s.readPeer(context.Background(), f, p)
		httpx.Fail(w, http.StatusConflict, "too_old", p.Name+" runs "+orUnknownVersion(fa.Version)+
			"; managing it from here needs 1.114.1 or later on it. Upgrade it first.")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/peer/"+fp)
	if !peerPathAllowed(r.Method, rest, strings.TrimPrefix(r.URL.EscapedPath(), "/peer/"+fp)) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such endpoint.")
		return
	}
	way := s.peerProxy(f, p)
	/* An upload to that panel -- a release, a bundle -- takes longer than
	 * this server's thirty seconds to read (review, 1.114.0). */
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Minute))
	}
	/* Ended when the way through is: revoked, or no longer sharing -- an
	 * open event stream included (review, 1.114.0). */
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	defer context.AfterFunc(way.ctx, stop)()
	r2 := r.Clone(ctx)
	r2.URL.Path, r2.URL.RawPath = "/fleet/v1/proxy"+rest, ""
	r2.Header.Del("Cookie")
	r2.Header.Del("X-CSRF-Token")
	way.px.ServeHTTP(w, r2)
}

func orUnknownVersion(v string) string {
	if v == "" {
		return "an older version"
	}
	return "version " + v
}

// peerProxy is the way through to one panel, kept between requests.
func (s *Server) peerProxy(f *fleetState, p store.Peer) *peerWay {
	s.peerPx.mu.Lock()
	defer s.peerPx.mu.Unlock()
	if s.peerPx.by == nil {
		s.peerPx.by = map[string]*peerWay{}
	}
	if way, ok := s.peerPx.by[p.Fingerprint]; ok {
		return way
	}
	fp, name := p.Fingerprint, p.Name
	tr := &http.Transport{
		// Where it is now: recorded, or as it announces itself.
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			cur, err := s.cfg.Store.Peer(ctx, fp)
			if err != nil {
				return nil, err
			}
			tries := []string{}
			if cur.Address != "" {
				tries = append(tries, cur.Address)
			}
			for _, fd := range f.mdns.Found() {
				if fd.Fingerprint == fp && fd.Addr != cur.Address {
					tries = append(tries, fd.Addr)
				}
			}
			last := errors.New("its address is not known")
			for _, addr := range tries {
				conn, _, err := s.dialFleet(ctx, f, addr, fp)
				if err == nil {
					return conn, nil
				}
				last = err
			}
			return nil, last
		},
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   false,
	}
	px := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = "https", "fleet.panel.invalid"
			pr.Out.Host = "fleet.panel.invalid"
			/* Whose request: set here, after the proxy has taken out the
			 * hop-by-hop headers a client could name it among (review). */
			if u := httpx.User(pr.In.Context()); u != nil {
				pr.Out.Header.Set(headerAs, u.Username)
			} else {
				pr.Out.Header.Del(headerAs)
			}
		},
		// That panel sets no cookie in this one's name.
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			return nil
		},
		Transport:     tr,
		FlushInterval: -1, // the event stream, as it happens
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			httpx.Fail(w, http.StatusBadGateway, "peer_unreachable", name+" could not be reached: "+err.Error())
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	way := &peerWay{px: px, ctx: ctx, cancel: cancel}
	s.peerPx.by[fp] = way
	return way
}

// forgetPeerProxy drops the way through to a panel: revoked, or no longer
// sharing accounts.
func (s *Server) forgetPeerProxy(fp string) {
	s.peerPx.mu.Lock()
	defer s.peerPx.mu.Unlock()
	if way, ok := s.peerPx.by[fp]; ok {
		way.cancel()
		if tr, ok := way.px.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
		delete(s.peerPx.by, fp)
	}
}
