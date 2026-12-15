package netzones

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func on(nets []Network, ids ...string) []Network {
	out := append([]Network{}, nets...)
	for i := range out {
		for _, id := range ids {
			if out[i].ID == id {
				out[i].On = true
			}
		}
	}
	return out
}

func TestTheNetworksAsChosen(t *testing.T) {
	d := Defaults()
	if err := Check(d, "192.168.1.1"); err != nil {
		t.Fatal(err)
	}
	if d[0].Iface("eth1") != "eth1.15" || d[1].Iface("enp2s0") != "enp2s0.80" || d[0].Iface("eth1.15") != "" || d[0].Iface("wlxabcdef0123") != "" {
		t.Error("interfaces")
	}
	if f, to := d[0].Pool(); f != "192.168.15.100" || to != "192.168.15.250" || d[0].Prefix().String() != "192.168.15.0/24" {
		t.Errorf("pool %s %s", f, to)
	}
	for name, n := range map[string][]Network{
		"Home's network":   {{ID: Isolated, VLAN: 15, Addr: "192.168.1.1"}},
		"a public address": {{ID: Isolated, VLAN: 15, Addr: "8.8.8.1"}},
		"not .1":           {{ID: Isolated, VLAN: 15, Addr: "192.168.15.2"}},
		"tag 1":            {{ID: Isolated, VLAN: 1, Addr: "192.168.15.1"}},
		"one tag twice":    {{ID: Isolated, VLAN: 15, Addr: "192.168.15.1"}, {ID: Guest, VLAN: 15, Addr: "192.168.80.1"}},
		"one /24 twice":    {{ID: Isolated, VLAN: 15, Addr: "192.168.15.1"}, {ID: Guest, VLAN: 80, Addr: "192.168.15.1"}},
		"another network":  {{ID: "office", VLAN: 20, Addr: "192.168.20.1"}},
	} {
		if Check(n, "192.168.1.1") == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

/* The second resolver knows nothing of the home's -- and dnsmasq takes the
 * file (where dnsmasq is here). */
func TestTheSecondResolver(t *testing.T) {
	nets := on(Defaults(), Isolated, Guest)
	conf, err := ResolverConf(nets, "eth1", Upstream{Servers: []string{"127.0.0.1#5053"}, Blocklist: "/var/lib/panel/blocked.conf",
		Script: "/usr/local/sbin/panel-dhcp-device", ScriptUser: "dnsmasq"}, "/var/lib/misc/panel-networks.leases")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"interface=eth1.15\n", "interface=eth1.80\n", "except-interface=lo\n", "bind-dynamic\n", "no-hosts\n",
		"dhcp-ignore-names\n", "bogus-priv\n", "dhcp-range=set:isolated,192.168.15.100,192.168.15.250,255.255.255.0,12h\n",
		"dhcp-option=tag:guest,option:dns-server,192.168.80.1\n", "no-resolv\n", "server=127.0.0.1#5053\n",
		"servers-file=/var/lib/panel/blocked.conf\n", "dhcp-script=/usr/local/sbin/panel-dhcp-device\n"} {
		if !strings.Contains(conf, want) {
			t.Errorf("no %q in:\n%s", want, conf)
		}
	}
	for _, never := range []string{"domain=", "local=/", "address=/", "addn-hosts", "interface=eth1\n"} {
		if strings.Contains(conf, never) {
			t.Errorf("%q: something of the home's in it:\n%s", never, conf)
		}
	}
	// None named: never the machine's own resolv.conf, which is the home's resolver.
	conf, _ = ResolverConf(on(Defaults(), Guest), "eth1", Upstream{}, "/tmp/l")
	if !strings.Contains(conf, "no-resolv\nserver=9.9.9.9\n") || strings.Contains(conf, "eth1.15") {
		t.Errorf("guest only, no upstream:\n%s", conf)
	}
	if _, err := ResolverConf(Defaults(), "eth1", Upstream{}, "/tmp/l"); err == nil {
		t.Error("a resolver for no network")
	}
	if dm, err := exec.LookPath("dnsmasq"); err == nil {
		f := filepath.Join(t.TempDir(), "n.conf")
		c, _ := ResolverConf(nets, "eth1", Upstream{Servers: []string{"9.9.9.9"}}, filepath.Join(t.TempDir(), "l"))
		os.WriteFile(f, []byte(c), 0o644)
		if out, err := exec.Command(dm, "--test", "-C", f).CombinedOutput(); err != nil {
			t.Errorf("dnsmasq --test: %v\n%s", err, out)
		}
	}
}

func TestTheScript(t *testing.T) {
	nets := on(Defaults(), Isolated)
	s := Script(nets, "eth1", []string{"eth0.15", "bad; rm -rf /"}, "/etc/panel/networks-dnsmasq.conf", "interface=eth1.15\n", "panel-networks-dns", "/usr/sbin/dnsmasq")
	for _, want := range []string{"ip link del 'eth0.15'", "ip link add link 'eth1' name 'eth1.15' type vlan id 15",
		"ip addr replace '192.168.15.1'/24 dev 'eth1.15'", "ip link set 'eth1.15' up", "systemd-run --unit='panel-networks-dns'",
		"--conf-file='/etc/panel/networks-dnsmasq.conf'"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "rm -rf") || strings.Contains(s, "eth1.80") {
		t.Errorf("more than it should:\n%s", s)
	}
	off := Script(Defaults(), "eth1", []string{"eth1.15"}, "/etc/panel/n.conf", "", "panel-networks-dns", "dnsmasq")
	if !strings.Contains(off, "systemctl stop 'panel-networks-dns'") || strings.Contains(off, "systemd-run") || !strings.Contains(off, "ip link del 'eth1.15'") {
		t.Errorf("all off:\n%s", off)
	}
	// It runs: sh takes it (with ip, systemctl and systemd-run stood in for).
	dir := t.TempDir()
	for _, tool := range []string{"ip", "systemctl", "systemd-run"} {
		// ip says no VLAN is there yet.
		os.WriteFile(filepath.Join(dir, tool), []byte("#!/bin/sh\necho "+tool+" \"$@\" >> "+filepath.Join(dir, "log")+
			"\n[ \"$1 $2\" = \"link show\" ] && exit 1\nexit 0\n"), 0o755)
	}
	conf := filepath.Join(dir, "etc", "n.conf")
	s = Script(nets, "eth1", nil, conf, "interface=eth1.15\nit's\n", "u", "dnsmasq")
	cmd := exec.Command("/bin/sh", "-c", s)
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if b, _ := os.ReadFile(conf); string(b) != "interface=eth1.15\nit's\n" {
		t.Errorf("the file: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "log")); !strings.Contains(string(b), "ip link add link eth1 name eth1.15 type vlan id 15") ||
		!strings.Contains(string(b), "systemd-run --unit=u") {
		t.Errorf("ran:\n%s", b)
	}
}
