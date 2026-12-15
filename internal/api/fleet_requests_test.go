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
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/fleet"
	"panel/internal/modreg"
)

/* Requests between panels (1.180.0; design/appliances.md, decisions
 * 352-358): a fixed address and a name, asked of the router. */

// fakeDHCP is the router's DHCP settings as its broker keeps them.
type fakeDHCP struct {
	mu        sync.Mutex
	model     map[string]any // stored; nil: a fresh router
	candidate map[string]any // committed, waiting to be kept
	token     string
	commits   []map[string]any
	actors    []string
	hold      string // a commit refused, as when another change waits
	instant   bool   // a commit made with no window to keep it in
}

func (d *fakeDHCP) keep() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.model, d.candidate, d.token = d.candidate, nil, ""
}

func (d *fakeDHCP) rollBack() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.candidate, d.token = nil, ""
}

func fakeDHCPBroker(t *testing.T, d *fakeDHCP) *broker.Client {
	t.Helper()
	reg := bserver.NewRegistry()
	add := func(name string, run func(proto.Request) (any, error)) {
		reg.Add(&bserver.Verb{Name: name, Module: "dns", AlsoFor: []string{"core"}, Mutates: true,
			Run: func(_ context.Context, req proto.Request) (any, error) { return run(req) }})
	}
	add("dns.conf.model", func(proto.Request) (any, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		return map[string]any{"model": d.model}, nil
	})
	add("dns.conf.default", func(proto.Request) (any, error) {
		return map[string]any{"model": map[string]any{"interface": "lan0", "from": "10.0.1.100", "to": "10.0.1.200"}}, nil
	})
	add("dns.conf.render", func(req proto.Request) (any, error) {
		var m map[string]any
		json.Unmarshal(req.Args, &m)
		for _, l := range listOf(m, "static_leases") {
			if field(l, "name") == "refused-by-render" {
				return map[string]any{"ok": false, "problems": []map[string]string{{"field": "static_leases", "reason": "that name will not do"}}}, nil
			}
		}
		return map[string]any{"ok": true, "body": "dhcp-host=...", "model": m}, nil
	})
	add("dns.conf.commit", func(req proto.Request) (any, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.hold != "" {
			return nil, proto.Errorf(proto.CodeFailed, "%s", d.hold)
		}
		var a struct {
			Model map[string]any `json:"model"`
			Note  string         `json:"note"`
		}
		json.Unmarshal(req.Args, &a)
		d.candidate, d.token = a.Model, "tok-"+time.Now().Format("150405.000000")
		d.commits = append(d.commits, a.Model)
		d.actors = append(d.actors, req.Actor.User+": "+a.Note)
		tok := d.token
		if d.instant {
			d.model, d.candidate, d.token = a.Model, nil, ""
		}
		return map[string]any{"token": tok}, nil
	})
	add("dns.conf.pending", func(proto.Request) (any, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.token == "" {
			return map[string]any{"pending": nil}, nil
		}
		return map[string]any{"pending": map[string]any{"token": d.token}}, nil
	})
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
	c := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { c.Close() })
	return c
}

// fleetGroup has this test's panels find each other on a group of their own.
func fleetGroup(t *testing.T) {
	was := fleet.Group
	fleet.Group = &net.UDPAddr{IP: was.IP, Port: 15361}
	t.Cleanup(func() { fleet.Group = was })
}

// withModules loads the manifests named into p, and switches them on or off.
func withModules(t *testing.T, p *testPanel, on map[string]bool) {
	t.Helper()
	root := t.TempDir()
	states := []modreg.State{}
	for id, enabled := range on {
		b, err := os.ReadFile("../../etc/module-" + id + ".json")
		if err != nil {
			t.Fatal(err)
		}
		// What it needs besides is not this test's.
		var m map[string]any
		json.Unmarshal(b, &m)
		delete(m, "requires")
		b, _ = json.Marshal(m)
		os.MkdirAll(filepath.Join(root, id), 0o755)
		os.WriteFile(filepath.Join(root, id, "module.json"), b, 0o644)
		states = append(states, modreg.State{ID: id, Enabled: enabled})
	}
	if probs := p.srv.cfg.Modules.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	p.srv.cfg.Modules.SetStates(states)
}

// aRouter is a router with DHCP, its settings d, that has seen the asker at 127.0.0.1.
func aRouter(t *testing.T, d *fakeDHCP, mac string) *testPanel {
	t.Helper()
	r := mkTestPanelWith(t, func(c *Config) { c.Broker = fakeDHCPBroker(t, d) })
	withModules(t, r, map[string]bool{"router": true, "dhcp": true})
	if mac != "" {
		r.st.RecordDevicesSeen(context.Background(), []string{mac}, map[string]string{mac: "127.0.0.1"},
			map[string]string{mac: "lan0"}, map[string]string{mac: "media"})
	}
	return r
}

func requestsOf(t *testing.T, p *testPanel, dir string) []map[string]any {
	t.Helper()
	code, got := p.c.do("GET", "/api/fleet/requests", "")
	if code != 200 {
		t.Fatalf("requests: %d %v", code, got)
	}
	out := []map[string]any{}
	for _, x := range got[dir].([]any) {
		out = append(out, x.(map[string]any))
	}
	return out
}

func TestAPanelAsksTheRouterForAFixedAddressAndAName(t *testing.T) {
	fleetGroup(t)
	const mac = "02:00:00:00:00:0a"
	// media had a reservation of its own, elsewhere, by the same name: replaced, not refused.
	d := &fakeDHCP{model: map[string]any{"interface": "lan0", "static_leases": []any{
		map[string]any{"mac": "aa:aa:aa:aa:aa:01", "address": "127.0.0.9", "name": "printer"},
		map[string]any{"mac": strings.ToUpper(mac), "address": "127.0.0.2", "name": "media"}}}}
	router := aRouter(t, d, mac)
	media := mkTestPanel(t)
	pairPanels(t, media, router)

	// Asked by a person on media, of the router.
	code, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":" Media "}`)
	if code != 200 || got["state"] != "waiting" || got["address"] != "127.0.0.1" || got["name"] != "media" {
		t.Fatalf("asking: %d %v", code, got)
	}
	in := requestsOf(t, router, "in")
	if len(in) != 1 || in[0]["mac"] != mac || in[0]["address"] != "127.0.0.1" || in[0]["made_by"] != "admin1" ||
		in[0]["state"] != "waiting" || in[0]["id"] != got["id"] {
		t.Fatalf("on the router: %v", in)
	}
	// Home there says it waits.
	c := router.srv.requestsCard(context.Background())
	if c.Level != "warn" || !strings.Contains(c.Msg, "asks for a fixed address") {
		t.Errorf("Home: %+v", c)
	}
	// Asked twice: no.
	if code, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"media"}`); code != 502 ||
		!strings.Contains(got["error"].(map[string]any)["message"].(string), "asked already") {
		t.Errorf("asked again: %d %v", code, got)
	}
	// Its own waiting request is no word on media's Home: nothing is asked of it.
	if c := media.srv.requestsCard(context.Background()); c.Level != "good" {
		t.Errorf("media's Home: %+v", c)
	}
	// Somebody who may only look cannot answer; nor one who may answer requests and not change the DHCP settings.
	w := &panelClient{t: t, h: router.srv.Handler()}
	w.signIn("watcher", "watcher pass 1")
	id := in[0]["id"].(string)
	if code, _ := w.do("POST", "/api/fleet/requests/in/"+id+"/approve", ""); code != 403 {
		t.Errorf("an operator approved: %d", code)
	}
	router.st.AddRoleGrants(context.Background(), "operator", []string{"core.fleet.pair"})
	w.signIn("watcher", "watcher pass 1")
	if code, got := w.do("POST", "/api/fleet/requests/in/"+id+"/approve", ""); code != 403 ||
		!strings.Contains(got["error"].(map[string]any)["message"].(string), "DHCP settings") {
		t.Errorf("approved without dns.conf.write: %d %v", code, got)
	}
	// Another panel cannot take the request's id, nor ask how media's stands.
	other := mkTestPanel(t)
	pairPanels(t, other, router)
	op, _ := other.st.Peer(context.Background(), router.fp())
	of := other.srv.fleetReady()
	if err := other.srv.askPeer(context.Background(), of, op, "POST", "/fleet/v1/requests",
		requestAsk{ID: id, Kind: KindAddress, Name: "other"}, &requestSaid{}); err == nil || !strings.Contains(err.Error(), "another panel") {
		t.Errorf("another took the id: %v", err)
	}
	if err := other.srv.askPeer(context.Background(), of, op, "GET", "/fleet/v1/requests/"+id, nil, &requestSaid{}); err == nil {
		t.Error("another was told how media's stands")
	}
	// Nor is a request with no proper id, or a name not in lower case, taken.
	for _, bad := range []requestAsk{{ID: "short", Kind: KindAddress, Name: "other"}, {ID: newRequestID(), Kind: KindAddress, Name: "Other"}} {
		if err := other.srv.askPeer(context.Background(), of, op, "POST", "/fleet/v1/requests", bad, &requestSaid{}); err == nil {
			t.Errorf("taken: %+v", bad)
		}
	}
	// Approved: made as any DHCP change, the printer's kept, waiting to be kept.
	code, ok := router.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", "")
	if code != 200 || ok["state"] != "applying" {
		t.Fatalf("approving: %d %v", code, ok)
	}
	if len(d.commits) != 1 || len(listOf(d.commits[0], "static_leases")) != 2 || d.commits[0]["interface"] != "lan0" ||
		field(listOf(d.commits[0], "static_leases")[1], "address") != "127.0.0.1" ||
		!strings.HasPrefix(d.actors[0], "admin1: ") {
		t.Fatalf("committed: %v %v", d.commits, d.actors)
	}
	if out := requestsOf(t, media, "out"); out[0]["state"] != "applying" {
		t.Errorf("media while it waits to be kept: %v", out)
	}
	// Not asked again while it waits to be kept, either.
	if code, _ := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"media"}`); code != 502 {
		t.Errorf("asked again while applying: %d", code)
	}
	// Rolled back, with somebody else's change waiting now: it waits again,
	// saying so; Home says so first.
	d.rollBack()
	d.mu.Lock()
	d.token = "somebody-else"
	d.mu.Unlock()
	if c := router.srv.requestsCard(context.Background()); c.Level != "warn" {
		t.Errorf("Home after the roll back: %+v", c)
	}
	in = requestsOf(t, router, "in")
	if in[0]["state"] != "waiting" || !strings.Contains(in[0]["problem"].(string), "rolled back") {
		t.Fatalf("rolled back: %v", in)
	}
	d.rollBack()
	// Approved again, and kept: done, on both.
	router.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", "")
	d.keep()
	if in = requestsOf(t, router, "in"); in[0]["state"] != "done" || in[0]["decided_by"] != "admin1" {
		t.Fatalf("kept: %v", in)
	}
	if out := requestsOf(t, media, "out"); out[0]["state"] != "done" || out[0]["address"] != "127.0.0.1" {
		t.Errorf("media once kept: %v", out)
	}
	if c := router.srv.requestsCard(context.Background()); c.Level != "good" {
		t.Errorf("Home once kept: %+v", c)
	}
	// Put away on the Fleet page, on both; kept for Other panels.
	if code, _ := router.c.do("POST", "/api/fleet/requests/in/"+id+"/close", ""); code != 200 {
		t.Errorf("closing: %d", code)
	}
	if in = requestsOf(t, router, "in"); in[0]["closed"] != true {
		t.Errorf("closed: %v", in)
	}
	if code, _ := media.c.do("POST", "/api/fleet/requests/out/"+id+"/close", ""); code != 200 {
		t.Errorf("closing on media: %d", code)
	}
	// Unpaired once done: done it stays.
	router.c.do("DELETE", "/api/fleet/peers/"+media.fp(), "")
	if in = requestsOf(t, router, "in"); in[0]["state"] != "done" {
		t.Errorf("done, then unpaired: %v", in)
	}
}

// remoteIPv4 is an IPv4 address or nothing: the router's devices are seen by theirs.
func TestARequestComesFromAnIPv4Address(t *testing.T) {
	for addr, want := range map[string]string{"10.0.1.5:443": "10.0.1.5", "[::ffff:10.0.1.6]:443": "10.0.1.6", "[::1]:443": "", "[fe80::1]:443": "", "nonsense": ""} {
		if got := remoteIPv4(&http.Request{RemoteAddr: addr}); got != want {
			t.Errorf("%s: %q", addr, got)
		}
	}
}

// A state the panel asked does not know is not taken.
func TestAStateNotKnownIsNotTaken(t *testing.T) {
	fleetGroup(t)
	d := &fakeDHCP{}
	router := aRouter(t, d, "02:00:00:00:00:0e")
	media := mkTestPanel(t)
	pairPanels(t, media, router)
	_, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"media"}`)
	x, _ := router.st.FleetRequest(context.Background(), "in", got["id"].(string))
	x.State = "granted, and then some"
	router.st.PutFleetRequest(context.Background(), x)
	if out := requestsOf(t, media, "out"); out[0]["state"] != "waiting" {
		t.Errorf("%v", out)
	}
}

func TestARequestIsRefusedWhereItShouldBe(t *testing.T) {
	fleetGroup(t)
	d := &fakeDHCP{model: map[string]any{"local_names": []any{map[string]any{"name": "nas", "address": "10.0.1.5"}}}}
	router := aRouter(t, d, "02:00:00:00:00:0b")
	media := mkTestPanel(t)
	pairPanels(t, media, router)
	ask := func(name string) (int, string) {
		code, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"`+name+`"}`)
		msg := ""
		if e, ok := got["error"].(map[string]any); ok {
			msg = e["message"].(string)
		}
		return code, msg
	}
	if code, msg := ask("nas"); code != 502 || !strings.Contains(msg, "already one this router answers for") {
		t.Errorf("a name taken: %d %s", code, msg)
	}
	if code, _ := ask("-bad-"); code != 400 {
		t.Errorf("a bad name: %d", code)
	}
	if code, _ := media.c.do("POST", "/api/fleet/requests", `{"to":"nobody","kind":"address","name":"x"}`); code != 404 {
		t.Errorf("not paired: %d", code)
	}
	if code, _ := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"port","name":"x"}`); code != 400 {
		t.Errorf("a kind not known: %d", code)
	}
	// Refused: said on both; and the router's Home says nothing waits.
	code, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"media"}`)
	if code != 200 {
		t.Fatalf("%d %v", code, got)
	}
	id := got["id"].(string)
	// A waiting request cannot be put away on the router: it needs an answer.
	if code, _ := router.c.do("POST", "/api/fleet/requests/in/"+id+"/close", ""); code != 409 {
		t.Errorf("closed while it waits: %d", code)
	}
	// Taken by the time it is approved: not made, said.
	d.mu.Lock()
	d.model["local_names"] = append(listOf(d.model, "local_names"), map[string]any{"name": "media", "address": "10.0.1.6"})
	d.mu.Unlock()
	if code, got := router.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", ""); code != 409 ||
		!strings.Contains(got["error"].(map[string]any)["message"].(string), "already one this router answers for") {
		t.Errorf("approved, the name taken since: %d %v", code, got)
	}
	if code, _ := router.c.do("POST", "/api/fleet/requests/in/"+id+"/refuse", ""); code != 200 {
		t.Fatal("refusing")
	}
	if code, _ := router.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", ""); code != 409 {
		t.Errorf("approved once refused: %d", code)
	}
	if out := requestsOf(t, media, "out"); out[0]["state"] != "refused" {
		t.Errorf("media: %v", out)
	}
	if len(d.commits) != 0 {
		t.Errorf("refused, and made: %v", d.commits)
	}
	if c := router.srv.requestsCard(context.Background()); c.Level != "good" || c.List.Empty == "" {
		t.Errorf("Home: %+v", c)
	}
}

func TestOnlyAPanelTheRouterSeesCanAsk(t *testing.T) {
	fleetGroup(t)
	d := &fakeDHCP{}
	router := aRouter(t, d, "") // it has not seen media
	media := mkTestPanel(t)
	pairPanels(t, media, router)
	code, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"media"}`)
	if code != 502 || !strings.Contains(got["error"].(map[string]any)["message"].(string), "does not see") {
		t.Errorf("unseen: %d %v", code, got)
	}
	// Seen, but long ago: no.
	router.st.RecordDevicesSeen(context.Background(), []string{"02:00:00:00:00:0c"}, map[string]string{"02:00:00:00:00:0c": "127.0.0.1"}, nil, nil)
	router.st.DB().Exec(`UPDATE net_device_seen SET last_ts = ?`, time.Now().Add(-time.Hour).Unix())
	if code, _ := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"media"}`); code != 502 {
		t.Errorf("seen an hour ago: %d", code)
	}
	// A panel that is not a router: no.
	withModules(t, router, map[string]bool{"router": false, "dhcp": false})
	router.st.DB().Exec(`UPDATE net_device_seen SET last_ts = ?`, time.Now().Unix())
	code, got = media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"media"}`)
	if code != 502 || !strings.Contains(got["error"].(map[string]any)["message"].(string), "hands out no addresses") {
		t.Errorf("not a router: %d %v", code, got)
	}
}

// A fresh router, its settings never saved: the reservation goes into its defaults.
func TestAFreshRouterTakesTheReservationIntoItsDefaults(t *testing.T) {
	fleetGroup(t)
	d := &fakeDHCP{}
	router := aRouter(t, d, "02:00:00:00:00:0d")
	media := mkTestPanel(t)
	pairPanels(t, media, router)
	_, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"media"}`)
	code, _ := router.c.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/approve", "")
	if code != 200 || len(d.commits) != 1 || d.commits[0]["from"] != "10.0.1.100" || len(listOf(d.commits[0], "static_leases")) != 1 {
		t.Errorf("%d %v", code, d.commits)
	}
	// Another change waiting: not made, said, and it still waits.
	d.rollBack()
	d.hold = "another change waits to be kept"
	requestsOf(t, router, "in")
	code, out := router.c.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/approve", "")
	if code != 409 || !strings.Contains(out["error"].(map[string]any)["message"].(string), "another change waits") {
		t.Errorf("held: %d %v", code, out)
	}
	if in := requestsOf(t, router, "in"); in[0]["state"] != "waiting" || !strings.Contains(in[0]["problem"].(string), "another change") {
		t.Errorf("held, it waits: %v", in)
	}
	// What waits is said on media too.
	if out := requestsOf(t, media, "out"); out[0]["state"] != "waiting" || !strings.Contains(out[0]["problem"].(string), "another change") {
		t.Errorf("media, held: %v", out)
	}
	// Unpaired: what waits ends.
	router.c.do("DELETE", "/api/fleet/peers/"+media.fp(), "")
	if in := requestsOf(t, router, "in"); in[0]["state"] != "refused" || in[0]["problem"] != "No longer paired." {
		t.Errorf("unpaired: %v", in)
	}
}

// Settings that will not do are not made; one made at once is done at once.
func TestAReservationTheSettingsRefuseIsNotMade(t *testing.T) {
	fleetGroup(t)
	d := &fakeDHCP{}
	router := aRouter(t, d, "02:00:00:00:00:0f")
	media := mkTestPanel(t)
	pairPanels(t, media, router)
	_, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"refused-by-render"}`)
	code, out := router.c.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/approve", "")
	if code != 409 || !strings.Contains(out["error"].(map[string]any)["message"].(string), "that name will not do") || len(d.commits) != 0 {
		t.Errorf("%d %v %v", code, out, d.commits)
	}
	router.c.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/refuse", "")
	d.instant = true
	_, got = media.c.do("POST", "/api/fleet/requests", `{"to":"`+router.fp()+`","kind":"address","name":"media"}`)
	if code, out := router.c.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/approve", ""); code != 200 || out["state"] != "done" {
		t.Errorf("made at once: %d %v", code, out)
	}
}
