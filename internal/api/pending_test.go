package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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

/* Every change waiting to be confirmed, in one answer (1.130.2; decision
 * 174): what each account may see, the doors to each, and core.pending
 * saying when to ask again. */

// fakePending is a module's /pending, and who asked it.
type fakePending struct {
	mu      sync.Mutex
	pending map[string]any // nil: nothing waiting
	asked   []string       // "user grants"
	posts   atomic.Int32
}

func (f *fakePending) serve(t *testing.T, sock string) {
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /pending", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.asked = append(f.asked, r.Header.Get("X-Panel-User")+" "+r.Header.Get("X-Panel-Grants"))
		p := f.pending
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"pending": p})
	})
	mux.HandleFunc("POST /refused", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"code":"forbidden","message":"no"}}`, http.StatusForbidden)
	})
	// A preview: taken, and says it changed nothing.
	mux.HandleFunc("POST /preview", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Panel-Change", "none")
		io.WriteString(w, `{"ok":true}`)
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		f.posts.Add(1)
		io.WriteString(w, `{"ok":true}`)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

func (f *fakePending) set(p map[string]any) {
	f.mu.Lock()
	f.pending = p
	f.mu.Unlock()
}

type pendingFix struct {
	api      *Server
	hub      *events.Hub
	st       *store.Store
	mods     map[string]*fakePending
	release  atomic.Value // map[string]any: the broker's core.upgrade.state
	confirms atomic.Int32
}

func pendingFixture(t *testing.T) *pendingFix {
	t.Helper()
	fx := &pendingFix{hub: events.NewHub(), mods: map[string]*fakePending{}}
	for _, ch := range CoreChannels {
		fx.hub.Register(ch)
	}
	root, err := os.MkdirTemp("", "pend") // short: a unix socket's path is bounded
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	// DNS is not installed here; DHCP is, and is DNS's.
	for _, id := range []string{"fw", "vpn", "net", "dhcp"} {
		f := &fakePending{}
		fx.mods[id] = f
		sock := filepath.Join(root, id+".sock")
		manifest, err := os.ReadFile("../../etc/module-" + id + ".json")
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(root, id), 0o755)
		os.WriteFile(filepath.Join(root, id, "module.json"),
			[]byte(strings.Replace(string(manifest), "/run/panel/mod/"+id+".sock", sock, 1)), 0o644)
		f.serve(t, sock)
	}
	// DHCP is a part of Router, a group, which has to be there too.
	os.MkdirAll(filepath.Join(root, "router"), 0o755)
	if b, err := os.ReadFile("../../etc/module-router.json"); err != nil {
		t.Fatal(err)
	} else {
		os.WriteFile(filepath.Join(root, "router", "module.json"), b, 0o644)
	}
	mods := modreg.New(fx.hub, log.New(io.Discard, "", 0))
	if probs := mods.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	mods.Recheck()

	fx.release.Store(map[string]any{"version": "1.130.2"})
	reg := bserver.NewRegistry()
	reg.Add(&bserver.Verb{Name: "core.upgrade.state", Module: "core",
		Run: func(context.Context, proto.Request) (any, error) { return fx.release.Load(), nil }})
	reg.Add(&bserver.Verb{Name: "core.upgrade.confirm", Module: "core", Mutates: true,
		Run: func(context.Context, proto.Request) (any, error) {
			fx.confirms.Add(1)
			return map[string]any{"ok": true}, nil
		}})
	bdir := filepath.Join(root, "b")
	os.MkdirAll(bdir, 0o755)
	aud, _ := bserver.NewAuditor(filepath.Join(bdir, "audit.log"))
	bsrv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(bdir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	bsrv.Listen()
	go bsrv.Serve()
	t.Cleanup(func() { bsrv.Close() })
	client := broker.NewClient(filepath.Join(bdir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { client.Close() })

	fx.st, err = store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fx.st.Close() })
	ctx := context.Background()
	fx.st.CreateUser(ctx, "admin1", "", "admin pass 1", []string{"admin"})
	fx.st.CreateUser(ctx, "anna", "", "household pass 1", []string{"household"})
	// One who may see the firewall and the VPN, and change neither.
	fx.st.AddRoleGrants(ctx, "operator", []string{"fw.access", "vpn.access"})
	fx.st.CreateUser(ctx, "fred", "", "fred pass 1", []string{"operator"})
	fx.api = New(Config{Store: fx.st, Hub: fx.hub, Modules: mods, Broker: client, Version: "1.130.2",
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	return fx
}

func pendingOf(t *testing.T, c *panelClient) []map[string]any {
	t.Helper()
	code, got := c.do("GET", "/api/pending", "")
	if code != 200 {
		t.Fatalf("/api/pending: %d %v", code, got)
	}
	var out []map[string]any
	for _, it := range got["pending"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out
}

func subjectsOf(items []map[string]any) string {
	var s []string
	for _, it := range items {
		s = append(s, it["subject"].(string))
	}
	return strings.Join(s, ",")
}

func TestPendingIsEveryChangeTheAccountMaySee(t *testing.T) {
	fx := pendingFixture(t)
	deadline := time.Now().Add(50 * time.Second).UTC()
	fx.mods["fw"].set(map[string]any{"token": "tok-fw", "deadline": deadline.Format(time.RFC3339Nano),
		"remaining_sec": 50, "actor": "admin1"})
	fx.mods["vpn"].set(map[string]any{"token": "tok-vpn", "remaining_sec": 30, "actor": "admin1", "removing": true})
	fx.mods["net"].set(map[string]any{"token": "tok-net", "remaining_sec": 20})
	fx.mods["dhcp"].set(map[string]any{"token": "tok-dns", "remaining_sec": 40}) // DNS's own, asked as DNS

	admin := &panelClient{t: t, h: fx.api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	items := pendingOf(t, admin)
	if subjectsOf(items) != "fw,vpn,net" {
		t.Fatalf("the administrator's: %v", items)
	}
	fw := items[0]
	for _, it := range items {
		if it["may_keep"] != true {
			t.Errorf("the administrator may not keep %v", it["subject"])
		}
	}
	if fw["name"] != "the firewall ruleset" || fw["token"] != "tok-fw" || fw["confirm"] != "/api/m/fw/confirm" ||
		fw["rollback"] != "/api/m/fw/rollback" || fw["extend"] != "/api/m/fw/extend" || fw["actor"] != "admin1" {
		t.Errorf("the firewall's: %v", fw)
	}
	if d, _ := time.Parse(time.RFC3339Nano, fw["deadline"].(string)); !d.Equal(deadline) {
		t.Errorf("its deadline: %v, not %v", fw["deadline"], deadline)
	}
	if vpn := items[1]; vpn["removing"] != true || vpn["deadline"] == nil {
		t.Errorf("the VPN's, given only the seconds left: %v", vpn)
	}
	// The interfaces give no more time: no door for it.
	if n := items[2]; n["extend"] != nil || n["confirm"] != "/api/m/net/confirm" {
		t.Errorf("the interfaces': %v", n)
	}
	// Asked as the person, with the one grant the module's /pending needs.
	if a := fx.mods["fw"].asked; len(a) != 1 || a[0] != "admin1 fw.access" {
		t.Errorf("the firewall was asked as %v", a)
	}
	if len(fx.mods["dhcp"].asked) != 0 {
		t.Error("DHCP was asked: its changes are DNS's, and would be listed twice")
	}

	// Somebody who may see the firewall only.
	fred := &panelClient{t: t, h: fx.api.Handler()}
	fred.signIn("fred", "fred pass 1")
	// Seeing one module's page is not keeping another's change (1.171.0).
	if got := pendingOf(t, fred); subjectsOf(got) != "fw,vpn" || got[0]["may_keep"] != false || got[1]["may_keep"] != false {
		t.Errorf("one who may see the firewall and the VPN: %v", got)
	}
	/* The household (1.171.0, decision 304): the network's, which its
	 * page shows, as one it may not keep; the others' modules not even
	 * asked. */
	before := len(fx.mods["vpn"].asked)
	anna := &panelClient{t: t, h: fx.api.Handler()}
	anna.signIn("anna", "household pass 1")
	if got := pendingOf(t, anna); subjectsOf(got) != "net" || got[0]["may_keep"] != false {
		t.Errorf("the household's: %v", got)
	}
	if len(fx.mods["vpn"].asked) != before {
		t.Error("a module was asked on behalf of somebody who may not see it")
	}
}

/* The panel's own update, once the new version runs and until it is kept;
 * with its deadline when one holds it, and without a clock when only a
 * restart does. An administrator's only. */
func TestPendingHasThePanelsOwnUpdate(t *testing.T) {
	fx := pendingFixture(t)
	admin := &panelClient{t: t, h: fx.api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	deadline := time.Now().Add(10 * time.Minute).UTC()
	fx.release.Store(map[string]any{"version": "1.130.2", "pending": map[string]any{"version": "1.130.2",
		"confirmed": false, "deadline": deadline.Format(time.RFC3339)}})
	items := pendingOf(t, admin)
	if len(items) != 1 || items[0]["subject"] != "upgrade" || items[0]["release"] != true || items[0]["may_keep"] != true ||
		items[0]["confirm"] != "/api/upgrade/confirm" || items[0]["rollback"] != "/api/upgrade/revert" ||
		items[0]["extend"] != nil || items[0]["version"] != "1.130.2" {
		t.Fatalf("the update: %v", items)
	}
	if left := items[0]["remaining_sec"].(float64); left < 595 || left > 600 {
		t.Errorf("seconds left: %v", left)
	}
	// No deadline: no clock.
	fx.release.Store(map[string]any{"version": "1.130.2", "pending": map[string]any{"version": "1.130.2"}})
	if it := pendingOf(t, admin)[0]; it["remaining_sec"].(float64) != 0 || it["deadline"] != nil {
		t.Errorf("held by a restart only: %v", it)
	}
	// Still installing (another version runs), or kept: nothing.
	for _, st := range []map[string]any{
		{"version": "1.130.1", "pending": map[string]any{"version": "1.130.2"}},
		{"version": "1.130.2", "pending": map[string]any{"version": "1.130.2", "confirmed": true}},
	} {
		fx.release.Store(st)
		if got := pendingOf(t, admin); len(got) != 0 {
			t.Errorf("%v: %v", st, got)
		}
	}
	fx.release.Store(map[string]any{"version": "1.130.2", "pending": map[string]any{"version": "1.130.2"}})
	fred := &panelClient{t: t, h: fx.api.Handler()}
	fred.signIn("fred", "fred pass 1")
	if got := pendingOf(t, fred); len(got) != 0 {
		t.Errorf("one who is not an administrator sees the update: %v", got)
	}
}

// listen follows core.pending as a client does, counting what it says.
func listenPending(t *testing.T, hub *events.Hub) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	sub, err := hub.Subscribe([]string{pendingChannel})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	go func() {
		for {
			select {
			case <-sub.Events():
				n.Add(1)
			case <-sub.Done():
				return
			}
		}
	}()
	return &n
}

func waitCount(n *atomic.Int32, want int32, within time.Duration) bool {
	end := time.Now().Add(within)
	for time.Now().Before(end) {
		if n.Load() >= want {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return n.Load() >= want
}

func TestCorePendingSaysWhenToAskAgain(t *testing.T) {
	fx := pendingFixture(t)
	said := listenPending(t, fx.hub)
	admin := &panelClient{t: t, h: fx.api.Handler()}
	admin.signIn("admin1", "admin pass 1")

	// A change in a subject's module, from any of its endpoints.
	admin.do("POST", "/api/m/vpn/peers", `{}`)
	if !waitCount(said, 1, time.Second) {
		t.Fatal("a change in the VPN said nothing")
	}
	admin.do("POST", "/api/m/dhcp/settings", `{}`) // DNS's changes
	if !waitCount(said, 2, time.Second) {
		t.Error("a change in DHCP said nothing")
	}
	if fx.mods["vpn"].posts.Load() != 1 {
		t.Errorf("the VPN's change was not passed on: %d", fx.mods["vpn"].posts.Load())
	}
	// A read says nothing.
	n := said.Load()
	admin.do("GET", "/api/m/vpn/pending", "")
	time.Sleep(100 * time.Millisecond)
	if said.Load() != n {
		t.Error("a read said something")
	}
	// The panel's own update kept.
	admin.do("POST", "/api/upgrade/confirm", "")
	if !waitCount(said, n+1, time.Second) || fx.confirms.Load() != 1 {
		t.Errorf("keeping the update said nothing (%d, %d)", said.Load(), fx.confirms.Load())
	}

	// A deadline nobody keeps: said a moment after it, when the broker has
	// rolled it back -- with nothing else asking.
	n = said.Load()
	fx.mods["fw"].set(map[string]any{"token": "t", "remaining_sec": 1,
		"deadline": time.Now().Add(500 * time.Millisecond).UTC().Format(time.RFC3339Nano)})
	pendingOf(t, admin)
	fx.mods["fw"].set(nil)
	if waitCount(said, n+1, pendingSlack) {
		t.Error("said before the broker could have rolled it back")
	}
	if !waitCount(said, n+1, 2*time.Second) {
		t.Error("a deadline passing said nothing")
	}
}

/* A deadline already passed is not waited for (review, 1.130.3). The
 * panel's own update keeps its deadline while it runs unkept -- what undoes
 * it is the next boot, not a clock -- and a timer armed for a moment
 * already gone fired at once, every client read again, and armed it again:
 * hundreds of reads a second, for as long as the update stayed unkept. */
func TestAPassedDeadlineIsNotWaitedFor(t *testing.T) {
	fx := pendingFixture(t)
	said := listenPending(t, fx.hub)
	admin := &panelClient{t: t, h: fx.api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	fx.release.Store(map[string]any{"version": "1.130.2", "pending": map[string]any{"version": "1.130.2",
		"deadline": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}})
	if it := pendingOf(t, admin); len(it) != 1 || it[0]["remaining_sec"].(float64) != 0 {
		t.Fatalf("the update, past its deadline: %v", it)
	}
	// A module's change past its deadline too (the broker has not got to it yet).
	fx.mods["vpn"].set(map[string]any{"token": "t", "remaining_sec": 0,
		"deadline": time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)})
	pendingOf(t, admin)
	fx.api.armPendingTimer(time.Now().Add(-time.Minute))
	if waitCount(said, 1, pendingSlack+time.Second) {
		t.Errorf("a deadline already passed said \"changed\" %d times", said.Load())
	}
	// Beside it, a deadline still to come is waited for: the passed one is not "the soonest".
	fx.mods["fw"].set(map[string]any{"token": "t", "remaining_sec": 1,
		"deadline": time.Now().Add(500 * time.Millisecond).UTC().Format(time.RFC3339Nano)})
	pendingOf(t, admin)
	if !waitCount(said, 1, pendingSlack+2*time.Second) {
		t.Error("a deadline to come, beside one passed, was not waited for")
	}
}

/* A request a module refused changed nothing: nobody is told to ask again
 * (review, 1.130.3). */
func TestARefusedRequestSaysNothing(t *testing.T) {
	fx := pendingFixture(t)
	said := listenPending(t, fx.hub)
	admin := &panelClient{t: t, h: fx.api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	if code, _ := admin.do("POST", "/api/m/fw/refused", `{}`); code != 403 {
		t.Fatalf("the fake's refusal: %d", code)
	}
	if waitCount(said, 1, 300*time.Millisecond) {
		t.Error("a refused request said \"changed\"")
	}
	admin.do("POST", "/api/m/fw/preview", `{}`)
	if waitCount(said, 1, 300*time.Millisecond) {
		t.Error("a request that changed nothing said \"changed\"")
	}
}

/* A later answer with a later deadline does not put off the earlier one;
 * one with an earlier deadline brings it forward. */
func TestThePendingTimerKeepsTheSoonest(t *testing.T) {
	fx := pendingFixture(t)
	said := listenPending(t, fx.hub)
	soon := time.Now().Add(300 * time.Millisecond)
	fx.api.armPendingTimer(soon.Add(time.Hour))
	fx.api.armPendingTimer(soon)
	fx.api.armPendingTimer(soon.Add(30 * time.Minute))
	if !waitCount(said, 1, pendingSlack+time.Second) {
		t.Error("the soonest deadline was put off by a later one")
	}
}

/* The subjects here are the page's pending band's, in its order and with
 * its words: two lists of one thing drift apart unless something says so. */
func TestPendingSubjectsAreThePagesOwn(t *testing.T) {
	src, err := os.ReadFile("../../web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)const PENDING_SUBJECTS = \{(.*?)\n\};`).FindSubmatch(src)
	if block == nil {
		t.Fatal("PENDING_SUBJECTS is not in web/app.js")
	}
	var page []string
	for _, m := range regexp.MustCompile(`(?m)^\s*(\w+): '([^']*)',`).FindAllSubmatch(block[1], -1) {
		page = append(page, string(m[1])+"="+string(m[2]))
	}
	var here []string
	for _, p := range pendingSubjects {
		here = append(here, p.ID+"="+p.Name)
	}
	if strings.Join(page, ";") != strings.Join(here, ";") {
		t.Errorf("the page's subjects:\n  %s\nthis endpoint's:\n  %s", strings.Join(page, "; "), strings.Join(here, "; "))
	}
}
