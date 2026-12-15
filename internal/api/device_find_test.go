package api

import (
	"context"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* Devices named and found (1.197.0): a name and a kind given, used where
 * the panel names devices itself; a phone found by opening the code's
 * link, and a plug by asking for an address while the page listens; for
 * who may name devices, and the link answering only once. */
func TestDevicesAreNamedAndFound(t *testing.T) {
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	root := t.TempDir()
	netmod := &fakeModule{bodies: map[string]string{}}
	sock := filepath.Join(root, "net.sock")
	manifest, err := os.ReadFile("../../etc/module-net.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "net"), 0o755)
	os.WriteFile(filepath.Join(root, "net", "module.json"), []byte(strings.Replace(string(manifest), "/run/panel/mod/net.sock", sock, 1)), 0o644)
	netmod.serve(t, sock)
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
	h := api.Handler()
	admin := &panelClient{t: t, h: h}
	admin.signIn("admin1", "admin pass 1")
	mom := &panelClient{t: t, h: h}
	mom.signIn("mom", "household pass 1")

	netmod.set("/pulse", map[string]any{"devices": []any{
		map[string]any{"mac": "aa:bb:cc:00:00:01", "name": "iPhone", "addresses": []any{map[string]any{"addr": "192.168.1.34"}},
			"device": map[string]any{"kind": "iPhone or iPad", "maker": "Apple"}},
		map[string]any{"mac": "aa:bb:cc:00:00:02", "name": "iPhone", "addresses": []any{map[string]any{"addr": "192.168.1.35"}}}}})
	st.RecordDevicesSeen(ctx, []string{"aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02"}, nil, nil, nil)

	// Named: only by who may give devices away; read by the household too.
	if code, _ := mom.do("POST", "/api/device-label", `{"mac":"aa:bb:cc:00:00:01","name":"X"}`); code != 403 {
		t.Errorf("the household named a device: %d", code)
	}
	if _, got := admin.do("POST", "/api/device-label", `{"mac":"AA:BB:CC:00:00:01","name":"Anna's iPhone","kind":"phone"}`); got["ok"] != true {
		t.Fatalf("named: %v", got)
	}
	if _, got := admin.do("POST", "/api/device-label", `{"mac":"aa:bb:cc:00:00:02","kind":"spaceship"}`); got["ok"] != false {
		t.Errorf("an unknown kind: %v", got)
	}
	_, got := mom.do("GET", "/api/device-labels", "")
	if l := got["labels"].(map[string]any)["aa:bb:cc:00:00:01"].(map[string]any); l["name"] != "Anna's iPhone" || l["kind"] != "phone" {
		t.Errorf("labels: %v", got)
	}
	if ks, _ := got["kinds"].([]any); len(ks) < 10 {
		t.Errorf("kinds: %v", got["kinds"])
	}
	// The panel's own naming: the given name wins over the guess.
	if l := api.deviceLabels(ctx); l["aa:bb:cc:00:00:01"] != "Anna's iPhone" || l["aa:bb:cc:00:00:02"] != "iPhone" {
		t.Errorf("named by the panel: %v", l)
	}

	// A phone: the code, its link opened from the phone's address.
	if code, _ := mom.do("POST", "/api/device-find", `{"kind":"here","host":"panel"}`); code != 403 {
		t.Errorf("the household looked for a device: %d", code)
	}
	if _, got := admin.do("POST", "/api/device-find", `{"kind":"here","host":"panel\"><script>"}`); got["ok"] != false {
		t.Errorf("a host that is not one: %v", got)
	}
	_, got = admin.do("POST", "/api/device-find", `{"kind":"here","host":"panel.local"}`)
	tok, _ := got["token"].(string)
	if got["ok"] != true || got["url"] != "http://panel.local/here/"+tok || len(got["code"].([]any)) < 21 {
		t.Fatalf("the code: %v", got)
	}
	if _, st := admin.do("GET", "/api/device-find/"+tok, ""); st["found"] != nil {
		t.Errorf("found before it was opened: %v", st)
	}
	phone := func(addr, path string) (int, string) {
		req := httptest.NewRequest("GET", path, nil)
		req.RemoteAddr = addr + ":51000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := phone("192.168.1.35", "/here/"+tok); code != 200 || !strings.Contains(body, "<h1>Found</h1>") || strings.Contains(body, "iPhone") {
		t.Errorf("the phone's page: %d %s", code, body)
	}
	_, state := admin.do("GET", "/api/device-find/"+tok, "")
	f, _ := state["found"].(map[string]any)
	if f == nil || f["mac"] != "aa:bb:cc:00:00:02" || f["addr"] != "192.168.1.35" {
		t.Errorf("found: %v", state)
	}
	// Once: another device opening it is turned away.
	if code, body := phone("192.168.1.34", "/here/"+tok); code != 409 || !strings.Contains(body, "Used already") {
		t.Errorf("a second device: %d %s", code, body)
	}
	if _, state := admin.do("GET", "/api/device-find/"+tok, ""); state["found"].(map[string]any)["mac"] != "aa:bb:cc:00:00:02" {
		t.Errorf("taken over: %v", state)
	}
	// A code nobody made, and a device the panel does not know.
	if code, body := phone("192.168.1.34", "/here/0123456789abcdef01234567"); code != 404 || !strings.Contains(body, "run out") {
		t.Errorf("no such code: %d %s", code, body)
	}
	_, got = admin.do("POST", "/api/device-find", `{"kind":"here","host":"192.168.1.1"}`)
	tok2 := got["token"].(string)
	if _, body := phone("10.9.9.9", "/here/"+tok2); !strings.Contains(body, "Not found") {
		t.Errorf("an unknown device: %s", body)
	}
	if _, state := admin.do("GET", "/api/device-find/"+tok2, ""); state["found"] != nil || !strings.Contains(state["refused"].(string), "10.9.9.9") {
		t.Errorf("said to the page: %v", state)
	}
	// The same, on port 80's handler.
	_, got = admin.do("POST", "/api/device-find", `{"kind":"here","host":"panel"}`)
	tok3 := got["token"].(string)
	req := httptest.NewRequest("GET", "/here/"+tok3, nil)
	req.RemoteAddr = "192.168.1.34:51000"
	rec := httptest.NewRecorder()
	api.HereHandler(false).ServeHTTP(rec, req)
	if _, state := admin.do("GET", "/api/device-find/"+tok3, ""); rec.Code != 200 || state["found"] == nil || state["found"].(map[string]any)["given"] != "Anna's iPhone" {
		t.Errorf("on port 80: %d %v", rec.Code, state)
	}

	// Listening: who asked for an address since.
	netmod.set("/asked", map[string]any{"asked": []any{map[string]any{"mac": "aa:bb:cc:00:00:09", "when": 1, "hostname": "ESP_3A2B1C"}}})
	_, got = admin.do("POST", "/api/device-find", `{"kind":"listen"}`)
	_, state = admin.do("GET", "/api/device-find/"+got["token"].(string), "")
	asked, _ := state["asked"].([]any)
	if len(asked) != 1 || asked[0].(map[string]any)["mac"] != "aa:bb:cc:00:00:09" || asked[0].(map[string]any)["own"] != "ESP_3A2B1C" {
		t.Errorf("listened: %v", state)
	}
	if _, st := admin.do("GET", "/api/device-find/nonesuch", ""); st["gone"] != true {
		t.Errorf("a token nobody made: %v", st)
	}
}
