package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"panel/internal/durable"
	"panel/internal/install"
	"panel/internal/nas"
)

/* Mirrors (1.119.0; design/appliances.md, decisions 111-115).
 *
 * Making one: the second disk is erased and given one partition, added to
 * the btrfs the panel already mounts, and the filesystem is converted to
 * RAID1 in the background -- `btrfs balance --bg`, which the kernel runs
 * on and the page follows in /sys. Nothing on the first disk moves or is
 * formatted.
 *
 * Replacing a missing disk: the new one is added, and `btrfs device remove
 * missing` copies onto it what had only one copy left; long, so in a unit
 * of its own (systemd-run), as is taking a disk out of a mirror, which is
 * a conversion back to one copy and then removing the disk.
 *
 * Tending (Op "tend"), asked for by the broker when it sees something to
 * do: the monthly checks' units for every btrfs disk (decision 114), a
 * mirror mounted from the disk that is left when the other is missing
 * (decision 113) -- systemd's own mount waits for every disk of a btrfs and
 * gives up -- a mirror's unit options following what it is, and what was
 * written once while a disk was missing copied onto both again.
 */

func (c *DiskConfig) mirrorDefaults() {
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(&c.Btrfs, "/usr/bin/btrfs")
	def(&c.SystemdRun, "systemd-run")
	def(&c.Mount, "mount")
	def(&c.ScrubDir, "/var/db/panel/nas/scrub")
	def(&c.NoteDir, "/var/db/panel/nas/mirrors")
	// Runtime rules: emptied at every start (second review).
	def(&c.UdevRulesDir, "/run/udev/rules.d")
	if c.UsedOf == nil {
		c.UsedOf = used
	}
}

// panelMount is the panel's disk called name, with its unit's path.
func panelMount(c DiskConfig, name string) (nas.Mounted, string, bool) {
	for _, m := range nas.PanelMounts(c.UnitDir) {
		if m.Name == name {
			return m, filepath.Join(c.UnitDir, nas.UnitName(name)), true
		}
	}
	return nas.Mounted{}, "", false
}

// used is what is on the filesystem mounted at at.
func used(at string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(at, &st) != nil {
		return 0
	}
	return int64(st.Blocks-st.Bfree) * int64(st.Bsize)
}

/* partitionWhole erases a disk and gives it one partition, labelled; the
 * partition's device file. As formatting does, partitions first. */
func (l *Local) partitionWhole(ctx context.Context, c DiskConfig, d nas.Disk, label string, progress func(string)) (string, error) {
	dev := filepath.Join(c.Dev, d.Name)
	progress("clearing " + dev)
	for _, p := range d.Parts {
		if p.Name != d.Name {
			if out, err := l.run(ctx, c.Wipefs, "-a", filepath.Join(c.Dev, p.Name)); err != nil {
				return "", fmt.Errorf("clearing %s: %s", p.Name, firstLine(out, err))
			}
		}
	}
	for _, args := range [][]string{{c.Wipefs, "-a", dev}, {c.Sgdisk, "--zap-all", dev},
		{c.Sgdisk, "-n1:0:0", "-t1:8300", "-c1:" + label, dev}} {
		if out, err := l.run(ctx, args[0], args[1:]...); err != nil {
			return "", fmt.Errorf("partitioning %s: %s", dev, firstLine(out, err))
		}
	}
	l.run(ctx, c.Partprobe, dev)
	l.run(ctx, c.Udevadm, "settle", "--timeout=10")
	part := filepath.Join(c.Dev, filepath.Base(install.PartName(d.Name, 1)))
	if !waitFor(ctx, part, c.Wait) {
		return "", fmt.Errorf("%s did not appear after partitioning %s", part, dev)
	}
	return part, nil
}

// setOptions rewrites a mount unit's options, and has systemd read it again.
func (l *Local) setOptions(ctx context.Context, c DiskConfig, unitPath, options string) error {
	b, err := os.ReadFile(unitPath)
	if err != nil {
		return err
	}
	next := nas.WithOptions(string(b), options)
	if next == string(b) {
		return nil
	}
	if err := durable.WriteFile(unitPath, []byte(next), 0o644); err != nil {
		return err
	}
	l.run(ctx, c.Systemctl, "daemon-reload")
	return nil
}

func (l *Local) mirrorDisk(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	disks, err := nas.Disks(c.Roots)
	if err != nil {
		return "", err
	}
	m, unit, ok := panelMount(c, r.Name)
	if !ok {
		return "", fmt.Errorf("the panel does not mount a disk called %s", r.Name)
	}
	pool, mounted := nas.PoolOf(c.Roots, m.UUID)
	mounted = mounted && mountedAt(c, m.At)
	if err := nas.CheckMirror(disks, r.Name, r.Target, r.Typed, nas.PanelMounts(c.UnitDir), pool, mounted, c.UsedOf(m.At)); err != nil {
		return "", err
	}
	d, _ := nas.Find(disks, r.Target)
	part, err := l.partitionWhole(ctx, c, d, r.Name+"-mirror", progress)
	if err != nil {
		return "", err
	}
	progress("adding " + part + " to " + r.Name)
	if out, err := l.run(ctx, c.Btrfs, "device", "add", "-f", part, m.At); err != nil {
		return out, fmt.Errorf("adding %s to %s: %s", part, r.Name, firstLine(out, err))
	}
	l.settleBtrfs(ctx, c, part)
	// From here it is a mirror in the making: mounted with a disk missing, too.
	if err := l.setOptions(ctx, c, unit, nas.MirrorOptions()); err != nil {
		return "", err
	}
	l.saveNote(c, r.Name, nas.MirrorNote{Work: "convert", Tries: 1})
	progress("copying everything onto both disks, in the background")
	if out, err := l.run(ctx, c.Btrfs, "balance", "start", "--bg", "-dconvert=raid1", "-mconvert=raid1", m.At); err != nil {
		/* The disk is in, holding nothing yet: tending starts the copy
		 * again when it sees data on one disk only. */
		return out, fmt.Errorf("the copying did not start: %s", firstLine(out, err))
	}
	return "both disks are in; the copying goes on in the background", nil
}

func (l *Local) replaceDisk(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	disks, err := nas.Disks(c.Roots)
	if err != nil {
		return "", err
	}
	m, unit, ok := panelMount(c, r.Name)
	if !ok {
		return "", fmt.Errorf("the panel does not mount a disk called %s", r.Name)
	}
	pool, mounted := nas.PoolOf(c.Roots, m.UUID)
	mounted = mounted && mountedAt(c, m.At)
	if err := nas.CheckReplace(disks, r.Name, r.Target, r.Typed, nas.PanelMounts(c.UnitDir), pool, mounted, c.UsedOf(m.At)); err != nil {
		return "", err
	}
	d, _ := nas.Find(disks, r.Target)
	part, err := l.partitionWhole(ctx, c, d, r.Name+"-mirror", progress)
	if err != nil {
		return "", err
	}
	progress("adding " + part + " to " + r.Name)
	if out, err := l.run(ctx, c.Btrfs, "device", "add", "-f", part, m.At); err != nil {
		return out, fmt.Errorf("adding %s to %s: %s", part, r.Name, firstLine(out, err))
	}
	l.settleBtrfs(ctx, c, part)
	l.setOptions(ctx, c, unit, nas.MirrorOptions())
	/* Noted first: a restart before the copy ends leaves it to tending,
	 * which takes it up again (review, 1.119.0). */
	n := nas.ReadNote(c.NoteDir, r.Name)
	n.Replace, n.Recheck, n.Work, n.Tries, n.Stopped = true, true, "remove", 1, ""
	l.saveNote(c, r.Name, n)
	progress("copying onto it what had one copy left, in the background")
	if out, err := l.background(ctx, c, r.Name, []string{c.Btrfs, "device", "remove", "missing", m.At}); err != nil {
		return out, fmt.Errorf("the copying did not start: %s", firstLine(out, err))
	}
	return "the new disk is in; the copying goes on in the background", nil
}

func (l *Local) unmirrorDisk(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	disks, err := nas.Disks(c.Roots)
	if err != nil {
		return "", err
	}
	m, _, ok := panelMount(c, r.Name)
	if !ok {
		return "", fmt.Errorf("the panel does not mount a disk called %s", r.Name)
	}
	pool, mounted := nas.PoolOf(c.Roots, m.UUID)
	mounted = mounted && mountedAt(c, m.At)
	keep := int64(0)
	for _, dev := range pool.Devices {
		if dev != r.Which {
			if _, p, ok := nas.FindPart(disks, dev); ok {
				keep = p.Bytes
			}
		}
	}
	if err := nas.CheckUnmirror(r.Name, r.Which, r.Typed, nas.PanelMounts(c.UnitDir), pool, mounted, c.UsedOf(m.At), keep); err != nil {
		return "", err
	}
	out := "the missing disk"
	if r.Which != "missing" {
		out = filepath.Join(c.Dev, r.Which)
	}
	/* Noted first: tending takes it up again after a restart, and does not
	 * copy back onto both disks what this is putting on one. */
	n := nas.ReadNote(c.NoteDir, r.Name)
	n.Unmirror = "missing"
	if r.Which != "missing" {
		// By its btrfs device UUID: its kernel name can be another disk's after a restart.
		_, p, _ := nas.FindPart(disks, r.Which)
		if p.UUIDSub == "" {
			return "", fmt.Errorf("%s cannot be told apart from the other disk (udev has no ID_FS_UUID_SUB for it)", r.Which)
		}
		n.Unmirror = "sub:" + p.UUIDSub
	}
	n.Work, n.Tries, n.Stopped = "unmirror", 1, ""
	l.saveNote(c, r.Name, n)
	progress("putting everything on one disk, and then taking " + out + " out, in the background")
	if o, err := l.background(ctx, c, r.Name, l.unmirrorArgv(c, m.At, r.Which)); err != nil {
		return o, fmt.Errorf("it did not start: %s", firstLine(o, err))
	}
	return "it goes on in the background; " + r.Name + " stays where it is, on one disk", nil
}

/* settleBtrfs has udev read a disk just added to a btrfs again, so it is
 * recorded as that btrfs's at once (review, 1.119.0). */
func (l *Local) settleBtrfs(ctx context.Context, c DiskConfig, part string) {
	l.run(ctx, c.Udevadm, "trigger", "--action=change", part)
	l.run(ctx, c.Udevadm, "settle", "--timeout=10")
}

/* background runs argv in a unit of its own, which outlives this job and
 * the installer: panel-nas-<name>.service. One at a time per disk. */
func (l *Local) background(ctx context.Context, c DiskConfig, name string, argv []string) (string, error) {
	args := append([]string{"--unit=panel-nas-" + name, "--collect", "--quiet",
		"--description=panel: the disk " + name + ", copying", "-p", "Nice=10", "-p", "IOSchedulingClass=idle", "--"}, argv...)
	return l.run(ctx, c.SystemdRun, args...)
}

/* tendDisks does what the broker saw to do (see the note at the top, and
 * nas.MirrorNote for what is remembered between looks). It says what it
 * did, one line each. */
func (l *Local) tendDisks(ctx context.Context, c DiskConfig, progress func(string)) (string, error) {
	var did []string
	say := func(s string) { did = append(did, s); progress(s) }
	mounts := nas.PanelMounts(c.UnitDir)
	disks, _ := nas.Disks(c.Roots)
	if err := l.tendChecks(ctx, c, mounts, say); err != nil {
		return "", err
	}
	for _, m := range mounts {
		if m.FSType == "btrfs" {
			l.tendMirror(ctx, c, m, disks, say)
		}
	}
	return strings.Join(did, "; "), nil
}

// tendChecks: the monthly checks' templates, and a timer for each btrfs disk and none for one gone.
func (l *Local) tendChecks(ctx context.Context, c DiskConfig, mounts []nas.Mounted, say func(string)) error {
	want := map[string]bool{}
	for _, m := range mounts {
		if m.FSType == "btrfs" {
			want[m.Name] = true
		}
	}
	if len(want) > 0 {
		os.MkdirAll(c.ScrubDir, 0o755)
		changed := false
		for name, text := range map[string]string{
			nas.ScrubTemplate: nas.ScrubService(c.Btrfs, c.MountRoot, c.ScrubDir),
			nas.ScrubTimerT:   nas.ScrubTimer(),
		} {
			p := filepath.Join(c.UnitDir, name)
			if cur, err := os.ReadFile(p); err != nil || !bytes.Equal(cur, []byte(text)) {
				if err := durable.WriteFile(p, []byte(text), 0o644); err != nil {
					return err
				}
				changed = true
			}
		}
		if changed {
			l.run(ctx, c.Systemctl, "daemon-reload")
		}
	}
	have := ScrubTimers(c.UnitDir)
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !have[n] {
			if out, err := l.run(ctx, c.Systemctl, "enable", "--now", nas.ScrubTimerUnit(n)); err != nil {
				say("the monthly check of " + n + " was not set up: " + firstLine(out, err))
			} else {
				say("the monthly check of " + n + " is set up")
			}
		}
	}
	for n := range have {
		if !want[n] {
			l.run(ctx, c.Systemctl, "disable", "--now", nas.ScrubTimerUnit(n))
			say("the monthly check of " + n + ", which the panel no longer mounts, is gone")
		}
	}
	return nil
}

func (l *Local) saveNote(c DiskConfig, name string, n nas.MirrorNote) {
	os.MkdirAll(c.NoteDir, 0o755)
	if n == (nas.MirrorNote{}) {
		os.Remove(nas.NotePath(c.NoteDir, name))
		return
	}
	b, _ := json.MarshalIndent(n, "", "  ")
	durable.WriteFile(nas.NotePath(c.NoteDir, name), append(b, '\n'), 0o644)
}

// bgActive says whether a disk's background work is running.
func (l *Local) bgActive(ctx context.Context, c DiskConfig, name string) bool {
	out, _ := l.run(ctx, c.Systemctl, "is-active", "panel-nas-"+name+".service")
	s := strings.TrimSpace(out)
	return s == "active" || s == "activating"
}

/* retry starts background work again, counting: a third that comes to
 * nothing stops it, and the page says so (review, 1.119.0). */
func (l *Local) retry(ctx context.Context, c DiskConfig, name string, n *nas.MirrorNote, work string, argv []string, say func(string)) {
	if n.Work != work {
		n.Work, n.Tries, n.Stopped = work, 0, ""
	}
	if n.Tries >= nas.MaxTries {
		if n.Stopped == "" {
			n.Stopped = fmt.Sprintf("%s did not finish after %d tries; `journalctl -u panel-nas-%s` says why",
				map[string]string{"convert": "Copying onto both disks", "remove": "Copying onto the new disk",
					"unmirror": "Taking the disk out", "resume": "Going on with the paused copy"}[work], nas.MaxTries, name)
			say(name + ": " + n.Stopped)
		}
		return
	}
	n.Tries++
	if out, err := l.background(ctx, c, name, argv); err != nil {
		say(name + ": " + work + " did not start: " + firstLine(out, err))
		return
	}
	say(name + ": " + work + " started in the background (try " + fmt.Sprint(n.Tries) + ")")
}

func (l *Local) unmirrorArgv(c DiskConfig, at, part string) []string {
	out := "missing"
	if part != "missing" {
		out = filepath.Join(c.Dev, part)
	}
	// soft: taken up again after a restart, what is on one disk already stays.
	script := `"$1" balance start -f -dconvert=single,soft -mconvert=dup,soft -sconvert=dup,soft "$2" && "$1" device remove "$3" "$2"`
	return []string{"/bin/sh", "-c", script, "sh", c.Btrfs, at, out}
}

// tendMirror is one btrfs disk's part of tending.
func (l *Local) tendMirror(ctx context.Context, c DiskConfig, m nas.Mounted, disks []nas.Disk, say func(string)) {
	unitPath := filepath.Join(c.UnitDir, nas.UnitName(m.Name))
	b, _ := os.ReadFile(unitPath)
	mirrorUnit := nas.UnitMirrored(string(b))
	n := nas.ReadNote(c.NoteDir, m.Name)
	before := n
	defer func() {
		if n != before {
			l.saveNote(c, m.Name, n)
		}
	}()
	rule := filepath.Join(c.UdevRulesDir, nas.DegradedRuleName(m.UUID))
	dropRule := func() {
		if _, err := os.Stat(rule); err == nil {
			os.Remove(rule)
			l.run(ctx, c.Udevadm, "control", "--reload")
		}
	}

	if !mountedAt(c, m.At) {
		if !mirrorUnit {
			return
		}
		// The disks of it that are here.
		var here []nas.Part
		for _, d := range disks {
			for _, p := range d.Parts {
				if p.UUID == m.UUID && p.FSType == "btrfs" {
					here = append(here, p)
				}
			}
		}
		if len(here) == 0 {
			return
		}
		state, _ := l.run(ctx, c.Systemctl, "is-active", nas.UnitName(m.Name))
		if strings.TrimSpace(state) == "activating" {
			return
		}
		/* Only from the disk it was last used from alone: mounted from the
		 * other, the two halves would each go on without the other. */
		var from *nas.Part
		for i := range here {
			if here[i].UUIDSub != "" && (n.AloneFrom == "" || here[i].UUIDSub == n.AloneFrom) {
				from = &here[i]
				break
			}
		}
		if from == nil {
			if n.AloneFrom != "" {
				n.Held = "it was last used from its other disk alone, and is not mounted from this one: what was written " +
					"there meanwhile would be lost. Plug that disk in again"
			} else {
				n.Held = "the disk here could not be told apart from the other (udev has no ID_FS_UUID_SUB for it)"
			}
			say(m.Name + ": " + n.Held)
			return
		}
		part := filepath.Join(c.Dev, from.Name)
		os.MkdirAll(c.UdevRulesDir, 0o755)
		if err := durable.WriteFile(rule, []byte(nas.DegradedRule(m.UUID, from.UUIDSub)), 0o644); err != nil {
			say(m.Name + ": the rule to mount it with a disk missing was not written: " + err.Error())
			return
		}
		l.run(ctx, c.Udevadm, "control", "--reload")
		l.run(ctx, c.Udevadm, "trigger", "--action=change", part)
		l.run(ctx, c.Udevadm, "settle", "--timeout=10")
		out, err := l.run(ctx, c.Systemctl, "start", nas.UnitName(m.Name))
		if err != nil {
			say(m.Name + " could not be mounted from " + part + " alone: " + firstLine(out, err))
			return
		}
		if !mountedAt(c, m.At) {
			say(m.Name + " could not be mounted from " + part + " alone: systemd started it and it is not mounted")
			return
		}
		n.Held = ""
		if n.AloneFrom == "" {
			n.AloneFrom, n.AloneAt = from.UUIDSub, time.Now().UTC()
		}
		n.Recheck, n.RecheckAt = true, time.Time{}
		say(m.Name + " is mounted from " + part + ", with its other disk missing")
		return
	}

	pool, ok := nas.PoolOf(c.Roots, m.UUID)
	if !ok {
		return
	}
	bg := l.bgActive(ctx, c, m.Name)
	if pool.Paused() && !bg {
		l.retry(ctx, c, m.Name, &n, "resume", []string{c.Btrfs, "balance", "resume", m.At}, say)
		return
	}
	if pool.Missing > 0 {
		// Used with a disk missing: what is written now has one copy.
		if !n.Recheck || !n.RecheckAt.IsZero() {
			n.Recheck, n.RecheckAt = true, time.Time{}
		}
		in := map[string]bool{}
		for _, d := range pool.Devices {
			in[d] = true
		}
		n.Back = ""
		for _, d := range disks {
			for _, p := range d.Parts {
				if n.AloneFrom == "" && len(pool.Devices) == 1 && p.Name == pool.Devices[0] && p.UUIDSub != "" {
					n.AloneFrom, n.AloneAt = p.UUIDSub, time.Now().UTC()
				}
				/* The missing disk plugged in again: the kernel does not
				 * take it back while the mirror is in use; at the next
				 * start it does (second review). */
				if p.UUID == m.UUID && p.FSType == "btrfs" && !in[p.Name] && !n.Replace {
					n.Back = p.Name
				}
			}
		}
		if pool.Op != "" || bg {
			return
		}
		switch {
		case n.Replace && len(pool.Devices) >= 2:
			// A replacement's copy, stopped by a restart: taken up again.
			l.retry(ctx, c, m.Name, &n, "remove", []string{c.Btrfs, "device", "remove", "missing", m.At}, say)
		case n.Unmirror == "missing":
			l.retry(ctx, c, m.Name, &n, "unmirror", l.unmirrorArgv(c, m.At, "missing"), say)
		}
		return
	}

	// Both disks here (or one, and not a mirror).
	dropRule()
	n.AloneFrom, n.AloneAt, n.Held, n.Replace, n.Back = "", time.Time{}, "", false, ""
	if pool.Op != "" || bg {
		return
	}
	if n.Unmirror != "" {
		if !pool.Mirrored() {
			n.Unmirror, n.Work, n.Tries, n.Stopped, n.Recheck, n.RecheckAt = "", "", 0, "", false, time.Time{}
			l.setOptions(ctx, c, unitPath, nas.Options("btrfs"))
			say(m.Name + " is on one disk now")
			return
		}
		l.retry(ctx, c, m.Name, &n, "unmirror", l.unmirrorArgv(c, m.At, n.UnmirrorPart(disks)), say)
		return
	}
	switch {
	case pool.Mirrored() && !mirrorUnit:
		l.setOptions(ctx, c, unitPath, nas.MirrorOptions())
		say(m.Name + "'s unit now mounts it as a mirror")
	case !pool.Mirrored() && mirrorUnit:
		l.setOptions(ctx, c, unitPath, nas.Options("btrfs"))
		say(m.Name + " is on one disk again; its unit says so")
	}
	if pool.Mirrored() && pool.Once > 0 {
		// Held once: written while a disk was missing, or a copy that stopped.
		l.retry(ctx, c, m.Name, &n, "convert", []string{c.Btrfs, "balance", "start", "-dconvert=raid1,soft",
			"-mconvert=raid1,soft", "-sconvert=raid1,soft", "-f", m.At}, say)
		return
	}
	res, have := nas.ScrubResult(filepath.Join(c.ScrubDir, m.Name+".txt"), time.Now())
	due, done := nas.RecheckDue(n, res, have, time.Now())
	switch {
	case done:
		n.Recheck, n.RecheckAt = false, time.Time{}
		if n.Work == "recheck" {
			n.Work, n.Tries, n.Stopped = "", 0, ""
		}
		say(m.Name + ": every file was checked after a disk was missing")
	case due && pool.Mirrored():
		/* Both back after a time without one: the copies written meanwhile
		 * on the disk that was here are put on the other by checking every
		 * file now, rather than at the next monthly check -- and again, if
		 * that check is cut short. */
		if n.Work != "recheck" {
			n.Work, n.Tries, n.Stopped = "recheck", 0, ""
		}
		if n.Tries >= nas.MaxTries {
			if n.Stopped == "" {
				n.Stopped = fmt.Sprintf("The check after a disk was missing did not finish after %d tries; "+
					"`journalctl -u panel-scrub@%s` says why", nas.MaxTries, m.Name)
				say(m.Name + ": " + n.Stopped)
			}
			return
		}
		if out, err := l.run(ctx, c.Systemctl, "start", "--no-block", "panel-scrub@"+m.Name+".service"); err != nil {
			say(m.Name + ": the check after a disk was missing did not start: " + firstLine(out, err))
			return
		}
		n.Tries++
		n.RecheckAt = time.Now().UTC()
		say(m.Name + ": checking every file, to copy onto both disks what was written while one was missing")
	case !n.Recheck && n.Work != "" && n.Stopped == "":
		n.Work, n.Tries = "", 0 // done
	}
}

/* noteOp is a person's answer to what tending stopped at: "unhold" --
 * use the disk here although the other was used alone last (that one is
 * dead, say), losing what was written there -- or "tryagain". */
func (l *Local) noteOp(ctx context.Context, c DiskConfig, r DiskRequest) (string, error) {
	if _, _, ok := panelMount(c, r.Name); !ok {
		return "", fmt.Errorf("the panel does not mount a disk called %s", r.Name)
	}
	n := nas.ReadNote(c.NoteDir, r.Name)
	switch r.Op {
	case "unhold":
		if strings.TrimSpace(r.Typed) != r.Name {
			return "", fmt.Errorf("that does not match %s, so nothing was done", r.Name)
		}
		n.AloneFrom, n.AloneAt, n.Held = "", time.Time{}, ""
		l.saveNote(c, r.Name, n)
		return "it is mounted from the disk here at the next look, within a minute", nil
	default:
		n.Tries, n.Stopped = 0, ""
		l.saveNote(c, r.Name, n)
		return "it is tried again within a minute", nil
	}
}

/* ScrubTimers are the disks whose monthly check is enabled: the timers'
 * links in timers.target.wants, which the broker reads too. */
func ScrubTimers(unitDir string) map[string]bool {
	out := map[string]bool{}
	entries, _ := os.ReadDir(filepath.Join(unitDir, "timers.target.wants"))
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "panel-scrub@") && strings.HasSuffix(n, ".timer") {
			if name := strings.TrimSuffix(strings.TrimPrefix(n, "panel-scrub@"), ".timer"); nas.ValidName(name) {
				out[name] = true
			}
		}
	}
	return out
}
