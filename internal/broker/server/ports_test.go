package server

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/conf"
	"panel/internal/hostapdconf"
	"panel/internal/nftconf"
)

/* The ports' roles (1.213.0): ports.go. Real nft; the ports, the route
 * lookup, ifup, ifdown and ip(8) replaced, as switching Router on is
 * tested. The operator's case: the home network on one port, a USB card
 * added beside it. */

// portsFixture is a router with its home network on eth1 and a USB card, eth2.
func portsFixture(t *testing.T, tweak func(dir string, cfg *FirewallConfig)) *plainFixture {
	t.Helper()
	f := newPlainFixtureWith(t, tweak)
	f.ports = append(f.ports, PortFact{Name: "eth2", USB: true, Carrier: true, Speed: 1000, MAC: "00:e0:4c:68:00:01"})
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	// From the home network from here on.
	f.arrives = "eth1"
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "Router's switch is settled", func() bool {
		_, err := os.Stat(filepath.Join(f.cfg.StateDir, "router-on.json"))
		return err != nil && f.fwScope(t) == ""
	})
	os.Remove(filepath.Join(f.dir, "ifcalls"))
	return f
}

// fwScope is the scope of the firewall's change waiting to be kept, "" when none.
func (f *plainFixture) fwScope(t *testing.T) string {
	t.Helper()
	p := f.call(t, "fw.ruleset.pending", nil)
	if pp, ok := p["pending"].(map[string]any); ok {
		p = pp
	}
	s, _ := p["scope"].(string)
	if s == "" && p["token"] != nil {
		return "?"
	}
	return s
}

func (f *plainFixture) setPorts(t *testing.T, home []string, internet string) map[string]any {
	t.Helper()
	v, _ := f.reg.Lookup("core.ports.set")
	raw, _ := json.Marshal(map[string]any{"home": home, "internet": internet})
	if err := v.Validate(raw); err != nil {
		t.Fatal(err)
	}
	got, err := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: raw,
		Actor: proto.Actor{User: "robin", RemoteAddr: "192.168.50.20:5000"}})
	if err != nil {
		t.Fatal(err)
	}
	return got.(map[string]any)
}

func (f *plainFixture) portsState(t *testing.T) map[string]any {
	t.Helper()
	got := f.call(t, "core.ports.state", map[string]any{})
	b, _ := json.Marshal(got)
	var out map[string]any
	json.Unmarshal(b, &out)
	return out
}

func (f *plainFixture) conf2(t *testing.T, key string) string {
	t.Helper()
	c, err := conf.Load(f.panel)
	if err != nil {
		t.Fatal(err)
	}
	return c.Str(key, "")
}

func TestTheHomeNetworkGetsASecondPort(t *testing.T) {
	f := portsFixture(t, nil)
	// A pool of the DHCP page's own, kept through the change.
	m, _ := f.cfg.DHCP.Model()
	m.DHCPFrom, m.DHCPTo = "192.168.50.150", "192.168.50.199"
	f.cfg.DHCP.putModel(m)
	before := f.file(f.ifaces)

	st := f.portsState(t)
	roles := map[string]string{}
	for _, p := range st["ports"].([]any) {
		pv := p.(map[string]any)
		roles[pv["iface"].(string)] = pv["role"].(string) + "/" + pv["kind"].(string)
	}
	if roles["eth0"] != "internet/wired" || roles["eth1"] != "home/wired" || roles["eth2"] != "none/usb" || roles["wlan0"] != "none/wifi" {
		t.Fatalf("the ports before: %v", roles)
	}

	if res := f.setPorts(t, []string{"eth2", "eth1"}, "eth0"); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	b := f.file(f.ifaces)
	for _, want := range []string{
		"auto br-lan\niface br-lan inet static\n    address 192.168.50.1\n    netmask 255.255.255.0\n    pre-up ip link add br-lan type bridge",
		"allow-hotplug eth1\niface eth1 inet manual\n    pre-up ip link add br-lan type bridge 2>/dev/null || true\n    up ip link set eth1 master br-lan",
		"allow-hotplug eth2\niface eth2 inet manual",
		"auto eth0\niface eth0 inet dhcp",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("not in the interfaces file: %q\n%s", want, b)
		}
	}
	if strings.Contains(b, "iface eth1 inet static") {
		t.Errorf("eth1 keeps the address the bridge has now:\n%s", b)
	}
	// Taken down while the file still said how, then up from the new one: the bridge first.
	calls := f.ifcalls()
	if !strings.Contains(calls, "down br-lan") || !strings.Contains(calls, "down eth1 static") || !strings.HasSuffix(calls, "up br-lan,up eth1,up eth2,") {
		t.Errorf("ifupdown asked: %s", calls)
	}
	if f.roles.Lan() != LANBridge || strings.Join(f.roles.LanPorts(), ",") != "eth1,eth2" || f.roles.LanAddr() != "192.168.50.1" {
		t.Errorf("the roles: %q %v %q", f.roles.Lan(), f.roles.LanPorts(), f.roles.LanAddr())
	}
	if f.conf2(t, "lan_iface") != "br-lan" || f.conf2(t, "lan_ports") != "eth1,eth2" || f.conf2(t, "wan_iface") != "eth0" {
		t.Errorf("panel.conf:\n%s", f.file(f.panel))
	}
	dns := f.file(f.dnsConf)
	if !strings.Contains(dns, "interface=br-lan") || !strings.Contains(dns, "192.168.50.150,192.168.50.199") {
		t.Errorf("dnsmasq:\n%s", dns)
	}
	rules := f.conf(t)
	if !strings.Contains(rules, `iifname "br-lan"`) || strings.Contains(rules, `"eth1"`) {
		t.Errorf("the firewall's rules:\n%s", rules)
	}
	if s := f.fwScope(t); s != scopePorts {
		t.Fatalf("not waiting to be kept: %q", s)
	}
	if st := f.portsState(t); st["pending"] != true {
		t.Error("the card isn't told it's waiting")
	}
	// The Network page's interfaces wait meanwhile.
	if why := f.cfg.Interfaces.Hold(); !strings.Contains(why, "ports") {
		t.Errorf("the interfaces don't wait: %q", why)
	}

	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "the record goes once kept", func() bool {
		_, err := os.Stat(filepath.Join(f.cfg.StateDir, "ports-change.json"))
		return err != nil
	})
	if !strings.Contains(f.file(filepath.Join(f.cfg.StateDir, "model.json")), `"br-lan"`) {
		t.Error("the stored rules don't name the bridge")
	}
	// The interfaces list doesn't change the bridge's ports.
	v, _ := f.reg.Lookup("net.iface.render")
	raw, _ := json.Marshal(map[string]any{"name": "eth2", "auto": true, "family": "inet", "method": "dhcp"})
	got, _ := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: raw, Actor: proto.Actor{User: "robin"}})
	if b, _ := json.Marshal(got); !strings.Contains(string(b), "part of the home network’s bridge") {
		t.Errorf("a bridge port changed from the interfaces list: %s", b)
	}

	// And back to one port: the bridge goes, eth1 has the address again, eth2 is not used.
	os.Remove(filepath.Join(f.dir, "ifcalls"))
	if res := f.setPorts(t, []string{"eth1"}, "eth0"); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	b = f.file(f.ifaces)
	if strings.Contains(b, "br-lan") || !strings.Contains(b, "auto eth1\niface eth1 inet static\n    address 192.168.50.1") ||
		!strings.Contains(b, "iface eth2 inet manual") || strings.Contains(b, "allow-hotplug eth2") {
		t.Errorf("back to one port:\n%s", b)
	}
	if f.roles.Lan() != "eth1" || len(f.conf2(t, "lan_ports")) != 0 {
		t.Errorf("the roles: %q %q", f.roles.Lan(), f.conf2(t, "lan_ports"))
	}
	_ = before
}

func TestAPortsChangeNotKeptGoesBack(t *testing.T) {
	f := portsFixture(t, nil)
	ifaces, panel := f.file(f.ifaces), f.file(f.panel)
	dhcp, _ := f.cfg.DHCP.Settings()
	rules := f.conf(t)
	if res := f.setPorts(t, []string{"eth1", "eth2"}, "eth0"); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "the ports are put back", func() bool {
		_, err := os.Stat(filepath.Join(f.cfg.StateDir, "ports-change.json"))
		return err != nil
	})
	settle()
	if b := f.file(f.ifaces); b != ifaces {
		t.Errorf("the interfaces file:\n%s\nwas\n%s", b, ifaces)
	}
	if f.roles.Lan() != "eth1" || f.roles.LanPorts()[0] != "eth1" || f.conf2(t, "lan_iface") != "eth1" {
		t.Errorf("the roles: %q %v\n%s\nwas\n%s", f.roles.Lan(), f.roles.LanPorts(), f.file(f.panel), panel)
	}
	if now, _ := f.cfg.DHCP.Settings(); now != dhcp {
		t.Errorf("the DHCP settings: %s", now)
	}
	if now := f.conf(t); now != rules {
		t.Errorf("the firewall:\n%s", now)
	}
	if !strings.Contains(f.ifcalls(), "up eth1") {
		t.Errorf("eth1 not brought up again: %s", f.ifcalls())
	}
}

/* Moving the internet to the USB card, the old port into the home network:
 * the firewall's rules for the internet side follow it. */
func TestTheInternetMovesToAnotherPort(t *testing.T) {
	f := portsFixture(t, nil)
	if res := f.setPorts(t, []string{"eth1", "eth0"}, "eth2"); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	b := f.file(f.ifaces)
	if !strings.Contains(b, "auto eth2\niface eth2 inet dhcp") || !strings.Contains(b, "allow-hotplug eth0\niface eth0 inet manual") {
		t.Errorf("the interfaces:\n%s", b)
	}
	if f.roles.Wan() != "eth2" || f.conf2(t, "wan_iface") != "eth2" {
		t.Errorf("the internet's port: %q", f.roles.Wan())
	}
	rules := f.conf(t)
	if !strings.Contains(rules, `oifname "eth2"`) || strings.Contains(rules, `"eth0"`) {
		t.Errorf("the rules don't follow the internet:\n%s", rules)
	}
	if !strings.Contains(f.ifcalls(), "down eth0 dhcp") {
		t.Errorf("the old internet port's DHCP client wasn't stopped first: %s", f.ifcalls())
	}
}

func TestAPortsChangeThatCantBeMadeIsRefusedFirst(t *testing.T) {
	cases := []struct {
		name     string
		home     []string
		internet string
		arrives  string
		want     string
	}{
		{"nothing changes", []string{"eth1"}, "eth0", "eth1", "like that already"},
		{"no internet", []string{"eth1"}, "", "eth1", ""},
		{"both", []string{"eth1", "eth0"}, "eth0", "eth1", "both the internet’s port and the home network’s"},
		{"internet over wi-fi", []string{"eth1"}, "wlan0", "eth1", "doesn’t connect to the internet over Wi-Fi"},
		{"wi-fi not the panel's", []string{"eth1", "wlan0"}, "eth0", "eth1", "the panel’s own access point"},
		{"not a port", []string{"eth1", "eth7"}, "eth0", "eth1", "eth7 is not one of this machine’s ports"},
		{"the bridge itself", []string{"br-lan"}, "eth0", "eth1", "not one of this machine’s ports"},
		{"from the internet side", []string{"eth1", "eth0"}, "eth2", "eth0", "you are connected through eth0, the internet’s port"},
		{"the port in use dropped", []string{"eth2"}, "eth0", "eth1", "you are connected through eth1, and it would no longer be used"},
	}
	f := portsFixture(t, nil)
	ifaces, panel := f.file(f.ifaces), f.file(f.panel)
	for _, c := range cases {
		f.arrives = c.arrives
		if c.internet == "" {
			v, _ := f.reg.Lookup("core.ports.set")
			if err := v.Validate(json.RawMessage(`{"home":["eth1"]}`)); err == nil {
				t.Errorf("%s: no internet port accepted", c.name)
			}
			continue
		}
		res := f.setPorts(t, c.home, c.internet)
		if res["ok"] == true || !strings.Contains(res["problem"].(string), c.want) {
			t.Errorf("%s: %v", c.name, res)
		}
	}
	if f.file(f.ifaces) != ifaces || f.file(f.panel) != panel || f.fwScope(t) != "" {
		t.Error("something changed for a refused change")
	}
	if _, err := os.Stat(filepath.Join(f.cfg.StateDir, "ports-change.json")); err == nil {
		t.Error("a record left for a refused change")
	}
}

/* The panel's own Wi-Fi joins the bridge: no address of its own in the
 * interfaces file, and hostapd puts it there. */
func TestThePanelsWiFiJoinsTheHomeNetwork(t *testing.T) {
	f := portsFixture(t, func(dir string, cfg *FirewallConfig) {
		c := filepath.Join(dir, "hostapd.conf")
		os.WriteFile(c, []byte(hostapdconf.Marker+", 2026-11-23T12:00:00Z\ninterface=wlan0\nssid2=5468756973\n"), 0o600)
		cfg.PanelAP = PanelAccessPoint(c)
	})
	for _, p := range f.portsState(t)["ports"].([]any) {
		if pv := p.(map[string]any); pv["iface"] == "wlan0" && pv["ap"] != true {
			t.Errorf("the panel's access point not said: %v", pv)
		}
	}
	if res := f.setPorts(t, []string{"eth1", "wlan0"}, "eth0"); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	b := f.file(f.ifaces)
	if !strings.Contains(b, "iface wlan0 inet manual") || strings.Contains(b, "wlan0 master") || strings.Contains(b, "auto wlan0") {
		t.Errorf("the Wi-Fi port:\n%s", b)
	}
	if strings.Join(f.roles.LanPorts(), ",") != "eth1,wlan0" {
		t.Errorf("the members: %v", f.roles.LanPorts())
	}
}

/* A change undone while the broker was down goes back once the interfaces
 * can be changed; one never committed (the broker stopped half-way) too. */
func TestAPortsChangeThatExpiresAcrossARestartGoesBack(t *testing.T) {
	f := portsFixture(t, nil)
	ifaces := f.file(f.ifaces)
	if res := f.setPorts(t, []string{"eth1", "eth2"}, "eth0"); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	pend := filepath.Join(f.cfg.StateDir, "pending.json")
	b, _ := os.ReadFile(pend)
	var p map[string]any
	json.Unmarshal(b, &p)
	p["deadline"] = "2000-01-01T00:00:00Z"
	b, _ = json.Marshal(p)
	os.WriteFile(pend, b, 0o600)

	c, _ := conf.Load(f.panel)
	cfg := f.cfg
	cfg.Roles = NewNetRoles(c.Str("lan_iface", ""), c.Str("lan_addr", ""), c.Str("wan_iface", ""), f.panel).WithLanPorts(c.List("lan_ports"))
	if cfg.Roles.Lan() != LANBridge || len(cfg.Roles.LanPorts()) != 2 {
		t.Fatalf("panel.conf read back: %q %v", cfg.Roles.Lan(), cfg.Roles.LanPorts())
	}
	ctl := &InterfacesControl{}
	cfg.Interfaces = ctl
	if err := RegisterFirewallVerbs(NewRegistry(), cfg); err != nil {
		t.Fatal(err)
	}
	if err := RegisterInterfaceVerbs(NewRegistry(), f.ifacesConfig(ctl)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the ports are put back", func() bool {
		_, err := os.Stat(filepath.Join(cfg.StateDir, "ports-change.json"))
		return err != nil
	})
	settle()
	if got := f.file(f.ifaces); got != ifaces {
		t.Errorf("the interfaces:\n%s", got)
	}
	if cfg.Roles.Lan() != "eth1" {
		t.Errorf("the roles: %q", cfg.Roles.Lan())
	}
}

func TestPortsInterfacesLeavesWhatDoesntChange(t *testing.T) {
	cur := "auto lo\niface lo inet loopback\n\nauto eth0\niface eth0 inet static\n    address 203.0.113.5\n    netmask 255.255.255.0\n    gateway 203.0.113.1\n\n" +
		"auto eth1\niface eth1 inet static\n    address 192.168.50.1\n    netmask 255.255.255.0\n"
	r := &portsRecord{PrevLan: "eth1", PrevAddr: "192.168.50.1", Lan: LANBridge, Addr: "192.168.50.1",
		Ports: []string{"eth1", "eth2"}, Wan: "eth0", OldUplink: "eth0"}
	body, names := portsInterfaces(cur, r, map[string]bool{})
	if strings.Join(names, ",") != "br-lan,eth1,eth2" {
		t.Errorf("changed: %v", names)
	}
	// The internet's port, static by hand, untouched.
	if !strings.Contains(body, "gateway 203.0.113.1") {
		t.Errorf("the internet's port was rewritten:\n%s", body)
	}
	// Nothing to do, nothing changed.
	same, none := portsInterfaces(cur, &portsRecord{PrevLan: "eth1", PrevAddr: "192.168.50.1", Lan: "eth1", Addr: "192.168.50.1",
		Ports: []string{"eth1"}, Wan: "eth0", OldUplink: "eth0"}, nil)
	if same != cur || len(none) != 0 {
		t.Errorf("nothing to do changed something: %v\n%s", none, same)
	}
}

func TestRenamePortsAtOnce(t *testing.T) {
	rs := &nftconf.Ruleset{Rules: []nftconf.Rule{{In: "eth1", Out: "eth0"}, {In: "eth0"}}}
	renamePorts(rs, map[string]string{"eth1": "eth0", "eth0": "eth2"})
	if rs.Rules[0].In != "eth0" || rs.Rules[0].Out != "eth2" || rs.Rules[1].In != "eth2" {
		t.Errorf("%+v", rs.Rules)
	}
}

// The script that applies a change reads as sh.
func TestRearrangeScriptIsShell(t *testing.T) {
	s := rearrangeScript([]string{"br-lan", "eth1", "wlan0"}, "/etc/network/interfaces", "ifup", "ip")
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(s)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s\n%s", err, out, s)
	}
	if !strings.Contains(s, "ifup' 'br-lan' || rc=1") {
		t.Errorf("%s", s)
	}
}
