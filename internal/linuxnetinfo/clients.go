package linuxnetinfo

import (
	"sort"
	"strconv"
	"strings"
)

// Client is one device seen on a LAN, assembled from the kernel's
// neighbour table.
//
// **Identity is the hardware address, not the IP.** A device with IPv6
// enabled appears in the neighbour table more than once -- an ARP entry
// for its v4 address and one or more NDP entries for its link-local and
// global v6 addresses -- all carrying the same lladdr. Keyed on address,
// one laptop reads as three devices, and the count on any page showing
// this is then wrong in a way that grows with how modern the network is.
// Keyed on the MAC it is one device with three addresses, which is also
// what it is.
//
// That choice pays again later: a DHCP lease is keyed on the hardware
// address too, so joining leases to presence for a device *name* is a
// lookup against the field this is already grouped by rather than a
// rework.
//
// What this deliberately does not carry:
//
//   - A name, from this function. There is a source now -- dnsmasq's
//     lease file, chosen at 0.90.0 -- but it is deliberately not read
//     here: this package parses what the kernel reports, and a lease file
//     is a different daemon's state arrived at a different way. WithNames
//     joins the two, so a caller with no lease source still gets clients
//     and a caller with one gets names, and neither path pretends the
//     other's data is its own.
//   - Traffic. Neither the neighbour table nor a lease carries bytes.
//     Per-device accounting needs nftables counters or conntrack, and is
//     its own piece of work.
//   - A last-seen time. Neighbour entries expire, so a device asleep for
//     long enough leaves the table entirely and this reports it as gone.
//     Persisting last-seen means storage, and the net module is the one
//     process this project has been most deliberate about keeping unable
//     to write anything -- the same fork traffic history hit at 0.80.0,
//     with the same likely answer: panel-api holds it. Until then, absence
//     here means "not in the kernel's table right now", which is a
//     narrower claim than "not on the network" and should be presented as
//     one.
//
// The known limit of keying on the hardware address, stated rather than
// left to be discovered: two hosts sharing a MAC -- cloned VM images and
// misconfigured hypervisors both produce this -- are reported as one
// device with two addresses, and are indistinguishable from one NIC
// legitimately holding two addresses, which is an ordinary thing to see.
// Nothing in the neighbour table separates them: it gives one lladdr per
// address and nothing else. Detecting it needs a different source
// entirely -- DHCP client identifiers, or a switch reporting a MAC moving
// between ports. No heuristic is attempted, because a guess that is wrong
// in either direction is worse than a limit that is written down.
//
// It does not undermine the choice. Grouping by address would report the
// duplicate-MAC case as two devices and be right by accident, while being
// wrong about every ordinary IPv6 host, which is far commoner.
type Client struct {
	MAC string `json:"mac"`

	// Name is what the device called itself in its DHCP request, supplied
	// by joining against a lease file -- see WithNames. Absent when there
	// is no lease for this MAC, when the lease carried no hostname (the
	// client offered none), or when no lease source is wired up at all.
	//
	// Absent, not empty: a device the panel has no name for should read as
	// unnamed, not as a device named "". The omitempty matters.
	//
	// Not to be trusted for anything but display. It is a string the
	// client chose for itself and nothing validates it.
	Name string `json:"name,omitempty"`

	Addresses []ClientAddress `json:"addresses"`

	// BytesIn and BytesOut are what this device has moved since the
	// accounting ruleset was installed -- see internal/nftacct and
	// WithTraffic. Absent when accounting is not running, which is a
	// different statement from zero and has to stay distinguishable: a
	// device that has moved nothing and a panel that is not measuring
	// look identical otherwise.
	BytesIn  *uint64 `json:"bytes_in,omitempty"`
	BytesOut *uint64 `json:"bytes_out,omitempty"`
}

// ClientAddress is one address a client answered on, with the kernel's own
// view of how current that is.
type ClientAddress struct {
	Addr      string `json:"addr"`
	Family    string `json:"family"`
	Interface string `json:"interface"`
	// State is the kernel's neighbour state, carried through rather than
	// collapsed to a boolean: REACHABLE and STALE both mean present, and
	// they do not mean the same thing. A page may want to say which.
	State string `json:"state"`

	/* BytesIn and BytesOut are this address's own counters (1.206.0):
	 * the device's are their sum, but an address comes and goes -- an
	 * IPv6 one especially -- so the panel's month of data use is counted
	 * address by address, each against its own last reading. */
	BytesIn  *uint64 `json:"bytes_in,omitempty"`
	BytesOut *uint64 `json:"bytes_out,omitempty"`
}

// Clients groups the neighbour table into devices.
//
// Scoped to interfaces Infer calls Lan, using that existing classification
// rather than a name guess, for the same reason 0.79.0's interface
// filtering does: it is already tested, and it is correct for a VLAN
// without needing to know that a VLAN is one. The consequence worth
// stating is that the WAN gateway is not a client -- it is in the
// neighbour table, on an interface holding the default route, and calling
// the upstream router a device on your network would be wrong.
//
// Tunnel interfaces are also excluded for now. A WireGuard peer is
// arguably a client, but it is a different kind of thing arrived at a
// different way, and folding it in silently would make the count mean two
// things. That is a decision to take deliberately, not by omission.
func Clients(neigh []Neighbor, facts []Fact) []Client {
	lan := make(map[string]bool, len(facts))
	for _, f := range facts {
		if f.Role == Lan {
			lan[f.Interface] = true
		}
	}

	byMAC := make(map[string][]ClientAddress)
	for _, n := range neigh {
		// Present() already excludes FAILED, INCOMPLETE, NOARP and any
		// entry with no hardware address -- an address the kernel asked
		// about and got no answer for is not a device, and the multicast
		// bookkeeping entries are not either.
		if !n.Present() || !lan[n.Interface] {
			continue
		}
		mac := strings.ToLower(n.LLAddr)
		byMAC[mac] = append(byMAC[mac], ClientAddress{
			Addr:      n.Addr,
			Family:    familyOf(n.Addr),
			Interface: n.Interface,
			State:     n.State,
		})
	}

	out := make([]Client, 0, len(byMAC))
	for mac, addrs := range byMAC {
		sort.Slice(addrs, func(a, b int) bool {
			if addrs[a].Family != addrs[b].Family {
				return addrs[a].Family == "inet"
			}
			return addrs[a].Addr < addrs[b].Addr
		})
		out = append(out, Client{MAC: mac, Addresses: addrs})
	}

	// Ordered so the list does not shuffle between samples under somebody
	// trying to click a row -- the same requirement the connections list
	// has. By IPv4 address numerically, because sorting dotted quads as
	// text puts .10 before .9; devices with no v4 address after those that
	// have one; ties broken on the MAC, which is unique.
	sort.Slice(out, func(a, b int) bool {
		va, oka := primaryV4(out[a])
		vb, okb := primaryV4(out[b])
		if oka != okb {
			return oka
		}
		if oka && va != vb {
			return va < vb
		}
		return out[a].MAC < out[b].MAC
	})
	return out
}

func familyOf(addr string) string {
	if strings.Contains(addr, ":") {
		return "inet6"
	}
	return "inet"
}

// primaryV4 returns the client's first IPv4 address as a number, for
// ordering. Addresses are already sorted v4-first within a client.
func primaryV4(c Client) (uint32, bool) {
	for _, a := range c.Addresses {
		if a.Family != "inet" {
			continue
		}
		parts := strings.Split(a.Addr, ".")
		if len(parts) != 4 {
			continue
		}
		var v uint32
		ok := true
		for _, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 || n > 255 {
				ok = false
				break
			}
			v = v<<8 | uint32(n)
		}
		if ok {
			return v, true
		}
	}
	return 0, false
}

// WithNames fills in each client's Name from a lease lookup keyed on the
// hardware address, returning a new slice rather than mutating in place.
//
// The map is deliberately a plain map[string]string rather than anything
// from internal/dnsmasqleases: this package parses what the kernel
// reports and should not grow a dependency on whichever DHCP daemon the
// appliance happens to run. The caller does that join -- see
// cmd/panel-mod-net-linux, which reads dnsmasq's file and passes the
// result in. Swapping the lease source later touches the caller and not
// this package.
//
// A MAC with no entry keeps an empty Name, which serialises as an absent
// field, not an empty one. "The panel has no name for this device" and
// "this device is named the empty string" have to stay distinguishable.
func WithNames(clients []Client, names map[string]string) []Client {
	if len(names) == 0 {
		return clients
	}
	out := make([]Client, len(clients))
	copy(out, clients)
	for i := range out {
		if n, ok := names[strings.ToLower(out[i].MAC)]; ok {
			out[i].Name = n
		}
	}
	return out
}

// WithTraffic fills in each client's byte totals from a per-address
// lookup, returning a new slice rather than mutating in place.
//
// A device's traffic is the sum across every address it answers on: one
// laptop with an IPv4 and two IPv6 addresses is one device that moved one
// amount of traffic, and reporting three separate figures would be
// answering a question nobody asked.
//
// The map is keyed by address rather than by MAC because that is what the
// kernel counts -- nftables matches on saddr and daddr, and knows nothing
// about hardware addresses. The join from address back to device happens
// here, where the address-to-MAC grouping already lives.
//
// Like WithNames, this takes a plain map rather than anything from
// internal/nftacct: this package reads what the kernel reports about
// interfaces and neighbours, and should not grow a dependency on how
// traffic happens to be measured.
func WithTraffic(clients []Client, in, out map[string]uint64) []Client {
	if len(in) == 0 && len(out) == 0 {
		return clients
	}
	result := make([]Client, len(clients))
	copy(result, clients)
	for i := range result {
		var bin, bout uint64
		var any bool
		addrs := make([]ClientAddress, len(result[i].Addresses))
		copy(addrs, result[i].Addresses)
		for j, a := range addrs {
			vin, okIn := in[a.Addr]
			vout, okOut := out[a.Addr]
			if okIn {
				bin += vin
				any = true
			}
			if okOut {
				bout += vout
				any = true
			}
			if okIn || okOut {
				ai, ao := vin, vout
				addrs[j].BytesIn, addrs[j].BytesOut = &ai, &ao
			}
		}
		result[i].Addresses = addrs
		// Only set when the device actually had a counter. Leaving these
		// nil otherwise is what keeps "not measured" distinct from "moved
		// nothing".
		if any {
			result[i].BytesIn = &bin
			result[i].BytesOut = &bout
		}
	}
	return result
}
