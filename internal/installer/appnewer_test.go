package installer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/apps"
)

/* Moving an app past its recipe (1.212.0): found, checked here, its data
 * copied, moved, kept there by what writes its unit again, undone with
 * its data put back, and kept. podman and systemctl are stand-ins that
 * note what they are asked; the unit, the data and the copy are real. */
func TestAnAppMovesOnAndBack(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: chown")
	}
	dg := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	dir := t.TempDir()
	logf := filepath.Join(dir, "calls.log")
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\necho \""+name+" $*\" >> "+logf+"\n"+body+"\n"), 0o755)
		return p
	}
	podman := script("podman", "exit 0")
	// Running, until stopped; started again by start.
	on := filepath.Join(dir, "on")
	os.WriteFile(on, nil, 0o644)
	systemctl := script("systemctl", `case "$1" in is-active) [ -e "`+on+`" ];; stop) rm -f "`+on+`";; start) touch "`+on+`";; esac`)
	calls := func() string { b, _ := os.ReadFile(logf); os.Remove(logf); return string(b) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/panel/paneltest/tags/list":
			fmt.Fprint(w, `{"tags":["1.0","1.0.1","1.0.2","1.1","latest"]}`)
		case "/v2/panel/paneltest/manifests/1.0.2":
			w.Header().Set("Docker-Content-Digest", dg("b"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := apps.App{ID: "paneltest", Name: "Test", Version: "1.0", Category: "tools", Summary: "a test", About: "a test",
		Image: "docker.io/panel/paneltest", Digest: dg("a"),
		Dirs:    []apps.Dir{{Name: "config", At: "/config"}},
		Folders: []apps.Folder{{ID: "media", Label: "Media", Default: "/srv/media", At: "/media"}},
		Ports:   []apps.Port{{Name: "web", Proto: "tcp", Port: 8096, Scope: "local", Web: true}},
		Health:  apps.Health{Port: 8096, Path: "/"}}
	passes := true
	var checked []string
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	l := NewLocal(Config{Logger: log.New(io.Discard, "", 0), Apps: AppConfig{
		UnitDir: filepath.Join(dir, "units"), DataRoot: filepath.Join(dir, "apps"),
		Podman: podman, Systemctl: systemctl, Account: "nobody",
		Lookup:   func(id string) (apps.App, bool) { return a, id == a.ID },
		Registry: apps.Registry{Scheme: "http", Host: func(string) string { return strings.TrimPrefix(srv.URL, "http://") }},
		Certify: func(ctx context.Context, x apps.App, progress func(string)) (apps.Report, error) {
			checked = append(checked, x.Ref())
			if !passes {
				return apps.Report{Checks: []apps.Check{{Name: "nothing runs as root", Detail: "pid 1 is root"}}}, nil
			}
			return apps.Report{Passed: true}, nil
		},
		Now: func() time.Time { return now },
	}})
	os.MkdirAll(filepath.Join(dir, "units"), 0o755)
	lib := filepath.Join(testLibrary(t), "Films")
	ctx := context.Background()
	unit := func() apps.Installed {
		b, _ := os.ReadFile(filepath.Join(dir, "units", a.Unit()))
		in, _ := apps.ReadUnit(string(b))
		return in
	}
	data := filepath.Join(dir, "apps", a.ID)
	settings := filepath.Join(data, "config", "db")

	if _, err := l.App(ctx, AppRequest{Op: "setup", App: a.ID, Folders: map[string]string{"media": lib}}, nil); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(settings, []byte("as 1.0 left it"), 0o644)
	calls()

	// Found: the newest small step, not 1.1.
	out, err := l.App(ctx, AppRequest{Op: "latest", App: a.ID}, nil)
	if err != nil || !strings.Contains(out, `"tag":"1.0.2"`) || !strings.Contains(out, dg("b")) || !strings.Contains(out, `"found":true`) {
		t.Fatalf("the look: %v %s", err, out)
	}
	if _, err := l.App(ctx, AppRequest{Op: "selfupdate", App: a.ID, Version: "1.1", Digest: dg("c")}, nil); err == nil {
		t.Error("a minor version was moved to")
	}

	// Checked here and failing: nothing changed, running again, its image gone.
	passes = false
	_, err = l.App(ctx, AppRequest{Op: "selfupdate", App: a.ID, Version: "1.0.2", Digest: dg("b")}, nil)
	if err == nil || !strings.Contains(err.Error(), "didn't pass panel's checks on this machine (nothing runs as root pid 1 is root)") {
		t.Fatalf("a failed check: %v", err)
	}
	c := calls()
	if unit().Ref != a.Ref() || !strings.Contains(c, "systemctl stop") || !strings.Contains(c, "systemctl start") ||
		!strings.Contains(c, "podman rmi docker.io/panel/paneltest@"+dg("b")) {
		t.Errorf("after a failed check: %s\n%s", unit().Ref, c)
	}
	if _, err := os.Stat(data + ".before-1.0"); err == nil {
		t.Error("a copy was made for an update that didn't happen")
	}

	// Passing: copied, moved, the old image kept, started.
	passes = true
	out, err = l.App(ctx, AppRequest{Op: "selfupdate", App: a.ID, Version: "1.0.2", Digest: dg("b")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c = calls()
	if in := unit(); in.Version != "1.0.2" || in.Ref != "docker.io/panel/paneltest@"+dg("b") {
		t.Fatalf("the unit after: %+v", in)
	}
	if strings.Contains(c, "rmi") || !strings.Contains(c, "systemctl start panel-paneltest.service") {
		t.Errorf("the old image is kept, and it starts:\n%s", c)
	}
	if got, _ := os.ReadFile(filepath.Join(data+".before-1.0", "config", "db")); string(got) != "as 1.0 left it" {
		t.Errorf("the copy: %q", got)
	}
	u, ok := apps.UndoOf(filepath.Join(dir, "apps"), a.ID)
	if !ok || u.FromRef != a.Ref() || u.Until != now.Add(14*24*time.Hour) || !u.WasOn || u.Bytes != int64(len("as 1.0 left it")) {
		t.Fatalf("the way back: %+v", u)
	}
	if !strings.Contains(out, "kept until 5 Dec 2026") {
		t.Errorf("said: %s", out)
	}
	os.WriteFile(settings, []byte("as 1.0.2 changed it"), 0o644)

	// What writes the unit again keeps it at 1.0.2.
	if _, err := l.App(ctx, AppRequest{Op: "setup", App: a.ID, Keep: true}, nil); err != nil {
		t.Fatal(err)
	}
	if unit().Version != "1.0.2" {
		t.Errorf("writing it again took it back: %+v", unit())
	}
	// No other update while this one can be undone.
	if _, err := l.App(ctx, AppRequest{Op: "selfupdate", App: a.ID, Version: "1.0.3", Digest: dg("d")}, nil); err == nil {
		t.Error("updated again before keeping or undoing")
	}
	calls()

	// Undone: its data as it was, the image it ran, the newer image gone.
	if _, err := l.App(ctx, AppRequest{Op: "undo", App: a.ID}, nil); err != nil {
		t.Fatal(err)
	}
	c = calls()
	if got, _ := os.ReadFile(settings); string(got) != "as 1.0 left it" {
		t.Errorf("its data after undo: %q", got)
	}
	if unit().Ref != a.Ref() || !strings.Contains(c, "podman rmi docker.io/panel/paneltest@"+dg("b")) {
		t.Errorf("after undo: %+v\n%s", unit(), c)
	}
	if _, ok := apps.UndoOf(filepath.Join(dir, "apps"), a.ID); ok {
		t.Error("the way back is still listed")
	}
	for _, p := range []string{data + ".before-1.0", data + ".undone"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is left", p)
		}
	}

	// Moved on again, and kept: the copy and the old image go.
	if _, err := l.App(ctx, AppRequest{Op: "selfupdate", App: a.ID, Version: "1.0.2", Digest: dg("b")}, nil); err != nil {
		t.Fatal(err)
	}
	calls()
	if _, err := l.App(ctx, AppRequest{Op: "keep", App: a.ID}, nil); err != nil {
		t.Fatal(err)
	}
	c = calls()
	if _, err := os.Stat(data + ".before-1.0"); !errors.Is(err, os.ErrNotExist) || !strings.Contains(c, "podman rmi "+a.Ref()) {
		t.Errorf("after keeping: %v\n%s", err, c)
	}
	if unit().Version != "1.0.2" {
		t.Error("keeping moved it")
	}
	if len(checked) != 3 {
		t.Errorf("checked here: %v", checked)
	}
}
