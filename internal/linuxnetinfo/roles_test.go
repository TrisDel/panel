package linuxnetinfo

import (
	"os"
	"strings"
	"testing"
)

func TestInferWan(t *testing.T) {
	list := []Interface{
		{Name: "eth0", OperState: "UP", Egress: true, Addresses: []Address{{Family: "inet", Addr: "203.0.113.5", Prefix: 24}}},
	}
	facts := Infer(list)
	if len(facts) != 1 || facts[0].Role != Wan {
		t.Fatalf("expected wan, got %+v", facts)
	}
}

func TestInferLan(t *testing.T) {
	list := []Interface{
		{Name: "eth1", OperState: "UP", Addresses: []Address{{Family: "inet", Addr: "192.168.1.1", Prefix: 24}}},
	}
	facts := Infer(list)
	if len(facts) != 1 || facts[0].Role != Lan {
		t.Fatalf("expected lan, got %+v", facts)
	}
	if facts[0].Network != "192.168.1.0/24" {
		t.Fatalf("expected network 192.168.1.0/24, got %q", facts[0].Network)
	}
}

func TestInferUnusedNotBroughtUp(t *testing.T) {
	// No UP flag at all: nobody has enabled this interface. Reported as
	// "no carrier" until 0.88.2, which is a different and wrong claim --
	// it sends somebody to check a cable. This test previously asserted
	// that wrong answer, having been written from the parser's own
	// assumptions rather than from what the three states actually are.
	list := []Interface{{Name: "eth2", OperState: "DOWN"}}
	facts := Infer(list)
	if facts[0].Role != Unused || facts[0].Why != "the interface has not been brought up" {
		t.Fatalf("expected unused/not brought up, got %+v", facts[0])
	}
}

func TestInferUnusedNoCarrier(t *testing.T) {
	// Administratively up, no carrier: enabled, nothing plugged in. This
	// is the one the old test meant to cover and did not, because it left
	// Flags empty.
	list := []Interface{{Name: "eth2", Flags: []string{"BROADCAST", "MULTICAST", "UP"}, OperState: "DOWN"}}
	facts := Infer(list)
	if facts[0].Role != Unused || facts[0].Why != "no carrier" {
		t.Fatalf("expected unused/no carrier, got %+v", facts[0])
	}
}

func TestInferUnusedNoAddress(t *testing.T) {
	list := []Interface{{Name: "eth3", Flags: []string{"UP"}, OperState: "UP"}}
	facts := Infer(list)
	if facts[0].Role != Unused || facts[0].Why != "no address configured" {
		t.Fatalf("expected unused/no address, got %+v", facts[0])
	}
}

func TestInferUnusedPublicNonWan(t *testing.T) {
	// A public address on an interface that does not hold the default
	// route: the panel cannot account for it, so it is Unused rather than
	// guessed at as anything more specific.
	list := []Interface{
		{Name: "eth4", OperState: "UP", Addresses: []Address{{Family: "inet", Addr: "203.0.113.9", Prefix: 24}}},
	}
	facts := Infer(list)
	if facts[0].Role != Unused {
		t.Fatalf("expected unused, got %+v", facts[0])
	}
}

func TestInferInternal(t *testing.T) {
	list := []Interface{{Name: "lo", Kind: "", OperState: "UNKNOWN"}}
	facts := Infer(list)
	if facts[0].Role != Internal {
		t.Fatalf("expected internal for lo, got %+v", facts[0])
	}
}

func TestInferInternalVirtual(t *testing.T) {
	// A kind ip -d itself assigned (bridge, veth, ifb, ...) reads as
	// Internal too -- it is not hardware, whatever it is doing. A bridge
	// of virtual ports (podman's) too; one with a real port in it is a
	// network (1.213.1, TestInferBridgeAndItsPorts).
	list := []Interface{{Name: "podman0", Kind: "bridge", OperState: "UP",
		Addresses: []Address{{Family: "inet", Addr: "10.88.0.1", Prefix: 16}}},
		{Name: "veth0", Kind: "veth", Master: "podman0", OperState: "UP"}}
	facts := Infer(list)
	if facts[0].Role != Internal || facts[1].Role != Internal || facts[1].Bridge != "" {
		t.Fatalf("expected internal for a bridge of virtual ports, got %+v", facts)
	}
}

func TestInferTunnelBeforeInternal(t *testing.T) {
	// A wireguard interface is also non-physical (Kind is set), which would
	// otherwise match the Internal case first -- Infer must check
	// IsWireGuard() before Physical(), the same ordering internal/netinfo
	// uses and for the same reason.
	list := []Interface{
		{Name: "wg0", Kind: "wireguard", OperState: "UNKNOWN",
			Addresses: []Address{{Family: "inet", Addr: "10.0.8.1", Prefix: 24}}},
	}
	facts := Infer(list)
	if facts[0].Role != Tunnel {
		t.Fatalf("expected tunnel, not internal, got %+v", facts[0])
	}
	if facts[0].Network != "10.0.8.0/24" {
		t.Fatalf("expected the tunnel's own network recorded, got %q", facts[0].Network)
	}
}

func TestInferVLANIsNotInternal(t *testing.T) {
	list := []Interface{
		{Name: "eth0.20", Kind: "vlan", VLANID: 20, VLANParent: "eth0", OperState: "UP",
			Addresses: []Address{{Family: "inet", Addr: "10.0.20.1", Prefix: 24}}},
	}
	facts := Infer(list)
	if facts[0].Role != Lan {
		t.Fatalf("expected a vlan with a private address to read as lan, got %+v", facts[0])
	}
	if facts[0].VLANID != 20 {
		t.Fatalf("expected vlan id carried through to the fact, got %+v", facts[0])
	}
}

func TestPrivateRanges(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"10.0.0.1", true},
		{"192.168.1.1", true},
		{"172.16.0.1", true},
		{"172.31.255.255", true},
		{"172.15.0.1", false},
		{"172.32.0.1", false},
		{"169.254.1.1", false},
		{"203.0.113.5", false},
		{"8.8.8.8", false},
	}
	for _, c := range cases {
		if got := private(c.addr); got != c.want {
			t.Errorf("private(%q) = %v, want %v", c.addr, got, c.want)
		}
	}
}

/* The home network made of several ports (1.213.1): br-lan has the
 * address and is the LAN -- not one of the kernel's own, hidden -- and a
 * port of it is what it is, not unused for having no address. The JSON is
 * ip 6's own, from a bridge with a port in a network namespace. */
func TestInferBridgeAndItsPorts(t *testing.T) {
	raw, err := os.ReadFile("testdata/bridge-addr.json")
	if err != nil {
		t.Fatal(err)
	}
	list, err := ParseAddrShow(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Fact{}
	for _, f := range Infer(list) {
		got[f.Interface] = f
	}
	if b := got["br-lan"]; b.Role != Lan || b.Network != "192.168.50.0/24" {
		t.Errorf("the bridge: %+v", b)
	}
	if p := got["eth1"]; p.Role != Lan || p.Bridge != "br-lan" || !strings.HasPrefix(p.Why, "a port of br-lan") {
		t.Errorf("its port: %+v", p)
	}
	if got["lo"].Role != Internal {
		t.Errorf("lo: %+v", got["lo"])
	}
}
