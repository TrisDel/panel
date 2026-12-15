package api

import (
	"context"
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

/* Forgetting a device that is gone (1.224.0): everything the panel and
 * the broker keep of it goes, its data use stays, one online now is
 * refused, and a broker part that fails stops it before the store forgets. */

type forgetBench struct {
	admin *panelClient
	st    *store.Store
	mu    sync.Mutex
	calls []string
	freed string // core.dhcp.unreserve's problem, "" for none
}

func newForgetBench(t *testing.T, mac string) *forgetBench {
	b := &forgetBench{}
	reg := bserver.NewRegistry()
	verb := func(name string, out map[string]any) {
		reg.Add(&bserver.Verb{Name: name, Module: "core", Mutates: !strings.HasSuffix(name, ".state"),
			Run: func(ctx context.Context, req proto.Request) (any, error) {
				b.mu.Lock()
				defer b.mu.Unlock()
				if !strings.HasSuffix(name, ".state") {
					b.calls = append(b.calls, name+" "+string(req.Args))
				}
				if name == "core.dhcp.unreserve" && b.freed != "" {
					return map[string]any{"ok": false, "problem": b.freed}, nil
				}
				return out, nil
			}})
	}
	ok := map[string]any{"ok": true}
	verb("core.pause.state", map[string]any{"paused": []map[string]any{{"mac": mac}}})
	verb("core.pause.clear", ok)
	verb("core.offline.state", map[string]any{"offline": []map[string]any{{"mac": mac}}, "allow": []map[string]any{{"mac": mac, "to": "192.168.10.20"}, {"mac": "aa:bb:cc:00:00:99", "to": "192.168.10.21"}}})
	verb("core.offline.set", ok)
	verb("core.networks.allow", ok)
	verb("core.adblock.state", map[string]any{"exempt": []map[string]any{}})
	verb("core.adblock.set", ok)
	verb("core.shaping.state", map[string]any{"devices": map[string]any{mac: map[string]any{"level": "high"}}})
	verb("core.shaping.priority", ok)
	verb("core.dhcp.unreserve", map[string]any{"ok": true, "freed": true})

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
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	b.st, _ = store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { b.st.Close() })
	ctx := context.Background()
	b.st.CreateUser(ctx, "admin1", "", "admin pass 1", []string{"admin"})
	api := New(Config{Store: b.st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	b.admin = &panelClient{t: t, h: api.Handler()}
	b.admin.signIn("admin1", "admin pass 1")
	return b
}

func TestForgetADeviceThatIsGone(t *testing.T) {
	ps := "5c:84:3c:1a:22:0f"
	b := newForgetBench(t, ps)
	ctx := context.Background()
	now := time.Now()
	kees, _ := b.st.AddPerson(ctx, "Kees", "", "")
	b.st.SetDeviceOwner(ctx, ps, kees.ID)
	b.st.SetDeviceLabel(ctx, ps, "PlayStation", "console", "admin1", now)
	b.st.SetDevicePlaces(ctx, []string{ps}, "isolated", "admin1", now)

	_, got := b.admin.do("POST", "/api/device-forget", `{"mac":"5C:84:3C:1A:22:0F"}`)
	if got["ok"] != true || got["forgotten"] != true {
		t.Fatalf("forget: %v", got)
	}
	want := []string{
		`core.pause.clear {"mac":"` + ps + `"}`,
		`core.offline.set {"mac":"` + ps + `","off":false}`,
		`core.networks.allow {"mac":"` + ps + `","on":false,"to":"192.168.10.20"}`,
		`core.shaping.priority {"level":"normal","mac":"` + ps + `"}`,
		`core.dhcp.unreserve {"mac":"` + ps + `"}`,
	}
	if strings.Join(b.calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("broker:\n%s\nwant:\n%s", strings.Join(b.calls, "\n"), strings.Join(want, "\n"))
	}
	owners, _ := b.st.DeviceOwners(ctx)
	labels, _ := b.st.DeviceLabels(ctx)
	places, _ := b.st.DevicePlaces(ctx)
	if _, ok := owners[ps]; ok {
		t.Error("its owner stayed")
	}
	if _, ok := labels[ps]; ok {
		t.Error("its name stayed")
	}
	if _, ok := places[ps]; ok {
		t.Error("its place stayed")
	}
	// Nothing left: said, not refused.
	if _, got := b.admin.do("POST", "/api/device-forget", `{"mac":"`+ps+`"}`); got["ok"] != true || got["forgotten"] != false {
		t.Errorf("again: %v", got)
	}
	if _, got := b.admin.do("POST", "/api/device-forget", `{"mac":"nope"}`); got["ok"] != false {
		t.Errorf("a bad address: %v", got)
	}
}

func TestForgetRefusesADeviceOnlineAndStopsOnAFailure(t *testing.T) {
	tv := "aa:bb:cc:00:00:01"
	b := newForgetBench(t, tv)
	ctx := context.Background()
	b.st.SetDeviceLabel(ctx, tv, "Living room TV", "tv", "admin1", time.Now())
	b.st.RecordDevicesSeen(ctx, []string{tv}, nil, nil, nil)
	if _, got := b.admin.do("POST", "/api/device-forget", `{"mac":"`+tv+`"}`); got["ok"] != false || !strings.Contains(got["problem"].(string), "online") {
		t.Errorf("online: %v", got)
	}
	if len(b.calls) != 0 {
		t.Errorf("the broker was asked: %v", b.calls)
	}

	other := "aa:bb:cc:00:00:02"
	b.st.SetDeviceLabel(ctx, other, "Old phone", "phone", "admin1", time.Now())
	b.freed = "a DHCP or DNS change is waiting to be confirmed"
	_, got := b.admin.do("POST", "/api/device-forget", `{"mac":"`+other+`"}`)
	if got["ok"] != false || !strings.Contains(got["problem"].(string), "reserved address could not be freed") {
		t.Errorf("a failure: %v", got)
	}
	if labels, _ := b.st.DeviceLabels(ctx); labels[other].Name != "Old phone" {
		t.Error("forgotten in the store though the broker failed")
	}
}
