package nftconf

import (
	"strings"
	"testing"
	"time"
)

func TestDayZeroForwardsTheLanOut(t *testing.T) {
	/* The forward chain had policy drop and NO rules, so every packet
	 * from a client was dropped before the NAT chain was reached. On a
	 * real machine, tcpdump showed requests arriving on the LAN interface
	 * and nothing leaving the uplink, with a masquerade rule that looked
	 * correct and was never consulted.
	 *
	 * The same fault as the input chain at 1.2.2 -- a drop policy and no
	 * rule for the thing the appliance exists to do -- in the chain that
	 * carries every client's traffic.
	 */
	rs := DayZero(8443, 22, "eth1")

	var fwd []Rule
	for _, r := range rs.Rules {
		if r.Chain == "forward" {
			fwd = append(fwd, r)
		}
	}
	if len(fwd) == 0 {
		t.Fatal("the forward chain has no rules and its policy is drop, so " +
			"nothing behind this appliance can reach anything")
	}

	var established, lanOut bool
	for _, r := range fwd {
		if r.Established && r.Action == "accept" {
			established = true
		}
		if r.In == "eth1" && r.Action == "accept" {
			lanOut = true
		}
		/* An unscoped accept would forward whatever arrived from the
		 * uplink too, which is a router relaying the internet into
		 * itself. */
		if r.Action == "accept" && r.In == "" && !r.Established {
			t.Errorf("forward rule %q accepts from any interface", r.ID)
		}
	}
	if !established {
		t.Error("replies to connections the LAN opened are not accepted")
	}
	if !lanOut {
		t.Error("traffic in from the LAN interface is not accepted")
	}
}

func TestDayZeroWithoutALanInterfaceForwardsNothing(t *testing.T) {
	// With no LAN named there is nothing to scope a forward rule to, and
	// an unscoped one would forward the uplink into itself.
	rs := DayZero(8443, 22, "")
	for _, r := range rs.Rules {
		if r.Chain == "forward" && r.Action == "accept" && r.In == "" && !r.Established {
			t.Fatalf("rule %q forwards from any interface on a machine with "+
				"no LAN configured", r.ID)
		}
	}
}

func TestSharingMasqueradesOutOfTheTunnelToo(t *testing.T) {
	/* A LAN client's packet to the far end of a tunnel was routed out wg0
	 * with its own 192.168.x.x source. The route was right and the
	 * forward chain accepted it; the far end had no way to reply because
	 * it had never heard of that network.
	 *
	 * Found on a real machine: ping to the VPN server's tunnel address
	 * got one traceroute hop -- the router -- and then silence.
	 */
	rs := DayZero(8443, 22, "eth1")
	body, err := rs.RenderFor(time.Now(), "eth0", "wg0")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `oifname "eth0" masquerade`) {
		t.Error("the uplink is no longer masqueraded")
	}
	if !strings.Contains(body, `oifname "wg0" masquerade`) {
		t.Fatalf("traffic out of the tunnel is not masqueraded:\n%s", body)
	}
}

func TestNoTunnelMeansNoTunnelRule(t *testing.T) {
	/* An empty exit is skipped rather than rendered as a rule with no
	 * interface. A machine with no tunnel configured must not carry a
	 * masquerade naming one -- it is a line in the ruleset that means
	 * nothing, on the page somebody reads to find out what the firewall
	 * is doing. */
	rs := DayZero(8443, 22, "eth1")
	body, err := rs.RenderFor(time.Now(), "eth0", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(body, "masquerade") != 1 {
		t.Fatalf("expected one masquerade, got:\n%s", body)
	}
}

func TestTheSameExitIsNotMasqueradedTwice(t *testing.T) {
	// A tunnel that happens to be the uplink name would otherwise render
	// the rule twice -- harmless, and the sort of duplicate that made a
	// real machine show seven of them at 1.33.0.
	rs := DayZero(8443, 22, "eth1")
	body, err := rs.RenderFor(time.Now(), "eth0", "eth0")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(body, "masquerade"); n != 1 {
		t.Fatalf("the same exit rendered %d masquerade rules", n)
	}
}

func TestLanDependentRulesIsEveryRuleTheInterfaceGates(t *testing.T) {
	/* The check that stops the repair drifting from DayZero again.
	 *
	 * `repairForwarding` restored two rules because it was written when
	 * two was the whole set, and the three service rules that arrived at
	 * 1.2.2 were added to DayZero alone. Nothing compared the two places,
	 * so the repair went on being confidently incomplete.
	 *
	 * Both directions are asserted. The named ids catch a rule quietly
	 * leaving the conditional -- the set shrinking is the failure that
	 * looks like nothing happening -- and the count catches a sixth rule
	 * being gated on the interface without this test being updated, at
	 * which point somebody has to decide whether the repair should carry
	 * it. Neither half is redundant: the first is about rules that exist
	 * now, the second about rules that do not exist yet.
	 */
	want := map[string]bool{
		"fwd_established": false,
		"fwd_lan_out":     false,
		"dhcp":            false,
		"dns_udp":         false,
		"dns_tcp":         false,
	}
	got := LanDependentRules(8443, 22, "eth1")
	for _, r := range got {
		if _, ok := want[r.ID]; !ok {
			t.Errorf("DayZero gates %q on the LAN interface and this test "+
				"does not know about it -- decide whether the repair in "+
				"firewall_verbs.go should restore it, then name it here", r.ID)
			continue
		}
		want[r.ID] = true
	}
	for id, seen := range want {
		if !seen {
			t.Errorf("%q is no longer gated on the LAN interface, so the "+
				"repair will stop restoring it", id)
		}
	}
}

func TestLanDependentRulesAllNameTheInterfaceOrTheChain(t *testing.T) {
	/* Every rule the repair will add must be scoped, or the repair
	 * becomes the bug it exists to fix.
	 *
	 * The three input rules must name the interface: a DHCP server or a
	 * resolver accepting on every interface is reachable from the uplink,
	 * which is the failure DayZero's own comment calls worse than a LAN
	 * with no leases. fwd_established is the one exception and it is
	 * allowed by chain rather than by oversight -- it matches reply
	 * traffic for connections already accepted, which carries no
	 * interface of its own.
	 */
	for _, r := range LanDependentRules(8443, 22, "eth1") {
		if r.In == "eth1" {
			continue
		}
		if r.Chain == "forward" && r.Established {
			continue
		}
		t.Errorf("%q would be added by the repair without naming the LAN "+
			"interface: %+v", r.ID, r)
	}
}

func TestNoLanMeansNothingToRepair(t *testing.T) {
	// The refusal DayZero makes, made in the same place the repair reads
	// from -- so a caller cannot get an unscoped rule out of it by
	// passing the empty interface through.
	if got := LanDependentRules(8443, 22, ""); got != nil {
		t.Fatalf("an unset LAN interface produced rules to add: %+v", got)
	}
}

func TestSameTrafficIgnoresIdAndLabel(t *testing.T) {
	/* The comparison the repair uses to recognise somebody's own rule.
	 * A hand-written DHCP accept is `rule_3` with whatever note they
	 * left; it is the same rule, and adding a second one beside it is
	 * how a ruleset becomes unreadable. */
	mine := Rule{ID: "dhcp", Action: "accept", Chain: "input",
		In: "eth1", Proto: "udp", Port: "67", Label: "DHCP requests"}
	theirs := Rule{ID: "rule_3", Action: "accept", Chain: "input",
		In: "eth1", Proto: "udp", Port: "67", Label: "let the house get leases"}
	if !SameTraffic(mine, theirs) {
		t.Fatal("the same rule under a different id was not recognised")
	}
	// And a rule that differs where it matters is a different rule.
	theirs.Port = "68"
	if SameTraffic(mine, theirs) {
		t.Fatal("a different port compared equal")
	}
	theirs.Port = "67"
	theirs.In = "eth2"
	if SameTraffic(mine, theirs) {
		t.Fatal("a different interface compared equal")
	}
	theirs.In = "eth1"
	theirs.Action = "drop"
	if SameTraffic(mine, theirs) {
		t.Fatal("the opposite verdict compared equal")
	}
}

/* MANAGEMENT IS NOT OFFERED TO THE UPLINK.
 *
 * The existing uplink test covered DHCP and DNS and passed for months
 * while ssh, the panel and the http redirect were unscoped -- so on a
 * real appliance the two services that cannot hurt anybody outside were
 * carefully bound to the house side, and the shell and the administration
 * interface answered on the internet.
 *
 * Checking only the rules somebody thought of is how a check ends up
 * proving the safe half.
 */
func TestDayZeroKeepsManagementOffTheUplink(t *testing.T) {
	out, err := DayZero(443, 22, "enp3s0").Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"dport 22", "dport 443", "dport 80"} {
		found := false
		for _, line := range strings.Split(out, "\n") {
			if !strings.Contains(line, port) || !strings.Contains(line, "accept") {
				continue
			}
			found = true
			if !strings.Contains(line, `iifname "enp3s0"`) {
				t.Errorf("%s is accepted on every interface, uplink included:\n  %s",
					port, strings.TrimSpace(line))
			}
		}
		if !found {
			t.Errorf("no accept rule for %s at all", port)
		}
	}
}

/* AND WITH NO HOUSE SIDE KNOWN THEY STAY OPEN.
 *
 * The opposite failure is worse and not recoverable remotely: a fresh
 * appliance that has not worked out its ports would install a ruleset
 * nobody can reach it through -- no panel, no ssh, and the only way back
 * is a keyboard attached to the machine.
 *
 * DHCP and DNS are dropped entirely in that case, because an open
 * resolver is a danger to strangers. Management is left open because the
 * only person it endangers is the operator, who can still fix it.
 */
func TestDayZeroLeavesManagementOpenWhenNoLanIsKnown(t *testing.T) {
	out, err := DayZero(443, 22, "").Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"dport 22", "dport 443"} {
		if !strings.Contains(out, port) {
			t.Errorf("%s is missing, so a machine with no LAN set is unreachable:\n%s",
				port, out)
		}
	}
	// And it says so, because a label is the only place that can.
	if !strings.Contains(out, "no house-side port is set") {
		t.Error("nothing in the ruleset says management is open on every interface")
	}
}
