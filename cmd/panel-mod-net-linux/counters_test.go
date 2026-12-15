package main

import (
	"net"
	"testing"

	"panel/internal/conntrack"
	"panel/internal/linuxnetinfo"
)

func TestValidIfaceNameRefusesPathEscapes(t *testing.T) {
	// The name becomes part of a /sys path, so anything that could climb
	// out of it must not pass.
	for _, bad := range []string{
		"", "../../../etc/passwd", "eth0/../../..", "eth0/statistics",
		"..", ".", "...", "eth0\x00", "a-very-long-interface-name",
		"eth 0", "eth;0", "eth$0",
	} {
		if validIfaceName(bad) {
			t.Errorf("%q was accepted", bad)
		}
	}
	// And the real ones must work, including the punctuation VLAN and
	// WireGuard names use.
	for _, good := range []string{"eth0", "eth1.20", "wg0", "br-lan", "en_p1", "veth@if2"} {
		if !validIfaceName(good) {
			t.Errorf("%q was refused", good)
		}
	}
}

func TestIfaceCountersReadsTheRealKernel(t *testing.T) {
	in, out, err := ifaceCounters("lo")
	if err != nil {
		t.Skipf("no lo on this machine: %v", err)
	}
	// Loopback has carried traffic if anything has run at all; the point
	// is that the read works and returns plausible numbers.
	if in == 0 && out == 0 {
		t.Log("loopback counters are zero, which is possible but unusual")
	}
	t.Logf("lo: in=%d out=%d", in, out)
}

func TestIfaceCountersOnSomethingThatIsNotThere(t *testing.T) {
	if _, _, err := ifaceCounters("definitelynot0"); err == nil {
		t.Fatal("a missing interface should report an error")
	}
}

/* The busiest devices (1.120.1): on a router its LAN; on a device with no
 * LAN, the network it is on; never this machine itself -- its loopback and
 * its own address were at the top of the operator's Pi. */
func TestTheBusiestAreDevicesNotThisMachine(t *testing.T) {
	facts := []linuxnetinfo.Fact{{Interface: "eth0", Role: linuxnetinfo.Wan, Network: "192.168.10.0/24"},
		{Interface: "wg0", Role: linuxnetinfo.Tunnel, Network: "10.0.5.0/24"}}
	nets, scope := hostNetworks(facts)
	if scope != "network" || len(nets) != 1 || nets[0].String() != "192.168.10.0/24" {
		t.Fatalf("a device with no LAN: %v %s", nets, scope)
	}
	keep := conntrack.KeepOn(nets, []net.IP{net.ParseIP("192.168.10.145"), net.ParseIP("::1")})
	for addr, want := range map[string]bool{"192.168.10.19": true, "192.168.10.145": false, "127.0.0.1": false,
		"::1": false, "10.0.5.2": false, "151.101.192.223": false, "nonsense": false} {
		if keep(addr) != want {
			t.Errorf("%s: kept %v", addr, !want)
		}
	}
	facts = append(facts, linuxnetinfo.Fact{Interface: "eth1", Role: linuxnetinfo.Lan, Network: "192.168.50.0/24"})
	if nets, scope = hostNetworks(facts); scope != "lan" || len(nets) != 1 || nets[0].String() != "192.168.50.0/24" {
		t.Errorf("a router: %v %s", nets, scope)
	}
}
