// Package conntrack reads the kernel's connection tracking table.
//
// Two questions, answered from two places, because they cost very
// different amounts:
//
//	Count/Max   two integers from /proc/sys/net/netfilter, read in
//	            microseconds, which is what a dashboard figure wants
//	Hosts       /proc/net/nf_conntrack, one line per connection --
//	            accurate, and linear in the number of connections
//
// A busy router can hold tens of thousands of connections, so the second
// is not something to do every five seconds without thinking about it. The
// count is.
//
// # WHY THE COUNT NEEDS A RULESET
//
// The kernel only tracks connections if something asks it to. A ruleset
// with no `ct state` match anywhere leaves the count at zero on a machine
// moving plenty of traffic -- not a bug, and worth reporting honestly
// rather than as "no connections". The panel's day-zero ruleset matches
// `ct state established,related`, so tracking is on wherever the panel
// manages the firewall.
package conntrack

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Counts is how many connections the kernel is tracking, and how many it
// can.
type Counts struct {
	Count int `json:"count"`
	Max   int `json:"max"`
}

// Host is one address and how many tracked connections it holds.
type Host struct {
	Addr        string `json:"addr"`
	Connections int    `json:"connections"`
}

const (
	countPath = "/proc/sys/net/netfilter/nf_conntrack_count"
	maxPath   = "/proc/sys/net/netfilter/nf_conntrack_max"
)

/* tablePath is a var so a test can point it at a path that does not
 * exist.
 *
 * The behaviour worth testing here is what happens when the kernel does
 * not expose this file -- which was the case on a kernel built without it,
 * and the reason the firewall page claimed an idle network. A constant cannot
 * be redirected, so the one case that matters could not be exercised
 * without running on such a kernel.
 */
var tablePath = "/proc/net/nf_conntrack"

// ReadCounts returns the tracked and maximum connection counts.
//
// A missing file is not an error worth distinguishing from a zero: the
// conntrack module may not be loaded, which on a machine with no
// stateful rules is normal. The caller gets zeroes and can say so.
func ReadCounts() (Counts, error) {
	c, err := readInt(countPath)
	if err != nil {
		return Counts{}, err
	}
	m, err := readInt(maxPath)
	if err != nil {
		return Counts{}, err
	}
	return Counts{Count: c, Max: m}, nil
}

func readInt(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// The module is not loaded. Zero, not an error.
			return 0, nil
		}
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, nil
	}
	return n, nil
}

/* ParseHosts counts connections per source address.
 *
 * # THE FIELD THAT APPEARS TWICE
 *
 * Every line carries two src= and two dst=, because conntrack records both
 * directions of the flow:
 *
 *	src=192.0.2.2 dst=151.101.192.223 sport=53090 dport=443 \
 *	src=151.101.192.223 dst=192.0.2.2 sport=443 dport=53090
 *
 * The first pair is the connection as it was opened; the second is the
 * reply, which is the same connection with the addresses swapped. Taking
 * the last src= -- which any "split on spaces and look for src" approach
 * does -- attributes every connection to the host on the far end. A
 * dashboard built that way would show the busiest hosts as whichever
 * servers the house talks to, and nobody would immediately notice, because
 * that is a plausible-looking list.
 *
 * So only the first src= counts, and lanOnly lets a caller keep the answer
 * to hosts on its own network rather than listing every server on the
 * internet somebody has an open connection to.
 */
func ParseHosts(table string, lanPrefixes []string) []Host {
	return countSources(procSources(table), lanPrefixes)
}

// procSources is each /proc line's first src=, "" for a line without one.
func procSources(table string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(table))
	// A conntrack line is short, but a table can be long; the default
	// buffer is fine and the scan is linear.
	for sc.Scan() {
		var addr string
		for _, f := range strings.Fields(sc.Text()) {
			if strings.HasPrefix(f, "src=") {
				// The first one only. See the note above.
				addr = strings.TrimPrefix(f, "src=")
				break
			}
		}
		out = append(out, addr)
	}
	return out
}

/* Keep says which sources to count (1.120.1): a host on the network asked
 * about, and not this machine itself -- its loopback and its own addresses
 * open connections too, and are not "devices on the LAN" (seen on the
 * operator's Pi: 127.0.0.1, ::1 and the Pi's own address at the top). */
type Keep func(addr string) bool

// KeepOn keeps a host in one of networks that is not one of this machine's addresses.
func KeepOn(networks []*net.IPNet, own []net.IP) Keep {
	return func(addr string) bool {
		// Loopback is in no network a caller names, so it is never kept.
		ip := net.ParseIP(addr)
		if ip == nil {
			return false
		}
		for _, o := range own {
			if o.Equal(ip) {
				return false
			}
		}
		for _, n := range networks {
			if n.Contains(ip) {
				return true
			}
		}
		return false
	}
}

/* ReadHostsKeep is ReadHosts with the sources to count said by keep.
 *
 * Counted by address as the table is read, and keep asked once for each
 * address rather than once for each connection (1.188.0). It is the pulse's,
 * every ten seconds whether or not anybody is looking, and it made a list of
 * every connection's source as a string, then parsed each one back: on a
 * busy house tens of thousands of strings, every time. The /proc table, when
 * netlink is refused, is read a line at a time rather than whole. */
func ReadHostsKeep(keep Keep) ([]Host, error) {
	counts, nlErr := countDump()
	if nlErr != nil {
		f, err := os.Open(tablePath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("%w; netlink said: %v", ErrNoTable, nlErr)
			}
			return nil, err
		}
		counts = procCounts(f)
		f.Close()
	}
	byAddr := map[string]int{}
	for a, n := range counts {
		if s := a.String(); keep(s) {
			byAddr[s] += n
		}
	}
	return sorted(byAddr), nil
}

// countDump is countTable, replaced in tests.
var countDump = countTable

/* procCounts is how many lines of a /proc table each first src= has, read
 * as it goes. A line without an address the panel reads is not counted. */
func procCounts(r io.Reader) map[netip.Addr]int {
	out := map[netip.Addr]int{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Bytes()
		i := bytes.Index(line, []byte(" src="))
		if i < 0 {
			continue
		}
		v := line[i+5:]
		if j := bytes.IndexByte(v, ' '); j >= 0 {
			v = v[:j]
		}
		if a, err := netip.ParseAddr(string(v)); err == nil {
			out[a.Unmap()]++
		}
	}
	return out
}

// sorted is the busiest first, address as the tiebreaker so the order does
// not shuffle between reads when several hosts are level.
func sorted(byAddr map[string]int) []Host {
	out := make([]Host, 0, len(byAddr))
	for a, n := range byAddr {
		out = append(out, Host{Addr: a, Connections: n})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Connections != out[j].Connections {
			return out[i].Connections > out[j].Connections
		}
		return out[i].Addr < out[j].Addr
	})
	return out
}

/* hasAnyPrefix is a string-prefix test, not a subnet test, and that is
 * deliberate.
 *
 * A caller passes "10.0.0." or "192.168.50." -- the network part of the
 * addresses it hands out. Parsing CIDRs and doing containment would be
 * more correct in principle and would need the caller to know its own
 * prefix lengths, which it gets from a different source than the addresses
 * themselves. For deciding whether to show a row on a dashboard, a prefix
 * match on the interface's own network is right often enough and wrong
 * harmlessly: the cost of a mistake is a row present or absent, not a
 * packet misrouted.
 */
func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

/* ErrNoTable means the kernel gave the per-connection table neither way.
 *
 * Asked over netlink first (netlink.go); /proc/net/nf_conntrack, which
 * needs CONFIG_NF_CONNTRACK_PROCFS -- obsolete, and off in newer kernels --
 * only when netlink is refused. The connection COUNT is a sysctl and still
 * works; only the per-source breakdown is impossible.
 */
var ErrNoTable = errors.New("the kernel does not give the connection table " +
	"(nf_conntrack_netlink is not loaded, and CONFIG_NF_CONNTRACK_PROCFS is " +
	"not enabled), so connections cannot be broken down by device")

// dump is a var so a test can have netlink refuse.
var dump = dumpTable

/* ReadHosts reads the table and counts connections per source.
 *
 * A table the kernel will not give is an error, not an empty result.
 * Returning `nil, nil` meant the page rendered "nothing on the network has
 * an open connection" -- a confident claim about somebody's network, from a
 * kernel that cannot answer the question. Seen on a real machine that was
 * plainly busy at the time.
 *
 * The same shape as the System page's sensors: a capability that does not
 * exist, reported as a fact rather than as an absence.
 */
func ReadHosts(lanPrefixes []string) ([]Host, error) {
	srcs, nlErr := dump()
	if nlErr == nil {
		return countSources(srcs, lanPrefixes), nil
	}
	b, err := os.ReadFile(tablePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w; netlink said: %v", ErrNoTable, nlErr)
		}
		return nil, err
	}
	return ParseHosts(string(b), lanPrefixes), nil
}
