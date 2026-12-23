package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"panel/internal/httpx"
	"panel/internal/owners"
	"panel/internal/purpose"
	"panel/internal/store"
)

/* The Network page's connections (1.156.0; design/appliances.md,
 * decisions 252-253 and 265-268).
 *
 * The net module knows each connection, its device and the name a device
 * asked for its far end (GET /flows). This adds what only the core has:
 * who owns the far end (the owner list, internal/owners, fetched here
 * weekly), what the device is called here and whose it is, what somebody
 * has called a far end ("Yes, call it..."), and the guess at what it is for
 * (internal/purpose). The page groups and searches; this says. */

// connView is one connection as the page reads it.
type connView struct {
	ID    uint32 `json:"id,omitempty"`
	Dir   string `json:"dir"`
	Proto string `json:"proto"`
	// The house's end.
	Device     string `json:"device,omitempty"` // its address; "" for this panel
	MAC        string `json:"mac,omitempty"`
	DeviceName string `json:"device_name"` // what to call it
	Kind       string `json:"kind,omitempty"`
	Person     string `json:"person,omitempty"`
	LocalPort  uint16 `json:"local_port,omitempty"`
	// The far end.
	Far     string `json:"far"`
	FarPort uint16 `json:"far_port,omitempty"`
	Name    string `json:"name,omitempty"` // as a device asked for it
	Owner   string `json:"owner,omitempty"`
	ASN     int    `json:"asn,omitempty"`
	Country string `json:"country,omitempty"`
	// Key is how a name given for it is kept: "name:" or "addr:".
	Key   string `json:"key"`
	Given string `json:"given,omitempty"` // what somebody called it here
	/* 1.230.0: the key the name was found under -- a name given for the
	 * whole site is "site:rustoria.uk" -- what it was said to be, and the
	 * site, for "For all of rustoria.uk". */
	GivenKey  string `json:"given_key,omitempty"`
	GivenKind string `json:"given_kind,omitempty"`
	Site      string `json:"site,omitempty"`
	purpose.Guess
	Down     uint64   `json:"down"`
	Up       uint64   `json:"up"`
	Counted  bool     `json:"counted"`
	RateDown *float64 `json:"rate_down,omitempty"`
	RateUp   *float64 `json:"rate_up,omitempty"`
	Start    int64    `json:"start,omitempty"`
	// Blocked: this device is kept from this far end (1.157.0; blocks.go).
	Blocked bool `json:"blocked,omitempty"`
}

// flowsReply is the net module's /flows.
type flowsReply struct {
	Unavailable string `json:"unavailable"`
	Flows       []struct {
		ID         uint32   `json:"id"`
		Dir        string   `json:"dir"`
		Proto      string   `json:"proto"`
		Device     string   `json:"device"`
		MAC        string   `json:"mac"`
		DeviceName string   `json:"device_name"`
		Kind       string   `json:"kind"`
		LocalPort  uint16   `json:"local_port"`
		Far        string   `json:"far"`
		FarPort    uint16   `json:"far_port"`
		Name       string   `json:"name"`
		Down       uint64   `json:"down"`
		Up         uint64   `json:"up"`
		Counted    bool     `json:"counted"`
		RateDown   *float64 `json:"rate_down"`
		RateUp     *float64 `json:"rate_up"`
		Start      int64    `json:"start"`
	} `json:"flows"`
	Counting bool   `json:"counting"`
	Starts   bool   `json:"starts"`
	Names    string `json:"names"`
	Named    int    `json:"named"`
	// All is what the module says of every connection when it lists the busiest (1.188.0).
	All *struct {
		Total    int      `json:"total"`
		Devices  int      `json:"devices"`
		RateDown *float64 `json:"rate_down,omitempty"`
		RateUp   *float64 `json:"rate_up,omitempty"`
	} `json:"all,omitempty"`
}

/* connectionsMost is how many connections the Network page is given,
 * busiest first (1.188.0). It was every one: tens of thousands on a busy
 * house, decoded, named and encoded again every five seconds while the
 * page was open, tens of megabytes each time. The page searches what it is
 * given and lists 300 at a time; what it says of all of them -- how many
 * devices, how fast -- comes from the module's count of every one. */
const connectionsMost = 1000

// farKey is how a far end is known for a name given to it.
func farKey(name, addr string) string {
	if name != "" {
		return "name:" + strings.ToLower(name)
	}
	return "addr:" + addr
}

/* givenFor is the name given for a far end (1.230.0): for its exact name
 * or address first, else for its whole site. */
func givenFor(given map[string]store.FarName, key, site string) (string, store.FarName, bool) {
	if g, ok := given[key]; ok {
		return key, g, true
	}
	if site != "" {
		if g, ok := given["site:"+site]; ok {
			return "site:" + site, g, true
		}
	}
	return "", store.FarName{}, false
}

// kindWords say what a name was said to be, in its basis.
var kindWords = map[string]string{"games": "a game", "video": "video", "music": "music", "calls": "calls",
	"social": "social", "shopping": "banking or shopping"}

// kindDoing is a named far end's row: "Playing Rustoria".
func kindDoing(kind, name string) string {
	switch kind {
	case purpose.Games:
		return "Playing " + name
	case purpose.Video:
		return "Watching " + name
	case purpose.Music:
		return "Listening to " + name
	}
	return name
}

/* connections joins the module's flows with the core's knowledge. owner
 * and given are passed in so a test can say them. */
func connections(reply flowsReply, owner func(netip.Addr) (owners.Owner, bool), seen map[string]store.DeviceSeen,
	whose map[string]string, given map[string]store.FarName) []connView {
	out := make([]connView, 0, len(reply.Flows))
	for _, f := range reply.Flows {
		v := connView{ID: f.ID, Dir: f.Dir, Proto: f.Proto, Device: f.Device, MAC: f.MAC, Kind: f.Kind,
			LocalPort: f.LocalPort, Far: f.Far, FarPort: f.FarPort, Name: f.Name, Down: f.Down, Up: f.Up,
			Counted: f.Counted, RateDown: f.RateDown, RateUp: f.RateUp, Start: f.Start}
		mac := strings.ToLower(f.MAC)
		switch {
		case f.Device == "":
			v.DeviceName = "This panel"
		case seen[mac].Name != "":
			v.DeviceName = seen[mac].Name
		case f.DeviceName != "":
			v.DeviceName = f.DeviceName
		case f.Kind != "":
			v.DeviceName = f.Kind
		default:
			v.DeviceName = f.Device
		}
		v.Person = whose[mac]
		if a, err := netip.ParseAddr(f.Far); err == nil && owner != nil {
			if o, ok := owner(a); ok {
				v.Owner, v.ASN, v.Country = owners.Short(o), o.ASN, o.Country
				if v.Owner == "" {
					v.Owner = o.Name
				}
				v.Guess = purpose.Classify(purpose.In{Name: f.Name, Owner: o.Name, Proto: f.Proto, Port: f.FarPort, Dir: f.Dir, Local: f.LocalPort, Addr: f.Far})
			}
		}
		if v.Group == "" {
			v.Guess = purpose.Classify(purpose.In{Name: f.Name, Proto: f.Proto, Port: f.FarPort, Dir: f.Dir, Local: f.LocalPort, Addr: f.Far})
		}
		v.Key = farKey(f.Name, f.Far)
		if f.Name != "" {
			v.Site = purpose.Site(f.Name)
		}
		if key, g, ok := givenFor(given, v.Key, v.Site); ok {
			v.Given, v.GivenKey, v.GivenKind = g.Name, key, g.Kind
			v.Known = true
			v.Service, v.Doing = g.Name, kindDoing(g.Kind, g.Name)
			if g.Kind != "" {
				v.Group = g.Kind
			} else if v.Group == purpose.Unknown {
				v.Group = purpose.Browsing
			}
			v.Basis = "Called " + g.Name + " here"
			if w := kindWords[g.Kind]; w != "" {
				v.Basis += ", " + w
			}
			if g.SetBy != "" {
				v.Basis += ", by " + g.SetBy
			}
			v.Basis += "."
			if strings.HasPrefix(key, "site:") {
				v.Basis += " For all of " + v.Site + "."
			}
		}
		out = append(out, v)
	}
	return out
}

// handleConnections is GET /api/connections.
func (s *Server) handleConnections(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var reply flowsReply
	if err := s.moduleGetAs(ctx, "net", "/flows?limit="+strconv.Itoa(connectionsMost), "net.access", &reply); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"unavailable": "The network module is not answering: " + err.Error()})
		return
	}
	if reply.Unavailable != "" {
		httpx.JSON(w, http.StatusOK, map[string]any{"unavailable": reply.Unavailable, "names": reply.Names})
		return
	}
	seen := map[string]store.DeviceSeen{}
	if devs, err := s.cfg.Store.DevicesSeen(ctx); err == nil {
		for _, d := range devs {
			seen[strings.ToLower(d.MAC)] = d
		}
	}
	whose := s.deviceWhose(ctx)
	given, _ := s.cfg.Store.FarNames(ctx)
	var lookup func(netip.Addr) (owners.Owner, bool)
	ownerState := map[string]any{"on": false}
	if s.owners != nil {
		lookup = s.owners.Lookup
		st := s.owners.Now()
		ownerState = map[string]any{"on": true, "ranges": st.Ranges, "problem": st.LastError}
		if !st.LastOK.IsZero() {
			ownerState["fetched"] = st.LastOK.Unix()
		}
	}
	conns := connections(reply, lookup, seen, whose, given)
	sayVPN(conns, s.vpnNow(ctx)) // the VPN's devices, and the tunnel (1.186.0)
	/* Which are blocked, and whether this machine can block (1.157.0):
	 * the drawer says "Let it through" for one already blocked. */
	bst, _ := s.blocks(ctx)
	blocked := bst.set()
	for i := range conns {
		conns[i].Blocked = conns[i].MAC != "" && blocked[strings.ToLower(conns[i].MAC)+" "+conns[i].Key]
	}
	groups := make([]map[string]string, 0, len(purpose.Groups))
	for _, g := range purpose.Groups {
		groups = append(groups, map[string]string{"id": g.ID, "title": g.Title})
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"connections": conns, "groups": groups,
		"counting": reply.Counting, "starts": reply.Starts,
		"names": reply.Names, "named": reply.Named, "owners": ownerState,
		"can_block": bst.Available,
		"all":       reply.All,
	})
}

type farNameReq struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Kind string `json:"kind"` // 1.230.0: games, video ... or "" for as panel guessed
	/* Site: for the whole site of a "name:" key -- rustoria.uk for
	 * eu1.rustoria.uk. The name for the one name, if there was one, goes:
	 * the site's covers it. */
	Site bool `json:"site"`
	// Was: the key it was named under before, taken away when it isn't this one.
	Was string `json:"was"`
}

// handleFarName is POST /api/connections/name: "Yes, call it..." (decision 268).
func (s *Server) handleFarName(w http.ResponseWriter, r *http.Request) {
	var req farNameReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	u := httpx.User(r.Context())
	by := ""
	if u != nil {
		by = u.Username
	}
	if req.Site && strings.HasPrefix(req.Key, "name:") {
		req.Key = "site:" + purpose.Site(strings.TrimPrefix(req.Key, "name:"))
	}
	err := s.cfg.Store.SetFarName(r.Context(), req.Key, req.Name, req.Kind, by, time.Now())
	if err == nil && req.Was != "" && req.Was != req.Key && strings.TrimSpace(req.Name) != "" {
		_ = s.cfg.Store.SetFarName(r.Context(), req.Was, "", "", by, time.Now())
	}
	if errors.Is(err, store.ErrFarName) {
		httpx.Fail(w, http.StatusBadRequest, "bad_name", "A name is 1 to 40 characters on one line, and one of the kinds offered.")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", "The name could not be kept.")
		return
	}
	action := "core.connections.name"
	detail := req.Name
	if w := kindWords[req.Kind]; w != "" {
		detail += " (" + w + ")"
	}
	if strings.TrimSpace(req.Name) == "" {
		action, detail = "core.connections.unname", ""
	}
	entry := store.AuditEntry{Actor: by, Action: action, Target: req.Key, Detail: detail,
		RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(r.Context()), Result: store.ResultOK}
	if u != nil {
		entry.ActorID = &u.ID
	}
	s.audit(r.Context(), entry)
	b, _ := json.Marshal(map[string]any{"ok": true})
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

/* refreshOwners fetches the owner list when it is due: a week after the
 * last good fetch, a day after a failed one. */
func (s *Server) refreshOwners(ctx context.Context) {
	if s.owners == nil || !s.owners.Due(time.Now()) || !s.ownersBusy.CompareAndSwap(false, true) {
		return
	}
	defer s.ownersBusy.Store(false)
	if err := s.owners.Fetch(ctx, time.Now()); err != nil {
		s.cfg.Logger.Printf("owners: %v", err)
		return
	}
	s.cfg.Logger.Printf("owners: %d ranges", s.owners.Now().Ranges)
}
