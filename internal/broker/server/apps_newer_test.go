package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/installer"
)

/* Newer versions than the panel carries (1.212.0): found once a day,
 * shown, moved to as a job that waits for the app to answer and puts it
 * back when it doesn't, kept or undone, and let go after 14 days. The
 * installer's part is a stand-in here (installer's own tests do it with
 * the real unit, data and copy): it writes the unit and the way back as
 * the installer would. */

type newerOps struct {
	*appOps
	found  bool
	digest string
	asked  []string
}

func (o *newerOps) App(ctx context.Context, r installer.AppRequest, progress func(string)) (string, error) {
	a, _ := apps.Get(r.App)
	path := filepath.Join(o.unitDir, a.Unit())
	unit := func() apps.Installed { b, _ := os.ReadFile(path); in, _ := apps.ReadUnit(string(b)); return in }
	write := func(x apps.App) error {
		u, err := x.UnitFile(apps.UnitParams{Podman: "/usr/bin/podman", DataRoot: o.dataRoot, Folders: x.DefaultFolders(), UID: 990, GID: 990})
		if err != nil {
			return err
		}
		return os.WriteFile(path, []byte(u), 0o644)
	}
	undos := func(list []apps.Undo) {
		b, _ := json.Marshal(list)
		os.WriteFile(apps.UndoFile(o.dataRoot), b, 0o644)
	}
	switch r.Op {
	case "latest":
		o.asked = append(o.asked, "latest "+r.App)
		b, _ := json.Marshal(map[string]any{"found": o.found, "from": unit().Version,
			"newer": apps.Newer{Tag: "12.1.1", Version: "12.1.1", Digest: o.digest}})
		return string(b), nil
	case "selfupdate":
		o.asked = append(o.asked, "selfupdate "+r.App+" "+r.Version+" "+r.Digest)
		have := unit()
		next := a.At(r.Version, a.Image+"@"+r.Digest)
		now := time.Now().UTC()
		undos([]apps.Undo{{App: a.ID, FromVersion: have.Version, FromRef: have.Ref, ToVersion: r.Version, ToRef: next.Ref(),
			Data: filepath.Join(o.dataRoot, a.ID), Copy: filepath.Join(o.dataRoot, a.ID+".before-12.1"), Bytes: 3 << 30,
			At: now, Until: now.Add(14 * 24 * time.Hour), WasOn: true}})
		return "moved Jellyfin to 12.1.1", write(next)
	case "undo", "keep":
		o.asked = append(o.asked, r.Op+" "+r.App)
		u, _ := apps.UndoOf(o.dataRoot, a.ID)
		undos(nil)
		if r.Op == "undo" {
			return "Jellyfin is back at 12.1", write(a.At(u.FromVersion, u.FromRef))
		}
		return "kept", nil
	case "datasize":
		return `{"bytes":3221225472,"free":10737418240}`, nil
	}
	return o.appOps.App(ctx, r, progress)
}

func newerFixture(t *testing.T, answer bool) (*appsFixture, *newerOps, *appsModule) {
	t.Helper()
	var mod *appsModule
	appsFixtureTweak = func(ac *AppsConfig, _ *appOps) {
		ac.onModule = func(m *appsModule) { mod = m }
		ac.NewerAfter, ac.AnswerWait = -1, 300*time.Millisecond
		if !answer {
			dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
			t.Cleanup(dead.Close)
			ac.URLs["jellyfin"] = dead.URL
		}
	}
	defer func() { appsFixtureTweak = nil }()
	f := newAppsFixture(t, nil)
	f.on(t)
	ops := &newerOps{appOps: f.ops, found: true, digest: "sha256:" + strings.Repeat("b", 64)}
	f.in.ops = ops
	// Jellyfin installed at the recipe's image, and on.
	a, _ := apps.Get("jellyfin")
	u, _ := a.UnitFile(apps.UnitParams{Podman: "/usr/bin/podman", DataRoot: f.ops.dataRoot, Folders: a.DefaultFolders(), UID: 990, GID: 990})
	os.WriteFile(filepath.Join(f.unit, a.Unit()), []byte(u), 0o644)
	mod.record("jellyfin", true, "x")
	return f, ops, mod
}

func TestANewerVersionIsFoundMovedToKeptAndUndone(t *testing.T) {
	f, ops, mod := newerFixture(t, true)
	mod.checkNewer(context.Background())
	e := f.app(t, "jellyfin")
	if n, _ := e["newer"].(map[string]any); n["version"] != "12.1.1" || e["update"] != false || e["ahead"] != false {
		t.Fatalf("found: %v %v %v", e["newer"], e["update"], e["ahead"])
	}
	list := f.call(t, "apps.newer", map[string]any{})
	if b, _ := json.Marshal(list); !strings.Contains(string(b), `"version":"12.1.1"`) || !strings.Contains(string(b), `"from":"12.1"`) {
		t.Errorf("the list for notifications: %s", b)
	}
	if got := f.call(t, "apps.datasize", map[string]any{"id": "jellyfin"}); got["room"] != true || got["bytes"] != float64(3<<30) {
		t.Errorf("the size: %v", got)
	}
	// Only the version found.
	if got := f.call(t, "apps.selfupdate", map[string]any{"id": "jellyfin", "version": "12.1.2"}); got["ok"] == true {
		t.Error("moved to a version not found")
	}

	j := f.job(t, "apps.selfupdate", map[string]any{"id": "jellyfin", "version": "12.1.1"})
	if j.State != "done" || stepTexts(j) != "Downloading Jellyfin 12.1.1, checking it on this machine and copying its data | Waiting for Jellyfin 12.1.1 to answer" {
		t.Fatalf("the job: %s %s %+v", j.State, stepTexts(j), j.Steps)
	}
	if !strings.Contains(strings.Join(ops.asked, "\n"), "selfupdate jellyfin 12.1.1 "+ops.digest) {
		t.Errorf("asked: %v", ops.asked)
	}
	e = f.app(t, "jellyfin")
	undo, _ := e["undo"].(map[string]any)
	if e["installed_version"] != "12.1.1" || e["ahead"] != true || e["update"] != false || e["newer"] != nil || undo["from"] != "12.1" {
		t.Fatalf("after: %v ahead %v update %v newer %v undo %v", e["installed_version"], e["ahead"], e["update"], e["newer"], e["undo"])
	}
	// A release behind it never moves it back; nor does another update before Keep or Undo.
	a, _ := apps.Get("jellyfin")
	if _, problem := mod.update(a, proto.Actor{User: "x"}); !strings.Contains(problem, "already 12.1.1, newer than 12.1") {
		t.Errorf("a release behind it: %q", problem)
	}
	// The panel's own fixes reach it: it is at the image it runs.
	for _, b := range mod.unitsBehind() {
		if b.app.ID == "jellyfin" {
			t.Errorf("an app moved on is skipped by the fixes, or put back by them: %+v", b)
		}
	}

	j = f.job(t, "apps.undo", map[string]any{"id": "jellyfin"})
	if j.State != "done" || f.app(t, "jellyfin")["installed_version"] != "12.1" || f.app(t, "jellyfin")["undo"] != nil {
		t.Fatalf("undone: %s %v", j.State, f.app(t, "jellyfin")["installed_version"])
	}

	// Again, and kept.
	mod.checkNewer(context.Background())
	f.job(t, "apps.selfupdate", map[string]any{"id": "jellyfin", "version": "12.1.1"})
	j = f.job(t, "apps.keep", map[string]any{"id": "jellyfin"})
	if j.State != "done" || f.app(t, "jellyfin")["installed_version"] != "12.1.1" || f.app(t, "jellyfin")["undo"] != nil {
		t.Fatalf("kept: %s", j.State)
	}
}

/* One that doesn't answer is put back without being asked; and after 14
 * days the way back goes by itself. */
func TestAnUpdateThatDoesntAnswerIsPutBack(t *testing.T) {
	f, ops, mod := newerFixture(t, false)
	mod.checkNewer(context.Background())
	j := f.job(t, "apps.selfupdate", map[string]any{"id": "jellyfin", "version": "12.1.1"})
	if j.State != "failed" || !strings.Contains(j.Problem, "Jellyfin 12.1.1 didn't answer in five minutes, so Jellyfin is back at 12.1") {
		t.Fatalf("not answering: %s %q", j.State, j.Problem)
	}
	if !strings.HasSuffix(strings.Join(ops.asked, "\n"), "undo jellyfin") || f.app(t, "jellyfin")["installed_version"] != "12.1" {
		t.Errorf("put back: %v", ops.asked)
	}
}

func TestTheWayBackGoesAfterFourteenDays(t *testing.T) {
	f, ops, mod := newerFixture(t, true)
	past := time.Now().Add(-time.Hour)
	b, _ := json.Marshal([]apps.Undo{{App: "jellyfin", FromVersion: "12.0", ToVersion: "12.1", At: past.Add(-14 * 24 * time.Hour), Until: past}})
	os.WriteFile(apps.UndoFile(f.ops.dataRoot), b, 0o644)
	mod.tidyUndos()
	j := f.wait(t)
	if j.State != "done" || j.By != "the panel" || !strings.HasSuffix(strings.Join(ops.asked, "\n"), "keep jellyfin") {
		t.Errorf("after 14 days: %s %s %v", j.State, j.By, ops.asked)
	}
}
