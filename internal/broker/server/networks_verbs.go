package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/dnsmasqconf"
	"panel/internal/netzones"
	"panel/internal/nftconf"
)

/* The router's extra networks (1.198.0; design/appliances.md, decisions
 * 393-400): Isolated and Guest, each a VLAN of the LAN port.
 *
 * Switched on or off as one firewall change, through its window, as
 * switching Router on is: the networks wanted are written down as
 * pending, the machine made to match (their VLANs, addresses and the
 * second resolver -- netzones.Script, outside the sandbox), and the
 * ruleset with their rules committed with scope "networks". Kept, the
 * pending becomes what is kept; not kept, or put back, the pending is
 * dropped and the machine made to match what was kept. A broker that
 * restarts makes it match again -- the VLANs and the resolver are the
 * machine's state until the next boot only, made by the broker at each
 * start.
 *
 * Only while Router is on and has a LAN: off, the networks are taken
 * down (what was chosen stays, for when it is on again). */

const (
	scopeNetworks     = "networks"
	networksResolver  = "panel-networks-dns"
	networksLeaseFile = "/var/lib/misc/panel-networks.leases"
)

// networksStore is the networks as kept and as pending, in the firewall's state directory.
type networksStore struct {
	dir      string
	confPath string // the second resolver's file
	dnsmasq  string
	// run runs a script as root outside the sandbox; a test's otherwise.
	run func(ctx context.Context, script string) error

	mu sync.Mutex
	// applied is what the machine was last made to match: "" none yet.
	applied string
	// logger says when the file was found otherwise than made (1.207.0).
	logger *log.Logger
}

func newNetworksStore(dir, confPath string) *networksStore {
	if confPath == "" {
		confPath = "/etc/panel/networks-dnsmasq.conf"
	}
	return &networksStore{dir: dir, confPath: confPath, dnsmasq: "/usr/sbin/dnsmasq", run: runOutside}
}

func runOutside(ctx context.Context, script string) error {
	argv := outside([]string{"/bin/sh", "-c", script})
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}

func (n *networksStore) keptPath() string    { return filepath.Join(n.dir, "networks.json") }
func (n *networksStore) pendingPath() string { return filepath.Join(n.dir, "networks-pending.json") }
func (n *networksStore) madePath() string    { return filepath.Join(n.dir, "networks-made.json") }

func readNets(path string) ([]netzones.Network, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var nets []netzones.Network
	if json.Unmarshal(b, &nets) != nil {
		return nil, false
	}
	return nets, true
}

// kept is the networks as kept: the defaults (off) where nothing was kept.
func (n *networksStore) kept() []netzones.Network {
	if nets, ok := readNets(n.keptPath()); ok {
		return withDefaults(nets)
	}
	return netzones.Defaults()
}

// withDefaults is the networks given, and any of the defaults they lack.
func withDefaults(nets []netzones.Network) []netzones.Network {
	out := append([]netzones.Network{}, nets...)
	for _, d := range netzones.Defaults() {
		found := false
		for _, x := range out {
			found = found || x.ID == d.ID
		}
		if !found {
			out = append(out, d)
		}
	}
	return out
}

// current is the networks as the ruleset is rendered: pending, else kept.
func (n *networksStore) current() []netzones.Network {
	if nets, ok := readNets(n.pendingPath()); ok {
		return withDefaults(nets)
	}
	return n.kept()
}

func (n *networksStore) pending() bool {
	_, err := os.Stat(n.pendingPath())
	return err == nil
}

// zones is what the firewall renders for the networks on, on lan.
func (n *networksStore) zones(lan string) []nftconf.Zone {
	if n == nil || lan == "" {
		return nil
	}
	var out []nftconf.Zone
	for _, x := range netzones.On(n.current()) {
		ifc := x.Iface(lan)
		if ifc == "" {
			continue
		}
		z := nftconf.Zone{ID: x.ID, Iface: ifc, Subnet: x.Prefix().String(), Addr: x.Addr, HomeMayReach: x.HomeMayReach()}
		if x.ID == netzones.Isolated {
			for _, a := range n.allows() {
				z.Allow = append(z.Allow, nftconf.ZoneAllow{MAC: a.MAC, To: a.To})
			}
		}
		out = append(out, z)
	}
	return out
}

/* match makes the machine run nets on lan (none when lan is ""): their
 * VLANs, addresses and the second resolver, and takes away the VLANs it
 * made before that are not wanted now. Done again only when what is
 * wanted changed, or force. */
func (n *networksStore) match(ctx context.Context, nets []netzones.Network, lan string, up netzones.Upstream, force bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	want := []netzones.Network{}
	if lan != "" {
		want = netzones.On(nets)
	}
	key, _ := json.Marshal(struct {
		Nets []netzones.Network
		Lan  string
		Up   netzones.Upstream
	}{want, lan, up})
	/* The file as it should be now (1.207.0): the same key, but the file
	 * on disk otherwise -- the operator's Isolated network had a resolver
	 * answering DNS on its address, where Unbound answers, and dnsmasq
	 * restarted every three seconds, 4,220 times, failing to get port 53
	 * -- is made again, not left because nothing seemed to change. */
	conf := ""
	if len(want) > 0 {
		c, err := netzones.ResolverConf(want, lan, up, networksLeaseFile)
		if err != nil {
			return err
		}
		conf = c
	}
	if !force && string(key) == n.applied {
		if conf == "" {
			return nil
		}
		b, err := os.ReadFile(n.confPath)
		/* Only a file read and found otherwise, or gone, is made again:
		 * one the broker can't read (its sandbox) is left as made, or the
		 * networks' DHCP would be restarted on every look. */
		if (err == nil && string(b) == conf) || (err != nil && !os.IsNotExist(err)) {
			return nil
		}
		if n.applied != "" && n.logger != nil {
			n.logger.Printf("WARNING: the Isolated and Guest networks' resolver was not as it should be (%s); set up again", n.confPath)
		}
	}
	// The VLANs made before and not wanted now.
	var made []string
	if b, err := os.ReadFile(n.madePath()); err == nil {
		json.Unmarshal(b, &made)
	}
	keep := map[string]bool{}
	for _, x := range want {
		keep[x.Iface(lan)] = true
	}
	var gone []string
	for _, m := range made {
		if !keep[m] {
			gone = append(gone, m)
		}
	}
	if len(want) == 0 && len(gone) == 0 && n.applied == "" && len(made) == 0 {
		n.applied = string(key)
		return nil // nothing ever made, nothing wanted: nothing to run
	}
	script := netzones.Script(want, lan, gone, n.confPath, conf, networksResolver, n.dnsmasq)
	if err := n.run(ctx, script); err != nil {
		return fmt.Errorf("the networks could not be set up: %w", err)
	}
	now := []string{}
	for _, x := range want {
		now = append(now, x.Iface(lan))
	}
	b, _ := json.Marshal(now)
	if err := installFile(n.madePath(), b, 0o600); err != nil {
		return err
	}
	n.applied = string(key)
	return nil
}

// networksView is a network as core.networks.state says it.
type networksView struct {
	netzones.Network
	Name   string `json:"name"`
	Iface  string `json:"iface,omitempty"`
	Subnet string `json:"subnet"`
	From   string `json:"pool_from"`
	To     string `json:"pool_to"`
}

/* upstreamOf is where the home's resolver asks, its blocklist and its
 * device script: the second resolver does the same. */
func (cfg FirewallConfig) upstreamOf() netzones.Upstream {
	var up netzones.Upstream
	if cfg.DHCP == nil {
		return up
	}
	body, ok := cfg.DHCP.Settings()
	if !ok {
		return up
	}
	var m dnsmasqconf.Config
	if json.Unmarshal([]byte(body), &m) != nil {
		return up
	}
	if m.Encrypted {
		up.Servers = []string{dnsmasqconf.EncryptedServer}
	} else {
		up.Servers = m.Upstreams
	}
	up.Blocklist, up.Script, up.ScriptUser = m.BlocklistFile, m.DeviceScript, m.DeviceScriptUser
	up.DHCPOnly = BehindUnbound() // Unbound answers these networks too (1.201.0)
	return up
}

// netsLAN is the LAN the networks run on: Router's, while Router is on.
func (cfg FirewallConfig) netsLAN() string {
	if cfg.routerOff() {
		return ""
	}
	return cfg.lan()
}

/* matchNetworks makes the machine match the networks as the ruleset now
 * has them; logged, not returned: called where nothing waits for it. */
func (cfg FirewallConfig) matchNetworks(ctx context.Context, why string) {
	if cfg.Nets == nil {
		return
	}
	if err := cfg.Nets.match(ctx, cfg.Nets.current(), cfg.netsLAN(), cfg.upstreamOf(), false); err != nil && cfg.Logger != nil {
		cfg.Logger.Printf("WARNING: networks (%s): %v", why, err)
	}
}

/* networksSettled is told how a networks change ended: kept, the pending
 * networks are the kept ones; not kept, they are dropped and the machine
 * goes back to the kept ones. */
func (cfg FirewallConfig) networksSettled(confirmed bool) {
	n := cfg.Nets
	if n == nil {
		return
	}
	if confirmed {
		if b, err := os.ReadFile(n.pendingPath()); err == nil {
			if err := installFile(n.keptPath(), b, 0o600); err != nil && cfg.Logger != nil {
				cfg.Logger.Printf("WARNING: the networks kept could not be written down: %v", err)
			}
		}
	}
	os.Remove(n.pendingPath())
	cfg.matchNetworks(context.Background(), "a change settled")
}

/* settleNetworksAtStart: a pending networks change with no firewall change
 * waiting for it was settled while the broker was down -- undone, since
 * a kept one would have been written down. Then the machine is made to
 * match, as at every start. */
func settleNetworksAtStart(mgr *CommitManager, cfg FirewallConfig) {
	n := cfg.Nets
	if n == nil {
		return
	}
	if n.pending() {
		if p := mgr.Pending(); p == nil || p.Scope != scopeNetworks {
			os.Remove(n.pendingPath())
		}
	}
	if err := n.match(context.Background(), n.current(), cfg.netsLAN(), cfg.upstreamOf(), true); err != nil && cfg.Logger != nil {
		cfg.Logger.Printf("WARNING: networks at start: %v", err)
	}
}

// registerNetworksVerbs adds core.networks.state and core.networks.set.
func registerNetworksVerbs(reg *Registry, cfg FirewallConfig, mgr *CommitManager, rm *routerModule) {
	n := cfg.Nets
	reg.Add(&Verb{
		Name: "core.networks.state", Module: "core", CoreOnly: true,
		Summary: "The router's networks besides Home -- Isolated and Guest -- and whether each is on.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			lan, lanAddr := cfg.lan(), ""
			if cfg.Roles != nil {
				lanAddr = cfg.Roles.LanAddr()
			}
			out := []networksView{}
			for _, x := range n.current() {
				v := networksView{Network: x, Name: netzones.Name(x.ID), Iface: x.Iface(lan), Subnet: x.Prefix().String()}
				v.From, v.To = x.Pool()
				out = append(out, v)
			}
			why := ""
			switch {
			case cfg.routerOff():
				why = "Router is off: the networks run only while this machine is the router."
			case lan == "":
				why = "Router has no home network port yet."
			case netzones.Defaults()[0].Iface(lan) == "":
				why = "The home network's port, " + lan + ", cannot carry tagged networks."
			}
			return map[string]any{"networks": out, "lan": lan, "lan_addr": lanAddr, "unavailable": why,
				"pending": n.pending()}, nil
		},
	})
	type setArgs struct {
		ID string `json:"id"`
		On *bool  `json:"on"`
	}
	reg.Add(&Verb{
		Name: "core.networks.set", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Switch the Isolated or the Guest network on or off, to be kept or undone.",
		Validate: func(raw json.RawMessage) error {
			var a setArgs
			if json.Unmarshal(raw, &a) != nil || a.On == nil || (a.ID != netzones.Isolated && a.ID != netzones.Guest) {
				return proto.Errorf(proto.CodeBadArgs, "which network (isolated or guest), and on or off?")
			}
			return nil
		},
		Detail: func(raw json.RawMessage) string {
			var a setArgs
			json.Unmarshal(raw, &a)
			if a.On != nil && *a.On {
				return "the " + netzones.Name(a.ID) + " network switched on"
			}
			return "the " + netzones.Name(a.ID) + " network switched off"
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a setArgs
			json.Unmarshal(req.Args, &a)
			lan := cfg.lan()
			switch {
			case cfg.routerOff():
				return map[string]any{"ok": false, "problem": "Router is off: switch it on first"}, nil
			case lan == "":
				return map[string]any{"ok": false, "problem": "Router has no home network port yet"}, nil
			case rm != nil && rm.busy():
				return map[string]any{"ok": false, "problem": "a Router switch is still being settled; try again in a moment"}, nil
			case mgr.Pending() != nil:
				return map[string]any{"ok": false, "problem": "a firewall change is waiting to be kept or undone; keep it or put it back first"}, nil
			}
			nets := n.kept()
			changed := false
			for i := range nets {
				if nets[i].ID == a.ID && nets[i].On != *a.On {
					nets[i].On, changed = *a.On, true
				}
			}
			if !changed {
				return map[string]any{"ok": false, "problem": "it is so already"}, nil
			}
			if nets[0].Iface(lan) == "" {
				return map[string]any{"ok": false, "problem": "the home network's port, " + lan + ", cannot carry tagged networks"}, nil
			}
			lanAddr := ""
			if cfg.Roles != nil {
				lanAddr = cfg.Roles.LanAddr()
			}
			if err := netzones.Check(nets, lanAddr); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			b, _ := json.Marshal(nets)
			if err := installFile(n.pendingPath(), b, 0o600); err != nil {
				return nil, err
			}
			fail := func(problem string) (any, error) {
				os.Remove(n.pendingPath())
				cfg.matchNetworks(context.Background(), "a change refused")
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			mctx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			if err := n.match(mctx, nets, lan, cfg.upstreamOf(), false); err != nil {
				return fail(err.Error())
			}
			rs, err := loadModel(mgr)
			if err != nil {
				return fail(err.Error())
			}
			if rs == nil {
				rs = nftconf.DayZero(cfg.PanelPort, cfg.SSHPort, lan)
			}
			body, err := cfg.withLocal(rs).RenderFor(time.Now(), cfg.exits(cfg.uplink(ctx))...)
			if err != nil {
				return fail(err.Error())
			}
			note := "the " + netzones.Name(a.ID) + " network switched off"
			if *a.On {
				note = "the " + netzones.Name(a.ID) + " network switched on"
			}
			info, err := mgr.CommitWith(body, CommitOpts{Actor: req.Actor.User, Note: note, Scope: scopeNetworks,
				Window: DefaultConfirmWindow * 2,
				Precondition: func() error {
					if cfg.routerOff() {
						return fmt.Errorf("Router is off")
					}
					return nil
				}})
			if err != nil {
				return fail(err.Error())
			}
			return map[string]any{"ok": true, "pending": info}, nil
		},
	})
}

/* Exceptions and no internet (1.198.1; decisions 393 and 398): an isolated
 * device allowed to one home device (a hub to the NAS, a TV to the media
 * box), and a device of any network with no internet (a camera). Both
 * widen nothing that could cut anybody off, so they apply at once, the
 * firewall rendered again -- no window. */

// allowEntry is one exception as kept.
type allowEntry struct {
	MAC  string `json:"mac"`
	To   string `json:"to"`
	Name string `json:"name,omitempty"` // the home device's, for the page
	By   string `json:"by,omitempty"`
}

// offEntry is one device with no internet.
type offEntry struct {
	MAC string    `json:"mac"`
	At  time.Time `json:"at"`
	By  string    `json:"by,omitempty"`
}

func (n *networksStore) allowPath() string   { return filepath.Join(n.dir, "networks-allow.json") }
func (n *networksStore) offlinePath() string { return filepath.Join(n.dir, "offline.json") }

func (n *networksStore) allows() []allowEntry {
	var out []allowEntry
	if b, err := os.ReadFile(n.allowPath()); err == nil {
		json.Unmarshal(b, &out)
	}
	return out
}

func (n *networksStore) offline() []offEntry {
	var out []offEntry
	if b, err := os.ReadFile(n.offlinePath()); err == nil {
		json.Unmarshal(b, &out)
	}
	return out
}

// OfflineMACs is the devices with no internet.
func (n *networksStore) OfflineMACs() []string {
	if n == nil {
		return nil
	}
	var out []string
	for _, e := range n.offline() {
		out = append(out, e.MAC)
	}
	return out
}

func (cfg FirewallConfig) offlineMACs() []string { return cfg.Nets.OfflineMACs() }

// netsMACRE is a hardware address as kept.
var netsMACRE = pauseMACRE

func registerNetworkExtras(reg *Registry, cfg FirewallConfig) {
	n := cfg.Nets
	rerender := func(ctx context.Context, what, by string) {
		if cfg.Gate != nil {
			cfg.Gate.Changed(ctx, what, by)
		}
	}
	type allowArgs struct {
		MAC  string `json:"mac"`
		To   string `json:"to"`
		Name string `json:"name"`
		On   *bool  `json:"on"`
	}
	parseAllow := func(raw json.RawMessage) (allowArgs, error) {
		var a allowArgs
		if json.Unmarshal(raw, &a) != nil || a.On == nil {
			return a, proto.Errorf(proto.CodeBadArgs, "a device, a home device's address, and on or off")
		}
		a.MAC = strings.ToLower(strings.TrimSpace(a.MAC))
		if !netsMACRE.MatchString(a.MAC) {
			return a, proto.Errorf(proto.CodeBadArgs, "that is not a device's hardware address")
		}
		ip, err := netipParse4(a.To)
		if err != nil {
			return a, proto.Errorf(proto.CodeBadArgs, "the home device's address is an IPv4 address on the home network")
		}
		a.To = ip
		if len(a.Name) > 60 || strings.ContainsAny(a.Name, "\n\r") {
			a.Name = ""
		}
		return a, nil
	}
	reg.Add(&Verb{
		Name: "core.networks.allow", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Let one device on the Isolated network reach one home device, or take that away.",
		Validate: func(raw json.RawMessage) error {
			_, err := parseAllow(raw)
			return err
		},
		Detail: func(raw json.RawMessage) string {
			a, _ := parseAllow(raw)
			if a.On != nil && *a.On {
				return a.MAC + " may reach " + a.To
			}
			return a.MAC + " may no longer reach " + a.To
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parseAllow(req.Args)
			if err != nil {
				return nil, err
			}
			if cfg.Roles != nil {
				if home := cfg.Roles.LanAddr(); home != "" && !sameSlash24(home, a.To) {
					return map[string]any{"ok": false, "problem": a.To + " is not on the home network"}, nil
				}
			}
			n.mu.Lock()
			list := n.allows()
			out := list[:0:0]
			for _, e := range list {
				if e.MAC != a.MAC || e.To != a.To {
					out = append(out, e)
				}
			}
			if *a.On {
				if len(out) >= 32 {
					n.mu.Unlock()
					return map[string]any{"ok": false, "problem": "at most 32 exceptions"}, nil
				}
				out = append(out, allowEntry{MAC: a.MAC, To: a.To, Name: a.Name, By: req.Actor.User})
			}
			b, _ := json.Marshal(out)
			err = installFile(n.allowPath(), b, 0o600)
			n.mu.Unlock()
			if err != nil {
				return nil, err
			}
			if *a.On {
				rerender(ctx, a.MAC+" can reach "+a.To+" at home", req.Actor.User)
			} else {
				rerender(ctx, a.MAC+" can't reach "+a.To+" at home any more", req.Actor.User)
			}
			return map[string]any{"ok": true}, nil
		},
	})
	type offArgs struct {
		MAC string `json:"mac"`
		Off *bool  `json:"off"`
	}
	parseOff := func(raw json.RawMessage) (offArgs, error) {
		var a offArgs
		if json.Unmarshal(raw, &a) != nil || a.Off == nil {
			return a, proto.Errorf(proto.CodeBadArgs, "a device, and whether its internet is off")
		}
		a.MAC = strings.ToLower(strings.TrimSpace(a.MAC))
		if !netsMACRE.MatchString(a.MAC) {
			return a, proto.Errorf(proto.CodeBadArgs, "that is not a device's hardware address")
		}
		return a, nil
	}
	reg.Add(&Verb{
		Name: "core.offline.state", Module: "core", CoreOnly: true, HighVolume: true,
		Summary: "The devices with no internet, and the Isolated network's exceptions.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			off, allow := n.offline(), n.allows()
			if off == nil {
				off = []offEntry{}
			}
			if allow == nil {
				allow = []allowEntry{}
			}
			isolated := ""
			for _, x := range netzones.On(n.current()) {
				if x.ID == netzones.Isolated && cfg.netsLAN() != "" {
					isolated = x.Prefix().String()
				}
			}
			return map[string]any{"available": cfg.RoutesDevices(), "offline": off, "allow": allow, "isolated": isolated}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.offline.set", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Take a device's internet away until it is given back, or give it back.",
		Validate: func(raw json.RawMessage) error {
			_, err := parseOff(raw)
			return err
		},
		Detail: func(raw json.RawMessage) string {
			a, _ := parseOff(raw)
			if a.Off != nil && *a.Off {
				return "no internet for " + a.MAC
			}
			return "the internet back for " + a.MAC
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parseOff(req.Args)
			if err != nil {
				return nil, err
			}
			if !cfg.RoutesDevices() {
				return map[string]any{"ok": false, "problem": "this machine does not route the devices' traffic: Router is off"}, nil
			}
			n.mu.Lock()
			list := n.offline()
			out := list[:0:0]
			for _, e := range list {
				if e.MAC != a.MAC {
					out = append(out, e)
				}
			}
			if *a.Off {
				out = append(out, offEntry{MAC: a.MAC, At: time.Now().UTC(), By: req.Actor.User})
			}
			b, _ := json.Marshal(out)
			err = installFile(n.offlinePath(), b, 0o600)
			n.mu.Unlock()
			if err != nil {
				return nil, err
			}
			if *a.Off {
				rerender(ctx, "the internet switched off for good for "+a.MAC, req.Actor.User)
			} else {
				rerender(ctx, "the internet switched back on for "+a.MAC, req.Actor.User)
			}
			return map[string]any{"ok": true}, nil
		},
	})
	/* For the net module's casting relay (1.198.1): the home's port and the
	 * Isolated network's, while it is on. */
	reg.Add(&Verb{
		Name: "net.networks", Module: "net", HighVolume: true,
		Summary: "The home network's port, and the Isolated network's while it is on, for the casting relay.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			lan := cfg.netsLAN()
			out := map[string]any{"lan": lan, "isolated": ""}
			if lan != "" {
				for _, x := range netzones.On(n.current()) {
					if x.ID == netzones.Isolated {
						out["isolated"] = x.Iface(lan)
					}
				}
			}
			return out, nil
		},
	})
}

// netipParse4 is a private IPv4 address, as text.
func netipParse4(s string) (string, error) {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || !a.Is4() || !a.IsPrivate() {
		return "", fmt.Errorf("not a private IPv4 address")
	}
	return a.String(), nil
}
