package nftconf

import (
	"strings"
	"testing"
	"time"
)

/* The extra networks' rules (1.198.0): to the router only DHCP, DNS and
 * ping; out to the internet; Home into Isolated one way, not into Guest;
 * all of it before a rule of the person's that names no interface, and
 * the DNS of both sent to the router. */
func TestTheNetworksRules(t *testing.T) {
	rs := DayZero(443, 22, "eth1")
	on := true
	rs.ShareConnection = &on
	// The person's own: an unscoped accept, which must not let the networks in.
	rs.Rules = append(rs.Rules, Rule{ID: "mine", Action: "accept", Chain: "input", Proto: "tcp", Port: "8080"})
	zones := []Zone{
		{ID: "isolated", Iface: "eth1.15", Subnet: "192.168.15.0/24", Addr: "192.168.15.1", HomeMayReach: true,
			Allow: []ZoneAllow{{MAC: "aa:bb:cc:00:00:15", To: "192.168.1.10"}, {MAC: "bad", To: "192.168.1.11"}}},
		{ID: "guest", Iface: "eth1.80", Subnet: "192.168.80.0/24", Addr: "192.168.80.1"},
	}
	body, err := rs.WithZones("eth1", "eth0", zones).RenderFor(time.Unix(0, 0), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`iifname "eth1.15" udp dport 67 counter name "panel_rule_auto_net_isolated_dhcp" accept`,
		`iifname "eth1.15" udp dport 53 counter name "panel_rule_auto_net_isolated_dns_udp" accept`,
		`iifname "eth1.15" counter name "panel_rule_auto_net_isolated_in_drop" drop`,
		`iifname "eth1.15" oifname "eth0" ip saddr 192.168.15.0/24 counter name "panel_rule_auto_net_isolated_out" accept`,
		`iifname "eth1.15" counter name "panel_rule_auto_net_isolated_fwd_drop" drop`,
		`iifname "eth1" oifname "eth1.15" counter name "panel_rule_auto_net_isolated_from_home" accept`,
		`iifname "eth1" oifname "eth1.80" counter name "panel_rule_auto_net_guest_home_drop" drop`,
		`iifname "eth1.80" udp dport 53 dnat ip to 192.168.80.1`,
		`iifname "eth1.15" tcp dport 53 dnat ip to 192.168.15.1`,
		`oifname "eth0" masquerade`,
		`iifname "eth1.15" ip daddr 224.0.0.251 udp dport 5353 counter name "panel_rule_auto_net_isolated_mdns" accept`,
		`iifname "eth1.15" oifname "eth1" ether saddr aa:bb:cc:00:00:15 ip daddr 192.168.1.10 counter name "panel_rule_auto_net_isolated_allow_1" accept`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	// Where a rule is in its chain (not its counter's declaration, at the top).
	at := func(id string) int { return strings.Index(body, `counter name "panel_rule_`+id+`"`) }
	// Before the person's unscoped rule, the router's panel rule, and the LAN's way out.
	if at("auto_net_isolated_in_drop") > at("mine") || at("auto_net_guest_in_drop") > at("panel") {
		t.Error("an input drop after a rule that would let the network in")
	}
	if at("auto_net_guest_home_drop") > at("fwd_lan_out") {
		t.Error("Home into Guest decided after the LAN's way out, which lets it through")
	}
	// After the established rules: replies to what Home opened go on.
	if at("auto_net_isolated_fwd_drop") < at("fwd_established") || at("auto_net_isolated_in_drop") < at("established") {
		t.Error("a drop before the established rule")
	}
	if strings.Contains(body, "192.168.1.11") || strings.Contains(body, "eth1.80\" udp dport 5353") {
		t.Error("an exception that is not one, or casting into Guest")
	}
	if at("auto_net_isolated_allow_1") > at("auto_net_isolated_fwd_drop") {
		t.Error("an exception after the drop")
	}
	// No internet for a camera: first, out of the uplink only.
	off, _ := rs.WithOffline("eth0", []string{"AA:BB:CC:00:00:99", "x"}).RenderFor(time.Unix(0, 0), "eth0")
	if !strings.Contains(off, `oifname "eth0" ether saddr aa:bb:cc:00:00:99 counter name "panel_rule_auto_offline_aabbcc000099" drop`) || strings.Contains(off, "auto_offline_x") {
		t.Errorf("offline:\n%s", off)
	}
	if rs.WithOffline("", []string{"aa:bb:cc:00:00:99"}) != rs {
		t.Error("offline with no uplink known")
	}
	// None: the ruleset as it was.
	if rs.WithZones("eth1", "eth0", nil) != rs {
		t.Error("no zones changed the ruleset")
	}
	// Not stored: the model handed in is not changed.
	if len(rs.Rules) != len(DayZero(443, 22, "eth1").Rules)+1 || len(rs.NAT) != 0 {
		t.Error("the stored model gained the zones' rules")
	}
}
