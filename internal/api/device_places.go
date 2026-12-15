package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* New devices (1.199.0; design/appliances.md, decisions 401-405): nothing
 * new is trusted until somebody says. Each device the panel finds is new
 * -- grey, under "New -- needs a look" -- until it is sorted: home's
 * (trusted), a thing (the Isolated network), a visitor's (Guest), or
 * blocked. Given to a person is sorted as home's; seen on the Guest
 * network, as a visitor's, and never asked about. Unsorted for a week, it
 * goes quieter: "Unsorted", still not trusted.
 *
 * Where the Isolated and Guest places put a device is the access point's
 * to do: from 1.223.0 the panel's MikroTik access points put it there by
 * its hardware address (apMoves). Blocked holds by the firewall. */

// quietAfter is how long a device is new before it is only unsorted (decision 402).
const quietAfter = 7 * 24 * time.Hour

// sortRow is one device as sorting sees it.
type sortRow struct {
	MAC       string    `json:"mac"`
	State     string    `json:"state"` // "new", "unsorted", "sorted"
	Place     string    `json:"place,omitempty"`
	Why       string    `json:"why,omitempty"` // "given", "a person's", "on Guest"
	Name      string    `json:"name,omitempty"`
	LastAddr  string    `json:"last_addr,omitempty"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// netIfaces is each network's interface, by its id ("isolated", "guest"), and whether it is on.
func (s *Server) netIfaces(ctx context.Context) (ifaces map[string]string, on map[string]bool) {
	ifaces, on = map[string]string{}, map[string]bool{}
	if s.cfg.Broker == nil {
		return
	}
	var st struct {
		Networks []struct {
			ID    string `json:"id"`
			On    bool   `json:"on"`
			Iface string `json:"iface"`
		} `json:"networks"`
		Unavailable string `json:"unavailable"`
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if s.cfg.Broker.Call(cctx, "core.networks.state", map[string]any{}, proto.Actor{User: "-"}, &st) != nil {
		return
	}
	for _, n := range st.Networks {
		ifaces[n.ID] = n.Iface
		on[n.ID] = n.On && st.Unavailable == ""
	}
	return
}

// deviceSorting is every device the panel has seen, sorted or not, the new first.
func (s *Server) deviceSorting(ctx context.Context, now time.Time) ([]sortRow, map[string]bool, error) {
	seen, err := s.cfg.Store.DevicesSeen(ctx)
	if err != nil {
		return nil, nil, err
	}
	places, err := s.cfg.Store.DevicePlaces(ctx)
	if err != nil {
		return nil, nil, err
	}
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	labels := s.givenLabels(ctx)
	ifaces, on := s.netIfaces(ctx)
	out := make([]sortRow, 0, len(seen))
	for _, d := range seen {
		r := sortRow{MAC: d.MAC, Name: d.Name, LastAddr: d.LastAddr, FirstSeen: d.FirstSeen, LastSeen: d.LastSeen}
		if l, ok := labels[d.MAC]; ok && labelOf(l) != "" {
			r.Name = labelOf(l)
		}
		switch p, ok := places[d.MAC]; {
		case ok:
			r.State, r.Place, r.Why = "sorted", p.Place, "given"
		case owners[d.MAC] != 0:
			r.State, r.Place, r.Why = "sorted", store.PlaceHome, "a person's"
		case d.LastIface != "" && d.LastIface == ifaces["guest"]:
			r.State, r.Place, r.Why = "sorted", store.PlaceGuest, "on Guest"
		case now.Sub(d.FirstSeen) < quietAfter:
			r.State = "new"
		default:
			r.State = "unsorted"
		}
		out = append(out, r)
	}
	rank := map[string]int{"new": 0, "unsorted": 1, "sorted": 2}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].State] != rank[out[j].State] {
			return rank[out[i].State] < rank[out[j].State]
		}
		if out[i].State != "sorted" {
			return out[i].FirstSeen.After(out[j].FirstSeen)
		}
		return false
	})
	return out, on, nil
}

func (s *Server) handleDevicePlaces(w http.ResponseWriter, r *http.Request) {
	rows, on, err := s.deviceSorting(r.Context(), time.Now())
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"unavailable": "The devices could not be read."})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"devices": rows, "networks": on,
		// The access points put devices on their network (1.223.0).
		"moves": s.apsMove(r.Context()), "quiet_after_days": int(quietAfter.Hours() / 24)})
}

func (s *Server) handleSetDevicePlace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MACs  []string `json:"macs"`
		Place string   `json:"place"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if len(req.MACs) == 0 || len(req.MACs) > 500 || (req.Place != "" && !store.ValidPlace(req.Place)) {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "which devices, and home, isolated, guest or blocked?"})
		return
	}
	ctx := r.Context()
	was, err := s.cfg.Store.DevicePlaces(ctx)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "the devices could not be read"})
		return
	}
	macs := make([]string, 0, len(req.MACs))
	for _, m := range req.MACs {
		macs = append(macs, strings.ToLower(strings.TrimSpace(m)))
	}
	u := httpx.User(ctx)
	if err := s.cfg.Store.SetDevicePlaces(ctx, macs, req.Place, u.Username, time.Now()); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
		return
	}
	/* Blocked holds at once: no internet, as "Never the internet" does.
	 * Sorted out of blocked, it is given back. */
	var problems []string
	for _, m := range macs {
		blockNow, wasBlocked := req.Place == store.PlaceBlocked, was[m].Place == store.PlaceBlocked
		if blockNow == wasBlocked {
			continue
		}
		if s.cfg.Broker == nil {
			problems = append(problems, "the firewall cannot be reached")
			continue
		}
		var out map[string]any
		if err := s.cfg.Broker.Call(ctx, "core.offline.set", map[string]any{"mac": m, "off": blockNow}, s.actorOf(r), &out); err != nil {
			problems = append(problems, m+": "+brokerProblem(err))
		} else if out["ok"] == false {
			if p, _ := out["problem"].(string); p != "" {
				problems = append(problems, p)
			}
		}
	}
	// The access points put it on its network now (1.223.0).
	if p := s.apMoves(ctx, s.actorOf(r)); p != "" {
		problems = append(problems, p)
	}
	detail := placeWords(req.Place)
	if len(macs) > 1 {
		detail = strconv.Itoa(len(macs)) + " devices: " + detail
	}
	s.hhAudit(r, "core.device.place", strings.Join(macs, " "), detail, true, "")
	s.nudgeHome("core/newdevices")
	if len(problems) > 0 {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "problem": "Sorted, but: " + strings.Join(problems, "; ")})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* apMoves hands the access points every device sorted as a thing or a
 * visitor's, by hardware address (1.223.0; the broker's ap_networks.go):
 * the whole list, so a device sorted back is taken off. Nothing when the
 * Access points module is off; otherwise what went wrong, in words. */
func (s *Server) apMoves(ctx context.Context, actor proto.Actor) string {
	if s.cfg.Broker == nil {
		return ""
	}
	places, err := s.cfg.Store.DevicePlaces(ctx)
	if err != nil {
		return "the access points could not be told"
	}
	moves := map[string]string{}
	for mac, p := range places {
		switch p.Place {
		case store.PlaceIsolated:
			moves[mac] = "isolated"
		case store.PlaceGuest:
			moves[mac] = "guest"
		}
	}
	var out struct {
		Problem string `json:"problem"`
	}
	cctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	if err := s.cfg.Broker.Call(cctx, "ap.moves.set", map[string]any{"moves": moves}, actor, &out); err != nil {
		var e *proto.Error
		if errors.As(err, &e) && (e.Code == proto.CodeNotEnabled || e.Code == proto.CodeNoVerb || e.Code == proto.CodeDenied) {
			return ""
		}
		return "the access points: " + brokerProblem(err)
	}
	if out.Problem != "" {
		return "the access points: " + out.Problem
	}
	return ""
}

// apsMove: there are access points to put devices on their networks.
func (s *Server) apsMove(ctx context.Context) bool {
	g, ok := s.apGuest(ctx)
	return ok && g.APs > 0
}

// apGuestState is the broker's ap.guest.
type apGuestState struct {
	Guest struct {
		On         bool   `json:"on"`
		SSID       string `json:"ssid"`
		Passphrase string `json:"passphrase"`
	} `json:"guest"`
	Networks map[string]bool `json:"networks"`
	APs      int             `json:"aps"`
}

// apGuest is Wi-Fi for guests as the access points give it; false when the module is off.
func (s *Server) apGuest(ctx context.Context) (apGuestState, bool) {
	var g apGuestState
	if s.cfg.Broker == nil {
		return g, false
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if s.cfg.Broker.Call(cctx, "ap.guest", map[string]any{}, proto.Actor{User: "-"}, &g) != nil {
		return g, false
	}
	return g, true
}

// placeWords is a place as the pages and the trail say it.
func placeWords(p string) string {
	switch p {
	case store.PlaceHome:
		return "home's, trusted"
	case store.PlaceIsolated:
		return "a thing, on the Isolated network"
	case store.PlaceGuest:
		return "a visitor's, on Guest"
	case store.PlaceBlocked:
		return "blocked"
	}
	return "new again"
}

/* newDevicesCard is Home's: under Worth a look while a device is new, for
 * who may sort them; a quiet line for the unsorted. */
func (s *Server) newDevicesCard(ctx context.Context) cards.Card {
	c := cards.Card{Type: cards.TypeList, Level: cards.LevelGood, List: &cards.List{Rows: []cards.Row{}}}
	rows, _, err := s.deviceSorting(ctx, time.Now())
	if err != nil {
		c.List.Empty = "The devices could not be read."
		return c
	}
	fresh, unsorted := 0, 0
	for _, r := range rows {
		switch r.State {
		case "new":
			fresh++
			if len(c.List.Rows) < 5 {
				name := r.Name
				if name == "" {
					name = "A device"
				}
				detail := r.MAC
				if r.LastAddr != "" {
					detail = r.LastAddr + " · " + r.MAC
				}
				c.List.Rows = append(c.List.Rows, cards.Row{Name: name, Detail: detail, Link: "m/net",
					When: r.FirstSeen.UTC().Format(time.RFC3339)})
			}
		case "unsorted":
			unsorted++
		}
	}
	switch {
	case fresh == 1:
		c.Level, c.Msg = cards.LevelWarn, "A new device to sort"
	case fresh > 1:
		c.Level, c.Msg = cards.LevelWarn, strconv.Itoa(fresh)+" new devices to sort"
	default:
		c.List.Empty = "Every device is sorted."
	}
	if unsorted > 0 {
		c.Note = strconv.Itoa(unsorted) + " unsorted"
	}
	return c
}
