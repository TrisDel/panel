package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/modevents"
	"panel/internal/netwatch"
)

func TestTheActivityCardsLinesForTheNetwork(t *testing.T) {
	wired := func(string) string { return "" }
	cases := []struct {
		c     netwatch.Change
		level string
		text  string
	}{
		{netwatch.Change{Kind: "link", Iface: "eth0"}, "bad", "Cable out on eth0, the uplink"},
		{netwatch.Change{Kind: "link", Iface: "eth1"}, "warn", "Cable out on eth1"},
		{netwatch.Change{Kind: "link", Iface: "eth1", Up: true}, "good", "Cable in on eth1"},
		{netwatch.Change{Kind: "link", Iface: "usb0", New: true}, "good", "New interface: usb0"},
		{netwatch.Change{Kind: "address", Iface: "eth1", Family: 2, Addr: "169.254.3.4", Prefix: 16, Added: true}, "warn", "eth1 got no answer from DHCP"},
		{netwatch.Change{Kind: "address", Iface: "eth0", Family: 2, Addr: "192.168.1.20", Prefix: 24, Added: true}, "good", "eth0 has the address 192.168.1.20/24"},
		{netwatch.Change{Kind: "address", Iface: "eth0", Family: 2, Addr: "192.168.1.20"}, "warn", "eth0 lost 192.168.1.20"},
		{netwatch.Change{Kind: "route", Iface: "eth0", Family: 2, Addr: "192.168.1.1"}, "bad", "No way out: the route through eth0 (gateway 192.168.1.1) is gone"},
		{netwatch.Change{Kind: "route", Iface: "eth0", Family: 2, Addr: "192.168.1.1", Added: true, Remaining: 1}, "good", "A way out again, through eth0 (gateway 192.168.1.1)"},
	}
	for _, tc := range cases {
		m := momentFor(tc.c, "eth0", wired)
		if m == nil || m.Level != tc.level || m.Text != tc.text {
			t.Errorf("%+v: %+v", tc.c, m)
		}
	}
	for _, quiet := range []netwatch.Change{
		{Kind: "address", Iface: "eth0", Family: 10, Addr: "fe80::1", Added: true}, // IPv6
		{Kind: "route", Iface: "eth1", Family: 2, Added: true, Remaining: 2},       // a second way out
		{Kind: "route", Iface: "eth1", Family: 2, Remaining: 1},                    // one of two gone
		{Kind: "link", Iface: "veth12ab"},
		{Kind: "link", Iface: "lo"},
		{Kind: "neighbour", MAC: "aa:00:00:00:00:01", Added: true},
	} {
		if m := momentFor(quiet, "eth0", wired); m != nil {
			t.Errorf("%+v made a line: %+v", quiet, m)
		}
	}
	if m := momentFor(netwatch.Change{Kind: "link", Iface: "wlan0"}, "eth0", func(string) string { return "wireless" }); m == nil || m.Text != "wlan0 went down" {
		t.Errorf("Wi-Fi: %+v", m)
	}
	// One unplug, one line: not the bridge and the VLAN above the port too.
	for _, k := range []string{"bridge", "vlan"} {
		if m := momentFor(netwatch.Change{Kind: "link", Iface: "br0"}, "eth0", func(string) string { return k }); m != nil {
			t.Errorf("a %s going down made a line: %+v", k, m)
		}
	}
}

/* A port going up and down is one line, then one saying where it ended
 * up and how often it changed -- not a line each time. */
func TestAFlappingPortIsNotALineEachTime(t *testing.T) {
	var mu sync.Mutex
	var said []string
	l := newFlapLimiter(150*time.Millisecond, func(m *modevents.Moment) {
		mu.Lock()
		said = append(said, m.Text+" | "+m.Detail)
		mu.Unlock()
	})
	line := func(up bool) *modevents.Moment {
		return momentFor(netwatch.Change{Kind: "link", Iface: "eth1", Up: up}, "eth0", func(string) string { return "" })
	}
	l.offer("eth1", false, line(false))
	for i := 0; i < 3; i++ {
		l.offer("eth1", true, line(true))
		l.offer("eth1", false, line(false))
	}
	l.offer("eth1", true, line(true))
	l.offer("eth2", false, momentFor(netwatch.Change{Kind: "link", Iface: "eth2"}, "eth0", func(string) string { return "" }))
	time.Sleep(300 * time.Millisecond)
	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := said
		said = nil
		return out
	}
	want := []string{"Cable out on eth1 | ", "Cable out on eth2 | ", "Cable in on eth1 | It changed 8 times in 150ms."}
	if g := got(); strings.Join(g, "\n") != strings.Join(want, "\n") {
		t.Errorf("%q", g)
	}
	time.Sleep(300 * time.Millisecond)
	l.offer("eth1", false, line(false)) // a new window: said at once
	l.offer("eth1", true, line(true))   // back up,
	l.offer("eth1", false, line(false)) // and down again: where it was said to be
	time.Sleep(300 * time.Millisecond)
	if g := got(); len(g) != 2 || g[1] != "eth1 went up and down again | It changed 3 times in 150ms." {
		t.Errorf("%q", g)
	}
}
