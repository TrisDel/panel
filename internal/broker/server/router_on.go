package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/firstboot"
	"panel/internal/nftconf"
)

/* Switching Router on for a device that is not a router yet (1.97.0;
 * design/appliances.md, decisions 16-18).
 *
 * The person chooses the LAN port -- a second wired port, or a Wi-Fi port
 * already running as an access point -- and, for a wired one, its address
 * (192.168.50.1 offered; the LAN is a /24). The port holding the internet
 * is the WAN. Then, together, as one switch through the firewall's confirm
 * window:
 *
 *   - the wired port gets its address (the interfaces file changed at once,
 *     and put back if the switch is undone);
 *   - panel.conf's lan_iface and lan_addr are written, and every subject
 *     sees them (NetRoles);
 *   - dnsmasq's stored settings follow the new LAN (DHCPControl.FollowLAN);
 *   - the router's rules name the new LAN port -- and, because a plain
 *     device is usually reached from what becomes the WAN, they let the
 *     panel and SSH in from the WAN too (decision 17). Once the switch is
 *     kept, the Modules page asks whether that should stay.
 *
 * Undone -- not confirmed in time, or put back -- all of it goes back:
 * the record written before anything changed (router-on.json) says how.
 */

// timeNow is the clock the rules are rendered with.
var timeNow = time.Now

// defaultLANAddr is what the LAN address form offers (decision 18).
const defaultLANAddr = "192.168.50.1"

// LANPort is a port that can become the LAN.
type LANPort struct {
	Iface string `json:"iface"`
	Kind  string `json:"kind"`           // "wired", "wifi" (the panel's own, 1.145.0) or "access point"
	Addr  string `json:"addr,omitempty"` // its IPv4 address now
}

// PortFact is what the machine says about one of its ports.
type PortFact struct {
	Name     string
	Wireless bool
	AP       bool   // a Wi-Fi port running as an access point
	Addr     string // IPv4, no prefix
	Carrier  bool   // a cable is plugged in
	// For the ports' roles (1.213.0): plugged in by USB, its speed in Mb/s
	// (0 when not known or no cable), its hardware address.
	USB   bool
	Speed int
	MAC   string
}

// probePorts reads the machine's physical ports.
func probePorts(ctx context.Context) ([]PortFact, error) {
	ports, err := firstboot.Ports("/sys")
	if err != nil {
		return nil, err
	}
	var out []PortFact
	for _, p := range ports {
		f := PortFact{Name: p.Name, Carrier: p.Carrier}
		base := filepath.Join("/sys/class/net", p.Name)
		if dev, err := filepath.EvalSymlinks(filepath.Join(base, "device")); err == nil {
			f.USB = strings.Contains(dev, "/usb")
		}
		if b, err := os.ReadFile(filepath.Join(base, "speed")); err == nil && p.Carrier {
			fmt.Sscan(strings.TrimSpace(string(b)), &f.Speed)
			if f.Speed < 0 {
				f.Speed = 0
			}
		}
		if b, err := os.ReadFile(filepath.Join(base, "address")); err == nil {
			f.MAC = strings.TrimSpace(string(b))
		}
		for _, marker := range []string{"wireless", "phy80211"} {
			if _, err := os.Stat(filepath.Join("/sys/class/net", p.Name, marker)); err == nil {
				f.Wireless = true
			}
		}
		if f.Wireless {
			/* Access point or not, as the driver says: `iw dev X info`
			 * reads "type AP" for one hostapd runs. */
			if b, err := exec.CommandContext(ctx, "iw", "dev", p.Name, "info").Output(); err == nil {
				f.AP = strings.Contains(string(b), "type AP")
			}
		}
		f.Addr = ipv4Of(ctx, p.Name)
		out = append(out, f)
	}
	return out, nil
}

// ipv4Of is an interface's first IPv4 address, or "".
func ipv4Of(ctx context.Context, iface string) string {
	b, err := exec.CommandContext(ctx, "ip", "-j", "-4", "addr", "show", "dev", iface).Output()
	if err != nil {
		return ""
	}
	var got []struct {
		AddrInfo []struct {
			Local string `json:"local"`
		} `json:"addr_info"`
	}
	if json.Unmarshal(b, &got) != nil {
		return ""
	}
	for _, i := range got {
		for _, a := range i.AddrInfo {
			if a.Local != "" {
				return a.Local
			}
		}
	}
	return ""
}

/* suggestLAN is the port the form preselects (1.98.0, the operator's
 * choice): a wired candidate with a cable in and no address from a DHCP
 * server -- none at all, or only the link-local one dhcpcd gives a port
 * nothing answers on. Something is plugged in and nothing is serving it:
 * that is a network waiting for a router. "" when no port looks like that,
 * or more than one does. */
func suggestLAN(ports []LANPort, facts []PortFact) string {
	carrier := map[string]bool{}
	for _, f := range facts {
		carrier[f.Name] = f.Carrier
	}
	found := ""
	for _, p := range ports {
		if p.Kind != "wired" || !carrier[p.Iface] {
			continue
		}
		if p.Addr != "" && !strings.HasPrefix(p.Addr, "169.254.") {
			continue
		}
		if found != "" {
			return ""
		}
		found = p.Iface
	}
	return found
}

/* lanChoices is the ports that can become the LAN, and a sentence for
 * each that cannot and might be expected to. */
func (r *routerModule) lanChoices(ctx context.Context) (wan string, ports []LANPort, notes []string, facts []PortFact, err error) {
	probe := r.cfg.ProbePorts
	if probe == nil {
		probe = probePorts
	}
	facts, err = probe(ctx)
	if err != nil {
		return "", nil, nil, nil, err
	}
	wan = r.cfg.uplink(ctx)
	ports = []LANPort{}
	for _, f := range facts {
		switch {
		case f.Name == wan:
		case f.Wireless && r.cfg.PanelAP != nil && r.cfg.PanelAP(f.Name):
			ports = append(ports, LANPort{Iface: f.Name, Kind: "wifi", Addr: f.Addr})
		case !f.Wireless:
			ports = append(ports, LANPort{Iface: f.Name, Kind: "wired", Addr: f.Addr})
		case f.AP && f.Addr != "":
			ports = append(ports, LANPort{Iface: f.Name, Kind: "access point", Addr: f.Addr})
		case f.AP:
			notes = append(notes, f.Name+" is an access point with no address yet; give it one first")
		default:
			notes = append(notes, f.Name+" is Wi-Fi but not running as an access point; a Wi-Fi access "+
				"of the panel's own comes in a later version")
		}
	}
	return wan, ports, notes, facts, nil
}

// lanPlan is a LAN being set up by switching Router on.
type lanPlan struct {
	Lan      string `json:"lan"`
	Addr     string `json:"addr"`
	Kind     string `json:"kind"`
	PrevLan  string `json:"prev_lan"`
	PrevAddr string `json:"prev_addr"`
	// IfacesBody is the interfaces file before; the port's stanza in it
	// is what is put back.
	IfacesBody   string `json:"ifaces_body,omitempty"`
	ChangedIface bool   `json:"changed_iface,omitempty"`
	// DHCPSettings is dnsmasq's stored settings before (DHCPHad: there
	// were some).
	DHCPSettings string `json:"dhcp_settings,omitempty"`
	DHCPHad      bool   `json:"dhcp_had,omitempty"`
	Wan          string `json:"wan,omitempty"`
	// OpenWAN: the session switching comes through the WAN (or its way
	// could not be told), so the panel stays open there (decision 17).
	OpenWAN   bool `json:"open_wan,omitempty"`
	WanAccess bool `json:"wan_access,omitempty"`
}

func (r *routerModule) recordPath() string {
	return filepath.Join(r.cfg.StateDir, "router-on.json")
}
func (r *routerModule) questionPath() string {
	return filepath.Join(r.cfg.StateDir, "wan-question.json")
}

/* planLAN works out the LAN a switch on sets up, or nil when the machine
 * has one and nothing new was chosen. Refused, with the reason, when the
 * choice cannot be used -- before anything is changed. */
func (r *routerModule) planLAN(ctx context.Context, remote string, opts SetOptions) (*lanPlan, error) {
	cur, curAddr := r.cfg.lan(), ""
	if r.cfg.Roles != nil {
		curAddr = r.cfg.Roles.LanAddr()
	}
	if opts.LanIface == "" {
		if cur != "" {
			return nil, nil
		}
		return nil, fmt.Errorf("choose which port becomes the LAN")
	}
	if opts.LanIface == cur && (opts.LanAddr == "" || opts.LanAddr == curAddr) {
		return nil, nil
	}
	if r.cfg.Roles == nil {
		return nil, fmt.Errorf("the LAN port cannot be changed from here")
	}
	wan, ports, notes, facts, err := r.lanChoices(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not read this machine's ports: %v", err)
	}
	var port *LANPort
	for i := range ports {
		if ports[i].Iface == opts.LanIface {
			port = &ports[i]
		}
	}
	if port == nil {
		why := "it is not a port this machine can use for the LAN"
		if opts.LanIface == wan {
			why = "it is the port with the internet"
		}
		for _, n := range notes {
			if strings.HasPrefix(n, opts.LanIface+" ") {
				why = strings.TrimPrefix(n, opts.LanIface+" ")
			}
		}
		return nil, fmt.Errorf("%s cannot be the LAN port: %s", opts.LanIface, why)
	}
	plan := &lanPlan{Lan: port.Iface, Kind: port.Kind, PrevLan: cur, PrevAddr: curAddr, Wan: wan}
	if port.Kind == "access point" {
		/* An access point keeps the address it has: whatever set it up
		 * (hostapd and its network configuration) is not the panel's. */
		if opts.LanAddr != "" && opts.LanAddr != port.Addr {
			return nil, fmt.Errorf("an access point keeps the address it has (%s)", port.Addr)
		}
		plan.Addr = port.Addr
	} else {
		plan.Addr = opts.LanAddr
		if plan.Addr == "" {
			plan.Addr = defaultLANAddr
		}
		ip := net.ParseIP(plan.Addr).To4()
		if ip == nil || ip[3] == 0 || ip[3] == 255 || ip.IsLoopback() || ip.IsUnspecified() {
			return nil, fmt.Errorf("%s is not an address the LAN port can have", plan.Addr)
		}
		/* A network of its own (review, 1.97.0): not the WAN's, and not
		 * another port's -- an access point's, say. */
		for _, f := range facts {
			if f.Name == port.Iface || f.Addr == "" || !sameSlash24(f.Addr, plan.Addr) {
				continue
			}
			if f.Name == wan {
				return nil, fmt.Errorf("%s is on the same network as the internet side (%s has %s); "+
					"choose another, such as %s", plan.Addr, wan, f.Addr, defaultLANAddr)
			}
			return nil, fmt.Errorf("%s is on the same network as %s (%s); choose another",
				plan.Addr, f.Name, f.Addr)
		}
		plan.ChangedIface = port.Addr != plan.Addr
		/* Changing the address of the port this session comes through cuts
		 * it off. Refused; and when the kernel cannot say, refused too. A
		 * restore has no session (decision 225). */
		if plan.ChangedIface && !opts.Restore {
			dev, ok := r.arrivesThrough(ctx, remote)
			if !ok {
				return nil, fmt.Errorf("could not tell which way your connection reaches this machine, " +
					"so the LAN port was not set up; try again")
			}
			if dev == port.Iface {
				return nil, fmt.Errorf("you are connected through %s, and giving it the LAN address would "+
					"cut you off; connect another way, such as through %s", port.Iface, wan)
			}
		}
	}
	/* Open from the WAN only for a session that needs it (review, 1.97.0):
	 * one arriving through the WAN, or one whose way cannot be told. */
	if dev, ok := r.arrivesThrough(ctx, remote); (!ok || dev == wan) && !opts.Restore {
		plan.OpenWAN = wan != ""
	}
	return plan, nil
}

func sameSlash24(a, b string) bool {
	x, y := net.ParseIP(a).To4(), net.ParseIP(b).To4()
	return x != nil && y != nil && x[0] == y[0] && x[1] == y[1] && x[2] == y[2]
}

/* applyLAN sets up the plan's LAN, after writing down how to undo it. */
func (r *routerModule) applyLAN(plan *lanPlan, actor string) error {
	if r.cfg.Interfaces != nil && plan.ChangedIface {
		body, err := r.cfg.Interfaces.Body()
		if err != nil {
			return fmt.Errorf("could not read the interfaces file, so the switch could not be undone: %w", err)
		}
		plan.IfacesBody = body
	}
	if r.cfg.DHCP != nil {
		plan.DHCPSettings, plan.DHCPHad = r.cfg.DHCP.Settings()
	}
	b, _ := json.Marshal(plan)
	if err := installFile(r.recordPath(), b, 0o600); err != nil {
		return fmt.Errorf("could not record how to undo the switch: %w", err)
	}
	if plan.ChangedIface {
		if err := r.cfg.Interfaces.SetStatic(plan.Lan, plan.Addr, actor,
			"the LAN port, as Router is switched on"); err != nil {
			os.Remove(r.recordPath())
			return fmt.Errorf("%s could not be given its address: %w", plan.Lan, err)
		}
	}
	if err := r.cfg.Roles.SetLAN(plan.Lan, plan.Addr); err != nil {
		if uerr := r.undoLAN(plan); uerr != nil {
			return fmt.Errorf("%v; and putting the LAN port back failed too: %v", err, uerr)
		}
		return err
	}
	if r.cfg.DHCP != nil {
		if err := r.cfg.DHCP.FollowLAN(); err != nil {
			r.cfg.Logger.Printf("WARNING: the DHCP settings could not follow the new LAN: %v", err)
		}
	}
	r.cfg.Logger.Printf("Router: %s is the LAN (%s), %s the WAN", plan.Lan, plan.Addr, plan.Wan)
	return nil
}

/* undoLAN puts back what applyLAN changed, and forgets the plan -- only
 * once all of it is back (review, 1.97.0): a step that fails keeps the
 * record, and it is tried again (settleLeftoverLAN) at the next start or
 * the next time Router is switched on. Each step can be repeated. */
func (r *routerModule) undoLAN(plan *lanPlan) error {
	var failed []string
	if r.cfg.Roles != nil {
		if err := r.cfg.Roles.SetLAN(plan.PrevLan, plan.PrevAddr); err != nil {
			failed = append(failed, "panel.conf: "+err.Error())
		}
	}
	if plan.ChangedIface && r.cfg.Interfaces != nil {
		if err := r.cfg.Interfaces.PutBack(plan.Lan, plan.IfacesBody, "panel",
			"switching Router on was not confirmed"); err != nil {
			failed = append(failed, plan.Lan+": "+err.Error())
		}
	}
	if r.cfg.DHCP != nil {
		if err := r.cfg.DHCP.PutSettings(plan.DHCPSettings, plan.DHCPHad); err != nil {
			failed = append(failed, "the DHCP settings: "+err.Error())
		}
	}
	if len(failed) > 0 {
		err := fmt.Errorf("%s", strings.Join(failed, "; "))
		r.cfg.Logger.Printf("WARNING: the LAN set up by switching Router on could not all be put back "+
			"(tried again when Router is next switched on, or the panel restarts): %v", err)
		return err
	}
	os.Remove(r.recordPath())
	return nil
}

func (r *routerModule) loadPlan() *lanPlan {
	b, err := os.ReadFile(r.recordPath())
	if err != nil {
		return nil
	}
	var p lanPlan
	if json.Unmarshal(b, &p) != nil {
		return nil
	}
	return &p
}

/* routerRules is the router's rules for a switch on: the stored ones --
 * pointed at the new LAN port if the plan moved it -- or the day-zero ones;
 * and, when a plain device is being made a router, the panel and SSH open
 * from the WAN too (decision 17). The second value says the model changed
 * and has to be stored when the switch is kept. */
func (r *routerModule) routerRules(plan *lanPlan) (*nftconf.Ruleset, bool, error) {
	rs, err := loadModel(r.mgr.Load())
	if err != nil {
		return nil, false, err
	}
	changed := false
	if rs == nil {
		rs = nftconf.DayZero(r.cfg.PanelPort, r.cfg.SSHPort, r.cfg.lan())
		changed = true
	} else if plan != nil && plan.PrevLan != "" && plan.PrevLan != plan.Lan {
		for i := range rs.Rules {
			if rs.Rules[i].In == plan.PrevLan {
				rs.Rules[i].In = plan.Lan
				changed = true
			}
			if rs.Rules[i].Out == plan.PrevLan {
				rs.Rules[i].Out = plan.Lan
				changed = true
			}
		}
	} else if plan != nil && plan.PrevLan == "" {
		/* Stored rules from before there was a LAN: the ones that need one
		 * (forwarding, DHCP, DNS) are added for it. */
		if added := repairLanRules(rs, r.cfg.lan(), r.cfg.PanelPort, r.cfg.SSHPort); len(added) > 0 {
			changed = true
		}
	}
	if plan != nil && plan.OpenWAN {
		rs.Rules = append(withoutWANAccess(rs.Rules), wanAccessRules(plan.Wan, r.cfg.PanelPort, r.cfg.SSHPort)...)
		plan.WanAccess = true
		changed = true
	}
	return rs, changed, nil
}

var wanAccessIDs = map[string]bool{"wan_ssh": true, "wan_panel": true, "wan_panel_redirect": true}

func wanAccessRules(wan string, panel, ssh int) []nftconf.Rule {
	if panel == 0 {
		panel = 443
	}
	if ssh == 0 {
		ssh = 22
	}
	why := "from the internet side, because Router was switched on from there"
	return []nftconf.Rule{
		{ID: "wan_ssh", Action: "accept", Chain: "input", In: wan, Proto: "tcp", Port: fmt.Sprint(ssh), Label: "secure shell " + why},
		{ID: "wan_panel", Action: "accept", Chain: "input", In: wan, Proto: "tcp", Port: fmt.Sprint(panel), Label: "the panel " + why},
		{ID: "wan_panel_redirect", Action: "accept", Chain: "input", In: wan, Proto: "tcp", Port: "80", Label: "the http redirect " + why},
	}
}

func withoutWANAccess(rules []nftconf.Rule) []nftconf.Rule {
	out := rules[:0:0]
	for _, x := range rules {
		if !wanAccessIDs[x.ID] {
			out = append(out, x)
		}
	}
	return out
}

/* notice is what the Modules page shows on Router's row besides its
 * facts: whether it needs a LAN chosen, and the question decision 17
 * asks once a switch on from the WAN side is kept. */
func (r *routerModule) notice() map[string]any {
	on := r.cfg.Gate != nil && r.cfg.Gate.Enabled("router")
	mgr := r.mgr.Load()
	var pending *PendingInfo
	if mgr != nil {
		pending = mgr.Pending()
	}
	/* Not while the switch it is about is still being settled (1.138.1):
	 * the question is written part-way through that, and an answer given
	 * then was refused "the last Router switch is still being settled". */
	if b, err := os.ReadFile(r.questionPath()); err == nil && on && !r.busy() {
		/* Asked while the rules it is about are there: taken out on the
		 * Firewall page, there is nothing left to ask. */
		rs, lerr := loadModel(mgr)
		if lerr == nil && rs != nil && hasWANAccess(rs.Rules) {
			var q struct {
				Wan string `json:"wan"`
			}
			json.Unmarshal(b, &q)
			addr := ""
			if r.cfg.Roles != nil {
				addr = r.cfg.Roles.LanAddr()
			}
			return map[string]any{"kind": "wan-access", "wan": q.Wan, "lan_addr": addr,
				"closing": pending != nil && pending.Scope == scopeWANAccess}
		}
		if lerr == nil && pending == nil {
			os.Remove(r.questionPath())
		}
	}
	if !on && !r.switching.Load() && !r.busy() && (pending == nil || pending.Scope != scopeRouterOn) &&
		r.loadPlan() != nil {
		return map[string]any{"kind": "lan-not-restored"}
	}
	if !on && r.cfg.lan() == "" {
		return map[string]any{"kind": "choose-lan"}
	}
	return nil
}

func hasWANAccess(rules []nftconf.Rule) bool {
	for _, x := range rules {
		if wanAccessIDs[x.ID] {
			return true
		}
	}
	return false
}

// scopeWANAccess is closing the panel to the WAN, through a window.
const scopeWANAccess = "fw:wan-access"

/* wanAccessSettled is told how closing it ended: kept, the question is
 * answered; undone, it is asked again (review, 1.97.0). */
func (r *routerModule) wanAccessSettled(confirmed bool) {
	if confirmed {
		os.Remove(r.questionPath())
	}
}

/* answerWANAccess is the answer to that question. Keeping it leaves the
 * rules as they are. Closing it takes them out: with a confirm window,
 * unless the person is connected through the WAN, whom closing it cuts off
 * on purpose -- a window there could never be confirmed, and would open it
 * again a minute later. */
func (r *routerModule) answerWANAccess(ctx context.Context, keep bool, actor, remote string) (map[string]any, error) {
	if _, err := os.Stat(r.questionPath()); err != nil || !r.cfg.Gate.Enabled("router") {
		return map[string]any{"ok": false, "problem": "there is nothing to answer"}, nil
	}
	if r.busy() {
		return map[string]any{"ok": false, "problem": "the last Router switch is still being settled; try again in a moment"}, nil
	}
	if keep {
		os.Remove(r.questionPath())
		r.cfg.Logger.Printf("Router: the panel stays reachable from the internet side (%s's choice)", actor)
		return map[string]any{"ok": true}, nil
	}
	mgr := r.mgr.Load()
	if mgr.Pending() != nil {
		return map[string]any{"ok": false, "problem": "a firewall change is waiting to be confirmed; keep it or put it back first"}, nil
	}
	rs, err := loadModel(mgr)
	if err != nil || rs == nil {
		return map[string]any{"ok": false, "problem": "the router's rules could not be read"}, nil
	}
	rs.Rules = withoutWANAccess(rs.Rules)
	body, err := r.cfg.withLocal(rs).RenderFor(timeNow(), r.cfg.exits(r.cfg.uplink(ctx))...)
	if err != nil {
		return nil, err
	}
	model, _ := json.Marshal(rs)
	wan := r.cfg.uplink(ctx)
	dev, ok := r.arrivesThrough(ctx, remote)
	cut := !ok || dev == wan
	o := CommitOpts{Actor: actor, Note: "the panel closed to the internet side", Model: model, Scope: scopeWANAccess,
		/* Still a router once nothing else can change the file (review,
		 * 1.97.0): the router's rules must not go in over Router off. */
		Precondition: func() error {
			if !r.cfg.Gate.Enabled("router") {
				return fmt.Errorf("Router is off")
			}
			return nil
		}}
	if cut {
		o.NoConfirm = true
	} else {
		o.Window = DefaultConfirmWindow
	}
	info, err := mgr.CommitWith(body, o)
	if err != nil {
		return map[string]any{"ok": false, "problem": err.Error()}, nil
	}
	if cut {
		os.Remove(r.questionPath())
	}
	// Otherwise answered once the close is confirmed (wanAccessSettled).
	return map[string]any{"ok": true, "pending": info, "cut": cut}, nil
}

// registerRouterVerbs adds core.router.lan and core.router.wan-access.
// Registered on every device (the verb table does not change); without a
// Router module they say so.
func registerRouterVerbs(reg *Registry, rm *routerModule) {
	reg.Add(&Verb{
		Name:   "core.router.lan",
		Module: "core",
		// The web tier only: the answer names the machine's ports and addresses.
		CoreOnly: true,
		Summary:  "The ports that can become the LAN when Router is switched on, and the address offered.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			if rm == nil {
				return map[string]any{"unavailable": "this device has no Router module"}, nil
			}
			wan, ports, notes, facts, err := rm.lanChoices(ctx)
			if err != nil {
				return map[string]any{"unavailable": "could not read this machine's ports: " + err.Error()}, nil
			}
			if notes == nil {
				notes = []string{}
			}
			return map[string]any{
				"wan": wan, "ports": ports, "notes": notes,
				"default_addr": defaultLANAddr, "lan": rm.cfg.lan(),
				"suggested": suggestLAN(ports, facts),
			}, nil
		},
	})
	reg.Add(&Verb{
		Name:     "core.router.wan-access",
		Module:   "core",
		CoreOnly: true,
		Mutates:  true,
		Summary:  "Keep the panel and SSH reachable from the internet side after switching Router on, or close them.",
		Validate: func(args json.RawMessage) error {
			var a struct {
				Keep *bool `json:"keep"`
			}
			if json.Unmarshal(args, &a) != nil || a.Keep == nil {
				return proto.Errorf(proto.CodeBadArgs, "keep (true or false) is required")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				Keep *bool `json:"keep"`
			}
			if json.Unmarshal(req.Args, &a) != nil || a.Keep == nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "keep (true or false) is required")
			}
			if rm == nil {
				return map[string]any{"ok": false, "problem": "this device has no Router module"}, nil
			}
			return rm.answerWANAccess(ctx, *a.Keep, req.Actor.User, req.Actor.RemoteAddr)
		},
	})
}
