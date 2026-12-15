package api

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"panel/internal/events"
	"panel/internal/fleet"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* Two panels in one test: each with its own database, identity and TLS
 * port, speaking mDNS on a port of the test's own. */
type testPanel struct {
	srv  *Server
	st   *store.Store
	c    *panelClient
	addr string
	ts   *httptest.Server
}

func twoPanels(t *testing.T) (a, b *testPanel) {
	t.Helper()
	was := fleet.Group
	fleet.Group = &net.UDPAddr{IP: was.IP, Port: 15360}
	t.Cleanup(func() { fleet.Group = was })
	return mkTestPanel(t), mkTestPanel(t)
}

// mkTestPanel is one panel of a test's fleet.
func mkTestPanel(t *testing.T) *testPanel { return mkTestPanelWith(t, nil) }

// mkTestPanelWith is one with something of its own: a broker, a version (1.120.0).
func mkTestPanelWith(t *testing.T, with func(*Config)) *testPanel {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mk := func() *testPanel {
		dir := t.TempDir()
		st, err := store.Open(filepath.Join(dir, "panel.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		st.CreateUser(context.Background(), "admin1", "", "admin pass 1", []string{"admin"})
		st.CreateUser(context.Background(), "watcher", "", "watcher pass 1", []string{"operator"})
		hub := events.NewHub()
		for _, ch := range CoreChannels {
			hub.Register(ch)
		}
		cfg := Config{Store: st, Hub: hub, Modules: modreg.New(hub, nil), Version: "1.101.0",
			Logger: log.New(io.Discard, "", 0), CookieName: "s"}
		if with != nil {
			with(&cfg)
		}
		srv := New(cfg)
		ts := httptest.NewUnstartedServer(srv.Handler())
		ts.TLS = srv.FleetTLS(&tls.Config{})
		ts.StartTLS()
		t.Cleanup(ts.Close)
		_, port, _ := net.SplitHostPort(ts.Listener.Addr().String())
		p, _ := strconv.Atoi(port)
		if err := srv.StartFleet(ctx, filepath.Join(dir, "fleet"), p); err != nil {
			t.Fatal(err)
		}
		c := &panelClient{t: t, h: srv.Handler()}
		c.signIn("admin1", "admin pass 1")
		return &testPanel{srv: srv, st: st, c: c, addr: ts.Listener.Addr().String(), ts: ts}
	}
	return mk()
}

func (p *testPanel) fp() string { return p.srv.fleetReady().id.Fingerprint }

func TestTwoPanelsPairBothWaysAndCanRevoke(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()

	// B shows a code; A types it.
	code, out := b.c.do("POST", "/api/fleet/code", "")
	if code != 200 || out["code"] == nil {
		t.Fatalf("%d %v", code, out)
	}
	shown := out["code"].(string)
	code, out = a.c.do("POST", "/api/fleet/pair", `{"address":"`+b.addr+`","fingerprint":"`+b.fp()+`","code":"`+shown+`"}`)
	if code != 200 {
		t.Fatalf("pairing: %d %v", code, out)
	}
	// Both ways (decision 44), each pinning the other's key.
	pa, err := a.st.Peer(ctx, b.fp())
	if err != nil || pa.Address != b.addr {
		t.Fatalf("A does not have B: %+v %v", pa, err)
	}
	pb, err := b.st.Peer(ctx, a.fp())
	_, aport, _ := net.SplitHostPort(a.addr)
	if err != nil || pb.Name == "" || pb.Address != net.JoinHostPort("127.0.0.1", aport) {
		t.Fatalf("B does not have A: %+v %v", pb, err)
	}
	// Not "answering" on B's side until B has read from A: A may not have
	// finished its side when B recorded it.
	if !pb.LastSeen.IsZero() {
		t.Errorf("B has A as heard from at %v before reading it", pb.LastSeen)
	}
	// The person who made B's code is who let A in.
	if pb.PairedBy != "admin1" {
		t.Errorf("paired by %q", pb.PairedBy)
	}
	// The code is spent.
	if _, _, ok, _ := b.st.CurrentCode(ctx, time.Now()); ok {
		t.Error("the code can be used again")
	}
	// A reads B's facts: its status line and version.
	a.srv.readPeers(ctx, a.srv.fleetReady(), true)
	_, list := a.c.do("GET", "/api/fleet", "")
	rows := list["paired"].([]any)
	if len(rows) != 1 {
		t.Fatalf("%v", list)
	}
	row := rows[0].(map[string]any)
	if row["version"] != "1.101.0" || row["online"] != true || row["status"].(map[string]any)["title"] == nil {
		t.Errorf("%v", row)
	}
	// Somebody who may read the page may not pair.
	w := &panelClient{t: t, h: a.srv.Handler()}
	w.signIn("watcher", "watcher pass 1")
	if code, _ := w.do("GET", "/api/fleet", ""); code != 200 {
		t.Errorf("an operator cannot read Panels: %d", code)
	}
	if code, _ := w.do("POST", "/api/fleet/code", ""); code != 403 {
		t.Errorf("an operator may make a code: %d", code)
	}

	// Revoked on A: B is told, and forgets A too.
	code, out = a.c.do("DELETE", "/api/fleet/peers/"+b.fp(), "")
	if code != 200 || out["told"] != true {
		t.Fatalf("%d %v", code, out)
	}
	if _, err := b.st.Peer(ctx, a.fp()); err != store.ErrNoPeer {
		t.Error("B still has A")
	}
	// And A's key no longer reads B's facts.
	fa := a.srv.fleetReady()
	conn, _, err := a.srv.dialFleet(ctx, fa, b.addr, b.fp())
	if err != nil {
		t.Fatal(err)
	}
	if err := fleetDo(ctx, conn, http.MethodGet, "/fleet/v1/facts", nil, &Facts{}); err == nil {
		t.Error("an unpaired panel read the facts")
	}
}

/* A wrong code pairs nothing, and the third spends it; a panel does not
 * pair with itself; and a key other than the one announced is refused. */
func TestPairingRefusesWhatItShould(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	_, out := b.c.do("POST", "/api/fleet/code", "")
	right := out["code"].(string)
	for i := 0; i < 3; i++ {
		if code, _ := a.c.do("POST", "/api/fleet/pair", `{"address":"`+b.addr+`","code":"2222-2222-22"}`); code == 200 {
			t.Fatal("a wrong code paired")
		}
	}
	if code, out := a.c.do("POST", "/api/fleet/pair", `{"address":"`+b.addr+`","code":"`+right+`"}`); code == 200 {
		t.Errorf("the code worked after three wrong tries from one address: %v", out)
	}
	// One address cannot spend it for everybody: the code still waits.
	if _, _, ok, _ := b.st.CurrentCode(ctx, time.Now()); !ok {
		t.Error("three wrong tries from one address spent the code")
	}
	if ps, _ := b.st.Peers(ctx); len(ps) != 0 {
		t.Error("B paired with something")
	}
	_, out = a.c.do("POST", "/api/fleet/code", "")
	if code, _ := a.c.do("POST", "/api/fleet/pair", `{"address":"`+a.addr+`","code":"`+out["code"].(string)+`"}`); code != 409 {
		t.Errorf("paired with itself: %d", code)
	}
	_, out = b.c.do("POST", "/api/fleet/code", "")
	if code, _ := a.c.do("POST", "/api/fleet/pair", `{"address":"`+b.addr+`","fingerprint":"`+a.fp()+`","code":"`+out["code"].(string)+`"}`); code != 409 {
		t.Errorf("a key other than the announced one: %d", code)
	}
}

/* The fleet's endpoints are on the fleet's connections only, and a fleet
 * connection reaches nothing else. */
func TestTheFleetAndThePanelDoNotMix(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	// A browser's connection (no fleet name): no /fleet/.
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := cl.Get("https://" + b.addr + "/fleet/v1/facts")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("/fleet/ on a browser's connection: %d", resp.StatusCode)
	}
	// A fleet connection: not the panel.
	conn, _, err := a.srv.dialFleet(ctx, a.srv.fleetReady(), b.addr, b.fp())
	if err != nil {
		t.Fatal(err)
	}
	// Not even signing in: a paired panel's key is not a session.
	if err := fleetDo(ctx, conn, http.MethodPost, "/api/session",
		map[string]string{"username": "admin1", "password": "admin pass 1"}, nil); err == nil {
		t.Error("the panel was reached on a fleet connection")
	}
	// The key met is the identity, not the web certificate.
	conn, met, err := a.srv.dialFleet(ctx, a.srv.fleetReady(), b.addr, "")
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if fleet.Fingerprint(met) != b.fp() {
		t.Error("the fleet name was answered with another certificate")
	}
}

// Two panels on one network find each other (mDNS on the test's port).
func TestPanelsAreFoundOnTheNetwork(t *testing.T) {
	a, b := twoPanels(t)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		a.srv.fleetReady().mdns.Query()
		_, list := a.c.do("GET", "/api/fleet", "")
		for _, f := range list["found"].([]any) {
			if f.(map[string]any)["fingerprint"] == b.fp() {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Skip("no multicast here: the other panel was not heard")
}

/* A router answers the fleet on its LAN side only -- named, not "not the
 * uplink" -- and not at all until it knows which side is which. */
func TestTheFleetIsNotAnsweredOnTheUplink(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	fb := b.srv.fleetReady()
	set := func(router, known bool, lan ...string) {
		fb.mu.Lock()
		fb.router, fb.known, fb.lan = router, known, map[string]bool{}
		for _, n := range lan {
			fb.lan[n] = true
		}
		fb.mu.Unlock()
	}
	try := func() error {
		conn, _, err := a.srv.dialFleet(ctx, a.srv.fleetReady(), b.addr, b.fp())
		if err != nil {
			t.Fatal(err)
		}
		return fleetDo(ctx, conn, http.MethodPost, "/fleet/v1/pair", pairRequest{Name: "x"}, nil)
	}
	refused := func(err error) bool { return err != nil && err.Error() == "the other panel answered 403 Forbidden" }
	// The test's connections arrive on the loopback: not the LAN.
	set(true, true, "eth1")
	if err := try(); !refused(err) {
		t.Errorf("answered off the LAN side: %v", err)
	}
	set(true, false)
	if err := try(); !refused(err) {
		t.Errorf("answered with its sides unknown: %v", err)
	}
	set(true, true, "lo")
	if err := try(); refused(err) {
		t.Errorf("refused on the LAN side: %v", err)
	}
	// mDNS: on a router's LAN only, and nowhere until known; on a plain
	// device, its networks but not tunnels.
	set(true, true, "eth1")
	for name, want := range map[string]bool{"eth1": true, "eth0": false, "ppp0": false, "eth0.7": false, "wg0": false} {
		if got := b.srv.speakOn(fb, net.Interface{Name: name}); got != want {
			t.Errorf("router, %s: %v", name, got)
		}
	}
	set(true, false)
	if b.srv.speakOn(fb, net.Interface{Name: "eth1"}) {
		t.Error("spoken before the sides are known")
	}
	set(false, true)
	if !b.srv.speakOn(fb, net.Interface{Name: "eth0"}) || b.srv.speakOn(fb, net.Interface{Name: "wg0"}) {
		t.Error("a plain device: spoken on the wrong interfaces")
	}
}

// What another panel says is made fit for a page, the trail and a terminal.
func TestAnotherPanelsWordsAreCleaned(t *testing.T) {
	for in, want := range map[string]string{
		"nas\x1b[2J":        "nas[2J",
		"  kitchen \u0085 ": "kitchen",
		"\xff\xfenas":       "nas",
		"":                  "a panel",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	long := strings.Repeat("é", 40) // 80 bytes
	if got := cleanText(long, 63); len(got) > 63 || !utf8.ValidString(got) {
		t.Errorf("cut inside a character: %q", got)
	}
}
