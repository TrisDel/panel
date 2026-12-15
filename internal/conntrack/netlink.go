package conntrack

import (
	"encoding/binary"
	"net"
	"net/netip"
)

/* The table over netlink (1.119.1).
 *
 * /proc/net/nf_conntrack is the kernel's old way of listing connections:
 * CONFIG_NF_CONNTRACK_PROCFS, marked obsolete, and off in newer kernels'
 * configurations (the operator's note of 2 October). What conntrack-tools itself uses is ctnetlink: a dump of
 * the table over a netlink socket, which every kernel that tracks
 * connections and lets the panel hear their events has (nf_conntrack_netlink,
 * which the Connections card's live updates already use). So the panel asks
 * that, with no tool to install, and reads /proc only where netlink is
 * refused.
 *
 * A dumped connection is a netlink message: a 4-byte nfgenmsg, then
 * attributes. Its source is in CTA_TUPLE_ORIG > CTA_TUPLE_IP > CTA_IP_V4_SRC
 * (or _V6_SRC): the connection as it was opened. CTA_TUPLE_REPLY holds the
 * same addresses swapped -- the trap ParseHosts's note describes, the same
 * here: only ORIG counts. */

const (
	ctaTupleOrig = 1
	ctaTupleIP   = 1
	ctaIPv4Src   = 1
	ctaIPv6Src   = 3
	nlaTypeMask  = 0x3fff // without NLA_F_NESTED and NLA_F_NET_BYTEORDER
)

// attrs walks a run of netlink attributes, calling fn with each one's type and payload.
func attrs(b []byte, fn func(typ uint16, val []byte)) {
	for len(b) >= 4 {
		l := int(binary.NativeEndian.Uint16(b[0:2]))
		if l < 4 || l > len(b) {
			return
		}
		fn(binary.NativeEndian.Uint16(b[2:4])&nlaTypeMask, b[4:l])
		next := (l + 3) &^ 3
		if next > len(b) {
			return
		}
		b = b[next:]
	}
}

// child is the payload of the first attribute of type typ, or nil.
func child(b []byte, typ uint16) []byte {
	var out []byte
	attrs(b, func(t uint16, v []byte) {
		if out == nil && t == typ {
			out = v
		}
	})
	return out
}

/* sourceOf is the address that opened one dumped connection: data is the
 * message after its netlink header (nfgenmsg first). "" when it has none
 * the panel reads (a protocol without addresses, or a malformed message). */
func sourceOf(data []byte) string {
	if len(data) < 4 {
		return ""
	}
	ip := child(child(data[4:], ctaTupleOrig), ctaTupleIP)
	if ip == nil {
		return ""
	}
	if v := child(ip, ctaIPv4Src); len(v) == 4 {
		return net.IP(v).String()
	}
	if v := child(ip, ctaIPv6Src); len(v) == 16 {
		return net.IP(v).String()
	}
	return ""
}

/* sourceAddrOf is sourceOf as an address, with no string made (1.188.0):
 * the pulse counts every connection's source every ten seconds, and a
 * string each was a table's worth of garbage each time. Unmapped, so an
 * IPv4 address carried in an IPv6 one reads as net.IP would print it. */
func sourceAddrOf(data []byte) (netip.Addr, bool) {
	if len(data) < 4 {
		return netip.Addr{}, false
	}
	ip := child(child(data[4:], ctaTupleOrig), ctaTupleIP)
	if ip == nil {
		return netip.Addr{}, false
	}
	if v := child(ip, ctaIPv4Src); len(v) == 4 {
		return netip.AddrFrom4([4]byte(v)), true
	}
	if v := child(ip, ctaIPv6Src); len(v) == 16 {
		return netip.AddrFrom16([16]byte(v)).Unmap(), true
	}
	return netip.Addr{}, false
}

// countSources counts connections per source, as ParseHosts does for /proc's lines.
func countSources(srcs []string, lanPrefixes []string) []Host {
	byAddr := map[string]int{}
	for _, a := range srcs {
		if a == "" || (len(lanPrefixes) > 0 && !hasAnyPrefix(a, lanPrefixes)) {
			continue
		}
		byAddr[a]++
	}
	return sorted(byAddr)
}
