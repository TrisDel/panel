package nftconf

import (
	"fmt"
	"strings"
)

/* The router's extra networks (1.198.0; design/appliances.md, decisions
 * 393-399): Isolated and Guest, each on a VLAN of the LAN port. Their
 * rules are derived when the ruleset is rendered, as the mDNS and sharing
 * rules are -- not in the stored model, so the Firewall page's rules stay
 * the person's own -- and put right after the established, loopback and
 * blocklist rules: before any rule of the person's that names no
 * interface, which would otherwise let these networks in.
 *
 *   - to the router: DHCP, DNS and ping, and nothing else;
 *   - their DNS goes to the router whoever it was sent to, so the
 *     blocklists hold for a TV that has its own resolver set;
 *   - forwarded: out to the internet, IPv4 only (decision 399); from
 *     Home into Isolated, one way (its replies by the established rule);
 *     everything else dropped, Home into Guest too, and a network to
 *     itself through the router. */

// Zone is one network as the rules need it.
type Zone struct {
	ID     string // "isolated", "guest"
	Iface  string // "eth1.15"
	Subnet string // "192.168.15.0/24"
	Addr   string // the router's address on it
	// HomeMayReach: Home may open connections into it.
	HomeMayReach bool
	// Allow are its devices' exceptions: one of them to one home device (1.198.1).
	Allow []ZoneAllow
}

// ZoneAllow is one exception: the device with MAC on the zone may reach the home device at To.
type ZoneAllow struct {
	MAC string `json:"mac"`
	To  string `json:"to"`
}

// ZoneRules are a zone's rules for a router whose LAN is lan and uplink wan.
func ZoneRules(z Zone, lan, wan string) []Rule {
	id := AutoPrefix + "net_" + z.ID + "_"
	in := []Rule{
		{ID: id + "dhcp", Action: "accept", Chain: "input", Quick: true, In: z.Iface, Proto: "udp", Port: "67",
			Label: "the " + z.ID + " network asking for an address"},
		{ID: id + "dns_udp", Action: "accept", Chain: "input", Quick: true, In: z.Iface, Proto: "udp", Port: "53",
			Label: "the " + z.ID + " network's names, from a resolver that knows none of the home's"},
		{ID: id + "dns_tcp", Action: "accept", Chain: "input", Quick: true, In: z.Iface, Proto: "tcp", Port: "53",
			Label: "the " + z.ID + " network's names that did not fit in a datagram"},
		{ID: id + "ping", Action: "accept", Chain: "input", Quick: true, In: z.Iface, Proto: "icmp",
			Label: "the " + z.ID + " network pinging the router"},
		{ID: id + "in_drop", Action: "drop", Chain: "input", Quick: true, In: z.Iface,
			Label: "nothing else of the router for the " + z.ID + " network: not the panel, not SSH"},
	}
	var fwd []Rule
	/* Casting (1.198.1): the panel's relay asks into Isolated for the
	 * home's devices, and hears the answers -- mDNS to the router. */
	if z.HomeMayReach {
		in = append([]Rule{{ID: id + "mdns", Action: "accept", Chain: "input", Quick: true, In: z.Iface, Proto: "udp", Port: "5353",
			To: "224.0.0.251", Label: "the " + z.ID + " network's devices answering the casting relay"}}, in...)
	}
	// The exceptions: one device to one home device (1.198.1).
	for i, a := range z.Allow {
		if !macRE.MatchString(a.MAC) || lan == "" || a.To == "" || strings.ContainsAny(a.To, " /\"!") {
			continue
		}
		fwd = append(fwd, Rule{ID: fmt.Sprintf("%sallow_%d", id, i+1), Action: "accept", Chain: "forward", Quick: true,
			In: z.Iface, Out: lan, MAC: a.MAC, To: a.To,
			Label: a.MAC + " on the " + z.ID + " network allowed to reach " + a.To + " at home"})
	}
	if wan != "" {
		fwd = append(fwd, Rule{ID: id + "out", Action: "accept", Chain: "forward", Quick: true, In: z.Iface, Out: wan, From: z.Subnet,
			Label: "the " + z.ID + " network reaching the internet"})
	}
	fwd = append(fwd, Rule{ID: id + "fwd_drop", Action: "drop", Chain: "forward", Quick: true, In: z.Iface,
		Label: "the " + z.ID + " network reaching nothing else: not the home, not the other networks"})
	if lan != "" {
		if z.HomeMayReach {
			fwd = append(fwd, Rule{ID: id + "from_home", Action: "accept", Chain: "forward", Quick: true, In: lan, Out: z.Iface,
				Label: "the home reaching the " + z.ID + " network, one way: casting to a TV, a hub its plugs"})
		} else {
			fwd = append(fwd, Rule{ID: id + "home_drop", Action: "drop", Chain: "forward", Quick: true, In: lan, Out: z.Iface,
				Label: "the home kept from the " + z.ID + " network"})
		}
	}
	return append(in, fwd...)
}

/* ZoneDNS are a zone's DNS redirects: whatever resolver a device asks, it
 * is the router that answers. */
func ZoneDNS(z Zone) []NATRule {
	if z.Addr == "" || strings.Contains(z.Addr, ":") {
		return nil
	}
	id := AutoPrefix + "net_" + z.ID + "_dns_"
	return []NATRule{
		{ID: id + "udp", Kind: "forward", In: z.Iface, Proto: "udp", Port: "53", To: z.Addr,
			Label: "the " + z.ID + " network's DNS, to the router's own resolver for it"},
		{ID: id + "tcp", Kind: "forward", In: z.Iface, Proto: "tcp", Port: "53", To: z.Addr,
			Label: "the " + z.ID + " network's DNS over TCP, the same"},
	}
}

/* WithZones is the ruleset with the zones' rules. In the input chain,
 * after the established, loopback and blocklist rules; in the forward
 * chain, right after its established rule -- which lets through the
 * replies to connections Home opened -- and so before the LAN's own way
 * out, which names no outgoing interface and would let Home into Guest. */
func (rs *Ruleset) WithZones(lan, wan string, zones []Zone) *Ruleset {
	if rs == nil || len(zones) == 0 {
		return rs
	}
	var in, fwd []Rule
	var nat []NATRule
	for _, z := range zones {
		if z.Iface == "" {
			continue
		}
		for _, r := range ZoneRules(z, lan, wan) {
			if r.Chain == "forward" {
				fwd = append(fwd, r)
			} else {
				in = append(in, r)
			}
		}
		nat = append(nat, ZoneDNS(z)...)
	}
	inAt, fwdAt := 0, -1
	for i, r := range rs.Rules {
		switch r.ID {
		case "established", "loopback", "blocklist":
			inAt = i + 1
		case "fwd_established":
			fwdAt = i + 1
		}
	}
	var out []Rule
	if fwdAt < 0 {
		out = append(out, fwd...)
	}
	for i, r := range rs.Rules {
		if i == inAt {
			out = append(out, in...)
		}
		if i == fwdAt {
			out = append(out, fwd...)
		}
		out = append(out, r)
	}
	if inAt == len(rs.Rules) {
		out = append(out, in...)
	}
	if fwdAt == len(rs.Rules) {
		out = append(out, fwd...)
	}
	c := *rs
	c.Rules = out
	c.NAT = append(append([]NATRule{}, rs.NAT...), nat...)
	return &c
}

/* Devices with no internet (1.198.1, decision 398): a camera that should
 * not call home. Whatever network it is on, what it sends out of the
 * uplink is dropped -- first in the forward chain, as a pause is -- and
 * nothing else: the home still reaches it, and it answers. Until switched
 * on again. */
func OfflineRules(wan string, macs []string) []Rule {
	if wan == "" {
		return nil
	}
	var out []Rule
	seen := map[string]bool{}
	for _, m := range macs {
		m = strings.ToLower(m)
		if seen[m] || !macRE.MatchString(m) {
			continue
		}
		seen[m] = true
		out = append(out, Rule{ID: AutoPrefix + "offline_" + strings.ReplaceAll(m, ":", ""), Action: "drop", Chain: "forward", Quick: true,
			MAC: m, Out: wan, Label: "no internet for " + m + ", from the Network page, until switched on"})
	}
	return out
}

// WithOffline is the ruleset with OfflineRules first.
func (rs *Ruleset) WithOffline(wan string, macs []string) *Ruleset {
	add := OfflineRules(wan, macs)
	if rs == nil || len(add) == 0 {
		return rs
	}
	c := *rs
	c.Rules = append(append([]Rule{}, add...), rs.Rules...)
	return &c
}
