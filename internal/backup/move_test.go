package backup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* A move to new hardware (1.203.0, decision 413): the operator's NanoPi
 * R5S -- wan0, lan1 -- to a Protectli FW2B, whose ports have other names.
 * Everything he set up for the household goes with the backup; the
 * preview asks both ports; the answers land in panel.conf and in the
 * DHCP model; an undo puts the new machine back as it was. */
func TestAMoveToNewHardware(t *testing.T) {
	machine := func(dir string, files map[string]string) Sources {
		for name, body := range files {
			p := filepath.Join(dir, name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return Sources{
			PanelConf:     filepath.Join(dir, "panel.conf"),
			FirewallModel: filepath.Join(dir, "fw", "model.json"),
			DHCPModel:     filepath.Join(dir, "dhcp", "model.json"),
			State: StatePaths(StateDirs{Firewall: filepath.Join(dir, "fw"), DHCP: filepath.Join(dir, "dhcp"),
				WG: filepath.Join(dir, "wg"), Split: filepath.Join(dir, "split")}),
		}
	}
	files := map[string]string{
		"panel.conf":               "# the R5S\nlan_iface = lan1\nlan_addr = 192.168.10.1/24\nwan_iface = wan0\n",
		"fw/model.json":            `{"rules":[]}`,
		"dhcp/model.json":          `{"interface":"lan1","router":"192.168.10.1","static":[{"mac":"aa:bb:cc:00:00:23","ip":"192.168.10.23"}]}`,
		"fw/networks.json":         `[{"id":"isolated","on":true,"vlan":15}]`,
		"fw/networks-allow.json":   `[{"mac":"aa:bb:cc:00:00:31","to":"192.168.10.9","name":"printer"}]`,
		"fw/offline.json":          `[{"mac":"aa:bb:cc:00:00:40"}]`,
		"fw/paused.json":           `[{"mac":"aa:bb:cc:00:00:23"}]`,
		"fw/blocked.json":          `[{"mac":"aa:bb:cc:00:00:24","key":"tiktok.com"}]`,
		"fw/shaping.json":          `{"enabled":true,"down_kbit":818000,"devices":[{"mac":"aa:bb:cc:00:00:23","level":"low"}]}`,
		"dhcp/adblock-exempt.json": `[{"mac":"aa:bb:cc:00:00:50","by":"robin"}]`,
		"wg/model.json":            `{"interface":{"private_key":"K","address":"10.6.0.1/24","listen_port":51820},"peers":[{"name":"Robin's phone"}]}`,
		"split/split.json":         `{"addresses":["192.168.10.23"],"enabled":true}`,
	}
	// The tunnels after the first (1.211.0), each its model and its devices.
	for i := 1; i <= 7; i++ {
		files[fmt.Sprintf("wg/tunnels/wg%d/model.json", i)] = `{"interface":"wg` + fmt.Sprint(i) + `","label":"Provider"}`
		files[fmt.Sprintf("split/wg%d/split.json", i)] = `{"addresses":[],"enabled":false}`
	}
	r5s := machine(t.TempDir(), files)
	accounts := json.RawMessage(`{"users":[{"username":"robin","pw_hash":"x"}],"records":{"people":[{"id":3,"name":"Mila","created_at":1}]}}`)
	c, err := Collect(r5s, "1.203.0", "router", accounts)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := c.Payload()
	c, err = Parse(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.State) != len(StateFiles) {
		t.Fatalf("carried %d of %d files: %v", len(c.State), len(StateFiles), c.Missing)
	}

	// The FW2B: Router not set up yet, its own pause, no networks.
	fw2b := machine(t.TempDir(), map[string]string{
		"panel.conf":     "# a new panel\n",
		"fw/paused.json": `[{"mac":"ff:ff:ff:00:00:01"}]`,
	})
	diffs := Compare(c, Machine{Host: "fw2b", Interfaces: []string{"enp1s0", "enp2s0"}, Accounts: []string{"admin"}})
	var lan, wan, household *Difference
	for i := range diffs {
		switch diffs[i].Kind {
		case "interface":
			lan = &diffs[i]
		case "wan":
			wan = &diffs[i]
		case "household":
			household = &diffs[i]
		}
	}
	if lan == nil || !lan.NeedsChoice || wan == nil || !wan.NeedsChoice || wan.Options[0] != WanAuto || len(wan.Options) != 3 {
		t.Fatalf("both ports not asked: %+v", diffs)
	}
	if household == nil || !strings.Contains(household.Detail, "device names, people") || !strings.Contains(household.Detail, "the Isolated and Guest networks") {
		t.Errorf("what comes with it: %+v", household)
	}
	if got := usernamesOf(c.Accounts); len(got) != 1 || got[0] != "robin" {
		t.Errorf("the accounts in the new shape: %v", got)
	}

	rc := RestoreConfig{WorkDir: filepath.Join(t.TempDir(), "restore")}
	st, err := ApplyRestorePorts(c, fw2b, rc, Ports{Lan: "enp2s0", Wan: WanAuto}, "robin", time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	conf := read(t, fw2b.PanelConf)
	if !strings.Contains(conf, "lan_iface = enp2s0") || strings.Contains(conf, "wan_iface") || !strings.Contains(conf, "lan_addr = 192.168.10.1/24") {
		t.Errorf("panel.conf:\n%s", conf)
	}
	var dhcp map[string]any
	json.Unmarshal([]byte(read(t, fw2b.DHCPModel)), &dhcp)
	if dhcp["interface"] != "enp2s0" || dhcp["router"] != "192.168.10.1" || dhcp["static"] == nil {
		t.Errorf("the DHCP model: %v", dhcp)
	}
	for _, f := range StateFiles {
		if got, want := read(t, fw2b.State[f.Name]), read(t, r5s.State[f.Name]); got != want {
			t.Errorf("%s: %s, want %s", f.Name, got, want)
		}
	}
	if !strings.Contains(strings.Join(st.Wrote, ", "), "devices that skip ad blocking") {
		t.Errorf("what it says it replaced: %v", st.Wrote)
	}

	// Undone: the FW2B as it was -- its own pause back, the rest gone.
	if err := UndoRestore(fw2b, rc); err != nil {
		t.Fatal(err)
	}
	if read(t, fw2b.State["paused.json"]) != `[{"mac":"ff:ff:ff:00:00:01"}]` || read(t, fw2b.PanelConf) != "# a new panel\n" {
		t.Error("not put back")
	}
	if _, err := os.Stat(fw2b.State["networks.json"]); !os.IsNotExist(err) {
		t.Error("a file the restore brought stayed after the undo")
	}
}

/* The internet's port, answered (1.203.0): a port sets it, "auto"
 * removes it, and a file with none is left alone by "auto". */
func TestTheInternetPortAnswer(t *testing.T) {
	conf := "# x\nlan_iface = lan1\nwan_iface = wan0\nssh_port = 22\n"
	if got := withWanIface(conf, "enp1s0"); !strings.Contains(got, "wan_iface = enp1s0") || !strings.Contains(got, "ssh_port = 22") {
		t.Errorf("set: %q", got)
	}
	if got := withWanIface(conf, WanAuto); strings.Contains(got, "wan_iface") || !strings.Contains(got, "lan_iface = lan1\nssh_port = 22") {
		t.Errorf("auto: %q", got)
	}
	if got := withWanIface("lan_iface = x\n", WanAuto); got != "lan_iface = x\n" {
		t.Errorf("auto on none: %q", got)
	}
	// A backup that leaves the port to the route asks nothing.
	diffs := Compare(&Contents{PanelConf: "lan_iface = enp2s0\n"}, Machine{Interfaces: []string{"enp1s0", "enp2s0"}})
	for _, d := range diffs {
		if d.Kind == "wan" {
			t.Errorf("asked with no wan_iface: %+v", d)
		}
	}
}
