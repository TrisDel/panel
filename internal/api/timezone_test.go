package api

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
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

/* The house's clock (1.195.0): said to whoever reads the schedules, set
 * by an administrator through the broker -- audited, the panel restarted
 * after the answer -- and not by an operator, nor a zone's shape refused. */
func TestTheTimeZoneIsSaidAndSet(t *testing.T) {
	root := t.TempDir()
	cur := filepath.Join(root, "zone")
	os.WriteFile(cur, []byte("UTC"), 0o644)
	shell := filepath.Join(root, "sh")
	os.WriteFile(shell, []byte("#!/bin/sh\nprintf %s \"$4\" > "+cur+"\n"), 0o755)
	reg := bserver.NewRegistry()
	bserver.RegisterTimezoneVerbs(reg, bserver.TimezoneConfig{Shell: shell,
		Current: func() string { b, _ := os.ReadFile(cur); return string(b) }})
	var restarts atomic.Int32
	reg.Add(&bserver.Verb{Name: "core.upgrade.restart", Module: "core", Mutates: true,
		Run: func(context.Context, proto.Request) (any, error) {
			restarts.Add(1)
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
	client := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	defer client.Close()
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	defer st.Close()
	ctx := context.Background()
	st.CreateUser(ctx, "admin1", "", "admin pass 1", []string{"admin"})
	st.CreateUser(ctx, "op", "", "operator pass 1", []string{"operator"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		UpgradeDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	op := &panelClient{t: t, h: api.Handler()}
	op.signIn("op", "operator pass 1")
	if code, _ := op.do("POST", "/api/timezone", `{"zone":"Europe/Amsterdam"}`); code != 403 {
		t.Errorf("an operator set the time zone: %d", code)
	}
	c := &panelClient{t: t, h: api.Handler()}
	c.signIn("admin1", "admin pass 1")
	if code, got := c.do("GET", "/api/timezone", ""); code != 200 || got["zone"] == nil || got["now"] == nil {
		t.Errorf("read: %d %v", code, got)
	}
	if _, got := c.do("POST", "/api/timezone", `{"zone":"../../etc/shadow"}`); got["ok"] != false {
		t.Errorf("a path as a zone: %v", got)
	}
	_, got := c.do("POST", "/api/timezone", `{"zone":" Europe/Amsterdam "}`)
	if got["ok"] != true || got["zone"] != "Europe/Amsterdam" || got["was"] != "UTC" || got["restarting"] != true {
		t.Fatalf("set: %v", got)
	}
	deadline := time.Now().Add(3 * time.Second)
	for restarts.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if restarts.Load() != 1 {
		t.Errorf("restarted %d times", restarts.Load())
	}
	es, _ := st.ListAudit(ctx, store.AuditQuery{Action: "core.timezone.set", Limit: 5})
	if len(es) == 0 || es[0].Target != "Europe/Amsterdam" || es[0].Detail != "was UTC" || es[0].Result != store.ResultOK {
		t.Errorf("the audit trail: %+v", es)
	}
	restarts.Store(0)
	if _, got := c.do("POST", "/api/timezone", `{"zone":"Europe/Amsterdam"}`); got["ok"] != false {
		t.Errorf("the same again: %v", got)
	}
	time.Sleep(700 * time.Millisecond)
	if restarts.Load() != 0 {
		t.Error("restarted for a zone not set")
	}
}
