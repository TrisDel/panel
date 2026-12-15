package installer

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/apps"
	"panel/internal/nas"
)

/* Mirrors (1.119.0). No btrfs is made here -- the machine these run on
 * may have none in its kernel -- so the tools are stand-ins that record
 * what they are asked, and btrfs's changes /sys/fs/btrfs as the kernel
 * would: a disk added appears in devices/, a balance shows as the
 * filesystem's exclusive operation. */

const mirrorFS = "0f0e0d0c-aaaa-bbbb-cccc-111122223333"

type mirrorBench struct {
	l     *Local
	cfg   DiskConfig
	root  string
	calls string
	fs    string // /sys/fs/btrfs/<fsid>
}

func newMirrorBench(t *testing.T, devices []string, missing []bool, once, twice int64) *mirrorBench {
	t.Helper()
	root := t.TempDir()
	b := &mirrorBench{root: root, calls: filepath.Join(root, "calls")}
	sys, proc, run, dev := filepath.Join(root, "sys"), filepath.Join(root, "proc"), filepath.Join(root, "run"), filepath.Join(root, "dev")
	units, srv, bin := filepath.Join(root, "units"), filepath.Join(root, "srv"), filepath.Join(root, "bin")
	w := func(p, s string) { os.MkdirAll(filepath.Dir(p), 0o755); os.WriteFile(p, []byte(s), 0o644) }
	// sdx: the panel's disk1, btrfs, 234 GiB; sdy: a stick with exFAT on it, 64 GiB.
	w(filepath.Join(sys, "block/sdx/size"), "490733568")
	w(filepath.Join(sys, "block/sdx/dev"), "8:0")
	w(filepath.Join(sys, "block/sdx/sdx1/size"), "490731520")
	w(filepath.Join(sys, "block/sdx/sdx1/dev"), "8:1")
	w(filepath.Join(run, "udev/data/b8:1"), "E:ID_FS_TYPE=btrfs\nE:ID_FS_UUID="+mirrorFS+"\nE:ID_FS_UUID_SUB=sub-x\n")
	w(filepath.Join(sys, "block/sdy/size"), "134217728")
	w(filepath.Join(sys, "block/sdy/dev"), "8:16")
	w(filepath.Join(sys, "block/sdy/sdy1/size"), "134215680")
	w(filepath.Join(sys, "block/sdy/sdy1/dev"), "8:17")
	w(filepath.Join(run, "udev/data/b8:17"), "E:ID_FS_TYPE=exfat\nE:ID_FS_UUID=AB-CD\n")
	// sdy1 in disk1 already: a btrfs device of it, as udev records one.
	for _, d := range devices {
		if d == "sdy1" {
			w(filepath.Join(run, "udev/data/b8:17"), "E:ID_FS_TYPE=btrfs\nE:ID_FS_UUID="+mirrorFS+"\nE:ID_FS_UUID_SUB=sub-y\n")
		}
	}
	for _, d := range []string{"sdx", "sdx1", "sdy", "sdy1"} {
		w(filepath.Join(dev, d), "")
	}
	os.MkdirAll(filepath.Join(srv, "disk1"), 0o755)
	w(filepath.Join(proc, "self/mountinfo"), "20 1 179:2 / / rw - ext4 /dev/mmcblk0p2 rw\n"+
		"99 1 8:1 / "+filepath.Join(srv, "disk1")+" rw - btrfs /dev/sdx1 rw\n")
	w(filepath.Join(units, nas.UnitName("disk1")), nas.MountUnit("disk1", filepath.Join(srv, "disk1"), mirrorFS, "btrfs"))
	// The kernel's account of disk1.
	b.fs = filepath.Join(sys, "fs/btrfs", mirrorFS)
	for _, d := range devices {
		os.MkdirAll(filepath.Join(b.fs, "devices"), 0o755)
		os.Symlink("/dev/"+d, filepath.Join(b.fs, "devices", d))
	}
	for i, m := range missing {
		v := "0"
		if m {
			v = "1"
		}
		w(filepath.Join(b.fs, "devinfo", string(rune('1'+i)), "missing"), v)
	}
	if once > 0 {
		w(filepath.Join(b.fs, "allocation/data/single/used_bytes"), itoa(once))
	}
	if twice > 0 {
		w(filepath.Join(b.fs, "allocation/data/raid1/used_bytes"), itoa(twice))
	}
	w(filepath.Join(b.fs, "exclusive_operation"), "none")
	tool := func(name, body string) string {
		p := filepath.Join(bin, name)
		w(p, "#!/bin/sh\necho \""+name+" $*\" >> '"+b.calls+"'\n"+body)
		os.Chmod(p, 0o755)
		return p
	}
	fs := b.fs
	cfg := DiskConfig{Roots: nas.Roots{Sys: sys, Proc: proc, Run: run}, Dev: dev, UnitDir: units, MountRoot: srv,
		Wipefs: tool("wipefs", ""), Sgdisk: tool("sgdisk", ""), Partprobe: tool("partprobe", ""), Udevadm: tool("udevadm", ""),
		Btrfs: tool("btrfs", `case "$1 $2" in
"device add") ln -s /dev/x '`+fs+`/devices/'$(basename "$4");;
"balance start") echo balance > '`+fs+`/exclusive_operation';;
esac
`),
		SystemdRun: tool("systemd-run", ""),
		Mount:      tool("mount", ""),
		Systemctl: tool("systemctl", `case "$1" in
enable) mkdir -p '`+units+`/timers.target.wants'; ln -sf ../x '`+units+`/timers.target.wants/'"$3";;
disable) rm -f '`+units+`/timers.target.wants/'"$3"
  case "$3" in srv-*) n=${3#srv-}; n=${n%.mount}; grep -v " `+srv+`/$n " '`+proc+`/self/mountinfo' > '`+root+`/mi'; cp '`+root+`/mi' '`+proc+`/self/mountinfo';; esac;;
is-active) [ -e '`+root+`/bg-active' ] && case "$2" in panel-nas-*) echo active; exit 0;; esac; echo failed; exit 3;;
start) case "$2" in srv-*) n=${2#srv-}; n=${n%.mount}; [ -e '`+root+`/no-mount' ] || echo "99 1 8:1 / `+srv+`/$n rw - btrfs /dev/sdx1 rw" >> '`+proc+`/self/mountinfo';; esac;;
esac
`),
		ScrubDir: filepath.Join(root, "scrub"), NoteDir: filepath.Join(root, "notes"), UdevRulesDir: filepath.Join(root, "rules"),
		UsedOf: func(string) int64 { return 10 << 30 },
	}
	b.l = NewLocal(Config{Disks: cfg, Apps: AppConfig{UnitDir: units,
		Lookup: func(id string) (apps.App, bool) { return apps.App{ID: id}, true }}, Logger: log.New(io.Discard, "", 0)})
	b.cfg = b.l.cfg.Disks
	return b
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var s []byte
	for n > 0 {
		s = append([]byte{byte('0' + n%10)}, s...)
		n /= 10
	}
	return string(s)
}

func (b *mirrorBench) asked() string { c, _ := os.ReadFile(b.calls); return string(c) }

func (b *mirrorBench) unit() string {
	u, _ := os.ReadFile(filepath.Join(b.cfg.UnitDir, nas.UnitName("disk1")))
	return string(u)
}

func TestADiskBecomesAMirrorInPlace(t *testing.T) {
	b := newMirrorBench(t, []string{"sdx1"}, []bool{false}, 10<<30, 0)
	ctx := context.Background()
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "mirror", Name: "disk1", Target: "sdy", Typed: "sdx"}, nil); err == nil {
		t.Fatal("mirrored with the wrong disk typed")
	}
	if strings.Contains(b.asked(), "wipefs") {
		t.Fatal("a refusal erased something")
	}
	msg, err := b.l.Disk(ctx, DiskRequest{Op: "mirror", Name: "disk1", Target: "sdy", Typed: "sdy"}, nil)
	if err != nil {
		t.Fatalf("%v (%s)", err, msg)
	}
	calls := b.asked()
	at := filepath.Join(b.cfg.MountRoot, "disk1")
	for _, want := range []string{"wipefs -a " + b.cfg.Dev + "/sdy1", "sgdisk --zap-all " + b.cfg.Dev + "/sdy",
		"btrfs device add -f " + b.cfg.Dev + "/sdy1 " + at,
		"btrfs balance start --bg -dconvert=raid1 -mconvert=raid1 " + at} {
		if !strings.Contains(calls, want+"\n") {
			t.Errorf("not asked: %s\n%s", want, calls)
		}
	}
	// Nothing done to the disk it was: no wipe, no mkfs, no unmount.
	if strings.Contains(calls, "/sdx") || strings.Contains(calls, "disable") {
		t.Errorf("the first disk was touched:\n%s", calls)
	}
	if !nas.UnitMirrored(b.unit()) {
		t.Errorf("the unit does not mount it as a mirror:\n%s", b.unit())
	}
	// Now busy: not ejected, and not mirrored again.
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "eject", Name: "disk1"}, nil); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("ejected while the copying ran: %v", err)
	}
}

func TestAMissingDiskIsReplacedAndTheCopyRunsOnItsOwn(t *testing.T) {
	b := newMirrorBench(t, []string{"sdx1"}, []bool{false, true}, 0, 10<<30)
	os.WriteFile(filepath.Join(b.cfg.UnitDir, nas.UnitName("disk1")), []byte(nas.WithOptions(b.unit(), nas.MirrorOptions())), 0o644)
	msg, err := b.l.Disk(context.Background(), DiskRequest{Op: "replace", Name: "disk1", Target: "sdy", Typed: "sdy"}, nil)
	if err != nil {
		t.Fatalf("%v (%s)", err, msg)
	}
	calls := b.asked()
	at := filepath.Join(b.cfg.MountRoot, "disk1")
	if !strings.Contains(calls, "btrfs device add -f "+b.cfg.Dev+"/sdy1 "+at+"\n") ||
		!strings.Contains(calls, "systemd-run --unit=panel-nas-disk1 --collect") ||
		!strings.Contains(calls, "-- "+b.cfg.Btrfs+" device remove missing "+at+"\n") {
		t.Errorf("asked:\n%s", calls)
	}
}

func TestADiskIsTakenOutOfAMirror(t *testing.T) {
	b := newMirrorBench(t, []string{"sdx1", "sdy1"}, []bool{false, false}, 0, 10<<30)
	if _, err := b.l.Disk(context.Background(), DiskRequest{Op: "unmirror", Name: "disk1", Which: "sdy1", Typed: "disk"}, nil); err == nil {
		t.Fatal("taken out with the wrong name typed")
	}
	if _, err := b.l.Disk(context.Background(), DiskRequest{Op: "unmirror", Name: "disk1", Which: "sdy1", Typed: "disk1"}, nil); err != nil {
		t.Fatal(err)
	}
	calls := b.asked()
	if !strings.Contains(calls, "balance start -f -dconvert=single,soft -mconvert=dup,soft -sconvert=dup,soft") ||
		!strings.Contains(calls, b.cfg.Btrfs+" "+filepath.Join(b.cfg.MountRoot, "disk1")+" "+b.cfg.Dev+"/sdy1\n") {
		t.Errorf("asked:\n%s", calls)
	}
}

/* Tending (1.119.0, and the review's findings): the monthly checks set up
 * once; a mirror missing a disk mounted from the disk left -- by systemd,
 * with a udev rule that lets it -- and never from the other disk after;
 * single copies copied onto both, three tries and then said; a recheck once
 * both are back; a disk being taken out, or put in, taken up again. */
func TestTendingSetsUpTheChecks(t *testing.T) {
	b := newMirrorBench(t, []string{"sdx1"}, []bool{false}, 10<<30, 0)
	ctx := context.Background()
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "tend"}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.asked(), "systemctl enable --now panel-scrub@disk1.timer\n") {
		t.Fatalf("asked:\n%s", b.asked())
	}
	svc, _ := os.ReadFile(filepath.Join(b.cfg.UnitDir, nas.ScrubTemplate))
	if !strings.Contains(string(svc), "scrub start -B -R "+b.cfg.MountRoot+"/%i") {
		t.Errorf("the check's service:\n%s", svc)
	}
	os.Remove(b.calls)
	b.l.Disk(ctx, DiskRequest{Op: "tend"}, nil)
	if strings.Contains(b.asked(), "enable") || strings.Contains(b.asked(), "daemon-reload") {
		t.Errorf("tended twice:\n%s", b.asked())
	}
}

func (b *mirrorBench) mirrorUnit(t *testing.T) {
	os.WriteFile(filepath.Join(b.cfg.UnitDir, nas.UnitName("disk1")), []byte(nas.WithOptions(b.unit(), nas.MirrorOptions())), 0o644)
}

func (b *mirrorBench) unmounted() {
	os.WriteFile(filepath.Join(b.cfg.Roots.Proc, "self/mountinfo"), []byte("20 1 179:2 / / rw - ext4 /dev/mmcblk0p2 rw\n"), 0o644)
}

func (b *mirrorBench) note() nas.MirrorNote { return nas.ReadNote(b.cfg.NoteDir, "disk1") }

func (b *mirrorBench) tend(t *testing.T) string {
	t.Helper()
	os.Remove(b.calls)
	if _, err := b.l.Disk(context.Background(), DiskRequest{Op: "tend"}, nil); err != nil {
		t.Fatal(err)
	}
	return b.asked()
}

func TestAHalfMirrorIsMountedFromTheDiskLeftAndNeverTheOther(t *testing.T) {
	b := newMirrorBench(t, []string{"sdx1"}, []bool{false, true}, 0, 10<<30)
	b.mirrorUnit(t)
	b.unmounted()
	rule := filepath.Join(b.cfg.UdevRulesDir, nas.DegradedRuleName(mirrorFS))
	calls := b.tend(t)
	r, _ := os.ReadFile(rule)
	if !strings.Contains(string(r), `ENV{ID_FS_UUID}=="`+mirrorFS+`", ENV{ID_FS_UUID_SUB}=="sub-x", ENV{SYSTEMD_READY}="1"`) ||
		!strings.Contains(calls, "udevadm trigger --action=change "+b.cfg.Dev+"/sdx1\n") ||
		!strings.Contains(calls, "systemctl start srv-disk1.mount\n") {
		t.Fatalf("not mounted through systemd with the rule:\n%s\n%s", r, calls)
	}
	if n := b.note(); n.AloneFrom != "sub-x" || !n.Recheck {
		t.Errorf("the note: %+v", n)
	}
	// Later, unmounted again, and only the OTHER disk here: not mounted from it.
	b2 := newMirrorBench(t, []string{"sdx1"}, []bool{false, true}, 0, 10<<30)
	b2.mirrorUnit(t)
	b2.unmounted()
	os.MkdirAll(b2.cfg.NoteDir, 0o755)
	os.WriteFile(nas.NotePath(b2.cfg.NoteDir, "disk1"), []byte(`{"alone_from":"sub-y","recheck":true}`), 0o644)
	if calls := b2.tend(t); strings.Contains(calls, "start srv-disk1.mount") {
		t.Errorf("mounted from the other half:\n%s", calls)
	}
	if n := b2.note(); !strings.Contains(n.Held, "last used from its other disk") {
		t.Errorf("not said why: %+v", n)
	}
}

func TestBothBackTheSingleCopiesAndThenACheck(t *testing.T) {
	// Mounted with a disk missing: noted.
	b := newMirrorBench(t, []string{"sdx1"}, []bool{false, true}, 1<<30, 9<<30)
	b.mirrorUnit(t)
	b.tend(t)
	if n := b.note(); !n.Recheck || n.AloneFrom != "sub-x" || n.Back != "" {
		t.Errorf("used with a disk missing: %+v", n)
	}
	// The missing disk plugged in again: not taken back while in use, and said.
	os.WriteFile(filepath.Join(b.cfg.Roots.Run, "udev/data/b8:17"), []byte("E:ID_FS_TYPE=btrfs\nE:ID_FS_UUID="+mirrorFS+"\nE:ID_FS_UUID_SUB=sub-y\n"), 0o644)
	b.tend(t)
	if n := b.note(); n.Back != "sdy1" {
		t.Errorf("a disk back is not said: %+v", n)
	}
	// Both back (after a start), data held once: copied onto both; three tries, then said.
	rule := filepath.Join(b.cfg.UdevRulesDir, nas.DegradedRuleName(mirrorFS))
	os.MkdirAll(b.cfg.UdevRulesDir, 0o755)
	os.WriteFile(rule, nil, 0o644)
	os.Symlink("/dev/sdy1", filepath.Join(b.fs, "devices", "sdy1"))
	os.WriteFile(filepath.Join(b.fs, "devinfo", "2", "missing"), []byte("0"), 0o644)
	for i := 0; i < 3; i++ {
		if calls := b.tend(t); !strings.Contains(calls, "balance start -dconvert=raid1,soft -mconvert=raid1,soft -sconvert=raid1,soft -f") {
			t.Fatalf("try %d: not copied:\n%s", i+1, calls)
		}
	}
	if _, err := os.Stat(rule); err == nil {
		t.Error("the rule is kept with both disks back")
	}
	if n := b.note(); n.Back != "" || n.AloneFrom != "" {
		t.Errorf("both back: %+v", n)
	}
	if calls := b.tend(t); strings.Contains(calls, "balance") {
		t.Errorf("a fourth try:\n%s", calls)
	}
	if n := b.note(); !strings.Contains(n.Stopped, "did not finish after 3 tries") {
		t.Errorf("giving up is not said: %+v", n)
	}
	// Tried again when asked.
	if _, err := b.l.Disk(context.Background(), DiskRequest{Op: "tryagain", Name: "disk1"}, nil); err != nil {
		t.Fatal(err)
	}
	if calls := b.tend(t); !strings.Contains(calls, "balance start") {
		t.Errorf("not tried again:\n%s", calls)
	}
	// Copied at last: every file checked; done only when the check has finished.
	os.RemoveAll(filepath.Join(b.fs, "allocation/data/single"))
	if calls := b.tend(t); !strings.Contains(calls, "systemctl start --no-block panel-scrub@disk1.service") {
		t.Errorf("no check after a disk was missing:\n%s", calls)
	}
	if n := b.note(); !n.Recheck || n.RecheckAt.IsZero() {
		t.Fatalf("marked done as it started: %+v", n)
	}
	if calls := b.tend(t); strings.Contains(calls, "scrub") {
		t.Errorf("started twice while it runs:\n%s", calls)
	}
	result := filepath.Join(b.cfg.ScrubDir, "disk1.txt")
	os.MkdirAll(b.cfg.ScrubDir, 0o755)
	// Cut short: started again.
	os.WriteFile(result, []byte("Status: aborted\n\tcsum_errors: 0\n"), 0o644)
	future := time.Now().Add(time.Minute)
	os.Chtimes(result, future, future)
	if calls := b.tend(t); !strings.Contains(calls, "panel-scrub@disk1.service") {
		t.Errorf("a check cut short is not started again:\n%s", calls)
	}
	os.WriteFile(result, []byte("Status: finished\n\tcsum_errors: 2\n\tcorrected_errors: 2\n"), 0o644)
	future = time.Now().Add(2 * time.Minute)
	os.Chtimes(result, future, future)
	b.tend(t)
	if n := b.note(); n.Recheck {
		t.Errorf("not done once the check finished: %+v", n)
	}
}

/* The disk remembered is dead: used from the other when the person says so,
 * the mirror's name typed. Ejecting forgets the note. */
func TestTheDiskHereIsUsedWhenAsked(t *testing.T) {
	b := newMirrorBench(t, []string{"sdx1"}, []bool{false, true}, 0, 10<<30)
	b.mirrorUnit(t)
	b.unmounted()
	os.MkdirAll(b.cfg.NoteDir, 0o755)
	os.WriteFile(nas.NotePath(b.cfg.NoteDir, "disk1"), []byte(`{"alone_from":"sub-y","recheck":true}`), 0o644)
	b.tend(t)
	if _, err := b.l.Disk(context.Background(), DiskRequest{Op: "unhold", Name: "disk1", Typed: "disk"}, nil); err == nil {
		t.Fatal("used with the wrong name typed")
	}
	if _, err := b.l.Disk(context.Background(), DiskRequest{Op: "unhold", Name: "disk1", Typed: "disk1"}, nil); err != nil {
		t.Fatal(err)
	}
	if calls := b.tend(t); !strings.Contains(calls, "systemctl start srv-disk1.mount") {
		t.Errorf("not mounted from the disk here when asked:\n%s", calls)
	}
	if n := b.note(); n.AloneFrom != "sub-x" || n.Held != "" {
		t.Errorf("the note: %+v", n)
	}
	b.l.Disk(context.Background(), DiskRequest{Op: "eject", Name: "disk1"}, nil)
	if _, err := os.Stat(nas.NotePath(b.cfg.NoteDir, "disk1")); err == nil {
		t.Error("the note outlives the disk")
	}
}

func TestADiskTakenOutIsNotCopiedBack(t *testing.T) {
	b := newMirrorBench(t, []string{"sdx1", "sdy1"}, []bool{false, false}, 4<<30, 6<<30)
	b.mirrorUnit(t)
	if _, err := b.l.Disk(context.Background(), DiskRequest{Op: "unmirror", Name: "disk1", Which: "sdy1", Typed: "disk1"}, nil); err != nil {
		t.Fatal(err)
	}
	// Stopped by a restart half-way: taken up again, never copied back onto both.
	calls := b.tend(t)
	if strings.Contains(calls, "raid1") || !strings.Contains(calls, "-dconvert=single") {
		t.Errorf("after a restart:\n%s", calls)
	}
	// The disk taken out found by its btrfs device UUID, as it is named now (second review).
	if !strings.Contains(calls, filepath.Join(b.cfg.Dev, "sdy1")) {
		t.Errorf("not the disk taken out:\n%s", calls)
	}
	// While it runs: nothing.
	os.WriteFile(filepath.Join(b.root, "bg-active"), nil, 0o644)
	if calls := b.tend(t); strings.Contains(calls, "systemd-run") {
		t.Errorf("started twice:\n%s", calls)
	}
	os.Remove(filepath.Join(b.root, "bg-active"))
	// Done: one disk; the note cleared, the unit a single disk's.
	os.RemoveAll(filepath.Join(b.fs, "devinfo", "2"))
	os.Remove(filepath.Join(b.fs, "devices", "sdy1"))
	b.tend(t)
	if n := b.note(); n.Unmirror != "" || nas.UnitMirrored(b.unit()) {
		t.Errorf("after: %+v\n%s", n, b.unit())
	}
}

func TestAReplacementAndAPausedCopyAreTakenUpAgain(t *testing.T) {
	// A new disk in, the old missing, the copy stopped by a restart.
	b := newMirrorBench(t, []string{"sdx1", "sdy1"}, []bool{false, false, true}, 0, 10<<30)
	b.mirrorUnit(t)
	os.MkdirAll(b.cfg.NoteDir, 0o755)
	os.WriteFile(nas.NotePath(b.cfg.NoteDir, "disk1"), []byte(`{"replace":true,"work":"remove","tries":1}`), 0o644)
	if calls := b.tend(t); !strings.Contains(calls, "device remove missing") {
		t.Errorf("the replacement is not taken up:\n%s", calls)
	}
	// A paused conversion: resumed.
	b2 := newMirrorBench(t, []string{"sdx1", "sdy1"}, []bool{false, false}, 4<<30, 6<<30)
	b2.mirrorUnit(t)
	os.WriteFile(filepath.Join(b2.fs, "exclusive_operation"), []byte("balance paused\n"), 0o644)
	if calls := b2.tend(t); !strings.Contains(calls, "balance resume") || strings.Contains(calls, "convert") {
		t.Errorf("paused:\n%s", calls)
	}
}

func TestAMirrorUndoneIsOneDiskAgain(t *testing.T) {
	b := newMirrorBench(t, []string{"sdx1"}, []bool{false}, 10<<30, 0)
	b.mirrorUnit(t)
	b.tend(t)
	if nas.UnitMirrored(b.unit()) {
		t.Error("a disk on its own is still mounted as a mirror")
	}
}
