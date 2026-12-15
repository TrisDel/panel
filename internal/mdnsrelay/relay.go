/* Package mdnsrelay is the casting relay (1.198.1; design/appliances.md,
 * decision 395): a phone at home finds the TV on the Isolated network, and
 * the TV learns nothing of the home.
 *
 * One way, in both directions:
 *
 *   - a home device's question (QR=0) is asked again on the Isolated
 *     network by the router -- the question only: no known answers, no
 *     authority, no additional records (which would say what the home
 *     has), id 0, and "answer me by unicast" cleared, so the answer comes
 *     back to the group, where the relay hears it;
 *   - an isolated device's answer (QR=1) is repeated to the home;
 *   - nothing else: not an isolated device's question (it is not to learn
 *     what the home has), not the home's answers.
 *
 * The packets are mDNS's own (RFC 6762); only what is needed to cut a
 * question down is read of them. */
package mdnsrelay

import "errors"

// Way is which way a packet goes.
type Way int

const (
	// Drop: not relayed.
	Drop Way = iota
	// ToIsolated: a home question, asked again on the Isolated network.
	ToIsolated
	// ToHome: an isolated device's answer, repeated at home.
	ToHome
)

// MaxPacket is the largest packet relayed: mDNS's own limit on Ethernet.
const MaxPacket = 9000

/* Relay is what becomes of a packet that came in from home (fromHome) or
 * from the Isolated network: the packet to send, and which way, or Drop. */
func Relay(pkt []byte, fromHome bool) ([]byte, Way) {
	if len(pkt) < 12 || len(pkt) > MaxPacket {
		return nil, Drop
	}
	response := pkt[2]&0x80 != 0
	opcode := (pkt[2] >> 3) & 0x0f
	if opcode != 0 {
		return nil, Drop
	}
	switch {
	case fromHome && !response:
		q, err := Question(pkt)
		if err != nil {
			return nil, Drop
		}
		return q, ToIsolated
	case !fromHome && response:
		if u16(pkt[6:])+u16(pkt[8:])+u16(pkt[10:]) == 0 {
			return nil, Drop // nothing in it
		}
		return append([]byte(nil), pkt...), ToHome
	}
	return nil, Drop
}

var errShape = errors.New("not an mDNS question")

/* Question is a query cut down to its questions: a new header (id 0, no
 * flags, only the question count), the questions as they were -- their
 * compression points only backwards, within them -- with each one's
 * unicast-response bit cleared. */
func Question(pkt []byte) ([]byte, error) {
	if len(pkt) < 12 {
		return nil, errShape
	}
	qd := u16(pkt[4:])
	if qd == 0 || qd > 64 {
		return nil, errShape
	}
	off := 12
	ends := make([]int, 0, qd)
	for i := 0; i < qd; i++ {
		next, err := skipName(pkt, off)
		if err != nil {
			return nil, err
		}
		if next+4 > len(pkt) {
			return nil, errShape
		}
		ends = append(ends, next)
		off = next + 4
	}
	out := make([]byte, off)
	copy(out, pkt[:off])
	out[0], out[1], out[2], out[3] = 0, 0, 0, 0
	for i := 6; i < 12; i++ {
		out[i] = 0
	}
	for _, e := range ends {
		out[e+2] &^= 0x80 // QU: the class's top bit
	}
	return out, nil
}

/* skipName is where the name at off ends. A pointer ends it, and must
 * point backwards, into what is kept. */
func skipName(pkt []byte, off int) (int, error) {
	for n := 0; n < 128; n++ {
		if off >= len(pkt) {
			return 0, errShape
		}
		l := int(pkt[off])
		switch {
		case l == 0:
			return off + 1, nil
		case l&0xc0 == 0xc0:
			if off+1 >= len(pkt) {
				return 0, errShape
			}
			to := (l&0x3f)<<8 | int(pkt[off+1])
			if to < 12 || to >= off {
				return 0, errShape
			}
			return off + 2, nil
		case l&0xc0 != 0:
			return 0, errShape
		default:
			off += 1 + l
		}
	}
	return 0, errShape
}

func u16(b []byte) int { return int(b[0])<<8 | int(b[1]) }
