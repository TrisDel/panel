package installer

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"panel/internal/apps"
	"panel/internal/nas"
)

/* moveBench: an app set up with a stand-in podman and systemctl, and two
 * disks the panel mounts under /srv -- films (btrfs) and stick (exFAT) --
 * which are directories here, "mounted" in a mountinfo of the test's. */
type moveBench struct {
	l        *Local
	a        apps.App
	dir      string // the test's own: units, the stand-ins, the apps' data
	base     string // under /srv: the folders and the disks
	calls    string
	active   string
	films    string
	stick    string
	unitPath string
}

func newMoveBench(t *testing.T) *moveBench {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root: chown")
	}
	base := testLibrary(t)
	dir := t.TempDir()
	b := &moveBench{dir: dir, base: base, calls: filepath.Join(dir, "calls"), active: filepath.Join(dir, "active"),
		films: filepath.Join(base, "mnt", "films"), stick: filepath.Join(base, "mnt", "stick")}
	for _, d := range []string{"units", "bin", "proc/self"} {
		os.MkdirAll(filepath.Join(dir, d), 0o755)
	}
	os.MkdirAll(b.films, 0o755)
	os.MkdirAll(b.stick, 0o755)
	sc := filepath.Join(dir, "bin/systemctl")
	os.WriteFile(sc, []byte(`#!/bin/sh
echo "$*" >> `+b.calls+`
case "$1" in
is-active) [ -e `+b.active+` ];;
stop) rm -f `+b.active+`;;
start) touch `+b.active+`;;
esac
`), 0o755)
	podman := filepath.Join(dir, "bin/podman")
	os.WriteFile(podman, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	units := filepath.Join(dir, "units")
	os.WriteFile(filepath.Join(units, nas.UnitName("films")), []byte(nas.MountUnit("films", b.films, "u1", "btrfs")), 0o644)
	os.WriteFile(filepath.Join(units, nas.UnitName("stick")), []byte(nas.MountUnit("stick", b.stick, "u2", "exfat")), 0o644)
	os.WriteFile(filepath.Join(dir, "proc/self/mountinfo"), []byte("20 1 179:2 / / rw - ext4 /dev/mmcblk0p2 rw\n"+
		"30 20 8:1 / "+b.films+" rw - btrfs /dev/sda1 rw\n"+
		"31 20 8:17 / "+b.stick+" rw - exfat /dev/sdb1 rw\n"), 0o644)
	b.a = apps.App{ID: "paneltest", Name: "Test", Version: "1", Category: "tools",
		Summary: "a test", About: "a test", Image: "localhost/panel-apps-test", Tag: "1",
		Dirs: []apps.Dir{{Name: "config", At: "/config"}, {Name: "cache", At: "/cache"}},
		Folders: []apps.Folder{{ID: "media", Label: "Media", Default: "/srv/media", At: "/media"},
			{ID: "drop", Label: "Drop", Default: "/srv/drop", At: "/drop", Write: true}},
		Ports:  []apps.Port{{Name: "web", Proto: "tcp", Port: 8096, Scope: "local", Web: true}},
		Health: apps.Health{Port: 8096, Path: "/"}}
	b.l = NewLocal(Config{Logger: log.New(io.Discard, "", 0),
		Apps: AppConfig{UnitDir: units, DataRoot: filepath.Join(dir, "apps"), Podman: podman, Systemctl: sc,
			Account: "nobody", Lookup: func(id string) (apps.App, bool) { return b.a, id == b.a.ID }},
		Disks: DiskConfig{Roots: nas.Roots{Sys: filepath.Join(dir, "sys"), Proc: filepath.Join(dir, "proc"), Run: filepath.Join(dir, "run")}, UnitDir: units,
			MountRoot: filepath.Join(base, "mnt"), Systemctl: sc}})
	b.unitPath = filepath.Join(units, b.a.Unit())
	if out, err := b.l.App(context.Background(), AppRequest{Op: "setup", App: b.a.ID,
		Folders: map[string]string{"media": filepath.Join(base, "media"), "drop": filepath.Join(base, "drop")}}, nil); err != nil {
		t.Fatalf("setting it up: %v %s", err, out)
	}
	// What it has: its settings, a link, a folder in a folder; and a film.
	data := filepath.Join(dir, "apps", b.a.ID)
	os.WriteFile(filepath.Join(data, "config", "settings.xml"), []byte("<settings/>"), 0o640)
	os.Chown(filepath.Join(data, "config", "settings.xml"), 65534, 65534)
	os.MkdirAll(filepath.Join(data, "config", "metadata", "people"), 0o750)
	os.WriteFile(filepath.Join(data, "config", "metadata", "people", "a.jpg"), []byte("jpeg"), 0o644)
	os.Symlink("settings.xml", filepath.Join(data, "config", "current.xml"))
	os.WriteFile(filepath.Join(base, "media", "film.mkv"), []byte("a film"), 0o644)
	os.WriteFile(b.active, nil, 0o644) // it runs
	os.Remove(b.calls)
	return b
}

func (b *moveBench) unit(t *testing.T) apps.Installed {
	t.Helper()
	in, ok := apps.ReadUnit(string(mustReadFile(t, b.unitPath)))
	if !ok {
		t.Fatal("the unit is not the panel's")
	}
	return in
}

func (b *moveBench) said() string {
	s, _ := os.ReadFile(b.calls)
	os.Remove(b.calls)
	return string(s)
}

func (b *moveBench) move(folder, to string) (string, error) {
	return b.l.App(context.Background(), AppRequest{Op: "move", App: b.a.ID, Folder: folder, To: to}, nil)
}

func TestAnAppsOwnDataMovesToADiskAndTheOldCopyIsKept(t *testing.T) {
	b := newMoveBench(t)
	home := filepath.Join(b.dir, "apps", b.a.ID)
	to := apps.DataDirOn(b.films, b.a.ID)
	var lines []string
	out, err := b.l.App(context.Background(), AppRequest{Op: "move", App: b.a.ID, To: to},
		func(s string) { lines = append(lines, s) })
	if err != nil {
		t.Fatalf("moving its data: %v", err)
	}
	if !strings.Contains(out, "moved 2 files") || !strings.Contains(out, "old copy is kept at "+home) {
		t.Errorf("said: %s", out)
	}
	// Stopped, and started again once it was switched.
	if got := b.said(); !strings.Contains(got, "stop panel-paneltest.service\n") ||
		!strings.HasSuffix(got, "start panel-paneltest.service\n") {
		t.Errorf("systemctl was asked:\n%s", got)
	}
	if _, err := os.Stat(b.active); err != nil {
		t.Error("it was not started again")
	}
	// The unit runs it from there, and waits for the disk.
	u := string(mustReadFile(t, b.unitPath))
	if b.unit(t).Data != to || !strings.Contains(u, "--volume "+to+"/config:/config") ||
		!strings.Contains(u, "RequiresMountsFor="+to+" ") {
		t.Errorf("the unit:\n%s", u)
	}
	// Everything, as it was: contents, owner, mode, the link.
	cfg := filepath.Join(to, "config")
	if s, _ := os.ReadFile(filepath.Join(cfg, "settings.xml")); string(s) != "<settings/>" {
		t.Errorf("settings: %q", s)
	}
	if fi, err := os.Stat(filepath.Join(cfg, "settings.xml")); err != nil || fi.Mode().Perm() != 0o640 ||
		fi.Sys().(*syscall.Stat_t).Uid != 65534 {
		t.Errorf("settings' mode and owner: %v %v", fi.Mode(), err)
	}
	if l, _ := os.Readlink(filepath.Join(cfg, "current.xml")); l != "settings.xml" {
		t.Errorf("the link: %q", l)
	}
	if _, err := os.Stat(filepath.Join(cfg, "metadata", "people", "a.jpg")); err != nil {
		t.Error(err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(to)); len(entries) != 1 {
		t.Errorf("left beside it: %v", entries)
	}
	// The old copy: there, and on the list.
	if _, err := os.Stat(filepath.Join(home, "config", "settings.xml")); err != nil {
		t.Error("the old copy is gone")
	}
	old := apps.OldCopies(b.l.cfg.Apps.DataRoot)
	if len(old) != 1 || old[0].Path != home || old[0].MovedTo != to || old[0].Folder != "" || old[0].Files != 2 {
		t.Errorf("the list: %+v", old)
	}

	// An update keeps it there: only a move changes it.
	if _, err := b.l.App(context.Background(), AppRequest{Op: "setup", App: b.a.ID, Keep: true}, nil); err != nil {
		t.Fatal(err)
	}
	if b.unit(t).Data != to {
		t.Errorf("after an update its data is at %q", b.unit(t).Data)
	}
	// The disk is not ejected while it is there.
	if _, err := b.l.Disk(context.Background(), DiskRequest{Op: "eject", Name: "films"}, nil); err == nil ||
		!strings.Contains(err.Error(), "Test keeps its data on films") {
		t.Errorf("ejected under it: %v", err)
	}

	// The old copy is removed when asked; not one in use, nor one not on the list.
	if _, err := b.l.App(context.Background(), AppRequest{Op: "drop", App: b.a.ID, Path: b.films}, nil); err == nil {
		t.Error("removed something not on the list")
	}
	b.l.recordOld(apps.OldCopy{App: b.a.ID, Path: to})
	if _, err := b.l.App(context.Background(), AppRequest{Op: "drop", App: b.a.ID, Path: to}, nil); err == nil ||
		!strings.Contains(err.Error(), "Test uses") {
		t.Errorf("removed what it uses: %v", err)
	}
	b.l.forgetOld(b.a.ID, to)
	if out, err := b.l.App(context.Background(), AppRequest{Op: "drop", App: b.a.ID, Path: home}, nil); err != nil {
		t.Errorf("removing the old copy: %v", err)
	} else if !strings.Contains(out, "removed the old copy at "+home) {
		t.Errorf("said: %s", out)
	}
	if _, err := os.Stat(home); err == nil || len(apps.OldCopies(b.l.cfg.Apps.DataRoot)) != 0 {
		t.Error("the old copy is still there, or on the list")
	}

	// And back home again, with the disk's copy kept in turn.
	if _, err := b.move("", home); err != nil {
		t.Fatalf("moving it back: %v", err)
	}
	if b.unit(t).Data != "" || !strings.Contains(string(mustReadFile(t, b.unitPath)), "--volume "+home+"/config:/config") {
		t.Errorf("back home, the unit:\n%s", mustReadFile(t, b.unitPath))
	}
	if old := apps.OldCopies(b.l.cfg.Apps.DataRoot); len(old) != 1 || old[0].Path != to {
		t.Errorf("the list: %+v", old)
	}
	// Onto its own old copy, which is stale: replaced.
	os.WriteFile(filepath.Join(home, "config", "settings.xml"), []byte("<newer/>"), 0o640)
	if _, err := b.move("", to); err != nil {
		t.Fatalf("moving onto its old copy: %v", err)
	}
	if s, _ := os.ReadFile(filepath.Join(to, "config", "settings.xml")); string(s) != "<newer/>" {
		t.Errorf("the old copy was not replaced: %q", s)
	}
	if old := apps.OldCopies(b.l.cfg.Apps.DataRoot); len(old) != 1 || old[0].Path != home {
		t.Errorf("the list: %+v", old)
	}
}

func TestAMoveIsRefusedWhereItCannotGo(t *testing.T) {
	b := newMoveBench(t)
	os.MkdirAll(filepath.Join(b.films, "full"), 0o755)
	os.WriteFile(filepath.Join(b.films, "full", "x"), nil, 0o644)
	for name, c := range map[string]struct{ folder, to, want string }{
		"its data anywhere but panel-apps": {"", filepath.Join(b.films, "data"), "panel-apps/paneltest"},
		"a folder it writes, on exFAT":     {"drop", filepath.Join(b.stick, "drop"), "which is exfat"},
		"its data, on exFAT":               {"", apps.DataDirOn(b.stick, "paneltest"), "which is exfat"},
		"a place with files":               {"media", filepath.Join(b.films, "full"), "already has files"},
		"into itself":                      {"media", filepath.Join(b.base, "media", "sub"), "into itself"},
		"onto its other folder":            {"media", filepath.Join(b.base, "drop"), "folder"},
		"where it is":                      {"media", filepath.Join(b.base, "media"), "already at"},
		"a folder it does not have":        {"music", filepath.Join(b.films, "music"), "no folder"},
	} {
		if _, err := b.move(c.folder, c.to); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Ejected: nothing goes there.
	os.WriteFile(filepath.Join(b.dir, "proc/self/mountinfo"), []byte("20 1 179:2 / / rw - ext4 /dev/mmcblk0p2 rw\n"), 0o644)
	if _, err := b.move("media", filepath.Join(b.films, "media")); err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Errorf("onto a disk not mounted: %v", err)
	}
	if got := b.said(); strings.Contains(got, "stop") {
		t.Errorf("it was stopped for a move that was refused:\n%s", got)
	}
}

func TestALibraryMovesToAnExFATDiskAndAFailedCopyChangesNothing(t *testing.T) {
	b := newMoveBench(t)
	before := string(mustReadFile(t, b.unitPath))
	// A copy that fails part way: taken away, the app started where it was.
	copyFileFn = func(src, dst string) (int64, error) { return 0, errors.New("the disk was pulled out") }
	_, err := b.move("media", filepath.Join(b.stick, "media"))
	copyFileFn = copyFile
	if err == nil || !strings.Contains(err.Error(), "the disk was pulled out") {
		t.Fatalf("a failed copy: %v", err)
	}
	if string(mustReadFile(t, b.unitPath)) != before {
		t.Error("the unit was changed by a move that failed")
	}
	if entries, _ := os.ReadDir(b.stick); len(entries) != 0 {
		t.Errorf("left on the disk: %v", entries)
	}
	if _, err := os.Stat(b.active); err != nil {
		t.Error("it was not started again")
	}
	if len(apps.OldCopies(b.l.cfg.Apps.DataRoot)) != 0 {
		t.Error("a failed move left an old copy on the list")
	}
	// A library it only reads goes to exFAT: owners are not kept there.
	if _, err := b.move("media", filepath.Join(b.stick, "media")); err != nil {
		t.Fatalf("a library onto exFAT: %v", err)
	}
	if b.unit(t).Folders["media"] != filepath.Join(b.stick, "media") {
		t.Errorf("the unit: %+v", b.unit(t))
	}
	if s, _ := os.ReadFile(filepath.Join(b.stick, "media", "film.mkv")); string(s) != "a film" {
		t.Errorf("the film: %q", s)
	}
}

// A copy that comes out short is not switched to.
func TestACopyThatDoesNotMatchIsNotUsed(t *testing.T) {
	b := newMoveBench(t)
	copyFileFn = func(src, dst string) (int64, error) {
		n, err := copyFile(src, dst)
		os.Truncate(dst, 1) // as a disk that lost the end of it
		return n, err
	}
	_, err := b.move("media", filepath.Join(b.films, "media"))
	copyFileFn = copyFile
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a short copy: %v", err)
	}
	if b.unit(t).Folders["media"] != filepath.Join(b.base, "media") {
		t.Errorf("switched to a short copy: %+v", b.unit(t))
	}
	if entries, _ := os.ReadDir(b.films); len(entries) != 0 {
		t.Errorf("left on the disk: %v", entries)
	}
}

// Removed with its data: its data where it moved, and the old copies of it; not its folders'.
func TestPurgingAnAppDeletesItsDataWhereItMoved(t *testing.T) {
	b := newMoveBench(t)
	home := filepath.Join(b.dir, "apps", b.a.ID)
	to := apps.DataDirOn(b.films, b.a.ID)
	if _, err := b.move("", to); err != nil {
		t.Fatal(err)
	}
	if _, err := b.move("media", filepath.Join(to, "media")); err == nil || !strings.Contains(err.Error(), "keeps its own data") {
		t.Errorf("a folder into its data: %v", err)
	}
	if _, err := b.move("media", filepath.Join(b.films, "media")); err != nil {
		t.Fatal(err)
	}
	if out, err := b.l.App(context.Background(), AppRequest{Op: "remove", App: b.a.ID, Purge: true}, nil); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, p := range []string{to, home} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	old := apps.OldCopies(b.l.cfg.Apps.DataRoot)
	if len(old) != 1 || old[0].Folder != "media" {
		t.Errorf("the list: %+v", old)
	}
	if _, err := os.Stat(filepath.Join(b.base, "media", "film.mkv")); err != nil {
		t.Error("the library's old copy was deleted")
	}
}

// What the installer's line refuses before anything is looked at.
func TestAMoveRequestIsCheckedOnTheLine(t *testing.T) {
	for _, r := range []AppRequest{
		{Op: "move", App: "jellyfin", Folder: "media", To: "/etc/films"},
		{Op: "move", App: "jellyfin", Folder: "films", To: "/srv/films"},
		{Op: "move", App: "jellyfin", To: "/srv/films/panel-apps/syncthing"},
		{Op: "move", App: "jellyfin", To: "/srv/films/../jellyfin"},
		{Op: "drop", App: "jellyfin", Path: "/"},
		{Op: "drop", App: "jellyfin", Path: "srv/media"},
	} {
		if r.Check() == nil {
			t.Errorf("%+v was let through", r)
		}
	}
	for _, r := range []AppRequest{
		{Op: "move", App: "jellyfin", Folder: "media", To: "/srv/films/media"},
		{Op: "move", App: "jellyfin", To: "/srv/films/panel-apps/jellyfin"},
		{Op: "move", App: "jellyfin", To: "/var/lib/panel/apps/jellyfin"},
		{Op: "drop", App: "jellyfin", Path: "/srv/media"},
		// The old copy of its own data, at home (review, 1.115.0).
		{Op: "drop", App: "jellyfin", Path: "/var/lib/panel/apps/jellyfin"},
	} {
		if err := r.Check(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
}

// Review, 1.115.0: what a move must not touch.
func TestAMoveLeavesOtherAppsAndOtherMountsAlone(t *testing.T) {
	b := newMoveBench(t)
	// Another app of the panel's keeps its folder at shared.
	shared := filepath.Join(b.base, "shared")
	os.MkdirAll(shared, 0o755)
	os.WriteFile(filepath.Join(shared, "live.txt"), []byte("theirs"), 0o644)
	os.WriteFile(filepath.Join(b.dir, "units", "panel-other.service"), []byte(apps.Marker+" (test)\n"+
		"# panel-app: other 1 localhost/other:1\n# panel-folder: sync "+shared+"\n\n[Unit]\n"), 0o644)
	if _, err := b.move("media", shared); err == nil || !strings.Contains(err.Error(), "other uses") {
		t.Errorf("onto another app's folder: %v", err)
	}
	// Recorded as an old copy of this one's, it is still not replaced.
	b.l.recordOld(apps.OldCopy{App: b.a.ID, Folder: "media", Path: shared})
	if _, err := b.move("media", shared); err == nil {
		t.Error("another app's folder was replaced as an old copy")
	}
	if s, _ := os.ReadFile(filepath.Join(shared, "live.txt")); string(s) != "theirs" {
		t.Errorf("their file: %q", s)
	}
	b.l.forgetOld(b.a.ID, shared)

	// A disk somebody mounted inside the library: neither copied nor erased.
	mi := filepath.Join(b.dir, "proc/self/mountinfo")
	was, _ := os.ReadFile(mi)
	usb := filepath.Join(b.base, "media", "usb")
	os.WriteFile(mi, append(append([]byte{}, was...), []byte("40 20 8:33 / "+usb+" rw - vfat /dev/sdc1 rw\n")...), 0o644)
	if _, err := b.move("media", filepath.Join(b.films, "media")); err == nil || !strings.Contains(err.Error(), "mounted inside") {
		t.Errorf("a library with a disk inside: %v", err)
	}
	b.l.recordOld(apps.OldCopy{App: b.a.ID, Folder: "media", Path: filepath.Join(b.base, "media")})
	b.l.cfg.Apps.UnitDir = t.TempDir() // nobody uses it now
	if _, err := b.l.App(context.Background(), AppRequest{Op: "drop", App: b.a.ID, Path: filepath.Join(b.base, "media")}, nil); err == nil ||
		!strings.Contains(err.Error(), "mounted inside") {
		t.Errorf("an old copy with a disk inside: %v", err)
	}
	b.l.cfg.Apps.UnitDir = filepath.Join(b.dir, "units")
	os.WriteFile(mi, was, 0o644)
	if got := b.said(); strings.Contains(got, "stop") {
		t.Errorf("stopped for a move that was refused:\n%s", got)
	}

	// The disk's own mount point is not a folder on it.
	if _, err := b.move("media", b.films); err == nil {
		t.Error("moved onto the disk's mount point itself")
	}
	// An old copy on a disk that is not mounted is not forgotten as gone.
	b.l.recordOld(apps.OldCopy{App: b.a.ID, Path: filepath.Join(b.films, "old")})
	os.WriteFile(mi, []byte("20 1 179:2 / / rw - ext4 /dev/mmcblk0p2 rw\n"), 0o644)
	if _, err := b.l.App(context.Background(), AppRequest{Op: "drop", App: b.a.ID, Path: filepath.Join(b.films, "old")}, nil); err == nil ||
		!strings.Contains(err.Error(), "not mounted") {
		t.Errorf("an old copy on a disk not there: %v", err)
	}
}

// Stopped whatever it said: one waiting to restart would start mid-copy (review).
func TestAnAppNotRunningIsStoppedForTheCopyAndNotStarted(t *testing.T) {
	b := newMoveBench(t)
	os.Remove(b.active)
	if _, err := b.move("media", filepath.Join(b.films, "media")); err != nil {
		t.Fatal(err)
	}
	if got := b.said(); !strings.Contains(got, "stop panel-paneltest.service\n") || strings.Contains(got, "start ") {
		t.Errorf("systemctl was asked:\n%s", got)
	}
}

// Removed without its data while that is on a disk, and set up again: it finds it there (review).
func TestAnAppSetUpAgainFindsItsDataOnTheDisk(t *testing.T) {
	b := newMoveBench(t)
	to := apps.DataDirOn(b.films, b.a.ID)
	if _, err := b.move("", to); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := b.l.App(ctx, AppRequest{Op: "remove", App: b.a.ID}, nil); err != nil {
		t.Fatal(err)
	}
	// Its folders as the test's own, not the recipe's defaults under the real /srv.
	if _, err := b.l.App(ctx, AppRequest{Op: "setup", App: b.a.ID, Folders: map[string]string{
		"media": filepath.Join(b.base, "media"), "drop": filepath.Join(b.base, "drop")}}, nil); err != nil {
		t.Fatal(err)
	}
	if b.unit(t).Data != to {
		t.Errorf("set up again, its data is at %q", b.unit(t).Data)
	}
	if _, err := b.l.App(ctx, AppRequest{Op: "remove", App: b.a.ID}, nil); err != nil {
		t.Fatal(err)
	}
	// And removed with its data later: that one goes.
	if _, err := b.l.App(ctx, AppRequest{Op: "remove", App: b.a.ID, Purge: true}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(to); err == nil {
		t.Errorf("%s was left by a purge", to)
	}
}
