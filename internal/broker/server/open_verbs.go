package server

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
)

/* "Open to the network" (1.95.0; step 3's first stage, decided with the
 * operator at 1.94.2): what this machine accepts from the network, read
 * from the rules in force, for the Network page to show read-only.
 *
 * READ FROM THE RULES, NOT FROM WHAT MODULES DECLARE. The declarations
 * (the manifests' `provides`) only NAME ports -- 53 is "DNS" -- so a line
 * can never claim something is open that the firewall drops, or leave out
 * a port somebody opened by hand on the Firewall page. A port nobody
 * declared is shown as its number.
 *
 * ON A ROUTER each side is named (decision 11): the LAN, the internet,
 * and any other interface a rule names. A rule for every interface counts
 * on each side, which is why the internet side of the default router
 * ruleset says "ping" rather than "nothing": it answers pings, and the
 * line says what is true. A machine with no LAN interface set has one line.
 */

// OpenService names a port: the panel's own, SSH, or a module's.
type OpenService struct {
	Name  string
	Proto string // tcp, udp
	Port  int
}

// OpenItem is one thing reachable: "DNS" on 53, "ping", "port 8080/tcp".
type OpenItem struct {
	Name  string `json:"name"`
	Ports string `json:"ports,omitempty"`
	From  string `json:"from,omitempty"` // only from these addresses
}

// OpenSide is what one interface (or every interface) accepts.
type OpenSide struct {
	Iface string     `json:"iface,omitempty"` // "" for every interface
	Role  string     `json:"role"`            // lan, uplink, tunnel, other, every
	Items []OpenItem `json:"items"`
}

type openInput struct {
	rs       nftconf.Ruleset
	lan      string
	uplink   string
	tunnel   string
	services []OpenService
	panel    int
	ssh      int
}

// openToNetwork works the sides out from a ruleset's input chain.
func openToNetwork(in openInput) []OpenSide {
	names := map[string]string{}
	for _, s := range in.services {
		names[s.Proto+"/"+strconv.Itoa(s.Port)] = s.Name
	}
	panel := in.panel
	if panel == 0 {
		panel = 443
	}
	ssh := in.ssh
	if ssh == 0 {
		ssh = 22
	}
	names["tcp/"+strconv.Itoa(panel)] = "panel"
	names["tcp/80"] = "panel" // it only redirects to the panel
	names["tcp/"+strconv.Itoa(ssh)] = "SSH"

	type key struct{ iface, name, from string }
	byIface := map[string][]key{}
	ports := map[key][]string{}
	var order []string // interfaces, first seen
	var drops []nftconf.Rule

	for _, r := range in.rs.Rules {
		if r.Chain != "input" {
			continue
		}
		if r.Action == "drop" {
			drops = append(drops, r)
			continue
		}
		if r.Action != "accept" || r.Established || r.In == "lo" || isLoopback(r.From) {
			continue
		}
		if shadowed(r, drops) {
			continue
		}
		name, port := "", ""
		switch {
		case r.Proto == "icmp" || r.Proto == "icmpv6":
			name = "ping"
		case r.Proto == "" && r.Port == "":
			name = "everything"
		case r.Port == "":
			name = "all " + strings.ToUpper(r.Proto)
		default:
			port = r.Port
			if n, ok := names[r.Proto+"/"+r.Port]; ok {
				name = n
			} else {
				name, port = "port "+r.Port+"/"+r.Proto, ""
			}
		}
		from := ""
		if r.From != "" && r.From != "any" {
			from = r.From
		}
		k := key{r.In, name, from}
		if _, seen := ports[k]; !seen {
			if _, known := byIface[r.In]; !known {
				order = append(order, r.In)
			}
			byIface[r.In] = append(byIface[r.In], k)
			ports[k] = nil
		}
		if port != "" && !contains(ports[k], port) {
			ports[k] = append(ports[k], port)
		}
	}

	items := func(iface string) []OpenItem {
		out := []OpenItem{}
		for _, k := range byIface[iface] {
			out = append(out, OpenItem{Name: k.name, Ports: strings.Join(ports[k], ", "), From: k.from})
		}
		return out
	}
	/* "everything" from anywhere says it all (1.96.0): the VPN's row read
	 * "everything, ping" on the Pi, and ping is part of everything. */
	collapse := func(its []OpenItem) []OpenItem {
		for _, it := range its {
			if it.Name == "everything" && it.From == "" {
				return []OpenItem{it}
			}
		}
		return its
	}
	merged := func(iface string) []OpenItem {
		// The interface's own, then what every interface accepts, once.
		out := items(iface)
		for _, it := range items("") {
			dup := false
			for _, o := range out {
				if o.Name == it.Name && o.From == it.From {
					dup = true
				}
			}
			if !dup {
				out = append(out, it)
			}
		}
		return out
	}

	if in.lan == "" {
		// Not a router: one line, and a side for any interface a rule names.
		sides := []OpenSide{{Role: "every", Items: collapse(items(""))}}
		for _, ifc := range order {
			if ifc != "" {
				sides = append(sides, OpenSide{Iface: ifc, Role: roleOf(ifc, in), Items: collapse(items(ifc))})
			}
		}
		return sides
	}
	sides := []OpenSide{{Iface: in.lan, Role: "lan", Items: collapse(merged(in.lan))}}
	if in.uplink != "" && in.uplink != in.lan {
		sides = append(sides, OpenSide{Iface: in.uplink, Role: "uplink", Items: collapse(merged(in.uplink))})
	} else if in.uplink == "" {
		// No uplink known: what a new one would accept.
		sides = append(sides, OpenSide{Role: "uplink", Items: collapse(items(""))})
	}
	for _, ifc := range order {
		if ifc != "" && ifc != in.lan && ifc != in.uplink {
			sides = append(sides, OpenSide{Iface: ifc, Role: roleOf(ifc, in), Items: collapse(merged(ifc))})
		}
	}
	return sides
}

func roleOf(iface string, in openInput) string {
	switch iface {
	case in.lan:
		return "lan"
	case in.uplink:
		return "uplink"
	case in.tunnel:
		return "tunnel"
	}
	return "other"
}

func isLoopback(from string) bool {
	return strings.HasPrefix(from, "127.") || from == "::1" || from == "::1/128"
}

/* shadowed says whether an earlier drop rule stops everything this accept
 * would let in: a drop for any source, on the same or every interface,
 * for the same or every protocol and port. A drop for some sources only
 * (the blocklist) leaves the rest open, so it does not count. */
func shadowed(r nftconf.Rule, drops []nftconf.Rule) bool {
	for _, d := range drops {
		if d.From != "" && d.From != "any" {
			continue
		}
		if d.In != "" && d.In != r.In {
			continue
		}
		if d.Proto != "" && d.Proto != r.Proto {
			continue
		}
		if d.Port != "" && d.Port != r.Port {
			continue
		}
		return true
	}
	return false
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// registerOpenVerb adds core.firewall.open, for the Network page.
func registerOpenVerb(reg *Registry, cfg FirewallConfig, mgr *CommitManager) {
	reg.Add(&Verb{
		/* core (1.96.0), not fw: every device has a Network page, and the
		 * Firewall module can be off (decision 9) -- the base firewall is
		 * still there, and the line still says what it lets in. */
		Name:   "core.firewall.open",
		Module: "core",
		/* Not every daemon's (review L2): the rules it reads carry the
		 * addresses they admit. The web tier and the Network page. */
		CoreOnly:   true,
		AlsoFor:    []string{"net"},
		Summary:    "What this machine accepts from the network, side by side, read from the rules in force.",
		Mutates:    false,
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			if cfg.routerOff() {
				custom, err := loadHostCustom(mgr)
				if err != nil {
					return map[string]any{"unavailable": err.Error()}, nil
				}
				hostRS, _ := cfg.hostRulesetQuiet(custom)
				return map[string]any{
					"router": false,
					"sides": openToNetwork(openInput{
						rs: *hostRS, tunnel: cfg.TunnelIface,
						services: cfg.Services, panel: cfg.PanelPort, ssh: cfg.SSHPort,
					}),
				}, nil
			}
			rs, err := loadModel(mgr)
			if err != nil {
				return map[string]any{"unavailable": err.Error()}, nil
			}
			if rs == nil {
				return map[string]any{"unavailable": fmt.Sprintf(
					"the panel has no record of the firewall's rules (%s)", mgr.ModelPath())}, nil
			}
			return map[string]any{
				"router": cfg.lan() != "",
				"sides": openToNetwork(openInput{
					rs: *rs, lan: cfg.lan(), uplink: cfg.uplink(ctx), tunnel: cfg.TunnelIface,
					services: cfg.Services, panel: cfg.PanelPort, ssh: cfg.SSHPort,
				}),
			}, nil
		},
	})
}
