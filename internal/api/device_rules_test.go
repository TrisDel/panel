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

/* A device left out of its person's rules (1.216.0): Sam's phone has
 * mobile data. His bedtime pauses his tablet and not the phone; his own
 * leave to change that he hasn't; "the phone too, tonight" takes it; a
 * pause of him leaves it, unless also; a new phone given to him is asked
 * about, once; and devices that each had the same schedule become one
 * bedtime, the one without left free. */
func TestADeviceLeftOutOfItsPersonsRules(t *testing.T) {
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
	j := func(ws []pausesched.Window) string {
		var p []string
		for _, x := range ws {
			p = append(p, `{"from":"`+x.From+`","to":"`+x.To+`"}`)
		}
		return "[" + strings.Join(p, ",") + "]"
	}
	times := `"school":` + j(school) + `,"weekend":` + j(weekend)

	// Sam may not free his own phone; Mom may.
	if got := post(kid, "device-rules", `{"mac":"`+phone+`","free":true}`); got["ok"] != false {
		t.Errorf("his own phone, by him: %v", got)
	}
	if got := post(mom, "device-rules", `{"mac":"`+phone+`","free":true}`); got["ok"] != true {
		t.Fatalf("freed: %v", got)
	}
	if got := post(mom, "schedule", `{"person":`+kidID+`,`+times+`}`); got["ok"] != true {
		t.Fatalf("bedtime: %v", got)
	}
	if p, ok := byMAC()[tablet]; !ok || p.By != "(schedule)" {
		t.Errorf("the tablet, by his bedtime: %+v", p)
	}
	if _, ok := byMAC()[phone]; ok {
		t.Error("the phone paused by his bedtime")
	}
	// The household page says so.
	_, hh := mom.do("GET", "/api/household", "")
	if s := fmt.Sprint(hh["pause"]); !strings.Contains(s, "free:true") || !strings.Contains(s, "phone:true") {
		t.Errorf("the page: %s", s)
	}
	// The phone too, tonight.
	if got := post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"also"}`); got["ok"] != true {
		t.Fatalf("also: %v", got)
	}
	if p := byMAC()[phone]; p.By != "(schedule)" || p.Until == nil || p.Until.Unix() != end.Unix() {
		t.Errorf("the phone, tonight: %+v", p)
	}
	if got := post(mom, "schedule-except", `{"mac":"`+tablet+`","kind":"also"}`); got["ok"] != false {
		t.Errorf("also, of a device: %v", got)
	}
	// Followed again as it was: the phone let go.
	post(mom, "schedule-except", `{"person":`+kidID+`,"kind":"clear"}`)
	if _, ok := byMAC()[phone]; ok {
		t.Error("the phone still paused after tonight was taken back")
	}
	// A pause of Sam leaves the phone, unless also.
	post(mom, "schedule", `{"person":`+kidID+`,"school":[],"weekend":[]}`)
	until := clock.Add(time.Hour).UTC().Format(time.RFC3339)
	if got := post(mom, "pause", `{"person":`+kidID+`,"until":"`+until+`"}`); got["ok"] != true {
		t.Fatalf("paused: %v", got)
	}
	if _, ok := byMAC()[phone]; ok {
		t.Error("the phone paused with him")
	}
	post(mom, "pause", `{"person":`+kidID+`,"resume":true}`)
	if got := post(mom, "pause", `{"person":`+kidID+`,"until":"`+until+`","also":["`+phone+`"]}`); got["ok"] != true {
		t.Fatalf("paused, also: %v", got)
	}
	if p, ok := byMAC()[phone]; !ok || p.Person != kidP.ID {
		t.Errorf("the phone, also: %+v", p)
	}
	post(mom, "pause", `{"person":`+kidID+`,"resume":true}`)
	if _, ok := byMAC()[phone]; ok {
		t.Error("the phone not resumed with him")
	}

	// A new phone given to him: asked about, once.
	const galaxy = "aa:bb:cc:00:00:04"
	st.RecordDevicesSeen(ctx, []string{galaxy}, nil, nil, map[string]string{galaxy: "Galaxy-A14"})
	_, got := admin.do("POST", "/api/device-owner", `{"mac":"`+galaxy+`","person_id":`+kidID+`}`)
	if got["ask_mobile"] != true {
		t.Errorf("a new phone, not asked about: %v", got)
	}
	post(mom, "device-rules", `{"mac":"`+galaxy+`","free":false}`)
	admin.do("POST", "/api/device-owner", `{"mac":"`+galaxy+`","person_id":0}`)
	if _, got := admin.do("POST", "/api/device-owner", `{"mac":"`+galaxy+`","person_id":`+kidID+`}`); got["ask_mobile"] == true {
		t.Errorf("asked again: %v", got)
	}
	if _, got := admin.do("POST", "/api/device-owner", `{"mac":"`+tv+`","person_id":`+kidID+`}`); got["ask_mobile"] == true {
		t.Errorf("a TV asked about: %v", got)
	}
	admin.do("POST", "/api/device-owner", `{"mac":"`+tv+`","person_id":0}`)
	admin.do("POST", "/api/device-owner", `{"mac":"`+galaxy+`","person_id":0}`)

	// As the operator had it: a schedule on each device but the phone. One bedtime.
	st.SetDeviceFree(ctx, phone, false, "mom")
	post(mom, "schedule", `{"mac":"`+tablet+`",`+times+`}`)
	_, hh = mom.do("GET", "/api/household", "")
	if !strings.Contains(fmt.Sprint(hh["pause"]), "one_bedtime:true") {
		t.Errorf("not offered one bedtime: %v", hh["pause"])
	}
	if got := post(kid, "schedule-merge", `{"person":`+kidID+`}`); got["ok"] != false {
		t.Errorf("merged by Sam: %v", got)
	}
	if got := post(mom, "schedule-merge", `{"person":`+kidID+`}`); got["ok"] != true || fmt.Sprint(got["left_out"]) != "1" {
		t.Fatalf("merged: %v", got)
	}
	scheds, _ := api.loadSchedules(ctx)
	if _, ok := scheds["d:"+tablet]; ok {
		t.Error("the tablet's own schedule kept")
	}
	if _, ok := scheds["p:"+kidID]; !ok {
		t.Error("no bedtime for Sam")
	}
	if !api.freeDevices(ctx)[phone] {
		t.Error("the phone, which had none, not left out")
	}
	if p, ok := byMAC()[tablet]; !ok || p.By != "(schedule)" || p.Person != kidP.ID {
		t.Errorf("the tablet, by his bedtime now: %+v", p)
	}
	if _, ok := byMAC()[phone]; ok {
		t.Error("the phone paused after the merge")
	}
	if got := post(mom, "schedule-merge", `{"person":`+kidID+`}`); got["ok"] != false {
		t.Errorf("merged twice: %v", got)
	}
}

func TestAPhoneIsKnownByItsName(t *testing.T) {
	for label, want := range map[string]bool{"iPhone": true, "Sams-iPhone": true, "Galaxy-A14": true, "android-5f2c": true, "Pixel 8": true,
		"iPad": false, "PlayStation": false, "LG TV": false, "telephone-exchange": false} {
		if looksLikePhone("", label) != want {
			t.Errorf("%s: %v", label, !want)
		}
	}
	if !looksLikePhone("phone", "Laptop") || looksLikePhone("tablet", "Galaxy Tab") {
		t.Error("the kind given wins")
	}
}

/* The devices list (1.216.0): here by whose or the room; new on top until
 * looked at; the week's others folded; rooms. */
func TestTheDevicesAtHome(t *testing.T) {
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	kid, _ := st.AddPerson(ctx, "Aiden", "teal", "")
	const phone, tv, newOne = "aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02", "aa:bb:cc:00:00:03"
	st.RecordDevicesSeen(ctx, []string{phone, tv, newOne}, nil, nil, map[string]string{phone: "Aidens-iPhone", tv: "LG TV", newOne: "Galaxy-A14"})
	st.SetDeviceOwner(ctx, phone, kid.ID)
	st.SetDeviceFree(ctx, phone, true, "mom")
	st.SetDeviceRoom(ctx, tv, "Living room", "mom")
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)),
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	_, got := mom.do("GET", "/api/household/devices", "")
	s := fmt.Sprint(got["here"])
	for _, want := range []string{"Aidens-iPhone", "free:true", "phone:true", "room:Living room", "new:true", "Galaxy-A14"} {
		if !strings.Contains(s, want) {
			t.Errorf("here: no %q in %s", want, s)
		}
	}
	if fmt.Sprint(got["rooms"]) != "[Living room]" {
		t.Errorf("rooms: %v", got["rooms"])
	}
	mom.do("GET", "/api/household/devices?seen=1", "")
	_, got = mom.do("GET", "/api/household/devices", "")
	if s := fmt.Sprint(got["here"]); strings.Contains(s, "new:true") || !strings.Contains(s, "unsorted:true") {
		t.Errorf("looked at: still new, or no longer waiting: %s", s)
	}
	if err := st.SetDeviceRoom(ctx, tv, strings.Repeat("x", 31), "mom"); err == nil {
		t.Error("a room's name too long")
	}
}

/* Sorting devices from the household page or the app (1.216.1): a
 * grown-up of the house may say whose a device is, name it and put it in a
 * room; a child may not. */
func TestAGrownUpSortsTheDevices(t *testing.T) {
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	st.CreateUser(ctx, "kid", "Sam", "household pass 2", []string{"household"})
	kid, _ := st.AddPerson(ctx, "Sam", "green", "kid")
	const phone = "aa:bb:cc:00:00:01"
	st.RecordDevicesSeen(ctx, []string{phone}, nil, nil, map[string]string{phone: "Sams-iPhone"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)),
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	kidc := &panelClient{t: t, h: api.Handler()}
	kidc.signIn("kid", "household pass 2")
	// Sam has a daily time: a child, who answers nobody.
	api.saveAllowances(ctx, map[string]Allowance{"p:" + fmt.Sprint(kid.ID): {School: 60, Weekend: 60}})
	if _, got := kidc.do("POST", "/api/household/device-give", `{"mac":"`+phone+`","person":0}`); got["ok"] != false {
		t.Errorf("by the child: %v", got)
	}
	if _, got := mom.do("POST", "/api/household/device-give", `{"mac":"`+phone+`","person":`+fmt.Sprint(kid.ID)+`}`); got["ok"] != true || got["ask_mobile"] != true {
		t.Errorf("given: %v", got)
	}
	if owners, _ := st.DeviceOwners(ctx); owners[phone] != kid.ID {
		t.Errorf("not his: %v", owners)
	}
	if places, _ := st.DevicePlaces(ctx); places[phone].Place != "home" {
		t.Errorf("given, still new: %+v", places[phone])
	}
	if _, got := mom.do("POST", "/api/household/device-name", `{"mac":"`+phone+`","name":"Sam’s phone"}`); got["ok"] != true {
		t.Errorf("named: %v", got)
	}
	if l, _ := st.DeviceLabels(ctx); l[phone].Name != "Sam’s phone" {
		t.Errorf("the name: %+v", l[phone])
	}
	if _, got := mom.do("POST", "/api/household/device-room", `{"mac":"`+phone+`","room":"Kitchen"}`); got["ok"] != true {
		t.Errorf("a room: %v", got)
	}
	if owners, _ := st.DeviceOwners(ctx); owners[phone] != 0 {
		t.Error("in a room, still Sam's")
	}
	_, hh := mom.do("GET", "/api/household", "")
	if hh["may_sort"] != true {
		t.Errorf("may_sort: %v", hh["may_sort"])
	}
}

/* A grown-up or a child (1.217.0): guessed from the rules until said; said
 * by a grown-up, not by the child; and who answers the asks follows it. */
func TestAGrownUpOrAChild(t *testing.T) {
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	st.CreateUser(ctx, "kid", "Sam", "household pass 2", []string{"household"})
	mom, _ := st.AddPerson(ctx, "Mom", "blue", "mom")
	kid, _ := st.AddPerson(ctx, "Sam", "green", "kid")
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)),
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	momc := &panelClient{t: t, h: api.Handler()}
	momc.signIn("mom", "household pass 1")
	kidc := &panelClient{t: t, h: api.Handler()}
	kidc.signIn("kid", "household pass 2")
	roles := func() string {
		people, _ := st.People(ctx)
		var out []string
		for _, p := range people {
			role, said := api.roleOf(ctx, p)
			out = append(out, fmt.Sprint(p.Name, ":", role, ":", said))
		}
		return strings.Join(out, " ")
	}
	if got := roles(); got != "Mom:grown-up:false Sam:grown-up:false" {
		t.Errorf("guessed, no rules yet: %s", got)
	}
	api.saveAllowances(ctx, map[string]Allowance{"p:" + fmt.Sprint(kid.ID): {School: 60, Weekend: 60}})
	if got := roles(); got != "Mom:grown-up:false Sam:child:false" {
		t.Errorf("guessed from his daily time: %s", got)
	}
	if _, got := kidc.do("POST", "/api/household/person-role", `{"person":`+fmt.Sprint(kid.ID)+`,"role":"grown-up"}`); got["ok"] != false {
		t.Errorf("Sam made himself a grown-up: %v", got)
	}
	if _, got := momc.do("POST", "/api/household/person-role", `{"person":`+fmt.Sprint(kid.ID)+`,"role":"child"}`); got["ok"] != true {
		t.Errorf("said: %v", got)
	}
	// Said: a child without rules is still a child, and answers nobody.
	api.saveAllowances(ctx, map[string]Allowance{})
	if got := roles(); got != "Mom:grown-up:false Sam:child:true" {
		t.Errorf("said: %s", got)
	}
	ku, _ := st.GetUserByUsername(ctx, "kid")
	if api.answersAsks(ctx, *ku) {
		t.Error("a child answers the asks")
	}
	if _, got := momc.do("POST", "/api/household/person-role", `{"person":`+fmt.Sprint(mom.ID)+`,"role":"boss"}`); got["ok"] != false {
		t.Errorf("a role that isn't one: %v", got)
	}
}

func TestTheInternetsPortIsTheDefaultRoutes(t *testing.T) {
	f := filepath.Join(t.TempDir(), "route")
	os.WriteFile(f, []byte("Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"+
		"br-lan\t0014A8C0\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n"+
		"eth0\t00000000\t0100A8C0\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"), 0o644)
	if got := defaultRouteIface(f); got != "eth0" {
		t.Errorf("the internet's port: %q", got)
	}
	if got := defaultRouteIface(filepath.Join(t.TempDir(), "none")); got != "" {
		t.Errorf("no table: %q", got)
	}
}
