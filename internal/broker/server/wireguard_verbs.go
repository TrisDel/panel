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
	"time"

	"panel/internal/broker/proto"
	"panel/internal/wgconf"
	"panel/internal/wgstate"
)

// WireguardConfig configures the WireGuard verbs.
type WireguardConfig struct {
	/* ExportApply receives a function that installs a tunnel
	 * configuration through this subject's commit manager.
	 *
	 * So another subject -- split tunnelling, which needs `Table = off`
	 * -- can change the tunnel without touching its file. The manager is
	 * created inside RegisterWireguardVerbs and there is otherwise no way
	 * to reach it.
	 */
	ExportApply func(func(ctx context.Context, body string) error)

	// Dir is where wg-quick looks: /etc/wireguard.
	Dir string
	// Interface is the tunnel this panel manages. One, deliberately --
	// see RegisterWireguardVerbs.
	Interface string
	// WgQuickPath and WgPath are the tools. Named so a test can point
	// them at something harmless and so a machine that puts them
	// somewhere unusual can say where.
	WgQuickPath string
	WgPath      string
	StateDir    string

	/* ClearSplit removes split tunnelling -- its marking rules, routing
	 * table, rule and saved choice -- for vpn.tunnel.delete (1.91.12).
	 * Filled in by the split subject, which is registered after this one
	 * (see SplitConfig.ExportClear), so it is called through, never
	 * copied: nil at registration is normal. */
	ClearSplit func(ctx context.Context) (had bool, err error)

	/* The module gate and split tunnelling's pause and resume, for
	 * disabling and enabling the VPN module (1.92.0). See
	 * wireguard_module.go. PauseSplit and ResumeSplit are filled in by
	 * the split subject after this one registers, so they are called
	 * through closures, like ClearSplit. */
	Gate        *ModuleGate
	PauseSplit  func(ctx context.Context) error
	ResumeSplit func(ctx context.Context) error
	/* UpAtStart brings the tunnel up when the broker starts (1.134.0,
	 * decision 182): the VPN on, a configuration there, and not taken down
	 * by somebody since it last changed -- trying every UpRetry (30 s)
	 * until it is up, since at boot the uplink and the names may not be
	 * there yet. Set by the broker's start; off in tests that build the
	 * module. */
	UpAtStart bool
	UpRetry   time.Duration

	/* The tools the delete needs beyond wg-quick, overridable so a test
	 * never reaches the machine's own systemd or resolver. Empty means
	 * look them up; a tool that is not installed is a step with nothing
	 * to undo, not a failure. */
	SystemctlPath  string
	ResolvconfPath string
	IPPath         string

	/* RouteVia names the interface this machine's reply to an address
	 * would leave by (1.92.7) -- which is what decides whether disabling
	 * the VPN would cut a session off. nil asks the kernel (`ip route
	 * get`); tests give an answer. */
	RouteVia func(ctx context.Context, addr netip.Addr) (string, error)
	Logger   *log.Logger
	Auditor  *Auditor

	/* Extra are the tunnels after the first (1.211.0; wireguard_tunnels.go),
	 * by interface: each dials out, with its own file, model and devices.
	 * The *For hooks are ClearSplit, PauseSplit, ResumeSplit and
	 * ExportApply for any of them, by interface. */
	Extra          []string
	ClearSplitFor  func(ctx context.Context, iface string) (bool, error)
	PauseSplitFor  func(ctx context.Context, iface string) error
	ResumeSplitFor func(ctx context.Context, iface string) error
	ExportApplyFor func(func(ctx context.Context, iface, body string) error)
}

/* RegisterWireguardVerbs installs the tunnel verbs.
 *
 * # ONE TUNNEL
 *
 * The panel manages a single interface. WireGuard supports any number and
 * an appliance could reasonably run two -- a road-warrior tunnel and a
 * site-to-site link -- but every part of this would then need to say which
 * one it meant, and the page would be a list of tunnels before it was
 * anything else. One is what the mockup shows and what a household needs;
 * a second can be added when something actually wants it.
 *
 * # WHY VERIFY MATTERS MORE HERE THAN ANYWHERE ELSE
 *
 * `wg-quick up` is a shell script running a sequence: ip link add, wg
 * setconf, ip address add, ip link set up, then routes. **If a middle step
 * fails it does not unwind.** The interface is left existing, addressed,
 * and not carrying traffic.
 *
 * So there are three outcomes, not two, and the third looks like success
 * to anything that only reads an exit code. VerifyCmd asks `wg show
 * <iface>` afterwards, which reports nothing for an interface that is not
 * really up.
 *
 * # AND WHY APPLY BEGINS WITH A DOWN
 *
 * wg-quick refuses to bring up an interface that already exists. Since a
 * change to a running tunnel is the ordinary case -- adding a peer -- the
 * apply is down-then-up, with the down permitted to fail because on a
 * fresh machine there is nothing to take down.
 *
 * The cost is honest and worth stating in the UI: applying any change
 * drops every connected peer for a moment. WireGuard has no way to reload
 * a configuration without it.
 */
func RegisterWireguardVerbs(reg *Registry, cfg WireguardConfig) error {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.Dir == "" {
		cfg.Dir = "/etc/wireguard"
	}
	if cfg.Interface == "" {
		cfg.Interface = "wg0"
	}
	wgQuick := cfg.WgQuickPath
	if wgQuick == "" {
		wgQuick = "wg-quick"
	}
	wgBin := cfg.WgPath
	if wgBin == "" {
		wgBin = "wg"
	}
	confPath := filepath.Join(cfg.Dir, cfg.Interface+".conf")

	/* RESOLVCONF, checked before anything is brought up.
	 *
	 * A `DNS =` line makes wg-quick call `resolvconf`, which minimal
	 * Debian does not have. Without this check the failure arrives as a
	 * wall of wg-quick's own output, twice -- once for the attempt and
	 * once for the recovery, which fails identically because it runs the
	 * same tunnel through the same missing command:
	 *
	 *	resolvconf: command not found
	 *	loading the ruleset failed and the previous one was restored ...
	 *	and recovery failed too: ...
	 *
	 * Two hundred characters of shell tracing in which the four words that
	 * matter appear twice, and nothing says what to install. The DNS line
	 * is the operator's own, taken from the configuration their provider
	 * gave them, so refusing it is wrong; saying what is missing before
	 * touching the interface is right.
	 */
	if body, err := os.ReadFile(confPath); err == nil {
		if c, err := wgconf.Parse(string(body)); err == nil && c.Config.DNS != "" {
			if _, err := exec.LookPath("resolvconf"); err != nil {
				return fmt.Errorf("this tunnel sets DNS = %s, and wg-quick "+
					"needs resolvconf to apply it, which is not installed. "+
					"Install it (openresolv on Debian) and try again, or "+
					"remove the DNS line from the tunnel", c.Config.DNS)
			}
		}
	}

	/* down-then-up, as one shell command.
	 *
	 * `|| true` on the down because a fresh machine has nothing to take
	 * down and that is not a failure. The up is what decides the outcome.
	 */
	apply := []string{"sh", "-c",
		fmt.Sprintf("%s down %s >/dev/null 2>&1 || true; %s up %s",
			shQuote(wgQuick), shQuote(cfg.Interface),
			shQuote(wgQuick), shQuote(cfg.Interface))}

	mgr, err := NewCommitManager(CommitConfig{
		/* A tunnel change settled can change its listen port, which the
		 * base firewall opens (review M10, 1.96.0). */
		OnSettled: func(scope string, confirmed bool) {
			if cfg.Gate != nil {
				goBackground(func() { cfg.Gate.Changed(context.Background(), "a VPN change settled", "") })
			}
		},
		Name:     "wg",
		ConfPath: confPath,
		StateDir: cfg.StateDir,
		Logger:   cfg.Logger,
		Auditor:  cfg.Auditor,

		/* No CheckCmd, declared rather than left empty.
		 *
		 * wg-quick has no check mode: unlike `nft -c -f` and `dnsmasq
		 * --test`, there is no way to ask whether a configuration would
		 * work without trying it. NoValidator says that is the truth
		 * about the tool rather than a forgotten setting -- an empty
		 * CheckCmd is refused by default precisely so a subject that does
		 * have a validator cannot lose it silently.
		 *
		 * What stands in its place: wgconf.Validate before the verb is
		 * reached, VerifyCmd after applying, and the rollback timer --
		 * which here is the first line of defence rather than the second.
		 */
		NoValidator: true,
		ApplyCmd:    apply,

		// The file holds the private key; 0600 whatever mode it had.
		MaxMode: 0o600,

		// The interface has to actually be up afterwards; see the note
		// above about wg-quick not unwinding.
		VerifyCmd: []string{wgBin, "show", cfg.Interface},

		// Restoring the file is not enough -- the running tunnel is still
		// the bad one until it is taken down and brought back.
		RecoverCmd: apply,

		/* Through systemd when the broker is confined (1.104.0, decision
		 * 56 as extended for wg-quick): its resolvconf hooks must run, and
		 * a wireguard-go it starts must not stay confined. */
		Outside: true,
	})
	if err != nil {
		return err
	}

	/* Re-render the tunnel from the stored model when the file is gone.
	 *
	 * The firewall and dnsmasq already do this -- ensureRuleset and
	 * ensureDnsmasqConf both write their configuration when it is absent,
	 * from the model that persists. The tunnel did not, which mattered
	 * the moment the appliance was meant to run with a read-only root: a
	 * reboot would leave the VPN page showing a tunnel and no wg0.conf
	 * for wg-quick to bring up.
	 *
	 * It is also the right behaviour on an ordinary machine. A file
	 * deleted by hand should come back from what the panel knows, rather
	 * than leaving the panel describing a tunnel that is not there.
	 */
	/* Built here, before the verbs, so bringing the tunnel down and
	 * deleting it can ask the same question disabling does (1.92.7). */
	vpn := vpnModule{cfg: cfg, mgr: mgr, confPath: confPath, wgQuick: wgQuick, wgBin: wgBin}

	if err := ensureWireguardConf(confPath, mgr, cfg.Logger); err != nil {
		cfg.Logger.Printf("WARNING: could not restore the tunnel configuration: %v", err)
	}

	keys := newWGKeys(mgr) // 1.135.2: wireguard_keys.go

	registerCommitVerbs(reg, commitVerbs{
		/* From the model, never the caller's text (1.92.1): a body could
		 * carry `PostUp =`, which wg-quick runs as root -- the thing the
		 * importer already refuses to carry over. The model's keys are
		 * this end's (1.135.2). */
		Render: func(ctx context.Context, req proto.Request) (rendered, error) {
			var a struct {
				Model json.RawMessage `json:"model"`
			}
			json.Unmarshal(req.Args, &a)
			r, _, err := renderWGRequest(a.Model, keys)
			return r, err
		},
		// The body a page sends back has its keys redacted (1.135.2).
		Redact:  wgconf.Redacted,
		Module:  "vpn",
		Prefix:  "vpn.conf",
		Subject: "the VPN tunnel",
		Manager: mgr,
	})

	/* Handed out so split tunnelling can set `Table = off` without
	 * writing this subject's file.
	 *
	 * The manager validates, installs and restarts exactly as the VPN
	 * page's own save does, so the boundary holds and the work still gets
	 * done. See setTunnelRouting.
	 *
	 * NoConfirm: a rollback would undo the routing handover while leaving
	 * the split rules in place, which is the half-applied state the whole
	 * thing is written to avoid -- and the panel is not reached over the
	 * tunnel, so nothing here can lock anybody out.
	 */
	if cfg.ExportApply != nil {
		cfg.ExportApply(func(ctx context.Context, body string) error {
			_, err := mgr.CommitWith(body, CommitOpts{
				NoConfirm: true,
				Actor:     "panel",
				Note:      "handed the tunnel's routing over for split tunnelling",
			})
			return err
		})
	}

	/* Every tunnel (1.211.0; wireguard_tunnels.go): this one first, then
	 * those after it, each dialing out. */
	tunnels := &wgTunnels{list: []*wgTunnel{{cfg: cfg, mgr: mgr, confPath: confPath, keys: keys, vpn: vpn, first: true}}}
	for _, iface := range cfg.Extra {
		if iface == "" || iface == cfg.Interface {
			continue
		}
		t, err := newExtraTunnel(cfg, iface, wgQuick, wgBin)
		if err != nil {
			return fmt.Errorf("tunnel %s: %w", iface, err)
		}
		tunnels.list = append(tunnels.list, t)
	}
	registerTunnelVerbs(reg, tunnels, cfg, wgBin)

	// Render, on this side, so wgconf.Validate decides what is
	// installable rather than a browser deciding it.
	reg.Add(&Verb{
		Name:    "vpn.conf.render",
		Module:  "vpn",
		Summary: "Turn a tunnel model into a wg-quick configuration, without installing it.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, perr := tunnels.pick(req.Args)
			if perr != nil {
				return nil, perr
			}
			r, c, err := renderWGRequest(req.Args, t.keys)
			if err != nil {
				return nil, err
			}
			if len(r.Problems) > 0 {
				return map[string]any{"ok": false, "problems": r.Problems}, nil
			}
			return map[string]any{"ok": true, "body": wgconf.Redacted(r.Body), "model": c.Stripped()}, nil
		},
	})

	/* The stored model, with the private key removed.
	 *
	 * This is the read a page makes, and a page runs in a browser. The
	 * key is in the model because the renderer needs it and there is
	 * nowhere else for it to live; it does not follow that it should be
	 * sent to anything that asks. Stripped here rather than in the module
	 * so the boundary is at the privileged end.
	 */
	reg.Add(&Verb{
		Name:       "vpn.conf.model",
		Module:     "vpn",
		Summary:    "The tunnel as the panel stores it, without the private key.",
		Mutates:    false,
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, perr := tunnels.pick(req.Args)
			if perr != nil {
				return nil, perr
			}
			c, err := loadWGModel(t.mgr)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return map[string]any{"model": nil}, nil
				}
				return map[string]any{"unavailable": err.Error()}, nil
			}
			// The peers' preshared keys too (1.135.2).
			return map[string]any{"model": c.Stripped()}, nil
		},
	})

	/* A fresh tunnel: keys, an address, a port.
	 *
	 * Generating the key here rather than in the module or the browser is
	 * the whole point -- a private key that has been through a browser has
	 * been in a page's memory, a fetch body and possibly a log. This
	 * returns only the public half.
	 */
	reg.Add(&Verb{
		Name:    "vpn.conf.create",
		Module:  "vpn",
		Summary: "Generate a key and a starting configuration for a new tunnel.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, perr := tunnels.pick(req.Args)
			if perr != nil {
				return nil, perr
			}
			if !t.first {
				return nil, proto.Errorf(proto.CodeBadArgs,
					"devices dial in to the first tunnel only; a tunnel after it dials out")
			}
			var a struct {
				DNS string `json:"dns"`
			}
			json.Unmarshal(req.Args, &a)

			priv, pub, err := wgconf.GenerateKey()
			if err != nil {
				return nil, err
			}
			c := wgconf.Default(t.cfg.Interface, 51820, a.DNS)
			c.PrivateKey = priv
			c.PublicKey = pub
			/* Returned without its private key (1.135.2): it used to come
			 * back whole, "stripped by the module", which it never was --
			 * the page had it. Held here for the render and commit that
			 * follow, by its public key. */
			t.keys.hold(*c)
			return map[string]any{"model": c.Stripped()}, nil
		},
	})

	/* A peer's own configuration, for the device that will connect.
	 *
	 * The peer needs a private key too, and the same reasoning applies:
	 * generated here, handed over once, and not stored. The panel keeps
	 * only the public half, which is all WireGuard needs at this end --
	 * so a peer configuration that is lost cannot be recovered and has to
	 * be regenerated. That is a property of WireGuard, not a limitation
	 * of the panel, and the page should say so.
	 */
	reg.Add(&Verb{
		Name:    "vpn.peer.create",
		Module:  "vpn",
		Summary: "Generate a key pair and a configuration for a new peer.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, perr := tunnels.pick(req.Args)
			if perr != nil {
				return nil, perr
			}
			var a struct {
				Name     string `json:"name"`
				Address  string `json:"address"`
				Endpoint string `json:"endpoint"`
				DNS      string `json:"dns"`
			}
			if err := json.Unmarshal(req.Args, &a); err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "args must be an object")
			}
			server, err := loadWGModel(t.mgr)
			if err != nil {
				return map[string]any{"ok": false,
					"problem": "there is no tunnel to add a peer to"}, nil
			}
			priv, pub, err := wgconf.GenerateKey()
			if err != nil {
				return nil, err
			}
			body := wgconf.PeerFile(&server, priv, a.Address, a.Endpoint, a.DNS)
			return map[string]any{
				"ok": true,
				// What to add at this end.
				"peer": wgconf.Peer{
					Name:       a.Name,
					PublicKey:  pub,
					AllowedIPs: []string{a.Address},
				},
				/* What to give the device. Returned once and never stored
				 * -- the panel keeps only the public key, so this cannot
				 * be shown again. */
				"config": body,
			}, nil
		},
	})

	/* Import a configuration somebody was given.
	 *
	 * The other way a tunnel exists: a provider or another site hands over
	 * a file, and this machine dials out through it. No listen port, one
	 * peer that is their server, and usually AllowedIPs of 0.0.0.0/0 --
	 * meaning everything goes through the tunnel.
	 *
	 * Parsed here rather than in the page because the file contains a
	 * private key, and a key that has been parsed in a browser has been in
	 * its memory. The page sends the text and gets back a model with the
	 * key stripped, exactly as vpn.conf.model does.
	 */
	reg.Add(&Verb{
		Name:    "vpn.conf.import",
		Module:  "vpn",
		Summary: "Read a wg-quick configuration, without installing it.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, perr := tunnels.pick(req.Args)
			if perr != nil {
				return nil, perr
			}
			var a struct {
				Body string `json:"body"`
			}
			if err := json.Unmarshal(req.Args, &a); err != nil || a.Body == "" {
				return nil, proto.Errorf(proto.CodeBadArgs, "args must carry a configuration")
			}
			parsed, err := wgconf.Parse(a.Body)
			if err != nil {
				return map[string]any{"ok": false, "problems": []string{err.Error()}}, nil
			}
			c := parsed.Config
			c.Interface = t.cfg.Interface
			/* A tunnel after the first dials out (1.211.0): no listen
			 * port, no DNS line, the panel routing. Said, beside what the
			 * parser itself left out. */
			if !t.first {
				parsed.Notes = append(parsed.Notes, dialingOut(&c)...)
			}
			/* Parse builds a Config from a file and has no reason to know
			 * about model versions, so an imported tunnel was stored with
			 * "version":0 while a created one had 1. Nothing reads it yet,
			 * which is why it went unnoticed -- and exactly why it should
			 * be right before something does. */
			c.Version = wgconf.Version
			/* The public key is derived rather than asked for: a wg-quick
			 * file carries only the private half, and every page that
			 * shows "this machine's key" needs the public one. */
			if pub, err := wgconf.PublicKeyOf(c.PrivateKey); err == nil {
				c.PublicKey = pub
			}
			if problems := c.Validate(); len(problems) > 0 {
				msgs := make([]string, 0, len(problems))
				for _, p := range problems {
					msgs = append(msgs, p.Error())
				}
				return map[string]any{"ok": false, "problems": msgs}, nil
			}
			body, err := c.Render(time.Now())
			if err != nil {
				return map[string]any{"ok": false, "problems": []string{err.Error()}}, nil
			}

			/* The model and the file go back without the keys (1.135.2),
			 * which are held here for the commit that follows -- the same
			 * path vpn.conf.create uses. */
			t.keys.hold(c)
			return map[string]any{
				"ok": true, "model": c.Stripped(), "body": wgconf.Redacted(body),
				/* What was not carried over. The parser keeps these rather
				 * than dropping them silently, and the page must show them
				 * -- a PostUp hook that was ignored is a difference between
				 * what somebody was given and what is running. */
				"notes":  parsed.Notes,
				"unread": parsed.Unread,
				"serves": c.Serves(),
				// Which tunnel it is for: "new" picks one (1.211.0).
				"tunnel": t.cfg.Interface,
				"first":  t.first,
			}, nil
		},
	})

	/* Change the peer list, without the model crossing a browser.
	 *
	 * The page cannot send a whole model back: vpn.conf.model strips the
	 * private key before answering, deliberately, so the model a page
	 * holds is one that will not render -- "private_key: is required".
	 * Every VPN edit was broken by that, which nobody noticed because
	 * adding a tunnel and adding a peer both build their model from a
	 * verb response that still had the key.
	 *
	 * So the page sends the *change* and the broker applies it to the
	 * model it already has. The same shape the interfaces page uses,
	 * where one stanza is sent and merged into the file here.
	 */
	/* Bring the tunnel up or down.
	 *
	 * Missing until 1.31.2, and its absence was the whole problem with
	 * this page: it said "Down -- configured but not running" and offered
	 * nothing to do about it. A page that reports a fault and cannot act
	 * on it sends somebody to a terminal, which on an appliance means
	 * sends them nowhere.
	 *
	 * The tunnel could only ever be started as a side effect of
	 * committing a configuration change. So a machine whose tunnel was
	 * down for any other reason -- a reboot, a partition that did not
	 * mount, wg-quick failing once -- had no way back except ssh.
	 */
	reg.Add(&Verb{
		Name:    "vpn.tunnel.set",
		Module:  "vpn",
		Summary: "Bring the tunnel up or down.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, perr := tunnels.pick(req.Args)
			if perr != nil {
				return nil, perr
			}
			var a struct {
				Up bool `json:"up"`
			}
			if err := json.Unmarshal(req.Args, &a); err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "args must be an object")
			}

			if a.Up {
				/* Refused rather than attempted when there is no file:
				 * wg-quick's own error for a missing configuration names
				 * a path and not the reason, and the reason here is that
				 * the panel has nothing to bring up. */
				if _, err := os.Stat(t.confPath); err != nil {
					return map[string]any{"ok": false,
						"problem": "there is no tunnel configured to bring up"}, nil
				}
			}

			/* Down, from a session the tunnel carries, is refused
			 * (1.92.7), for disabling's reason: nothing could bring it
			 * back up afterwards from where the request came from. */
			if !a.Up && t.vpn.isUp(ctx) {
				if through, addr := t.vpn.arrivedThroughTunnel(ctx, req.Actor.RemoteAddr); through {
					return map[string]any{"ok": false, "problem": cutOffProblem("taking the tunnel down", addr)}, nil
				}
			}
			verb := "down"
			if a.Up {
				verb = "up"
			}
			argv := outside([]string{wgQuick, verb, t.cfg.Interface})
			out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
			if err != nil {
				/* wg-quick writes what went wrong to stderr and it is
				 * usually specific -- a key that will not parse, an
				 * address already in use. Passed through rather than
				 * replaced with "it failed". */
				msg := strings.TrimSpace(string(out))
				if msg == "" {
					msg = err.Error()
				}
				return map[string]any{"ok": false, "problem": msg}, nil
			}
			cfg.Logger.Printf("tunnel %s brought %s by %s", t.cfg.Interface, verb, req.Actor.User)
			/* Its devices back on it at once (1.211.0), rather than at the
			 * next look thirty seconds on. */
			if a.Up && t.cfg.ResumeSplit != nil {
				if err := t.cfg.ResumeSplit(ctx); err != nil {
					cfg.Logger.Printf("WARNING: tunnel %s: split tunnelling did not apply: %v", t.cfg.Interface, err)
				}
			}
			// Down by somebody stays down at the next start; up, comes up again (1.134.0).
			t.vpn.recordDown(!a.Up)
			// Its listen port opens or closes with it (review, 1.96.0).
			if cfg.Gate != nil {
				who := req.Actor.User
				goBackground(func() { cfg.Gate.Changed(context.Background(), "the VPN tunnel brought "+verb, who) })
			}
			return map[string]any{"ok": true, "up": a.Up}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "vpn.peer.set",
		Module:  "vpn",
		Summary: "Add, rename or remove a peer, keeping the rest of the tunnel as it is.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, perr := tunnels.pick(req.Args)
			if perr != nil {
				return nil, perr
			}
			var a struct {
				// Which peer, by the one field WireGuard matches on.
				PublicKey string `json:"public_key"`
				// What to do: "add", "rename", "edit" or "remove".
				Action string `json:"action"`
				Name   string `json:"name"`
				// For "add" only.
				Peer *wgconf.Peer `json:"peer"`

				/* For "edit". Pointers so that absent and zero are
				 * different things: a keepalive of 0 means "do not send
				 * keepalives", which is a real setting and not the same
				 * as "leave it alone". A plain int could not tell the
				 * two apart and would silently clear it on every edit
				 * that did not mention it. */
				Keepalive  *int      `json:"keepalive"`
				AllowedIPs *[]string `json:"allowed_ips"`
			}
			if err := json.Unmarshal(req.Args, &a); err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "args must be an object")
			}

			c, err := loadWGModel(t.mgr)
			if err != nil {
				return map[string]any{"ok": false,
					"problems": []string{"there is no tunnel to change"}}, nil
			}

			switch a.Action {
			case "add":
				if a.Peer == nil || !wgconf.ValidKey(a.Peer.PublicKey) {
					return nil, proto.Errorf(proto.CodeBadArgs, "add needs a peer with a key")
				}
				c.Peers = append(c.Peers, *a.Peer)
			case "rename":
				found := false
				for i := range c.Peers {
					if c.Peers[i].PublicKey == a.PublicKey {
						c.Peers[i].Name = a.Name
						found = true
					}
				}
				if !found {
					return map[string]any{"ok": false,
						"problems": []string{"no peer with that key"}}, nil
				}
			case "edit":
				/* Keepalive and AllowedIPs, which are the two things
				 * about a peer somebody needs to change after adding it.
				 *
				 * AllowedIPs is the consequential one: it is both what
				 * this end will accept from the peer and what it routes
				 * to it, so narrowing it silently stops traffic that was
				 * working. Validate runs over the whole model below and
				 * refuses an empty list, an unparseable prefix, or one
				 * that collides with another peer.
				 */
				found := false
				for i := range c.Peers {
					if c.Peers[i].PublicKey != a.PublicKey {
						continue
					}
					found = true
					if a.Keepalive != nil {
						c.Peers[i].Keepalive = *a.Keepalive
					}
					if a.AllowedIPs != nil {
						c.Peers[i].AllowedIPs = *a.AllowedIPs
					}
					if a.Name != "" {
						c.Peers[i].Name = a.Name
					}
				}
				if !found {
					return map[string]any{"ok": false,
						"problems": []string{"no peer with that key"}}, nil
				}

			case "remove":
				kept := c.Peers[:0]
				for _, p := range c.Peers {
					if p.PublicKey != a.PublicKey {
						kept = append(kept, p)
					}
				}
				if len(kept) == len(c.Peers) {
					return map[string]any{"ok": false,
						"problems": []string{"no peer with that key"}}, nil
				}
				c.Peers = kept
			default:
				return nil, proto.Errorf(proto.CodeBadArgs,
					"action must be add, rename, edit or remove")
			}

			if problems := c.Validate(); len(problems) > 0 {
				msgs := make([]string, 0, len(problems))
				for _, p := range problems {
					msgs = append(msgs, p.Error())
				}
				return map[string]any{"ok": false, "problems": msgs}, nil
			}
			body, err := c.Render(time.Now())
			if err != nil {
				return map[string]any{"ok": false, "problems": []string{err.Error()}}, nil
			}
			/* The rendered file and the model go back to the page, which
			 * sends them to commit: without the keys (1.135.2), which
			 * commit takes from the stored configuration. */
			return map[string]any{"ok": true, "body": wgconf.Redacted(body), "model": c.Stripped()}, nil
		},
	})

	/* Deleting the tunnel (1.91.12).
	 *
	 * There was no such thing. The page could remove peers and take the
	 * tunnel down, and nothing more -- and "down" is not "gone": the file,
	 * the stored model (from which ensureWireguardConf rewrites the file
	 * at every start), split tunnelling's saved choice (re-applied every
	 * thirty seconds while the interface exists), the resolver record
	 * wg-quick adds for a DNS line, and anything that brings wg-quick up
	 * at boot all stayed. Reported by the operator after removing a
	 * tunnel: it "still doesn't properly remove it".
	 *
	 * So one verb undoes all of it, in an order where every step still
	 * has what it needs: split first (it routes into the interface), then
	 * the interface (wg-quick down reads the file for its DNS and routes),
	 * then what makes it come back, then the files.
	 *
	 * The tunnel's name has to be sent as `confirm`. The private key goes
	 * with it and cannot be recovered, and every device that used the
	 * tunnel needs a new configuration -- a verb that did this on an
	 * empty request is one stray call from that.
	 */
	reg.Add(&Verb{
		Name:    "vpn.tunnel.delete",
		Module:  "vpn",
		Summary: "Delete the tunnel: take it down and remove its configuration, keys, split tunnelling and start-up.",
		Mutates: true,
		Validate: func(args json.RawMessage) error {
			t, perr := tunnels.pick(args)
			if perr != nil {
				return perr
			}
			var a struct {
				Confirm string `json:"confirm"`
			}
			json.Unmarshal(args, &a)
			if a.Confirm != t.cfg.Interface {
				return proto.Errorf(proto.CodeBadArgs,
					"to delete the tunnel, send its name (%s) as confirm", t.cfg.Interface)
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, perr := tunnels.pick(req.Args)
			if perr != nil {
				return nil, perr
			}
			if _, err := os.Stat(t.mgr.pendingPath()); err == nil {
				return map[string]any{"ok": false, "problem": "a change to the tunnel " +
					"is waiting to be confirmed; keep it or put it back first"}, nil
			}
			if t.vpn.isUp(ctx) {
				if through, addr := t.vpn.arrivedThroughTunnel(ctx, req.Actor.RemoteAddr); through {
					return map[string]any{"ok": false, "problem": cutOffProblem("deleting the tunnel", addr)}, nil
				}
			}
			removed, problems := deleteTunnel(ctx, t.cfg, t.mgr, t.confPath, wgQuick, wgBin)
			if len(problems) > 0 {
				cfg.Logger.Printf("WARNING: deleting tunnel %s by %s left something behind: %s",
					t.cfg.Interface, req.Actor.User, strings.Join(problems, "; "))
			}
			cfg.Logger.Printf("tunnel %s deleted by %s: %s", t.cfg.Interface,
				req.Actor.User, strings.Join(removed, ", "))
			return map[string]any{"ok": len(problems) == 0,
				"removed": removed, "problems": problems}, nil
		},
	})

	// What the kernel says, which is not what the file says.
	reg.Add(&Verb{
		Name:       "vpn.state",
		Module:     "vpn",
		Summary:    "What the tunnel is actually doing: peers, handshakes, traffic.",
		Mutates:    false,
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, perr := tunnels.pick(req.Args)
			if perr != nil {
				return nil, perr
			}
			out, err := exec.CommandContext(ctx, wgBin, "show", t.cfg.Interface, "dump").Output()
			if err != nil {
				/* No interface is an ordinary state, not an error: it is
				 * what every machine looks like before a tunnel is
				 * created, and what one looks like while the tunnel is
				 * down. */
				return map[string]any{"up": false}, nil
			}
			st := wgstate.ParseDump(t.cfg.Interface, string(out))
			return map[string]any{"up": true, "interface": st}, nil
		},
	})

	/* The VPN is an optional module (1.92.0): what disabling and enabling
	 * it do to the tunnel, and holding it down at start while it is off. */
	if cfg.Gate != nil {
		cfg.Gate.SetHooks("vpn", tunnels.hooks())
	}
	tunnels.start(cfg.UpAtStart)

	return nil
}

/* ensureWireguardConf writes wg0.conf from the stored model if it is
 * missing.
 *
 * Does nothing when the file is there: the file is what wg-quick reads and
 * somebody may have a reason for its current contents, so this restores
 * an absence rather than enforcing agreement. The same choice
 * ensureDnsmasqConf makes, and for the same reason -- overwriting a
 * working configuration at startup is not the panel's call.
 */
func ensureWireguardConf(confPath string, mgr *CommitManager, logger *log.Logger) error {
	if _, err := os.Stat(confPath); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}

	c, err := loadWGModel(mgr)
	if err != nil {
		// No model either: there is simply no tunnel, which is the state
		// every machine is in until somebody makes one.
		return nil
	}
	body, err := c.Render(time.Now())
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(confPath), 0o700); err != nil {
		return err
	}
	// 0600: it holds the private key.
	if err := os.WriteFile(confPath, []byte(body), 0o600); err != nil {
		return err
	}
	logger.Printf("the tunnel configuration was missing; wrote it from the "+
		"stored model (%s was not brought up)", confPath)
	return nil
}

/* deleteTunnel does the work of vpn.tunnel.delete, reporting what it
 * removed and what it could not.
 *
 * Every step runs even when an earlier one fails: a delete that stops
 * half-way leaves exactly the mixture it exists to clear up, and each
 * step is safe on its own. Something that was never there -- no split
 * tunnelling, no boot unit, no resolvconf -- is not a problem.
 */
func deleteTunnel(ctx context.Context, cfg WireguardConfig, mgr *CommitManager,
	confPath, wgQuick, wgBin string) (removed, problems []string) {
	iface := cfg.Interface
	isUp := func() bool {
		return exec.CommandContext(ctx, wgBin, "show", iface).Run() == nil
	}

	// 1. Split tunnelling: it routes into this interface.
	if cfg.ClearSplit != nil {
		if had, err := cfg.ClearSplit(ctx); err != nil {
			problems = append(problems, "split tunnelling: "+err.Error())
		} else if had {
			removed = append(removed, "split tunnelling")
		}
	}

	// 2. The interface. wg-quick down also removes its routes and the
	// resolver record for a DNS line; `ip link delete` is the fallback
	// for an interface wg-quick will not take down (no file, say).
	if isUp() {
		argv := outside([]string{wgQuick, "down", iface})
		out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
		if err != nil && isUp() {
			ip := cfg.IPPath
			if ip == "" {
				ip = "ip"
			}
			exec.CommandContext(ctx, ip, "link", "delete", "dev", iface).Run()
		}
		if isUp() {
			msg := strings.TrimSpace(string(out))
			if msg == "" && err != nil {
				msg = err.Error()
			}
			problems = append(problems, "the interface is still up: "+msg)
		} else {
			removed = append(removed, "the running tunnel")
		}
	}

	// 3. The resolver record, for a tunnel that was already down when a
	// DNS line had been applied. Both names wg-quick may have used.
	if rc := toolPath(cfg.ResolvconfPath, "resolvconf"); rc != "" {
		// Through systemd-run once confined (review, 1.106.0): resolvconf
		// writes /run and runs hooks from /etc.
		for _, name := range []string{iface, "tun." + iface} {
			argv := outside([]string{rc, "-d", name, "-f"})
			exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
		}
	}

	// 4. Whatever brings it up at boot. The panel never enables this, but
	// a tunnel set up by hand first usually was.
	if sc := toolPath(cfg.SystemctlPath, "systemctl"); sc != "" {
		unit := "wg-quick@" + iface + ".service"
		if exec.CommandContext(ctx, sc, "is-enabled", "--quiet", unit).Run() == nil {
			argv := outside([]string{sc, "disable", unit})
			if out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
				problems = append(problems, "could not stop it starting at boot: "+
					strings.TrimSpace(string(out)))
			} else {
				removed = append(removed, "starting at boot ("+unit+")")
			}
		}
	}

	// 5. The files: the configuration (with the private key), the model
	// it is rebuilt from at every start, and the copies kept for rollback.
	files := []string{confPath, mgr.ModelPath()}
	if old, err := filepath.Glob(filepath.Join(cfg.StateDir, "rollback-*.conf")); err == nil {
		files = append(files, old...)
	}
	gone := 0
	for _, f := range files {
		err := os.Remove(f)
		switch {
		case err == nil:
			gone++
		case !errors.Is(err, os.ErrNotExist):
			problems = append(problems, err.Error())
		}
	}
	if gone > 0 {
		removed = append(removed, "its configuration and keys")
	}
	return removed, problems
}

// toolPath is the configured path, or the tool found on PATH, or "".
func toolPath(configured, name string) string {
	if configured != "" {
		return configured
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	return ""
}

// loadWGModel reads the stored tunnel.
func loadWGModel(mgr *CommitManager) (wgconf.Config, error) {
	var c wgconf.Config
	body, err := os.ReadFile(mgr.ModelPath())
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(body, &c); err != nil {
		return c, fmt.Errorf("the stored tunnel could not be read: %w", err)
	}
	return c, nil
}

/* renderWGModel is vpn.conf.render's work, and what vpn.conf.commit
 * installs (1.92.1). */
func renderWGModel(raw json.RawMessage) (rendered, wgconf.Config, error) {
	var c wgconf.Config
	if len(raw) == 0 || string(raw) == "null" {
		return rendered{Problems: []string{"no model was sent; the panel renders the tunnel from it"}}, c, nil
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return rendered{}, c, proto.Errorf(proto.CodeBadArgs, "args must be a tunnel")
	}
	if problems := c.Validate(); len(problems) > 0 {
		msgs := make([]string, 0, len(problems))
		for _, p := range problems {
			msgs = append(msgs, p.Error())
		}
		return rendered{Problems: msgs}, c, nil
	}
	body, err := c.Render(time.Now())
	if err != nil {
		return rendered{Problems: []string{err.Error()}}, c, nil
	}
	model, _ := json.Marshal(c)
	return rendered{Body: body, Model: model}, c, nil
}

/* shQuote makes a string safe inside the sh -c command above.
 *
 * These values come from configuration rather than from a request, so this
 * is defence in depth rather than the only thing standing between an
 * interface name and a shell -- but an interface name is a string somebody
 * can set, and building a shell command out of one without quoting it is
 * how that stops being true.
 */
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
