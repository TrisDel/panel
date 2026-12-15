package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
)

/* Switching Router off and on (1.96.0; design/appliances.md, decisions 1,
 * 4, 8, 13, 14).
 *
 * Router is a group with no daemon of its own (DNS and DHCP are its parts,
 * started and stopped by the master from the same state entries). What it
 * does to the machine is here:
 *
 *   off: the base firewall is installed in place of the router's, the
 *        kernel stops forwarding, dnsmasq is stopped and kept from starting
 *        at boot -- and, if the person asked, the LAN port becomes a DHCP
 *        client once the switch is confirmed;
 *   on:  the router's rules (model.json, as they were) are installed again,
 *        forwarding and dnsmasq come back.
 *
 * THROUGH THE CONFIRM WINDOW (decision 8). The firewall change is a
 * pending commit with the scope "router:off" or "router:on". Not confirmed
 * in time -- or rolled back from the band -- the manager restores the
 * previous file and tells us (OnSettled), and Router's state, forwarding
 * and dnsmasq are put back to match. A rollback while the broker was down
 * is caught at start by settleRouterMode, from the file's own header.
 *
 * NOT FROM A SESSION IT WOULD CUT (decision 8, as the VPN's). Switching
 * Router off keeps the panel reachable on every interface (the base
 * firewall opens it everywhere), so the only cut is the LAN port becoming
 * a DHCP client under a session that arrives through it: refused.
 */

const (
	scopeRouterOff     = "router:off"
	scopeRouterOffDHCP = "router:off:dhcp"
	scopeRouterOn      = "router:on"
)

/* routerModule is made before the firewall's commit manager (review,
 * 1.96.0), because the manager tells it how Router switches end from the
 * moment it exists -- including one Recover undoes at start. */
type routerModule struct {
	cfg FirewallConfig
	mgr atomic.Pointer[CommitManager]
	// settling counts Router switches being settled: while it is above
	// zero the base firewall is not reinstalled (see busy).
	settling atomic.Int32
	// started: the broker is up. Before that a settle is done there and
	// then, so the start-up reconcile sees Router's state already right.
	started atomic.Bool
	// switching: enableFirst is setting up a LAN right now (1.97.0).
	switching atomic.Bool
}

/* holdOthers is why the interfaces and DHCP pages wait (review, 1.97.0):
 * while a LAN set up by switching Router on is in play -- being set up,
 * waiting to be confirmed, being settled, or not all put back -- undoing it
 * puts their files back, and a change of theirs would be lost or be in
 * the way. */
func (r *routerModule) holdOthers() string {
	if r.switching.Load() || r.busy() {
		return "Router is being switched; try again in a moment"
	}
	if m := r.mgr.Load(); m != nil {
		if p := m.Pending(); p != nil && p.Scope == scopeRouterOn {
			return "switching Router on is waiting to be confirmed; keep it or put it back first"
		}
	}
	if r.loadPlan() != nil {
		return "the LAN port from switching Router on is still to be put back; see the Modules page"
	}
	return ""
}

// busy says a Router switch is being settled right now.
func (r *routerModule) busy() bool { return r != nil && r.settling.Load() > 0 }

func (r *routerModule) hooks() ModuleHooks {
	return ModuleHooks{
		Effect:       r.effect,
		CheckDisable: r.checkDisable,
		Disable:      r.disable,
		EnableFirst:  r.enableFirst,
		Notice:       r.notice,
		KeepSwitch:   r.keepSwitch,
		/* Its package goes only once Router is off and that is kept
		 * (review M4): removed under a switch that is then undone, Router
		 * would be back on with no dnsmasq to run. */
		UndoEnableFirst: func(ctx context.Context) {
			/* Router could not be recorded as on after its firewall went
			 * in (review, 1.97.0): undone, which puts the LAN back too. */
			if m := r.mgr.Load(); m != nil {
				if p := m.Pending(); p != nil && p.Scope == scopeRouterOn {
					m.Rollback("Router could not be recorded as on")
				}
			}
		},
		CanRemove: func() string {
			if r.cfg.Gate.Enabled("router") {
				return "switch Router off first, and keep the change; then it can be removed"
			}
			if r.busy() {
				return "the last Router switch is still being settled; try again in a moment"
			}
			if m := r.mgr.Load(); m != nil {
				if p := m.Pending(); p != nil && strings.HasPrefix(p.Scope, "router:") {
					return "keep switching Router off first (or put it back); then it can be removed"
				}
			}
			return ""
		},
		/* Only reached when Router could not be recorded as off after the
		 * base firewall went in (the gate's "put back"): undo that. */
		Enable: func(ctx context.Context) string {
			if m := r.mgr.Load(); m != nil {
				if p := m.Pending(); p != nil && strings.HasPrefix(p.Scope, scopeRouterOff) {
					m.Rollback("Router could not be recorded as off")
				}
			}
			return ""
		},
	}
}

func (r *routerModule) effect(ctx context.Context) string {
	lan := r.cfg.lan()
	if lan == "" {
		lan = "the LAN port"
	}
	out := "Devices on the LAN (" + lan + ") stop getting addresses and DNS from this machine, " +
		"and lose the internet through it. The panel stays reachable on every interface."
	/* The machine's own names (review M7): resolving through its own
	 * dnsmasq, it has none once dnsmasq stops -- no updates, no bundles,
	 * no time by name -- until its network gives it a DNS server. */
	if onlyLoopbackDNS(r.resolvConf()) {
		out += " This machine itself looks names up through dnsmasq (" + r.resolvConf() + " names only " +
			"itself), so it has no DNS of its own afterwards until its network gives it a server."
	}
	return out
}

func (r *routerModule) resolvConf() string {
	if r.cfg.ResolvConf != "" {
		return r.cfg.ResolvConf
	}
	return "/etc/resolv.conf"
}

// onlyLoopbackDNS says a resolv.conf names no nameserver but this machine.
func onlyLoopbackDNS(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	any := false
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "nameserver" {
			any = true
			if a, err := netip.ParseAddr(f[1]); err != nil || !a.IsLoopback() {
				return false
			}
		}
	}
	return any
}

func (r *routerModule) checkDisable(ctx context.Context, actor proto.Actor) string {
	if r.busy() {
		return "the last Router switch is still being settled; try again in a moment"
	}
	if m := r.mgr.Load(); m == nil || m.Pending() != nil {
		return "a firewall change is waiting to be confirmed; keep it or put it back first"
	}
	opts := SetOptionsOf(ctx)
	switch opts.LAN {
	case "keep":
	case "dhcp":
		if r.cfg.lan() == "" {
			return "there is no LAN port set (lan_iface) to make a DHCP client"
		}
		if r.cfg.Interfaces == nil {
			return "the LAN port cannot be changed from here"
		}
		/* The one change here that can cut a session: the port it arrives
		 * through losing its address. Asked of the kernel, as the VPN's
		 * check is. */
		dev, ok := r.arrivesThrough(ctx, actor.RemoteAddr)
		if !ok {
			/* Not known is not safe (review L1): the port's address
			 * could be the one this session uses. */
			return "could not tell which way your connection reaches this machine, so the LAN port " +
				"was not changed; keep its address, or try again"
		}
		if dev == r.cfg.lan() {
			return fmt.Sprintf("you are connected through the LAN port (%s), and making it a DHCP "+
				"client would cut you off; keep its address, or do this over another connection",
				r.cfg.lan())
		}
	default:
		return "say what the LAN port becomes: keep its address, or become a DHCP client"
	}
	return ""
}

// arrivesThrough is the interface the reply to remote leaves by.
func (r *routerModule) arrivesThrough(ctx context.Context, remote string) (string, bool) {
	addr, ok := parseRemote(remote)
	if !ok {
		return "", false
	}
	via := r.cfg.RouteVia
	if via == nil {
		via = func(ctx context.Context, a netip.Addr) (string, error) {
			out, err := exec.CommandContext(ctx, "ip", "-o", "route", "get", a.String()).Output()
			if err != nil {
				return "", err
			}
			return routeDev(string(out))
		}
	}
	dev, err := via(ctx, addr)
	if err != nil {
		return "", false
	}
	return dev, true
}

func (r *routerModule) disable(ctx context.Context) error {
	mgr := r.mgr.Load()
	custom, err := loadHostCustom(mgr)
	if err != nil {
		return err
	}
	/* Rendered as it will be once Router is off -- the gate records that
	 * after this returns, so routerOff() does not say so yet. The Firewall
	 * module stays as it is: on, since Router needed it. */
	body, err := r.cfg.renderHost(custom)
	if err != nil {
		return err
	}
	scope := scopeRouterOff
	if SetOptionsOf(ctx).LAN == "dhcp" {
		scope = scopeRouterOffDHCP
	}
	if _, err := mgr.CommitWith(body, CommitOpts{
		Window: DefaultConfirmWindow, Actor: switchedBy(ctx), Note: "Router switched off", Scope: scope,
	}); err != nil {
		return fmt.Errorf("the base firewall could not be installed: %w", err)
	}
	r.stopRouting()
	return nil
}

func (r *routerModule) enableFirst(ctx context.Context, actor proto.Actor) error {
	if r.busy() {
		return fmt.Errorf("the last Router switch is still being settled; try again in a moment")
	}
	mgr := r.mgr.Load()
	if mgr == nil || mgr.Pending() != nil {
		return fmt.Errorf("a firewall change is waiting to be confirmed; keep it or put it back first")
	}
	/* The LAN chosen, when this device is not a router yet or the person
	 * picked another port (1.97.0). Worked out -- and refused -- before
	 * anything changes. */
	r.switching.Store(true)
	defer r.switching.Store(false)
	/* A LAN left from a switch on that was undone but could not all be
	 * put back: tried again first, and nothing new on top of it. */
	if left := r.loadPlan(); left != nil {
		if err := r.undoLAN(left); err != nil {
			return fmt.Errorf("the LAN port from the last time Router was switched on could not be put "+
				"back yet (%v); try again once that is sorted out", err)
		}
	}
	plan, err := r.planLAN(ctx, actor.RemoteAddr, SetOptionsOf(ctx))
	if err != nil {
		return err
	}
	/* Not over another subject's change waiting to be confirmed (review,
	 * 1.97.0): undoing this switch has to put those files back. */
	if plan != nil && plan.ChangedIface && r.cfg.Interfaces.Pending() {
		return fmt.Errorf("an interface change is waiting to be confirmed; keep it or put it back first")
	}
	if plan != nil && r.cfg.DHCP.Pending() {
		return fmt.Errorf("a DHCP or DNS change is waiting to be confirmed; keep it or put it back first")
	}
	if plan == nil && r.cfg.Interfaces != nil {
		if m := r.cfg.Interfaces.Method(r.cfg.lan()); m == "dhcp" {
			return fmt.Errorf("the LAN port (%s) gets its address by DHCP; give it a fixed address "+
				"on the Network page first -- a router hands out addresses on it", r.cfg.lan())
		}
	}
	if plan != nil {
		if err := r.applyLAN(plan, actor.User); err != nil {
			return err
		}
	}
	undo := func() {
		if plan != nil {
			r.undoLAN(plan) // a failure is logged, and the record kept
		}
	}
	rs, changed, err := r.routerRules(plan)
	if err != nil {
		undo()
		return err
	}
	var model json.RawMessage
	if changed {
		/* Stored when the switch is confirmed: the day-zero rules of a
		 * device that was never a router, or the stored ones moved to the
		 * new LAN port and opened from the WAN (decision 17). */
		model, _ = json.Marshal(rs)
	}
	if plan != nil {
		// WanAccess is known now; the record says so for settled.
		b, _ := json.Marshal(plan)
		if err := installFile(r.recordPath(), b, 0o600); err != nil {
			undo()
			return fmt.Errorf("could not record how to undo the switch: %w", err)
		}
	}
	body, err := r.cfg.withLocal(rs).RenderFor(timeNow(), r.cfg.exits(r.cfg.uplink(ctx))...)
	if err != nil {
		undo()
		return err
	}
	if _, err := mgr.CommitWith(body, CommitOpts{
		Window: DefaultConfirmWindow, Actor: actor.User, Note: "Router switched on",
		Scope: scopeRouterOn, Model: model,
	}); err != nil {
		undo()
		return fmt.Errorf("the router's firewall could not be installed: %w", err)
	}
	r.startRouting(rs)
	return nil
}

// stopRouting: no forwarding, no dnsmasq.
func (r *routerModule) stopRouting() {
	if err := r.cfg.setForwarding(false); err != nil {
		r.cfg.Logger.Printf("WARNING: Router is off but the kernel would not stop forwarding: %v", err)
	}
	r.run("stop dnsmasq", r.cfg.DnsmasqOff)
	if onlyLoopbackDNS(r.resolvConf()) {
		r.cfg.Logger.Printf("WARNING: Router is off, and %s names only this machine, whose dnsmasq "+
			"is stopped: it cannot look names up until its network gives it a DNS server", r.resolvConf())
	}
}

// startRouting: forwarding as the router's rules say, and dnsmasq.
func (r *routerModule) startRouting(rs *nftconf.Ruleset) {
	want := rs == nil || rs.SharesConnection()
	if err := r.cfg.setForwarding(want); err != nil {
		r.cfg.Logger.Printf("WARNING: Router is on but the kernel would not forward: %v", err)
	}
	/* dnsmasq's configuration for the LAN as it is now (1.97.0): a LAN
	 * just chosen has none yet, and dnsmasq would start serving nothing. */
	if r.cfg.DHCP != nil {
		if err := r.cfg.DHCP.FollowLAN(); err != nil {
			r.cfg.Logger.Printf("WARNING: the DHCP settings could not follow the LAN: %v", err)
		}
		if err := r.cfg.DHCP.Ensure(); err != nil {
			r.cfg.Logger.Printf("WARNING: dnsmasq's configuration could not be written: %v", err)
		}
	}
	r.run("start dnsmasq", r.cfg.DnsmasqOn)
}

func (r *routerModule) run(what string, cmds [][]string) {
	for _, c := range cmds {
		if len(c) == 0 {
			continue
		}
		/* Through systemd-run once confined (review, 1.106.0): `systemctl
		 * enable` of a unit with a SysV script runs update-rc.d in this
		 * process, which rewrites /etc/rc?.d -- refused, and then nothing
		 * is enabled, disabled, started or stopped. */
		argv := outside(c)
		if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
			r.cfg.Logger.Printf("WARNING: could not %s: %s: %v: %s", what, strings.Join(c, " "),
				err, strings.TrimSpace(string(out)))
		}
	}
}

/* settled is told how a Router switch ended.
 *
 * Counted as settling from the moment it is told (the manager's lock is
 * still held then), so no reconcile can put the base firewall back over a
 * restored router's before Router's state catches up (review H2). Done in
 * its own goroutine once the broker is up -- the manager tells it holding
 * its own lock, and putting Router back takes the gate's, which a module
 * switch holds while it commits -- and there and then while the broker is
 * starting, so the start-up reconcile sees Router's state right (M2).
 * A confirmed switch is recorded again (M3): a broker that died between
 * installing and recording comes back with the two disagreeing. */
func (r *routerModule) settled(scope string, confirmed bool) {
	r.settling.Add(1)
	work := func() {
		defer func() {
			r.settling.Add(-1)
			// The base firewall follows what is enabled now (M9).
			if m := r.mgr.Load(); m != nil && r.started.Load() {
				reconcileHost(m, r.cfg, "a Router switch was settled", r.busy)
			}
		}()
		off := strings.HasPrefix(scope, scopeRouterOff)
		// What Router is now: off if switching it off was kept, or
		// switching it on was undone; on otherwise.
		on := off != confirmed
		if r.cfg.Gate.Enabled("router") != on {
			r.cfg.Gate.Restore("router", on, map[bool]string{
				true:  "switching Router was confirmed",
				false: "switching Router was not confirmed"}[confirmed])
		}
		if !confirmed {
			if on {
				r.startRouting(r.routerModel())
			} else {
				r.stopRouting()
			}
			/* A LAN set up by the switch goes back as it was (1.97.0):
			 * the port's address, panel.conf, dnsmasq's settings. While
			 * the broker is starting that waits for the interfaces'
			 * verbs, which are registered after the firewall's
			 * (settleLeftoverLAN). */
			if scope == scopeRouterOn && r.started.Load() {
				if plan := r.loadPlan(); plan != nil {
					r.undoLAN(plan)
				}
			}
			r.cfg.Logger.Printf("switching Router %s was not confirmed; Router is %s again",
				map[bool]string{true: "off", false: "on"}[off], map[bool]string{true: "on", false: "off"}[on])
			return
		}
		if scope == scopeRouterOn {
			/* Router kept on answers the profiles page (1.98.0). */
			if err := r.cfg.Gate.answerProfile("router", "switching Router on was kept"); err != nil {
				r.cfg.Logger.Printf("WARNING: could not record the profile question as answered: %v", err)
			}
		}
		if scope == scopeRouterOn && r.started.Load() {
			/* Kept: the LAN set up stays. Opened from the WAN for the
			 * switch, the person is asked now whether that stays
			 * (decision 17). */
			if plan := r.loadPlan(); plan != nil {
				if plan.WanAccess {
					q, _ := json.Marshal(map[string]string{"wan": plan.Wan})
					if err := installFile(r.questionPath(), q, 0o600); err != nil {
						r.cfg.Logger.Printf("WARNING: the question about the panel on the internet side "+
							"could not be recorded: %v", err)
					}
				}
				os.Remove(r.recordPath())
			}
		}
		if scope == scopeRouterOffDHCP {
			if _, err := r.cfg.Interfaces.ToDHCP(r.cfg.lan(), "panel",
				"the LAN port becomes a DHCP client, as asked when Router was switched off"); err != nil {
				r.cfg.Logger.Printf("WARNING: Router is off, but the LAN port could not be made a DHCP client: %v", err)
			} else {
				r.cfg.Logger.Printf("Router is off; the LAN port (%s) is becoming a DHCP client, awaiting confirmation",
					r.cfg.lan())
			}
		}
	}
	if r.started.Load() {
		goBackground(work)
	} else {
		work()
	}
}

/* keepSwitch keeps the firewall change a switch of Router waits on, for a
 * switch made by a restore (1.146.0, decision 225): the restore's Keep, or
 * its undo, decides for the whole restore, so the switch does not wait on a
 * window of its own. Returns once what keeping it does has been done, so
 * the next switch does not find Router still being settled. */
func (r *routerModule) keepSwitch(ctx context.Context) error {
	m := r.mgr.Load()
	if m == nil {
		return nil
	}
	if p := m.Pending(); p != nil && strings.HasPrefix(p.Scope, "router:") {
		if err := m.Confirm(p.Token); err != nil {
			return err
		}
	}
	for r.busy() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

// routerModel is the router's stored rules, or nil.
func (r *routerModule) routerModel() *nftconf.Ruleset {
	b, err := os.ReadFile(filepath.Join(r.cfg.StateDir, "model.json"))
	if err != nil {
		return nil
	}
	var rs nftconf.Ruleset
	if json.Unmarshal(b, &rs) != nil {
		return nil
	}
	return &rs
}

type actorKey struct{}

// switchedBy is who is switching, for the audit trail of the firewall change.
func switchedBy(ctx context.Context) string {
	if a, ok := ctx.Value(actorKey{}).(string); ok {
		return a
	}
	return "panel"
}

/* settleLeftoverLAN finishes a LAN set up by switching Router on whose
 * switch ended while the broker was down or starting (1.97.0): the record
 * is still there, and nothing is waiting to be confirmed. Router on means
 * the switch was kept -- ask the question; off means it was undone -- put
 * the LAN back. Run once the interfaces can be changed. */
func (r *routerModule) settleLeftoverLAN() {
	plan := r.loadPlan()
	if plan == nil {
		return
	}
	if m := r.mgr.Load(); m != nil {
		if p := m.Pending(); p != nil && p.Scope == scopeRouterOn {
			return // still in its window: settled deals with it
		}
	}
	if r.cfg.Gate.Enabled("router") {
		if plan.WanAccess {
			q, _ := json.Marshal(map[string]string{"wan": plan.Wan})
			installFile(r.questionPath(), q, 0o600)
		}
		os.Remove(r.recordPath())
		return
	}
	r.cfg.Logger.Printf("switching Router on was not confirmed before the panel restarted; " +
		"putting the LAN port back as it was")
	r.undoLAN(plan)
}
