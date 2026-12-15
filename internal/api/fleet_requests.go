package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/cards"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* What one panel asks of another (1.180.0; design/appliances.md,
 * decisions 352-358): a fixed address and a name, of the router, first.
 *
 * Asked by a person, from a button on the asking panel. It waits on the
 * router until an administrator there approves or refuses it -- on its
 * Fleet page, and under Other panels, and Home says it waits. Approved, it
 * is made as any change to the DHCP settings is: the band asks to keep it,
 * and rolled back, the request waits again.
 *
 * The router decides whose address it is: the address the request came
 * from, and the hardware address it has seen there. A panel cannot ask
 * for another's. Only from this network, then: a panel reached through
 * the relay is not one the router sees. */

// KindAddress is a fixed address and a name, asked of the router.
const KindAddress = "address"

// hostLabel is a name a router can give: one DNS label, lower case.
var hostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type requestAsk struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
	By   string `json:"by"`
	// A share (1.182.0): to write as well, and the password's NT hash.
	Write bool   `json:"write,omitempty"`
	Hash  string `json:"hash,omitempty"`
}

// requestSaid is a request's state, as the panel asked tells the asker.
type requestSaid struct {
	State   string `json:"state"`
	Problem string `json:"problem,omitempty"`
	Address string `json:"address,omitempty"`
	Name    string `json:"name,omitempty"`
	Account string `json:"account,omitempty"` // a share's: the account given it
}

func newRequestID() string {
	var b [12]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// handsOutAddresses is whether this panel is a router: its DHCP is on.
func (s *Server) handsOutAddresses() bool {
	m, ok := s.cfg.Modules.Get("dhcp")
	return ok && m.Enabled
}

/* macAt is the hardware address this router has lately seen at ip, from
 * what it samples of its network every half minute. */
func (s *Server) macAt(ctx context.Context, ip string) string {
	seen, err := s.cfg.Store.DevicesSeen(ctx)
	if err != nil {
		return ""
	}
	mac, at := "", time.Time{}
	for _, d := range seen {
		if d.LastAddr == ip && time.Since(d.LastSeen) < 15*time.Minute && d.LastSeen.After(at) {
			mac, at = d.MAC, d.LastSeen
		}
	}
	return mac
}

// remoteIPv4 is where a request came from, as an IPv4 address, or "".
func remoteIPv4(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.To4() == nil {
		return ""
	}
	return ip.To4().String()
}

// --- the router's side ------------------------------------------------------

/* dhcpModel is the DHCP and DNS settings as stored, or a fresh router's,
 * as plain JSON: what this does not know of is kept as it is. */
func (s *Server) dhcpModel(ctx context.Context) (map[string]any, error) {
	if s.cfg.Broker == nil {
		return nil, errors.New("the privileged helper is not running")
	}
	var got struct {
		Model       map[string]any `json:"model"`
		Unavailable string         `json:"unavailable"`
	}
	if err := s.cfg.Broker.Call(ctx, "dns.conf.model", nil, actorFor("panel"), &got); err != nil {
		return nil, err
	}
	if got.Unavailable != "" {
		return nil, errors.New(got.Unavailable)
	}
	if got.Model == nil {
		if err := s.cfg.Broker.Call(ctx, "dns.conf.default", nil, actorFor("panel"), &got); err != nil {
			return nil, err
		}
	}
	if got.Model == nil {
		return nil, errors.New("the DHCP settings could not be read")
	}
	return got.Model, nil
}

func listOf(m map[string]any, key string) []any {
	l, _ := m[key].([]any)
	return l
}

func field(v any, key string) string {
	m, _ := v.(map[string]any)
	s, _ := m[key].(string)
	return s
}

/* nameTaken says who already has name in the model, other than mac: a
 * device's reservation, or a name this router answers for. "" when free. */
func nameTaken(m map[string]any, name, mac string) string {
	for _, l := range listOf(m, "static_leases") {
		if strings.EqualFold(field(l, "name"), name) && !strings.EqualFold(field(l, "mac"), mac) {
			return "The name " + name + " is already " + field(l, "address") + "\u2019s."
		}
	}
	for _, l := range listOf(m, "local_names") {
		if strings.EqualFold(field(l, "name"), name) {
			return "The name " + name + " is already one this router answers for (" + field(l, "address") + ")."
		}
	}
	return ""
}

// kept is whether the model holds the reservation r asked for.
func kept(m map[string]any, r store.FleetRequest) bool {
	for _, l := range listOf(m, "static_leases") {
		if strings.EqualFold(field(l, "mac"), r.MAC) && field(l, "address") == r.Address && field(l, "name") == r.Name {
			return true
		}
	}
	return false
}

/* handleFleetRequest is POST /fleet/v1/requests: a paired panel asks this
 * one for something. */
func (s *Server) handleFleetRequest(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	var in requestAsk
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.ID) != 24 || (in.Kind != KindAddress && in.Kind != KindShare && in.Kind != KindBackups) {
		writeFleetErr(w, http.StatusBadRequest, "bad_request", "That is not a request this panel knows.")
		return
	}
	ctx := r.Context()
	if had, err := s.cfg.Store.FleetRequest(ctx, "in", in.ID); err == nil {
		if had.Peer != p.Fingerprint {
			writeFleetErr(w, http.StatusConflict, "taken", "That request is another panel\u2019s.")
			return
		}
		writeFleetJSON(w, s.saidOf(ctx, had))
		return
	}
	if in.Kind == KindShare {
		s.fleetShareAsked(w, r, p, in)
		return
	}
	if in.Kind == KindBackups {
		s.fleetBackupsAsked(w, r, p, in)
		return
	}
	if !s.handsOutAddresses() {
		writeFleetErr(w, http.StatusConflict, "not_a_router", "This panel hands out no addresses.")
		return
	}
	// Lower case already, from a panel that asks: what is not is refused.
	if !hostLabel.MatchString(in.Name) {
		writeFleetErr(w, http.StatusBadRequest, "bad_name",
			"A name is letters, digits and dashes, up to 63, not starting or ending with a dash.")
		return
	}
	ip := remoteIPv4(r)
	mac := ""
	if ip != "" {
		mac = s.macAt(ctx, ip)
	}
	if mac == "" {
		where := ""
		if ip != "" {
			where = " at " + ip
		}
		writeFleetErr(w, http.StatusConflict, "not_here", "This router does not see "+p.Name+" on its network"+where+
			": only a panel on its own network can be given a fixed address.")
		return
	}
	if s.askedAlready(ctx, p.Fingerprint, in.Kind, in.Name) {
		writeFleetErr(w, http.StatusConflict, "already_asked", p.Name+" has asked already; it waits for an answer.")
		return
	}
	if m, err := s.dhcpModel(ctx); err == nil {
		if why := nameTaken(m, in.Name, mac); why != "" {
			writeFleetErr(w, http.StatusConflict, "name_taken", why)
			return
		}
	}
	req := store.FleetRequest{ID: in.ID, Direction: "in", Peer: p.Fingerprint, PeerName: p.Name, Kind: in.Kind,
		Name: in.Name, Address: ip, MAC: mac, State: store.RequestWaiting, MadeBy: cleanText(in.By, 64), MadeAt: time.Now()}
	if err := s.cfg.Store.PutFleetRequest(ctx, req); err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "failed", "The request could not be kept.")
		return
	}
	s.audit(ctx, store.AuditEntry{Actor: cleanText(in.By, 64) + ", on " + p.Name, Action: "core.fleet.request",
		Target: p.Name, Result: store.ResultOK, Detail: "asks for " + ip + " to stay its address, named " + in.Name})
	s.requestsChanged()
	writeFleetJSON(w, s.saidOf(ctx, req))
}

/* handleFleetRequestState is GET /fleet/v1/requests/{id}: the asker asks
 * how its request stands. */
func (s *Server) handleFleetRequestState(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	req, err := s.cfg.Store.FleetRequest(r.Context(), "in", r.PathValue("id"))
	if err != nil || req.Peer != p.Fingerprint {
		writeFleetErr(w, http.StatusNotFound, "no_request", "This panel was not asked that.")
		return
	}
	writeFleetJSON(w, s.saidOf(r.Context(), s.settle(r.Context(), req)))
}

func (s *Server) saidOf(_ context.Context, r store.FleetRequest) requestSaid {
	return requestSaid{State: r.State, Problem: r.Problem, Address: r.Address, Name: r.Name, Account: r.Account}
}

/* settle is an approved request asked of this panel, as it now stands:
 * kept (done), still waiting to be, or rolled back -- and so waiting
 * again. */
func (s *Server) settle(ctx context.Context, r store.FleetRequest) store.FleetRequest {
	if r.State != store.RequestApplying || s.cfg.Broker == nil {
		return r
	}
	if r.Kind == KindShare {
		return s.settleShare(ctx, r)
	}
	var pend struct {
		Pending *struct {
			Token string `json:"token"`
		} `json:"pending"`
	}
	if err := s.cfg.Broker.Call(ctx, "dns.conf.pending", nil, actorFor("panel"), &pend); err != nil {
		return r
	}
	if pend.Pending != nil && pend.Pending.Token == r.Token {
		return r
	}
	m, err := s.dhcpModel(ctx)
	if err != nil {
		return r
	}
	if kept(m, r) {
		r.State, r.Token = store.RequestDone, ""
	} else {
		r.State, r.Token, r.Problem = store.RequestWaiting, "", "Approved, then rolled back: it was not kept."
	}
	if s.cfg.Store.PutFleetRequest(ctx, r) == nil {
		s.requestsChanged()
	}
	return r
}

/* requestsCard is Home's word on them: amber while one waits, saying
 * which, and opening the Fleet page. */
func (s *Server) requestsCard(ctx context.Context) cards.Card {
	c := cards.Card{Type: cards.TypeList, Level: cards.LevelGood, List: &cards.List{Rows: []cards.Row{}}}
	all, err := s.cfg.Store.FleetRequests(ctx)
	if err != nil {
		c.List.Empty = "The requests could not be read."
		return c
	}
	for _, x := range all {
		if x.Direction != "in" {
			continue
		}
		if x = s.settle(ctx, x); x.State != store.RequestWaiting {
			continue
		}
		row := cards.Row{Name: x.PeerName + " asks for a fixed address",
			Detail: x.Address + ", named " + x.Name, When: x.MadeAt.UTC().Format(time.RFC3339)}
		if x.Kind == KindShare {
			row.Name, row.Detail = x.PeerName+" asks for the share "+x.Name, "to "+readOrWrite(x.Write)
		}
		if x.Kind == KindBackups {
			row.Name, row.Detail = x.PeerName+" asks to keep its backups here", "every night, on a disk you choose"
		}
		c.List.Rows = append(c.List.Rows, row)
	}
	switch n := len(c.List.Rows); {
	case n == 0:
		c.List.Empty = "Nothing asked."
	case n == 1:
		c.Level, c.Msg = cards.LevelWarn, c.List.Rows[0].Name
	default:
		c.Level, c.Msg = cards.LevelWarn, strconv.Itoa(n)+" requests from other panels wait"
	}
	return c
}

// requestsChanged says so: to the pages that follow the fleet, and Home.
func (s *Server) requestsChanged() {
	s.nudgeHome("core/requests")
	s.fleetChanged()
}

// --- the person's side --------------------------------------------------------

/* handleRequests is GET /api/fleet/requests: what this panel was asked,
 * each as it now stands, and what it asked, as the other says it stands. */
func (s *Server) handleRequests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	all, err := s.cfg.Store.FleetRequests(ctx)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "requests_failed", "The requests could not be read.")
		return
	}
	f := s.fleetReady()
	var wg sync.WaitGroup
	for i := range all {
		x := all[i]
		switch {
		case x.Direction == "in":
			all[i] = s.settle(ctx, x)
		case f != nil && (x.State == store.RequestWaiting || x.State == store.RequestApplying ||
			(x.Kind == KindShare && x.State == store.RequestDone && x.Mount == "")):
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				all[i] = s.askAgain(ctx, f, all[i])
			}(i)
		}
	}
	wg.Wait()
	in, out := []store.FleetRequest{}, []store.FleetRequest{}
	for _, x := range all {
		if x.Direction == "in" {
			in = append(in, x)
		} else {
			out = append(out, x)
		}
	}
	/* The disks a NAS could keep another panel's backups on (1.183.0),
	 * for the page to choose from when approving. */
	httpx.JSON(w, http.StatusOK, map[string]any{"in": in, "out": out, "disks": s.backupDisks(ctx)})
}

/* askAgain asks the panel asked how a request stands, and keeps the
 * answer. Not answering, it stands as it did. */
func (s *Server) askAgain(ctx context.Context, f *fleetState, x store.FleetRequest) store.FleetRequest {
	p, err := s.cfg.Store.Peer(ctx, x.Peer)
	if err != nil {
		return x
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var said requestSaid
	if err := s.askPeer(cctx, f, p, http.MethodGet, "/fleet/v1/requests/"+x.ID, nil, &said); err != nil {
		return x
	}
	switch said.State {
	case store.RequestWaiting, store.RequestApplying, store.RequestDone, store.RequestRefused:
	default:
		return x
	}
	if said.State != x.State || said.Problem != x.Problem {
		x.State, x.Problem, x.PeerName = said.State, cleanText(said.Problem, 200), p.Name
		if x.State == store.RequestDone || x.State == store.RequestRefused {
			x.DecidedAt = time.Now()
		}
		if said.Account != "" {
			x.Account = cleanText(said.Account, 28)
		}
		s.cfg.Store.PutFleetRequest(context.WithoutCancel(ctx), x)
	}
	// A share given: mounted here, for the apps (1.182.0).
	if x.Kind == KindShare && x.State == store.RequestDone && x.Mount == "" {
		x = s.mountShare(context.WithoutCancel(ctx), x)
	}
	return x
}

/* handleRequestAsk is POST /api/fleet/requests: ask a paired panel for
 * something -- a fixed address and a name, of the router. */
func (s *Server) handleRequestAsk(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	if f == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "no_fleet", "This panel has no fleet identity.")
		return
	}
	var in struct {
		To         string `json:"to"`
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		Write      bool   `json:"write"`
		Passphrase string `json:"passphrase"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || (in.Kind != KindAddress && in.Kind != KindShare && in.Kind != KindBackups) {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "Expected the panel to ask, and what for.")
		return
	}
	if in.Kind == KindShare {
		s.handleShareAsk(w, r, f, in.To, in.Name, in.Write)
		return
	}
	if in.Kind == KindBackups {
		s.handleBackupsAsk(w, r, f, in.To, in.Passphrase)
		return
	}
	in.Name = strings.ToLower(strings.TrimSpace(in.Name))
	if !hostLabel.MatchString(in.Name) {
		httpx.Fail(w, http.StatusBadRequest, "bad_name",
			"A name is letters, digits and dashes, up to 63, not starting or ending with a dash.")
		return
	}
	ctx := r.Context()
	p, err := s.cfg.Store.Peer(ctx, in.To)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_paired", "This panel is not paired with that one.")
		return
	}
	who := ""
	if u := httpx.User(ctx); u != nil {
		who = u.Username
	}
	id := newRequestID()
	var said requestSaid
	if err := s.askPeer(ctx, f, p, http.MethodPost, "/fleet/v1/requests",
		requestAsk{ID: id, Kind: in.Kind, Name: in.Name, By: who}, &said); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "not_asked", p.Name+" was not asked: "+err.Error())
		return
	}
	x := store.FleetRequest{ID: id, Direction: "out", Peer: p.Fingerprint, PeerName: p.Name, Kind: in.Kind,
		Name: in.Name, Address: cleanText(said.Address, 64), State: store.RequestWaiting, MadeBy: who, MadeAt: time.Now()}
	if err := s.cfg.Store.PutFleetRequest(ctx, x); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "failed", "Asked, but not kept here.")
		return
	}
	s.audit(ctx, store.AuditEntry{Actor: who, Action: "core.fleet.request", Target: p.Name, Result: store.ResultOK,
		RemoteAddr: s.clientIP(r), Detail: "asked " + p.Name + " for a fixed address, named " + in.Name})
	s.fleetChanged()
	httpx.JSON(w, http.StatusOK, x)
}

// requestIn is the request asked of this panel that a page names, waiting.
func (s *Server) requestIn(w http.ResponseWriter, r *http.Request) (store.FleetRequest, bool) {
	x, err := s.cfg.Store.FleetRequest(r.Context(), "in", r.PathValue("id"))
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "no_request", "This panel was not asked that.")
		return x, false
	}
	if x.State != store.RequestWaiting {
		httpx.Fail(w, http.StatusConflict, "answered", "That request has been answered.")
		return x, false
	}
	return x, true
}

/* handleRequestApprove is POST /api/fleet/requests/{id}/approve: the
 * reservation made, as any change to the DHCP settings is -- the band then
 * asks to keep it. */
func (s *Server) handleRequestApprove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if x, err := s.cfg.Store.FleetRequest(ctx, "in", r.PathValue("id")); err == nil && x.Kind != KindAddress {
		if x, ok := s.requestIn(w, r); ok {
			if x.Kind == KindShare {
				s.approveShare(w, r, x)
			} else {
				s.approveBackups(w, r, x)
			}
		}
		return
	}
	if !httpx.Grants(ctx).Can("dns.conf.write") {
		httpx.Fail(w, http.StatusForbidden, "forbidden", "Approving changes the DHCP settings, which this account may not.")
		return
	}
	x, ok := s.requestIn(w, r)
	if !ok {
		return
	}
	fail := func(problem string) {
		x.Problem = problem
		s.cfg.Store.PutFleetRequest(ctx, x)
		s.requestsChanged()
		httpx.Fail(w, http.StatusConflict, "not_made", problem)
	}
	m, err := s.dhcpModel(ctx)
	if err != nil {
		fail("The DHCP settings could not be read: " + err.Error())
		return
	}
	if why := nameTaken(m, x.Name, x.MAC); why != "" {
		fail(why)
		return
	}
	leases := []any{}
	for _, l := range listOf(m, "static_leases") {
		if !strings.EqualFold(field(l, "mac"), x.MAC) {
			leases = append(leases, l)
		}
	}
	m["static_leases"] = append(leases, map[string]any{"mac": x.MAC, "address": x.Address, "name": x.Name})
	actor := s.actorOf(r)
	var rendered struct {
		OK       bool            `json:"ok"`
		Body     string          `json:"body"`
		Model    json.RawMessage `json:"model"`
		Problems []struct {
			Reason string `json:"reason"`
		} `json:"problems"`
	}
	if err := s.cfg.Broker.Call(ctx, "dns.conf.render", m, actor, &rendered); err != nil {
		fail("Not made: " + err.Error())
		return
	}
	if !rendered.OK {
		why := "the settings would not be valid"
		if len(rendered.Problems) > 0 {
			why = rendered.Problems[0].Reason
		}
		fail("Not made: " + why + ".")
		return
	}
	note := x.PeerName + " asked for " + x.Address + ", named " + x.Name
	var info struct {
		Token string `json:"token"`
	}
	if err := s.cfg.Broker.Call(ctx, "dns.conf.commit",
		map[string]any{"body": rendered.Body, "model": rendered.Model, "note": note}, actor, &info); err != nil {
		fail("Not made: " + err.Error())
		return
	}
	x.State, x.Token, x.Problem = store.RequestApplying, info.Token, ""
	x.DecidedBy, x.DecidedAt = actor.User, time.Now()
	s.cfg.Store.PutFleetRequest(ctx, x)
	s.audit(ctx, store.AuditEntry{Actor: actor.User, Action: "core.fleet.request.approve", Target: x.PeerName,
		Result: store.ResultOK, RemoteAddr: actor.RemoteAddr, Detail: note})
	s.requestsChanged()
	x = s.settle(ctx, x) // made with no window to keep it in: done now
	httpx.JSON(w, http.StatusOK, x)
}

// handleRequestRefuse is POST /api/fleet/requests/{id}/refuse.
func (s *Server) handleRequestRefuse(w http.ResponseWriter, r *http.Request) {
	x, ok := s.requestIn(w, r)
	if !ok {
		return
	}
	actor := s.actorOf(r)
	x.State, x.Problem, x.DecidedBy, x.DecidedAt = store.RequestRefused, "", actor.User, time.Now()
	s.cfg.Store.PutFleetRequest(r.Context(), x)
	s.audit(r.Context(), store.AuditEntry{Actor: actor.User, Action: "core.fleet.request.refuse", Target: x.PeerName,
		Result: store.ResultOK, RemoteAddr: actor.RemoteAddr, Detail: x.PeerName + " asked for " + x.Address + ", named " + x.Name})
	s.requestsChanged()
	httpx.JSON(w, http.StatusOK, x)
}

/* handleRequestClose is POST /api/fleet/requests/{dir}/{id}/close: put
 * away on the Fleet page; Other panels keeps it. One asked of this panel
 * is put away once answered: until then it waits for somebody. */
func (s *Server) handleRequestClose(w http.ResponseWriter, r *http.Request) {
	dir := r.PathValue("dir")
	x, err := s.cfg.Store.FleetRequest(r.Context(), dir, r.PathValue("id"))
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "no_request", "There is no such request.")
		return
	}
	if dir == "in" && x.State == store.RequestWaiting {
		httpx.Fail(w, http.StatusConflict, "waiting", "It waits for an answer: approve it or refuse it.")
		return
	}
	x.Closed = true
	s.cfg.Store.PutFleetRequest(r.Context(), x)
	s.fleetChanged()
	httpx.JSON(w, http.StatusOK, x)
}

// writeFleetJSON is an answer on the fleet's side.
func writeFleetJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
