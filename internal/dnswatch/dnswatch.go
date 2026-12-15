/* Package dnswatch keeps the names behind addresses, from the answers the
 * panel's own DNS sends to the devices it serves (1.156.0; design/
 * appliances.md, decision 265, the operator's choice: "listen to DNS
 * answers").
 *
 * A connection is an address -- 142.250.74.110 -- and what it is for is
 * in the name a device looked up to reach it, www.youtube.com. Every
 * device here asks dnsmasq, so every answer passes this machine: a UDP
 * packet from port 53, carrying the question and the addresses. The net
 * module reads those packets (an AF_PACKET socket with a filter that lets
 * nothing else through, listen_linux.go) and keeps address -> name.
 *
 * Kept no longer than it is useful -- a list of which names this house
 * looked up is a diary: bounded (Most), the oldest dropped, and an entry
 * not seen again for a day forgotten. Until 1.226.0 it was in memory only,
 * gone whenever the module restarted, so every connection open across an
 * update said "Name asked: none". From 1.226.0 it is also saved, to the
 * module's own directory, readable by the net module's account alone
 * (Save, Load); what is past Forget is never written and never read back.
 * The operator, 5 December 2026, asked whether panel should save the names
 * it saw for 24 hours so a restart does not forget them: "1. Yes".
 *
 * Nothing in the DNS path depends on this: it reads copies of packets
 * already sent. If it stops, names stop; DNS does not. */
package dnswatch

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// Most is how many addresses are kept.
	Most = 20000
	// Forget is how long an address keeps its name without being seen again.
	Forget = 24 * time.Hour
)

type entry struct {
	name string
	seen time.Time
}

// Names is address -> the name last asked for it.
type Names struct {
	mu   sync.Mutex
	m    map[netip.Addr]entry
	most int
}

// New is an empty Names that keeps at most most addresses.
func New(most int) *Names {
	if most <= 0 {
		most = Most
	}
	return &Names{m: map[netip.Addr]entry{}, most: most}
}

// Add records name for each address, as of now.
func (n *Names) Add(name string, addrs []netip.Addr, now time.Time) {
	if name == "" || len(addrs) == 0 {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, a := range addrs {
		n.m[a.Unmap()] = entry{name: name, seen: now}
	}
	if len(n.m) > n.most {
		n.trim(now)
	}
}

/* trim forgets what is past Forget, then the oldest until there is room
 * for a tenth more: trimming one at a time would sort the map on every
 * answer once it is full. */
func (n *Names) trim(now time.Time) {
	for a, e := range n.m {
		if now.Sub(e.seen) > Forget {
			delete(n.m, a)
		}
	}
	if len(n.m) <= n.most {
		return
	}
	type ae struct {
		a netip.Addr
		t time.Time
	}
	all := make([]ae, 0, len(n.m))
	for a, e := range n.m {
		all = append(all, ae{a, e.seen})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
	drop := len(all) - n.most + n.most/10
	for i := 0; i < drop && i < len(all); i++ {
		delete(n.m, all[i].a)
	}
}

// Lookup is the name for addr, if one was asked within Forget.
func (n *Names) Lookup(addr netip.Addr, now time.Time) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	e, ok := n.m[addr.Unmap()]
	if !ok || now.Sub(e.seen) > Forget {
		return "", false
	}
	return e.name, true
}

/* AddrsOf is every address name was asked for within Forget (1.157.0):
 * a far end blocked by name is each of them. Sorted, so the same answer
 * reads the same. */
func (n *Names) AddrsOf(name string, now time.Time) []netip.Addr {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []netip.Addr
	for a, e := range n.m {
		if e.name == name && now.Sub(e.seen) <= Forget {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Less(out[j]) })
	return out
}

// Len is how many addresses have a name.
func (n *Names) Len() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.m)
}

/* Answer reads a DNS response: the name asked (lower case, no final dot)
 * and every A and AAAA address in its answers -- the end of a CNAME chain
 * included, which is what a device connects to, named by what it asked.
 * false for anything that is not a successful response. */
func Answer(msg []byte) (name string, addrs []netip.Addr, ok bool) {
	if len(msg) < 12 {
		return "", nil, false
	}
	flags := binary.BigEndian.Uint16(msg[2:4])
	if flags&0x8000 == 0 || flags&0x000f != 0 { // a question, or an error
		return "", nil, false
	}
	qd := int(binary.BigEndian.Uint16(msg[4:6]))
	an := int(binary.BigEndian.Uint16(msg[6:8]))
	if qd < 1 {
		return "", nil, false
	}
	off := 12
	q, next, ok := readName(msg, off)
	if !ok || next+4 > len(msg) {
		return "", nil, false
	}
	off = next + 4
	for i := 1; i < qd; i++ { // a second question is unheard of; stepped over
		_, next, ok := readName(msg, off)
		if !ok || next+4 > len(msg) {
			return "", nil, false
		}
		off = next + 4
	}
	for i := 0; i < an; i++ {
		_, next, ok := readName(msg, off)
		if !ok || next+10 > len(msg) {
			break
		}
		typ := binary.BigEndian.Uint16(msg[next : next+2])
		class := binary.BigEndian.Uint16(msg[next+2 : next+4])
		rdlen := int(binary.BigEndian.Uint16(msg[next+8 : next+10]))
		data := next + 10
		if data+rdlen > len(msg) {
			break
		}
		if class == 1 {
			switch {
			case typ == 1 && rdlen == 4:
				addrs = append(addrs, netip.AddrFrom4([4]byte(msg[data:data+4])))
			case typ == 28 && rdlen == 16:
				addrs = append(addrs, netip.AddrFrom16([16]byte(msg[data:data+16])))
			}
		}
		off = data + rdlen
	}
	if q == "" || len(addrs) == 0 {
		return "", nil, false
	}
	return q, addrs, true
}

/* readName reads a name at off, following compression pointers (at most
 * a few dozen, so a loop of pointers ends): the name, and where the field
 * after the name begins. */
func readName(msg []byte, off int) (string, int, bool) {
	var labels []string
	end := -1
	for hops := 0; hops < 32; hops++ {
		if off >= len(msg) {
			return "", 0, false
		}
		l := int(msg[off])
		switch {
		case l == 0:
			if end < 0 {
				end = off + 1
			}
			return strings.ToLower(strings.Join(labels, ".")), end, true
		case l&0xc0 == 0xc0:
			if off+1 >= len(msg) {
				return "", 0, false
			}
			if end < 0 {
				end = off + 2
			}
			off = int(binary.BigEndian.Uint16(msg[off:off+2]) & 0x3fff)
		case l&0xc0 != 0:
			return "", 0, false
		default:
			if off+1+l > len(msg) {
				return "", 0, false
			}
			labels = append(labels, string(msg[off+1:off+1+l]))
			off += 1 + l
		}
	}
	return "", 0, false
}

/* Payload is the UDP payload of an IP packet from port 53 (v6 says which
 * IP): what the socket's filter passed, checked again here, since a
 * filter is the kernel's and this is the code that trusts it. dst is the
 * device the answer went to. */
func Payload(pkt []byte, v6 bool) (dns []byte, dst netip.Addr, ok bool) {
	var udp []byte
	if !v6 {
		if len(pkt) < 20 || pkt[0]>>4 != 4 || pkt[9] != 17 {
			return nil, netip.Addr{}, false
		}
		ihl := int(pkt[0]&0x0f) * 4
		if ihl < 20 || len(pkt) < ihl+8 || binary.BigEndian.Uint16(pkt[6:8])&0x1fff != 0 {
			return nil, netip.Addr{}, false
		}
		dst = netip.AddrFrom4([4]byte(pkt[16:20]))
		udp = pkt[ihl:]
	} else {
		if len(pkt) < 48 || pkt[0]>>4 != 6 || pkt[6] != 17 {
			return nil, netip.Addr{}, false
		}
		dst = netip.AddrFrom16([16]byte(pkt[24:40]))
		udp = pkt[40:]
	}
	if binary.BigEndian.Uint16(udp[0:2]) != 53 {
		return nil, netip.Addr{}, false
	}
	l := int(binary.BigEndian.Uint16(udp[4:6]))
	if l < 8 || l > len(udp) {
		l = len(udp)
	}
	return udp[8:l], dst, true
}

// saved is one address's name as written to disk.
type saved struct {
	Addr string `json:"a"`
	Name string `json:"n"`
	Seen int64  `json:"t"`
}

/* Save writes what is still within Forget to path, readable by this
 * account alone, through a file beside it renamed into place: a crash
 * mid-write leaves the old file, never half of one. */
func (n *Names) Save(path string, now time.Time) error {
	n.mu.Lock()
	out := make([]saved, 0, len(n.m))
	for a, e := range n.m {
		if now.Sub(e.seen) <= Forget {
			out = append(out, saved{a.String(), e.name, e.seen.Unix()})
		}
	}
	n.mu.Unlock()
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".names-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

/* Load reads back what Save wrote, keeping what is still within Forget
 * and not newer than what is already known. A missing file is nothing to
 * read; a damaged one is said, and nothing of it is kept. */
func (n *Names) Load(path string, now time.Time) (int, error) {
	body, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var in []saved
	if err := json.Unmarshal(body, &in); err != nil {
		return 0, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	kept := 0
	for _, e := range in {
		a, err := netip.ParseAddr(e.Addr)
		seen := time.Unix(e.Seen, 0)
		if err != nil || e.Name == "" || now.Sub(seen) > Forget || seen.After(now.Add(time.Minute)) {
			continue
		}
		if have, ok := n.m[a.Unmap()]; ok && !have.seen.Before(seen) {
			continue
		}
		n.m[a.Unmap()] = entry{name: e.Name, seen: seen}
		kept++
	}
	if len(n.m) > n.most {
		n.trim(now)
	}
	return kept, nil
}
