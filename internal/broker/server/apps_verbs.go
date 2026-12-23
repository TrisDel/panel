package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/linuxsysinfo"
	"panel/internal/nas"
	"panel/internal/nftconf"
)

/* The Apps module (1.109.0; design/appliances.md, decisions 69-75): the
 * applications the panel runs in containers, each from a recipe in its
 * catalogue (package apps), installed one at a time from the Apps page.
 * Media, 1.108.0's module for Jellyfin alone, is folded into it: its
 * Jellyfin is Apps' Jellyfin, with its folder, its key and its unit.
 *
 * An app is offered where its exact image passed `panelctl certify` on a
 * machine of this one's architecture (decision 73): the reports ship in
 * the release. One installed before its report was withdrawn keeps
 * running; it is not offered to install again, or to update.
 *
 * Installing, updating, moving to other folders and removing are jobs,
 * run through the installer like a module's -- one at a time, the
 * modules' and the apps' together. Starting and stopping one is systemd's,
 * here. Each app is on or off by itself (state.json); switching Apps off
 * stops them all and switching it on starts those that are on.
 *
 * An app with a first run (Jellyfin, Syncthing) keeps its ports shut
 * until its add-on says it has its first account: until then its own
 * setup page would be anybody's on the network (decisions 68 and 74). */

// AppsConfig configures the Apps verbs.
type AppsConfig struct {
	StateDir string // /var/db/panel/apps: state.json, syncthing.json
	/* MediaStateDir is where 1.108.0 kept the panel's key for Jellyfin,
	 * and still does: /var/db/panel/media, so an upgrade keeps the key. */
	MediaStateDir string
	DataRoot      string // apps.DataRoot: Syncthing's config.xml is read there
	/* URLs are where an app answers, by id, for tests: otherwise
	 * http://127.0.0.1:<its health port>. */
	URLs map[string]string
	/* Folders are the first folders offered, by folder id, over the
	 * recipes' (smoke's own, so it makes nothing on the machine). */
	Folders   map[string]string
	Version   string   // the panel's, for Jellyfin's device list
	Systemctl []string // replaced in tests
	ProcRoot  string   // /proc, for the disks
	/* UnitDir is where the mount units are (1.182.0): the shares other
	 * panels gave this one are offered beside the disks. */
	UnitDir   string
	Arch      string // runtime.GOARCH, or a test's
	Installer *Installer
	Gate      *ModuleGate
	Logger    *log.Logger
	/* FirstRunWait is how long an install waits for an app to answer
	 * before setting its first account: three minutes; tests' less. */
	FirstRunWait time.Duration
	/* CheckListener has a password or a key go to an app only when its
	 * port is held by the app's own account (review, 1.109.0): every app
	 * shares the machine's network, and another could take the port
	 * first. Off for tests' stand-ins, which run as whoever runs them. */
	CheckListener bool
	// LookupUID is an account's uid; os/user's unless a test's.
	LookupUID func(name string) (string, error)
	/* DiskUnits is where the NAS module's mount units are, to offer its
	 * disks for an app's folders and data (1.115.0): /etc/systemd/system. */
	DiskUnits string
	// DiskProc is the /proc whose mountinfo says which are mounted: ProcRoot, unless a test's.
	DiskProc string
	/* FindGPU is the machine's graphics chip now (1.126.0): apps.FindGPU
	 * on /dev, unless a test's. GPUAfter is how long after start the
	 * apps' units are checked against it: a minute; tests' less. */
	FindGPU func() *apps.GPUDevice
	/* AppArmorOn says whether the machine has AppArmor on (1.192.1): an
	 * app's unit then names the panel's profile, and one that does not is
	 * rewritten -- and the other way round. apps.AppArmorOn("/sys"). */
	AppArmorOn func() bool
	GPUAfter   time.Duration
	/* ResolvConf is the machine's /etc/resolv.conf, followed every
	 * DNSEvery (1.137.0, apps_dns.go): 0 does not follow (tests).
	 * StartedAt is when an app's unit started: systemd's, unless a test's. */
	ResolvConf string
	DNSEvery   time.Duration
	StartedAt  func(a apps.App) (time.Time, bool)
	/* NewerAfter is when the first daily look for newer versions is made
	 * after the broker starts (1.212.0): ten minutes, so a start is not
	 * spent asking registries; negative, never (tests). */
	NewerAfter time.Duration
	// AnswerWait is how long an app moved on is waited for to answer: five minutes, unless a test's.
	AnswerWait time.Duration
	// onModule is handed the module once made: tests'.
	onModule func(*appsModule)
}

type appsModule struct {
	cfg    AppsConfig
	mu     sync.Mutex // state.json
	addons map[string]appAddon
	http   *http.Client
}

// appRecord is one app's switch.
type appRecord struct {
	On      bool      `json:"on"`
	Changed time.Time `json:"changed,omitzero"`
	By      string    `json:"by,omitempty"`
}

type appsState struct {
	Apps map[string]appRecord `json:"apps"`
}

/* appAddon is the panel's own code for one app (package apps' Addon):
 * what it keeps of it, and what it shows beyond the generic. */
type appAddon interface {
	// ready is whether it has its first account: its ports open then.
	// From what the panel recorded, never asked of the app -- the
	// firewall renders often.
	ready() bool
	// info is what the Apps page shows of it; it may ask the app, briefly.
	info(ctx context.Context) map[string]any
	// effect is what stopping it would stop right now, or "".
	effect(ctx context.Context) string
	// purge forgets what the panel keeps of it, deleting it in the app first if it answers.
	purge(ctx context.Context) (string, error)
}

// appsModuleRef is the module, for its add-ons.
func (m *appsModule) url(a apps.App) string {
	if u := m.cfg.URLs[a.ID]; u != "" {
		return strings.TrimRight(u, "/")
	}
	return "http://127.0.0.1:" + strconv.Itoa(a.Health.Port)
}

// RegisterAppsVerbs installs the verbs and the module's hooks.
func RegisterAppsVerbs(reg *Registry, cfg AppsConfig) {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(&cfg.StateDir, "/var/db/panel/apps")
	def(&cfg.MediaStateDir, "/var/db/panel/media")
	def(&cfg.DataRoot, apps.DataRoot)
	def(&cfg.ProcRoot, "/proc")
	def(&cfg.DiskUnits, "/etc/systemd/system")
	def(&cfg.DiskProc, cfg.ProcRoot)
	def(&cfg.Arch, runtime.GOARCH)
	if cfg.LookupUID == nil {
		cfg.LookupUID = func(name string) (string, error) {
			u, err := user.Lookup(name)
			if err != nil {
				return "", err
			}
			return u.Uid, nil
		}
	}
	if len(cfg.Systemctl) == 0 {
		cfg.Systemctl = []string{"systemctl"}
	}
	/* Before the sandbox: Landlock skips a path that does not exist yet.
	 * The data root is the installer's to fill; it is made here, root's
	 * and closed to others, so the broker's read of it is granted. */
	for _, d := range []string{cfg.StateDir, cfg.MediaStateDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			cfg.Logger.Printf("WARNING: apps: %v", err)
		}
	}
	if err := os.MkdirAll(cfg.DataRoot, 0o755); err != nil {
		cfg.Logger.Printf("WARNING: apps: %v", err)
	}
	if cfg.UnitDir == "" {
		cfg.UnitDir = "/etc/systemd/system"
	}
	if cfg.AppArmorOn == nil {
		cfg.AppArmorOn = func() bool { return apps.AppArmorOn("/sys") }
	}
	if cfg.FindGPU == nil {
		cfg.FindGPU = func() *apps.GPUDevice { return apps.FindGPU("/dev") }
	}
	if cfg.GPUAfter == 0 {
		cfg.GPUAfter = time.Minute
	}
	m := &appsModule{cfg: cfg, addons: map[string]appAddon{}, http: &http.Client{Timeout: 3 * time.Second}}
	if cfg.Installer != nil {
		time.AfterFunc(cfg.GPUAfter, func() { m.followUnits() })
		if cfg.NewerAfter >= 0 {
			first := cfg.NewerAfter
			if first == 0 {
				first = 10 * time.Minute
			}
			go m.runNewer(first)
		}
	}
	if cfg.ResolvConf == "" {
		cfg.ResolvConf = "/etc/resolv.conf"
		m.cfg.ResolvConf = cfg.ResolvConf
	}
	if cfg.DNSEvery > 0 {
		go m.runFollowDNS()
	}
	if cfg.onModule != nil {
		cfg.onModule(m)
	}
	jf := newJellyfinAddon(m)
	st := newSyncthingAddon(m)
	if cfg.FirstRunWait > 0 {
		st.wait = cfg.FirstRunWait
	}
	m.addons["jellyfin"], m.addons["syncthing"] = jf, st
	tk := newTrekAddon(m)
	if cfg.FirstRunWait > 0 {
		tk.wait = cfg.FirstRunWait
	}
	m.addons["trek"] = tk
	yv := newYuvomiAddon(m)
	if cfg.FirstRunWait > 0 {
		yv.wait = cfg.FirstRunWait
	}
	m.addons["yuvomi"] = yv
	m.addons["plex"] = newPlexAddon(m)

	needs := []UnveilPath{{Path: cfg.StateDir, Perms: "rwc"}, {Path: cfg.MediaStateDir, Perms: "rwc"},
		{Path: cfg.DataRoot, Perms: "r"},
		/* Read: an app's data moved to a disk (1.115.0) -- Syncthing's
		 * config.xml, where its key is. The disks are mounted below it. */
		{Path: nas.MountRoot, Perms: "r"}, {Path: cfg.UnitDir, Perms: "r"}}
	if cfg.Gate != nil {
		cfg.Gate.SetHooks(apps.Module, ModuleHooks{
			Enable:    m.enable,
			Disable:   m.disable,
			Effect:    m.effect,
			Purge:     m.purge,
			Ports:     m.ports,
			Quiet:     m.quiet,
			CanRemove: m.canRemove,
		})
	}

	reg.Add(&Verb{
		Name: "apps.catalogue", Module: apps.Module, HighVolume: true, Needs: needs,
		Summary: "The apps on offer on this machine and those installed: running or not, their folders, and the job running for one.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return m.catalogue(ctx), nil
		},
	})

	/* A share another panel's NAS gave this one, mounted for the apps
	 * (1.182.0; decisions 362-365): by the installer, at /srv/<name>.
	 * The core's alone: it has the password, from the request it made. */
	parseShare := func(raw json.RawMessage) (installer.DiskRequest, error) {
		var r installer.DiskRequest
		if err := json.Unmarshal(raw, &r); err != nil {
			return r, proto.Errorf(proto.CodeBadArgs, "args must name a share")
		}
		return r, nil
	}
	reg.Add(&Verb{
		Name: "apps.share.mount", Module: apps.Module, AlsoFor: []string{"core"}, CoreOnly: true, Sensitive: true,
		Mutates: true, Needs: needs,
		Summary: "Mount a share another panel's NAS gave this one, at /srv/<name>, for the apps.",
		Validate: func(raw json.RawMessage) error {
			r, err := parseShare(raw)
			if err != nil {
				return err
			}
			r.Op = "share"
			if err := r.Check(); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
			return nil
		},
		Detail: func(raw json.RawMessage) string {
			r, _ := parseShare(raw)
			return "mounting //" + r.Server + "/" + r.Share + " at " + filepath.Join(nas.MountRoot, r.Name)
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			r, _ := parseShare(req.Args)
			r.Op = "share"
			return m.shareMount(ctx, r), nil
		},
	})
	reg.Add(&Verb{
		Name: "apps.share.unmount", Module: apps.Module, AlsoFor: []string{"core"}, CoreOnly: true,
		Mutates: true, Needs: needs,
		Summary: "Take a share another panel's NAS gave this one away again, not while an app keeps a folder on it.",
		Validate: func(raw json.RawMessage) error {
			r, err := parseShare(raw)
			if err != nil {
				return err
			}
			if !nas.ValidName(r.Name) {
				return proto.Errorf(proto.CodeBadArgs, "%q is not a share's name here", r.Name)
			}
			return nil
		},
		Detail: func(raw json.RawMessage) string {
			r, _ := parseShare(raw)
			return "unmounting " + filepath.Join(nas.MountRoot, r.Name)
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			r, _ := parseShare(req.Args)
			in := m.cfg.Installer
			if in == nil {
				return map[string]any{"ok": false, "problem": "the installer is not available"}, nil
			}
			if _, err := in.ops.Disk(ctx, installer.DiskRequest{Op: "unshare", Name: r.Name}, nil); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})

	type installArgs struct {
		ID      string            `json:"id"`
		Folders map[string]string `json:"folders"`
		Account *appAccount       `json:"account"`
	}
	parseInstall := func(raw json.RawMessage) (installArgs, apps.App, error) {
		var a installArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, apps.App{}, proto.Errorf(proto.CodeBadArgs, "args must name an app")
		}
		app, ok := apps.Get(a.ID)
		if !ok {
			return a, app, proto.Errorf(proto.CodeBadArgs, "there is no app called %q", a.ID)
		}
		for id, p := range a.Folders {
			if !app.HasFolder(id) {
				return a, app, proto.Errorf(proto.CodeBadArgs, "%s has no folder %q", app.Name, id)
			}
			if err := apps.CheckLibrary(p); err != nil {
				return a, app, proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
		}
		if a.Account != nil {
			if err := a.Account.check(); err != nil {
				return a, app, proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
		}
		return a, app, nil
	}
	reg.Add(&Verb{
		Name: "apps.install", Module: apps.Module, Mutates: true, Sensitive: true, Needs: needs,
		Summary: "Install an app from the catalogue: download its image, make its account and folders, start it.",
		Validate: func(args json.RawMessage) error {
			_, _, err := parseInstall(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, app, _ := parseInstall(args)
			return "installing " + app.Name + " " + app.Version + folderWords(a.Folders)
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, app, err := parseInstall(req.Args)
			if err != nil {
				return nil, err
			}
			return jobResult(m.install(app, a.Folders, a.Account, req.Actor))
		},
	})

	type idArgs struct {
		ID      string            `json:"id"`
		Version string            `json:"version"` // selfupdate's (1.212.0)
		Purge   bool              `json:"purge"`
		Confirm string            `json:"confirm"`
		Folders map[string]string `json:"folders"`
	}
	parseID := func(raw json.RawMessage) (idArgs, apps.App, error) {
		var a idArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, apps.App{}, proto.Errorf(proto.CodeBadArgs, "args must name an app")
		}
		app, ok := apps.Get(a.ID)
		if !ok {
			return a, app, proto.Errorf(proto.CodeBadArgs, "there is no app called %q", a.ID)
		}
		for id, p := range a.Folders {
			if !app.HasFolder(id) {
				return a, app, proto.Errorf(proto.CodeBadArgs, "%s has no folder %q", app.Name, id)
			}
			if err := apps.CheckLibrary(p); err != nil {
				return a, app, proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
		}
		return a, app, nil
	}
	idVerb := func(name, summary string, detail func(idArgs, apps.App) string,
		run func(ctx context.Context, a idArgs, app apps.App, actor proto.Actor) (any, error)) {
		reg.Add(&Verb{
			Name: name, Module: apps.Module, Mutates: true, Needs: needs, Summary: summary,
			Validate: func(args json.RawMessage) error {
				_, _, err := parseID(args)
				return err
			},
			Detail: func(args json.RawMessage) string {
				a, app, _ := parseID(args)
				return detail(a, app)
			},
			Run: func(ctx context.Context, req proto.Request) (any, error) {
				a, app, err := parseID(req.Args)
				if err != nil {
					return nil, err
				}
				return run(ctx, a, app, req.Actor)
			},
		})
	}
	idVerb("apps.remove", "Remove an app: stop it, and remove its unit and image; with purge its data, its account and what the panel keeps of it too.",
		func(a idArgs, app apps.App) string {
			if a.Purge {
				return "removing " + app.Name + " and its data"
			}
			return "removing " + app.Name
		},
		func(ctx context.Context, a idArgs, app apps.App, actor proto.Actor) (any, error) {
			/* Typed, so a slip of the mouse cannot do it: the app's id, as
			 * the page asked for it. */
			if a.Confirm != app.ID {
				return map[string]any{"ok": false, "problem": "type the app's name (" + app.ID + ") to remove it"}, nil
			}
			return jobResult(m.remove(app, a.Purge, actor))
		})
	idVerb("apps.update", "Move an installed app to the release this panel carries: download it, rewrite its unit, restart it.",
		func(a idArgs, app apps.App) string { return "updating " + app.Name + " to " + app.Version },
		func(ctx context.Context, a idArgs, app apps.App, actor proto.Actor) (any, error) {
			return jobResult(m.update(app, actor))
		})
	idVerb("apps.folders", "Change the folders an installed app uses: the installer rewrites its unit and restarts it.",
		func(a idArgs, app apps.App) string { return "moving " + app.Name + " to" + folderWords(a.Folders) },
		func(ctx context.Context, a idArgs, app apps.App, actor proto.Actor) (any, error) {
			return jobResult(m.move(app, a.Folders, actor))
		})
	idVerb("apps.start", "Start an installed app, and have it start with the machine.",
		func(a idArgs, app apps.App) string { return "starting " + app.Name },
		func(ctx context.Context, a idArgs, app apps.App, actor proto.Actor) (any, error) {
			return m.switchApp(ctx, app, true, actor), nil
		})
	idVerb("apps.stop", "Stop an installed app, and have it stay stopped.",
		func(a idArgs, app apps.App) string { return "stopping " + app.Name },
		func(ctx context.Context, a idArgs, app apps.App, actor proto.Actor) (any, error) {
			return m.switchApp(ctx, app, false, actor), nil
		})

	/* Newer versions than the panel carries (1.212.0; apps_newer.go). */
	idVerb("apps.selfupdate", "Move an installed app to a newer small version than this panel carries: checked on this machine, its data copied, undoable for 14 days.",
		func(a idArgs, app apps.App) string {
			return "updating " + app.Name + " to " + a.Version + " (not tested by panel)"
		},
		func(ctx context.Context, a idArgs, app apps.App, actor proto.Actor) (any, error) {
			return jobResult(m.selfUpdate(app, a.Version, actor))
		})
	idVerb("apps.undo", "Undo an app's update to a newer version: the version it ran before, and its data from then, put back.",
		func(a idArgs, app apps.App) string { return "undoing " + app.Name + "'s update" },
		func(ctx context.Context, a idArgs, app apps.App, actor proto.Actor) (any, error) {
			return jobResult(m.undoUpdate(app, actor))
		})
	idVerb("apps.keep", "Keep an app's update to a newer version: the copy of its data and the version before are removed.",
		func(a idArgs, app apps.App) string { return "keeping " + app.Name + "'s update" },
		func(ctx context.Context, a idArgs, app apps.App, actor proto.Actor) (any, error) {
			return jobResult(m.keep(app, actor))
		})
	reg.Add(&Verb{
		Name: "apps.datasize", Module: apps.Module, Needs: needs,
		Summary: "How much an app's own data is, and the room beside it: what a copy of it needs.",
		Validate: func(args json.RawMessage) error {
			_, _, err := parseID(args)
			return err
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			_, app, err := parseID(req.Args)
			if err != nil {
				return nil, err
			}
			return m.dataSize(ctx, app), nil
		},
	})
	reg.Add(&Verb{
		Name: "apps.newer", Module: apps.Module, HighVolume: true, Needs: needs,
		Summary: "The installed apps with a newer small version out, and the updates that can still be undone.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return m.newerList(), nil
		},
	})

	m.registerMove(reg, needs)
	jf.register(reg, needs)
	st.register(reg, needs)
	m.addons["plex"].(*plexAddon).register(reg, needs)
}

// folderWords is " /srv/media" for a job's detail, the folders sorted.
func folderWords(f map[string]string) string {
	var ps []string
	for _, p := range f {
		ps = append(ps, p)
	}
	sort.Strings(ps)
	if len(ps) == 0 {
		return ""
	}
	return " " + strings.Join(ps, ", ")
}

func jobResult(j *Job, problem string) (any, error) {
	if problem != "" {
		return map[string]any{"ok": false, "problem": problem}, nil
	}
	return map[string]any{"ok": true, "job": j}, nil
}

/* --- the switches ------------------------------------------------------ */

func (m *appsModule) statePath() string { return filepath.Join(m.cfg.StateDir, "state.json") }

func (m *appsModule) load() appsState {
	s := appsState{Apps: map[string]appRecord{}}
	if b, err := os.ReadFile(m.statePath()); err == nil {
		json.Unmarshal(b, &s)
	}
	if s.Apps == nil {
		s.Apps = map[string]appRecord{}
	}
	return s
}

func (m *appsModule) save(s appsState) error {
	b, _ := json.MarshalIndent(s, "", "  ")
	return installFile(m.statePath(), b, 0o600)
}

/* isOn is whether an installed app should run while Apps is on. One with
 * no record -- 1.108.0's Jellyfin -- runs, as it did with Media on. */
func (m *appsModule) isOn(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.load().Apps[id]
	return !ok || r.On
}

func (m *appsModule) record(id string, on bool, by string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.load()
	s.Apps[id] = appRecord{On: on, Changed: time.Now().UTC(), By: by}
	return m.save(s)
}

func (m *appsModule) forget(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.load()
	if _, ok := s.Apps[id]; !ok {
		return nil
	}
	delete(s.Apps, id)
	return m.save(s)
}

func (m *appsModule) installed(a apps.App) (apps.Installed, bool) {
	if m.cfg.Gate == nil {
		return apps.Installed{}, false
	}
	return m.cfg.Gate.AppInstalled(a)
}

func (m *appsModule) installedApps() []apps.App {
	var out []apps.App
	for _, a := range apps.All() {
		if _, set := m.installed(a); set {
			out = append(out, a)
		}
	}
	return out
}

// systemctl runs a unit change through systemd-run once the broker is
// confined (decision 56): enable runs tools in its caller.
func (m *appsModule) systemctl(ctx context.Context, args ...string) error {
	argv := outside(append(append([]string{}, m.cfg.Systemctl...), args...))
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(cctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl %s: %s", strings.Join(args, " "), firstLine(string(out), err.Error()))
	}
	return nil
}

// unitState is systemd's word for the unit: active, inactive, failed, ...
func (m *appsModule) unitState(ctx context.Context, a apps.App) string {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	argv := append(append([]string{}, m.cfg.Systemctl...), "is-active", a.Unit())
	out, _ := exec.CommandContext(cctx, argv[0], argv[1:]...).Output()
	s := strings.TrimSpace(string(out))
	if s == "" {
		return "unknown"
	}
	return s
}

func (m *appsModule) busy(a apps.App) string {
	if m.cfg.Installer == nil {
		return ""
	}
	return m.cfg.Installer.appBusy(a.ID)
}

/* switchApp starts or stops one app, and records it. The firewall follows:
 * a stopped app's ports are shut. */
func (m *appsModule) switchApp(ctx context.Context, a apps.App, on bool, actor proto.Actor) map[string]any {
	if _, set := m.installed(a); !set {
		return map[string]any{"ok": false, "problem": a.Name + " is not installed"}
	}
	if b := m.busy(a); b != "" {
		return map[string]any{"ok": false, "problem": b + "; wait for it to finish"}
	}
	verb := "disable"
	if on {
		verb = "enable"
	}
	if err := m.systemctl(ctx, verb, "--now", a.Unit()); err != nil {
		return map[string]any{"ok": false, "problem": err.Error()}
	}
	if err := m.record(a.ID, on, actor.User); err != nil {
		return map[string]any{"ok": false, "problem": "it was switched, and could not be recorded: " + err.Error()}
	}
	m.cfg.Logger.Printf("apps: %s %s, by %s", a.Name, map[bool]string{true: "started", false: "stopped"}[on], actor.User)
	if m.cfg.Gate != nil {
		m.cfg.Gate.Changed(ctx, a.Name+" "+map[bool]string{true: "started", false: "stopped"}[on], actor.User)
	}
	return map[string]any{"ok": true}
}

/* --- the module's hooks ------------------------------------------------ */

// enable starts the installed apps that are on.
func (m *appsModule) enable(ctx context.Context) string {
	var problems []string
	for _, a := range m.installedApps() {
		if !m.isOn(a.ID) {
			continue
		}
		if err := m.systemctl(ctx, "enable", "--now", a.Unit()); err != nil {
			problems = append(problems, err.Error())
		}
	}
	return strings.Join(problems, "; ")
}

/* disable stops every installed app. With no unit there is nothing to
 * stop: a unit deleted by hand must not leave Apps impossible to switch
 * off (review, 1.108.0). */
func (m *appsModule) disable(ctx context.Context) error {
	for _, a := range m.installedApps() {
		if err := m.systemctl(ctx, "disable", "--now", a.Unit()); err != nil {
			return err
		}
	}
	return nil
}

func (m *appsModule) effect(ctx context.Context) string {
	// Quickly: the Modules page waits for it (review, 1.108.0).
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var running []string
	var more []string
	for _, a := range m.installedApps() {
		if !m.isOn(a.ID) {
			continue
		}
		running = append(running, a.Name)
		if ad := m.addons[a.Addon]; ad != nil {
			if e := ad.effect(ctx); e != "" {
				more = append(more, e)
			}
		}
	}
	if len(running) == 0 {
		return ""
	}
	s := joinAnd(running) + " stop; their settings and your folders are kept"
	if len(running) == 1 {
		s = running[0] + " stops; its settings and your folders are kept"
	}
	if len(more) > 0 {
		s += ", and " + strings.Join(more, "; ")
	}
	return s
}

func joinAnd(xs []string) string {
	if len(xs) <= 1 {
		return strings.Join(xs, "")
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

// canRemove refuses removing Apps while an app is installed.
func (m *appsModule) canRemove() string {
	var names []string
	for _, a := range m.installedApps() {
		names = append(names, a.Name)
	}
	if len(names) == 0 {
		return ""
	}
	return joinAnd(names) + " is installed; remove it on the Self-hosted page first"
}

// purge forgets what the panel keeps of the apps: no app is installed by now.
func (m *appsModule) purge(ctx context.Context) (string, error) {
	var said []string
	for _, id := range []string{"jellyfin", "syncthing"} {
		if what, err := m.addons[id].purge(ctx); err != nil {
			return strings.Join(said, "; "), err
		} else if what != "" {
			said = append(said, what)
		}
	}
	if err := os.Remove(m.statePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return strings.Join(said, "; "), err
	}
	said = append(said, "which apps were on")
	return strings.Join(said, "; "), nil
}

/* ports are the ports of the installed apps that are on, to the
 * machine's own networks; an app with a first run's only once it has its
 * first account. Read from the records, never asked of the apps. */
func (m *appsModule) ports() []nftconf.HostService {
	var out []nftconf.HostService
	for _, a := range m.installedApps() {
		if !m.isOn(a.ID) {
			continue
		}
		if a.FirstRun {
			if ad := m.addons[a.Addon]; ad == nil || !ad.ready() {
				continue
			}
		}
		for _, p := range a.Ports {
			out = append(out, nftconf.HostService{Module: apps.Module, Name: a.Name + " " + p.Name,
				Proto: p.Proto, Port: strconv.Itoa(p.Port), Scope: p.Scope})
		}
	}
	return out
}

/* quiet is the installed apps whose recipe keeps them off the network's
 * multicast and broadcast (1.128.3, decision 165), by their account's
 * number: on or off, for as long as they are installed. An account that
 * cannot be looked up is logged and left out -- the app cannot run
 * without it either. */
func (m *appsModule) quiet() []nftconf.HostQuiet {
	var out []nftconf.HostQuiet
	for _, a := range m.installedApps() {
		if !a.NoMulticast {
			continue
		}
		uid, err := m.cfg.LookupUID(a.User())
		if err != nil {
			m.cfg.Logger.Printf("apps: %s's account %s could not be found, so the firewall cannot keep it off the network's multicast: %v",
				a.Name, a.User(), err)
			continue
		}
		out = append(out, nftconf.HostQuiet{Module: apps.Module, Name: a.Name, UID: uid})
	}
	return out
}

/* listener says whether the app's own account holds its port: "" when it
 * does (or when not asked to look), or why nothing should be sent there. */
func (m *appsModule) listener(a apps.App, port int) string {
	if !m.cfg.CheckListener {
		return ""
	}
	uid, err := m.cfg.LookupUID(a.User())
	if err != nil {
		return a.Name + "'s account, " + a.User() + ", could not be found: " + err.Error()
	}
	owners := listenOwners(m.cfg.ProcRoot, port)
	if len(owners) == 0 {
		return a.Name + " is not listening yet; it may still be starting"
	}
	for _, o := range owners {
		if o != uid {
			return fmt.Sprintf("port %d is held by another account (uid %s), not %s; nothing was sent to it", port, o, a.User())
		}
	}
	return ""
}

/* listenOwners is the uids of the TCP sockets listening on port, from the
 * machine's /proc/net tables: every app shares the machine's network. */
func listenOwners(proc string, port int) []string {
	var out []string
	for _, t := range []string{"tcp", "tcp6"} {
		b, err := os.ReadFile(filepath.Join(proc, "net", t))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) < 8 || f[3] != "0A" { // LISTEN
				continue
			}
			_, hex, _ := strings.Cut(f[1], ":")
			if p, err := strconv.ParseInt(hex, 16, 32); err == nil && int(p) == port {
				out = append(out, f[7])
			}
		}
	}
	return out
}

/* --- the catalogue ----------------------------------------------------- */

// disk is one mounted filesystem, as the Apps page offers it for a folder.
type disk struct {
	Mount  string `json:"mount"`
	Device string `json:"device"`
	Total  uint64 `json:"total"`
	Avail  uint64 `json:"avail"`
	/* Share and Server: a share another panel's NAS gave this one
	 * (1.182.0), offered as it is -- the share is the folder. */
	Share  string `json:"share,omitempty"`
	Server string `json:"server,omitempty"`
	Write  bool   `json:"write,omitempty"`
}

func (m *appsModule) disks() []disk {
	fs, err := linuxsysinfo.Filesystems(m.cfg.ProcRoot)
	if err != nil {
		return nil
	}
	out := []disk{}
	for _, f := range fs {
		// / is offered as itself; /boot/firmware and the like are nowhere for files.
		if f.MountPoint != "/" && apps.CheckLibrary(f.MountPoint) != nil {
			continue
		}
		out = append(out, disk{Mount: f.MountPoint, Device: f.Filesystem, Total: f.TotalBytes, Avail: f.AvailBytes})
	}
	// The shares from other panels' NAS, mounted now (1.182.0).
	for _, sh := range nas.FleetShares(m.cfg.UnitDir) {
		if !nas.MountedAt(m.cfg.DiskProc, sh.At) {
			continue
		}
		d := disk{Mount: sh.At, Device: "//" + sh.Server + "/" + sh.Share, Share: sh.Share, Server: sh.Server, Write: sh.Write}
		var st syscall.Statfs_t
		if syscall.Statfs(sh.At, &st) == nil {
			d.Total, d.Avail = st.Blocks*uint64(st.Bsize), st.Bavail*uint64(st.Bsize)
		}
		out = append(out, d)
	}
	return out
}

// defaults is the folders an app is first offered.
func (m *appsModule) defaults(a apps.App) map[string]string {
	out := a.DefaultFolders()
	for id := range out {
		if p := m.cfg.Folders[id]; p != "" {
			out[id] = p
		}
	}
	return out
}

/* folderProblem says why the app's account cannot use a folder, or "": it
 * runs as a system account of its own, so the folder and every one above
 * it must let it in -- and one it writes must be its own, or open to all.
 * "" too when it cannot be told. */
func folderProblem(a apps.App, f apps.Folder, p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return p + " does not exist"
		}
		return ""
	}
	if !fi.IsDir() {
		return p + " is not a folder"
	}
	for d := filepath.Dir(p); d != "/"; d = filepath.Dir(d) {
		if di, err := os.Stat(d); err == nil && di.Mode().Perm()&0o001 == 0 {
			return fmt.Sprintf("%s, above the folder, cannot be entered by others; %s runs as %s, so it "+
				"cannot reach the folder -- allow it (chmod o+x %s)", d, a.Name, a.User(), d)
		}
	}
	if f.Write {
		u, err := user.Lookup(a.User())
		if err != nil {
			return ""
		}
		if owner, ok := fileOwner(fi); ok && strconv.Itoa(owner) == u.Uid {
			return ""
		}
		if fi.Mode().Perm()&0o007 != 0o007 {
			return fmt.Sprintf("%s is not %s's: it runs as %s, so it cannot change what is there -- "+
				"make it theirs (chown -R %s: %s)", p, a.Name, a.User(), a.User(), p)
		}
		return ""
	}
	if fi.Mode().Perm()&0o005 != 0o005 {
		return fmt.Sprintf("%s can only be read by its owner and group; %s runs as %s, so it sees nothing "+
			"there -- make it readable by everyone (chmod o+rx)", p, a.Name, a.User())
	}
	return ""
}

// health is whether the app answers where it says it is up.
func (m *appsModule) health(ctx context.Context, a apps.App) bool {
	if a.Health.Path == "" {
		return false
	}
	url, client := m.url(a)+a.Health.Path, m.http
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func (m *appsModule) catalogue(ctx context.Context) map[string]any {
	all := apps.All()
	list := make([]map[string]any, len(all))
	var wg sync.WaitGroup
	for i, a := range all {
		wg.Add(1)
		go func(i int, a apps.App) {
			defer wg.Done()
			list[i] = m.entry(ctx, a)
		}(i, a)
	}
	wg.Wait()
	out := map[string]any{"arch": m.cfg.Arch, "apps": list, "disks": m.disks(), "categories": apps.Categories,
		"nas_disks": m.nasDisks(), "old_copies": m.oldCopies("")}
	if m.cfg.Installer != nil {
		if j := m.cfg.Installer.Current(); j != nil && j.App != "" {
			out["job"] = j
		}
	}
	return out
}

func (m *appsModule) entry(ctx context.Context, a apps.App) map[string]any {
	e := map[string]any{
		"id": a.ID, "name": a.Name, "version": a.Version, "category": a.Category,
		"summary": a.Summary, "about": a.About, "homepage": a.Homepage,
		"size": a.DownloadSize(m.cfg.Arch), "ports": a.Ports, "folders": a.Folders,
		"user": a.User(), "web_port": a.WebPort(), "web_path": a.WebPath, "first_run": a.FirstRun, "addon": a.Addon,
		"defaults": m.defaults(a),
	}
	rep, offered := apps.Certified(a, m.cfg.Arch)
	e["offered"] = offered
	if offered {
		e["certified"] = map[string]any{"at": rep.At, "os": rep.OS, "panel": rep.Panel}
	}
	have, set := m.installed(a)
	e["installed"] = set
	if !set {
		return e
	}
	e["installed_version"] = apps.ShownVersion(have.Version)
	/* A release's update only when it is newer than what runs (1.212.0):
	 * one moved past the recipe by the person is never moved back. */
	e["update"] = have.Ref != a.Ref() && !apps.Ahead(a, have) && offered
	m.newerEntry(e, a, have)
	e["folders_now"] = have.Folders
	e["data_now"] = a.DataDir(apps.UnitParams{DataRoot: m.cfg.DataRoot, Data: have.Data})
	e["data_home"] = filepath.Join(m.cfg.DataRoot, a.ID)
	problems := map[string]string{}
	for _, f := range a.Folders {
		if p, ok := have.Folders[f.ID]; ok {
			if pr := folderProblem(a, f, p); pr != "" {
				problems[f.ID] = pr
			}
		}
	}
	if len(problems) > 0 {
		e["folder_problems"] = problems
	}
	e["on"] = m.isOn(a.ID)
	e["unit"] = m.unitState(ctx, a)
	hctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	e["answering"] = m.health(hctx, a)
	cancel()
	ready := !a.FirstRun
	if ad := m.addons[a.Addon]; ad != nil {
		actx, cancel := context.WithTimeout(ctx, 3*time.Second)
		e["addon_state"] = ad.info(actx)
		cancel()
		ready = ready || ad.ready()
	}
	e["set_up"] = ready
	return e
}

/* --- the jobs ---------------------------------------------------------- */

func (m *appsModule) ops() installer.Ops {
	if m.cfg.Installer == nil {
		return nil
	}
	return m.cfg.Installer.ops
}

/* install sets an app up and starts it: its image, account, folders and
 * unit by the installer, then started here, then its add-on's first step
 * -- Syncthing's password (decision 74). */
func (m *appsModule) install(a apps.App, folders map[string]string, acct *appAccount, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	if _, offered := apps.Certified(a, m.cfg.Arch); !offered {
		return nil, a.Name + " " + a.Version + " has not been certified on this kind of machine (" + m.cfg.Arch + "), so it is not offered here"
	}
	if _, set := m.installed(a); set {
		return nil, a.Name + " is already installed"
	}
	want := m.defaults(a)
	for id, p := range folders {
		want[id] = p
	}
	if err := a.CheckFolders(want); err != nil {
		return nil, err.Error()
	}
	var first *appStep
	if ad, ok := m.addons[a.Addon].(interface {
		installStep(acct *appAccount, by string) (*appStep, string)
	}); ok {
		var problem string
		if first, problem = ad.installStep(acct, actor.User); problem != "" {
			return nil, problem
		}
	}
	steps := []string{"Downloading and setting up " + a.Name + " " + a.Version, "Starting " + a.Name}
	if first != nil {
		steps = append(steps, first.text)
	}
	return in.startApp(a, "install", actor.User, steps, func(r runner) string {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		r.step(0, "running", "")
		out, err := in.ops.App(ctx, installer.AppRequest{Op: "setup", App: a.ID, Folders: want},
			func(line string) { r.detail(0, line) })
		if err != nil {
			r.step(0, "failed", err.Error())
			return err.Error()
		}
		r.step(0, "done", out)

		r.step(1, "running", "")
		if err := m.record(a.ID, true, actor.User); err != nil {
			r.step(1, "failed", err.Error())
			return err.Error()
		}
		/* Apps switched off while this ran (review, 1.109.0: the switch
		 * could slip in before the job held its module): not started now,
		 * nor at boot. Switching Apps on starts it. */
		if m.cfg.Gate != nil && !m.cfg.Gate.Enabled(apps.Module) {
			r.step(1, "skipped", "Self-hosted is off; "+a.Name+" starts when Self-hosted is switched on")
			if first != nil {
				r.step(2, "skipped", "when it has started")
			}
			return ""
		}
		/* The firewall first (1.128.3): an app kept off the network's
		 * multicast is kept off it from its first packet, not from a
		 * moment after it has started. */
		if a.NoMulticast && m.cfg.Gate != nil {
			m.cfg.Gate.Changed(ctx, a.Name+" installed, kept off the network's multicast", "")
		}
		if err := m.systemctl(ctx, "enable", "--now", a.Unit()); err != nil {
			r.step(1, "failed", err.Error())
			return a.Name + " is installed and did not start: " + err.Error()
		}
		r.step(1, "done", "")
		if m.cfg.Gate != nil {
			m.cfg.Gate.Changed(ctx, a.Name+" installed and started", "")
		}

		if first != nil {
			r.step(2, "running", "")
			detail, problem := first.run(ctx)
			if problem != "" {
				r.step(2, "failed", problem)
				return problem
			}
			r.step(2, "done", detail)
			if m.cfg.Gate != nil {
				m.cfg.Gate.Changed(ctx, a.Name+" set up", "")
			}
		}
		return ""
	})
}

// appStep is one step an add-on adds to an install.
type appStep struct {
	text string
	run  func(ctx context.Context) (detail, problem string)
}

func (m *appsModule) remove(a apps.App, purge bool, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	var steps []string
	ad := m.addons[a.Addon]
	if purge && ad != nil {
		steps = append(steps, "Forgetting what the panel keeps of "+a.Name)
	}
	steps = append(steps, "Stopping and removing "+a.Name)
	return in.startApp(a, "remove", actor.User, steps, func(r runner) string {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		s := 0
		// While it still runs: Jellyfin's key is deleted in Jellyfin.
		if purge && ad != nil {
			r.step(s, "running", "")
			what, err := ad.purge(ctx)
			if err != nil {
				r.step(s, "failed", err.Error())
				return err.Error()
			}
			r.step(s, "done", what)
			s++
		}
		r.step(s, "running", "")
		out, err := in.ops.App(ctx, installer.AppRequest{Op: "remove", App: a.ID, Purge: purge},
			func(line string) { r.detail(s, line) })
		// Whatever is left of it, its ports shut and its switch forgotten.
		if _, set := m.installed(a); !set {
			m.forget(a.ID)
		}
		if m.cfg.Gate != nil {
			m.cfg.Gate.Changed(ctx, a.Name+" removed", "")
		}
		if err != nil {
			r.step(s, "failed", err.Error())
			return err.Error()
		}
		r.step(s, "done", out)
		return ""
	})
}

func (m *appsModule) update(a apps.App, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	have, set := m.installed(a)
	if !set {
		return nil, a.Name + " is not installed"
	}
	if have.Ref == a.Ref() {
		return nil, a.Name + " is already " + a.Version
	}
	if apps.Ahead(a, have) {
		return nil, a.Name + " is already " + apps.ShownVersion(have.Version) + ", newer than " + a.Version
	}
	if _, pending := apps.UndoOf(m.cfg.DataRoot, a.ID); pending {
		return nil, a.Name + "'s last update can still be undone: keep it or undo it first"
	}
	if _, offered := apps.Certified(a, m.cfg.Arch); !offered {
		return nil, a.Name + " " + a.Version + " has not been certified on this kind of machine (" + m.cfg.Arch + ")"
	}
	return in.startApp(a, "update", actor.User, []string{"Downloading " + a.Name + " " + a.Version + " and moving to it"},
		func(r runner) string {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
			defer cancel()
			r.step(0, "running", "")
			// Its folders as its unit has them, read by the installer.
			out, err := in.ops.App(ctx, installer.AppRequest{Op: "setup", App: a.ID, Keep: true},
				func(line string) { r.detail(0, line) })
			if err != nil {
				r.step(0, "failed", err.Error())
				return err.Error()
			}
			r.step(0, "done", out)
			return ""
		})
}

/* unitsBehind is the installed apps whose unit is not as this panel
 * writes it, and why: one that takes the graphics chip whose unit does
 * not give it the machine's chip as it is now -- one appeared, went, or
 * moved (1.126.0) -- or one written before the image's own health check
 * was switched off (1.132.0, decision 177). Only at the recipe's own
 * image: a unit rewritten for one with an update waiting would update it
 * without being asked -- that one is rewritten when it is updated. */
func (m *appsModule) unitsBehind() []behindApp {
	now, nowGID := "", 0
	if g := m.cfg.FindGPU(); g != nil {
		now, nowGID = g.Path, g.GID
	}
	aaOn := m.cfg.AppArmorOn()
	var out []behindApp
	for _, a := range apps.All() {
		have, set := m.installed(a)
		/* At the image it runs, the recipe's or a newer one the person
		 * moved it to (1.212.0): the panel's fixes reach that one too. */
		if !set || have.Ref != apps.Effective(a, have).Ref() {
			continue
		}
		switch {
		/* The node, or its group (1.189.2): an update of the system can give
		 * "render" another number, and a unit adding the old one leaves the
		 * app unable to open the chip. A unit from before says no group, and
		 * is rewritten once. */
		case a.GPU && (have.GPU != now || (now != "" && have.GPUGID != nowGID)):
			out = append(out, behindApp{a, "Giving " + a.Name + " the graphics chip", "gpu"})
		case !have.NoImageHealth:
			out = append(out, behindApp{a, "Running " + a.Name + " without its image's own health check", "unit"})
		case !have.DNSWait:
			out = append(out, behindApp{a, "Having " + a.Name + " wait for the network's name servers at its start", "unit"})
		case len(a.StaleFiles) > 0 && !have.StaleCleared:
			out = append(out, behindApp{a, "Having " + a.Name + " clear what an unclean stop leaves behind", "unit"})
		/* The panel's AppArmor profile (1.192.1): Jellyfin died at its page
		 * under podman's on Debian 13. Once a start: a machine whose profile
		 * cannot be loaded keeps podman's, and the job says why. */
		case aaOn && have.AppArmor == "":
			out = append(out, behindApp{a, "Running " + a.Name + " under the panel's AppArmor profile", "unit"})
		/* An older profile's (1.192.2): set up again, the profile loaded as
		 * it is now -- 1.192.1's refused the stack as Debian 13 names it. */
		case aaOn && have.AppArmorRev != apps.AppArmorRev:
			out = append(out, behindApp{a, "Running " + a.Name + " under the panel's AppArmor profile as it is now", "unit"})
		case !aaOn && have.AppArmor != "":
			out = append(out, behindApp{a, "Running " + a.Name + " without AppArmor, which this machine no longer has", "unit"})
		}
	}
	return out
}

type behindApp struct {
	app          apps.App
	step, action string
}

/* followUnits rewrites those apps' units, a minute after the broker
 * starts: the installer's setup with what the unit has, so the app
 * restarts once, as the panel writes it now. An installed Jellyfin got
 * the chip this way at the panel's update (1.126.0); every app loses its
 * image's health check this way (1.132.0), and waits for the machine's
 * name servers at its start (1.137.0). */
func (m *appsModule) followUnits() {
	for _, b := range m.unitsBehind() {
		a := b.app
		done := make(chan struct{})
		_, busy := m.cfg.Installer.startApp(a, b.action, "the panel", []string{b.step},
			func(r runner) string {
				defer close(done)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				r.step(0, "running", "")
				out, err := m.cfg.Installer.ops.App(ctx, installer.AppRequest{Op: "setup", App: a.ID, Keep: true},
					func(line string) { r.detail(0, line) })
				if err != nil {
					r.step(0, "failed", err.Error())
					return err.Error()
				}
				r.step(0, "done", out)
				return ""
			})
		if busy != "" {
			m.cfg.Logger.Printf("apps: %s's unit waits for the next start: %s", a.Name, busy)
			continue
		}
		<-done
		m.cfg.Logger.Printf("apps: %s's unit is as this panel writes it now", a.Name)
	}
}

func (m *appsModule) move(a apps.App, folders map[string]string, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	have, set := m.installed(a)
	if !set {
		return nil, a.Name + " is not installed"
	}
	if len(folders) == 0 {
		return nil, "say which folder to change"
	}
	/* The rest as the unit has them. Not at the version this panel
	 * carries, if it is older: moving is not updating. */
	want := m.defaults(a)
	for id, p := range have.Folders {
		if a.HasFolder(id) {
			want[id] = p
		}
	}
	for id, p := range folders {
		want[id] = p
	}
	if err := a.CheckFolders(want); err != nil {
		return nil, err.Error()
	}
	if have.Ref != apps.Effective(a, have).Ref() {
		return nil, a.Name + " is " + have.Version + "; update it to " + a.Version + " first, then change its folders"
	}
	return in.startApp(a, "folders", actor.User, []string{"Moving " + a.Name + " to" + folderWords(folders)},
		func(r runner) string {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()
			r.step(0, "running", "")
			out, err := in.ops.App(ctx, installer.AppRequest{Op: "setup", App: a.ID, Folders: want},
				func(line string) { r.detail(0, line) })
			if err != nil {
				r.step(0, "failed", err.Error())
				return err.Error()
			}
			r.step(0, "done", out)
			return ""
		})
}

/* --- accounts ---------------------------------------------------------- */

// appAccount is a first account for an app's web page: a name and password, used once.
type appAccount struct {
	User     string `json:"user"`
	Password string `json:"password"`
}

var appUserRE = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

func (a *appAccount) check() error {
	if !appUserRE.MatchString(a.User) {
		return errors.New("the name is letters, digits and . _ @ -, at most 64")
	}
	if len(a.Password) < 10 || len(a.Password) > 256 {
		return errors.New("the password is 10 to 256 characters")
	}
	if strings.ContainsAny(a.Password, "\x00\n\r") {
		return errors.New("the password cannot have a line break in it")
	}
	return nil
}

/* shareMount mounts a share from another panel's NAS, installing
 * cifs-utils first where it is not: the panel installs what it needs, as
 * it does for a module. */
func (m *appsModule) shareMount(ctx context.Context, r installer.DiskRequest) map[string]any {
	in := m.cfg.Installer
	if in == nil {
		return map[string]any{"ok": false, "problem": "the installer is not available"}
	}
	out, err := in.ops.Disk(ctx, r, nil)
	if err != nil && strings.Contains(err.Error(), installer.ErrNoCIFS.Error()) {
		if aout, aerr := in.ops.Apt(ctx, installer.AptRequest{Kind: "install", Packages: []string{"cifs-utils"}}, nil); aerr != nil {
			return map[string]any{"ok": false, "problem": "cifs-utils, which mounts it, could not be installed: " + firstOf(aout, aerr)}
		}
		out, err = in.ops.Disk(ctx, r, nil)
	}
	if err != nil {
		return map[string]any{"ok": false, "problem": err.Error()}
	}
	return map[string]any{"ok": true, "at": filepath.Join(nas.MountRoot, r.Name), "said": out}
}

func firstOf(out string, err error) string {
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return err.Error()
}
