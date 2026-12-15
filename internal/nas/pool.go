package nas

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

/* Mirrors (1.119.0; design/appliances.md, decisions 111-115).
 *
 * A mirror is one btrfs filesystem on two disks, every block on both
 * (RAID1). It is made from a disk the panel already mounts by adding a
 * second and converting -- nothing is moved off or formatted on the first.
 * Everything the page says about one is read here, from the kernel's own
 * account of a mounted btrfs in /sys/fs/btrfs/<fsid>: which disks are in
 * it, whether one is missing, how much is held twice yet, what long
 * operation is running, and the errors each disk has had. No tool is run,
 * and the broker's sandbox reads /sys already.
 *
 *   devices/<sdb1>                  a disk in it, present
 *   devinfo/<devid>/missing         1 for a disk it should have and has not
 *   devinfo/<devid>/error_stats     write_errs, read_errs, corruption_errs...
 *   allocation/data/<profile>/      raid1, single, dup: used_bytes in each
 *   exclusive_operation             none, balance, device add, device remove...
 */

// Pool is a mounted btrfs filesystem, as the kernel tells it.
type Pool struct {
	UUID string `json:"uuid"`
	// Devices are the partitions present in it ("sda1", "sdb1").
	Devices []string `json:"devices"`
	// Missing is how many it should have and has not.
	Missing int `json:"missing"`
	// Members is how many it should have: the kernel's devinfo/.
	Members int `json:"members"`
	// Op is the long operation running on it, "" for none: balance,
	// device add, device remove, device replace, resize.
	Op string `json:"op,omitempty"`
	/* Twice and Once are what is held on two disks (raid1) and on one
	 * (single, dup) -- data, and its metadata and system chunks, which a
	 * mirror needs on both as much (review, 1.119.0): converting a disk
	 * into a mirror moves the one into the other, and a mirror that was
	 * mounted with a disk missing writes new chunks once. */
	Twice int64 `json:"twice"`
	Once  int64 `json:"once"`
	// Errors are the errors its disks have had since they were made, summed.
	Errors int64 `json:"errors"`
}

// Mirrored says whether it is meant to be a mirror: two disks, or one and a missing.
func (p Pool) Mirrored() bool { return p.Members >= 2 || len(p.Devices) >= 2 }

// Paused says a conversion was paused (by a restart, or by hand): it is resumed.
func (p Pool) Paused() bool { return p.Op == "balance paused" }

// Copied is how much of its data is on both disks, in percent.
func (p Pool) Copied() int {
	if p.Twice+p.Once == 0 {
		return 100
	}
	return int(p.Twice * 100 / (p.Twice + p.Once))
}

// PoolOf is the mounted btrfs filesystem with this UUID, if it is mounted.
func PoolOf(r Roots, uuid string) (Pool, bool) {
	if !uuidRE.MatchString(uuid) {
		return Pool{}, false
	}
	base := filepath.Join(r.Sys, "fs", "btrfs", uuid)
	if _, err := os.Stat(base); err != nil {
		return Pool{}, false
	}
	p := Pool{UUID: uuid, Devices: []string{}}
	if entries, err := os.ReadDir(filepath.Join(base, "devices")); err == nil {
		for _, e := range entries {
			p.Devices = append(p.Devices, e.Name())
		}
	}
	sort.Strings(p.Devices)
	flagged := 0
	if entries, err := os.ReadDir(filepath.Join(base, "devinfo")); err == nil {
		for _, e := range entries {
			p.Members++
			d := filepath.Join(base, "devinfo", e.Name())
			if read(d, "missing") == "1" {
				flagged++
			}
			for _, line := range strings.Split(read(d, "error_stats"), "\n") {
				if f := strings.Fields(line); len(f) == 2 {
					n, _ := strconv.ParseInt(f[1], 10, 64)
					p.Errors += n
				}
			}
		}
	}
	/* Missing: the members it should have, less those present. A disk
	 * plugged back in while it was mounted without it can have its flag
	 * cleared and still not be in use (review, 1.119.0). */
	p.Missing = p.Members - len(p.Devices)
	if p.Missing < flagged {
		p.Missing = flagged
	}
	if p.Missing < 0 {
		p.Missing = 0
	}
	if op := read(base, "exclusive_operation"); op != "" && op != "none" {
		p.Op = op
	}
	for _, kind := range []string{"data", "metadata", "system"} {
		alloc := filepath.Join(base, "allocation", kind)
		entries, err := os.ReadDir(alloc)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			n, _ := strconv.ParseInt(read(filepath.Join(alloc, e.Name()), "used_bytes"), 10, 64)
			switch e.Name() {
			case "raid1", "raid1c3", "raid1c4", "raid10":
				p.Twice += n
			case "single", "dup":
				p.Once += n
			}
		}
	}
	return p, true
}

// --- what is remembered of a mirror between looks (review, 1.119.0) -------

/* MirrorNote is what the installer remembers of a mirror, in
 * <dir>/<name>.json, and the broker reads for the page:
 *
 *   - which of its disks it was mounted from alone, so it is never mounted
 *     from the other alone afterwards: the two halves would each go on
 *     without the other, and putting them together would lose one's writes;
 *   - that it was, so every file is checked once both are back: what was
 *     written meanwhile has its second copy stale until then;
 *   - a disk being taken out, or put in, whose work in the background is
 *     taken up again after a restart;
 *   - and how often that work started and came to nothing, to stop trying
 *     after three and say so, rather than every minute for ever. */
type MirrorNote struct {
	AloneFrom string    `json:"alone_from,omitempty"` // the UUIDSub of the disk it was mounted from alone
	AloneAt   time.Time `json:"alone_at,omitempty"`
	Recheck   bool      `json:"recheck,omitempty"` // a disk was missing while it was used
	// RecheckAt is when that check was started; it is done when its result is newer and finished.
	RecheckAt time.Time `json:"recheck_at,omitempty"`
	/* Unmirror is the disk being taken out: "missing", or "sub:" and its
	 * btrfs device UUID -- not its kernel name, which another disk can have
	 * after a restart (review, 1.119.0). */
	Unmirror string `json:"unmirror,omitempty"`
	Replace  bool   `json:"replace,omitempty"` // a new disk taking the missing one's place
	// Back is a disk of it plugged in again while it was used without it: taken back at the next start.
	Back    string `json:"back,omitempty"`
	Tries   int    `json:"tries,omitempty"`
	Work    string `json:"work,omitempty"` // what was tried: convert, remove, resume
	Stopped string `json:"stopped,omitempty"`
	Held    string `json:"held,omitempty"` // why it is not mounted from the disk here
}

// MaxTries is how many times background work is started before giving up.
const MaxTries = 3

// NotePath is where a mirror's note is.
func NotePath(dir, name string) string { return filepath.Join(dir, name+".json") }

// ReadNote is a mirror's note; empty when there is none.
func ReadNote(dir, name string) MirrorNote {
	var n MirrorNote
	if b, err := os.ReadFile(NotePath(dir, name)); err == nil {
		json.Unmarshal(b, &n)
	}
	return n
}

/* DegradedRule is the udev rule that lets systemd mount a mirror with a disk
 * missing: 64-btrfs.rules holds a btrfs's disks back from systemd until all
 * are there, and a mount made by hand beside a unit bound to that device is
 * unmounted again by systemd (review, 1.119.0). It names the one disk the
 * mirror is mounted from -- never the filesystem, which both disks carry --
 * and goes in /run/udev/rules.d, which a restart empties: at a start systemd
 * waits for both disks again, and only the panel, after three minutes and
 * from the disk it remembers, mounts it with one (second review). */
func DegradedRule(fsid, sub string) string {
	return "# Written by the panel's NAS module: a disk of this mirror is missing, and it is mounted from this one.\n" +
		`SUBSYSTEM=="block", ENV{ID_FS_UUID}=="` + fsid + `", ENV{ID_FS_UUID_SUB}=="` + sub + `", ENV{SYSTEMD_READY}="1"` + "\n"
}

/* UnmirrorPart is the partition a note's disk being taken out is now, by
 * its btrfs device UUID: "missing" for the one missing, or when it is not
 * here any more (it is then the one missing). */
func (n MirrorNote) UnmirrorPart(disks []Disk) string {
	if n.Unmirror == "" || n.Unmirror == "missing" {
		return n.Unmirror
	}
	sub := strings.TrimPrefix(n.Unmirror, "sub:")
	for _, d := range disks {
		for _, p := range d.Parts {
			if sub != "" && p.UUIDSub == sub {
				return p.Name
			}
		}
	}
	return "missing"
}

/* RecheckDue says whether the check after a disk was missing should be
 * started (again), and whether it is done: done when a finished result is
 * newer than its start; due when it never started, or its result after the
 * start says it stopped, or two days passed with none (second review: a
 * check marked done as it started, and then cut short, was never run). */
func RecheckDue(n MirrorNote, s Scrub, have bool, now time.Time) (due, done bool) {
	if !n.Recheck {
		return false, false
	}
	if n.RecheckAt.IsZero() {
		return true, false
	}
	if have && s.At.After(n.RecheckAt) {
		switch s.State {
		case "finished":
			return false, true
		case "running":
			return false, false
		default:
			return true, false
		}
	}
	return now.Sub(n.RecheckAt) > 48*time.Hour, false
}

// DegradedRuleName is its file's name, after 64-btrfs.rules.
func DegradedRuleName(fsid string) string { return "65-panel-mirror-" + fsid + ".rules" }

// --- the mount unit of a mirror -------------------------------------------

/* MirrorOptions are a mirror's mount options: degraded, so that with one
 * disk missing it is mounted all the same from the other (decision 113);
 * with both there, degraded changes nothing. */
func MirrorOptions() string { return Options("btrfs") + ",degraded" }

// UnitMirrored says whether a mount unit's text mounts a mirror.
func UnitMirrored(unit string) bool {
	for _, line := range strings.Split(unit, "\n") {
		if strings.HasPrefix(line, "Options=") {
			for _, o := range strings.Split(strings.TrimPrefix(line, "Options="), ",") {
				if o == "degraded" {
					return true
				}
			}
		}
	}
	return false
}

/* WithOptions is a mount unit's text with its options replaced: a disk
 * that becomes a mirror, or stops being one, keeps its unit otherwise. */
func WithOptions(unit, options string) string {
	lines := strings.Split(unit, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "Options=") {
			lines[i] = "Options=" + options
		}
	}
	return strings.Join(lines, "\n")
}

// --- the monthly check (decision 114) --------------------------------------

/* ScrubService and ScrubTimer are the units that check a btrfs disk every
 * month: every block read, its checksum compared, and a damaged copy put
 * right from the other disk of a mirror. The result is written where the
 * broker reads it (ScrubResult). One template each, an instance per disk:
 * panel-scrub@<name>.timer. */
const (
	ScrubTemplate = "panel-scrub@.service"
	ScrubTimerT   = "panel-scrub@.timer"
)

// ScrubTimerUnit is the timer unit of a disk's check.
func ScrubTimerUnit(name string) string { return "panel-scrub@" + name + ".timer" }

// ScrubService is the service a disk's check runs as.
func ScrubService(btrfs, mountRoot, resultDir string) string {
	return UnitHeader + "monthly check\n" +
		"# Written by the panel's NAS module (1.119.0).\n" +
		"[Unit]\n" +
		"Description=panel: checking every file on the disk %i\n" +
		"ConditionPathIsMountPoint=" + mountRoot + "/%i\n\n" +
		"[Service]\n" +
		"Type=oneshot\n" +
		"Nice=19\n" +
		"IOSchedulingClass=idle\n" +
		// -B: wait, and print the result; -R: the counts as they are.
		"ExecStart=" + btrfs + " scrub start -B -R " + mountRoot + "/%i\n" +
		"StandardOutput=truncate:" + resultDir + "/%i.txt\n" +
		"StandardError=journal\n"
}

// ScrubTimer is when the checks run: the first Sunday of the month, at night.
func ScrubTimer() string {
	return UnitHeader + "monthly check\n" +
		"# Written by the panel's NAS module (1.119.0).\n" +
		"[Unit]\n" +
		"Description=panel: the monthly check of the disk %i\n\n" +
		"[Timer]\n" +
		"OnCalendar=Sun *-*-01..07 03:00:00\n" +
		// Missed (the machine was off): run at the next start.
		"Persistent=true\n" +
		"RandomizedDelaySec=30min\n\n" +
		"[Install]\n" +
		"WantedBy=timers.target\n"
}

// Scrub is the last check of a disk, as its result file says.
type Scrub struct {
	At time.Time `json:"at"`
	// State: running, finished, interrupted (it stopped before the end), unreadable.
	State string `json:"state"`
	// Errors found; Corrected put right from the other copy; Uncorrectable not.
	Errors        int64 `json:"errors"`
	Corrected     int64 `json:"corrected"`
	Uncorrectable int64 `json:"uncorrectable"`
}

var scrubCountRE = regexp.MustCompile(`^\s*([a-z_]+):\s+(\d+)\s*$`)

/* ScrubResult reads a disk's last check. The service empties the file as
 * it starts and btrfs writes it as it ends, so an empty file is a check
 * running -- or one that was stopped, once it is older than a day. */
func ScrubResult(path string, now time.Time) (Scrub, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return Scrub{}, false
	}
	s := Scrub{At: fi.ModTime()}
	if fi.Size() == 0 {
		s.State = "running"
		if now.Sub(fi.ModTime()) > 24*time.Hour {
			s.State = "interrupted"
		}
		return s, true
	}
	f, err := os.Open(path)
	if err != nil {
		return Scrub{}, false
	}
	defer f.Close()
	counts := map[string]int64{}
	status := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if m := scrubCountRE.FindStringSubmatch(line); m != nil {
			n, _ := strconv.ParseInt(m[2], 10, 64)
			counts[m[1]] += n
			continue
		}
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && strings.EqualFold(strings.TrimSpace(k), "status") {
			status = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if len(counts) == 0 {
		s.State = "unreadable"
		return s, true
	}
	s.Errors = counts["read_errors"] + counts["csum_errors"] + counts["verify_errors"] + counts["super_errors"]
	s.Corrected = counts["corrected_errors"]
	s.Uncorrectable = counts["uncorrectable_errors"]
	s.State = "finished"
	if status != "" && status != "finished" {
		s.State = "interrupted"
	}
	return s, true
}

// --- refusals --------------------------------------------------------------

/* checkTarget refuses a disk as the second of a mirror, or as the new disk
 * in place of a missing one: it is erased, so the checks are formatting's,
 * and what was typed is its name. */
func checkTarget(disks []Disk, target, typed string, panel []Mounted) (Disk, error) {
	d, ok := Find(disks, target)
	switch {
	case !ok:
		return d, errorf("there is no disk %s here", target)
	case d.System:
		return d, errorf("%s is the disk this machine runs from, and is never used for anything here", d.Path())
	case len(d.held()) > 0:
		return d, errorf("%s is in use by %s (an encrypted, LVM or RAID volume)", d.Path(), strings.Join(d.held(), ", "))
	case d.ReadOnly:
		return d, errorf("%s is read-only", d.Path())
	case d.Bytes < 1<<30:
		return d, errorf("%s is too small to hold anything worth keeping", d.Path())
	}
	for _, p := range d.Parts {
		if p.Mounted != "" {
			return d, errorf("%s is in use (mounted at %s); eject it first", p.Path(), p.Mounted)
		}
		if p.InBtrfs {
			return d, errorf("%s is a disk of a btrfs in use", p.Path())
		}
		if m, ok := panelFor(panel, p.UUID); ok {
			return d, errorf("%s is the panel's disk %s already", p.Path(), m.Name)
		}
	}
	if t := strings.TrimPrefix(strings.TrimSpace(typed), "/dev/"); t != d.Name {
		return d, errorf("that does not match %s, so nothing was done", d.Name)
	}
	return d, nil
}

/* Fits says whether a disk of size bytes holds used bytes of data, with a
 * twentieth spare: btrfs needs room to work in (decision 115). */
func Fits(bytes, used int64) bool { return used <= bytes-bytes/20 }

/* CheckMirror refuses making the panel's disk name into a mirror with the
 * disk target, or returns nil. used is what is on it now. */
func CheckMirror(disks []Disk, name, target, typed string, panel []Mounted, pool Pool, mounted bool, used int64) error {
	m, ok := find(panel, name)
	switch {
	case !ok:
		return errorf("the panel does not mount a disk called %s", name)
	case m.FSType != "btrfs":
		return errorf("%s is %s; only a btrfs disk can be mirrored -- format one, or move what is on it", name, m.FSType)
	case !mounted:
		return errorf("%s is not plugged in", name)
	case pool.Mirrored():
		return errorf("%s is a mirror already", name)
	case pool.Op != "":
		return errorf("%s is busy (%s); wait for it to finish", name, pool.Op)
	}
	d, err := checkTarget(disks, target, typed, panel)
	if err != nil {
		return err
	}
	if !Fits(d.Bytes, used) {
		return errorf("%s holds %s and %s has %s: what is on it does not fit", name, Size(used), d.Path(), Size(d.Bytes))
	}
	return nil
}

/* CheckReplace refuses putting target in place of the missing disk of the
 * mirror name, or returns nil. */
func CheckReplace(disks []Disk, name, target, typed string, panel []Mounted, pool Pool, mounted bool, used int64) error {
	_, ok := find(panel, name)
	switch {
	case !ok:
		return errorf("the panel does not mount a disk called %s", name)
	case !mounted:
		return errorf("%s is not mounted", name)
	case pool.Missing == 0:
		return errorf("no disk of %s is missing", name)
	case len(pool.Devices) == 0:
		return errorf("%s has no disk left to copy from", name)
	case pool.Op != "":
		return errorf("%s is busy (%s); wait for it to finish", name, pool.Op)
	}
	d, err := checkTarget(disks, target, typed, panel)
	if err != nil {
		return err
	}
	if !Fits(d.Bytes, used) {
		return errorf("%s holds %s and %s has %s: what is on it does not fit", name, Size(used), d.Path(), Size(d.Bytes))
	}
	return nil
}

/* CheckUnmirror refuses taking a disk out of the mirror name -- leaving
 * its files on the other alone -- or returns nil. which is the partition
 * taken out ("sdb1"), or "missing" for the disk that is gone; typed is the
 * mirror's name. keep is the size of the disk that stays. */
func CheckUnmirror(name, which, typed string, panel []Mounted, pool Pool, mounted bool, used, keep int64) error {
	_, ok := find(panel, name)
	switch {
	case !ok:
		return errorf("the panel does not mount a disk called %s", name)
	case !mounted:
		return errorf("%s is not mounted", name)
	case !pool.Mirrored():
		return errorf("%s is not a mirror", name)
	case pool.Op != "":
		return errorf("%s is busy (%s); wait for it to finish", name, pool.Op)
	case strings.TrimSpace(typed) != name:
		return errorf("that does not match %s, so nothing was done", name)
	}
	if which == "missing" {
		if pool.Missing == 0 {
			return errorf("no disk of %s is missing", name)
		}
		return nil
	}
	if pool.Missing > 0 {
		return errorf("a disk of %s is missing: only that one can be taken out now", name)
	}
	found := false
	for _, d := range pool.Devices {
		found = found || d == which
	}
	if !found {
		return errorf("%s is not a disk of %s", which, name)
	}
	if !Fits(keep, used) {
		return errorf("%s holds %s, which does not fit on the disk that would stay", name, Size(used))
	}
	return nil
}

func errorf(format string, a ...any) error { return fmt.Errorf(format, a...) }

func find(panel []Mounted, name string) (Mounted, bool) {
	for _, m := range panel {
		if m.Name == name {
			return m, true
		}
	}
	return Mounted{}, false
}

// Size is a number of bytes as a person reads it: 234G.
func Size(n int64) string {
	units := []string{"B", "K", "M", "G", "T", "P"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if f < 10 && i > 0 {
		return strconv.FormatFloat(f, 'f', 1, 64) + units[i]
	}
	return strconv.FormatFloat(f, 'f', 0, 64) + units[i]
}
