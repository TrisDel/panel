package conntrack

import (
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A dumped connection, built as the kernel sends it: native-endian
// attribute headers, big-endian numbers inside.
func flowMsg(t *testing.T, opts map[string]bool) []byte {
	ne := binary.NativeEndian
	attr := func(typ uint16, val []byte) []byte {
		b := make([]byte, 4, 4+len(val)+3)
		ne.PutUint16(b[0:2], uint16(4+len(val)))
		ne.PutUint16(b[2:4], typ)
		b = append(b, val...)
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	const nested = 0x8000
	be16 := func(v uint16) []byte { b := make([]byte, 2); binary.BigEndian.PutUint16(b, v); return b }
	be32 := func(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
	be64 := func(v uint64) []byte { b := make([]byte, 8); binary.BigEndian.PutUint64(b, v); return b }
	cat := func(bs ...[]byte) []byte {
		var out []byte
		for _, b := range bs {
			out = append(out, b...)
		}
		return out
	}
	tuple := func(typ uint16, src, dst string, sport, dport uint16) []byte {
		ip := cat(attr(1, net.ParseIP(src).To4()), attr(2, net.ParseIP(dst).To4()))
		proto := cat(attr(1, []byte{6}), attr(2, be16(sport)), attr(3, be16(dport)))
		return attr(typ|nested, cat(attr(1|nested, ip), attr(2|nested, proto)))
	}
	b := []byte{2, 0, 0, 0}
	b = append(b, tuple(2, "142.250.74.110", "203.0.113.5", 443, 50122)...)
	b = append(b, tuple(1, "192.168.50.23", "142.250.74.110", 50122, 443)...)
	status := uint32(ipsSeenReply | ipsAssured | 0x100)
	if opts["unassured"] {
		status = ipsSeenReply
	}
	b = append(b, attr(3, be32(status))...)
	b = append(b, attr(4|nested, attr(1|nested, attr(1, []byte{3})))...)
	if opts["counted"] {
		b = append(b, attr(9|nested, cat(attr(1, be64(40)), attr(2, be64(4100))))...)
		b = append(b, attr(10|nested, cat(attr(1, be64(90)), attr(2, be64(38_000_000))))...)
	}
	b = append(b, attr(12, be32(0xdeadbeef))...)
	if opts["stamped"] {
		b = append(b, attr(20|nested, attr(1, be64(uint64(1791480000)*uint64(time.Second))))...)
	}
	return b
}

/* 1.156.0: a connection whole -- both directions, the TCP state, the
 * flags, the counters and the start, where the kernel gives them. */
func TestADumpedConnectionIsReadWhole(t *testing.T) {
	f, ok := flowOf(flowMsg(t, map[string]bool{"counted": true, "stamped": true}))
	if !ok {
		t.Fatal("not read")
	}
	want := Flow{ID: 0xdeadbeef, Proto: "tcp", Src: "192.168.50.23", Dst: "142.250.74.110", SPort: 50122, DPort: 443,
		RSrc: "142.250.74.110", RDst: "203.0.113.5", RSPort: 443, RDPort: 50122, State: "ESTABLISHED",
		Replied: true, Assured: true, BytesOrig: 4100, BytesReply: 38_000_000, PacketsOrig: 40, PacketsReply: 90,
		Counted: true, Start: 1791480000}
	if f != want {
		t.Errorf("read\n got %+v\nwant %+v", f, want)
	}
	// Without the two switches: no figures, no start, said so.
	f, _ = flowOf(flowMsg(t, nil))
	if f.Counted || f.BytesReply != 0 || f.Start != 0 {
		t.Errorf("figures the kernel did not give: %+v", f)
	}
	// Answered, not yet assured: each flag its own.
	if f, _ := flowOf(flowMsg(t, map[string]bool{"unassured": true})); !f.Replied || f.Assured {
		t.Errorf("the flags: replied %v, assured %v", f.Replied, f.Assured)
	}
	for _, bad := range [][]byte{nil, {2, 0}, {2, 0, 0, 0}} {
		if _, ok := flowOf(bad); ok {
			t.Errorf("malformed %v read", bad)
		}
	}
}

const procFlows = `ipv4     2 tcp      6 431999 ESTABLISHED src=192.168.50.23 dst=142.250.74.110 sport=50122 dport=443 packets=40 bytes=4100 src=142.250.74.110 dst=203.0.113.5 sport=443 dport=50122 packets=90 bytes=38000000 [ASSURED] mark=0 delta-time=120 zone=0 use=2
ipv4     2 udp      17 29 src=192.168.50.40 dst=185.199.108.10 sport=51820 dport=51820 [UNREPLIED] src=185.199.108.10 dst=203.0.113.5 sport=51820 dport=51820 mark=0 zone=0 use=2
ipv6     10 tcp      6 7 TIME_WAIT src=fd00::7 dst=2a00:1450::1 sport=40000 dport=80 src=2a00:1450::1 dst=fd00::7 sport=80 dport=40000 [ASSURED] mark=0 zone=0 use=2
garbage
`

// Where netlink is refused, /proc says the same: the first src= is the opener's.
func TestProcLinesAreReadAsFlows(t *testing.T) {
	now := time.Unix(1791480120, 0)
	got := ParseFlowsProc(procFlows, now)
	if len(got) != 3 {
		t.Fatalf("%d flows: %+v", len(got), got)
	}
	a := got[0]
	if a.Src != "192.168.50.23" || a.Dst != "142.250.74.110" || a.DPort != 443 || a.RDst != "203.0.113.5" ||
		a.BytesOrig != 4100 || a.BytesReply != 38000000 || !a.Counted || !a.Assured || !a.Replied ||
		a.State != "ESTABLISHED" || a.Start != 1791480000 || a.Proto != "tcp" {
		t.Errorf("tcp: %+v", a)
	}
	b := got[1]
	if b.Proto != "udp" || b.Replied || b.Counted || b.DPort != 51820 || b.Start != 0 {
		t.Errorf("udp: %+v", b)
	}
	if got[2].Src != "fd00::7" || got[2].State != "TIME_WAIT" {
		t.Errorf("v6: %+v", got[2])
	}
}

// ReadFlows takes netlink's answer, and /proc's when netlink is refused.
func TestReadFlowsFallsBackToProc(t *testing.T) {
	savedDump, savedPath := dumpFlows, tablePath
	t.Cleanup(func() { dumpFlows, tablePath = savedDump, savedPath })
	dumpFlows = func() ([]Flow, error) { return []Flow{{Src: "a", Dst: "b"}}, nil }
	tablePath = filepath.Join(t.TempDir(), "absent")
	if got, err := ReadFlows(); err != nil || len(got) != 1 {
		t.Errorf("netlink: %v %v", got, err)
	}
	dumpFlows = func() ([]Flow, error) { return nil, errors.New("operation not permitted") }
	if _, err := ReadFlows(); !errors.Is(err, ErrNoTable) {
		t.Errorf("neither: %v", err)
	}
	tablePath = filepath.Join(t.TempDir(), "nf_conntrack")
	os.WriteFile(tablePath, []byte(procFlows), 0o644)
	if got, err := ReadFlows(); err != nil || len(got) != 3 {
		t.Errorf("/proc: %d %v", len(got), err)
	}
}

// Both switches turned on, each only where it is off; one that cannot be written is said.
func TestAccountingIsSwitchedOn(t *testing.T) {
	savedA, savedT := acctPath, timestampPath
	t.Cleanup(func() { acctPath, timestampPath = savedA, savedT })
	dir := t.TempDir()
	acctPath, timestampPath = filepath.Join(dir, "acct"), filepath.Join(dir, "ts")
	os.WriteFile(acctPath, []byte("0\n"), 0o644)
	os.WriteFile(timestampPath, []byte("1\n"), 0o444)
	long := time.Unix(1000000000, 0)
	os.Chtimes(timestampPath, long, long)
	if b, s := Accounting(); b || !s {
		t.Errorf("before: %v %v", b, s)
	}
	// The timestamp file is read-only: it is 1 already, so it is not written.
	if err := EnsureAccounting(); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if b, s := Accounting(); !b || !s {
		t.Errorf("after: %v %v", b, s)
	}
	if fi, _ := os.Stat(timestampPath); !fi.ModTime().Equal(long) {
		t.Error("a switch already on was written again")
	}
	timestampPath = filepath.Join(dir, "nowhere", "ts")
	if err := EnsureAccounting(); err == nil {
		t.Error("a switch that cannot be written is not said")
	}
}

// Against this machine's kernel, where it lets the panel ask.
func TestReadFlowsAgainstTheRealKernel(t *testing.T) {
	flows, err := dumpFlowsTable()
	if err != nil {
		t.Skipf("netlink refused here: %v", err)
	}
	for _, f := range flows {
		if f.Src == "" || f.Dst == "" || f.Proto == "" {
			t.Errorf("a flow without its ends: %+v", f)
		}
	}
}
