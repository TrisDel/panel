package server

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/backup"
	"panel/internal/broker/proto"
)

// restoreWith applies a restore whose backup has these module choices.
func restoreWith(t *testing.T, g *ModuleGate, dir string, want map[string]bool, lan string) (backup.Sources, backup.RestoreConfig) {
	t.Helper()
	conf := filepath.Join(dir, "panel.conf")
	os.WriteFile(conf, []byte("lan_iface = eth0\n"), 0o600)
	src := backup.Sources{PanelConf: conf}
	rc := backup.RestoreConfig{WorkDir: filepath.Join(dir, "restore")}
	c := &backup.Contents{Host: "old", PanelConf: "lan_iface = eth1\n", Modules: want,
		DHCPModel: []byte(`{"router":"192.168.7.1"}`)}
	if _, err := backup.ApplyRestore(c, src, rc, lan, "tester", time.Minute,
		backup.NewModulePlan(c, g.Choices(), lan)); err != nil {
		t.Fatal(err)
	}
	return src, rc
}

func planOf(t *testing.T, rc backup.RestoreConfig) *backup.ModulePlan {
	t.Helper()
	p, err := backup.LoadModulePlan(rc)
	if err != nil || p == nil {
		t.Fatalf("the plan: %v, %v", p, err)
	}
	return p
}

/* After the restart the modules are switched as the backup has them --
 * one lacking its packages through the install job, before Keep -- and an
 * undo switches them back, leaving the packages (decision 225). */
func TestARestoreSwitchesTheModulesAndAnUndoSwitchesThemBack(t *testing.T) {
	f := newInstallFixture(t)
	ctx := context.Background()
	f.gate.set(ctx, proto.Actor{User: "x"}, "vpn", false)
	if f.gate.Enabled("vpn") || !f.gate.Enabled("other") {
		t.Fatal("the machine before the restore")
	}
	/* Through the install job, it is switched on as a restore switches:
	 * with the plan's options (Router's LAN, when it is Router). */
	var how []SetOptions
	f.gate.SetHooks("vpn", ModuleHooks{EnableFirst: func(ctx context.Context, _ proto.Actor) error {
		how = append(how, SetOptionsOf(ctx))
		return nil
	}})
	src, rc := restoreWith(t, f.gate, t.TempDir(), map[string]bool{"vpn": true, "other": false, "fw": false}, "")
	m := NewRestoreModules(f.gate, rc.WorkDir, log.New(io.Discard, "", 0))
	m.SetInstaller(f.in)
	m.Wait = 10 * time.Millisecond

	// The base module is not a choice: the backup's false is not acted on.
	if _, ok := planOf(t, rc).Want["fw"]; ok {
		t.Error("a base module is in the plan")
	}
	m.Pass(ctx)
	if !f.gate.Enabled("vpn") || f.gate.Enabled("other") || !f.gate.Enabled("fw") {
		t.Fatalf("after the restore: vpn %v, other %v, fw %v", f.gate.Enabled("vpn"), f.gate.Enabled("other"), f.gate.Enabled("fw"))
	}
	if !f.installed(t)["wireguard-tools"] {
		t.Error("VPN's package was not installed")
	}
	if len(how) != 1 || !how[0].Restore {
		t.Errorf("switched on by the job with %+v", how)
	}
	if j := f.in.Current(); j == nil || j.By != "the restore" || j.Module != "vpn" {
		t.Errorf("the job: %+v", j)
	}
	if p := planOf(t, rc); p.State != backup.PlanApplied || len(p.Problems) != 0 {
		t.Errorf("the plan after: %+v", p)
	}
	st := m.State()
	if st["state"] != backup.PlanApplied || strings.Join(st["on"].([]string), ",") != "VPN" ||
		strings.Join(st["off"].([]string), ",") != "Other" {
		t.Errorf("what the restore card is told: %v", st)
	}
	// A second pass has nothing to do.
	m.Pass(ctx)
	if !f.gate.Enabled("vpn") {
		t.Error("a second pass switched something")
	}

	if err := backup.UndoRestore(src, rc); err != nil {
		t.Fatal(err)
	}
	m.Pass(ctx)
	if f.gate.Enabled("vpn") || !f.gate.Enabled("other") {
		t.Errorf("after the undo: vpn %v, other %v", f.gate.Enabled("vpn"), f.gate.Enabled("other"))
	}
	if !f.installed(t)["wireguard-tools"] {
		t.Error("the undo removed the package")
	}
	if p := planOf(t, rc); p.State != backup.PlanUndone {
		t.Errorf("the plan after the undo: %q", p.State)
	}
	if st := m.State(); strings.Join(st["off"].([]string), ",") != "VPN" {
		t.Errorf("what the card is told after the undo: %v", st)
	}
}

// fakeRouterGate is a gate with Router (and the Firewall it requires) and two plain modules.
func fakeRouterGate(t *testing.T) *ModuleGate {
	t.Helper()
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "status"), []byte("Package: iproute2\nStatus: install ok installed\n\n"), 0o644)
	return NewModuleGate(ModulesConfig{
		StatePath: filepath.Join(root, "modules", "state.json"),
		Modules: []ModuleInfo{
			{ID: "router", Name: "Router", Group: true, Requires: []string{"firewall"}},
			{ID: "dns", Name: "DNS", PartOf: "router"},
			{ID: "firewall", Name: "Firewall"},
			{ID: "a", Name: "A"},
			{ID: "b", Name: "B"},
		},
		DpkgStatus: filepath.Join(root, "status"),
		Logger:     log.New(io.Discard, "", 0),
	})
}

/* Router is switched on the backup's LAN port, at the backup's address,
 * with nobody's session in it, and its firewall change is kept: the
 * restore's Keep decides. Switched off, its LAN port keeps its address --
 * and what requires another goes off first. */
func TestARestoreSwitchesRouterWithTheBackupsLAN(t *testing.T) {
	g := fakeRouterGate(t)
	ctx := context.Background()
	for _, id := range []string{"router", "firewall"} {
		g.set(ctx, proto.Actor{User: "x"}, id, false)
	}
	var opts []SetOptions
	kept := 0
	g.SetHooks("router", ModuleHooks{
		EnableFirst: func(ctx context.Context, _ proto.Actor) error { opts = append(opts, SetOptionsOf(ctx)); return nil },
		CheckDisable: func(ctx context.Context, _ proto.Actor) string {
			opts = append(opts, SetOptionsOf(ctx))
			return ""
		},
		KeepSwitch: func(context.Context) error { kept++; return nil },
	})
	src, rc := restoreWith(t, g, t.TempDir(), map[string]bool{"router": true, "a": true}, "")
	m := NewRestoreModules(g, rc.WorkDir, log.New(io.Discard, "", 0))
	m.Pass(ctx)
	if !g.Enabled("router") || !g.Enabled("firewall") || !g.Enabled("dns") {
		t.Fatalf("router %v, firewall %v, dns %v", g.Enabled("router"), g.Enabled("firewall"), g.Enabled("dns"))
	}
	if len(opts) != 1 || opts[0].LanIface != "eth1" || opts[0].LanAddr != "192.168.7.1" || !opts[0].Restore {
		t.Errorf("switched on with %+v", opts)
	}
	if kept != 1 {
		t.Errorf("its firewall change was kept %d times", kept)
	}

	if err := backup.UndoRestore(src, rc); err != nil {
		t.Fatal(err)
	}
	m.Pass(ctx)
	if g.Enabled("router") || g.Enabled("firewall") || !g.Enabled("a") {
		t.Errorf("after the undo: router %v, firewall %v, a %v", g.Enabled("router"), g.Enabled("firewall"), g.Enabled("a"))
	}
	if len(opts) != 2 || opts[1].LAN != "keep" || !opts[1].Restore {
		t.Errorf("switched off with %+v", opts)
	}
	if kept != 2 {
		t.Errorf("switching off was kept %d times in all", kept)
	}
}

/* A module that will not switch says why, with the restore, and the
 * others are switched all the same. */
func TestAModuleThatWillNotSwitchSaysWhy(t *testing.T) {
	g := fakeRouterGate(t)
	ctx := context.Background()
	g.set(ctx, proto.Actor{User: "x"}, "a", false)
	g.set(ctx, proto.Actor{User: "x"}, "b", false)
	g.SetHooks("a", ModuleHooks{EnableFirst: func(context.Context, proto.Actor) error {
		return errors.New("there is no radio")
	}})
	_, rc := restoreWith(t, g, t.TempDir(), map[string]bool{"a": true, "b": true}, "")
	m := NewRestoreModules(g, rc.WorkDir, log.New(io.Discard, "", 0))
	m.Pass(ctx)
	if g.Enabled("a") || !g.Enabled("b") {
		t.Errorf("a %v, b %v", g.Enabled("a"), g.Enabled("b"))
	}
	p := planOf(t, rc)
	if p.State != backup.PlanApplied || p.Problems["a"] != "not switched: there is no radio" {
		t.Errorf("the plan: %+v", p)
	}
	if st := m.State(); st["problems"].(map[string]string)["A"] != "not switched: there is no radio" {
		t.Errorf("the card is told %v", st)
	}
}

/* An undo while the modules are being switched stops it, and what was
 * switched goes back. */
func TestAnUndoWhileSwitchingStopsAndGoesBack(t *testing.T) {
	g := fakeRouterGate(t)
	ctx := context.Background()
	g.set(ctx, proto.Actor{User: "x"}, "a", false)
	g.set(ctx, proto.Actor{User: "x"}, "b", false)
	dir := t.TempDir()
	var src backup.Sources
	var rc backup.RestoreConfig
	g.SetHooks("a", ModuleHooks{EnableFirst: func(context.Context, proto.Actor) error {
		if err := backup.UndoRestore(src, rc); err != nil {
			t.Error(err)
		}
		return nil
	}})
	src, rc = restoreWith(t, g, dir, map[string]bool{"a": true, "b": true}, "")
	m := NewRestoreModules(g, rc.WorkDir, log.New(io.Discard, "", 0))
	m.Pass(ctx)
	if g.Enabled("a") || g.Enabled("b") {
		t.Errorf("a %v, b %v: the undo did not stop it", g.Enabled("a"), g.Enabled("b"))
	}
	if p := planOf(t, rc); p.State != backup.PlanUndone {
		t.Errorf("the plan: %q", p.State)
	}
}

// The undo verb switches them back at once, not at the next start.
func TestTheUndoVerbKicksTheModules(t *testing.T) {
	m := &RestoreModules{kick: make(chan struct{}, 1)}
	m.Kick()
	m.Kick() // a second is not queued behind the first
	select {
	case <-m.kick:
	default:
		t.Fatal("not kicked")
	}
	select {
	case <-m.kick:
		t.Fatal("kicked twice")
	default:
	}
	var none *RestoreModules
	none.Kick()
	if none.State() != nil {
		t.Error("no restore modules, and a state")
	}
}
