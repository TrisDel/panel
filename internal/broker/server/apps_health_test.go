package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/* The image's own health check off (1.132.0, decision 177): an app
 * installed before -- its unit without "# panel-health: none" -- is set up
 * again once, a minute after the panel starts, and its unit then runs it
 * with --health-cmd=none; after that it is left alone. */
func TestAnAppInstalledBeforeLosesItsImagesHealthCheckOnce(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "syncthing")
	var m *appsModule
	var ops *appOps
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		c.onModule = func(x *appsModule) { m = x }
		ops = o
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	f.on(t)
	f.job(t, "apps.install", map[string]any{"id": "syncthing",
		"account": map[string]string{"user": "anna", "password": "correct horse battery"}})
	unitPath := filepath.Join(f.unit, "panel-syncthing.service")
	unit := func() string { b, _ := os.ReadFile(unitPath); return string(b) }
	if !strings.Contains(unit(), " --health-cmd=none ") || !strings.Contains(unit(), "# panel-health: none\n") {
		t.Fatalf("a new install's unit:\n%s", unit())
	}
	if b := m.unitsBehind(); len(b) != 0 {
		t.Fatalf("a new install is behind: %v", b)
	}
	// As 1.131.0 wrote it.
	old := strings.Replace(strings.Replace(unit(), "# panel-health: none\n", "", 1), " --health-cmd=none", "", 1)
	os.WriteFile(unitPath, []byte(old), 0o644)
	if b := m.unitsBehind(); len(b) != 1 || b[0].app.ID != "syncthing" || b[0].action != "unit" {
		t.Fatalf("behind: %v", b)
	}
	m.followUnits()
	if j := f.wait(t); j.Action != "unit" || j.State != "done" || j.By != "the panel" ||
		j.Steps[0].Text != "Running Syncthing without its image's own health check" {
		t.Errorf("the job: %+v", j)
	}
	if !strings.Contains(unit(), " --health-cmd=none ") {
		t.Fatalf("not rewritten:\n%s", unit())
	}
	before := ops.said()
	m.followUnits()
	if ops.said() != before {
		t.Errorf("rewritten again: %s", ops.said())
	}
}

/* The name servers waited for (1.137.0, decision 194): an app installed
 * before -- its unit without "# panel-dns: wait" -- is set up again once,
 * a minute after the panel starts, and then waits; after that it is left
 * alone. */
func TestAnAppInstalledBeforeWaitsForTheNameServersOnce(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "syncthing")
	var m *appsModule
	var ops *appOps
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		c.onModule = func(x *appsModule) { m = x }
		ops = o
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	f.on(t)
	f.job(t, "apps.install", map[string]any{"id": "syncthing",
		"account": map[string]string{"user": "anna", "password": "correct horse battery"}})
	unitPath := filepath.Join(f.unit, "panel-syncthing.service")
	unit := func() string { b, _ := os.ReadFile(unitPath); return string(b) }
	if !strings.Contains(unit(), "# panel-dns: wait\n") || !strings.Contains(unit(), "grep -qs '^nameserver' /etc/resolv.conf") {
		t.Fatalf("a new install's unit:\n%s", unit())
	}
	// As 1.136.0 wrote it.
	var kept []string
	for _, l := range strings.Split(unit(), "\n") {
		if l != "# panel-dns: wait" && !strings.Contains(l, "/etc/resolv.conf") {
			kept = append(kept, l)
		}
	}
	os.WriteFile(unitPath, []byte(strings.Join(kept, "\n")), 0o644)
	if b := m.unitsBehind(); len(b) != 1 || b[0].app.ID != "syncthing" || b[0].action != "unit" {
		t.Fatalf("behind: %v", b)
	}
	m.followUnits()
	if j := f.wait(t); j.Action != "unit" || j.State != "done" ||
		j.Steps[0].Text != "Having Syncthing wait for the network's name servers at its start" {
		t.Errorf("the job: %+v", j)
	}
	if !strings.Contains(unit(), "/etc/resolv.conf") {
		t.Fatalf("not rewritten:\n%s", unit())
	}
	before := ops.said()
	m.followUnits()
	if ops.said() != before {
		t.Errorf("rewritten again: %s", ops.said())
	}
}

/* The panel's AppArmor profile (1.192.1): where the machine has AppArmor,
 * an app's unit without it -- Jellyfin died at its page on Debian 13 under
 * podman's -- is set up again once; one with it where the machine no
 * longer has AppArmor too, as podman would refuse to start it. */
func TestAnAppIsRunUnderThePanelsAppArmorProfileOnce(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "syncthing")
	var m *appsModule
	var ops *appOps
	on := false
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		c.onModule = func(x *appsModule) { m = x }
		c.AppArmorOn = func() bool { return on }
		ops = o
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	f.on(t)
	f.job(t, "apps.install", map[string]any{"id": "syncthing",
		"account": map[string]string{"user": "anna", "password": "correct horse battery"}})
	unitPath := filepath.Join(f.unit, "panel-syncthing.service")
	unit := func() string { b, _ := os.ReadFile(unitPath); return string(b) }
	if b := m.unitsBehind(); len(b) != 0 || strings.Contains(unit(), "apparmor") {
		t.Fatalf("no AppArmor, and behind: %v\n%s", b, unit())
	}
	on, ops.aa = true, "panel-app"
	if b := m.unitsBehind(); len(b) != 1 || b[0].app.ID != "syncthing" || b[0].action != "unit" {
		t.Fatalf("behind: %v", b)
	}
	m.followUnits()
	if j := f.wait(t); j.State != "done" || j.Steps[0].Text != "Running Syncthing under the panel's AppArmor profile" {
		t.Errorf("the job: %+v", j)
	}
	if !strings.Contains(unit(), " --security-opt=apparmor=panel-app ") || len(m.unitsBehind()) != 0 {
		t.Fatalf("not rewritten:\n%s", unit())
	}
	// A unit of 1.192.1's profile, which named no revision: set up again, once.
	os.WriteFile(unitPath, []byte(strings.Replace(unit(), "# panel-apparmor: panel-app r2", "# panel-apparmor: panel-app", 1)), 0o644)
	if b := m.unitsBehind(); len(b) != 1 || !strings.Contains(b[0].step, "as it is now") {
		t.Fatalf("an older profile's unit: %v", b)
	}
	m.followUnits()
	f.wait(t)
	if !strings.Contains(unit(), "# panel-apparmor: panel-app r2\n") || len(m.unitsBehind()) != 0 {
		t.Fatalf("not rewritten:\n%s", unit())
	}
	// AppArmor gone from the machine: rewritten without.
	on, ops.aa = false, ""
	if b := m.unitsBehind(); len(b) != 1 || !strings.Contains(b[0].step, "without AppArmor") {
		t.Fatalf("behind: %v", b)
	}
}
