package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/modstate"
	"panel/internal/nftconf"
)

/* Which modules are switched on, and the two verbs that change it (1.92.0).
 *
 * # THE VERB TABLE DOES NOT CHANGE
 *
 * Every module's verbs are compiled in and registered at start, as they
 * always were. What changes is whether the broker will RUN one: a verb
 * whose module is disabled answers ENOTENABLED from dispatch, before its
 * Validate or Run is reached. So disabling a module cannot widen anything
 * and enabling one adds no code to this process -- the security boundary
 * in README.md is exactly where it was, and the gate is one more reason to
 * say no.
 *
 * # THE BROKER OWNS THE STATE FILE
 *
 * It is the only writer. The master reads the file to start and stop
 * daemons; the web tier asks core.modules.state and never opens it. One
 * writer is what makes "who turned the VPN off" a question the audit
 * trail can answer.
 *
 * # WHAT DISABLING DOES TO THE MACHINE
 *
 * A module whose daemon has stopped but whose work is still running --
 * a tunnel up and accepting peers with no page to see it on -- would be
 * the worst of both. So a module can hand in hooks: Disable takes down
 * what it runs and Enable puts it back, and CheckDisable can refuse a
 * disable that would cut off the person asking. Configuration and data
 * stay either way: enabling again restores the module as it was.
 */

// ModuleInfo is what the broker needs to know about one installed module,
// read from its manifest at start.
type ModuleInfo struct {
	ID        string
	Name      string
	Base      bool
	Packages  []string
	ForcedOff bool
	// Group, PartOf and Requires are the manifest's (1.96.0): Router is a
	// group, DNS and DHCP are its parts, and Router requires Firewall.
	Group    bool
	PartOf   string
	Requires []string
	// DefaultOff: off until somebody switches it on (1.107.0).
	DefaultOff bool
	// Hidden: switched by what requires it (1.112.0, decision 80).
	Hidden bool
}

/* SetOptions are what a person chose when switching a module (1.96.0):
 * switching Router off asks what its LAN port becomes (design/appliances.md,
 * decision 14). Handed to the hooks through the context, read with
 * SetOptionsOf. */
type SetOptions struct {
	LAN string `json:"lan,omitempty"` // "keep" or "dhcp"
	/* LanIface and LanAddr are the LAN port chosen, and its address, when
	 * Router is switched on for a device that is not a router yet (1.97.0,
	 * decisions 16 and 18). */
	LanIface string `json:"lan_iface,omitempty"`
	LanAddr  string `json:"lan_addr,omitempty"`
	/* Restore says a restore is switching the module after the panel
	 * restarted (1.146.0, decision 225): nobody's session is in it, so
	 * there is no connection of theirs to keep and none arriving from the
	 * internet side to open the firewall for. Never from a request. */
	Restore bool `json:"-"`
}

type setOptionsKey struct{}

// SetOptionsOf is the options a module is being switched with.
func SetOptionsOf(ctx context.Context) SetOptions {
	o, _ := ctx.Value(setOptionsKey{}).(SetOptions)
	return o
}

// ModuleHooks are what a module does to the machine when it is switched
// off and on. All optional.
type ModuleHooks struct {
	/* Effect says, in a sentence, what disabling would do right now --
	 * "the tunnel is up; disabling takes it down" -- so the page can say
	 * it before somebody presses the button rather than after. Empty
	 * means nothing beyond hiding the page. */
	Effect func(ctx context.Context) string
	/* CheckDisable refuses a disable, with the reason, or returns "". It
	 * is given the actor so it can refuse the one that matters most: a
	 * change that cuts off the session making it. */
	CheckDisable func(ctx context.Context, actor proto.Actor) string
	// Disable takes down what the module runs. An error leaves the module
	// enabled: a module reported off while its work carries on is the
	// state this exists to prevent.
	Disable func(ctx context.Context) error
	/* EnableFirst runs before an enable is recorded (1.96.0), and an error
	 * refuses it with nothing recorded: switching Router on installs its
	 * firewall first, and a Router that could not be started must not be
	 * recorded as on. */
	EnableFirst func(ctx context.Context, actor proto.Actor) error
	// UndoEnableFirst undoes EnableFirst when the enable could not be
	// recorded after it (1.97.0).
	UndoEnableFirst func(ctx context.Context)
	/* Ports are ports the module opens that its manifest cannot declare,
	 * because they are configuration (1.96.0, review M10): a WireGuard
	 * server's listen port. The base firewall opens them while the module
	 * is on. */
	Ports func() []nftconf.HostService
	/* Quiet are accounts the module runs that the firewall keeps off the
	 * network's multicast and broadcast while the module is on (1.128.3,
	 * decision 165): an app that searches the network on its own. */
	Quiet func() []nftconf.HostQuiet
	/* CanRemove refuses removing the module's packages, with the reason,
	 * or returns "" (review M4): Router's dnsmasq is not removed while
	 * switching Router off could still be undone. */
	CanRemove func() string
	// Enable puts it back. A problem is reported, and does not undo the
	// enable -- the module's own page is where it gets fixed.
	Enable func(ctx context.Context) (problem string)
	/* Notice is something the Modules page shows on the module's row,
	 * whether it is on or off (1.97.0): Router's "choose the LAN port" and
	 * its question about the panel on the internet side. nil for none. */
	Notice func() map[string]any
	/* KeepSwitch keeps what a switch made by a restore is waiting on --
	 * Router's firewall change -- since the restore's own Keep decides for
	 * all of it (1.146.0). */
	KeepSwitch func(ctx context.Context) error
	/* Purge deletes the module's settings and data, when a removal is
	 * asked to (1.94.0). It returns what it removed, for the job's line.
	 * The module is disabled before this is called. */
	Purge func(ctx context.Context) (removed string, err error)
}

// ModulesConfig configures the gate.
type ModulesConfig struct {
	// StatePath is the state file (panel.conf `modules_state`).
	StatePath string
	Modules   []ModuleInfo
	// DpkgStatus is dpkg's database, read to say whether a module's
	// packages are installed. Read, never run: no dpkg-query fork and no
	// shell in the root process for a question a file answers.
	DpkgStatus string
	/* AppUnitDir is where the units of the applications in containers are
	 * (1.108.0; package apps): one written by the panel says the
	 * application is set up. /etc/systemd/system. */
	AppUnitDir string
	Logger     *log.Logger
}

// ModuleGate answers whether a module is enabled, and changes it.
type ModuleGate struct {
	cfg   ModulesConfig
	known map[string]ModuleInfo

	// op serialises enable and disable: two at once for one module would
	// run its hooks interleaved.
	op sync.Mutex

	mu    sync.RWMutex
	file  modstate.File
	hooks map[string]ModuleHooks
	// off holds a module that is being disabled: its verbs are refused
	// from the moment the disable starts, so nothing can bring the tunnel
	// back up behind the hook taking it down.
	off map[string]bool
	// inflight counts each module's verbs that passed the gate and have
	// not finished. A disable waits for it to reach zero before looking
	// at the module, so a commit that got in just ahead cannot finish --
	// and arm a rollback timer that brings the tunnel back -- behind the
	// disable's back.
	inflight map[string]int
	// profile is the profiles page's question (profile.go, 1.98.0).
	profile *profileState
	// sizeOf, when set, says how much a package not yet installed would
	// download (the installer's apt-cache lookup; see install_verbs.go).
	sizeOf func(pkg string) int64
	/* busy, when set, names the install or removal running for a module
	 * (the installer's; see install_verbs.go). Switching a module on or
	 * off by hand while its job runs is refused (review, 1.94.0): the job
	 * would enable, behind a person's disable, a module they had just
	 * switched off. The job itself calls set directly. */
	busy func(id string) string
	// changed are told after any module is switched (1.96.0): the base
	// firewall opens what the enabled modules declare.
	changed []func(ctx context.Context, what, by string)
}

// OnChange adds a function told after a module is switched on or off, or
// something else the firewall follows changed: what changed, and who did it
// ("" when nobody did; 1.199.6). Called with the gate's switching lock
// held: it must not switch modules.
func (g *ModuleGate) OnChange(fn func(ctx context.Context, what, by string)) {
	g.mu.Lock()
	g.changed = append(g.changed, fn)
	g.mu.Unlock()
}

// Changed tells the OnChange functions something they follow changed
// without a module being switched: a WireGuard tunnel's listen port, a
// device paused. What, in words for the Activity page, and by whom.
func (g *ModuleGate) Changed(ctx context.Context, what, by string) { g.tellChanged(ctx, what, by) }

// PortsOf is what an enabled module's Ports hook says it opens.
func (g *ModuleGate) PortsOf(id string) []nftconf.HostService {
	if g == nil || !g.Enabled(id) {
		return nil
	}
	g.mu.RLock()
	h := g.hooks[id]
	g.mu.RUnlock()
	if h.Ports == nil {
		return nil
	}
	return h.Ports()
}

// QuietAll is what the enabled modules' Quiet hooks say, in module order.
func (g *ModuleGate) QuietAll() []nftconf.HostQuiet {
	if g == nil {
		return nil
	}
	g.mu.RLock()
	var ids []string
	for id, h := range g.hooks {
		if h.Quiet != nil {
			ids = append(ids, id)
		}
	}
	g.mu.RUnlock()
	sort.Strings(ids)
	var out []nftconf.HostQuiet
	for _, id := range ids {
		if !g.Enabled(id) {
			continue
		}
		g.mu.RLock()
		h := g.hooks[id]
		g.mu.RUnlock()
		out = append(out, h.Quiet()...)
	}
	return out
}

// PortModules is the modules with a Ports hook.
func (g *ModuleGate) PortModules() []string {
	if g == nil {
		return nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	var out []string
	for id, h := range g.hooks {
		if h.Ports != nil {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (g *ModuleGate) tellChanged(ctx context.Context, what, by string) {
	g.mu.RLock()
	fns := append([]func(context.Context, string, string){}, g.changed...)
	g.mu.RUnlock()
	for _, fn := range fns {
		fn(ctx, what, by)
	}
}

// NewModuleGate reads the state file.
//
// A state file that cannot be read is logged and treated as absent --
// everything on -- rather than stopping the broker. The master makes the
// same choice from the same function, so the two agree about what runs,
// and a panel that will not start is not one anybody can fix this from.
func NewModuleGate(cfg ModulesConfig) *ModuleGate {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.DpkgStatus == "" {
		cfg.DpkgStatus = "/var/lib/dpkg/status"
	}
	if cfg.AppUnitDir == "" {
		cfg.AppUnitDir = "/etc/systemd/system"
	}
	g := &ModuleGate{
		cfg:      cfg,
		known:    map[string]ModuleInfo{},
		hooks:    map[string]ModuleHooks{},
		off:      map[string]bool{},
		inflight: map[string]int{},
	}
	for _, m := range cfg.Modules {
		g.known[m.ID] = m
	}
	/* Made now, before the sandbox is applied: Landlock skips a path
	 * that does not exist when the ruleset is built, so a directory first
	 * created by the first disable would be outside it and the write
	 * refused. */
	if cfg.StatePath != "" {
		if err := os.MkdirAll(filepath.Dir(cfg.StatePath), 0o750); err != nil {
			cfg.Logger.Printf("WARNING: module state directory: %v", err)
		}
	}
	f, err := modstate.Load(cfg.StatePath)
	if err != nil {
		cfg.Logger.Printf("WARNING: the module state could not be read, so every "+
			"module is treated as enabled: %v", err)
	}
	g.file = f
	for _, m := range cfg.Modules {
		if on, why := modstate.Resolve(m.ID, m.Base, m.ForcedOff, m.DefaultOff, f); !on {
			cfg.Logger.Printf("module %s is disabled (%s)", m.ID, why)
		}
	}
	return g
}

/* SeedOnce records a state for modules the state file has never
 * mentioned, if the first of them is not mentioned (1.96.0).
 *
 * A module the file does not mention is on, so an upgrade changes nothing
 * -- until a module becomes optional that a machine should not have on.
 * Router and Firewall are those (decision 1): on where the machine
 * routes today, off where it does not. Recorded once, with who did it, and
 * never again: after that the file says what the person chose. */
func (g *ModuleGate) SeedOnce(ids []string, on bool, by string) {
	if len(ids) == 0 {
		return
	}
	g.op.Lock()
	defer g.op.Unlock()
	g.mu.RLock()
	_, mentioned := g.file.Modules[ids[0]]
	g.mu.RUnlock()
	if mentioned {
		return
	}
	var todo []string
	for _, id := range ids {
		g.mu.RLock()
		_, m := g.file.Modules[id]
		g.mu.RUnlock()
		if _, known := g.known[id]; known && !m {
			todo = append(todo, id)
		}
	}
	if len(todo) == 0 {
		return
	}
	if err := g.record(todo, on, by); err != nil {
		g.cfg.Logger.Printf("WARNING: could not record the modules' first state: %v", err)
		return
	}
	g.cfg.Logger.Printf("modules %s recorded as %s (%s)", strings.Join(todo, ", "),
		map[bool]string{true: "enabled", false: "disabled"}[on], by)
}

/* Restore records a group (and its parts) as on or off without running
 * anything (1.96.0): a change to it was undone, and the machine is already
 * as it was. Switching Router on again also records what it requires as
 * on, since it was on before. */
func (g *ModuleGate) Restore(id string, on bool, by string) {
	g.op.Lock()
	defer g.op.Unlock()
	ids := append([]string{id}, g.partsOf(id)...)
	if on {
		ids = append(ids, g.known[id].Requires...)
	}
	if err := g.record(ids, on, by); err != nil {
		g.cfg.Logger.Printf("WARNING: could not record %s as %s: %v", id,
			map[bool]string{true: "on", false: "off"}[on], err)
	}
}

/* AlignParts records every part as its group is (review M8, 1.96.0).
 * DNS and DHCP were rows of their own before 1.96.0, and one switched off
 * then stayed off under a Router recorded on -- where nothing could switch
 * it on again, since a part cannot be switched on its own. At start, after
 * SeedOnce, so the master (which reads the parts' own entries) runs what
 * the gate allows. */
func (g *ModuleGate) AlignParts(by string) {
	g.op.Lock()
	defer g.op.Unlock()
	for id, m := range g.known {
		if m.PartOf == "" {
			continue
		}
		g.mu.RLock()
		groupOn := g.enabledLocked(m.PartOf)
		own, _ := modstate.Resolve(id, m.Base, m.ForcedOff, m.DefaultOff, g.file)
		g.mu.RUnlock()
		if own == groupOn {
			continue
		}
		if err := g.record([]string{id}, groupOn, by); err != nil {
			g.cfg.Logger.Printf("WARNING: could not record %s as its group is: %v", id, err)
			continue
		}
		g.cfg.Logger.Printf("module %s recorded %s, as %s is", id,
			map[bool]string{true: "on", false: "off"}[groupOn], g.nameOf(m.PartOf))
	}
}

// SetHooks installs a module's hooks. Called by the module's own
// registration, which is where the knowledge of what it runs lives.
func (g *ModuleGate) SetHooks(id string, h ModuleHooks) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hooks[id] = h
}

/* Enabled answers for dispatch, and for a subject's own start-up and
 * reconcile loops.
 *
 * A module the broker was not told about is not gated: "core" and any
 * verb namespace that is not a manifest id. Gating an unknown id would
 * make a verb fail for a reason nothing on the page could explain.
 */
func (g *ModuleGate) Enabled(id string) bool {
	if g == nil {
		return true
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.enabledLocked(id)
}

/* Enter is Enabled for dispatch: on success the verb is counted as in
 * flight until done is called, so a disable can wait for it. The check
 * and the count are one step under the lock, so no verb can pass the gate
 * after a disable has marked the module off and before it counts. */
func (g *ModuleGate) Enter(id string) (bool, func()) {
	if g == nil {
		return true, func() {}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.enabledLocked(id) {
		return false, func() {}
	}
	if _, known := g.known[id]; !known {
		return true, func() {}
	}
	g.inflight[id]++
	var once sync.Once
	return true, func() {
		once.Do(func() {
			g.mu.Lock()
			g.inflight[id]--
			g.mu.Unlock()
		})
	}
}

// drain waits until none of a module's verbs is running.
func (g *ModuleGate) drain(ctx context.Context, id string) error {
	for {
		g.mu.RLock()
		n := g.inflight[id]
		g.mu.RUnlock()
		if n == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (g *ModuleGate) enabledLocked(id string) bool {
	m, ok := g.known[id]
	if !ok {
		return true
	}
	if g.off[id] {
		return false
	}
	/* A part is on only while its group is (review M8, 1.96.0): with
	 * Router forced off in panel.conf, or a state file from before, DNS
	 * and DHCP recorded on still follow it. */
	if m.PartOf != "" && !g.enabledLocked(m.PartOf) {
		return false
	}
	on, _ := modstate.Resolve(id, m.Base, m.ForcedOff, m.DefaultOff, g.file)
	return on
}

// ModuleState is one row of core.modules.state.
type ModuleState struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Enabled   bool           `json:"enabled"`
	Why       modstate.Why   `json:"why"`
	Base      bool           `json:"base"`
	ForcedOff bool           `json:"forced_off"`
	Packages  []PackageState `json:"packages"`
	Changed   time.Time      `json:"changed,omitzero"`
	By        string         `json:"by,omitempty"`
	// Effect is what disabling would do right now; see ModuleHooks.
	Effect string `json:"effect,omitempty"`
	// Notice is what the module asks of the page; see ModuleHooks.
	Notice map[string]any `json:"notice,omitempty"`
	/* Apps is the applications installed, for the Apps module (1.109.0):
	 * Home offers Now playing only where Jellyfin is. */
	Apps []string `json:"apps,omitempty"`
}

// PackageState is whether one declared package is installed.
type PackageState struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	/* Size is what installing it would download, in bytes, from the
	 * package lists this machine already has (1.94.0) -- the package
	 * itself, not what it depends on. Zero when not known. */
	Size int64 `json:"size,omitempty"`
}

func (g *ModuleGate) states(ctx context.Context) []ModuleState {
	installed, _ := dpkgInstalled(g.cfg.DpkgStatus)

	g.mu.RLock()
	ids := make([]string, 0, len(g.known))
	for id := range g.known {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]ModuleState, 0, len(ids))
	var effects []func(ctx context.Context) string
	var notices []func() map[string]any
	for _, id := range ids {
		m := g.known[id]
		_, why := modstate.Resolve(id, m.Base, m.ForcedOff, m.DefaultOff, g.file)
		// As dispatch decides it, parts following their group included.
		on := g.enabledLocked(id)
		st := ModuleState{
			ID: id, Name: m.Name, Enabled: on, Why: why,
			Base: m.Base, ForcedOff: m.ForcedOff,
			Packages: []PackageState{},
		}
		if e, ok := g.file.Modules[id]; ok {
			st.Changed, st.By = e.Changed, e.By
		}
		for _, p := range m.Packages {
			st.Packages = append(st.Packages, PackageState{Name: p, Installed: installed[p]})
		}
		if id == apps.Module {
			st.Apps = g.installedApps()
		}
		out = append(out, st)
		var eff func(ctx context.Context) string
		if h, ok := g.hooks[id]; ok && on && h.Effect != nil {
			eff = h.Effect
		}
		effects = append(effects, eff)
		var note func() map[string]any
		if h, ok := g.hooks[id]; ok {
			note = h.Notice
		}
		notices = append(notices, note)
	}
	g.mu.RUnlock()

	/* Outside the lock: an effect may run a tool, and so does sizeOf
	 * (apt-cache, up to 5 seconds) -- under the lock it held up every
	 * module verb behind a slow page load (review, 1.94.0). */
	if g.sizeOf != nil {
		for i := range out {
			for j := range out[i].Packages {
				if ps := &out[i].Packages[j]; !ps.Installed {
					ps.Size = g.sizeOf(ps.Name)
				}
			}
		}
	}
	for i, eff := range effects {
		if eff != nil {
			out[i].Effect = eff(ctx)
		}
		if notices[i] != nil {
			out[i].Notice = notices[i]()
		}
	}
	return out
}

// installedApps is the ids of the applications set up, in the catalogue's order.
func (g *ModuleGate) installedApps() []string {
	var out []string
	for _, a := range apps.All() {
		if _, set := g.AppInstalled(a); set {
			out = append(out, a.ID)
		}
	}
	return out
}

/* AppInstalled is what the unit of one of the panel's applications says of
 * itself, and whether there is one the panel wrote: the application is set
 * up when there is (1.108.0). */
func (g *ModuleGate) AppInstalled(a apps.App) (apps.Installed, bool) {
	b, err := os.ReadFile(filepath.Join(g.cfg.AppUnitDir, a.Unit()))
	if err != nil {
		return apps.Installed{}, false
	}
	return apps.ReadUnit(string(b))
}

var moduleIDRE = regexp.MustCompile(`^[a-z][a-z0-9_]{1,15}$`)

// ifaceNameRE is a Linux interface name: at most 15 characters.
var ifaceNameRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,14}$`)

type moduleSetArgs struct {
	ID      string `json:"id"`
	Enabled *bool  `json:"enabled"`
	// LAN is what Router's LAN port becomes when it is switched off.
	LAN string `json:"lan,omitempty"`
	// LanIface and LanAddr: the LAN chosen when Router is switched on.
	LanIface string `json:"lan_iface,omitempty"`
	LanAddr  string `json:"lan_addr,omitempty"`
}

func parseModuleSet(args json.RawMessage) (moduleSetArgs, error) {
	var a moduleSetArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return a, proto.Errorf(proto.CodeBadArgs, "args must be an object")
	}
	if !moduleIDRE.MatchString(a.ID) {
		return a, proto.Errorf(proto.CodeBadArgs, "id is not a module id")
	}
	if a.Enabled == nil {
		return a, proto.Errorf(proto.CodeBadArgs, "enabled is required")
	}
	switch a.LAN {
	case "", "keep", "dhcp":
	default:
		return a, proto.Errorf(proto.CodeBadArgs, "lan is keep or dhcp")
	}
	if a.LanIface != "" && !ifaceNameRE.MatchString(a.LanIface) {
		return a, proto.Errorf(proto.CodeBadArgs, "lan_iface is not an interface name")
	}
	if a.LanAddr != "" {
		if ip := net.ParseIP(a.LanAddr); ip == nil || ip.To4() == nil || strings.Contains(a.LanAddr, ":") {
			return a, proto.Errorf(proto.CodeBadArgs, "lan_addr is not an IPv4 address")
		}
	}
	if (a.LanIface != "" || a.LanAddr != "") && !*a.Enabled {
		return a, proto.Errorf(proto.CodeBadArgs, "lan_iface and lan_addr are for switching Router on")
	}
	return a, nil
}

// set does the work of core.modules.set.
func (g *ModuleGate) set(ctx context.Context, actor proto.Actor, id string, enable bool) map[string]any {
	return g.setWith(ctx, actor, id, enable, SetOptions{})
}

// setWith is set with what the person chose; see SetOptions.
func (g *ModuleGate) setWith(ctx context.Context, actor proto.Actor, id string, enable bool, opts SetOptions) map[string]any {
	g.op.Lock()
	defer g.op.Unlock()
	ctx = context.WithValue(ctx, setOptionsKey{}, opts)
	ctx = context.WithValue(ctx, actorKey{}, actor.User)

	m, ok := g.known[id]
	if !ok {
		return declined("there is no module named %s on this device", id)
	}
	if m.PartOf != "" {
		/* A part follows its group (decision 13): DNS on with Router off
		 * is a resolver answering for a network nothing routes. */
		group := g.nameOf(m.PartOf)
		return declined("%s is part of %s; switch %s on or off instead", g.nameOf(id), group, group)
	}
	return g.setLocked(ctx, actor, id, enable)
}

// nameOf is a module's name, or its id.
func (g *ModuleGate) nameOf(id string) string {
	if m, ok := g.known[id]; ok && m.Name != "" {
		return m.Name
	}
	return id
}

// partsOf is a group's parts, sorted; nil for anything else.
func (g *ModuleGate) partsOf(id string) []string {
	var out []string
	for pid, p := range g.known {
		if p.PartOf == id {
			out = append(out, pid)
		}
	}
	sort.Strings(out)
	return out
}

// setLocked does the work, with g.op held.
func (g *ModuleGate) setLocked(ctx context.Context, actor proto.Actor, id string, enable bool) map[string]any {
	m := g.known[id]
	name := g.nameOf(id)
	if !enable && m.Base {
		return declined("%s is part of the base system and cannot be disabled", name)
	}
	if enable && m.ForcedOff {
		return declined("%s is turned off by modules_disabled in panel.conf, "+
			"which wins over this page; it can be enabled here once it is "+
			"removed from that line", name)
	}
	if g.Enabled(id) == enable {
		return map[string]any{"ok": true, "enabled": enable, "changed": false}
	}
	// The module and, for a group, its parts: switched in one save.
	ids := append([]string{id}, g.partsOf(id)...)

	g.mu.RLock()
	hooks := g.hooks[id]
	g.mu.RUnlock()

	if enable {
		/* Refused rather than half-done. The daemon would start, the page
		 * would load, and every action on it would fail on a missing
		 * binary -- a module that is on and does not work. Installing is
		 * the install job's (design/appliances.md, step 2). */
		installed, err := dpkgInstalled(g.cfg.DpkgStatus)
		if err != nil && len(m.Packages) > 0 {
			return declined("could not tell whether %s is installed: %v",
				strings.Join(m.Packages, ", "), err)
		}
		var missing []string
		for _, p := range m.Packages {
			if !installed[p] {
				missing = append(missing, p)
			}
		}
		if len(missing) > 0 {
			return declined("%s needs %s, which %s not installed on this device",
				name, strings.Join(missing, ", "), map[bool]string{true: "is", false: "are"}[len(missing) == 1])
		}
		/* What it requires goes on first (decision 4: enabling Router
		 * enables Firewall), so it never runs without it. */
		for _, r := range m.Requires {
			rm, known := g.known[r]
			if !known || g.Enabled(r) {
				continue
			}
			/* Not a part, and no cycle (review L4): Discover refuses both,
			 * and this refuses them again rather than recurse for ever in
			 * the root process. */
			if rm.PartOf != "" || requiresReaches(g.known, r, id, 0) {
				return declined("%s needs %s, which cannot be switched on from here", name, g.nameOf(r))
			}
			res := g.setLocked(ctx, actor, r, true)
			if ok, _ := res["ok"].(bool); !ok {
				p, _ := res["problem"].(string)
				return declined("%s needs %s, which could not be enabled: %s", name, g.nameOf(r), p)
			}
		}
		if hooks.EnableFirst != nil {
			if err := hooks.EnableFirst(ctx, actor); err != nil {
				return declined("%s", err.Error())
			}
		}
		if err := g.record(ids, true, actor.User); err != nil {
			if hooks.UndoEnableFirst != nil {
				hooks.UndoEnableFirst(ctx)
			}
			return declined("could not record the change: %v", err)
		}
		g.cfg.Logger.Printf("module %s enabled by %s", id, actor.User)
		out := map[string]any{"ok": true, "enabled": true, "changed": true}
		if hooks.Enable != nil {
			if problem := hooks.Enable(ctx); problem != "" {
				g.cfg.Logger.Printf("module %s: enabled, but %s", id, problem)
				out["problem"] = problem
			}
		}
		g.tellChanged(ctx, g.nameOf(id)+" switched on", actor.User)
		return out
	}

	/* Not while something that requires it is on (decision 4): the page
	 * says which, and what to switch off first. */
	var needs []string
	for oid, o := range g.known {
		for _, r := range o.Requires {
			if r == id && g.Enabled(oid) {
				needs = append(needs, g.nameOf(oid))
			}
		}
	}
	if len(needs) > 0 {
		sort.Strings(needs)
		return declined("%s is needed by %s; switch %s off first", name,
			strings.Join(needs, " and "), strings.Join(needs, " and "))
	}

	/* Its verbs are refused from here on (ModuleGate.off), and the ones
	 * already running are waited for, BEFORE the module is looked at: a
	 * tunnel commit that passed the gate a moment earlier would otherwise
	 * arm its rollback timer after CheckDisable found nothing pending, and
	 * the timer would bring the tunnel back up under a disabled module.
	 * A group's parts likewise. */
	g.mu.Lock()
	for _, x := range ids {
		g.off[x] = true
	}
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		for _, x := range ids {
			delete(g.off, x)
		}
		g.mu.Unlock()
	}()
	for _, x := range ids {
		if err := g.drain(ctx, x); err != nil {
			return declined("%s is busy with another change; try again when it finishes", name)
		}
	}
	if hooks.CheckDisable != nil {
		if problem := hooks.CheckDisable(ctx, actor); problem != "" {
			return declined("%s", problem)
		}
	}
	if hooks.Disable != nil {
		if err := hooks.Disable(ctx); err != nil {
			return declined("%s was left enabled, because stopping it failed: %v", name, err)
		}
	}
	if err := g.record(ids, false, actor.User); err != nil {
		/* The hook has already run, so the machine is off and the file
		 * says on. Put it back rather than leave the two disagreeing. */
		if hooks.Enable != nil {
			hooks.Enable(ctx)
		}
		return declined("could not record the change, so %s was put back: %v", name, err)
	}
	g.cfg.Logger.Printf("module %s disabled by %s", id, actor.User)
	/* A hidden module goes off with the last module that needs it
	 * (1.112.0, decision 80): switching Apps off switches Containers off,
	 * which stops nothing. Best effort -- the change asked for is done --
	 * and refused, as any disable is, while something else needs it. */
	for _, r := range m.Requires {
		if !g.known[r].Hidden || !g.Enabled(r) {
			continue
		}
		if res := g.setLocked(ctx, actor, r, false); res["ok"] != true {
			g.cfg.Logger.Printf("module %s: left on after %s went off: %v", r, id, res["problem"])
		}
	}
	g.tellChanged(ctx, g.nameOf(id)+" switched off", actor.User)
	return map[string]any{"ok": true, "enabled": false, "changed": true}
}

func (g *ModuleGate) record(ids []string, on bool, by string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	next := modstate.File{Version: modstate.Version, Modules: map[string]modstate.Entry{}}
	for k, v := range g.file.Modules {
		next.Modules[k] = v
	}
	now := time.Now().UTC()
	for _, id := range ids {
		next.Modules[id] = modstate.Entry{Enabled: on, Changed: now, By: by}
	}
	if err := modstate.Save(g.cfg.StatePath, next); err != nil {
		return err
	}
	g.file = next
	return nil
}

func declined(format string, a ...any) map[string]any {
	return map[string]any{"ok": false, "problem": fmt.Sprintf(format, a...)}
}

/* dpkgInstalled reads which packages dpkg has installed.
 *
 * `Status: install ok installed` and nothing else counts: a package that
 * was removed with its configuration kept reads `deinstall ok
 * config-files`, and that is a package that is not there.
 */
/* Rerun runs a module's switching-on again, for one that is on: what it
 * needed has been installed since (1.116.1). What it says, or "". */
func (g *ModuleGate) Rerun(ctx context.Context, id string) string {
	if g == nil || !g.Enabled(id) {
		return ""
	}
	g.mu.RLock()
	h, ok := g.hooks[id]
	g.mu.RUnlock()
	if !ok || h.Enable == nil {
		return ""
	}
	return h.Enable(ctx)
}

/* Missing are the packages a module needs that are not installed: an
 * upgrade can give a module that is on packages it did not have -- NAS's
 * Samba at 1.116.0 -- which nothing installed (1.116.1). */
func (g *ModuleGate) Missing(id string) []string {
	if g == nil {
		return nil
	}
	g.mu.RLock()
	info, ok := g.known[id]
	g.mu.RUnlock()
	if !ok {
		return nil
	}
	installed, err := dpkgInstalled(g.cfg.DpkgStatus)
	if err != nil {
		return nil
	}
	return missingOf(info.Packages, installed)
}

func dpkgInstalled(path string) (map[string]bool, error) {
	out := map[string]bool{}
	f, err := os.Open(path)
	if err != nil {
		return out, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	pkg, ok := "", false
	flush := func() {
		if pkg != "" && ok {
			out[pkg] = true
		}
		pkg, ok = "", false
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "Package: "):
			pkg = strings.TrimSpace(strings.TrimPrefix(line, "Package: "))
		case strings.HasPrefix(line, "Status: "):
			ok = strings.TrimSpace(strings.TrimPrefix(line, "Status: ")) == "install ok installed"
		}
	}
	flush()
	return out, sc.Err()
}

// RegisterModuleVerbs installs core.modules.state and core.modules.set.
func RegisterModuleVerbs(reg *Registry, g *ModuleGate) {
	needsRead := []UnveilPath{{Path: g.cfg.DpkgStatus, Perms: "r"}}
	needsWrite := append([]UnveilPath{{Path: filepath.Dir(g.cfg.StatePath), Perms: "rwc"}}, needsRead...)

	reg.Add(&Verb{
		Name:    "core.modules.state",
		Module:  "core",
		Summary: "Which modules are enabled, why, and whether their packages are installed.",
		// Asked on every navigation and every thirty seconds; see
		// Verb.HighVolume. Failures are still recorded in full.
		HighVolume: true,
		Needs:      needsRead,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"modules": g.states(ctx)}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "core.modules.set",
		Module:  "core",
		Summary: "Enable or disable a module: start or stop it, and what it runs.",
		Mutates: true,
		/* The web tier only. A core verb is otherwise open to every
		 * module daemon, and a compromised one must not be able to switch
		 * the others off -- or on -- around the panel.admin check. */
		CoreOnly: true,
		Needs:    needsWrite,
		Validate: func(args json.RawMessage) error {
			_, err := parseModuleSet(args)
			return err
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parseModuleSet(req.Args)
			if err != nil {
				return nil, err
			}
			if g.busy != nil {
				if what := g.busy(a.ID); what != "" {
					return declined("%s; wait for it to finish", what), nil
				}
			}
			/* A LAN port is chosen only by switching Router on (review,
			 * 1.97.0): not dropped without a word when it is on already. */
			if a.LanIface != "" || a.LanAddr != "" {
				if a.ID != "router" {
					return declined("a LAN port is chosen when Router is switched on"), nil
				}
				if g.Enabled(a.ID) {
					return declined("Router is on already; switch it off first to choose another LAN port"), nil
				}
			}
			return g.setWith(ctx, req.Actor, a.ID, *a.Enabled, SetOptions{LAN: a.LAN, LanIface: a.LanIface, LanAddr: a.LanAddr}), nil
		},
		Detail: func(args json.RawMessage) string {
			a, err := parseModuleSet(args)
			if err != nil {
				return ""
			}
			if *a.Enabled {
				return "enabled module " + a.ID
			}
			return "disabled module " + a.ID
		},
	})
}

// requiresReaches says whether from's requirements lead back to target.
func requiresReaches(known map[string]ModuleInfo, from, target string, depth int) bool {
	if depth > len(known) {
		return true
	}
	for _, r := range known[from].Requires {
		if r == target || requiresReaches(known, r, target, depth+1) {
			return true
		}
	}
	return false
}
