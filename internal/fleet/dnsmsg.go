package fleet

import (
	"encoding/binary"
	"errors"
	"net"
	"strings"
)

/* The few DNS messages mDNS needs (RFC 1035, RFC 6762, RFC 6763), written
 * out rather than imported: the panel's one third-party module is SQLite,
 * and this is a question, an answer, and four record types. */

const (
	typeA   = 1
	typePTR = 12
	typeTXT = 16
	typeSRV = 33
	typeANY = 255

	classIN    = 1
	cacheFlush = 0x8000 // on an answer: this is the whole of it
	unicastQ   = 0x8000 // on a question: answer me directly
)

// ServiceType is what a panel announces itself as (decision 25).
const ServiceType = "_panel._tcp.local."

type question struct {
	name  string
	qtype uint16
	qu    bool
}

type record struct {
	name  string
	rtype uint16
	flush bool
	ttl   uint32
	// rdata, decoded:
	target string            // PTR, SRV
	port   uint16            // SRV
	txt    map[string]string // TXT
	ip     net.IP            // A
}

type message struct {
	id        uint16
	response  bool
	questions []question
	answers   []record // answers and additional records together
}

var errShort = errors.New("mdns: message too short")

func putName(b []byte, name string) []byte {
	name = strings.TrimSuffix(name, ".")
	if name != "" {
		for _, l := range strings.Split(name, ".") {
			if len(l) > 63 {
				l = l[:63]
			}
			b = append(b, byte(len(l)))
			b = append(b, l...)
		}
	}
	return append(b, 0)
}

func (m *message) pack() []byte {
	b := make([]byte, 12, 512)
	binary.BigEndian.PutUint16(b[0:2], m.id)
	if m.response {
		b[2] = 0x84 // QR, AA
	}
	binary.BigEndian.PutUint16(b[4:6], uint16(len(m.questions)))
	binary.BigEndian.PutUint16(b[6:8], uint16(len(m.answers)))
	for _, q := range m.questions {
		b = putName(b, q.name)
		cls := uint16(classIN)
		if q.qu {
			cls |= unicastQ
		}
		b = binary.BigEndian.AppendUint16(b, q.qtype)
		b = binary.BigEndian.AppendUint16(b, cls)
	}
	for _, r := range m.answers {
		b = putName(b, r.name)
		b = binary.BigEndian.AppendUint16(b, r.rtype)
		cls := uint16(classIN)
		if r.flush {
			cls |= cacheFlush
		}
		b = binary.BigEndian.AppendUint16(b, cls)
		b = binary.BigEndian.AppendUint32(b, r.ttl)
		var rd []byte
		switch r.rtype {
		case typePTR:
			rd = putName(nil, r.target)
		case typeSRV:
			rd = binary.BigEndian.AppendUint16(rd, 0) // priority
			rd = binary.BigEndian.AppendUint16(rd, 0) // weight
			rd = binary.BigEndian.AppendUint16(rd, r.port)
			rd = putName(rd, r.target)
		case typeTXT:
			keys := sortedKeys(r.txt)
			for _, k := range keys {
				s := k + "=" + r.txt[k]
				if len(s) > 255 {
					s = s[:255]
				}
				rd = append(rd, byte(len(s)))
				rd = append(rd, s...)
			}
			if len(rd) == 0 {
				rd = []byte{0}
			}
		case typeA:
			rd = append(rd, r.ip.To4()...)
		}
		b = binary.BigEndian.AppendUint16(b, uint16(len(rd)))
		b = append(b, rd...)
	}
	return b
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// readName reads a possibly compressed name at off; it returns the name and
// the offset after it in the original position.
func readName(b []byte, off int) (string, int, error) {
	var labels []string
	end := -1
	size := 0
	for jumps := 0; ; {
		if off >= len(b) {
			return "", 0, errShort
		}
		l := int(b[off])
		switch {
		case l == 0:
			off++
			if end < 0 {
				end = off
			}
			return strings.Join(labels, ".") + ".", end, nil
		case l&0xC0 == 0xC0:
			if off+1 >= len(b) {
				return "", 0, errShort
			}
			if end < 0 {
				end = off + 2
			}
			jumps++
			if jumps > 16 {
				return "", 0, errors.New("mdns: a name that points at itself")
			}
			/* Only backwards, to what has been read: a pointer forward, or
			 * at itself, is how one name is made to expand to many. */
			to := int(binary.BigEndian.Uint16(b[off:off+2]) & 0x3FFF)
			if to >= off {
				return "", 0, errors.New("mdns: a name that points forward")
			}
			off = to
		default:
			if off+1+l > len(b) {
				return "", 0, errShort
			}
			// No name is longer than 255 (RFC 1035, 3.1).
			if size += 1 + l; size > 255 {
				return "", 0, errors.New("mdns: a name longer than 255")
			}
			labels = append(labels, string(b[off+1:off+1+l]))
			off += 1 + l
		}
	}
}

func unpack(b []byte) (*message, error) {
	if len(b) < 12 {
		return nil, errShort
	}
	m := &message{id: binary.BigEndian.Uint16(b[0:2]), response: b[2]&0x80 != 0}
	qd := int(binary.BigEndian.Uint16(b[4:6]))
	rr := int(binary.BigEndian.Uint16(b[6:8])) + int(binary.BigEndian.Uint16(b[8:10])) + int(binary.BigEndian.Uint16(b[10:12]))
	if qd > 64 || rr > 256 {
		return nil, errors.New("mdns: too many records")
	}
	off := 12
	for i := 0; i < qd; i++ {
		name, next, err := readName(b, off)
		if err != nil {
			return nil, err
		}
		if next+4 > len(b) {
			return nil, errShort
		}
		cls := binary.BigEndian.Uint16(b[next+2 : next+4])
		m.questions = append(m.questions, question{name: strings.ToLower(name),
			qtype: binary.BigEndian.Uint16(b[next : next+2]), qu: cls&unicastQ != 0})
		off = next + 4
	}
	for i := 0; i < rr; i++ {
		name, next, err := readName(b, off)
		if err != nil {
			return nil, err
		}
		if next+10 > len(b) {
			return nil, errShort
		}
		r := record{name: strings.ToLower(name), rtype: binary.BigEndian.Uint16(b[next : next+2])}
		cls := binary.BigEndian.Uint16(b[next+2 : next+4])
		r.flush = cls&cacheFlush != 0
		r.ttl = binary.BigEndian.Uint32(b[next+4 : next+8])
		rdlen := int(binary.BigEndian.Uint16(b[next+8 : next+10]))
		start := next + 10
		if start+rdlen > len(b) {
			return nil, errShort
		}
		rd := b[start : start+rdlen]
		switch r.rtype {
		case typePTR:
			r.target, _, err = readName(b, start)
		case typeSRV:
			if rdlen >= 6 {
				r.port = binary.BigEndian.Uint16(rd[4:6])
				r.target, _, err = readName(b, start+6)
			}
		case typeTXT:
			r.txt = map[string]string{}
			for p := 0; p < len(rd); {
				l := int(rd[p])
				if p+1+l > len(rd) {
					break
				}
				kv := string(rd[p+1 : p+1+l])
				if k, v, ok := strings.Cut(kv, "="); ok {
					r.txt[strings.ToLower(k)] = v
				}
				p += 1 + l
			}
		case typeA:
			if rdlen == 4 {
				r.ip = net.IP(append([]byte(nil), rd...))
			}
		}
		if err != nil {
			return nil, err
		}
		r.target = strings.ToLower(r.target)
		m.answers = append(m.answers, r)
		off = start + rdlen
	}
	return m, nil
}
