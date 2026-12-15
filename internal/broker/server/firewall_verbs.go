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
	"sync/atomic"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/linuxnetinfo"
	"panel/internal/netzones"
	"panel/internal/nftconf"
)

/* ManagedTable is the nftables table the firewall owns.
 *
 * nftconf.Ruleset.TableName is a field and defaults to this, so in
 * principle a ruleset could name another table -- and then RemoveCmd below
 * would delete a table that was not the one loaded, leaving the real
 * ruleset in the kernel. Nothing in the panel offers a way to change it,
 * so rather than thread the name through the manager (which is configured
 * once, before any ruleset exists) this is fixed and the render verb
 * refuses a model that disagrees with it. One name, in one place, that the
 * page can also be told.
 */
const ManagedTable = "filter"

// FirewallConfig configures the nftables verbs.
type FirewallConfig struct {
	// ConfPath is the file the panel owns and nft(8) loads. Not
	// /etc/nftables.nft: an appliance whose firewall the panel manages
	// should have one file that is plainly the panel's, so that a person
	// reading the machine can tell what wrote it.
	ConfPath string
	// StateDir holds the previous ruleset while a commit is unconfirmed.
	StateDir string
	// NftPath is the nft binary. A field rather than a constant so a test
	// can point it at something that records what it was asked to do.
	NftPath string
	// The ports the day-zero ruleset must leave open. Wrong here and a
	// fresh appliance answers on neither, which is the one mistake this
	// whole subject exists to avoid.
	PanelPort int
	SSHPort   int
	/* LanIface is the interface the appliance's own services -- DHCP and
	 * DNS -- are offered on. The day-zero ruleset opens them there and
	 * nowhere else: a DHCP server reachable from the uplink hands
	 * addresses to the internet, and a resolver reachable from the uplink
	 * is an open resolver.
	 *
	 * From configuration rather than asked of the net module: the broker
	 * is the privileged tier and modules call it, not the other way round.
	 * Empty leaves those rules out entirely, which costs a fresh appliance
	 * its DHCP until it is set -- deliberately the safer of the two
	 * failures. */
	LanIface string

	/* WanIface is the uplink as panel.conf names it (1.91.11), which is
	 * what the share rule masquerades out of. Empty falls back to the
	 * interface holding the default route -- see uplink. */
	WanIface string

	/* TunnelIface is the WireGuard interface, so sharing masquerades out
	 * of it as well as out of the uplink.
	 *
	 * Without it a LAN client's packet to the far end of the tunnel
	 * leaves wg0 with its own 192.168.x.x source: the route is right, the
	 * forward chain accepts it, and the far end has no way to reply
	 * because it has never heard of that network. The ping goes out and
	 * nothing comes back, which is what a real machine did.
	 *
	 * The uplink gets masqueraded for exactly this reason. A tunnel is
	 * another way off this box, and the reasoning does not change because
	 * the interface is virtual.
	 */
	TunnelIface string
	/* ExtraTunnels are the tunnels after the first (1.211.0): sharing
	 * masquerades out of each of them too, for the devices sent over it. */
	ExtraTunnels []string
	/* Roles, when set, is LanIface and WanIface as they are now (1.97.0):
	 * switching Router on chooses a LAN port while the broker runs. */
	Roles *NetRoles
	/* Services names the ports modules declare (their manifests'
	 * `provides`), for "Open to the network" (1.95.0). Naming only: what
	 * is open is read from the rules. */
	Services []OpenService
	/* Gate says whether Router and the Firewall module are on (1.96.0):
	 * with Router off the machine runs the base firewall (hostfw.go).
	 * Nil, or no Router module, is a router as before. */
	Gate *ModuleGate
	// ModuleServices is every module's declared ports, for the base
	// firewall; those of enabled modules are opened.
	ModuleServices []nftconf.HostService
	/* Subnets is the machine's own networks, to which the base firewall
	 * opens a module's "local" ports (1.108.0; nftconf/local.go). Nil is
	 * nftconf.MachineSubnets; tests give their own. */
	Subnets func() []string
	// WatchSubnets follows address changes (the broker; not tests).
	WatchSubnets bool
	/* What switching Router does besides the firewall (1.96.0): dnsmasq
	 * on or off (with it starting at boot or not), and the LAN port made a
	 * DHCP client when asked. RouteVia is the kernel's route lookup,
	 * replaced in tests. */
	DnsmasqOn, DnsmasqOff [][]string
	// ResolvConf is /etc/resolv.conf, read to warn when switching Router
	// off leaves the machine with no DNS of its own.
	ResolvConf string
	Interfaces *InterfacesControl
	RouteVia   func(ctx context.Context, addr netip.Addr) (string, error)
	/* Switching Router on for a device that is not a router (1.97.0):
	 * ProbePorts reads the machine's ports (replaced in tests), and DHCP
	 * points dnsmasq at the LAN chosen. */
	ProbePorts func(ctx context.Context) ([]PortFact, error)
	/* PanelAP says the panel's own Wi-Fi (1.145.0) is on a port: such a
	 * port can become the LAN and is given its address, as a cable is --
	 * where an access point somebody else set up keeps the one it has. */
	PanelAP func(iface string) bool
	// WiFi writes hostapd's file again when the radio joins or leaves the home network's bridge (1.213.0).
	WiFi    *WiFiControl
	DHCP    *DHCPControl
	Logger  *log.Logger
	Auditor *Auditor
	// Paused is the devices whose internet is paused (1.133.0; pauses.go).
	Paused func() []string
	// Blocked is the devices kept from a far end (1.157.0; blocks.go).
	Blocked func() []nftconf.Blocked
	/* ForwardingProc and SysctlDir are where IPv4 forwarding is switched
	 * now and kept for the next boot (1.145.7): /proc/sys/net/ipv4/ip_forward
	 * and /etc/sysctl.d when empty. Fields so smoke.sh's broker switches its
	 * own stand-ins, not the forwarding of the machine running it. */
	ForwardingProc string
	SysctlDir      string
	/* NetworksConf is the second resolver's file, for the Isolated and
	 * Guest networks (1.198.0; networks_verbs.go): /etc/panel's when empty. */
	NetworksConf string
	// Nets is the networks as kept and pending; made by RegisterFirewallVerbs (tests give their own).
	Nets *networksStore
	/* ExportNetworks hands out the Isolated and Guest networks on, and a
	 * way to render their resolver again (1.201.0: Unbound answers them). */
	ExportNetworks func(on func() []netzones.Network, match func(ctx context.Context))
}

// RegisterFirewallVerbs adds the nftables ruleset verbs to the table.
//
// # WHY THIS IS THE FIRST LINUX VERB
//
// Everything the Linux modules have done so far reads: /proc, ip(8)'s JSON,
// the neighbour table. None of it needs privilege and none of it can break
// the machine. A firewall is the opposite on both counts -- it needs root
// and its failure mode is "the panel is no longer reachable", which is
// exactly what commit-confirm exists for.
//
// # WHAT nft GIVES US THAT MAKES THIS SAFE
//
//   - `nft -c -f FILE` checks a candidate without loading it, so a syntax
//     error never reaches the kernel. pf had this and it is why the
//     OpenBSD firewall was the first subject to get commit-confirm.
//   - `nft -f FILE` replaces atomically. There is no window in which half
//     a ruleset is live, which is the property that makes a rollback a
//     single step rather than an unwind.
//
// # AND WHAT IT DOES NOT
//
// A loaded ruleset is kernel state, not a file. Deleting ConfPath does not
// unload it -- hence RemoveCmd below, which flushes the panel's own table
// so that "no configuration" means what it says. Flushing only that table,
// not `nft flush ruleset`: another table on this machine is not the panel's
// to destroy.
func RegisterFirewallVerbs(reg *Registry, cfg FirewallConfig) error {
	nft := cfg.NftPath
	if nft == "" {
		nft = "nft"
	}
	/* A nil logger is a crash, not a quiet omission.
	 *
	 * NewCommitManager defaults its own, and this function logs too --
	 * found by a test that passed no logger and got a segfault rather than
	 * a failure, which is what a real caller omitting it would also have
	 * got. Defaulted here for the same reason it is defaulted there. */
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.Nets == nil && cfg.StateDir != "" {
		cfg.Nets = newNetworksStore(cfg.StateDir, cfg.NetworksConf)
		cfg.Nets.logger = cfg.Logger
	}
	if cfg.ExportNetworks != nil && cfg.Nets != nil {
		c := cfg
		cfg.ExportNetworks(func() []netzones.Network {
			if c.netsLAN() == "" {
				return nil
			}
			return netzones.On(c.Nets.current())
		}, func(ctx context.Context) { c.matchNetworks(ctx, "who answers DNS changed") })
	}

	/* Router's switching (1.96.0), made before the manager so the manager
	 * can tell it how a switch ended from the start -- Recover included.
	 * Any other change settled re-checks the base firewall, which follows
	 * what is enabled. */
	var rm *routerModule
	if cfg.Gate != nil {
		if _, known := cfg.Gate.known["router"]; known {
			rm = &routerModule{cfg: cfg}
		}
	}
	var mgrRef atomic.Pointer[CommitManager]
	// The ports' roles (1.213.0, ports.go): only where there is a Router.
	var ports *portsCtl
	if rm != nil {
		ports = newPortsCtl(cfg, nil, rm)
	}
	onSettled := func(scope string, confirmed bool) {
		if scope == scopePorts && ports != nil {
			ports.settled(confirmed)
			goBackground(func() { cfg.matchNetworks(context.Background(), "a change to the ports was settled") })
			return
		}
		if scope == scopeNetworks {
			cfg.networksSettled(confirmed)
			return
		}
		if rm != nil && strings.HasPrefix(scope, "router:") {
			rm.settled(scope, confirmed)
			// Router on or off: the networks run only while it is on.
			goBackground(func() { cfg.matchNetworks(context.Background(), "Router switched") })
			return
		}
		if rm != nil && scope == scopeWANAccess {
			rm.wanAccessSettled(confirmed)
		}
		if m := mgrRef.Load(); m != nil {
			goBackground(func() { reconcileHost(m, cfg, "a firewall change was settled", rm.busy) })
		}
	}

	mgr, err := NewCommitManager(CommitConfig{
		Name:        "fw",
		ShowChanges: true,
		OnSettled:   onSettled,
		ConfPath:    cfg.ConfPath,
		StateDir:    cfg.StateDir,
		Logger:      cfg.Logger,
		Auditor:     cfg.Auditor,

		// The candidate's path is appended, so this is a real check of the
		// file about to be installed rather than of the one already there.
		CheckCmd: []string{nft, "-c", "-f"},
		ApplyCmd: []string{nft, "-f", cfg.ConfPath},

		// No VerifyCmd. nftables is kernel state with no daemon to outlive
		// the load: if `nft -f` returned 0 the ruleset is in the kernel.
		// unbound needed this because unbound-control returns before the
		// resolver has re-read anything; there is no equivalent gap here.

		// Restoring the previous file is not enough on its own, because the
		// failed ruleset may already be partly the live one. Loading the
		// restored file is what actually puts the kernel back.
		RecoverCmd: []string{nft, "-f", cfg.ConfPath},

		// Deleting the file leaves the ruleset loaded, so removal has to
		// say so to the kernel as well. `delete table` rather than `flush
		// ruleset`: this machine may carry tables the panel did not write,
		// and destroying those would be well beyond what "remove the
		// panel's firewall" asks for.
		RemoveCmd: []string{nft, "delete", "table", "inet", ManagedTable},
	})
	if err != nil {
		// Returned rather than logged and ignored: without a state
		// directory there is nowhere to keep the previous ruleset, so a
		// rollback could not happen, so commit-confirm would be a promise
		// this could not keep.
		return err
	}
	// Whether the connection is shared as it should be (sharing_watch.go, 1.208.0).
	registerSharingState(reg, mgr, cfg, nft)

	/* An appliance boots with a firewall.
	 *
	 * Not offered in the UI, and this is the correction of a real mistake:
	 * the firewall page used to carry an "install the default ruleset"
	 * button, which is a thing that makes sense exactly once and was shown
	 * every time. It came from the OpenBSD product, where the panel could
	 * be installed onto a machine somebody was already administering and
	 * "does the panel manage this yet" was a genuine question. This is an
	 * appliance: there is no unmanaged state to bootstrap out of, so the
	 * ruleset is established the same way the TLS certificate is
	 * (selfcert.Ensure) -- checked at startup, written if absent, never
	 * asked about.
	 *
	 * Only when absent. Overwriting on every start would undo the rules
	 * somebody spent an afternoon on, every time the machine rebooted.
	 */
	mgrRef.Store(mgr)
	registerOpenVerb(reg, cfg, mgr)
	if rm != nil {
		rm.mgr.Store(mgr)
	}
	registerRouterVerbs(reg, rm)
	if ports != nil {
		ports.mgr = mgr
		if cfg.Interfaces != nil {
			cfg.Interfaces.WhenReady(ports.settleLeftover)
		} else {
			ports.settleLeftover()
		}
	}
	registerPortsVerbs(reg, ports)

	/* Router's state follows the file a rolled-back change left (1.96.0);
	 * see settleRouterMode. Before ensureRuleset, which renders by it. */
	settleRouterMode(mgr, cfg, rm)
	/* The networks (1.198.0): a change of theirs settled while the broker
	 * was down, and the machine made to match -- before the ruleset, which
	 * renders by them. */
	settleNetworksAtStart(mgr, cfg)
	registerNetworksVerbs(reg, cfg, mgr, rm)
	registerNetworkExtras(reg, cfg)

	if err := ensureRuleset(mgr, nft, cfg); err != nil {
		// Logged, not fatal. A broker that refuses to start because it
		// could not write a default ruleset leaves a machine with no panel
		// at all, which is worse than one with no firewall -- and the
		// firewall page will say plainly that nothing is loaded.
		cfg.Logger.Printf("WARNING: could not establish the default firewall: %v", err)
	}

	/* The base firewall follows what is enabled (1.96.0). And the
	 * Firewall module is not switched off under a change of its own that
	 * awaits confirmation. */
	if cfg.Gate != nil {
		cfg.Gate.OnChange(func(ctx context.Context, what, by string) {
			if what == "" {
				what = "the modules that are on changed"
			}
			reconcileHostBy(mgr, cfg, what, by, rm.busy)
			cfg.matchNetworks(ctx, what)
		})
		/* The base firewall's local ports are opened to the machine's own
		 * networks, which change with DHCP, a cable, the tunnel (1.108.0). */
		if cfg.WatchSubnets {
			go watchSubnets(mgr, cfg, rm.busy)
			// The connection kept shared (sharing_watch.go, 1.208.0).
			go watchSharing(mgr, cfg, rm.busy, nft, 0)
		}
		if rm != nil {
			cfg.Gate.SetHooks("router", rm.hooks())
			/* The Network page does not change an interface while switching
			 * Router on waits to be confirmed (review, 1.97.0): undoing the
			 * switch puts the LAN port's stanza back. */
			/* And not while a change to the ports is in play (1.213.0):
			 * undoing it puts their files back too. */
			hold := func() string {
				if why := rm.holdOthers(); why != "" {
					return why
				}
				return ports.hold()
			}
			if cfg.Interfaces != nil {
				cfg.Interfaces.Hold = hold
				cfg.Interfaces.Owned = func(iface string) string {
					if cfg.Roles == nil || cfg.Roles.Lan() != LANBridge {
						return ""
					}
					if iface == LANBridge || cfg.Roles.HomePort(iface) {
						return iface + " is part of the home network’s bridge: change it on the Ports card, on The line"
					}
					return ""
				}
			}
			if cfg.DHCP != nil {
				cfg.DHCP.Hold = hold
			}
			if cfg.WiFi != nil {
				cfg.WiFi.Hold = ports.hold
			}
		}
		cfg.Gate.SetHooks("fw", ModuleHooks{
			CheckDisable: func(ctx context.Context, actor proto.Actor) string {
				if mgr.Pending() != nil {
					return "a firewall change is waiting to be confirmed; keep it or put it back first"
				}
				return ""
			},
		})
	}

	registerCommitVerbs(reg, commitVerbs{
		/* From the model, never the caller's text (1.92.1): a body could
		 * `include` any file, and nft -c echoes it back line by line. */
		Render: func(ctx context.Context, req proto.Request) (rendered, error) {
			var a struct {
				Model json.RawMessage `json:"model"`
			}
			json.Unmarshal(req.Args, &a)
			return renderFirewallModel(ctx, a.Model, cfg)
		},
		Module: "fw",
		// The Interfaces page commits the ruleset behind its sharing
		// toggle. See Verb.AlsoFor.
		AlsoFor: []string{"net"},
		Prefix:  "fw.ruleset",
		Subject: "the firewall ruleset",
		Manager: mgr,
	})

	/* Rendering is a verb of its own, and deliberately does not install.
	 *
	 * The module could render client-side and send the text, but then the
	 * ruleset the panel installs is whatever the browser produced, and the
	 * validation in internal/nftconf -- which exists because every string
	 * here becomes part of a ruleset loaded into the kernel -- would be
	 * advisory. Rendering on this side means a caller sends a model, and a
	 * model that does not validate never becomes text at all.
	 */
	reg.Add(&Verb{
		Name:    "fw.ruleset.render",
		Module:  "fw",
		Summary: "Turn a firewall model into an nftables ruleset, without installing it.",
		Mutates: false,
		Validate: func(args json.RawMessage) error {
			var rs nftconf.Ruleset
			if err := json.Unmarshal(args, &rs); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "args must be a firewall model")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			r, err := renderFirewallModel(ctx, req.Args, cfg)
			if err != nil {
				return nil, err
			}
			if len(r.Problems) > 0 {
				// Not an error: a half-built model from a form being filled
				// in is an ordinary state, and the caller wants the reasons
				// rather than a failed call.
				return map[string]any{"ok": false, "problems": r.Problems}, nil
			}
			return map[string]any{"ok": true, "body": r.Body}, nil
		},
	})

	/* The day-zero ruleset, for a machine that has none.
	 *
	 * Deliberately a verb rather than something the module builds: what a
	 * fresh appliance should allow is a decision about this product, and it
	 * belongs next to the code that installs it rather than in a page that
	 * could be reimplemented differently by the next frontend.
	 */
	reg.Add(&Verb{
		Name:    "fw.ruleset.default",
		Module:  "fw",
		Summary: "The ruleset a machine with no firewall should start from.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				PanelPort int `json:"panel_port"`
				SSHPort   int `json:"ssh_port"`
			}
			json.Unmarshal(req.Args, &a)
			/* The ports this machine really uses, unless asked otherwise
			 * (1.118.0): the page's reset applies this model, and 443 and
			 * 22 are only the defaults -- a panel moved to another port
			 * would have been closed by its own reset. */
			if a.PanelPort == 0 {
				a.PanelPort = cfg.PanelPort
			}
			if a.SSHPort == 0 {
				a.SSHPort = cfg.SSHPort
			}
			if cfg.routerOff() {
				// A device that is not a router starts with no rules of
				// its own; the automatic ones are not the page's to edit.
				return map[string]any{"model": nftconf.Ruleset{TableName: ManagedTable, Rules: []nftconf.Rule{}}}, nil
			}
			return map[string]any{
				"model": nftconf.DayZero(a.PanelPort, a.SSHPort, cfg.lan()),
			}, nil
		},
	})

	/* The rules as the panel understands them.
	 *
	 * Not the same as fw.ruleset.live, and the page needs this one to show
	 * a list. Live is nft's own JSON: accurate about the kernel, and
	 * shaped for a firewall rather than for a person -- a rule in it is
	 * match expressions and a verdict, with the label the model carried
	 * reduced to a comment. The model is what somebody wrote: an action, a
	 * direction, an address, a port, and the note they left.
	 *
	 * A page rendering a rules table from live output would be
	 * reconstructing intent from the machine code it compiled to. This
	 * returns the source instead.
	 */
	reg.Add(&Verb{
		Name:    "fw.ruleset.model",
		Module:  "fw",
		Summary: "The firewall rules as the panel stores them.",
		Mutates: false,
		// The firewall page polls this while it is open.
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			/* Not a router (1.96.0): the person's own rules, which is what
			 * the page edits, and the automatic ones beside them to show,
			 * read-only (decision 5). */
			if cfg.routerOff() {
				custom, err := loadHostCustom(mgr)
				if err != nil {
					return map[string]any{"unavailable": err.Error()}, nil
				}
				auto, _ := nftconf.HostWith(cfg.PanelPort, cfg.SSHPort, cfg.enabledServices(), nil, cfg.subnets())
				return map[string]any{"model": custom, "mode": "host", "automatic": auto.Rules}, nil
			}
			body, err := os.ReadFile(mgr.ModelPath())
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					/* No model and yet a ruleset is loaded means somebody
					 * wrote one by hand, or this predates the startup
					 * install. Reported rather than invented: showing the
					 * day-zero rules here would claim the machine is
					 * enforcing rules it may not be. */
					return map[string]any{"model": nil}, nil
				}
				return nil, err
			}
			var rs nftconf.Ruleset
			if err := json.Unmarshal(body, &rs); err != nil {
				return map[string]any{
					"unavailable": "the stored ruleset could not be read: " + err.Error(),
				}, nil
			}
			/* A module's local ports (1.108.0), after the person's own
			 * rules, shown read-only beside them. */
			return map[string]any{"model": rs, "mode": "router",
				"automatic": rs.LocalRules(cfg.routerServices(), cfg.lan(), cfg.localTunnel())}, nil
		},
	})

	/* Per-rule hit counts, for the page's Hits column.
	 *
	 * Keyed by rule id rather than returned as nft's own counter list: the
	 * page has rules, not counter names, and the mangling from one to the
	 * other (nftconf.counterName) is the renderer's business rather than
	 * something a frontend should reimplement. The same reasoning as
	 * fw.ruleset.model -- give the caller the shape it needs.
	 */
	reg.Add(&Verb{
		Name:    "fw.ruleset.hits",
		Module:  "fw",
		Summary: "How many packets each firewall rule has matched.",
		Mutates: false,
		// Polled by the firewall page for as long as it is open.
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			out, err := exec.CommandContext(ctx, nft, "-j", "list", "counters",
				"table", "inet", ManagedTable).Output()
			if err != nil {
				// No table, no nft, or no counters yet. Reported rather
				// than failed: a page without hit counts is still a page.
				return map[string]any{"hits": map[string]uint64{}}, nil
			}
			var parsed struct {
				Nftables []struct {
					Counter *struct {
						Name    string `json:"name"`
						Packets uint64 `json:"packets"`
					} `json:"counter"`
				} `json:"nftables"`
			}
			if err := json.Unmarshal(out, &parsed); err != nil {
				return map[string]any{"hits": map[string]uint64{}}, nil
			}
			hits := map[string]uint64{}
			for _, o := range parsed.Nftables {
				if o.Counter == nil {
					continue
				}
				if id, ok := nftconf.RuleIDFromCounter(o.Counter.Name); ok {
					hits[id] = o.Counter.Packets
				}
			}
			return map[string]any{"hits": hits}, nil
		},
	})

	/* Whether this appliance shares its connection, and which uplink it
	 * shares out of.
	 *
	 * Its own verb because the Network page asks the question and has no
	 * business reading a whole firewall ruleset to answer it. Reports the
	 * uplink alongside, because "sharing: on" is not useful without
	 * "out of eth0" -- and on a machine with no default route the honest
	 * answer is "on, but nothing to share out of", which the page needs to
	 * be able to say.
	 */
	reg.Add(&Verb{
		Name:   "fw.sharing.get",
		Module: "fw",
		// The Interfaces page asks this: it is about which interface faces
		// which way, which is that page's subject.
		AlsoFor:    []string{"net"},
		Summary:    "Whether this appliance shares its connection with the network behind it.",
		Mutates:    false,
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			/* Sharing is a router's (1.96.0): the page shows no sharing
			 * section on a device that is not one. */
			if cfg.routerOff() {
				return map[string]any{"router": false, "sharing": false}, nil
			}
			wan := cfg.uplink(ctx)
			rs, err := loadModel(mgr)
			if err != nil {
				return map[string]any{"unavailable": err.Error()}, nil
			}
			if rs == nil {
				// No stored ruleset: report the default rather than
				// nothing, since that is what the machine would do.
				return map[string]any{"router": true, "sharing": true, "uplink": wan}, nil
			}
			/* What the kernel is actually doing, beside what the model
			 * says it should.
			 *
			 * These can disagree -- an upgrade that drops a sysctl
			 * file, somebody setting it by hand, a machine converted
			 * before the panel wrote it at all. When they do, sharing is
			 * off however the ruleset reads, and the page needs to say
			 * that rather than report the model and be wrong.
			 */
			return map[string]any{
				"router":     true,
				"sharing":    rs.SharesConnection(),
				"uplink":     wan,
				"forwarding": cfg.kernelForwarding(),
			}, nil
		},
	})

	/* Turning sharing on or off, applied directly.
	 *
	 * No rollback timer, and the distinction is worth stating because the
	 * first version of this used the commit path and the user was right
	 * to object.
	 *
	 * Commit-confirm exists for changes whose failure removes your
	 * ability to undo them: a firewall rule that drops the port you are
	 * connected on leaves nobody able to reach the panel, so the machine
	 * has to undo it by itself. Connection sharing is not that. Turning
	 * it off stops the LAN reaching the internet and leaves the panel
	 * exactly as reachable as it was -- from the LAN, which is where the
	 * person doing it is. They can turn it back on.
	 *
	 * A timer on a reversible change is not free: it trains people to
	 * dismiss confirmations, and it makes a two-second toggle into a
	 * minute of watching a countdown. The page asks before turning it
	 * off, which is the right amount of ceremony for something you can
	 * put back.
	 *
	 * Still audited, still checked with `nft -c` before loading, and
	 * still writes the model -- it is only the timer that goes.
	 */
	reg.Add(&Verb{
		Name:    "fw.sharing.set",
		Module:  "fw",
		AlsoFor: []string{"net"},
		Summary: "Turn connection sharing on or off.",
		Mutates: true,
		Validate: func(args json.RawMessage) error {
			var a struct {
				Sharing *bool `json:"sharing"`
			}
			if err := json.Unmarshal(args, &a); err != nil || a.Sharing == nil {
				return proto.Errorf(proto.CodeBadArgs, "sharing must be true or false")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				Sharing *bool `json:"sharing"`
			}
			if err := json.Unmarshal(req.Args, &a); err != nil || a.Sharing == nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "sharing must be true or false")
			}
			if cfg.routerOff() {
				return map[string]any{"ok": false, "problems": []string{
					"sharing the connection is a router's; switch Router on first",
				}}, nil
			}

			/* Refused while a firewall change awaits confirmation
			 * (1.92.6). This renders from the stored model, which does not
			 * have the pending change yet, and writes the file directly: it
			 * would undo the change being tried, and the rollback would
			 * then undo this toggle too. */
			if mgr.Pending() != nil {
				return map[string]any{"ok": false, "problems": []string{
					"a firewall change is waiting to be confirmed; keep it or put it back first",
				}}, nil
			}
			rs, err := loadModel(mgr)
			if err != nil || rs == nil {
				return map[string]any{"ok": false, "problems": []string{
					"there is no stored ruleset to change",
				}}, nil
			}
			rs.ShareConnection = a.Sharing
			body, err := cfg.withLocal(rs).RenderFor(time.Now(), cfg.exits(cfg.uplink(ctx))...)
			if err != nil {
				return map[string]any{"ok": false, "problems": []string{err.Error()}}, nil
			}

			/* Checked before loading. The ruleset is the panel's own and
			 * should always be valid, but "should" is not a reason to
			 * hand nft something unchecked -- and a failure here has
			 * changed nothing, which is the whole value of checking
			 * first. */
			tmp, err := os.CreateTemp(filepath.Dir(cfg.ConfPath), ".panel-sharing-*.conf")
			if err != nil {
				return nil, err
			}
			defer os.Remove(tmp.Name())
			if _, err := tmp.WriteString(body); err != nil {
				tmp.Close()
				return nil, err
			}
			tmp.Close()
			if out, err := exec.CommandContext(ctx, nft, "-c", "-f", tmp.Name()).CombinedOutput(); err != nil {
				return map[string]any{"ok": false, "problems": []string{
					"nft rejected the ruleset: " + strings.TrimSpace(string(out)),
				}}, nil
			}

			if err := os.WriteFile(cfg.ConfPath, []byte(body), 0o644); err != nil {
				return nil, err
			}
			if out, err := exec.CommandContext(ctx, nft, "-f", cfg.ConfPath).CombinedOutput(); err != nil {
				return map[string]any{"ok": false, "problems": []string{
					"could not load the ruleset: " + strings.TrimSpace(string(out)),
				}}, nil
			}

			/* The kernel has to agree to forward, which nothing in this
			 * tree ever asked it to do.
			 *
			 * nftables NAT rules do not route packets; they rewrite ones
			 * the kernel has already decided to forward. With
			 * net.ipv4.ip_forward = 0 -- the kernel's default -- every
			 * rule loads cleanly, the page reports sharing as on, and not
			 * one packet crosses between interfaces.
			 *
			 * Found on a real machine after everything else looked right:
			 *
			 *   net.ipv4.ip_forward = 0
			 *
			 * So this is the rule and the switch together, and neither
			 * alone means sharing.
			 */
			if err := cfg.setForwarding(*a.Sharing); err != nil {
				return map[string]any{"ok": false, "problems": []string{
					"the ruleset loaded but the kernel would not " +
						forwardWord(*a.Sharing) + " forwarding: " + err.Error(),
				}}, nil
			}

			// The model too, or the next render would put sharing back.
			if b, err := json.Marshal(rs); err == nil {
				os.WriteFile(mgr.ModelPath(), b, 0o600)
			}
			return map[string]any{"ok": true, "sharing": *a.Sharing}, nil
		},
	})

	/* What is actually loaded, which is not the same question as what is in
	 * the file. A ruleset can be changed by hand with `nft add rule` and
	 * leave the file untouched, and a person looking at this page is
	 * usually asking about the kernel rather than about the disk. */
	reg.Add(&Verb{
		Name:    "fw.ruleset.live",
		Module:  "fw",
		Summary: "The ruleset currently loaded in the kernel.",
		Mutates: false,
		// The firewall page polls this for as long as somebody has it
		// open. Same reasoning as .pending above.
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			out, err := exec.CommandContext(ctx, nft, "-j", "list", "ruleset").Output()
			if err != nil {
				return map[string]any{
					"unavailable": strings.TrimSpace(nftError(err)),
				}, nil
			}
			var parsed any
			if err := json.Unmarshal(out, &parsed); err != nil {
				return map[string]any{"unavailable": "nft did not return JSON"}, nil
			}
			/* managed_table so a page can tell the firewall's own rules
			 * from everything else in the kernel. The accounting table
			 * (internal/nftacct) is loaded by the net module and showed up
			 * in this page's rule count, which read as the firewall having
			 * installed rules it does not manage. */
			return map[string]any{"ruleset": parsed, "managed_table": ManagedTable}, nil
		},
	})

	/* Up: a Router switch settled from here on is settled in its own
	 * goroutine (see routerModule.settled). */
	if rm != nil {
		rm.started.Store(true)
		if cfg.Interfaces != nil {
			cfg.Interfaces.WhenReady(rm.settleLeftoverLAN)
		} else {
			rm.settleLeftoverLAN()
		}
	}
	return nil
}

// nftError pulls nft's own message out of an exec failure. Its stderr says
// which line of the ruleset it objected to, which is the only part worth
// showing somebody.
func nftError(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return string(ee.Stderr)
	}
	return err.Error()
}

// ensureRuleset writes and loads the day-zero ruleset if this machine has
// none, and does nothing at all if it has one.
//
// "Has one" is decided by the file the panel owns, not by what is in the
// kernel: a ruleset flushed by hand should come back on the next start,
// where a rule somebody deliberately removed from the model should not be
// reinstated.
func ensureRuleset(mgr *CommitManager, nft string, cfg FirewallConfig) error {
	/* The file is this function's alone while it looks and writes
	 * (review, 1.96.0): a change resumed at start whose window runs out
	 * now is undone by a timer, and its restore must not land in between
	 * this deciding and writing -- nor this write over its restore. */
	mgr.changing.Lock()
	defer mgr.changing.Unlock()
	/* Two files, checked separately.
	 *
	 * ConfPath is what nft loads; ModelPath is what the panel shows and
	 * edits. An earlier version treated the first as proof of both and
	 * returned early, which left a real machine with a loaded ruleset and
	 * no model -- so the firewall page said "the panel has no stored
	 * ruleset for this machine" while fourteen rules were in force. The
	 * ruleset had been installed by a build that predated the
	 * model-writing code, and every later start took the early return.
	 *
	 * They can be out of step in either direction: a conf file restored
	 * from a backup, a state directory wiped, or this exact upgrade. So
	 * each is established on its own.
	 */
	/* The kernel's forwarding switch, on the way out -- whichever way
	 * that is.
	 *
	 * This function has two exits: an early return when the machine
	 * already has both a ruleset and a model, and the end, which a fresh
	 * machine reaches after writing them. A block before the early return
	 * skipped existing machines; one at the end skipped new ones, because
	 * loadModel returns nil until the model has been written a few lines
	 * further down.
	 *
	 * I wrote each of those in turn and each was wrong in the opposite
	 * half. Deferred, so it runs once, after the model exists, on both
	 * paths.
	 *
	 * NAT rewrites packets the kernel has already decided to forward.
	 * With net.ipv4.ip_forward = 0 every rule loads cleanly and nothing
	 * routes, which is what a real appliance was doing.
	 */
	defer func() {
		// A device that is not a router forwards nothing (1.96.0).
		if cfg.routerOff() {
			if err := cfg.setForwarding(false); err != nil {
				cfg.Logger.Printf("WARNING: the kernel would not stop forwarding: %v", err)
			}
			return
		}
		stored, err := loadModel(mgr)
		/* During a confirmation window the kernel runs the pending
		 * change, and its model is the one that says whether to forward
		 * (1.92.6); model.json is only written on confirm. */
		if pm := mgr.pendingModel(); len(pm) > 0 {
			var p nftconf.Ruleset
			if json.Unmarshal(pm, &p) == nil {
				stored, err = &p, nil
			}
		}
		if err != nil || stored == nil {
			return
		}
		want := stored.ShareConnection == nil || *stored.ShareConnection
		if err := cfg.setForwarding(want); err != nil {
			cfg.Logger.Printf("WARNING: sharing is %v in the model but the "+
				"kernel would not agree: %v", want, err)
		} else if want {
			if cfg.uplink(context.Background()) == "" {
				/* Said, not implied. The log read "sharing is on" on the
				 * Pi while nothing was masqueraded (1.91.11). */
				cfg.Logger.Printf("WARNING: connection sharing is on, but no uplink is " +
					"known -- wan_iface is not set and there is no default route yet -- " +
					"so nothing is shared until the panel restarts. Set wan_iface in " +
					"panel.conf to fix this for good.")
			} else {
				cfg.Logger.Printf("connection sharing is on; ip_forward set")
			}
		}
	}()

	rs := nftconf.DayZero(cfg.PanelPort, cfg.SSHPort, cfg.lan())

	haveConf := false
	if _, err := os.Stat(cfg.ConfPath); err == nil {
		haveConf = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	haveModel := false
	if _, err := os.Stat(mgr.ModelPath()); err == nil {
		haveModel = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	/* Load whatever is on disk, every start, before deciding whether to
	 * write anything.
	 *
	 * This used to return here when both files existed, on the reasoning
	 * that there was nothing to establish. That was wrong in the way that
	 * matters: a ruleset file is not a loaded ruleset. nftables holds its
	 * rules in the kernel and the kernel forgets them on reboot, so a
	 * machine that had been set up and then restarted came up with the
	 * file present, this function doing nothing, and **no firewall and no
	 * NAT at all**. Reported after a real reboot, where the user had to
	 * load it by hand.
	 *
	 * It worked on a fresh machine only because the write path loads as
	 * well -- so the one case that was tested was the one case that was
	 * covered.
	 *
	 * Idempotent, so doing it on every start is safe: the rendered
	 * ruleset deletes its own table and recreates it, which is why
	 * nftconf renders it that way.
	 */
	if haveConf {
		out, err := exec.Command(nft, "-f", cfg.ConfPath).CombinedOutput()
		if err != nil {
			/* Not fatal. A ruleset that will not load is bad, but a broker
			 * that refuses to start over it leaves the machine with no
			 * panel to fix it from -- and the firewall page reports an
			 * empty kernel plainly. */
			cfg.Logger.Printf("WARNING: could not load %s: %v: %s",
				cfg.ConfPath, err, strings.TrimSpace(string(out)))
		} else {
			cfg.Logger.Printf("loaded the firewall from %s", cfg.ConfPath)
		}
	}

	/* A change still awaiting confirmation is left exactly as it is
	 * (1.92.6). The manager has already settled one whose window passed
	 * while the broker was down, so anything pending here is still open,
	 * and its file is what should be running. The model is only written on
	 * confirm, so repairing or re-rendering from it below would quietly
	 * undo the change being tried -- and leave pending.json claiming it. */
	if haveConf && mgr.Pending() != nil {
		cfg.Logger.Printf("a firewall change is awaiting confirmation; %s is "+
			"left as it is until that is settled", cfg.ConfPath)
		return nil
	}

	/* Not a router (1.96.0): the base firewall, made from what is enabled,
	 * installed when the file differs from it. model.json -- the router's
	 * rules -- is left as it is, for when Router is switched on again. */
	if cfg.routerOff() {
		custom, err := loadHostCustom(mgr)
		if err != nil {
			cfg.Logger.Printf("WARNING: %v; the base firewall is installed without them", err)
		}
		want, err := cfg.renderHost(custom)
		if err != nil {
			return err
		}
		cur, _ := os.ReadFile(cfg.ConfPath)
		if haveConf && installedMode(cfg.ConfPath) == "host" && sameIgnoringComments(string(cur), want) {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(cfg.ConfPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(cfg.ConfPath, []byte(want), 0o644); err != nil {
			return err
		}
		out, err := exec.Command(nft, "-f", cfg.ConfPath).CombinedOutput()
		if err != nil {
			return fmt.Errorf("loading the base firewall: %v: %s", err, strings.TrimSpace(string(out)))
		}
		cfg.Logger.Printf("this machine is not a router; installed the base firewall")
		return nil
	}

	/* A stored model written before the forward chain had any rules.
	 *
	 * DayZero gained them at 1.33.0, which fixes a machine that has never
	 * been configured and does nothing for one that has -- and every
	 * machine this panel has ever run on is the second kind. Their
	 * forward chain is policy drop with nothing in it, so no client has
	 * ever reached the internet through them.
	 *
	 * Filled rather than reset, like the dnsmasq conf-dir repair at
	 * 1.20.2: somebody's rules are theirs, and an upgrade that replaces
	 * them with defaults is an upgrade that loses work. Only the two
	 * rules that must be there are added, and only if no forward rule
	 * exists at all -- a model with its own forwarding is not one this
	 * should have opinions about.
	 */
	if haveModel {
		if stored, err := loadModel(mgr); err == nil && stored != nil {
			if added := repairLanRules(stored, cfg.lan(),
				cfg.PanelPort, cfg.SSHPort); len(added) > 0 {
				body, rerr := cfg.withLocal(stored).RenderFor(time.Now(), cfg.exits(cfg.uplink(context.Background()))...)
				if rerr == nil {
					if werr := os.WriteFile(cfg.ConfPath, []byte(body), 0o644); werr == nil {
						if b, merr := json.Marshal(stored); merr == nil {
							os.WriteFile(mgr.ModelPath(), b, 0o600)
						}
						out, lerr := exec.Command(nft, "-f", cfg.ConfPath).CombinedOutput()
						/* Names the rules. "repaired the ruleset" tells a
						 * future reader nothing, and the previous version of
						 * this line said "the missing forward rules" on a
						 * machine that was also missing DHCP and DNS -- a
						 * confident sentence about half the problem. */
						if lerr != nil {
							cfg.Logger.Printf("WARNING: restored rules the LAN "+
								"interface had left out (%s) but could not load "+
								"them: %v: %s", strings.Join(added, ", "),
								lerr, strings.TrimSpace(string(out)))
						} else {
							cfg.Logger.Printf("the stored ruleset was missing rules "+
								"that depend on lan_iface=%s, so this appliance was "+
								"not forwarding or serving its own network; "+
								"restored: %s", cfg.lan(), strings.Join(added, ", "))
						}
					}
				}
			}
		}
	}

	/* And say so when there is no LAN interface at all, which is the
	 * case the repair above cannot help with.
	 *
	 * This is the state an upgrade from 0.1.28.x leaves a machine in:
	 * `lan_iface` absent from panel.conf, so it reads as empty, so the
	 * five rules are never written and the repair has nothing to scope.
	 * The appliance forwards nothing and serves nothing, and until this
	 * line existed it said not one word about it -- the fault was found
	 * by somebody watching DHCP fail and working backwards.
	 *
	 * At WARNING and naming the file and the key, because the person
	 * reading this log is looking for the reason their network stopped
	 * and the answer is one line in one file. Nothing is guessed on
	 * their behalf; see repairLanRules on why not.
	 */
	if cfg.lan() == "" {
		cfg.Logger.Printf("WARNING: lan_iface is not set in %s, so this "+
			"appliance is not forwarding its network to the uplink and is "+
			"not accepting DHCP or DNS from it. Set lan_iface to the LAN "+
			"interface and restart to have the rules restored.",
			"panel.conf")
	}

	/* The file is DERIVED from the model, so it is re-rendered on every
	 * start and reloaded when it differs.
	 *
	 * It used to be trusted once written. That is fine while the render
	 * depends only on the model, and it is not: the sharing rules name
	 * the interfaces traffic leaves by, which are discovered at render
	 * time. So a machine that rendered its ruleset before the tunnel came
	 * up kept a file with no masquerade for it -- for ever, because
	 * nothing re-rendered. The user had a working tunnel and no NAT for
	 * it, and the only way back was to edit the ruleset by hand.
	 *
	 * The same applies to an uplink that changes name, which is the more
	 * ordinary version of the same fault.
	 *
	 * Only when it DIFFERS -- in anything but comments, the header's
	 * render time among them: an identical file is left alone, so this
	 * costs a render and a comparison at startup and nothing else. And
	 * only from the stored model, so nobody's rules are replaced by
	 * defaults -- that is what the comment on the caller is about, and it
	 * still holds.
	 */
	if haveConf && haveModel {
		if stored, err := loadModel(mgr); err == nil && stored != nil {
			want, rerr := cfg.withLocal(stored).RenderFor(time.Now(), cfg.exits(cfg.uplink(context.Background()))...)
			if rerr == nil {
				cur, _ := os.ReadFile(cfg.ConfPath)
				/* Compared on rules, not bytes (1.92.4): the header
				 * carries the render time, so a byte comparison differed
				 * at every start and the ruleset was rewritten and
				 * reloaded each time -- per-rule counters reset with it --
				 * while this comment promised the opposite. The DHCP
				 * reconcile has compared this way since its header
				 * gained a timestamp. */
				/* Or when it does not say it is a router's (review,
				 * 1.96.0): a file from before 1.96.0 is rewritten once,
				 * so a Router switch undone while the broker was down can
				 * be read back from it (settleRouterMode). */
				if !sameIgnoringComments(string(cur), want) || installedMode(cfg.ConfPath) == "" {
					if werr := os.WriteFile(cfg.ConfPath, []byte(want), 0o644); werr == nil {
						out, lerr := exec.Command(nft, "-f", cfg.ConfPath).CombinedOutput()
						if lerr != nil {
							cfg.Logger.Printf("WARNING: the ruleset was re-rendered but would "+
								"not load: %v: %s", lerr, strings.TrimSpace(string(out)))
						} else {
							cfg.Logger.Printf("the ruleset no longer matched the model; re-rendered")
						}
					}
				}
			}
		}
		return nil
	}

	if !haveConf {
		/* RenderFor, so a fresh appliance shares its connection from the
		 * first boot. Without this the day-zero ruleset would filter
		 * correctly and route nothing -- the LAN would have addresses,
		 * leases and DNS, and no internet, which is a confusing state to
		 * hand somebody as "working". */
		body, err := cfg.withLocal(rs).RenderFor(time.Now(), cfg.exits(cfg.uplink(context.Background()))...)
		if err != nil {
			return fmt.Errorf("rendering the default ruleset: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(cfg.ConfPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(cfg.ConfPath, []byte(body), 0o644); err != nil {
			return err
		}
		/* Loaded directly rather than through the commit path.
		 *
		 * Commit-confirm exists so a change somebody made can undo itself
		 * if it cuts them off. There is nobody here to confirm: this runs
		 * at startup, before anything is listening, and a rollback would
		 * have nothing to roll back to. The day-zero ruleset is also the
		 * one ruleset whose whole purpose is to keep the panel reachable.
		 */
		out, err := exec.Command(nft, "-f", cfg.ConfPath).CombinedOutput()
		if err != nil {
			return fmt.Errorf("loading the default ruleset: %v: %s", err, strings.TrimSpace(string(out)))
		}
		cfg.Logger.Printf("no firewall was configured; installed the default ruleset")
	}

	if !haveModel {
		/* The model for the rules already on disk.
		 *
		 * When the conf file was just written this is simply its source.
		 * When the conf file was already there, this is the day-zero model
		 * standing in for a ruleset whose real source was never stored --
		 * which is a guess, and is logged as one rather than presented as
		 * fact. It is the right guess on an appliance that has only ever
		 * had the ruleset this code installs, and the alternative is a
		 * page that can show nothing at all.
		 */
		model, err := json.Marshal(rs)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(mgr.ModelPath()), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(mgr.ModelPath(), model, 0o600); err != nil {
			return err
		}
		if haveConf {
			cfg.Logger.Printf("a ruleset was loaded with no stored model; " +
				"recorded the default ruleset as its model")
		}
	}
	return nil
}

/* currentWAN asks the kernel which interface holds the default route.
 *
 * The same definition the net module uses, from the same parser -- so the
 * page saying "eth0 (wan)" and the share rule masquerading out of eth0
 * cannot disagree about which interface that is.
 *
 * Read fresh on every render rather than cached. An uplink that moves --
 * a failover, a cable into a different port, a USB tether -- changes this
 * answer, and a cached one would leave the appliance masquerading out of
 * an interface that no longer carries the route, which looks exactly like
 * "the internet is down" from every machine in the house.
 *
 * "" when there is no default route, which RenderFor treats as "do not
 * share". That is a real state: a LAN-only appliance, one mid-boot before
 * DHCP has answered, or one whose uplink has genuinely gone away.
 */
/* uplink is the interface the LAN's traffic is shared out of: wan_iface
 * when panel.conf sets it, otherwise whichever holds the default route.
 *
 * THE ROUTE ALONE WAS NOT ENOUGH (1.91.11). It is asked when the ruleset
 * is rendered, which at boot is when the broker starts -- and on a
 * Raspberry Pi the panel started before eth0 had its lease. No default
 * route, so no uplink, so the share rule was left out; and nothing renders
 * again until the next start or commit. The Wi-Fi had addresses and DNS
 * and no internet until `systemctl restart panel`.
 *
 * A configured name has no such race: `oifname "eth0"` matches by name
 * and loads whether or not eth0 is up, which is the same thing the tunnel
 * rule learnt (see the comment on sharing out of TunnelIface). The route
 * is kept for a machine where nothing has said which side is the uplink.
 */
func (cfg FirewallConfig) uplink(ctx context.Context) string {
	if w := cfg.wan(); w != "" {
		return w
	}
	return cfg.rememberUplink(currentWAN(ctx))
}

// Uplink is the internet's port as it is now, for sharing the line (1.149.0).
func (cfg FirewallConfig) Uplink(ctx context.Context) string { return cfg.uplink(ctx) }

// Lan is the LAN interface as it is now, for the counting table (1.141.0).
func (cfg FirewallConfig) Lan() string { return cfg.lan() }

// lan and wan are the roles as they are now; see NetRoles.
func (cfg FirewallConfig) lan() string {
	if cfg.Roles != nil {
		return cfg.Roles.Lan()
	}
	return cfg.LanIface
}

func (cfg FirewallConfig) wan() string {
	if cfg.Roles != nil {
		return cfg.Roles.Wan()
	}
	return cfg.WanIface
}

func currentWAN(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "ip", "-j", "route", "show", "default").Output()
	if err != nil {
		return ""
	}
	return linuxnetinfo.DefaultRouteInterface(string(out))
}

// loadModel reads the stored ruleset, or nil if there is none.
func loadModel(mgr *CommitManager) (*nftconf.Ruleset, error) {
	body, err := os.ReadFile(mgr.ModelPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var rs nftconf.Ruleset
	if err := json.Unmarshal(body, &rs); err != nil {
		return nil, fmt.Errorf("the stored ruleset could not be read: %w", err)
	}
	return &rs, nil
}

func forwardWord(on bool) string {
	if on {
		return "enable"
	}
	return "stop"
}

/* setForwarding turns IPv4 routing on or off in the running kernel, and
 * makes it stick across a reboot.
 *
 * Two places, because they answer different questions: /proc is what the
 * kernel is doing now, and the sysctl.d file is what it will do next
 * time. Writing only the first gives a router that stops routing when it
 * is restarted -- which is worse than one that never routed, because it
 * worked when somebody tested it.
 */
func (cfg FirewallConfig) setForwarding(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	if err := os.WriteFile(cfg.forwardingProc(), []byte(v+"\n"), 0o644); err != nil {
		return err
	}

	/* A file of the panel's own rather than an edit to sysctl.conf: this
	 * is the panel's setting to own, and rewriting somebody else's file
	 * is how a panel loses an argument with whatever else edits it. */
	dir := cfg.SysctlDir
	if dir == "" {
		dir = "/etc/sysctl.d"
	}
	path := filepath.Join(dir, "90-panel-forwarding.conf")
	body := "# Written by the panel when connection sharing is turned on or off.\n" +
		"# nftables NAT rewrites packets the kernel has already decided to\n" +
		"# forward; without this it decides not to, and every rule is inert.\n" +
		"net.ipv4.ip_forward = " + v + "\n"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

func (cfg FirewallConfig) forwardingProc() string {
	if cfg.ForwardingProc != "" {
		return cfg.ForwardingProc
	}
	return "/proc/sys/net/ipv4/ip_forward"
}

/* kernelForwarding reports whether the kernel will route at all.
 *
 * nil when it cannot be read -- on a machine without /proc, or a kernel
 * built without it, "unknown" is the honest answer and the page should
 * not turn that into a warning about something that may be fine.
 */
func (cfg FirewallConfig) kernelForwarding() *bool {
	b, err := os.ReadFile(cfg.forwardingProc())
	if err != nil {
		return nil
	}
	on := strings.TrimSpace(string(b)) == "1"
	return &on
}

/* repairForwarding adds the forward rules to a model that has none.
 *
 * Reports whether it changed anything, so a machine that is already
 * correct is not rewritten and reloaded on every start.
 *
 * Does nothing when the model has any forward rule of its own: somebody
 * who has configured forwarding has made decisions, and adding an accept
 * beneath them could widen what they chose to allow. The case this is
 * for is a chain that is empty, which is not a decision anybody made --
 * it is what every model written before 1.33.0 has.
 */
/* repairLanRules restores the rules that exist only because `lan_iface` is
 * known, on a machine where they are missing. It returns the ids it added,
 * newest-machine-first order preserved, or nil if there was nothing to do.
 *
 * # WHAT THIS IS FOR
 *
 * `lan_iface` did not exist before 0.1.29. An upgrade replaces binaries and
 * never touches panel.conf, so on a machine upgraded from 0.1.28.x the key
 * is simply absent, reads as empty, and FIVE rules were never written: the
 * two forward rules, and DHCP on 67 with DNS on 53 over udp and tcp. The
 * appliance forwards nothing and serves nothing. Found on a real VM where
 * DHCP had stopped and there was no indication anywhere of why.
 *
 * Its predecessor `repairForwarding` restored the forward pair and stopped,
 * because the forward pair was the entire set when it was written. The three
 * service rules arrived separately at 1.2.2 and the repair was never told.
 * So a restart half-fixed the machine -- clients could route if they had an
 * address, and could not get an address -- and said it had added "the
 * missing forward rules", which is a true sentence about a machine that is
 * still broken. That is worse than not repairing at all, because it reads
 * like the problem was handled.
 *
 * The set now comes from nftconf.LanDependentRules, which derives it by
 * asking DayZero twice. There is no second list here to fall out of date.
 *
 * # WHY THE TWO CHAINS ARE TREATED DIFFERENTLY
 *
 * The forward chain is all-or-nothing: if it has ANY rule, this leaves it
 * alone entirely. An empty forward chain is not a decision anybody made; a
 * populated one is, and adding an accept beneath somebody's rules could
 * widen what they chose to allow. That is `repairForwarding`'s own
 * reasoning and it is unchanged.
 *
 * The input chain cannot work that way, because every model has input rules
 * -- established, loopback, ssh, panel -- so "the chain is empty" is never
 * true and the guard would never fire. Each service rule is considered on
 * its own instead, and skipped if the model already carries a rule matching
 * the same traffic under any id. Somebody's hand-written DHCP accept is
 * recognised as the rule it is rather than duplicated beside itself.
 *
 * # WHY THEY GO AT THE END
 *
 * Appended, not prepended. First match wins, so appending cannot override a
 * rule somebody wrote -- if they have a drop on udp/67, their drop still
 * matches first and this repair does not silently reverse it. Prepending an
 * accept would. The forward rules keep DayZero's own internal order
 * (established before the LAN accept) because they are added as a pair into
 * a chain that was empty, where there is nothing to be after.
 *
 * Nothing is inferred. The interface is taken from configuration or the
 * repair does not run: the panel does know which interface is the uplink,
 * and guessing the LAN from it would cost somebody their network when the
 * guess is wrong, which is not a trade worth making to save editing one
 * line of panel.conf.
 */
func repairLanRules(rs *nftconf.Ruleset, lanIface string, panelPort, sshPort int) []string {
	want := nftconf.LanDependentRules(panelPort, sshPort, lanIface)
	if len(want) == 0 {
		return nil
	}

	forwardOccupied := false
	for _, r := range rs.Rules {
		if r.Chain == "forward" {
			forwardOccupied = true
			break
		}
	}

	var added []string
	for _, w := range want {
		if w.Chain == "forward" && forwardOccupied {
			continue
		}
		have := false
		for _, r := range rs.Rules {
			if r.ID == w.ID || nftconf.SameTraffic(r, w) {
				have = true
				break
			}
		}
		if have {
			continue
		}
		rs.Rules = append(rs.Rules, w)
		added = append(added, w.ID)
	}
	return added
}

/* liveTunnel is gone, and the reason is worth keeping.
 *
 * It stat'd /sys/class/net/<name> and returned "" when the interface was
 * absent, on the belief that a masquerade naming a missing interface
 * would be refused or silently dead.
 *
 * BOTH HALVES OF THAT WERE WRONG. `oifname` matches by NAME at packet
 * time -- it does not resolve to an interface index when the rule loads,
 * so nft accepts it whether or not the interface exists, and it starts
 * working the moment one appears. (`oif` is the one that resolves at
 * load time. They are a letter apart and not the same thing.) Tested
 * against real nft rather than assumed, which is what I should have done
 * the first time.
 *
 * And the check caused exactly the failure it was meant to prevent. The
 * firewall is established when the broker starts; wg-quick brings the
 * tunnel up afterwards. So the rule was omitted at boot, and
 * ensureRuleset returns early once a ruleset and model both exist --
 * nothing re-renders. A machine with a working tunnel had no masquerade
 * for it, which is what the user saw.
 *
 * The interface name comes from the config either way, so a machine with
 * no tunnel carries one rule that never matches. That is a far better
 * failure than a machine with a tunnel that silently does not route.
 */

/* renderFirewallModel is fw.ruleset.render's work, and what
 * fw.ruleset.check and fw.ruleset.commit install (1.92.1). */
func renderFirewallModel(ctx context.Context, raw json.RawMessage, cfg FirewallConfig) (rendered, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return rendered{Problems: []string{"no model was sent; the panel renders the ruleset from it"}}, nil
	}
	var rs nftconf.Ruleset
	if err := json.Unmarshal(raw, &rs); err != nil {
		return rendered{}, proto.Errorf(proto.CodeBadArgs, "args must be a firewall model")
	}
	/* Not a router (1.96.0): the model is the person's own rules, added
	 * to the base firewall's automatic ones. */
	if cfg.routerOff() {
		return renderHostModel(rs, cfg)
	}
	/* A model naming another table would install a ruleset the
	 * remove and rollback paths do not know about. Refused here
	 * rather than accommodated: there is no reason for the panel's
	 * firewall to live anywhere but its own table, and silently
	 * accepting one would make ManagedTable a lie. */
	if rs.TableName != "" && rs.TableName != ManagedTable {
		return rendered{Problems: []string{
			"the panel manages the " + ManagedTable + " table; this model names " + rs.TableName,
		}}, nil
	}
	if errs := rs.Validate(); len(errs) > 0 {
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Error())
		}
		return rendered{Problems: msgs}, nil
	}
	body, err := cfg.withLocal(&rs).RenderFor(time.Now(), cfg.exits(cfg.uplink(ctx))...)
	if err != nil {
		return rendered{Problems: []string{err.Error()}}, nil
	}
	model, _ := json.Marshal(rs)
	return rendered{Body: body, Model: model}, nil
}

/* settleRouterMode makes Router's recorded state agree with the firewall
 * that is installed, when a change was undone while the broker was down
 * (1.96.0).
 *
 * Switching Router is a firewall change with a confirm window. Undone
 * while the broker runs, the manager says so (OnSettled) and Router is
 * put back there and then. Undone by Recover at start -- the window passed
 * while the broker was down -- nobody is told, because nothing is
 * listening yet: the file is back to what it was and the state file still
 * says what was being tried. The file is the truth here, since it is what
 * the kernel runs; so its mode wins. Only a file that says its mode: one
 * from before 1.96.0 says nothing, and the state file's word stands.
 */
func settleRouterMode(mgr *CommitManager, cfg FirewallConfig, rm *routerModule) {
	if cfg.Gate == nil || mgr.Pending() != nil {
		return
	}
	if _, known := cfg.Gate.known["router"]; !known {
		return
	}
	mode := installedMode(cfg.ConfPath)
	if mode == "" {
		return
	}
	on := mode == "router"
	if cfg.Gate.Enabled("router") == on {
		return
	}
	cfg.Gate.Restore("router", on, "a Router change that was not confirmed")
	// And what Router runs besides the firewall (review M9).
	if rm != nil {
		if on {
			rm.startRouting(rm.routerModel())
		} else {
			rm.stopRouting()
		}
	}
	cfg.Logger.Printf("Router is %s again: switching it was not confirmed before the panel restarted",
		map[bool]string{true: "on", false: "off"}[on])
}

/* exits is every way a LAN packet may leave by, for RenderFor: the
 * uplink, then every tunnel (1.211.0: there may be several). */
func (cfg FirewallConfig) exits(uplink string) []string {
	return append([]string{uplink, cfg.TunnelIface}, cfg.ExtraTunnels...)
}

// isTunnel is whether name is one of the VPN's tunnels.
func (cfg FirewallConfig) isTunnel(name string) bool {
	if name != "" && name == cfg.TunnelIface {
		return true
	}
	for _, t := range cfg.ExtraTunnels {
		if t == name {
			return true
		}
	}
	return false
}
