package server

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
)

var testServices = []OpenService{
	{Name: "DNS", Proto: "udp", Port: 53}, {Name: "DNS", Proto: "tcp", Port: 53},
	{Name: "DHCP", Proto: "udp", Port: 67},
}

// line is a side as the page would say it, for comparing.
func line(s OpenSide) string {
	var parts []string
	for _, it := range s.Items {
		p := it.Name
		if it.Ports != "" {
			p += " " + it.Ports
		}
		if it.From != "" {
			p += " from " + it.From
		}
		parts = append(parts, p)
	}
	return s.Role + "(" + s.Iface + "): " + strings.Join(parts, "; ")
}

func lines(sides []OpenSide) string {
	var out []string
	for _, s := range sides {
		out = append(out, line(s))
	}
	return strings.Join(out, "\n")
}

func TestARoutersDefaultRulesAreOpenAsTheyRead(t *testing.T) {
	got := lines(openToNetwork(openInput{rs: *nftconf.DayZero(443, 22, "eth1"),
		lan: "eth1", uplink: "eth0", services: testServices}))
	want := "lan(eth1): SSH 22; panel 443, 80; DHCP 67; DNS 53; ping\n" +
		"uplink(eth0): ping"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestAMachineWithNoLanHasOneLine(t *testing.T) {
	got := lines(openToNetwork(openInput{rs: *nftconf.DayZero(443, 22, ""), services: testServices}))
	if got != "every(): SSH 22; panel 443, 80; ping" {
		t.Errorf("got %s", got)
	}
}

func TestWhatTheOperatorChangedIsWhatIsShown(t *testing.T) {
	rs := *nftconf.DayZero(8443, 2222, "eth1")
	var rules []nftconf.Rule
	for _, r := range rs.Rules {
		if r.ID == "ssh" {
			// SSH closed to the LAN by a drop above it.
			rules = append(rules, nftconf.Rule{ID: "no_ssh", Action: "drop", Chain: "input", In: "eth1", Proto: "tcp", Port: "2222"})
		}
		rules = append(rules, r)
	}
	rules = append(rules,
		nftconf.Rule{ID: "web", Action: "accept", Chain: "input", In: "eth0", Proto: "tcp", Port: "8080"},
		nftconf.Rule{ID: "adm", Action: "accept", Chain: "input", In: "eth0", Proto: "tcp", Port: "8443", From: "203.0.113.7"},
		// A drop for one address leaves the port open to the rest.
		nftconf.Rule{ID: "one", Action: "drop", Chain: "input", In: "wg0", Proto: "udp", Port: "53", From: "10.9.0.9"},
		nftconf.Rule{ID: "tun", Action: "accept", Chain: "input", In: "wg0", Proto: "udp", Port: "53"},
		// Forward rules are not about this machine.
		nftconf.Rule{ID: "fwd", Action: "accept", Chain: "forward", In: "eth0", Proto: "tcp", Port: "25"},
	)
	rs.Rules = rules
	got := lines(openToNetwork(openInput{rs: rs, lan: "eth1", uplink: "eth0", tunnel: "wg0",
		services: testServices, panel: 8443, ssh: 2222}))
	want := "lan(eth1): panel 8443, 80; DHCP 67; DNS 53; ping\n" +
		"uplink(eth0): port 8080/tcp; panel 8443 from 203.0.113.7; ping\n" +
		"tunnel(wg0): DNS 53; ping"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestADropForEverythingClosesWhatComesAfter(t *testing.T) {
	rs := *nftconf.DayZero(443, 22, "")
	rs.Rules = append([]nftconf.Rule{{ID: "all", Action: "drop", Chain: "input"}}, rs.Rules...)
	sides := openToNetwork(openInput{rs: rs})
	if len(sides) != 1 || len(sides[0].Items) != 0 {
		t.Errorf("got %s", lines(sides))
	}
	// And an empty list, not null, for the page.
	b, _ := json.Marshal(sides)
	if !strings.Contains(string(b), `"items":[]`) {
		t.Errorf("%s", b)
	}
}

// The verb reads the stored rules, and the Network module may ask it.
func TestTheNetworkPageAsksTheFirewallWhatIsOpen(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	cfg := fwConfig(t)
	cfg.LanIface, cfg.WanIface = "eth1", "eth0"
	cfg.Services = testServices
	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	v, ok := reg.Lookup("core.firewall.open")
	if !ok {
		t.Fatal("core.firewall.open is not registered")
	}
	// A core verb (1.96.0): the Network page asks it whether or not the
	// Firewall module is on.
	if v.Mutates || v.Module != "core" {
		t.Errorf("mutates=%v module=%v", v.Mutates, v.Module)
	}
	got, err := v.Run(context.Background(), proto.Request{Verb: v.Name})
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	sides, _ := m["sides"].([]OpenSide)
	if m["router"] != true || lines(sides) !=
		"lan(eth1): SSH 2222; panel 8443, 80; DHCP 67; DNS 53; ping\nuplink(eth0): ping" {
		t.Errorf("%v\n%s", m, lines(sides))
	}
}

// "everything" says it all: the Pi's VPN row read "everything, ping".
func TestEverythingIsTheWholeRow(t *testing.T) {
	rs := *nftconf.DayZero(443, 22, "eth1")
	rs.Rules = append(rs.Rules, nftconf.Rule{ID: "tun", Action: "accept", Chain: "input", In: "wg0"})
	got := lines(openToNetwork(openInput{rs: rs, lan: "eth1", uplink: "eth0", tunnel: "wg0", services: testServices}))
	if !strings.HasSuffix(got, "tunnel(wg0): everything") {
		t.Errorf("got\n%s", got)
	}
}

/* Review L2 (1.96.0): what is open is the web tier's and the Network
 * page's to ask, not every module daemon's -- it carries the addresses a
 * rule admits. */
func TestOnlyTheWebTierAndTheNetworkModuleAskWhatIsOpen(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	cfg := fwConfig(t)
	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	srv := testServer(t, reg, []Caller{{UID: 0, Module: "core"}, {UID: 5, Module: "net"}, {UID: 6, Module: "vpn"}})
	for uid, want := range map[uint32]bool{0: true, 5: true, 6: false} {
		mod := map[uint32]string{0: "core", 5: "net", 6: "vpn"}[uid]
		resp := srv.dispatch(uid, []string{mod}, proto.Request{ID: "1", Verb: "core.firewall.open"})
		if resp.OK != want {
			t.Errorf("%s asking: ok=%v, want %v (%+v)", mod, resp.OK, want, resp.Error)
		}
	}
}
