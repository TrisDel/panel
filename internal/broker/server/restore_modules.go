package server

import (
	"context"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"panel/internal/backup"
	"panel/internal/broker/proto"
)

/* Switching the modules a restore restores (1.146.0, decision 225).
 *
 * A restore writes files and asks for a restart; the modules are switched
 * after it, here, from the plan the restore left beside its snapshot. Each
 * the way the Modules page switches it: through the gate, with its hooks,
 * and through the install job when it lacks packages -- installed now,
 * before anybody keeps the restore, so they can see the modules work
 * before deciding (the operator's answer).
 *
 * Router is switched on the backup's LAN port, at the address the
 * backup's DHCP range is in; off, its LAN port keeps its address. Its
 * firewall change does not wait on a window of its own: the restore's Keep
 * or undo decides for all of it (KeepSwitch).
 *
 * An undo -- from the page, from `panelctl restore revert`, or the second
 * boot -- marks the plan, and this switches every module back to how it
 * was before the restore. Packages installed for it stay; the Modules page
 * removes them.
 */

// RestoreModules switches the modules of a restore.
type RestoreModules struct {
	gate   *ModuleGate
	rc     backup.RestoreConfig
	logger *log.Logger

	mu   sync.Mutex // one pass at a time
	inst *Installer
	kick chan struct{}
	// Wait is between looks while a job runs (a test's to shorten).
	Wait time.Duration
}

// NewRestoreModules makes it; SetInstaller gives it the install job.
func NewRestoreModules(gate *ModuleGate, restoreDir string, logger *log.Logger) *RestoreModules {
	if logger == nil {
		logger = log.Default()
	}
	return &RestoreModules{gate: gate, rc: backup.RestoreConfig{WorkDir: restoreDir},
		logger: logger, kick: make(chan struct{}, 1), Wait: time.Second}
}

// SetInstaller is the installer, made after the backup verbs.
func (m *RestoreModules) SetInstaller(in *Installer) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.inst = in
	m.mu.Unlock()
}

// Kick asks for a pass now: an undo while the broker runs.
func (m *RestoreModules) Kick() {
	if m == nil {
		return
	}
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

/* Run makes a pass after `first` -- the rest of the broker is up by then
 * -- and again whenever kicked, until ctx ends. */
func (m *RestoreModules) Run(ctx context.Context, first time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(first):
	}
	for {
		m.Pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-m.kick:
		}
	}
}

/* Pass does what the plan says is owed: switching to the backup's
 * choices, or back to the machine's. */
func (m *RestoreModules) Pass(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for {
		p, err := backup.LoadModulePlan(m.rc)
		if err != nil {
			m.logger.Printf("WARNING: restore: %v", err)
			return
		}
		if p == nil {
			return
		}
		switch p.State {
		case backup.PlanApply, backup.PlanApplying:
			p.State = backup.PlanApplying
			if !m.save(p) {
				return
			}
			undone := m.switchTo(ctx, p, p.Want, "the restore", SetOptions{
				LanIface: p.LanIface, LanAddr: p.LanAddr, LAN: "keep", Restore: true})
			if undone || ctx.Err() != nil {
				continue // an undo came in meanwhile: look again
			}
			p.State = backup.PlanApplied
			m.save(p)
			m.logger.Printf("restore: the modules are as the backup has them%s", problemsOf(p))
			return
		case backup.PlanUndo:
			p.Problems = nil
			m.switchTo(ctx, p, p.Before, "undoing the restore", SetOptions{LAN: "keep", Restore: true})
			if ctx.Err() != nil {
				return
			}
			p.State = backup.PlanUndone
			m.save(p)
			m.logger.Printf("restore undone: the modules are as they were before it%s", problemsOf(p))
			return
		default:
			return
		}
	}
}

func (m *RestoreModules) save(p *backup.ModulePlan) bool {
	if err := backup.SaveModulePlan(m.rc, p); err != nil {
		m.logger.Printf("WARNING: restore: could not record where switching the modules is: %v", err)
		return false
	}
	return true
}

func problemsOf(p *backup.ModulePlan) string {
	if len(p.Problems) == 0 {
		return ""
	}
	var out []string
	for _, id := range sortedIDs(p.Problems) {
		out = append(out, id+": "+p.Problems[id])
	}
	return "; " + strings.Join(out, "; ")
}

func sortedIDs[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

/* switchTo switches every module whose choice differs from `want`: off
 * first, so a module that requires another goes before it; then on, each
 * with what it requires. It reports whether an undo arrived while it was
 * applying, which stops it. */
func (m *RestoreModules) switchTo(ctx context.Context, p *backup.ModulePlan, want map[string]bool,
	by string, opts SetOptions) (undone bool) {
	actor := proto.Actor{User: by}
	applying := p.State == backup.PlanApplying
	stop := func() bool {
		if !applying {
			return false
		}
		q, _ := backup.LoadModulePlan(m.rc)
		return q != nil && q.State != backup.PlanApplying
	}
	/* What a module said, as the restore card shows it beside the
	 * module's name: "not switched: ..." or "on, but ...". */
	note := func(id, what string) {
		if p.Problems == nil {
			p.Problems = map[string]string{}
		}
		p.Problems[id] = what
		m.logger.Printf("restore: %s: %s", id, what)
	}
	problem := func(id, why string) { note(id, "not switched: "+why) }

	var offs, ons []string
	for _, id := range sortedIDs(want) {
		info, known := m.gate.known[id]
		if !known || info.Base || info.PartOf != "" || info.Hidden {
			continue
		}
		if now := m.gate.Enabled(id); now == want[id] {
			continue
		} else if want[id] {
			if !info.ForcedOff {
				ons = append(ons, id)
			}
		} else {
			offs = append(offs, id)
		}
	}

	/* Off: what is still needed by another is tried again after the
	 * others, a few rounds, rather than ordered by hand. */
	for round := 0; len(offs) > 0 && round <= len(offs); round++ {
		var later []string
		for _, id := range offs {
			if stop() {
				return true
			}
			if !m.gate.Enabled(id) {
				continue // went off with what needed it
			}
			res := m.gate.setWith(ctx, actor, id, false, opts)
			if ok, _ := res["ok"].(bool); ok {
				m.keep(ctx, id)
				delete(p.Problems, id)
				continue
			}
			why, _ := res["problem"].(string)
			if strings.Contains(why, " is needed by ") && round < len(offs) {
				later = append(later, id)
				continue
			}
			problem(id, why)
		}
		offs = later
	}

	for _, id := range ons {
		if stop() {
			return true
		}
		if m.gate.Enabled(id) {
			continue // came on with what needed it
		}
		if len(m.missingFor(id)) > 0 {
			if why := m.install(ctx, id, actor, opts); why != "" {
				problem(id, why)
			}
			continue
		}
		res := m.gate.setWith(ctx, actor, id, true, opts)
		if ok, _ := res["ok"].(bool); !ok {
			why, _ := res["problem"].(string)
			problem(id, why)
			continue
		}
		m.keep(ctx, id)
		if why, _ := res["problem"].(string); why != "" {
			// On, and saying what is wrong: its page says it too.
			note(id, "on, but "+why)
		}
	}
	return false
}

// keep keeps what a module's switch waits on; see ModuleHooks.KeepSwitch.
func (m *RestoreModules) keep(ctx context.Context, id string) {
	m.gate.mu.RLock()
	h := m.gate.hooks[id]
	m.gate.mu.RUnlock()
	if h.KeepSwitch == nil {
		return
	}
	if err := h.KeepSwitch(ctx); err != nil {
		m.logger.Printf("WARNING: restore: %s was switched, and what it waits on could not be kept: %v", id, err)
	}
}

// missingFor is what switching a module on would install.
func (m *RestoreModules) missingFor(id string) []string {
	var out []string
	for _, r := range append(m.gate.requiresAll(id), id) {
		out = append(out, m.gate.Missing(r)...)
	}
	return out
}

/* install runs the install job for a module and waits for it; the job
 * switches it on at its end. One job at a time, as always: another
 * running is waited for. */
func (m *RestoreModules) install(ctx context.Context, id string, actor proto.Actor, opts SetOptions) string {
	if m.inst == nil {
		return "its packages (" + strings.Join(m.missingFor(id), ", ") + ") cannot be installed from here"
	}
	for m.inst.running() {
		if !m.sleep(ctx) {
			return "the panel stopped"
		}
	}
	job, why := m.inst.InstallWith(id, "internet", actor, opts)
	if why != "" {
		return why
	}
	m.logger.Printf("restore: installing %s for %s", strings.Join(m.missingFor(id), ", "), id)
	for m.inst.running() {
		if !m.sleep(ctx) {
			return "the panel stopped"
		}
	}
	if cur := m.inst.Current(); cur != nil && cur.ID == job.ID && cur.State == "failed" {
		return cur.Problem + " (the Modules page has the steps, and Retry)"
	}
	m.keep(ctx, id)
	return ""
}

func (m *RestoreModules) sleep(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(m.Wait):
		return true
	}
}

/* Choices are the modules a person can switch, and whether each is on:
 * what a backup records (decision 225). Not the base modules, the parts
 * that follow their group, or the hidden ones that follow what needs
 * them. */
func (g *ModuleGate) Choices() map[string]bool {
	if g == nil {
		return nil
	}
	out := map[string]bool{}
	for id, info := range g.known {
		if info.Base || info.PartOf != "" || info.Hidden {
			continue
		}
		out[id] = g.Enabled(id)
	}
	return out
}

// RestoreView is the switchable modules as this machine has them, for the
// restore preview.
func (g *ModuleGate) RestoreView() []backup.ModuleNow {
	if g == nil {
		return nil
	}
	var out []backup.ModuleNow
	for _, id := range sortedIDs(g.Choices()) {
		info := g.known[id]
		now := backup.ModuleNow{ID: id, Name: g.nameOf(id), On: g.Enabled(id), ForcedOff: info.ForcedOff}
		for _, r := range append(g.requiresAll(id), id) {
			for _, pkg := range g.Missing(r) {
				if !contains(now.Missing, pkg) {
					now.Missing = append(now.Missing, pkg)
				}
			}
		}
		out = append(out, now)
	}
	return out
}

// requiresAll is what a module requires, and what that requires.
func (g *ModuleGate) requiresAll(id string) []string {
	var out []string
	seen := map[string]bool{id: true}
	var walk func(string, int)
	walk = func(x string, depth int) {
		if depth > 8 {
			return
		}
		for _, r := range g.known[x].Requires {
			if seen[r] {
				continue
			}
			seen[r] = true
			walk(r, depth+1)
			out = append(out, r)
		}
	}
	walk(id, 0)
	return out
}

// RestoreModulesState is the plan, for core.backup.restore.state.
func (m *RestoreModules) State() map[string]any {
	if m == nil {
		return nil
	}
	p, err := backup.LoadModulePlan(m.rc)
	if err != nil {
		return map[string]any{"problem": err.Error()}
	}
	if p == nil {
		return nil
	}
	var on, off []string
	target, from := p.Want, p.Before
	if p.State == backup.PlanUndo || p.State == backup.PlanUndone {
		target, from = p.Before, p.Want
	}
	for _, id := range sortedIDs(target) {
		if target[id] == from[id] {
			continue
		}
		if target[id] {
			on = append(on, m.gate.nameOf(id))
		} else {
			off = append(off, m.gate.nameOf(id))
		}
	}
	problems := map[string]string{}
	for id, why := range p.Problems {
		problems[m.gate.nameOf(id)] = why
	}
	return map[string]any{"state": p.State, "on": on, "off": off, "problems": problems}
}
