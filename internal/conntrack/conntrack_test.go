package conntrack

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

/* Real lines, captured from /proc/net/nf_conntrack on a machine driving
 * actual traffic -- not composed from the format documentation. The tcp
 * line is a completed HTTPS fetch, the udp one a DNS lookup.
 */
const realTable = `ipv4     2 tcp      6 9 CLOSE src=192.0.2.2 dst=151.101.192.223 sport=53090 dport=443 src=151.101.192.223 dst=192.0.2.2 sport=443 dport=53090 [ASSURED] mark=0 zone=0 use=2
ipv4     2 udp      17 29 src=192.0.2.2 dst=8.8.8.8 sport=36303 dport=53 src=8.8.8.8 dst=192.0.2.2 sport=53 dport=36303 mark=0 zone=0 use=2
`

func TestTheReplyDirectionIsNotTheSource(t *testing.T) {
	/* The trap this package exists to avoid.
	 *
	 * Every line carries src= twice: once for the connection as opened,
	 * once for the reply with the addresses swapped. Splitting on spaces
	 * and looking for "src=" finds the second one, which attributes every
	 * connection to the host on the far end.
	 *
	 * A dashboard built that way lists the busiest hosts as whichever
	 * servers the house talks to. Nobody notices quickly, because that is
	 * a perfectly plausible list -- which is what makes it worth a test
	 * rather than a comment.
	 */
	hosts := ParseHosts(realTable, nil)
	if len(hosts) != 1 {
		t.Fatalf("both connections were opened by the same host; got %d: %+v", len(hosts), hosts)
	}
	if hosts[0].Addr != "192.0.2.2" {
		t.Fatalf("attributed to the far end rather than the opener: %+v", hosts[0])
	}
	if hosts[0].Connections != 2 {
		t.Fatalf("expected both connections counted, got %d", hosts[0].Connections)
	}
}

func TestHostsAreBusiestFirst(t *testing.T) {
	table := realTable +
		"ipv4 2 tcp 6 9 CLOSE src=10.0.0.5 dst=1.1.1.1 sport=1 dport=443 src=1.1.1.1 dst=10.0.0.5 sport=443 dport=1 mark=0\n"
	hosts := ParseHosts(table, nil)
	if len(hosts) != 2 {
		t.Fatalf("expected two hosts, got %+v", hosts)
	}
	if hosts[0].Addr != "192.0.2.2" || hosts[0].Connections != 2 {
		t.Fatalf("the busiest host should lead: %+v", hosts)
	}
}

func TestLanPrefixesKeepTheAnswerLocal(t *testing.T) {
	/* Without this the list is every server on the internet somebody has
	 * a connection to, which is not the question "which device on my
	 * network is busiest" asks.
	 */
	table := realTable +
		"ipv4 2 tcp 6 9 CLOSE src=10.0.0.5 dst=1.1.1.1 sport=1 dport=443 src=1.1.1.1 dst=10.0.0.5 sport=443 dport=1 mark=0\n"
	hosts := ParseHosts(table, []string{"10.0.0."})
	if len(hosts) != 1 || hosts[0].Addr != "10.0.0.5" {
		t.Fatalf("expected only the LAN host, got %+v", hosts)
	}
}

func TestAnEmptyTableIsNotAnError(t *testing.T) {
	// A machine with no stateful rules tracks nothing, which is a state
	// rather than a failure.
	if hosts := ParseHosts("", nil); len(hosts) != 0 {
		t.Fatalf("expected nothing, got %+v", hosts)
	}
}

func TestMalformedLinesAreSkipped(t *testing.T) {
	// /proc is read while the kernel is writing it; a torn line should
	// not cost the whole reading.
	table := "this is not a conntrack line\n" + realTable + "\n\n"
	hosts := ParseHosts(table, nil)
	if len(hosts) != 1 || hosts[0].Connections != 2 {
		t.Fatalf("the good lines should still be counted: %+v", hosts)
	}
}

func TestReadCountsAgainstTheRealKernel(t *testing.T) {
	/* Not asserting a value -- the count depends on what the machine is
	 * doing. Asserting the read works and the figures are coherent, which
	 * is what a dashboard needs: a count above its own maximum would mean
	 * the two files had been read from different places.
	 */
	got, err := ReadCounts()
	if err != nil {
		t.Fatalf("reading the kernel's own counters failed: %v", err)
	}
	if got.Max > 0 && got.Count > got.Max {
		t.Fatalf("tracking %d connections with a maximum of %d", got.Count, got.Max)
	}
	if got.Max == 0 && got.Count == 0 {
		t.Skip("conntrack is not loaded on this machine")
	}
}

func TestReadHostsAgainstTheRealKernel(t *testing.T) {
	hosts, err := ReadHosts(nil)
	if err != nil {
		t.Fatalf("reading the real table failed: %v", err)
	}
	// Every entry must have an address and at least one connection, or
	// the parser is inventing rows.
	for _, h := range hosts {
		if h.Addr == "" || h.Connections < 1 {
			t.Fatalf("nonsense row from the real table: %+v", h)
		}
		if strings.Contains(h.Addr, "=") {
			t.Fatalf("the field prefix was not stripped: %+v", h)
		}
	}
}

func TestAMissingTableIsAnErrorNotAnEmptyNetwork(t *testing.T) {
	/* /proc/net/nf_conntrack needs CONFIG_NF_CONNTRACK_PROCFS, which
	 * newer kernels' configurations leave off.
	 *
	 * ReadHosts used to return `nil, nil` for a missing file, so the
	 * firewall page rendered "Nothing on the network has an open
	 * connection" -- a confident claim about somebody's network, made by
	 * a kernel that cannot answer the question, on a machine that was
	 * plainly busy.
	 *
	 * The connection count is a separate sysctl and still works; only the
	 * per-source breakdown is impossible. Saying which is the point.
	 */
	saved, savedDump := tablePath, dump
	tablePath = filepath.Join(t.TempDir(), "definitely-not-here")
	// And netlink refused too (1.119.1: asked first).
	dump = func() ([]string, error) { return nil, errors.New("protocol not supported") }
	t.Cleanup(func() { tablePath, dump = saved, savedDump })

	hosts, err := ReadHosts([]string{"192.168.50."})
	if err == nil {
		t.Fatal("a kernel with no connection table reported an empty network")
	}
	if !errors.Is(err, ErrNoTable) {
		t.Fatalf("the error does not say why: %v", err)
	}
	if hosts != nil {
		t.Fatalf("hosts were returned alongside the error: %v", hosts)
	}
	/* And the message has to name the kernel option, because that is the
	 * only thing somebody can act on -- there is no panel setting for
	 * this. */
	if !strings.Contains(err.Error(), "CONFIG_NF_CONNTRACK_PROCFS") || !strings.Contains(err.Error(), "nf_conntrack_netlink") ||
		!strings.Contains(err.Error(), "protocol not supported") {
		t.Fatalf("the message does not name what is missing: %v", err)
	}
}

/* 1.119.1: the table is asked for over netlink, what conntrack-tools uses:
 * /proc/net/nf_conntrack needs CONFIG_NF_CONNTRACK_PROCFS, obsolete and off
 * in newer kernels. A dumped connection's source is its ORIGINAL tuple's,
 * never the reply's -- the same trap as /proc's two src= fields. */
func TestADumpedConnectionIsCountedByWhoOpenedIt(t *testing.T) {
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
	tuple := func(typ uint16, src, dst net.IP) []byte {
		srcT, dstT := uint16(1), uint16(2)
		if src.To4() == nil {
			srcT, dstT = 3, 4
			return attr(typ|nested, attr(1|nested, append(attr(srcT, src.To16()), attr(dstT, dst.To16())...)))
		}
		return attr(typ|nested, attr(1|nested, append(attr(srcT, src.To4()), attr(dstT, dst.To4())...)))
	}
	msg := func(src, dst net.IP) []byte {
		b := []byte{2, 0, 0, 0} // nfgenmsg: AF_INET
		// The reply first, to show its place in the message does not matter.
		b = append(b, tuple(2, dst, src)...)
		b = append(b, attr(3, []byte{0, 0, 0, 1})...) // CTA_STATUS
		return append(b, tuple(1, src, dst)...)
	}
	lan, far := net.ParseIP("192.168.50.7"), net.ParseIP("151.101.192.223")
	if got := sourceOf(msg(lan, far)); got != "192.168.50.7" {
		t.Errorf("v4: %q", got)
	}
	if got := sourceOf(msg(net.ParseIP("fd00::7"), net.ParseIP("2001:db8::1"))); got != "fd00::7" {
		t.Errorf("v6: %q", got)
	}
	// The same, as an address made without a string (1.188.0).
	for _, data := range [][]byte{msg(lan, far), msg(net.ParseIP("fd00::7"), net.ParseIP("2001:db8::1"))} {
		if a, ok := sourceAddrOf(data); !ok || a.String() != sourceOf(data) {
			t.Errorf("as an address %v (%v), as a string %q", a, ok, sourceOf(data))
		}
	}
	for _, bad := range [][]byte{nil, {2, 0}, {2, 0, 0, 0, 0xff, 0xff, 1, 0}, {2, 0, 0, 0}} {
		if a, ok := sourceAddrOf(bad); ok {
			t.Errorf("malformed, as an address %v: %v", bad, a)
		}
	}
	for _, bad := range [][]byte{nil, {2, 0}, {2, 0, 0, 0, 0xff, 0xff, 1, 0}, {2, 0, 0, 0}} {
		if got := sourceOf(bad); got != "" {
			t.Errorf("malformed %v: %q", bad, got)
		}
	}
	// Counted as /proc's lines are: busiest first, the LAN only when asked.
	srcs := []string{sourceOf(msg(lan, far)), sourceOf(msg(lan, far)), "192.168.50.9", "151.101.192.223", ""}
	got := countSources(srcs, []string{"192.168.50."})
	if len(got) != 2 || got[0] != (Host{"192.168.50.7", 2}) || got[1] != (Host{"192.168.50.9", 1}) {
		t.Errorf("counted: %+v", got)
	}
	// Netlink answering is enough: no /proc table needed.
	savedDump, savedPath := dump, tablePath
	t.Cleanup(func() { dump, tablePath = savedDump, savedPath })
	dump = func() ([]string, error) { return srcs, nil }
	tablePath = filepath.Join(t.TempDir(), "definitely-not-here")
	if hosts, err := ReadHosts(nil); err != nil || len(hosts) != 3 {
		t.Errorf("netlink alone: %+v, %v", hosts, err)
	}
	// Netlink refused, /proc there: read from /proc.
	dump = func() ([]string, error) { return nil, errors.New("operation not permitted") }
	tablePath = filepath.Join(t.TempDir(), "nf_conntrack")
	os.WriteFile(tablePath, []byte(realTable), 0o644)
	if hosts, err := ReadHosts(nil); err != nil || len(hosts) == 0 {
		t.Errorf("/proc when netlink is refused: %+v, %v", hosts, err)
	}
}

/* Against this machine's kernel, where it has both: every source /proc
 * lists, the netlink dump finds too. */
func TestTheDumpAgreesWithProcOnThisKernel(t *testing.T) {
	b, err := os.ReadFile("/proc/net/nf_conntrack")
	if err != nil || len(ParseHosts(string(b), nil)) == 0 {
		t.Skip("no /proc table with connections in it to compare with")
	}
	srcs, err := dumpTable()
	// Refused (not root, or the module not loaded) is this machine's; anything else is the dump's.
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EPROTONOSUPPORT) {
		t.Skipf("netlink refused here: %v", err)
	}
	if err != nil {
		t.Fatalf("the dump failed where /proc has a table: %v", err)
	}
	have := map[string]bool{}
	for _, h := range countSources(srcs, nil) {
		have[h.Addr] = true
	}
	for _, h := range ParseHosts(string(b), nil) {
		if !have[h.Addr] {
			t.Errorf("/proc has %s, the dump does not (dump: %v)", h.Addr, srcs)
		}
	}
}

// ReadHostsKeep counts only what keep keeps, from netlink or /proc alike (1.120.1).
func TestOnlyTheSourcesKeptAreCounted(t *testing.T) {
	savedDump, savedPath := countDump, tablePath
	t.Cleanup(func() { countDump, tablePath = savedDump, savedPath })
	_, lan, _ := net.ParseCIDR("192.168.50.0/24")
	keep := KeepOn([]*net.IPNet{lan}, []net.IP{net.ParseIP("192.168.50.1")})
	countDump = func() (map[netip.Addr]int, error) {
		out := map[netip.Addr]int{}
		for _, a := range []string{"192.168.50.7", "192.168.50.7", "192.168.50.1", "127.0.0.1", "::1", "8.8.8.8"} {
			out[netip.MustParseAddr(a)]++
		}
		return out, nil
	}
	if got, err := ReadHostsKeep(keep); err != nil || len(got) != 1 || got[0] != (Host{"192.168.50.7", 2}) {
		t.Errorf("netlink: %+v %v", got, err)
	}
	countDump = func() (map[netip.Addr]int, error) { return nil, errors.New("refused") }
	tablePath = filepath.Join(t.TempDir(), "nf_conntrack")
	os.WriteFile(tablePath, []byte("ipv4 2 tcp 6 300 ESTABLISHED src=192.168.50.9 dst=1.1.1.1 sport=1 dport=443 src=1.1.1.1 dst=192.168.50.9 sport=443 dport=1\n"+
		"ipv4 2 tcp 6 300 ESTABLISHED src=192.168.50.1 dst=1.1.1.1 sport=2 dport=443 src=1.1.1.1 dst=192.168.50.1 sport=443 dport=2\n"), 0o644)
	if got, err := ReadHostsKeep(keep); err != nil || len(got) != 1 || got[0].Addr != "192.168.50.9" {
		t.Errorf("/proc: %+v %v", got, err)
	}
}

/* /proc read a line at a time counts as the whole table did (1.188.0). */
func TestSourcesCountedWithoutStrings(t *testing.T) {
	got := procCounts(strings.NewReader(realTable))
	want := map[string]int{}
	for _, h := range ParseHosts(realTable, nil) {
		want[h.Addr] = h.Connections
	}
	if len(want) == 0 || len(got) != len(want) {
		t.Errorf("%d sources a line at a time, %d from the whole table", len(got), len(want))
	}
	for a, n := range got {
		if want[a.String()] != n {
			t.Errorf("%s: %d a line at a time, %d from the whole table", a, n, want[a.String()])
		}
	}
}
