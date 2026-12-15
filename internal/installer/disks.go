package installer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"panel/internal/apps"
	"panel/internal/durable"
	"panel/internal/install"
	"panel/internal/nas"
)

/* Disks: formatting, mounting and ejecting them (1.115.0; the NAS module,
 * design/appliances.md, decisions 93-99).
 *
 * Here, in the installer, because the broker's sandbox reaches neither a
 * disk's device file nor systemd's unit directory. Every refusal package
 * nas makes is made again here, at the moment of acting, from the machine
 * as it is now: what the broker checked a moment ago is not what is
 * plugged in now.
 *
 * A disk the panel mounts is a systemd mount unit it wrote
 * (/etc/systemd/system/srv-<name>.mount, mounting /srv/<name> by the
 * filesystem's UUID, nofail): the unit is the whole record, as an app's
 * unit is of its folders.
 */

// DiskRequest is one job on a disk.
type DiskRequest struct {
	Op    string `json:"op"`              // format, mount, eject, folder
	Disk  string `json:"disk,omitempty"`  // format: the disk, "sdb"
	Part  string `json:"part,omitempty"`  // mount: the partition, "sda1"
	Typed string `json:"typed,omitempty"` // format: what was typed to confirm it
	Name  string `json:"name"`            // the disk's name in the panel: /srv/<name>
	/* Folder (1.116.0): a folder made ready to share -- Path, on a disk
	 * the panel mounts; Write, whether any account may write to it. */
	Path  string `json:"path,omitempty"`
	Write bool   `json:"write,omitempty"`
	/* Mirrors (1.119.0): Target, the disk made the second of a mirror or
	 * put in place of a missing one ("sdb"); Which, the partition taken out
	 * of a mirror ("sdb1"), or "missing". */
	Target string `json:"target,omitempty"`
	Which  string `json:"which,omitempty"`
	/* A share from another panel's NAS (1.182.0; fleetshare.go): mounted
	 * at /srv/<Name> from //Server/Share, as User with Password, Write if
	 * it may. */
	Server   string `json:"server,omitempty"`
	Share    string `json:"share,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
	/* Snapshots (1.191.0): Snap, the snapshot ("@GMT-2026.10.17-12.00.00")
	 * a folder is listed from (snapls) or something restored from
	 * (restore); Path, what, relative to the disk's top. And a folder on
	 * the disk now, listed to choose one to share (ls, 1.215.0). */
	Snap string `json:"snap,omitempty"`
}

// Check is what is wrong with a request before anything is looked at.
func (r DiskRequest) Check() error {
	if r.Op == "folder" {
		if !nas.SharePath(r.Path) {
			return fmt.Errorf("%q is not a folder that can be shared", r.Path)
		}
		return nil
	}
	if r.Op == "tend" || r.Op == "snapshot" {
		return nil
	}
	if !nas.ValidName(r.Name) {
		return fmt.Errorf("%q is not a disk's name", r.Name)
	}
	dev := func(s string) bool {
		return s != "" && !strings.ContainsAny(s, "/. ") && len(s) < 32
	}
	switch r.Op {
	case "format":
		if !dev(r.Disk) {
			return errors.New("which disk?")
		}
	case "mount":
		if !dev(r.Part) {
			return errors.New("which partition?")
		}
	case "mirror", "replace":
		if !dev(r.Target) {
			return errors.New("which disk?")
		}
	case "unmirror":
		if r.Which != "missing" && !dev(r.Which) {
			return errors.New("which of its disks?")
		}
	case "unhold", "tryagain":
	case "eject", "unshare":
	case "ls":
		if err := nas.FolderPath(r.Path); err != nil {
			return err
		}
	case "snapls", "restore":
		if !nas.ValidSnap(r.Snap) {
			return errors.New("which snapshot?")
		}
		if err := nas.SnapPath(r.Path); err != nil {
			return err
		}
	case "share":
		switch {
		case !nas.ValidServer(r.Server):
			return fmt.Errorf("%q is not a server to mount from", r.Server)
		case nas.CheckShareName(r.Share) != nil:
			return fmt.Errorf("%q is not a share's name", r.Share)
		case !shareUserRE.MatchString(r.User):
			return fmt.Errorf("%q is not an account to open a share with", r.User)
		case r.Password == "" || len(r.Password) > 128 || strings.ContainsAny(r.Password, "\n\r\x00"):
			return errors.New("that is not a password to open a share with")
		}
	default:
		return fmt.Errorf("a disk is not asked to %q here", r.Op)
	}
	return nil
}

var shareUserRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,27}$`)

// DiskConfig is where the machine is read and what is run. Replaced in tests.
type DiskConfig struct {
	Roots     nas.Roots
	Dev       string // /dev
	UnitDir   string // /etc/systemd/system
	MountRoot string // nas.MountRoot
	Wipefs    string
	Sgdisk    string
	Partprobe string
	Udevadm   string
	MkfsBtrfs string
	Blkid     string
	Systemctl string
	Useradd   string
	Groupadd  string
	// Mirrors and the monthly checks (1.119.0; mirror.go).
	Btrfs      string
	SystemdRun string
	Mount      string
	ScrubDir   string
	// NoteDir is where each mirror's note is (nas.MirrorNote); UdevRulesDir where the rule for one missing a disk goes.
	NoteDir      string
	UdevRulesDir string
	/* ShareAccount, when set, is an existing account folders are made for
	 * instead of panel-nas: for tests, which must not add accounts to the
	 * machine they run on. */
	ShareAccount string
	// SharesFile is the NAS module's shares (1.116.0): a disk is not ejected under one.
	SharesFile string
	// Wait is how long a new partition may take to appear.
	Wait time.Duration
	// UsedOf is what is on a mounted filesystem; replaced in tests (mirror.go).
	UsedOf func(at string) int64
	/* Shares from other panels (1.182.0): where their passwords are kept,
	 * and the program that mounts them, whose absence says cifs-utils is
	 * not installed. */
	CredDir   string
	MountCIFS string
	/* Snapshots (1.191.0; snapshots.go): cp, which restores; and for
	 * tests, the clock, its zone and how full a disk is. */
	Cp     string
	Now    func() time.Time
	Loc    *time.Location
	SizeOf func(at string) (bytes, free int64)
}

func (c *DiskConfig) defaults() {
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	if c.Roots.Sys == "" {
		c.Roots = nas.Machine
	}
	def(&c.Dev, "/dev")
	def(&c.UnitDir, "/etc/systemd/system")
	def(&c.MountRoot, nas.MountRoot)
	def(&c.Wipefs, "wipefs")
	def(&c.Sgdisk, "sgdisk")
	def(&c.Partprobe, "partprobe")
	def(&c.Udevadm, "udevadm")
	def(&c.MkfsBtrfs, "mkfs.btrfs")
	def(&c.Blkid, "blkid")
	def(&c.Systemctl, "systemctl")
	def(&c.Useradd, "useradd")
	def(&c.Groupadd, "groupadd")
	def(&c.SharesFile, "/var/db/panel/nas/shares.json")
	def(&c.CredDir, nas.CredDir)
	def(&c.MountCIFS, "/sbin/mount.cifs")
	def(&c.Cp, "cp")
	if c.SizeOf == nil {
		c.SizeOf = sizeOf
	}
	if c.Wait == 0 {
		c.Wait = 15 * time.Second
	}
	c.mirrorDefaults()
}

// Disk formats, mounts or ejects a disk.
func (l *Local) Disk(ctx context.Context, r DiskRequest, progress func(string)) (string, error) {
	/* Browsing a snapshot only reads: not held up by a job -- a restore
	 * of a big folder -- running meanwhile. */
	if r.Op == "snapls" {
		if err := r.Check(); err != nil {
			return "", err
		}
		return snapList(l.cfg.Disks, r)
	}
	// Nor a folder listed to choose one to share (1.215.0).
	if r.Op == "ls" {
		if err := r.Check(); err != nil {
			return "", err
		}
		return folderList(l.cfg.Disks, r)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if progress == nil {
		progress = func(string) {}
	}
	if err := r.Check(); err != nil {
		return "", err
	}
	c := l.cfg.Disks
	switch r.Op {
	case "format":
		return l.formatDisk(ctx, c, r, progress)
	case "mount":
		return l.mountPart(ctx, c, r, progress)
	case "folder":
		return l.shareFolder(ctx, c, r, progress)
	case "mirror":
		return l.mirrorDisk(ctx, c, r, progress)
	case "replace":
		return l.replaceDisk(ctx, c, r, progress)
	case "unmirror":
		return l.unmirrorDisk(ctx, c, r, progress)
	case "tend":
		return l.tendDisks(ctx, c, progress)
	case "unhold", "tryagain":
		return l.noteOp(ctx, c, r)
	case "share":
		return l.mountShare(ctx, c, r, progress)
	case "unshare":
		return l.unmountShare(ctx, c, r, progress)
	case "snapshot":
		return l.snapshots(ctx, c)
	case "restore":
		return l.restoreSnap(ctx, c, r, progress)
	default:
		return l.ejectDisk(ctx, c, r, progress)
	}
}

func (l *Local) formatDisk(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	disks, err := nas.Disks(c.Roots)
	if err != nil {
		return "", err
	}
	if err := nas.CheckFormat(disks, r.Disk, r.Typed, r.Name, nas.PanelMounts(c.UnitDir)); err != nil {
		return "", err
	}
	d, _ := nas.Find(disks, r.Disk)
	dev := filepath.Join(c.Dev, d.Name)
	progress("clearing " + dev)
	// What is on its partitions first, then the disk's own signatures.
	for _, p := range d.Parts {
		if p.Name != d.Name {
			if out, err := l.run(ctx, c.Wipefs, "-a", filepath.Join(c.Dev, p.Name)); err != nil {
				return out, fmt.Errorf("clearing %s: %s", p.Name, firstLine(out, err))
			}
		}
	}
	for _, args := range [][]string{{c.Wipefs, "-a", dev}, {c.Sgdisk, "--zap-all", dev},
		{c.Sgdisk, "-n1:0:0", "-t1:8300", "-c1:" + r.Name, dev}} {
		if out, err := l.run(ctx, args[0], args[1:]...); err != nil {
			return out, fmt.Errorf("partitioning %s: %s", dev, firstLine(out, err))
		}
	}
	l.run(ctx, c.Partprobe, dev)
	l.run(ctx, c.Udevadm, "settle", "--timeout=10")
	part := filepath.Join(c.Dev, filepath.Base(install.PartName(d.Name, 1)))
	if !waitFor(ctx, part, c.Wait) {
		return "", fmt.Errorf("%s did not appear after partitioning %s", part, dev)
	}
	progress("making a btrfs filesystem on " + part)
	if out, err := l.run(ctx, c.MkfsBtrfs, "-f", "-L", r.Name, part); err != nil {
		return out, fmt.Errorf("formatting %s: %s", part, firstLine(out, err))
	}
	l.run(ctx, c.Udevadm, "settle", "--timeout=10")
	uuid, err := l.run(ctx, c.Blkid, "-s", "UUID", "-o", "value", part)
	if err != nil || uuid == "" {
		return uuid, fmt.Errorf("the new filesystem on %s has no UUID: %s", part, firstLine(uuid, err))
	}
	return l.mountUnit(ctx, c, r.Name, strings.TrimSpace(uuid), "btrfs", progress)
}

func (l *Local) mountPart(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	disks, err := nas.Disks(c.Roots)
	if err != nil {
		return "", err
	}
	if err := nas.CheckMount(disks, r.Part, r.Name, nas.PanelMounts(c.UnitDir)); err != nil {
		return "", err
	}
	_, p, _ := nas.FindPart(disks, r.Part)
	return l.mountUnit(ctx, c, r.Name, p.UUID, p.FSType, progress)
}

/* mountUnit writes the unit that mounts a filesystem at /srv/<name>, and
 * mounts it -- and if it does not mount, takes the unit away again, so a
 * failure leaves nothing behind that boots into it. */
func (l *Local) mountUnit(ctx context.Context, c DiskConfig, name, uuid, fstype string, progress func(string)) (string, error) {
	at := filepath.Join(c.MountRoot, name)
	if !nas.ValidUUID(uuid) {
		return "", fmt.Errorf("the filesystem's UUID %q is not one the panel puts in a unit", uuid)
	}
	/* Nothing there already: not a mount -- the check below would pass on
	 * it -- and not a unit of that name somebody else wrote, which would be
	 * overwritten and then, on a failure, deleted (review, 1.115.0). */
	if mountedAt(c, at) {
		return "", fmt.Errorf("something is already mounted at %s", at)
	}
	if _, err := os.Lstat(filepath.Join(c.UnitDir, nas.UnitName(name))); err == nil {
		return "", fmt.Errorf("%s is already there and the panel did not write it; nothing was changed",
			filepath.Join(c.UnitDir, nas.UnitName(name)))
	}
	if entries, err := os.ReadDir(at); err == nil && len(entries) > 0 {
		return "", fmt.Errorf("%s already has files in it, and a disk mounted there would hide them", at)
	}
	if err := os.MkdirAll(at, 0o755); err != nil {
		return "", err
	}
	unit := nas.UnitName(name)
	path := filepath.Join(c.UnitDir, unit)
	progress("mounting it at " + at)
	if err := durable.WriteFile(path, []byte(nas.MountUnit(name, at, uuid, fstype)), 0o644); err != nil {
		return "", err
	}
	undo := func() {
		l.run(context.WithoutCancel(ctx), c.Systemctl, "disable", "--now", unit)
		os.Remove(path)
		l.run(context.WithoutCancel(ctx), c.Systemctl, "daemon-reload")
	}
	if out, err := l.run(ctx, c.Systemctl, "daemon-reload"); err != nil {
		undo()
		return out, fmt.Errorf("systemd did not take the unit: %s", firstLine(out, err))
	}
	if out, err := l.run(ctx, c.Systemctl, "enable", "--now", unit); err != nil {
		undo()
		return out, fmt.Errorf("it did not mount: %s", firstLine(out, err))
	}
	if !mountedAt(c, at) {
		undo()
		return "", fmt.Errorf("it did not mount at %s", at)
	}
	if nas.Writable(fstype) {
		// Its top folder: everyone may look, root writes (the apps get
		// folders of their own in it when their data moves).
		os.Chmod(at, 0o755)
	}
	return "mounted at " + at, nil
}

func (l *Local) ejectDisk(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	var m *nas.Mounted
	for _, x := range nas.PanelMounts(c.UnitDir) {
		if x.Name == r.Name {
			x := x
			m = &x
		}
	}
	if m == nil {
		return "", fmt.Errorf("the panel does not mount a disk called %s", r.Name)
	}
	// Not while an app keeps anything on it (decision 95).
	if who := l.appsUsing(m.At); who != "" {
		return "", fmt.Errorf("%s keeps its data on %s; move it off first", who, r.Name)
	}
	// Nor while a share is on it (1.116.0).
	for _, sh := range readShares(c.SharesFile) {
		if nas.Under(sh.Path, m.At) {
			return "", fmt.Errorf("the share %s is on %s; remove it first", sh.Name, r.Name)
		}
	}
	// Nor while a mirror is being made or undone (1.119.0).
	if pool, ok := nas.PoolOf(c.Roots, m.UUID); ok && pool.Op != "" {
		return "", fmt.Errorf("%s is busy (%s); wait for it to finish", r.Name, pool.Op)
	}
	unit := nas.UnitName(r.Name)
	progress("unmounting " + m.At)
	if out, err := l.run(ctx, c.Systemctl, "disable", "--now", unit); err != nil {
		return out, fmt.Errorf("it could not be unmounted -- is something using it? %s", firstLine(out, err))
	}
	if mountedAt(c, m.At) {
		return "", fmt.Errorf("%s is still mounted; something is using it", m.At)
	}
	os.Remove(filepath.Join(c.UnitDir, unit))
	l.run(ctx, c.Systemctl, "daemon-reload")
	// What was remembered of it as a mirror goes with it (second review).
	os.Remove(nas.NotePath(c.NoteDir, r.Name))
	if rule := filepath.Join(c.UdevRulesDir, nas.DegradedRuleName(m.UUID)); fileExists(rule) {
		os.Remove(rule)
		l.run(ctx, c.Udevadm, "control", "--reload")
	}
	return "ejected; it can be unplugged", nil
}

/* appsUsing names an app that keeps a folder, or its own data, on the
 * disk mounted at at -- read from the apps' units, their record. */
func (l *Local) appsUsing(at string) string {
	dir := l.cfg.Apps.UnitDir
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "panel-") || !strings.HasSuffix(e.Name(), ".service") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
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
				title := in.ID
				if a, ok := l.cfg.Apps.Lookup(in.ID); ok {
					title = a.Name
				}
				return title
			}
		}
	}
	return ""
}

// mountedAt says whether something is mounted at path now.
func mountedAt(c DiskConfig, path string) bool { return nas.MountedAt(c.Roots.Proc, path) }

func waitFor(ctx context.Context, path string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// ErrNoCIFS is a share asked for where cifs-utils is not installed.
var ErrNoCIFS = errors.New("cifs-utils is not installed")

/* mountShare mounts another panel's share at /srv/<name> (1.182.0): its
 * password in a file of root's, a unit of the share's own kind, mounted
 * now and at every boot once the network is up. The same share asked
 * again is the one there; anything else at that name is not touched. A
 * mount that does not happen leaves nothing behind. */
func (l *Local) mountShare(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	if !fileExists(c.MountCIFS) {
		return "", ErrNoCIFS
	}
	at := filepath.Join(c.MountRoot, r.Name)
	unit := nas.UnitName(r.Name)
	path := filepath.Join(c.UnitDir, unit)
	for _, f := range nas.FleetShares(c.UnitDir) {
		if f.Name == r.Name && f.Server == r.Server && f.Share == r.Share && f.Write == r.Write && mountedAt(c, at) {
			return "already mounted at " + at, nil
		}
	}
	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("%s is already there; nothing was changed", path)
	}
	if mountedAt(c, at) {
		return "", fmt.Errorf("something is already mounted at %s", at)
	}
	if entries, err := os.ReadDir(at); err == nil && len(entries) > 0 {
		return "", fmt.Errorf("%s already has files in it, and a share mounted there would hide them", at)
	}
	if err := os.MkdirAll(at, 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(c.CredDir, 0o700); err != nil {
		return "", err
	}
	cred := filepath.Join(c.CredDir, r.Name+".cred")
	if err := durable.WriteFile(cred, []byte("username="+r.User+"\npassword="+r.Password+"\n"), 0o600); err != nil {
		return "", err
	}
	progress("mounting //" + r.Server + "/" + r.Share + " at " + at)
	if err := durable.WriteFile(path, []byte(nas.ShareUnit(r.Name, at, r.Server, r.Share, cred, r.Write)), 0o644); err != nil {
		os.Remove(cred)
		return "", err
	}
	undo := func() {
		l.run(context.WithoutCancel(ctx), c.Systemctl, "disable", "--now", unit)
		os.Remove(path)
		os.Remove(cred)
		l.run(context.WithoutCancel(ctx), c.Systemctl, "daemon-reload")
	}
	if out, err := l.run(ctx, c.Systemctl, "daemon-reload"); err != nil {
		undo()
		return out, fmt.Errorf("systemd did not take the unit: %s", firstLine(out, err))
	}
	if out, err := l.run(ctx, c.Systemctl, "enable", "--now", unit); err != nil {
		undo()
		return out, fmt.Errorf("it did not mount: %s", firstLine(out, err))
	}
	if !mountedAt(c, at) {
		undo()
		return "", fmt.Errorf("it did not mount at %s", at)
	}
	return "mounted at " + at, nil
}

/* unmountShare takes another panel's share away again -- not while an app
 * keeps a folder on it. */
func (l *Local) unmountShare(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	var f *nas.FleetShare
	for _, x := range nas.FleetShares(c.UnitDir) {
		if x.Name == r.Name {
			x := x
			f = &x
		}
	}
	if f == nil {
		return "", fmt.Errorf("the panel does not mount a share called %s", r.Name)
	}
	if who := l.appsUsing(f.At); who != "" {
		return "", fmt.Errorf("%s keeps a folder on %s; give it another first", who, f.Share)
	}
	unit := nas.UnitName(r.Name)
	progress("unmounting " + f.At)
	if out, err := l.run(ctx, c.Systemctl, "disable", "--now", unit); err != nil {
		return out, fmt.Errorf("it could not be unmounted -- is something using it? %s", firstLine(out, err))
	}
	if mountedAt(c, f.At) {
		return "", fmt.Errorf("%s is still mounted; something is using it", f.At)
	}
	os.Remove(filepath.Join(c.UnitDir, unit))
	os.Remove(filepath.Join(c.CredDir, r.Name+".cred"))
	os.Remove(f.At)
	l.run(ctx, c.Systemctl, "daemon-reload")
	return "unmounted", nil
}
