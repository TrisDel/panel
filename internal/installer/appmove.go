package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"panel/internal/apps"
	"panel/internal/durable"
	"panel/internal/nas"
)

/* Moving an app's folder, or its own data, to a disk (1.115.0;
 * design/appliances.md, decisions 95, 97-99).
 *
 * The app is stopped, what it has is copied beside where it goes and
 * counted again there, put in place, its unit switched to it, and the app
 * started again if it ran. The old copy is kept, on a list here, until it
 * is removed; nothing is deleted by a move but a stale old copy it lands
 * on. Anything that fails before the switch takes the copy away and
 * starts the app again where it was. */

// spare is room left over on a disk after a copy: not filled to the brim.
const spare = 64 << 20

/* diskAt is the panel's disk path is on, if any, and whether it is
 * mounted now: a folder on a disk that is not mounted is the empty
 * directory under it, on the machine's own disk. */
func (l *Local) diskAt(path string) (m nas.Mounted, under, mounted bool) {
	for _, x := range nas.PanelMounts(l.cfg.Disks.UnitDir) {
		if nas.Under(path, x.At) {
			return x, true, mountedAt(l.cfg.Disks, x.At)
		}
	}
	return nas.Mounted{}, false, false
}

/* writableAt refuses a place an app writes that is on a disk the panel
 * mounts and that is not mounted, or that does not keep Linux's owners
 * (decision 99). */
func (l *Local) writableAt(path string) error {
	m, under, mounted := l.diskAt(path)
	switch {
	case !under:
		return nil
	case !mounted:
		return fmt.Errorf("%s is on the disk %s, which is not mounted", path, m.Name)
	case !nas.Writable(m.FSType):
		return fmt.Errorf("%s is on the disk %s, which is %s: apps read from such a disk and do not write to it "+
			"(it keeps no owners or permissions); use a btrfs or ext4 disk", path, m.Name, m.FSType)
	}
	return nil
}

// overlaps says whether one path is the other or inside it.
func overlaps(a, b string) bool { return nas.Under(a, b) || nas.Under(b, a) }

func (l *Local) moveApp(ctx context.Context, a apps.App, folder, to string, progress func(string)) (string, error) {
	cfg := l.cfg.Apps
	have, ours := l.unitOf(a)
	if !ours {
		return "", fmt.Errorf("%s is not installed", a.Name)
	}
	// At the version it runs, when moved past the recipe (1.212.0).
	a = apps.Effective(a, have)
	if have.Ref != a.Ref() {
		return "", fmt.Errorf("%s is %s; update it to %s first, then move it", a.Name, have.Version, a.Version)
	}
	folders := a.DefaultFolders()
	for k, v := range have.Folders {
		if a.HasFolder(k) {
			folders[k] = v
		}
	}
	home := filepath.Join(cfg.DataRoot, a.ID)
	dataNow := a.DataDir(apps.UnitParams{DataRoot: cfg.DataRoot, Data: have.Data})
	var from, what string
	write := true
	if folder == "" {
		from, what = dataNow, a.Name+"'s own data"
		// Its own data goes to one place on a disk, or home.
		if to != home {
			m, under, _ := l.diskAt(to)
			if !under || to != apps.DataDirOn(m.At, a.ID) {
				return "", fmt.Errorf("%s goes to a disk's panel-apps/%s, or back to %s", what, a.ID, home)
			}
		}
	} else {
		f, ok := a.Folder(folder)
		if !ok {
			return "", fmt.Errorf("%s has no folder %q", a.Name, folder)
		}
		if err := apps.CheckLibrary(to); err != nil {
			return "", err
		}
		from, what, write = folders[folder], a.Name+"'s folder "+folders[folder], f.Write
	}
	if to == from {
		return "", fmt.Errorf("%s is already at %s", what, to)
	}
	if overlaps(to, from) {
		return "", fmt.Errorf("%s cannot move into itself, or around itself", what)
	}
	// Not onto another of its own folders, or its data.
	for id, p := range folders {
		if id != folder && overlaps(to, p) {
			return "", fmt.Errorf("%s is %s's folder %s, or in it", to, a.Name, p)
		}
	}
	if folder != "" && overlaps(to, dataNow) {
		return "", fmt.Errorf("%s is where %s keeps its own data", to, a.Name)
	}
	if r, err := resolve(to); err != nil || r != to {
		return "", fmt.Errorf("%s leads somewhere else (a link is on its way); nothing was changed", to)
	}
	// Not where another app is, or around it (review, 1.115.0).
	if who := l.usedBy(to); who != "" {
		return "", fmt.Errorf("%s uses %s, or something in it; choose another place", who, to)
	}
	/* Nothing else mounted inside either: a copy would take in a whole
	 * other disk, and replacing an old copy would erase it. */
	for _, p := range []string{from, to} {
		if in := nas.MountsUnder(l.cfg.Disks.Roots.Proc, p); len(in) > 0 {
			return "", fmt.Errorf("%s is mounted inside %s; unmount it first", in[0], p)
		}
	}
	if m, under, mounted := l.diskAt(to); under {
		if !mounted {
			return "", fmt.Errorf("the disk %s is not mounted", m.Name)
		}
		if to == m.At {
			return "", fmt.Errorf("%s is the disk %s itself; a folder on it is chosen", to, m.Name)
		}
		if write {
			if err := l.writableAt(to); err != nil {
				return "", err
			}
		}
	}
	/* Where it goes: nothing there, an empty folder, or an old copy of
	 * this very thing a move left -- stale, since what moves is newer. */
	var landsOnOld bool
	if entries, err := os.ReadDir(to); err == nil && len(entries) > 0 {
		for _, c := range apps.OldCopies(cfg.DataRoot) {
			if c.App == a.ID && c.Folder == folder && c.Path == to {
				landsOnOld = true
			}
		}
		if !landsOnOld {
			return "", fmt.Errorf("%s already has files in it; choose an empty place, or move them away first", to)
		}
	} else if err == nil {
		// empty: used as it is
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	fi, err := os.Lstat(from)
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("there is nothing at %s to move", from)
	}
	files, bytes, err := treeSize(from)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", from, err)
	}
	if free, ok := freeAt(to); ok && uint64(bytes)+spare > free {
		return "", fmt.Errorf("%s needs %s and %s has %s free", what, human(bytes), filepath.Dir(to), human(int64(free)))
	}

	/* The copy is made beside where it goes, and put in place when it is
	 * whole: a copy cut short is never where the app would look. */
	staging := filepath.Join(filepath.Dir(to), "."+filepath.Base(to)+".panel-moving")
	os.RemoveAll(staging) // one a crash left
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return "", err
	}

	/* Started again after if it ran, or was on its way to: starting, or
	 * waiting to restart after a failure. Stopped whatever it said, so it
	 * cannot start while it is copied (review, 1.115.0). */
	state, err := l.run(ctx, cfg.Systemctl, "is-active", a.Unit())
	wasActive := err == nil || state == "activating" || state == "reloading"
	progress("Stopping " + a.Name)
	if out, err := l.run(ctx, cfg.Systemctl, "stop", a.Unit()); err != nil {
		return "", fmt.Errorf("stopping %s: %s", a.Name, firstLine(out, err))
	}
	start := func() error {
		if !wasActive {
			return nil
		}
		progress("Starting " + a.Name + " again")
		if out, err := l.run(context.WithoutCancel(ctx), cfg.Systemctl, "start", a.Unit()); err != nil {
			return fmt.Errorf("starting %s: %s", a.Name, firstLine(out, err))
		}
		return nil
	}
	fail := func(err error) (string, error) {
		os.RemoveAll(staging)
		if serr := start(); serr != nil {
			return "", fmt.Errorf("%v; and %v", err, serr)
		}
		return "", err
	}

	// Counted again now it is stopped: it may have written as it stopped.
	if files, bytes, err = treeSize(from); err != nil {
		return fail(fmt.Errorf("reading %s: %w", from, err))
	}
	progress(fmt.Sprintf("Copying %d files, %s, to %s", files, human(bytes), to))
	m, under, _ := l.diskAt(to)
	keepOwners := !under || nas.Writable(m.FSType)
	last := time.Now()
	cf, cb, err := copyTree(ctx, from, staging, keepOwners, func(n, b int64) {
		if time.Since(last) > 2*time.Second {
			last = time.Now()
			progress(fmt.Sprintf("Copied %d of %d files, %s of %s", n, files, human(b), human(bytes)))
		}
	})
	if err != nil {
		return fail(fmt.Errorf("copying %s to %s: %w", from, to, err))
	}
	progress("Checking the copy")
	syscall.Sync() // on the disk, not in memory, before the old place is let go
	vf, vb, err := treeSize(staging)
	if err != nil || cf != files || cb != bytes || vf != files || vb != bytes {
		return fail(fmt.Errorf("the copy at %s does not match %s (%d files, %s there; %d files, %s here); "+
			"nothing was switched", to, from, vf, human(vb), files, human(bytes)))
	}
	if landsOnOld {
		if err := os.RemoveAll(to); err != nil {
			return fail(fmt.Errorf("removing the old copy at %s: %w", to, err))
		}
		l.forgetOld(a.ID, to)
	} else {
		os.Remove(to) // an empty folder, if one was there
	}
	if err := os.Rename(staging, to); err != nil {
		return fail(err)
	}

	// The switch: its unit, from now on, says the new place.
	newData := have.Data
	if folder == "" {
		newData = to
		if to == home {
			newData = ""
		}
	} else {
		folders[folder] = to
	}
	if _, err := l.setupApp(ctx, a, folders, newData, func(string) {}, false); err != nil {
		/* Back as it was: its unit, and then the copy taken away -- only
		 * then, since a unit not put back may be using it (review). */
		old := a.DefaultFolders()
		for k, v := range have.Folders {
			old[k] = v
		}
		if _, rerr := l.setupApp(context.WithoutCancel(ctx), a, old, have.Data, func(string) {}, false); rerr != nil {
			return "", fmt.Errorf("switching %s to %s: %v; and putting it back: %v -- the copy at %s is kept, "+
				"and %s is stopped", a.Name, to, err, rerr, to, a.Name)
		}
		os.RemoveAll(to)
		if serr := start(); serr != nil {
			return "", fmt.Errorf("switching %s to %s: %v; and %v", a.Name, to, err, serr)
		}
		return "", fmt.Errorf("switching %s to %s: %w; it is where it was", a.Name, to, err)
	}
	l.recordOld(apps.OldCopy{App: a.ID, Folder: folder, Path: from, MovedTo: to, Files: files, Bytes: bytes,
		At: time.Now().UTC()})
	said := fmt.Sprintf("moved %d files, %s, to %s; the old copy is kept at %s until it is removed",
		files, human(bytes), to, from)
	if err := start(); err != nil {
		return said, fmt.Errorf("%s, and %v", said, err)
	}
	return said, nil
}

/* dropOld removes an old copy a move left: only one on the list, and not
 * while any app's unit uses it, or anything in it, or anything it is in. */
func (l *Local) dropOld(ctx context.Context, a apps.App, path string, progress func(string)) (string, error) {
	cfg := l.cfg.Apps
	var c *apps.OldCopy
	for _, x := range apps.OldCopies(cfg.DataRoot) {
		if x.App == a.ID && x.Path == path {
			x := x
			c = &x
		}
	}
	if c == nil {
		return "", fmt.Errorf("%s is not an old copy of %s the panel kept", path, a.Name)
	}
	if path == cfg.DataRoot || path == "/" {
		return "", fmt.Errorf("%s is not removed", path)
	}
	for _, m := range nas.PanelMounts(l.cfg.Disks.UnitDir) {
		if nas.Under(m.At, path) {
			return "", fmt.Errorf("%s is the disk %s, or holds it", path, m.Name)
		}
	}
	// On a disk not mounted: what is there is the empty folder, not the copy (review).
	if m, under, mounted := l.diskAt(path); under && !mounted {
		return "", fmt.Errorf("%s is on the disk %s, which is not mounted; plug it in to remove it", path, m.Name)
	}
	if in := nas.MountsUnder(l.cfg.Disks.Roots.Proc, path); len(in) > 0 {
		return "", fmt.Errorf("%s is mounted inside %s; unmount it first", in[0], path)
	}
	if who := l.usedBy(path); who != "" {
		return "", fmt.Errorf("%s uses %s; it is not an old copy any more", who, path)
	}
	if _, err := os.Lstat(path); err == nil {
		progress("Removing " + path)
		if err := os.RemoveAll(path); err != nil {
			return "", fmt.Errorf("removing %s: %w", path, err)
		}
	}
	l.forgetOld(a.ID, path)
	return fmt.Sprintf("removed the old copy at %s (%s)", path, human(c.Bytes)), nil
}

// usedBy names an app whose unit uses path, or something in it or around it.
func (l *Local) usedBy(path string) string {
	cfg := l.cfg.Apps
	entries, _ := os.ReadDir(cfg.UnitDir)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "panel-") || !strings.HasSuffix(e.Name(), ".service") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(cfg.UnitDir, e.Name()))
		if err != nil {
			continue
		}
		in, ok := apps.ReadUnit(string(b))
		if !ok {
			continue
		}
		data := in.Data
		if data == "" {
			data = filepath.Join(cfg.DataRoot, in.ID)
		}
		paths := []string{data}
		for _, p := range in.Folders {
			paths = append(paths, p)
		}
		for _, p := range paths {
			if overlaps(p, path) {
				if a, ok := cfg.Lookup(in.ID); ok {
					return a.Name
				}
				return in.ID
			}
		}
	}
	return ""
}

func (l *Local) recordOld(c apps.OldCopy) {
	list := apps.OldCopies(l.cfg.Apps.DataRoot)
	list = slices.DeleteFunc(list, func(x apps.OldCopy) bool { return x.App == c.App && x.Path == c.Path })
	l.writeOld(append(list, c))
}

func (l *Local) forgetOld(app, path string) {
	list := apps.OldCopies(l.cfg.Apps.DataRoot)
	l.writeOld(slices.DeleteFunc(list, func(x apps.OldCopy) bool { return x.App == app && x.Path == path }))
}

func (l *Local) writeOld(list []apps.OldCopy) {
	if list == nil {
		list = []apps.OldCopy{}
	}
	b, _ := json.MarshalIndent(list, "", "  ")
	os.MkdirAll(l.cfg.Apps.DataRoot, 0o755)
	if err := durable.WriteFile(apps.OldCopiesFile(l.cfg.Apps.DataRoot), append(b, '\n'), 0o644); err != nil {
		l.cfg.Logger.Printf("apps: the list of old copies could not be written: %v", err)
	}
}

// treeSize counts the files under root, and their bytes. Links are not followed.
func treeSize(root string) (files, bytes int64, err error) {
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			fi, err := d.Info()
			if err != nil {
				return err
			}
			files++
			bytes += fi.Size()
		}
		return nil
	})
	return
}

// freeAt is the room on the filesystem path is, or would be, on.
func freeAt(path string) (uint64, bool) {
	for p := path; ; p = filepath.Dir(p) {
		var st syscall.Statfs_t
		if err := syscall.Statfs(p, &st); err == nil {
			return st.Bavail * uint64(st.Bsize), true
		}
		if p == "/" || p == "." {
			return 0, false
		}
	}
}

/* copyTree copies src to dst, which must not exist: folders, files and
 * links, with their modes and times, and their owners where the disk
 * keeps them. Anything else (a socket, a pipe) is not copied. tick hears
 * the files and bytes copied so far. */
func copyTree(ctx context.Context, src, dst string, keepOwners bool, tick func(files, bytes int64)) (files, bytes int64, err error) {
	type dirMeta struct {
		path string
		fi   fs.FileInfo
	}
	var dirs []dirMeta
	meta := func(p string, fi fs.FileInfo, link bool) error {
		if keepOwners {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				if err := os.Lchown(p, int(st.Uid), int(st.Gid)); err != nil {
					return err
				}
			}
		}
		if link {
			return nil
		}
		if err := os.Chmod(p, fi.Mode().Perm()|fi.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)); err != nil && keepOwners {
			return err
		}
		os.Chtimes(p, fi.ModTime(), fi.ModTime())
		return nil
	}
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		fi, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := os.Mkdir(target, 0o700); err != nil {
				return err
			}
			dirs = append(dirs, dirMeta{target, fi})
		case d.Type().IsRegular():
			n, err := copyFileFn(p, target)
			if err != nil {
				return err
			}
			if err := meta(target, fi, false); err != nil {
				return err
			}
			files++
			bytes += n
			tick(files, bytes)
		case d.Type()&fs.ModeSymlink != 0:
			dest, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.Symlink(dest, target); err != nil {
				return err
			}
			if err := meta(target, fi, true); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return files, bytes, err
	}
	// Folders last, deepest first: their times are set once nothing more is added.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := meta(dirs[i].path, dirs[i].fi, false); err != nil {
			return files, bytes, err
		}
	}
	return files, bytes, nil
}

// copyFileFn is copyFile; a test makes it fail.
var copyFileFn = copyFile

func copyFile(src, dst string) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// human is a size as the page says it: 4.2 GB.
func human(b int64) string {
	const unit = 1000
	if b < unit {
		return fmt.Sprintf("%d bytes", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "kMGTPE"[exp])
}
