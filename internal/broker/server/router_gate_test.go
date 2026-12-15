package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/modstate"
)

/* Router as one module (1.96.0; design/appliances.md, decisions 1, 4, 13):
 * a group whose parts follow it, which requires the Firewall. */

func routerModules() []ModuleInfo {
	return []ModuleInfo{
		{ID: "fw", Name: "Firewall"},
		{ID: "router", Name: "Router", Group: true, Requires: []string{"fw"}},
		{ID: "dns", Name: "DNS", PartOf: "router"},
		{ID: "dhcp", Name: "DHCP", PartOf: "router"},
		{ID: "vpn", Name: "VPN", Packages: []string{"wireguard-tools"}},
	}
}

func onOff(g *ModuleGate, ids ...string) string {
	var out []string
	for _, id := range ids {
		out = append(out, fmt.Sprintf("%s=%v", id, g.Enabled(id)))
	}
	return strings.Join(out, " ")
}

func TestARouterSwitchesItsPartsWithIt(t *testing.T) {
	f := newGateFixture(t, routerModules())
	me := proto.Actor{User: "robin"}
	if res := setModule(t, f.gate, "router", false, me); res["ok"] != true {
		t.Fatalf("off: %v", res)
	}
	if got := onOff(f.gate, "router", "dns", "dhcp", "fw"); got != "router=false dns=false dhcp=false fw=true" {
		t.Errorf("after switching Router off: %s", got)
	}
	// One save, as the master reads it.
	st, _ := modstate.Load(f.state)
	for _, id := range []string{"router", "dns", "dhcp"} {
		if e, ok := st.Modules[id]; !ok || e.Enabled || e.By != "robin" {
			t.Errorf("%s in the file: %+v %v", id, e, ok)
		}
	}
	if res := setModule(t, f.gate, "router", true, me); res["ok"] != true {
		t.Fatalf("on: %v", res)
	}
	if got := onOff(f.gate, "router", "dns", "dhcp"); got != "router=true dns=true dhcp=true" {
		t.Errorf("after switching Router on: %s", got)
	}
}

func TestAPartCannotBeSwitchedOnItsOwn(t *testing.T) {
	f := newGateFixture(t, routerModules())
	res := setModule(t, f.gate, "dns", false, proto.Actor{User: "x"})
	if res["ok"] != false || !strings.Contains(fmt.Sprint(res["problem"]), "part of Router") {
		t.Errorf("%v", res)
	}
	if !f.gate.Enabled("dns") {
		t.Error("DNS was switched off anyway")
	}
}

func TestRouterBringsTheFirewallAndKeepsIt(t *testing.T) {
	f := newGateFixture(t, routerModules())
	me := proto.Actor{User: "x"}
	setModule(t, f.gate, "router", false, me)
	if res := setModule(t, f.gate, "fw", false, me); res["ok"] != true {
		t.Fatalf("the Firewall could not be switched off with Router off: %v", res)
	}
	if res := setModule(t, f.gate, "router", true, me); res["ok"] != true {
		t.Fatalf("Router on: %v", res)
	}
	if !f.gate.Enabled("fw") {
		t.Error("switching Router on did not switch the Firewall on")
	}
	res := setModule(t, f.gate, "fw", false, me)
	if res["ok"] != false || !strings.Contains(fmt.Sprint(res["problem"]), "needed by Router") {
		t.Errorf("the Firewall was switched off under Router: %v", res)
	}
	if !f.gate.Enabled("fw") {
		t.Error("the Firewall is off")
	}
}

func TestTheUpgradeRecordsRouterOnceFromWhatTheMachineDoes(t *testing.T) {
	ids := []string{"router", "dns", "dhcp", "fw"}
	// A machine that routes: everything stays on, now written down.
	f := newGateFixture(t, routerModules())
	f.gate.SeedOnce(ids, true, "the upgrade")
	st, _ := modstate.Load(f.state)
	if e := st.Modules["router"]; !e.Enabled || e.By != "the upgrade" || len(st.Modules) != 4 {
		t.Errorf("a routing machine: %+v", st.Modules)
	}
	// A machine that does not route: off.
	f = newGateFixture(t, routerModules())
	f.gate.SeedOnce(ids, false, "the upgrade")
	if got := onOff(f.gate, "router", "dns", "dhcp", "fw", "vpn"); got != "router=false dns=false dhcp=false fw=false vpn=true" {
		t.Errorf("a machine that does not route: %s", got)
	}
	// And once: after that, the person's choice stands.
	setModule(t, f.gate, "router", true, proto.Actor{User: "x"})
	f.gate.SeedOnce(ids, false, "the upgrade")
	if !f.gate.Enabled("router") {
		t.Error("seeding again undid the person's choice")
	}
}

// A group's parts are refused while it is being switched off, as a
// module's own verbs are.
func TestAPartsVerbsWaitForTheGroupsDisable(t *testing.T) {
	f := newGateFixture(t, routerModules())
	entered := make(chan struct{})
	release := make(chan struct{})
	f.gate.SetHooks("router", ModuleHooks{CheckDisable: func(ctx context.Context, a proto.Actor) string {
		close(entered)
		<-release
		return ""
	}})
	done := make(chan map[string]any)
	go func() { done <- setModule(t, f.gate, "router", false, proto.Actor{User: "x"}) }()
	<-entered
	if ok, _ := f.gate.Enter("dns"); ok {
		t.Error("a DNS verb got in while Router was being switched off")
	}
	close(release)
	<-done
}

// Review M8 (1.96.0): DNS and DHCP follow Router whatever they were.
func TestPartsFollowTheirGroupWhateverTheyWere(t *testing.T) {
	f := newGateFixture(t, routerModules())
	// Before 1.96.0 DHCP could be switched off on its own.
	f.gate.record([]string{"dhcp"}, false, "1.95")
	f.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, true, "upgrade")
	f.gate.AlignParts("upgrade")
	if got := onOff(f.gate, "router", "dns", "dhcp"); got != "router=true dns=true dhcp=true" {
		t.Errorf("a routing machine: %s", got)
	}
	// And a group off takes parts recorded on with it.
	g := newGateFixture(t, routerModules())
	g.gate.record([]string{"dns", "dhcp"}, true, "1.95")
	g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, false, "upgrade")
	if got := onOff(g.gate, "router", "dns", "dhcp"); got != "router=false dns=false dhcp=false" {
		t.Errorf("before aligning, the gate already follows the group: %s", got)
	}
	g.gate.AlignParts("upgrade")
	st, _ := modstate.Load(g.state)
	if st.Modules["dns"].Enabled || st.Modules["dhcp"].Enabled {
		t.Errorf("the state file still has the parts on (the master reads it): %+v", st.Modules)
	}
}

// Review L4 (1.96.0): a requirement cycle cannot recurse the broker to death.
func TestARequirementCycleIsRefused(t *testing.T) {
	f := newGateFixture(t, []ModuleInfo{
		{ID: "a", Name: "A", Requires: []string{"b"}},
		{ID: "b", Name: "B", Requires: []string{"a"}},
	})
	setModule(t, f.gate, "a", false, proto.Actor{User: "x"})
	f.gate.record([]string{"a", "b"}, false, "x")
	done := make(chan map[string]any)
	go func() { done <- setModule(t, f.gate, "a", true, proto.Actor{User: "x"}) }()
	select {
	case res := <-done:
		if res["ok"] != false {
			t.Errorf("%v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("switching on a requirement cycle did not return")
	}
}

// Review follow-up (1.96.0): the list the pages read says a part is off
// when its group is -- Router turned off in panel.conf included.
func TestTheListSaysPartsAreOffWithTheirGroup(t *testing.T) {
	mods := routerModules()
	mods[1].ForcedOff = true // modules_disabled = router
	f := newGateFixture(t, mods)
	for _, st := range f.gate.states(context.Background()) {
		if (st.ID == "dns" || st.ID == "dhcp") && st.Enabled {
			t.Errorf("%s listed on under a Router turned off", st.ID)
		}
	}
}
