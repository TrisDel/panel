package api

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker"
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/pausesched"
	"panel/internal/store"
)

/* Pause schedules (1.140.0, decisions 201-204), through the real pause
 * verbs: Mom sets Sam's schedule, and his devices are paused by it until
 * its blocked time ends, a pause by "(schedule)", shown so; Sam may not set
 * or lift his own; Allow lifts it for a while, and Clear puts it back;
 * "No schedule today" lifts what ends today; a pause somebody made is left
 * alone; a device's own schedule; Resume in the Network page's drawer is an
 * allowance; a schedule taken away resumes what it paused. */
func TestPauseSchedules(t *testing.T) {
	real := time.Now()
	end := real.Add(time.Hour).Truncate(time.Minute)
	if end.Day() != real.Day() {
		end = time.Date(real.Year(), real.Month(), real.Day(), 23, 59, 0, 0, real.Location())
	}
	if !end.After(real.Add(time.Minute)) {
		t.Skip("too near midnight for a blocked time that ends today")
	}
	start := real.Add(-30 * time.Minute)
	if start.Day() != real.Day() {
		start = time.Date(real.Year(), real.Month(), real.Day(), 0, 0, 0, 0, real.Location())
	}
	win := []pausesched.Window{{From: start.Format("15:04"), To: end.Format("15:04")}}
	set := func() (school, weekend []pausesched.Window) {
		if pausesched.SchoolDay(end) {
			return win, []pausesched.Window{}
		}
		return []pausesched.Window{}, win
	}
	clock := real

	reg := bserver.NewRegistry()
	pauses := bserver.NewPauses(bserver.PausesConfig{Path: filepath.Join(t.TempDir(), "paused.json"),
		Available: func() bool { return true }, Logger: log.New(io.Discard, "", 0), Now: func() time.Time { return clock }})
	bserver.RegisterPauseVerbs(reg, pauses)
	dir, _ := os.MkdirTemp("", "brk")
	t.Cleanup(func() { os.RemoveAll(dir) })
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	client := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { client.Close() })
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	st.CreateUser(ctx, "kid", "Sam", "household pass 2", []string{"household"})
	st.CreateUser(ctx, "admin1", "Robin", "admin pass 1", []string{"admin"})
	kidP, _ := st.AddPerson(ctx, "Sam", "green", "kid")
	const phone, tablet, tv = "aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02", "aa:bb:cc:00:00:03"
	st.SetDeviceOwner(ctx, phone, kidP.ID)
	st.SetDeviceOwner(ctx, tablet, kidP.ID)
	st.RecordDevicesSeen(ctx, []string{phone, tablet, tv}, nil, nil, map[string]string{phone: "sams-iphone", tablet: "tablet", tv: "tv"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s",
		Now: func() time.Time { return clock }})
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	kid := &panelClient{t: t, h: api.Handler()}
	kid.signIn("kid", "household pass 2")
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	byMAC := func() map[string]bserver.Pause {
		out := map[string]bserver.Pause{}
		for _, p := range pauses.List() {
			out[p.MAC] = p
		}
		return out
	}
	post := func(c *panelClient, action string, body any) map[string]any {
		t.Helper()
		b := fmt.Sprint(body)
		if s, ok := body.(string); ok {
			b = s
		}
		_, got := c.do("POST", "/api/household/"+action, b)
		return got
	}
	kidID := fmt.Sprint(kidP.ID)
	school, weekend := set()
	sched := func(target string, s, w []pausesched.Window) string {
		j := func(ws []pausesched.Window) string {
			var p []string
			for _, x := range ws {
				p = append(p, `{"from":"`+x.From+`","to":"`+x.To+`"}`)
			}
			return "[" + strings.Join(p, ",") + "]"
		}
		return `{` + target + `,"school":` + j(s) + `,"weekend":` + j(w) + `}`
	}

	// Sam may not set his own.
	if got := post(kid, "schedule", sched(`"person":`+kidID, school, weekend)); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "Your own schedule") {
		t.Errorf("his own: %v", got)
	}
	if got := post(mom, "schedule", `{"person":`+kidID+`,"school":[{"from":"21:00","to":"21:00"}]}`); got["ok"] != false {
		t.Errorf("no time at all taken: %v", got)
	}
	// Mom sets it: his devices paused by it until the blocked time ends.
	if got := post(mom, "schedule", sched(`"person":`+kidID, school, weekend)); got["ok"] != true {
		t.Fatalf("set: %v", got)
	}
	for _, mac := range []string{phone, tablet} {
		p := byMAC()[mac]
		if p.By != "(schedule)" || p.Person != kidP.ID || p.Until == nil || p.Until.Unix() != end.Unix() {
			t.Errorf("%s: %+v", mac, p)
		}
	}
	if _, ok := byMAC()[tv]; ok {
		t.Error("the TV paused by Sam's schedule")
	}
	// The tablet's own schedule as well: still paused with Sam, and as before once taken away.
	if got := post(mom, "schedule", sched(`"mac":"`+tablet+`"`, school, weekend)); got["ok"] != true || byMAC()[tablet].Person != kidP.ID {
		t.Errorf("the tablet's own over Sam's: %v %+v", got, byMAC()[tablet])
	}
	post(mom, "schedule", `{"mac":"`+tablet+`","school":[],"weekend":[]}`)
	if p := byMAC()[tablet]; p.By != "(schedule)" || p.Person != kidP.ID {
		t.Errorf("the tablet after its own was taken away: %+v", p)
	}
	_, page := mom.do("GET", "/api/household", "")
	sam := page["pause"].(map[string]any)["people"].([]any)[0].(map[string]any)
	sv := sam["schedule"].(map[string]any)
	if pp, _ := sam["paused"].(map[string]any); pp == nil || pp["schedule"] != true || pp["by"] != "the schedule" || pp["may_resume"] != false ||
		sv["paused"] != true || sv["may_edit"] != true || sv["by"] != "Mom" || int64(sv["until"].(float64)) != end.Unix() {
		t.Errorf("Sam on Mom's page: %v", sam)
	}
	_, page = kid.do("GET", "/api/household", "")
	if sv := page["pause"].(map[string]any)["people"].([]any)[0].(map[string]any)["schedule"].(map[string]any); sv["may_edit"] != false {
		t.Errorf("Sam may change his own: %v", sv)
	}
	if got := post(kid, "schedule-except", `{"person":`+kidID+`,"kind":"allow","minutes":60}`); got["ok"] != false {
		t.Errorf("he lifted his own: %v", got)
	}
	if got := post(kid, "pause", `{"mac":"`+phone+`","resume":true}`); got["ok"] != false || byMAC()[phone].By != "(schedule)" {
		t.Errorf("he resumed his own phone: %v", got)
	}
	// Allowed 30 minutes: resumed; Clear: paused again.
	if got := post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"allow","minutes":30}`); got["ok"] != true || len(byMAC()) != 0 {
		t.Fatalf("allowed: %v %v", got, pauses.List())
	}
	_, page = mom.do("GET", "/api/household", "")
	if sv := page["pause"].(map[string]any)["people"].([]any)[0].(map[string]any)["schedule"].(map[string]any); sv["paused"] != false || sv["allowed_until"] == nil {
		t.Errorf("allowed, on the page: %v", sv)
	}
	clock = clock.Add(31 * time.Minute) // the allowance runs out
	if !end.After(clock) {
		t.Skip("too near midnight to see an allowance run out")
	}
	api.rulesTick(ctx)
	if p := byMAC()[phone]; p.By != "(schedule)" {
		t.Errorf("not paused again after the allowance: %+v", pauses.List())
	}
	if scs, _ := api.loadSchedules(ctx); scs["p:"+kidID].AllowUntil != 0 || scs["p:"+kidID].AllowBy != "" {
		t.Errorf("the allowance that ran out kept: %+v", scs["p:"+kidID])
	}
	if got := post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"allow","minutes":2000}`); got["ok"] != false {
		t.Errorf("allowed for more than a day: %v", got)
	}
	post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"allow","minutes":0}`) // until the blocked time ends
	if len(byMAC()) != 0 {
		t.Errorf("allowed until the end, still paused: %v", pauses.List())
	}
	post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"clear"}`)
	if len(byMAC()) != 2 {
		t.Errorf("cleared, not paused again: %v", pauses.List())
	}
	// No schedule today: its blocked time ends today.
	post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"dayoff"}`)
	if len(byMAC()) != 0 {
		t.Errorf("a day off, still paused: %v", pauses.List())
	}
	post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"clear"}`)

	if len(byMAC()) != 2 {
		t.Errorf("the day off cleared, not paused again: %v", pauses.List())
	}
	/* Later tonight (1.214.0, the app's Later): not while it pauses
	 * already; before it starts, from its start for the minutes asked, so
	 * nothing pauses until then; a pause more than 12 hours off is not
	 * "tonight". */
	if got := post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"later","minutes":30}`); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "use Allow") {
		t.Errorf("later while paused: %v", got)
	}
	if start.Hour() > 0 || start.Minute() >= 30 {
		post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"allow","minutes":0}`)
		clock = start.Add(-20 * time.Minute)
		api.rulesTick(ctx)
		post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"clear"}`)
		if got := post(kid, "schedule-except", `{"person":`+kidID+`,"kind":"later","minutes":30}`); got["ok"] != false {
			t.Errorf("Sam made his own bedtime later: %v", got)
		}
		if got := post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"later","minutes":30}`); got["ok"] != true {
			t.Errorf("later: %v", got)
		}
		clock = start.Add(10 * time.Minute)
		api.rulesTick(ctx)
		if len(byMAC()) != 0 {
			t.Errorf("paused though made later: %v", pauses.List())
		}
		clock = start.Add(31 * time.Minute)
		api.rulesTick(ctx)
		if len(byMAC()) != 2 {
			t.Errorf("not paused after the later start: %v", pauses.List())
		}
		clock = real
		post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"clear"}`)
		api.rulesTick(ctx)
	}
	// A pause somebody made is theirs: the schedule neither takes it over nor ends it.
	post(mom, "pause", `{"mac":"`+phone+`"}`) // Mom's own pause over the schedule's
	if p := byMAC()[phone]; p.By != "mom" || p.Until != nil {
		t.Fatalf("Mom's pause: %+v", p)
	}
	api.rulesTick(ctx)
	if p := byMAC()[phone]; p.By != "mom" {
		t.Errorf("the schedule took Mom's pause: %+v", p)
	}

	// A device's own schedule, and Resume on the Network page an allowance until it ends.
	if got := post(mom, "schedule", sched(`"mac":"`+tv+`"`, school, weekend)); got["ok"] != true || byMAC()[tv].By != "(schedule)" || byMAC()[tv].Person != 0 {
		t.Fatalf("the TV's: %v %+v", got, byMAC()[tv])
	}
	if _, got := admin.do("POST", "/api/device-pause", `{"mac":"`+tv+`","resume":true}`); got["ok"] != true {
		t.Fatalf("resumed on the Network page: %v", got)
	}
	api.rulesTick(ctx)
	if _, ok := byMAC()[tv]; ok {
		t.Error("paused again by its schedule after the Network page resumed it")
	}
	// And on the household page, by Mom: the same.
	post(mom, "schedule-except", `{"mac":"`+tv+`","kind":"clear"}`)
	if got := post(mom, "pause", `{"mac":"`+tv+`","resume":true}`); got["ok"] != true {
		t.Errorf("resumed on the household page: %v %v", got, pauses.List())
	}
	if _, ok := byMAC()[tv]; ok {
		t.Error("still paused after Mom's Resume")
	}

	// Taken away: what it paused is resumed; Mom's own pause stays.
	post(mom, "schedule", `{"person":`+kidID+`,"school":[],"weekend":[]}`)
	if p, ok := byMAC()[tablet]; ok {
		t.Errorf("the tablet still paused: %+v", p)
	}
	if p := byMAC()[phone]; p.By != "mom" {
		t.Errorf("Mom's pause went with the schedule: %+v", p)
	}

	// Not a hardware address; allowed when the schedule does not pause it.
	if got := post(mom, "schedule", sched(`"mac":"not a mac"`, school, weekend)); got["ok"] != false {
		t.Errorf("a schedule for no device: %v", got)
	}
	const lamp = "aa:bb:cc:00:00:08"
	later := []pausesched.Window{{From: real.Add(3 * time.Hour).Format("15:04"), To: real.Add(4 * time.Hour).Format("15:04")}}
	post(mom, "schedule", sched(`"mac":"`+lamp+`"`, later, later))
	if got := post(mom, "schedule-except", `{"mac":"`+lamp+`","kind":"allow","minutes":30}`); got["ok"] != false {
		t.Errorf("allowed outside its times: %v", got)
	}
	if got := api.liftSchedule(ctx, "mom", lamp); got == "" {
		t.Error("a Resume taken as an allowance with no schedule pausing it")
	}
	// An administrator's own: set by them.
	st.AddPerson(ctx, "Robin", "blue", "admin1")
	people, _ := st.People(ctx)
	for _, p := range people {
		if p.Username == "admin1" {
			if got := post(admin, "schedule", sched(fmt.Sprintf(`"person":%d`, p.ID), later, later)); got["ok"] != true {
				t.Errorf("an administrator's own: %v", got)
			}
		}
	}

	/* Longer than the broker's pause: 47 hours, taken on by a later tick.
	 * 12:00-11:59 and 11:59-12:00 every day join on; at 12:30 the blocked
	 * time the schedule sees runs to 11:59 the day after tomorrow. */
	const clockRadio = "aa:bb:cc:00:00:09"
	clock = time.Date(real.Year(), real.Month(), real.Day(), 12, 30, 0, 0, real.Location())
	always := []pausesched.Window{{From: "12:00", To: "11:59"}, {From: "11:59", To: "12:00"}}
	post(mom, "schedule", sched(`"mac":"`+clockRadio+`"`, always, always))
	if p := byMAC()[clockRadio]; p.Until == nil || p.Until.Unix() != clock.Add(47*time.Hour).Unix() {
		t.Errorf("not held to 47 hours: %+v", p)
	}
	// Given to Sam, and Sam paused by Mom: her pause over the schedule's, until she resumes him.
	st.SetDeviceOwner(ctx, clockRadio, kidP.ID)
	if got := post(mom, "pause", `{"person":`+kidID+`}`); got["ok"] != true || byMAC()[clockRadio].By != "mom" {
		t.Errorf("Sam paused over the clock radio's schedule: %v %+v", got, byMAC()[clockRadio])
	}
	post(mom, "pause", `{"person":`+kidID+`,"resume":true}`)
	api.rulesTick(ctx)
	if p := byMAC()[clockRadio]; p.By != "(schedule)" {
		t.Errorf("the clock radio after Sam was resumed: %+v", p)
	}
	clock = clock.Add(time.Hour)
	api.rulesTick(ctx)
	if p := byMAC()[clockRadio]; p.Until == nil || p.Until.Unix() != time.Date(real.Year(), real.Month(), real.Day()+2, 11, 59, 0, 0, real.Location()).Unix() {
		t.Errorf("not taken on to the end: %+v", p)
	}
	post(mom, "schedule", `{"mac":"`+clockRadio+`","school":[],"weekend":[]}`)

	// Looked at on its own, every ScheduleEvery: a schedule written straight into the store.
	const fridge = "aa:bb:cc:00:00:0a"
	all := []pausesched.Window{{From: "00:00", To: "23:59"}, {From: "23:59", To: "00:00"}}
	st.HouseholdSet(ctx, schedulesKV, `{"d:`+fridge+`":`+fmt.Sprintf(`{"school":[{"from":"%s","to":"%s"},{"from":"%s","to":"%s"}],"weekend":[{"from":"%s","to":"%s"},{"from":"%s","to":"%s"}],"by":"mom"}`,
		all[0].From, all[0].To, all[1].From, all[1].To, all[0].From, all[0].To, all[1].From, all[1].To)+`}`)
	hk, stop := context.WithCancel(ctx)
	api.cfg.ScheduleEvery = 20 * time.Millisecond
	done := make(chan struct{})
	go func() { api.Housekeeping(hk); close(done) }()
	for i := 0; i < 250 && byMAC()[fridge].By != "(schedule)"; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	<-done
	if byMAC()[fridge].By != "(schedule)" {
		t.Errorf("the schedules not looked at on their own: %v", pauses.List())
	}
	// Not readable: nothing done, rather than every schedule's pause taken off.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	api.rulesTick(gone)
	st.HouseholdSet(ctx, schedulesKV, "{not json")
	api.rulesTick(ctx)
	if byMAC()[fridge].By != "(schedule)" {
		t.Errorf("the schedules unreadable, their pauses taken off: %v", pauses.List())
	}

	// Written down, and said.
	for _, action := range []string{"core.household.schedule", "core.household.schedule.allow", "core.household.schedule.dayoff", "core.household.schedule.clear"} {
		if es, _ := st.ListAudit(ctx, store.AuditQuery{Action: action, Limit: 20}); len(es) == 0 {
			t.Errorf("no %s in the audit trail", action)
		}
	}
	ms, _ := st.ListMoments(ctx, 100)
	want := map[string]bool{"Sam's schedule changed": false, "The internet allowed for Sam for 30 minutes, over the schedule": false,
		"No schedule today for Sam": false, "Sam's schedule is followed again": false, "Sam's schedule taken away": false}
	for _, m := range ms {
		if _, ok := want[m.Text]; ok {
			want[m.Text] = true
		}
	}
	for text, seen := range want {
		if !seen {
			t.Errorf("not on Activity: %q", text)
		}
	}
}
