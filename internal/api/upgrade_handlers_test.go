package api

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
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

/* Installing a release takes longer than a call's usual limit on a Pi
 * (1.109.1): the page waits for it, and it reaches the broker once. Here
 * the client's limit is 200ms and the install 600ms. */
func TestAnInstallOutlastingTheUsualLimitIsWaitedFor(t *testing.T) {
	var mu sync.Mutex
	applied := 0
	reg := bserver.NewRegistry()
	reg.Add(&bserver.Verb{Name: "core.upgrade.apply", Module: "core", Mutates: true,
		Run: func(context.Context, proto.Request) (any, error) {
			mu.Lock()
			applied++
			mu.Unlock()
			time.Sleep(600 * time.Millisecond)
			return map[string]any{"ok": true}, nil
		}})
	dir, _ := os.MkdirTemp("", "brk")
	defer os.RemoveAll(dir)
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	defer srv.Close()
	client := broker.NewClient(filepath.Join(dir, "b.sock"), 200*time.Millisecond)
	defer client.Close()
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	defer st.Close()
	st.CreateUser(context.Background(), "admin1", "", "admin pass 1", []string{"admin"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		UpgradeDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	c := &panelClient{t: t, h: api.Handler()}
	c.signIn("admin1", "admin pass 1")
	code, body := c.do("POST", "/api/upgrade/apply", `{"version":"1.109.1"}`)
	if code != 200 || body["ok"] != true {
		t.Errorf("apply: %d %s", code, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if applied != 1 {
		t.Errorf("applied %d times", applied)
	}
}
