package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* Probes from outside (1.199.2): a scanner asking for /admin, /login,
 * /actions through the relay is dropped there after twenty in an hour, as
 * repeated failed sign-ins are. The panel's own pages, a missing favicon,
 * anybody signed in, and anything at home are never counted. */
func TestProbesFromOutsideBlockTheAddress(t *testing.T) {
	web := t.TempDir()
	os.WriteFile(filepath.Join(web, "index.html"), []byte("<!doctype html><title>panel</title>"), 0o644)
	os.WriteFile(filepath.Join(web, "app.js"), []byte("// the shell"), 0o644)
	w := newRelayWorld(t)
	home := mkTestPanelWith(t, func(c *Config) { c.WebDir = web })
	w.onRelay(t, home, "home.example.com")
	if code, out := home.c.do("POST", "/api/relay/join", `{"code":"`+w.code(t)+`"}`); code != 200 {
		t.Fatalf("joining: %d %v", code, out)
	}
	if code, out := home.c.do("POST", "/api/relay/outside", `{"on":true}`); code != 200 {
		t.Fatalf("switching on: %d %v", code, out)
	}
	b := w.outside("home.example.com")
	base := "https://home.example.com"
	rs := home.srv.relayReady()
	probes := func() int {
		rs.mu.Lock()
		defer rs.mu.Unlock()
		return len(rs.junk["127.0.0.1"])
	}
	get := func(method, path string, cookie *http.Cookie) int {
		t.Helper()
		code, _ := call(t, b, method, base+path, "", cookie)
		return code
	}

	// A person opening the panel from outside: the page, its script, not yet signed in.
	for i := 0; i < 30; i++ {
		get("GET", "/", nil)
		get("GET", "/app.js", nil)
		get("GET", "/api/session", nil)
		get("GET", "/favicon.ico", nil)
		get("GET", "/.well-known/security.txt", nil)
	}
	if n := probes(); n != 0 {
		t.Fatalf("the panel's own pages counted as probes: %d", n)
	}
	// Signed in (at home, here from outside): a wrong address is not a probe.
	sess, err := home.st.CreateSession(context.Background(), userID(t, home.st, "admin1"), time.Hour, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ {
		get("POST", "/admin", &http.Cookie{Name: "s", Value: sess.Token})
	}
	if n := probes(); n != 0 {
		t.Fatalf("a signed-in person's wrong addresses counted: %d", n)
	}
	// At home, from the same address, many: nothing.
	for i := 0; i < 25; i++ {
		home.c.do("POST", "/actions", "")
	}
	if n := probes(); n != 0 {
		t.Fatalf("probes at home counted: %d", n)
	}

	// The scanner: pages that are no file get the shell, and are counted; so are 404s and 405s.
	paths := []string{"/app", "/actions", "/login", "/admin", "/dashboard", "/settings", "/api/auth", "/api/route"}
	for i := 0; i < relayJunkAfter-1; i++ {
		p := paths[i%len(paths)]
		want := 200 // the shell, as the operator's log showed
		if strings.HasPrefix(p, "/api/") {
			want = 404
		}
		if code := get("POST", p, nil); code != want {
			t.Fatalf("POST %s: %d, want %d", p, code, want)
		}
	}
	if n := probes(); n != relayJunkAfter-1 {
		t.Fatalf("probes counted: %d, want %d", n, relayJunkAfter-1)
	}
	if !w.srv.Blocked("home.example.com")["127.0.0.1"].IsZero() {
		t.Fatal("blocked before twenty")
	}
	// The twentieth: a GET-only route asked with DELETE is one too (405).
	get("DELETE", "/api/health", nil)
	waitUntil(t, "blocked at the relay", func() bool { return !w.srv.Blocked("home.example.com")["127.0.0.1"].IsZero() })
	if d := time.Until(w.srv.Blocked("home.example.com")["127.0.0.1"]); d < 59*time.Minute || d > 61*time.Minute {
		t.Errorf("blocked for %s, not an hour", d)
	}
	if _, err := w.browse("home.example.com", "/"); err == nil {
		t.Error("a blocked address reached the panel")
	}
	// Said where the sign-in blocks are: on the card, and let through from there.
	_, view := home.c.do("GET", "/api/relay", "")
	if bl, _ := view["blocked"].([]any); len(bl) != 1 {
		t.Errorf("the card's blocked: %v", view["blocked"])
	}
	if code, _ := home.c.do("POST", "/api/relay/unblock", `{"address":"127.0.0.1"}`); code != 200 {
		t.Fatal("letting it through")
	}
	if n := probes(); n != 0 {
		t.Errorf("the count kept after letting it through: %d", n)
	}
}
