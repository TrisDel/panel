package api

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* The household page shows the Wi-Fi to join (1.145.0, decision 219): its
 * name, password and join code, to everybody -- and nothing while the
 * module is off or the panel has not set the Wi-Fi up. */
func TestTheHouseholdIsShownTheWiFi(t *testing.T) {
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	root := t.TempDir()
	wifi := &fakeModule{bodies: map[string]string{}}
	sock := filepath.Join(root, "wifi.sock")
	manifest, err := os.ReadFile("../../etc/module-wifi.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "wifi"), 0o755)
	os.WriteFile(filepath.Join(root, "wifi", "module.json"), []byte(strings.Replace(string(manifest), "/run/panel/mod/wifi.sock", sock, 1)), 0o644)
	wifi.serve(t, sock)
	reg := modreg.New(hub, log.New(io.Discard, "", 0))
	if probs := reg.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	reg.Recheck()
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	api := New(Config{Store: st, Hub: hub, Modules: reg, Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")

	set := map[string]any{"settings": map[string]any{"ssid": "Home", "passphrase": "correct horse"},
		"running": true, "join_code": []string{"101", "010", "101"}}
	wifi.set("/overview", set)
	_, page := mom.do("GET", "/api/household", "")
	if page["wifi"] != nil {
		t.Errorf("the module is off (it is by default), and the Wi-Fi is shown: %v", page["wifi"])
	}

	reg.SetStates([]modreg.State{{ID: "wifi", Enabled: true}})
	_, page = mom.do("GET", "/api/household", "")
	w, _ := page["wifi"].(map[string]any)
	if w == nil || w["name"] != "Home" || w["password"] != "correct horse" || w["on"] != true {
		t.Fatalf("the Wi-Fi on the household page: %v", page["wifi"])
	}
	if code, _ := w["join_code"].([]any); len(code) != 3 || code[0] != "101" {
		t.Errorf("the join code: %v", w["join_code"])
	}

	set["running"] = false
	wifi.set("/overview", set)
	if _, page = mom.do("GET", "/api/household", ""); page["wifi"].(map[string]any)["on"] != false {
		t.Errorf("hostapd not running, and the Wi-Fi said on: %v", page["wifi"])
	}

	wifi.set("/overview", map[string]any{"settings": nil, "running": false})
	_, page = mom.do("GET", "/api/household", "")
	if page["wifi"] != nil {
		t.Errorf("not set up by the panel, and shown: %v", page["wifi"])
	}
	wifi.set("/overview", map[string]any{"settings": map[string]any{"ssid": ""}})
	_, page = mom.do("GET", "/api/household", "")
	if page["wifi"] != nil {
		t.Errorf("no name, and shown: %v", page["wifi"])
	}
}
