package api

import (
	"net/http"
	"sort"
	"strconv"
	"time"

	"panel/internal/httpx"
)

/* The devices at home, as the new app lists them (1.216.0; the "Panel
 * app: a new start" canvas, screens 7 and 8; the operator, 29 November):
 * what is on the Wi-Fi now, by whose it is or the room it is in; a new
 * one -- nobody's, no room, never sorted -- at the top until whoever
 * looks has seen the list once since it came, or a day has passed; and,
 * folded, what was here in the last week. Older ones are on the web
 * page's Network page only. */

const (
	seenThisWeek = 7 * 24 * time.Hour
	newForADay   = 24 * time.Hour
	devicesSeenK = "devices.seen." // + username: when they last looked at the list
)

type homeDevice struct {
	MAC      string `json:"mac"`
	Label    string `json:"label"`
	Kind     string `json:"kind,omitempty"`
	Person   int64  `json:"person,omitempty"`
	Room     string `json:"room,omitempty"`
	Free     bool   `json:"free,omitempty"`
	Phone    bool   `json:"phone,omitempty"`
	Here     bool   `json:"here"`
	LastSeen int64  `json:"last_seen,omitempty"`
	First    int64  `json:"first_seen,omitempty"`
	// Unsorted: nobody's, in no room, never placed on the Network page.
	Unsorted bool `json:"unsorted,omitempty"`
	// New: unsorted, and come since this account last looked, within a day: at the top.
	New bool `json:"new,omitempty"`
}

/* handleHouseholdDevices is GET /api/household/devices: {here, earlier,
 * rooms}. ?seen=1 marks the list as looked at by this account, so what is
 * new now stops being on top next time. */
func (s *Server) handleHouseholdDevices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	now := time.Now()
	labels := s.deviceLabels(ctx)
	given := s.givenLabels(ctx)
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	rooms, _ := s.cfg.Store.DeviceRooms(ctx)
	rules, _ := s.cfg.Store.DeviceRules(ctx)
	places, _ := s.cfg.Store.DevicePlaces(ctx)
	seen, err := s.cfg.Store.DevicesSeen(ctx)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "The devices could not be read: " + err.Error()})
		return
	}
	var looked int64
	if u != nil {
		if v, err := s.cfg.Store.HouseholdGet(ctx, devicesSeenK+u.Username); err == nil {
			looked, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	here, earlier := []homeDevice{}, []homeDevice{}
	roomSet := map[string]bool{}
	for _, room := range rooms {
		roomSet[room] = true
	}
	for _, d := range seen {
		if d.LastSeen.IsZero() || now.Sub(d.LastSeen) > seenThisWeek {
			continue
		}
		label := labels[d.MAC]
		if label == "" {
			label = "A device"
		}
		_, placed := places[d.MAC]
		x := homeDevice{MAC: d.MAC, Label: label, Kind: given[d.MAC].Kind, Person: owners[d.MAC], Room: rooms[d.MAC],
			Free: rules[d.MAC], Phone: looksLikePhone(given[d.MAC].Kind, label),
			Here: now.Sub(d.LastSeen) <= atHomeSeen, LastSeen: d.LastSeen.Unix()}
		if !d.FirstSeen.IsZero() {
			x.First = d.FirstSeen.Unix()
		}
		if x.Room != "" {
			x.Person = 0 // a room is for what is nobody's
		}
		x.Unsorted = x.Person == 0 && x.Room == "" && !placed
		x.New = x.Unsorted && x.First > looked && now.Sub(d.FirstSeen) <= newForADay
		if x.Here {
			here = append(here, x)
		} else {
			earlier = append(earlier, x)
		}
	}
	sort.SliceStable(here, func(i, j int) bool { return here[i].Label < here[j].Label })
	sort.SliceStable(earlier, func(i, j int) bool { return earlier[i].LastSeen > earlier[j].LastSeen })
	list := make([]string, 0, len(roomSet))
	for room := range roomSet {
		list = append(list, room)
	}
	sort.Strings(list)
	if r.URL.Query().Get("seen") == "1" && u != nil {
		s.cfg.Store.HouseholdSet(ctx, devicesSeenK+u.Username, strconv.FormatInt(now.Unix(), 10))
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "here": here, "earlier": earlier, "rooms": list})
}
