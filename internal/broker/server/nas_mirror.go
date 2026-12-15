package server

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"panel/internal/installer"
	"panel/internal/nas"
)

/* Mirrors, as the broker sees them (1.119.0; decisions 111-115): read from
 * /sys/fs/btrfs and the mount units, which the sandbox reads already; made,
 * replaced and undone by the installer as jobs; and tended -- see
 * installer/mirror.go -- when something here says it is needed. */

// mirrorFacts are a panel disk's unit, the kernel's account of it, whether it is mounted, and how full.
func (m *nasModule) mirrorFacts(name string) (nas.Mounted, nas.Pool, bool, int64) {
	for _, x := range nas.PanelMounts(m.cfg.UnitDir) {
		if x.Name != name {
			continue
		}
		pool, ok := nas.PoolOf(m.cfg.Roots, x.UUID)
		mounted := ok && nas.MountedAt(m.cfg.Roots.Proc, x.At)
		var used int64
		var st syscall.Statfs_t
		if mounted && syscall.Statfs(x.At, &st) == nil {
			used = int64(st.Blocks-st.Bfree) * int64(st.Bsize)
		}
		return x, pool, mounted, used
	}
	return nas.Mounted{}, nas.Pool{}, false, 0
}

func (m *nasModule) unitMirrored(name string) bool {
	b, _ := os.ReadFile(filepath.Join(m.cfg.UnitDir, nas.UnitName(name)))
	return nas.UnitMirrored(string(b))
}

/* needTend says whether the installer has something to do, from what the
 * broker can read (the units, /sys, udev's records, the mirrors' notes, the
 * runtime udev rule) -- the same questions installer/mirror.go's tendMirror
 * asks, so that it is called when, and only when, it would do something:
 * a btrfs disk without its monthly check, a check without its disk, a
 * mirror not mounted -- for three minutes, so a slow disk at a start is
 * waited for -- while one of its disks is here and it is not held already,
 * and a mirror's state that wants work. */
func (m *nasModule) needTend() string {
	disks, _ := nas.Disks(m.cfg.Roots)
	timers := installer.ScrubTimers(m.cfg.UnitDir)
	btrfs := map[string]bool{}
	for _, x := range nas.PanelMounts(m.cfg.UnitDir) {
		if x.FSType != "btrfs" {
			continue
		}
		btrfs[x.Name] = true
		if !timers[x.Name] {
			return x.Name + " has no monthly check"
		}
		if why := m.mirrorNeeds(x, disks); why != "" {
			return why
		}
	}
	for n := range timers {
		if !btrfs[n] {
			return "a monthly check is left of " + n
		}
	}
	return ""
}

func (m *nasModule) mirrorNeeds(x nas.Mounted, disks []nas.Disk) string {
	mirror := m.unitMirrored(x.Name)
	n := nas.ReadNote(m.cfg.NoteDir, x.Name)
	var here []nas.Part
	for _, d := range disks {
		for _, p := range d.Parts {
			if p.UUID == x.UUID && p.FSType == "btrfs" {
				here = append(here, p)
			}
		}
	}
	pool, ok := nas.PoolOf(m.cfg.Roots, x.UUID)
	if !ok || !nas.MountedAt(m.cfg.Roots.Proc, x.At) {
		since := m.unmountedSince(x.Name, true)
		if !mirror || len(here) == 0 || time.Since(since) < m.cfg.halfWait() {
			return ""
		}
		for _, p := range here {
			if p.UUIDSub != "" && (n.AloneFrom == "" || p.UUIDSub == n.AloneFrom) {
				return x.Name + " is a mirror not mounted, and " + p.Name + " is here"
			}
		}
		if n.Held == "" {
			return x.Name + " is a mirror not mounted, and only a disk it must not be mounted from is here"
		}
		return "" // held, and said so
	}
	m.unmountedSince(x.Name, false)
	_, rule := os.Stat(filepath.Join(m.cfg.UdevRulesDir, nas.DegradedRuleName(x.UUID)))
	stopped := n.Stopped != ""
	if pool.Paused() && !stopped {
		return x.Name + "'s copy is paused"
	}
	if pool.Missing > 0 {
		in := map[string]bool{}
		for _, d := range pool.Devices {
			in[d] = true
		}
		back := ""
		for _, p := range here {
			if !in[p.Name] && !n.Replace {
				back = p.Name
			}
		}
		alone := ""
		for _, p := range here {
			if len(pool.Devices) == 1 && p.Name == pool.Devices[0] {
				alone = p.UUIDSub
			}
		}
		switch {
		case !n.Recheck || !n.RecheckAt.IsZero():
			return x.Name + " is used with a disk missing"
		case back != n.Back:
			return x.Name + "'s missing disk is plugged in, or out, again"
		case n.AloneFrom == "" && alone != "":
			return x.Name + " is used from one disk, not yet noted"
		case pool.Op == "" && !stopped && (n.Replace && len(pool.Devices) >= 2 || n.Unmirror == "missing"):
			return x.Name + "'s work in the background stopped"
		}
		return ""
	}
	switch {
	case rule == nil || n.AloneFrom != "" || n.Held != "" || n.Replace || n.Back != "":
		return x.Name + " has both its disks again"
	case pool.Op != "":
		return ""
	case n.Unmirror != "" && !stopped:
		return x.Name + " is being taken off a disk"
	case pool.Mirrored() != mirror:
		return x.Name + "'s unit does not say what it is"
	case pool.Mirrored() && pool.Once > 0 && !stopped:
		return x.Name + " holds some data once"
	}
	res, have := nas.ScrubResult(filepath.Join(m.cfg.StateDir, "scrub", x.Name+".txt"), time.Now())
	due, done := nas.RecheckDue(n, res, have, time.Now())
	switch {
	case done:
		return x.Name + "'s check after a disk was missing is done"
	case due && pool.Mirrored() && (!stopped || n.Work != "recheck"):
		return x.Name + " wants every file checked"
	case !n.Recheck && n.Work != "" && !stopped:
		return x.Name + "'s work is done"
	}
	return ""
}

/* unmountedSince is when a disk was first seen not mounted, while it is
 * not; forgotten once it is. */
func (m *nasModule) unmountedSince(name string, unmounted bool) time.Time {
	m.seenMu.Lock()
	defer m.seenMu.Unlock()
	if m.unmounted == nil {
		m.unmounted = map[string]time.Time{}
	}
	if !unmounted {
		delete(m.unmounted, name)
		return time.Time{}
	}
	if t, ok := m.unmounted[name]; ok {
		return t
	}
	m.unmounted[name] = time.Now()
	return m.unmounted[name]
}

// tendLoop looks every so often, and has the installer tend when there is something to.
func (m *nasModule) tendLoop(every time.Duration) {
	for {
		time.Sleep(every)
		m.tendOnce()
	}
}

func (m *nasModule) tendOnce() {
	m.snapOnce() // this hour's snapshots (1.191.0)
	in := m.cfg.Installer
	if in == nil || in.ops == nil || (m.cfg.Gate != nil && !m.cfg.Gate.Enabled(NASModule)) || in.running() {
		return
	}
	why := m.needTend()
	if why == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := in.ops.Disk(ctx, installer.DiskRequest{Op: "tend"}, nil)
	switch {
	case err != nil:
		m.cfg.Logger.Printf("nas: tending the disks (%s): %v", why, err)
	case out != "":
		m.cfg.Logger.Printf("nas: %s", out)
	}
}

/* mirrorState is a disk's mirror and its last check, for the page: which
 * disks it is on, whether one is missing, how far a copy has come, the
 * errors, and which disks could be its second. */
func (m *nasModule) mirrorState(x nas.Mounted, disks []nas.Disk, panel []nas.Mounted, used int64) map[string]any {
	out := map[string]any{}
	if x.FSType != "btrfs" {
		return out
	}
	if s, ok := nas.ScrubResult(filepath.Join(m.cfg.StateDir, "scrub", x.Name+".txt"), time.Now()); ok {
		out["scrub"] = s
	}
	pool, ok := nas.PoolOf(m.cfg.Roots, x.UUID)
	if !ok {
		out["mirror"] = m.unitMirrored(x.Name)
		n := nas.ReadNote(m.cfg.NoteDir, x.Name)
		out["held"], out["stopped"] = n.Held, n.Stopped
		// Held for the other disk having been used alone: a person may say to use this one anyway.
		out["held_other"] = n.Held != "" && n.AloneFrom != ""
		return out
	}
	devs := []any{}
	for _, dev := range pool.Devices {
		d, p, found := nas.FindPart(disks, dev)
		e := map[string]any{"part": dev}
		if found {
			e["disk"], e["model"], e["usb"], e["bytes"], e["serial"] = d.Name, d.Model, d.USB, p.Bytes, d.Serial
		}
		devs = append(devs, e)
	}
	out["mirror"] = pool.Mirrored()
	out["devices"] = devs
	out["missing"] = pool.Missing
	out["op"] = pool.Op
	out["copied"] = pool.Copied()
	out["errors"] = pool.Errors
	// The disks that could be its second, or the new one in place of a missing one.
	targets := []any{}
	for _, d := range disks {
		if d.System || len(d.Holders) > 0 || d.ReadOnly || d.Bytes < 1<<30 {
			continue
		}
		free := true
		for _, p := range d.Parts {
			if p.Mounted != "" || len(p.Holders) > 0 {
				free = false
			}
			for _, pm := range panel {
				if p.UUID != "" && pm.UUID == p.UUID {
					free = false
				}
			}
		}
		if free {
			targets = append(targets, map[string]any{"disk": d.Name, "model": d.Model, "usb": d.USB, "bytes": d.Bytes,
				"fits": nas.Fits(d.Bytes, used)})
		}
	}
	out["targets"] = targets
	// What is remembered of it: work under way or given up on, why it is held.
	n := nas.ReadNote(m.cfg.NoteDir, x.Name)
	// The disk being taken out, by its partition's name now (the note keeps its btrfs device UUID).
	out["unmirror"], out["stopped"], out["held"], out["recheck"] = n.UnmirrorPart(disks), n.Stopped, n.Held, n.Recheck
	out["back"] = n.Back
	if n.Work == "recheck" {
		out["recheckStopped"] = n.Stopped != ""
	}
	return out
}
