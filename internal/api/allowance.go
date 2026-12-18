package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/httpx"
	"panel/internal/nftusage"
	"panel/internal/pausesched"
	"panel/internal/store"
)

/* The daily allowance (1.141.0; design/appliances.md, decisions 205-208):
 * so many minutes of internet a day, school days' and the weekend's, for a
 * person -- all their devices together, a minute on two at once counted
 * once -- or for a device. A minute counts when a device sends more than
 * ActivePackets through the router in it (the broker counts, by hardware
 * address, core.usage.read); idling does not. Used up, it is paused until
 * midnight, by "(allowance)", through the same tick as the schedules
 * (rulesTick); more time, or no limit today, from the household page.
 *
 * Kept in household state: the amounts in "pause.allowances", keyed as
 * the schedules are (p:<id>, d:<mac>), and today's minutes in
 * "pause.usage", started again at midnight in the router's clock. */

const (
	allowanceBy  = "(allowance)"
	allowancesKV = "pause.allowances"
	usageKV      = "pause.usage"
	// ActivePackets is how many packets a device sends in a minute for it to be a minute used.
	defaultActivePackets = 120
)

// Allowance is a person's or a device's minutes a day; 0, no limit that day.
type Allowance struct {
	School  int    `json:"school"`
	Weekend int    `json:"weekend"`
	By      string `json:"by"`
	At      int64  `json:"at"`
}

// today is the minutes for t's day, by whether it is a school day.
func (a Allowance) today(t time.Time) int {
	if pausesched.SchoolDay(t) {
		return a.School
	}
	return a.Weekend
}

/* usageDay is one day's minutes: used, given on top, no limit (by whom),
 * and which were said used up on Activity. */
type usageDay struct {
	Day     string            `json:"day"`
	Used    map[string]int    `json:"used"`
	Extra   map[string]int    `json:"extra,omitempty"`
	NoLimit map[string]string `json:"no_limit,omitempty"`
	Said    map[string]bool   `json:"said,omitempty"`
	// Warned is, for each key told "10 minutes left", the day's minutes it was told against (notify.go).
	Warned map[string]int `json:"warned,omitempty"`
}

// usageSeen is a device's last reading, to take the next one from.
type usageSeen struct {
	count nftusage.Count
	since time.Time
	at    time.Time
}

func (s *Server) loadAllowances(ctx context.Context) (map[string]Allowance, error) {
	out := map[string]Allowance{}
	v, err := s.cfg.Store.HouseholdGet(ctx, allowancesKV)
	if err != nil {
		return out, err
	}
	if v != "" {
		if err := json.Unmarshal([]byte(v), &out); err != nil {
			return map[string]Allowance{}, fmt.Errorf("the allowances as kept are not readable: %w", err)
		}
	}
	return out, nil
}

func (s *Server) saveAllowances(ctx context.Context, m map[string]Allowance) error {
	if len(m) == 0 {
		return s.cfg.Store.HouseholdSet(ctx, allowancesKV, "")
	}
	b, _ := json.Marshal(m)
	return s.cfg.Store.HouseholdSet(ctx, allowancesKV, string(b))
}

// loadUsage is today's minutes: a fresh day when what is kept is another day's, or unreadable.
func (s *Server) loadUsage(ctx context.Context, now time.Time) usageDay {
	d := usageDay{}
	if v, _ := s.cfg.Store.HouseholdGet(ctx, usageKV); v != "" {
		json.Unmarshal([]byte(v), &d)
	}
	if d.Day != pausesched.Day(now) {
		d = usageDay{Day: pausesched.Day(now)}
	}
	if d.Used == nil {
		d.Used = map[string]int{}
	}
	if d.Extra == nil {
		d.Extra = map[string]int{}
	}
	if d.NoLimit == nil {
		d.NoLimit = map[string]string{}
	}
	if d.Said == nil {
		d.Said = map[string]bool{}
	}
	if d.Warned == nil {
		d.Warned = map[string]int{}
	}
	return d
}

func (s *Server) saveUsage(ctx context.Context, d usageDay) error {
	b, _ := json.Marshal(d)
	return s.cfg.Store.HouseholdSet(ctx, usageKV, string(b))
}

// allowanceOut says the allowance is used up today: a limit, not lifted, reached.
func allowanceOut(a Allowance, d usageDay, key string, now time.Time) bool {
	limit := a.today(now)
	if limit <= 0 || d.NoLimit[key] != "" || d.Day != pausesched.Day(now) {
		return false
	}
	return d.Used[key] >= limit+d.Extra[key]
}

// nextMidnight is when today ends, in now's clock.
func nextMidnight(now time.Time) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, now.Location())
}

func (s *Server) activePackets() uint64 {
	if s.cfg.ActivePackets > 0 {
		return uint64(s.cfg.ActivePackets)
	}
	return defaultActivePackets
}

func (s *Server) usageEvery() time.Duration {
	if s.cfg.UsageEvery > 0 {
		return s.cfg.UsageEvery
	}
	return time.Minute
}

// keyMACs is the devices an allowance's key counts: the device, or every device given to the person.
func keyMACs(key string, owners map[string]int64) []string {
	if strings.HasPrefix(key, "d:") {
		return []string{strings.TrimPrefix(key, "d:")}
	}
	var id int64
	fmt.Sscanf(strings.TrimPrefix(key, "p:"), "%d", &id)
	var out []string
	for mac, owner := range owners {
		if owner == id {
			out = append(out, mac)
		}
	}
	return out
}

/* usageTick is a minute: the counters read for every device an
 * allowance counts, each device that sent more than ActivePackets since
 * the last reading in use, each allowance with a device in use a minute
 * further on -- once, however many are -- and the rules looked at again.
 * The first reading of a device, or one after a gap of more than two
 * minutes (the panel restarted), is where counting starts: nothing is
 * guessed for the time between. */
func (s *Server) usageTick(ctx context.Context) {
	if s.cfg.Broker == nil {
		return
	}
	now := s.now()
	s.rulesMu.Lock()
	allowances, err := s.loadAllowances(ctx)
	s.rulesMu.Unlock()
	if err != nil {
		s.cfg.Logger.Printf("allowance: %v", err)
		return
	}
	/* Whose devices are whose, or nothing this time: read as none, a
	 * person's allowance watched no device and the counting was let go --
	 * and missed until the next minute. Found at 1.175.0 behind the
	 * flaky TestDailyAllowance: its housekeeping stopped mid-read. */
	// A device free of its person's rules is not counted in their time (1.216.0).
	owners, err := s.ruledOwners(ctx)
	if err != nil {
		s.cfg.Logger.Printf("allowance: whose devices: %v", err)
		return
	}
	watch := map[string]bool{}
	for k := range allowances {
		for _, mac := range keyMACs(k, owners) {
			watch[mac] = true
		}
	}
	macs := make([]string, 0, len(watch))
	for mac := range watch {
		macs = append(macs, mac)
	}
	if len(macs) == 0 {
		if s.usageWatched {
			var got map[string]any
			s.cfg.Broker.Call(ctx, "core.usage.read", map[string]any{"macs": []string{}}, actorFor(allowanceBy), &got)
			s.usageWatched = false
		}
		s.usageLast = nil
		return
	}
	var reading struct {
		Available bool                      `json:"available"`
		Since     time.Time                 `json:"since"`
		Devices   map[string]nftusage.Count `json:"devices"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.usage.read", map[string]any{"macs": macs}, actorFor(allowanceBy), &reading); err != nil {
		s.cfg.Logger.Printf("allowance: reading the counters: %v", err)
		return
	}
	if !reading.Available {
		s.usageLast = nil
		return
	}
	s.usageWatched = true
	last := map[string]usageSeen{}
	active := map[string]bool{}
	for mac, c := range reading.Devices {
		last[mac] = usageSeen{c, reading.Since, now}
		prev, ok := s.usageLast[mac]
		if !ok || now.Sub(prev.at) > 2*s.usageEvery() || !now.After(prev.at) {
			continue
		}
		sent := c.Packets
		if prev.since.Equal(reading.Since) && c.Packets >= prev.count.Packets {
			sent = c.Packets - prev.count.Packets
		}
		if sent >= s.activePackets() {
			active[mac] = true
		}
	}
	s.usageLast = last

	var said []string
	warn := map[string]int{}
	unlock := s.lockRules()
	day := s.loadUsage(ctx, now)
	for k, a := range allowances {
		used := false
		for _, mac := range keyMACs(k, owners) {
			used = used || active[mac]
		}
		if !used {
			continue
		}
		day.Used[k]++
		// Ten minutes left, said once for each amount: more time given, said again near its end.
		if total := a.today(now) + day.Extra[k]; a.today(now) > 0 && day.NoLimit[k] == "" && day.Warned[k] != total {
			if left := total - day.Used[k]; left > 0 && left <= remindLeftAt {
				day.Warned[k] = total
				warn[k] = left
			}
		}
		if allowanceOut(a, day, k, now) && !day.Said[k] {
			day.Said[k] = true
			said = append(said, k)
		}
	}
	err = s.saveUsage(ctx, day)
	unlock()
	if err != nil {
		s.cfg.Logger.Printf("allowance: keeping today's minutes: %v", err)
	}
	for k, left := range warn {
		s.remindLeft(ctx, k, left)
	}
	for _, k := range said {
		label := s.keyLabel(ctx, k)
		s.addMoment(ctx, store.Moment{Source: "core", Kind: "household", Level: "good",
			Text: upFirst(possessive(label) + " internet time for today is used up"), Detail: "paused until midnight", Link: "household"})
	}
	s.rulesTick(ctx)
}

// keyLabel names an allowance's or a schedule's key, as Activity says it.
func (s *Server) keyLabel(ctx context.Context, key string) string {
	if strings.HasPrefix(key, "d:") {
		label, _ := s.scheduleTarget(ctx, 0, strings.TrimPrefix(key, "d:"))
		return label
	}
	var id int64
	fmt.Sscanf(strings.TrimPrefix(key, "p:"), "%d", &id)
	label, _ := s.scheduleTarget(ctx, id, "")
	return label
}

// actorFor is the broker's actor for what a rule does: "(allowance)", "(schedule)".
func actorFor(by string) proto.Actor { return proto.Actor{User: by} }

func possessive(label string) string { return label + "'s" }

func upFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// allowanceView is an allowance as the household page shows it: the amounts, and today.
type allowanceView struct {
	School  int    `json:"school"`
	Weekend int    `json:"weekend"`
	By      string `json:"by,omitempty"`
	// Limit is today's minutes, given ones included; 0, no limit today.
	Limit   int   `json:"limit"`
	Used    int   `json:"used"`
	Extra   int   `json:"extra,omitempty"`
	Left    int   `json:"left"`
	NoLimit bool  `json:"no_limit,omitempty"`
	Out     bool  `json:"out"`
	Until   int64 `json:"until,omitempty"`
	MayEdit bool  `json:"may_edit"`
}

func (s *Server) viewAllowance(ctx context.Context, u *store.User, allowances map[string]Allowance, day usageDay, names map[string]string,
	person int64, mac string, now time.Time) *allowanceView {
	key := scheduleKey(person, mac)
	v := &allowanceView{MayEdit: s.mayEditSchedule(ctx, u, person, mac), Used: day.Used[key]}
	a, ok := allowances[key]
	if !ok {
		return v
	}
	v.School, v.Weekend = a.School, a.Weekend
	if v.By = names[a.By]; v.By == "" {
		v.By = a.By
	}
	v.NoLimit = day.NoLimit[key] != ""
	if limit := a.today(now); limit > 0 && !v.NoLimit {
		v.Extra = day.Extra[key]
		v.Limit = limit + v.Extra
		if v.Left = v.Limit - v.Used; v.Left < 0 {
			v.Left = 0
		}
	}
	if v.Out = allowanceOut(a, day, key, now); v.Out {
		v.Until = nextMidnight(now).Unix()
	}
	return v
}

func hoursWords(min int) string {
	if min <= 0 {
		return "no limit"
	}
	h, m := min/60, min%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d min", m)
	case m == 0:
		return fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d h %d min", h, m)
}

/* householdAllowance is the household page's "allowance" action: a
 * person's or a device's minutes a day set, or taken away when both are
 * none. */
func (s *Server) householdAllowance(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Person  int64  `json:"person"`
		MAC     string `json:"mac"`
		School  int    `json:"school"`
		Weekend int    `json:"weekend"`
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
		refuse("Your own internet time is for somebody else to set.")
		return
	}
	for _, m := range []int{req.School, req.Weekend} {
		if m < 0 || m > 24*60 {
			refuse("A day's internet time is from none to 24 hours.")
			return
		}
	}
	key := scheduleKey(req.Person, req.MAC)
	unlock := s.lockRules()
	defer unlock()
	all, err := s.loadAllowances(ctx)
	if err != nil {
		refuse("The allowances could not be read: " + err.Error())
		return
	}
	a := Allowance{School: req.School, Weekend: req.Weekend, By: u.Username, At: s.now().Unix()}
	moment := possessive(label) + " daily internet time changed"
	if a.School == 0 && a.Weekend == 0 {
		delete(all, key)
		moment = possessive(label) + " daily internet time taken away"
	} else {
		all[key] = a
	}
	if err := s.saveAllowances(ctx, all); err != nil {
		refuse("The allowance could not be kept: " + err.Error())
		return
	}
	detail := "school days " + hoursWords(a.School) + "; weekend " + hoursWords(a.Weekend)
	unlock()
	s.hhAudit(r, "core.household.allowance", key, detail, true, upFirst(moment))
	s.rulesTick(ctx)
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* householdAllowanceExtra is today's exceptions: "add" minutes (four
 * hours at most at once), "nolimit" for the rest of today, or "clear",
 * today as set again. */
func (s *Server) householdAllowanceExtra(w http.ResponseWriter, r *http.Request) {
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
		refuse("Your own internet time is for somebody else to change.")
		return
	}
	key := scheduleKey(req.Person, req.MAC)
	now := s.now()
	unlock := s.lockRules()
	defer unlock()
	all, err := s.loadAllowances(ctx)
	if err != nil {
		refuse("The allowances could not be read: " + err.Error())
		return
	}
	a, ok := all[key]
	if !ok {
		refuse(upFirst(label) + " has no daily internet time.")
		return
	}
	day := s.loadUsage(ctx, now)
	var moment, detail string
	switch req.Kind {
	case "add":
		if req.Minutes < 1 || req.Minutes > 4*60 {
			refuse("More time is from a minute to four hours at once.")
			return
		}
		day.Extra[key] += req.Minutes
		detail = hoursWords(req.Minutes) + " more today"
		moment = upFirst(label) + " given " + hoursWords(req.Minutes) + " more internet time today"
	case "nolimit":
		day.NoLimit[key] = u.Username
		detail = "no limit today"
		moment = "No internet time limit today for " + label
	case "clear":
		delete(day.Extra, key)
		delete(day.NoLimit, key)
		detail = "today as set"
		moment = upFirst(possessive(label)) + " internet time today is as set again"
	default:
		refuse("kind is add, nolimit or clear")
		return
	}
	if !allowanceOut(a, day, key, now) {
		delete(day.Said, key) // used up again later, said again
	}
	if err := s.saveUsage(ctx, day); err != nil {
		refuse("Today's internet time could not be kept: " + err.Error())
		return
	}
	unlock()
	s.hhAudit(r, "core.household.allowance."+req.Kind, key, detail, true, moment)
	s.rulesTick(ctx)
	// An ask of theirs, answered by it (1.229.1).
	switch req.Kind {
	case "add":
		s.settleAsk(ctx, req.Person, req.MAC, u.Username, req.Minutes)
	case "nolimit":
		s.settleAsk(ctx, req.Person, req.MAC, u.Username, 0)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* liftAllowance is a Resume of a pause the allowance made: no limit for
 * the rest of today, of the allowance that made it -- the device's own,
 * its person's, or both. "" when done. */
func (s *Server) liftAllowance(ctx context.Context, by string, mac string) string {
	now := s.now()
	unlock := s.lockRules()
	defer unlock()
	all, err := s.loadAllowances(ctx)
	if err != nil {
		return err.Error()
	}
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	keys := []string{scheduleKey(0, mac)}
	if id := owners[strings.ToLower(mac)]; id != 0 {
		keys = append(keys, scheduleKey(id, ""))
	}
	day := s.loadUsage(ctx, now)
	done := false
	for _, k := range keys {
		if a, ok := all[k]; ok && allowanceOut(a, day, k, now) {
			day.NoLimit[k], done = by, true
			delete(day.Said, k)
		}
	}
	if !done {
		return "Its daily internet time does not pause it now."
	}
	if err := s.saveUsage(ctx, day); err != nil {
		return err.Error()
	}
	unlock()
	s.rulesTick(ctx)
	s.settleAsk(ctx, 0, mac, by, 0)
	return ""
}
