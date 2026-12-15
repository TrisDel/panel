package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"panel/internal/nas"
)

/* Snapshots (1.191.0; design/appliances.md, decisions 379-380; the rules
 * are nas/snapshots.go's). The broker asks every minute (Disk op
 * "snapshot"): each btrfs disk the panel mounts gets one if none was taken
 * this hour, and lets go of those past keeping; the answer is every disk's
 * snapshots, which the page shows. It browses one ("snapls"), and has a
 * file or folder copied back from it ("restore", a job).
 *
 * Done here, not in the broker: the broker's sandbox reaches neither /srv
 * nor btrfs's ioctls, and a restore writes as root wherever the file was.
 * So a restore walks to it without following a link, on either side, and
 * never writes over anything: what is there already stays, and the copy
 * comes beside it with the snapshot's time in its name. */

// SnapDisk is one disk's snapshots, as the broker is told them.
type SnapDisk struct {
	Snaps []string `json:"snaps"` // oldest first
	// Paused says why none is taken now: the disk nearly full.
	Paused string `json:"paused,omitempty"`
	// Problem is the last thing that went wrong taking or letting one go.
	Problem string `json:"problem,omitempty"`
}

// SnapReport is every btrfs disk the panel mounts, by name.
type SnapReport struct {
	Disks map[string]SnapDisk `json:"disks"`
}

func (c DiskConfig) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c DiskConfig) loc() *time.Location {
	if c.Loc != nil {
		return c.Loc
	}
	return time.Local
}

// sizeOf is how big a filesystem is and how much of it is free.
func sizeOf(at string) (int64, int64) {
	var st syscall.Statfs_t
	if syscall.Statfs(at, &st) != nil {
		return 0, 0
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize)
}

// snapMounts are the btrfs disks the panel mounts that are mounted now.
func snapMounts(c DiskConfig) []nas.Mounted {
	var out []nas.Mounted
	for _, m := range nas.PanelMounts(c.UnitDir) {
		if m.FSType == "btrfs" && nas.MountedAt(c.Roots.Proc, m.At) {
			out = append(out, m)
		}
	}
	return out
}

/* snapshots takes this hour's snapshot of each disk, lets go of those
 * past keeping, and says what each has. */
func (l *Local) snapshots(ctx context.Context, c DiskConfig) (string, error) {
	rep := SnapReport{Disks: map[string]SnapDisk{}}
	now := c.now()
	for _, m := range snapMounts(c) {
		d := SnapDisk{}
		dir := filepath.Join(m.At, nas.SnapDir)
		// Readable by all, as Samba reads it as whoever opened the share; written by root.
		if err := os.MkdirAll(dir, 0o755); err != nil {
			d.Problem = "the snapshots' folder could not be made: " + err.Error()
			rep.Disks[m.Name] = d
			continue
		}
		snaps := nas.SnapsAt(m.At)
		size, free := c.SizeOf(m.At)
		var drop []time.Time
		if nas.SnapPressed(size, free) {
			// Nearly full: none taken, and the oldest let go, one an hour.
			d.Paused = "the disk is nearly full"
			if l.snapDropped == nil {
				l.snapDropped = map[string]time.Time{}
			}
			if len(snaps) > 1 && now.Sub(l.snapDropped[m.Name]) >= time.Hour {
				drop, l.snapDropped[m.Name] = snaps[:1], now
			}
		} else if nas.SnapDue(snaps, now) {
			name := nas.SnapName(now)
			if out, err := l.run(ctx, c.Btrfs, "subvolume", "snapshot", "-r", m.At, filepath.Join(dir, name)); err != nil {
				d.Problem = "taking a snapshot: " + firstLine(out, err)
			}
			snaps = nas.SnapsAt(m.At)
		}
		drop = append(drop, nas.SnapExpired(snaps, now, c.loc())...)
		gone := map[time.Time]bool{}
		for _, t := range drop {
			if gone[t] {
				continue // the oldest, let go for room, and past keeping too
			}
			gone[t] = true
			if out, err := l.run(ctx, c.Btrfs, "subvolume", "delete", filepath.Join(dir, nas.SnapName(t))); err != nil {
				d.Problem = "letting a snapshot go: " + firstLine(out, err)
			}
		}
		d.Snaps = []string{}
		for _, t := range nas.SnapsAt(m.At) {
			d.Snaps = append(d.Snaps, nas.SnapName(t))
		}
		rep.Disks[m.Name] = d
	}
	b, err := json.Marshal(rep)
	return string(b), err
}

/* walk goes from root down rel, one name at a time, following no link: it
 * returns the path and what is there. The last name may be anything --
 * a link is listed, and restored, as a link -- every one before it a
 * folder. */
func walk(root, rel string) (string, os.FileInfo, error) {
	p := root
	fi, err := os.Lstat(p)
	if err != nil {
		return "", nil, err
	}
	if rel == "" {
		return p, fi, nil
	}
	names := strings.Split(rel, "/")
	for i, n := range names {
		if !fi.IsDir() {
			return "", nil, fmt.Errorf("%s is not a folder", strings.Join(names[:i], "/"))
		}
		p = filepath.Join(p, n)
		if fi, err = os.Lstat(p); err != nil {
			return "", nil, err
		}
		if fi.Mode()&os.ModeSymlink != 0 && i < len(names)-1 {
			return "", nil, fmt.Errorf("%s is a link, not a folder", strings.Join(names[:i+1], "/"))
		}
	}
	return p, fi, nil
}

// snapMount is the btrfs disk a request names, mounted, and the snapshot it names there.
func snapMount(c DiskConfig, r DiskRequest) (nas.Mounted, time.Time, error) {
	at, ok := nas.SnapTime(r.Snap)
	if !ok {
		return nas.Mounted{}, at, fmt.Errorf("%q is not a snapshot", r.Snap)
	}
	for _, m := range snapMounts(c) {
		if m.Name == r.Name {
			if _, err := os.Lstat(filepath.Join(m.At, nas.SnapDir, r.Snap)); err != nil {
				return m, at, fmt.Errorf("%s has no snapshot of %s any more", r.Name, at.In(c.loc()).Format("2 Jan 2006 15:04"))
			}
			return m, at, nil
		}
	}
	return nas.Mounted{}, at, fmt.Errorf("%s is not a btrfs disk mounted here", r.Name)
}

/* snapList lists a folder in a snapshot, folders first, and says of each
 * what is at its place on the disk now. */
func snapList(c DiskConfig, r DiskRequest) (string, error) {
	m, _, err := snapMount(c, r)
	if err != nil {
		return "", err
	}
	snapRoot := filepath.Join(m.At, nas.SnapDir, r.Snap)
	dir, fi, err := walk(snapRoot, r.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%s was not there then", r.Path)
		}
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a folder", r.Path)
	}
	f, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return "", err
	}
	sort.Strings(names)
	out := struct {
		Entries []nas.SnapEntry `json:"entries"`
		More    int             `json:"more,omitempty"`
	}{Entries: []nas.SnapEntry{}}
	for _, n := range names {
		if r.Path == "" && n == nas.SnapDir || strings.HasPrefix(n, nas.RestoringPrefix) {
			continue
		}
		if len(out.Entries) >= nas.MaxSnapEntries {
			out.More++
			continue
		}
		then, err := os.Lstat(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		e := nas.SnapEntry{Name: n, Dir: then.IsDir(), Link: then.Mode()&os.ModeSymlink != 0, MTime: then.ModTime().UTC()}
		if then.Mode().IsRegular() {
			e.Bytes = then.Size()
		}
		rel := n
		if r.Path != "" {
			rel = r.Path + "/" + n
		}
		_, now, err := walk(m.At, rel)
		switch {
		case err != nil:
			e.Now = "gone"
		case then.IsDir() && now.IsDir():
			e.Now = "same" // a folder's own time says little of what is in it
		case e.Link && now.Mode()&os.ModeSymlink != 0:
			a, _ := os.Readlink(filepath.Join(dir, n))
			b, _ := os.Readlink(filepath.Join(m.At, rel))
			e.Now = map[bool]string{true: "same", false: "changed"}[a == b]
		case now.Mode().Type() != then.Mode().Type() || now.Size() != then.Size() || !now.ModTime().Equal(then.ModTime()):
			e.Now = "changed"
		default:
			e.Now = "same"
		}
		out.Entries = append(out.Entries, e)
	}
	// Folders first, then by name.
	sort.SliceStable(out.Entries, func(i, j int) bool { return out.Entries[i].Dir && !out.Entries[j].Dir })
	b, err := json.Marshal(out)
	return string(b), err
}

/* restoreSnap copies a file or folder back from a snapshot, to where it
 * was -- beside what is there now, under another name, if anything is.
 * The folder it was in must still be there. Copied with its owners,
 * modes and times, sharing its blocks with the snapshot where btrfs can. */
func (l *Local) restoreSnap(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	if r.Path == "" {
		return "", errors.New("choose a file or a folder to restore, not the whole disk")
	}
	m, at, err := snapMount(c, r)
	if err != nil {
		return "", err
	}
	src, fi, err := walk(filepath.Join(m.At, nas.SnapDir, r.Snap), r.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%s was not there then", r.Path)
		}
		return "", err
	}
	parentRel, name := "", r.Path
	if i := strings.LastIndexByte(r.Path, '/'); i >= 0 {
		parentRel, name = r.Path[:i], r.Path[i+1:]
	}
	parent, pfi, err := walk(m.At, parentRel)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("the folder it was in, %s, is not there now: restore that folder instead", parentRel)
	case err != nil:
		return "", err
	case !pfi.IsDir():
		return "", fmt.Errorf("%s is not a folder now", parentRel)
	}
	taken := func(n string) bool { _, err := os.Lstat(filepath.Join(parent, n)); return err == nil }
	final := nas.RestoredName(name, fi.IsDir(), at, c.loc(), taken)
	// Copied into a folder of its own first, then given its name: never half a file under it.
	tmp, err := os.MkdirTemp(parent, nas.RestoringPrefix)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	progress("copying " + r.Path + " from " + at.In(c.loc()).Format("2 Jan 2006 15:04"))
	if out, err := l.run(ctx, c.Cp, "-a", "--reflink=auto", "--", src, filepath.Join(tmp, name)); err != nil {
		return "", fmt.Errorf("copying it back: %s", firstLine(out, err))
	}
	if taken(final) {
		return "", fmt.Errorf("%s appeared meanwhile; nothing was changed", final)
	}
	if err := os.Rename(filepath.Join(tmp, name), filepath.Join(parent, final)); err != nil {
		return "", err
	}
	where := final
	if parentRel != "" {
		where = parentRel + "/" + final
	}
	if final == name {
		return "restored as it was, at " + where, nil
	}
	return "restored beside what is there now, as " + where, nil
}
