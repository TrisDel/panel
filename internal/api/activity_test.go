package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"panel/internal/cards"
	"panel/internal/modevents"
	"panel/internal/store"
)

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(7 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 7s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func moments(t *testing.T, srv *Server) []store.Moment {
	t.Helper()
	ms, err := srv.cfg.Store.ListMoments(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

/* A module says a card changed: it is asked for at once, not at its pace
 * (the VPN's is a minute). It says what happened: the Activity card has
 * it, once, and a stream opened again later is not a second line. */
func TestAModulesEventsReachHomeAtOnce(t *testing.T) {
	srv, hub, _, vpn, _ := homeFixture(t)
	vpn.set("vpn", vpnCard)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.PublishHome(ctx)
	go srv.FollowEvents(ctx)
	next := watchHome(t, srv, hub, "home.cards.vpn.access")
	if got := next(2 * time.Second); got == nil {
		t.Fatal("the first card did not come")
	}
	// Following: the stream is open.
	eventually(t, "the stream", func() bool {
		srv.ev().mu.Lock()
		defer srv.ev().mu.Unlock()
		return srv.ev().followers["vpn"] != nil
	})
	time.Sleep(300 * time.Millisecond)

	asked := atomic.LoadInt32(&vpn.asked)
	changed := vpnCard
	changed.Number = &cards.Number{Value: cards.F(2), Unit: " of 2", Caption: "devices active now"}
	vpn.set("vpn", changed)
	vpn.hub.Publish(modevents.Event{Cards: []string{"vpn"}})
	start := time.Now()
	if got := next(2 * time.Second); got == nil || got["vpn/vpn"] == nil {
		t.Fatalf("the changed card was not pushed: %v", got)
	}
	if time.Since(start) > time.Second || atomic.LoadInt32(&vpn.asked) == asked {
		t.Errorf("not at once: %v", time.Since(start))
	}

	vpn.hub.Publish(modevents.Event{Moment: &modevents.Moment{Kind: "peer", Level: "good", Text: "phone connected over the VPN"}})
	eventually(t, "the moment", func() bool {
		ms := moments(t, srv)
		return len(ms) == 1 && ms[0].Text == "phone connected over the VPN" && ms[0].Source == "vpn"
	})
	// The stream again, from the start (as after this tier restarted):
	// the same moment is offered and not recorded twice.
	srv.ev().mu.Lock()
	srv.ev().followers["vpn"]()
	delete(srv.ev().followers, "vpn")
	srv.ev().mu.Unlock()
	eventually(t, "a new stream", func() bool {
		srv.ev().mu.Lock()
		defer srv.ev().mu.Unlock()
		return srv.ev().followers["vpn"] != nil
	})
	time.Sleep(500 * time.Millisecond)
	if ms := moments(t, srv); len(ms) != 1 {
		t.Errorf("recorded %d times", len(ms))
	}
}

/* A sign-in is a line on the Activity card, and the card is pushed to a
 * Home watching it at once. */
func TestASignInIsOnTheActivityCard(t *testing.T) {
	srv, hub, c, _, _ := homeFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.PublishHome(ctx)
	next := watchHome(t, srv, hub, "home.cards.core.activity.read")
	if got := next(2 * time.Second); got == nil {
		t.Fatal("nothing came")
	}
	c.signIn("admin1", "admin pass 1")
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("the sign-in did not reach the Activity card")
		default:
		}
		got := next(time.Second)
		a, _ := got["core/activity"].(map[string]any)
		if a == nil {
			continue
		}
		rows := a["list"].(map[string]any)["rows"].([]any)
		if len(rows) > 0 && rows[0].(map[string]any)["name"] == "admin1 signed in" {
			return
		}
	}
}

func TestTheLinesForChangesSignInsAndDevices(t *testing.T) {
	for _, tc := range []struct {
		subject, scope, outcome, reason string
		failed                          bool
		level, text                     string
	}{
		{"fw", "", "kept", "", false, "good", "Firewall rules changed and kept"},
		{"fw", "", "undone", "not confirmed within the window", false, "warn", "Firewall rules put back: the change was not confirmed within the window"},
		{"dhcp", "", "undone", "asked for by robin", false, "good", "DNS & DHCP settings put back, asked for by robin"},
		{"interfaces", "eth1", "applied", "", false, "good", "Network settings for eth1 changed"},
		{"wg", "", "undone", "not confirmed within the window", true, "bad", "VPN settings: the change could not be undone"},
		// Debian's updates (1.129.0): a restart needed is a warning, as is a failure.
		{"os", "", "installed", "3 updates installed", false, "good", "Debian's updates: 3 updates installed"},
		{"os", "", "installed", "3 updates installed; a restart is needed", false, "warn", "Debian's updates: 3 updates installed; a restart is needed"},
		{"os", "", "failed", "Debian's lists could not be read: no network", false, "warn", "Debian's updates could not be installed: Debian's lists could not be read: no network"},
		// An app restarted for the machine's name servers (1.137.0).
		{"apps", "plex", "restarted", "Plex restarted to use the network's name servers (192.168.10.1)", false, "good",
			"Plex restarted to use the network's name servers (192.168.10.1)"},
	} {
		level, text := settlementLine(tc.subject, tc.scope, tc.outcome, tc.reason, tc.failed)
		if level != tc.level || text != tc.text {
			t.Errorf("%+v: %s %q", tc, level, text)
		}
	}
	if m, ok := auditMoment(store.AuditEntry{Action: "core.session.login", Actor: "eve", Result: store.ResultDenied, RemoteAddr: "10.0.0.9"}); !ok ||
		m.Level != "warn" || m.Text != "A sign-in as eve was refused" || m.Detail != "from 10.0.0.9" {
		t.Errorf("%+v", m)
	}
	if _, ok := auditMoment(store.AuditEntry{Action: "core.user.read", Result: store.ResultOK}); ok {
		t.Error("a read is not a moment")
	}
	first := newDeviceMoments([]string{"a", "b", "c"}, true, nil, nil, nil, nil)
	if len(first) != 1 || first[0].Text != "Found 3 devices on the network" {
		t.Errorf("%+v", first)
	}
	ms := newDeviceMoments([]string{"aa:00:00:00:00:01"}, false, map[string]string{},
		map[string]string{"aa:00:00:00:00:01": "Linux machine · Raspberry Pi Trading"},
		map[string]string{"aa:00:00:00:00:01": "192.168.50.7"}, map[string]string{"aa:00:00:00:00:01": "eth1"})
	if len(ms) != 1 || ms[0].Text != "New device: Linux machine · Raspberry Pi Trading" ||
		!strings.Contains(ms[0].Detail, "192.168.50.7 on eth1") {
		t.Errorf("%+v", ms)
	}
}

/* The kernel says the neighbour table changed: the devices are looked at
 * again at once, and one never seen before is a line on the Activity card. */
func TestANewDeviceIsALineAsSoonAsTheKernelSaysSo(t *testing.T) {
	srv, _, _, _, _ := homeFixture(t)
	st := srv.cfg.Store
	// Not the first look at the network: one device already known.
	if _, _, err := st.RecordDevicesSeen(context.Background(), []string{"aa:00:00:00:00:01"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	sock := filepath.Join(root, "net.sock")
	manifest, err := os.ReadFile("../../etc/module-net.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "net"), 0o755)
	os.WriteFile(filepath.Join(root, "net", "module.json"),
		[]byte(strings.Replace(string(manifest), "/run/panel/mod/net.sock", sock, 1)), 0o644)
	f := &fakeCards{cards: map[string]cards.Card{}, perm: "net.access", hub: modevents.NewHub(),
		raw: map[string]string{"/clients": `{"clients":[
			{"mac":"aa:00:00:00:00:01","addresses":[{"addr":"192.168.50.2","family":"inet","interface":"eth1"}]},
			{"mac":"AA:00:00:00:00:09","name":"kitchen-tablet","addresses":[{"addr":"192.168.50.9","family":"inet","interface":"eth1"}]}]}`}}
	f.serve(t, sock)
	if probs := srv.cfg.Modules.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	srv.cfg.Modules.Recheck()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.FollowEvents(ctx)
	eventually(t, "the stream", func() bool {
		srv.ev().mu.Lock()
		defer srv.ev().mu.Unlock()
		return srv.ev().followers["net"] != nil
	})
	time.Sleep(300 * time.Millisecond)
	f.hub.Publish(modevents.Event{Topics: []string{"neighbours"}})
	eventually(t, "the new device", func() bool {
		for _, m := range moments(t, srv) {
			if m.Text == "New device: kitchen-tablet" && strings.Contains(m.Detail, "192.168.50.9 on eth1") {
				return true
			}
		}
		return false
	})
	if ms := moments(t, srv); len(ms) != 1 {
		t.Errorf("%+v", ms)
	}
}

/* The Activity card on a real machine: a sign-in with a second factor is
 * not "refused" on its way in, somebody trying passwords is one line per
 * address per ten minutes, and a moment older than the card keeps does
 * not come back when it is offered again. */
func TestTheActivityCardIsNotFloodedOrHaunted(t *testing.T) {
	srv, _, _, _, _ := homeFixture(t)
	now := time.Now()
	for _, e := range []store.AuditEntry{
		{TS: now, Action: "core.session.login", Actor: "alice", Result: store.ResultDenied, Detail: "second factor not supplied", RemoteAddr: "10.0.0.2"},
		{TS: now, Action: "core.session.login", Result: store.ResultDenied, Detail: "rate limited", RemoteAddr: "10.0.0.9"},
		{TS: now, Action: "core.session.login", Actor: "root", Result: store.ResultDenied, Detail: "bad credentials", RemoteAddr: "10.0.0.9"},
		{TS: now, Action: "core.session.login", Actor: "admin", Result: store.ResultDenied, Detail: "bad credentials", RemoteAddr: "10.0.0.9"},
		{TS: now, Action: "core.session.login", Actor: "pi", Result: store.ResultDenied, Detail: "bad credentials", RemoteAddr: "10.0.0.9"},
	} {
		if m, ok := auditMoment(e); ok {
			srv.addMoment(context.Background(), m)
		}
	}
	srv.addMoment(context.Background(), store.Moment{TS: now.Add(-8 * 24 * time.Hour), Source: "vpn", Kind: "peer", Text: "long ago"})
	ms := moments(t, srv)
	if len(ms) != 1 || ms[0].Text != "A sign-in as root was refused" {
		t.Errorf("%+v", ms)
	}
}

/* A moment missed -- dropped for a slow reader, or out of sequence -- is
 * asked for again from the module, which still has it. */
func TestAMissedMomentIsAskedForAgain(t *testing.T) {
	srv, _, _, _, _ := homeFixture(t)
	epoch, seq, first := "e1", int64(0), true
	ctx := context.Background()
	mom := func(n int64) modevents.Event {
		return modevents.Event{Seq: n, Moment: &modevents.Moment{At: time.Now().UnixMilli(), Kind: "link", Text: "line " + strconv.FormatInt(n, 10)}}
	}
	if !srv.handleModuleEvent(ctx, "net", nil, modevents.Event{Epoch: "e1"}, &epoch, &seq, &first) {
		t.Fatal("hello")
	}
	// The first of a connection is taken as it comes (a replay begins at
	// the oldest the module kept).
	if !srv.handleModuleEvent(ctx, "net", nil, mom(5), &epoch, &seq, &first) {
		t.Error("the first moment of a connection was refused")
	}
	if !srv.handleModuleEvent(ctx, "net", nil, mom(6), &epoch, &seq, &first) {
		t.Error("the next in sequence was refused")
	}
	if srv.handleModuleEvent(ctx, "net", nil, mom(8), &epoch, &seq, &first) || seq != 6 {
		t.Errorf("a gap went unnoticed (seq %d)", seq)
	}
	if srv.handleModuleEvent(ctx, "net", nil, modevents.Event{Resync: true}, &epoch, &seq, &first) {
		t.Error("a resync did not ask again")
	}
}

/* The first look at a network is one line, however many devices speak up
 * in its first minutes; after that, each new one is named. */
func TestTheFirstLookAtTheNetworkIsOneLine(t *testing.T) {
	srv, _, _, _, _ := homeFixture(t)
	was := firstLookGrace
	firstLookGrace = 300 * time.Millisecond
	defer func() { firstLookGrace = was }()
	ctx := context.Background()
	srv.noteNewDevices(ctx, []string{"a", "b"}, true, nil, nil, nil, nil)
	srv.noteNewDevices(ctx, []string{"c"}, false, nil, nil, nil, nil)
	if ms := moments(t, srv); len(ms) != 0 {
		t.Errorf("named during the first look: %+v", ms)
	}
	time.Sleep(500 * time.Millisecond)
	srv.noteNewDevices(ctx, []string{"dd:00:00:00:00:01"}, false, map[string]string{"dd:00:00:00:00:01": "printer"}, nil, nil, nil)
	ms := moments(t, srv)
	if len(ms) != 2 || ms[1].Text != "Found 3 devices on the network" || ms[0].Text != "New device: printer" {
		t.Errorf("%+v", ms)
	}
}

// Home's card is the newest five (1.108.1, the operator's choice).
func TestTheActivityCardIsTheNewestFive(t *testing.T) {
	srv, _, _, _, _ := homeFixture(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 9; i++ {
		if _, err := srv.cfg.Store.AddMoment(ctx, store.Moment{TS: base.Add(time.Duration(i) * time.Minute),
			Source: "test", Kind: "test", Level: "good", Text: fmt.Sprintf("moment %d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	c := srv.activityCard(ctx)
	var got []string
	for _, r := range c.List.Rows {
		got = append(got, r.Name)
	}
	if len(got) != 5 || got[0] != "moment 8" {
		t.Errorf("rows: %v", got)
	}
}

/* 1.120.0, the operator's answer: each line of the Activity card opens
 * what it is about -- a sign-in its audit entry, a panel the Panels page, a
 * device the Network page, a module's line its page, and one with no page
 * of its own itself on the Recent tab, which lists them all a page at a time. */
func TestEachActivityLineOpensWhatItIsAbout(t *testing.T) {
	srv, _, c, _, _ := homeFixture(t)
	ctx := context.Background()
	c.signIn("admin1", "admin pass 1")
	ms := moments(t, srv)
	if len(ms) != 1 || !strings.HasPrefix(ms[0].Link, "audit/") {
		t.Fatalf("the sign-in: %+v", ms)
	}
	id, _ := strconv.ParseInt(strings.TrimPrefix(ms[0].Link, "audit/"), 10, 64)
	entries, _ := srv.cfg.Store.ListAudit(ctx, store.AuditQuery{Before: id + 1, Limit: 1})
	if len(entries) != 1 || entries[0].ID != id || entries[0].Action != "core.session.login" {
		t.Errorf("its link is not its audit entry: %+v", entries)
	}
	base := time.Now().Add(-time.Hour)
	for i, m := range []store.Moment{
		{Source: "core", Kind: "fleet", Text: "pi paired"},
		{Source: "core", Kind: "device", Text: "New device: phone"},
		{Source: "vpn", Kind: "peer", Text: "phone connected over the VPN"},
		{Source: "broker", Kind: "change", Text: "Firewall kept"},
	} {
		m.TS, m.Level = base.Add(time.Duration(i)*time.Minute), "good"
		srv.cfg.Store.AddMoment(ctx, m)
	}
	links := map[string]string{}
	for _, r := range srv.activityCard(ctx).List.Rows {
		links[r.Name] = r.Link
	}
	all := moments(t, srv)
	var kept int64
	for _, m := range all {
		if m.Text == "Firewall kept" {
			kept = m.ID
		}
	}
	for name, want := range map[string]string{"pi paired": "panels", "New device: phone": "m/net",
		"phone connected over the VPN": "m/vpn", "Firewall kept": "recent/" + strconv.FormatInt(kept, 10),
		"admin1 signed in": "audit/" + strconv.FormatInt(id, 10)} {
		if links[name] != want {
			t.Errorf("%s opens %q, want %q", name, links[name], want)
		}
	}
	if err := srv.activityCard(ctx).Validate(); err != nil {
		t.Errorf("the card: %v", err)
	}
	// The Recent tab: a page at a time, each with its link.
	code, got := c.do("GET", "/api/activity?limit=2", "")
	page, _ := got["moments"].([]any)
	if code != 200 || len(page) != 2 || got["more"] != true || page[0].(map[string]any)["link"] != "audit/"+strconv.FormatInt(id, 10) {
		t.Fatalf("the first page: %d %v", code, got)
	}
	if page[1].(map[string]any)["link"] != "recent/"+strconv.FormatInt(kept, 10) {
		t.Errorf("a line with no link stored is not given one: %v", page[1])
	}
	last := int64(page[1].(map[string]any)["id"].(float64))
	_, got = c.do("GET", "/api/activity?limit=2&before="+strconv.FormatInt(last, 10), "")
	page, _ = got["moments"].([]any)
	if len(page) != 2 || got["more"] != true || page[0].(map[string]any)["text"] != "phone connected over the VPN" {
		t.Errorf("the second page: %v", got)
	}
	// The last one, a page exactly full: nothing more.
	_, got = c.do("GET", "/api/activity?limit=1&before="+strconv.FormatInt(int64(page[1].(map[string]any)["id"].(float64)), 10), "")
	if page, _ = got["moments"].([]any); len(page) != 1 || got["more"] != false {
		t.Errorf("the last page: %v", got)
	}
}

/* A phone on the Activity card (1.130.4, the operator's answer): its
 * sessions by the phone's name, not as somebody signing in -- the app
 * makes one whenever it needs one, and "robin signed in" five times in
 * five minutes read as five sign-ins. Pairing and revoking are lines too.
 * A token nobody holds is said once per address per ten minutes, without
 * the empty name it has no account for; a phone over the limit, not at all. */
func TestAPhoneOnTheActivityCard(t *testing.T) {
	line := func(e store.AuditEntry) (store.Moment, bool) { return auditMoment(e) }
	ok := func(action, actor, detail string) store.AuditEntry {
		return store.AuditEntry{Action: action, Actor: actor, Result: store.ResultOK, Detail: detail, RemoteAddr: "192.168.10.109"}
	}
	if m, _ := line(ok("core.session.login", "robin", "phone: iPhone 17 Pro Max")); m.Text != "robin’s iPhone 17 Pro Max connected" || m.Kind != "signin" {
		t.Errorf("a phone's session: %+v", m)
	}
	if m, _ := line(ok("core.session.login", "robin", "")); m.Text != "robin signed in" {
		t.Errorf("a browser's sign-in: %+v", m)
	}
	if m, shown := line(ok("core.phone.pair", "robin", "paired iPhone 17 Pro Max")); !shown || m.Text != "robin paired iPhone 17 Pro Max" {
		t.Errorf("pairing: %v %+v", shown, m)
	}
	if m, shown := line(store.AuditEntry{Action: "core.phone.revoke", Actor: "admin", Target: "anna", Result: store.ResultOK,
		Detail: "revoked Anna’s iPhone"}); !shown || m.Text != "admin revoked anna’s phone Anna’s iPhone" {
		t.Errorf("revoking: %v %+v", shown, m)
	}
	denied := store.AuditEntry{Action: "core.session.login", Result: store.ResultDenied, Detail: "phone: not paired", RemoteAddr: "192.168.10.50"}
	if m, shown := line(denied); !shown || m.Text != "A phone that is not paired tried to connect" || m.Dedupe == "" || m.Level != cards.LevelWarn {
		t.Errorf("a token nobody holds: %v %+v", shown, m)
	}
	if _, shown := line(store.AuditEntry{Action: "core.session.login", Result: store.ResultDenied, Detail: "phone: rate limited"}); shown {
		t.Error("a phone over the sign-in limit is a line each time")
	}
}

// A firewall change names the devices and the person (1.199.6).
func TestFirewallChangeWords(t *testing.T) {
	names := map[string]string{"aa:bb:cc:dd:ee:ff": "Sam’s iPad"}
	if got := nameMACs("the internet paused for aa:bb:cc:dd:ee:ff", names); got != "the internet paused for Sam’s iPad (aa:bb:cc:dd:ee:ff)" {
		t.Errorf("%q", got)
	}
	if got := nameMACs("ether saddr 11:22:33:44:55:66 drop", names); got != "ether saddr 11:22:33:44:55:66 drop" {
		t.Errorf("unnamed: %q", got)
	}
	for in, want := range map[string]string{"panel": "by panel, by itself", "panel, for robin": "by robin", "robin": "by robin", "": "", "-": ""} {
		if got := actorWords(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
