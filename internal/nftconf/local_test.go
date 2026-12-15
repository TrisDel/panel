package nftconf

import (
	"net"
	"strings"
	"testing"
	"time"
)

var jellyfin = []HostService{
	{Module: "media", Name: "Jellyfin", Proto: "tcp", Port: "8096", Scope: "local"},
	{Module: "media", Name: "Jellyfin", Proto: "tcp", Port: "8096", Scope: "local"}, // twice: one rule
	{Module: "vpn", Name: "WireGuard", Proto: "udp", Port: "51820", Scope: "anywhere"},
}

func TestARouterOpensALocalPortOnTheLANAndTheTunnelAfterYourRules(t *testing.T) {
	rs := DayZero(443, 22, "eth1")
	rs.Rules = append(rs.Rules, Rule{ID: "no_tv", Action: "drop", Chain: "input", From: "192.168.1.50",
		Label: "the television, which somebody wants kept off everything"})
	got := rs.WithLocal(jellyfin, "eth1", "wg0")
	if len(rs.Rules) == len(got.Rules) {
		t.Fatal("nothing added")
	}
	if len(got.Rules)-len(rs.Rules) != 2 {
		t.Errorf("added %d rules, want the LAN and the tunnel", len(got.Rules)-len(rs.Rules))
	}
	out, err := got.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`iifname "eth1" tcp dport 8096 counter name "panel_rule_auto_tcp_8096_eth1" accept`,
		`iifname "wg0" tcp dport 8096 counter name "panel_rule_auto_tcp_8096_wg0" accept`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	// After the person's own: their drop comes first.
	if d, a := strings.Index(out, "panel_rule_no_tv"), strings.Index(out, "panel_rule_auto_tcp_8096_eth1"); d < 0 || a < d {
		t.Error("the automatic rule comes before the person's own")
	}
	// Never on the uplink, and the WireGuard port stays the person's.
	if strings.Contains(out, `iifname "eth0" tcp dport 8096`) || strings.Contains(out, "51820") {
		t.Error("opened on the uplink, or the VPN's port added")
	}
	// The stored model is untouched.
	for _, r := range rs.Rules {
		if strings.HasPrefix(r.ID, "auto_tcp") {
			t.Error("the person's ruleset gained a rule")
		}
	}
	if errs := got.Validate(); len(errs) > 0 {
		t.Errorf("does not validate: %v", errs)
	}
	checkWithRealNft(t, out)
	// No LAN known: nothing opened.
	if day := DayZero(443, 22, ""); len(day.LocalRules(jellyfin, "", "wg0")) != 0 {
		t.Error("opened with no LAN to open it on")
	}
}

func TestTheBaseFirewallOpensALocalPortToTheMachinesOwnNetworks(t *testing.T) {
	rs, skipped := HostWith(443, 22, jellyfin, nil, []string{"192.168.1.0/24", "2001:db8:1::/64", "10.8.0.0/24"})
	for _, s := range skipped {
		if strings.Contains(s, "Jellyfin") {
			t.Errorf("Jellyfin skipped: %v", skipped)
		}
	}
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ip saddr 192.168.1.0/24 tcp dport 8096",
		"ip6 saddr 2001:db8:1::/64 tcp dport 8096",
		"ip saddr 10.8.0.0/24 tcp dport 8096",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "tcp dport 8096 counter name \"panel_rule_auto_tcp_8096\" accept") {
		t.Error("opened to everyone")
	}
	checkWithRealNft(t, out)
	// No subnets known: closed, and said.
	if _, skipped := HostWith(443, 22, jellyfin, nil, nil); len(skipped) != 1 || !strings.Contains(skipped[0], "Jellyfin") {
		t.Errorf("skipped: %v", skipped)
	}
}

func TestTheMachinesSubnetsAreItsPrivateNetworksNotItsAddresses(t *testing.T) {
	ifaces := []net.Interface{
		{Name: "lo", Flags: net.FlagUp | net.FlagLoopback},
		{Name: "eth0", Flags: net.FlagUp},
		{Name: "wg0", Flags: net.FlagUp},
		{Name: "eth2"}, // down
		{Name: "eth3", Flags: net.FlagUp},
		{Name: "podman0", Flags: net.FlagUp},
		{Name: "wg1", Flags: net.FlagUp}, // a provider's, skipped
	}
	addrs := map[string][]string{
		"lo":      {"127.0.0.1/8", "::1/128"},
		"eth0":    {"192.168.1.23/24", "fe80::1/64", "2001:db8:1::23/64", "fd12:3456::23/64"},
		"wg0":     {"10.8.0.1/24", "10.9.9.9/32"},
		"eth2":    {"172.16.0.1/16"},
		"eth3":    {"81.2.69.160/22"}, // a public address: the ISP's network
		"podman0": {"10.88.0.1/16"},
		"wg1":     {"10.64.0.2/16"},
	}
	got := Subnets(ifaces, func(i net.Interface) ([]net.Addr, error) {
		var out []net.Addr
		for _, a := range addrs[i.Name] {
			ip, n, _ := net.ParseCIDR(a)
			n.IP = ip
			out = append(out, n)
		}
		return out, nil
	}, func(name string) bool { return name == "wg1" })
	if strings.Join(got, " ") != "10.8.0.0/24 192.168.1.0/24 fd12:3456::/64" {
		t.Errorf("subnets: %v", got)
	}
}

/* The LAN is the panel's word for it, not the side a rule of the person's
 * is on; and a rule of theirs with the same id is not doubled (review,
 * 1.108.0). */
func TestTheLocalSideIsThePanelsLANAndIdsAreNotDoubled(t *testing.T) {
	rs := DayZero(443, 22, "eth1")
	for i := range rs.Rules {
		if rs.Rules[i].ID == "panel" {
			rs.Rules[i].In = "eth0" // re-scoped to the WAN, to administer from outside
		}
	}
	for _, r := range rs.LocalRules(jellyfin, "eth1", "") {
		if r.In != "eth1" {
			t.Errorf("opened on %s", r.In)
		}
	}
	rs.Rules = append(rs.Rules, Rule{ID: "auto_tcp_8096_eth1", Action: "drop", Chain: "input", Port: "8096", Proto: "tcp"})
	got := rs.WithLocal(jellyfin, "eth1", "")
	if errs := got.Validate(); len(errs) > 0 {
		t.Errorf("a clashing id: %v", errs)
	}
}
