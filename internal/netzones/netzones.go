/* Package netzones is the router's extra networks (1.198.0;
 * design/appliances.md, decisions 393-400): Isolated and Guest, each a
 * VLAN of its own on the LAN port, beside Home (the LAN as it was,
 * untagged).
 *
 * What a network is, and what makes it run: its interface (the LAN port's
 * VLAN, made with ip(8) -- no ifupdown stanza, no vlan package), its
 * address, and one second resolver for both -- a dnsmasq of the panel's own
 * that hands out their addresses and answers their names with nothing of
 * the home's: no lease names, no hosts, no reverse lookups of private
 * addresses (decision 394). The firewall's part is nftconf's (zones.go).
 *
 * Isolated: the internet, and nothing of Home; Home may reach it, one way.
 * Guest: the internet only. Neither reaches the router but for addresses
 * and names. IPv4 only for now (decision 399). */
package netzones

import (
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
)

// The networks there are.
const (
	Isolated = "isolated"
	Guest    = "guest"
)

// Network is one of them, as kept.
type Network struct {
	ID string `json:"id"`
	On bool   `json:"on"`
	// VLAN is its tag on the LAN port's cable.
	VLAN int `json:"vlan"`
	// Addr is the router's address on it; the network is its /24.
	Addr string `json:"addr"`
}

// Defaults are the networks as the operator chose them (decision 393): off.
func Defaults() []Network {
	return []Network{
		{ID: Isolated, VLAN: 15, Addr: "192.168.15.1"},
		{ID: Guest, VLAN: 80, Addr: "192.168.80.1"},
	}
}

// Name is a network's name as the pages say it.
func Name(id string) string {
	switch id {
	case Isolated:
		return "Isolated"
	case Guest:
		return "Guest"
	}
	return id
}

var ifaceRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,9}$`)

/* Iface is the network's interface on lan: "eth1.15". "" when the name
 * would not fit the kernel's 15 characters, or lan is not a plain port's
 * name (a VLAN of a VLAN is not offered). */
func (n Network) Iface(lan string) string {
	if !ifaceRE.MatchString(lan) || n.VLAN < 2 || n.VLAN > 4094 {
		return ""
	}
	name := fmt.Sprintf("%s.%d", lan, n.VLAN)
	if len(name) > 15 {
		return ""
	}
	return name
}

// Prefix is the network: 192.168.15.0/24.
func (n Network) Prefix() netip.Prefix {
	a, err := netip.ParseAddr(n.Addr)
	if err != nil || !a.Is4() {
		return netip.Prefix{}
	}
	p, _ := a.Prefix(24)
	return p
}

// Pool is the addresses handed out: .100 to .250 of its /24.
func (n Network) Pool() (from, to string) {
	p := n.Prefix()
	if !p.IsValid() {
		return "", ""
	}
	b := p.Addr().As4()
	b[3] = 100
	from = netip.AddrFrom4(b).String()
	b[3] = 250
	to = netip.AddrFrom4(b).String()
	return
}

// HomeMayReach: Home may open connections to it (decision 393: Isolated yes, Guest no).
func (n Network) HomeMayReach() bool { return n.ID == Isolated }

/* Check refuses a network the router could not run: a tag outside 2-4094
 * or used twice, an address not a private IPv4 one, not ending in .1, or
 * sharing its /24 with another network or with the LAN. */
func Check(nets []Network, lanAddr string) error {
	tags, prefixes := map[int]string{}, map[netip.Prefix]string{}
	if a, err := netip.ParseAddr(lanAddr); err == nil && a.Is4() {
		p, _ := a.Prefix(24)
		prefixes[p] = "Home"
	}
	for _, n := range nets {
		if n.ID != Isolated && n.ID != Guest {
			return fmt.Errorf("there is no network called %q", n.ID)
		}
		if n.VLAN < 2 || n.VLAN > 4094 {
			return fmt.Errorf("%s: a tag is 2 to 4094", Name(n.ID))
		}
		if other, ok := tags[n.VLAN]; ok {
			return fmt.Errorf("%s and %s cannot both be tag %d", other, Name(n.ID), n.VLAN)
		}
		tags[n.VLAN] = Name(n.ID)
		a, err := netip.ParseAddr(n.Addr)
		if err != nil || !a.Is4() || !a.IsPrivate() || a.As4()[3] != 1 {
			return fmt.Errorf("%s: the router's address is a private IPv4 address ending in .1, such as 192.168.15.1", Name(n.ID))
		}
		p := n.Prefix()
		if other, ok := prefixes[p]; ok {
			return fmt.Errorf("%s and %s cannot share %s", other, Name(n.ID), p)
		}
		prefixes[p] = Name(n.ID)
	}
	return nil
}

// On is the networks switched on, in a fixed order.
func On(nets []Network) []Network {
	var out []Network
	for _, n := range nets {
		if n.On {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Upstream is where the second resolver asks, as the home's resolver does.
type Upstream struct {
	// Servers are dnsmasq server= values: "1.1.1.1", "127.0.0.1#5053".
	Servers []string
	// Blocklist is the servers-file of blocked names, shared with the home's.
	Blocklist string
	// Script and ScriptUser are panel-dhcp-device, so its devices are known as the home's are.
	Script, ScriptUser string
	/* DHCPOnly: Unbound answers these networks' DNS (1.201.0), so this
	 * resolver only hands out addresses -- port=0 -- and names the
	 * network's own router address as the DNS server, where Unbound is. */
	DHCPOnly bool
}

// fallbackServers are asked when the home's resolver names none: never the machine's own resolv.conf, which is the home's resolver.
var fallbackServers = []string{"9.9.9.9", "149.112.112.112"}

// ResolverConf is the second resolver's file: DHCP and DNS for every network on, on lan's VLANs.
func ResolverConf(nets []Network, lan string, up Upstream, leaseFile string) (string, error) {
	on := On(nets)
	if len(on) == 0 {
		return "", fmt.Errorf("no network is on")
	}
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("# Written by the panel: DHCP and DNS for the Isolated and Guest networks")
	p("# (design/appliances.md, decisions 393-394). Changes made here are lost.")
	p("# It knows none of the home's names: no hosts, no lease names, no")
	p("# reverse lookups of private addresses.")
	p("")
	for _, n := range on {
		ifc := n.Iface(lan)
		if ifc == "" {
			return "", fmt.Errorf("%s: no interface on %q", Name(n.ID), lan)
		}
		p("interface=%s", ifc)
	}
	p("except-interface=lo")
	p("bind-dynamic")
	p("no-hosts")
	p("dhcp-ignore-names")
	p("domain-needed")
	p("bogus-priv")
	p("dhcp-authoritative")
	p("dhcp-leasefile=%s", leaseFile)
	p("")
	for _, n := range on {
		from, to := n.Pool()
		p("# %s", Name(n.ID))
		p("dhcp-range=set:%s,%s,%s,255.255.255.0,12h", n.ID, from, to)
		p("dhcp-option=tag:%s,option:router,%s", n.ID, n.Addr)
		p("dhcp-option=tag:%s,option:dns-server,%s", n.ID, n.Addr)
		p("")
	}
	if up.DHCPOnly {
		p("# DNS is Unbound's, on each network's own address.")
		p("port=0")
	} else {
		servers := up.Servers
		if len(servers) == 0 {
			servers = fallbackServers
		}
		p("no-resolv")
		for _, s := range servers {
			if strings.ContainsAny(s, "\n\r") {
				return "", fmt.Errorf("an upstream with a line break in it")
			}
			p("server=%s", s)
		}
		p("cache-size=1000")
		if up.Blocklist != "" {
			p("servers-file=%s", up.Blocklist)
		}
	}
	if up.Script != "" {
		p("dhcp-script=%s", up.Script)
		if up.ScriptUser != "" {
			p("dhcp-scriptuser=%s", up.ScriptUser)
		}
		p("script-on-renewal")
	}
	return b.String(), nil
}

/* Shell quotes s for sh -c. Every value given to a script is checked
 * already; this is the second wall. */
func Shell(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

/* Script is what makes the machine match: each network on has its VLAN on
 * lan, its address, and is up; each one in gone (an interface the panel
 * made before, now off or on another port) is taken away; the resolver's
 * file is written and the resolver started again, or stopped when no
 * network is on. Run by sh as root, outside the broker's sandbox. unit is
 * the resolver's systemd unit; dnsmasq its binary. */
func Script(nets []Network, lan string, gone []string, confPath, conf, unit, dnsmasq string) string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("set -e")
	for _, g := range gone {
		if ifaceGoneRE.MatchString(g) {
			p("ip link del %s 2>/dev/null || true", Shell(g))
		}
	}
	on := On(nets)
	for _, n := range on {
		ifc := n.Iface(lan)
		if ifc == "" {
			continue
		}
		p("ip link show %s >/dev/null 2>&1 || ip link add link %s name %s type vlan id %d", Shell(ifc), Shell(lan), Shell(ifc), n.VLAN)
		p("ip addr replace %s/24 dev %s", Shell(n.Addr), Shell(ifc))
		p("ip link set %s up", Shell(ifc))
	}
	if len(on) == 0 {
		p("systemctl stop %s 2>/dev/null || true", Shell(unit))
		p("rm -f %s", Shell(confPath))
		return b.String()
	}
	p("mkdir -p %s", Shell(dirOf(confPath)))
	p("printf '%%s' %s > %s.new", Shell(conf), Shell(confPath))
	p("mv %s.new %s", Shell(confPath), Shell(confPath))
	p("systemctl stop %s 2>/dev/null || true", Shell(unit))
	p("systemctl reset-failed %s 2>/dev/null || true", Shell(unit))
	p("systemd-run --unit=%s --description=%s -p Restart=always -p RestartSec=3 %s --keep-in-foreground --conf-file=%s",
		Shell(unit), Shell("panel: the Isolated and Guest networks' DHCP and DNS"), Shell(dnsmasq), Shell(confPath))
	return b.String()
}

var ifaceGoneRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,9}\.[0-9]{1,4}$`)

func dirOf(p string) string {
	if i := strings.LastIndexByte(p, '/'); i > 0 {
		return p[:i]
	}
	return "/"
}
