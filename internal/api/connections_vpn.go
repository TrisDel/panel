package api

import (
	"context"
	"net"
	"net/netip"
	"strconv"

	"panel/internal/purpose"
)

/* The VPN's devices among the connections (1.186.0; design/appliances.md,
 * decision 375). The operator, over the VPN, saw himself as "Not
 * recognised": a VPN address is on none of the house's networks, so his
 * phone opening the panel read as this panel and an address it did not
 * know. The net module now says "vpn" for a device on the VPN reaching
 * the house; here they are named after their peer and said for what they
 * are -- and the tunnel itself, WireGuard's port from outside, too. */

// vpnPeer is one peer of the VPN, as the connections need it.
type vpnPeer struct {
	Name     string
	Nets     []netip.Prefix
	Endpoint netip.AddrPort // where it was last heard from
}

// vpnInfo is the VPN as the connections need it: its port and its peers.
type vpnInfo struct {
	Port  uint16
	Peers []vpnPeer
	Own   []netip.Addr // this machine's addresses
	// Out are the tunnels dialing out, by where their far end is (1.211.0).
	Out []vpnOut
}

// vpnOut is a tunnel dialing out: its name, and its far end now.
type vpnOut struct {
	Label string
	Far   netip.AddrPort
}

// peerAt is the peer whose addresses hold a, if any.
func (v vpnInfo) peerAt(a string) (vpnPeer, bool) {
	ip, err := netip.ParseAddr(a)
	if err != nil {
		return vpnPeer{}, false
	}
	for _, p := range v.Peers {
		for _, n := range p.Nets {
			if n.Contains(ip) {
				return p, true
			}
		}
	}
	return vpnPeer{}, false
}

// isOwn is whether a is this machine.
func (v vpnInfo) isOwn(a string) bool {
	ip, err := netip.ParseAddr(a)
	if err != nil {
		return false
	}
	for _, o := range v.Own {
		if o == ip.Unmap() {
			return true
		}
	}
	return false
}

// overVPN is what a device on the VPN is doing at home, by where and the port.
func overVPN(toPanel bool, far string, port uint16) string {
	if toPanel {
		switch port {
		case 80, 443:
			return "Using the panel, over the VPN"
		case 53, 853:
			return "Asking names, over the VPN"
		case 22:
			return "SSH to the panel, over the VPN"
		case 139, 445:
			return "Using the shares, over the VPN"
		}
		return "Reaching the panel, over the VPN"
	}
	if port == 139 || port == 445 {
		return "Using the shares on " + far + ", over the VPN"
	}
	return "Reaching " + far + ", over the VPN"
}

// sayVPN names the VPN's connections: its devices, and the tunnel.
func sayVPN(conns []connView, v vpnInfo) {
	for i := range conns {
		c := &conns[i]
		switch {
		case c.Dir == "vpn":
			name := "A device on the VPN"
			if p, ok := v.peerAt(c.Device); ok && p.Name != "" {
				name = p.Name
			}
			toPanel := v.isOwn(c.Far)
			c.DeviceName = name
			c.Guess = purpose.Guess{Group: purpose.VPN, Service: "VPN", Known: true,
				Doing: overVPN(toPanel, c.Far, c.FarPort),
				Basis: name + " is on the VPN, at " + c.Device + "; port " + strconv.Itoa(int(c.FarPort)) + " " + map[bool]string{true: "of this panel", false: "at home"}[toPanel] + "."}
		case c.Dir == "out" && c.MAC == "":
			// A device on the VPN out to the internet, through home.
			if p, ok := v.peerAt(c.Device); ok && p.Name != "" {
				c.DeviceName = p.Name
			}
		case c.Dir == "self" && c.Proto == "udp" && v.Port != 0 && c.LocalPort == v.Port:
			name := ""
			if far, err := netip.ParseAddr(c.Far); err == nil {
				at := netip.AddrPortFrom(far.Unmap(), c.FarPort)
				for _, p := range v.Peers {
					if p.Endpoint == at {
						name = p.Name
					}
				}
			}
			c.Guess = purpose.Guess{Group: purpose.VPN, Service: "VPN", Known: true, Doing: "Connected to the VPN, from outside",
				Basis: "From outside to WireGuard's port on this panel, " + strconv.Itoa(int(v.Port)) + "."}
			if name != "" {
				c.DeviceName = name
				c.Guess.Basis = name + "'s VPN, from where it is now: WireGuard's port on this panel, " + strconv.Itoa(int(v.Port)) + "."
			}
		case c.Dir == "self" && c.Proto == "udp":
			/* A tunnel dialing out, carrying the devices sent over it
			 * (1.211.0): its far end, by name. */
			far, err := netip.ParseAddr(c.Far)
			if err != nil {
				continue
			}
			at := netip.AddrPortFrom(far.Unmap(), c.FarPort)
			for _, o := range v.Out {
				if o.Far == at {
					c.Guess = purpose.Guess{Group: purpose.VPN, Service: o.Label, Known: true, Doing: "The VPN tunnel " + o.Label,
						Basis: "This panel's tunnel to " + o.Label + ", at " + at.String() + ": the devices sent over it go this way.",
						About: "One of panel's own VPN tunnels, dialing out. What the devices sent over it do goes inside it, so it shows here as this one line.",
						Block: "The devices sent over this tunnel would lose the internet until it's back."}
				}
			}
		}
	}
}

// vpnOverview is the VPN module's /overview, as far as the connections read it.
type vpnOverview struct {
	Model *struct {
		ListenPort int `json:"listen_port"`
		Peers      []struct {
			Name       string   `json:"name"`
			PublicKey  string   `json:"public_key"`
			AllowedIPs []string `json:"allowed_ips"`
		} `json:"peers"`
	} `json:"model"`
	State struct {
		Interface *struct {
			ListenPort int `json:"listen_port"`
			Peers      []struct {
				PublicKey string `json:"public_key"`
				Endpoint  string `json:"endpoint"`
			} `json:"peers"`
		} `json:"interface"`
	} `json:"state"`
}

// info is the VPN as the connections need it.
func (o vpnOverview) info(own []netip.Addr) vpnInfo {
	v := vpnInfo{Own: own}
	if o.Model == nil {
		return v
	}
	v.Port = uint16(o.Model.ListenPort)
	ends := map[string]netip.AddrPort{}
	if o.State.Interface != nil {
		if o.State.Interface.ListenPort != 0 {
			v.Port = uint16(o.State.Interface.ListenPort)
		}
		for _, p := range o.State.Interface.Peers {
			if ap, err := netip.ParseAddrPort(p.Endpoint); err == nil {
				ends[p.PublicKey] = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
			}
		}
	}
	for _, p := range o.Model.Peers {
		vp := vpnPeer{Name: p.Name, Endpoint: ends[p.PublicKey]}
		for _, a := range p.AllowedIPs {
			if n, err := netip.ParsePrefix(a); err == nil {
				vp.Nets = append(vp.Nets, n)
			}
		}
		v.Peers = append(v.Peers, vp)
	}
	return v
}

// ownAddrs are this machine's addresses.
func ownAddrs() []netip.Addr {
	var out []netip.Addr
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out
}

// vpnNow is the VPN as it is now, or nothing when it is off or not answering.
func (s *Server) vpnNow(ctx context.Context) vpnInfo {
	var o vpnOverview
	if err := s.moduleGetAs(ctx, "vpn", "/overview", "vpn.access", &o); err != nil {
		return vpnInfo{Own: ownAddrs()}
	}
	v := o.info(ownAddrs())
	var ts struct {
		Tunnels []struct {
			Label string `json:"label"`
			Far   string `json:"far"`
		} `json:"tunnels"`
	}
	if s.moduleGetAs(ctx, "vpn", "/tunnels", "vpn.access", &ts) == nil {
		for _, t := range ts.Tunnels {
			if ap, err := netip.ParseAddrPort(t.Far); err == nil {
				v.Out = append(v.Out, vpnOut{Label: t.Label, Far: netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())})
			}
		}
	}
	return v
}
