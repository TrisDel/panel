package server

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"os/exec"
	"panel/internal/hostapdconf"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/conf"
)

/* Switching Router on for a device that is not a router yet (1.97.0):
 * router_on.go. Real nft; the ports, the route lookup, ifup and dnsmasq's
 * restart replaced. */

const plainIfaces = "auto lo\niface lo inet loopback\n\nauto eth0\niface eth0 inet dhcp\n"

type plainFixture struct {
	*hostFixture
	ifctl   *InterfacesControl
	dir     string
	ifaces  string
	panel   string // panel.conf
	dnsConf string
	roles   *NetRoles
	arrives string
	noRoute bool
	ports   []PortFact
}

func newPlainFixture(t *testing.T) *plainFixture {
	t.Helper()
	return newPlainFixtureWith(t, nil)
}

func newPlainFixtureWith(t *testing.T, tweak func(dir string, cfg *FirewallConfig)) *plainFixture {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	stubStartup(t, nil)
	f := &plainFixture{dir: t.TempDir(), arrives: "eth0", ports: []PortFact{
		{Name: "eth0", Addr: "192.168.1.5"},
		{Name: "eth1"},
		{Name: "wlan0", Wireless: true},
	}}
	f.panel = filepath.Join(f.dir, "panel.conf")
	os.WriteFile(f.panel, []byte("wan_iface = eth0\n"), 0o644)
	f.roles = NewNetRoles("", "", "eth0", f.panel)

	g := newGateFixture(t, routerModules())
	g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, false, "test")

	f.ifaces = filepath.Join(f.dir, "interfaces")
	os.WriteFile(f.ifaces, []byte(plainIfaces), 0o644)
	ctl := &InterfacesControl{}
	f.ifctl = ctl
	reg := NewRegistry()
	if err := RegisterInterfaceVerbs(reg, f.ifacesConfig(ctl)); err != nil {
		t.Fatal(err)
	}
	dhcp := &DHCPControl{}
	f.dnsConf = filepath.Join(f.dir, "dnsmasq.conf")
	if err := RegisterDHCPVerbs(reg, DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: f.dnsConf, StateDir: filepath.Join(f.dir, "dhcp"),
		ServiceCmd: []string{"true"}, Roles: f.roles, Control: dhcp,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := fwConfig(t)
	cfg.WanIface = "eth0"
	cfg.Roles = f.roles
	cfg.Gate = g.gate
	cfg.DnsmasqOn, cfg.DnsmasqOff = [][]string{{"true"}}, [][]string{{"true"}}
	cfg.Interfaces = ctl
	cfg.DHCP = dhcp
	cfg.RouteVia = func(ctx context.Context, a netip.Addr) (string, error) {
		if f.noRoute {
			return "", os.ErrNotExist
		}
		return f.arrives, nil
	}
	cfg.ProbePorts = func(ctx context.Context) ([]PortFact, error) { return f.ports, nil }
	if tweak != nil {
		tweak(f.dir, &cfg)
	}
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	RegisterModuleVerbs(reg, g.gate)
	f.hostFixture = &hostFixture{cfg: cfg, gate: g.gate, reg: reg}
	return f
}

/* ifacesConfig is the interfaces subject with ifup, ifdown and ip(8)
 * replaced by scripts that write down what they were asked -- and an ifup
 * that refuses an interface the file does not name, as ifupdown does. */
func (f *plainFixture) ifacesConfig(ctl *InterfacesControl) InterfacesConfig {
	log := filepath.Join(f.dir, "ifcalls")
	script := func(name, body string) string {
		p := filepath.Join(f.dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755)
		return p
	}
	return InterfacesConfig{ConfPath: f.ifaces, StateDir: filepath.Join(f.dir, "ifstate"), Control: ctl,
		IfupPath: script("ifup", "echo up $1 >> "+log+"; grep -q \"^iface $1 \" "+f.ifaces+
			" || { echo \"ifup: unknown interface $1\" >&2; exit 1; }"),
		// Says what the file said of the port when it was taken down.
		IfdownPath: script("ifdown", "echo down $1 $(grep \"^iface $1 inet\" "+f.ifaces+
			" | awk '{print $4}') >> "+log),
		IPPath: script("ip", "echo ip \"$@\" >> "+log),
	}
}

func (f *plainFixture) ifcalls() string {
	return strings.Join(strings.Fields(strings.ReplaceAll(f.file(filepath.Join(f.dir, "ifcalls")), "\n", ",")), " ")
}

func (f *plainFixture) on(t *testing.T, lan, addr string) map[string]any {
	t.Helper()
	v, _ := f.reg.Lookup("core.modules.set")
	args := map[string]any{"id": "router", "enabled": true}
	if lan != "" {
		args["lan_iface"] = lan
	}
	if addr != "" {
		args["lan_addr"] = addr
	}
	raw, _ := json.Marshal(args)
	if err := v.Validate(raw); err != nil {
		t.Fatal(err)
	}
	got, err := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: raw,
		Actor: proto.Actor{User: "robin", RemoteAddr: "192.168.1.20:5000"}})
	if err != nil {
		t.Fatal(err)
	}
	return got.(map[string]any)
}

func (f *plainFixture) panelConf(t *testing.T) (lan, addr string) {
	t.Helper()
	c, err := conf.Load(f.panel)
	if err != nil {
		t.Fatal(err)
	}
	return c.Str("lan_iface", ""), c.Str("lan_addr", "")
}

func (f *plainFixture) notice(t *testing.T) map[string]any {
	t.Helper()
	for _, m := range f.gate.states(context.Background()) {
		if m.ID == "router" {
			return m.Notice
		}
	}
	t.Fatal("no router in the list")
	return nil
}

func (f *plainFixture) file(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func (f *plainFixture) answer(t *testing.T, keep bool, from string) map[string]any {
	t.Helper()
	v, _ := f.reg.Lookup("core.router.wan-access")
	raw, _ := json.Marshal(map[string]any{"keep": keep})
	got, err := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: raw,
		Actor: proto.Actor{User: "robin", RemoteAddr: from}})
	if err != nil {
		t.Fatal(err)
	}
	return got.(map[string]any)
}

func TestAPlainDeviceIsAskedForItsLANPort(t *testing.T) {
	f := newPlainFixture(t)
	if n := f.notice(t); n == nil || n["kind"] != "choose-lan" {
		t.Errorf("the Modules page is not told to ask for a LAN port: %v", n)
	}
	res := f.on(t, "", "")
	if res["ok"] == true || !strings.Contains(res["problem"].(string), "choose which port") {
		t.Errorf("switched on with no LAN port: %v", res)
	}
	if f.gate.Enabled("router") {
		t.Error("Router is on")
	}

	v, _ := f.reg.Lookup("core.router.lan")
	got, err := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	ports := m["ports"].([]LANPort)
	if m["wan"] != "eth0" || len(ports) != 1 || ports[0].Iface != "eth1" || ports[0].Kind != "wired" {
		t.Errorf("the choices: %+v", m)
	}
	if notes := m["notes"].([]string); len(notes) != 1 || !strings.HasPrefix(notes[0], "wlan0 ") {
		t.Errorf("the Wi-Fi port is not explained: %v", notes)
	}
	if m["default_addr"] != "192.168.50.1" {
		t.Errorf("default address: %v", m["default_addr"])
	}
}

func TestSwitchingRouterOnSetsUpTheChosenLAN(t *testing.T) {
	f := newPlainFixture(t)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	if b := f.file(f.ifaces); !strings.Contains(b, "iface eth1 inet static") || !strings.Contains(b, "192.168.50.1") {
		t.Errorf("the LAN port was not given its address:\n%s", b)
	}
	if lan, addr := f.panelConf(t); lan != "eth1" || addr != "192.168.50.1" {
		t.Errorf("panel.conf: lan_iface=%q lan_addr=%q", lan, addr)
	}
	if f.roles.Lan() != "eth1" {
		t.Errorf("the roles say %q", f.roles.Lan())
	}
	if !strings.Contains(f.file(f.dnsConf), "interface=eth1") {
		t.Errorf("dnsmasq does not serve the new LAN:\n%s", f.file(f.dnsConf))
	}
	rules := f.conf(t)
	if installedMode(f.cfg.ConfPath) != "router" || !strings.Contains(rules, `iifname "eth1"`) {
		t.Errorf("not the router's rules for eth1:\n%s", rules)
	}
	// Reachable from the WAN during the window (decision 17).
	if !strings.Contains(rules, `iifname "eth0" tcp dport 8443 counter`) {
		t.Errorf("the panel is not open from the WAN during the switch:\n%s", rules)
	}
	if n := f.notice(t); n != nil {
		t.Errorf("asked before the switch is kept: %v", n)
	}

	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "the question is asked once the switch is kept", func() bool {
		n := f.notice(t)
		return n != nil && n["kind"] == "wan-access" && n["wan"] == "eth0" && n["lan_addr"] == "192.168.50.1"
	})
	/* Waited for, not looked at once (1.137.1): the record goes after the
	 * keep is settled, in the background, and the question can be asked
	 * first -- under the whole package's load this failed once. */
	eventually(t, "the undo record goes", func() bool {
		_, err := os.Stat(filepath.Join(f.cfg.StateDir, "router-on.json"))
		return err != nil
	})
	if !strings.Contains(f.file(filepath.Join(f.cfg.StateDir, "model.json")), "wan_panel") {
		t.Error("the router's stored rules do not have what is in force")
	}
}

func TestARouterSwitchOnNotKeptPutsTheLANBack(t *testing.T) {
	f := newPlainFixture(t)
	confBefore := f.file(f.panel)
	// Settings of its own on the DHCP page, from before there was a LAN.
	os.MkdirAll(filepath.Dir(f.cfg.DHCP.mgr.ModelPath()), 0o700)
	os.WriteFile(f.cfg.DHCP.mgr.ModelPath(), []byte(`{"interface":"eth9","router":"10.5.5.1"}`), 0o600)
	dhcpBefore, _ := f.cfg.DHCP.Settings()
	if res := f.on(t, "eth1", "10.9.8.1"); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	if now, _ := f.cfg.DHCP.Settings(); now == dhcpBefore {
		t.Error("the DHCP settings did not follow the new LAN")
	}
	f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "Router is off again", func() bool { return !f.gate.Enabled("router") })
	/* Waited for, not slept on (1.124.0): Router reads off before the
	 * undo has finished putting the LAN back, and a fixed 150 ms was not
	 * enough with the whole suite running -- the checks below ran first,
	 * failed, and the test's directory went from under the undo. */
	eventually(t, "the LAN is put back", func() bool {
		_, err := os.Stat(filepath.Join(f.cfg.StateDir, "router-on.json"))
		now, _ := f.cfg.DHCP.Settings()
		return f.file(f.ifaces) == plainIfaces && os.IsNotExist(err) && now == dhcpBefore
	})
	settle()
	if b := f.file(f.ifaces); b != plainIfaces {
		t.Errorf("the interfaces were not put back:\n%s", b)
	}
	if lan, addr := f.panelConf(t); lan != "" || addr != "" || f.roles.Lan() != "" {
		t.Errorf("panel.conf still names a LAN: %q %q (roles %q)\n%s", lan, addr, f.roles.Lan(), confBefore)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.StateDir, "router-on.json")); err == nil {
		t.Error("the undo record is left behind")
	}
	if now, _ := f.cfg.DHCP.Settings(); now != dhcpBefore {
		t.Errorf("the DHCP settings were not put back: %s", now)
	}
	if n := f.notice(t); n == nil || n["kind"] != "choose-lan" {
		t.Errorf("not back to asking for a LAN port: %v", n)
	}
	if installedMode(f.cfg.ConfPath) != "host" {
		t.Errorf("the base firewall was not put back:\n%s", f.conf(t))
	}
}

func TestALANThatCannotBeUsedIsRefusedBeforeAnythingChanges(t *testing.T) {
	cases := []struct {
		name, lan, addr, want string
		setup                 func(f *plainFixture)
	}{
		{"the internet port", "eth0", "", "the port with the internet", nil},
		{"a port that is not there", "eth7", "", "not a port this machine can use", nil},
		{"Wi-Fi that is not an access point", "wlan0", "", "not running as an access point", nil},
		{"the WAN's network", "eth1", "192.168.1.1", "same network as the internet side", nil},
		{"a network address", "eth1", "10.0.0.0", "not an address", nil},
		{"the session's own port", "eth1", "", "cut you off", func(f *plainFixture) { f.arrives = "eth1" }},
		{"an unknown route", "eth1", "", "could not tell", func(f *plainFixture) { f.noRoute = true }},
		{"an access point's address changed", "wlan0", "10.0.0.9", "keeps the address", func(f *plainFixture) {
			f.ports[2].AP, f.ports[2].Addr = true, "10.0.0.1"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newPlainFixture(t)
			if c.setup != nil {
				c.setup(f)
			}
			confBefore, rulesBefore := f.file(f.panel), f.conf(t)
			res := f.on(t, c.lan, c.addr)
			if res["ok"] == true || !strings.Contains(res["problem"].(string), c.want) {
				t.Fatalf("want %q, got %v", c.want, res)
			}
			if f.file(f.ifaces) != plainIfaces || f.file(f.panel) != confBefore || f.conf(t) != rulesBefore {
				t.Error("something was changed")
			}
			if f.gate.Enabled("router") || f.roles.Lan() != "" {
				t.Error("Router or the roles changed")
			}
		})
	}
}

func TestAnAccessPointKeepsItsAddress(t *testing.T) {
	f := newPlainFixture(t)
	f.ports[2].AP, f.ports[2].Addr = true, "10.0.0.1"
	f.arrives = "wlan0" // connected over the access point: nothing of it changes
	if res := f.on(t, "wlan0", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	if f.file(f.ifaces) != plainIfaces {
		t.Errorf("the interfaces file was changed for an access point:\n%s", f.file(f.ifaces))
	}
	if lan, addr := f.panelConf(t); lan != "wlan0" || addr != "10.0.0.1" {
		t.Errorf("panel.conf: %q %q", lan, addr)
	}
}

/* The panel's own Wi-Fi (1.145.0) is a LAN port as a cable is: offered
 * though it has no address yet, and given the LAN's; somebody else's
 * access point is not offered without one. */
func TestThePanelsOwnWiFiIsGivenTheLANsAddress(t *testing.T) {
	f := newPlainFixtureWith(t, func(dir string, cfg *FirewallConfig) {
		conf := filepath.Join(dir, "hostapd.conf")
		os.WriteFile(conf, []byte(hostapdconf.Marker+", 2026-10-07T12:00:00Z\ninterface=wlan0\nssid2=5468756973\n"), 0o600)
		cfg.PanelAP = PanelAccessPoint(conf)
	})
	if res := f.on(t, "wlan0", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	if !strings.Contains(f.file(f.ifaces), "iface wlan0 inet static") || !strings.Contains(f.file(f.ifaces), "address 192.168.50.1") {
		t.Errorf("the Wi-Fi port not given the LAN's address:\n%s", f.file(f.ifaces))
	}
	if lan, addr := f.panelConf(t); lan != "wlan0" || addr != "192.168.50.1" {
		t.Errorf("panel.conf: %q %q", lan, addr)
	}
	// The panel's Wi-Fi on another port: this one is not offered.
	g := newPlainFixtureWith(t, func(dir string, cfg *FirewallConfig) {
		conf := filepath.Join(dir, "hostapd.conf")
		os.WriteFile(conf, []byte(hostapdconf.Marker+"\ninterface=wlan1\n"), 0o600)
		cfg.PanelAP = PanelAccessPoint(conf)
	})
	if res := g.on(t, "wlan0", ""); res["ok"] == true || strings.Contains(g.file(g.ifaces), "iface wlan0 inet static") {
		t.Errorf("a Wi-Fi port not the panel's taken as the LAN: %v\n%s", res, g.file(g.ifaces))
	}
	// A hand-written file, or one for another port: not the panel's.
	dir := t.TempDir()
	conf := filepath.Join(dir, "hostapd.conf")
	os.WriteFile(conf, []byte("interface=wlan0\nssid=Handmade\n"), 0o600)
	if PanelAccessPoint(conf)("wlan0") {
		t.Error("a hand-written file taken for the panel's")
	}
	os.WriteFile(conf, []byte(hostapdconf.Marker+"\ninterface=wlan1\n"), 0o600)
	if PanelAccessPoint(conf)("wlan0") || !PanelAccessPoint(conf)("wlan1") {
		t.Error("the port the file is for")
	}
	if PanelAccessPoint(filepath.Join(dir, "none"))("wlan0") {
		t.Error("no file")
	}
}

func TestTheQuestionAboutTheWAN(t *testing.T) {
	keep := func(t *testing.T) *plainFixture {
		f := newPlainFixture(t)
		if res := f.on(t, "eth1", ""); res["ok"] != true {
			t.Fatalf("%v", res)
		}
		f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
		eventually(t, "asked", func() bool { return f.notice(t) != nil })
		return f
	}
	t.Run("kept", func(t *testing.T) {
		f := keep(t)
		if res := f.answer(t, true, "192.168.1.20:5000"); res["ok"] != true {
			t.Fatalf("%v", res)
		}
		if f.notice(t) != nil || !strings.Contains(f.conf(t), `iifname "eth0" tcp dport 8443 counter`) {
			t.Errorf("keeping it changed something, or the question stays: %v\n%s", f.notice(t), f.conf(t))
		}
	})
	t.Run("closed from the LAN", func(t *testing.T) {
		f := keep(t)
		f.arrives = "eth1"
		res := f.answer(t, false, "192.168.50.20:5000")
		if res["ok"] != true || res["cut"] != false || f.pendingToken(t) == "" {
			t.Fatalf("not closed through a confirm window: %v", res)
		}
		if strings.Contains(f.conf(t), `iifname "eth0" tcp dport 8443`) {
			t.Errorf("still open from the WAN:\n%s", f.conf(t))
		}
		// Answered once the close is kept, not before (review, 1.97.0).
		if n := f.notice(t); n == nil || n["closing"] != true {
			t.Errorf("while closing waits to be confirmed: %v", n)
		}
		f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
		eventually(t, "answered once kept", func() bool { return f.notice(t) == nil })
	})
	t.Run("closed from the LAN, not kept", func(t *testing.T) {
		f := keep(t)
		f.arrives = "eth1"
		f.answer(t, false, "192.168.50.20:5000")
		f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
		eventually(t, "asked again", func() bool {
			n := f.notice(t)
			return n != nil && n["kind"] == "wan-access" && n["closing"] == false
		})
		if !strings.Contains(f.conf(t), `iifname "eth0" tcp dport 8443 counter`) {
			t.Errorf("the rules did not come back:\n%s", f.conf(t))
		}
	})
	t.Run("closed from the WAN", func(t *testing.T) {
		f := keep(t)
		res := f.answer(t, false, "192.168.1.20:5000")
		if res["ok"] != true || res["cut"] != true || f.pendingToken(t) != "" {
			t.Fatalf("closing from the WAN should not wait for a confirmation it cannot get: %v", res)
		}
		if strings.Contains(f.file(filepath.Join(f.cfg.StateDir, "model.json")), "wan_panel") {
			t.Error("the stored rules still open the panel to the WAN")
		}
	})
	t.Run("nothing to answer", func(t *testing.T) {
		f := newPlainFixture(t)
		if res := f.answer(t, false, "192.168.1.20:5000"); res["ok"] == true {
			t.Fatalf("%v", res)
		}
	})
	t.Run("asked again after Router off and on", func(t *testing.T) {
		f := keep(t)
		v, _ := f.reg.Lookup("core.modules.set")
		for _, on := range []bool{false, true} {
			raw, _ := json.Marshal(map[string]any{"id": "router", "enabled": on, "lan": "keep"})
			if got, _ := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: raw,
				Actor: proto.Actor{User: "robin", RemoteAddr: "192.168.1.20:5000"}}); got.(map[string]any)["ok"] != true {
				t.Fatalf("%v", got)
			}
			if !on && f.notice(t) != nil {
				t.Errorf("asked with Router off: %v", f.notice(t))
			}
			f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
			settle()
		}
		if n := f.notice(t); n == nil || n["kind"] != "wan-access" {
			t.Errorf("the panel is open from the WAN again and nothing asks: %v", n)
		}
	})
	t.Run("not asked once the rules are gone", func(t *testing.T) {
		f := keep(t)
		mp := filepath.Join(f.cfg.StateDir, "model.json")
		var rs struct {
			Rules []map[string]any `json:"rules"`
		}
		json.Unmarshal([]byte(f.file(mp)), &rs)
		var m map[string]any
		json.Unmarshal([]byte(f.file(mp)), &m)
		kept := []map[string]any{}
		for _, r := range rs.Rules {
			if !wanAccessIDs[r["id"].(string)] {
				kept = append(kept, r)
			}
		}
		m["rules"] = kept
		b, _ := json.Marshal(m)
		os.WriteFile(mp, b, 0o600)
		if n := f.notice(t); n != nil {
			t.Errorf("asked about rules that are not there: %v", n)
		}
	})
}

func TestTheLANChoiceIsChecked(t *testing.T) {
	for _, args := range []string{
		`{"id":"router","enabled":true,"lan_iface":"eth1; rm -rf /"}`,
		`{"id":"router","enabled":true,"lan_iface":"eth1","lan_addr":"fe80::1"}`,
		`{"id":"router","enabled":true,"lan_iface":"eth1","lan_addr":"300.1.1.1"}`,
		`{"id":"router","enabled":false,"lan_iface":"eth1"}`,
	} {
		if _, err := parseModuleSet(json.RawMessage(args)); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
	if _, err := parseModuleSet(json.RawMessage(`{"id":"router","enabled":true,"lan_iface":"eth1","lan_addr":"10.1.2.1"}`)); err != nil {
		t.Error(err)
	}
}

func (f *plainFixture) pendingToken(t *testing.T) string {
	return (&routerFixture{hostFixture: f.hostFixture}).pendingToken(t)
}

func TestALANIsPutBackWhenTheRoutersFirewallCannotGoIn(t *testing.T) {
	nft, _ := exec.LookPath("nft")
	f := newPlainFixtureWith(t, func(dir string, cfg *FirewallConfig) {
		script := filepath.Join(dir, "nft")
		os.WriteFile(script, []byte("#!/bin/sh\nif [ -e "+filepath.Join(dir, "fail")+
			" ] && [ \"$1\" = -c ]; then echo refused >&2; exit 1; fi\nexec "+nft+" \"$@\"\n"), 0o755)
		cfg.NftPath = script
	})
	os.WriteFile(filepath.Join(f.dir, "fail"), nil, 0o644)
	res := f.on(t, "eth1", "")
	if res["ok"] == true {
		t.Fatalf("switched on though the rules could not go in: %v", res)
	}
	if f.file(f.ifaces) != plainIfaces || f.roles.Lan() != "" {
		t.Errorf("the LAN was left set up:\n%s", f.file(f.ifaces))
	}
	if lan, _ := f.panelConf(t); lan != "" {
		t.Errorf("panel.conf names %q", lan)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.StateDir, "router-on.json")); err == nil {
		t.Error("the undo record is left behind")
	}
}

/* A switch on undone while the broker was down (1.97.0): the LAN goes back
 * once the interfaces can be changed -- they are registered after the
 * firewall, so not before. */
func TestASwitchOnThatExpiresAcrossARestartPutsTheLANBack(t *testing.T) {
	f := newPlainFixture(t)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	pend := filepath.Join(f.cfg.StateDir, "pending.json")
	b, _ := os.ReadFile(pend)
	var p map[string]any
	json.Unmarshal(b, &p)
	p["deadline"] = "2000-01-01T00:00:00Z"
	b, _ = json.Marshal(p)
	os.WriteFile(pend, b, 0o600)

	// "Restart": the roles read from panel.conf, a control not filled yet.
	lan, addr := f.panelConf(t)
	cfg := f.cfg
	cfg.Roles = NewNetRoles(lan, addr, "eth0", f.panel)
	ctl := &InterfacesControl{}
	cfg.Interfaces = ctl
	if err := RegisterFirewallVerbs(NewRegistry(), cfg); err != nil {
		t.Fatal(err)
	}
	if f.gate.Enabled("router") || installedMode(cfg.ConfPath) != "host" {
		t.Errorf("after the restart: router=%v, file %q", f.gate.Enabled("router"), installedMode(cfg.ConfPath))
	}
	if err := RegisterInterfaceVerbs(NewRegistry(), f.ifacesConfig(ctl)); err != nil {
		t.Fatal(err)
	}
	if b := f.file(f.ifaces); b != plainIfaces {
		t.Errorf("the LAN port was not put back:\n%s", b)
	}
	if lan, _ := f.panelConf(t); lan != "" || cfg.Roles.Lan() != "" {
		t.Errorf("panel.conf still names %q", lan)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "router-on.json")); err == nil {
		t.Error("the undo record is left behind")
	}
}

// Kept, but the broker died before it could ask: asked at the next start.
func TestAKeptSwitchOnIsAskedAboutAfterARestart(t *testing.T) {
	f := newPlainFixture(t)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	record := f.file(filepath.Join(f.cfg.StateDir, "router-on.json"))
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "asked", func() bool { return f.notice(t) != nil })
	// As if it died before settling: the record back, the question not asked.
	os.Remove(filepath.Join(f.cfg.StateDir, "wan-question.json"))
	os.WriteFile(filepath.Join(f.cfg.StateDir, "router-on.json"), []byte(record), 0o600)
	if err := RegisterFirewallVerbs(NewRegistry(), f.cfg); err != nil {
		t.Fatal(err)
	}
	if n := f.notice(t); n == nil || n["kind"] != "wan-access" {
		t.Errorf("not asked after the restart: %v", n)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.StateDir, "router-on.json")); err == nil {
		t.Error("the record is left behind")
	}
	if f.file(f.ifaces) == plainIfaces {
		t.Error("a kept switch was undone")
	}
}

// Restarted inside the window: still undone if it is then not confirmed.
func TestASwitchOnStillInItsWindowAfterARestartIsStillUndone(t *testing.T) {
	f := newPlainFixture(t)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, f.cfg); err != nil {
		t.Fatal(err)
	}
	if f.notice(t) != nil {
		t.Error("asked about a switch not kept yet")
	}
	f.reg = reg
	f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "the LAN is put back", func() bool { return f.file(f.ifaces) == plainIfaces && f.roles.Lan() == "" })
}

// Switched on over the LAN or another way in, the WAN is not opened at all.
func TestTheWANIsOpenedOnlyForASessionThatNeedsIt(t *testing.T) {
	f := newPlainFixture(t)
	f.arrives = "wlan0"
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	if strings.Contains(f.conf(t), "wan_panel") {
		t.Errorf("opened from the WAN for a session that does not come through it:\n%s", f.conf(t))
	}
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	if n := f.notice(t); n != nil {
		t.Errorf("asked about something that was not done: %v", n)
	}
}

func TestTheLANIsNotAnotherPortsNetwork(t *testing.T) {
	f := newPlainFixture(t)
	f.ports[2].AP, f.ports[2].Addr = true, "10.0.0.1"
	res := f.on(t, "eth1", "10.0.0.7")
	if res["ok"] == true || !strings.Contains(res["problem"].(string), "same network as wlan0") {
		t.Errorf("%v", res)
	}
}

/* Undone, the LAN port is taken down while the file still names it, and
 * its stanza removed -- not brought up from a file that does not know it,
 * which ifup refuses (review, 1.97.0). */
func TestUndoingTakesTheLANPortDownAndOutOfTheFile(t *testing.T) {
	for _, missing := range []bool{false, true} {
		f := newPlainFixture(t)
		if missing {
			os.Remove(f.ifaces)
		}
		if res := f.on(t, "eth1", ""); res["ok"] != true {
			t.Fatalf("%v", res)
		}
		f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
		eventually(t, "the record goes", func() bool {
			_, err := os.Stat(filepath.Join(f.cfg.StateDir, "router-on.json"))
			return err != nil
		})
		if strings.Contains(f.file(f.ifaces), "eth1") {
			t.Errorf("missing=%v: eth1 is still in the file:\n%s", missing, f.file(f.ifaces))
		}
		if !missing && f.file(f.ifaces) != plainIfaces {
			t.Errorf("the file is not as it was:\n%s", f.file(f.ifaces))
		}
		if calls := f.ifcalls(); !strings.Contains(calls, "down eth1") || !strings.Contains(calls, "ip -4 addr flush dev eth1") {
			t.Errorf("missing=%v: eth1 was not taken down: %s", missing, calls)
		}
	}
}

/* A step that cannot be undone keeps the record, the Modules page says so,
 * and switching Router on tries it again first. */
func TestALANThatCouldNotBePutBackIsTriedAgain(t *testing.T) {
	f := newPlainFixture(t)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	// Another interface change waits to be confirmed, so eth1 cannot be put back.
	if _, err := f.ifctl.ToDHCP("wlan0", "test", "in the way"); err != nil {
		t.Fatal(err)
	}
	f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "Router is off", func() bool { return !f.gate.Enabled("router") })
	settle()
	if _, err := os.Stat(filepath.Join(f.cfg.StateDir, "router-on.json")); err != nil {
		t.Fatal("the record was dropped though eth1 was not put back")
	}
	if n := f.notice(t); n == nil || n["kind"] != "lan-not-restored" {
		t.Errorf("the Modules page is not told: %v", n)
	}
	if res := f.on(t, "eth1", ""); res["ok"] == true || !strings.Contains(res["problem"].(string), "could not be put back") {
		t.Errorf("switched on over a LAN not put back: %v", res)
	}
	// Out of the way: switching on puts the old one back first, then goes on.
	f.ifctl.mgr.Rollback("test")
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
}

// The Network page waits while switching Router on waits to be confirmed.
func TestInterfacesWaitForARouterSwitchOn(t *testing.T) {
	f := newPlainFixture(t)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	v, _ := f.reg.Lookup("net.iface.commit")
	raw, _ := json.Marshal(map[string]any{"iface": "eth0", "interface": map[string]any{
		"name": "eth0", "auto": true, "family": "inet", "method": "dhcp"}})
	if _, err := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: raw,
		Actor: proto.Actor{User: "robin", RemoteAddr: "192.168.1.20:5000"}}); err == nil ||
		!strings.Contains(err.Error(), "switching Router on") {
		t.Errorf("an interface change went in under a Router switch: %v", err)
	}
}

// Router could not be recorded as on: the switch is undone, LAN and all.
func TestASwitchOnThatCannotBeRecordedIsUndone(t *testing.T) {
	f := newPlainFixture(t)
	f.gate.Restore("fw", true, "test") // on already: the failure is Router's own record
	f.gate.cfg.StatePath = filepath.Join(f.dir, "no", "such", "dir", "state.json")
	os.WriteFile(filepath.Join(f.dir, "no"), nil, 0o644) // a file where a directory would go
	if res := f.on(t, "eth1", ""); res["ok"] == true || !strings.Contains(res["problem"].(string), "could not record") {
		t.Fatalf("%v", res)
	}
	eventually(t, "the LAN is put back", func() bool {
		return f.pendingToken(t) == "" && f.file(f.ifaces) == plainIfaces && f.roles.Lan() == ""
	})
}

/* A port the file already named -- as a DHCP client, say -- is taken down
 * while it is still static and its address flushed, before it comes back
 * from its old stanza (review, 1.97.0): ifdown of a dhcp stanza would only
 * release a lease, and the /24 would stay. */
func TestUndoingAPortTheFileNamedFlushesTheLANAddress(t *testing.T) {
	f := newPlainFixture(t)
	before := plainIfaces + "\nallow-hotplug eth1\niface eth1 inet dhcp\n"
	os.WriteFile(f.ifaces, []byte(before), 0o644)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	os.Remove(filepath.Join(f.dir, "ifcalls"))
	f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "the record goes", func() bool {
		_, err := os.Stat(filepath.Join(f.cfg.StateDir, "router-on.json"))
		return err != nil
	})
	if f.file(f.ifaces) != before {
		t.Errorf("not as it was:\n%s", f.file(f.ifaces))
	}
	calls := f.ifcalls()
	down, flush, up := strings.Index(calls, "down eth1"), strings.Index(calls, "ip -4 addr flush dev eth1"),
		strings.LastIndex(calls, "up eth1")
	if down < 0 || flush < 0 || up < 0 || !(down < flush && flush < up) {
		t.Errorf("not down, flushed, then up: %s", calls)
	}
}

// The DHCP page waits too, and so does everything while a LAN is not put back.
func TestDHCPWaitsForARouterSwitchOn(t *testing.T) {
	f := newPlainFixture(t)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	v, _ := f.reg.Lookup("dns.conf.commit")
	if _, err := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: json.RawMessage(`{"model":{}}`),
		Actor: proto.Actor{User: "robin"}}); err == nil || !strings.Contains(err.Error(), "switching Router on") {
		t.Errorf("a DHCP change went in under a Router switch: %v", err)
	}
	if err := f.cfg.DHCP.PutSettings("", false); err != nil {
		t.Fatal(err)
	}
	// Not put back yet: the record stands, and the pages still wait.
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	os.WriteFile(filepath.Join(f.cfg.StateDir, "router-on.json"), []byte(`{"lan":"eth1"}`), 0o600)
	if why := f.ifctl.Hold(); why == "" {
		t.Error("the interfaces do not wait while a LAN is still to be put back")
	}
}

// Not written under a DHCP change waiting to be confirmed.
func TestDHCPSettingsAreNotPutBackUnderAPendingChange(t *testing.T) {
	f := newPlainFixture(t)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	body, _ := os.ReadFile(f.dnsConf)
	if _, err := f.cfg.DHCP.mgr.CommitWith(string(body)+"# changed\n",
		CommitOpts{Window: time.Minute, Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := f.cfg.DHCP.PutSettings("", false); err == nil {
		t.Error("written under a pending change")
	}
}

/* The form preselects a port with a cable in and no DHCP server on it
 * (1.98.0): none at all, or only a link-local address. Not one with a real
 * address, not one without a cable, and none when two look alike. */
func TestTheLANPortIsSuggested(t *testing.T) {
	ports := []LANPort{{Iface: "eth1", Kind: "wired", Addr: "169.254.7.9"}, {Iface: "eth2", Kind: "wired"},
		{Iface: "eth3", Kind: "wired", Addr: "10.0.0.5"}, {Iface: "wlan0", Kind: "access point", Addr: "10.9.0.1"}}
	facts := []PortFact{{Name: "eth1", Carrier: true}, {Name: "eth2"}, {Name: "eth3", Carrier: true},
		{Name: "wlan0", Carrier: true}}
	if got := suggestLAN(ports, facts); got != "eth1" {
		t.Errorf("suggested %q", got)
	}
	facts[1].Carrier = true
	if got := suggestLAN(ports, facts); got != "" {
		t.Errorf("two alike, and suggested %q", got)
	}
	facts[1].Carrier, facts[0].Carrier = false, false
	if got := suggestLAN(ports, facts); got != "" {
		t.Errorf("no candidate, and suggested %q", got)
	}
}

/* A port that is a DHCP client -- every port, on a fresh install -- is
 * taken down as one before it is given the LAN address (review, 1.98.0):
 * afterwards ifdown would read the static stanza and leave the client
 * running beside it. */
func TestADHCPClientPortIsTakenDownAsOneFirst(t *testing.T) {
	f := newPlainFixture(t)
	os.WriteFile(f.ifaces, []byte(plainIfaces+"\nallow-hotplug eth1\niface eth1 inet dhcp\n"), 0o644)
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	calls := f.ifcalls()
	first := strings.Index(calls, "down eth1")
	if first < 0 || !strings.HasPrefix(calls[first:], "down eth1 dhcp") {
		t.Errorf("eth1 was not taken down as a DHCP client first: %s", calls)
	}
	if !strings.Contains(f.file(f.ifaces), "iface eth1 inet static") {
		t.Errorf("not given its address:\n%s", f.file(f.ifaces))
	}
}

/* A restore switches Router on with nobody's session in it (1.146.0,
 * decision 225): the port a session would arrive through is not asked
 * about, the firewall is not opened from the internet side for a session
 * that is not there, and its change is kept, since the restore's Keep
 * decides for it. */
func TestARestoreSwitchesRouterOnWithNoSession(t *testing.T) {
	f := newPlainFixture(t)
	f.noRoute = true // a session's way would not be known: refused, but for a restore
	ctx := context.Background()
	res := f.gate.setWith(ctx, proto.Actor{User: "the restore"}, "router", true,
		SetOptions{LanIface: "eth1", LanAddr: "192.168.7.1", LAN: "keep", Restore: true})
	if res["ok"] != true {
		t.Fatalf("%v", res)
	}
	if lan, addr := f.panelConf(t); lan != "eth1" || addr != "192.168.7.1" {
		t.Errorf("panel.conf: %q %q", lan, addr)
	}
	if strings.Contains(f.conf(t), "wan_panel") {
		t.Error("opened from the internet side for a restore")
	}
	if f.pendingToken(t) == "" {
		t.Fatal("no firewall change waits: nothing for KeepSwitch to keep")
	}
	f.gate.mu.RLock()
	keep := f.gate.hooks["router"].KeepSwitch
	f.gate.mu.RUnlock()
	if err := keep(ctx); err != nil {
		t.Fatal(err)
	}
	if f.pendingToken(t) != "" {
		t.Error("switching Router on still waits to be confirmed")
	}
	if !f.gate.Enabled("router") || installedMode(f.cfg.ConfPath) != "router" {
		t.Errorf("router %v, mode %q", f.gate.Enabled("router"), installedMode(f.cfg.ConfPath))
	}
}
