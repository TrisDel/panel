package backup

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

/* A restore restores which modules are on (1.146.0, decision 225): the
 * preview names what it switches and what it installs. */
func TestThePreviewNamesTheModulesARestoreSwitches(t *testing.T) {
	c := &Contents{
		PanelConf: "lan_iface = eth1\n",
		DHCPModel: json.RawMessage(`{"interface":"eth1","dhcp_from":"192.168.7.100","dhcp_to":"192.168.7.200"}`),
		Modules: map[string]bool{"router": true, "nas": true, "vpn": false, "wifi": true,
			"media": true, "apps": false, "split": true},
	}
	m := Machine{Modules: []ModuleNow{
		{ID: "router", Name: "Router", On: false, Missing: []string{"dnsmasq"}},
		{ID: "nas", Name: "NAS", On: false, Missing: []string{"samba", "dnsmasq"}},
		{ID: "vpn", Name: "VPN", On: true},
		{ID: "wifi", Name: "Wi-Fi", On: false, ForcedOff: true},
		{ID: "apps", Name: "Self-hosted", On: false},
		{ID: "split", Name: "Split", On: true},
	}}
	got := map[string]string{}
	for _, d := range Compare(c, m) {
		if d.Kind == "modules" {
			got[d.What] = d.Detail
		}
	}
	on := got["modules would be switched on"]
	if !strings.HasPrefix(on, "NAS and Router are on in the backup") ||
		!strings.Contains(on, "before you keep the restore") ||
		!strings.Contains(on, "Router's LAN port is eth1, at 192.168.7.1") {
		t.Errorf("switched on: %q", on)
	}
	if p := got["packages would be installed"]; !strings.HasPrefix(p, "samba, dnsmasq, from the internet") {
		t.Errorf("installed: %q", p)
	}
	if off := got["modules would be switched off"]; !strings.HasPrefix(off, "VPN is off in the backup") {
		t.Errorf("switched off: %q", off)
	}
	if f := got["modules stay off"]; !strings.HasPrefix(f, "Wi-Fi is on in the backup and turned off by modules_disabled") {
		t.Errorf("forced off: %q", f)
	}
	if a := got["modules this panel does not have"]; !strings.HasPrefix(a, "media is on in the backup") {
		t.Errorf("absent: %q", a)
	}
	if len(got) != 5 {
		t.Errorf("modules said: %v", got)
	}

	// The interface chosen in the preview is the one named.
	m.LanChoice = "eth2"
	for _, d := range Compare(c, m) {
		if d.What == "modules would be switched on" && !strings.Contains(d.Detail, "is eth2, at") {
			t.Errorf("the chosen port: %q", d.Detail)
		}
	}

	// A backup from before 1.146.0 leaves them alone, and says so.
	c.Modules = nil
	var said []Difference
	for _, d := range Compare(c, m) {
		if d.Kind == "modules" {
			said = append(said, d)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0].Detail, "stay as they are") {
		t.Errorf("an old backup: %+v", said)
	}
	// Nothing about modules where the machine gave none.
	for _, d := range Compare(c, Machine{}) {
		if d.Kind == "modules" {
			t.Errorf("no machine modules, and: %+v", d)
		}
	}
}

func TestTheLANAddressComesFromTheBackupsDHCP(t *testing.T) {
	for model, want := range map[string]string{
		`{"router":"10.1.2.254","dhcp_from":"10.1.2.100"}`: "10.1.2.254",
		`{"dhcp_from":"192.168.50.100"}`:                   "192.168.50.1",
		`{"dhcp_from":"nonsense"}`:                         "",
		`not json`:                                         "",
	} {
		if got := LanAddrOf(&Contents{DHCPModel: json.RawMessage(model)}); got != want {
			t.Errorf("%s: %q, want %q", model, got, want)
		}
	}
	if LanAddrOf(&Contents{}) != "" {
		t.Error("no DHCP model, and an address")
	}
}

func TestThePlanIsTheBackupsChoicesForWhatThisMachineHas(t *testing.T) {
	c := &Contents{PanelConf: "lan_iface = eth1\n", DHCPModel: json.RawMessage(`{"router":"192.168.9.1"}`),
		Modules: map[string]bool{"router": true, "nas": false, "gone": true}}
	p := NewModulePlan(c, map[string]bool{"router": false, "nas": true, "vpn": true}, "")
	if len(p.Want) != 2 || !p.Want["router"] || p.Want["nas"] {
		t.Errorf("want %v", p.Want)
	}
	if len(p.Before) != 3 || !p.Before["vpn"] {
		t.Errorf("before %v", p.Before)
	}
	if p.LanIface != "eth1" || p.LanAddr != "192.168.9.1" || p.State != PlanApply {
		t.Errorf("router's LAN %q %q, state %q", p.LanIface, p.LanAddr, p.State)
	}
	if q := NewModulePlan(c, map[string]bool{"router": false}, "eth3"); q.LanIface != "eth3" {
		t.Errorf("the chosen port: %q", q.LanIface)
	}
	// Router on already: its LAN is left as it is.
	if q := NewModulePlan(c, map[string]bool{"router": true}, ""); q.LanIface != "" || q.LanAddr != "" {
		t.Errorf("router on already: %q %q", q.LanIface, q.LanAddr)
	}
	if NewModulePlan(&Contents{}, map[string]bool{"a": true}, "") != nil {
		t.Error("an old backup made a plan")
	}
}

/* The plan is kept with the snapshot and named among what was replaced;
 * an undo marks it to be switched back -- or done with, if the broker
 * never started on it. */
func TestARestoreKeepsItsModulePlanAndAnUndoTurnsItBack(t *testing.T) {
	src, rc, c := restoreSetup(t)
	c.Modules = map[string]bool{"nas": true}
	plan := NewModulePlan(c, map[string]bool{"nas": false}, "")
	st, err := ApplyRestore(c, src, rc, "", "tester", time.Minute, plan)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(st.Wrote, ","), "which modules are on") {
		t.Errorf("wrote %v", st.Wrote)
	}
	got, err := LoadModulePlan(rc)
	if err != nil || got == nil || got.State != PlanApply || !got.Want["nas"] {
		t.Fatalf("kept %+v, %v", got, err)
	}
	if err := UndoRestore(src, rc); err != nil {
		t.Fatal(err)
	}
	if got, _ = LoadModulePlan(rc); got.State != PlanUndone {
		t.Errorf("never started, undone: %q", got.State)
	}

	// Started on (or finished), it is the broker's to switch back.
	for _, state := range []string{PlanApplying, PlanApplied} {
		if _, err := ApplyRestore(c, src, rc, "", "tester", time.Minute, NewModulePlan(c, map[string]bool{"nas": false}, "")); err != nil {
			t.Fatal(err)
		}
		p, _ := LoadModulePlan(rc)
		p.State = state
		SaveModulePlan(rc, p)
		if err := UndoRestore(src, rc); err != nil {
			t.Fatal(err)
		}
		if p, _ = LoadModulePlan(rc); p.State != PlanUndo {
			t.Errorf("%s, undone: %q", state, p.State)
		}
	}

	// Changing nothing, it is not named.
	same := NewModulePlan(c, map[string]bool{"nas": true}, "")
	if st, _ = ApplyRestore(c, src, rc, "", "tester", time.Minute, same); strings.Contains(strings.Join(st.Wrote, ","), "modules") {
		t.Errorf("nothing to switch, and wrote %v", st.Wrote)
	}
}
