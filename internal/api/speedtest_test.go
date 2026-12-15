package api

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* The Wi-Fi speed test (1.220.0): bytes down and up, a response, and a
 * result kept with the device asking; a grown-up sees every test, a child
 * their own device's; a device the panel can't place is told so. */
func TestTheSpeedTest(t *testing.T) {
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
	st.CreateUser(ctx, "aiden", "Aiden", "household pass 1", []string{"household"})
	p, _ := st.AddPerson(ctx, "Aiden", "teal", "aiden")
	st.SetPersonRole(ctx, p.ID, store.RoleChild)
	api := New(Config{Store: st, Hub: hub, Modules: reg, Logger: log.New(io.Discard, "", 0), CookieName: "s", WebDir: "../../web"})
	h := api.Handler()
	admin := &panelClient{t: t, h: h}
	admin.signIn("admin1", "admin pass 1")
	aiden := &panelClient{t: t, h: h}
	aiden.signIn("aiden", "household pass 1")

	// Away: nothing at the asking address.
	netmod.set("/pulse", map[string]any{"devices": []any{}})
	if _, got := aiden.do("GET", "/api/speedtest", ""); got["here"] != nil || got["sees_all"] != false {
		t.Errorf("away: %v", got)
	}
	if _, got := aiden.do("GET", "/api/household", ""); got["at_home_network"] != false {
		t.Errorf("household, away: %v", got["at_home_network"])
	}
	if _, got := aiden.do("POST", "/api/speedtest/result", `{"down_kbit":1000,"up_kbit":500,"ping_ms":4}`); got["ok"] != false ||
		!strings.Contains(got["problem"].(string), "isn't on the home network") {
		t.Errorf("a result from away: %v", got)
	}

	// At home: the clients ask from 192.168.1.20.
	netmod.set("/pulse", map[string]any{"devices": []any{
		map[string]any{"mac": "aa:bb:cc:00:00:20", "name": "Aidens-iPad", "addresses": []any{map[string]any{"addr": "192.168.1.20"}}}}})
	if _, got := aiden.do("GET", "/api/household", ""); got["at_home_network"] != true {
		t.Errorf("household, at home: %v", got["at_home_network"])
	}
	_, got := aiden.do("GET", "/api/speedtest", "")
	here, _ := got["here"].(map[string]any)
	if here == nil || here["mac"] != "aa:bb:cc:00:00:20" || here["on_wifi"] != false || got["chunk_max"] != float64(64<<20) {
		t.Fatalf("here: %v", got)
	}

	// Down: the bytes asked for, random; up: counted; ping: nothing.
	req := httptest.NewRequest("GET", "/api/speedtest/down?bytes=3000000", nil)
	req.RemoteAddr = "192.168.1.20:5000"
	req.AddCookie(aiden.cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.Len() != 3000000 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("down: %d, %d bytes, %v", rec.Code, rec.Body.Len(), rec.Header())
	}
	if code, got := aiden.do("POST", "/api/speedtest/up", strings.Repeat("x", 1<<20)); code != 200 || got["bytes"] != float64(1<<20) {
		t.Errorf("up: %d %v", code, got)
	}
	if code, _ := aiden.do("GET", "/api/speedtest/ping", ""); code != 204 {
		t.Errorf("ping: %d", code)
	}
	if code, _ := (&panelClient{t: t, h: h}).do("GET", "/api/speedtest/down", ""); code != 401 {
		t.Errorf("down, not signed in: %d", code)
	}

	// Kept, with the device; the child sees their own, the grown-up every one.
	if _, got := aiden.do("POST", "/api/speedtest/result", `{"down_kbit":388000,"up_kbit":204000,"ping_ms":3,"app":true}`); got["ok"] != true {
		t.Fatalf("result: %v", got)
	}
	if _, got := aiden.do("POST", "/api/speedtest/result", `{"down_kbit":99000000,"up_kbit":1,"ping_ms":3}`); got["ok"] != false {
		t.Errorf("99 Gbit/s kept: %v", got)
	}
	st.AddSpeedTest(ctx, store.SpeedTest{MAC: "aa:bb:cc:00:00:99", Device: "MacBookPro", DownKbit: 612000, UpKbit: 438000})
	_, got = aiden.do("GET", "/api/speedtest", "")
	if tests, _ := got["tests"].([]any); len(tests) != 1 || tests[0].(map[string]any)["device"] != "Aidens-iPad" ||
		tests[0].(map[string]any)["by"] != "aiden" || tests[0].(map[string]any)["app"] != true {
		t.Errorf("the child's: %v", got["tests"])
	}
	_, got = admin.do("GET", "/api/speedtest", "")
	if tests, _ := got["tests"].([]any); len(tests) != 2 || got["sees_all"] != true {
		t.Errorf("the grown-up's: %v", got)
	}

	// Plain HTTP (1.222.0): a ticket from the HTTPS side, the bytes on port 80, from this device's address only.
	_, start := aiden.do("POST", "/api/speedtest/start", "{}")
	tok, _ := start["token"].(string)
	if start["ok"] != true || len(tok) != 32 || start["base"] != "http://example.com" || start["url"] != "http://example.com/speedtest/?t="+tok {
		t.Fatalf("start: %v", start)
	}
	// Reached by a name, the plain side is given by the address the request came in on.
	{
		req := httptest.NewRequest("POST", "https://panel.example.com/api/speedtest/start", strings.NewReader("{}"))
		req.RemoteAddr = "192.168.1.20:5000"
		req.AddCookie(aiden.cookie)
		req.Header.Set("X-CSRF-Token", aiden.csrf)
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("192.168.10.1"), Port: 443}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if !strings.Contains(rec.Body.String(), `"base":"http://192.168.10.1"`) {
			t.Errorf("by name: %s", rec.Body.String())
		}
	}
	plain := api.SpeedPlainHandler()
	ask := func(method, path, from, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = from + ":5000"
		rec := httptest.NewRecorder()
		plain.ServeHTTP(rec, req)
		return rec
	}
	if rec := ask("GET", "/speedtest/down?bytes=2000000&t="+tok, "192.168.1.20", ""); rec.Code != 200 || rec.Body.Len() != 2000000 {
		t.Errorf("down: %d %d", rec.Code, rec.Body.Len())
	}
	if rec := ask("POST", "/speedtest/up?t="+tok, "192.168.1.20", strings.Repeat("x", 300000)); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"bytes":300000`) {
		t.Errorf("up: %d %s", rec.Code, rec.Body.String())
	}
	if rec := ask("GET", "/speedtest/down?t="+tok, "192.168.1.21", ""); rec.Code != 403 {
		t.Errorf("another address: %d", rec.Code)
	}
	if rec := ask("GET", "/speedtest/down?t=nope", "192.168.1.20", ""); rec.Code != 403 {
		t.Errorf("no ticket: %d", rec.Code)
	}
	if rec := ask("GET", "/speedtest/info?t="+tok, "192.168.1.20", ""); !strings.Contains(rec.Body.String(), `"name":"Aidens-iPad"`) {
		t.Errorf("info: %s", rec.Body.String())
	}
	if rec := ask("POST", "/speedtest/result?t="+tok, "192.168.1.20", `{"down_kbit":640000,"up_kbit":620000,"ping_ms":3}`); !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("result: %s", rec.Body.String())
	}
	if rec := ask("GET", "/speedtest/", "192.168.1.30", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "./run.js") ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Errorf("the window: %d %v", rec.Code, rec.Header())
	}
	if rec := ask("GET", "/speedtest/../../etc/passwd", "192.168.1.20", ""); rec.Code != 403 && rec.Code != 404 {
		t.Errorf("a path out: %d", rec.Code)
	}
	_, got = aiden.do("GET", "/api/speedtest", "")
	if tests, _ := got["tests"].([]any); len(tests) != 2 || tests[0].(map[string]any)["down_kbit"] != float64(640000) || tests[0].(map[string]any)["by"] != "aiden" {
		t.Errorf("kept from plain HTTP: %v", got["tests"])
	}
}
