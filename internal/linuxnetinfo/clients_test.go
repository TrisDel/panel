package linuxnetinfo

import "testing"

// lanFacts is the fact set the dev VM actually produces: a WAN holding the
// default route, a LAN, a spare nobody brought up, and loopback.
func lanFacts() []Fact {
	return []Fact{
		{Interface: "eth0", Role: Wan},
		{Interface: "eth1", Role: Lan},
		{Interface: "eth2", Role: Unused},
		{Interface: "lo", Role: Internal},
	}
}

func TestClientsGroupAddressesByMAC(t *testing.T) {
	// One device with a v4 address and two v6 ones is one device. Keyed on
	// address this would be three, which is the mistake this grouping
	// exists to prevent.
	neigh := []Neighbor{
		{Addr: "192.168.50.10", Interface: "eth1", LLAddr: "52:54:00:00:50:11", State: "REACHABLE"},
		{Addr: "fe80::5054:ff:fe00:5011", Interface: "eth1", LLAddr: "52:54:00:00:50:11", State: "STALE"},
		{Addr: "fd00::10", Interface: "eth1", LLAddr: "52:54:00:00:50:11", State: "REACHABLE"},
	}
	got := Clients(neigh, lanFacts())
	if len(got) != 1 {
		t.Fatalf("expected 1 client, got %d: %+v", len(got), got)
	}
	if got[0].MAC != "52:54:00:00:50:11" {
		t.Fatalf("expected the client keyed on its MAC, got %q", got[0].MAC)
	}
	if len(got[0].Addresses) != 3 {
		t.Fatalf("expected 3 addresses on the one client, got %+v", got[0].Addresses)
	}
	if got[0].Addresses[0].Addr != "192.168.50.10" {
		t.Fatalf("expected the v4 address first, got %+v", got[0].Addresses)
	}
	if got[0].Addresses[0].Family != "inet" || got[0].Addresses[1].Family != "inet6" {
		t.Fatalf("families wrong: %+v", got[0].Addresses)
	}
}

func TestClientsExcludeTheWanGateway(t *testing.T) {
	// The upstream router is in the neighbour table and is not a device on
	// your network. Scoping on the Lan role rather than on a name is what
	// keeps it out.
	neigh := []Neighbor{
		{Addr: "10.0.2.2", Interface: "eth0", LLAddr: "52:55:0a:00:02:02", State: "REACHABLE"},
		{Addr: "192.168.50.10", Interface: "eth1", LLAddr: "52:54:00:00:50:11", State: "REACHABLE"},
	}
	got := Clients(neigh, lanFacts())
	if len(got) != 1 || got[0].MAC != "52:54:00:00:50:11" {
		t.Fatalf("expected only the LAN device, got %+v", got)
	}
}

func TestClientsExcludeUnresolved(t *testing.T) {
	// FAILED and INCOMPLETE mean an address was asked about and did not
	// answer; NOARP entries are bookkeeping. None of them is a device.
	neigh := []Neighbor{
		{Addr: "192.168.50.30", Interface: "eth1", LLAddr: "", State: "FAILED"},
		{Addr: "192.168.50.31", Interface: "eth1", LLAddr: "", State: "INCOMPLETE"},
		{Addr: "224.0.0.251", Interface: "eth1", LLAddr: "01:00:5e:00:00:fb", State: "NOARP"},
		{Addr: "192.168.50.10", Interface: "eth1", LLAddr: "52:54:00:00:50:11", State: "STALE"},
	}
	got := Clients(neigh, lanFacts())
	if len(got) != 1 || got[0].MAC != "52:54:00:00:50:11" {
		t.Fatalf("expected only the one real device, got %+v", got)
	}
	if got[0].Addresses[0].State != "STALE" {
		t.Fatalf("STALE is present, not absent, and the state should be carried: %+v", got[0])
	}
}

func TestClientsOrderIsNumericAndStable(t *testing.T) {
	// Sorted as text, .10 sorts before .9. A list that reorders between
	// samples moves rows under somebody reaching for one.
	neigh := []Neighbor{
		{Addr: "192.168.50.9", Interface: "eth1", LLAddr: "52:54:00:00:50:19", State: "REACHABLE"},
		{Addr: "192.168.50.10", Interface: "eth1", LLAddr: "52:54:00:00:50:11", State: "REACHABLE"},
		{Addr: "192.168.50.11", Interface: "eth1", LLAddr: "52:54:00:00:50:12", State: "REACHABLE"},
	}
	got := Clients(neigh, lanFacts())
	if len(got) != 3 {
		t.Fatalf("expected 3 clients, got %+v", got)
	}
	want := []string{"192.168.50.9", "192.168.50.10", "192.168.50.11"}
	for i, w := range want {
		if got[i].Addresses[0].Addr != w {
			t.Fatalf("position %d: expected %s, got %s (full order %+v)", i, w, got[i].Addresses[0].Addr, got)
		}
	}
}

func TestClientsV6OnlyDeviceSortsAfterV4Ones(t *testing.T) {
	neigh := []Neighbor{
		{Addr: "fe80::1", Interface: "eth1", LLAddr: "52:54:00:00:50:20", State: "REACHABLE"},
		{Addr: "192.168.50.10", Interface: "eth1", LLAddr: "52:54:00:00:50:11", State: "REACHABLE"},
	}
	got := Clients(neigh, lanFacts())
	if len(got) != 2 {
		t.Fatalf("expected 2 clients, got %+v", got)
	}
	if got[0].MAC != "52:54:00:00:50:11" {
		t.Fatalf("expected the v4 device first, got %+v", got)
	}
}

func TestClientsEmptyIsAListNotNull(t *testing.T) {
	// An empty neighbour table is the ordinary state of a LAN nobody has
	// spoken on yet. It must serialise as [] rather than null: a page
	// reading null as an error would report a fault where there is none.
	got := Clients(nil, lanFacts())
	if got == nil {
		t.Fatal("expected an empty slice, got nil")
	}
	if len(got) != 0 {
		t.Fatalf("expected no clients, got %+v", got)
	}
}

func TestClientsWithNoLanInterfaceFindsNothing(t *testing.T) {
	// A machine with only a WAN -- which is exactly what this dev VM was
	// before it grew a LAN -- has no clients by definition, not an error.
	neigh := []Neighbor{
		{Addr: "10.0.2.2", Interface: "eth0", LLAddr: "52:55:0a:00:02:02", State: "REACHABLE"},
	}
	got := Clients(neigh, []Fact{{Interface: "eth0", Role: Wan}})
	if len(got) != 0 {
		t.Fatalf("expected no clients without a LAN, got %+v", got)
	}
}

func TestWithNamesJoinsOnMAC(t *testing.T) {
	clients := []Client{
		{MAC: "aa:bb:cc:dd:ee:01"},
		{MAC: "aa:bb:cc:dd:ee:02"},
	}
	got := WithNames(clients, map[string]string{"aa:bb:cc:dd:ee:01": "laptop-1"})
	if got[0].Name != "laptop-1" {
		t.Fatalf("expected the matching MAC named, got %+v", got[0])
	}
	// A device with no lease keeps an absent name, not an empty-string one
	// that would serialise as `"name": ""` and read as "named nothing".
	if got[1].Name != "" {
		t.Fatalf("expected no name for the unmatched MAC, got %q", got[1].Name)
	}
}

func TestWithNamesDoesNotMutateInput(t *testing.T) {
	clients := []Client{{MAC: "aa:bb:cc:dd:ee:01"}}
	_ = WithNames(clients, map[string]string{"aa:bb:cc:dd:ee:01": "laptop-1"})
	if clients[0].Name != "" {
		t.Fatal("WithNames must not mutate its input -- the caller may hold the unnamed list")
	}
}

func TestWithNamesIsCaseInsensitiveOnMAC(t *testing.T) {
	// The neighbour table and the lease file are two different daemons'
	// output; neither guarantees the other's casing.
	clients := []Client{{MAC: "AA:BB:CC:DD:EE:01"}}
	got := WithNames(clients, map[string]string{"aa:bb:cc:dd:ee:01": "laptop-1"})
	if got[0].Name != "laptop-1" {
		t.Fatalf("expected a case-insensitive MAC join, got %+v", got[0])
	}
}

func TestWithNamesEmptyMapIsANoop(t *testing.T) {
	clients := []Client{{MAC: "aa:bb:cc:dd:ee:01"}}
	got := WithNames(clients, nil)
	if len(got) != 1 || got[0].Name != "" {
		t.Fatalf("expected an unchanged list, got %+v", got)
	}
}

func TestWithTrafficSumsAcrossADevicesAddresses(t *testing.T) {
	// One laptop with a v4 and a v6 address is one device that moved one
	// amount of traffic. Reporting the two separately would answer a
	// question nobody asked.
	clients := []Client{{
		MAC: "aa:bb:cc:dd:ee:01",
		Addresses: []ClientAddress{
			{Addr: "192.168.50.10", Family: "inet"},
			{Addr: "fd00::10", Family: "inet6"},
		},
	}}
	got := WithTraffic(clients,
		map[string]uint64{"192.168.50.10": 1000, "fd00::10": 500},
		map[string]uint64{"192.168.50.10": 100, "fd00::10": 50})

	if got[0].BytesIn == nil || *got[0].BytesIn != 1500 {
		t.Fatalf("expected the device's addresses summed, got %v", got[0].BytesIn)
	}
	if got[0].BytesOut == nil || *got[0].BytesOut != 150 {
		t.Fatalf("expected 150 out, got %v", got[0].BytesOut)
	}
	// Each address its own too (1.206.0), for data use counted address by address.
	a := got[0].Addresses
	if a[0].BytesIn == nil || *a[0].BytesIn != 1000 || *a[1].BytesOut != 50 {
		t.Fatalf("the addresses' own counters: %+v", a)
	}
	if clients[0].Addresses[0].BytesIn != nil {
		t.Fatal("the caller's addresses were changed")
	}
}

func TestWithTrafficLeavesUnmeasuredDevicesAbsent(t *testing.T) {
	// nil, not zero. "The panel is not measuring" and "this device moved
	// nothing" are different claims and the JSON has to keep them apart.
	clients := []Client{
		{MAC: "aa:bb:cc:dd:ee:01", Addresses: []ClientAddress{{Addr: "192.168.50.10"}}},
		{MAC: "aa:bb:cc:dd:ee:02", Addresses: []ClientAddress{{Addr: "192.168.50.11"}}},
	}
	got := WithTraffic(clients, map[string]uint64{"192.168.50.10": 10}, nil)

	if got[0].BytesIn == nil {
		t.Fatal("the measured device should carry a figure")
	}
	if got[1].BytesIn != nil {
		t.Fatalf("the unmeasured device must stay absent, got %v", *got[1].BytesIn)
	}
}

func TestWithTrafficNoAccountingIsANoop(t *testing.T) {
	clients := []Client{{MAC: "aa:bb:cc:dd:ee:01", Addresses: []ClientAddress{{Addr: "192.168.50.10"}}}}
	got := WithTraffic(clients, nil, nil)
	if got[0].BytesIn != nil || got[0].BytesOut != nil {
		t.Fatal("with no accounting running, no device should carry byte figures")
	}
}

func TestWithTrafficDoesNotMutateInput(t *testing.T) {
	clients := []Client{{MAC: "aa:bb:cc:dd:ee:01", Addresses: []ClientAddress{{Addr: "192.168.50.10"}}}}
	_ = WithTraffic(clients, map[string]uint64{"192.168.50.10": 10}, nil)
	if clients[0].BytesIn != nil {
		t.Fatal("WithTraffic must not mutate its input")
	}
}
