package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/modstate"
)

/* The module machinery, 1.92.0. See module_verbs.go. */

const dpkgWithWireguard = `Package: wireguard-tools
Status: install ok installed
Version: 1.0.20210914-1

Package: openresolv
Status: deinstall ok config-files
Version: 3.12.0-3
`

type gateFixture struct {
	gate  *ModuleGate
	state string
	dpkg  string
}

func newGateFixture(t *testing.T, mods []ModuleInfo) gateFixture {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	dir := t.TempDir()
	f := gateFixture{
		state: filepath.Join(dir, "modules", "state.json"),
		dpkg:  filepath.Join(dir, "status"),
	}
	if err := os.WriteFile(f.dpkg, []byte(dpkgWithWireguard), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gate = NewModuleGate(ModulesConfig{
		StatePath: f.state, Modules: mods, DpkgStatus: f.dpkg,
		Logger: log.New(io.Discard, "", 0),
	})
	return f
}

func standardModules() []ModuleInfo {
	return []ModuleInfo{
		{ID: "fw", Name: "Firewall", Base: true},
		{ID: "vpn", Name: "VPN", Packages: []string{"wireguard-tools"}},
	}
}

func setModule(t *testing.T, g *ModuleGate, id string, on bool, actor proto.Actor) map[string]any {
	t.Helper()
	return g.set(context.Background(), actor, id, on)
}

// The property step 1 of design/appliances.md exists for: a disabled
// module's verbs do not run, and the verb table is unchanged by it.
func TestADisabledModulesVerbsAnswerNotEnabled(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	ran := 0
	reg := NewRegistry()
	reg.Add(&Verb{Name: "vpn.thing", Module: "vpn", Run: func(context.Context, proto.Request) (any, error) {
		ran++
		return map[string]any{"ok": true}, nil
	}})
	reg.Add(&Verb{Name: "fw.thing", Module: "fw", Run: okRun})
	reg.Add(&Verb{Name: "core.thing", Module: "core", Run: okRun})

	srv := testServer(t, reg, []Caller{{UID: 0, Module: "vpn"}, {UID: 0, Module: "fw"}})
	srv.cfg.Enter = fx.gate.Enter

	if resp := srv.dispatch(0, []string{"vpn"}, proto.Request{ID: "1", Verb: "vpn.thing"}); !resp.OK {
		t.Fatalf("an enabled module's verb was refused: %+v", resp.Error)
	}
	if got := setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice"}); got["ok"] != true {
		t.Fatalf("disabling was refused: %v", got)
	}

	before := ran
	resp := srv.dispatch(0, []string{"vpn"}, proto.Request{ID: "2", Verb: "vpn.thing"})
	if resp.OK {
		t.Fatal("a disabled module's verb ran")
	}
	if resp.Error.Code != proto.CodeNotEnabled {
		t.Errorf("code = %s, want %s", resp.Error.Code, proto.CodeNotEnabled)
	}
	if ran != before {
		t.Error("the verb's Run was reached for a disabled module")
	}
	// Nothing else is affected.
	for _, v := range []string{"fw.thing", "core.thing"} {
		if resp := srv.dispatch(0, []string{"vpn", "fw"}, proto.Request{ID: "3", Verb: v}); !resp.OK {
			t.Errorf("%s was refused while only vpn is disabled: %+v", v, resp.Error)
		}
	}
	if _, ok := reg.Lookup("vpn.thing"); !ok {
		t.Error("disabling removed the verb from the table; it must only be gated")
	}

	if got := setModule(t, fx.gate, "vpn", true, proto.Actor{User: "alice"}); got["ok"] != true {
		t.Fatalf("enabling was refused: %v", got)
	}
	if resp := srv.dispatch(0, []string{"vpn"}, proto.Request{ID: "4", Verb: "vpn.thing"}); !resp.OK {
		t.Fatalf("enabling again did not let the verb through: %+v", resp.Error)
	}
}

// Recorded, so a broker restart -- and the master, which reads the same
// file -- sees what was chosen.
func TestTheChoiceSurvivesARestart(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice"})

	again := NewModuleGate(ModulesConfig{StatePath: fx.state, Modules: standardModules(),
		DpkgStatus: fx.dpkg, Logger: log.New(io.Discard, "", 0)})
	if again.Enabled("vpn") {
		t.Fatal("the VPN came back enabled after a restart")
	}
	f, err := modstate.Load(fx.state)
	if err != nil {
		t.Fatal(err)
	}
	if e := f.Modules["vpn"]; e.Enabled || e.By != "alice" || e.Changed.IsZero() {
		t.Errorf("the file does not say who disabled it and when: %+v", e)
	}
}

// Absent means on: an upgrade from a panel with no state file changes
// nothing about what runs.
func TestNoStateFileMeansEverythingIsOn(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	for _, id := range []string{"fw", "vpn"} {
		if !fx.gate.Enabled(id) {
			t.Errorf("%s is off with no state file", id)
		}
	}
}

func TestABaseModuleCannotBeDisabled(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	got := setModule(t, fx.gate, "fw", false, proto.Actor{User: "alice"})
	if got["ok"] != false {
		t.Fatalf("a base module was disabled: %v", got)
	}
	if !fx.gate.Enabled("fw") {
		t.Error("the refusal disabled it anyway")
	}
	// And a hand-edited file cannot do what the verb refused.
	modstate.Save(fx.state, modstate.File{Modules: map[string]modstate.Entry{"fw": {Enabled: false}}})
	again := NewModuleGate(ModulesConfig{StatePath: fx.state, Modules: standardModules(),
		DpkgStatus: fx.dpkg, Logger: log.New(io.Discard, "", 0)})
	if !again.Enabled("fw") {
		t.Error("the state file turned off a base module")
	}
}

// panel.conf's modules_disabled wins, over this page and over base.
func TestPanelConfWins(t *testing.T) {
	mods := standardModules()
	mods[0].ForcedOff = true // fw, base
	mods[1].ForcedOff = true // vpn
	fx := newGateFixture(t, mods)
	if fx.gate.Enabled("fw") || fx.gate.Enabled("vpn") {
		t.Fatal("a module forced off in panel.conf is enabled")
	}
	got := setModule(t, fx.gate, "vpn", true, proto.Actor{User: "alice"})
	if got["ok"] != false || !strings.Contains(got["problem"].(string), "panel.conf") {
		t.Fatalf("enabling a module panel.conf turns off should be refused and say why: %v", got)
	}
}

// Enabling a module whose packages are not there would give a page that
// fails at every click. Refused, naming the package.
func TestEnablingIsRefusedWhenAPackageIsMissing(t *testing.T) {
	mods := []ModuleInfo{{ID: "vpn", Name: "VPN", Packages: []string{"wireguard-tools", "openresolv"}}}
	fx := newGateFixture(t, mods)
	setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice"})

	got := setModule(t, fx.gate, "vpn", true, proto.Actor{User: "alice"})
	if got["ok"] != false {
		t.Fatalf("enabled with openresolv only in config-files state: %v", got)
	}
	p, _ := got["problem"].(string)
	if !strings.Contains(p, "openresolv") || strings.Contains(p, "wireguard-tools") {
		t.Errorf("the refusal should name exactly what is missing: %q", p)
	}
	if fx.gate.Enabled("vpn") {
		t.Error("refused, and enabled anyway")
	}

	st := fx.gate.states(context.Background())
	if len(st) != 1 || len(st[0].Packages) != 2 ||
		!st[0].Packages[0].Installed || st[0].Packages[1].Installed {
		t.Errorf("the state does not say which package is installed: %+v", st)
	}
}

// A disable whose hook fails leaves the module on: a module reported off
// while its work carries on is what the hooks exist to prevent.
func TestAFailedDisableLeavesTheModuleEnabled(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	fx.gate.SetHooks("vpn", ModuleHooks{
		Disable: func(context.Context) error { return errors.New("the tunnel is still up") },
	})
	got := setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice"})
	if got["ok"] != false {
		t.Fatalf("reported disabled when stopping failed: %v", got)
	}
	if !fx.gate.Enabled("vpn") {
		t.Error("the module was left disabled after its hook failed")
	}
	if _, err := os.Stat(fx.state); err == nil {
		f, _ := modstate.Load(fx.state)
		if e, ok := f.Modules["vpn"]; ok && !e.Enabled {
			t.Error("the file records a disable that did not happen")
		}
	}
}

// While a disable is running, the module's verbs are already refused, so
// nothing can bring the tunnel back up behind the hook taking it down.
func TestVerbsAreRefusedWhileTheDisableRuns(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	var during bool
	fx.gate.SetHooks("vpn", ModuleHooks{
		Disable: func(context.Context) error { during = fx.gate.Enabled("vpn"); return nil },
	})
	setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice"})
	if during {
		t.Error("the module read as enabled while it was being disabled")
	}
}

func TestTheSetVerbValidatesItsArguments(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	reg := NewRegistry()
	RegisterModuleVerbs(reg, fx.gate)
	v, _ := reg.Lookup("core.modules.set")
	for _, bad := range []string{`{}`, `{"id":"vpn"}`, `{"id":"../x","enabled":true}`, `[]`} {
		if err := v.Validate(json.RawMessage(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if err := v.Validate(json.RawMessage(`{"id":"vpn","enabled":false}`)); err != nil {
		t.Errorf("a good request was refused: %v", err)
	}
}

/* --- the VPN's own hooks ------------------------------------------------ */

// fakeWG gives wg and wg-quick that keep "up" in a file, so the hooks can
// be run for real without touching the machine.
func fakeWG(t *testing.T) (wg, wgQuick, upFile string) {
	t.Helper()
	dir := t.TempDir()
	upFile = filepath.Join(dir, "up")
	wg = filepath.Join(dir, "wg")
	wgQuick = filepath.Join(dir, "wg-quick")
	os.WriteFile(wg, []byte("#!/bin/sh\n[ -e '"+upFile+"' ]\n"), 0o755)
	os.WriteFile(wgQuick, []byte("#!/bin/sh\ncase \"$1\" in\n"+
		"up) touch '"+upFile+"' ;;\ndown) rm -f '"+upFile+"' ;;\nesac\n"), 0o755)
	return
}

func vpnFixture(t *testing.T, addresses string) (*Registry, gateFixture, WireguardConfig, string) {
	t.Helper()
	wg, wgQuick, up := fakeWG(t)
	fx := newGateFixture(t, standardModules())
	dir := t.TempDir()
	cfg := WireguardConfig{
		Dir: filepath.Join(dir, "wireguard"), Interface: "wgtest",
		StateDir: filepath.Join(dir, "state"), WgQuickPath: wgQuick, WgPath: wg,
		Gate: fx.gate, Logger: log.New(io.Discard, "", 0),
		// Not this machine's routing table: the ranges decide, here.
		RouteVia: func(context.Context, netip.Addr) (string, error) { return "eth1", nil },
	}
	os.MkdirAll(cfg.Dir, 0o700)
	os.MkdirAll(cfg.StateDir, 0o700)
	os.WriteFile(filepath.Join(cfg.Dir, "wgtest.conf"), []byte("[Interface]\n"), 0o600)
	model := `{"version":1,"interface":"wgtest","addresses":[` + addresses + `]}`
	os.WriteFile(filepath.Join(cfg.StateDir, "model.json"), []byte(model), 0o600)
	reg := NewRegistry()
	if err := RegisterWireguardVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	return reg, fx, cfg, up
}

// Disabling the VPN from a session carried BY the VPN would cut that
// session off, with nothing left able to undo it.
func TestDisablingTheVPNFromInsideTheTunnelIsRefused(t *testing.T) {
	_, fx, _, up := vpnFixture(t, `"10.8.0.1/24"`)
	os.WriteFile(up, nil, 0o644)

	got := setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice", RemoteAddr: "10.8.0.2"})
	if got["ok"] != false || !strings.Contains(got["problem"].(string), "cut you off") {
		t.Fatalf("disabling from inside the tunnel was not refused: %v", got)
	}
	if _, err := os.Stat(up); err != nil {
		t.Error("the tunnel was taken down anyway")
	}
	if !fx.gate.Enabled("vpn") {
		t.Error("the module was disabled anyway")
	}

	// From the LAN it goes ahead.
	got = setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice", RemoteAddr: "192.168.1.20"})
	if got["ok"] != true {
		t.Fatalf("disabling from the LAN was refused: %v", got)
	}
}

/* The operator's Pi (1.92.7): the tunnel is a CLIENT of a server, "Qfast".
 * The Pi's tunnel address is a /32 and the one peer is allowed everything,
 * so no address range said anything about 10.0.5.134 -- the operator's
 * laptop on the far side -- and the disable went ahead and cut them off.
 * What decides it is where the reply goes: through the tunnel. */
// clientTunnelFixture is the operator's Pi: a client tunnel whose one peer,
// the server, is allowed everything; 10.0.5.x is reached through it.
func clientTunnelFixture(t *testing.T) (*Registry, gateFixture, string) {
	t.Helper()
	wg, wgQuick, up := fakeWG(t)
	fx := newGateFixture(t, standardModules())
	dir := t.TempDir()
	cfg := WireguardConfig{
		Dir: filepath.Join(dir, "wireguard"), Interface: "wgtest",
		StateDir: filepath.Join(dir, "state"), WgQuickPath: wgQuick, WgPath: wg,
		Gate: fx.gate, Logger: log.New(io.Discard, "", 0),
		// The kernel's answer on the Pi: 10.0.5.x through the tunnel,
		// the LAN out of its own interface.
		RouteVia: func(_ context.Context, a netip.Addr) (string, error) {
			if strings.HasPrefix(a.String(), "10.0.5.") {
				return "wgtest", nil
			}
			return "eth1", nil
		},
	}
	os.MkdirAll(cfg.Dir, 0o700)
	os.MkdirAll(cfg.StateDir, 0o700)
	os.WriteFile(filepath.Join(cfg.Dir, "wgtest.conf"), []byte("[Interface]\n"), 0o600)
	model := `{"version":1,"interface":"wgtest","addresses":["10.0.5.101/32"],` +
		`"peers":[{"name":"Qfast","allowed_ips":["0.0.0.0/0"]}]}`
	os.WriteFile(filepath.Join(cfg.StateDir, "model.json"), []byte(model), 0o600)
	reg := NewRegistry()
	if err := RegisterWireguardVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(up, nil, 0o644)
	return reg, fx, up
}

func TestDisablingTheVPNIsRefusedWhenTheReplyWouldGoThroughIt(t *testing.T) {
	_, fx, up := clientTunnelFixture(t)

	got := setModule(t, fx.gate, "vpn", false, proto.Actor{User: "robin", RemoteAddr: "10.0.5.134:51234"})
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "cut you off") {
		t.Fatalf("disabling from the far side of a client tunnel was not refused: %v", got)
	}
	if _, err := os.Stat(up); err != nil {
		t.Fatal("the tunnel was taken down anyway")
	}
	got = setModule(t, fx.gate, "vpn", false, proto.Actor{User: "robin", RemoteAddr: "192.168.50.186:40000"})
	if got["ok"] != true {
		t.Fatalf("disabling from the LAN was refused: %v", got)
	}
}

// Disable takes the tunnel down and enable puts it back as it was --
// up if it was up, and nothing about its configuration touched.
func TestDisableAndEnableTheVPN(t *testing.T) {
	_, fx, cfg, up := vpnFixture(t, `"10.8.0.1/24"`)
	os.WriteFile(up, nil, 0o644)
	conf, _ := os.ReadFile(filepath.Join(cfg.Dir, "wgtest.conf"))

	lan := proto.Actor{User: "alice", RemoteAddr: "192.168.1.20"}
	if got := setModule(t, fx.gate, "vpn", false, lan); got["ok"] != true {
		t.Fatalf("disable: %v", got)
	}
	if _, err := os.Stat(up); err == nil {
		t.Fatal("the tunnel is still up after disabling the VPN")
	}
	if got := setModule(t, fx.gate, "vpn", true, lan); got["ok"] != true || got["problem"] != nil {
		t.Fatalf("enable: %v", got)
	}
	if _, err := os.Stat(up); err != nil {
		t.Fatal("the tunnel was up before disabling and did not come back")
	}
	after, _ := os.ReadFile(filepath.Join(cfg.Dir, "wgtest.conf"))
	if string(after) != string(conf) {
		t.Error("disabling and enabling changed the tunnel's configuration")
	}

	// A tunnel that was DOWN when disabled stays down when enabled.
	os.Remove(up)
	setModule(t, fx.gate, "vpn", false, lan)
	setModule(t, fx.gate, "vpn", true, lan)
	if _, err := os.Stat(up); err == nil {
		t.Error("enabling brought up a tunnel that was down when the VPN was disabled")
	}
}

// A tunnel that came up without the panel while the module is disabled
// is taken down at start: the panel's word is that there is no VPN.
func TestADisabledVPNIsHeldDownAtStart(t *testing.T) {
	wg, wgQuick, up := fakeWG(t)
	fx := newGateFixture(t, standardModules())
	setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice"})
	os.WriteFile(up, nil, 0o644) // brought up behind the panel's back

	dir := t.TempDir()
	cfg := WireguardConfig{Dir: filepath.Join(dir, "wg"), Interface: "wgtest",
		StateDir: filepath.Join(dir, "state"), WgQuickPath: wgQuick, WgPath: wg,
		Gate: fx.gate, Logger: log.New(io.Discard, "", 0)}
	os.MkdirAll(cfg.Dir, 0o700)
	if err := RegisterWireguardVerbs(NewRegistry(), cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(up); err == nil {
		t.Error("a disabled VPN's tunnel was left up at start")
	}
}

func TestParseRemote(t *testing.T) {
	for in, want := range map[string]string{
		"10.8.0.2": "10.8.0.2", "10.8.0.2:51000": "10.8.0.2",
		"[fd00::2]:443": "fd00::2", "::ffff:10.8.0.2": "10.8.0.2",
	} {
		a, ok := parseRemote(in)
		if !ok || a.String() != want {
			t.Errorf("parseRemote(%q) = %v, %v; want %s", in, a, ok, want)
		}
	}
	if _, ok := parseRemote("local"); ok {
		t.Error("a non-address parsed")
	}
}

// The state directory exists from the broker's start, so the sandbox --
// built then -- can include it. See NewModuleGate.
func TestTheStateDirectoryExistsBeforeTheSandbox(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	if _, err := os.Stat(filepath.Dir(fx.state)); err != nil {
		t.Fatalf("the state directory was not made at start: %v", err)
	}
	reg := NewRegistry()
	RegisterModuleVerbs(reg, fx.gate)
	found := false
	for _, u := range reg.Unveils() {
		if u.Path == filepath.Dir(fx.state) && strings.Contains(u.Perms, "c") {
			found = true
		}
	}
	if !found {
		t.Error("core.modules.set does not declare write access to the state directory")
	}
}

/* --- from the review of 1.92.0 ------------------------------------------ */

// A verb of the module already running when a disable arrives is waited
// for before the module is looked at -- a tunnel commit getting in just
// ahead would otherwise arm a rollback that brings the tunnel back up.
func TestADisableWaitsForTheModulesVerbsInFlight(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	release := make(chan struct{})
	entered := make(chan struct{})
	reg := NewRegistry()
	reg.Add(&Verb{Name: "vpn.slow", Module: "vpn", Run: func(context.Context, proto.Request) (any, error) {
		close(entered)
		<-release
		return map[string]any{"ok": true}, nil
	}})
	srv := testServer(t, reg, []Caller{{UID: 0, Module: "vpn"}})
	srv.cfg.Enter = fx.gate.Enter

	var checkedWhileRunning bool
	running := true
	fx.gate.SetHooks("vpn", ModuleHooks{
		CheckDisable: func(context.Context, proto.Actor) string {
			checkedWhileRunning = running
			return ""
		},
	})
	go srv.dispatch(0, []string{"vpn"}, proto.Request{ID: "1", Verb: "vpn.slow"})
	<-entered

	done := make(chan map[string]any)
	go func() { done <- setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice"}) }()
	time.Sleep(100 * time.Millisecond)
	// Meanwhile nothing new gets in.
	if resp := srv.dispatch(0, []string{"vpn"}, proto.Request{ID: "2", Verb: "vpn.slow"}); resp.OK ||
		resp.Error.Code != proto.CodeNotEnabled {
		t.Error("a verb passed the gate while the disable was waiting")
	}
	running = false
	close(release)
	got := <-done
	if got["ok"] != true {
		t.Fatalf("disable: %v", got)
	}
	if checkedWhileRunning {
		t.Error("the disable looked at the module while one of its verbs was still running")
	}
}

// Only the web tier may switch modules: a core verb is otherwise open to
// every module daemon, and panel.admin is checked in the web tier.
func TestOnlyTheWebTierMaySwitchModules(t *testing.T) {
	fx := newGateFixture(t, standardModules())
	reg := NewRegistry()
	RegisterModuleVerbs(reg, fx.gate)
	srv := testServer(t, reg, []Caller{{UID: 0, Module: "core"}, {UID: 5, Module: "dns"}})
	args := json.RawMessage(`{"id":"vpn","enabled":false}`)

	resp := srv.dispatch(5, []string{"dns"}, proto.Request{ID: "1", Verb: "core.modules.set", Args: args})
	if resp.OK || resp.Error.Code != proto.CodeDenied {
		t.Fatalf("a module daemon switched a module: %+v", resp)
	}
	if !fx.gate.Enabled("vpn") {
		t.Fatal("refused, and disabled anyway")
	}
	// Reading the state is still open to all, as core verbs are.
	if resp := srv.dispatch(5, []string{"dns"}, proto.Request{ID: "2", Verb: "core.modules.state"}); !resp.OK {
		t.Errorf("reading the state was refused: %+v", resp.Error)
	}
	if resp := srv.dispatch(0, []string{"core"}, proto.Request{ID: "3", Verb: "core.modules.set", Args: args}); !resp.OK {
		t.Errorf("the web tier was refused: %+v", resp.Error)
	}
}

// In a site-to-site tunnel the far LAN reaches the panel from a peer's
// AllowedIPs, not the tunnel's own prefix -- and disabling from there
// cuts that session off just the same.
func TestDisablingFromARoutedPeerNetworkIsRefused(t *testing.T) {
	_, fx, cfg, up := vpnFixture(t, `"10.8.0.1/24"`)
	model := `{"version":1,"interface":"wgtest","addresses":["10.8.0.1/24"],
		"peers":[{"name":"office","public_key":"x","allowed_ips":["10.8.0.2/32","192.168.50.0/24"]},
		         {"name":"phone","public_key":"y","allowed_ips":["0.0.0.0/0"]}]}`
	os.WriteFile(filepath.Join(cfg.StateDir, "model.json"), []byte(model), 0o600)
	os.WriteFile(up, nil, 0o644)

	got := setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice", RemoteAddr: "192.168.50.7"})
	if got["ok"] != false {
		t.Fatalf("disabling from the far LAN of a site-to-site peer was allowed: %v", got)
	}
	// A peer allowed everything does not make every address "through the tunnel".
	got = setModule(t, fx.gate, "vpn", false, proto.Actor{User: "alice", RemoteAddr: "192.168.1.20"})
	if got["ok"] != true {
		t.Fatalf("a 0.0.0.0/0 peer made the LAN read as the tunnel: %v", got)
	}
}

// Stopped half-way through -- enabled on record, the resume marker still
// there -- is finished at the next start.
func TestAHalfFinishedEnableIsCompletedAtStart(t *testing.T) {
	wg, wgQuick, up := fakeWG(t)
	fx := newGateFixture(t, standardModules())
	dir := t.TempDir()
	cfg := WireguardConfig{Dir: filepath.Join(dir, "wg"), Interface: "wgtest",
		StateDir: filepath.Join(dir, "state"), WgQuickPath: wgQuick, WgPath: wg,
		Gate: fx.gate, Logger: log.New(io.Discard, "", 0)}
	os.MkdirAll(cfg.Dir, 0o700)
	os.MkdirAll(cfg.StateDir, 0o700)
	os.WriteFile(filepath.Join(cfg.Dir, "wgtest.conf"), []byte("[Interface]\n"), 0o600)
	os.WriteFile(filepath.Join(cfg.StateDir, "resume-on-enable"), []byte("up\n"), 0o600)

	if err := RegisterWireguardVerbs(NewRegistry(), cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(up); err != nil {
		t.Error("an enabled VPN with a resume marker was not brought back at start")
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "resume-on-enable")); err == nil {
		t.Error("the marker was left behind")
	}
}

// What `ip -o route get` prints, in the shapes that matter: wg-quick's own
// table (the Pi's case), a directly connected LAN, a gateway.
func TestRouteDevReadsTheInterface(t *testing.T) {
	for line, want := range map[string]string{
		"10.0.5.134 dev wg0 table 51820 src 10.0.5.101 uid 0 \\    cache ":    "wg0",
		"192.168.50.186 dev eth1 src 192.168.50.1 uid 0 \\    cache ":         "eth1",
		"1.1.1.1 via 192.168.1.1 dev eth0 src 192.168.1.2 uid 0 \\    cache ": "eth0",
	} {
		if got, err := routeDev(line); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", line, got, err, want)
		}
	}
	if _, err := routeDev("RTNETLINK answers: Network is unreachable"); err == nil {
		t.Error("an answer with no interface was read as one")
	}
}

// And the kernel itself answers: the loopback address goes out of lo.
func TestTheKernelIsAskedWhichWayARepliesGoes(t *testing.T) {
	if _, err := exec.LookPath("ip"); err != nil {
		t.Skip("no ip here")
	}
	v := vpnModule{cfg: WireguardConfig{Logger: log.New(io.Discard, "", 0)}}
	dev, err := v.kernelRoute(context.Background(), netip.MustParseAddr("127.0.0.1"))
	if err != nil || dev != "lo" {
		t.Errorf("the kernel's route to 127.0.0.1: %q, %v", dev, err)
	}
}

// Taking the tunnel down and deleting it cut a session off exactly as
// disabling did, and neither asked (1.92.7).
func TestTakingTheTunnelDownOrDeletingItFromInsideIsRefused(t *testing.T) {
	reg, _, up := clientTunnelFixture(t)
	far := proto.Actor{User: "robin", RemoteAddr: "10.0.5.134:51234"}
	run := func(verb string, args any, actor proto.Actor) map[string]any {
		v, _ := reg.Lookup(verb)
		raw, _ := json.Marshal(args)
		if v.Validate != nil {
			if err := v.Validate(raw); err != nil {
				t.Fatalf("%s: %v", verb, err)
			}
		}
		got, err := v.Run(context.Background(), proto.Request{Verb: verb, Args: raw, Actor: actor})
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		m, _ := got.(map[string]any)
		return m
	}
	if got := run("vpn.tunnel.set", map[string]any{"up": false}, far); got["ok"] != false {
		t.Errorf("taking the tunnel down from inside it was not refused: %v", got)
	}
	if got := run("vpn.tunnel.delete", map[string]any{"confirm": "wgtest"}, far); got["ok"] != false {
		t.Errorf("deleting the tunnel from inside it was not refused: %v", got)
	}
	if _, err := os.Stat(up); err != nil {
		t.Fatal("the tunnel went down anyway")
	}
	lan := proto.Actor{User: "robin", RemoteAddr: "192.168.50.186:40000"}
	if got := run("vpn.tunnel.set", map[string]any{"up": false}, lan); got["ok"] != true {
		t.Errorf("taking the tunnel down from the LAN was refused: %v", got)
	}
}

/* A hidden module is switched by what requires it (1.112.0, decision 80):
 * on with Apps, off with Apps -- but not while something else that
 * requires it is still on. */
func TestAHiddenModuleGoesOffWithTheLastModuleThatNeedsIt(t *testing.T) {
	fx := newGateFixture(t, []ModuleInfo{
		{ID: "fw", Name: "Firewall", Base: true},
		{ID: "containers", Name: "Containers", Hidden: true, DefaultOff: true},
		{ID: "apps", Name: "Apps", Requires: []string{"containers"}, DefaultOff: true},
		{ID: "other", Name: "Other", Requires: []string{"containers"}, DefaultOff: true},
		{ID: "shown", Name: "Shown", DefaultOff: true},
		{ID: "user", Name: "User", Requires: []string{"shown"}, DefaultOff: true},
	})
	g, who := fx.gate, proto.Actor{User: "alice"}
	for _, id := range []string{"apps", "user"} {
		if got := setModule(t, g, id, true, who); got["ok"] != true {
			t.Fatalf("%s: %v", id, got)
		}
	}
	if !g.Enabled("containers") || !g.Enabled("shown") {
		t.Fatal("switching on did not switch on what is required")
	}
	setModule(t, g, "other", true, who)
	setModule(t, g, "apps", false, who)
	if !g.Enabled("containers") {
		t.Error("Containers went off while Other still needs it")
	}
	setModule(t, g, "other", false, who)
	if g.Enabled("containers") {
		t.Error("Containers stayed on after the last module that needs it went off")
	}
	// A module shown on the page stays as it was put: only hidden ones follow.
	setModule(t, g, "user", false, who)
	if !g.Enabled("shown") {
		t.Error("a module that is not hidden went off with what required it")
	}
}
