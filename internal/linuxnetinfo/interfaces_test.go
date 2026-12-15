package linuxnetinfo

import (
	"os"
	"testing"
)

// addr_show.json is real `ip -d -j -s addr show` output, captured in this
// sandbox (which does have working ip/netlink, confirmed by actually running
// it -- see the session that produced this package) -- with two edits made
// by hand, both noted here rather than left silent: eth0's byte counters
// were changed from the captured 0/0 to a realistic nonzero pair, since a
// freshly-created sandbox interface having moved no traffic is real but
// useless for testing that counters are read at all; and a second ifb
// interface was trimmed for brevity, since it added nothing ifb0 does not
// already cover.
func TestParseAddrShowReal(t *testing.T) {
	data, err := os.ReadFile("testdata/addr_show.json")
	if err != nil {
		t.Fatal(err)
	}
	list, err := ParseAddrShow(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 interfaces, got %d", len(list))
	}

	// Sorted by name: eth0, ifb0, lo.
	eth0, ifb0, lo := list[0], list[1], list[2]

	if eth0.Name != "eth0" || !eth0.Up() || !eth0.Active() {
		t.Fatalf("expected eth0 up and active, got %+v", eth0)
	}
	if len(eth0.Addresses) != 1 || eth0.Addresses[0].Addr != "192.0.2.2" || eth0.Addresses[0].Prefix != 24 {
		t.Fatalf("expected eth0 to have 192.0.2.2/24, got %+v", eth0.Addresses)
	}
	if eth0.Addresses[0].Network() != "192.0.2.0/24" {
		t.Fatalf("expected network 192.0.2.0/24, got %q", eth0.Addresses[0].Network())
	}
	if eth0.BytesIn != 548210 || eth0.BytesOut != 112894 {
		t.Fatalf("expected the fixture's byte counters to be read through, got in=%d out=%d", eth0.BytesIn, eth0.BytesOut)
	}
	if !eth0.Physical() {
		t.Fatal("eth0 has no linkinfo kind and is not lo -- expected Physical() true")
	}

	if ifb0.Kind != "ifb" || ifb0.Physical() {
		t.Fatalf("expected ifb0 to carry kind=ifb and be non-physical, got %+v", ifb0)
	}
	if ifb0.Up() || ifb0.Active() {
		t.Fatalf("expected ifb0 down and inactive (operstate DOWN), got %+v", ifb0)
	}

	if lo.Name != "lo" || lo.Physical() {
		t.Fatalf("expected lo to be recognised as non-physical by name, got %+v", lo)
	}
	if !lo.Active() {
		t.Fatal("expected lo (operstate UNKNOWN) to read as active -- UNKNOWN is loopback's permanent state, not down")
	}
}

func TestDefaultRouteInterfaceReal(t *testing.T) {
	// Real `ip -j route show default` output, captured in this sandbox.
	const out = `[{"dst":"default","gateway":"192.0.2.1","dev":"eth0","flags":[]}]`
	if got := DefaultRouteInterface(out); got != "eth0" {
		t.Fatalf("expected eth0, got %q", got)
	}
}

func TestDefaultRouteInterfaceNone(t *testing.T) {
	if got := DefaultRouteInterface(`[]`); got != "" {
		t.Fatalf("expected no default route to give \"\", got %q", got)
	}
}

func TestMarkEgress(t *testing.T) {
	list := []Interface{{Name: "eth0"}, {Name: "eth1"}}
	MarkEgress(list, "eth0")
	if !list[0].Egress || list[1].Egress {
		t.Fatalf("expected only eth0 marked, got %+v", list)
	}
}

func TestParseNeighShowReal(t *testing.T) {
	// Real `ip -j neigh show` output, captured in this sandbox.
	const out = `[{"dst":"192.0.2.1","dev":"eth0","lladdr":"02:fc:00:00:00:05","state":["STALE"]}]`
	list, err := ParseNeighShow(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 neighbour, got %d", len(list))
	}
	n := list[0]
	if n.Addr != "192.0.2.1" || n.Interface != "eth0" || n.State != "STALE" {
		t.Fatalf("unexpected neighbour: %+v", n)
	}
	if !n.Present() {
		t.Fatal("STALE with a real lladdr should still count as present -- it means \"seen a while ago\", not \"gone\"")
	}
}

func TestNeighborPresent(t *testing.T) {
	cases := []struct {
		state string
		ll    string
		want  bool
	}{
		{"REACHABLE", "aa:bb:cc:dd:ee:ff", true},
		{"STALE", "aa:bb:cc:dd:ee:ff", true},
		{"FAILED", "aa:bb:cc:dd:ee:ff", false},
		{"INCOMPLETE", "", false},
		{"NOARP", "aa:bb:cc:dd:ee:ff", false},
	}
	for _, c := range cases {
		n := Neighbor{State: c.state, LLAddr: c.ll}
		if got := n.Present(); got != c.want {
			t.Errorf("state=%s lladdr=%q: got Present()=%v, want %v", c.state, c.ll, got, c.want)
		}
	}
}

// --- VLAN and WireGuard: hand-constructed, not live-captured -------------
//
// This sandbox has no 8021q or wireguard kernel module available (confirmed
// by trying: `ip link add ... type vlan` and `type wireguard` both fail with
// "Unknown device type"), so neither kind of interface could actually be
// created to capture real ip -d -j output from. The two fixtures below are
// therefore hand-built to match iproute2's documented JSON schema rather
// than verified against a live interface -- a real, lower level of
// confidence than every other test in this file, and named as such here
// rather than left to look equally verified.

func TestParseAddrShowVLAN(t *testing.T) {
	const out = `[{"ifindex":10,"ifname":"eth0.20","flags":["BROADCAST","MULTICAST","UP","LOWER_UP"],"mtu":1500,
"operstate":"UP","address":"02:fc:00:00:00:01","linkinfo":{"info_kind":"vlan","info_data":{"protocol":"802.1Q","id":20}},
"link":"eth0","addr_info":[{"family":"inet","local":"10.0.20.1","prefixlen":24,"scope":"global"}]}]`
	list, err := ParseAddrShow(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 interface, got %d", len(list))
	}
	v := list[0]
	if !v.IsVLAN() || v.VLANID != 20 || v.VLANParent != "eth0" {
		t.Fatalf("expected vlan 20 on eth0, got %+v", v)
	}
	if v.Physical() {
		t.Fatal("a vlan sub-interface should not read as physical")
	}
}

func TestParseAddrShowWireGuard(t *testing.T) {
	const out = `[{"ifindex":11,"ifname":"wg0","flags":["POINTOPOINT","UP","LOWER_UP"],"mtu":1420,
"operstate":"UNKNOWN","linkinfo":{"info_kind":"wireguard"},
"addr_info":[{"family":"inet","local":"10.0.8.1","prefixlen":24,"scope":"global"}]}]`
	list, err := ParseAddrShow(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].IsWireGuard() {
		t.Fatalf("expected wg0 recognised as wireguard, got %+v", list)
	}
}

func TestDefaultGateway(t *testing.T) {
	// Real `ip -j route show default` output.
	const out = `[{"dst":"default","gateway":"192.0.2.1","dev":"eth0","flags":[]}]`
	if got := DefaultGateway(out); got != "192.0.2.1" {
		t.Fatalf("expected the gateway address, got %q", got)
	}
}

func TestDefaultGatewayOnAPointToPointLink(t *testing.T) {
	/* A default route through a device with no gateway is real -- a PPP or
	 * WireGuard uplink looks like this. Returning "" rather than guessing
	 * matters because the reachability probe uses this: probing an
	 * invented address would report an outage on a working connection.
	 */
	const out = `[{"dst":"default","dev":"wg0","flags":[]}]`
	if got := DefaultGateway(out); got != "" {
		t.Fatalf("a route with no gateway should report none, got %q", got)
	}
}

func TestDefaultGatewayWithNoDefaultRoute(t *testing.T) {
	if got := DefaultGateway(`[]`); got != "" {
		t.Fatalf("expected none, got %q", got)
	}
	if got := DefaultGateway(`not json`); got != "" {
		t.Fatalf("malformed output should report none, got %q", got)
	}
}
