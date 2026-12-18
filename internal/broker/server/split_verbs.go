package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"panel/internal/wgconf"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nftsplit"
)

/* Split tunnelling: which clients go over the tunnel.
 *
 * Sharing masquerades every LAN client out of the tunnel, which is
 * all-or-nothing. This chooses. Three pieces have to agree:
 *
 *   the model     a list of client addresses, on disk
 *   nftsplit      marks those addresses' packets
 *   ip rule/route sends marked packets out the tunnel
 *
 * # NO CONFIRM WINDOW, DELIBERATELY
 *
 * The firewall and the interfaces arm a rollback because a bad commit can
 * take away the connection you are making it over. This cannot: it moves
 * OTHER machines' traffic, and the panel is reached from the LAN over a
 * path this never touches. Adding a countdown would be the panel asking
 * somebody to confirm something that cannot lock them out, which is the
 * cry-wolf the band exists not to be.
 *
 * Putting your OWN address on the list is the exception, and the verb
 * refuses it rather than leaving somebody to find out.
 */

// SplitConfig is what the split-tunnelling verbs need.
type SplitConfig struct {
	// StateDir holds the model.
	StateDir string
	// NftPath and IPPath are the tools; empty means look on PATH.
	NftPath string
	/* SysNet is where a tunnel's size is read, /sys/class/net/<iface>/mtu.
	 * Empty means that. For tests. */
	SysNet string
	IPPath string
	// TunnelIface is where marked traffic goes.
	TunnelIface string
	Logger      *log.Logger

	/* WGConfPath is the tunnel's configuration, read to find the far
	 * end's address.
	 *
	 * The endpoint is needed so traffic to it can be kept OFF the tunnel
	 * -- see applySplitRouting. Read at apply time rather than stored: a
	 * provider that moves its endpoint would otherwise leave an exception
	 * pointing at an address nobody uses, and the failure would be a
	 * tunnel that stops working for no visible reason.
	 */
	WGConfPath string

	/* Apply installs a new tunnel configuration.
	 *
	 * A function rather than a path, so this subject does not write
	 * another's file: it hands the rendered body to the VPN commit
	 * manager, which validates, installs and restarts exactly as the VPN
	 * page's own save does. The boundary is kept and the work still gets
	 * done, which is the shape I should have reached for first instead of
	 * telling the user to edit a config.
	 */
	Apply func(ctx context.Context, body string) error

	/* ExportClear receives a function that removes split tunnelling
	 * completely -- marking rules, routing table and rule, the reverse-path
	 * relaxation, and the saved choice -- reporting whether there was any.
	 * For deleting the tunnel (vpn.tunnel.delete, 1.91.12), the mirror of
	 * Apply: the VPN subject cannot reach this one's state otherwise.
	 *
	 * It does NOT hand the tunnel's routing back to wg-quick, which is what
	 * turning split off from the page does (setTunnelRouting): that commits
	 * the tunnel's file, and the tunnel is about to stop existing. */
	ExportClear func(func(ctx context.Context) (bool, error))

	/* Gate says whether the VPN module is enabled (1.92.0). While it is
	 * not, split tunnelling is neither applied at start nor put back by
	 * the reconciler: the tunnel it routes into has been taken down on
	 * purpose, and the saved choice waits for the module to come back.
	 * Nil means always enabled. */
	Gate *ModuleGate

	/* ExportPause receives two functions for the VPN's disable and enable
	 * hooks: pause removes split tunnelling from the kernel and KEEPS the
	 * saved choice; resume applies the saved choice again. Unlike
	 * ExportClear, nothing about what was chosen is lost. */
	ExportPause func(pause, resume func(ctx context.Context) error)

	/* Extra are the tunnels after the first (1.211.0; split_tunnels.go),
	 * each with its own devices. ApplyFor installs a configuration for one
	 * of them, as Apply does for the first; ExportClearFor and
	 * ExportPauseFor hand out ExportClear's and ExportPause's work for any
	 * tunnel by its interface. */
	Extra          []SplitTunnel
	ApplyFor       func(ctx context.Context, iface, body string) error
	ExportClearFor func(func(ctx context.Context, iface string) (bool, error))
	ExportPauseFor func(pause, resume func(ctx context.Context, iface string) error)

	// slot and set: this tunnel's own, filled in by newSplitSet.
	slot nftsplit.Slot
	set  *splitTunnels
}

// relax is relaxReversePathFilter, through the set when there is one.
func (c SplitConfig) relax(on bool) error {
	if c.set != nil {
		return c.set.relax(c.TunnelIface, on)
	}
	return relaxReversePathFilter(c.TunnelIface, on)
}

// allEndpoints is every tunnel's far ends, or this one's alone.
func (c SplitConfig) allEndpoints() []string {
	if c.set != nil {
		return c.set.endpoints()
	}
	return c.Endpoints()
}

/* WgManagesRoutes reports whether wg-quick will install its own routing
 * for this tunnel.
 *
 * THIS IS WHY SELECTING DEVICES DID NOTHING.
 *
 * With AllowedIPs 0.0.0.0/0, wg-quick does not merely add a route -- it
 * installs a policy rule of its own:
 *
 *     ip rule add not fwmark 51820 table 51820
 *
 * "anything not already marked as mine goes down the tunnel", which is
 * every packet from every device. A user selected one client and found
 * the router and both clients all leaving by the VPN.
 *
 * The panel's rules sit at priority 9999 and 10000 and are consulted
 * first, but an unmarked packet matches neither and falls past them to
 * wg-quick's. There is no priority that fixes this: the two are trying
 * to answer the same question differently, and only one of them can.
 *
 * `Table = off` in [Interface] tells wg-quick to bring the interface up
 * and leave routing alone, which is what makes room for choosing.
 */
func (c SplitConfig) WgManagesRoutes() bool {
	if c.WGConfPath == "" {
		return false
	}
	b, err := os.ReadFile(c.WGConfPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(line), "table") {
			continue
		}
		if _, val, ok := strings.Cut(line, "="); ok {
			v := strings.ToLower(strings.TrimSpace(val))
			if v == "off" {
				return false
			}
		}
	}
	/* No `Table` line means the default, which is that wg-quick manages
	 * routing -- and with a 0.0.0.0/0 peer that means all of it. */
	return true
}

/* CarriesEverything reports whether some peer accepts 0.0.0.0/0.
 *
 * THIS IS WHAT MAKES A DEFAULT ROUTE INTO THE TUNNEL LEGAL.
 *
 * WireGuard routes by cryptokey: a packet handed to wg0 whose destination
 * is in no peer's AllowedIPs has no peer to encrypt it for, so the kernel
 * drops it and returns an error to the sender immediately.
 *
 * Table 51821's default sends EVERYTHING to the tunnel. Against a peer
 * with `AllowedIPs = 10.0.8.0/24, 1.0.0.1/32` that means handing wg0
 * traffic it will not carry, and every connection from a selected device
 * fails in about a millisecond -- which is what a real machine did, and
 * the panel had installed that route without ever looking at what the
 * tunnel accepts.
 */
func (c SplitConfig) CarriesEverything() bool {
	if c.WGConfPath == "" {
		return false
	}
	b, err := os.ReadFile(c.WGConfPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(line), "allowedips") {
			continue
		}
		_, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		for _, part := range strings.Split(val, ",") {
			part = strings.TrimSpace(part)
			/* Parsed, not string-compared: ::/0 is the same claim for
			 * IPv6, and a prefix of length zero is the definition of
			 * "everything" whatever it is written as. */
			pre, perr := netip.ParsePrefix(part)
			if perr == nil && pre.Bits() == 0 {
				return true
			}
		}
	}
	return false
}

/* Tunnelled returns what the tunnel does carry, for saying so.
 *
 * A refusal that names the prefixes is a refusal somebody can act on:
 * either widen AllowedIPs at both ends, or accept that the tunnel is for
 * those networks and not for general traffic.
 */
func (c SplitConfig) Tunnelled() []string {
	if c.WGConfPath == "" {
		return nil
	}
	b, err := os.ReadFile(c.WGConfPath)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(line), "allowedips") {
			continue
		}
		if _, val, ok := strings.Cut(line, "="); ok {
			for _, part := range strings.Split(val, ",") {
				if part = strings.TrimSpace(part); part != "" {
					out = append(out, part)
				}
			}
		}
	}
	return out
}

/* Endpoints returns the addresses of the tunnel's far ends.
 *
 * Resolved here because the configuration may name a host rather than an
 * address, and an exception route needs an address. A name that does not
 * resolve yields nothing, which leaves the exception off -- the tunnel
 * usually still works, because the main table has a route to the server,
 * and if it loops the log says why.
 */
func (c SplitConfig) Endpoints() []string {
	if c.WGConfPath == "" {
		return nil
	}
	b, err := os.ReadFile(c.WGConfPath)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(line), "endpoint") {
			continue
		}
		_, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		host, _, err := splitHostPort(strings.TrimSpace(val))
		if err != nil || host == "" {
			continue
		}
		if _, perr := netip.ParseAddr(host); perr == nil {
			out = append(out, host)
			continue
		}
		/* A name. Resolved once, and every address it has -- a provider
		 * behind more than one is common, and an exception for only the
		 * first would loop on the others. */
		addrs, lerr := net.LookupHost(host)
		if lerr != nil {
			continue
		}
		for _, a := range addrs {
			if ip, perr := netip.ParseAddr(a); perr == nil && ip.Is4() {
				out = append(out, a)
			}
		}
	}
	return out
}

type splitModel struct {
	// Addresses are the clients routed over the tunnel.
	Addresses []string `json:"addresses"`
	// Enabled is whether any of it is applied.
	//
	// Separate from an empty list so somebody can turn it off and keep
	// the list -- switching it back on should not mean typing every
	// address again.
	Enabled bool `json:"enabled"`

	/* Router is whether this machine's OWN traffic goes over the tunnel.
	 *
	 * Separate from the device list because it is a different mechanism:
	 * a client's packets are forwarded and marked in prerouting, and
	 * locally-generated packets never traverse prerouting at all. They
	 * need the output chain.
	 *
	 * And a different decision. Sending the router itself over the tunnel
	 * means its DNS lookups, its upgrade downloads and its own
	 * reachability check go through somebody else's network -- which is
	 * sometimes exactly what is wanted and never something to assume.
	 */
	Router bool `json:"router"`
}

func splitModelPath(dir string) string { return filepath.Join(dir, "split.json") }

func loadSplit(dir string) splitModel {
	var m splitModel
	b, err := os.ReadFile(splitModelPath(dir))
	if err != nil {
		return m
	}
	json.Unmarshal(b, &m)
	return m
}

func saveSplit(dir string, m splitModel) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(splitModelPath(dir), b, 0o600)
}

/* applySplit installs the model, or removes everything when it is off.
 *
 * Both halves or neither: marking without routing sends marked packets
 * to an empty table, and routing without marking is a rule nothing
 * matches. A half-applied split is a network where some traffic
 * disappears.
 */
func applySplit(ctx context.Context, cfg SplitConfig, m splitModel) error {
	nft := cfg.NftPath
	if nft == "" {
		nft = "nft"
	}

	if !m.Enabled || (len(m.Addresses) == 0 && !m.Router) {
		exec.CommandContext(ctx, nft, "delete", "table", "inet", cfg.slot.TableName()).Run()
		clearSplitRoutingFor(ctx, cfg.IPPath, cfg.slot)
		// And the reverse-path relaxation, which was only for this.
		cfg.relax(false)
		return nil
	}

	/* Every tunnel's far ends, not only this one's (1.211.0): this
	 * appliance sent over this tunnel must not send another tunnel's own
	 * packets into it. */
	endpoints := cfg.allEndpoints()
	body, err := cfg.slot.RenderFor(cfg.TunnelIface, m.Addresses, m.Router, endpoints, time.Now())
	if err != nil {
		return err
	}

	/* Routing first, then marking.
	 *
	 * A marked packet with no rule to catch it is routed normally, which
	 * is the state it was already in -- harmless. A rule with no marking
	 * is equally harmless. Doing routing first means the window between
	 * the two is the harmless direction either way, and the first marked
	 * packet already has somewhere to go.
	 */
	/* Before the routing, because a rule that sends replies somewhere the
	 * kernel then discards is worse than no rule. See
	 * relaxReversePathFilter. */
	if err := cfg.relax(true); err != nil {
		return err
	}

	if err := applySplitRoutingFor(ctx, cfg.IPPath, cfg.slot, cfg.TunnelIface,
		endpoints); err != nil {
		return err
	}

	cmd := exec.CommandContext(ctx, nft, "-f", "-")
	cmd.Stdin = strings.NewReader(body)
	if out, err := cmd.CombinedOutput(); err != nil {
		/* The marking failed, so take the routing back out: leaving the
		 * rule behind would be the half-applied state this is written to
		 * avoid. */
		clearSplitRoutingFor(ctx, cfg.IPPath, cfg.slot)
		return proto.Errorf(proto.CodeFailed, "loading the marking rules: %s",
			strings.TrimSpace(string(out)))
	}
	return nil
}

// RegisterSplitVerbs adds the split-tunnelling verbs.
func RegisterSplitVerbs(reg *Registry, cfg SplitConfig) error {
	needs := []UnveilPath{{Path: cfg.StateDir, Perms: "rwc"}}
	set := newSplitTunnels(cfg)
	active := func(m splitModel) bool { return m.Enabled && (len(m.Addresses) > 0 || m.Router) }

	clear := func(ctx context.Context, t SplitConfig) (bool, error) {
		_, statErr := os.Stat(splitModelPath(t.StateDir))
		had := statErr == nil
		// applySplit with an empty model is "off": it removes the
		// marking table, the routing and the rp_filter relaxation.
		if err := applySplit(ctx, t, splitModel{}); err != nil {
			return had, err
		}
		if err := os.Remove(splitModelPath(t.StateDir)); err != nil &&
			!errors.Is(err, os.ErrNotExist) {
			return had, err
		}
		return had, nil
	}
	pause := func(ctx context.Context, t SplitConfig) error { return applySplit(ctx, t, splitModel{}) }
	resume := func(ctx context.Context, t SplitConfig) error {
		/* Every tunnel that comes up is fitted, devices ticked or not
		 * (1.228.1). */
		if err := applyClamp(ctx, t); err != nil {
			t.Logger.Printf("WARNING: tunnel %s: fitting connections to its size: %v", t.TunnelIface, err)
		}
		m := loadSplit(t.StateDir)
		if !active(m) {
			return nil
		}
		return applySplit(ctx, t, m)
	}
	byIface := func(iface string, fn func(SplitConfig) error) error {
		t, ok := set.pick(iface)
		if !ok {
			return nil // A tunnel split tunnelling doesn't know carries nobody.
		}
		return fn(t)
	}
	if cfg.ExportClear != nil {
		cfg.ExportClear(func(ctx context.Context) (bool, error) { return clear(ctx, set.tunnels[0]) })
	}
	if cfg.ExportClearFor != nil {
		cfg.ExportClearFor(func(ctx context.Context, iface string) (bool, error) {
			t, ok := set.pick(iface)
			if !ok {
				return false, nil
			}
			return clear(ctx, t)
		})
	}

	/* Applied at registration, which is broker start.
	 *
	 * The rule and the routing table are kernel state, not files, so they
	 * are gone after a reboot. Re-applied here for the same reason the
	 * firewall and ip_forward are: a configuration that only works until
	 * the power goes out is worse than one that never worked, because it
	 * was tested.
	 */
	if cfg.ExportPause != nil {
		cfg.ExportPause(
			func(ctx context.Context) error { return pause(ctx, set.tunnels[0]) },
			func(ctx context.Context) error { return resume(ctx, set.tunnels[0]) })
	}
	if cfg.ExportPauseFor != nil {
		cfg.ExportPauseFor(
			func(ctx context.Context, iface string) error {
				return byIface(iface, func(t SplitConfig) error { return pause(ctx, t) })
			},
			func(ctx context.Context, iface string) error {
				return byIface(iface, func(t SplitConfig) error { return resume(ctx, t) })
			})
	}

	for _, t := range set.tunnels {
		if cfg.Gate.Enabled("vpn") {
			if err := applyClamp(context.Background(), t); err != nil {
				cfg.Logger.Printf("WARNING: tunnel %s: fitting connections to its size: %v", t.TunnelIface, err)
			}
		}
		m := loadSplit(t.StateDir)
		if !active(m) {
			continue
		}
		if !cfg.Gate.Enabled("vpn") {
			cfg.Logger.Printf("split tunnelling (%s): not applied, because the VPN module is disabled", t.TunnelIface)
			continue
		}
		if err := applySplit(context.Background(), t, m); err != nil {
			cfg.Logger.Printf("WARNING: split tunnelling (%s) is configured but did not apply: %v", t.TunnelIface, err)
		} else {
			cfg.Logger.Printf("split tunnelling: %d client(s) routed out %s", len(m.Addresses), t.TunnelIface)
		}
	}

	/* Put back when it goes away.
	 *
	 * Table 23895's route is `default dev wg0`. When wg0 disappears the
	 * kernel removes that route, and nothing used to put it back: the
	 * routing was applied at broker start and on save, and neither
	 * happens when a tunnel flaps, is restarted by hand, or is
	 * reconfigured. Split tunnelling would stop with no error anywhere --
	 * selected devices quietly back on the uplink, which is the failure
	 * somebody discovers weeks later by checking their public address.
	 *
	 * A reconcile rather than a hook on the VPN subject: the tunnel can
	 * go down for reasons the panel never hears about, and the question
	 * "is what I asked for still installed" has one answer whatever the
	 * cause. Every tunnel's, since 1.211.0, each by its own slot.
	 *
	 * Thirty seconds. The window in which it is broken matters more than
	 * the cost of two cheap reads -- `ip rule show` and `ip route show`,
	 * no forks per client and nothing written unless something is
	 * actually missing.
	 */
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for range t.C {
			// Disabled on purpose; see SplitConfig.Gate.
			if !cfg.Gate.Enabled("vpn") {
				continue
			}
			for _, tc := range set.tunnels {
				reconcileSplit(tc, loadSplit(tc.StateDir))
				ensureClamp(tc)
			}
		}
	}()

	reg.Add(&Verb{
		Name:    "vpn.split.get",
		Module:  "vpn",
		Summary: "Which clients are routed over a tunnel.",
		Needs:   needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				Tunnel string `json:"tunnel"`
			}
			json.Unmarshal(req.Args, &a)
			tc, ok := set.pick(a.Tunnel)
			if !ok {
				return nil, proto.Errorf(proto.CodeBadArgs, "there is no tunnel %q", a.Tunnel)
			}
			m := loadSplit(tc.StateDir)
			haveRule, dev := splitRoutingStateFor(ctx, tc.IPPath, tc.slot)
			return map[string]any{
				"addresses": m.Addresses,
				"enabled":   m.Enabled,
				"router":    m.Router,
				"tunnel":    tc.TunnelIface,
				/* The far ends kept off the tunnel, so the page can say
				 * whether the exception exists -- without it a tunnel
				 * with AllowedIPs 0.0.0.0/0 loops, and nothing else would
				 * explain why. */
				"endpoints": tc.Endpoints(),
				/* What is actually installed, beside what was asked for.
				 * They disagree when the tunnel was down at boot or
				 * something else removed the rule, and that is exactly
				 * when somebody is looking. */
				"routing_live": haveRule,
				"routing_dev":  dev,
				/* Whether this tunnel can carry general traffic at all,
				 * so the page says so BEFORE somebody selects a device
				 * and watches it lose the internet. */
				"carries_everything": tc.CarriesEverything(),
				"tunnelled":          tc.Tunnelled(),
				/* So the page can say WHY choosing would do nothing,
				 * before somebody chooses and watches every device leave
				 * by the tunnel. */
				"wg_manages_routes": tc.WgManagesRoutes(),
				/* Which devices the other tunnels carry (1.211.0), so the
				 * page can say a device is on another one before it is
				 * moved from there. */
				"others": set.others(tc.TunnelIface),
			}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "vpn.split.set",
		Module:  "vpn",
		Summary: "Choose which clients are routed over a tunnel.",
		Mutates: true,
		Needs:   needs,
		Validate: func(args json.RawMessage) error {
			var a struct {
				Addresses []string `json:"addresses"`
			}
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "args must be an object")
			}
			for _, s := range a.Addresses {
				s = strings.TrimSpace(s)
				if s == "" {
					continue
				}
				if _, err := netip.ParseAddr(s); err != nil {
					if _, perr := netip.ParsePrefix(s); perr != nil {
						return proto.Errorf(proto.CodeBadArgs,
							"%q is not an address or a prefix", s)
					}
				}
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				Tunnel    string   `json:"tunnel"`
				Addresses []string `json:"addresses"`
				Enabled   *bool    `json:"enabled"`
				/* Pointer, so "not mentioned" and "turn it off" are
				 * different -- the same reason the peer edit uses one for
				 * keepalive. */
				Router *bool `json:"router"`
			}
			json.Unmarshal(req.Args, &a)
			tc, ok := set.pick(a.Tunnel)
			if !ok {
				return map[string]any{"ok": false, "problems": []string{"there is no tunnel " + a.Tunnel}}, nil
			}

			m := loadSplit(tc.StateDir)
			if a.Enabled != nil {
				m.Enabled = *a.Enabled
			}
			if a.Router != nil {
				m.Router = *a.Router
			}
			if a.Addresses != nil {
				clean := make([]string, 0, len(a.Addresses))
				for _, s := range a.Addresses {
					if s = strings.TrimSpace(s); s != "" {
						clean = append(clean, s)
					}
				}
				m.Addresses = clean
			}

			/* Refused rather than allowed and regretted.
			 *
			 * Putting the address the panel is being reached from on the
			 * list moves that connection into the tunnel mid-request. If
			 * the tunnel is down, or the far end does not route back, the
			 * panel becomes unreachable from the machine that just asked
			 * for it -- and there is no confirm window here to undo it,
			 * because nothing else this verb does can lock anybody out.
			 */
			if m.Enabled && req.Actor.RemoteAddr != "" {
				host := req.Actor.RemoteAddr
				if h, _, err := splitHostPort(host); err == nil {
					host = h
				}
				for _, s := range m.Addresses {
					if s == host {
						return map[string]any{"ok": false, "problems": []string{
							"that is the address you are reached from; routing it " +
								"over the tunnel would cut this connection, and there " +
								"is no rollback here to undo it",
						}}, nil
					}
				}
			}

			/* The panel sets `Table = off` itself.
			 *
			 * This used to REFUSE and tell somebody to add the line by
			 * hand. That was the appliance knowing exactly what to do and
			 * declining to do it, on the grounds that the tunnel's
			 * configuration belongs to a different subject -- which is a
			 * fact about how this is built, not a reason to hand the user
			 * a config file.
			 *
			 * Both directions, because they have to move together: `off`
			 * with no split rules means nothing goes over the tunnel at
			 * all, so turning split tunnelling off must give the routing
			 * back to wg-quick in the same step. Not for a tunnel after
			 * the first (1.211.0): those always leave routing to the
			 * panel, and carry only the devices chosen for them.
			 */
			wantPanelRoutes := active(m) || tc.slot != 0
			if err := setTunnelRouting(ctx, tc, wantPanelRoutes); err != nil {
				return map[string]any{"ok": false, "problems": []string{
					"the tunnel's routing could not be handed over: " + err.Error(),
				}}, nil
			}

			/* A tunnel that does not carry a default cannot be a
			 * default route. See CarriesEverything. */
			if active(m) && !tc.CarriesEverything() {
				carries := tc.Tunnelled()
				msg := "this tunnel does not carry general traffic, so sending " +
					"devices over it would break them"
				if len(carries) > 0 {
					msg += ": it accepts only " + strings.Join(carries, ", ") +
						". Add 0.0.0.0/0 to the peer's allowed addresses at both " +
						"ends to route everything through it"
				}
				return map[string]any{"ok": false, "problems": []string{msg}}, nil
			}

			/* Routing this machine with no known endpoint is refused.
			 *
			 * The endpoint is what keeps WireGuard's own packets off the
			 * tunnel. Without it the output chain marks them, they are
			 * routed into the tunnel they build, the handshake stops, and
			 * the machine loses every route at once -- including the one
			 * the panel is being reached over.
			 */
			if m.Enabled && m.Router && len(tc.Endpoints()) == 0 {
				return map[string]any{"ok": false, "problems": []string{
					"this appliance cannot be routed over the tunnel until the " +
						"tunnel's endpoint is known: without it the tunnel's own " +
						"traffic would be routed into itself and the tunnel would stop",
				}}, nil
			}

			/* One tunnel at a time (1.211.0): what this one now has, the
			 * others give up first -- so a device is never marked for two,
			 * and this appliance never sent two ways at once. */
			moved, problems := set.takeFrom(ctx, tc.TunnelIface, m)
			if len(problems) > 0 {
				return map[string]any{"ok": false, "problems": append([]string{
					"another tunnel could not give up a device first"}, problems...)}, nil
			}

			if err := applySplit(ctx, tc, m); err != nil {
				return map[string]any{"ok": false, "problems": []string{err.Error()}}, nil
			}
			if err := saveSplit(tc.StateDir, m); err != nil {
				/* Live but not saved: say so rather than reporting
				 * success, or a reboot would silently undo it. */
				return map[string]any{"ok": false, "problems": []string{
					"the change is live but was not saved, so a restart undoes it: " + err.Error(),
				}}, nil
			}
			return map[string]any{"ok": true, "addresses": m.Addresses,
				"enabled": m.Enabled, "router": m.Router, "tunnel": tc.TunnelIface, "moved": moved}, nil
		},
	})
	return nil
}

/* reconcileSplit puts one tunnel's split tunnelling back when the kernel
 * has lost it: see the reconcile in RegisterSplitVerbs. */
func reconcileSplit(cfg SplitConfig, m splitModel) {
	if !m.Enabled || (len(m.Addresses) == 0 && !m.Router) {
		return
	}
	haveRule, dev := splitRoutingStateFor(context.Background(), cfg.IPPath, cfg.slot)
	ok := haveRule && dev == cfg.TunnelIface

	/* The endpoint exception too, which goes stale differently.
	 *
	 * It is written as `via <gateway>`, read from the main table
	 * when the split was applied. A DHCP renewal with a new
	 * gateway leaves it pointing at an address that is no longer
	 * a router -- and then a selected client addressing the VPN
	 * server directly has its packets sent nowhere, which is a
	 * small effect and a very confusing one.
	 */
	if ok {
		if via, _ := defaultVia(context.Background(), cfg.IPPath); via != "" {
			if !endpointRoutesViaFor(context.Background(), cfg.IPPath, cfg.slot, via) {
				ok = false
			}
		}
	}
	if ok {
		return
	}
	/* Only when the tunnel is actually there. Re-applying against
	 * a missing interface would fail every thirty seconds and
	 * fill the log with a problem nobody can act on until the
	 * tunnel returns. */
	if _, err := os.Stat("/sys/class/net/" + cfg.TunnelIface); err != nil {
		return
	}
	if err := applySplit(context.Background(), cfg, m); err != nil {
		cfg.Logger.Printf("WARNING: split tunnelling went away and could not "+
			"be put back: %v", err)
		return
	}
	cfg.Logger.Printf("split tunnelling was missing and has been re-applied "+
		"(%d client(s) out %s)", len(m.Addresses), cfg.TunnelIface)
}

// splitHostPort is net.SplitHostPort, named here so the import list of
// this file stays about what it does.
func splitHostPort(s string) (string, string, error) {
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return s, "", os.ErrInvalid
	}
	return strings.Trim(s[:i], "[]"), s[i+1:], nil
}

/* setTunnelRouting hands the tunnel's routing to the panel, or back.
 *
 * `Table = off` in [Interface] stops wg-quick installing routes, which is
 * what makes choosing devices possible: with its default, wg-quick adds
 * `ip rule add not fwmark 51820 table 51820` for a 0.0.0.0/0 peer and
 * every unmarked packet goes down the tunnel whatever the panel marks.
 *
 * Applied through the SAME commit path the VPN page uses -- load, edit,
 * render, install -- rather than by editing the file. The confirm window
 * is skipped: a rollback here would undo the routing change while leaving
 * the split rules in place, which is the half-applied state this is meant
 * to prevent, and the panel is not reached over the tunnel.
 */
func setTunnelRouting(ctx context.Context, cfg SplitConfig, panelRoutes bool) error {
	if cfg.WGConfPath == "" || cfg.Apply == nil {
		// No tunnel to adjust. Not an error: split tunnelling with no
		// tunnel configured is a list nobody is on.
		return nil
	}
	body, err := os.ReadFile(cfg.WGConfPath)
	if err != nil {
		return nil
	}
	parsed, err := wgconf.Parse(string(body))
	if err != nil || parsed == nil {
		return fmt.Errorf("the tunnel configuration could not be read")
	}
	if parsed.Config.PanelRoutes == panelRoutes {
		// Already as it should be. Nothing is rewritten and the tunnel is
		// not restarted for a change that is not one.
		return nil
	}
	/* The interface name is the FILENAME, not anything in the file, so
	 * Parse cannot know it and Validate refuses a model without one.
	 * Supplied from the config, which is where the panel keeps it. */
	parsed.Config.Interface = cfg.TunnelIface
	parsed.Config.PanelRoutes = panelRoutes

	next, err := parsed.Config.Render(time.Now())
	if err != nil {
		return err
	}
	return cfg.Apply(ctx, next)
}

/* endpointRoutesVia reports whether the tunnel's exception routes still
 * point at the current gateway.
 *
 * The exception keeps traffic to the VPN server off the tunnel, and it
 * names a gateway read when the split was applied. An uplink that renews
 * with a different one leaves it stale, which nothing else would notice.
 */
func endpointRoutesVia(ctx context.Context, ipBin, via string) bool {
	return endpointRoutesViaFor(ctx, ipBin, 0, via)
}

// endpointRoutesViaFor is endpointRoutesVia for one tunnel's slot.
func endpointRoutesViaFor(ctx context.Context, ipBin string, slot nftsplit.Slot, via string) bool {
	if ipBin == "" {
		ipBin = "ip"
	}
	out, err := exec.CommandContext(ctx, ipBin, "route", "show",
		"table", strconv.Itoa(slot.Table())).Output()
	if err != nil {
		return true // Cannot tell; do not churn on a read that failed.
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "default") || strings.TrimSpace(line) == "" {
			continue
		}
		/* A non-default route in this table is an endpoint exception.
		 * If any names a different gateway, the set is stale. */
		if strings.Contains(line, " via ") && !strings.Contains(line, " via "+via+" ") {
			return false
		}
	}
	return true
}

/* The fitting of TCP connections to a tunnel's packet size (1.228.1):
 * nftsplit.RenderClamp, one table per tunnel, loaded whenever the tunnel
 * comes up and put back by the thirty-second look when it goes missing or
 * the tunnel's size changes. clampHave is what was loaded, by table. */
var (
	clampMu   sync.Mutex
	clampHave = map[string]string{}
)

// tunnelMTU is the tunnel's packet size, and false when it isn't up.
func tunnelMTU(cfg SplitConfig) (int, bool) {
	dir := cfg.SysNet
	if dir == "" {
		dir = "/sys/class/net"
	}
	b, err := os.ReadFile(filepath.Join(dir, cfg.TunnelIface, "mtu"))
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return n, err == nil
}

/* applyClamp loads the tunnel's table. Nothing to do while the tunnel
 * isn't up: the size is the interface's, and what it would match isn't
 * there. */
func applyClamp(ctx context.Context, cfg SplitConfig) error {
	if cfg.TunnelIface == "" {
		return nil
	}
	mtu, up := tunnelMTU(cfg)
	if !up {
		return nil
	}
	body, err := cfg.slot.RenderClamp(cfg.TunnelIface, mtu, time.Now())
	if err != nil {
		return err
	}
	nft := cfg.NftPath
	if nft == "" {
		nft = "nft"
	}
	clampMu.Lock()
	defer clampMu.Unlock()
	cmd := exec.CommandContext(ctx, nft, "-f", "-")
	cmd.Stdin = strings.NewReader(body)
	if out, err := cmd.CombinedOutput(); err != nil {
		delete(clampHave, cfg.slot.ClampTableName())
		return proto.Errorf(proto.CodeFailed, "loading the size rules: %s", strings.TrimSpace(string(out)))
	}
	clampHave[cfg.slot.ClampTableName()] = fmt.Sprintf("%s %d", cfg.TunnelIface, mtu)
	return nil
}

/* ensureClamp is the thirty-second look: loads the table again only if
 * the tunnel is up and the table is missing or was loaded for another
 * size. One `nft list` a tunnel, nothing written otherwise. */
func ensureClamp(cfg SplitConfig) {
	if cfg.TunnelIface == "" {
		return
	}
	mtu, up := tunnelMTU(cfg)
	if !up {
		return
	}
	name := cfg.slot.ClampTableName()
	nft := cfg.NftPath
	if nft == "" {
		nft = "nft"
	}
	clampMu.Lock()
	had := clampHave[name]
	clampMu.Unlock()
	there := exec.Command(nft, "list", "table", "inet", name).Run() == nil
	if there && had == fmt.Sprintf("%s %d", cfg.TunnelIface, mtu) {
		return
	}
	if err := applyClamp(context.Background(), cfg); err != nil {
		cfg.Logger.Printf("WARNING: tunnel %s: fitting connections to its size: %v", cfg.TunnelIface, err)
		return
	}
	cfg.Logger.Printf("tunnel %s: connections fitted to its size (%d)", cfg.TunnelIface, mtu)
}
