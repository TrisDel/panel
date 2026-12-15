package api

import (
	"net"
	"strings"
	"testing"
)

/* The NAS page's share addresses (1.175.0, decision 331): this machine's
 * own name and its home addresses -- never a tunnel's, a container's or,
 * on a router, the internet side's. */
func TestTheHomeAddressesAreTheHomeNetworksOnly(t *testing.T) {
	ip := net.ParseIP
	ifs := []ifaceAddrs{
		{Name: "lo", Up: true, Loop: true, Addrs: []net.IP{ip("127.0.0.1")}},
		{Name: "eth0", Up: true, Addrs: []net.IP{ip("192.168.1.5"), ip("fe80::1")}},
		{Name: "eth1", Up: true, Addrs: []net.IP{ip("192.168.50.1"), ip("2001:db8::5")}},
		{Name: "eth2", Up: false, Addrs: []net.IP{ip("10.9.9.9")}},
		{Name: "wg0", Up: true, Addrs: []net.IP{ip("10.66.0.1")}},
		{Name: "podman0", Up: true, Addrs: []net.IP{ip("10.88.0.1")}},
		{Name: "veth12", Up: true, Addrs: []net.IP{ip("10.88.0.2")}},
		{Name: "br-1a2b", Up: true, Addrs: []net.IP{ip("172.18.0.1")}},
	}
	if got := strings.Join(homeAddresses(ifs, nil), " "); got != "192.168.1.5 192.168.50.1" {
		t.Errorf("not a router: %q", got)
	}
	// A router: its LAN side only, the uplink's address left out.
	if got := strings.Join(homeAddresses(ifs, map[string]bool{"eth1": true}), " "); got != "192.168.50.1" {
		t.Errorf("a router: %q", got)
	}
	// Only link-local: that, rather than nothing (the live stick with no DHCP).
	ll := []ifaceAddrs{{Name: "eth0", Up: true, Addrs: []net.IP{ip("169.254.10.20")}}}
	if got := strings.Join(homeAddresses(ll, nil), " "); got != "169.254.10.20" {
		t.Errorf("link-local alone: %q", got)
	}
	ll = append(ll, ifaceAddrs{Name: "eth1", Up: true, Addrs: []net.IP{ip("192.168.1.9")}})
	if got := strings.Join(homeAddresses(ll, nil), " "); got != "192.168.1.9" {
		t.Errorf("link-local beside a real one: %q", got)
	}

	// Served: the short name and the addresses, to who may see the NAS.
	was, wasName := readIfaces, readHostname
	t.Cleanup(func() { readIfaces, readHostname = was, wasName })
	readIfaces = func() []ifaceAddrs { return ifs }
	readHostname = func() (string, error) { return "panel-pi.home.lan", nil }
	p := mkTestPanel(t)
	code, out := p.c.do("GET", "/api/hostname", "")
	if code != 200 || out["name"] != "panel-pi" || strings.Join(toStrings(out["addresses"]), " ") != "192.168.1.5 192.168.50.1" {
		t.Fatalf("GET /api/hostname: %d %v", code, out)
	}
	// A router whose sides are known: its LAN side's.
	f := p.srv.fleetReady()
	f.mu.Lock()
	f.router, f.known, f.lan = true, true, map[string]bool{"eth1": true}
	f.mu.Unlock()
	if _, out := p.c.do("GET", "/api/hostname", ""); strings.Join(toStrings(out["addresses"]), " ") != "192.168.50.1" {
		t.Errorf("a router: %v", out)
	}
	f.mu.Lock()
	f.known = false
	f.mu.Unlock()
	if _, out := p.c.do("GET", "/api/hostname", ""); strings.Join(toStrings(out["addresses"]), " ") != "192.168.1.5 192.168.50.1" {
		t.Errorf("a router whose sides are not read yet: %v", out)
	}
	p.c.signIn("watcher", "watcher pass 1")
	if code, _ := p.c.do("GET", "/api/hostname", ""); code != 403 {
		t.Errorf("an account that may not see the NAS: %d", code)
	}
}

func toStrings(v any) []string {
	var out []string
	if xs, ok := v.([]any); ok {
		for _, x := range xs {
			s, _ := x.(string)
			out = append(out, s)
		}
	}
	return out
}
