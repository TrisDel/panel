package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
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

/* Debian's updates on the Maintenance page (1.129.0): an administrator's,
 * not an operator's; the switch, Install now and the restart reach the
 * broker's verbs, and each is in the audit trail. */
func TestDebiansUpdatesAreAnAdministratorsToSwitchInstallAndRestart(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	reg := bserver.NewRegistry()
	add := func(name string, out map[string]any) {
		reg.Add(&bserver.Verb{Name: name, Module: "core", CoreOnly: true,
			Run: func(_ context.Context, req proto.Request) (any, error) {
				mu.Lock()
				calls = append(calls, name+" "+string(req.Args)+" "+req.Actor.User)
				mu.Unlock()
				return out, nil
			}})
	}
	add("core.os.state", map[string]any{"auto": true, "slot": "03:17", "restart": map[string]any{"needed": true}})
	add("core.os.set", map[string]any{"auto": false})
	add("core.os.install", map[string]any{"ok": true})
	add("core.system.reboot", map[string]any{"ok": true, "in_seconds": 5})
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
	for _, p := range []string{"GET /api/os", "POST /api/os/settings", "POST /api/os/install", "POST /api/os/restart"} {
		m, path, _ := strings.Cut(p, " ")
		if code, _ := op.do(m, path, `{"auto":false}`); code != 403 {
			t.Errorf("an operator: %s %d", p, code)
		}
	}
	c := &panelClient{t: t, h: api.Handler()}
	c.signIn("admin1", "admin pass 1")
	if _, got := c.do("GET", "/api/os", ""); got["slot"] != "03:17" {
		t.Errorf("state: %v", got)
	}
	if code, _ := c.do("POST", "/api/os/settings", `{}`); code != 400 {
		t.Errorf("no auto: %d", code)
	}
	if _, got := c.do("POST", "/api/os/settings", `{"auto":false}`); got["auto"] != false {
		t.Errorf("off: %v", got)
	}
	c.do("POST", "/api/os/install", `{}`)
	if _, got := c.do("POST", "/api/os/restart", `{}`); got["ok"] != true {
		t.Errorf("restart: %v", got)
	}
	mu.Lock()
	want := []string{"core.os.state {} admin1", `core.os.set {"auto":false} admin1`, "core.os.install {} admin1", "core.system.reboot {} admin1"}
	got, _ := json.Marshal(calls)
	mu.Unlock()
	wantJSON, _ := json.Marshal(want)
	if string(got) != string(wantJSON) {
		t.Errorf("the broker was asked %s, want %s", got, wantJSON)
	}
	for action, detail := range map[string]string{
		"core.os.set":        "Debian's updates no longer install by themselves",
		"core.os.install":    "installing Debian's updates now",
		"core.system.reboot": "restarted to finish Debian's updates",
	} {
		es, _ := st.ListAudit(ctx, store.AuditQuery{Action: action, Limit: 5})
		if len(es) != 1 || es[0].Detail != detail || es[0].Actor != "admin1" || es[0].Result != store.ResultOK {
			t.Errorf("%s in the audit trail: %+v", action, es)
		}
	}
}
