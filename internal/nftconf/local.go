package nftconf

import (
	"net"
	"sort"
	"strings"
)

/* Ports a module opens to the machine's own networks: scope "local"
 * (1.108.0; design/appliances.md, decision 64, with decision 3's "local
 * network"). Media's Jellyfin, 8096, is the first.
 *
 * On a router they are opened on the LAN and on the VPN's tunnel -- the
 * sides the house is on -- by rules the panel adds while the module is on,
 * AFTER the person's own rules: a block of theirs still wins, and the
 * Firewall page shows them, read-only. The ruleset stored is the person's;
 * these are added when it is rendered, as the mDNS rule is.
 *
 * On a device that is not a router the base firewall opens them to the
 * machine's own subnets: the networks its interfaces have addresses on,
 * the tunnel's included. Re-rendered when an address changes. */

// localID is a rule id for a port on one side: auto_tcp_8096_eth1.
func localID(s HostService, side string) string {
	clean := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, side)
	id := AutoPrefix + s.Proto + "_" + s.Port + "_" + clean
	if len(id) > 32 {
		id = id[:32]
	}
	return id
}

// LocalOnly is the services with scope "local", each port once.
func LocalOnly(services []HostService) []HostService {
	var out []HostService
	seen := map[string]bool{}
	for _, s := range services {
		key := s.Proto + "/" + s.Port
		if s.Scope == "local" && !seen[key] {
			seen[key] = true
			out = append(out, s)
		}
	}
	return out
}

// lanOf is the LAN a router's rules are written for: the interface the
// panel's own rule (or DHCP's) is scoped to, as withMDNS finds it.
func (rs *Ruleset) lanOf() string {
	for _, r := range rs.Rules {
		if (r.ID == "panel" || r.ID == "dhcp") && r.In != "" {
			return r.In
		}
	}
	return ""
}

/* LocalRules is the rules a router adds for local services: one per port
 * per side -- its LAN, and the tunnel when there is one. lan is the
 * panel's own word for it (review, 1.108.0: not the interface a rule the
 * person can edit names), or, when it has none, the one the panel's rule
 * is on. No LAN, no rules: there is no house side to open them on. A rule
 * of the person's with the same id wins; nothing is added twice. */
func (rs *Ruleset) LocalRules(services []HostService, lan, tunnel string) []Rule {
	if lan == "" {
		lan = rs.lanOf()
	}
	if lan == "" {
		return nil
	}
	taken := map[string]bool{}
	for _, r := range rs.Rules {
		taken[r.ID] = true
	}
	sides := []string{lan}
	if tunnel != "" && tunnel != lan {
		sides = append(sides, tunnel)
	}
	var out []Rule
	for _, s := range LocalOnly(services) {
		for _, side := range sides {
			where := "the LAN"
			if side == tunnel {
				where = "the VPN"
			}
			if taken[localID(s, side)] {
				continue
			}
			out = append(out, Rule{ID: localID(s, side), Action: "accept", Chain: "input",
				In: side, Proto: s.Proto, Port: s.Port,
				Label: s.Name + ", from " + where + ", while the " + s.Module + " module is on"})
		}
	}
	return out
}

// WithLocal is the ruleset with LocalRules after the person's own.
func (rs *Ruleset) WithLocal(services []HostService, lan, tunnel string) *Ruleset {
	add := rs.LocalRules(services, lan, tunnel)
	if len(add) == 0 {
		return rs
	}
	c := *rs
	c.Rules = append(append([]Rule{}, rs.Rules...), add...)
	return &c
}

/* private is the address space a home or office network is in: RFC 1918,
 * the carrier-grade range tunnels and some ISPs hand out, and IPv6's
 * unique local addresses. */
var private = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7"} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

func isPrivate(n *net.IPNet) bool {
	ones, _ := n.Mask.Size()
	for _, p := range private {
		po, _ := p.Mask.Size()
		if p.Contains(n.IP) && ones >= po {
			return true
		}
	}
	return false
}

/* bridgePrefixes name the interfaces containers and virtual machines are
 * joined by: not a network people are on. */
var bridgePrefixes = []string{"podman", "cni", "docker", "virbr", "veth", "br-", "lxc", "lxd"}

/* Subnets is the machine's own networks (review, 1.108.0): the private
 * ones it has addresses on -- a public address, a VPS's or a bridged
 * modem's, is the internet's network, not the house's -- on interfaces
 * that are not container or VM bridges, nor skipped (a VPN that only dials
 * out: its network is the provider's). Loopback is not a network. Sorted,
 * so an unchanged machine renders an unchanged ruleset. */
func Subnets(ifaces []net.Interface, addrs func(net.Interface) ([]net.Addr, error), skip func(string) bool) []string {
	seen := map[string]bool{}
	var out []string
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagUp == 0 {
			continue
		}
		bridge := false
		for _, p := range bridgePrefixes {
			bridge = bridge || strings.HasPrefix(ifc.Name, p)
		}
		if bridge || (skip != nil && skip(ifc.Name)) {
			continue
		}
		as, err := addrs(ifc)
		if err != nil {
			continue
		}
		for _, a := range as {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLinkLocalUnicast() || ipn.IP.IsLoopback() {
				continue
			}
			n := &net.IPNet{IP: ipn.IP.Mask(ipn.Mask), Mask: ipn.Mask}
			if ones, bits := n.Mask.Size(); ones == bits {
				continue // a /32 or /128 on its own is an address, not a network
			}
			if !isPrivate(n) {
				continue
			}
			if s := n.String(); !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out
}

// MachineSubnets is Subnets of this machine's interfaces now.
func MachineSubnets(skip func(string) bool) []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	return Subnets(ifaces, func(i net.Interface) ([]net.Addr, error) { return i.Addrs() }, skip)
}

// hostLocalRules is the base firewall's rules for local services: one per
// port per subnet of the machine's own.
func hostLocalRules(services []HostService, subnets []string) []Rule {
	var out []Rule
	for _, s := range LocalOnly(services) {
		for i, n := range subnets {
			out = append(out, Rule{ID: localID(s, "n"+itoa(i)), Action: "accept", Chain: "input",
				From: n, Proto: s.Proto, Port: s.Port,
				Label: s.Name + ", from " + n + " (this machine's own network), while the " + s.Module + " module is on"})
		}
	}
	return out
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
