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
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* Sharing the line (1.149.0, decision 228): seen by whoever sees the
 * Network page, changed by whoever may change a device's internet --
 * administrators. A household account may neither. */
func TestWhoMaySeeAndChangeSharingTheLine(t *testing.T) {
	reg := bserver.NewRegistry()
	dir, _ := os.MkdirTemp("", "brk")
	t.Cleanup(func() { os.RemoveAll(dir) })
	// No tools here: "true" stands in for ip, tc and nft.
	sh := bserver.NewShaping(bserver.ShapingConfig{StateDir: t.TempDir(), NftPath: "true", IPPath: "true", TcPath: "true",
		Available: func() bool { return true }, Wan: func(context.Context) string { return "eth0" },
		Lan: func() string { return "wlan0" }, Logger: log.New(io.Discard, "", 0)})
	bserver.RegisterShapingVerbs(reg, sh)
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
	st.CreateUser(ctx, "admin1", "Robin", "admin pass 1", []string{"admin"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")

	// Seen since 1.171.0 (decision 304); changed only by who may.
	if code, _ := mom.do("GET", "/api/shaping", ""); code != 200 {
		t.Errorf("a household account cannot see the sharing: %d", code)
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/shaping", `{"enabled":true}`},
		{"POST", "/api/shaping/measure", `{}`},
		{"POST", "/api/device-priority", `{"mac":"aa:bb:cc:dd:ee:01","level":"high"}`},
	} {
		if code, _ := mom.do(c.method, c.path, c.body); code != 403 {
			t.Errorf("a household account %s %s: %d", c.method, c.path, code)
		}
	}
	if code, got := admin.do("POST", "/api/shaping", `{"down_kbit":100000,"up_kbit":20000,"enabled":true}`); code != 200 || got["ok"] != true {
		t.Fatalf("switched on: %d %v", code, got)
	}
	if code, got := admin.do("POST", "/api/device-priority", `{"mac":"AA:BB:CC:DD:EE:01","level":"high"}`); code != 200 || got["ok"] != true {
		t.Fatalf("a priority: %d %v", code, got)
	}
	if code, got := admin.do("POST", "/api/device-priority", `{"mac":"nonsense","level":"high"}`); code == 200 && got["ok"] == true {
		t.Errorf("a bad address taken: %v", got)
	}
	code, got := admin.do("GET", "/api/shaping", "")
	if code != 200 || got["enabled"] != true || got["down_kbit"] != float64(100000) {
		t.Fatalf("the state: %d %v", code, got)
	}
	if d, _ := got["devices"].(map[string]any)["aa:bb:cc:dd:ee:01"].(map[string]any); d == nil || d["level"] != "high" || d["by"] != "admin1" {
		t.Errorf("the device: %v", got["devices"])
	}
}
