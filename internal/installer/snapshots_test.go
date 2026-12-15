package installer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/nas"
)

/* Snapshots (1.191.0). No btrfs here either: its stand-in copies the disk
 * for a snapshot -- what one looks like from outside -- and removes one to
 * let it go. */

func snapBench(t *testing.T) (*mirrorBench, string, *time.Time) {
	t.Helper()
	b := newMirrorBench(t, []string{"sdx1"}, []bool{false}, 10<<30, 0)
	at := filepath.Join(b.cfg.MountRoot, "disk1")
	p := filepath.Join(b.root, "bin", "btrfs-snap")
	os.WriteFile(p, []byte("#!/bin/sh\necho \"btrfs $*\" >> '"+b.calls+"'\n"+`case "$1 $2" in
"subvolume snapshot") mkdir -p "$5" && (cd "$4" && tar --exclude=./.snapshots -cf - .) | (cd "$5" && tar -xf -);;
"subvolume delete") rm -rf "$3";;
esac
`), 0o755)
	now := time.Date(2026, 10, 17, 14, 20, 0, 0, time.UTC)
	d := &b.l.cfg.Disks
	d.Btrfs, d.Loc = p, time.UTC
	d.Now = func() time.Time { return now }
	d.SizeOf = func(string) (int64, int64) { return 100 << 30, 50 << 30 }
	b.cfg = *d
	return b, at, &now
}

func (b *mirrorBench) snap(t *testing.T) SnapDisk {
	t.Helper()
	out, err := b.l.Disk(context.Background(), DiskRequest{Op: "snapshot"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rep SnapReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return rep.Disks["disk1"]
}

func TestASnapshotAnHourAndThoseKept(t *testing.T) {
	b, at, now := snapBench(t)
	os.WriteFile(filepath.Join(at, "a.txt"), []byte("one"), 0o644)
	d := b.snap(t)
	if len(d.Snaps) != 1 || d.Snaps[0] != "@GMT-2026.10.17-14.20.00" || d.Problem != "" {
		t.Fatalf("first: %+v\n%s", d, b.asked())
	}
	if fi, err := os.Stat(filepath.Join(at, nas.SnapDir)); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("the snapshots' folder: %v %v", fi, err)
	}
	if !strings.Contains(b.asked(), "btrfs subvolume snapshot -r "+at+" "+filepath.Join(at, nas.SnapDir, d.Snaps[0])+"\n") {
		t.Errorf("asked:\n%s", b.asked())
	}
	// Again this hour: nothing taken.
	*now = now.Add(30 * time.Minute)
	if d = b.snap(t); len(d.Snaps) != 1 {
		t.Errorf("twice in an hour: %+v", d)
	}
	// Every hour for three days: a day's every one, and one a day before.
	for i := 0; i < 72; i++ {
		*now = now.Add(time.Hour)
		d = b.snap(t)
	}
	if len(d.Snaps) < 24+2 || len(d.Snaps) > 24+4 {
		t.Errorf("kept %d: %v", len(d.Snaps), d.Snaps)
	}
	// Nearly full: none taken, the oldest let go -- one an hour, not one a minute.
	b.l.cfg.Disks.SizeOf = func(string) (int64, int64) { return 100 << 30, 1 << 30 }
	n := len(d.Snaps)
	*now = now.Add(time.Hour)
	d = b.snap(t)
	// The oldest, and any an hour on has put past keeping.
	if d.Paused == "" || len(d.Snaps) >= n || d.Snaps[len(d.Snaps)-1] >= nas.SnapName(*now) {
		t.Errorf("nearly full: %d of %d, %+v", len(d.Snaps), n, d.Paused)
	}
	n = len(d.Snaps)
	*now = now.Add(time.Minute)
	if d = b.snap(t); len(d.Snaps) != n {
		t.Errorf("let go of another within the hour: %d", len(d.Snaps))
	}
	// Not mounted: not listed, nothing taken.
	b.unmounted()
	out, _ := b.l.Disk(context.Background(), DiskRequest{Op: "snapshot"}, nil)
	if strings.Contains(out, "disk1") {
		t.Errorf("a disk not mounted: %s", out)
	}
}

func TestASnapshotIsBrowsedAndRestoredFrom(t *testing.T) {
	b, at, now := snapBench(t)
	ctx := context.Background()
	os.MkdirAll(filepath.Join(at, "Films", "Old"), 0o755)
	os.WriteFile(filepath.Join(at, "Films", "a.txt"), []byte("first"), 0o644)
	os.WriteFile(filepath.Join(at, "Films", "b.txt"), []byte("bee"), 0o644)
	os.WriteFile(filepath.Join(at, "Films", "Old", "c.txt"), []byte("sea"), 0o644)
	os.Symlink("/etc", filepath.Join(at, "Films", "out"))
	snap := b.snap(t).Snaps[0]
	*now = now.Add(time.Hour)
	// Since: a.txt changed, b.txt and Old deleted.
	os.WriteFile(filepath.Join(at, "Films", "a.txt"), []byte("second, longer"), 0o644)
	os.Remove(filepath.Join(at, "Films", "b.txt"))
	os.RemoveAll(filepath.Join(at, "Films", "Old"))

	ls := func(p string) ([]nas.SnapEntry, error) {
		out, err := b.l.Disk(ctx, DiskRequest{Op: "snapls", Name: "disk1", Snap: snap, Path: p}, nil)
		if err != nil {
			return nil, err
		}
		var got struct{ Entries []nas.SnapEntry }
		json.Unmarshal([]byte(out), &got)
		return got.Entries, nil
	}
	top, err := ls("")
	if err != nil || len(top) != 1 || top[0].Name != "Films" || !top[0].Dir {
		t.Fatalf("the top, without the snapshots' folder: %+v %v", top, err)
	}
	films, _ := ls("Films")
	var words []string
	for _, e := range films {
		words = append(words, e.Name+":"+e.Now)
	}
	if strings.Join(words, " ") != "Old:gone a.txt:changed b.txt:gone out:same" {
		t.Errorf("Films: %s", strings.Join(words, " "))
	}
	if _, err := ls("Films/out"); err == nil {
		t.Error("a link followed out of the snapshot")
	}
	if _, err := ls("Films/a.txt"); err == nil {
		t.Error("a file listed as a folder")
	}

	restore := func(p string) (string, error) {
		return b.l.Disk(ctx, DiskRequest{Op: "restore", Name: "disk1", Snap: snap, Path: p}, nil)
	}
	// Gone: back where it was.
	if out, err := restore("Films/b.txt"); err != nil || !strings.Contains(out, "as it was") {
		t.Fatalf("b.txt: %s %v", out, err)
	}
	if got, _ := os.ReadFile(filepath.Join(at, "Films", "b.txt")); string(got) != "bee" {
		t.Errorf("b.txt: %q", got)
	}
	// Changed: beside it, the one there now untouched.
	if out, err := restore("Films/a.txt"); err != nil || !strings.Contains(out, "a (17 Oct 2026 14.20).txt") {
		t.Fatalf("a.txt: %s %v", out, err)
	}
	if got, _ := os.ReadFile(filepath.Join(at, "Films", "a.txt")); string(got) != "second, longer" {
		t.Errorf("the one there now was written over: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(at, "Films", "a (17 Oct 2026 14.20).txt")); string(got) != "first" {
		t.Errorf("the one restored: %q", got)
	}
	// A folder, whole.
	if _, err := restore("Films/Old"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(at, "Films", "Old", "c.txt")); string(got) != "sea" {
		t.Errorf("Old/c.txt: %q", got)
	}
	// What is in a folder that is gone: that folder first.
	os.RemoveAll(filepath.Join(at, "Films", "Old"))
	if _, err := restore("Films/Old/c.txt"); err == nil || !strings.Contains(err.Error(), "restore that folder instead") {
		t.Errorf("into a folder gone: %v", err)
	}
	// The folder it goes into a link now: refused, nothing written through it.
	os.RemoveAll(filepath.Join(at, "Films"))
	elsewhere := t.TempDir()
	os.Symlink(elsewhere, filepath.Join(at, "Films"))
	if _, err := restore("Films/b.txt"); err == nil {
		t.Error("restored through a link")
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Errorf("written through a link: %v", ents)
	}
	// Refused before anything is looked at.
	for _, r := range []DiskRequest{
		{Op: "restore", Name: "disk1", Snap: snap, Path: "../etc"},
		{Op: "restore", Name: "disk1", Snap: snap, Path: ".snapshots/" + snap},
		{Op: "restore", Name: "disk1", Snap: "latest", Path: "Films"},
		{Op: "restore", Name: "disk1", Snap: snap},
		{Op: "restore", Name: "nope", Snap: snap, Path: "Films"},
		{Op: "restore", Name: "disk1", Snap: "@GMT-2020.01.01-00.00.00", Path: "Films"},
	} {
		if _, err := b.l.Disk(ctx, r, nil); err == nil {
			t.Errorf("taken: %+v", r)
		}
	}
	// No leftovers of the copying.
	ents, _ := os.ReadDir(at)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), nas.RestoringPrefix) {
			t.Errorf("left: %s", e.Name())
		}
	}
}
