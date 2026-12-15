package server

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/nas"
)

/* The NAS module (1.115.0; design/appliances.md, decisions 93-99): the
 * disks, read here; formatted, mounted and ejected by the installer, as a
 * job -- the broker's sandbox reaches neither a disk nor systemd's units.
 * Each refusal is made here first, so the page hears it at once, and again
 * by the installer when it acts. */

// NASModule is the module's id.
const NASModule = "nas"

// NASConfig configures the NAS verbs.
type NASConfig struct {
	Roots     nas.Roots // the machine, read
	UnitDir   string    // where the mount units are: /etc/systemd/system
	AppUnits  string    // where the apps' units are: the same, unless a test says
	MountRoot string    // nas.MountRoot
	Installer *Installer
	Gate      *ModuleGate
	Logger    *log.Logger

	/* Tend is how often the disks are looked at for something to tend
	 * (mirror.go in the installer): the monthly checks' timers, a mirror
	 * with a disk missing, single copies. 0: never (the tests). */
	Tend time.Duration
	/* HalfWait is how long a mirror stays not mounted, with a disk of it
	 * here, before the installer mounts it from that disk alone: a slow
	 * disk at a start is waited for (review, 1.119.0). 3 minutes. */
	HalfWait time.Duration
	// NoteDir is the mirrors' notes (StateDir/mirrors); UdevRulesDir the rules (/etc/udev/rules.d).
	NoteDir      string
	UdevRulesDir string

	// Shares (1.116.0): the module's own state, Samba's configuration, the tools.
	StateDir  string   // /var/db/panel/nas: shares.json, logins.json, usermap, smbpasswd
	SmbConf   string   // /etc/samba/smb.conf
	Passwd    string   // /etc/passwd: the share accounts' uids
	Systemctl []string // replaced in tests
	Useradd   string
	Userdel   string
	Groupadd  string
	// Services are what runs while there is a share: Samba, and its announcer for Windows.
	Services []string
	// Off are what Samba's packages enable and the panel does not use: nmbd.
	Off []string
	/* Smbstatus and Smbcontrol end what an account has open over a share
	 * once it may no longer: disabled, deleted, a new password. */
	Smbstatus  []string
	Smbcontrol []string
}

type nasModule struct {
	cfg NASConfig
	// When each mirror was first seen not mounted (needTend).
	seenMu    sync.Mutex
	unmounted map[string]time.Time
	mu        sync.Mutex // the shares' state and Samba's files
	// dirty: the last apply left something undone; the next push tries again.
	dirty bool
	// The installer's last word on each btrfs disk's snapshots (nas_snapshots.go).
	snapMu sync.Mutex
	snaps  map[string]installer.SnapDisk
}

// RegisterNASVerbs installs nas.state, nas.format, nas.mount and nas.eject.
func RegisterNASVerbs(reg *Registry, cfg NASConfig) {
	if cfg.Roots.Sys == "" {
		cfg.Roots = nas.Machine
	}
	if cfg.UnitDir == "" {
		cfg.UnitDir = "/etc/systemd/system"
	}
	if cfg.AppUnits == "" {
		cfg.AppUnits = cfg.UnitDir
	}
	if cfg.MountRoot == "" {
		cfg.MountRoot = nas.MountRoot
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	sharesDefaults(&cfg)
	if cfg.NoteDir == "" {
		cfg.NoteDir = filepath.Join(cfg.StateDir, "mirrors")
	}
	if cfg.UdevRulesDir == "" {
		cfg.UdevRulesDir = "/run/udev/rules.d" // second review: gone at a restart
	}
	m := &nasModule{cfg: cfg}
	m.registerShares(reg)
	m.registerBackups(reg)   // other panels' backups, kept here (1.183.0)
	m.registerSnapshots(reg) // earlier versions (1.191.0)

	reg.Add(&Verb{
		/* The core reads the shares too (1.182.0): which another panel may
		 * ask for, and the one it is given. */
		Name: "nas.state", Module: NASModule, AlsoFor: []string{"core"}, HighVolume: true,
		Summary: "The disks: what is on them, which the machine runs from, which the panel mounts and how full.",
		Run:     func(ctx context.Context, req proto.Request) (any, error) { return m.state(), nil },
	})

	type diskArgs struct {
		Disk   string `json:"disk"`
		Part   string `json:"part"`
		Typed  string `json:"typed"`
		Name   string `json:"name"`
		Target string `json:"target"`
		Which  string `json:"which"`
	}
	parse := func(raw json.RawMessage) (diskArgs, error) {
		var a diskArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, proto.Errorf(proto.CodeBadArgs, "args must name a disk")
		}
		return a, nil
	}
	add := func(name, op, summary string, detail func(diskArgs) string) {
		reg.Add(&Verb{
			Name: name, Module: NASModule, Mutates: true, Sensitive: op == "format" || op == "mirror" || op == "replace" || op == "unmirror" || op == "unhold",
			Summary: summary,
			Validate: func(raw json.RawMessage) error {
				a, err := parse(raw)
				if err != nil {
					return err
				}
				return installer.DiskRequest{Op: op, Disk: a.Disk, Part: a.Part, Typed: a.Typed, Name: a.Name,
					Target: a.Target, Which: a.Which}.Check()
			},
			Detail: func(raw json.RawMessage) string {
				a, _ := parse(raw)
				return detail(a)
			},
			Run: func(ctx context.Context, req proto.Request) (any, error) {
				a, err := parse(req.Args)
				if err != nil {
					return nil, err
				}
				return jobResult(m.job(installer.DiskRequest{Op: op, Disk: a.Disk, Part: a.Part, Typed: a.Typed,
					Name: a.Name, Target: a.Target, Which: a.Which}, req.Actor))
			},
		})
	}
	add("nas.format", "format", "Format a disk with btrfs, and mount it at /srv/<name>: everything on it is erased.",
		func(a diskArgs) string { return "formatting /dev/" + a.Disk + " as " + a.Name })
	add("nas.mount", "mount", "Use a partition as it is, mounted at /srv/<name>.",
		func(a diskArgs) string { return "mounting /dev/" + a.Part + " as " + a.Name })
	add("nas.eject", "eject", "Unmount a disk the panel mounts, so it can be unplugged.",
		func(a diskArgs) string { return "ejecting " + a.Name })
	// Mirrors (1.119.0; decisions 111-115).
	add("nas.mirror", "mirror", "Make a btrfs disk the panel mounts into a mirror, with a second disk: that one is erased.",
		func(a diskArgs) string { return "mirroring " + a.Name + " onto /dev/" + a.Target })
	add("nas.replace", "replace", "Put a disk in place of a mirror's missing one: that disk is erased.",
		func(a diskArgs) string { return "replacing the missing disk of " + a.Name + " with /dev/" + a.Target })
	add("nas.unmirror", "unmirror", "Take a disk out of a mirror, leaving everything on the other.",
		func(a diskArgs) string { return "taking " + a.Which + " out of the mirror " + a.Name })
	add("nas.unhold", "unhold", "Mount a mirror from the disk here although its other disk was used alone last: what was written there is lost.",
		func(a diskArgs) string { return "mounting " + a.Name + " from the disk here" })
	add("nas.tryagain", "tryagain", "Try again the work on a mirror that stopped after three tries.",
		func(a diskArgs) string { return "trying " + a.Name + "'s work again" })
	if cfg.Tend > 0 {
		go m.tendLoop(cfg.Tend)
	}
}

func (c NASConfig) halfWait() time.Duration {
	if c.HalfWait > 0 {
		return c.HalfWait
	}
	return 3 * time.Minute
}

// taken are the names of the disks the panel mounts.
func (m *nasModule) taken() (map[string]bool, []nas.Mounted) {
	ms := nas.PanelMounts(m.cfg.UnitDir)
	out := map[string]bool{}
	for _, x := range ms {
		out[x.Name] = true
	}
	return out, ms
}

/* job checks a disk job, and starts it in the installer. */
func (m *nasModule) job(r installer.DiskRequest, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	disks, err := nas.Disks(m.cfg.Roots)
	if err != nil {
		return nil, "the disks could not be read: " + err.Error()
	}
	_, mounts := m.taken()
	var steps []string
	switch r.Op {
	case "format":
		if err := nas.CheckFormat(disks, r.Disk, r.Typed, r.Name, mounts); err != nil {
			return nil, err.Error()
		}
		steps = []string{"Erasing /dev/" + r.Disk + " and making a btrfs filesystem on it",
			"Mounting it at " + filepath.Join(m.cfg.MountRoot, r.Name)}
	case "mount":
		if err := nas.CheckMount(disks, r.Part, r.Name, mounts); err != nil {
			return nil, err.Error()
		}
		steps = []string{"Mounting /dev/" + r.Part + " at " + filepath.Join(m.cfg.MountRoot, r.Name)}
	case "eject":
		var at string
		for _, x := range mounts {
			if x.Name == r.Name {
				at = x.At
			}
		}
		if at == "" {
			return nil, "the panel does not mount a disk called " + r.Name
		}
		if who := m.appsOn(at); len(who) > 0 {
			return nil, strings.Join(who, " and ") + " keeps its data on " + r.Name + "; move it off first"
		}
		if _, pool, _, _ := m.mirrorFacts(r.Name); pool.Op != "" {
			return nil, r.Name + " is busy (" + pool.Op + "); wait for it to finish"
		}
		for _, sh := range m.load().Shares {
			if nas.Under(sh.Path, at) {
				return nil, "the share " + sh.Name + " is on " + r.Name + "; remove it first"
			}
		}
		steps = []string{"Unmounting " + at}
	case "unhold", "tryagain":
		if !m.unitMirrored(r.Name) {
			return nil, r.Name + " is not a mirror"
		}
		n := nas.ReadNote(m.cfg.NoteDir, r.Name)
		if r.Op == "unhold" && n.Held == "" {
			return nil, r.Name + " is not held"
		}
		if r.Op == "tryagain" && n.Stopped == "" {
			return nil, "nothing on " + r.Name + " stopped"
		}
		steps = []string{"Noting it, for the next look within a minute"}
	case "mirror", "replace", "unmirror":
		_, pool, mounted, used := m.mirrorFacts(r.Name)
		var err error
		switch r.Op {
		case "mirror":
			err = nas.CheckMirror(disks, r.Name, r.Target, r.Typed, mounts, pool, mounted, used)
			steps = []string{"Erasing /dev/" + r.Target + " and adding it to " + r.Name,
				"Copying everything onto both disks, in the background"}
		case "replace":
			err = nas.CheckReplace(disks, r.Name, r.Target, r.Typed, mounts, pool, mounted, used)
			steps = []string{"Erasing /dev/" + r.Target + " and adding it to " + r.Name,
				"Copying onto it what had one copy left, in the background"}
		default:
			keep := int64(0)
			for _, dev := range pool.Devices {
				if _, p, ok := nas.FindPart(disks, dev); ok && dev != r.Which {
					keep = p.Bytes
				}
			}
			err = nas.CheckUnmirror(r.Name, r.Which, r.Typed, mounts, pool, mounted, used, keep)
			steps = []string{"Putting everything of " + r.Name + " on one disk, in the background"}
		}
		if err != nil {
			return nil, err.Error()
		}
	}
	return in.startJobOf(Job{Module: NASModule, Disk: r.Name, Name: "the disk " + r.Name, Action: r.Op, By: actor.User}, steps,
		func(run runner) string {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			defer cancel()
			run.step(0, "running", "")
			out, err := in.ops.Disk(ctx, r, func(line string) { run.detail(0, line) })
			if err != nil {
				run.step(0, "failed", err.Error())
				return err.Error()
			}
			run.step(0, "done", "")
			for i := 1; i < len(steps); i++ {
				run.step(i, "done", out)
			}
			return ""
		})
}

/* appsOn names the apps that keep a folder, or their own data, under at:
 * read from their units, the record of both. */
func (m *nasModule) appsOn(at string) []string {
	out := []string{}
	entries, _ := os.ReadDir(m.cfg.AppUnits)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "panel-") || !strings.HasSuffix(e.Name(), ".service") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(m.cfg.AppUnits, e.Name()))
		if err != nil {
			continue
		}
		in, ok := apps.ReadUnit(string(b))
		if !ok {
			continue
		}
		paths := []string{in.Data}
		for _, p := range in.Folders {
			paths = append(paths, p)
		}
		for _, p := range paths {
			if p != "" && nas.Under(p, at) {
				name := in.ID
				if a, ok := apps.Get(in.ID); ok {
					name = a.Name
				}
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// state is what the page shows: every disk, and the panel's mounts.
func (m *nasModule) state() map[string]any {
	disks, err := nas.Disks(m.cfg.Roots)
	out := map[string]any{"disks": []any{}, "mounts": []any{}}
	if err != nil {
		out["problem"] = "the disks could not be read: " + err.Error()
		return out
	}
	taken, mounts := m.taken()
	byUUID := map[string]nas.Mounted{}
	for _, x := range mounts {
		byUUID[x.UUID] = x
	}
	ds := []any{}
	for _, d := range disks {
		parts := []any{}
		for _, p := range d.Parts {
			e := map[string]any{"name": p.Name, "bytes": p.Bytes, "fstype": p.FSType, "label": p.Label,
				"mounted": p.Mounted, "holders": p.Holders}
			if x, ok := byUUID[p.UUID]; ok && p.UUID != "" {
				e["panel"] = x.Name // mounted by the panel, as this name
			} else if _, ok := nas.Mountable[p.FSType]; ok && p.UUID != "" && p.Mounted == "" && !d.System &&
				len(p.Holders) == 0 {
				e["can_mount"] = true
				e["suggest"] = nas.SuggestName(p.Label, taken)
			}
			parts = append(parts, e)
		}
		ds = append(ds, map[string]any{"name": d.Name, "bytes": d.Bytes, "model": d.Model, "serial": d.Serial,
			"usb": d.USB, "removable": d.Removable, "system": d.System, "read_only": d.ReadOnly, "parts": parts,
			"holders": d.Holders,
			"suggest": nas.SuggestName("", taken)})
	}
	out["disks"] = ds
	ms := []any{}
	for _, x := range mounts {
		e := map[string]any{"name": x.Name, "at": x.At, "fstype": x.FSType, "writable": nas.Writable(x.FSType),
			"apps": m.appsOn(x.At)}
		var st syscall.Statfs_t
		mounted := false
		for _, d := range disks {
			for _, p := range d.Parts {
				if p.Mounted == x.At {
					mounted = true
				}
			}
		}
		e["mounted"] = mounted
		var usedNow int64
		if mounted && syscall.Statfs(x.At, &st) == nil {
			e["bytes"] = int64(st.Blocks) * int64(st.Bsize)
			e["free"] = int64(st.Bavail) * int64(st.Bsize)
			usedNow = int64(st.Blocks-st.Bfree) * int64(st.Bsize)
		}
		// Its mirror and its monthly check (1.119.0).
		for k, v := range m.mirrorState(x, disks, mounts, usedNow) {
			e[k] = v
		}
		// Its snapshots (1.191.0).
		if x.FSType == "btrfs" {
			e["snapshots"] = m.snapState(x)
		}
		ms = append(ms, e)
	}
	out["mounts"] = ms
	if in := m.cfg.Installer; in != nil {
		if j := in.Current(); j != nil && j.Module == NASModule {
			out["job"] = j
		}
	}
	m.shareState(out)
	return out
}
