package api

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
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

/* The device's name (1.121.0): an administrator's to change; set by the
 * broker, written in the audit trail with what it was, and the panel
 * restarted after the answer -- not by an operator, and not for a name
 * refused. */
func TestTheDevicesNameIsChangedAndThePanelRestarts(t *testing.T) {
	root := t.TempDir()
	cur := filepath.Join(root, "name")
	os.WriteFile(cur, []byte("raspberrypi"), 0o644)
	shell := filepath.Join(root, "sh")
	os.WriteFile(shell, []byte("#!/bin/sh\nprintf %s \"$4\" > "+cur+"\n"), 0o755)
	reg := bserver.NewRegistry()
	bserver.RegisterHostnameVerbs(reg, bserver.HostnameConfig{Shell: shell, Systemctl: "true",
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
	if code, _ := op.do("POST", "/api/hostname", `{"name":"nas-2"}`); code != 403 {
		t.Errorf("an operator renamed the device: %d", code)
	}
	c := &panelClient{t: t, h: api.Handler()}
	c.signIn("admin1", "admin pass 1")
	if _, got := c.do("POST", "/api/hostname", `{"name":"Not A Name"}`); got["ok"] != false || !strings.Contains(got["problem"].(string), "lower-case") {
		t.Errorf("a bad name: %v", got)
	}
	_, got := c.do("POST", "/api/hostname", `{"name":" Nas-2 "}`)
	if got["ok"] != true || got["name"] != "nas-2" || got["was"] != "raspberrypi" || got["restarting"] != true {
		t.Fatalf("renamed: %v", got)
	}
	deadline := time.Now().Add(3 * time.Second)
	for restarts.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if restarts.Load() != 1 {
		t.Errorf("restarted %d times", restarts.Load())
	}
	es, _ := st.ListAudit(ctx, store.AuditQuery{Action: "core.hostname.set", Limit: 5})
	if len(es) == 0 || es[0].Target != "nas-2" || es[0].Detail != "was raspberrypi" || es[0].Result != store.ResultOK {
		t.Errorf("the audit trail: %+v", es)
	}
	if b, _ := os.ReadFile(cur); string(b) != "nas-2" {
		t.Errorf("the name is %q", b)
	}
	// Nothing restarted for one refused.
	restarts.Store(0)
	c.do("POST", "/api/hostname", `{"name":"nas-2"}`)
	time.Sleep(700 * time.Millisecond)
	if restarts.Load() != 0 {
		t.Error("restarted for a rename that did not happen")
	}
}
