package dnswatch

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// response builds a DNS answer: www.youtube.com, a CNAME to
// youtube-ui.l.google.com (compressed against the question), and two A
// records and an AAAA under that.
func response(rcode uint16) []byte {
	b := []byte{0x12, 0x34, 0x81, 0x80 | byte(rcode), 0, 1, 0, 5, 0, 0, 0, 0}
	name := func(labels ...string) []byte {
		var out []byte
		for _, l := range labels {
			out = append(out, byte(len(l)))
			out = append(out, l...)
		}
		return append(out, 0)
	}
	b = append(b, name("www", "YouTube", "com")...)
	b = append(b, 0, 1, 0, 1)
	rr := func(owner []byte, typ uint16, data []byte) []byte {
		out := append([]byte{}, owner...)
		h := make([]byte, 10)
		class := uint16(1)
		if typ == 0x8001 { // a record of another class (CHAOS), to be stepped over
			typ, class = 1, 3
		}
		binary.BigEndian.PutUint16(h[0:2], typ)
		binary.BigEndian.PutUint16(h[2:4], class)
		binary.BigEndian.PutUint32(h[4:8], 300)
		binary.BigEndian.PutUint16(h[8:10], uint16(len(data)))
		return append(append(out, h...), data...)
	}
	ptrQ := []byte{0xc0, 12}
	cname := name("youtube-ui", "l", "google", "com")
	cnameAt := len(b) + 12 // owner (2) + header (10), then the target
	b = append(b, rr(ptrQ, 5, cname)...)
	ptrC := []byte{0xc0 | byte(cnameAt>>8), byte(cnameAt)}
	b = append(b, rr(ptrC, 1, []byte{142, 250, 74, 110})...)
	b = append(b, rr(ptrC, 1, []byte{142, 250, 74, 142})...)
	b = append(b, rr(ptrC, 28, net.ParseIP("2a00:1450:4001:82a::200e").To16())...)
	b = append(b, rr(ptrC, 0x8001, []byte{10, 9, 9, 9})...)
	return b
}

func TestAnAnswerNamesItsAddressesByTheQuestion(t *testing.T) {
	name, addrs, ok := Answer(response(0))
	if !ok || name != "www.youtube.com" {
		t.Fatalf("%q %v %v", name, addrs, ok)
	}
	want := []string{"142.250.74.110", "142.250.74.142", "2a00:1450:4001:82a::200e"}
	if len(addrs) != len(want) {
		t.Fatalf("addresses: %v", addrs)
	}
	for i, a := range addrs {
		if a.String() != want[i] {
			t.Errorf("%d: %s", i, a)
		}
	}
	// An error, a question, cut short, a pointer loop: no answer.
	if _, _, ok := Answer(response(3)); ok {
		t.Error("NXDOMAIN read as an answer")
	}
	q := response(0)
	q[2] &^= 0x80
	if _, _, ok := Answer(q); ok {
		t.Error("a question read as an answer")
	}
	full := response(0)
	for n := 0; n < len(full)-17; n++ {
		Answer(full[:n]) // never panics
	}
	if _, _, ok := Answer(full[:30]); ok {
		t.Error("a cut message read")
	}
	loop := []byte{0, 0, 0x81, 0x80, 0, 1, 0, 1, 0, 0, 0, 0, 0xc0, 12, 0, 1, 0, 1}
	if _, _, ok := Answer(loop); ok {
		t.Error("a pointer to itself read")
	}
}

func v4Packet(sport uint16, proto byte, frag uint16, payload []byte, options int) []byte {
	ihl := 20 + options
	p := make([]byte, ihl+8+len(payload))
	p[0] = 0x40 | byte(ihl/4)
	binary.BigEndian.PutUint16(p[6:8], frag)
	p[9] = proto
	copy(p[12:16], []byte{192, 168, 50, 1})
	copy(p[16:20], []byte{192, 168, 50, 23})
	binary.BigEndian.PutUint16(p[ihl:ihl+2], sport)
	binary.BigEndian.PutUint16(p[ihl+2:ihl+4], 50000)
	binary.BigEndian.PutUint16(p[ihl+4:ihl+6], uint16(8+len(payload)))
	copy(p[ihl+8:], payload)
	return p
}

func v6Packet(sport uint16, next byte, payload []byte) []byte {
	p := make([]byte, 48+len(payload))
	p[0] = 0x60
	p[6] = next
	copy(p[8:24], net.ParseIP("fd00::1").To16())
	copy(p[24:40], net.ParseIP("fd00::23").To16())
	binary.BigEndian.PutUint16(p[40:42], sport)
	binary.BigEndian.PutUint16(p[44:46], uint16(8+len(payload)))
	copy(p[48:], payload)
	return p
}

func TestThePayloadIsAnAnswerFromPort53(t *testing.T) {
	msg := response(0)
	dns, dst, ok := Payload(v4Packet(53, 17, 0, msg, 4), false)
	if !ok || string(dns) != string(msg) || dst != netip.MustParseAddr("192.168.50.23") {
		t.Errorf("v4 with options: %v %v", ok, dst)
	}
	if dns, dst, ok := Payload(v6Packet(53, 17, msg), true); !ok || string(dns) != string(msg) || dst.String() != "fd00::23" {
		t.Errorf("v6: %v %v", ok, dst)
	}
	for name, p := range map[string][]byte{
		"from 80":    v4Packet(80, 17, 0, msg, 0),
		"tcp":        v4Packet(53, 6, 0, msg, 0),
		"a fragment": v4Packet(53, 17, 0x0010, msg, 0),
		"short":      {0x45, 0},
	} {
		if _, _, ok := Payload(p, false); ok {
			t.Errorf("%s passed", name)
		}
	}
}

/* run is classic BPF, as the kernel runs the instructions Filter uses,
 * over a packet from its IP header with proto as its ethertype. */
func run(t *testing.T, prog []Insn, pkt []byte, proto uint16) uint32 {
	var a, x uint32
	ld := func(off uint32, size int) (uint32, bool) {
		if int(off)+size > len(pkt) {
			return 0, false
		}
		if size == 1 {
			return uint32(pkt[off]), true
		}
		return uint32(binary.BigEndian.Uint16(pkt[off:])), true
	}
	for pc := 0; pc < len(prog); pc++ {
		in := prog[pc]
		size := 2
		if in.Code&0x18 == bpfB {
			size = 1
		}
		switch {
		case in.Code == bpfLD|bpfH|bpfABS && in.K == skfProtocol:
			a = uint32(proto)
		case in.Code&0x07 == bpfLD && in.Code&0xe0 == bpfABS:
			v, ok := ld(in.K, size)
			if !ok {
				return 0
			}
			a = v
		case in.Code&0x07 == bpfLD && in.Code&0xe0 == bpfIND:
			v, ok := ld(in.K+x, size)
			if !ok {
				return 0
			}
			a = v
		case in.Code == bpfLDX|bpfB|bpfMSH:
			v, ok := ld(in.K, 1)
			if !ok {
				return 0
			}
			x = (v & 0x0f) * 4
		case in.Code == bpfJMP|bpfJEQ|bpfK:
			if a == in.K {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case in.Code == bpfJMP|bpfJSET|bpfK:
			if a&in.K != 0 {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case in.Code == bpfRET|bpfK:
			return in.K
		default:
			t.Fatalf("instruction %d: code %#x not interpreted", pc, in.Code)
		}
	}
	t.Fatal("ran off the end")
	return 0
}

// The filter keeps DNS answers, IPv4 and IPv6, and drops everything else.
func TestTheFilterKeepsOnlyAnswers(t *testing.T) {
	msg := response(0)
	keep := map[string]struct {
		pkt   []byte
		proto uint16
	}{
		"v4":              {v4Packet(53, 17, 0, msg, 0), 0x0800},
		"v4 with options": {v4Packet(53, 17, 0, msg, 8), 0x0800},
		"v6":              {v6Packet(53, 17, msg), 0x86dd},
	}
	for name, c := range keep {
		if run(t, Filter, c.pkt, c.proto) == 0 {
			t.Errorf("%s dropped", name)
		}
	}
	drop := map[string]struct {
		pkt   []byte
		proto uint16
	}{
		"a question to 53": {v4Packet(50000, 17, 0, msg, 0), 0x0800},
		"web":              {v4Packet(443, 6, 0, msg, 0), 0x0800},
		"udp from 123":     {v4Packet(123, 17, 0, msg, 0), 0x0800},
		"a fragment":       {v4Packet(53, 17, 0x0020, msg, 0), 0x0800},
		"v6 tcp":           {v6Packet(53, 6, msg), 0x86dd},
		"v6 from 80":       {v6Packet(80, 17, msg), 0x86dd},
		"arp":              {make([]byte, 28), 0x0806},
		"short":            {[]byte{0x45}, 0x0800},
	}
	for name, c := range drop {
		if run(t, Filter, c.pkt, c.proto) != 0 {
			t.Errorf("%s kept", name)
		}
	}
}

// Names: the last name for an address; forgotten after a day; bounded.
func TestNamesAreKeptForADayAndBounded(t *testing.T) {
	now := time.Unix(1791480000, 0)
	n := New(10)
	a := netip.MustParseAddr("142.250.74.110")
	n.Add("www.youtube.com", []netip.Addr{a, netip.MustParseAddr("::ffff:142.250.74.142")}, now)
	if got, ok := n.Lookup(a, now); !ok || got != "www.youtube.com" {
		t.Errorf("%q %v", got, ok)
	}
	if got, ok := n.Lookup(netip.MustParseAddr("142.250.74.142"), now); !ok || got != "www.youtube.com" {
		t.Errorf("a mapped v4 address: %q %v", got, ok)
	}
	n.Add("youtube.com", []netip.Addr{a}, now.Add(time.Minute))
	if got, _ := n.Lookup(a, now.Add(time.Minute)); got != "youtube.com" {
		t.Errorf("not the last name: %q", got)
	}
	if _, ok := n.Lookup(a, now.Add(Forget+2*time.Minute)); ok {
		t.Error("remembered past a day")
	}
	for i := 0; i < 30; i++ {
		n.Add("x.example", []netip.Addr{netip.AddrFrom4([4]byte{10, 0, 0, byte(i)})}, now.Add(time.Duration(i)*time.Second+2*time.Minute))
	}
	if n.Len() > 10 {
		t.Errorf("kept %d of at most 10", n.Len())
	}
	if _, ok := n.Lookup(netip.AddrFrom4([4]byte{10, 0, 0, 29}), now.Add(3*time.Minute)); !ok {
		t.Error("the newest was dropped")
	}
	if _, ok := n.Lookup(netip.AddrFrom4([4]byte{10, 0, 0, 0}), now.Add(3*time.Minute)); ok {
		t.Error("the oldest was kept")
	}
	n.Add("", []netip.Addr{a}, now)
	n.Add("y.example", nil, now)
}

/* Against this machine's kernel, where it lets a packet socket open: an
 * answer sent from port 53 on loopback is read and named. */
func TestListenReadsAnAnswerOnLoopback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	names := New(100)
	errc := make(chan error, 1)
	go func() { errc <- Listen(ctx, names) }()
	select {
	case err := <-errc:
		t.Skipf("no packet socket here: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	from, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53})
	if err != nil {
		t.Skipf("port 53 cannot be bound here: %v", err)
	}
	defer from.Close()
	to := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9}
	want := netip.MustParseAddr("142.250.74.110")
	for i := 0; i < 20; i++ {
		from.WriteToUDP(response(0), to)
		time.Sleep(50 * time.Millisecond)
		if got, ok := names.Lookup(want, time.Now()); ok {
			if got != "www.youtube.com" {
				t.Errorf("named %q", got)
			}
			return
		}
	}
	t.Error("an answer on loopback was not read")
}

/* 1.157.0: every address a name was asked for, sorted, the case and a
 * final dot not mattering; not one past Forget, nor another name's. */
func TestTheAddressesOfAName(t *testing.T) {
	n := New(0)
	now := time.Unix(1791480000, 0)
	n.Add("www.youtube.com", []netip.Addr{netip.MustParseAddr("142.250.74.111"), netip.MustParseAddr("142.250.74.110")}, now.Add(-time.Hour))
	n.Add("www.youtube.com", []netip.Addr{netip.MustParseAddr("142.250.1.1")}, now.Add(-Forget-time.Second))
	n.Add("www.youtube.com", []netip.Addr{netip.MustParseAddr("142.250.2.2")}, now.Add(-Forget))
	n.Add("youtube.com", []netip.Addr{netip.MustParseAddr("142.250.9.9")}, now)
	got := n.AddrsOf("WWW.YouTube.com.", now)
	if fmt.Sprint(got) != "[142.250.2.2 142.250.74.110 142.250.74.111]" {
		t.Errorf("%v", got)
	}
	if got := n.AddrsOf("nothing.example", now); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

/* The names kept across a restart (1.226.0): what was seen within a day
 * comes back, what is older is neither written nor read, the file is
 * this account's alone, and a damaged file is said and nothing kept. */
func TestNamesKeptAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "names.json")
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	before := New(0)
	before.Add("mask.icloud.com", []netip.Addr{netip.MustParseAddr("17.253.73.61")}, now.Add(-2*time.Hour))
	before.Add("www.youtube.com", []netip.Addr{netip.MustParseAddr("142.250.74.110"), netip.MustParseAddr("2a00:1450:400e::200e")}, now.Add(-time.Minute))
	before.Add("old.example.com", []netip.Addr{netip.MustParseAddr("192.0.2.7")}, now.Add(-25*time.Hour))
	if err := before.Save(path, now); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the file: %v %v", st.Mode(), err)
	}
	body, _ := os.ReadFile(path)
	if strings.Contains(string(body), "old.example.com") {
		t.Error("a name past a day was written")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".names-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}

	after := New(0)
	n, err := after.Load(path, now.Add(10*time.Minute))
	if err != nil || n != 3 {
		t.Fatalf("read back %d: %v", n, err)
	}
	for addr, want := range map[string]string{"17.253.73.61": "mask.icloud.com", "2a00:1450:400e::200e": "www.youtube.com"} {
		if got, ok := after.Lookup(netip.MustParseAddr(addr), now.Add(10*time.Minute)); !ok || got != want {
			t.Errorf("%s: %q %v", addr, got, ok)
		}
	}
	// A day after it was seen, it is gone, read back or not.
	if _, ok := after.Lookup(netip.MustParseAddr("17.253.73.61"), now.Add(23*time.Hour)); ok {
		t.Error("kept past a day")
	}
	later := New(0)
	if n, _ := later.Load(path, now.Add(23*time.Hour)); n != 2 { // www.youtube.com's two addresses
		t.Errorf("read back a day on: %d", n)
	}
	// What is known already, and newer, wins over the file.
	fresh := New(0)
	fresh.Add("music.youtube.com", []netip.Addr{netip.MustParseAddr("142.250.74.110")}, now.Add(5*time.Minute))
	fresh.Load(path, now.Add(10*time.Minute))
	if got, _ := fresh.Lookup(netip.MustParseAddr("142.250.74.110"), now.Add(10*time.Minute)); got != "music.youtube.com" {
		t.Errorf("an older name won: %q", got)
	}

	// Nothing saved yet: nothing to read, and no error.
	if n, err := New(0).Load(filepath.Join(dir, "none.json"), now); n != 0 || err != nil {
		t.Errorf("no file: %d %v", n, err)
	}
	// A damaged file: said, nothing kept.
	os.WriteFile(path, []byte("{not json"), 0o600)
	broken := New(0)
	if n, err := broken.Load(path, now); err == nil || n != 0 || broken.Len() != 0 {
		t.Errorf("a damaged file: %d %v", n, err)
	}
}
