//go:build linux

/* Package netwatch hears the kernel say what changed on the network
 * (1.100.0; design/appliances.md, decision 40 B): a cable in or out, an
 * address gained or lost, the default route going or coming back, a
 * device appearing in or leaving the neighbour table -- as it happens,
 * from rtnetlink, rather than by reading everything again on a timer and
 * comparing.
 *
 * The kernel tells more than changed: a Wi-Fi interface re-announces
 * itself on every scan, an IPv6 address on every lifetime refresh, a
 * neighbour on every step REACHABLE -> STALE -> DELAY. So the package
 * keeps what it last knew (State) and reports only a real difference --
 * which is also how it resynchronises when the kernel says it dropped
 * messages (ENOBUFS): read everything, compare, report the difference.
 */
package netwatch

import (
	"encoding/binary"
	"net"
	"sort"
	"strconv"
	"syscall"
)

// Change is one thing that is different now.
type Change struct {
	Kind   string `json:"kind"` // "link", "address", "route", "neighbour"
	Iface  string `json:"iface,omitempty"`
	Family int    `json:"family,omitempty"` // syscall.AF_INET or AF_INET6

	// link: carrier and administratively up, now.
	Up bool `json:"up,omitempty"`
	// link: an interface not there before, or one that went.
	New  bool `json:"new,omitempty"`
	Gone bool `json:"gone,omitempty"`

	// address: the address and its prefix; route: the gateway.
	Addr   string `json:"addr,omitempty"`
	Prefix int    `json:"prefix,omitempty"`
	// address, route, neighbour: appeared (true) or went (false).
	Added bool `json:"added,omitempty"`
	// route: how many default routes of this family there are now.
	Remaining int `json:"remaining,omitempty"`

	// neighbour: the device's hardware address.
	MAC string `json:"mac,omitempty"`
}

type link struct {
	name string
	up   bool
}

// State is what the kernel last said.
type State struct {
	links    map[int32]link
	addrs    map[string]addrKey // "idx|addr/prefix"
	defaults map[string]routeKey
	neigh    map[string]string // "idx|ip" -> mac, present entries only
}

type addrKey struct {
	idx    int32
	family int
	addr   string
	prefix int
}

type routeKey struct {
	family int
	gw     string
	oif    int32
}

// NewState is an empty state.
func NewState() *State {
	return &State{links: map[int32]link{}, addrs: map[string]addrKey{},
		defaults: map[string]routeKey{}, neigh: map[string]string{}}
}

func (s *State) name(idx int32) string {
	if l, ok := s.links[idx]; ok {
		return l.name
	}
	return "if" + strconv.Itoa(int(idx))
}

// Linux's values, spelled out: syscall has no names for some of them.
const (
	iffUp      = 0x1
	iffLowerUp = 0x10000

	iflaIfname = 3

	ifaAddress = 1
	ifaLocal   = 2

	rtaDst      = 1
	rtaOif      = 4
	rtaGateway  = 5
	rtaPriority = 6
	rtaTable    = 15
	rtTableMain = 254
	rtnUnicast  = 1

	ndaDst    = 1
	ndaLladdr = 2

	nudIncomplete = 0x01
	nudFailed     = 0x20
	nudNoarp      = 0x40
	nudNone       = 0x00

	// Multicast groups (RTMGRP_*).
	grpLink      = 0x1
	grpNeigh     = 0x4
	grpIPv4Addr  = 0x10
	grpIPv4Route = 0x40
	grpIPv6Addr  = 0x100
	grpIPv6Route = 0x400
)

type attr struct {
	typ uint16
	val []byte
}

func attrs(b []byte) []attr {
	var out []attr
	for len(b) >= 4 {
		l := int(binary.NativeEndian.Uint16(b[0:2]))
		t := binary.NativeEndian.Uint16(b[2:4]) & 0x3fff
		if l < 4 || l > len(b) {
			break
		}
		out = append(out, attr{typ: t, val: b[4:l]})
		al := (l + 3) &^ 3
		if al > len(b) {
			break
		}
		b = b[al:]
	}
	return out
}

func ipString(b []byte) string {
	switch len(b) {
	case 4, 16:
		return net.IP(b).String()
	}
	return ""
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

/* Apply takes one message and says what it changed. With report false
 * (reading the whole table at the start) it records and says nothing. */
func (s *State) Apply(m syscall.NetlinkMessage, report bool) []Change {
	var out []Change
	emit := func(c Change) {
		if report {
			out = append(out, c)
		}
	}
	d := m.Data
	switch m.Header.Type {
	case syscall.RTM_NEWLINK, syscall.RTM_DELLINK:
		if len(d) < syscall.SizeofIfInfomsg {
			return nil
		}
		/* The bridge's own word about a port (family AF_BRIDGE): a port
		 * leaving a bridge is an RTM_DELLINK of this family for an
		 * interface that is still there -- every hostapd restart takes
		 * wlan0 out of the bridge and puts it back. */
		if d[0] == syscall.AF_BRIDGE {
			return nil
		}
		idx := int32(binary.NativeEndian.Uint32(d[4:8]))
		flags := binary.NativeEndian.Uint32(d[8:12])
		name := ""
		for _, a := range attrs(d[syscall.SizeofIfInfomsg:]) {
			if a.typ == iflaIfname {
				name = cstr(a.val)
			}
		}
		was, had := s.links[idx]
		if name == "" {
			name = was.name
		}
		if m.Header.Type == syscall.RTM_DELLINK {
			if had {
				delete(s.links, idx)
				emit(Change{Kind: "link", Iface: name, Gone: true})
			}
			return out
		}
		up := flags&iffUp != 0 && flags&iffLowerUp != 0
		s.links[idx] = link{name: name, up: up}
		switch {
		case !had:
			emit(Change{Kind: "link", Iface: name, Up: up, New: true})
		case was.up != up:
			emit(Change{Kind: "link", Iface: name, Up: up})
		}
	case syscall.RTM_NEWADDR, syscall.RTM_DELADDR:
		if len(d) < syscall.SizeofIfAddrmsg {
			return nil
		}
		family := int(d[0])
		prefix := int(d[1])
		idx := int32(binary.NativeEndian.Uint32(d[4:8]))
		var addr, local string
		for _, a := range attrs(d[syscall.SizeofIfAddrmsg:]) {
			switch a.typ {
			case ifaAddress:
				addr = ipString(a.val)
			case ifaLocal:
				local = ipString(a.val)
			}
		}
		// For IPv4 IFA_LOCAL is the interface's own address; IFA_ADDRESS
		// is the peer's on a point-to-point link.
		if local != "" {
			addr = local
		}
		if addr == "" {
			return nil
		}
		k := addrKey{idx: idx, family: family, addr: addr, prefix: prefix}
		key := strconv.Itoa(int(idx)) + "|" + addr + "/" + strconv.Itoa(prefix)
		_, had := s.addrs[key]
		if m.Header.Type == syscall.RTM_DELADDR {
			if had {
				delete(s.addrs, key)
				emit(Change{Kind: "address", Iface: s.name(idx), Family: family, Addr: addr, Prefix: prefix})
			}
			return out
		}
		if !had {
			s.addrs[key] = k
			emit(Change{Kind: "address", Iface: s.name(idx), Family: family, Addr: addr, Prefix: prefix, Added: true})
		}
	case syscall.RTM_NEWROUTE, syscall.RTM_DELROUTE:
		if len(d) < syscall.SizeofRtMsg {
			return nil
		}
		family := int(d[0])
		dstLen := d[1]
		table := uint32(d[4])
		typ := d[7]
		var gw string
		var oif int32
		var metric uint32
		hasDst := false
		for _, a := range attrs(d[syscall.SizeofRtMsg:]) {
			switch a.typ {
			case rtaDst:
				hasDst = true
			case rtaGateway:
				gw = ipString(a.val)
			case rtaOif:
				if len(a.val) >= 4 {
					oif = int32(binary.NativeEndian.Uint32(a.val))
				}
			case rtaTable:
				if len(a.val) >= 4 {
					table = binary.NativeEndian.Uint32(a.val)
				}
			case rtaPriority:
				if len(a.val) >= 4 {
					metric = binary.NativeEndian.Uint32(a.val)
				}
			}
		}
		// The default route of the main table: the way out.
		if dstLen != 0 || hasDst || table != rtTableMain || typ != rtnUnicast {
			return nil
		}
		k := routeKey{family: family, gw: gw, oif: oif}
		/* With its metric: a route put back with another metric is added
		 * before the old one is taken away, and two routes told apart
		 * only by the gateway would be one -- leaving none. */
		key := strconv.Itoa(family) + "|" + gw + "|" + strconv.Itoa(int(oif)) + "|" + strconv.FormatUint(uint64(metric), 10)
		_, had := s.defaults[key]
		if m.Header.Type == syscall.RTM_DELROUTE {
			if had {
				delete(s.defaults, key)
				emit(Change{Kind: "route", Iface: s.name(oif), Family: family, Addr: gw,
					Remaining: s.countDefaults(family)})
			}
			return out
		}
		if !had {
			s.defaults[key] = k
			emit(Change{Kind: "route", Iface: s.name(oif), Family: family, Addr: gw, Added: true,
				Remaining: s.countDefaults(family)})
		}
	case syscall.RTM_NEWNEIGH, syscall.RTM_DELNEIGH:
		if len(d) < 12 {
			return nil
		}
		idx := int32(binary.NativeEndian.Uint32(d[4:8]))
		state := binary.NativeEndian.Uint16(d[8:10])
		var ip, mac string
		for _, a := range attrs(d[12:]) {
			switch a.typ {
			case ndaDst:
				ip = ipString(a.val)
			case ndaLladdr:
				if len(a.val) == 6 {
					mac = net.HardwareAddr(a.val).String()
				}
			}
		}
		if ip == "" {
			return nil
		}
		key := strconv.Itoa(int(idx)) + "|" + ip
		/* A device: a unicast hardware address the kernel has heard from.
		 * Not a NOARP entry, and not a multicast or broadcast address
		 * (01:00:5e:..., 33:33:..., ff:ff:...), which are no device. */
		unicast := len(mac) >= 2 && func() bool {
			b, err := strconv.ParseUint(mac[:2], 16, 8)
			return err == nil && b&1 == 0
		}()
		present := m.Header.Type == syscall.RTM_NEWNEIGH && unicast && mac != "00:00:00:00:00:00" &&
			state&(nudIncomplete|nudFailed|nudNoarp) == 0 && state != nudNone
		before := s.macPresent()
		if present {
			s.neigh[key] = mac
		} else if old, ok := s.neigh[key]; ok {
			delete(s.neigh, key)
			if mac == "" {
				mac = old
			}
		}
		after := s.macPresent()
		for _, c := range diffMACs(before, after) {
			c.Iface = s.name(idx)
			emit(c)
		}
	}
	return out
}

func (s *State) countDefaults(family int) int {
	n := 0
	for _, r := range s.defaults {
		if r.family == family {
			n++
		}
	}
	return n
}

func (s *State) macPresent() map[string]bool {
	m := map[string]bool{}
	for _, mac := range s.neigh {
		m[mac] = true
	}
	return m
}

func diffMACs(before, after map[string]bool) []Change {
	var out []Change
	for mac := range after {
		if !before[mac] {
			out = append(out, Change{Kind: "neighbour", MAC: mac, Added: true})
		}
	}
	for mac := range before {
		if !after[mac] {
			out = append(out, Change{Kind: "neighbour", MAC: mac})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MAC < out[j].MAC })
	return out
}

/* Diff is what differs between an old state and a new one read whole --
 * the resynchronisation after the kernel dropped messages. */
func Diff(old, now *State) []Change {
	var out []Change
	for idx, l := range now.links {
		o, had := old.links[idx]
		switch {
		case !had:
			out = append(out, Change{Kind: "link", Iface: l.name, Up: l.up, New: true})
		case o.up != l.up:
			out = append(out, Change{Kind: "link", Iface: l.name, Up: l.up})
		}
	}
	for idx, l := range old.links {
		if _, ok := now.links[idx]; !ok {
			out = append(out, Change{Kind: "link", Iface: l.name, Gone: true})
		}
	}
	for key, a := range now.addrs {
		if _, ok := old.addrs[key]; !ok {
			out = append(out, Change{Kind: "address", Iface: now.name(a.idx), Family: a.family, Addr: a.addr, Prefix: a.prefix, Added: true})
		}
	}
	for key, a := range old.addrs {
		if _, ok := now.addrs[key]; !ok {
			out = append(out, Change{Kind: "address", Iface: old.name(a.idx), Family: a.family, Addr: a.addr, Prefix: a.prefix})
		}
	}
	for key, r := range now.defaults {
		if _, ok := old.defaults[key]; !ok {
			out = append(out, Change{Kind: "route", Iface: now.name(r.oif), Family: r.family, Addr: r.gw, Added: true,
				Remaining: now.countDefaults(r.family)})
		}
	}
	for key, r := range old.defaults {
		if _, ok := now.defaults[key]; !ok {
			out = append(out, Change{Kind: "route", Iface: old.name(r.oif), Family: r.family, Addr: r.gw,
				Remaining: now.countDefaults(r.family)})
		}
	}
	out = append(out, diffMACs(old.macPresent(), now.macPresent())...)
	return out
}
