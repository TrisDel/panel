package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

/* fakeTrek answers as TREK does: its health once started, and a sign-in
 * for the administrator it made at its first start -- from the first-start
 * file, read the first time it is asked anything, as TREK reads its
 * environment once. */
type fakeTrek struct {
	srv      *httptest.Server
	env      string
	mu       sync.Mutex
	down     bool
	started  bool
	email    string
	password string
	logins   int
}

func newFakeTrek(env string) *fakeTrek {
	f := &fakeTrek{env: env}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		if !f.started {
			f.started = true
			b, _ := os.ReadFile(f.env)
			for _, line := range strings.Split(string(b), "\n") {
				if v, ok := strings.CutPrefix(line, "ADMIN_EMAIL="); ok {
					f.email = strings.Trim(v, "'")
				}
				if v, ok := strings.CutPrefix(line, "ADMIN_PASSWORD="); ok {
					f.password = strings.Trim(v, "'")
				}
			}
			if f.email == "" || f.password == "" {
				f.email, f.password = "admin@trek.local", "made-up-Random-1!"
			}
		}
		switch r.URL.Path {
		case "/api/health":
			w.Write([]byte(`{"status":"ok"}`))
		case "/api/auth/login":
			f.logins++
			var in struct{ Email, Password string }
			json.NewDecoder(r.Body).Decode(&in)
			if in.Email != f.email || in.Password != f.password {
				http.Error(w, `{"error":"Invalid credentials"}`, http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"user":{"must_change_password":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	return f
}

/* TREK (1.121.0): its first administrator typed at install, held to
 * TREK's own rules first; given to TREK at its first start from a
 * root-only file, removed once TREK answers and has taken it; the
 * password never kept; its port shut until then. */
func TestTreksFirstAdministratorIsMadeAtInstall(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "trek")
	f := newAppsFixture(t, nil)
	f.on(t)
	env := filepath.Join(f.dir, "apps", "trek.first.env")
	if got := f.call(t, "apps.install", map[string]any{"id": "trek"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "email and a password") {
		t.Errorf("without an account: %v", got)
	}
	for pw, want := range map[string]string{"alllowercase1!": "upper and lower", "NoDigitsHere!!": "a digit",
		"Has'Quote1!xx": "quotes", "Abcdefghij12": "a sign"} {
		got := f.call(t, "apps.install", map[string]any{"id": "trek", "account": map[string]string{"user": "anna@example.org", "password": pw}})
		if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), want) {
			t.Errorf("%q: %v", pw, got)
		}
	}
	if got := f.call(t, "apps.install", map[string]any{"id": "trek", "account": map[string]string{"user": "anna", "password": "Correct-Horse-1"}}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "email address") {
		t.Errorf("not an email: %v", got)
	}
	if _, err := os.Stat(env); err == nil {
		t.Fatal("a refused account was written down")
	}

	// TREK slow to start: installed, its port shut, the first-start file kept for when it does.
	f.tk.mu.Lock()
	f.tk.down = true
	f.tk.mu.Unlock()
	acct := map[string]string{"user": "anna@example.org", "password": "Correct-Horse-1"}
	j := f.job(t, "apps.install", map[string]any{"id": "trek", "account": acct})
	if j.State != "failed" || !strings.Contains(j.Problem, "did not answer") ||
		!strings.HasSuffix(stepTexts(j), "Starting TREK | Making TREK's first administrator") {
		t.Fatalf("TREK down: %s %s: %s", j.State, j.Problem, stepTexts(j))
	}
	if b, err := os.Stat(env); err != nil || b.Mode().Perm() != 0o600 {
		t.Fatalf("the first-start file: %v %v", b, err)
	}
	if len(f.ports()) != 0 {
		t.Errorf("TREK's port opened before it had its administrator: %v", f.ports())
	}
	if a := f.app(t, "trek"); a["set_up"] != false {
		t.Errorf("set up before it answered: %v", a)
	}
}

func TestTrekInstalledInOneGo(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "trek")
	f := newAppsFixture(t, nil)
	f.on(t)
	env := filepath.Join(f.dir, "apps", "trek.first.env")
	j := f.job(t, "apps.install", map[string]any{"id": "trek",
		"account": map[string]string{"user": "anna@example.org", "password": "Correct-Horse-1"}})
	if j.State != "done" {
		t.Fatalf("install: %s %s %+v", j.State, j.Problem, j.Steps)
	}
	if f.tk.email != "anna@example.org" || f.tk.logins != 1 {
		t.Errorf("TREK made %q, signed in %d times", f.tk.email, f.tk.logins)
	}
	if _, err := os.Stat(env); err == nil {
		t.Error("the first-start file outlives the first start")
	}
	b, _ := os.ReadFile(filepath.Join(f.dir, "apps", "trek.json"))
	if strings.Contains(string(b), "Correct-Horse") || !strings.Contains(string(b), `"checked": true`) {
		t.Errorf("what is kept: %s", b)
	}
	if p := strings.Join(f.ports(), " "); p != "tcp/3000/local" {
		t.Errorf("ports: %s", p)
	}
	if a := f.app(t, "trek"); a["set_up"] != true || a["addon_state"].(map[string]any)["user"] != "anna@example.org" {
		t.Errorf("after: %v", a)
	}
	// Purged: nothing of it left.
	if got := f.job(t, "apps.remove", map[string]any{"id": "trek", "purge": true, "confirm": "trek"}); got.State != "done" {
		t.Fatalf("remove: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "apps", "trek.json")); err == nil {
		t.Error("the record outlives a purge")
	}
}

// TREK made its administrator another way: said, and its port stays shut.
func TestTrekThatDidNotTakeTheAccountStaysShut(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "trek")
	f := newAppsFixture(t, nil)
	f.on(t)
	f.tk.mu.Lock()
	f.tk.started, f.tk.email, f.tk.password = true, "admin@trek.local", "made-up-Random-1!"
	f.tk.mu.Unlock()
	j := f.job(t, "apps.install", map[string]any{"id": "trek",
		"account": map[string]string{"user": "anna@example.org", "password": "Correct-Horse-1"}})
	if j.State != "failed" || !strings.Contains(j.Problem, "does not take that email and password") {
		t.Fatalf("install: %s %s", j.State, j.Problem)
	}
	if len(f.ports()) != 0 || f.app(t, "trek")["set_up"] != false {
		t.Errorf("opened: %v", f.ports())
	}
	if _, err := os.Stat(filepath.Join(f.dir, "apps", "trek.first.env")); err == nil {
		t.Error("the password left on disk after TREK refused it")
	}
}
