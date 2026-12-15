package linuxnetinfo

import "encoding/json"

// Neighbor is one entry from the kernel's neighbour table (ARP for IPv4,
// NDP for IPv6) -- an address the kernel has actually exchanged link-layer
// frames with recently, not a configured or leased one. This is the
// kernel's own answer to "is this address actually here right now", which
// is a different and more current question than a DHCP lease file answers:
// a lease can be hours old and the device long gone; a neighbour table
// entry in REACHABLE or STALE state was seen recently enough for the kernel
// to still be tracking it.
type Neighbor struct {
	Addr      string `json:"addr"`
	Interface string `json:"interface"`
	LLAddr    string `json:"lladdr,omitempty"`
	// State is one of the kernel's own neighbour states: REACHABLE, STALE,
	// DELAY, PROBE, FAILED, PERMANENT, NOARP, INCOMPLETE. Not collapsed to
	// a boolean here -- what "here now" should mean (REACHABLE only, or
	// REACHABLE and STALE both) is a decision for whoever joins this
	// against leases to make deliberately, not one to bury in a parser.
	State string `json:"state"`
	/* ConfirmedSec is how long ago the device last proved it was there
	 * (`ip -s neigh`'s "confirmed", seconds); -1 when not read (1.199.9). */
	ConfirmedSec int `json:"-"`
}

/* StaleGone is how long a STALE entry may go unconfirmed and still count
 * as a device here (1.199.9). The kernel keeps a STALE entry until its
 * table is full enough to collect -- 128 entries by default, which a home
 * never has -- so a phone that left hours ago stayed "online" and "idle".
 * The prober (cmd/panel-mod-net-linux) asks a STALE device to answer long
 * before this; this is for when it could not be asked. */
const StaleGone = 15 * 60

/* ProbeAfter is how long a STALE entry goes unconfirmed before it is
 * asked to answer (1.199.9). */
const ProbeAfter = 60

// NeedsProbe says whether the device should be asked whether it is still there.
func (n Neighbor) NeedsProbe() bool {
	return n.State == "STALE" && n.LLAddr != "" && n.ConfirmedSec >= ProbeAfter
}

// Present reports whether this entry represents an address the kernel
// currently has a real mapping for, as opposed to one it has given up on.
// FAILED and INCOMPLETE mean an address was asked about and did not answer;
// NOARP entries (broadcast/multicast bookkeeping, not real hosts) are
// excluded outright.
func (n Neighbor) Present() bool {
	switch n.State {
	case "FAILED", "INCOMPLETE", "NOARP":
		return false
	case "STALE":
		// Not heard from in a long while, and not answering: gone.
		return n.LLAddr != "" && (n.ConfirmedSec < 0 || n.ConfirmedSec < StaleGone)
	default:
		return n.LLAddr != ""
	}
}

type neighJSON struct {
	Dst    string   `json:"dst"`
	Dev    string   `json:"dev"`
	LLAddr string   `json:"lladdr"`
	State  []string `json:"state"`
	// Confirmed is there with -s (statistics): seconds since confirmed.
	Confirmed *int `json:"confirmed"`
}

// ParseNeighShow reads the JSON from `ip -j neigh show`.
func ParseNeighShow(out string) ([]Neighbor, error) {
	var raw []neighJSON
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, err
	}
	list := make([]Neighbor, 0, len(raw))
	for _, r := range raw {
		n := Neighbor{Addr: r.Dst, Interface: r.Dev, LLAddr: r.LLAddr, ConfirmedSec: -1}
		if r.Confirmed != nil {
			n.ConfirmedSec = *r.Confirmed
		}
		if len(r.State) > 0 {
			// ip reports state as a list because a transition can carry two
			// (e.g. transitioning states); the first is the current one.
			n.State = r.State[0]
		}
		list = append(list, n)
	}
	return list, nil
}
