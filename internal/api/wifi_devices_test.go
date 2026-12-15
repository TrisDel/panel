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

	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* Which Wi-Fi each device is on (1.196.0): an access point's device with
 * its network and band, this panel's own Wi-Fi's, the stronger of two
 * when a device is heard on both; nothing from a module that is off; and
 * to whoever may read the Network page's devices (the household role
 * too, as /api/net-devices): no password is in it. */
func TestTheNetworkPageIsToldWhichWiFiEachDeviceIsOn(t *testing.T) {
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	root := t.TempDir()
	mods := map[string]*fakeModule{}
	for _, id := range []string{"ap", "wifi"} {
		m := &fakeModule{bodies: map[string]string{}}
		sock := filepath.Join(root, id+".sock")
		manifest, err := os.ReadFile("../../etc/module-" + id + ".json")
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(root, id), 0o755)
		os.WriteFile(filepath.Join(root, id, "module.json"), []byte(strings.Replace(string(manifest), "/run/panel/mod/"+id+".sock", sock, 1)), 0o644)
		m.serve(t, sock)
		mods[id] = m
	}
	reg := modreg.New(hub, log.New(io.Discard, "", 0))
	if probs := reg.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	reg.Recheck()
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "admin1", "", "admin pass 1", []string{"admin"})
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	api := New(Config{Store: st, Hub: hub, Modules: reg, Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	c := &panelClient{t: t, h: api.Handler()}
	c.signIn("admin1", "admin pass 1")

	mods["ap"].set("/overview", map[string]any{"aps": []any{
		map[string]any{"name": "Hallway", "online": true,
			"radios": []any{map[string]any{"name": "wifi1", "ssid": "Home", "band": "2.4"}, map[string]any{"name": "wifi2", "ssid": "Home-5", "band": "5"}},
			"stations": []any{map[string]any{"mac": "aa:bb:cc:00:00:01", "radio": "wifi2", "signal_dbm": -58, "connected_sec": 60},
				map[string]any{"mac": "aa:bb:cc:00:00:03", "radio": "wifi1", "signal_dbm": -80, "connected_sec": 5}}}}})
	mods["wifi"].set("/overview", map[string]any{"settings": map[string]any{"ssid": "Attic", "band": "5"},
		"stations": []any{map[string]any{"mac": "AA:BB:CC:00:00:02", "signal_dbm": -50, "connected_sec": 9},
			map[string]any{"mac": "aa:bb:cc:00:00:03", "signal_dbm": -60, "connected_sec": 1}}})

	// Both off, as they arrive: nothing.
	if _, got := c.do("GET", "/api/wifi-devices", ""); len(got["devices"].(map[string]any)) != 0 {
		t.Errorf("modules off: %v", got)
	}
	reg.SetStates([]modreg.State{{ID: "ap", Enabled: true}, {ID: "wifi", Enabled: true}})
	_, got := c.do("GET", "/api/wifi-devices", "")
	d := got["devices"].(map[string]any)
	one, _ := d["aa:bb:cc:00:00:01"].(map[string]any)
	if one == nil || one["via"] != "Hallway" || one["network"] != "Home-5" || one["band"] != "5" || one["signal_dbm"] != float64(-58) {
		t.Errorf("on the access point: %v", d)
	}
	two, _ := d["aa:bb:cc:00:00:02"].(map[string]any)
	if two == nil || two["own"] != true || two["network"] != "Attic" || two["via"] != nil {
		t.Errorf("on this panel's Wi-Fi: %v", d)
	}
	if three, _ := d["aa:bb:cc:00:00:03"].(map[string]any); three == nil || three["own"] != true || three["signal_dbm"] != float64(-60) {
		t.Errorf("heard on both, the stronger: %v", d["aa:bb:cc:00:00:03"])
	}
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	if code, got := mom.do("GET", "/api/wifi-devices", ""); code != 200 || strings.Contains(strings.ToLower(jsonOf(got)), "pass") {
		t.Errorf("household: %d %v", code, got)
	}
}

func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }
