package api

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"panel/internal/httpx"
	"panel/internal/nas"
	"panel/internal/secret"
	"panel/internal/store"
)

/* A share from the NAS, asked for (1.182.0; design/appliances.md,
 * decisions 362-365). The second kind of request (fleet_requests.go).
 *
 * A panel with apps asks the NAS for one of its shares -- to read, or to
 * write too. The NAS's administrator approves it, and the NAS gives a
 * share-only account of the asking panel's ("panel-media") read or write
 * on it. The password is the asking panel's: made there, kept there, sent
 * only as its NT hash, which is all Samba needs. Done, the asking panel
 * mounts the share at /srv/<name> and offers it to its apps beside its
 * disks. Stopped there, the NAS takes the account's access away. */

// KindShare is a share of the NAS's, asked for.
const KindShare = "share"

// fleetShare is one of the NAS's shares, as another panel is told of it.
type fleetShare struct {
	Name     string `json:"name"`
	Comment  string `json:"comment,omitempty"`
	Writable bool   `json:"writable"`
}

// nasShare is one share, as nas.state says it.
type nasShare struct {
	Name     string            `json:"name"`
	Path     string            `json:"path"`
	Comment  string            `json:"comment"`
	Access   map[string]string `json:"access"`
	Writable bool              `json:"writable"`
	Mounted  bool              `json:"mounted"`
}

// sharesHere is whether this panel is a NAS: its NAS module is on.
func (s *Server) sharesHere() bool {
	m, ok := s.cfg.Modules.Get("nas")
	return ok && m.Enabled && s.cfg.Broker != nil
}

// nasShares is this NAS's shares, as its broker keeps them.
func (s *Server) nasShares(ctx context.Context) ([]nasShare, error) {
	var st struct {
		Shares []nasShare `json:"shares"`
	}
	if err := s.cfg.Broker.Call(ctx, "nas.state", nil, actorFor("panel"), &st); err != nil {
		return nil, err
	}
	return st.Shares, nil
}

func shareNamed(list []nasShare, name string) (nasShare, bool) {
	for _, sh := range list {
		if sh.Name == name {
			return sh, true
		}
	}
	return nasShare{}, false
}

/* shareAccountFor is the account a panel opens shares with: "panel-" and
 * its name, as a share account's may be; by its key when its name gives
 * nothing. */
func shareAccountFor(p store.Peer) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(p.Name), "-"), "-")
	if len(slug) > 22 {
		slug = strings.TrimRight(slug[:22], "-")
	}
	if slug == "" {
		slug = strings.ToLower(p.Fingerprint)
		if len(slug) > 8 {
			slug = slug[:8]
		}
	}
	return "panel-" + slug
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// ntHash is an NT hash as it is sent: 32 hex digits.
var ntHash = regexp.MustCompile(`^[0-9A-F]{32}$`)

// --- the NAS's side ---------------------------------------------------------

/* handleFleetShares is GET /fleet/v1/shares: a paired panel asks which
 * shares it could ask for. */
func (s *Server) handleFleetShares(w http.ResponseWriter, r *http.Request) {
	if !s.sharesHere() {
		writeFleetErr(w, http.StatusConflict, "not_a_nas", "This panel shares no folders.")
		return
	}
	list, err := s.nasShares(r.Context())
	if err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "failed", "The shares could not be read.")
		return
	}
	out := []fleetShare{}
	for _, sh := range list {
		out = append(out, fleetShare{Name: sh.Name, Comment: sh.Comment, Writable: sh.Writable})
	}
	writeFleetJSON(w, map[string]any{"shares": out})
}

// fleetShareAsked is a share asked for, on the NAS (handleFleetRequest's).
func (s *Server) fleetShareAsked(w http.ResponseWriter, r *http.Request, p store.Peer, in requestAsk) {
	ctx := r.Context()
	if !s.sharesHere() {
		writeFleetErr(w, http.StatusConflict, "not_a_nas", "This panel shares no folders.")
		return
	}
	if !ntHash.MatchString(in.Hash) {
		writeFleetErr(w, http.StatusBadRequest, "bad_request", "That is not a request this panel knows.")
		return
	}
	list, err := s.nasShares(ctx)
	if err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "failed", "The shares could not be read.")
		return
	}
	sh, ok := shareNamed(list, in.Name)
	if !ok {
		writeFleetErr(w, http.StatusNotFound, "no_share", "This NAS has no share called "+cleanText(in.Name, 40)+".")
		return
	}
	if in.Write && !sh.Writable {
		writeFleetErr(w, http.StatusConflict, "read_only", sh.Name+" is on a disk that cannot be written to; ask to read it.")
		return
	}
	if s.askedAlready(ctx, p.Fingerprint, in.Kind, in.Name) {
		writeFleetErr(w, http.StatusConflict, "already_asked", p.Name+" has asked for "+sh.Name+" already; it waits for an answer.")
		return
	}
	req := store.FleetRequest{ID: in.ID, Direction: "in", Peer: p.Fingerprint, PeerName: p.Name, Kind: KindShare,
		Name: sh.Name, Write: in.Write, Account: shareAccountFor(p), Secret: in.Hash, State: store.RequestWaiting,
		MadeBy: cleanText(in.By, 64), MadeAt: time.Now()}
	if err := s.cfg.Store.PutFleetRequest(ctx, req); err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "failed", "The request could not be kept.")
		return
	}
	s.audit(ctx, store.AuditEntry{Actor: cleanText(in.By, 64) + ", on " + p.Name, Action: "core.fleet.request",
		Target: p.Name, Result: store.ResultOK, Detail: "asks to " + readOrWrite(in.Write) + " the share " + sh.Name})
	s.requestsChanged()
	writeFleetJSON(w, s.saidOf(ctx, req))
}

func readOrWrite(write bool) string {
	if write {
		return "read and write"
	}
	return "read"
}

// askedAlready is whether peer has a request of kind (for name) waiting here.
func (s *Server) askedAlready(ctx context.Context, peer, kind, name string) bool {
	reqs, _ := s.cfg.Store.FleetRequests(ctx)
	for _, x := range reqs {
		if x.Direction == "in" && x.Peer == peer && x.Kind == kind && (kind != KindShare || x.Name == name) &&
			(x.State == store.RequestWaiting || x.State == store.RequestApplying) {
			return true
		}
	}
	return false
}

/* approveShare gives the asking panel's account the share: the account
 * made, or its password the one asked with, then the share's access
 * changed, as on the NAS page -- a job there; settled when it is done. */
func (s *Server) approveShare(w http.ResponseWriter, r *http.Request, x store.FleetRequest) {
	ctx := r.Context()
	if !httpx.Grants(ctx).Can("nas.manage") {
		httpx.Fail(w, http.StatusForbidden, "forbidden", "Approving changes a share, which this account may not.")
		return
	}
	fail := func(problem string) {
		x.Problem = problem
		s.cfg.Store.PutFleetRequest(ctx, x)
		s.requestsChanged()
		httpx.Fail(w, http.StatusConflict, "not_made", problem)
	}
	list, err := s.nasShares(ctx)
	if err != nil {
		fail("The shares could not be read: " + err.Error())
		return
	}
	sh, ok := shareNamed(list, x.Name)
	if !ok {
		fail("There is no share called " + x.Name + " now.")
		return
	}
	if err := s.cfg.Store.PutShareAccountHash(ctx, x.Account, "For "+x.PeerName+"'s apps, asked through the fleet", x.Secret); err != nil {
		fail("The account " + x.Account + " could not be made: " + err.Error())
		return
	}
	// Samba knows the account before the share names it.
	if f := s.fleetReady(); f != nil {
		s.pushShareLogins(ctx, f)
	}
	access := map[string]string{}
	for k, v := range sh.Access {
		access[k] = v
	}
	access[x.Account] = map[bool]string{true: nas.Write, false: nas.Read}[x.Write]
	actor := s.actorOf(r)
	var res struct {
		OK      bool   `json:"ok"`
		Problem string `json:"problem"`
	}
	if err := s.cfg.Broker.Call(ctx, "nas.share.set", map[string]any{"name": sh.Name, "was": sh.Name, "path": sh.Path,
		"comment": sh.Comment, "access": access}, actor, &res); err != nil {
		fail("Not given: " + err.Error())
		return
	}
	if !res.OK {
		fail("Not given: " + res.Problem)
		return
	}
	x.State, x.Problem, x.DecidedBy, x.DecidedAt = store.RequestApplying, "", actor.User, time.Now()
	s.cfg.Store.PutFleetRequest(ctx, x)
	s.audit(ctx, store.AuditEntry{Actor: actor.User, Action: "core.fleet.request.approve", Target: x.PeerName,
		Result: store.ResultOK, RemoteAddr: actor.RemoteAddr,
		Detail: x.PeerName + " may " + readOrWrite(x.Write) + " the share " + x.Name + ", as " + x.Account})
	s.requestsChanged()
	httpx.JSON(w, http.StatusOK, s.settle(ctx, x))
}

// shareGiven is how long a share's change may take before it is taken as not made.
const shareGiven = 3 * time.Minute

/* settleShare is a share approved, as it now stands: given (the account
 * is on the share), still being given, or not -- waiting again. */
func (s *Server) settleShare(ctx context.Context, r store.FleetRequest) store.FleetRequest {
	list, err := s.nasShares(ctx)
	if err != nil {
		return r
	}
	sh, _ := shareNamed(list, r.Name)
	want := map[bool]string{true: nas.Write, false: nas.Read}[r.Write]
	switch {
	case sh.Access[r.Account] == want:
		r.State = store.RequestDone
	case time.Since(r.DecidedAt) < shareGiven:
		return r
	default:
		r.State, r.Problem = store.RequestWaiting, "Approved, but the share was not changed; Activity says why."
	}
	if s.cfg.Store.PutFleetRequest(ctx, r) == nil {
		s.requestsChanged()
	}
	return r
}

/* handleFleetRequestEnd is POST /fleet/v1/requests/{id}/end: the panel
 * that asked for a share uses it no longer; its account's access goes. */
func (s *Server) handleFleetRequestEnd(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	ctx := r.Context()
	x, err := s.cfg.Store.FleetRequest(ctx, "in", r.PathValue("id"))
	if err != nil || x.Peer != p.Fingerprint || (x.Kind != KindShare && x.Kind != KindBackups) {
		writeFleetErr(w, http.StatusNotFound, "no_request", "This panel was not asked that.")
		return
	}
	if x.Kind == KindBackups && x.State != store.RequestEnded {
		// Sent no longer; those kept stay, to restore from (1.183.0).
		x.State, x.DecidedAt = store.RequestEnded, time.Now()
		s.cfg.Store.PutFleetRequest(ctx, x)
		s.audit(ctx, store.AuditEntry{Actor: p.Name, Action: "core.fleet.request.end", Target: p.Name, Result: store.ResultOK,
			Detail: p.Name + " sends its backups here no longer; those kept in " + x.Mount + " stay"})
		s.requestsChanged()
	}
	if x.State != store.RequestEnded {
		if problem := s.endShare(ctx, x, p.Name+" uses it no longer"); problem != "" {
			writeFleetErr(w, http.StatusConflict, "not_changed", problem)
			return
		}
		x, _ = s.cfg.Store.FleetRequest(ctx, "in", x.ID)
	}
	writeFleetJSON(w, s.saidOf(ctx, x))
}

/* endShare takes a given share's access away from the account it was
 * given to, and ends the request: why is for the trail. The account stays,
 * with any other share it was given. */
func (s *Server) endShare(ctx context.Context, x store.FleetRequest, why string) string {
	if list, err := s.nasShares(ctx); err == nil {
		if sh, ok := shareNamed(list, x.Name); ok {
			if _, has := sh.Access[x.Account]; has {
				if len(sh.Access) == 1 {
					return "The share " + sh.Name + " has no other account; it is left as it is: remove it on the NAS page"
				}
				access := map[string]string{}
				for k, v := range sh.Access {
					if k != x.Account {
						access[k] = v
					}
				}
				var res struct {
					OK      bool   `json:"ok"`
					Problem string `json:"problem"`
				}
				if err := s.cfg.Broker.Call(ctx, "nas.share.set", map[string]any{"name": sh.Name, "was": sh.Name, "path": sh.Path,
					"comment": sh.Comment, "access": access}, actorFor("panel"), &res); err != nil {
					return "The share was not changed: " + err.Error()
				}
				if !res.OK {
					return "The share was not changed: " + res.Problem
				}
			}
		}
	}
	x.State, x.DecidedAt = store.RequestEnded, time.Now()
	s.cfg.Store.PutFleetRequest(ctx, x)
	s.audit(ctx, store.AuditEntry{Actor: "panel", Action: "core.fleet.request.end", Target: x.PeerName, Result: store.ResultOK,
		Detail: x.PeerName + "'s share " + x.Name + ": " + why + "; " + x.Account + "'s access to it is gone"})
	s.requestsChanged()
	return ""
}

/* endSharesOf ends the shares given to a panel no longer paired with this
 * one: no access is kept for a panel that cannot ask any more. */
func (s *Server) endSharesOf(ctx context.Context, fp string) {
	reqs, _ := s.cfg.Store.FleetRequests(ctx)
	/* And here, a share it gave this panel: unmounted, unless an app
	 * keeps a folder on it -- then left, and said. */
	for _, x := range reqs {
		if x.Direction == "out" && x.Peer == fp && x.Kind == KindBackups && x.State == store.RequestDone {
			x.State, x.Problem, x.DecidedAt = store.RequestEnded, "No longer paired.", time.Now()
			s.cfg.Store.PutFleetRequest(ctx, x)
			continue
		}
		if x.Direction != "out" || x.Peer != fp || x.Kind != KindShare || x.State != store.RequestDone {
			continue
		}
		if x.Mount != "" && s.cfg.Broker != nil {
			var res struct {
				OK      bool   `json:"ok"`
				Problem string `json:"problem"`
			}
			s.cfg.Broker.Call(ctx, "apps.share.unmount", map[string]any{"name": filepath.Base(x.Mount)}, actorFor("panel"), &res)
			if !res.OK {
				x.Problem = "No longer paired; still mounted at " + x.Mount + ": " + res.Problem
				s.cfg.Store.PutFleetRequest(ctx, x)
				continue
			}
		}
		x.Mount, x.State, x.Problem, x.DecidedAt = "", store.RequestEnded, "No longer paired.", time.Now()
		s.cfg.Store.PutFleetRequest(ctx, x)
	}
	// A panel this NAS keeps backups of: sent no longer; those kept stay.
	for _, x := range reqs {
		if x.Direction == "in" && x.Peer == fp && x.Kind == KindBackups && x.State == store.RequestDone {
			x.State, x.Problem, x.DecidedAt = store.RequestEnded, "No longer paired; the backups kept stay.", time.Now()
			s.cfg.Store.PutFleetRequest(ctx, x)
		}
	}
	if !s.sharesHere() {
		return
	}
	for _, x := range reqs {
		if x.Direction == "in" && x.Peer == fp && x.Kind == KindShare &&
			(x.State == store.RequestDone || x.State == store.RequestApplying) {
			if problem := s.endShare(ctx, x, "no longer paired"); problem != "" {
				s.cfg.Logger.Printf("fleet: %s's share %s: %s", x.PeerName, x.Name, problem)
			}
		}
	}
}

// --- the asking panel's side ------------------------------------------------

// peerHost is the host a paired panel is reached at: its address without the port.
func peerHost(address string) string {
	if strings.HasPrefix(address, relayAddrPrefix) {
		return ""
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	return host
}

/* handlePeerShares is GET /api/fleet/peers/{fp}/shares: the shares a
 * paired NAS would give this panel, to ask for one. */
func (s *Server) handlePeerShares(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	if f == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "no_fleet", "This panel has no fleet identity.")
		return
	}
	p, err := s.cfg.Store.Peer(r.Context(), r.PathValue("fp"))
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_paired", "This panel is not paired with that one.")
		return
	}
	cctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var got struct {
		Shares []fleetShare `json:"shares"`
	}
	if err := s.askPeer(cctx, f, p, http.MethodGet, "/fleet/v1/shares", nil, &got); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "not_asked", p.Name+" did not say: "+err.Error())
		return
	}
	out := []fleetShare{}
	for _, sh := range got.Shares {
		if nas.CheckShareName(sh.Name) == nil {
			out = append(out, fleetShare{Name: sh.Name, Comment: cleanText(sh.Comment, 120), Writable: sh.Writable})
		}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"shares": out})
}

// sharePassword is the password this panel opens a NAS's shares with: the
// one it used before with that NAS, or a new one.
func (s *Server) sharePassword(ctx context.Context, peer string) string {
	reqs, _ := s.cfg.Store.FleetRequests(ctx)
	for _, x := range reqs {
		if x.Direction == "out" && x.Peer == peer && x.Kind == KindShare && x.Secret != "" {
			return x.Secret
		}
	}
	const letters = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 24)
	rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return string(b)
}

/* mountName is where a share is mounted here: /srv/<name>, from the NAS's
 * name and the share's, letters and digits, as a disk's name is. */
func mountName(peer, share string, taken func(string) bool) string {
	clean := func(s string, n int) string {
		s = strings.ToLower(s)
		var b strings.Builder
		for _, c := range s {
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
				b.WriteRune(c)
			}
		}
		out := b.String()
		if len(out) > n {
			out = out[:n]
		}
		return out
	}
	base := clean(peer, 10) + clean(share, 12)
	if base == "" || base[0] < 'a' || base[0] > 'z' {
		base = "share" + base
		if len(base) > 22 {
			base = base[:22]
		}
	}
	name := base
	for i := 2; taken(name) && i < 100; i++ {
		name = base + strings.TrimLeft(string(rune('0'+i/10))+string(rune('0'+i%10)), "0")
	}
	return name
}

/* mountShare mounts a share given to this panel, once: where it is, as
 * the NAS is reached; said on the request if it cannot be. */
func (s *Server) mountShare(ctx context.Context, x store.FleetRequest) store.FleetRequest {
	if s.cfg.Broker == nil {
		return x
	}
	p, err := s.cfg.Store.Peer(ctx, x.Peer)
	if err != nil {
		return x
	}
	server := peerHost(p.Address)
	if !nas.ValidServer(server) {
		x.Problem = "Given, but not mounted: " + p.Name + " is not reached on this network."
		s.cfg.Store.PutFleetRequest(ctx, x)
		return x
	}
	reqs, _ := s.cfg.Store.FleetRequests(ctx)
	name := mountName(p.Name, x.Name, func(n string) bool {
		for _, o := range reqs {
			if o.Mount == filepath.Join(nas.MountRoot, n) {
				return true
			}
		}
		return false
	})
	var res struct {
		OK      bool   `json:"ok"`
		Problem string `json:"problem"`
		At      string `json:"at"`
	}
	err = s.cfg.Broker.Call(ctx, "apps.share.mount", map[string]any{"name": name, "server": server, "share": x.Name,
		"user": x.Account, "password": x.Secret, "write": x.Write}, actorFor("panel"), &res)
	switch {
	case err != nil:
		x.Problem = "Given, but not mounted: " + err.Error()
	case !res.OK:
		x.Problem = "Given, but not mounted: " + res.Problem
	default:
		x.Mount, x.Problem = res.At, ""
		s.audit(ctx, store.AuditEntry{Actor: "panel", Action: "core.fleet.share.mount", Target: p.Name, Result: store.ResultOK,
			Detail: x.Name + " on " + p.Name + ", mounted at " + res.At + " for the apps"})
	}
	s.cfg.Store.PutFleetRequest(ctx, x)
	return x
}

/* handleRequestStop is POST /api/fleet/requests/out/{id}/stop: a share
 * this panel was given is used no longer -- unmounted (not while an app
 * keeps a folder on it), and the NAS told, which takes the access away. */
func (s *Server) handleRequestStop(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	x, err := s.cfg.Store.FleetRequest(ctx, "out", r.PathValue("id"))
	if err != nil || (x.Kind != KindShare && x.Kind != KindBackups) || x.State != store.RequestDone {
		httpx.Fail(w, http.StatusNotFound, "no_share", "This panel has no share by that request.")
		return
	}
	if x.Mount != "" {
		var res struct {
			OK      bool   `json:"ok"`
			Problem string `json:"problem"`
		}
		if err := s.cfg.Broker.Call(ctx, "apps.share.unmount", map[string]any{"name": filepath.Base(x.Mount)}, s.actorOf(r), &res); err != nil {
			httpx.Fail(w, http.StatusConflict, "not_unmounted", "Not unmounted: "+err.Error())
			return
		}
		if !res.OK {
			httpx.Fail(w, http.StatusConflict, "not_unmounted", "Not unmounted: "+res.Problem)
			return
		}
	}
	x.Mount, x.State, x.DecidedAt = "", store.RequestEnded, time.Now()
	x.Problem = ""
	if f := s.fleetReady(); f != nil {
		if p, err := s.cfg.Store.Peer(ctx, x.Peer); err == nil {
			cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			if err := s.askPeer(cctx, f, p, http.MethodPost, "/fleet/v1/requests/"+x.ID+"/end", nil, &requestSaid{}); err != nil {
				x.Problem = "Unmounted here; " + p.Name + " was not told, and still gives the share: " + err.Error()
			}
			cancel()
		}
	}
	s.cfg.Store.PutFleetRequest(ctx, x)
	s.audit(ctx, store.AuditEntry{Actor: s.actorOf(r).User, Action: "core.fleet.share.stop", Target: x.PeerName,
		Result: store.ResultOK, RemoteAddr: s.clientIP(r), Detail: "the share " + x.Name + " from " + x.PeerName + ", used here no longer"})
	s.fleetChanged()
	httpx.JSON(w, http.StatusOK, x)
}

// handleShareAsk is a share asked for, from a person's page (handleRequestAsk's).
func (s *Server) handleShareAsk(w http.ResponseWriter, r *http.Request, f *fleetState, to, name string, write bool) {
	ctx := r.Context()
	p, err := s.cfg.Store.Peer(ctx, to)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_paired", "This panel is not paired with that one.")
		return
	}
	who := ""
	if u := httpx.User(ctx); u != nil {
		who = u.Username
	}
	x, status, problem := s.shareAsk(ctx, f, p, name, write, who)
	if problem != "" {
		httpx.Fail(w, status, "not_asked", problem)
		return
	}
	s.audit(ctx, store.AuditEntry{Actor: who, Action: "core.fleet.request", Target: p.Name, Result: store.ResultOK,
		RemoteAddr: s.clientIP(r), Detail: "asked " + p.Name + " to " + readOrWrite(write) + " the share " + name})
	s.fleetChanged()
	httpx.JSON(w, http.StatusOK, x)
}

// shareAsk is a share asked for, from a person's page (handleRequestAsk's).
func (s *Server) shareAsk(ctx context.Context, f *fleetState, p store.Peer, name string, write bool, who string) (store.FleetRequest, int, string) {
	if nas.CheckShareName(name) != nil {
		return store.FleetRequest{}, http.StatusBadRequest, "That is not a share's name."
	}
	if strings.HasPrefix(p.Address, relayAddrPrefix) {
		return store.FleetRequest{}, http.StatusConflict, p.Name + " is reached through the relay: a share is mounted only from a NAS on this network."
	}
	if m, ok := s.cfg.Modules.Get("apps"); !ok || !m.Enabled {
		return store.FleetRequest{}, http.StatusConflict, "A share is mounted here for the apps, and Self-hosted is off."
	}
	pw := s.sharePassword(ctx, p.Fingerprint)
	id := newRequestID()
	var said requestSaid
	if err := s.askPeer(ctx, f, p, http.MethodPost, "/fleet/v1/requests",
		requestAsk{ID: id, Kind: KindShare, Name: name, Write: write, By: who, Hash: secret.NTHash(pw)}, &said); err != nil {
		return store.FleetRequest{}, http.StatusBadGateway, p.Name + " was not asked: " + err.Error()
	}
	x := store.FleetRequest{ID: id, Direction: "out", Peer: p.Fingerprint, PeerName: p.Name, Kind: KindShare, Name: name,
		Write: write, Account: cleanText(said.Account, 28), Secret: pw, State: store.RequestWaiting, MadeBy: who, MadeAt: time.Now()}
	if err := s.cfg.Store.PutFleetRequest(ctx, x); err != nil {
		return x, http.StatusInternalServerError, "Asked, but not kept here."
	}
	return x, http.StatusOK, ""
}

// requestsLoop settles this panel's requests once a minute: a share given mounted, unasked.
func (s *Server) requestsLoop(ctx context.Context, f *fleetState) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.settleOut(ctx, f)
	}
}

// settleOut asks again how this panel's requests stand, and mounts what was given.
func (s *Server) settleOut(ctx context.Context, f *fleetState) {
	all, err := s.cfg.Store.FleetRequests(ctx)
	if err != nil {
		return
	}
	for _, x := range all {
		if x.Direction != "out" {
			continue
		}
		if x.State == store.RequestWaiting || x.State == store.RequestApplying ||
			(x.Kind == KindShare && x.State == store.RequestDone && x.Mount == "") {
			x = s.askAgain(ctx, f, x)
		}
		// Tonight's backup, to the NAS keeping them (1.183.0).
		if x.Kind == KindBackups && x.State == store.RequestDone && s.backupDue(x, s.now()) {
			s.sendBackup(ctx, f, x, false)
		}
	}
}
