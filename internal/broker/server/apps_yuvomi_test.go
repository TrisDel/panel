package server

import (
	"context"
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

// fakeYuvomi answers as Yuvomi does: its health, and its setup call until it has an account.
type fakeYuvomi struct {
	srv     *httptest.Server
	mu      sync.Mutex
	down    bool
	users   []map[string]string
	calls   int
	badZone bool // it doesn't know the zone it is given
}

func newFakeYuvomi() *fakeYuvomi {
	f := &fakeYuvomi{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/health":
			w.Write([]byte(`{"status":"ok"}`))
		case "/api/v1/auth/setup":
			f.calls++
			if r.Method != http.MethodPost || len(f.users) > 0 {
				w.WriteHeader(http.StatusNotFound) // NODE_ENV=production
				w.Write([]byte(`{"error":"Not found.","code":404}`))
				return
			}
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			if in["timezone"] != "" && f.badZone {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":"Invalid time zone.","code":400,"reason":"invalid_timezone"}`))
				return
			}
			if in["display_name"] == "" || len(in["password"]) < 8 {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":"Username, display name, and password are required.","code":400}`))
				return
			}
			f.users = append(f.users, in)
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"user":{"id":1}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	return f
}

/* Yuvomi (1.231.0): its first administrator typed at install, held to
 * its rules first, made with its setup call once it answers, with the
 * house's time zone; the password never kept; its port shut until then. */
func TestYuvomisFirstAdministratorIsMadeAtInstall(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "yuvomi")
	f := newAppsFixture(t, nil)
	f.on(t)
	if got := f.call(t, "apps.install", map[string]any{"id": "yuvomi"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "a name and a password") {
		t.Errorf("without an account: %v", got)
	}
	for _, user := range []string{"an.na@home", "ro"} {
		got := f.call(t, "apps.install", map[string]any{"id": "yuvomi", "account": map[string]string{"user": user, "password": "long-enough-1"}})
		if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "3 to 64 letters") {
			t.Errorf("%q taken: %v", user, got)
		}
	}
	if f.yv.calls != 0 {
		t.Fatal("a refused account was sent to Yuvomi")
	}

	f.yv.mu.Lock()
	f.yv.badZone = true // and Yuvomi doesn't know the house's zone: made without it
	f.yv.mu.Unlock()
	j := f.job(t, "apps.install", map[string]any{"id": "yuvomi",
		"account": map[string]string{"user": "robin", "password": "Correct horse 1"}})
	if j.State != "done" || !strings.HasSuffix(stepTexts(j), "Making Yuvomi's first administrator") {
		t.Fatalf("install: %s %s: %s", j.State, j.Problem, stepTexts(j))
	}
	if len(f.yv.users) != 1 || f.yv.users[0]["username"] != "robin" || f.yv.users[0]["display_name"] != "robin" ||
		f.yv.users[0]["password"] != "Correct horse 1" || f.yv.users[0]["timezone"] != "" {
		t.Errorf("Yuvomi got %+v", f.yv.users)
	}
	b, _ := os.ReadFile(filepath.Join(f.dir, "apps", "yuvomi.json"))
	if strings.Contains(string(b), "Correct horse") || !strings.Contains(string(b), `"user": "robin"`) {
		t.Errorf("what is kept: %s", b)
	}
	if p := strings.Join(f.ports(), " "); p != "tcp/3010/local" {
		t.Errorf("ports: %s", p)
	}
	if a := f.app(t, "yuvomi"); a["set_up"] != true || a["category"] != "household" ||
		a["addon_state"].(map[string]any)["user"] != "robin" {
		t.Errorf("after: %v", a)
	}
	if got := f.job(t, "apps.remove", map[string]any{"id": "yuvomi", "purge": true, "confirm": "yuvomi"}); got.State != "done" {
		t.Fatalf("remove: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "apps", "yuvomi.json")); err == nil {
		t.Error("the record outlives a purge")
	}
}

// The house's zone goes with it, when Yuvomi knows it.
func TestYuvomiIsGivenTheHousesZone(t *testing.T) {
	fy := newFakeYuvomi()
	defer fy.srv.Close()
	m := &appsModule{cfg: AppsConfig{URLs: map[string]string{"yuvomi": fy.srv.URL}}, http: fy.srv.Client()}
	y := newYuvomiAddon(m)
	if p := y.setup(context.Background(), appAccount{User: "robin", Password: "Correct horse 1"}, "Europe/Istanbul"); p != "" {
		t.Fatal(p)
	}
	if fy.users[0]["timezone"] != "Europe/Istanbul" {
		t.Errorf("zone: %+v", fy.users[0])
	}
	// UTC is no zone of the house's: left to Yuvomi.
	fy.users = nil
	y.setup(context.Background(), appAccount{User: "robin", Password: "Correct horse 1"}, "UTC")
	if _, ok := fy.users[0]["timezone"]; ok {
		t.Errorf("UTC given: %+v", fy.users[0])
	}
}

// Slow to start, or with an administrator made another way: said, and its port stays shut.
func TestYuvomiThatDidNotTakeTheAccountStaysShut(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "yuvomi")
	f := newAppsFixture(t, nil)
	f.on(t)
	acct := map[string]string{"user": "robin", "password": "Correct horse 1"}
	f.yv.mu.Lock()
	f.yv.down = true
	f.yv.mu.Unlock()
	j := f.job(t, "apps.install", map[string]any{"id": "yuvomi", "account": acct})
	if j.State != "failed" || !strings.Contains(j.Problem, "did not answer") {
		t.Fatalf("Yuvomi down: %s %s", j.State, j.Problem)
	}
	if len(f.ports()) != 0 || f.app(t, "yuvomi")["set_up"] != false {
		t.Errorf("opened while down: %v", f.ports())
	}
	f.job(t, "apps.remove", map[string]any{"id": "yuvomi", "purge": true, "confirm": "yuvomi"})
	f.yv.mu.Lock()
	f.yv.down, f.yv.users = false, []map[string]string{{"username": "somebody"}}
	f.yv.mu.Unlock()
	j = f.job(t, "apps.install", map[string]any{"id": "yuvomi", "account": acct})
	if j.State != "failed" || !strings.Contains(j.Problem, "already has an administrator") {
		t.Fatalf("made another way: %s %s", j.State, j.Problem)
	}
	if len(f.ports()) != 0 || f.app(t, "yuvomi")["set_up"] != false {
		t.Errorf("opened: %v", f.ports())
	}
}
