package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
	"panel/internal/wgconf"
)

/* Several tunnels (1.211.0).
 *
 * The first tunnel is what there always was: wg0, its file, its model in
 * wg_state_dir, devices dialing in or this machine dialing out, a change
 * kept or put back from the band. The operator wanted more than one VPN
 * to dial out through, each device choosing which; so a tunnel after it --
 * wg1 to wg7 -- is a tunnel dialing out, made by importing a provider's
 * file, with:
 *
 *   - its file beside wg0.conf, and its model under tunnels/<iface>;
 *   - its own commit manager, applied without a confirm window: it dials
 *     out with the panel doing its routing (`Table = off`), so bringing it
 *     up moves nobody's traffic but the devices chosen for it, and cannot
 *     cut off the connection making the change;
 *   - no listen port and no DNS line: nothing dials in to it, and a DNS
 *     line would hand this machine's resolver to the provider;
 *   - its own devices (split_tunnels.go), each on one tunnel at a time.
 *
 * Every verb takes "tunnel" -- the interface -- and means the first when
 * it is not given, so a page or a test that knows of one tunnel goes on
 * as before. Import takes "new": the first tunnel when there is none, else
 * the first free one after it. */

// wgTunnel is one tunnel and everything that acts on it.
type wgTunnel struct {
	cfg      WireguardConfig // Interface and StateDir are this tunnel's
	mgr      *CommitManager
	confPath string
	keys     *wgKeys
	vpn      vpnModule
	first    bool
}

// exists is whether the tunnel is set up: a file or a model.
func (t *wgTunnel) exists() bool {
	if _, err := os.Stat(t.confPath); err == nil {
		return true
	}
	if _, err := os.Stat(t.mgr.ModelPath()); err == nil {
		return true
	}
	_, err := os.Stat(t.mgr.pendingPath())
	return err == nil
}

// wgTunnels is every tunnel, the first first.
type wgTunnels struct {
	list []*wgTunnel
}

/* pick is the tunnel args name ("tunnel"), the first when they name none;
 * "new" is the first free one. */
func (ts *wgTunnels) pick(args json.RawMessage) (*wgTunnel, error) {
	var a struct {
		Tunnel string `json:"tunnel"`
	}
	json.Unmarshal(args, &a)
	switch a.Tunnel {
	case "":
		return ts.list[0], nil
	case "new":
		for _, t := range ts.list {
			if !t.exists() {
				return t, nil
			}
		}
		return nil, proto.Errorf(proto.CodeBadArgs, "there are %d tunnels already, which is as many as the panel keeps", len(ts.list))
	}
	for _, t := range ts.list {
		if t.cfg.Interface == a.Tunnel {
			return t, nil
		}
	}
	return nil, proto.Errorf(proto.CodeBadArgs, "there is no tunnel %q", a.Tunnel)
}

// byIface is the tunnel with that interface.
func (ts *wgTunnels) byIface(iface string) *wgTunnel {
	for _, t := range ts.list {
		if t.cfg.Interface == iface {
			return t
		}
	}
	return nil
}

/* newExtraTunnel makes a tunnel after the first: the first's settings,
 * with its own interface, file, state and split hooks. */
func newExtraTunnel(cfg WireguardConfig, iface, wgQuick, wgBin string) (*wgTunnel, error) {
	t := cfg
	t.Interface = iface
	t.StateDir = filepath.Join(cfg.StateDir, "tunnels", iface)
	t.Extra = nil
	t.UpAtStart = false // started by the set, below
	t.ClearSplit, t.PauseSplit, t.ResumeSplit = nil, nil, nil
	if cfg.ClearSplitFor != nil {
		t.ClearSplit = func(ctx context.Context) (bool, error) { return cfg.ClearSplitFor(ctx, iface) }
	}
	if cfg.PauseSplitFor != nil {
		t.PauseSplit = func(ctx context.Context) error { return cfg.PauseSplitFor(ctx, iface) }
	}
	if cfg.ResumeSplitFor != nil {
		t.ResumeSplit = func(ctx context.Context) error { return cfg.ResumeSplitFor(ctx, iface) }
	}
	confPath := filepath.Join(cfg.Dir, iface+".conf")
	apply := []string{"sh", "-c",
		fmt.Sprintf("%s down %s >/dev/null 2>&1 || true; %s up %s",
			shQuote(wgQuick), shQuote(iface), shQuote(wgQuick), shQuote(iface))}
	if err := os.MkdirAll(t.StateDir, 0o700); err != nil {
		return nil, err
	}
	mgr, err := NewCommitManager(CommitConfig{
		OnSettled: func(scope string, confirmed bool) {
			if cfg.Gate != nil {
				goBackground(func() { cfg.Gate.Changed(context.Background(), "a VPN change settled", "") })
			}
		},
		Name:        "wg-" + iface,
		ConfPath:    confPath,
		StateDir:    t.StateDir,
		Logger:      cfg.Logger,
		Auditor:     cfg.Auditor,
		NoValidator: true, // wg-quick has no check mode; see the first tunnel's
		ApplyCmd:    apply,
		MaxMode:     0o600,
		VerifyCmd:   []string{wgBin, "show", iface},
		RecoverCmd:  apply,
		Outside:     true,
	})
	if err != nil {
		return nil, err
	}
	if err := ensureWireguardConf(confPath, mgr, cfg.Logger); err != nil {
		cfg.Logger.Printf("WARNING: could not restore tunnel %s's configuration: %v", iface, err)
	}
	return &wgTunnel{cfg: t, mgr: mgr, confPath: confPath, keys: newWGKeys(mgr),
		vpn: vpnModule{cfg: t, mgr: mgr, confPath: confPath, wgQuick: wgQuick, wgBin: wgBin}}, nil
}

/* dialingOut makes an imported configuration one a tunnel after the first
 * can be: no listen port, no DNS line, the panel routing. What was taken
 * out, as notes for the page. */
func dialingOut(c *wgconf.Config) []string {
	var notes []string
	if c.ListenPort != 0 {
		notes = append(notes, fmt.Sprintf("ListenPort = %d is not used: this tunnel dials out, and nothing dials in to it", c.ListenPort))
		c.ListenPort = 0
	}
	if c.DNS != "" {
		notes = append(notes, "DNS = "+c.DNS+" is not used: the devices sent over this tunnel keep asking panel for names")
		c.DNS = ""
	}
	c.PanelRoutes = true
	return notes
}

/* Label is what a tunnel is called on the page: its own name if it was
 * given one, else its far end's name or address, else its interface. */
func tunnelLabel(c wgconf.Config) string {
	if c.Label != "" {
		return c.Label
	}
	if len(c.Peers) > 0 {
		if c.Peers[0].Name != "" {
			return c.Peers[0].Name
		}
		if ep := c.Peers[0].Endpoint; ep != "" {
			if host, _, err := net.SplitHostPort(ep); err == nil {
				return host
			}
			return ep
		}
	}
	return c.Interface
}

// hooks is the VPN module's hooks, over every tunnel.
func (ts *wgTunnels) hooks() ModuleHooks {
	return ModuleHooks{
		Effect: func(ctx context.Context) string {
			say := ts.list[0].vpn.effect(ctx)
			up := 0
			for _, t := range ts.list[1:] {
				if t.vpn.isUp(ctx) {
					up++
				}
			}
			switch {
			case up == 1:
				say = strings.TrimSpace(say + " Another tunnel is up too, and goes down with it.")
			case up > 1:
				say = strings.TrimSpace(say + fmt.Sprintf(" %d other tunnels are up too, and go down with it.", up))
			}
			return say
		},
		CheckDisable: func(ctx context.Context, actor proto.Actor) string {
			for _, t := range ts.list {
				if p := t.vpn.checkDisable(ctx, actor); p != "" {
					return p
				}
			}
			return ""
		},
		Disable: func(ctx context.Context) error {
			var errs []error
			for _, t := range ts.list {
				if err := t.vpn.disable(ctx); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", t.cfg.Interface, err))
				}
			}
			return errors.Join(errs...)
		},
		Enable: func(ctx context.Context) string {
			var problems []string
			for _, t := range ts.list {
				if p := t.vpn.enable(ctx); p != "" {
					if !t.first {
						p = t.cfg.Interface + ": " + p
					}
					problems = append(problems, p)
				}
			}
			return strings.Join(problems, "; ")
		},
		Purge: func(ctx context.Context) (string, error) {
			var said []string
			var errs []error
			for _, t := range ts.list {
				if !t.first && !t.exists() {
					continue
				}
				s, err := t.vpn.purge(ctx)
				if err != nil {
					errs = append(errs, err)
				}
				if s != "" && (t.first || s != "there was no tunnel configured") {
					said = append(said, s)
				}
			}
			return strings.Join(said, "; "), errors.Join(errs...)
		},
		Ports: func() []nftconf.HostService { return ts.list[0].vpn.ports() },
	}
}

// start holds every tunnel down while the VPN is off, and brings each up.
func (ts *wgTunnels) start(upAtStart bool) {
	for _, t := range ts.list {
		t.vpn.holdDownIfDisabled(context.Background())
		if upAtStart {
			go t.vpn.upAtStart(context.Background())
		}
	}
}

// registerTunnelVerbs adds the verbs about the tunnels as a set.
func registerTunnelVerbs(reg *Registry, ts *wgTunnels, cfg WireguardConfig, wgBin string) {
	if cfg.ExportApplyFor != nil {
		cfg.ExportApplyFor(func(ctx context.Context, iface, body string) error {
			t := ts.byIface(iface)
			if t == nil {
				return fmt.Errorf("there is no tunnel %s", iface)
			}
			_, err := t.mgr.CommitWith(body, CommitOpts{NoConfirm: true, Actor: "panel",
				Note: "handed the tunnel's routing over for split tunnelling"})
			return err
		})
	}

	/* The tunnels, for the page's list and the home card: each set-up
	 * tunnel's interface, name, way, whether it is up, and its far end. */
	reg.Add(&Verb{
		Name:       "vpn.tunnels",
		Module:     "vpn",
		Summary:    "The tunnels: each one's name, which way it runs, and whether it is up.",
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			out := []map[string]any{}
			for _, t := range ts.list {
				if !t.exists() {
					continue
				}
				row := map[string]any{"tunnel": t.cfg.Interface, "first": t.first, "up": t.vpn.isUp(ctx)}
				if c, err := loadWGModel(t.mgr); err == nil {
					row["label"] = tunnelLabel(c)
					row["dials_in"] = c.ListenPort > 0
					row["peers"] = len(c.Peers)
					if len(c.Peers) > 0 {
						row["endpoint"] = c.Peers[0].Endpoint
					}
				} else {
					row["label"] = t.cfg.Interface
				}
				out = append(out, row)
			}
			free := ""
			for _, t := range ts.list {
				if !t.exists() {
					free = t.cfg.Interface
					break
				}
			}
			return map[string]any{"tunnels": out, "room": free != "", "most": len(ts.list),
				// Which is the first, whose changes are kept or put back.
				"first": ts.list[0].cfg.Interface}, nil
		},
	})

	/* Save a tunnel after the first: what the page sends after an import,
	 * rendered from the model as the first's commit does -- its keys put
	 * back by the broker -- and made a tunnel dialing out. Installed with
	 * no confirm window: see the top of this file. */
	reg.Add(&Verb{
		Name:    "vpn.tunnel.save",
		Module:  "vpn",
		Summary: "Install a tunnel after the first, which dials out.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, err := ts.pick(req.Args)
			if err != nil {
				return nil, err
			}
			if t.first {
				return nil, proto.Errorf(proto.CodeBadArgs, "the first tunnel's changes are kept or put back: commit them")
			}
			var a struct {
				Model json.RawMessage `json:"model"`
				Note  string          `json:"note"`
			}
			if err := json.Unmarshal(req.Args, &a); err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "args must be an object")
			}
			var c wgconf.Config
			if err := json.Unmarshal(a.Model, &c); err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "model must be a tunnel")
			}
			c.Interface = t.cfg.Interface
			if old, err := loadWGModel(t.mgr); err == nil && c.Label == "" {
				c.Label = old.Label
			}
			dialingOut(&c)
			raw, _ := json.Marshal(c)
			r, _, err := renderWGRequest(raw, t.keys)
			if err != nil {
				return nil, err
			}
			if len(r.Problems) > 0 {
				return map[string]any{"ok": false, "problem": strings.Join(r.Problems, "; ")}, nil
			}
			note := a.Note
			if note == "" {
				note = "saved VPN tunnel " + t.cfg.Interface
			}
			if _, err := t.mgr.CommitWith(r.Body, CommitOpts{NoConfirm: true, Model: r.Model,
				Actor: req.Actor.User, Note: note}); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			t.vpn.recordDown(false)
			// Its devices, which the restart took off it.
			if t.cfg.ResumeSplit != nil {
				if err := t.cfg.ResumeSplit(ctx); err != nil {
					cfg.Logger.Printf("WARNING: tunnel %s: split tunnelling did not apply: %v", t.cfg.Interface, err)
				}
			}
			cfg.Logger.Printf("tunnel %s saved by %s", t.cfg.Interface, req.Actor.User)
			if cfg.Gate != nil {
				who := req.Actor.User
				goBackground(func() { cfg.Gate.Changed(context.Background(), "a VPN tunnel was saved", who) })
			}
			return map[string]any{"ok": true, "tunnel": t.cfg.Interface}, nil
		},
	})

	/* A tunnel's name on the page, which WireGuard never sees: written to
	 * the model alone, so nothing is restarted for it. */
	reg.Add(&Verb{
		Name:    "vpn.tunnel.name",
		Module:  "vpn",
		Summary: "Name a tunnel, for the page.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			t, err := ts.pick(req.Args)
			if err != nil {
				return nil, err
			}
			var a struct {
				Name string `json:"name"`
			}
			json.Unmarshal(req.Args, &a)
			name := strings.TrimSpace(a.Name)
			if len([]rune(name)) > 40 || strings.ContainsAny(name, "\n\r") {
				return map[string]any{"ok": false, "problem": "a name is one line, up to 40 characters"}, nil
			}
			c, err := loadWGModel(t.mgr)
			if err != nil {
				return map[string]any{"ok": false, "problem": "there is no tunnel to name"}, nil
			}
			c.Label = name
			b, err := json.Marshal(c)
			if err != nil {
				return nil, err
			}
			tmp := t.mgr.ModelPath() + ".tmp"
			if err := os.WriteFile(tmp, b, 0o600); err != nil {
				return nil, err
			}
			if err := os.Rename(tmp, t.mgr.ModelPath()); err != nil {
				return nil, err
			}
			cfg.Logger.Printf("tunnel %s named %q by %s", t.cfg.Interface, name, req.Actor.User)
			return map[string]any{"ok": true, "label": tunnelLabel(c), "at": time.Now().UTC()}, nil
		},
	})
}
