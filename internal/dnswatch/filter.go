package dnswatch

/* Filter is the classic BPF program the socket runs in the kernel, so the
 * module wakes for DNS answers and nothing else: on a router every
 * forwarded packet passes the same hook, and copying each one up to read
 * a handful would cost the machine its job. On a SOCK_DGRAM packet socket
 * the program sees the packet from its IP header; the ancillary load at
 * 0xfffff000 (SKF_AD_OFF + SKF_AD_PROTOCOL) is its ethertype.
 *
 *	IPv4: UDP, not a later fragment, source port 53
 *	IPv6: UDP straight after the fixed header, source port 53
 *
 * Everything else is dropped (returns 0). An IPv6 answer behind extension
 * headers is missed, which DNS answers in practice never have. */

// Insn is one classic BPF instruction, as the kernel takes it.
type Insn struct {
	Code uint16
	Jt   uint8
	Jf   uint8
	K    uint32
}

const (
	bpfLD   = 0x00
	bpfLDX  = 0x01
	bpfJMP  = 0x05
	bpfRET  = 0x06
	bpfH    = 0x08
	bpfB    = 0x10
	bpfABS  = 0x20
	bpfIND  = 0x40
	bpfMSH  = 0xa0
	bpfJEQ  = 0x10
	bpfJSET = 0x40
	bpfK    = 0x00

	skfProtocol = 0xfffff000
)

// Filter: see the note above. Jumps are counted from the next instruction.
var Filter = []Insn{
	/* 0 */ {bpfLD | bpfH | bpfABS, 0, 0, skfProtocol},
	/* 1 */ {bpfJMP | bpfJEQ | bpfK, 0, 7, 0x0800}, // IPv4, else 9
	/* 2 */ {bpfLD | bpfB | bpfABS, 0, 0, 9}, // protocol
	/* 3 */ {bpfJMP | bpfJEQ | bpfK, 0, 11, 17}, // UDP, else drop
	/* 4 */ {bpfLD | bpfH | bpfABS, 0, 0, 6}, // flags and fragment offset
	/* 5 */ {bpfJMP | bpfJSET | bpfK, 9, 0, 0x1fff}, // a later fragment: drop
	/* 6 */ {bpfLDX | bpfB | bpfMSH, 0, 0, 0}, // X = header length
	/* 7 */ {bpfLD | bpfH | bpfIND, 0, 0, 0}, // source port
	/* 8 */ {bpfJMP | bpfJEQ | bpfK, 5, 6, 53}, // 53: keep, else drop
	/* 9 */ {bpfJMP | bpfJEQ | bpfK, 0, 5, 0x86dd}, // IPv6, else drop
	/* 10 */ {bpfLD | bpfB | bpfABS, 0, 0, 6}, // next header
	/* 11 */ {bpfJMP | bpfJEQ | bpfK, 0, 3, 17}, // UDP, else drop
	/* 12 */ {bpfLD | bpfH | bpfABS, 0, 0, 40}, // source port
	/* 13 */ {bpfJMP | bpfJEQ | bpfK, 0, 1, 53}, // 53: keep, else drop
	/* 14 */ {bpfRET | bpfK, 0, 0, 65535},
	/* 15 */ {bpfRET | bpfK, 0, 0, 0},
}
