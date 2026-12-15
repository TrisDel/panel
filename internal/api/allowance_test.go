package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/nftusage"
	"panel/internal/pausesched"
	"panel/internal/store"
)

/* The daily allowance (1.141.0, decisions 205-208), through the real
 * pause verbs and a stand-in for the broker's counters: Mom gives Sam
 * three minutes a day; a minute counts when one of his devices sends 120
 * packets or more in it, once however many do; used up, his devices are
 * paused by "(allowance)" with him until midnight, and it is said once;
 * more time, no limit today, today as set again; Resume as no limit today
 * on either page; a counter started again; a gap not guessed at; a
 * device's own beside its schedule, the later pause standing; Mom's own
 * pause left alone; midnight starts again; taken away, nothing counted. */
func TestDailyAllowance(t *testing.T) {
	real := time.Now()
	clock := time.Date(real.Year(), real.Month(), real.Day(), 12, 0, 0, 0, real.Location())

	var mu sync.Mutex
	counts := map[string]nftusage.Count{}
	since := clock
	var asked [][]string
	reg := bserver.NewRegistry()
	reg.Add(&bserver.Verb{Name: "core.usage.read", Module: "core", CoreOnly: true, HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				MACs []string `json:"macs"`
			}
			json.Unmarshal(req.Args, &a)
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, a.MACs)
			got := map[string]nftusage.Count{}
			for _, m := range a.MACs {
				got[m] = counts[m]
			}
			return bserver.UsageReading{Available: true, Since: since, Devices: got}, nil
		}})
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
	post := func(c *panelClient, action, body string) map[string]any {
		t.Helper()
		_, got := c.do("POST", "/api/household/"+action, body)
		return got
	}
	kidID := fmt.Sprint(kidP.ID)
	// A minute: the clock on, each device's count on by so many packets, the tick.
	minute := func(sent map[string]uint64) {
		t.Helper()
		clock = clock.Add(time.Minute)
		mu.Lock()
		for mac, n := range sent {
			c := counts[mac]
			c.Packets += n
			c.Bytes += n * 100
			counts[mac] = c
		}
		mu.Unlock()
		api.usageTick(ctx)
	}
	samView := func() (map[string]any, map[string]any) {
		t.Helper()
		_, page := mom.do("GET", "/api/household", "")
		for _, x := range page["pause"].(map[string]any)["people"].([]any) {
			if p := x.(map[string]any); p["name"] == "Sam" {
				pp, _ := p["paused"].(map[string]any)
				return p["allowance"].(map[string]any), pp
			}
		}
		t.Fatal("Sam not on the page")
		return nil, nil
	}
	used := func() int {
		a, _ := samView()
		return int(a["used"].(float64))
	}
	moments := func(text string) int {
		ms, _ := st.ListMoments(ctx, 200)
		n := 0
		for _, m := range ms {
			if m.Text == text {
				n++
			}
		}
		return n
	}

	// Not his own; not more than a day.
	if got := post(kid, "allowance", `{"person":`+kidID+`,"school":180,"weekend":180}`); got["ok"] != false {
		t.Errorf("his own: %v", got)
	}
	if got := post(mom, "allowance", `{"person":`+kidID+`,"school":1500,"weekend":60}`); got["ok"] != false {
		t.Errorf("more than a day taken: %v", got)
	}
	if got := post(mom, "allowance", `{"person":`+kidID+`,"school":3,"weekend":3}`); got["ok"] != true {
		t.Fatalf("set: %v", got)
	}
	a, _ := samView()
	if a["limit"] != 3.0 || a["left"] != 3.0 || a["used"] != 0.0 || a["out"] != false || a["by"] != "Mom" || a["may_edit"] != true {
		t.Errorf("set, on the page: %v", a)
	}
	// The first reading is where counting starts.
	minute(map[string]uint64{phone: 500})
	if used() != 0 {
		t.Errorf("the first reading counted: %d", used())
	}
	minute(map[string]uint64{phone: 200})
	minute(map[string]uint64{phone: 200, tablet: 300}) // both at once: one minute
	minute(map[string]uint64{phone: 119, tablet: 50})  // idling: none
	if used() != 2 {
		t.Errorf("used after an active minute, one on two devices and an idle one: %d", used())
	}
	if len(byMAC()) != 0 {
		t.Errorf("paused before it was used up: %v", pauses.List())
	}
	minute(map[string]uint64{tablet: 120})
	midnight := time.Date(clock.Year(), clock.Month(), clock.Day()+1, 0, 0, 0, 0, clock.Location())
	for _, mac := range []string{phone, tablet} {
		if p := byMAC()[mac]; p.By != "(allowance)" || p.Person != kidP.ID || p.Until == nil || !p.Until.Equal(midnight) {
			t.Errorf("%s once used up: %+v", mac, p)
		}
	}
	a, pp := samView()
	if a["out"] != true || a["left"] != 0.0 || pp == nil || pp["allowance"] != true || pp["by"] != "the daily internet time" {
		t.Errorf("used up, on the page: %v %v", a, pp)
	}
	const usedUp = "Sam's internet time for today is used up"
	minute(map[string]uint64{phone: 300}) // still sending (a counter that lags): said once all the same
	if moments(usedUp) != 1 {
		t.Errorf("used up said %d times", moments(usedUp))
	}
	// Not his to lift.
	if got := post(kid, "allowance-extra", `{"person":`+kidID+`,"kind":"add","minutes":30}`); got["ok"] != false || len(byMAC()) != 2 {
		t.Errorf("he gave himself more: %v", got)
	}
	if got := post(kid, "pause", `{"mac":"`+phone+`","resume":true}`); got["ok"] != false || byMAC()[phone].By != "(allowance)" {
		t.Errorf("he resumed his own phone: %v", got)
	}
	// Three more minutes (one went while the counter lagged): on again until they are used, and said again.
	if got := post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"add","minutes":3}`); got["ok"] != true || len(byMAC()) != 0 {
		t.Fatalf("more time: %v %v", got, pauses.List())
	}
	if got := post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"add","minutes":241}`); got["ok"] != false {
		t.Errorf("more than four hours at once: %v", got)
	}
	minute(map[string]uint64{phone: 300})
	if len(byMAC()) != 0 {
		t.Error("paused with a minute given left")
	}
	minute(map[string]uint64{phone: 300})
	if byMAC()[phone].By != "(allowance)" || moments(usedUp) != 2 {
		t.Errorf("the more time used: %v, said %d", pauses.List(), moments(usedUp))
	}
	// No limit today: on, counting on.
	post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"nolimit"}`)
	minute(map[string]uint64{phone: 300})
	if a, _ := samView(); len(byMAC()) != 0 || a["no_limit"] != true || a["used"] != 7.0 {
		t.Errorf("no limit today: %v %v", a, pauses.List())
	}
	// As set again: used up.
	post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"clear"}`)
	if byMAC()[tablet].By != "(allowance)" {
		t.Errorf("as set again, not paused: %v", pauses.List())
	}
	// The phone's own beside Sam's, not used up: a Resume lifts Sam's, not the phone's.
	post(mom, "allowance", `{"mac":"`+phone+`","school":600,"weekend":600}`)
	if got := post(mom, "pause", `{"mac":"`+phone+`","resume":true}`); got["ok"] != true || len(byMAC()) != 0 {
		t.Errorf("resumed with the phone's own beside: %v %v", got, pauses.List())
	}
	if d := api.loadUsage(ctx, clock); d.NoLimit["d:"+phone] != "" || d.NoLimit["p:"+kidID] != "mom" {
		t.Errorf("lifted: %v", d.NoLimit)
	}
	post(mom, "allowance", `{"mac":"`+phone+`","school":0,"weekend":0}`)
	post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"clear"}`)
	if got := api.liftAllowance(ctx, "mom", tv); got == "" {
		t.Error("a Resume taken as no limit with no allowance used up")
	}
	// Resume on the Network page, and on the household page: no limit today.
	if _, got := admin.do("POST", "/api/device-pause", `{"mac":"`+tablet+`","resume":true}`); got["ok"] != true || len(byMAC()) != 0 {
		t.Errorf("resumed on the Network page: %v %v", got, pauses.List())
	}
	post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"clear"}`)
	if got := post(mom, "pause", `{"mac":"`+phone+`","resume":true}`); got["ok"] != true || len(byMAC()) != 0 {
		t.Errorf("resumed on the household page: %v %v", got, pauses.List())
	}
	post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"clear"}`)
	post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"add","minutes":10}`)

	// A counter started again (the table loaded again): what it says since is what was sent.
	before := used()
	mu.Lock()
	since = clock
	counts[phone] = nftusage.Count{Packets: 150}
	mu.Unlock()
	clock = clock.Add(time.Minute)
	api.usageTick(ctx)
	if used() != before+1 {
		t.Errorf("a counter started again: %d, was %d", used(), before)
	}
	minute(map[string]uint64{phone: 10})
	// Started again and already past where it was: still all of it since.
	before = used()
	mu.Lock()
	since = clock
	c := counts[phone]
	c.Packets += 50
	counts[phone] = c
	mu.Unlock()
	clock = clock.Add(time.Minute)
	api.usageTick(ctx)
	if used() != before+1 {
		t.Errorf("a counter started again, past the last reading: %d, was %d", used(), before)
	}
	// A gap of five minutes: where counting starts again, nothing guessed.
	clock = clock.Add(5 * time.Minute)
	before = used()
	minute(map[string]uint64{phone: 5000})
	if used() != before {
		t.Errorf("a gap counted: %d, was %d", used(), before)
	}

	// Mom's own pause over his allowance's: hers, left alone.
	post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"clear"}`)
	if byMAC()[phone].By != "(allowance)" {
		t.Fatalf("not used up for Mom's pause: %v", pauses.List())
	}
	post(mom, "pause", `{"mac":"`+phone+`","until":"`+clock.Add(48*time.Hour-time.Minute).UTC().Format(time.RFC3339)+`"}`)
	if p := byMAC()[phone]; p.By != "mom" {
		t.Fatalf("Mom's pause: %+v", p)
	}
	minute(nil)
	if p := byMAC()[phone]; p.By != "mom" {
		t.Errorf("the allowance took Mom's pause: %+v", p)
	}
	post(mom, "pause", `{"mac":"`+phone+`","resume":true}`)

	// The TV's own, beside its schedule: the later pause stands.
	end := clock.Add(time.Hour).Truncate(time.Minute)
	win := []pausesched.Window{{From: clock.Add(-time.Minute).Format("15:04"), To: end.Format("15:04")}}
	j, _ := json.Marshal(map[string]any{"mac": tv, "school": win, "weekend": win})
	post(mom, "schedule", string(j))
	if p := byMAC()[tv]; p.By != "(schedule)" || !p.Until.Equal(end) {
		t.Fatalf("the TV's schedule: %+v", p)
	}
	post(mom, "allowance", `{"mac":"`+tv+`","school":1,"weekend":1}`)
	unlock := api.lockRules()
	d := api.loadUsage(ctx, clock)
	d.Used["d:"+tv] = 1
	api.saveUsage(ctx, d)
	unlock()
	api.rulesTick(ctx)
	if p := byMAC()[tv]; p.By != "(allowance)" || !p.Until.Equal(midnight) || p.Person != 0 {
		t.Errorf("the TV used up beside its schedule: %+v", p)
	}
	// Given to Sam, and Sam paused by Mom: her pause over the allowance's, until she resumes him.
	st.SetDeviceOwner(ctx, tv, kidP.ID)
	post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"nolimit"}`)
	if got := post(mom, "pause", `{"person":`+kidID+`}`); got["ok"] != true || byMAC()[tv].By != "mom" {
		t.Errorf("Sam paused over the TV's allowance: %v %+v", got, byMAC()[tv])
	}
	post(mom, "pause", `{"person":`+kidID+`,"resume":true}`)
	post(mom, "allowance-extra", `{"person":`+kidID+`,"kind":"clear"}`)
	st.SetDeviceOwner(ctx, tv, 0)
	api.rulesTick(ctx)
	if p := byMAC()[tv]; p.By != "(allowance)" {
		t.Errorf("the TV after Sam was resumed: %+v", p)
	}
	post(mom, "allowance", `{"mac":"`+tv+`","school":0,"weekend":0}`)
	if p := byMAC()[tv]; p.By != "(schedule)" || !p.Until.Equal(end) {
		t.Errorf("the TV's allowance taken away, its schedule's pause not back: %+v", p)
	}
	/* Both to midnight: the schedule's, until it is taken away, then the
	 * allowance's -- said so. */
	toMidnight := []pausesched.Window{{From: clock.Add(-time.Minute).Format("15:04"), To: "00:00"}}
	j, _ = json.Marshal(map[string]any{"mac": tv, "school": toMidnight, "weekend": toMidnight})
	post(mom, "schedule", string(j))
	post(mom, "allowance", `{"mac":"`+tv+`","school":1,"weekend":1}`)
	unlock = api.lockRules()
	d = api.loadUsage(ctx, clock)
	d.Used["d:"+tv] = 1
	api.saveUsage(ctx, d)
	unlock()
	api.rulesTick(ctx)
	post(mom, "schedule", `{"mac":"`+tv+`","school":[],"weekend":[]}`)
	if p := byMAC()[tv]; p.By != "(allowance)" || !p.Until.Equal(midnight) {
		t.Errorf("the schedule taken away, the allowance's pause to the same midnight: %+v", p)
	}
	post(mom, "allowance", `{"mac":"`+tv+`","school":0,"weekend":0}`)

	// Midnight: a new day, nothing used, nothing paused.
	if byMAC()[tablet].By != "(allowance)" {
		t.Fatalf("not used up before midnight: %v", pauses.List())
	}
	clock = midnight.Add(30 * time.Second)
	api.rulesTick(ctx)
	if len(byMAC()) != 0 || used() != 0 {
		t.Errorf("after midnight: used %d, %v", used(), pauses.List())
	}

	// Read on its own, every UsageEvery.
	mu.Lock()
	n0 := len(asked)
	mu.Unlock()
	hk, stop := context.WithCancel(ctx)
	api.cfg.UsageEvery, api.cfg.ScheduleEvery = 20*time.Millisecond, time.Hour
	done := make(chan struct{})
	go func() { api.Housekeeping(hk); close(done) }()
	for i := 0; i < 250; i++ {
		mu.Lock()
		k := len(asked)
		mu.Unlock()
		if k >= n0+2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	<-done
	mu.Lock()
	if len(asked) < n0+2 {
		t.Errorf("the counters not read on their own: %d", len(asked)-n0)
	}
	mu.Unlock()

	// Taken away: nothing counted; the counting table let go, once.
	post(mom, "allowance", `{"person":`+kidID+`,"school":0,"weekend":0}`)
	mu.Lock()
	n := len(asked)
	mu.Unlock()
	minute(map[string]uint64{phone: 500})
	minute(map[string]uint64{phone: 500})
	mu.Lock()
	if len(asked) != n+1 || len(asked[n]) != 0 {
		t.Errorf("after it was taken away, asked: %v", asked[n:])
	}
	mu.Unlock()

	for _, action := range []string{"core.household.allowance", "core.household.allowance.add", "core.household.allowance.nolimit", "core.household.allowance.clear"} {
		if es, _ := st.ListAudit(ctx, store.AuditQuery{Action: action, Limit: 20}); len(es) == 0 {
			t.Errorf("no %s in the audit trail", action)
		}
	}
	for _, text := range []string{"Sam's daily internet time changed", "Sam given 3 min more internet time today", "No internet time limit today for Sam",
		"Sam's internet time today is as set again", "Sam's daily internet time taken away"} {
		if moments(text) == 0 {
			t.Errorf("not on Activity: %q", text)
		}
	}
	if !strings.Contains(fmt.Sprint(asked[0]), phone) {
		t.Errorf("the phone not counted: %v", asked[0])
	}
}
