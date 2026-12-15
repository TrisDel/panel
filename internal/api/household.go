package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"panel/internal/cards"
	"panel/internal/hostapdconf"
	"panel/internal/httpx"
	"panel/internal/qr"
	"panel/internal/store"
)

/* The household page (1.125.0; design/appliances.md, decisions 145-151,
 * the operator's choices of a mix of two designs): one answer -- is
 * everything at home working -- who is at home, by person, and four safe
 * buttons: restart the internet connection (and, when that did not help,
 * the router), let ads through for fifteen minutes, and tell the person
 * who looks after it that something is wrong.
 *
 * For the "household" role (core.household.read and .act), which sees
 * this page and nothing else; an administrator has it in the menu. */

const (
	hhAdsUntil  = "ads_until"       // Unix seconds: blocking comes back then
	hhAdsBy     = "ads_by"          // who let ads through
	hhConnAt    = "conn_restart_at" // Unix seconds: the last connection restart
	hhConnBy    = "conn_restart_by"
	hhRebootAt  = "reboot_at"
	hhTellAt    = "tell_at"
	adsPause    = 15 * time.Minute
	atHomeSeen  = 10 * time.Minute // "at home": seen this recently (the operator's answer)
	retryWindow = 15 * time.Minute // a connection restart this recent, and still down: offer the router
	connGap     = time.Minute      // one connection restart at a time
	rebootGap   = 10 * time.Minute // a worried tap-tap-tap does not keep it rebooting
	rebootShown = 4 * time.Minute  // the page says "restarting" this long after one
	tellGap     = 2 * time.Minute
	peerOnline  = 90 * time.Second // as the Panels page counts it
	// peerFailFresh: how long a failed asking stands (1.125.2); the page asks again at every poll.
	peerFailFresh = 2 * time.Minute
)

// hhStatus is the page's answer.
type hhStatus struct {
	State string `json:"state"` // well, warn, down, retry, unknown, restarting
	Title string `json:"title"`
	Sub   string `json:"sub"`
	Offer string `json:"offer,omitempty"` // "connection" or "router": the button the answer offers
}

// hhIn is what the answer is worked out from.
type hhIn struct {
	Now           time.Time
	InternetKnown bool
	Reachable     bool
	ConnAt        time.Time // the last connection restart
	RebootAt      time.Time // the last router restart
	Offline       []string  // paired panels not answering
	// Health is the closer look's checks (1.144.0, health.go).
	Health []healthCheck
}

/* householdStatus is the answer, the internet first: a line that is down
 * is what she opened the page for. Whose problem it is, where that can be
 * told: the router answers the page, so "the router is fine" holds
 * whenever the page shows at all; what it cannot reach is the provider's
 * side. After a connection restart that did not help, the router's
 * restart is offered -- never before (the operator: the big hammer only
 * when the small one failed). */
func householdStatus(in hhIn) hhStatus {
	/* The closer look (1.144.0): an uplink cable out says so before
	 * "your provider isn't answering", which it is not; a line that
	 * answers to the gateway but not beyond, or DNS that does not answer,
	 * is down though the probe to the gateway is fine; the warnings come
	 * after the internet's own state and before the other panels. */
	probs := healthProblems(in.Health)
	var cable, bad, warn *healthCheck
	for i := range probs {
		p := &probs[i]
		switch {
		case p.Area == "cables" && p.Level == cards.LevelBad && cable == nil:
			cable = p
		case p.Level == cards.LevelBad && bad == nil:
			bad = p
		case p.Level != cards.LevelBad && warn == nil:
			warn = p
		}
	}
	more := func(st hhStatus) hhStatus {
		if n := len(probs) - 1; n == 1 {
			st.Sub += " One more thing needs a look."
		} else if n > 1 {
			st.Sub += fmt.Sprintf(" %d more things need a look.", n)
		}
		return st
	}
	switch {
	case !in.RebootAt.IsZero() && in.Now.Sub(in.RebootAt) < rebootShown && !in.Reachable:
		return hhStatus{State: "restarting", Title: "The router has just restarted",
			Sub: "The internet should be back in a moment."}
	case cable != nil:
		return more(hhStatus{State: "down", Title: cable.Title, Sub: cable.Sub})
	case !in.InternetKnown:
		return hhStatus{State: "unknown", Title: "The internet can't be checked right now",
			Sub: "The router is answering, but cannot tell whether the internet is."}
	case !in.Reachable && !in.ConnAt.IsZero() && in.Now.Sub(in.ConnAt) < retryWindow:
		return hhStatus{State: "retry", Title: "The internet still isn't working",
			Sub: "Restarting the connection didn't help.", Offer: "router"}
	case !in.Reachable:
		return hhStatus{State: "down", Title: "The internet isn't working",
			Sub: "Everything at home is fine, but your provider isn't answering.", Offer: "connection"}
	case bad != nil && !in.ConnAt.IsZero() && in.Now.Sub(in.ConnAt) < retryWindow:
		return more(hhStatus{State: "retry", Title: bad.Title, Sub: bad.Sub + " Restarting the connection didn't help.", Offer: "router"})
	case bad != nil:
		return more(hhStatus{State: "down", Title: bad.Title, Sub: bad.Sub, Offer: "connection"})
	case warn != nil:
		return more(hhStatus{State: "warn", Title: warn.Title, Sub: warn.Sub})
	case len(in.Offline) > 0:
		who := in.Offline[0]
		if len(in.Offline) > 1 {
			who = strings.Join(in.Offline[:len(in.Offline)-1], ", ") + " and " + in.Offline[len(in.Offline)-1]
		}
		verb := " isn't answering."
		if len(in.Offline) > 1 {
			verb = " aren't answering."
		}
		return hhStatus{State: "warn", Title: "Almost everything is working",
			Sub: "The internet is fine; " + who + verb}
	}
	return hhStatus{State: "well", Title: "Everything at home is working", Sub: "Checked a moment ago"}
}

// hhDevice is a device as the page names it.
type hhDevice struct {
	MAC   string `json:"mac"`
	Label string `json:"label"`
}

// hhPerson is a person at home now.
type hhPerson struct {
	ID      int64      `json:"id"`
	Name    string     `json:"name"`
	Colour  string     `json:"colour"`
	You     bool       `json:"you,omitempty"`
	Devices []hhDevice `json:"devices"`
}

// netPulseDevices is what this tier reads of net's /pulse: what each device probably is.
type netPulseDevices struct {
	Devices []struct {
		MAC    string `json:"mac"`
		Name   string `json:"name"`
		Device *struct {
			Kind string `json:"kind"`
		} `json:"device"`
	} `json:"devices"`
}

/* atHome is who is at home: every device seen within atHomeSeen, under
 * the person it belongs to, the rest under the house. A device is called
 * what it probably is ("iPhone"), else the name it gave, else "a device".
 * People first by name, the requester's own marked; nobody with nothing
 * at home. */
func atHome(now time.Time, seen []store.DeviceSeen, owners map[string]int64, people []store.Person,
	kinds map[string]string, username string) ([]hhPerson, []hhDevice) {
	byID := map[int64]*hhPerson{}
	for _, p := range people {
		byID[p.ID] = &hhPerson{ID: p.ID, Name: p.Name, Colour: p.Colour,
			You: p.Username != "" && p.Username == username, Devices: []hhDevice{}}
	}
	house := []hhDevice{}
	for _, d := range seen {
		if d.LastSeen.IsZero() || now.Sub(d.LastSeen) > atHomeSeen {
			continue
		}
		label := kinds[d.MAC]
		if label == "" {
			label = d.Name
		}
		if label == "" {
			label = "a device"
		}
		dev := hhDevice{MAC: d.MAC, Label: label}
		if p := byID[owners[d.MAC]]; p != nil {
			p.Devices = append(p.Devices, dev)
		} else {
			house = append(house, dev)
		}
	}
	out := []hhPerson{}
	for _, p := range people {
		if hp := byID[p.ID]; len(hp.Devices) > 0 {
			sort.Slice(hp.Devices, func(i, j int) bool { return hp.Devices[i].Label < hp.Devices[j].Label })
			out = append(out, *hp)
		}
	}
	sort.Slice(house, func(i, j int) bool { return house[i].Label < house[j].Label })
	return out, house
}

/* lastSeenOf is when each person was last seen (1.204.0, decision 416):
 * the latest of their devices' sightings, for the page's "Away · last
 * seen 16:40". By person id, as the page's JSON keys them; a person with
 * no device ever seen isn't there, and the page says just "Away". */
func lastSeenOf(seen []store.DeviceSeen, owners map[string]int64) map[string]int64 {
	out := map[string]int64{}
	for _, d := range seen {
		id, ok := owners[d.MAC]
		if !ok || d.LastSeen.IsZero() {
			continue
		}
		k := strconv.FormatInt(id, 10)
		if t := d.LastSeen.Unix(); t > out[k] {
			out[k] = t
		}
	}
	return out
}

func (s *Server) hhTime(ctx context.Context, k string) time.Time {
	v, _ := s.cfg.Store.HouseholdGet(ctx, k)
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

func (s *Server) hhSetTime(ctx context.Context, k string, t time.Time) {
	v := ""
	if !t.IsZero() {
		v = strconv.FormatInt(t.Unix(), 10)
	}
	if err := s.cfg.Store.HouseholdSet(context.WithoutCancel(ctx), k, v); err != nil {
		s.cfg.Logger.Printf("household: %s: %v", k, err)
	}
}

// adsAvailable: there is something to let through -- the resolver is
// here and some list is on.
func (s *Server) adsAvailable(ctx context.Context) bool {
	if s.cfg.Modules == nil {
		return false
	}
	if mod, ok := s.cfg.Modules.Get("dns"); !ok || !mod.Enabled {
		return false
	}
	lists, err := s.cfg.Store.Blocklists(ctx)
	if err != nil {
		return false
	}
	for _, b := range lists {
		if b.Enabled {
			return true
		}
	}
	return false
}

// adsPaused: ads are being let through now.
func (s *Server) adsPaused(ctx context.Context) bool {
	u := s.hhTime(ctx, hhAdsUntil)
	return !u.IsZero() && time.Now().Before(u)
}

/* pauseBlocklists sets every list's file aside (x.conf -> x.conf.paused,
 * which dnsmasq's conf-dir filter does not read) and tells the resolver;
 * resumeBlocklists puts them back. A list fetched meanwhile is written
 * set aside too (fetchOne). */
func (s *Server) pauseBlocklists(ctx context.Context) error {
	files, _ := filepath.Glob(filepath.Join(s.cfg.BlocklistDir, "*.conf"))
	for _, f := range files {
		if err := os.Rename(f, f+".paused"); err != nil {
			return err
		}
	}
	s.reloadResolver(ctx)
	return nil
}

func (s *Server) resumeBlocklists(ctx context.Context) {
	files, _ := filepath.Glob(filepath.Join(s.cfg.BlocklistDir, "*.conf.paused"))
	for _, f := range files {
		live := strings.TrimSuffix(f, ".paused")
		if _, err := os.Stat(live); err == nil {
			os.Remove(f) // a fresher one is already in place
			continue
		}
		if err := os.Rename(f, live); err != nil {
			s.cfg.Logger.Printf("household: could not put %s back: %v", filepath.Base(live), err)
		}
	}
	s.reloadResolver(ctx)
}

/* householdTick puts blocking back when the fifteen minutes are up -- on
 * the presence ticker, and at start, so a restart in the middle does not
 * leave ads let through for good. */
func (s *Server) householdTick(ctx context.Context) {
	u := s.hhTime(ctx, hhAdsUntil)
	if u.IsZero() || time.Now().Before(u) {
		return
	}
	s.resumeBlocklists(ctx)
	s.hhSetTime(ctx, hhAdsUntil, time.Time{})
	s.addMoment(ctx, store.Moment{Source: "core", Kind: "household", Level: "good",
		Text: "Ads are blocked again", Link: "household"})
}

// whoName is how a person is named in a moment: their display name, else their account.
func whoName(u *store.User) string {
	if u == nil {
		return "Somebody"
	}
	if strings.TrimSpace(u.DisplayName) != "" {
		return strings.TrimSpace(u.DisplayName)
	}
	return u.Username
}

/* adminName is who "Something isn't working" tells, as the button names
 * them: the first administrator's first name (the oldest enabled admin
 * account, by display name, else its username); "the administrator" when
 * there is none to name. */
func (s *Server) adminName(ctx context.Context) string {
	users, err := s.cfg.Store.ListUsers(ctx)
	if err != nil {
		return "the administrator"
	}
	for _, x := range users {
		if x.Disabled || !slices.Contains(x.Roles, "admin") {
			continue
		}
		if f := strings.Fields(x.DisplayName); len(f) > 0 {
			return f[0]
		}
		return x.Username
	}
	return "the administrator"
}

/* peerNotAnswering: not seen lately, and the last time it was asked --
 * after it was last seen, and not long ago -- it did not answer. A panel
 * merely not asked lately is not said to be away. */
func peerNotAnswering(now, lastSeen, failed time.Time) bool {
	if lastSeen.IsZero() || now.Sub(lastSeen) <= peerOnline {
		return false
	}
	return !failed.IsZero() && failed.After(lastSeen) && now.Sub(failed) < peerFailFresh
}

// panelsNotAnswering asks the paired panels again and names those whose last asking failed.
func (s *Server) panelsNotAnswering(ctx context.Context, now time.Time) []string {
	f := s.fleetReady()
	if f == nil {
		return nil
	}
	s.startPeerReads(context.WithoutCancel(ctx), f, false)
	peers, err := s.cfg.Store.Peers(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, p := range peers {
		if peerNotAnswering(now, p.LastSeen, f.failedAt(p.Fingerprint)) {
			out = append(out, p.Name)
		}
	}
	return out
}

// householdState gathers the page.
func (s *Server) householdState(ctx context.Context, u *store.User) map[string]any {
	now := time.Now()
	in := hhIn{Now: now, ConnAt: s.hhTime(ctx, hhConnAt), RebootAt: s.hhTime(ctx, hhRebootAt)}
	var reach struct {
		Reachable bool   `json:"reachable"`
		Detail    string `json:"detail"`
	}
	if err := s.moduleGetAs(ctx, "net", "/reachability", "net.access", &reach); err == nil {
		in.InternetKnown, in.Reachable = true, reach.Reachable
	}
	/* The other panels (1.125.2). Their last_seen is kept fresh only while
	 * somebody has the Panels page open, so "not seen for 90 seconds" read
	 * as "not answering" every few minutes on the operator's router, of a
	 * media box that was fine. So the page asks them itself, in the
	 * background (those asked in the last 20 s are skipped), and a panel
	 * is said not to answer only when the last asking failed. */
	in.Offline = s.panelsNotAnswering(ctx, now)
	in.Health = s.healthNow()
	st := householdStatus(in)

	kinds := map[string]string{}
	var pulse netPulseDevices
	if err := s.moduleGetAs(ctx, "net", "/pulse", "net.access", &pulse); err == nil {
		for _, d := range pulse.Devices {
			if d.Device != nil && d.Device.Kind != "" {
				kinds[d.MAC] = d.Device.Kind
			} else if d.Name != "" {
				kinds[d.MAC] = d.Name
			}
		}
	}
	// A name or kind somebody gave wins over the guess (1.197.0).
	for mac, l := range s.givenLabels(ctx) {
		if w := labelOf(l); w != "" {
			kinds[mac] = w
		}
	}
	seen, _ := s.cfg.Store.DevicesSeen(ctx)
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	people, _ := s.cfg.Store.People(ctx)
	username := ""
	if u != nil {
		username = u.Username
	}
	home, house := atHome(now, seen, owners, people, kinds, username)

	ads := map[string]any{"available": s.adsAvailable(ctx)}
	if until := s.hhTime(ctx, hhAdsUntil); !until.IsZero() && now.Before(until) {
		ads["until"] = until.Unix()
		ads["minutes_left"] = int((until.Sub(now) + time.Minute - time.Second) / time.Minute)
	}
	return map[string]any{
		"you":    whoName(u),
		"tell":   s.adminName(ctx),
		"status": st,
		"people": home,
		"house":  house,
		// When each person was last seen, for those away (1.204.0).
		"last_seen": lastSeenOf(seen, owners),
		"ads":       ads,
		"pause":     s.householdPauses(ctx, u),
		// Asks for more time, open or just answered (notify.go, 1.205.0).
		"asks":       s.asksView(ctx),
		"may_answer": u != nil && s.answersAsks(ctx, *u),
		// Says whose devices are, names them, puts them in rooms (1.216.1).
		"may_sort": s.sortsDevices(ctx, u),
		// How much of the internet is in use now, and by what (1.217.0).
		"usage":   s.usageView(ctx),
		"checked": now.Unix(),
		// Every check with its figures, for who may read the machine's state (1.144.0, decision 212).
		"checks": s.householdChecks(ctx, in.Health),
		// The Wi-Fi to join, for everybody in the house (1.145.0, decision 219).
		"wifi": s.householdWiFi(ctx),
		// The house's clock (1.195.0, decision 388): what the schedules' times are in.
		"clock": s.clockNow(),
	}
}

/* householdWiFi is this machine's Wi-Fi as the household page shows it: its
 * name, its password and the code that joins it -- what a visitor asks for.
 * Nothing when the Wi-Fi module is off, or the panel has not set it up. */
func (s *Server) householdWiFi(ctx context.Context) map[string]any {
	var ov struct {
		Settings *struct {
			SSID       string `json:"ssid"`
			Passphrase string `json:"passphrase"`
		} `json:"settings"`
		Running  bool     `json:"running"`
		JoinCode []string `json:"join_code"`
	}
	out := map[string]any{}
	if err := s.moduleGetAs(ctx, "wifi", "/overview", "wifi.access", &ov); err == nil && ov.Settings != nil && ov.Settings.SSID != "" {
		out = map[string]any{"name": ov.Settings.SSID, "password": ov.Settings.Passphrase,
			"join_code": ov.JoinCode, "on": ov.Running}
	}
	/* Wi-Fi for guests, from the access points (1.223.0): what the app's
	 * sheet shows a visitor, while it is on. */
	if g, ok := s.apGuest(ctx); ok && g.Guest.On && g.Guest.SSID != "" {
		out["guest"] = map[string]any{"name": g.Guest.SSID, "password": g.Guest.Passphrase,
			"join_code": joinRows(g.Guest.SSID, g.Guest.Passphrase)}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// joinRows is the code a phone's camera joins a network by, as rows; nil for none.
func joinRows(ssid, pass string) []string {
	c, err := qr.Encode(hostapdconf.QRText(ssid, pass))
	if err != nil {
		return nil
	}
	return c.Rows()
}

func (s *Server) householdChecks(ctx context.Context, checks []healthCheck) []healthCheck {
	if !httpx.Grants(ctx).Can("sys.access") {
		return nil
	}
	if checks == nil {
		return []healthCheck{}
	}
	return checks
}

/* handleChecks is GET /api/checks (1.165.0, decision 281): the last look
 * at every check -- the internet, the cables, the machine -- for the
 * Status page; empty before the first. */
func (s *Server) handleChecks(w http.ResponseWriter, r *http.Request) {
	checks := s.healthNow()
	if checks == nil {
		checks = []healthCheck{}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"checks": checks})
}

// handleHousehold is GET /api/household.
func (s *Server) handleHousehold(w http.ResponseWriter, r *http.Request) {
	st := s.householdState(r.Context(), httpx.User(r.Context()))
	// This device is on the home network: the app's Wi-Fi speed test (1.220.0; speedtest.go).
	st["at_home_network"] = s.atHomeNetwork(r.Context(), r)
	httpx.JSON(w, http.StatusOK, st)
}

// hhAudit records one of the page's actions, and says it on Activity.
func (s *Server) hhAudit(r *http.Request, action, target, detail string, ok bool, moment string) {
	u := httpx.User(r.Context())
	e := store.AuditEntry{Action: action, Target: target, Detail: detail, Result: store.ResultOK, RemoteAddr: s.clientIP(r)}
	if !ok {
		e.Result = store.ResultError
	}
	if u != nil {
		e.Actor, e.ActorID = u.Username, &u.ID
	}
	s.audit(r.Context(), e)
	if moment != "" {
		level := "good"
		if !ok {
			level = "warn"
		}
		s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "household", Level: level,
			Text: moment, Detail: detail, Link: "household"})
	}
}

// handleHouseholdAction is POST /api/household/{action}.
func (s *Server) handleHouseholdAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	who := whoName(u)
	now := time.Now()
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }

	switch r.PathValue("action") {
	case "pause":
		// Any person's or device's internet (1.135.0; pause.go).
		s.householdPause(w, r)
		return
	case "schedule":
		// A person's or a device's pause schedule (1.140.0; schedule.go).
		s.householdSchedule(w, r)
		return
	case "schedule-except":
		s.householdScheduleExcept(w, r)
		return
	case "device-rules":
		// Whether a device follows its person's rules (1.216.0; device_rules.go).
		s.householdDeviceRules(w, r)
		return
	case "device-room":
		s.householdDeviceRoom(w, r)
		return
	case "schedule-merge":
		s.householdScheduleMerge(w, r)
		return
	case "device-give":
		// Whose a device is, and its name, by a grown-up of the house (1.216.1).
		s.householdDeviceGive(w, r)
		return
	case "device-name":
		s.householdDeviceName(w, r)
		return
	case "person-role":
		// A grown-up or a child (1.217.0; usage_now.go has its neighbours).
		s.householdPersonRole(w, r)
		return
	case "allowance":
		// A person's or a device's daily internet time (1.141.0; allowance.go).
		s.householdAllowance(w, r)
		return
	case "allowance-extra":
		s.householdAllowanceExtra(w, r)
		return
	case "ask":
		// Asking for more time, by who lives here (notify.go, 1.205.0).
		out, problem := s.askFor(ctx, r)
		if problem != "" {
			refuse(problem)
			return
		}
		httpx.JSON(w, http.StatusOK, out)
		return
	case "answer":
		// Giving the time asked for, or not, on the page: by who may pause anyone.
		var req struct {
			ID      string `json:"id"`
			Answer  string `json:"answer"`
			Minutes int    `json:"minutes"`
		}
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
		if !s.answersAsks(ctx, *u) {
			refuse("Somebody without a bedtime or daily time of their own gives more time.")
			return
		}
		// Give, with 15, 30 or 60 minutes; or refuse.
		if req.Answer == "give" {
			req.Answer = "give" + strconv.Itoa(req.Minutes)
		}
		if _, ok := answerMinutes(req.Answer); !ok {
			refuse("Give 15, 30 or 60 minutes, or say no.")
			return
		}
		got, problem := s.answerAsk(ctx, req.ID, u.Username, req.Answer, "on the household page")
		if problem != "" {
			refuse(problem)
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "state": got.State})
		return
	case "connection":
		if at := s.hhTime(ctx, hhConnAt); !at.IsZero() && now.Sub(at) < connGap {
			refuse("The connection was restarted a moment ago; give it a minute.")
			return
		}
		s.hhSetTime(ctx, hhConnAt, now)
		s.cfg.Store.HouseholdSet(context.WithoutCancel(ctx), hhConnBy, who)
		var out map[string]any
		err := s.cfg.Broker.Call(ctx, "core.uplink.restart", map[string]any{}, s.actorOf(r), &out)
		ok, _ := out["ok"].(bool)
		iface, _ := out["iface"].(string)
		problem, _ := out["problem"].(string)
		if err != nil {
			problem = err.Error()
		}
		s.hhAudit(r, "core.uplink.restart", iface, problem, err == nil && ok, who+" restarted the internet connection")
		if err != nil || !ok {
			refuse("The connection could not be restarted: " + problem)
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})

	case "router":
		if at := s.hhTime(ctx, hhRebootAt); !at.IsZero() && now.Sub(at) < rebootGap {
			refuse("The router was restarted a few minutes ago. If the internet is still away, the problem is at your provider.")
			return
		}
		s.hhSetTime(ctx, hhRebootAt, now)
		s.hhAudit(r, "core.system.reboot", "", "", true, who+" restarted the router")
		var out map[string]any
		err := s.cfg.Broker.Call(ctx, "core.system.reboot", map[string]any{}, s.actorOf(r), &out)
		if ok, _ := out["ok"].(bool); err != nil || !ok {
			problem, _ := out["problem"].(string)
			if err != nil {
				problem = err.Error()
			}
			s.hhSetTime(ctx, hhRebootAt, time.Time{})
			s.hhAudit(r, "core.system.reboot", "", problem, false, "")
			refuse("The router could not be restarted: " + problem)
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "back_in_seconds": 120})

	case "ads":
		var req struct {
			Pause bool `json:"pause"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if req.Pause {
			if !s.adsAvailable(ctx) {
				refuse("Nothing is being blocked here.")
				return
			}
			until := now.Add(adsPause)
			if !s.adsPaused(ctx) {
				if err := s.pauseBlocklists(ctx); err != nil {
					s.resumeBlocklists(ctx)
					refuse("Ads could not be let through: " + err.Error())
					return
				}
			}
			s.hhSetTime(ctx, hhAdsUntil, until)
			s.cfg.Store.HouseholdSet(context.WithoutCancel(ctx), hhAdsBy, who)
			s.hhAudit(r, "core.household.ads", "", "until "+until.Format("15:04"), true,
				who+" let ads through for 15 minutes")
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "until": until.Unix()})
			return
		}
		if s.adsPaused(ctx) {
			s.resumeBlocklists(ctx)
		}
		s.hhSetTime(ctx, hhAdsUntil, time.Time{})
		s.hhAudit(r, "core.household.ads", "", "blocked again", true, who+" blocked ads again")
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})

	case "tell":
		if at := s.hhTime(ctx, hhTellAt); !at.IsZero() && now.Sub(at) < tellGap {
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "already": true})
			return
		}
		s.hhSetTime(ctx, hhTellAt, now)
		st := s.householdState(ctx, u)
		status, _ := st["status"].(hhStatus)
		detail := status.Title
		if status.Sub != "" && status.Sub != "Checked a moment ago" {
			detail += ". " + status.Sub
		}
		e := store.AuditEntry{Action: "core.household.tell", Detail: detail, Result: store.ResultOK, RemoteAddr: s.clientIP(r)}
		if u != nil {
			e.Actor, e.ActorID = u.Username, &u.ID
		}
		s.audit(ctx, e)
		s.addMoment(ctx, store.Moment{Source: "core", Kind: "household", Level: "warn",
			Text: who + " says something isn't working", Detail: "The page showed: " + detail, Link: "household"})
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such action.")
	}
}

/* --- people (the Accounts page) and whose devices are whose ----------- */

// handlePeople is GET /api/people: the people, the colours, and every assigned device.
func (s *Server) handlePeople(w http.ResponseWriter, r *http.Request) {
	people, err := s.cfg.Store.People(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "people_failed", "The people could not be read.")
		return
	}
	owners, _ := s.cfg.Store.DeviceOwners(r.Context())
	if owners == nil {
		owners = map[string]int64{}
	}
	out := map[string]any{"people": people, "colours": store.PersonColours, "owners": owners}
	/* The devices to give, for who may give them (1.194.1): a person's
	 * drawer on the Accounts page lists theirs and offers the rest. */
	if httpx.Grants(r.Context()).Can("core.user.write") {
		out["devices"] = s.peopleDevices(r.Context(), owners, time.Now())
	}
	httpx.JSON(w, http.StatusOK, out)
}

// peopleDevice is a device as a person's drawer lists it.
type peopleDevice struct {
	MAC      string `json:"mac"`
	Name     string `json:"name,omitempty"` // what it called itself
	Kind     string `json:"kind,omitempty"` // what it probably is ("iPhone")
	Addr     string `json:"addr,omitempty"`
	LastSeen int64  `json:"last_seen"`
	Owner    int64  `json:"owner,omitempty"`
}

/* peopleDeviceDays: a device not seen for longer is not offered (it is
 * still listed under whoever has it). A home sees phones of visitors once;
 * the list to choose from is the household's own. */
const peopleDeviceDays = 30

/* peopleDevices is every device given to someone, and those seen in the
 * last peopleDeviceDays, newest first: the record's, named as Home names
 * them -- what it probably is, from the net module, beside the name it gave. */
func (s *Server) peopleDevices(ctx context.Context, owners map[string]int64, now time.Time) []peopleDevice {
	kinds := map[string]string{}
	var pulse netPulseDevices
	if err := s.moduleGetAs(ctx, "net", "/pulse", "net.access", &pulse); err == nil {
		for _, d := range pulse.Devices {
			if d.Device != nil && d.Device.Kind != "" {
				kinds[d.MAC] = d.Device.Kind
			}
		}
	}
	seen, _ := s.cfg.Store.DevicesSeen(ctx)
	labels := s.givenLabels(ctx)
	out := []peopleDevice{}
	cutoff := now.AddDate(0, 0, -peopleDeviceDays)
	listed := map[string]bool{}
	for _, d := range seen {
		owner := owners[d.MAC]
		if owner == 0 && d.LastSeen.Before(cutoff) {
			continue
		}
		listed[d.MAC] = true
		pd := peopleDevice{MAC: d.MAC, Name: d.Name, Kind: kinds[d.MAC], Addr: d.LastAddr, LastSeen: d.LastSeen.Unix(), Owner: owner}
		if l, ok := labels[d.MAC]; ok { // the name and kind given win (1.197.0)
			if l.Name != "" {
				pd.Name = l.Name
			}
			if w := store.KindWords(l.Kind); w != "" {
				pd.Kind = w
			}
		}
		out = append(out, pd)
	}
	// Given to someone and never in the record (typed in, or the record pruned): still theirs to take back.
	for mac, owner := range owners {
		if !listed[mac] && owner != 0 {
			out = append(out, peopleDevice{MAC: mac, Owner: owner})
		}
	}
	return out
}

// handleAddPerson is POST /api/people.
func (s *Server) handleAddPerson(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		Colour   string `json:"colour"`
		Username string `json:"username"`
		Role     string `json:"role"` // 1.217.0
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Role != "" && req.Role != store.RoleGrownUp && req.Role != store.RoleChild {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": store.ErrPersonRole.Error()})
		return
	}
	p, err := s.cfg.Store.AddPerson(r.Context(), req.Name, req.Colour, req.Username)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
		return
	}
	if req.Role != "" {
		s.cfg.Store.SetPersonRole(r.Context(), p.ID, req.Role)
		p.Role = req.Role
	}
	s.hhAudit(r, "core.people.add", p.Name, "", true, "")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "person": p})
}

// handlePersonAction is POST /api/people/{id}: {action: update|remove}.
func (s *Server) handlePersonAction(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "That is not a person.")
		return
	}
	var req struct {
		Action   string  `json:"action"`
		Name     string  `json:"name"`
		Colour   string  `json:"colour"`
		Username string  `json:"username"`
		Role     *string `json:"role"` // 1.217.0: kept as it is when not sent
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	switch req.Action {
	case "update":
		err = s.cfg.Store.UpdatePerson(r.Context(), id, req.Name, req.Colour, req.Username)
		if err == nil && req.Role != nil {
			err = s.cfg.Store.SetPersonRole(r.Context(), id, *req.Role)
		}
	case "remove":
		err = s.cfg.Store.RemovePerson(r.Context(), id)
		if err == nil && s.cfg.Broker != nil {
			// Their pause goes with them: nobody would be left to resume it.
			s.resumePerson(r, id)
		}
	default:
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "action must be update or remove.")
		return
	}
	if err != nil {
		if errors.Is(err, store.ErrPersonMissing) {
			httpx.Fail(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
		return
	}
	s.hhAudit(r, "core.people."+req.Action, strings.TrimSpace(req.Name), "", true, "")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleDeviceOwner is POST /api/device-owner: {mac, person_id}; 0 is the house.
func (s *Server) handleDeviceOwner(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC      string `json:"mac"`
		PersonID int64  `json:"person_id"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	before, _ := s.cfg.Store.DeviceOwners(r.Context())
	if err := s.cfg.Store.SetDeviceOwner(r.Context(), req.MAC, req.PersonID); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
		return
	}
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	s.deviceGiven(r, mac, before[mac], req.PersonID) // its pause follows it (decision 185)
	s.hhAudit(r, "core.people.device", mac, "person "+strconv.FormatInt(req.PersonID, 10), true, "")
	out := map[string]any{"ok": true}
	if req.PersonID != 0 {
		s.cfg.Store.SetDeviceRoom(r.Context(), mac, "", "") // somebody's now, in no room
	}
	// A phone given to somebody for the first time: does it have mobile data (1.216.0)?
	if req.PersonID != 0 && before[mac] != req.PersonID && s.askMobile(r.Context(), mac) {
		out["ask_mobile"] = true
	}
	httpx.JSON(w, http.StatusOK, out)
}
