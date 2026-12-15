package linuxnetinfo

import "strings"

// Role is what an interface appears to be for. Identical vocabulary to
// internal/netinfo's Role, deliberately: the rest of the panel (the
// dashboard, the pending band, every "which network is this" question)
// reads role names, not which OS produced them, and a wan is a wan on
// either kernel.
type Role string

const (
	Wan      Role = "wan"
	Lan      Role = "lan"
	Unused   Role = "unused"
	Internal Role = "internal"
	Tunnel   Role = "tunnel"
)

// Fact is what this package declares about an interface, for another module
// to notice. Inferred, not configured.
type Fact struct {
	Interface string `json:"interface"`
	Role      Role   `json:"role"`
	Network   string `json:"network,omitempty"`
	Address   string `json:"address,omitempty"`
	Why       string `json:"why"`

	VLANID     int    `json:"vlan_id,omitempty"`
	VLANParent string `json:"vlan_parent,omitempty"`

	// Bridge is the bridge this interface is a port of (1.213.1).
	Bridge string `json:"bridge,omitempty"`
}

// Infer works out what each interface appears to be for.
//
// The signals, in order of how much they can be trusted:
//
//   - holding the default route, read from the kernel's own routing table
//     (Interface.Egress, set by MarkEgress) -- not a guess.
//   - a private address on an interface that does not hold the default
//     route, which is what a LAN looks like. This one is a guess, and is
//     labelled as such, the same as on OpenBSD.
//   - no carrier or no address, which is not in use. Three states, not
//     two: an interface nobody has brought up, one that is up with nothing
//     plugged in, and one with a carrier and no address are different
//     facts about a machine and get different answers. Collapsing the
//     first into the second told an operator to check a cable when
//     nothing was wrong with it -- found on a real VM at 0.88.2,
//     where an unconfigured spare port reported "no carrier".
//
// A wg(4)-alike WireGuard interface is tested before the kernel's-own test,
// exactly as internal/netinfo does it and for the same reason: ip -d
// correctly reports it as a virtual interface (Physical() is false for it),
// which is true and is not the same as being one of the kernel's own
// pseudo-interfaces -- somebody configured a tunnel on purpose, and folding
// it into "Internal" would bury the most interesting interface on the page
// behind "N interfaces belonging to the kernel".
func Infer(list []Interface) []Fact {
	facts := make([]Fact, 0, len(list))
	/* A bridge with a real port in it (1.213.1): podman's, of veths,
	 * stays the kernel's own. */
	ported := map[string]bool{}
	for _, i := range list {
		if i.Master != "" && i.Physical() {
			ported[i.Master] = true
		}
	}

	for _, i := range list {
		f := Fact{Interface: i.Name, VLANID: i.VLANID, VLANParent: i.VLANParent}

		if i.IsWireGuard() {
			f.Role, f.Why = Tunnel, "a wireguard tunnel"
			if v4 := firstV4(i); v4 != nil {
				f.Address, f.Network = v4.CIDR(), v4.Network()
			}
			facts = append(facts, f)
			continue
		}

		/* A bridge is a network as much as a port is (1.213.1): the home
		 * network made of several ports is br-lan, with the address. It
		 * was taken for one of the kernel's own and hidden, and its ports,
		 * with no address of their own, read as unused. Only one with a
		 * real port in it: a container engine's bridge of virtual ports is
		 * still the kernel's business. */
		if !i.Physical() && !i.IsVLAN() && !(i.IsBridge() && ported[i.Name]) {
			f.Role, f.Why = Internal, "one of the kernel's own interfaces"
			facts = append(facts, f)
			continue
		}

		v4 := firstV4(i)
		if v4 != nil {
			f.Address, f.Network = v4.CIDR(), v4.Network()
		}

		switch {
		case i.Egress:
			f.Role = Wan
			f.Why = "holds the default route"
		case v4 == nil:
			f.Role = Unused
			switch {
			case !i.Up():
				// Administratively down: nobody has enabled it. This is
				// the commonest reason a port on an appliance is idle --
				// a spare socket nothing has been configured on -- and it
				// was previously reported as "no carrier", which sends
				// somebody to check a cable that is fine.
				f.Why = "the interface has not been brought up"
			case !i.Active():
				f.Why = "no carrier"
			default:
				f.Why = "no address configured"
			}
		case private(v4.Addr):
			f.Role = Lan
			f.Why = "a private address on an interface that does not hold the default route"
		default:
			f.Role = Unused
			f.Why = "a public address but not the default route, which the panel cannot account for"
		}
		facts = append(facts, f)
	}
	/* A port of a bridge is what the bridge is: its address is the
	 * bridge's, not its own. */
	byName := map[string]int{}
	for n := range facts {
		byName[facts[n].Interface] = n
	}
	for n, i := range list {
		if i.Master == "" || !ported[i.Master] {
			continue
		}
		f := &facts[n]
		f.Bridge = i.Master
		if b, ok := byName[i.Master]; ok && facts[b].Role != Internal {
			// Not its network: that is counted once, on the bridge.
			f.Role, f.Network, f.Address = facts[b].Role, "", ""
		}
		f.Why = "a port of " + i.Master + ", which has the address"
		if !i.Active() {
			f.Why += "; no carrier"
		}
	}
	return facts
}

func firstV4(i Interface) *Address {
	for n := range i.Addresses {
		if i.Addresses[n].Family == "inet" && !strings.HasPrefix(i.Addresses[n].Addr, "127.") {
			return &i.Addresses[n]
		}
	}
	return nil
}

// private reports whether an address is in one of the ranges reserved for
// private use. Not a judgement about safety, just about what a LAN looks
// like. Identical logic to internal/netinfo's, duplicated for the same
// reason Address.Network() is: nothing else is shared between the two
// packages, and importing one for eleven lines would create a dependency
// neither package otherwise has a reason for.
func private(addr string) bool {
	switch {
	case strings.HasPrefix(addr, "10."):
		return true
	case strings.HasPrefix(addr, "192.168."):
		return true
	case strings.HasPrefix(addr, "169.254."):
		return false // link-local means DHCP failed, not a LAN
	}
	if strings.HasPrefix(addr, "172.") {
		parts := strings.Split(addr, ".")
		if len(parts) < 2 {
			return false
		}
		second := 0
		for _, c := range parts[1] {
			if c < '0' || c > '9' {
				return false
			}
			second = second*10 + int(c-'0')
		}
		return second >= 16 && second <= 31
	}
	return false
}
