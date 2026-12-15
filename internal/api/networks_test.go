package api

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

// The networks (1.198.0): read by who sees the Network page, switched by who may change the firewall.
func TestTheNetworksAreReadAndSwitched(t *testing.T) {
	reg := bserver.NewRegistry()
	var asked []string
	reg.Add(&bserver.Verb{Name: "core.networks.state", Module: "core", Run: func(context.Context, proto.Request) (any, error) {
		return map[string]any{"networks": []any{map[string]any{"id": "isolated", "on": false}}, "lan": "eth1", "unavailable": ""}, nil
	}})
	reg.Add(&bserver.Verb{Name: "core.networks.set", Module: "core", Mutates: true, Run: func(_ context.Context, r proto.Request) (any, error) {
		asked = append(asked, string(r.Args))
		return map[string]any{"ok": true}, nil
	}})
	dir, _ := os.MkdirTemp("", "brk")
	defer os.RemoveAll(dir)
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1, Registry: reg, Auditor: aud,
		Logger: log.New(io.Discard, "", 0), Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	defer srv.Close()
	client := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	defer client.Close()
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	defer st.Close()
	ctx := context.Background()
	st.CreateUser(ctx, "admin1", "", "admin pass 1", []string{"admin"})
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	if _, got := admin.do("GET", "/api/networks", ""); got["lan"] != "eth1" {
		t.Errorf("read: %v", got)
	}
	if code, _ := mom.do("POST", "/api/networks", `{"id":"isolated","on":true}`); code != 403 {
		t.Errorf("the household switched a network: %d", code)
	}
	if _, got := admin.do("POST", "/api/networks", `{"id":"office","on":true}`); got["ok"] != false {
		t.Errorf("no such network: %v", got)
	}
	if _, got := admin.do("POST", "/api/networks", `{"id":"isolated","on":true}`); got["ok"] != true || len(asked) != 1 || asked[0] != `{"id":"isolated","on":true}` {
		t.Errorf("switched: %v %v", got, asked)
	}
}
