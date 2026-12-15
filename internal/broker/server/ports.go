package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/ifupdown"
	"panel/internal/nftconf"
)

/* The ports' roles (1.213.0): which of the machine's ports make up the
 * home network, which one has the internet, and which are not used --
 * changed on the Network page's "The line", not only once when Router is
 * switched on.
 *
 * The operator's Raspberry Pi had wlan0 as its home network and a USB
 * network card added beside it, with nowhere to put it: the LAN was one
 * port, chosen once. Now the home network can be made of several ports:
 * when it is more than one, they are joined in a bridge, LANBridge, and
 * the bridge is the LAN -- its address, DHCP, DNS, the firewall's rules,
 * the Isolated and Guest networks are all the bridge's, as everything
 * follows the LAN's name (NetRoles). A wired port joins it in the
 * interfaces file; the panel's own Wi-Fi joins it through hostapd
 * (bridge=), the only way an access point can. A Wi-Fi port that is not
 * the panel's access point cannot be in it: Wi-Fi that is a client of
 * another network cannot be bridged.
 *
 * One port alone is the LAN itself, as before: nothing changes for a
 * machine that never uses this.
 *
 * Together, as one change through the firewall's window (scopePorts):
 *
 *   - panel.conf's lan_iface, lan_addr, lan_ports and wan_iface;
 *   - the interfaces file: the bridge and its members, the port given the
 *     LAN's address, the internet's port a DHCP client, a port not used
 *     brought up by nothing (InterfacesControl.Rearrange);
 *   - hostapd's file, the radio in the bridge or out of it (Rebridge);
 *   - dnsmasq's interface (DHCPControl.FollowLAN, the pool kept);
 *   - the Isolated and Guest networks' VLANs, moved to the new LAN;
 *   - the firewall's rules, the old names changed for the new.
 *
 * Not kept in time, or put back, all of it goes back: the record written
 * before anything changed (ports-change.json) says how. A broker that
 * restarts in the window puts it back when it starts (Recover tells
 * portsSettled); one that stopped half-way through a change or its undoing
 * finishes the undoing (settleLeftoverPorts). */

// LANBridge is the home network's bridge, when it is more than one port.
const LANBridge = "br-lan"

const scopePorts = "ports"

// Port roles.
const (
	roleHome     = "home"
	roleInternet = "internet"
	roleNone     = "none"
)

// PortView is a port as the Ports card shows it.
type PortView struct {
	Iface   string `json:"iface"`
	Kind    string `json:"kind"` // "wired", "usb", "wifi"; "" when it is not plugged in
	Role    string `json:"role"`
	Carrier bool   `json:"carrier"`
	Speed   int    `json:"speed,omitempty"`
	MAC     string `json:"mac,omitempty"`
	Addr    string `json:"addr,omitempty"`
	Missing bool   `json:"missing,omitempty"` // named in the roles, not on the machine now
	// AP: Wi-Fi that is the panel's own access point (1.214.0: said on the card).
	AP bool `json:"ap,omitempty"`
	// What it can be, and why not.
	HomeOK      bool   `json:"home_ok"`
	HomeWhy     string `json:"home_why,omitempty"`
	InternetOK  bool   `json:"internet_ok"`
	InternetWhy string `json:"internet_why,omitempty"`
}

// portsRecord is a ports change: how it was before, what it is now.
type portsRecord struct {
	PrevLan   string   `json:"prev_lan"`
	PrevAddr  string   `json:"prev_addr"`
	PrevPorts []string `json:"prev_ports,omitempty"`
	PrevWan   string   `json:"prev_wan"` // "" when panel.conf left it to the route
	Lan       string   `json:"lan"`
	Addr      string   `json:"addr"`
	Ports     []string `json:"ports"`
	Wan       string   `json:"wan"`
	// OldUplink is the internet's port before, found or set.
	OldUplink string `json:"old_uplink"`
	// IfacesBody is the interfaces file before; Names what was changed in it.
	IfacesBody string   `json:"ifaces_body"`
	Names      []string `json:"names"`
	// DHCPSettings is dnsmasq's stored settings before.
	DHCPSettings string `json:"dhcp_settings,omitempty"`
	DHCPHad      bool   `json:"dhcp_had,omitempty"`
	// Committed: the firewall's change went in, and its window decides.
	Committed bool `json:"committed,omitempty"`
	// Undoing: putting it back has begun, and is finished at the next start if it stopped.
	Undoing bool      `json:"undoing,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
}

// portsCtl changes the ports' roles.
type portsCtl struct {
	cfg FirewallConfig
	mgr *CommitManager
	rm  *routerModule
	mu  sync.Mutex
	// run runs a command outside the sandbox (the old uplink's shaping taken off); a test's otherwise.
	run func(ctx context.Context, argv []string) error
}

func newPortsCtl(cfg FirewallConfig, mgr *CommitManager, rm *routerModule) *portsCtl {
	return &portsCtl{cfg: cfg, mgr: mgr, rm: rm, run: func(ctx context.Context, argv []string) error {
		argv = outside(argv)
		return exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
	}}
}

func (p *portsCtl) recordPath() string { return filepath.Join(p.cfg.StateDir, "ports-change.json") }

func (p *portsCtl) load() *portsRecord {
	b, err := os.ReadFile(p.recordPath())
	if err != nil {
		return nil
	}
	var r portsRecord
	if json.Unmarshal(b, &r) != nil {
		return nil
	}
	return &r
}

func (p *portsCtl) save(r *portsRecord) error {
	b, _ := json.Marshal(r)
	return installFile(p.recordPath(), b, 0o600)
}

/* hold is why the interfaces, DHCP and Wi-Fi pages wait: a ports change in
 * play -- undoing it puts their files back. */
func (p *portsCtl) hold() string {
	if p == nil {
		return ""
	}
	if r := p.load(); r != nil {
		if r.Committed && !r.Undoing {
			return "a change to the ports is waiting to be kept; keep it or put it back first"
		}
		return "a change to the ports is still being put back; try again in a moment"
	}
	return ""
}

// facts is the machine's ports now.
func (p *portsCtl) facts(ctx context.Context) ([]PortFact, error) {
	probe := p.cfg.ProbePorts
	if probe == nil {
		probe = probePorts
	}
	return probe(ctx)
}

func (p *portsCtl) panelAP(iface string) bool { return p.cfg.PanelAP != nil && p.cfg.PanelAP(iface) }

func (p *portsCtl) lanAddr() string {
	if p.cfg.Roles == nil {
		return ""
	}
	return p.cfg.Roles.LanAddr()
}

func (p *portsCtl) homePorts() []string {
	if p.cfg.Roles == nil {
		if l := p.cfg.lan(); l != "" {
			return []string{l}
		}
		return nil
	}
	return p.cfg.Roles.LanPorts()
}

func portKind(f PortFact) string {
	switch {
	case f.Wireless:
		return "wifi"
	case f.USB:
		return "usb"
	}
	return "wired"
}

/* unavailable is why the ports cannot be changed now, "" when they can.
 * For the card too, so the buttons are not offered for nothing. */
func (p *portsCtl) unavailable() string {
	switch {
	case p.cfg.Roles == nil:
		return "The ports can’t be changed from here."
	case p.cfg.routerOff():
		return "Router is off. The ports’ roles are the router’s: switch it on first."
	case p.cfg.lan() == "" || p.lanAddr() == "":
		return "Router has no home network port yet."
	}
	return ""
}

// views is every port with its role and what it can be.
func (p *portsCtl) views(ctx context.Context) ([]PortView, string, error) {
	facts, err := p.facts(ctx)
	if err != nil {
		return nil, "", err
	}
	wan := p.cfg.uplink(ctx)
	lan := p.cfg.lan()
	home := map[string]bool{}
	for _, h := range p.homePorts() {
		home[h] = true
	}
	seen := map[string]bool{}
	out := []PortView{}
	for _, f := range facts {
		seen[f.Name] = true
		v := PortView{Iface: f.Name, Kind: portKind(f), Carrier: f.Carrier, Speed: f.Speed, MAC: f.MAC, Addr: f.Addr, Role: roleNone}
		switch {
		case home[f.Name]:
			v.Role = roleHome
		case f.Name == wan:
			v.Role = roleInternet
		}
		v.HomeOK, v.InternetOK = true, true
		v.AP = f.Wireless && p.panelAP(f.Name)
		if f.Wireless {
			if !p.panelAP(f.Name) && !(lan == f.Name && v.Role == roleHome) {
				v.HomeOK = false
				v.HomeWhy = "Wi-Fi joins the home network as the panel’s own access point. Set it up on the Wi-Fi page first."
			}
			if f.Name != wan {
				v.InternetOK = false
				v.InternetWhy = "The panel doesn’t connect to the internet over Wi-Fi. Use a cable."
			}
		}
		out = append(out, v)
	}
	for h := range home {
		if !seen[h] && h != LANBridge {
			out = append(out, PortView{Iface: h, Role: roleHome, Missing: true, HomeOK: true,
				InternetWhy: "It isn’t plugged in."})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Iface < out[j].Iface })
	return out, wan, nil
}

/* plan works out a change, or why it can't be made -- before anything
 * changes. */
func (p *portsCtl) plan(ctx context.Context, want []string, internet, remote, actor string) (*portsRecord, string) {
	if why := p.unavailable(); why != "" {
		return nil, why
	}
	views, wan, err := p.views(ctx)
	if err != nil {
		return nil, "could not read this machine’s ports: " + err.Error()
	}
	byName := map[string]PortView{}
	for _, v := range views {
		byName[v.Iface] = v
	}
	// The home ports, each once, in the order the machine lists them.
	wanted := map[string]bool{}
	for _, h := range want {
		if !validIfaceForShell(h) || h == LANBridge {
			return nil, fmt.Sprintf("%q is not one of this machine’s ports", h)
		}
		wanted[h] = true
	}
	var home []string
	for _, v := range views {
		if wanted[v.Iface] {
			home = append(home, v.Iface)
			delete(wanted, v.Iface)
		}
	}
	for h := range wanted {
		return nil, fmt.Sprintf("%s is not one of this machine’s ports", h)
	}
	if len(home) == 0 {
		return nil, "the home network needs a port"
	}
	in, ok := byName[internet]
	switch {
	case internet == "":
		return nil, "choose the port with the internet"
	case !ok:
		return nil, fmt.Sprintf("%s is not one of this machine’s ports", internet)
	case in.Missing:
		return nil, fmt.Sprintf("%s isn’t plugged in, so it can’t have the internet", internet)
	case !in.InternetOK:
		return nil, fmt.Sprintf("%s can’t have the internet: %s", internet, strings.TrimSuffix(in.InternetWhy, "."))
	}
	for _, h := range home {
		v := byName[h]
		if h == internet {
			return nil, fmt.Sprintf("%s can’t be both the internet’s port and the home network’s", h)
		}
		if !v.HomeOK {
			return nil, fmt.Sprintf("%s can’t be in the home network: %s", h, strings.TrimSuffix(v.HomeWhy, "."))
		}
	}
	lan := home[0]
	if len(home) > 1 {
		lan = LANBridge
	}
	prevPorts := p.homePorts()
	if lan == p.cfg.lan() && sameStrings(home, prevPorts) && internet == wan {
		return nil, "the ports are like that already"
	}
	/* Not the way this session comes in (as switching Router on refuses):
	 * the internet's port moved off it, or it not used at all. */
	dev, known := p.rm.arrivesThrough(ctx, remote)
	if !known {
		return nil, "could not tell which way your connection reaches this machine, so nothing was changed; try again"
	}
	if dev == wan && internet != wan {
		return nil, fmt.Sprintf("you are connected through %s, the internet’s port. Moving the internet off it would cut you off: connect through the home network to change it", wan)
	}
	if v, ok := byName[dev]; ok && !v.Missing && dev != internet && !contains(home, dev) {
		return nil, fmt.Sprintf("you are connected through %s, and it would no longer be used: connect another way first", dev)
	}
	if lan == LANBridge {
		for _, h := range home {
			if byName[h].Kind == "wifi" && !p.panelAP(h) {
				return nil, fmt.Sprintf("%s can’t be in the home network with other ports: Wi-Fi joins it as the panel’s own access point. Set it up on the Wi-Fi page first", h)
			}
		}
	}
	r := &portsRecord{
		PrevLan: p.cfg.lan(), PrevAddr: p.lanAddr(), PrevPorts: prevPorts, PrevWan: p.cfg.wan(),
		Lan: lan, Addr: p.lanAddr(), Wan: internet, OldUplink: wan,
		By: actor, At: time.Now().UTC(),
	}
	if lan == LANBridge {
		r.Ports = home
	} else {
		r.Ports = []string{lan}
	}
	return r, ""
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

/* portsInterfaces is the interfaces file with the change made: cur as it
 * is now, and the names changed in it -- the bridge first. Each port's
 * stanza is written whole by the panel, as the Router's LAN port always
 * was; the ones whose role does not change are left as they are. */
func portsInterfaces(cur string, r *portsRecord, wireless map[string]bool) (string, []string) {
	f := ifupdown.Parse(cur)
	wasBridged, bridged := r.PrevLan == LANBridge, r.Lan == LANBridge
	roleOf := func(lan string, ports []string, wan, name string) string {
		if contains(ports, name) || lan == name {
			return roleHome
		}
		if name == wan {
			return roleInternet
		}
		return roleNone
	}
	prevPorts := r.PrevPorts
	if !wasBridged && r.PrevLan != "" {
		prevPorts = []string{r.PrevLan}
	}
	var names []string
	put := func(name, text string) {
		lines := ifupdown.Parse(text).Lines
		if len(f.Stanza(name)) == 0 && len(f.Lines) > 0 {
			lines = append([]ifupdown.Line{{Kind: ifupdown.KindComment, Raw: ""}}, lines...)
		}
		f.ReplaceStanza(name, lines)
		names = append(names, name)
	}
	// The bridge.
	switch {
	case bridged && (!wasBridged || r.PrevAddr != r.Addr):
		put(LANBridge, fmt.Sprintf("# The home network, made of several ports (the panel's Ports card).\n"+
			"auto %[1]s\niface %[1]s inet static\n    address %[2]s\n    netmask 255.255.255.0\n"+
			"    pre-up ip link add %[1]s type bridge 2>/dev/null || true\n"+
			"    pre-up ip link set %[1]s up\n"+
			"    post-down ip link del %[1]s 2>/dev/null || true\n", LANBridge, r.Addr))
	case !bridged && wasBridged:
		f.ReplaceStanza(LANBridge, nil)
		names = append(names, LANBridge)
	}
	all := map[string]bool{}
	for _, n := range append(append(append([]string{}, prevPorts...), r.Ports...), r.OldUplink, r.Wan) {
		if n != "" && n != LANBridge {
			all[n] = true
		}
	}
	var order []string
	for n := range all {
		order = append(order, n)
	}
	sort.Strings(order)
	for _, n := range order {
		was := roleOf(r.PrevLan, prevPorts, r.OldUplink, n)
		now := roleOf(r.Lan, r.Ports, r.Wan, n)
		if was == now && (now != roleHome || wasBridged == bridged) {
			continue
		}
		switch {
		case now == roleHome && bridged && wireless[n]:
			put(n, fmt.Sprintf("# In the home network's bridge: hostapd puts it there.\niface %s inet manual\n", n))
		case now == roleHome && bridged:
			put(n, fmt.Sprintf("# In the home network's bridge.\nallow-hotplug %[1]s\niface %[1]s inet manual\n"+
				"    pre-up ip link add %[2]s type bridge 2>/dev/null || true\n"+
				"    up ip link set %[1]s master %[2]s\n"+
				"    up ip link set %[1]s up\n"+
				"    down ip link set %[1]s nomaster 2>/dev/null || true\n", n, LANBridge))
		case now == roleHome:
			put(n, fmt.Sprintf("auto %[1]s\niface %[1]s inet static\n    address %[2]s\n    netmask 255.255.255.0\n", n, r.Addr))
		case now == roleInternet:
			put(n, fmt.Sprintf("auto %[1]s\niface %[1]s inet dhcp\n", n))
		default:
			put(n, fmt.Sprintf("# Not used (the panel's Ports card).\niface %s inet manual\n", n))
		}
	}
	return f.Render(), names
}

/* set makes the change: the record first, then each part, then the
 * firewall's change whose window decides. A part that fails puts back
 * what was done. */
func (p *portsCtl) set(ctx context.Context, home []string, internet string, actor proto.Actor) (map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	no := func(problem string) (map[string]any, error) {
		return map[string]any{"ok": false, "problem": problem}, nil
	}
	switch {
	case p.mgr.Pending() != nil:
		return no("a firewall change is waiting to be kept or undone; keep it or put it back first")
	case p.rm.busy():
		return no("Router is being switched; try again in a moment")
	case p.rm.holdOthers() != "":
		return no(p.rm.holdOthers())
	case p.cfg.Interfaces.Pending():
		return no("an interface change is waiting to be kept or undone; keep it or put it back first")
	case p.cfg.DHCP.Pending():
		return no("a DHCP or DNS change is waiting to be kept or undone; keep it or put it back first")
	case p.cfg.WiFi.Pending():
		return no("a Wi-Fi change is waiting to be kept or undone; keep it or put it back first")
	}
	if left := p.load(); left != nil {
		if err := p.undoLocked(left); err != nil {
			return no("the last change to the ports could not all be put back yet (" + err.Error() + "); try again once that is sorted out")
		}
	}
	r, problem := p.plan(ctx, home, internet, actor.RemoteAddr, actor.User)
	if problem != "" {
		return no(problem)
	}
	facts, err := p.facts(ctx)
	if err != nil {
		return no("could not read this machine’s ports: " + err.Error())
	}
	wireless := map[string]bool{}
	for _, f := range facts {
		wireless[f.Name] = f.Wireless
	}
	body, err := p.cfg.Interfaces.Body()
	if err != nil {
		return no("could not read the interfaces file, so the change could not be undone: " + err.Error())
	}
	r.IfacesBody = body
	newBody, names := portsInterfaces(body, r, wireless)
	r.Names = names
	if p.cfg.DHCP != nil {
		r.DHCPSettings, r.DHCPHad = p.cfg.DHCP.Settings()
	}
	if err := p.save(r); err != nil {
		return no("could not record how to undo the change: " + err.Error())
	}
	fail := func(what string, err error) (map[string]any, error) {
		problem := what + ": " + err.Error()
		if uerr := p.undoLocked(r); uerr != nil {
			problem += "; and putting it back failed too (" + uerr.Error() + "), tried again when the panel restarts"
		}
		return no(problem)
	}
	note := "the ports rearranged: " + describePorts(r)
	if err := p.cfg.Roles.SetPorts(r.Lan, r.Addr, r.Ports, r.Wan); err != nil {
		return fail("panel.conf could not be written", err)
	}
	if len(names) > 0 {
		if err := p.cfg.Interfaces.Rearrange(newBody, names, actor.User, note); err != nil {
			return fail("the ports could not be set up", err)
		}
	}
	if err := p.cfg.WiFi.Rebridge(ctx, actor.User, note); err != nil {
		return fail("the Wi-Fi could not follow", err)
	}
	p.followLAN()
	if r.OldUplink != "" && r.OldUplink != r.Wan {
		// Sharing the line's shaping, off the port that no longer has the internet.
		for _, c := range [][]string{{"tc", "qdisc", "del", "dev", r.OldUplink, "root"}, {"tc", "qdisc", "del", "dev", r.OldUplink, "ingress"}} {
			p.run(ctx, c)
		}
	}
	rs, err := loadModel(p.mgr)
	if err != nil {
		return fail("the firewall's rules could not be read", err)
	}
	if rs == nil {
		rs = nftconf.DayZero(p.cfg.PanelPort, p.cfg.SSHPort, r.Lan)
	} else {
		renamePorts(rs, map[string]string{r.PrevLan: r.Lan, r.OldUplink: r.Wan})
	}
	model, _ := json.Marshal(rs)
	fwBody, err := p.cfg.withLocal(rs).RenderFor(timeNow(), p.cfg.exits(p.cfg.uplink(ctx))...)
	if err != nil {
		return fail("the firewall's rules could not be written", err)
	}
	info, err := p.mgr.CommitWith(fwBody, CommitOpts{
		Window: DefaultConfirmWindow * 2, Actor: actor.User, Note: note, Scope: scopePorts, Model: model,
		Precondition: func() error {
			if p.cfg.routerOff() {
				return fmt.Errorf("Router is off")
			}
			return nil
		},
	})
	if err != nil {
		return fail("the firewall could not follow", err)
	}
	r.Committed = true
	if err := p.save(r); err != nil {
		p.cfg.Logger.Printf("WARNING: the ports' change went in, but its record could not be updated: %v", err)
	}
	p.cfg.Logger.Printf("ports: %s, by %s", describePorts(r), actor.User)
	return map[string]any{"ok": true, "pending": info}, nil
}

// followLAN makes dnsmasq and the networks follow the LAN as the roles say now.
func (p *portsCtl) followLAN() {
	if p.cfg.DHCP != nil {
		if err := p.cfg.DHCP.FollowLAN(); err != nil {
			p.cfg.Logger.Printf("WARNING: the DHCP settings could not follow the home network: %v", err)
		}
		if err := p.cfg.DHCP.Ensure(); err != nil {
			p.cfg.Logger.Printf("WARNING: dnsmasq's configuration could not be written: %v", err)
		}
	}
	p.cfg.matchNetworks(context.Background(), "the ports changed")
}

// describePorts is a change in words, for the log and the band.
func describePorts(r *portsRecord) string {
	home := strings.Join(r.Ports, " and ")
	if r.Lan == LANBridge {
		home += " (bridged as " + LANBridge + ")"
	}
	return "home network on " + home + ", internet on " + r.Wan
}

// renamePorts changes the ports' names in the rules: old to new, at once.
func renamePorts(rs *nftconf.Ruleset, to map[string]string) {
	for k, v := range to {
		if k == "" || k == v {
			delete(to, k)
		}
	}
	for i := range rs.Rules {
		if n, ok := to[rs.Rules[i].In]; ok {
			rs.Rules[i].In = n
		}
		if n, ok := to[rs.Rules[i].Out]; ok {
			rs.Rules[i].Out = n
		}
	}
}

/* undoLocked puts a change back -- every part, each one repeatable -- and
 * forgets it once all of it is back. With p.mu held. */
func (p *portsCtl) undoLocked(r *portsRecord) error {
	if cur := p.load(); cur == nil {
		return nil
	} else {
		r = cur
	}
	r.Undoing = true
	p.save(r)
	var failed []string
	if err := p.cfg.Roles.SetPorts(r.PrevLan, r.PrevAddr, r.PrevPorts, r.PrevWan); err != nil {
		failed = append(failed, "panel.conf: "+err.Error())
	}
	if len(r.Names) > 0 {
		if body, err := p.cfg.Interfaces.Body(); err != nil || body != r.IfacesBody {
			if err := p.cfg.Interfaces.Rearrange(r.IfacesBody, r.Names, "panel", "the ports' change was not kept"); err != nil {
				failed = append(failed, "the interfaces: "+err.Error())
			}
		}
	}
	if err := p.cfg.WiFi.Rebridge(context.Background(), "panel", "the ports' change was not kept"); err != nil {
		failed = append(failed, "the Wi-Fi: "+err.Error())
	}
	if p.cfg.DHCP != nil {
		if err := p.cfg.DHCP.PutSettings(r.DHCPSettings, r.DHCPHad); err != nil {
			failed = append(failed, "the DHCP settings: "+err.Error())
		}
	}
	p.followLAN()
	if len(failed) > 0 {
		err := fmt.Errorf("%s", strings.Join(failed, "; "))
		p.cfg.Logger.Printf("WARNING: the ports' change could not all be put back (tried again when the panel restarts): %v", err)
		return err
	}
	os.Remove(p.recordPath())
	p.cfg.Logger.Printf("ports: put back as they were (home network on %s, internet on %s)", r.PrevLan, r.OldUplink)
	return nil
}

func (p *portsCtl) undo() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.load()
	if r == nil {
		return nil
	}
	return p.undoLocked(r)
}

/* settled is told how the firewall's window ended. Kept: the record goes.
 * Not kept: put back -- once the interfaces can be changed, which while
 * the broker starts is after the firewall (Recover tells this first). */
func (p *portsCtl) settled(confirmed bool) {
	if confirmed {
		p.mu.Lock()
		os.Remove(p.recordPath())
		p.mu.Unlock()
		return
	}
	if r := p.load(); r != nil && !r.Undoing {
		r.Undoing = true
		p.save(r)
	}
	if p.cfg.Interfaces == nil {
		goBackground(func() { p.undo() })
		return
	}
	p.cfg.Interfaces.WhenReady(func() { goBackground(func() { p.undo() }) })
}

/* settleLeftover finishes what a restart interrupted: a change still in
 * its window is the manager's; one never committed, or being undone, is
 * put back; one committed and no longer pending was kept (an undone one
 * would have been told to settled, and marked). */
func (p *portsCtl) settleLeftover() {
	r := p.load()
	if r == nil {
		return
	}
	if pend := p.mgr.Pending(); pend != nil && pend.Scope == scopePorts {
		return
	}
	if r.Committed && !r.Undoing {
		os.Remove(p.recordPath())
		return
	}
	p.cfg.Logger.Printf("a change to the ports was not finished or not kept before the panel restarted; putting the ports back as they were")
	p.undo()
}

// state is what the Ports card shows.
func (p *portsCtl) state(ctx context.Context) map[string]any {
	out := map[string]any{"ports": []PortView{}, "lan": p.cfg.lan(), "lan_addr": p.lanAddr(), "bridge": LANBridge}
	views, wan, err := p.views(ctx)
	if err != nil {
		out["unavailable"] = "The ports can’t be read: " + err.Error()
		return out
	}
	out["ports"], out["wan"] = views, wan
	if why := p.unavailable(); why != "" {
		out["unavailable"] = why
	}
	if pend := p.mgr.Pending(); pend != nil && pend.Scope == scopePorts {
		out["pending"] = true
	}
	return out
}

func registerPortsVerbs(reg *Registry, p *portsCtl) {
	reg.Add(&Verb{
		Name: "core.ports.state", Module: "core", CoreOnly: true,
		Summary: "The machine's ports: which make up the home network, which has the internet, which are not used.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			if p == nil {
				return map[string]any{"unavailable": "this device has no Router module", "ports": []PortView{}}, nil
			}
			return p.state(ctx), nil
		},
	})
	type setArgs struct {
		Home     []string `json:"home"`
		Internet string   `json:"internet"`
	}
	reg.Add(&Verb{
		Name: "core.ports.set", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Choose which ports make up the home network and which has the internet, to be kept or undone.",
		Validate: func(raw json.RawMessage) error {
			var a setArgs
			if json.Unmarshal(raw, &a) != nil || len(a.Home) == 0 || a.Internet == "" || len(a.Home) > 16 {
				return proto.Errorf(proto.CodeBadArgs, "which ports make up the home network (home), and which has the internet (internet)?")
			}
			return nil
		},
		Detail: func(raw json.RawMessage) string {
			var a setArgs
			json.Unmarshal(raw, &a)
			return "the home network on " + strings.Join(a.Home, " and ") + ", the internet on " + a.Internet
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			if p == nil {
				return map[string]any{"ok": false, "problem": "this device has no Router module"}, nil
			}
			var a setArgs
			json.Unmarshal(req.Args, &a)
			return p.set(ctx, a.Home, a.Internet, req.Actor)
		},
	})
}
