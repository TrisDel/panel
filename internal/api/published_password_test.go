package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* An account still using the published password may do three things and
 * nothing else until it has chosen another (1.92.2). Through the real
 * handler, with a real session, because the property is about every
 * route -- including ones added after this. */
func TestAPublishedPasswordMustBeChangedBeforeAnythingElse(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if _, err := st.CreateUser(ctx, "admin", "", store.PublishedPassword, []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FlagPasswords(ctx, []string{store.PublishedPassword}); err != nil {
		t.Fatal(err)
	}
	hub := events.NewHub()
	srv := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, nil),
		Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	h := srv.Handler()

	var cookie *http.Cookie
	var csrf string
	do := func(method, path, body string) (int, map[string]any) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "192.168.1.20:5000"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		for _, c := range rec.Result().Cookies() {
			if c.Name == "s" {
				cookie = c
			}
		}
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	code := func(out map[string]any) string {
		e, _ := out["error"].(map[string]any)
		s, _ := e["code"].(string)
		return s
	}

	status, out := do("POST", "/api/session", `{"username":"admin","password":"panel"}`)
	if status != 200 {
		t.Fatalf("sign-in with the published password: %d %v", status, out)
	}
	csrf, _ = out["csrf"].(string)
	if u, _ := out["user"].(map[string]any); u["must_change_password"] != true {
		t.Fatalf("the sign-in does not say a new password is needed: %v", out["user"])
	}

	// Everything else is refused -- a sample of the kinds of route there are.
	for _, path := range []string{"/api/modules", "/api/users", "/api/audit",
		"/api/m/net/overview", "/api/events", "/modules/net/index.js"} {
		if status, out := do("GET", path, ""); status != 403 || code(out) != "password_change_required" {
			t.Errorf("GET %s answered %d %q while a new password was owed", path, status, code(out))
		}
	}
	if status, _ := do("GET", "/api/session", ""); status != 200 {
		t.Errorf("the session itself cannot be read: %d", status)
	}

	// Not to itself, and not to the published one under another name.
	for _, bad := range []string{"panel"} {
		if status, out := do("POST", "/api/session/password",
			`{"current":"panel","new":"`+bad+`"}`); status == 200 {
			t.Errorf("changed to %q: %v", bad, out)
		}
	}
	if status, out := do("POST", "/api/session/password",
		`{"current":"panel","new":"a new one of my own"}`); status != 200 {
		t.Fatalf("changing the password: %d %v", status, out)
	}
	if status, out := do("GET", "/api/modules", ""); status != 200 {
		t.Errorf("still refused after changing the password: %d %v", status, out)
	}
}
