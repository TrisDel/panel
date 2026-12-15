package fleet

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

type sent struct {
	b   []byte
	dst *net.UDPAddr
	idx int
}

type fakeSock struct {
	mu   sync.Mutex
	out  []sent
	ifcs []net.Interface
}

func (f *fakeSock) send(b []byte, dst *net.UDPAddr, idx int) error {
	f.mu.Lock()
	f.out = append(f.out, sent{b, dst, idx})
	f.mu.Unlock()
	return nil
}
func (f *fakeSock) joined() []net.Interface { return f.ifcs }

var fpA, fpB = strings.Repeat("a1", 32), strings.Repeat("b2", 32)

func newTestMDNS(name, fp string) (*MDNS, *fakeSock) {
	m := NewMDNS(Announce{Instance: name + "-" + fp[:4], Port: 443,
		TXT: map[string]string{"v": "1", "name": name, "fp": fp, "ver": "1.101.0", "mods": "net,sys"}}, nil, nil)
	f := &fakeSock{ifcs: []net.Interface{{Index: 2, Name: "eth1"}}}
	m.sock = f
	_, lan, _ := net.ParseCIDR("192.168.50.0/24")
	m.onLink = func(_ *net.Interface, ip net.IP) bool { return lan.Contains(ip) }
	return m, f
}

/* One panel asks, the other answers, the first lists it -- with the
 * address it was heard from and what it said about itself -- and forgets
 * it when it says goodbye. */
func TestPanelsFindEachOther(t *testing.T) {
	a, fa := newTestMDNS("router", fpA)
	b, fb := newTestMDNS("nas", fpB)
	changed := 0
	a.change = func() { changed++ }
	eth := &net.Interface{Index: 2, Name: "eth1"}
	a.Query()
	if len(fa.out) != 1 {
		t.Fatal("no question was asked")
	}
	b.handle(fa.out[0].b, &net.UDPAddr{IP: net.IPv4(192, 168, 50, 1), Port: 5353}, eth)
	if len(fb.out) != 1 || fb.out[0].dst.String() != Group.String() {
		t.Fatalf("no answer to the group: %+v", fb.out)
	}
	a.handle(fb.out[0].b, &net.UDPAddr{IP: net.IPv4(192, 168, 50, 7), Port: 5353}, eth)
	got := a.Found()
	if len(got) != 1 || got[0].Name != "nas" || got[0].Fingerprint != fpB || got[0].Addr != "192.168.50.7:443" ||
		got[0].Iface != "eth1" || len(got[0].Modules) != 2 || changed != 1 {
		t.Fatalf("%+v (changed %d)", got, changed)
	}
	// Its own answer, heard back (the group loops): not listed.
	a.handle(func() []byte { a.announce(false); return fa.out[len(fa.out)-1].b }(), &net.UDPAddr{IP: net.IPv4(192, 168, 50, 1), Port: 5353}, eth)
	if len(a.Found()) != 1 {
		t.Error("a panel listed itself")
	}
	// Goodbye.
	b.announce(true)
	a.handle(fb.out[len(fb.out)-1].b, &net.UDPAddr{IP: net.IPv4(192, 168, 50, 7), Port: 5353}, eth)
	if len(a.Found()) != 0 {
		t.Error("a goodbye was not heard")
	}
	// A one-shot resolver's question is answered to it, not the group.
	fb.out = nil
	b.handle(fa.out[0].b, &net.UDPAddr{IP: net.IPv4(192, 168, 50, 9), Port: 40000}, eth)
	if len(fb.out) != 1 || fb.out[0].dst.Port != 40000 {
		t.Errorf("%+v", fb.out)
	}
	// Not on an interface not spoken on (a router's uplink).
	b.allow = func(i net.Interface) bool { return i.Name != "eth0" }
	fb.out = nil
	b.handle(fa.out[0].b, &net.UDPAddr{IP: net.IPv4(203, 0, 113, 9), Port: 5353}, &net.Interface{Index: 3, Name: "eth0"})
	if len(fb.out) != 0 {
		t.Error("answered on the uplink")
	}
}

// Heard two minutes ago and not since: gone.
func TestAPanelNotHeardFromIsForgotten(t *testing.T) {
	a, fa := newTestMDNS("router", fpA)
	b, fb := newTestMDNS("nas", fpB)
	now := time.Now()
	a.now = func() time.Time { return now }
	b.announce(false)
	a.handle(fb.out[0].b, &net.UDPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 5353}, &net.Interface{Index: 2, Name: "eth1"})
	_ = fa
	if len(a.Found()) != 1 {
		t.Fatal("not heard")
	}
	now = now.Add(3 * time.Minute)
	if len(a.Found()) != 0 {
		t.Error("kept after its records ran out")
	}
}

func TestMessagesRoundTripAndBadOnesAreRefused(t *testing.T) {
	m := &message{response: true, answers: []record{
		{name: ServiceType, rtype: typePTR, ttl: 4500, target: "nas-bbbb." + ServiceType},
		{name: "nas-bbbb." + ServiceType, rtype: typeTXT, ttl: 4500, txt: map[string]string{"fp": "x", "name": "nas"}},
	}}
	got, err := unpack(m.pack())
	if err != nil || len(got.answers) != 2 || got.answers[1].txt["name"] != "nas" || got.answers[0].target != "nas-bbbb."+ServiceType {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range [][]byte{{}, make([]byte, 11), {0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0xC0, 12, 0, 12, 0, 1}} {
		if _, err := unpack(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

/* The real thing, where it may be tried: two panels on this machine's
 * network interface, on a port of their own, find each other. */
func TestTwoPanelsFindEachOtherOnARealNetwork(t *testing.T) {
	ifs, _ := net.Interfaces()
	var ifc *net.Interface
	for i := range ifs {
		if ifs[i].Flags&net.FlagMulticast != 0 && ifs[i].Flags&net.FlagUp != 0 && ifs[i].Flags&net.FlagLoopback == 0 {
			ifc = &ifs[i]
			break
		}
	}
	if ifc == nil {
		t.Skip("no multicast interface here")
	}
	grp := &net.UDPAddr{IP: Group.IP, Port: 15353}
	mk := func(name, fp string) *MDNS {
		m := NewMDNS(Announce{Instance: name + "-" + fp[:4], Port: 443,
			TXT: map[string]string{"v": "1", "name": name, "fp": fp}}, func(i net.Interface) bool { return i.Index == ifc.Index }, nil)
		m.group = grp
		return m
	}
	a, b := mk("router", fpA), mk("nas", fpB)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errs := make(chan error, 2)
	go func() { errs <- a.Run(ctx) }()
	time.Sleep(100 * time.Millisecond)
	go func() { errs <- b.Run(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errs:
			t.Skipf("cannot speak mDNS here: %v", err)
		default:
		}
		if len(a.Found()) == 1 && len(b.Found()) == 1 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	/* Other packages' tests load real firewalls into this machine's
	 * kernel (the broker's, under `go test ./...`), and one whose input
	 * policy drops filters this test's packets while it is there. Not a
	 * failure of this code: said, and skipped. */
	if out, err := exec.Command("nft", "list", "ruleset").Output(); err == nil &&
		strings.Contains(string(out), "hook input") && strings.Contains(string(out), "policy drop") {
		t.Skipf("a firewall loaded by another test drops this traffic: a found %v, b found %v", a.Found(), b.Found())
	}
	t.Errorf("a found %v, b found %v", a.Found(), b.Found())
}

/* What a device on the network could do with mDNS, and cannot: have this
 * panel answer at a forged source, have it answer over and over, fill its
 * memory with made-up panels, keep one for a century, pass off something
 * that is not a fingerprint, or make one name expand to many. */
func TestMDNSCannotBeTurnedAgainstThePanel(t *testing.T) {
	a, fa := newTestMDNS("router", fpA)
	b, fb := newTestMDNS("nas", fpB)
	eth := &net.Interface{Index: 2, Name: "eth1"}
	a.Query()
	q := fa.out[0].b
	b.handle(q, &net.UDPAddr{IP: net.IPv4(203, 0, 113, 9), Port: 40000}, eth)
	if len(fb.out) != 0 {
		t.Error("answered a stranger off this network")
	}
	b.handle(q, &net.UDPAddr{IP: net.IPv4(192, 168, 50, 9), Port: 40000}, eth)
	b.handle(q, &net.UDPAddr{IP: net.IPv4(192, 168, 50, 9), Port: 40000}, eth)
	if len(fb.out) != 1 {
		t.Errorf("answered one place %d times in a second", len(fb.out))
	}

	// Made-up panels: remembered up to a limit, and not for long.
	now := time.Now()
	a.now = func() time.Time { return now }
	for i := 0; i < maxFound+40; i++ {
		inst := "fake" + itoa(i) + "." + ServiceType
		fp := strings.Repeat("0", 60) + fmt.Sprintf("%04x", i)
		msg := &message{response: true, answers: []record{
			{name: ServiceType, rtype: typePTR, ttl: 4500, target: inst},
			{name: inst, rtype: typeSRV, ttl: 1 << 31, port: 443, target: "x.local."},
			{name: inst, rtype: typeTXT, ttl: 4500, txt: map[string]string{"fp": fp, "name": "fake"}},
		}}
		a.handle(msg.pack(), &net.UDPAddr{IP: net.IPv4(192, 168, 50, 66), Port: 5353}, eth)
	}
	if n := len(a.Found()); n != maxFound {
		t.Errorf("remembered %d", n)
	}
	now = now.Add(3 * time.Minute)
	if n := len(a.Found()); n != 0 {
		t.Errorf("a record claiming a century was kept %d", n)
	}
	bad := &message{response: true, answers: []record{
		{name: ServiceType, rtype: typePTR, ttl: 120, target: "odd." + ServiceType},
		{name: "odd." + ServiceType, rtype: typeSRV, ttl: 120, port: 443, target: "x.local."},
		{name: "odd." + ServiceType, rtype: typeTXT, ttl: 120, txt: map[string]string{"fp": "<script>", "name": "odd"}},
	}}
	a.handle(bad.pack(), &net.UDPAddr{IP: net.IPv4(192, 168, 50, 67), Port: 5353}, eth)
	if len(a.Found()) != 0 {
		t.Error("something that is not a fingerprint was listed")
	}

	// A name pointing forward, and one longer than 255.
	// An A record whose name points forward, into its own address.
	fwd := []byte{0, 0, 0x84, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0xC0, 24, 0, 1, 0, 1, 0, 0, 0, 120, 0, 4, 1, 'a', 0, 9}
	if _, err := unpack(fwd); err == nil {
		t.Error("a forward pointer was followed")
	}
	long := []byte{0, 0, 0x84, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for i := 0; i < 5; i++ {
		long = append(long, 63)
		long = append(long, []byte(strings.Repeat("x", 63))...)
	}
	long = append(long, 0, 0, 12, 0, 1)
	if _, err := unpack(long); err == nil {
		t.Error("a name longer than 255 was read")
	}
}

/* The NAS module's shares are announced beside the panel, for the macOS
 * Finder (1.116.0): asked for _smb._tcp, it answers with the machine's
 * name and port 445 on its own host; and says goodbye when they go. */
func TestAnotherServiceIsAnnouncedAndWithdrawn(t *testing.T) {
	b, fb := newTestMDNS("nas", fpB)
	eth := &net.Interface{Index: 2, Name: "eth1"}
	ask := (&message{questions: []question{{name: "_smb._tcp.local.", qtype: typePTR}}}).pack()
	b.handle(ask, &net.UDPAddr{IP: net.IPv4(192, 168, 50, 9), Port: 5353}, eth)
	if len(fb.out) != 0 {
		t.Fatal("answered for a service it does not offer")
	}
	b.SetServices([]Service{{Type: "_smb._tcp.local.", Instance: "NAS", Port: 445}})
	fb.out = nil
	b.replied = map[string]time.Time{}
	b.handle(ask, &net.UDPAddr{IP: net.IPv4(192, 168, 50, 9), Port: 5353}, eth)
	if len(fb.out) != 1 {
		t.Fatalf("no answer: %d", len(fb.out))
	}
	msg, err := unpack(fb.out[0].b)
	if err != nil {
		t.Fatal(err)
	}
	var ptr, srv bool
	for _, r := range msg.answers {
		if r.name == "_smb._tcp.local." && r.rtype == typePTR && r.target == "nas._smb._tcp.local." && r.ttl > 0 {
			ptr = true
		}
		if r.name == "nas._smb._tcp.local." && r.rtype == typeSRV && r.port == 445 && r.target == b.hostFQDN() {
			srv = true
		}
	}
	if !ptr || !srv {
		t.Errorf("the answer: %+v", msg.answers)
	}
	// Gone: a goodbye for it, and no more answers.
	fb.out = nil
	b.SetServices(nil)
	bye := false
	for _, o := range fb.out {
		if m, err := unpack(o.b); err == nil {
			for _, r := range m.answers {
				bye = bye || (r.name == "_smb._tcp.local." && r.ttl == 0)
			}
		}
	}
	if !bye {
		t.Error("no goodbye for the shares")
	}
	fb.out = nil
	b.replied = map[string]time.Time{}
	b.handle(ask, &net.UDPAddr{IP: net.IPv4(192, 168, 50, 9), Port: 5353}, eth)
	if len(fb.out) != 0 {
		t.Error("still answering for shares that are gone")
	}
}
