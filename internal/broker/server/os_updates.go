package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/installer"
)

/* Debian's updates (1.129.0; design/appliances.md, decisions 167 and 168).
 *
 * The operator's answers of 4 October: installed automatically, "but I
 * want an option to turn it off"; and when one needs a restart, the panel
 * asks and he restarts -- never by itself.
 *
 *   - Each night, in this machine's own slot (between 02:00 and 05:00 by
 *     the clock, from its name, so two panels do not update in the same
 *     minute), the installer's OS job: Debian's lists read, what the
 *     machine's sources offer for its packages installed, old kernels
 *     removed. As a job, so never beside a module's install.
 *   - Not while a panel update waits to be confirmed, and not when the
 *     slot has passed by more than two hours (a machine that was off):
 *     the next night instead. "Install now" is there for the rest.
 *   - Whether a restart is needed is looked at when the broker starts
 *     (so a restart clears it), after each run, and every six hours.
 *   - On Activity when something was installed, or it failed; a night
 *     with nothing to install is not a line. In the broker's audit trail
 *     every run.
 *
 * Kept in the installer's state directory, os-updates.json. */

const osUpdatesFile = "os-updates.json"

// osAction is an OS job's action; doneWord says it.
const osAction = "os"

// OSUpdatesConfig is what the nightly updates need.
type OSUpdatesConfig struct {
	Installer *Installer
	Auditor   *Auditor
	Logger    *log.Logger
	Now       func() time.Time
	// Hostname picks this machine's slot.
	Hostname string
	// Pending says a panel update waits to be confirmed.
	Pending func() bool
	// Every is how often it looks (a minute); CheckEvery how often whether
	// a restart is needed is looked at again (six hours).
	Every, CheckEvery time.Duration
}

// OSUpdates is the nightly updates and what they found.
type OSUpdates struct {
	cfg OSUpdatesConfig
	mu  sync.Mutex
	/* looked is whether this process has looked at the restart yet
	 * (1.129.1). Until then it looks at every tick, whatever the record
	 * says: the record can be from before the machine restarted -- the
	 * operator's, the morning after the first night, said "restart
	 * needed" for six hours after the restart that had done it. */
	looked   atomic.Bool
	saidFail atomic.Bool
}

// osRun is one run: when, by whom, what it installed or why it failed.
type osRun struct {
	At        time.Time             `json:"at"`
	By        string                `json:"by"`
	OK        bool                  `json:"ok"`
	Problem   string                `json:"problem,omitempty"`
	Summary   string                `json:"summary,omitempty"`
	Installed []installer.OSPackage `json:"installed,omitempty"`
	Removed   []installer.OSPackage `json:"removed,omitempty"`
}

type osState struct {
	/* Off is the person's switch, the other way round: absent, it is on
	 * (decision 167). */
	Off bool `json:"off,omitempty"`
	// Tried is when the last nightly run started, so a night runs once.
	Tried     time.Time           `json:"tried,omitempty"`
	Last      *osRun              `json:"last,omitempty"`
	Restart   installer.OSRestart `json:"restart"`
	CheckedAt time.Time           `json:"checked_at,omitempty"`
}

// NewOSUpdates makes it; Run starts the nightly look.
func NewOSUpdates(cfg OSUpdatesConfig) *OSUpdates {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Every == 0 {
		cfg.Every = time.Minute
	}
	if cfg.CheckEvery == 0 {
		cfg.CheckEvery = 6 * time.Hour
	}
	if cfg.Hostname == "" {
		cfg.Hostname, _ = os.Hostname()
	}
	return &OSUpdates{cfg: cfg}
}

func (o *OSUpdates) path() string { return filepath.Join(o.cfg.Installer.cfg.StateDir, osUpdatesFile) }

func (o *OSUpdates) load() osState {
	var st osState
	if b, err := os.ReadFile(o.path()); err == nil {
		json.Unmarshal(b, &st)
	}
	return st
}

func (o *OSUpdates) save(st osState) {
	b, _ := json.MarshalIndent(st, "", "  ")
	if err := installFile(o.path(), b, 0o640); err != nil {
		o.cfg.Logger.Printf("debian updates: could not record: %v", err)
	}
}

func (o *OSUpdates) update(f func(*osState)) osState {
	o.mu.Lock()
	defer o.mu.Unlock()
	st := o.load()
	f(&st)
	o.save(st)
	return st
}

/* Slot is this machine's minute of the night: 02:00 and the hostname's
 * hash in the next three hours. */
func (o *OSUpdates) Slot() time.Duration {
	h := fnv.New32a()
	h.Write([]byte(o.cfg.Hostname))
	return 2*time.Hour + time.Duration(h.Sum32()%180)*time.Minute
}

// window is how long after its slot a night's run may still start.
const osWindow = 2 * time.Hour

// slotOn is the slot on the day of t, in t's own clock.
func (o *OSUpdates) slotOn(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location()).Add(o.Slot())
}

// Next is when the next nightly run is due, after now.
func (o *OSUpdates) Next(now time.Time, st osState) time.Time {
	s := o.slotOn(now)
	if now.After(s.Add(osWindow)) || !st.Tried.Before(s) {
		s = o.slotOn(now.AddDate(0, 0, 1))
	}
	return s
}

// Run looks every Every until ctx ends: the restart check first.
func (o *OSUpdates) Run(ctx context.Context) {
	t := time.NewTicker(o.cfg.Every)
	defer t.Stop()
	for {
		o.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick is one look: the nightly run if it is due, and the restart check.
func (o *OSUpdates) Tick(ctx context.Context) {
	in := o.cfg.Installer
	if in == nil || in.running() {
		return
	}
	now := o.cfg.Now()
	st := o.load()
	s := o.slotOn(now)
	if !st.Off && !now.Before(s) && now.Before(s.Add(osWindow)) && st.Tried.Before(s) &&
		(o.cfg.Pending == nil || !o.cfg.Pending()) {
		if _, problem := o.install("the nightly updates", true); problem != "" {
			o.cfg.Logger.Printf("debian updates: the nightly run could not start: %s", problem)
		}
		return
	}
	if !o.looked.Load() || st.CheckedAt.IsZero() || now.Sub(st.CheckedAt) >= o.cfg.CheckEvery || now.Before(st.CheckedAt) {
		o.check(ctx)
	}
}

// check looks at whether a restart is needed, and records it.
func (o *OSUpdates) check(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, _, err := o.cfg.Installer.ops.OS(cctx, "check", nil)
	if err != nil {
		// Tried again each minute until it works (the installer starts beside the broker); said once.
		if !o.saidFail.Swap(true) {
			o.cfg.Logger.Printf("debian updates: could not look at whether a restart is needed: %v", err)
		}
		return
	}
	now := o.cfg.Now().UTC()
	o.update(func(st *osState) { st.Restart, st.CheckedAt = res.Restart, now })
	o.looked.Store(true)
}

/* install starts the job; nightly marks the night as tried before it
 * starts, so a broker restarted mid-run does not run it again. */
func (o *OSUpdates) install(by string, nightly bool) (*Job, string) {
	in := o.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	steps := []string{"Reading Debian's lists and installing the updates", "Looking at whether a restart is needed"}
	job, problem := in.startJobOf(Job{Module: "system", Name: "Debian's updates", Action: osAction, By: by}, steps, func(r runner) string {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
		defer cancel()
		r.step(0, "running", "")
		res, out, err := in.ops.OS(ctx, "install", func(line string) { r.detail(0, line) })
		run := osRun{At: o.cfg.Now().UTC(), By: by, OK: err == nil, Installed: res.Installed, Removed: res.Removed}
		if err != nil {
			run.Problem = err.Error()
			r.step(0, "failed", run.Problem)
		} else {
			run.Summary = out
			r.step(0, "done", out)
			r.step(1, "done", restartWords(res.Restart))
		}
		o.update(func(st *osState) {
			st.Last = &run
			if err == nil {
				st.Restart, st.CheckedAt = res.Restart, run.At
			}
		})
		o.report(run, res.Restart)
		if err != nil {
			return "Debian's updates could not be installed: " + run.Problem
		}
		return ""
	})
	if problem == "" && nightly {
		now := o.cfg.Now()
		o.update(func(st *osState) { st.Tried = now })
	}
	return job, problem
}

// restartWords says whether a restart is needed, and why.
func restartWords(r installer.OSRestart) string {
	var why []string
	if r.Kernel != "" {
		why = append(why, "a new kernel, "+r.Kernel)
	}
	if n := len(r.Programs); n > 0 {
		why = append(why, fmt.Sprintf("%s running an old copy of an updated library", listWords(r.Programs, 4)))
	}
	if len(why) == 0 {
		return "no restart needed"
	}
	return "a restart is needed: " + strings.Join(why, "; ")
}

// listWords is up to n names, and how many more.
func listWords(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:n], ", "), len(names)-n)
}

/* report puts a run in the broker's audit trail, always, and on Activity
 * when it installed something or failed. */
func (o *OSUpdates) report(run osRun, restart installer.OSRestart) {
	rec := AuditRecord{Module: "core", Verb: "core.os.install", Actor: run.By, Result: "ok", Detail: run.Summary}
	if !run.OK {
		rec.Result, rec.Detail = "error", run.Problem
	}
	if o.cfg.Auditor != nil {
		o.cfg.Auditor.Write(rec)
	}
	names := make([]string, len(run.Installed))
	for i, p := range run.Installed {
		names[i] = p.Name
	}
	switch {
	case !run.OK:
		settled.add(Settlement{Subject: "os", Outcome: "failed", Reason: run.Problem, Actor: run.By})
	case len(run.Installed) > 0:
		note := listWords(names, 6)
		if restart.Needed {
			note += " · a restart is needed"
		}
		settled.add(Settlement{Subject: "os", Outcome: "installed", Reason: run.Summary, Actor: run.By, Note: note})
	}
}

// State is what the Maintenance page shows.
func (o *OSUpdates) State() map[string]any {
	st := o.load()
	now := o.cfg.Now()
	slot := o.Slot()
	out := map[string]any{
		"auto":    !st.Off,
		"slot":    fmt.Sprintf("%02d:%02d", int(slot.Hours()), int(slot.Minutes())%60),
		"restart": st.Restart,
		"running": false,
	}
	if !st.Off {
		out["next"] = o.Next(now, st).UTC()
	}
	if st.Last != nil {
		out["last"] = st.Last
	}
	if !st.CheckedAt.IsZero() {
		out["checked_at"] = st.CheckedAt
	}
	if j := o.cfg.Installer.Current(); j != nil && j.State == "running" && j.Action == osAction {
		out["running"] = true
		out["job"] = j
	}
	return out
}

/* RegisterOSUpdatesVerbs adds core.os.state, core.os.set (the switch) and
 * core.os.install (now). The restart is core.system.reboot's. */
func RegisterOSUpdatesVerbs(reg *Registry, o *OSUpdates) {
	reg.Add(&Verb{
		Name: "core.os.state", Module: "core", CoreOnly: true, HighVolume: true,
		Summary:  "Debian's updates: whether they install each night, when, the last run, and whether a restart is needed.",
		Validate: osNoArgs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return o.State(), nil
		},
	})
	reg.Add(&Verb{
		Name: "core.os.set", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Switch the nightly install of Debian's updates on or off.",
		Validate: func(args json.RawMessage) error {
			_, err := osSetArgs(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			if on, _ := osSetArgs(args); on {
				return "Debian's updates install each night"
			}
			return "Debian's updates no longer install by themselves"
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			on, err := osSetArgs(req.Args)
			if err != nil {
				return nil, err
			}
			o.update(func(st *osState) { st.Off = !on })
			return o.State(), nil
		},
	})
	reg.Add(&Verb{
		Name: "core.os.install", Module: "core", CoreOnly: true, Mutates: true,
		Summary:  "Install Debian's updates now, as a job.",
		Validate: osNoArgs,
		Detail:   func(json.RawMessage) string { return "installing Debian's updates" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			job, problem := o.install(req.Actor.User, false)
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true, "job": job}, nil
		},
	})
}

// osNoArgs takes nothing.
func osNoArgs(raw json.RawMessage) error {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "{}" {
		return nil
	}
	return proto.Errorf(proto.CodeBadArgs, "takes no arguments")
}

func osSetArgs(args json.RawMessage) (bool, error) {
	var a struct {
		Auto *bool `json:"auto"`
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return false, proto.Errorf(proto.CodeBadArgs, "%v", err)
	}
	if a.Auto == nil {
		return false, proto.Errorf(proto.CodeBadArgs, "say auto: true or false")
	}
	return *a.Auto, nil
}
