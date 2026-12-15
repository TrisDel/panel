package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"panel/internal/broker/proto"
)

/* The profiles page's question (1.98.0): asked on a fresh install only,
 * answered by "decide later" or by keeping Router on. */

func profileGate(t *testing.T, stateBefore string) gateFixture {
	t.Helper()
	g := newGateFixture(t, routerModules())
	if stateBefore != "" {
		os.MkdirAll(filepath.Dir(g.state), 0o750)
		os.WriteFile(g.state, []byte(stateBefore), 0o640)
		g.gate = NewModuleGate(g.gate.cfg)
	}
	g.gate.InitProfile(false)
	g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, false, "test")
	return g
}

func TestAFreshInstallIsAskedAndAnUpgradeIsNot(t *testing.T) {
	if g := profileGate(t, ""); !g.gate.ProfilePending() {
		t.Error("a fresh install is not asked what it is for")
	}
	used := `{"version":1,"modules":{"vpn":{"enabled":true}}}`
	if g := profileGate(t, used); g.gate.ProfilePending() {
		t.Error("a machine already in use is asked")
	}
}

// Asked once: a restart does not make an answered or upgraded machine new.
func TestTheAnswerSurvivesARestart(t *testing.T) {
	g := profileGate(t, "")
	reg := NewRegistry()
	RegisterProfileVerbs(reg, g.gate)
	v, _ := reg.Lookup("core.profile.answer")
	if err := v.Validate(json.RawMessage(`{"choice":"router"}`)); err == nil {
		t.Error("an answer other than later was accepted")
	}
	got, err := v.Run(context.Background(), proto.Request{Args: json.RawMessage(`{"choice":"later"}`),
		Actor: proto.Actor{User: "robin"}})
	if err != nil || got.(map[string]any)["ok"] != true {
		t.Fatalf("%v %v", got, err)
	}
	again := NewModuleGate(g.gate.cfg)
	again.InitProfile(false)
	if again.ProfilePending() {
		t.Error("asked again after a restart")
	}

	// A fresh install restarted before answering is still asked: the
	// first start wrote the modules' state, which must not count as use.
	f := profileGate(t, "")
	restarted := NewModuleGate(f.gate.cfg)
	restarted.InitProfile(false)
	if !restarted.ProfilePending() {
		t.Error("a fresh install restarted before answering is no longer asked")
	}
}

func TestRouterOnIsAnAnswer(t *testing.T) {
	g := profileGate(t, "")
	g.gate.Restore("router", true, "test")
	if g.gate.ProfilePending() {
		t.Error("asked with Router on")
	}
}

// Keeping Router on answers it for good, even if Router is switched off later.
func TestKeepingRouterOnAnswersTheProfile(t *testing.T) {
	f := newPlainFixture(t)
	// The fixture seeded the modules first; a fresh install as recorded.
	os.WriteFile(f.gate.profilePath(), []byte(`{"state":"pending"}`), 0o640)
	f.gate.InitProfile(false)
	if !f.gate.ProfilePending() {
		t.Fatal("the plain fixture is not a fresh install")
	}
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	f.gate.Restore("router", false, "test")
	if f.gate.ProfilePending() {
		t.Error("asked again after Router was kept on and then switched off")
	}
}

// A router older than the state file is not new either (review, 1.98.0).
func TestARouterWithNoStateFileIsNotAsked(t *testing.T) {
	g := newGateFixture(t, routerModules())
	g.gate.InitProfile(true)
	g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, true, "test")
	g.gate.Restore("router", false, "test: switched off later")
	if g.gate.ProfilePending() {
		t.Error("a router is asked what it is for once Router is off")
	}
}

/* NAS or Apps on is an answer too (1.121.0): the operator's Protectli,
 * made a NAS with Jellyfin on the Modules page, was sent back to the page
 * at every visit to Home. A module the page does not offer (the VPN) is
 * not. */
func TestNASOrAppsOnIsAnAnswer(t *testing.T) {
	mods := append(routerModules(), ModuleInfo{ID: "nas", Name: "NAS", DefaultOff: true},
		ModuleInfo{ID: "apps", Name: "Apps", DefaultOff: true})
	for _, id := range []string{"nas", "apps", "vpn"} {
		g := newGateFixture(t, mods)
		g.gate.InitProfile(false)
		g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, false, "test")
		g.gate.Restore("router", false, "test")
		if !g.gate.ProfilePending() {
			t.Fatalf("%s: a fresh install is not asked", id)
		}
		g.gate.Restore(id, true, "test")
		if pending := g.gate.ProfilePending(); pending != (id == "vpn") {
			t.Errorf("%s on: asked %v", id, pending)
		}
	}
}
