// Package linuxnetinfo reads the machine's network configuration as it
// currently stands, from ip(8)'s JSON output (`ip -j addr show`, `ip -d -j
// link show`, `ip -j route show default`).
//
// This is the Linux counterpart to internal/netinfo, which read
// ifconfig(8) on OpenBSD (removed). Not a shared abstraction over both --
// the two kernels expose genuinely different information (Linux's operstate
// is not OpenBSD's "status: active", and there is no "egress group" here,
// only a routing table to ask). Written fresh, on its own terms, the same way
// internal/netinfo was written on OpenBSD's.
//
// ip(8)'s -j flag is used throughout rather than parsing the human-readable
// text: it is a real, documented, versioned JSON schema (iproute2 has shipped
// it for years), not a screen-scrape of formatting meant for a terminal. That
// is a strictly better foundation than ifconfig's text ever was, and this
// package takes advantage of it instead of imitating the old parser's shape
// out of habit.
package linuxnetinfo

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
)

// Address is one address on an interface.
type Address struct {
	Family string `json:"family"` // inet, inet6
	Addr   string `json:"addr"`
	Prefix int    `json:"prefix"`
	Scope  string `json:"scope,omitempty"`
}

// CIDR returns the address in prefix notation.
func (a Address) CIDR() string {
	return a.Addr + "/" + strconv.Itoa(a.Prefix)
}

// Network returns the address's network in prefix form -- 192.168.10.0/24
// for 192.168.10.243/24 -- which is what a firewall rule or a DHCP pool
// needs. IPv4 only; the same arithmetic internal/netinfo uses, duplicated
// rather than shared, since the two packages otherwise depend on nothing in
// common and a shared subpackage for eleven lines of bit math is not worth
// the indirection.
func (a Address) Network() string {
	if a.Family != "inet" {
		return ""
	}
	parts := strings.Split(a.Addr, ".")
	if len(parts) != 4 {
		return ""
	}
	nums := make([]int, 4)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return ""
		}
		nums[i] = n
	}
	v := uint32(nums[0])<<24 | uint32(nums[1])<<16 | uint32(nums[2])<<8 | uint32(nums[3])
	if a.Prefix < 0 || a.Prefix > 32 {
		return ""
	}
	var mask uint32
	if a.Prefix > 0 {
		mask = ^uint32(0) << uint(32-a.Prefix)
	}
	n := v & mask
	return strconv.Itoa(int(n>>24)) + "." + strconv.Itoa(int(n>>16&0xff)) + "." +
		strconv.Itoa(int(n>>8&0xff)) + "." + strconv.Itoa(int(n&0xff)) +
		"/" + strconv.Itoa(a.Prefix)
}

// Interface is one interface as the kernel has it.
type Interface struct {
	Name   string   `json:"name"`
	Index  int      `json:"index"`
	Flags  []string `json:"flags"`
	MTU    int      `json:"mtu"`
	LLAddr string   `json:"lladdr,omitempty"`

	// OperState is Linux's own carrier signal -- "UP" means a carrier is
	// actually present, not merely that the interface is administratively
	// enabled. "UNKNOWN" is what loopback and some virtual interfaces report
	// permanently, and is treated as present rather than absent: a tunnel
	// or a bridge that never reports a real carrier state is not thereby
	// down.
	OperState string `json:"operstate"`

	// Kind is ip -d's linkinfo.info_kind: "wireguard", "vlan", "bridge",
	// "veth", "bond", "dummy", "tun", "ifb", and so on for anything that is
	// not a plain physical NIC. Empty for one that ip cannot further
	// classify, which on a real machine almost always means it is real
	// hardware -- ip knows about every virtual interface type it can itself
	// create, and physical drivers do not register a kind.
	Kind string `json:"kind,omitempty"`

	// VLAN, when Kind is "vlan": the tag and the interface it rides on.
	VLANID     int    `json:"vlan_id,omitempty"`
	VLANParent string `json:"vlan_parent,omitempty"`

	// Master is the bridge this interface is a port of, "" when none
	// (1.213.1: the home network made of several ports, br-lan).
	Master string `json:"master,omitempty"`

	Addresses []Address `json:"addresses,omitempty"`

	// Egress is set separately, from the default route -- see MarkEgress --
	// not derived from anything in `ip addr`/`ip link` themselves.
	Egress bool `json:"egress,omitempty"`

	// Counters, filled in from the same `ip -j -s link show` call that
	// supplies everything else, when statistics were requested.
	BytesIn  int64 `json:"bytes_in,omitempty"`
	BytesOut int64 `json:"bytes_out,omitempty"`
}

// Up reports whether the interface is administratively enabled.
func (i *Interface) Up() bool {
	for _, f := range i.Flags {
		if f == "UP" {
			return true
		}
	}
	return false
}

// Active reports whether the link has a carrier. An interface can be
// administratively up with nothing plugged into it, which is exactly what
// operstate distinguishes: "LOWERLAYERDOWN" or "DOWN" while Flags still says
// UP means enabled but disconnected.
func (i *Interface) Active() bool {
	return i.OperState == "UP" || i.OperState == "UNKNOWN"
}

// IsWireGuard reports whether this is a wg interface, from ip's own
// classification rather than a name guess -- a wg(4)-alike interface a
// person happened to name "tunnel0" is still correctly identified, and one
// named "wg-scratch" left over from testing is correctly not.
func (i *Interface) IsWireGuard() bool { return i.Kind == "wireguard" }

// IsBridge reports whether this is a bridge: several ports as one network.
func (i *Interface) IsBridge() bool { return i.Kind == "bridge" }

// IsVLAN reports whether this interface carries a VLAN tag.
func (i *Interface) IsVLAN() bool { return i.Kind == "vlan" }

// Physical reports whether this is a real interface rather than one of the
// kernel's or a virtual subsystem's own. Anything ip -d can classify with a
// Kind is virtual by construction -- ip only reports a kind for interface
// types it knows how to create, and no physical driver registers one -- so
// this only has to name the interfaces the kernel creates by convention
// without a linkinfo kind: loopback, and the classic "lo" itself.
func (i *Interface) Physical() bool {
	if i.Kind != "" {
		return false
	}
	if i.Name == "lo" {
		return false
	}
	return true
}

// linkJSON mirrors the fields this package reads out of `ip -j addr show`
// and `ip -d -j link show`. ip prints a great deal more; unrecognised fields
// are simply not in this struct rather than guessed at, the same discipline
// internal/netinfo's line-based parser used for ifconfig's output.
type linkJSON struct {
	IfIndex   int      `json:"ifindex"`
	IfName    string   `json:"ifname"`
	Flags     []string `json:"flags"`
	MTU       int      `json:"mtu"`
	OperState string   `json:"operstate"`
	Address   string   `json:"address"`
	LinkInfo  *struct {
		InfoKind string `json:"info_kind"`
		InfoData *struct {
			ID       int    `json:"id"`
			Protocol string `json:"protocol"`
		} `json:"info_data"`
	} `json:"linkinfo"`
	Link     string `json:"link"`   // the parent interface, for a vlan/veth peer
	Master   string `json:"master"` // the bridge it is a port of
	AddrInfo []struct {
		Family    string `json:"family"`
		Local     string `json:"local"`
		PrefixLen int    `json:"prefixlen"`
		Scope     string `json:"scope"`
	} `json:"addr_info"`
	Stats64 *struct {
		RX struct {
			Bytes int64 `json:"bytes"`
		} `json:"rx"`
		TX struct {
			Bytes int64 `json:"bytes"`
		} `json:"tx"`
	} `json:"stats64"`
}

// ParseAddrShow reads the JSON from `ip -j addr show` (add `-s` for byte
// counters, `-d` for linkinfo/kind -- all three flags combine on one
// invocation: `ip -d -j -s addr show`).
func ParseAddrShow(out string) ([]Interface, error) {
	var raw []linkJSON
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, err
	}

	list := make([]Interface, 0, len(raw))
	for _, l := range raw {
		i := Interface{
			Name:      l.IfName,
			Index:     l.IfIndex,
			Flags:     l.Flags,
			MTU:       l.MTU,
			LLAddr:    l.Address,
			OperState: l.OperState,
			Master:    l.Master,
		}
		if l.LinkInfo != nil {
			i.Kind = l.LinkInfo.InfoKind
			if i.Kind == "vlan" && l.LinkInfo.InfoData != nil {
				i.VLANID = l.LinkInfo.InfoData.ID
				i.VLANParent = l.Link
			}
		}
		if l.Stats64 != nil {
			i.BytesIn = l.Stats64.RX.Bytes
			i.BytesOut = l.Stats64.TX.Bytes
		}
		for _, a := range l.AddrInfo {
			if a.Family != "inet" && a.Family != "inet6" {
				continue
			}
			addr := Address{Family: a.Family, Addr: a.Local, Prefix: a.PrefixLen, Scope: a.Scope}
			i.Addresses = append(i.Addresses, addr)
		}
		list = append(list, i)
	}

	sort.Slice(list, func(a, b int) bool { return list[a].Name < list[b].Name })
	return list, nil
}

// routeJSON mirrors one entry of `ip -j route show default`.
type routeJSON struct {
	Dst     string `json:"dst"`
	Dev     string `json:"dev"`
	Gateway string `json:"gateway"`
}

// DefaultRouteInterface returns the interface holding the default route, or
// "" if there is none. This is Linux's real, kernel-sourced answer to the
// question OpenBSD's egress group answers -- not a guess, a routing-table
// fact -- read separately from ParseAddrShow because it comes from a
// different ip subcommand and a machine can genuinely have none (a LAN-only
// appliance behind another router, mid-boot before DHCP has answered, or a
// deliberately air-gapped one).
func DefaultRouteInterface(out string) string {
	var routes []routeJSON
	if err := json.Unmarshal([]byte(out), &routes); err != nil {
		return ""
	}
	for _, r := range routes {
		if r.Dst == "default" && r.Dev != "" {
			return r.Dev
		}
	}
	return ""
}

// MarkEgress sets Egress on whichever interface in list matches egressName,
// the result of DefaultRouteInterface. Separate from parsing so that a
// caller with only one of the two ip invocations available still gets a
// consistent, if incomplete, list rather than an error.
func MarkEgress(list []Interface, egressName string) {
	if egressName == "" {
		return
	}
	for i := range list {
		if list[i].Name == egressName {
			list[i].Egress = true
		}
	}
}

/* DefaultGateway returns the address the default route points at, or "" if
 * there is none.
 *
 * Separate from DefaultRouteInterface because they answer different
 * questions and one can exist without the other: a point-to-point link has
 * a default route through a device with no gateway address at all, which is
 * why this returns "" rather than guessing at the far end.
 *
 * The reachability check uses it as the thing to contact by default: the
 * gateway is the first hop out, it is the machine's own ISP equipment
 * rather than a stranger's server, and if it does not answer then nothing
 * beyond it will either.
 */
func DefaultGateway(out string) string {
	var routes []routeJSON
	if err := json.Unmarshal([]byte(out), &routes); err != nil {
		return ""
	}
	for _, r := range routes {
		if r.Dst == "default" && r.Gateway != "" {
			return r.Gateway
		}
	}
	return ""
}
