package main

import (
	"errors"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/modreg"
	"panel/internal/modstate"
	"panel/internal/supervise"
)

type fakeGroup struct {
	running  map[string]bool
	starts   []string
	stops    []string
	failStop int // how many Stop calls fail before one works
}

func (f *fakeGroup) Has(n string) bool { return f.running[n] }
func (f *fakeGroup) Start(c *supervise.Child) error {
	f.running[c.Name] = true
	f.starts = append(f.starts, c.Name)
	return nil
}
func (f *fakeGroup) Stop(n string, _ time.Duration) error {
	if f.failStop > 0 {
		f.failStop--
		return errors.New("did not stop")
	}
	delete(f.running, n)
	f.stops = append(f.stops, n)
	return nil
}

func watchFixture(t *testing.T, forced map[string]bool) (*moduleWatch, *fakeGroup, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	g := &fakeGroup{running: map[string]bool{"mod-fw": true, "mod-vpn": true}}
	mk := func(id string, base bool) *modreg.Module {
		return &modreg.Module{Manifest: modreg.Manifest{ID: id, Base: base}}
	}
	w := &moduleWatch{
		path:   path,
		mods:   []*modreg.Module{mk("fw", true), mk("vpn", false)},
		forced: forced,
		group:  g,
		child:  func(m *modreg.Module) *supervise.Child { return &supervise.Child{Name: "mod-" + m.ID} },
		logger: log.New(io.Discard, "", 0),
	}
	return w, g, path
}

// Enabling and disabling in the state file starts and stops the daemon,
// with no restart of anything else.
func TestTheWatchFollowsTheStateFile(t *testing.T) {
	w, g, path := watchFixture(t, map[string]bool{})
	w.tick()
	if len(g.starts)+len(g.stops) != 0 {
		t.Fatalf("no state file, everything running: nothing should change (%v %v)", g.starts, g.stops)
	}

	modstate.Save(path, modstate.File{Modules: map[string]modstate.Entry{"vpn": {Enabled: false}}})
	w.tick()
	if g.running["mod-vpn"] || len(g.stops) != 1 {
		t.Fatalf("disabling did not stop the daemon: stops=%v", g.stops)
	}
	if !g.running["mod-fw"] {
		t.Error("stopping vpn stopped the firewall")
	}
	w.tick()
	if len(g.stops) != 1 {
		t.Error("an unchanged file stopped something again")
	}

	modstate.Save(path, modstate.File{Modules: map[string]modstate.Entry{"vpn": {Enabled: true}}})
	w.tick()
	if !g.running["mod-vpn"] {
		t.Fatal("enabling did not start the daemon")
	}
}

// A base module is never stopped by the file, and a module panel.conf
// forces off is never started by it.
func TestTheWatchHonoursBaseAndPanelConf(t *testing.T) {
	w, g, path := watchFixture(t, map[string]bool{"vpn": true})
	delete(g.running, "mod-vpn")
	modstate.Save(path, modstate.File{Modules: map[string]modstate.Entry{
		"fw": {Enabled: false}, "vpn": {Enabled: true}}})
	w.tick()
	if !g.running["mod-fw"] {
		t.Error("the state file stopped a base module")
	}
	if g.running["mod-vpn"] {
		t.Error("the state file started a module panel.conf forces off")
	}
}

// A stop that fails is tried again on the next tick, not only when the
// file next changes -- which may be never.
func TestAFailedStopIsRetried(t *testing.T) {
	w, g, path := watchFixture(t, map[string]bool{})
	g.failStop = 1
	modstate.Save(path, modstate.File{Modules: map[string]modstate.Entry{"vpn": {Enabled: false}}})
	w.tick()
	if !g.running["mod-vpn"] {
		t.Fatal("the fake did not fail as arranged")
	}
	w.tick()
	if g.running["mod-vpn"] {
		t.Error("a failed stop was not retried with the file unchanged")
	}
}

// A group has no daemon: the master never tries to start one for it, and
// so never logs it as missing or marks it failed (1.96.0).
func TestTheMasterRunsNothingForAGroup(t *testing.T) {
	all := []*modreg.Module{
		{Manifest: modreg.Manifest{ID: "router", Group: true}},
		{Manifest: modreg.Manifest{ID: "dns", PartOf: "router"}},
		{Manifest: modreg.Manifest{ID: "vpn"}},
	}
	var ids []string
	for _, m := range daemonModules(all) {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "dns,vpn" {
		t.Errorf("daemons for %v", ids)
	}
}
