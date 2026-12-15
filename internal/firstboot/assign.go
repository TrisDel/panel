// Package firstboot decides what each network port is for on a machine
// that has never been configured.
//
// # WHY THIS IS NOT linuxnetinfo.Infer
//
// `Infer` answers "what is this machine doing" from a machine that is
// already doing it: the default route, the addresses, the carrier. At
// first boot none of that exists -- no interface has an address, nothing
// holds a default route -- so Infer correctly reports every port as unused
// and cannot help.
//
// The first-boot question is the other way round. Nothing can be read until
// something is tried, so this decides from the result of TRYING: bring each
// port up, ask for a lease on all of them at once, and see which answers.
//
// The probing is deliberately not in here. This takes the results and
// returns a decision, so every branch can be tested without a network --
// which matters more than usual, because the branches are reached on
// hardware nobody can attach a debugger to.
package firstboot

import (
	"fmt"
	"sort"
	"strings"
)

// Probe is what was observed on one port after trying.
type Probe struct {
	Name    string
	Carrier bool   // something is plugged in
	Lease   bool   // a DHCP server answered
	Addr    string // the address it handed out, for the report
}

// Assignment is what the ports appear to be for, and why.
type Assignment struct {
	WAN   string
	LAN   string
	Spare []string

	// Why is written for somebody reading a console at a router they just
	// plugged in, not for a log parser.
	Why string

	// NeedsAHuman is set when the ports cannot be told apart. Nothing is
	// assigned in that case: see the note on ServeDHCP.
	NeedsAHuman bool

	/* Guessed is set when a port was given a role on no evidence: nothing
	 * answered DHCP anywhere, so the house side went to the first port
	 * with a carrier, to keep the panel reachable. That port may be the
	 * uplink with a DHCP server that was slow -- which is exactly what
	 * happened on a VM at 1.91.4, where the console then showed the
	 * assignment as though it had been decided. Whoever reads the result
	 * is told it is a guess. */
	Guessed bool

	// ServeDHCP is whether the panel may hand out leases on the LAN.
	//
	// FALSE unless this is certain, and it is the most consequential field
	// here. A box that starts a DHCP server on a network that already has
	// one takes over the addressing of somebody's house -- the failure is
	// not to this appliance but to everything else plugged into that
	// switch, and the person debugging it has no reason to suspect the new
	// device they just powered on.
	//
	// So it is never set on a port where a lease was seen, and never set
	// when the assignment is a guess between equals.
	ServeDHCP bool
}

/* Decide works out which port faces the internet and which faces the house.
 *
 * THE SIGNAL IS THE LEASE, not the address it carries. A panel installed
 * behind a home ISP router gets a private address on its WAN, and one
 * installed at the edge gets a public one; both answered DHCP, and that is
 * the thing they have in common. Keying on whether the address is private
 * would get the edge case exactly backwards.
 *
 * Absence of a lease is weaker evidence than presence of one -- a slow
 * switch, spanning tree, or a server that simply did not answer all look
 * the same as a LAN port. So "no lease" is only ever read as "not the WAN",
 * and never on its own as "definitely the LAN".
 */
func Decide(probes []Probe) Assignment {
	var carried, leased []Probe
	var dark []string
	for _, p := range probes {
		if !p.Carrier {
			dark = append(dark, p.Name)
			continue
		}
		carried = append(carried, p)
		if p.Lease {
			leased = append(leased, p)
		}
	}
	sort.Slice(carried, func(i, j int) bool { return carried[i].Name < carried[j].Name })
	sort.Slice(leased, func(i, j int) bool { return leased[i].Name < leased[j].Name })
	sort.Strings(dark)

	switch {
	case len(carried) == 0:
		return Assignment{
			NeedsAHuman: true,
			Why: sentences(
				"Nothing is plugged in"+listOf(dark, ", and no carrier on "),
				"Connect the uplink and restart, or set the ports by hand"),
		}

	case len(leased) > 1:
		/* Both ports answered, which on a test bench usually means both are
		 * plugged into the same switch. Picking one would be a coin toss
		 * whose losing side is a DHCP server on somebody's home network. */
		names := make([]string, 0, len(leased))
		for _, p := range leased {
			names = append(names, p.Name)
		}
		return Assignment{
			NeedsAHuman: true,
			Why: sentences(
				"More than one port got a DHCP lease ("+strings.Join(names, ", ")+
					"), so they cannot be told apart",
				"They may be on the same network",
				"Choose the uplink by hand"),
		}

	case len(leased) == 1 && len(carried) == 1:
		/* One port, and it faces the internet. There is no LAN side, which
		 * is normal for a machine being tried out on a desk: the panel is
		 * reached over the same link it gets its address from. Not an
		 * error, and emphatically not a reason to serve DHCP there. */
		p := leased[0]
		return Assignment{
			WAN: p.Name,
			Why: fmt.Sprintf("%s got a lease (%s) and is the only port connected, "+
				"so it is the uplink. There is no separate LAN port, so the panel "+
				"is reached on that address and hands out no leases.",
				p.Name, orUnknown(p.Addr)),
		}

	case len(leased) == 1:
		wan := leased[0]
		rest := without(carried, wan.Name)
		lan := rest[0]
		return Assignment{
			WAN:   wan.Name,
			LAN:   lan.Name,
			Spare: names(rest[1:]),
			/* The one case where this is confident enough to serve leases:
			 * a port that was asked and did not answer, on a machine where
			 * a different port did. */
			ServeDHCP: true,
			Why: sentences(
				fmt.Sprintf("%s got a lease (%s) so it is the uplink; %s is "+
					"connected and got none, so it is the house side",
					wan.Name, orUnknown(wan.Addr), lan.Name),
				clause("Also connected and unused:", names(rest[1:])),
				clause("Nothing plugged into", dark)),
		}

	default:
		/* Carrier everywhere and not one lease. There is no uplink to find,
		 * so the only useful thing is to be REACHABLE: bring up the first
		 * port as a LAN with a static address so somebody can open the
		 * panel and say what this machine is for.
		 *
		 * No DHCP server. A network that did not answer is not proof that
		 * nothing there would have -- it may simply have been slow, and
		 * this is the case with the least evidence behind it. */
		lan := carried[0]
		return Assignment{
			LAN:     lan.Name,
			Spare:   names(carried[1:]),
			Guessed: true,
			Why: sentences(
				"No port got a DHCP lease, so no uplink was found",
				fmt.Sprintf("%s is connected, so the panel is brought up there "+
					"on a fixed address to be reachable -- a guess, not a "+
					"finding: if %s is really the uplink, this is wrong", lan.Name, lan.Name),
				"No leases are handed out, because nothing here is known about "+
					"that network",
				clause("Nothing plugged into", dark)),
		}
	}
}

func without(ps []Probe, name string) []Probe {
	out := make([]Probe, 0, len(ps))
	for _, p := range ps {
		if p.Name != name {
			out = append(out, p)
		}
	}
	return out
}

func names(ps []Probe) []string {
	if len(ps) == 0 {
		return nil
	}
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return out
}

/* sentences joins the parts that are not empty and punctuates them.
 *
 * Built this way because concatenating with a trailing "." produced
 * "...so it is the house side.." when there was nothing to add, and
 * "unused: eth2 Nothing plugged into eth3." when there was -- neither
 * visible from reading the code, both obvious the moment the strings were
 * printed. The callers now hand over clauses with no punctuation and this
 * owns every full stop.
 */
func sentences(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, strings.TrimSuffix(p, ".")+".")
	}
	return strings.Join(out, " ")
}

// clause renders "lead: a, b" or nothing at all for an empty list.
func clause(lead string, items []string) string {
	if len(items) == 0 {
		return ""
	}
	return lead + " " + strings.Join(items, ", ")
}

// listOf returns "" for an empty list so a sentence can be built by
// concatenation without a trailing " and no carrier on ." dangling off it.
func listOf(items []string, lead string) string {
	if len(items) == 0 {
		return ""
	}
	return lead + strings.Join(items, ", ")
}

func orUnknown(addr string) string {
	if addr == "" {
		return "address not recorded"
	}
	return addr
}
