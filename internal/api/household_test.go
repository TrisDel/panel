package api

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* The answer (1.125.0): the internet first, then a restart that did not
 * help offers the router -- never before -- and panels not answering. */
func TestHouseholdStatus(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cases := []struct {
		name  string
		in    hhIn
		state string
		offer string
	}{
		{"all well", hhIn{Now: now, InternetKnown: true, Reachable: true}, "well", ""},
		{"down", hhIn{Now: now, InternetKnown: true}, "down", "connection"},
		{"down after a restart", hhIn{Now: now, InternetKnown: true, ConnAt: now.Add(-3 * time.Minute)}, "retry", "router"},
		{"down, the restart long ago", hhIn{Now: now, InternetKnown: true, ConnAt: now.Add(-time.Hour)}, "down", "connection"},
		{"well after a restart", hhIn{Now: now, InternetKnown: true, Reachable: true, ConnAt: now.Add(-time.Minute)}, "well", ""},
		{"just rebooted", hhIn{Now: now, InternetKnown: true, RebootAt: now.Add(-time.Minute), ConnAt: now.Add(-3 * time.Minute)}, "restarting", ""},
		{"rebooted a while ago, still down", hhIn{Now: now, InternetKnown: true, RebootAt: now.Add(-6 * time.Minute), ConnAt: now.Add(-8 * time.Minute)}, "retry", "router"},
		{"cannot tell", hhIn{Now: now}, "unknown", ""},
		{"a panel off", hhIn{Now: now, InternetKnown: true, Reachable: true, Offline: []string{"nas"}}, "warn", ""},
		{"the internet before a panel", hhIn{Now: now, InternetKnown: true, Offline: []string{"nas"}}, "down", "connection"},
	}
	for _, c := range cases {
		got := householdStatus(c.in)
		if got.State != c.state || got.Offer != c.offer || got.Title == "" {
			t.Errorf("%s: %+v, want %s offering %q", c.name, got, c.state, c.offer)
		}
	}
	two := householdStatus(hhIn{Now: now, InternetKnown: true, Reachable: true, Offline: []string{"nas", "pi"}})
	if !strings.Contains(two.Sub, "nas and pi aren't answering") {
		t.Errorf("two panels: %q", two.Sub)
	}
	if one := householdStatus(hhIn{Now: now, InternetKnown: true, Reachable: true, Offline: []string{"nas"}}); !strings.Contains(one.Sub, "nas isn't answering") {
		t.Errorf("one panel: %q", one.Sub)
	}
}

/* Who is at home: seen within ten minutes, under the person the device
 * belongs to, the rest under the house; called what it probably is; the
 * requester's own marked; nobody with nothing at home. */
func TestAtHome(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	seen := []store.DeviceSeen{
		{MAC: "aa:00:00:00:00:01", LastSeen: now.Add(-time.Minute), Name: "Annas-iPhone"},
		{MAC: "aa:00:00:00:00:02", LastSeen: now.Add(-9 * time.Minute)},
		{MAC: "aa:00:00:00:00:03", LastSeen: now.Add(-11 * time.Minute)}, // gone
		{MAC: "aa:00:00:00:00:04", LastSeen: now, Name: "appletv"},
		{MAC: "aa:00:00:00:00:05", LastSeen: now},
		{MAC: "aa:00:00:00:00:06", LastSeen: now.Add(-2 * time.Minute)},
	}
	people := []store.Person{{ID: 1, Name: "Anna", Colour: "blue", Username: "anna"}, {ID: 2, Name: "Robin", Colour: "violet"}, {ID: 3, Name: "Guest", Colour: "grey"}}
	owners := map[string]int64{"aa:00:00:00:00:01": 1, "aa:00:00:00:00:02": 1, "aa:00:00:00:00:03": 2, "aa:00:00:00:00:06": 2}
	kinds := map[string]string{"aa:00:00:00:00:01": "iPhone", "aa:00:00:00:00:02": "iPad", "aa:00:00:00:00:04": "Apple TV"}
	home, house := atHome(now, seen, owners, people, kinds, "anna")
	if len(home) != 2 || home[0].Name != "Anna" || !home[0].You || home[1].Name != "Robin" || home[1].You {
		t.Fatalf("people: %+v", home)
	}
	if got := home[0].Devices; len(got) != 2 || got[0].Label != "iPad" || got[1].Label != "iPhone" {
		t.Errorf("Anna's: %+v", got)
	}
	if got := home[1].Devices; len(got) != 1 || got[0].Label != "a device" {
		t.Errorf("Robin's (one gone, one nameless): %+v", got)
	}
	if len(house) != 2 || house[0].Label != "Apple TV" || house[1].Label != "a device" {
		t.Errorf("the house: %+v", house)
	}
	// Nobody signed in as anyone: nobody is "you" -- not a person with no account either.
	home2, _ := atHome(now, seen, owners, people, kinds, "")
	for _, p := range home2 {
		if p.You {
			t.Errorf("%s is marked as the requester, who has no account", p.Name)
		}
	}
}

// harness: a panel with a broker whose two restarts are counted.
func householdPanel(t *testing.T) (*Server, *store.Store, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	reg := bserver.NewRegistry()
	var conns, reboots atomic.Int32
	reg.Add(&bserver.Verb{Name: "core.uplink.restart", Module: "core", Mutates: true,
		Run: func(context.Context, proto.Request) (any, error) {
			conns.Add(1)
			return map[string]any{"ok": true, "iface": "wan0"}, nil
		}})
	reg.Add(&bserver.Verb{Name: "core.system.reboot", Module: "core", Mutates: true,
		Run: func(context.Context, proto.Request) (any, error) {
			reboots.Add(1)
			return map[string]any{"ok": true}, nil
		}})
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
	st.CreateUser(ctx, "anna", "Anna", "household pass 1", []string{"household"})
	st.CreateUser(ctx, "op", "", "operator pass 1", []string{"operator"})
	old, _ := st.CreateUser(ctx, "admin0", "Old Admin", "admin pass 0", []string{"admin"})
	st.CreateUser(ctx, "admin1", "Robin de Vries", "admin pass 1", []string{"admin"})
	if err := st.SetDisabled(ctx, old, true); err != nil {
		t.Fatal(err)
	}
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	return api, st, &conns, &reboots
}

/* The household role: its page and its actions, nothing else; the
 * restarts counted, spaced, written down with her name; the note. */
func TestTheHouseholdRole(t *testing.T) {
	api, st, conns, reboots := householdPanel(t)
	ctx := context.Background()
	anna := &panelClient{t: t, h: api.Handler()}
	anna.signIn("anna", "household pass 1")

	if code, got := anna.do("GET", "/api/household", ""); code != 200 || got["you"] != "Anna" || got["status"] == nil || got["tell"] != "Robin" {
		t.Fatalf("her page: %d %v", code, got)
	}
	/* Since 1.171.0 (decisions 304-306) the main pages, read only: the
	 * people, the devices, the modules and Activity's Recent; not the
	 * accounts, the audit trail, the logs, a module it was not given, or
	 * anything that changes. */
	for _, path := range []string{"/api/people", "/api/net-devices", "/api/modules", "/api/activity", "/api/checks"} {
		if code, _ := anna.do("GET", path, ""); code != 200 {
			t.Errorf("the household role cannot read %s: %d", path, code)
		}
	}
	for _, path := range []string{"/api/users", "/api/roles", "/api/audit", "/api/logs", "/api/upgrade", "/api/fleet", "/api/os", "/api/relay"} {
		if code, _ := anna.do("GET", path, ""); code != 403 {
			t.Errorf("the household role reads %s: %d", path, code)
		}
	}
	if code, _ := anna.do("POST", "/api/people", `{"name":"X","colour":"blue"}`); code != 403 {
		t.Errorf("the household role adds people: %d", code)
	}
	op := &panelClient{t: t, h: api.Handler()}
	op.signIn("op", "operator pass 1")
	if code, _ := op.do("POST", "/api/household/connection", "{}"); code != 403 {
		t.Errorf("an operator, without the household's grants, restarted the connection: %d", code)
	}

	// The connection: once, then not again within the minute.
	if _, got := anna.do("POST", "/api/household/connection", "{}"); got["ok"] != true || conns.Load() != 1 {
		t.Errorf("restart: %v (%d)", got, conns.Load())
	}
	if _, got := anna.do("POST", "/api/household/connection", "{}"); got["ok"] != false || conns.Load() != 1 {
		t.Errorf("a second restart at once: %v (%d)", got, conns.Load())
	}
	// The router: once, then refused for ten minutes.
	if _, got := anna.do("POST", "/api/household/router", "{}"); got["ok"] != true || reboots.Load() != 1 {
		t.Errorf("reboot: %v (%d)", got, reboots.Load())
	}
	if _, got := anna.do("POST", "/api/household/router", "{}"); got["ok"] != false || reboots.Load() != 1 {
		t.Errorf("a second reboot at once: %v (%d)", got, reboots.Load())
	}
	// The note: once in two minutes, said on Activity with her name.
	if _, got := anna.do("POST", "/api/household/tell", "{}"); got["ok"] != true {
		t.Errorf("tell: %v", got)
	}
	anna.do("POST", "/api/household/tell", "{}")
	ms, _ := st.ListMoments(ctx, 50)
	tells, restarts := 0, 0
	for _, m := range ms {
		if m.Text == "Anna says something isn't working" && m.Link == "household" && strings.HasPrefix(m.Detail, "The page showed: ") {
			tells++
		}
		if m.Text == "Anna restarted the internet connection" || m.Text == "Anna restarted the router" {
			restarts++
		}
	}
	if tells != 1 || restarts != 2 {
		t.Errorf("moments: %d notes, %d restarts: %+v", tells, restarts, ms)
	}
	es, _ := st.ListAudit(ctx, store.AuditQuery{Limit: 50})
	acts := map[string]bool{}
	for _, e := range es {
		if e.Actor == "anna" {
			acts[e.Action] = true
		}
	}
	for _, a := range []string{"core.uplink.restart", "core.system.reboot", "core.household.tell"} {
		if !acts[a] {
			t.Errorf("not in the audit trail with her name: %s (%v)", a, acts)
		}
	}
	// No resolver here: nothing to let through.
	if _, got := anna.do("POST", "/api/household/ads", `{"pause":true}`); got["ok"] != false {
		t.Errorf("ads let through with nothing blocking: %v", got)
	}

	// People and devices, an administrator's.
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	_, got := admin.do("POST", "/api/people", `{"name":"Anna","colour":"blue","username":"anna"}`)
	if got["ok"] != true {
		t.Fatalf("add a person: %v", got)
	}
	id := got["person"].(map[string]any)["id"].(float64)
	if _, got := admin.do("POST", "/api/device-owner", `{"mac":"AA:00:00:00:00:01","person_id":`+strconv.FormatInt(int64(id), 10)+`}`); got["ok"] != true {
		t.Errorf("assign: %v", got)
	}
	st.RecordDevicesSeen(ctx, []string{"aa:00:00:00:00:01"}, nil, nil, nil)
	_, page := anna.do("GET", "/api/household", "")
	ppl, _ := page["people"].([]any)
	if len(ppl) != 1 || ppl[0].(map[string]any)["you"] != true {
		t.Errorf("at home: %v", page["people"])
	}
	if _, got := admin.do("GET", "/api/people", ""); len(got["owners"].(map[string]any)) != 1 {
		t.Errorf("owners: %v", got)
	}
	/* The devices to give (1.194.1): for an administrator, Anna's and the
	 * one seen lately that is nobody's; one not seen for months is not
	 * offered; and none for who may only look. */
	st.RecordDevicesSeen(ctx, []string{"aa:00:00:00:00:02"}, nil, nil, nil)
	st.RecordDevicesSeen(ctx, []string{"aa:00:00:00:00:03"}, nil, nil, nil)
	st.DB().ExecContext(ctx, `UPDATE net_device_seen SET last_ts = ? WHERE mac = 'aa:00:00:00:00:03'`, time.Now().AddDate(0, -3, 0).Unix())
	_, got = admin.do("GET", "/api/people", "")
	devs, _ := got["devices"].([]any)
	byMAC := map[string]map[string]any{}
	for _, d := range devs {
		byMAC[d.(map[string]any)["mac"].(string)] = d.(map[string]any)
	}
	if len(devs) != 2 || byMAC["aa:00:00:00:00:01"]["owner"] != id || byMAC["aa:00:00:00:00:02"] == nil || byMAC["aa:00:00:00:00:02"]["owner"] != nil {
		t.Errorf("devices to give: %v", devs)
	}
	if _, got := anna.do("GET", "/api/people", ""); got["devices"] != nil {
		t.Errorf("devices for who may only look: %v", got["devices"])
	}
	// Taken back: the house's again.
	if _, got := admin.do("POST", "/api/device-owner", `{"mac":"aa:00:00:00:00:01","person_id":0}`); got["ok"] != true {
		t.Errorf("taken back: %v", got)
	}
	if _, got := admin.do("GET", "/api/people", ""); len(got["owners"].(map[string]any)) != 0 {
		t.Errorf("owners after: %v", got["owners"])
	}
}

/* Ads let through: every list's file set aside and the resolver told; a
 * list fetched meanwhile set aside too; put back when the fifteen minutes
 * are up, a fresher file kept over the set-aside one. */
func TestAdsLetThroughAndBlockedAgain(t *testing.T) {
	api, st, _, _ := householdPanel(t)
	ctx := context.Background()
	dir := api.cfg.BlocklistDir
	os.WriteFile(filepath.Join(dir, "ads.conf"), []byte("address=/ads.example/\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "malware.conf"), []byte("address=/bad.example/\n"), 0o644)
	if err := api.pauseBlocklists(ctx); err != nil {
		t.Fatal(err)
	}
	api.hhSetTime(ctx, hhAdsUntil, time.Now().Add(adsPause))
	left, _ := filepath.Glob(filepath.Join(dir, "*.conf"))
	if len(left) != 0 {
		t.Errorf("still read by the resolver: %v", left)
	}
	if !api.adsPaused(ctx) {
		t.Error("not paused")
	}
	// Not yet up: nothing changes.
	api.householdTick(ctx)
	if left, _ := filepath.Glob(filepath.Join(dir, "*.conf")); len(left) != 0 {
		t.Errorf("blocked again early: %v", left)
	}
	// A fresher ads.conf arrived meanwhile (the panel fetched as the time ran out).
	os.WriteFile(filepath.Join(dir, "ads.conf"), []byte("fresh\n"), 0o644)
	api.hhSetTime(ctx, hhAdsUntil, time.Now().Add(-time.Second))
	api.householdTick(ctx)
	if b, _ := os.ReadFile(filepath.Join(dir, "ads.conf")); string(b) != "fresh\n" {
		t.Errorf("the fresher list was replaced: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "malware.conf")); err != nil {
		t.Error("a list was not put back")
	}
	if paused, _ := filepath.Glob(filepath.Join(dir, "*.paused")); len(paused) != 0 {
		t.Errorf("left set aside: %v", paused)
	}
	if v, _ := st.HouseholdGet(ctx, hhAdsUntil); v != "" {
		t.Errorf("the time is still kept: %q", v)
	}
	ms, _ := st.ListMoments(ctx, 10)
	if len(ms) == 0 || ms[0].Text != "Ads are blocked again" {
		t.Errorf("not said: %+v", ms)
	}
}

/* Another panel on the household page (1.125.2): not "not answering"
 * because nobody had the Panels page open to keep its last_seen fresh --
 * which the operator's router said of his media box every few minutes --
 * but only once asking it has failed. */
func TestHouseholdAsksTheOtherPanels(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	_, out := b.c.do("POST", "/api/fleet/code", "")
	if code, got := a.c.do("POST", "/api/fleet/pair", `{"address":"`+b.addr+`","fingerprint":"`+b.fp()+`","code":"`+out["code"].(string)+`"}`); code != 200 {
		t.Fatalf("pairing: %d %v", code, got)
	}
	a.srv.readPeers(ctx, a.srv.fleetReady(), true)
	age := func() {
		p, _ := a.st.Peer(ctx, b.fp())
		a.st.PeerSeen(ctx, b.fp(), "", "", p.Facts, time.Now().Add(-5*time.Minute))
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 200 && !ok(); i++ {
			time.Sleep(25 * time.Millisecond)
		}
		if !ok() {
			t.Fatalf("never: %s", what)
		}
	}

	// Not looked at for five minutes, and fine: not said to be away; asked.
	age()
	if got := a.srv.panelsNotAnswering(ctx, time.Now()); len(got) != 0 {
		t.Errorf("a panel not asked lately is said not to answer: %v", got)
	}
	waitFor("the page's asking refreshes it", func() bool {
		p, _ := a.st.Peer(ctx, b.fp())
		return time.Since(p.LastSeen) < time.Minute
	})
	if got := a.srv.panelsNotAnswering(ctx, time.Now()); len(got) != 0 {
		t.Errorf("an answering panel: %v", got)
	}

	// Gone: said once asking it has failed.
	b.ts.Close()
	age()
	waitFor("asking the closed panel fails", func() bool {
		a.srv.panelsNotAnswering(ctx, time.Now())
		return !a.srv.fleetReady().failedAt(b.fp()).IsZero()
	})
	if got := a.srv.panelsNotAnswering(ctx, time.Now()); len(got) != 1 {
		t.Errorf("a panel that does not answer: %v", got)
	}
}

func TestPeerNotAnswering(t *testing.T) {
	now := time.Unix(10000, 0)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, c := range []struct {
		seen, failed time.Time
		want         bool
	}{
		{ago(30 * time.Second), ago(time.Second), false},        // seen lately
		{ago(5 * time.Minute), time.Time{}, false},              // not asked
		{ago(5 * time.Minute), ago(6 * time.Minute), false},     // failed before it was last seen
		{ago(100 * time.Second), ago(110 * time.Second), false}, // failed, then answered
		{ago(5 * time.Minute), ago(10 * time.Second), true},     // asked since, and failed
		{ago(30 * time.Minute), ago(20 * time.Minute), false},   // a failure long ago is not now
		{time.Time{}, ago(time.Second), false},                  // never heard from: not counted
	} {
		if got := peerNotAnswering(now, c.seen, c.failed); got != c.want {
			t.Errorf("seen %v, failed %v: %v", now.Sub(c.seen), now.Sub(c.failed), got)
		}
	}
}

/* When each person was last seen (1.204.0): the latest of their devices,
 * by id; a device of nobody's, or never seen, counts for no one. */
func TestALastSeenIsTheirLatestDevice(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	seen := []store.DeviceSeen{
		{MAC: "aa:00:00:00:00:01", LastSeen: at("2026-11-04T16:40:00Z")},
		{MAC: "aa:00:00:00:00:02", LastSeen: at("2026-11-04T09:10:00Z")},
		{MAC: "aa:00:00:00:00:03", LastSeen: at("2026-11-04T08:12:00Z")},
		{MAC: "bb:00:00:00:00:09", LastSeen: at("2026-11-04T17:00:00Z")},
		{MAC: "aa:00:00:00:00:04"},
	}
	owners := map[string]int64{"aa:00:00:00:00:01": 1, "aa:00:00:00:00:02": 1, "aa:00:00:00:00:03": 4, "aa:00:00:00:00:04": 7}
	got := lastSeenOf(seen, owners)
	if len(got) != 2 || got["1"] != at("2026-11-04T16:40:00Z").Unix() || got["4"] != at("2026-11-04T08:12:00Z").Unix() {
		t.Errorf("%v", got)
	}
}
