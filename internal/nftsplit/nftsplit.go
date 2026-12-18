// Package nftsplit renders the packet-marking table that sends chosen
// clients over the tunnel and leaves everyone else on the uplink.
//
// # WHY MARKING AND NOT A ROUTE
//
// A route chooses by DESTINATION. "Everything to 10.0.8.0/24 goes via
// wg0" is a route, and that is what the tunnel already has. "Everything
// FROM 192.168.50.20 goes via wg0" is not a route at all -- the kernel's
// forwarding table has no column for where a packet came from.
//
// So the source is turned into something the routing layer can see: a
// firewall mark. This table marks packets from the chosen addresses, an
// `ip rule` sends marked packets to their own routing table, and that
// table's default route points at the tunnel. Three pieces, each doing
// one thing, which is how policy routing works on Linux.
//
// # WHY A TABLE OF ITS OWN
//
// Not folded into the firewall's ruleset, for the same reason
// panel_acct is separate: the firewall's model is a thing somebody edits
// and its file is rewritten from that model on every commit. A marking
// chain that lives there would have to survive every one of those
// rewrites, and would appear on the Firewall page as rules nobody wrote.
//
// A separate table is also separately removable: turning split
// tunnelling off deletes one table and leaves the firewall untouched.
package nftsplit

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// TableName is the table this package owns entirely.
const TableName = "panel_split"

/* Mark is the firewall mark set on a chosen client's packets.
 *
 * NOT 0x51820, which is what this was. 51820 is WireGuard's port and the
 * number wg-quick uses for its own fwmark and routing table -- so the
 * first version of this shared both with the thing it sits beside. The
 * comment here congratulated itself on the number being recognisable
 * while picking the one already taken.
 *
 * A mark of 1 would be worse again: it is what everybody picks first.
 */
const Mark = 0x5d17

/* Table is the routing table marked packets are sent to.
 *
 * WELL CLEAR OF WG-QUICK'S RANGE, and that is the whole point of the
 * number.
 *
 * This was 51820 -- wg-quick's own -- and then 51821, "one past it",
 * which was no better: wg-quick does not use a fixed table. It starts at
 * 51820 and takes the first that looks unused. On a machine where 51820
 * still held this panel's older routes, wg-quick moved to 51821 and
 * landed on the number I had just moved to. Two collisions from two
 * choices in the same neighbourhood.
 *
 * 23895 is nowhere near it. Any number at or above 51820 is a number
 * wg-quick may allocate, so the rule is to stay out of that range
 * entirely rather than to pick a gap in it.
 *
 * Numbered, because `ip rule` wants a number unless /etc/iproute2/rt_tables
 * names it -- and writing to that file would be the panel editing
 * something it does not own for cosmetic benefit.
 */
const Table = 23895

/* Slot is one tunnel's share of split tunnelling (1.211.0): its marking
 * table, its mark and its routing table. The first tunnel's is slot 0 --
 * panel_split, 0x5d17, 23895, as it always was -- and each tunnel after
 * it the next mark and table up: wg1 is 0x5d18 and 23896. A device is
 * marked for one tunnel at a time, so the marks never meet on one packet. */
type Slot int

// MaxSlots is how many tunnels can each have their own.
const MaxSlots = 8

// TableName is the slot's own nftables table.
func (s Slot) TableName() string {
	if s == 0 {
		return TableName
	}
	return fmt.Sprintf("%s_%d", TableName, int(s))
}

// Mark is the firewall mark the slot sets.
func (s Slot) Mark() int { return Mark + int(s) }

// Table is the routing table the slot's mark is sent to.
func (s Slot) Table() int { return Table + int(s) }

/* Render returns the nftables program for the given client addresses.
 *
 * An empty list renders a table with an empty chain rather than no table
 * at all: the caller then installs it the same way every time, and
 * "split tunnelling is configured and nobody is on it" looks different
 * from "the table is missing because something failed".
 */
func Render(addresses []string, router bool, endpoints []string, now time.Time) (string, error) {
	return Slot(0).Render(addresses, router, endpoints, now)
}

/* ReplyField is the part of a connection's mark that says which tunnel it
 * came in over (1.228.0): the slot plus one, in bits 20 to 23. Clear of
 * QoS, which keeps its level in the low byte, and of nothing else, since
 * nothing else in panel sets a connection's mark. */
const ReplyField = 0x00f00000

// ReplyMark is the slot's value in ReplyField.
func (s Slot) ReplyMark() int { return (int(s) + 1) << 20 }

// Render is the slot's nftables program: Render, for this slot's tunnel.
func (slot Slot) Render(addresses []string, router bool, endpoints []string, now time.Time) (string, error) {
	return slot.RenderFor("", addresses, router, endpoints, now)
}

/* RenderFor is Render with the tunnel's interface, which adds the replies
 * (1.228.0).
 *
 * WITHOUT IT, A TUNNEL THAT CARRIES DEVICES CAN'T BE USED TO MANAGE PANEL.
 * The operator manages panel from his laptop on the far side of the
 * tunnel, at 10.0.1.x. While the tunnel carried only 10.0.1.0/24, wg-quick
 * routed that network into it and panel's answers went back the way the
 * questions came. Changed to 0.0.0.0/0, with a device ticked, panel does
 * the routing (`Table = off`), and only MARKED packets use the tunnel. An
 * answer to 10.0.1.x carries no mark, so it went out the uplink, and the
 * laptop never heard back.
 *
 * So a connection that arrives over the tunnel is noted in its own mark,
 * and every packet answering it is given the slot's mark: the answers go
 * back into the tunnel they came out of, whatever the far address. In
 * prerouting for a device on the LAN answering, and in output for panel
 * itself answering. Nothing needs to know the far side's addresses. */
func (slot Slot) RenderFor(iface string, addresses []string, router bool, endpoints []string, now time.Time) (string, error) {
	mark, table, name := slot.Mark(), slot.Table(), slot.TableName()
	reply := slot.ReplyMark()
	clean := make([]string, 0, len(addresses))
	seen := map[string]bool{}
	for _, a := range addresses {
		a = strings.TrimSpace(a)
		if a == "" || seen[a] {
			continue
		}
		/* Parsed, not trusted. This string reaches a command that
		 * configures the kernel, and an address that is not one is a
		 * ruleset that will not load -- or worse, one that loads and
		 * means something else. */
		if _, err := netip.ParseAddr(a); err != nil {
			if _, perr := netip.ParsePrefix(a); perr != nil {
				return "", fmt.Errorf("%q is not an address or a prefix", a)
			}
		}
		seen[a] = true
		clean = append(clean, a)
	}
	/* Sorted, so the same set renders the same text. The caller compares
	 * the rendered program against what is installed to decide whether to
	 * reload; an unstable order would reload on every check. */
	sort.Strings(clean)

	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }

	p("#!/usr/sbin/nft -f")
	p("# generated by the panel, %s", now.UTC().Format(time.RFC3339))
	p("#")
	p("# Marks packets from the clients chosen to use the tunnel. An ip rule")
	p("# sends mark 0x%x to routing table %d, whose default route is the", mark, table)
	p("# tunnel. Deleting this table takes every client off it at once.")
	p("")
	p("table inet %s { }", name)
	p("delete table inet %s", name)
	p("")
	p("table inet %s {", name)

	/* prerouting, because the decision has to be made before the routing
	 * lookup -- marking in postrouting would be marking a packet whose
	 * route has already been chosen.
	 *
	 * mangle, priority -150: ahead of the firewall's own chains, which
	 * sit at 0, so a marked packet is routed before anything decides
	 * whether to accept it. The two are independent: a client can be
	 * marked for the tunnel and still refused by a rule.
	 */
	p("\tchain prerouting {")
	p("\t\ttype filter hook prerouting priority -150; policy accept;")
	if iface != "" {
		/* Noted when the connection starts, so its answers can be found.
		 * Conntrack runs at -200, so `new` is known here. */
		p("\t\tiifname %q ct state new ct mark set ct mark & 0x%08x | 0x%08x", iface, 0xffffffff&^ReplyField, reply)
		p("\t\tmeta nfproto ipv4 ct direction reply ct mark & 0x%08x == 0x%08x meta mark set 0x%x", ReplyField, reply, mark)
	}
	if len(clean) == 0 {
		p("\t\t# No device is on the tunnel.")
	}
	for _, a := range clean {
		p("\t\tip saddr %s meta mark set 0x%x", a, mark)
	}
	p("\t}")

	/* This machine's own traffic needs a second chain.
	 *
	 * A client's packets are FORWARDED, and prerouting is where a
	 * forwarded packet first appears. A packet this machine generates
	 * never traverses prerouting at all -- it starts at output. So
	 * marking clients and marking the router are two mechanisms, not one
	 * setting applied twice.
	 */
	if router || iface != "" {
		p("")
		p("\tchain output {")
		p("\t\ttype route hook output priority -150; policy accept;")
		if iface != "" {
			/* panel's own answers to a connection that came in over the
			 * tunnel. Before the router's rules, and whether or not this
			 * appliance is sent over the tunnel. */
			p("\t\tmeta nfproto ipv4 ct direction reply ct mark & 0x%08x == 0x%08x meta mark set 0x%x accept", ReplyField, reply, mark)
		}
	}
	if router {

		/* `type route`, not `type filter`. A mark set in a filter output
		 * chain is applied after the routing decision has been made, so
		 * it would change nothing. A route chain re-runs the lookup when
		 * the mark changes, which is the entire point. */

		/* THE TUNNEL'S OWN PACKETS MUST NOT BE MARKED.
		 *
		 * WireGuard's transport packets are generated by this machine and
		 * addressed to the server, so an unguarded output chain marks
		 * them -- and a marked packet goes to table 51821, whose default
		 * is the tunnel. The tunnel is then carrying the packets that
		 * build it, the handshake never completes, and everything on this
		 * machine loses its route at once.
		 *
		 * The routing table has an exception for the endpoint, and it is
		 * not enough on its own: it only helps if the lookup gets that
		 * far, and a lookup with no exception installed -- an endpoint
		 * that would not resolve, a configuration with no Endpoint line
		 * -- takes the default. Refusing the MARK is the guard that does
		 * not depend on the other one having worked.
		 *
		 * Both, because they fail differently: this one needs the address
		 * to be known at render time, and the route survives an endpoint
		 * that changed since.
		 */
		for _, ep := range endpoints {
			if ep == "" {
				continue
			}
			p("\t\tip daddr %s accept", ep)
		}
		// Loopback never leaves the machine and has no business here.
		p("\t\toif \"lo\" accept")
		p("\t\tmeta mark set 0x%x", mark)
	}
	if router || iface != "" {
		p("\t}")
	}
	p("}")
	return b.String(), nil
}

/* ClampTableName is the table that fits connections to the tunnel's size
 * (1.228.1). One per tunnel, apart from the marking table: it is wanted
 * whenever the tunnel is up, whether or not any device is ticked. */
func (s Slot) ClampTableName() string {
	if s == 0 {
		return "panel_mss"
	}
	return fmt.Sprintf("panel_mss_%d", int(s))
}

/* RenderClamp fits every TCP connection through the tunnel to the
 * tunnel's packet size, from its first packet (1.228.1).
 *
 * WITHOUT IT, THE FIRST VISIT TO A SITE HANGS. The operator's laptop, on
 * a network where packets are 1500 bytes, went over a tunnel that takes
 * about 1420. Opening an HTTPS site starts with big packets -- a
 * browser's greeting with post-quantum keys is bigger than one packet by
 * itself, and then the site's certificates -- so the first ones didn't
 * fit, waited for a "too big" message and were sent again smaller. The
 * laptop remembered the smaller size, so a reload was quick: "Always the
 * first time is bad and need to reload for it to start loading the page."
 *
 * The size a side may send is what the other side announces when the
 * connection starts (the MSS). So both announcements are lowered as they
 * pass: the one going into the tunnel to what the route there takes (`rt
 * mtu`, which nftables works out itself), the one coming out of it to the
 * tunnel's size less the headers. `rt mtu` can't do the second: the
 * route of a packet coming out of the tunnel is the LAN's, so the number
 * is passed in. Both answers and new connections, so it holds whichever
 * end started it, for the devices and for panel itself.
 */
func (slot Slot) RenderClamp(iface string, mtu int, now time.Time) (string, error) {
	if iface == "" || strings.ContainsAny(iface, "\"\\ \t\n") {
		return "", fmt.Errorf("%q is not an interface name", iface)
	}
	/* Below 1280, IPv6 doesn't work at all, and a tunnel isn't bigger
	 * than a jumbo frame. Either is a reading gone wrong. */
	if mtu < 1280 || mtu > 9000 {
		return "", fmt.Errorf("%d is not a plausible tunnel size", mtu)
	}
	name := slot.ClampTableName()
	v4, v6 := mtu-40, mtu-60
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	p("#!/usr/sbin/nft -f")
	p("# generated by the panel, %s", now.UTC().Format(time.RFC3339))
	p("#")
	p("# Fits TCP connections through %s (%d bytes a packet) to its size,", iface, mtu)
	p("# so the first packets of a page aren't too big to go through.")
	p("")
	p("table inet %s { }", name)
	p("delete table inet %s", name)
	p("")
	p("table inet %s {", name)
	/* Where the interface is settled whoever sends: coming in,
	 * prerouting, for the devices and panel alike; going out,
	 * postrouting, after any rerouting by the marking table's output
	 * chain -- an output chain at the same priority might run before it
	 * and see the uplink. */
	p("\tchain prerouting {")
	p("\t\ttype filter hook prerouting priority -150; policy accept;")
	p("\t\tiifname %q meta nfproto ipv4 tcp flags syn / syn,rst tcp option maxseg size > %d tcp option maxseg size set %d", iface, v4, v4)
	p("\t\tiifname %q meta nfproto ipv6 tcp flags syn / syn,rst tcp option maxseg size > %d tcp option maxseg size set %d", iface, v6, v6)
	p("\t}")
	p("\tchain postrouting {")
	p("\t\ttype filter hook postrouting priority -150; policy accept;")
	p("\t\toifname %q tcp flags syn / syn,rst tcp option maxseg size set rt mtu", iface)
	p("\t}")
	p("}")
	return b.String(), nil
}
