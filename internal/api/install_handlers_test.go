package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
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

/* The web tier's half of installing a module (1.94.0): the permission,
 * where an uploaded bundle is put, what reaches the broker, and the one
 * "changed" event when a job finishes. */
func TestInstallRoutes(t *testing.T) {
	rb := &recordingBroker{}
	jobState := "running"
	jobID, jobAction, jobApp := "7", "", ""
	spoolSeen := ""
	reg := bserver.NewRegistry()
	upgradeDir := t.TempDir()
	for _, name := range []string{"core.modules.install", "core.modules.remove", "core.modules.job", "core.modules.set",
		"core.router.lan", "core.router.wan-access", "core.profile.state", "core.profile.answer"} {
		name := name
		reg.Add(&bserver.Verb{Name: name, Module: "core", Run: func(_ context.Context, req proto.Request) (any, error) {
			rb.record(name, req.Args)
			switch name {
			case "core.modules.job":
				return map[string]any{"job": map[string]any{"id": jobID, "module": "vpn", "state": jobState,
					"action": jobAction, "app": jobApp}}, nil
			case "core.modules.install":
				var a map[string]any
				json.Unmarshal(req.Args, &a)
				if a["source"] == "bundle" {
					b, _ := os.ReadFile(filepath.Join(upgradeDir, "spool", "bundle.tar.gz"))
					spoolSeen = string(b)
				}
			}
			return map[string]any{"ok": true}, nil
		}})
	}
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
	st.CreateUser(context.Background(), "admin1", "", "admin pass 1", []string{"admin"})
	st.CreateUser(context.Background(), "op", "", "op pass 1", []string{"operator"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	/* The vpn module, its socket somewhere this test can bring up. */
	modRoot := t.TempDir()
	vpnSock := filepath.Join(modRoot, "vpn.sock")
	manifest, err := os.ReadFile("../../etc/module-vpn.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(modRoot, "vpn"), 0o755)
	os.WriteFile(filepath.Join(modRoot, "vpn", "module.json"),
		[]byte(strings.Replace(string(manifest), "/run/panel/mod/vpn.sock", vpnSock, 1)), 0o644)
	mods := modreg.New(hub, log.New(io.Discard, "", 0))
	if probs := mods.Load(modRoot); len(probs) > 0 {
		t.Fatal(probs)
	}
	api := New(Config{Store: st, Hub: hub, Modules: mods, Broker: client,
		UpgradeDir: upgradeDir, Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	c := &panelClient{t: t, h: api.Handler()}

	// An operator may not install.
	c.signIn("op", "op pass 1")
	if code, _ := c.do("POST", "/api/modules/vpn/install", `{"source":"internet"}`); code != 403 {
		t.Errorf("an operator started an install: %d", code)
	}

	c.signIn("admin1", "admin pass 1")
	rb.take()
	if code, _ := c.do("POST", "/api/modules/vpn/install", `{"source":"/etc/passwd"}`); code != 400 {
		t.Errorf("a source other than the internet was passed on: %d", code)
	}
	c.do("POST", "/api/modules/vpn/install", `{"source":"internet"}`)
	calls := rb.take()
	if len(calls) != 1 || calls[0].Args["source"] != "internet" || calls[0].Args["id"] != "vpn" {
		t.Errorf("install reached the broker as %v", calls)
	}

	// A bundle: spooled where the broker looks, then installed from.
	req := httptest.NewRequest("POST", "/api/modules/vpn/bundle", strings.NewReader("BUNDLE BYTES"))
	req.RemoteAddr = "192.168.1.20:5000"
	req.AddCookie(c.cookie)
	req.Header.Set("X-CSRF-Token", c.csrf)
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bundle upload: %d %s", rec.Code, rec.Body.String())
	}
	if spoolSeen != "BUNDLE BYTES" {
		t.Errorf("the broker found %q where the bundle should be", spoolSeen)
	}
	calls = rb.take()
	if len(calls) != 1 || calls[0].Args["source"] != "bundle" {
		t.Errorf("bundle install reached the broker as %v", calls)
	}
	if _, err := os.Stat(filepath.Join(upgradeDir, "spool", "bundle.tar.gz.part")); err == nil {
		t.Error("the partial upload was left behind")
	}

	// Remove passes the typed name and the settings choice.
	c.do("POST", "/api/modules/vpn/remove", `{"confirm":"vpn","purge":true}`)
	calls = rb.take()
	if len(calls) != 1 || calls[0].Args["confirm"] != "vpn" || calls[0].Args["purge"] != true {
		t.Errorf("remove reached the broker as %v", calls)
	}

	// One "changed" event when a job finishes, not one per poll.
	sub, err := hub.Subscribe([]string{"core.modules"})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	c.do("GET", "/api/modules/job", "")
	jobState = "done"
	c.do("GET", "/api/modules/job", "")
	c.do("GET", "/api/modules/job", "")
	n := 0
	for {
		select {
		case <-sub.Events():
			n++
			continue
		case <-time.After(100 * time.Millisecond):
		}
		break
	}
	if n != 1 {
		t.Errorf("%d change events for one finished job", n)
	}

	/* A finished install is announced once its daemon is up (review,
	 * 1.94.0): announced before, every open page reloads its menu and
	 * finds the module "not running". */
	jobID, jobAction, jobState = "8", "install", "done"
	go func() {
		time.Sleep(700 * time.Millisecond)
		l, err := net.Listen("unix", vpnSock)
		if err == nil {
			t.Cleanup(func() { l.Close() })
		}
	}()
	start := time.Now()
	c.do("GET", "/api/modules/job", "")
	if d := time.Since(start); d < 600*time.Millisecond {
		t.Errorf("the finished install was announced after %v, before its daemon was up", d)
	}
	select {
	case <-sub.Events():
	case <-time.After(time.Second):
		t.Error("no change event for the finished install")
	}

	/* An app's job starts and stops no daemon (1.109.0): a removed app
	 * leaves its module's daemon running, and is announced at once. */
	jobID, jobAction, jobApp, jobState = "9", "remove", "jellyfin", "done"
	start = time.Now()
	c.do("GET", "/api/modules/job", "")
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("an app's removal waited %v for its module's daemon to stop", d)
	}
	select {
	case <-sub.Events():
	case <-time.After(time.Second):
		t.Error("no change event for the app's job")
	}
	jobApp = ""

	/* The LAN port's fate reaches the broker when Router is switched off
	 * (1.96.0), and nothing else does. */
	rb.take()
	c.do("POST", "/api/modules/vpn", `{"enabled":false,"lan":"dhcp"}`)
	if calls := rb.take(); len(calls) != 1 || calls[0].Args["lan"] != "dhcp" {
		t.Errorf("the LAN choice reached the broker as %v", calls)
	}
	if code, _ := c.do("POST", "/api/modules/vpn", `{"enabled":false,"lan":"/etc/passwd"}`); code != 400 {
		t.Errorf("a LAN choice that is neither was passed on: %d", code)
	}

	/* The LAN chosen when Router is switched on (1.97.0) reaches the
	 * broker, and only with switching on. */
	rb.take()
	c.do("POST", "/api/modules/vpn", `{"enabled":true,"lan_iface":"eth1","lan_addr":"10.1.2.1"}`)
	if calls := rb.take(); len(calls) != 1 || calls[0].Args["lan_iface"] != "eth1" || calls[0].Args["lan_addr"] != "10.1.2.1" {
		t.Errorf("the LAN chosen reached the broker as %v", calls)
	}
	if code, _ := c.do("POST", "/api/modules/vpn", `{"enabled":false,"lan_iface":"eth1"}`); code != 400 {
		t.Errorf("a LAN port with switching off was passed on: %d", code)
	}
	rb.take()
	c.do("POST", "/api/modules/router/wan-access", `{"keep":false}`)
	if calls := rb.take(); len(calls) != 1 || calls[0].Verb != "core.router.wan-access" || calls[0].Args["keep"] != false {
		t.Errorf("the answer reached the broker as %v", calls)
	}
	if code, _ := c.do("POST", "/api/modules/router/wan-access", `{}`); code != 400 {
		t.Errorf("no answer was passed on: %d", code)
	}
	rb.take()
	c.do("GET", "/api/modules/router/lan-ports", "")
	if calls := rb.take(); len(calls) != 1 || calls[0].Verb != "core.router.lan" {
		t.Errorf("the ports were asked as %v", calls)
	}
	// The profiles page (1.98.0).
	c.do("GET", "/api/profiles", "")
	c.do("POST", "/api/profiles", `{"choice":"later"}`)
	if calls := rb.take(); len(calls) != 2 || calls[0].Verb != "core.profile.state" ||
		calls[1].Verb != "core.profile.answer" || calls[1].Args["choice"] != "later" {
		t.Errorf("the profile calls reached the broker as %v", calls)
	}
	if code, _ := c.do("POST", "/api/profiles", `{"choice":"router"}`); code != 400 {
		t.Errorf("an answer other than later was passed on: %d", code)
	}
}
