package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"

	"panel/internal/netwatch"
	"panel/internal/nftconf"
)

/* The firewall of a device that is not a router (1.96.0; design/
 * appliances.md, decisions 3, 5, 9 and 10).
 *
 * With Router on, the Firewall page edits the whole ruleset as it always
 * has (model.json). With Router off, the machine runs the base firewall,
 * nftconf.Host: automatic rules made from what is enabled, and -- with the
 * Firewall module on -- the person's own rules after them, kept in
 * host.json. model.json is left as it was, so switching Router on again
 * brings back the router's rules as they were.
 */

const hostModelFile = "host.json"

// routerOff says the machine runs the base firewall: there is a Router
// module and it is off. A machine with no Router module installed is a
// router as it always was.
func (cfg FirewallConfig) routerOff() bool {
	if cfg.Gate == nil {
		return false
	}
	if _, known := cfg.Gate.known["router"]; !known {
		return false
	}
	return !cfg.Gate.Enabled("router")
}

// ownRules reports whether the person's own rules apply: the Firewall
// module is on (or there is no module machinery to say otherwise).
func (cfg FirewallConfig) ownRules() bool {
	return cfg.Gate == nil || cfg.Gate.Enabled("fw")
}

// enabledServices is the ports the enabled modules declare, and those
// their configuration opens (a WireGuard server's; review M10).
func (cfg FirewallConfig) enabledServices() []nftconf.HostService {
	var out []nftconf.HostService
	for _, s := range cfg.ModuleServices {
		if cfg.Gate == nil || cfg.Gate.Enabled(s.Module) {
			out = append(out, s)
		}
	}
	if cfg.Gate == nil {
		return out
	}
	for _, id := range cfg.Gate.PortModules() {
		out = append(out, cfg.Gate.PortsOf(id)...)
	}
	return out
}

// loadHostCustom is the person's own rules for the base firewall; none
// when there are none yet.
func loadHostCustom(mgr *CommitManager) (nftconf.Ruleset, error) {
	rs := nftconf.Ruleset{TableName: ManagedTable, Rules: []nftconf.Rule{}}
	b, err := os.ReadFile(mgr.ModelPathFor(hostModelFile))
	if errors.Is(err, os.ErrNotExist) {
		return rs, nil
	}
	if err != nil {
		return rs, err
	}
	if err := json.Unmarshal(b, &rs); err != nil {
		return rs, fmt.Errorf("the stored rules could not be read: %w", err)
	}
	if rs.Rules == nil {
		rs.Rules = []nftconf.Rule{}
	}
	return rs, nil
}

/* hostRuleset is the base firewall as it should be now: the automatic
 * rules, and custom's rules if the Firewall module is on. */
func (cfg FirewallConfig) hostRuleset(custom nftconf.Ruleset) *nftconf.Ruleset {
	rs, skipped := cfg.hostRulesetQuiet(custom)
	for _, s := range skipped {
		cfg.Logger.Printf("the base firewall leaves %s closed: it is for the local network only, "+
			"which the base firewall does not open yet", s)
	}
	return rs
}

/* hostRulesetQuiet is hostRuleset without the log line, for the Network
 * page's poll (review L5): it asked every few seconds and logged each time. */
func (cfg FirewallConfig) hostRulesetQuiet(custom nftconf.Ruleset) (*nftconf.Ruleset, []string) {
	var own []nftconf.Rule
	if cfg.ownRules() {
		own = custom.Rules
	}
	rs, skipped := nftconf.HostWith(cfg.PanelPort, cfg.SSHPort, cfg.enabledServices(), own, cfg.subnets())
	return rs.WithQuiet(cfg.Gate.QuietAll()), skipped
}

// subnets is the machine's own networks, for local ports (1.108.0).
func (cfg FirewallConfig) subnets() []string {
	if cfg.Subnets != nil {
		return cfg.Subnets()
	}
	return nftconf.MachineSubnets(func(name string) bool {
		return name == cfg.TunnelIface && cfg.localTunnel() == ""
	})
}

/* localTunnel is the VPN's interface while it is this panel's own server
 * -- a tunnel into the house, whose peers the person added: a module's
 * local ports are opened on it as on the LAN (decision 64). Not while the
 * VPN is off, and not when the tunnel only dials out (review, 1.108.0):
 * that is a provider's, and what comes out of it is theirs. The VPN's own
 * Ports hook says which: it opens a listen port only for a server. */
func (cfg FirewallConfig) localTunnel() string {
	if cfg.TunnelIface == "" || cfg.Gate == nil || !cfg.Gate.Enabled("vpn") {
		return ""
	}
	if len(cfg.Gate.PortsOf("vpn")) == 0 {
		return ""
	}
	return cfg.TunnelIface
}

/* withLocal is a router's ruleset as rendered: the person's own, then the
 * rules for enabled modules' local ports (nftconf.WithLocal). */
func (cfg FirewallConfig) withLocal(rs *nftconf.Ruleset) *nftconf.Ruleset {
	if rs == nil {
		return rs
	}
	/* And, first in its output chain, the accounts kept off the network's
	 * multicast (1.128.3): an app on a router is kept as quiet as on any
	 * other machine. */
	/* And first in its forward chain, the devices whose internet is
	 * paused (1.133.0), and the devices kept from a far end (1.157.0). */
	/* And the Isolated and Guest networks' rules (1.198.0), after the
	 * established ones and before the person's own. */
	out := rs.WithLocal(cfg.routerServices(), cfg.lan(), cfg.localTunnel()).WithQuiet(cfg.Gate.QuietAll())
	if z := cfg.Nets.zones(cfg.lan()); len(z) > 0 {
		out = out.WithZones(cfg.lan(), cfg.uplink(context.Background()), z)
	}
	// Devices with no internet (1.198.1): first, whatever network they are on.
	if off := cfg.offlineMACs(); len(off) > 0 {
		out = out.WithOffline(cfg.uplink(context.Background()), off)
	}
	return out.WithPaused(cfg.lan(), cfg.pausedMACs()).WithBlocked(cfg.lan(), cfg.blockedEnds())
}

// blockedEnds is the devices kept from a far end, when there is a list.
func (cfg FirewallConfig) blockedEnds() []nftconf.Blocked {
	if cfg.Blocked == nil {
		return nil
	}
	return cfg.Blocked()
}

// pausedMACs is the paused devices, when there is a list.
func (cfg FirewallConfig) pausedMACs() []string {
	if cfg.Paused == nil {
		return nil
	}
	return cfg.Paused()
}

/* RoutesDevices says this machine routes the LAN's devices to the
 * internet -- Router on, a LAN known -- which is when a device's internet
 * can be paused here (1.133.0). */
func (cfg FirewallConfig) RoutesDevices() bool {
	return !cfg.routerOff() && cfg.lan() != ""
}

/* routerServices is the enabled modules' ports a router adds rules for:
 * not Router's own parts' (DNS, DHCP), whose ports are in the person's
 * ruleset from its first day -- a rule they took out stays out. */
func (cfg FirewallConfig) routerServices() []nftconf.HostService {
	var out []nftconf.HostService
	for _, s := range cfg.enabledServices() {
		if s.Module == "router" {
			continue
		}
		if cfg.Gate != nil && cfg.Gate.known[s.Module].PartOf == "router" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// renderHost renders it.
func (cfg FirewallConfig) renderHost(custom nftconf.Ruleset) (string, error) {
	rs := cfg.hostRuleset(custom)
	if errs := rs.Validate(); len(errs) > 0 {
		return "", fmt.Errorf("the base firewall does not validate: %v", errs[0])
	}
	return rs.Render(time.Now())
}

// renderHostModel is renderFirewallModel for a device that is not a router:
// the model is the person's own rules.
func renderHostModel(custom nftconf.Ruleset, cfg FirewallConfig) (rendered, error) {
	if errs := nftconf.CheckCustom(custom); len(errs) > 0 {
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Error())
		}
		return rendered{Problems: msgs}, nil
	}
	custom.TableName = ManagedTable
	full := cfg.hostRuleset(custom)
	if errs := full.Validate(); len(errs) > 0 {
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Error())
		}
		return rendered{Problems: msgs}, nil
	}
	body, err := full.Render(time.Now())
	if err != nil {
		return rendered{Problems: []string{err.Error()}}, nil
	}
	model, _ := json.Marshal(custom)
	return rendered{Body: body, Model: model, ModelFile: hostModelFile}, nil
}

// installedMode is what the installed file says it is: "router", "host",
// or "" for a file from before there was a mode (or none at all).
func installedMode(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range splitLines(string(b), 6) {
		switch line {
		case "# panel-mode: host":
			return "host"
		case "# panel-mode: router":
			return "router"
		}
	}
	return ""
}

func splitLines(s string, max int) []string {
	var out []string
	for len(out) < max && s != "" {
		i := 0
		for i < len(s) && s[i] != '\n' {
			i++
		}
		out = append(out, s[:i])
		if i == len(s) {
			break
		}
		s = s[i+1:]
	}
	return out
}

/* reconcileHost installs the base firewall again when what it should be
 * has changed -- a module switched on or off, a change settled (1.96.0).
 * Directly, with no confirm window: the automatic rules keep the panel and
 * SSH open whatever else changes, so this cannot cut anybody off. Not
 * while a firewall change awaits confirmation, nor while a Router switch
 * is being settled (busy) -- and all of that asked again once nothing else
 * can touch the file (Precondition; review H2). */
func reconcileHost(mgr *CommitManager, cfg FirewallConfig, why string, busy func() bool) {
	reconcileHostBy(mgr, cfg, why, "", busy)
}

/* reconcileHostBy is reconcileHost for something somebody did: a pause,
 * a block, an app started (1.199.6). The change is still the panel's --
 * nobody confirms it -- but Activity says whose doing it was. */
func reconcileHostBy(mgr *CommitManager, cfg FirewallConfig, why, by string, busy func() bool) {
	stale := func() (string, bool) {
		if busy != nil && busy() {
			return "", false
		}
		if !cfg.routerOff() {
			return routerStale(mgr, cfg)
		}
		custom, err := loadHostCustom(mgr)
		if err != nil {
			cfg.Logger.Printf("WARNING: %v", err)
		}
		want, err := cfg.renderHost(custom)
		if err != nil {
			cfg.Logger.Printf("WARNING: the base firewall could not be rendered: %v", err)
			return "", false
		}
		cur, _ := os.ReadFile(cfg.ConfPath)
		if installedMode(cfg.ConfPath) == "host" && sameIgnoringComments(string(cur), want) {
			return "", false
		}
		return want, true
	}
	if mgr.Pending() != nil {
		return
	}
	want, ok := stale()
	if !ok {
		return
	}
	errSkip := errors.New("nothing to do")
	actor := "panel"
	if by != "" && by != "panel" {
		actor = "panel, for " + by
	}
	_, err := mgr.CommitWith(want, CommitOpts{NoConfirm: true, Actor: actor, Note: why,
		Precondition: func() error {
			if w, ok := stale(); !ok || !sameIgnoringComments(w, want) {
				return errSkip
			}
			return nil
		}})
	if errors.Is(err, errSkip) {
		return
	}
	if err != nil {
		cfg.Logger.Printf("WARNING: the base firewall could not be installed (%s): %v", why, err)
		return
	}
	if cfg.routerOff() {
		cfg.Logger.Printf("installed the base firewall again: %s", why)
	} else {
		cfg.Logger.Printf("installed the router's firewall again, for the modules' local ports: %s", why)
	}
}

/* routerStale is a router's ruleset as it should be now, when the file
 * differs: the person's stored rules, confirmed when they were changed,
 * with the local ports of the modules on now (1.108.0). Adds to what was
 * confirmed only accepts, and drops that cannot cut off the person
 * changing it -- an app's multicast out (1.128.3), a paused device's
 * forwarding (1.133.0), a device kept from a far end (1.157.0), none of
 * which reaches the panel -- so, like
 * the base firewall, it goes in without a confirm window. Nothing when the installed file is not a
 * router's (a Router switch is between the two), or there is no model. */
func routerStale(mgr *CommitManager, cfg FirewallConfig) (string, bool) {
	if installedMode(cfg.ConfPath) != "router" {
		return "", false
	}
	stored, err := loadModel(mgr)
	if err != nil || stored == nil {
		return "", false
	}
	/* Not while the uplink is not known (review): a ruleset rendered then
	 * would share the connection out of nothing, and nothing re-renders a
	 * router's when the route comes back. The next change does it. */
	uplink := cfg.uplink(context.Background())
	if stored.SharesConnection() && uplink == "" {
		return "", false
	}
	want, err := cfg.withLocal(stored).RenderFor(time.Now(), cfg.exits(uplink)...)
	if err != nil {
		cfg.Logger.Printf("WARNING: the router's firewall could not be rendered: %v", err)
		return "", false
	}
	cur, _ := os.ReadFile(cfg.ConfPath)
	if sameIgnoringComments(string(cur), want) {
		return "", false
	}
	return want, true
}

/* watchSubnets re-renders the base firewall when an address comes or
 * goes, while an enabled module has a local port -- a quiet second after
 * the last change, since an interface coming up brings several at once.
 * rtnetlink, not a timer: nothing is read while nothing changes. */
func watchSubnets(mgr *CommitManager, cfg FirewallConfig, busy func() bool) {
	if runtime.GOOS != "linux" {
		return
	}
	var mu sync.Mutex
	var timer *time.Timer
	fire := func() {
		if !cfg.routerOff() || len(nftconf.LocalOnly(cfg.enabledServices())) == 0 {
			return
		}
		reconcileHost(mgr, cfg, "the machine's own networks changed", busy)
	}
	/* Once at the start as well (review): an address that came between
	 * the firewall's first rendering and the subscription below would
	 * otherwise wait for the next change. */
	time.AfterFunc(3*time.Second, fire)
	for wait := time.Second; ; {
		err := netwatch.Watch(context.Background(), func(cs []netwatch.Change) {
			for _, c := range cs {
				if c.Kind == "address" {
					mu.Lock()
					if timer != nil {
						timer.Stop()
					}
					timer = time.AfterFunc(time.Second, fire)
					mu.Unlock()
					return
				}
			}
		})
		cfg.Logger.Printf("WARNING: watching the machine's addresses: %v; trying again in %s", err, wait)
		time.Sleep(wait)
		if wait < time.Minute {
			wait *= 2
		}
	}
}
