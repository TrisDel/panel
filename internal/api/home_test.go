package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"panel/internal/cards"
	"panel/internal/events"
	"panel/internal/modevents"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* Home's cards (1.99.0): what the page is offered, and the stream. Two
 * modules with the shipped manifests, their sockets answered by fakes. */

type fakeCards struct {
	mu    sync.Mutex
	asked int32
	cards map[string]cards.Card
	perm  string                   // the grant a request must carry
	down  bool                     // answers 503
	slow  map[string]time.Duration // a card that takes this long
	raw   map[string]string        // other paths: the body answered
	hub   *modevents.Hub           // GET /events, when set
}

func (f *fakeCards) serve(t *testing.T, sock string) {
	t.Helper()
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /cards", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&f.asked, 1)
		if r.Header.Get("X-Panel-Grants") != f.perm {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		f.mu.Lock()
		down, slow := f.down, f.slow
		f.mu.Unlock()
		if down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		out := cards.Reply{Cards: map[string]cards.Card{}}
		for id := range slow {
			if strings.Contains(","+r.URL.Query().Get("ids")+",", ","+id+",") {
				time.Sleep(slow[id])
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for id, c := range f.cards {
			if strings.Contains(","+r.URL.Query().Get("ids")+",", ","+id+",") {
				out.Cards[id] = c
			}
		}
		json.NewEncoder(w).Encode(out)
	})
	if f.hub != nil {
		stop := make(chan struct{})
		t.Cleanup(func() { close(stop) })
		mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Panel-Grants") != f.perm {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			f.hub.Serve(w, r, stop)
		})
	}
	for path, body := range f.raw {
		body := body
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

func (f *fakeCards) set(id string, c cards.Card) {
	f.mu.Lock()
	f.cards[id] = c
	f.mu.Unlock()
}

func homeFixture(t *testing.T) (*Server, *events.Hub, *panelClient, *fakeCards, *fakeCards) {
	t.Helper()
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	root := t.TempDir()
	vpn := &fakeCards{cards: map[string]cards.Card{}, perm: "vpn.access", hub: modevents.NewHub()}
	sys := &fakeCards{cards: map[string]cards.Card{}, perm: "sys.access"}
	for id, f := range map[string]*fakeCards{"vpn": vpn, "sys": sys} {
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
	mods := modreg.New(hub, log.New(io.Discard, "", 0))
	if probs := mods.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	mods.Recheck()
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.CreateUser(context.Background(), "admin1", "", "admin pass 1", []string{"admin"})
	if err := st.AddRoleGrants(context.Background(), "operator", []string{"vpn.access"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(context.Background(), "viewer", "", "viewer pass 1", []string{"operator"}); err != nil {
		t.Fatal(err)
	}
	srv := New(Config{Store: st, Hub: hub, Modules: mods, Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	return srv, hub, &panelClient{t: t, h: srv.Handler()}, vpn, sys
}

var vpnCard = cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood,
	Number: &cards.Number{Value: cards.F(1), Unit: " of 2", Caption: "devices active now"}}

func TestHomeOffersEachAccountItsCards(t *testing.T) {
	_, _, c, vpn, sys := homeFixture(t)
	vpn.set("vpn", vpnCard)
	// A card that is not the shape its manifest says is left out.
	sys.set("status", cards.Card{Type: cards.TypeList, Level: cards.LevelGood, List: &cards.List{}})

	c.signIn("admin1", "admin pass 1")
	code, got := c.do("GET", "/api/home", "")
	if code != 200 {
		t.Fatalf("%d %v", code, got)
	}
	keys := map[string]bool{}
	for _, e := range got["catalog"].([]any) {
		keys[e.(map[string]any)["key"].(string)] = true
	}
	for _, k := range []string{"vpn/vpn", "sys/status", "core/changes"} {
		if !keys[k] {
			t.Errorf("%s is not offered: %v", k, keys)
		}
	}
	cs := got["cards"].(map[string]any)
	if v, ok := cs["vpn/vpn"].(map[string]any); !ok || v["type"] != "number" {
		t.Errorf("the VPN card: %v", cs["vpn/vpn"])
	}
	if st, _ := cs["sys/status"].(map[string]any); st == nil || st["type"] != "number" || st["note"] != "not reporting" {
		t.Errorf("a card of the wrong shape is not marked: %v", cs["sys/status"])
	}
	if _, ok := cs["core/changes"]; !ok {
		t.Error("the core's recent changes are missing")
	}

	// An account that may read only the VPN is offered only the VPN.
	c.signIn("viewer", "viewer pass 1")
	_, got = c.do("GET", "/api/home", "")
	for _, e := range got["catalog"].([]any) {
		if k := e.(map[string]any)["key"]; k != "vpn/vpn" {
			t.Errorf("offered %v", k)
		}
	}
	if chans := got["channels"].([]any); len(chans) != 1 || chans[0] != "home.cards.vpn.access" {
		t.Errorf("channels: %v", chans)
	}
}

func TestHomeCardsArePushedOnlyWhileWatchedAndOnlyWhenChanged(t *testing.T) {
	srv, hub, _, vpn, _ := homeFixture(t)
	vpn.set("vpn", vpnCard)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.PublishHome(ctx)

	time.Sleep(600 * time.Millisecond)
	if n := atomic.LoadInt32(&vpn.asked); n != 0 {
		t.Fatalf("a module was asked %d times with no Home open", n)
	}

	sub, err := hub.Subscribe([]string{"home.cards.vpn.access"})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	next := func() map[string]any {
		select {
		case e := <-sub.Events():
			var d map[string]any
			json.Unmarshal(e.Data, &d)
			return d["cards"].(map[string]any)
		case <-time.After(2 * time.Second):
			return nil
		}
	}
	if got := next(); got == nil || got["vpn/vpn"] == nil {
		t.Fatalf("the card was not pushed: %v", got)
	}
	// The VPN's pace is fifteen seconds; the same card again is not sent.
	h := srv.home()
	h.mu.Lock()
	h.at["vpn/vpn"] = time.Time{}
	h.mu.Unlock()
	select {
	case e := <-sub.Events():
		t.Errorf("an unchanged card was pushed again: %s", e.Data)
	case <-time.After(600 * time.Millisecond):
	}
	changed := vpnCard
	changed.Number = &cards.Number{Value: cards.F(2), Unit: " of 2", Caption: "devices active now"}
	vpn.set("vpn", changed)
	h.mu.Lock()
	h.at["vpn/vpn"] = time.Time{}
	h.mu.Unlock()
	if got := next(); got == nil {
		t.Error("a changed card was not pushed")
	}
}

// A card whose `when` module is off is not offered: the router's cards on
// a device that is not a router (1.96.0's rule, the web tier's since 1.99.0).
// The traffic chart is not one of them since 1.116.3.
func TestTheRoutersCardsGoWithRouter(t *testing.T) {
	srv, _, _, _, _ := homeFixture(t)
	keys := func() map[string]bool {
		m := map[string]bool{}
		for _, e := range srv.homeCatalog() {
			m[e.Key] = true
		}
		return m
	}
	// No Router module in this build: an older layout, a router as before.
	if k := keys(); !k["core/clients"] || !k["core/busiest"] {
		t.Errorf("without a Router module the device cards are missing: %v", k)
	}
	root := t.TempDir()
	manifest, err := os.ReadFile("../../etc/module-router.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "router"), 0o755)
	// The Firewall it requires is not in this fixture, and not the point.
	var m map[string]any
	json.Unmarshal(manifest, &m)
	delete(m, "requires")
	manifest, _ = json.Marshal(m)
	os.WriteFile(filepath.Join(root, "router", "module.json"), manifest, 0o644)
	/* Network's traffic chart is on every device (1.116.3): somebody with
	 * a base Pi still wants to see what goes up and down. */
	netManifest, err := os.ReadFile("../../etc/module-net.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "net"), 0o755)
	os.WriteFile(filepath.Join(root, "net", "module.json"), netManifest, 0o644)
	if probs := srv.cfg.Modules.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	srv.cfg.Modules.SetStates([]modreg.State{{ID: "router", Enabled: false}})
	if k := keys(); k["core/clients"] || k["core/busiest"] || !k["core/changes"] || !k["vpn/vpn"] || !k["net/traffic"] {
		t.Errorf("with Router off: %v", k)
	}
	srv.cfg.Modules.SetStates([]modreg.State{{ID: "router", Enabled: true}})
	if k := keys(); !k["core/clients"] {
		t.Errorf("with Router on: %v", k)
	}
}

func watchHome(t *testing.T, srv *Server, hub *events.Hub, ch string) func(time.Duration) map[string]any {
	t.Helper()
	srv.ensureChannel(srv.home(), strings.TrimPrefix(ch, homeCardPrefix))
	sub, err := hub.Subscribe([]string{ch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	return func(wait time.Duration) map[string]any {
		select {
		case e := <-sub.Events():
			var d map[string]any
			json.Unmarshal(e.Data, &d)
			return d["cards"].(map[string]any)
		case <-time.After(wait):
			return nil
		}
	}
}

/* A module that stops answering does not leave its card showing its last
 * reading as if current: it is marked, and from the second failure in a
 * row it is a problem the status line names. */
func TestACardWhoseModuleStopsIsMarkedNotReporting(t *testing.T) {
	srv, hub, _, vpn, _ := homeFixture(t)
	vpn.set("vpn", vpnCard)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.PublishHome(ctx)
	next := watchHome(t, srv, hub, "home.cards.vpn.access")
	if got := next(2 * time.Second); got == nil || got["vpn/vpn"] == nil {
		t.Fatalf("the card was not pushed: %v", got)
	}
	vpn.mu.Lock()
	vpn.down = true
	vpn.mu.Unlock()
	h := srv.home()
	var levels []string
	for i := 0; i < 2; i++ {
		h.mu.Lock()
		h.at["vpn/vpn"] = time.Time{}
		h.mu.Unlock()
		got := next(2 * time.Second)
		c, _ := got["vpn/vpn"].(map[string]any)
		if c == nil || c["note"] != "not reporting" {
			t.Fatalf("failure %d: %v", i+1, got)
		}
		if n, _ := c["number"].(map[string]any); n == nil || n["value"] != 1.0 {
			t.Errorf("what it last showed is gone: %v", c)
		}
		levels = append(levels, c["level"].(string))
	}
	if levels[0] != "good" || levels[1] != "bad" {
		t.Errorf("levels %v", levels)
	}
	vpn.mu.Lock()
	vpn.down = false
	vpn.mu.Unlock()
	h.mu.Lock()
	h.at["vpn/vpn"] = time.Time{}
	h.mu.Unlock()
	if c, _ := next(2 * time.Second)["vpn/vpn"].(map[string]any); c == nil || c["level"] != "good" || c["note"] != nil {
		t.Errorf("back: %v", c)
	}
}

func entryOf(t *testing.T, srv *Server, key string) homeEntry {
	t.Helper()
	for _, e := range srv.homeCatalog() {
		if e.Key == key {
			return e
		}
	}
	t.Fatalf("%s is not offered", key)
	return homeEntry{}
}

/* A slow card holds up nothing else, in its own module either: the
 * Internet card waits on a TCP handshake, and the traffic chart beside it
 * is due twice a second. */
func TestASlowCardHoldsUpNoOther(t *testing.T) {
	srv, _, _, _, sys := homeFixture(t)
	st := cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood, Number: &cards.Number{Value: cards.F(1)}}
	sys.set("status", st)
	sys.set("slow", st)
	sys.mu.Lock()
	sys.slow = map[string]time.Duration{"slow": 2 * time.Second}
	sys.mu.Unlock()
	slow := homeEntry{Key: "sys/slow", Module: "sys",
		Decl: cards.Decl{ID: "slow", Type: cards.TypeNumber, Every: 1, Perm: "sys.access"}}
	h := srv.home()
	done := srv.dispatch(context.Background(), h, []homeEntry{slow, entryOf(t, srv, "sys/status")})
	time.Sleep(500 * time.Millisecond)
	h.mu.Lock()
	_, got := h.last["sys/status"]
	h.mu.Unlock()
	if !got {
		t.Error("the status card waited for the slow one")
	}
	// The slow card is not asked again while it is still being asked.
	<-srv.dispatch(context.Background(), h, []homeEntry{slow})
	if n := atomic.LoadInt32(&sys.asked); n != 2 {
		t.Errorf("asked %d times", n)
	}
	<-done
}

// Home starts as today's front page did, card for card.
func TestHomeOffersItsCardsInTheFrontPagesOrder(t *testing.T) {
	srv, _, _, _, _ := homeFixture(t)
	var keys []string
	for _, e := range srv.homeCatalog() {
		keys = append(keys, e.Key)
	}
	want := "vpn/vpn sys/status core/changes"
	if got := strings.Join(keys, " "); !strings.HasSuffix(got, want) || !strings.HasPrefix(got, "core/health core/activity core/clients core/busiest") { // Health first (1.144.0)
		t.Errorf("order: %s", got)
	}
}

// The snapshot, the loop and the channels at once: go test -race.
func TestHomeUnderConcurrentUse(t *testing.T) {
	srv, hub, c, vpn, sys := homeFixture(t)
	vpn.set("vpn", vpnCard)
	sys.set("status", cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood, Number: &cards.Number{Value: cards.F(1)}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.PublishHome(ctx)
	watchHome(t, srv, hub, "home.cards.vpn.access")
	c.signIn("admin1", "admin pass 1")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				req := httptest.NewRequest("GET", "/api/home", nil)
				req.AddCookie(c.cookie)
				w := httptest.NewRecorder()
				srv.Handler().ServeHTTP(w, req)
				if w.Code != 200 {
					t.Errorf("%d", w.Code)
				}
			}
		}()
	}
	wg.Wait()
}

/* The net module says "unavailable" with a 200 when it cannot read the
 * neighbour table: that is not an empty network with no clients. */
func TestClientsSaysNotReportingWhenTheNetModuleCannotRead(t *testing.T) {
	srv, _, _, _, _ := homeFixture(t)
	root := t.TempDir()
	sock := filepath.Join(root, "net.sock")
	manifest, err := os.ReadFile("../../etc/module-net.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "net"), 0o755)
	os.WriteFile(filepath.Join(root, "net", "module.json"),
		[]byte(strings.Replace(string(manifest), "/run/panel/mod/net.sock", sock, 1)), 0o644)
	f := &fakeCards{cards: map[string]cards.Card{}, perm: "net.access",
		raw: map[string]string{"/clients": `{"unavailable":"ip neigh failed"}`}}
	f.serve(t, sock)
	if probs := srv.cfg.Modules.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	srv.cfg.Modules.Recheck()
	got := srv.coreCards(context.Background(), []homeEntry{entryOf(t, srv, "core/clients")})
	if got["clients"].Note != "not reporting" {
		t.Errorf("%+v", got["clients"])
	}
}

/* A card nobody is watching is forgotten, even while another account's
 * Home is open: the next Home to show it asks afresh rather than being
 * handed an old reading as current. And what the snapshot fetched is not
 * fetched again on the loop's next tick. */
func TestACardNobodyWatchesIsForgottenWhileOthersAreWatched(t *testing.T) {
	srv, hub, _, vpn, sys := homeFixture(t)
	vpn.set("vpn", vpnCard)
	sys.set("status", cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood, Number: &cards.Number{Value: cards.F(1)}})
	h := srv.home()
	<-srv.dispatch(context.Background(), h, []homeEntry{entryOf(t, srv, "vpn/vpn")})
	h.mu.Lock()
	_, had := h.last["vpn/vpn"]
	marked := !h.at["vpn/vpn"].IsZero()
	h.fails["vpn/vpn"] = 1
	h.mu.Unlock()
	if !had || !marked {
		t.Fatalf("the snapshot's fetch: kept %v, marked %v", had, marked)
	}
	watchHome(t, srv, hub, "home.cards.sys.access")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.PublishHome(ctx)
	time.Sleep(600 * time.Millisecond)
	h.mu.Lock()
	_, still := h.last["vpn/vpn"]
	fails := h.fails["vpn/vpn"]
	_, sysKept := h.last["sys/status"]
	h.mu.Unlock()
	if still || fails != 0 {
		t.Errorf("an unwatched card is kept (%v) with its failures (%d)", still, fails)
	}
	if !sysKept {
		t.Error("the watched card was not fetched")
	}
}

// Now playing is offered only where Jellyfin is installed (1.109.0).
func TestNowPlayingNeedsJellyfin(t *testing.T) {
	srv, _, _, _, _ := homeFixture(t)
	root := t.TempDir()
	manifest, err := os.ReadFile("../../etc/module-apps.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(manifest, &m)
	delete(m, "requires") // Containers is not in this fixture, and not the point
	manifest, _ = json.Marshal(m)
	os.MkdirAll(filepath.Join(root, "apps"), 0o755)
	os.WriteFile(filepath.Join(root, "apps", "module.json"), manifest, 0o644)
	if probs := srv.cfg.Modules.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	offered := func() bool {
		for _, e := range srv.homeCatalog() {
			if e.Key == "apps/nowplaying" {
				return true
			}
		}
		return false
	}
	srv.cfg.Modules.SetStates([]modreg.State{{ID: "apps", Enabled: true}})
	if offered() {
		t.Error("Now playing offered with no Jellyfin")
	}
	srv.cfg.Modules.SetStates([]modreg.State{{ID: "apps", Enabled: true, Apps: []string{"syncthing", "jellyfin"}}})
	if !offered() {
		t.Error("Now playing not offered with Jellyfin installed")
	}
}
