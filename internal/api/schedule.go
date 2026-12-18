package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/httpx"
	"panel/internal/pausesched"
	"panel/internal/store"
)

/* Pause schedules (1.140.0; design/appliances.md, decisions 201-204): a
 * person's or a device's internet paused at set times each week -- the
 * school days' and the weekend's (pausesched) -- with exceptions: allowed
 * for a while, or no schedule today.
 *
 * Kept here, in household_state ("pause.schedules"), and done through the
 * broker's pauses like any other, by "(schedule)": every tick works out
 * which devices the schedules pause now, pauses those, until the blocked
 * time ends, and resumes those it paused that no schedule pauses any more.
 * A pause somebody made is never touched by it, nor taken over.
 *
 * Set and excepted from the household page, by anybody signed in to it --
 * but nobody for themselves, unless they may pause any device. */

const (
	scheduleBy  = "(schedule)" // the broker's By on a pause a schedule made; no account can be called so
	schedulesKV = "pause.schedules"
)

// now is the schedules' clock.
func (s *Server) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now()
	}
	return time.Now()
}

// scheduleKey is a schedule's target: a person, or a device.
func scheduleKey(person int64, mac string) string {
	if person != 0 {
		return fmt.Sprintf("p:%d", person)
	}
	return "d:" + strings.ToLower(mac)
}

/* loadSchedules is every schedule, keyed by scheduleKey. An error when
 * they cannot be read: the tick then does nothing, rather than take every
 * schedule's pause off as if there were none. */
func (s *Server) loadSchedules(ctx context.Context) (map[string]pausesched.Schedule, error) {
	out := map[string]pausesched.Schedule{}
	v, err := s.cfg.Store.HouseholdGet(ctx, schedulesKV)
	if err != nil {
		return out, err
	}
	if v != "" {
		if err := json.Unmarshal([]byte(v), &out); err != nil {
			return map[string]pausesched.Schedule{}, fmt.Errorf("the schedules as kept are not readable: %w", err)
		}
	}
	return out, nil
}

func (s *Server) saveSchedules(ctx context.Context, m map[string]pausesched.Schedule) error {
	if len(m) == 0 {
		return s.cfg.Store.HouseholdSet(ctx, schedulesKV, "")
	}
	b, _ := json.Marshal(m)
	return s.cfg.Store.HouseholdSet(ctx, schedulesKV, string(b))
}

/* rulesTick pauses what the household's rules pause now -- the schedules
 * (1.140.0) and the daily allowances (1.141.0, allowance.go) -- and
 * resumes what they no longer do. Every 15 seconds, after each minute
 * counted, and at once after a rule or an exception changes. */
func (s *Server) rulesTick(ctx context.Context) {
	if s.cfg.Broker == nil {
		return
	}
	now := s.now()
	s.rulesMu.Lock()
	scheds, err := s.loadSchedules(ctx)
	if err != nil {
		s.rulesMu.Unlock()
		s.cfg.Logger.Printf("schedule: %v", err)
		return
	}
	allowances, err := s.loadAllowances(ctx)
	if err != nil {
		s.rulesMu.Unlock()
		s.cfg.Logger.Printf("allowance: %v", err)
		return
	}
	day := s.loadUsage(ctx, now)
	changed := false
	for k, sc := range scheds {
		allow, off, also := sc.AllowUntil, sc.DayOff, sc.AlsoUntil
		sc.Tidy(now)
		if sc.AllowUntil != allow || sc.DayOff != off || sc.AlsoUntil != also {
			scheds[k], changed = sc, true
		}
	}
	if changed {
		s.saveSchedules(context.WithoutCancel(ctx), scheds)
	}
	s.rulesMu.Unlock()
	s.remindBedtimes(ctx, scheds, now)

	st := s.pauses(ctx)
	if !st.Available {
		return
	}
	type want struct {
		until  time.Time
		person int64
		by     string
	}
	desired := map[string]want{}
	add := func(mac string, w want) {
		cur, ok := desired[mac]
		switch {
		case !ok:
			desired[mac] = w
		case w.until.After(cur.until):
			if w.person == 0 {
				w.person = cur.person
			}
			desired[mac] = w
		case cur.person == 0 && w.person != 0:
			cur.person = w.person
			desired[mac] = cur
		}
	}
	/* A person's rules hold their devices, less those free of them
	 * (1.216.0) -- unless tonight's bedtime takes those too ("also"). */
	var owners map[string]int64
	var free map[string]bool
	target := func(k string, w want, also bool) {
		if strings.HasPrefix(k, "d:") {
			add(strings.TrimPrefix(k, "d:"), w)
			return
		}
		var id int64
		fmt.Sscanf(strings.TrimPrefix(k, "p:"), "%d", &id)
		if owners == nil {
			owners, _ = s.cfg.Store.DeviceOwners(ctx)
			free = s.freeDevices(ctx)
		}
		for mac, owner := range owners {
			if owner == id && (also || !free[mac]) {
				add(mac, want{w.until, id, w.by})
			}
		}
	}
	for k, sc := range scheds {
		in := sc.InForce(now)
		if !in.Paused {
			continue
		}
		until := in.Block.End
		if limit := now.Add(47 * time.Hour); until.After(limit) {
			until = limit // the broker's longest; the next tick takes it on
		}
		target(k, want{until, 0, scheduleBy}, sc.AlsoUntil > now.Unix())
	}
	for k, a := range allowances {
		if allowanceOut(a, day, k, now) {
			target(k, want{nextMidnight(now), 0, allowanceBy}, false)
		}
	}
	ours := func(by string) bool { return by == scheduleBy || by == allowanceBy }
	have := map[string]pauseEntry{}
	for _, p := range st.Paused {
		have[p.MAC] = p
	}
	for _, p := range st.Paused {
		if _, ok := desired[p.MAC]; !ok && ours(p.By) {
			var got map[string]any
			if err := s.cfg.Broker.Call(ctx, "core.pause.clear", map[string]any{"mac": p.MAC}, proto.Actor{User: p.By}, &got); err != nil {
				s.cfg.Logger.Printf("rules: %s could not be resumed: %v", p.MAC, err)
			}
		}
	}
	for mac, w := range desired {
		if p, ok := have[mac]; ok {
			if !ours(p.By) {
				continue // somebody's own pause: theirs
			}
			if p.Until != nil && p.Until.Unix() == w.until.Unix() && p.Person == w.person && p.By == w.by {
				continue
			}
		}
		args := map[string]any{"mac": mac, "until": w.until.UTC().Format(time.RFC3339)}
		if w.person != 0 {
			args["person"] = w.person
		}
		var got map[string]any
		if err := s.cfg.Broker.Call(ctx, "core.pause.set", args, proto.Actor{User: w.by}, &got); err != nil {
			s.cfg.Logger.Printf("rules: %s could not be paused: %v", mac, err)
		} else if p, _ := got["problem"].(string); p != "" {
			s.cfg.Logger.Printf("rules: %s could not be paused: %s", mac, p)
		}
	}
}

/* scheduleOwn says the target is the requester's own: their person, or a
 * device given to it. */
func (s *Server) scheduleOwn(ctx context.Context, u *store.User, person int64, mac string) bool {
	if u == nil {
		return false
	}
	people, _ := s.cfg.Store.People(ctx)
	var mine int64
	for _, p := range people {
		if p.Username != "" && p.Username == u.Username {
			mine = p.ID
		}
	}
	if mine == 0 {
		return false
	}
	if person != 0 {
		return person == mine
	}
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	return owners[strings.ToLower(mac)] == mine
}

// mayEditSchedule: anybody on the household page, but not for themselves unless they may pause any device.
func (s *Server) mayEditSchedule(ctx context.Context, u *store.User, person int64, mac string) bool {
	return httpx.Grants(ctx).Can("core.device.pause") || !s.scheduleOwn(ctx, u, person, mac)
}

// scheduleView is a schedule as the household page shows it: its times, and what it does now.
type scheduleView struct {
	School       []pausesched.Window `json:"school"`
	Weekend      []pausesched.Window `json:"weekend"`
	By           string              `json:"by,omitempty"`
	Paused       bool                `json:"paused"`
	Until        int64               `json:"until,omitempty"`
	AllowedUntil int64               `json:"allowed_until,omitempty"`
	DayOff       bool                `json:"day_off,omitempty"`
	// AlsoUntil: tonight's bedtime takes the devices free of the rules too, until then (1.216.0).
	AlsoUntil int64 `json:"also_until,omitempty"`
	Next      int64 `json:"next,omitempty"`
	MayEdit   bool  `json:"may_edit"`
}

func (s *Server) viewSchedule(ctx context.Context, u *store.User, scheds map[string]pausesched.Schedule, names map[string]string,
	person int64, mac string, now time.Time) *scheduleView {
	v := &scheduleView{School: []pausesched.Window{}, Weekend: []pausesched.Window{}, MayEdit: s.mayEditSchedule(ctx, u, person, mac)}
	sc, ok := scheds[scheduleKey(person, mac)]
	if !ok {
		return v
	}
	v.School, v.Weekend = append(v.School, sc.School...), append(v.Weekend, sc.Weekend...)
	if v.By = names[sc.By]; v.By == "" {
		v.By = sc.By
	}
	in := sc.InForce(now)
	v.Paused, v.DayOff = in.Paused, in.DayOff
	if in.Blocked {
		v.Until = in.Block.End.Unix()
	}
	if !in.AllowedUntil.IsZero() {
		v.AllowedUntil = in.AllowedUntil.Unix()
	}
	if !in.Next.IsZero() {
		v.Next = in.Next.Unix()
	}
	if sc.AlsoUntil > now.Unix() {
		v.AlsoUntil = sc.AlsoUntil
	}
	return v
}

/* householdSchedule is the household page's "schedule" action: a person's
 * or a device's times set, or taken away when both lists are empty. */
func (s *Server) householdSchedule(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Person  int64               `json:"person"`
		MAC     string              `json:"mac"`
		School  []pausesched.Window `json:"school"`
		Weekend []pausesched.Window `json:"weekend"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	label, problem := s.scheduleTarget(ctx, req.Person, req.MAC)
	if problem != "" {
		refuse(problem)
		return
	}
	if !s.mayEditSchedule(ctx, u, req.Person, req.MAC) {
		refuse("Your own schedule is for somebody else to set.")
		return
	}
	sc := pausesched.Schedule{School: req.School, Weekend: req.Weekend, By: u.Username, At: s.now().Unix()}
	if sc.School == nil {
		sc.School = []pausesched.Window{}
	}
	if sc.Weekend == nil {
		sc.Weekend = []pausesched.Window{}
	}
	if err := sc.Check(); err != nil {
		refuse(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
		return
	}
	key := scheduleKey(req.Person, req.MAC)
	unlock := s.lockRules()
	defer unlock()
	scheds, err := s.loadSchedules(ctx)
	if err != nil {
		refuse("The schedules could not be read: " + err.Error())
		return
	}
	moment := label + "'s schedule changed"
	if sc.Empty() {
		delete(scheds, key)
		moment = label + "'s schedule taken away"
	} else {
		scheds[key] = sc
	}
	if err := s.saveSchedules(ctx, scheds); err != nil {
		refuse("The schedule could not be kept: " + err.Error())
		return
	}
	moment = strings.ToUpper(moment[:1]) + moment[1:]
	s.hhAudit(r, "core.household.schedule", key, scheduleWords(sc), true, moment)
	unlock()
	s.rulesTick(ctx)
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// scheduleWords is a schedule in a line, for the audit trail.
func scheduleWords(sc pausesched.Schedule) string {
	set := func(ws []pausesched.Window) string {
		var p []string
		for _, w := range ws {
			p = append(p, w.From+"-"+w.To)
		}
		if len(p) == 0 {
			return "none"
		}
		return strings.Join(p, ", ")
	}
	return "school days " + set(sc.School) + "; weekend " + set(sc.Weekend)
}

// scheduleTarget is what a schedule is for, named for Activity: a person, or a device.
func (s *Server) scheduleTarget(ctx context.Context, person int64, mac string) (string, string) {
	mac = strings.ToLower(strings.TrimSpace(mac))
	if (person == 0) == (mac == "") {
		return "", "Say which person, or which device."
	}
	if person != 0 {
		people, _ := s.cfg.Store.People(ctx)
		for _, p := range people {
			if p.ID == person {
				return p.Name, ""
			}
		}
		return "", "There is no such person."
	}
	if !pauseMAC(mac) {
		return "", "That is not a device's hardware address."
	}
	label := s.deviceLabels(ctx)[mac]
	if label == "" {
		label = "a device"
	}
	return "the " + label, ""
}

/* householdScheduleExcept is the household page's exceptions: "allow" for
 * some minutes or until the blocked time ends (0), "dayoff" -- no schedule
 * today -- or "clear", the schedule as it is again. */
func (s *Server) householdScheduleExcept(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Person  int64  `json:"person"`
		MAC     string `json:"mac"`
		Kind    string `json:"kind"`
		Minutes int    `json:"minutes"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	label, problem := s.scheduleTarget(ctx, req.Person, req.MAC)
	if problem != "" {
		refuse(problem)
		return
	}
	if !s.mayEditSchedule(ctx, u, req.Person, req.MAC) {
		refuse("Your own schedule is for somebody else to change.")
		return
	}
	key := scheduleKey(req.Person, req.MAC)
	unlock := s.lockRules()
	defer unlock()
	scheds, err := s.loadSchedules(ctx)
	if err != nil {
		refuse("The schedules could not be read: " + err.Error())
		return
	}
	sc, ok := scheds[key]
	if !ok {
		refuse(strings.ToUpper(label[:1]) + label[1:] + " has no schedule.")
		return
	}
	now := s.now()
	var moment, detail string
	switch req.Kind {
	case "allow":
		in := sc.InForce(now)
		if !in.Blocked {
			refuse("The schedule does not pause " + label + " now.")
			return
		}
		until := in.Block.End
		if req.Minutes != 0 {
			if req.Minutes < 0 || req.Minutes > 24*60 {
				refuse("Allow for a number of minutes, a day at most.")
				return
			}
			until = now.Add(time.Duration(req.Minutes) * time.Minute)
		}
		sc.AllowUntil, sc.AllowBy = until.Unix(), u.Username
		detail = pauseWords(until, now)
		moment = "The internet allowed for " + label + " " + detail + ", over the schedule"
	case "later":
		/* Bedtime later tonight (1.214.0, the app's Later): before the
		 * next blocked time starts, an allowance from its start for some
		 * minutes, so it begins that much later. Its reminder then stays
		 * quiet (remindBedtimes asks whether the start will pause). */
		in := sc.InForce(now)
		if in.Blocked {
			refuse("The schedule pauses " + label + " already: use Allow.")
			return
		}
		if in.Next.IsZero() || in.Next.Sub(now) > 12*time.Hour {
			refuse("The schedule doesn't pause " + label + " in the next 12 hours.")
			return
		}
		if req.Minutes < 1 || req.Minutes > 4*60 {
			refuse("Later is from a minute to four hours.")
			return
		}
		until := in.Next.Add(time.Duration(req.Minutes) * time.Minute)
		sc.AllowUntil, sc.AllowBy = until.Unix(), u.Username
		detail = "from " + in.Next.Format("15:04") + " to " + until.Format("15:04")
		moment = upFirst(label) + "'s bedtime moved to " + until.Format("15:04") + " tonight"
	case "also":
		/* The phone too, tonight (1.216.0): a person's devices free of
		 * their rules paused with them, the blocked time now or the next
		 * one, within 12 hours. */
		if req.Person == 0 {
			refuse("Only a person's bedtime leaves devices out.")
			return
		}
		in := sc.InForce(now)
		end := in.Block.End
		if !in.Blocked {
			if in.Next.IsZero() || in.Next.Sub(now) > 12*time.Hour {
				refuse("The schedule doesn't pause " + label + " in the next 12 hours.")
				return
			}
			end = sc.InForce(in.Next.Add(time.Minute)).Block.End
		}
		sc.AlsoUntil, sc.AlsoBy = end.Unix(), u.Username
		detail = "every device until " + end.Format("15:04")
		moment = upFirst(label) + "'s bedtime takes every device of theirs tonight"
	case "dayoff":
		sc.DayOff, sc.DayOffBy = pausesched.Day(now), u.Username
		detail = "no schedule today"
		moment = "No schedule today for " + label
	case "clear":
		sc.AllowUntil, sc.AllowBy, sc.DayOff, sc.DayOffBy = 0, "", "", ""
		sc.AlsoUntil, sc.AlsoBy = 0, ""
		detail = "the schedule as it is"
		moment = label + "'s schedule is followed again"
		moment = strings.ToUpper(moment[:1]) + moment[1:]
	default:
		refuse("kind is allow, later, also, dayoff or clear")
		return
	}
	scheds[key] = sc
	if err := s.saveSchedules(ctx, scheds); err != nil {
		refuse("The schedule could not be kept: " + err.Error())
		return
	}
	s.hhAudit(r, "core.household.schedule."+req.Kind, key, detail, true, moment)
	unlock()
	s.rulesTick(ctx)
	// An ask of theirs, answered by it (1.229.1).
	if req.Kind == "allow" || req.Kind == "dayoff" {
		m := 0
		if req.Kind == "allow" {
			m = req.Minutes
		}
		s.settleAsk(ctx, req.Person, req.MAC, u.Username, m)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* liftSchedule is a Resume of a pause a schedule made: an allowance until
 * that blocked time ends, of the schedule that made it -- the device's
 * own, else its person's. "" when done. */
func (s *Server) liftSchedule(ctx context.Context, by string, mac string) string {
	unlock := s.lockRules()
	defer unlock()
	scheds, err := s.loadSchedules(ctx)
	if err != nil {
		return err.Error()
	}
	now := s.now()
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	keys := []string{scheduleKey(0, mac)}
	if id := owners[strings.ToLower(mac)]; id != 0 {
		keys = append(keys, scheduleKey(id, ""))
	}
	done := false
	for _, k := range keys {
		sc, ok := scheds[k]
		if !ok {
			continue
		}
		if in := sc.InForce(now); in.Paused {
			sc.AllowUntil, sc.AllowBy = in.Block.End.Unix(), by
			scheds[k], done = sc, true
		}
	}
	if !done {
		return "No schedule pauses it now."
	}
	if err := s.saveSchedules(ctx, scheds); err != nil {
		return err.Error()
	}
	unlock()
	s.rulesTick(ctx)
	s.settleAsk(ctx, 0, mac, by, 0)
	return ""
}

/* lockRules holds the household's rules -- the schedules, the
 * allowances and the day's usage -- while one is read, changed and kept;
 * what it answers lets them go, once, however often it is called. */
func (s *Server) lockRules() func() {
	s.rulesMu.Lock()
	var once sync.Once
	return func() { once.Do(s.rulesMu.Unlock) }
}

var pauseMACRE = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

// pauseMAC says it is a hardware address as the panel writes them.
func pauseMAC(mac string) bool { return pauseMACRE.MatchString(mac) }
