package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* The install page's endpoints (1.139.0, decisions 198-200): an
 * administrator's alone; the state as the broker says it; the disk and the
 * typed confirmation passed on as typed; each install and the restart
 * after it in the audit trail, an install begun on Activity. */
func TestInstallingThisMachineFromThePage(t *testing.T) {
	reg := bserver.NewRegistry()
	var asked []string
	reg.Add(&bserver.Verb{Name: "core.machine.state", Module: "core", CoreOnly: true, Summary: "stand-in",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"live": true, "marked": true, "disks": []any{map[string]any{"name": "nvme0n1", "confirm": "Samsung SSD 980"}}}, nil
		}})
	reg.Add(&bserver.Verb{Name: "core.machine.install", Module: "core", CoreOnly: true, Mutates: true, Summary: "stand-in",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			asked = append(asked, string(req.Args))
			var a struct{ Confirm string }
			json.Unmarshal(req.Args, &a)
			if a.Confirm != "Samsung SSD 980" {
				return map[string]any{"ok": false, "problem": "type Samsung SSD 980 to confirm the disk; nothing was done"}, nil
			}
			return map[string]any{"ok": true, "job": map[string]any{"module": "machine", "state": "running"}}, nil
		}})
	reg.Add(&bserver.Verb{Name: "core.system.reboot", Module: "core", CoreOnly: true, Mutates: true, Summary: "stand-in",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			asked = append(asked, "reboot")
			return map[string]any{"ok": true, "in_seconds": 5}, nil
		}})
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
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "admin1", "Robin", "admin pass 1", []string{"admin"})
	st.CreateUser(ctx, "anna", "Anna", "household pass 1", []string{"household"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	anna := &panelClient{t: t, h: api.Handler()}
	anna.signIn("anna", "household pass 1")

	for _, c := range []struct{ m, p, b string }{{"GET", "/api/machine", ""}, {"POST", "/api/machine/install", `{"disk":"nvme0n1","confirm":"Samsung SSD 980"}`},
		{"POST", "/api/machine/restart", "{}"}} {
		if code, _ := anna.do(c.m, c.p, c.b); code != 403 {
			t.Errorf("a household member: %s %s: %d", c.m, c.p, code)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("the broker was asked for her: %v", asked)
	}
	if _, got := admin.do("GET", "/api/machine", ""); got["live"] != true || len(got["disks"].([]any)) != 1 {
		t.Errorf("the state: %v", got)
	}
	if _, got := admin.do("POST", "/api/machine/install", `{"disk":"nvme0n1","confirm":"Samsung"}`); got["ok"] != false ||
		!strings.Contains(got["problem"].(string), "type Samsung SSD 980") {
		t.Errorf("a wrong confirmation: %v", got)
	}
	if _, got := admin.do("POST", "/api/machine/install", `{"disk":"nvme0n1","confirm":"Samsung SSD 980"}`); got["ok"] != true {
		t.Errorf("the install: %v", got)
	}
	if _, got := admin.do("POST", "/api/machine/restart", "{}"); got["ok"] != true {
		t.Errorf("the restart: %v", got)
	}
	if strings.Join(asked, " | ") != `{"confirm":"Samsung","disk":"nvme0n1"} | {"confirm":"Samsung SSD 980","disk":"nvme0n1"} | reboot` {
		t.Errorf("the broker was asked: %v", asked)
	}
	es, _ := st.ListAudit(ctx, store.AuditQuery{Action: "core.machine.install", Limit: 10})
	if len(es) != 2 || es[0].Result != store.ResultOK || es[1].Result != store.ResultError || es[0].Target != "nvme0n1" || es[0].Actor != "admin1" {
		t.Errorf("the audit trail: %+v", es)
	}
	if es, _ := st.ListAudit(ctx, store.AuditQuery{Action: "core.system.reboot", Limit: 10}); len(es) != 1 || es[0].Result != store.ResultOK {
		t.Errorf("the restart's audit: %+v", es)
	}
	ms, _ := st.ListMoments(ctx, 20)
	found := false
	for _, m := range ms {
		found = found || m.Text == "This machine is being installed onto /dev/nvme0n1"
	}
	if !found {
		t.Errorf("not on Activity: %+v", ms)
	}
}
