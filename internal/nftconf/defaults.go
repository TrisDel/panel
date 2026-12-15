package nftconf

import "fmt"

// DayZero is the ruleset an appliance boots with, translated line for line
// from pfconf.DayZero's reasoning rather than reinvented: deny inbound,
// permit outbound, and open exactly two doors -- the console you installed
// from, and the panel you are about to open. It has to be right the first
// time for the same reason on either kernel: the panel owns the firewall
// from first boot -- the broker establishes this ruleset at startup when the
// machine has none -- and a mistake here is a machine nobody can reach.
// DayZero builds the ruleset. lanIface is the interface the appliance's own
// services are offered on -- see the dhcp/dns rules below. Empty means it is
// not known yet, in which case those rules are left out rather than opened
// to every interface: a resolver answering the uplink is an open resolver,
// which is worse than a LAN that cannot get a lease.
func DayZero(panelPort, sshPort int, lanIface string) *Ruleset {
	if panelPort == 0 {
		panelPort = 443
	}
	if sshPort == 0 {
		sshPort = 22
	}

	/* The services this appliance itself provides to the LAN.
	 *
	 * Left out until 1.2.2, and their absence was a real fault rather than
	 * a missing nicety: the appliance serves DHCP and DNS with dnsmasq,
	 * and the input chain's policy is drop, so a machine that booted with
	 * this ruleset accepted DHCP DISCOVERs at the interface and dropped
	 * them before dnsmasq could answer. Clients could not get a lease at
	 * all. The firewall was working exactly as written; what was written
	 * did not account for the appliance being a server as well as a host.
	 *
	 * Scoped to the LAN interface. A DHCP server reachable from the
	 * uplink hands addresses to the internet; a resolver reachable from
	 * the uplink is an open resolver and will be found and abused. That
	 * makes the interface match load-bearing here rather than tidiness,
	 * which is why these rules only exist once there is one to name.
	 */
	/* Forwarding the LAN out to the uplink, which nothing ever allowed.
	 *
	 * The forward chain's policy is drop and it had NO rules, so every
	 * packet from a client was dropped before the NAT chain was reached.
	 * On a real machine tcpdump showed requests arriving on the LAN
	 * interface and nothing leaving the uplink, with a correct-looking
	 * masquerade rule that was never consulted.
	 *
	 * Exactly the fault recorded below for the input chain at 1.2.2 --
	 * a drop policy and no rule for the thing the appliance exists to do
	 * -- in the one chain that carries every client's traffic. The
	 * firewall was working precisely as written; what was written routed
	 * nothing.
	 *
	 * Scoped to the LAN interface for the same reason the services are:
	 * `iifname eth1 accept` forwards what the appliance is responsible
	 * for, where an unscoped accept would forward whatever arrived from
	 * the uplink as well, which is a router that relays the internet
	 * into itself.
	 */
	var forwarding []Rule
	if lanIface != "" {
		forwarding = []Rule{
			{
				ID: "fwd_established", Action: "accept", Chain: "forward", Quick: true,
				Established: true,
				Label:       "replies to connections the network behind this appliance opened",
			},
			{
				ID: "fwd_lan_out", Action: "accept", Chain: "forward",
				In:    lanIface,
				Label: "the network behind this appliance reaching the internet",
			},
		}
	}

	var services []Rule
	if lanIface != "" {
		services = []Rule{
			{
				ID: "dhcp", Action: "accept", Chain: "input",
				In: lanIface, Proto: "udp", Port: "67",
				Label: "DHCP requests from the network this appliance serves",
			},
			{
				ID: "dns_udp", Action: "accept", Chain: "input",
				In: lanIface, Proto: "udp", Port: "53",
				Label: "DNS queries from the network this appliance serves",
			},
			{
				// TCP as well: a reply too large for a datagram makes the
				// client retry over TCP, and a resolver that only answers
				// UDP fails exactly on the big answers (DNSSEC, long
				// record sets) rather than failing visibly.
				ID: "dns_tcp", Action: "accept", Chain: "input",
				In: lanIface, Proto: "tcp", Port: "53",
				Label: "DNS queries that did not fit in a datagram",
			},
		}
	}
	rs := &Ruleset{
		Version: Version,
		// Kept, so Validate can refuse a forward that would hijack the
		// port somebody administers this machine through.
		PanelPort:     panelPort,
		SSHPort:       sshPort,
		TableName:     "filter",
		ForwardPolicy: "drop",
		LogBlocked:    true,
		Sets: []Set{
			{Name: "panel_blocklist", Type: "ipv4_addr"},
		},
		Rules: append(forwarding, []Rule{
			{
				ID: "established", Action: "accept", Chain: "input", Quick: true,
				Established: true,
				Label:       "traffic belonging to a connection this machine already opened or accepted",
			},
			{
				// Matched by source address rather than the lo interface,
				// since Rule has no interface-match field yet (see the
				// package doc's scope note).
				ID: "loopback", Action: "accept", Chain: "input", Quick: true,
				From:  "127.0.0.0/8",
				Label: "the machine talking to itself",
			},
			{
				ID: "blocklist", Action: "drop", Chain: "input", Quick: true, Log: true,
				From:  "@panel_blocklist",
				Label: "quick, so nothing below can accidentally re-admit a blocked address",
			},
			/* MANAGEMENT ON THE HOUSE SIDE ONLY, once the machine
			 * knows which side that is.
			 *
			 * These three were unscoped, so ssh and the panel
			 * answered on EVERY interface -- including the uplink.
			 * On a machine behind somebody's ISP router that is
			 * contained. On the edge device this is meant to be, it
			 * is the administration interface and a shell exposed to
			 * the internet, with a published default password until
			 * somebody changes it.
			 *
			 * Only DHCP and DNS were scoped. The rules that matter
			 * most were the ones left open.
			 *
			 * WHEN lanIface IS EMPTY THEY STAY OPEN, deliberately.
			 * A fresh appliance that has not worked out its house
			 * side yet would otherwise install a ruleset nobody can
			 * reach it through -- no panel, no ssh, and the only fix
			 * is a keyboard. Between exposing management and locking
			 * the operator out of an unconfigured machine, exposure
			 * is the recoverable one. It narrows the moment
			 * lan_iface is known.
			 */
			{
				ID: "ssh", Action: "accept", Chain: "input",
				In: lanIface, Proto: "tcp", Port: fmt.Sprint(sshPort),
				Label: sideNote(lanIface, "secure shell"),
			},
			{
				ID: "panel", Action: "accept", Chain: "input",
				In: lanIface, Proto: "tcp", Port: fmt.Sprint(panelPort),
				Label: sideNote(lanIface,
					"the panel itself -- removing this locks you out of this interface"),
			},
			{
				/* THE HTTP REDIRECT, which had no rule and so could not
				 * be reached.
				 *
				 * `redirect_listen = 0.0.0.0:80` is in the shipped
				 * panel.conf, masterd binds it, and panel-api answers it
				 * with a redirect to https. All of that worked and none of
				 * it was reachable: port 80 appeared nowhere in this
				 * ruleset, so the input chain's drop policy took it.
				 *
				 * The cost was not just a convenience. The operator had
				 * "redirect port 80 to https" on a list of things to
				 * BUILD, because from outside the machine it looked
				 * absent -- and the console tells somebody to type a bare
				 * address, which is a redirect they can never receive.
				 *
				 * Opened beside the panel rather than derived from
				 * redirect_listen: the redirect is what somebody types
				 * when they do not know the port, so it has to work on
				 * every interface the panel answers on.
				 */
				ID: "panel_redirect", Action: "accept", Chain: "input",
				In: lanIface, Proto: "tcp", Port: "80",
				Label: sideNote(lanIface, "the http redirect to the panel"),
			},
			{
				ID: "icmp", Action: "accept", Chain: "input",
				Proto: "icmp",
				Label: "ping, so the machine can be diagnosed when something else breaks",
			},
			{
				ID: "icmp6", Action: "accept", Chain: "input",
				Proto: "icmpv6",
				Label: "IPv6 ping and neighbour discovery",
			},
		}...),
	}

	rs.Rules = append(rs.Rules, services...)
	return rs
}

/* LanDependentRules is every rule DayZero includes ONLY because the LAN
 * interface is known -- the two forward rules and the three input rules for
 * DHCP and DNS.
 *
 * COMPUTED, NOT LISTED, and that is the whole point of it. The forward half
 * of this set was written out a second time inside the broker's repair
 * (`repairForwarding`), which is why the repair covered two rules out of
 * five: the three service rules were added to DayZero at 1.2.2 and the
 * second copy was never told. A machine upgraded from a version without
 * `lan_iface` then had its forward chain restored and its DHCP and DNS left
 * shut, which is a half-fixed machine and worse than an unfixed one because
 * it looks like something ran.
 *
 * So the set is derived by asking DayZero twice and taking the difference.
 * A sixth lan-dependent rule added later appears here without anybody
 * remembering to add it, and a rule that stops being lan-dependent
 * disappears from here for the same reason. The test in defaults_test.go
 * asserts the difference is non-empty and names the five known ids, so the
 * reverse mistake -- a rule accidentally lifted out of the conditional --
 * fails loudly rather than quietly shrinking what gets repaired.
 *
 * Returns nil for an empty lanIface: there is nothing to scope a rule to,
 * and an unscoped accept would forward the uplink into itself and put a
 * resolver on the internet. That is the same refusal DayZero itself makes.
 */
func LanDependentRules(panelPort, sshPort int, lanIface string) []Rule {
	if lanIface == "" {
		return nil
	}
	without := map[string]bool{}
	for _, r := range DayZero(panelPort, sshPort, "").Rules {
		without[r.ID] = true
	}
	var out []Rule
	for _, r := range DayZero(panelPort, sshPort, lanIface).Rules {
		if !without[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

/* SameTraffic reports whether two rules match the same packets with the
 * same verdict, ignoring the id and the label.
 *
 * For the repair to tell "this rule is missing" from "somebody already
 * wrote this rule by hand". Hand-authored rules get ids of the form
 * `rule_N` (the editor's newRuleID), so an id comparison alone would miss
 * a person's own DHCP accept and add a duplicate beside it.
 *
 * Deliberately an EXACT comparison rather than an attempt at subsumption.
 * A broader rule somebody wrote -- all udp on the LAN, say -- is not
 * recognised, so the repair adds its narrower rule underneath; that is
 * redundant and inert, because the broader accept matches first. The
 * failure is in the harmless direction, which is the one to choose when
 * the alternative is reasoning about whether one firewall rule contains
 * another.
 */
func SameTraffic(a, b Rule) bool {
	return a.Action == b.Action &&
		a.Chain == b.Chain &&
		a.In == b.In &&
		a.Out == b.Out &&
		a.Proto == b.Proto &&
		a.From == b.From &&
		a.To == b.To &&
		a.Port == b.Port &&
		a.Established == b.Established
}

/* sideNote says, in the rule's own label, where it answers.
 *
 * Somebody reading the firewall page needs to know whether management is
 * reachable from the uplink without working it out from an interface
 * column, because the answer is the difference between an appliance and
 * an exposed one. And when it IS open everywhere, the label is the only
 * place that says so.
 */
func sideNote(lanIface, base string) string {
	if lanIface == "" {
		return "on every interface: no house-side port is set"
	}
	return base + " (house side only)"
}
