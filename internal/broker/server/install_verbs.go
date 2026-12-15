package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/pkgbundle"
)

/* Installing a module's packages, and removing them (1.94.0; step 2 of
 * design/appliances.md, decided with the operator at 1.93.2).
 *
 * Enabling a module whose Debian packages are missing used to be refused
 * with "needs wireguard-tools". Now it is a JOB: the packages are installed
 * -- from the mirrors the machine uses, or from a bundle uploaded in the
 * browser -- and then the module is enabled through the gate as before.
 * One job at a time; each step is reported as it runs, and a failure says
 * which step and why, with the job left for a Retry.
 *
 * WHAT IS TRUSTED. A bundle is checked by apt, not here: it is installed
 * from a source line that trusts only the Debian archive keyring
 * (`signed-by`), so apt checks Debian's signature on InRelease, the index
 * against it, and each .deb against the index -- with apt's trust settings
 * pinned on the command line, and its own sandbox on. pkgbundle unpacks
 * the upload safely and checks it is meant for this module, machine and
 * release; after apt has accepted the index, CheckBundle requires that
 * index to be for this release and no older than the machine's own. The
 * upload itself is read only as a plain file (OpenSpool).
 *
 * WHO RUNS IT. Since 1.104.0 the job is worked out here and the installing
 * is done by the installer, panel-installd (internal/installer; decision
 * 54): the broker is confined, and a package's scripts started from it
 * would be confined with it. Ops is that installer, or, for a broker
 * started by hand, the same code in this process.
 *
 * WHAT IS HELD. While packages install, /usr/sbin/policy-rc.d answers 101
 * ("not now") to every service a package script tries to start, so nothing
 * runs that the panel has not configured -- the module's own start is what
 * starts it. The file is only written if absent, carries a marker, and is
 * removed afterwards; one left by a crash is removed at the next start.
 *
 * WHAT IS REMOVED. Only packages this panel installed -- recorded in
 * installed.json when they were, from the plan apt gave (-s) and kept in
 * planned.json until the install finishes -- and none that another module
 * lists or installed. apt is asked first what it would remove (-s); if that
 * is more than those packages, nothing at all is changed and the job says
 * what else would have gone.
 */

// InstallConfig configures the installer. Tool paths are replaced in tests.
type InstallConfig struct {
	StateDir string // /var/db/panel/modules: job.json, installed.json, planned.json
	/* WorkDir is where a bundle is unpacked and apt's lists for it kept:
	 * /var/cache/panel/modules. Readable by all along its path, because apt
	 * fetches from a file: source as its own unprivileged user (_apt) --
	 * the bundle is Debian's public packages, nothing secret. */
	WorkDir     string
	SystemLists string // /var/lib/apt/lists: how new the machine's own lists are
	Spool       string // the upload: <upgrade_dir>/spool/bundle.tar.gz
	SpoolUID    int    // who writes uploads (panel_user); 0 or less skips the owner check
	Keyring     string // /usr/share/keyrings/debian-archive-keyring.gpg
	OSRelease   string // /etc/os-release
	PolicyRcd   string // /usr/sbin/policy-rc.d
	AptGet      string
	AptCache    string
	Dpkg        string
	/* Ops does the installing (1.104.0): the installer, panel-installd,
	 * under the master; nil does it in this process (a broker started by
	 * hand, and the tests), from the fields above. */
	Ops installer.Ops
	// Apps is where applications go when Ops is nil (1.108.0).
	Apps   installer.AppConfig
	Logger *log.Logger
	Now    func() time.Time
}

func (c *InstallConfig) defaults() {
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(&c.StateDir, "/var/db/panel/modules")
	def(&c.WorkDir, "/var/cache/panel/modules")
	def(&c.SystemLists, "/var/lib/apt/lists")
	def(&c.Spool, "/var/db/panel/upgrade/spool/bundle.tar.gz")
	def(&c.Keyring, "/usr/share/keyrings/debian-archive-keyring.gpg")
	def(&c.OSRelease, "/etc/os-release")
	def(&c.PolicyRcd, "/usr/sbin/policy-rc.d")
	def(&c.AptGet, "apt-get")
	def(&c.AptCache, "apt-cache")
	def(&c.Dpkg, "dpkg")
	if c.Logger == nil {
		c.Logger = log.Default()
	}
	if c.Now == nil {
		c.Now = time.Now
	}
}

// policyMarker identifies the policy-rc.d this panel wrote.
const policyMarker = installer.PolicyMarker

// Step is one line of a job's progress.
type Step struct {
	Text   string `json:"text"`
	State  string `json:"state"` // pending, running, done, skipped, failed
	Detail string `json:"detail,omitempty"`
}

// Job is an install or a removal, as the Modules page shows it.
type Job struct {
	ID     string `json:"id"`
	Module string `json:"module"`
	/* App is the application a job is for (1.109.0): installing, updating,
	 * moving or removing one of the Apps module's, with Name its name. */
	App string `json:"app,omitempty"`
	// Disk is the disk a NAS job is for (1.115.0), by its name in the panel.
	Disk     string    `json:"disk,omitempty"`
	Name     string    `json:"name"`
	Action   string    `json:"action"` // install, remove; for an app also update, folders
	Source   string    `json:"source,omitempty"`
	State    string    `json:"state"` // running, done, failed
	Steps    []Step    `json:"steps"`
	Problem  string    `json:"problem,omitempty"`
	By       string    `json:"by,omitempty"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
}

// Installer runs one job at a time.
type Installer struct {
	cfg  InstallConfig
	gate *ModuleGate
	ops  installer.Ops

	mu  sync.Mutex
	job *Job

	sizeMu sync.Mutex
	sizes  map[string]int64
	// Looked up and not found, and when: not asked again for sizeRetry.
	sizeMiss  map[string]time.Time
	sizeRetry time.Duration
	// The packages waiting for a lookup, and whether one is running.
	sizeWant    map[string]bool
	sizeLooking bool
	sizeDone    func() // a test's: told when a lookup finishes
}

// NewInstaller loads the last job and tidies what a crash left behind.
func NewInstaller(cfg InstallConfig, gate *ModuleGate) *Installer {
	cfg.defaults()
	in := &Installer{cfg: cfg, gate: gate, sizes: map[string]int64{}, sizeMiss: map[string]time.Time{},
		sizeWant: map[string]bool{}, sizeRetry: 10 * time.Minute}
	os.MkdirAll(cfg.StateDir, 0o750)
	if b, err := os.ReadFile(in.jobPath()); err == nil {
		var j Job
		if json.Unmarshal(b, &j) == nil {
			if j.State == "running" {
				/* The broker stopped while it ran. dpkg may be half-way,
				 * which the next install's first step repairs. */
				j.State = "failed"
				j.Problem = "the panel restarted while this was running; Retry finishes it"
				for i := range j.Steps {
					if j.Steps[i].State == "running" {
						j.Steps[i].State = "failed"
					}
				}
				j.Finished = cfg.Now().UTC()
				in.job = &j
				in.saveJob()
			} else {
				in.job = &j
			}
		}
	}
	if in.cfg.Ops == nil {
		local := installer.NewLocal(installer.Config{
			WorkDir: cfg.WorkDir, SystemLists: cfg.SystemLists, BundleSpool: cfg.Spool,
			UploadUID: cfg.SpoolUID, Keyring: cfg.Keyring, OSRelease: cfg.OSRelease,
			PolicyRcd: cfg.PolicyRcd, AptGet: cfg.AptGet, Dpkg: cfg.Dpkg, Logger: cfg.Logger,
			Apps: cfg.Apps,
		})
		in.cfg.Ops = local
	}
	in.ops = in.cfg.Ops
	/* The hold a crash left on services, when the installing is done in
	 * this process; panel-installd does this at its own start. */
	if local, ok := in.ops.(*installer.Local); ok {
		local.ReleaseServices()
	}
	gate.sizeOf = in.sizeOf
	gate.busy = in.busyWith
	return in
}

// Ops is what does the installing: panel-installd, or this process.
func (in *Installer) Ops() installer.Ops { return in.ops }

func (in *Installer) jobPath() string       { return filepath.Join(in.cfg.StateDir, "job.json") }
func (in *Installer) installedPath() string { return filepath.Join(in.cfg.StateDir, "installed.json") }

func (in *Installer) saveJob() {
	if in.job == nil {
		return
	}
	b, _ := json.MarshalIndent(in.job, "", "  ")
	if err := installFile(in.jobPath(), b, 0o640); err != nil {
		in.cfg.Logger.Printf("modules: could not record the job: %v", err)
	}
}

// busyWith says what is running for a module, or "".
func (in *Installer) busyWith(module string) string {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.job == nil || in.job.State != "running" || in.job.Module != module {
		return ""
	}
	return in.job.Name + " is being " + doneWord[in.job.Action]
}

// doneWord is what a job's action does to its module or app.
var doneWord = map[string]string{"install": "installed", "remove": "removed", "update": "updated",
	"folders": "moved to its new folders", "format": "formatted", "mount": "mounted", "eject": "ejected",
	"move": "moved", "drop": "cleared of an old copy",
	"share": "shared", "gpu": "given the graphics chip", "unit": "set up again",
	"encrypted": "set up for encrypted DNS", osAction: "installed", "restore": "restored"}

// appBusy says what is running for one application, or "".
func (in *Installer) appBusy(id string) string {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.job == nil || in.job.State != "running" || in.job.App != id {
		return ""
	}
	return in.job.Name + " is being " + doneWord[in.job.Action]
}

// Current is the running job, or the last one.
func (in *Installer) Current() *Job {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.job == nil {
		return nil
	}
	j := *in.job
	j.Steps = append([]Step{}, in.job.Steps...)
	return &j
}

/* --- the record of what the panel installed ---------------------------- */

// installed.json: module -> the packages its install added.
func (in *Installer) loadInstalled() map[string][]string {
	out := map[string][]string{}
	if b, err := os.ReadFile(in.installedPath()); err == nil {
		json.Unmarshal(b, &out)
	}
	return out
}

func (in *Installer) saveInstalled(m map[string][]string) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	return installFile(in.installedPath(), b, 0o640)
}

/* --- running a job ----------------------------------------------------- */

// run is a job's body: it sets steps as it goes and returns the problem.
type runner struct {
	in  *Installer
	job *Job
}

func (r runner) step(i int, state, detail string) {
	r.in.mu.Lock()
	r.job.Steps[i].State = state
	if detail != "" || state == "running" {
		r.job.Steps[i].Detail = detail
	}
	r.in.saveJob()
	r.in.mu.Unlock()
}

func (r runner) detail(i int, detail string) {
	r.in.mu.Lock()
	r.job.Steps[i].Detail = detail
	r.in.mu.Unlock()
}

func (in *Installer) start(module, action, source, by string, steps []string, body func(runner) string) (*Job, string) {
	name := module
	if m, ok := in.gate.known[module]; ok {
		name = m.Name
	}
	return in.startJob(module, "", name, action, source, by, steps, body)
}

/* startApp runs a job for one of the Apps module's applications
 * (1.109.0): one job at a time, the modules' and the apps' together --
 * both download, and the installer does one thing at once. */
func (in *Installer) startApp(a apps.App, action, by string, steps []string, body func(runner) string) (*Job, string) {
	return in.startJob(apps.Module, a.ID, a.Name, action, "", by, steps, body)
}

func (in *Installer) startJob(module, app, name, action, source, by string, steps []string, body func(runner) string) (*Job, string) {
	return in.startJobOf(Job{Module: module, App: app, Name: name, Action: action, Source: source, By: by}, steps, body)
}

/* startJobOf starts the job described: its module, app or disk, name,
 * action, source and who asked. What a job is about is set here, before
 * anyone can read it -- Current hands out copies. */
func (in *Installer) startJobOf(desc Job, steps []string, body func(runner) string) (*Job, string) {
	in.mu.Lock()
	if in.job != nil && in.job.State == "running" {
		j := in.job
		in.mu.Unlock()
		return nil, fmt.Sprintf("%s is already being %s; wait for it to finish", j.Name, doneWord[j.Action])
	}
	j := &desc
	j.ID, j.State, j.Started = fmt.Sprintf("%d", in.cfg.Now().UnixNano()), "running", in.cfg.Now().UTC()
	j.Steps = nil
	for _, s := range steps {
		j.Steps = append(j.Steps, Step{Text: s, State: "pending"})
	}
	in.job = j
	in.saveJob()
	in.mu.Unlock()

	go func() {
		problem := body(runner{in, j})
		in.mu.Lock()
		j.Finished = in.cfg.Now().UTC()
		if problem != "" {
			j.State, j.Problem = "failed", problem
			for i := range j.Steps {
				if j.Steps[i].State == "running" {
					j.Steps[i].State = "failed"
				}
			}
			in.cfg.Logger.Printf("modules: %s of %s failed: %s", j.Action, j.Name, problem)
		} else {
			j.State = "done"
			in.cfg.Logger.Printf("modules: %s of %s finished", j.Action, j.Name)
		}
		in.saveJob()
		in.mu.Unlock()
	}()
	return in.Current(), ""
}

func missingOf(pkgs []string, installed map[string]bool) []string {
	var out []string
	for _, p := range pkgs {
		if !installed[p] {
			out = append(out, p)
		}
	}
	return out
}

/* Install installs a module's packages and enables it.
 *
 * source is "internet" (apt, from the machine's own sources) or "bundle"
 * (the upload in Spool). No path comes from the caller.
 *
 * Since 1.108.0 it also installs what the module requires that is not
 * installed yet -- Apps' Containers, and so Podman -- each module's
 * packages recorded as that module's, so removing Apps does not take
 * Podman with it. The applications themselves are installed one at a
 * time from the Apps page (1.109.0; apps_verbs.go). */
func (in *Installer) Install(module, source string, actor proto.Actor) (*Job, string) {
	return in.InstallWith(module, source, actor, SetOptions{})
}

/* InstallWith is Install, enabling the module at the end with the options
 * given: a restore switching Router on says which LAN port (1.146.0). */
func (in *Installer) InstallWith(module, source string, actor proto.Actor, opts SetOptions) (*Job, string) {
	info, ok := in.gate.known[module]
	if !ok {
		return nil, "there is no module named " + module
	}
	if info.Base {
		return nil, info.Name + " is part of every device and is always installed"
	}
	if info.ForcedOff {
		return nil, info.Name + " is turned off in panel.conf (modules_disabled)"
	}
	if source != "internet" && source != "bundle" {
		return nil, "say where the packages come from: the internet, or an uploaded bundle"
	}
	/* What it requires must be able to come on, known before anything is
	 * downloaded (review: not after 750 MB of image). */
	for _, r := range in.requiredOf(module) {
		if rm := in.gate.known[r]; rm.ForcedOff {
			return nil, info.Name + " needs " + rm.Name + ", which is turned off in panel.conf (modules_disabled)"
		}
	}
	if source == "bundle" {
		if _, err := os.Lstat(in.cfg.Spool); err != nil {
			return nil, "there is no uploaded bundle to install from"
		}
	}

	/* The modules whose packages this job installs: what the module
	 * requires, first, when theirs are missing; then its own. A bundle is
	 * for one module, so it installs that one's alone, as before. */
	type target struct {
		id, name string
		pkgs     []string
	}
	var targets []target
	if source == "internet" {
		now, _ := dpkgInstalled(in.gate.cfg.DpkgStatus)
		for _, r := range in.requiredOf(module) {
			rm := in.gate.known[r]
			if !rm.Base && len(missingOf(rm.Packages, now)) > 0 {
				targets = append(targets, target{r, rm.Name, append([]string{}, rm.Packages...)})
			}
		}
	}
	if len(info.Packages) > 0 {
		targets = append(targets, target{module, info.Name, append([]string{}, info.Packages...)})
	}

	steps := []string{"Checking what is needed"}
	if source == "bundle" {
		steps = append(steps, "Opening the bundle")
	}
	if len(targets) > 0 {
		steps = append(steps, "Finishing anything left half-installed")
		if source == "bundle" {
			steps = append(steps, "Checking Debian's signature on the bundle")
		} else {
			steps = append(steps, "Updating the package lists")
		}
	}
	for _, t := range targets {
		text := "Installing " + strings.Join(t.pkgs, ", ")
		if t.id != module {
			text += " (for " + t.name + ")"
		}
		steps = append(steps, text)
	}
	steps = append(steps, "Enabling "+info.Name)

	return in.start(module, "install", source, actor.User, steps, func(r runner) string {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		i := 0
		next := func() int { i++; return i - 1 }
		if source == "bundle" {
			// Whatever happens, nothing of the upload is left (review, 1.94.0).
			defer in.ops.CleanBundle()
		}

		// Checking what is needed.
		s := next()
		r.step(s, "running", "")
		now, err := dpkgInstalled(in.gate.cfg.DpkgStatus)
		if err != nil && len(targets) > 0 {
			return "could not read which packages are installed: " + err.Error()
		}
		var missing []string
		for _, t := range targets {
			missing = append(missing, missingOf(t.pkgs, now)...)
		}
		var needed []string
		if len(missing) > 0 {
			needed = append(needed, strings.Join(missing, ", ")+" to install")
		}
		if len(needed) == 0 {
			r.step(s, "done", "everything is already installed")
		} else {
			r.step(s, "done", strings.Join(needed, "; "))
		}

		apt := installer.AptRequest{Source: source}
		var meta pkgbundle.Meta
		if source == "bundle" {
			s = next()
			r.step(s, "running", "")
			var problem string
			meta, problem = in.ops.OpenBundle(ctx, module, info.Packages)
			if problem != "" {
				r.step(s, "failed", problem)
				return problem
			}
			r.step(s, "done", fmt.Sprintf("for %s on %s, Debian %s", meta.Module, meta.Arch, meta.Suite))
		}

		if len(targets) > 0 && len(missing) == 0 {
			/* A job cut short after apt installed everything: what it
			 * planned is the panel's all the same. */
			for _, t := range targets {
				if _, err := in.recordPlanned(t.id, now); err != nil {
					in.cfg.Logger.Printf("WARNING: modules: could not record what was installed: %v", err)
				}
			}
			for k := 0; k < 2+len(targets); k++ {
				r.step(next(), "skipped", "")
			}
		} else if len(targets) > 0 {
			// Finishing anything left half-installed.
			s = next()
			r.step(s, "running", "")
			if out, err := in.ops.Configure(ctx); err != nil {
				r.step(s, "failed", lastLine(out))
				return "dpkg could not finish an earlier installation: " + lastLine(out)
			}
			r.step(s, "done", "")

			// The lists: the machine's own, or the bundle's (apt checks the
			// signature here).
			s = next()
			r.step(s, "running", "")
			update := apt
			update.Kind = "update"
			out, err := in.ops.Apt(ctx, update, nil)
			problem := aptErrors(out)
			if source == "bundle" && problem == "" {
				problem = aptDistrust(out)
			}
			if err != nil || problem != "" {
				if problem == "" {
					problem = lastLine(out)
				}
				if source == "bundle" {
					problem = bundleProblem(problem)
					r.step(s, "failed", problem)
					return problem
				}
				r.step(s, "failed", problem)
				return "the package lists could not be updated: " + problem
			}
			if source == "bundle" {
				if problem := in.ops.CheckBundle(); problem != "" {
					r.step(s, "failed", problem)
					return problem
				}
			}
			r.step(s, "done", "")

			// Installing, module by module.
			for _, t := range targets {
				if problem := in.installFor(ctx, r, next(), t.id, t.pkgs, apt, source); problem != "" {
					return problem
				}
			}
		}

		// Enabling, through the gate as always.
		s = len(r.job.Steps) - 1
		r.step(s, "running", "")
		res := in.gate.setWith(ctx, actor, module, true, opts)
		if ok, _ := res["ok"].(bool); !ok {
			p, _ := res["problem"].(string)
			r.step(s, "failed", p)
			return p
		}
		detail := ""
		if p, _ := res["problem"].(string); p != "" {
			detail = p
		}
		/* On already, with what an update added to it now installed
		 * (1.116.1: NAS's Samba): what switching it on does, done again,
		 * so the shares saved meanwhile start now. */
		if changed, _ := res["changed"].(bool); !changed {
			if note := in.gate.Rerun(ctx, module); note != "" {
				detail = note
			}
		}
		r.step(s, "done", detail)
		return ""
	})
}

/* requiredOf is what a module requires, and what that requires, the
 * deepest first: the order they must be installed in. Discover refuses a
 * cycle; the depth bound is for the root process all the same. */
func (in *Installer) requiredOf(module string) []string {
	var out []string
	seen := map[string]bool{module: true}
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		if depth > 8 {
			return
		}
		for _, r := range in.gate.known[id].Requires {
			if seen[r] {
				continue
			}
			seen[r] = true
			walk(r, depth+1)
			out = append(out, r)
		}
	}
	walk(module, 0)
	return out
}

/* installFor installs one module's packages, step s: what apt says it
 * would install (-s) is noted as that module's before anything is
 * installed, and recorded as its once it is. */
func (in *Installer) installFor(ctx context.Context, r runner, s int, module string, pkgs []string,
	apt installer.AptRequest, source string) string {
	r.step(s, "running", "")
	/* What was installed is read AFTER dpkg has finished anything
	 * half-done, and what the panel records as its own is only what
	 * apt said it would install -- asked first, with -s -- and was
	 * not there before. The plan is kept on disk before anything is
	 * installed, so a job cut short by a crash still has its
	 * packages recorded when Retry finishes it (review, 1.94.0). */
	before, err := dpkgInstalled(in.gate.cfg.DpkgStatus)
	if err != nil {
		return "could not read which packages are installed: " + err.Error()
	}
	if len(missingOf(pkgs, before)) == 0 {
		in.recordPlanned(module, before)
		r.step(s, "skipped", "already installed")
		return ""
	}
	install := apt
	install.Kind, install.Packages = "install", pkgs
	simulate := install
	simulate.Simulate = true
	sim, err := in.ops.Apt(ctx, simulate, nil)
	if err != nil {
		problem := aptErrors(sim)
		if problem == "" {
			problem = lastLine(sim)
		}
		if source == "bundle" {
			problem = bundleProblem(problem)
			r.step(s, "failed", problem)
			return problem
		}
		r.step(s, "failed", problem)
		return "installing failed: " + problem
	}
	var planned []string
	for _, p := range simulated(sim, "Inst") {
		if !before[p] {
			planned = append(planned, p)
		}
	}
	if err := in.notePlanned(module, planned); err != nil {
		r.step(s, "failed", err.Error())
		return "could not record what is about to be installed: " + err.Error()
	}
	// Services held while it runs: the installer's policy-rc.d.
	out, err := in.ops.Apt(ctx, install, func(line string) { r.detail(s, line) })
	problem := ""
	if source == "bundle" && err == nil {
		problem = aptDistrust(out)
	}
	if err != nil || problem != "" {
		if problem == "" {
			problem = aptErrors(out)
		}
		if problem == "" {
			problem = lastLine(out)
		}
		if source == "bundle" {
			problem = bundleProblem(problem)
			r.step(s, "failed", problem)
			return problem
		}
		r.step(s, "failed", problem)
		return "installing failed: " + problem
	}
	after, _ := dpkgInstalled(in.gate.cfg.DpkgStatus)
	if still := missingOf(pkgs, after); len(still) > 0 {
		r.step(s, "failed", strings.Join(still, ", ")+" still not installed")
		return "apt finished but " + strings.Join(still, ", ") + " is still not installed"
	}
	added, err := in.recordPlanned(module, after)
	if err != nil {
		in.cfg.Logger.Printf("WARNING: modules: could not record what was installed: %v", err)
	}
	r.step(s, "done", fmt.Sprintf("%d package(s) installed", added))
	return ""
}

/* simulated is the packages on apt -s's lines of one kind: "Inst foo (1.2
 * Debian:13 [arm64])", "Remv foo [1.2]", "Purg foo [1.2]". */
func simulated(out, kind string) []string {
	var pkgs []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == kind {
			pkgs = append(pkgs, strings.Split(f[1], ":")[0])
		}
	}
	return pkgs
}

func (in *Installer) plannedPath() string { return filepath.Join(in.cfg.StateDir, "planned.json") }

// notePlanned adds to what a module's install is about to add.
func (in *Installer) notePlanned(module string, pkgs []string) error {
	m := map[string][]string{}
	if b, err := os.ReadFile(in.plannedPath()); err == nil {
		json.Unmarshal(b, &m)
	}
	m[module] = mergeSorted(m[module], pkgs)
	b, _ := json.MarshalIndent(m, "", "  ")
	return installFile(in.plannedPath(), b, 0o640)
}

// recordPlanned moves a module's planned packages that are now installed
// into installed.json, and says how many there were.
func (in *Installer) recordPlanned(module string, installed map[string]bool) (int, error) {
	m := map[string][]string{}
	if b, err := os.ReadFile(in.plannedPath()); err == nil {
		json.Unmarshal(b, &m)
	}
	var added []string
	for _, p := range m[module] {
		if installed[p] {
			added = append(added, p)
		}
	}
	if len(added) > 0 {
		rec := in.loadInstalled()
		rec[module] = mergeSorted(rec[module], added)
		if err := in.saveInstalled(rec); err != nil {
			return len(added), err
		}
	}
	if _, ok := m[module]; !ok {
		return 0, nil
	}
	delete(m, module)
	b, _ := json.MarshalIndent(m, "", "  ")
	return len(added), installFile(in.plannedPath(), b, 0o640)
}

func mergeSorted(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range append(append([]string{}, a...), b...) {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

/* Remove disables a module and removes the packages the panel installed
 * for it; with purge, its settings too. */
func (in *Installer) Remove(module string, purge bool, actor proto.Actor, opts ...SetOptions) (*Job, string) {
	var o SetOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	info, ok := in.gate.known[module]
	if !ok {
		return nil, "there is no module named " + module
	}
	if info.Base {
		return nil, info.Name + " is part of every device and cannot be removed"
	}
	if p := in.canRemove(module); p != "" {
		return nil, p
	}
	steps := []string{"Checking what would be removed", "Disabling " + info.Name}
	if purge {
		steps = append(steps, "Deleting its settings")
	}
	steps = append(steps, "Removing the packages the panel installed")

	return in.start(module, "remove", "", actor.User, steps, func(r runner) string {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		verb := "remove"
		if purge {
			verb = "purge"
		}

		/* Worked out FIRST, before anything is disabled or deleted (review,
		 * 1.94.0): a removal apt would refuse, or that would take more than
		 * the panel's own packages, must leave the module as it was --
		 * not disabled with its settings gone and its packages still there. */
		s := 0
		r.step(s, "running", "")
		rec := in.loadInstalled()
		// Anything another module lists or installed stays.
		keep := map[string]bool{}
		for id, m := range in.gate.known {
			if id == module {
				continue
			}
			for _, p := range m.Packages {
				keep[p] = true
			}
			for _, p := range rec[id] {
				keep[p] = true
			}
		}
		installedNow, err := dpkgInstalled(in.gate.cfg.DpkgStatus)
		if err != nil {
			r.step(s, "failed", err.Error())
			return "could not read which packages are installed: " + err.Error()
		}
		var remove []string
		for _, p := range rec[module] {
			if !keep[p] && installedNow[p] {
				remove = append(remove, p)
			}
		}
		if len(remove) == 0 {
			r.step(s, "done", "the panel installed nothing for it that can go")
		} else {
			/* Asked first what apt would take with them: removing a library
			 * takes everything that depends on it, and something installed
			 * by hand since may. Nothing is removed unless it is exactly the
			 * panel's own. */
			sim, err := in.ops.Apt(ctx, installer.AptRequest{Kind: verb, Simulate: true, Packages: remove}, nil)
			if err != nil {
				r.step(s, "failed", lastLine(sim))
				return "apt could not work out the removal: " + lastLine(sim)
			}
			ours := map[string]bool{}
			for _, p := range remove {
				ours[p] = true
			}
			var extra []string
			for _, kind := range []string{"Remv", "Purg"} {
				for _, p := range simulated(sim, kind) {
					if !ours[p] {
						extra = append(extra, p)
					}
				}
			}
			if len(extra) > 0 {
				sort.Strings(extra)
				p := "removing would also remove " + strings.Join(extra, ", ") +
					", which the panel did not install; nothing was changed"
				r.step(s, "failed", p)
				return p
			}
			r.step(s, "done", strings.Join(remove, ", "))
		}

		s++
		r.step(s, "running", "")
		/* Asked again now, and again before anything is removed (review,
		 * 1.96.0): between the page's click and here, Router could have
		 * been switched on, or off with the change still undoable. */
		if p := in.canRemove(module); p != "" {
			r.step(s, "failed", p)
			return p
		}
		// With what the person chose for Router's LAN port (1.96.0).
		res := in.gate.setWith(ctx, actor, module, false, o)
		if ok, _ := res["ok"].(bool); !ok {
			p, _ := res["problem"].(string)
			r.step(s, "failed", p)
			return p
		}
		r.step(s, "done", "")

		if purge {
			s++
			r.step(s, "running", "")
			in.gate.mu.RLock()
			h := in.gate.hooks[module]
			in.gate.mu.RUnlock()
			if h.Purge == nil {
				r.step(s, "skipped", "it keeps no settings of its own")
			} else if what, err := h.Purge(ctx); err != nil {
				r.step(s, "failed", err.Error())
				return "its settings could not all be deleted: " + err.Error()
			} else {
				r.step(s, "done", what)
			}
		}

		s++
		r.step(s, "running", "")
		if len(remove) == 0 {
			r.step(s, "skipped", "the panel installed nothing for it that can go")
			delete(rec, module)
			in.saveInstalled(rec)
			return ""
		}
		if p := in.canRemove(module); p != "" {
			r.step(s, "failed", p)
			return p
		}
		out, err := in.ops.Apt(ctx, installer.AptRequest{Kind: verb, Packages: remove},
			func(line string) { r.detail(s, line) })
		if err != nil {
			p := aptErrors(out)
			if p == "" {
				p = lastLine(out)
			}
			r.step(s, "failed", p)
			return "removing failed: " + p
		}
		delete(rec, module)
		in.saveInstalled(rec)
		r.step(s, "done", strings.Join(remove, ", ")+" removed")
		return ""
	})
}

/* aptDistrust is apt's word, in a run that otherwise succeeded, that it
 * used something it could not authenticate. The options above forbid that,
 * so this should never be seen; if it is, the bundle is refused anyway. */
func aptDistrust(out string) string {
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		low := strings.ToLower(l)
		if strings.Contains(low, "is not signed") || strings.Contains(low, "cannot be authenticated") ||
			strings.Contains(low, "unauthenticated") || strings.Contains(l, "Conflicting distribution") {
			return strings.TrimPrefix(strings.TrimPrefix(l, "W: "), "E: ")
		}
	}
	return ""
}

// aptErrors is apt's "E:" lines (and a GPG failure), the part of its output
// that says what went wrong.
func aptErrors(out string) string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "E: ") || strings.Contains(l, "GPG error") {
			lines = append(lines, strings.TrimPrefix(l, "E: "))
		}
	}
	return strings.Join(lines, "; ")
}

/* bundleProblem says in a sentence what apt's refusal of a bundle means.
 * Its own words -- "NO_PUBKEY EF71EB412FB7E6E5", "Hash Sum mismatch" and a
 * path under a temporary directory -- are true and tell nobody what to do.
 * Seen in TestARealBundleThroughRealApt. */
func bundleProblem(apt string) string {
	switch {
	case strings.Contains(apt, "NO_PUBKEY") || strings.Contains(apt, "is not signed") ||
		strings.Contains(apt, "BADSIG"):
		return "the bundle is not signed by Debian: its signature does not match the Debian " +
			"archive keys on this machine, so nothing in it was installed"
	case strings.Contains(apt, "Hash Sum mismatch") || strings.Contains(apt, "Size mismatch"):
		return "a file in the bundle does not match Debian's signed index -- it was changed or " +
			"damaged after Debian published it -- so nothing in it was installed"
	case strings.Contains(apt, "Unable to locate package") || strings.Contains(apt, "unmet dependencies") ||
		strings.Contains(apt, "Depends:"):
		return "the bundle does not have everything the module needs on this machine: " + apt
	}
	return "the bundle could not be installed: " + apt
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) == 0 {
		return ""
	}
	return strings.TrimSpace(lines[len(lines)-1])
}

/* --- sizes ------------------------------------------------------------- */

/* sizeOf is what installing a package would download, from the lists
 * this machine already has -- as far as it is known now: 0 while it is
 * being looked up.
 *
 * Never waited for (1.116.1). Every module list asks for the size of
 * every package not installed, and the lookup is apt-cache reading every
 * list, seconds on a Pi. Asked in turn, one after the other, NAS's five
 * new packages made the module states slower than panel-api waits for
 * them -- three seconds -- and an upgraded Pi showed every module on,
 * since that is what it shows until the broker answers (the operator's
 * screenshot). So the lookup runs in the background, all the packages
 * waiting in one apt-cache, and the next list has the sizes. */
func (in *Installer) sizeOf(pkg string) int64 {
	in.sizeMu.Lock()
	defer in.sizeMu.Unlock()
	if v, ok := in.sizes[pkg]; ok {
		return v
	}
	if at, ok := in.sizeMiss[pkg]; ok && time.Since(at) < in.sizeRetry {
		return 0
	}
	in.sizeWant[pkg] = true
	if !in.sizeLooking {
		in.sizeLooking = true
		go in.lookUpSizes()
	}
	return 0
}

// lookUpSizes looks up what is waiting, until nothing is.
func (in *Installer) lookUpSizes() {
	for {
		in.sizeMu.Lock()
		var pkgs []string
		for p := range in.sizeWant {
			pkgs = append(pkgs, p)
		}
		in.sizeWant = map[string]bool{}
		if len(pkgs) == 0 {
			in.sizeLooking = false
			done := in.sizeDone
			in.sizeMu.Unlock()
			if done != nil {
				done()
			}
			return
		}
		in.sizeMu.Unlock()
		sort.Strings(pkgs)
		found := in.aptSizes(pkgs)
		in.sizeMu.Lock()
		for _, p := range pkgs {
			/* Only a size that was found is remembered for good (review,
			 * 1.94.0); one that was not is asked again after a while --
			 * the lists may be updated meanwhile. */
			if v := found[p]; v > 0 {
				in.sizes[p] = v
				delete(in.sizeMiss, p)
			} else {
				in.sizeMiss[p] = time.Now()
			}
		}
		in.sizeMu.Unlock()
	}
}

// aptSizes asks apt-cache once for every package's size.
func (in *Installer) aptSizes(pkgs []string) map[string]int64 {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	/* No cache files (review, 1.104.0): after a dpkg run apt-cache would
	 * rebuild pkgcache.bin in /var/cache/apt, which the confined broker
	 * may only read -- and the size would read as unknown. A package it
	 * does not know makes it fail, and say what it knows of the rest. */
	args := append([]string{"-o", "Dir::Cache::pkgcache=", "-o", "Dir::Cache::srcpkgcache=",
		"show", "--no-all-versions", "--"}, pkgs...)
	out, _ := exec.CommandContext(ctx, in.cfg.AptCache, args...).Output()
	sizes := map[string]int64{}
	name := ""
	for _, line := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(line, "Package: "); ok {
			name = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(line, "Size: "); ok && name != "" {
			if _, seen := sizes[name]; !seen {
				sizes[name], _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			}
		}
	}
	return sizes
}

/* --- the verbs --------------------------------------------------------- */

func RegisterInstallVerbs(reg *Registry, in *Installer) {
	/* The job's own records are the broker's to write. The upload and the
	 * unpacked bundle are the installer's since 1.104.0: the broker only
	 * looks whether an upload is there, and reads apt's lists for sizes. */
	needs := []UnveilPath{
		{Path: in.cfg.StateDir, Perms: "rwc"}, {Path: filepath.Dir(in.cfg.Spool), Perms: "r"},
		{Path: in.cfg.SystemLists, Perms: "r"},
	}
	parse := func(args json.RawMessage) (struct {
		ID      string `json:"id"`
		Source  string `json:"source"`
		Confirm string `json:"confirm"`
		Purge   bool   `json:"purge"`
		LAN     string `json:"lan"`
	}, error) {
		var a struct {
			ID      string `json:"id"`
			Source  string `json:"source"`
			Confirm string `json:"confirm"`
			Purge   bool   `json:"purge"`
			LAN     string `json:"lan"`
		}
		if err := json.Unmarshal(args, &a); err != nil || !moduleIDRE.MatchString(a.ID) {
			return a, proto.Errorf(proto.CodeBadArgs, "args must name a module")
		}
		if a.LAN != "" && a.LAN != "keep" && a.LAN != "dhcp" {
			return a, proto.Errorf(proto.CodeBadArgs, "lan is keep or dhcp")
		}
		return a, nil
	}

	reg.Add(&Verb{
		Name: "core.modules.install", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Install a module's packages -- from the internet or an uploaded bundle -- and enable it.",
		Needs:   needs,
		Validate: func(args json.RawMessage) error {
			_, err := parse(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := parse(args)
			return "installing module " + a.ID + " from " + map[string]string{
				"internet": "the internet", "bundle": "an uploaded bundle"}[a.Source]
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			job, problem := in.Install(a.ID, a.Source, req.Actor)
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true, "job": job}, nil
		},
	})

	reg.Add(&Verb{
		Name: "core.modules.remove", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Disable a module and remove the packages the panel installed for it; its settings too if asked.",
		Needs:   needs,
		Validate: func(args json.RawMessage) error {
			_, err := parse(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := parse(args)
			if a.Purge {
				return "removing module " + a.ID + " and its settings"
			}
			return "removing module " + a.ID
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			/* Typed, so a slip of the mouse cannot do it: the id, as the
			 * page asked for it. */
			if a.Confirm != a.ID {
				return map[string]any{"ok": false, "problem": "type the module's name (" + a.ID + ") to remove it"}, nil
			}
			job, problem := in.Remove(a.ID, a.Purge, req.Actor, SetOptions{LAN: a.LAN})
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true, "job": job}, nil
		},
	})

	reg.Add(&Verb{
		Name: "core.modules.job", Module: "core", CoreOnly: true, HighVolume: true,
		Summary: "The install or removal running now, or the last one.",
		Needs:   needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"job": in.Current()}, nil
		},
	})
}

/* canRemove is the module's own CanRemove hook's answer, or "". Before
 * that: not while a module that requires it is installed (1.108.0).
 * Containers removed from under Apps would take Podman with it, and the
 * apps' units would be left running nothing. */
func (in *Installer) canRemove(module string) string {
	rec := in.loadInstalled()
	var users []string
	for id, m := range in.gate.known {
		if id == module {
			continue
		}
		needs := false
		for _, r := range m.Requires {
			needs = needs || r == module
		}
		if !needs {
			continue
		}
		installed := len(rec[id]) > 0
		if id == apps.Module {
			installed = len(in.gate.installedApps()) > 0
		}
		if installed {
			users = append(users, m.Name)
		}
	}
	if len(users) > 0 {
		sort.Strings(users)
		name := in.gate.nameOf(module)
		return strings.Join(users, " and ") + " is installed and needs " + name +
			"; remove " + strings.Join(users, " and ") + " first"
	}
	in.gate.mu.RLock()
	fn := in.gate.hooks[module].CanRemove
	in.gate.mu.RUnlock()
	if fn == nil {
		return ""
	}
	return fn()
}
