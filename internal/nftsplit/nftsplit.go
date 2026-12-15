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

// Render is the slot's nftables program: Render, for this slot's tunnel.
func (slot Slot) Render(addresses []string, router bool, endpoints []string, now time.Time) (string, error) {
	mark, table, name := slot.Mark(), slot.Table(), slot.TableName()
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
	if router {
		p("")
		p("\tchain output {")
		p("\t\ttype route hook output priority -150; policy accept;")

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
		p("\t}")
	}
	p("}")
	return b.String(), nil
}
