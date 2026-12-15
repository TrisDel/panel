package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* A device's internet paused (1.133.0; design/appliances.md, decisions
 * 178-181): from the Network page's device drawer by somebody who may
 * pause any device (core.device.pause: administrators), and from the
 * household page by anybody signed in to it, of any device or any person
 * (1.135.0, decisions 183-185; below). For half an hour, an hour, until a time
 * the page works out (until tomorrow 07:00 in the browser's own clock),
 * or until resumed. The broker keeps the list and the router's firewall
 * drops what the device sends through it; this tier decides who may. */

type pauseEntry struct {
	MAC   string     `json:"mac"`
	Until *time.Time `json:"until,omitempty"`
	At    time.Time  `json:"at"`
	By    string     `json:"by"`
	// Person is set when the pause is a person's (1.135.0, decision 185).
	Person int64 `json:"person,omitempty"`
}

type pauseState struct {
	Available bool         `json:"available"`
	Paused    []pauseEntry `json:"paused"`
}

func (s *Server) pauses(ctx context.Context) pauseState {
	var st pauseState
	if s.cfg.Broker == nil {
		return st
	}
	if err := s.cfg.Broker.Call(ctx, "core.pause.state", map[string]any{}, proto.Actor{User: "-"}, &st); err != nil {
		return pauseState{}
	}
	return st
}

/* pauseRequest is what both pages send: a device -- or, from the household
 * page, a person -- and until when, or that it is resumed. */
type pauseRequest struct {
	MAC    string `json:"mac,omitempty"`
	Person int64  `json:"person,omitempty"`
	Until  string `json:"until,omitempty"` // RFC 3339; "" with resume false: until resumed
	Resume bool   `json:"resume,omitempty"`
	// Everyone: every device at once, from the household page (1.161.0, decision 271).
	Everyone bool `json:"everyone,omitempty"`
	/* Also: a person's devices free of their rules, paused with them this
	 * once (1.216.0): "Also pause the iPhone". */
	Also []string `json:"also,omitempty"`
}

// everyoneMAC is how the broker keeps the pause of everyone in its list (bserver.Everyone).
const everyoneMAC = "everyone"

/* pauseWords says how long, for the audit trail and Activity: by the
 * length, not a clock time -- this tier's clock may not be the house's. */
func pauseWords(until, now time.Time) string {
	if until.IsZero() {
		return "until resumed"
	}
	m := int((until.Sub(now) + 30*time.Second) / time.Minute)
	switch {
	case m < 60:
		return fmt.Sprintf("for %d minutes", m)
	case m < 90:
		return "for an hour"
	default:
		return fmt.Sprintf("for %d hours", (m+30)/60)
	}
}

/* deviceLabels is what each device is called: the name or kind somebody
 * gave it (1.197.0), else what it probably is ("iPhone"), else the name it
 * gave, by hardware address -- as the household page calls them. */
func (s *Server) deviceLabels(ctx context.Context) map[string]string {
	out := map[string]string{}
	if seen, err := s.cfg.Store.DevicesSeen(ctx); err == nil {
		for _, d := range seen {
			if d.Name != "" {
				out[d.MAC] = d.Name
			}
		}
	}
	var pulse netPulseDevices
	if err := s.moduleGetAs(ctx, "net", "/pulse", "net.access", &pulse); err == nil {
		for _, d := range pulse.Devices {
			if d.Device != nil && d.Device.Kind != "" {
				out[strings.ToLower(d.MAC)] = d.Device.Kind
			} else if d.Name != "" {
				out[strings.ToLower(d.MAC)] = d.Name
			}
		}
	}
	for mac, l := range s.givenLabels(ctx) {
		if w := labelOf(l); w != "" {
			out[mac] = w
		}
	}
	return out
}

// setPause pauses one device in the broker; problem is "" when done.
func (s *Server) setPause(r *http.Request, mac string, until time.Time, person int64) string {
	args := map[string]any{"mac": mac}
	if !until.IsZero() {
		args["until"] = until.UTC().Format(time.RFC3339)
	}
	if person > 0 {
		args["person"] = person
	}
	var got map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.pause.set", args, s.actorOf(r), &got); err != nil {
		return brokerProblem(err)
	}
	p, _ := got["problem"].(string)
	return p
}

// clearPause resumes one device in the broker; problem is "" when done.
func (s *Server) clearPause(r *http.Request, mac string) string {
	var got map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.pause.clear", map[string]any{"mac": mac}, s.actorOf(r), &got); err != nil {
		return brokerProblem(err)
	}
	p, _ := got["problem"].(string)
	return p
}

// parseUntil is a request's until: "" is until resumed.
func parseUntil(v string) (time.Time, string) {
	if v == "" {
		return time.Time{}, ""
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, "until: not a time"
	}
	return t, ""
}

/* applyPause pauses or resumes one device; problem is "" when done. what
 * is the sentence for Activity ("the internet paused for the iPhone for
 * an hour"), detail for the audit trail. */
func (s *Server) applyPause(r *http.Request, req pauseRequest, label string) (out map[string]any, what, detail, problem string) {
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	if label == "" {
		label = mac
	}
	if req.Resume {
		if p := s.clearPause(r, mac); p != "" {
			return nil, "", "", p
		}
		return map[string]any{"ok": true}, "the internet back on for " + label, "resumed", ""
	}
	until, p := parseUntil(req.Until)
	if p != "" {
		return nil, "", "", p
	}
	if p := s.setPause(r, mac, until, 0); p != "" {
		return nil, "", "", p
	}
	words := pauseWords(until, time.Now())
	return map[string]any{"ok": true}, "the internet paused for " + label + " " + words, words, ""
}

// handleDevicePauses is GET /api/device-pause: every paused device, for the Network page.
func (s *Server) handleDevicePauses(w http.ResponseWriter, r *http.Request) {
	httpx.JSON(w, http.StatusOK, s.pauses(r.Context()))
}

// handleDevicePause is POST /api/device-pause: any device, by somebody who may pause any.
func (s *Server) handleDevicePause(w http.ResponseWriter, r *http.Request) {
	var req pauseRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	label := s.deviceLabels(r.Context())[strings.ToLower(req.MAC)]
	/* Resuming a pause its schedule made (1.140.0): an allowance until
	 * that blocked time ends -- resumed outright, the schedule would
	 * pause it again at its next look. */
	if req.Resume {
		for _, p := range s.pauses(r.Context()).Paused {
			if p.MAC == strings.ToLower(req.MAC) && p.By == scheduleBy {
				u := httpx.User(r.Context())
				if problem := s.liftSchedule(r.Context(), u.Username, p.MAC); problem != "" {
					httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": problem})
					return
				}
				s.audit(r.Context(), store.AuditEntry{Action: "core.device.resume", Target: p.MAC, Detail: "allowed until its blocked time ends, over its schedule",
					Result: store.ResultOK, Actor: u.Username, ActorID: &u.ID, RemoteAddr: s.clientIP(r)})
				httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
			/* Its daily internet time used up (1.141.0): no limit for
			 * the rest of today. */
			if p.MAC == strings.ToLower(req.MAC) && p.By == allowanceBy {
				u := httpx.User(r.Context())
				if problem := s.liftAllowance(r.Context(), u.Username, p.MAC); problem != "" {
					httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": problem})
					return
				}
				s.audit(r.Context(), store.AuditEntry{Action: "core.device.resume", Target: p.MAC, Detail: "no internet time limit today",
					Result: store.ResultOK, Actor: u.Username, ActorID: &u.ID, RemoteAddr: s.clientIP(r)})
				httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
		}
	}
	out, what, detail, problem := s.applyPause(r, req, label)
	action := "core.device.pause"
	if req.Resume {
		action = "core.device.resume"
	}
	u := httpx.User(r.Context())
	e := store.AuditEntry{Action: action, Target: strings.ToLower(req.MAC), Detail: detail, Result: store.ResultOK, RemoteAddr: s.clientIP(r)}
	if u != nil {
		e.Actor, e.ActorID = u.Username, &u.ID
	}
	if problem != "" {
		e.Result, e.Detail = store.ResultError, problem
		s.audit(r.Context(), e)
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": problem})
		return
	}
	s.audit(r.Context(), e)
	s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "change", Level: "good",
		Text: strings.ToUpper(what[:1]) + what[1:], Detail: "by " + whoName(u), Link: "m/net"})
	httpx.JSON(w, http.StatusOK, out)
}

/* The household page's part (1.135.0; decisions 183-185, replacing 1.133.0's
 * "one's own devices"). Anybody signed in to the household page may pause
 * any person of the household or any device -- normally a parent pausing
 * a child -- and only who paused, or somebody who may pause any device
 * (an administrator), may change or lift that pause. A person's pause
 * covers every device given to them, those given to them while it lasts
 * too, and resuming the person resumes them all. */

// personPause is a person's pause, kept in household_state under personPauseKey.
type personPause struct {
	Until int64  `json:"until,omitempty"` // Unix seconds; 0: until resumed
	By    string `json:"by"`
	At    int64  `json:"at"`
}

func personPauseKey(id int64) string { return "pause.person." + strconv.FormatInt(id, 10) }

// personPaused is a person's pause in force, if any.
func (s *Server) personPaused(ctx context.Context, id int64, now time.Time) (personPause, bool) {
	v, _ := s.cfg.Store.HouseholdGet(ctx, personPauseKey(id))
	var pp personPause
	if v == "" || json.Unmarshal([]byte(v), &pp) != nil || pp.By == "" {
		return personPause{}, false
	}
	if pp.Until != 0 && !now.Before(time.Unix(pp.Until, 0)) {
		return personPause{}, false
	}
	return pp, true
}

func (pp personPause) until() time.Time {
	if pp.Until == 0 {
		return time.Time{}
	}
	return time.Unix(pp.Until, 0)
}

// mayLift: the requester paused it, or may pause any device.
func mayLift(ctx context.Context, u *store.User, by string) bool {
	return (u != nil && by == u.Username) || httpx.Grants(ctx).Can("core.device.pause")
}

// userNames is how each account is named on the page: display name, else username.
func (s *Server) userNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	users, _ := s.cfg.Store.ListUsers(ctx)
	for i := range users {
		out[users[i].Username] = whoName(&users[i])
	}
	return out
}

type hhPauseInfo struct {
	Until     int64  `json:"until,omitempty"`
	By        string `json:"by"`
	MayResume bool   `json:"may_resume"`
	// Schedule: its schedule made it (1.140.0); lifted with Allow, not Resume.
	Schedule bool `json:"schedule,omitempty"`
	// Allowance: its daily internet time is used up (1.141.0); lifted with More time.
	Allowance bool `json:"allowance,omitempty"`
}

type hhPauseDevice struct {
	MAC    string       `json:"mac"`
	Label  string       `json:"label"`
	Paused *hhPauseInfo `json:"paused"`
	// WithPerson: paused as part of its person's pause; resumed with them.
	WithPerson bool `json:"with_person,omitempty"`
	// Schedule is the device's own pause schedule (1.140.0).
	Schedule *scheduleView `json:"schedule"`
	// Allowance is the device's own daily internet time (1.141.0).
	Allowance *allowanceView `json:"allowance"`
	/* Free: its person's rules leave it alone (1.216.0); Phone: it looks
	 * like one; AskMobile: a phone of somebody's nobody has said yet
	 * whether it has mobile data. */
	Free      bool `json:"free,omitempty"`
	Phone     bool `json:"phone,omitempty"`
	AskMobile bool `json:"ask_mobile,omitempty"`
}

type hhPausePerson struct {
	ID      int64           `json:"id"`
	Name    string          `json:"name"`
	Colour  string          `json:"colour"`
	You     bool            `json:"you"`
	Paused  *hhPauseInfo    `json:"paused"`
	Devices []hhPauseDevice `json:"devices"`
	// Schedule is the person's pause schedule (1.140.0).
	Schedule *scheduleView `json:"schedule"`
	// Allowance is the person's daily internet time, all their devices together (1.141.0).
	Allowance *allowanceView `json:"allowance"`
	/* OneBedtime (1.216.0): no schedule of their own, but some of their
	 * devices have the same one -- made one bedtime for them, with the
	 * devices left out free of it (schedule-merge). */
	OneBedtime bool `json:"one_bedtime,omitempty"`
	/* Role (1.217.0): "grown-up" or "child" -- said, or (RoleSaid false)
	 * taken from whether they have a bedtime or a daily time. */
	Role     string `json:"role"`
	RoleSaid bool   `json:"role_said,omitempty"`
}

/* householdPauses is the household page's part: whether this panel can
 * pause; every person with every device given to them, at home or not, so
 * a pause on a phone that left can still be taken off; and the house's
 * devices that are here now or paused. */
func (s *Server) householdPauses(ctx context.Context, u *store.User) map[string]any {
	st := s.pauses(ctx)
	if !st.Available {
		return map[string]any{"available": false}
	}
	now := time.Now()
	names := s.userNames(ctx)
	scheds, _ := s.loadSchedules(ctx) // unreadable: shown as none
	snow := s.now()                   // the schedules' clock
	allowances, _ := s.loadAllowances(ctx)
	day := s.loadUsage(ctx, snow)
	info := func(until *time.Time, by string) *hhPauseInfo {
		if by == scheduleBy {
			in := &hhPauseInfo{By: "the schedule", Schedule: true}
			if until != nil && !until.IsZero() {
				in.Until = until.Unix()
			}
			return in
		}
		if by == allowanceBy {
			in := &hhPauseInfo{By: "the daily internet time", Allowance: true}
			if until != nil && !until.IsZero() {
				in.Until = until.Unix()
			}
			return in
		}
		n := names[by]
		if n == "" {
			n = by
		}
		in := &hhPauseInfo{By: n, MayResume: mayLift(ctx, u, by)}
		if until != nil && !until.IsZero() {
			in.Until = until.Unix()
		}
		return in
	}
	paused := map[string]pauseEntry{}
	for _, p := range st.Paused {
		paused[p.MAC] = p
	}
	labels := s.deviceLabels(ctx)
	given := s.givenLabels(ctx)
	rules, _ := s.cfg.Store.DeviceRules(ctx)
	device := func(mac string) hhPauseDevice {
		l := labels[mac]
		if l == "" {
			l = "a device"
		}
		d := hhPauseDevice{MAC: mac, Label: l, Schedule: s.viewSchedule(ctx, u, scheds, names, 0, mac, snow),
			Allowance: s.viewAllowance(ctx, u, allowances, day, names, 0, mac, snow)}
		free, answered := rules[mac]
		d.Free, d.Phone = free, looksLikePhone(given[mac].Kind, labels[mac])
		d.AskMobile = d.Phone && !answered
		if p, ok := paused[mac]; ok {
			d.Paused, d.WithPerson = info(p.Until, p.By), p.Person != 0
		}
		return d
	}
	people, _ := s.cfg.Store.People(ctx)
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	byID := map[int64]*hhPausePerson{}
	list := []*hhPausePerson{}
	for _, p := range people {
		hp := &hhPausePerson{ID: p.ID, Name: p.Name, Colour: p.Colour,
			You: u != nil && p.Username != "" && p.Username == u.Username, Devices: []hhPauseDevice{}}
		hp.Role, hp.RoleSaid = s.roleOf(ctx, p)
		if pp, ok := s.personPaused(ctx, p.ID, now); ok {
			t := pp.until()
			hp.Paused = info(&t, pp.By)
		}
		hp.Schedule = s.viewSchedule(ctx, u, scheds, names, p.ID, "", snow)
		/* Paused by their schedule (1.140.0): the person is, though no
		 * pause of anybody's says so. */
		hp.Allowance = s.viewAllowance(ctx, u, allowances, day, names, p.ID, "", snow)
		if hp.Paused == nil && hp.Schedule.Paused {
			t := time.Unix(hp.Schedule.Until, 0)
			hp.Paused = info(&t, scheduleBy)
		}
		// Or by their daily internet time, used up (1.141.0).
		if hp.Paused == nil && hp.Allowance.Out {
			t := time.Unix(hp.Allowance.Until, 0)
			hp.Paused = info(&t, allowanceBy)
		}
		byID[p.ID] = hp
		list = append(list, hp)
	}
	house := []hhPauseDevice{}
	inHouse := map[string]bool{}
	for mac, id := range owners {
		if hp := byID[id]; hp != nil {
			hp.Devices = append(hp.Devices, device(mac))
		}
	}
	for _, hp := range list {
		if _, own := scheds[scheduleKey(hp.ID, "")]; !own {
			_, hp.OneBedtime = mergeable(scheds, owners, hp.ID)
		}
	}
	seen, _ := s.cfg.Store.DevicesSeen(ctx)
	for _, d := range seen {
		if _, owned := owners[d.MAC]; owned || d.LastSeen.IsZero() || now.Sub(d.LastSeen) > atHomeSeen {
			continue
		}
		inHouse[d.MAC] = true
		house = append(house, device(d.MAC))
	}
	for mac := range paused {
		if mac == everyoneMAC {
			continue
		}
		if _, owned := owners[mac]; !owned && !inHouse[mac] {
			house = append(house, device(mac))
		}
	}
	byLabel := func(ds []hhPauseDevice) {
		sort.Slice(ds, func(i, j int) bool {
			if ds[i].Label != ds[j].Label {
				return ds[i].Label < ds[j].Label
			}
			return ds[i].MAC < ds[j].MAC
		})
	}
	for _, hp := range list {
		byLabel(hp.Devices)
	}
	byLabel(house)
	out := map[string]any{"available": true, "people": list, "house": house}
	// Everyone (1.161.0, decision 271): paused, or not.
	if p, ok := paused[everyoneMAC]; ok {
		out["everyone"] = info(p.Until, p.By)
	}
	return out
}

/* householdPause is the household page's pause: any device, or any
 * person; a pause somebody else made is theirs to change, or an
 * administrator's. */
func (s *Server) householdPause(w http.ResponseWriter, r *http.Request) {
	var req pauseRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	if req.Everyone {
		if mac != "" || req.Person != 0 {
			refuse("Say which device, which person, or everyone.")
			return
		}
		s.householdPauseEveryone(w, r, req)
		return
	}
	if (mac == "") == (req.Person == 0) {
		refuse("Say which device, or which person.")
		return
	}
	if req.Person != 0 {
		s.householdPausePerson(w, r, req)
		return
	}
	ctx := r.Context()
	u := httpx.User(ctx)
	action := "core.household.pause"
	if req.Resume {
		action = "core.household.resume"
	}
	for _, p := range s.pauses(ctx).Paused {
		if p.MAC != mac {
			continue
		}
		/* A pause its schedule made (1.140.0): Resume is an allowance
		 * until that blocked time ends, for who may change the schedule;
		 * a pause of one's own over it is somebody's own after. */
		if p.By == scheduleBy {
			if !req.Resume {
				break
			}
			if !s.mayEditSchedule(ctx, u, p.Person, mac) {
				refuse("Its schedule pauses it; your own schedule is for somebody else to change.")
				return
			}
			if problem := s.liftSchedule(ctx, u.Username, mac); problem != "" {
				refuse(problem)
				return
			}
			s.hhAudit(r, "core.household.schedule.allow", mac, "until the blocked time ends", true,
				"The internet allowed for the "+s.deviceLabels(ctx)[mac]+" until its blocked time ends, over the schedule")
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		// Its daily internet time used up (1.141.0): Resume is no limit today.
		if p.By == allowanceBy {
			if !req.Resume {
				break
			}
			if !s.mayEditSchedule(ctx, u, p.Person, mac) {
				refuse("Its daily internet time is used up; your own is for somebody else to change.")
				return
			}
			if problem := s.liftAllowance(ctx, u.Username, mac); problem != "" {
				refuse(problem)
				return
			}
			s.hhAudit(r, "core.household.allowance.nolimit", mac, "no limit today", true,
				"No internet time limit today for the "+s.deviceLabels(ctx)[mac])
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		if p.Person != 0 && !httpx.Grants(ctx).Can("core.device.pause") {
			refuse("It is paused with its person; resume them to resume it.")
			return
		}
		if !mayLift(ctx, u, p.By) {
			n := s.userNames(ctx)[p.By]
			if n == "" {
				n = p.By
			}
			refuse(n + " paused it; only " + n + " or " + s.adminName(ctx) + " can change that.")
			return
		}
	}
	label := s.deviceLabels(ctx)[mac]
	if label == "" {
		label = "a device"
	}
	if owners, _ := s.cfg.Store.DeviceOwners(ctx); owners[mac] != 0 {
		people, _ := s.cfg.Store.People(ctx)
		for _, p := range people {
			if p.ID == owners[mac] {
				label = p.Name + "'s " + label
			}
		}
	}
	out, what, detail, problem := s.applyPause(r, pauseRequest{MAC: mac, Until: req.Until, Resume: req.Resume}, label)
	if problem != "" {
		s.hhAudit(r, action, mac, problem, false, "")
		refuse(problem)
		return
	}
	s.hhAudit(r, action, mac, detail, true, strings.ToUpper(what[:1])+what[1:])
	httpx.JSON(w, http.StatusOK, out)
}

// householdPausePerson pauses or resumes a person: every device given to them.
func (s *Server) householdPausePerson(w http.ResponseWriter, r *http.Request, req pauseRequest) {
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	people, _ := s.cfg.Store.People(ctx)
	var who *store.Person
	for i := range people {
		if people[i].ID == req.Person {
			who = &people[i]
		}
	}
	if who == nil {
		refuse("There is no such person.")
		return
	}
	if !s.pauses(ctx).Available {
		refuse("only a router can pause a device's internet: this machine routes nobody's traffic")
		return
	}
	now := time.Now()
	target := "person " + strconv.FormatInt(who.ID, 10)
	action := "core.household.pause"
	if req.Resume {
		action = "core.household.resume"
	}
	cur, paused := s.personPaused(ctx, who.ID, now)
	if paused && !mayLift(ctx, u, cur.By) {
		n := s.userNames(ctx)[cur.By]
		if n == "" {
			n = cur.By
		}
		refuse(n + " paused " + who.Name + "; only " + n + " or " + s.adminName(ctx) + " can change that.")
		return
	}
	if req.Resume {
		problem := s.resumePerson(r, who.ID)
		if problem != "" {
			s.hhAudit(r, action, target, problem, false, "")
			refuse(problem)
			return
		}
		s.hhAudit(r, action, target, "resumed", true, "The internet back on for "+who.Name)
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	until, problem := parseUntil(req.Until)
	if problem == "" && !until.IsZero() && (!until.After(now) || until.Sub(now) > 48*time.Hour) {
		problem = "a pause ends between now and two days from now, or when it is resumed"
	}
	if problem != "" {
		s.hhAudit(r, action, target, problem, false, "")
		refuse(problem)
		return
	}
	pp := personPause{By: u.Username, At: now.Unix()}
	if !until.IsZero() {
		pp.Until = until.Unix()
	}
	b, _ := json.Marshal(pp)
	if err := s.cfg.Store.HouseholdSet(ctx, personPauseKey(who.ID), string(b)); err != nil {
		refuse("The pause could not be recorded: " + err.Error())
		return
	}
	/* Each of their devices, under the person. A device somebody else
	 * paused by itself is left as it is: theirs to lift. */
	others := map[string]bool{}
	for _, p := range s.pauses(ctx).Paused {
		// A schedule's pause is taken over by the person's (1.140.0): it would end with its blocked time.
		if p.Person == 0 && p.By != scheduleBy && p.By != allowanceBy && !mayLift(ctx, u, p.By) {
			others[p.MAC] = true
		}
	}
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	free := s.freeDevices(ctx)
	also := map[string]bool{}
	for _, m := range req.Also {
		also[strings.ToLower(strings.TrimSpace(m))] = true
	}
	for mac, id := range owners {
		if id != who.ID || others[mac] || (free[mac] && !also[mac]) {
			continue
		}
		if p := s.setPause(r, mac, until, who.ID); p != "" {
			problem = p
		}
	}
	words := pauseWords(until, now)
	if problem != "" {
		s.hhAudit(r, action, target, problem, false, "")
		refuse(problem)
		return
	}
	s.hhAudit(r, action, target, words, true, "The internet paused for "+who.Name+" "+words)
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// resumePerson forgets a person's pause and resumes every device paused under it.
func (s *Server) resumePerson(r *http.Request, id int64) string {
	ctx := r.Context()
	if err := s.cfg.Store.HouseholdSet(ctx, personPauseKey(id), ""); err != nil {
		return "The pause could not be taken off: " + err.Error()
	}
	problem := ""
	for _, p := range s.pauses(ctx).Paused {
		if p.Person == id {
			if q := s.clearPause(r, p.MAC); q != "" {
				problem = q
			}
		}
	}
	return problem
}

/* deviceGiven follows a device to its new owner (decision 185): one paused
 * with its old owner is resumed; one given to a person who is paused is
 * paused with them, until the same time. */
func (s *Server) deviceGiven(r *http.Request, mac string, from, to int64) {
	ctx := r.Context()
	if from == to || s.cfg.Broker == nil {
		return
	}
	for _, p := range s.pauses(ctx).Paused {
		if p.MAC == mac && from != 0 && p.Person == from {
			s.clearPause(r, mac)
		}
	}
	if to == 0 || s.freeDevices(ctx)[mac] {
		return
	}
	if pp, ok := s.personPaused(ctx, to, time.Now()); ok {
		if p := s.setPause(r, mac, pp.until(), to); p != "" {
			s.cfg.Logger.Printf("household: pausing %s with person %d: %s", mac, to, p)
		}
	}
}

/* householdPauseEveryone pauses every device at once, or lets them all
 * back on (1.161.0, decision 271): one pause, kept by the broker as
 * "everyone", the router dropping all the LAN sends. A pause somebody
 * else made is theirs to lift, or an administrator's. */
func (s *Server) householdPauseEveryone(w http.ResponseWriter, r *http.Request, req pauseRequest) {
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	action := "core.household.pause"
	if req.Resume {
		action = "core.household.resume"
	}
	for _, p := range s.pauses(ctx).Paused {
		if p.MAC == everyoneMAC && !mayLift(ctx, u, p.By) {
			n := s.userNames(ctx)[p.By]
			if n == "" {
				n = p.By
			}
			refuse(n + " paused everyone; only " + n + " or " + s.adminName(ctx) + " can change that.")
			return
		}
	}
	out, what, detail, problem := s.applyPause(r, pauseRequest{MAC: everyoneMAC, Until: req.Until, Resume: req.Resume}, "everyone")
	if problem != "" {
		s.hhAudit(r, action, everyoneMAC, problem, false, "")
		refuse(problem)
		return
	}
	s.hhAudit(r, action, everyoneMAC, detail, true, strings.ToUpper(what[:1])+what[1:])
	httpx.JSON(w, http.StatusOK, out)
}
