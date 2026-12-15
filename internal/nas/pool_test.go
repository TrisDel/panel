package nas

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fsFixture writes the kernel's account of a mounted btrfs, as /sys/fs/btrfs has it.
func fsFixture(t *testing.T, uuid string, devices []string, missing []bool, alloc map[string]int64, op string, errs string) Roots {
	t.Helper()
	sys := t.TempDir()
	base := filepath.Join(sys, "fs", "btrfs", uuid)
	os.MkdirAll(filepath.Join(base, "devices"), 0o755)
	for _, d := range devices {
		os.Symlink("../../../../devices/x/"+d, filepath.Join(base, "devices", d))
	}
	for i, m := range missing {
		d := filepath.Join(base, "devinfo", string(rune('1'+i)))
		os.MkdirAll(d, 0o755)
		v := "0"
		if m {
			v = "1"
		}
		os.WriteFile(filepath.Join(d, "missing"), []byte(v+"\n"), 0o644)
		os.WriteFile(filepath.Join(d, "error_stats"), []byte(errs), 0o644)
	}
	for prof, n := range alloc {
		d := filepath.Join(base, "allocation", "data", prof)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "used_bytes"), []byte(fmtInt(n)+"\n"), 0o644)
	}
	os.WriteFile(filepath.Join(base, "allocation", "data", "total_bytes"), []byte("1\n"), 0o644)
	if op == "" {
		op = "none"
	}
	os.WriteFile(filepath.Join(base, "exclusive_operation"), []byte(op+"\n"), 0o644)
	return Roots{Sys: sys}
}

func fmtInt(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

const fsid = "5b1e4c0a-1111-2222-3333-444455556666"

func TestAMirrorIsReadFromTheKernel(t *testing.T) {
	// Two disks, converting: three quarters held twice so far.
	r := fsFixture(t, fsid, []string{"sda1", "sdb1"}, []bool{false, false},
		map[string]int64{"raid1": 300, "single": 100}, "balance", "write_errs 0\nread_errs 2\ncorruption_errs 1\n")
	p, ok := PoolOf(r, fsid)
	if !ok || !p.Mirrored() || p.Missing != 0 || p.Op != "balance" || p.Copied() != 75 || p.Errors != 6 ||
		strings.Join(p.Devices, ",") != "sda1,sdb1" {
		t.Fatalf("%+v", p)
	}
	// One disk gone: still a mirror, with one missing; nothing running.
	r = fsFixture(t, fsid, []string{"sda1"}, []bool{false, true}, map[string]int64{"raid1": 400}, "", "")
	p, _ = PoolOf(r, fsid)
	if !p.Mirrored() || p.Missing != 1 || p.Op != "" || p.Copied() != 100 {
		t.Fatalf("degraded: %+v", p)
	}
	// One disk, not a mirror.
	r = fsFixture(t, fsid, []string{"sda1"}, []bool{false}, map[string]int64{"single": 400}, "", "")
	if p, _ = PoolOf(r, fsid); p.Mirrored() {
		t.Fatalf("one disk: %+v", p)
	}
	// Not mounted: nothing to read; a UUID that is not one is not looked up.
	if _, ok := PoolOf(r, "0000"); ok {
		t.Error("a filesystem not mounted was read")
	}
	if _, ok := PoolOf(r, "../.."); ok {
		t.Error("a path was read as a UUID")
	}
}

func TestAMirrorsUnitMountsItWithADiskMissing(t *testing.T) {
	u := MountUnit("disk1", "/srv/disk1", fsid, "btrfs")
	if UnitMirrored(u) {
		t.Fatal("a single disk's unit reads as a mirror's")
	}
	m := WithOptions(u, MirrorOptions())
	if !UnitMirrored(m) || !strings.Contains(m, "Options=nofail,noatime,compress=zstd:1,degraded\n") ||
		!strings.Contains(m, "What=/dev/disk/by-uuid/"+fsid) {
		t.Fatalf("the mirror's unit:\n%s", m)
	}
	if back := WithOptions(m, Options("btrfs")); UnitMirrored(back) || back != u {
		t.Errorf("back to one disk:\n%s", back)
	}
}

func TestTheChecksResultIsRead(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	p := filepath.Join(dir, "disk1.txt")
	write := func(s string, age time.Duration) {
		os.WriteFile(p, []byte(s), 0o644)
		os.Chtimes(p, now.Add(-age), now.Add(-age))
	}
	out := "scrub done for " + fsid + "\nScrub started:    Sun Oct  4 03:00:01 2026\nStatus:           finished\n" +
		"Duration:         0:12:34\n\tdata_extents_scrubbed: 1200\n\tread_errors: 0\n\tcsum_errors: 3\n\tverify_errors: 0\n" +
		"\tsuper_errors: 0\n\tuncorrectable_errors: 1\n\tcorrected_errors: 2\n\tlast_physical: 9\n"
	write(out, time.Hour)
	s, ok := ScrubResult(p, now)
	if !ok || s.State != "finished" || s.Errors != 3 || s.Corrected != 2 || s.Uncorrectable != 1 {
		t.Fatalf("%+v", s)
	}
	write("", time.Hour)
	if s, _ := ScrubResult(p, now); s.State != "running" {
		t.Errorf("an empty file, an hour old: %s", s.State)
	}
	write("", 48*time.Hour)
	if s, _ := ScrubResult(p, now); s.State != "interrupted" {
		t.Errorf("an empty file, two days old: %s", s.State)
	}
	write(strings.Replace(out, "finished", "aborted", 1), time.Hour)
	if s, _ := ScrubResult(p, now); s.State != "interrupted" {
		t.Errorf("aborted: %s", s.State)
	}
	write("something else entirely\n", time.Hour)
	if s, _ := ScrubResult(p, now); s.State != "unreadable" {
		t.Errorf("not btrfs's: %s", s.State)
	}
	if _, ok := ScrubResult(filepath.Join(dir, "none.txt"), now); ok {
		t.Error("a disk never checked has a result")
	}
}

func TestTheCheckRunsMonthlyAndQuietly(t *testing.T) {
	s := ScrubService("/usr/bin/btrfs", "/srv", "/var/db/panel/nas/scrub")
	for _, want := range []string{"ExecStart=/usr/bin/btrfs scrub start -B -R /srv/%i\n",
		"StandardOutput=truncate:/var/db/panel/nas/scrub/%i.txt\n", "IOSchedulingClass=idle\n",
		"ConditionPathIsMountPoint=/srv/%i\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("the service lacks %q", want)
		}
	}
	if tm := ScrubTimer(); !strings.Contains(tm, "OnCalendar=Sun *-*-01..07 03:00:00\n") || !strings.Contains(tm, "Persistent=true") {
		t.Errorf("the timer:\n%s", tm)
	}
}

func TestMirroringRefusesWhatWouldNotWork(t *testing.T) {
	disks := []Disk{
		{Name: "sda", Bytes: 234 << 30, Parts: []Part{{Name: "sda1", UUID: fsid, FSType: "btrfs", Mounted: "/srv/disk1"}}},
		{Name: "sdb", Bytes: 64 << 30, USB: true, Parts: []Part{{Name: "sdb1", FSType: "exfat", UUID: "AB-CD"}}},
		{Name: "sdc", Bytes: 64 << 30, Parts: []Part{{Name: "sdc1", FSType: "ext4", UUID: "x", Mounted: "/mnt"}}},
		{Name: "mmcblk0", System: true, Bytes: 64 << 30},
	}
	panel := []Mounted{{Name: "disk1", UUID: fsid, FSType: "btrfs", At: "/srv/disk1"},
		{Name: "stick", UUID: "EF-01", FSType: "exfat", At: "/srv/stick"}}
	one := Pool{UUID: fsid, Devices: []string{"sda1"}}
	cases := []struct {
		name, disk, target, typed string
		pool                      Pool
		used                      int64
		want                      string
	}{
		{"fine, smaller and the data fits", "disk1", "sdb", "sdb", one, 10 << 30, ""},
		{"typed wrong", "disk1", "sdb", "sda", one, 10 << 30, "does not match"},
		{"does not fit", "disk1", "sdb", "sdb", one, 63 << 30, "does not fit"},
		{"the system disk", "disk1", "mmcblk0", "mmcblk0", one, 1, "runs from"},
		{"a mounted disk", "disk1", "sdc", "sdc", one, 1, "eject it first"},
		{"itself", "disk1", "sda", "sda", one, 1, "eject it first"},
		{"not btrfs", "stick", "sdb", "sdb", one, 1, "only a btrfs disk"},
		{"a mirror already", "disk1", "sdb", "sdb", Pool{Devices: []string{"sda1", "sdx1"}}, 1, "a mirror already"},
		{"busy", "disk1", "sdb", "sdb", Pool{Devices: []string{"sda1"}, Op: "balance"}, 1, "busy"},
		{"no such disk", "nope", "sdb", "sdb", one, 1, "does not mount"},
	}
	for _, c := range cases {
		err := CheckMirror(disks, c.disk, c.target, c.typed, panel, c.pool, true, c.used)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// Replacing: only with a disk missing, and from the one left.
	gone := Pool{UUID: fsid, Devices: []string{"sda1"}, Missing: 1, Members: 2}
	if err := CheckReplace(disks, "disk1", "sdb", "sdb", panel, gone, true, 10<<30); err != nil {
		t.Errorf("replace: %v", err)
	}
	if err := CheckReplace(disks, "disk1", "sdb", "sdb", panel, Pool{Devices: []string{"sda1", "sdx1"}}, true, 1); err == nil {
		t.Error("replaced a disk that is not missing")
	}
	// Taking one out: the mirror's name typed; the one that stays must hold it.
	two := Pool{UUID: fsid, Devices: []string{"sda1", "sdb1"}, Members: 2}
	if err := CheckUnmirror("disk1", "sdb1", "disk1", panel, two, true, 10<<30, 234<<30); err != nil {
		t.Errorf("unmirror: %v", err)
	}
	for _, c := range []struct {
		which, typed string
		pool         Pool
		keep         int64
		want         string
	}{
		{"sdb1", "disk", two, 234 << 30, "does not match"},
		{"sdc1", "disk1", two, 234 << 30, "not a disk of"},
		{"sdb1", "disk1", two, 1 << 30, "does not fit"},
		{"missing", "disk1", two, 234 << 30, "no disk of disk1 is missing"},
		{"sdb1", "disk1", gone, 234 << 30, "only that one"},
		{"sda1", "disk1", one, 234 << 30, "not a mirror"},
	} {
		err := CheckUnmirror("disk1", c.which, c.typed, panel, c.pool, true, 10<<30, c.keep)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("unmirror %s: %v", c.which, err)
		}
	}
	if err := CheckUnmirror("disk1", "missing", "disk1", panel, gone, true, 10<<30, 234<<30); err != nil {
		t.Errorf("going on with one disk: %v", err)
	}
}

/* The review's findings (1.119.0): metadata held once counts as once; a
 * disk back but not in use is still missing; a paused copy is said; and a
 * btrfs's disks are never free, whatever udev has recorded. */
func TestTheKernelsAccountIsReadWhole(t *testing.T) {
	r := fsFixture(t, fsid, []string{"sda1", "sdb1"}, []bool{false, false}, map[string]int64{"raid1": 400}, "", "")
	meta := filepath.Join(r.Sys, "fs/btrfs", fsid, "allocation/metadata/single")
	os.MkdirAll(meta, 0o755)
	os.WriteFile(filepath.Join(meta, "used_bytes"), []byte("100\n"), 0o644)
	if p, _ := PoolOf(r, fsid); p.Once != 100 || p.Copied() == 100 {
		t.Errorf("metadata held once: %+v", p)
	}
	// Plugged back in while it was used without it: flag cleared, not in use.
	r = fsFixture(t, fsid, []string{"sda1"}, []bool{false, false}, map[string]int64{"raid1": 400}, "balance paused", "")
	p, _ := PoolOf(r, fsid)
	if p.Missing != 1 || !p.Mirrored() || !p.Paused() {
		t.Errorf("one disk not in use: %+v", p)
	}
	// A disk in a mounted btrfs udev has not recorded as one yet.
	os.MkdirAll(filepath.Join(r.Sys, "block/sdb/sdb1"), 0o755)
	os.WriteFile(filepath.Join(r.Sys, "block/sdb/size"), []byte("134217728"), 0o644)
	os.WriteFile(filepath.Join(r.Sys, "block/sdb/sdb1/size"), []byte("134215680"), 0o644)
	os.Symlink("/dev/sdb1", filepath.Join(r.Sys, "fs/btrfs", fsid, "devices", "sdb1"))
	r.Proc, r.Run = t.TempDir(), t.TempDir()
	disks, _ := Disks(r)
	_, part, ok := FindPart(disks, "sdb1")
	if !ok || part.UUID != fsid || part.FSType != "btrfs" {
		t.Errorf("a btrfs's disk reads as free: %+v", part)
	}
	panel := []Mounted{{Name: "disk1", UUID: fsid, FSType: "btrfs", At: "/srv/disk1"}}
	if _, err := checkTarget(disks, "sdb", "sdb", panel); err == nil {
		t.Error("a disk of the panel's mirror was offered to be erased")
	}
}

/* The second review (1.119.0): the rule for a mount with a disk missing
 * names the disk it is mounted from, not the whole mirror; a disk being
 * taken out is found by its btrfs device UUID whatever it is called now;
 * the check after a disk was missing is done only by a finished result
 * newer than its start; and a disk of a mounted btrfs is never a target,
 * even under a name no panel disk has. */
func TestTheSecondReviewsFindings(t *testing.T) {
	rule := DegradedRule(fsid, "sub-a")
	if !strings.Contains(rule, `ENV{ID_FS_UUID}=="`+fsid+`"`) || !strings.Contains(rule, `ENV{ID_FS_UUID_SUB}=="sub-a"`) {
		t.Errorf("the rule: %s", rule)
	}
	disks := []Disk{{Name: "sdz", Parts: []Part{{Name: "sdz1", UUID: fsid, UUIDSub: "sub-b"}}}}
	for note, want := range map[string]string{"sub:sub-b": "sdz1", "sub:sub-gone": "missing", "missing": "missing", "": ""} {
		if got := (MirrorNote{Unmirror: note}).UnmirrorPart(disks); got != want {
			t.Errorf("unmirror %q: %q, want %q", note, got, want)
		}
	}
	start := time.Date(2026, 10, 1, 3, 0, 0, 0, time.UTC)
	n := MirrorNote{Recheck: true, RecheckAt: start}
	for _, c := range []struct {
		s         Scrub
		have      bool
		now       time.Time
		due, done bool
		what      string
	}{
		{Scrub{}, false, start.Add(time.Hour), false, false, "started, no result yet"},
		{Scrub{}, false, start.Add(49 * time.Hour), true, false, "started two days ago, no result"},
		{Scrub{At: start.Add(time.Hour), State: "running"}, true, start.Add(2 * time.Hour), false, false, "running"},
		{Scrub{At: start.Add(time.Hour), State: "aborted"}, true, start.Add(2 * time.Hour), true, false, "cut short"},
		{Scrub{At: start.Add(time.Hour), State: "finished"}, true, start.Add(2 * time.Hour), false, true, "finished"},
		{Scrub{At: start.Add(-time.Hour), State: "finished"}, true, start.Add(2 * time.Hour), false, false, "finished before it started"},
	} {
		if due, done := RecheckDue(n, c.s, c.have, c.now); due != c.due || done != c.done {
			t.Errorf("%s: due %v done %v", c.what, due, done)
		}
	}
	if due, _ := RecheckDue(MirrorNote{Recheck: true}, Scrub{}, false, start); !due {
		t.Error("never started, and not due")
	}
	if due, done := RecheckDue(MirrorNote{}, Scrub{}, false, start); due || done {
		t.Error("due with nothing to check")
	}
	in := []Disk{{Name: "sdq", Bytes: 64 << 30, Parts: []Part{{Name: "sdq1", UUID: "other-fs", FSType: "btrfs", InBtrfs: true}}}}
	if _, err := checkTarget(in, "sdq", "sdq", nil); err == nil {
		t.Error("a disk of a mounted btrfs the panel does not mount was offered to be erased")
	}
}
