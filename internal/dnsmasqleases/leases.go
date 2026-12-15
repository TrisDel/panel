// Package dnsmasqleases reads dnsmasq's lease file: what dnsmasq has
// actually handed out, as opposed to what it was configured to hand out.
//
// Written as the Linux counterpart to internal/dhcpdleases (removed at
// 0.98.0 with the rest of the OpenBSD tree), which read OpenBSD
// dhcpd's file. Not a shared abstraction over both -- the two formats have
// nothing in common beyond the concept. ISC dhcpd writes a nested,
// brace-delimited log that has to be folded by address with the last entry
// winning; dnsmasq writes one line per *current* lease and rewrites the
// whole file when anything changes. There is no history to fold here, and
// pretending the two are the same shape would make this parser harder than
// the format actually is.
//
// # THE FORMAT
//
// One lease per line, five space-separated fields:
//
//	<expiry> <identifier> <address> <hostname> <client-id>
//
//	1789014445 aa:bb:cc:dd:ee:01 10.99.0.101 laptop-1 01:aa:bb:cc:dd:ee:01
//	1789014445 aa:bb:cc:dd:ee:02 10.99.0.102 * *
//
// An unknown hostname or client-id is a literal "*", not an empty field --
// the line always has five fields.
//
// This was not taken from documentation. It was confirmed against dnsmasq
// 2.91 itself: a file in this shape was written, dnsmasq was started
// against it, and it round-tripped every entry unchanged, which is dnsmasq
// asserting the format is what it reads and writes. Two behaviours were
// established the same way and are relied on below:
//
//   - dnsmasq silently discards leases whose expiry is in the past when it
//     reads the file at startup. A file seeded with past timestamps came
//     back empty.
//   - An IPv6 lease puts a decimal IAID where an IPv4 lease puts a MAC,
//     and a "duid" header line may appear at the top of the file. Both are
//     handled below; neither is guessed at.
//
// # NOTHING IS INFERRED ABOUT REACHABILITY
//
// The same rule internal/dhcpdleases states, for the same reason: a lease
// is a promise about an address, not evidence a machine is switched on. A
// laptop closed for an hour still holds its lease. Presence comes from the
// neighbour table (see linuxnetinfo.Clients); this supplies the name, and
// the two are joined on the hardware address.
package dnsmasqleases

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// Lease is one address dnsmasq has handed out.
type Lease struct {
	Address string `json:"address"`

	// MAC is the hardware address, lowercased. Empty for an IPv6 lease,
	// where dnsmasq writes a numeric IAID in this position instead -- see
	// IAID below. Empty is therefore normal, not a parse failure.
	MAC string `json:"mac,omitempty"`

	// IAID is the DHCPv6 identity association identifier, present instead
	// of MAC on an IPv6 lease. Kept rather than discarded because it is
	// the only identifier such a lease carries, but it does not join to a
	// neighbour table entry the way a MAC does -- an IPv6 device is
	// matched by address, or by its MAC from a separate IPv4 lease.
	IAID string `json:"iaid,omitempty"`

	// Hostname is what the client called itself. Not to be trusted for
	// anything but display -- it is a string the client chose. Empty when
	// dnsmasq wrote "*", meaning the client offered no name.
	Hostname string `json:"hostname,omitempty"`

	// ClientID is the raw client identifier, empty when dnsmasq wrote "*".
	// Carried for completeness; nothing in the panel uses it yet.
	ClientID string `json:"client_id,omitempty"`

	// Ends is when the lease expires. dnsmasq stores this as a Unix
	// timestamp, and it is the only time in the file -- there is no
	// "starts", unlike ISC dhcpd's format.
	Ends time.Time `json:"ends"`
}

// IsV6 reports whether this is an IPv6 lease, by the same test the parser
// used to decide how to read the identifier field.
func (l Lease) IsV6() bool { return strings.Contains(l.Address, ":") }

// Parse reads a dnsmasq lease file.
//
// Malformed lines are skipped rather than failing the whole read: a lease
// file is written by a running daemon and can be read mid-write, and one
// torn line should not blank the whole clients page. A line that cannot be
// understood is simply not a lease this can report.
func Parse(text string) []Lease {
	var out []Lease

	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// The DUID header line dnsmasq writes when it has any IPv6
		// leases. Not a lease; skipped by name rather than by field count,
		// since it happens to have a plausible-looking number of fields.
		if strings.HasPrefix(line, "duid ") {
			continue
		}

		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}

		secs, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}

		l := Lease{
			Address: f[2],
			Ends:    time.Unix(secs, 0).UTC(),
		}

		// Field 1 is a MAC for an IPv4 lease and a decimal IAID for an
		// IPv6 one. Decided by the address family rather than by trying to
		// parse the field itself: an IAID is a bare number and a MAC is
		// colon-separated hex, so they are distinguishable, but the
		// address is the authoritative signal and does not depend on
		// noticing that "123456" could not be a MAC.
		if l.IsV6() {
			l.IAID = f[1]
		} else {
			l.MAC = strings.ToLower(f[1])
		}

		if f[3] != "*" {
			l.Hostname = f[3]
		}
		if f[4] != "*" {
			l.ClientID = f[4]
		}

		out = append(out, l)
	}

	// Stable, useful order: soonest expiry first, address as the
	// tiebreaker so a file with several leases expiring in the same second
	// does not reorder between reads.
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Ends.Equal(out[j].Ends) {
			return out[i].Ends.Before(out[j].Ends)
		}
		return out[i].Address < out[j].Address
	})

	return out
}

// ByMAC indexes leases by hardware address, lowercased, for joining
// against something already keyed that way -- linuxnetinfo.Client, which
// is keyed on the MAC for exactly this reason.
//
// IPv6 leases are absent from the result: they carry an IAID rather than a
// MAC and have nothing to join on. That is a real gap in what a name lookup
// can cover, not an oversight -- a device with only an IPv6 lease cannot be
// named from this source. In practice a dual-stack device also holds an
// IPv4 lease and is named from that one.
//
// When two leases share a MAC -- the same device holding two addresses --
// the one expiring latest wins, on the reasoning that it is the most
// recently renewed and so the most current name the client offered.
func ByMAC(leases []Lease) map[string]Lease {
	byMAC := make(map[string]Lease, len(leases))
	for _, l := range leases {
		if l.MAC == "" {
			continue
		}
		if prev, ok := byMAC[l.MAC]; ok && prev.Ends.After(l.Ends) {
			continue
		}
		byMAC[l.MAC] = l
	}
	return byMAC
}
