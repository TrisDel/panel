package api

import (
	"context"
	"encoding/json"
	"fmt"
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
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* A device kept from a far end (1.157.0; decisions 266, 269-270): an
 * administrator blocks it from a connection's drawer, the name's other
 * addresses join at once and later; the connections say which are
 * blocked, the Firewall page lists each with its device and whose it is;
 * let through again. In the audit trail and on Activity; refused to the
 * household role, and said where this machine routes nobody. */
func TestADeviceIsKeptFromAFarEnd(t *testing.T) {
	routes := true
	reg := bserver.NewRegistry()
	blocks := bserver.NewBlocks(bserver.BlocksConfig{Path: filepath.Join(t.TempDir(), "blocked.json"),
		Available: func() bool { return routes }})
	bserver.RegisterBlockVerbs(reg, blocks)
	// Which names the broker is told addresses for.
	var learnedFor []string
	lv, _ := reg.Lookup("core.block.learn")
	run := lv.Run
	lv.Run = func(ctx context.Context, req proto.Request) (any, error) {
		var a struct {
			Key string `json:"key"`
		}
		json.Unmarshal(req.Args, &a)
		learnedFor = append(learnedFor, a.Key)
		return run(ctx, req)
	}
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

	// The net module: the names' addresses, and one connection.
	var mu sync.Mutex
	youtube := `["142.250.74.110","142.250.74.111"]`
	var asked []string
	root := t.TempDir()
	sock := filepath.Join(dir, "net.sock")
	manifest, err := os.ReadFile("../../etc/module-net.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "net"), 0o755)
	os.WriteFile(filepath.Join(root, "net", "module.json"), []byte(strings.Replace(string(manifest), "/run/panel/mod/net.sock", sock, 1)), 0o644)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/names":
			asked = append(asked, r.URL.RawQuery)
			io.WriteString(w, `{"names":{"www.youtube.com":`+youtube+`,"other.example":["9.9.9.9"]}}`)
		case "/flows":
			io.WriteString(w, `{"flows":[{"id":1,"dir":"out","proto":"tcp","device":"192.168.50.72","mac":"AA:BB:CC:00:00:02","far":"142.250.74.110","far_port":443,"name":"www.youtube.com"},`+
				`{"id":2,"dir":"out","proto":"tcp","device":"192.168.50.73","mac":"aa:bb:cc:00:00:01","far":"142.250.74.110","far_port":443,"name":"www.youtube.com"},`+
				`{"id":3,"dir":"self","proto":"tcp","far":"142.250.74.110","far_port":443,"name":"www.youtube.com"}],"counting":true,"names":"on"}`)
		default:
			http.NotFound(w, r)
		}
	})}
	go hs.Serve(l)
	t.Cleanup(func() { hs.Close() })

	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	st.CreateUser(ctx, "admin1", "Robin", "admin pass 1", []string{"admin"})
	kidP, _ := st.AddPerson(ctx, "Sam", "green", "")
	const phone, tv = "aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02"
	st.SetDeviceOwner(ctx, tv, kidP.ID)
	st.RecordDevicesSeen(ctx, []string{phone, tv}, nil, nil, map[string]string{phone: "sams-iphone", tv: "tv"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	mods := modreg.New(hub, log.New(io.Discard, "", 0))
	api := New(Config{Store: st, Hub: hub, Modules: mods, Broker: client,
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	if probs := mods.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	mods.Recheck()
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")

	block := `{"mac":"AA:BB:CC:00:00:02","key":"name:www.youtube.com","addr":"142.250.74.110"}`
	if code, _ := mom.do("POST", "/api/connections/block", block); code != 403 {
		t.Errorf("the household role blocks: %d", code)
	}
	// Read, since 1.171.0 (decision 304): the Firewall page's list is not hers, the Network page is.
	if code, _ := mom.do("GET", "/api/connections/blocks", ""); code != 200 {
		t.Errorf("the household role cannot read the blocks: %d", code)
	}
	if code, got := admin.do("POST", "/api/connections/block", block); code != 200 || got["ok"] != true {
		t.Fatalf("block: %d %v", code, got)
	}
	// The name's other address joined at once; only the blocked name was asked about.
	if l := blocks.List(); len(l) != 1 || l[0].MAC != tv || strings.Join(l[0].Addrs, " ") != "142.250.74.110 142.250.74.111" || l[0].By != "admin1" {
		t.Errorf("kept: %+v", l)
	}
	mu.Lock()
	if strings.Join(asked, "|") != "name=www.youtube.com" {
		t.Errorf("asked: %v", asked)
	}
	mu.Unlock()
	// A device nobody named, blocked from an address: no name to learn for.
	if code, got := admin.do("POST", "/api/connections/block", `{"mac":"aa:bb:cc:00:00:09","key":"addr:9.9.9.9","addr":"9.9.9.9"}`); code != 200 || got["ok"] != true {
		t.Fatalf("block an address: %d %v", code, got)
	}
	// And later, on the tick: the blocked names only, and only theirs passed on.
	mu.Lock()
	youtube = `["142.250.74.112"]`
	asked = nil
	mu.Unlock()
	learnedFor = nil
	api.learnBlocks(ctx, "")
	mu.Lock()
	if strings.Join(asked, "|") != "name=www.youtube.com" || strings.Join(learnedFor, "|") != "name:www.youtube.com" {
		t.Errorf("on the tick, asked %v, passed on %v", asked, learnedFor)
	}
	mu.Unlock()
	if l := blocks.List(); len(l[0].Addrs) != 3 {
		t.Errorf("learned: %+v", l)
	}
	// Learning for a name nobody blocked asks nothing.
	mu.Lock()
	asked = nil
	mu.Unlock()
	api.learnBlocks(ctx, "name:other.example")
	mu.Lock()
	if len(asked) != 0 {
		t.Errorf("asked for nothing blocked: %v", asked)
	}
	mu.Unlock()
	// The connections say which: this device to this name, not the other device, not the panel.
	code, got := admin.do("GET", "/api/connections", "")
	conns, _ := got["connections"].([]any)
	if code != 200 || len(conns) != 3 || got["can_block"] != true {
		t.Fatalf("connections: %d %v", code, got)
	}
	var marks []string
	for _, c := range conns {
		marks = append(marks, fmt.Sprint(c.(map[string]any)["blocked"]))
	}
	if strings.Join(marks, " ") != "true <nil> <nil>" {
		t.Errorf("blocked: %v", marks)
	}
	// The Firewall page's list.
	st.SetFarName(ctx, "name:www.youtube.com", "YouTube", "", "admin1", time.Now())
	code, got = admin.do("GET", "/api/connections/blocks", "")
	list, _ := got["blocked"].([]any)
	if code != 200 || got["available"] != true || len(list) != 2 {
		t.Fatalf("blocks: %d %v", code, got)
	}
	if o := list[1].(map[string]any); o["device"] != "aa:bb:cc:00:00:09" || o["what"] != "9.9.9.9" {
		t.Errorf("a device with no name: %v", o)
	}
	b := list[0].(map[string]any)
	if b["device"] != "tv" || b["person"] != "Sam" || b["what"] != "www.youtube.com" || b["given"] != "YouTube" ||
		b["addrs"] != float64(3) || b["by"] != "admin1" || b["key"] != "name:www.youtube.com" || b["mac"] != tv {
		t.Errorf("listed: %v", b)
	}
	// Let through.
	if code, got := admin.do("POST", "/api/connections/block", `{"mac":"aa:bb:cc:00:00:02","key":"name:www.youtube.com","undo":true}`); code != 200 || got["ok"] != true || len(blocks.List()) != 1 {
		t.Errorf("let through: %d %v %v", code, got, blocks.List())
	}
	// Again: nothing to let through, and nothing said on Activity.
	admin.do("POST", "/api/connections/block", `{"mac":"aa:bb:cc:00:00:02","key":"name:www.youtube.com","undo":true}`)
	// Problems, said.
	if _, got := admin.do("POST", "/api/connections/block", `{"mac":"aa:bb:cc:00:00:02","key":"youtube","addr":"1.1.1.1"}`); got["ok"] != false || got["problem"] == "" || got["problem"] == nil {
		t.Errorf("a bad key: %v", got)
	}
	routes = false
	if _, got := admin.do("POST", "/api/connections/block", block); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "router") {
		t.Errorf("not a router: %v", got)
	}
	if _, got := admin.do("GET", "/api/connections", ""); got["can_block"] != false {
		t.Errorf("can block off a router: %v", got["can_block"])
	}
	routes = true
	es, _ := st.ListAudit(ctx, store.AuditQuery{Limit: 50})
	var trail []string
	for _, e := range es {
		if strings.HasPrefix(e.Action, "core.connections.") {
			trail = append(trail, e.Action+" "+e.Target+" "+e.Actor+" "+string(e.Result)+" "+e.Detail)
		}
	}
	want := []string{
		"core.connections.block aa:bb:cc:00:00:02 admin1 error name:www.youtube.com: only a router can block a device's connections: this machine routes nobody's traffic",
		"core.connections.block aa:bb:cc:00:00:02 admin1 error youtube: key: not a far end",
		"core.connections.unblock aa:bb:cc:00:00:02 admin1 ok name:www.youtube.com",
		"core.connections.unblock aa:bb:cc:00:00:02 admin1 ok name:www.youtube.com",
		"core.connections.block aa:bb:cc:00:00:09 admin1 ok addr:9.9.9.9",
		"core.connections.block aa:bb:cc:00:00:02 admin1 ok name:www.youtube.com",
	}
	if strings.Join(trail, "\n") != strings.Join(want, "\n") {
		t.Errorf("the trail:\n%s", strings.Join(trail, "\n"))
	}
	ms, _ := st.ListMoments(ctx, 10)
	var said []string
	for _, m := range ms {
		said = append(said, m.Text+" / "+m.Detail+" / "+m.Link)
	}
	if strings.Join(said, "\n") != "Let tv through to www.youtube.com again / by Robin / m/net\nBlocked 9.9.9.9 for aa:bb:cc:00:00:09 / by Robin / m/net\nBlocked www.youtube.com for tv / by Robin / m/net\nadmin1 signed in / from 192.168.1.20 / audit/2\nmom signed in / from 192.168.1.20 / audit/1" {
		t.Errorf("Activity:\n%s", strings.Join(said, "\n"))
	}
}

// A refusal said as its message; anything else whole.
func TestABrokerProblemIsSaidPlainly(t *testing.T) {
	if got := brokerProblem(proto.Errorf(proto.CodeBadArgs, "key: not a far end")); got != "key: not a far end" {
		t.Errorf("%q", got)
	}
	if got := brokerProblem(proto.Errorf(proto.CodeUnavail, "broker unreachable")); got != proto.CodeUnavail+": broker unreachable" {
		t.Errorf("%q", got)
	}
	if got := brokerProblem(fmt.Errorf("plain")); got != "plain" {
		t.Errorf("%q", got)
	}
}
