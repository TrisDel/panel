package conntrack

/* Flows: every tracked connection, whole (1.156.0; design/appliances.md,
 * decisions 265-268).
 *
 * Hosts counts who opened connections; the Network page's "what is
 * happening" needs each one: both ends and their ports, which way it was
 * opened, how much it has carried each way, and since when. All of it is
 * in the same dump, in attributes Hosts never read:
 *
 *	CTA_TUPLE_ORIG / CTA_TUPLE_REPLY   the two directions, each
 *	    CTA_TUPLE_IP     src, dst (v4 or v6)
 *	    CTA_TUPLE_PROTO  protocol number, source and destination port
 *	CTA_STATUS        flags: seen a reply, assured, NATted
 *	CTA_PROTOINFO     TCP's state
 *	CTA_COUNTERS_*    packets and bytes, each direction -- only while
 *	                  net.netfilter.nf_conntrack_acct is 1 (decision 267)
 *	CTA_ID            the kernel's id for it, stable for its life
 *	CTA_TIMESTAMP     when it started -- only while
 *	                  net.netfilter.nf_conntrack_timestamp is 1
 *
 * Numbers in these attributes are big-endian (network order), unlike
 * the netlink headers around them.
 *
 * The reply tuple is how NAT shows: a device's connection out through
 * the router is src=device dst=far in ORIG and src=far dst=router's own
 * address in REPLY; a port forward in is src=far dst=router in ORIG and
 * src=device in REPLY. Flow keeps both; the caller decides which end is
 * the house's. */

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Flow is one tracked connection.
type Flow struct {
	ID    uint32 `json:"id,omitempty"`
	Proto string `json:"proto"` // "tcp", "udp", "icmp", or the number
	// The connection as it was opened.
	Src   string `json:"src"`
	Dst   string `json:"dst"`
	SPort uint16 `json:"sport,omitempty"`
	DPort uint16 `json:"dport,omitempty"`
	// The reply's direction, as the kernel expects it (NAT shows here).
	RSrc   string `json:"rsrc"`
	RDst   string `json:"rdst"`
	RSPort uint16 `json:"rsport,omitempty"`
	RDPort uint16 `json:"rdport,omitempty"`
	// TCP's state ("ESTABLISHED"), empty for other protocols.
	State string `json:"state,omitempty"`
	// Replied: the far end has answered. Assured: it is an established flow.
	Replied bool `json:"replied"`
	Assured bool `json:"assured"`
	// Bytes and packets each way, when the kernel counts them; Counted says it does.
	BytesOrig    uint64 `json:"bytes_orig"`
	BytesReply   uint64 `json:"bytes_reply"`
	PacketsOrig  uint64 `json:"packets_orig"`
	PacketsReply uint64 `json:"packets_reply"`
	Counted      bool   `json:"counted"`
	// Start is when it began, Unix seconds; 0 when the kernel does not say.
	Start int64 `json:"start,omitempty"`
}

const (
	ctaTupleReply    = 2
	ctaStatus        = 3
	ctaProtoinfo     = 4
	ctaCountersOrig  = 9
	ctaCountersReply = 10
	ctaID            = 12
	ctaTimestamp     = 20

	ctaTupleProto = 2
	ctaIPv4Dst    = 2
	ctaIPv6Dst    = 4

	ctaProtoNum     = 1
	ctaProtoSrcPort = 2
	ctaProtoDstPort = 3

	ctaCountersPackets   = 1
	ctaCountersBytes     = 2
	ctaCounters32Packets = 3
	ctaCounters32Bytes   = 4

	ctaTimestampStart = 1

	ctaProtoinfoTCP      = 1
	ctaProtoinfoTCPState = 1

	ipsSeenReply = 1 << 1
	ipsAssured   = 1 << 2
)

var tcpStates = []string{"NONE", "SYN_SENT", "SYN_RECV", "ESTABLISHED", "FIN_WAIT",
	"CLOSE_WAIT", "LAST_ACK", "TIME_WAIT", "CLOSE", "SYN_SENT2"}

// ProtoName is a protocol number as conntrack's own tools say it.
func ProtoName(n uint8) string {
	switch n {
	case 6:
		return "tcp"
	case 17:
		return "udp"
	case 1:
		return "icmp"
	case 58:
		return "icmpv6"
	case 132:
		return "sctp"
	case 136:
		return "udplite"
	case 47:
		return "gre"
	}
	return strconv.Itoa(int(n))
}

// tupleOf reads one direction: addresses, protocol, ports.
func tupleOf(b []byte) (src, dst string, proto uint8, sport, dport uint16, ok bool) {
	ip := child(b, ctaTupleIP)
	if v := child(ip, ctaIPv4Src); len(v) == 4 {
		src = net.IP(v).String()
	} else if v := child(ip, ctaIPv6Src); len(v) == 16 {
		src = net.IP(v).String()
	}
	if v := child(ip, ctaIPv4Dst); len(v) == 4 {
		dst = net.IP(v).String()
	} else if v := child(ip, ctaIPv6Dst); len(v) == 16 {
		dst = net.IP(v).String()
	}
	p := child(b, ctaTupleProto)
	if v := child(p, ctaProtoNum); len(v) == 1 {
		proto = v[0]
	}
	if v := child(p, ctaProtoSrcPort); len(v) == 2 {
		sport = binary.BigEndian.Uint16(v)
	}
	if v := child(p, ctaProtoDstPort); len(v) == 2 {
		dport = binary.BigEndian.Uint16(v)
	}
	return src, dst, proto, sport, dport, src != "" && dst != ""
}

// counters is a direction's packets and bytes, in either width the kernel sends.
func counters(b []byte) (packets, bytes uint64, ok bool) {
	if b == nil {
		return 0, 0, false
	}
	num := func(v []byte) uint64 {
		switch len(v) {
		case 8:
			return binary.BigEndian.Uint64(v)
		case 4:
			return uint64(binary.BigEndian.Uint32(v))
		}
		return 0
	}
	if v := child(b, ctaCountersPackets); v != nil {
		packets = num(v)
	} else {
		packets = num(child(b, ctaCounters32Packets))
	}
	if v := child(b, ctaCountersBytes); v != nil {
		bytes = num(v)
	} else {
		bytes = num(child(b, ctaCounters32Bytes))
	}
	return packets, bytes, true
}

/* flowOf is one dumped connection (data: nfgenmsg first); false for a
 * message the panel cannot read as one. */
func flowOf(data []byte) (Flow, bool) {
	if len(data) < 4 {
		return Flow{}, false
	}
	b := data[4:]
	var f Flow
	src, dst, proto, sp, dp, ok := tupleOf(child(b, ctaTupleOrig))
	if !ok {
		return Flow{}, false
	}
	f.Src, f.Dst, f.Proto, f.SPort, f.DPort = src, dst, ProtoName(proto), sp, dp
	if rs, rd, _, rsp, rdp, ok := tupleOf(child(b, ctaTupleReply)); ok {
		f.RSrc, f.RDst, f.RSPort, f.RDPort = rs, rd, rsp, rdp
	}
	if v := child(b, ctaStatus); len(v) == 4 {
		st := binary.BigEndian.Uint32(v)
		f.Replied, f.Assured = st&ipsSeenReply != 0, st&ipsAssured != 0
	}
	if v := child(child(child(b, ctaProtoinfo), ctaProtoinfoTCP), ctaProtoinfoTCPState); len(v) == 1 && int(v[0]) < len(tcpStates) {
		f.State = tcpStates[v[0]]
	}
	if p, by, ok := counters(child(b, ctaCountersOrig)); ok {
		f.PacketsOrig, f.BytesOrig, f.Counted = p, by, true
	}
	if p, by, ok := counters(child(b, ctaCountersReply)); ok {
		f.PacketsReply, f.BytesReply = p, by
	}
	if v := child(b, ctaID); len(v) == 4 {
		f.ID = binary.BigEndian.Uint32(v)
	}
	if v := child(child(b, ctaTimestamp), ctaTimestampStart); len(v) == 8 {
		if ns := binary.BigEndian.Uint64(v); ns > 0 {
			f.Start = int64(ns / uint64(time.Second))
		}
	}
	return f, true
}

/* ParseFlowsProc reads /proc/net/nf_conntrack's lines, where netlink is
 * refused: the same facts, as key=value fields, the original direction's
 * first (see ParseHosts on the field that appears twice). delta-time is
 * the seconds since it began, there while timestamps are on. */
func ParseFlowsProc(table string, now time.Time) []Flow {
	var out []Flow
	sc := bufio.NewScanner(strings.NewReader(table))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 6 {
			continue
		}
		var f Flow
		f.Proto = fields[2]
		if n, err := strconv.Atoi(fields[3]); err == nil {
			f.Proto = ProtoName(uint8(n))
		}
		seen := map[string]int{}
		for _, fl := range fields[4:] {
			switch fl {
			case "[ASSURED]":
				f.Assured = true
				continue
			case "[UNREPLIED]":
				continue
			}
			for _, st := range tcpStates {
				if fl == st {
					f.State = st
				}
			}
			k, v, ok := strings.Cut(fl, "=")
			if !ok {
				continue
			}
			n := seen[k]
			seen[k]++
			u, _ := strconv.ParseUint(v, 10, 64)
			switch {
			case k == "src" && n == 0:
				f.Src = v
			case k == "dst" && n == 0:
				f.Dst = v
			case k == "sport" && n == 0:
				f.SPort = uint16(u)
			case k == "dport" && n == 0:
				f.DPort = uint16(u)
			case k == "packets" && n == 0:
				f.PacketsOrig, f.Counted = u, true
			case k == "bytes" && n == 0:
				f.BytesOrig, f.Counted = u, true
			case k == "src":
				f.RSrc = v
			case k == "dst":
				f.RDst = v
			case k == "sport":
				f.RSPort = uint16(u)
			case k == "dport":
				f.RDPort = uint16(u)
			case k == "packets":
				f.PacketsReply = u
			case k == "bytes":
				f.BytesReply = u
			case k == "delta-time":
				f.Start = now.Unix() - int64(u)
			}
		}
		if f.Src == "" || f.Dst == "" {
			continue
		}
		f.Replied = !strings.Contains(sc.Text(), "[UNREPLIED]")
		out = append(out, f)
	}
	return out
}

// dumpFlows is a var so a test can have netlink refuse.
var dumpFlows = dumpFlowsTable

// ReadFlows is every tracked connection: over netlink, or /proc where that is refused.
func ReadFlows() ([]Flow, error) {
	flows, nlErr := dumpFlows()
	if nlErr == nil {
		return flows, nil
	}
	b, err := os.ReadFile(tablePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w; netlink said: %v", ErrNoTable, nlErr)
		}
		return nil, err
	}
	return ParseFlowsProc(string(b), time.Now()), nil
}

/* The two switches the figures need (decision 267): the kernel counts a
 * connection's bytes only while nf_conntrack_acct is 1, and stamps its
 * start only while nf_conntrack_timestamp is 1. Both are off by default;
 * a connection opened before they were switched on has neither. Vars so
 * a test writes somewhere of its own. */
var (
	acctPath      = "/proc/sys/net/netfilter/nf_conntrack_acct"
	timestampPath = "/proc/sys/net/netfilter/nf_conntrack_timestamp"
)

// Accounting says whether the kernel counts bytes and stamps starts now.
func Accounting() (bytes, starts bool) {
	on := func(p string) bool {
		b, err := os.ReadFile(p)
		return err == nil && strings.TrimSpace(string(b)) == "1"
	}
	return on(acctPath), on(timestampPath)
}

/* EnsureAccounting switches both on, where they are off: what it could not
 * switch is the error. Writing needs CAP_NET_ADMIN, which the net module
 * keeps for itself, and the two paths in its sandbox. */
func EnsureAccounting() error {
	var failed []string
	for _, p := range []string{acctPath, timestampPath} {
		b, err := os.ReadFile(p)
		if err == nil && strings.TrimSpace(string(b)) == "1" {
			continue
		}
		if err := os.WriteFile(p, []byte("1\n"), 0o644); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", p, err))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("connection accounting could not be switched on: %s", strings.Join(failed, "; "))
	}
	return nil
}
