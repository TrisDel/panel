package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/* Plex installed before 1.189.1 -- its unit without "# panel-stale: cleared"
 * -- is set up again once, a minute after the panel starts, and then
 * clears its PID file before every start; after that it is left alone. The
 * operator's Plex restarted over a thousand times after a reboot that did
 * not wait for it: "Plex Media Server is already running. Will not start". */
func TestPlexInstalledBeforeClearsItsPIDFileOnce(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "plex")
	fp := newFakePlex(t)
	var m *appsModule
	var ops *appOps
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		urls := map[string]string{}
		for k, v := range c.URLs {
			urls[k] = v
		}
		urls["plex"] = fp.URL
		c.URLs = urls
		c.onModule = func(x *appsModule) { m = x }
		ops = o
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	f.on(t)
	if j := f.job(t, "apps.install", map[string]any{"id": "plex"}); j.State != "done" {
		t.Fatalf("install: %s %s", j.Problem, stepTexts(j))
	}
	unitPath := filepath.Join(f.unit, "panel-plex.service")
	unit := func() string { b, _ := os.ReadFile(unitPath); return string(b) }
	if !strings.Contains(unit(), "# panel-stale: cleared\n") || !strings.Contains(unit(), "panel-stale ") ||
		!strings.Contains(unit(), "plexmediaserver.pid") {
		t.Fatalf("a new install's unit:\n%s", unit())
	}
	// As 1.189.0 wrote it.
	var kept []string
	for _, l := range strings.Split(unit(), "\n") {
		if l != "# panel-stale: cleared" && !strings.Contains(l, "panel-stale ") {
			kept = append(kept, l)
		}
	}
	os.WriteFile(unitPath, []byte(strings.Join(kept, "\n")), 0o644)
	if b := m.unitsBehind(); len(b) != 1 || b[0].app.ID != "plex" || b[0].action != "unit" {
		t.Fatalf("behind: %v", b)
	}
	m.followUnits()
	if j := f.wait(t); j.Action != "unit" || j.State != "done" ||
		j.Steps[0].Text != "Having Plex clear what an unclean stop leaves behind" {
		t.Errorf("the job: %+v", j)
	}
	if !strings.Contains(unit(), "plexmediaserver.pid") {
		t.Fatalf("not rewritten:\n%s", unit())
	}
	before := ops.said()
	m.followUnits()
	if ops.said() != before || len(m.unitsBehind()) != 0 {
		t.Errorf("rewritten again: %s", ops.said())
	}
}
