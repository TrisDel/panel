package linuxsysinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// fixtureSampler points the collector at testdata rather than the real
// /proc, so the parsing is tested against known input instead of whatever
// the machine running the tests happens to be doing.
func fixtureSampler(t *testing.T) *Sampler {
	t.Helper()
	return &Sampler{procRoot: "testdata"}
}

func TestUptime(t *testing.T) {
	s := fixtureSampler(t)
	d, err := s.uptime()
	if err != nil {
		t.Fatal(err)
	}
	if got := int64(d.Seconds()); got != 99 {
		t.Fatalf("expected 99s from \"99.77 9.80\", got %d", got)
	}
}

func TestLoad(t *testing.T) {
	s := fixtureSampler(t)
	l, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 3 {
		t.Fatalf("expected three averages, got %d", len(l))
	}
	if l[0] != 0.52 || l[1] != 0.41 || l[2] != 0.38 {
		t.Fatalf("unexpected load: %+v", l)
	}
}

func TestNCPUAndModel(t *testing.T) {
	s := fixtureSampler(t)
	if n := s.ncpu(); n != 2 {
		t.Fatalf("expected 2 processors, got %d", n)
	}
	if m := s.cpuModel(); m != "Intel(R) Xeon(R) Processor @ 2.10GHz" {
		t.Fatalf("unexpected model %q", m)
	}
}

func TestOSReleasePrettyName(t *testing.T) {
	if got := osReleaseField("testdata", "PRETTY_NAME"); got != "Debian GNU/Linux 13 (trixie)" {
		t.Fatalf("expected the quotes stripped and the distro name read, got %q", got)
	}
}

func TestMemoryUsesAvailableNotFree(t *testing.T) {
	// The fixture has MemFree at 200000 kB and MemAvailable at 3000000 kB
	// -- the gap is page cache the kernel would hand back on demand.
	// Computing "used" from MemFree would report ~95% on a machine that is
	// actually using about a quarter of its memory, which is the single
	// commonest way a Linux memory figure comes out wrong.
	s := fixtureSampler(t)
	m, sw, err := s.memory()
	if err != nil {
		t.Fatal(err)
	}

	const total = 4093780 * 1024
	const avail = 3000000 * 1024
	wantUsed := uint64(total - avail)
	if m.UsedBytes != wantUsed {
		t.Fatalf("expected used computed from MemAvailable (%d), got %d", wantUsed, m.UsedBytes)
	}
	if m.UsedPct > 30 {
		t.Fatalf("expected roughly a quarter used, got %.1f%% -- this is the MemFree mistake", m.UsedPct)
	}

	if sw == nil {
		t.Fatal("expected swap to be reported when SwapTotal is nonzero")
	}
	if sw.UsedBytes != uint64(250000*1024) {
		t.Fatalf("expected 250000 kB of swap used, got %d", sw.UsedBytes)
	}
}

func TestCPUNeedsTwoSamples(t *testing.T) {
	// A percentage cannot be computed from one cumulative reading, and a
	// collector that returns 0% on the first call is claiming the machine
	// is idle when it does not yet know.
	s := fixtureSampler(t)
	if _, err := s.cpu(); err == nil {
		t.Fatal("expected the first sample to report that it has no baseline")
	}
}

func TestCPUPercentagesFromTwoSamples(t *testing.T) {
	dir := t.TempDir()
	copyFixture(t, "testdata/stat", filepath.Join(dir, "stat"))
	s := &Sampler{procRoot: dir}

	if _, err := s.cpu(); err == nil {
		t.Fatal("expected no baseline on the first call")
	}

	// Second reading: 200 user, 100 system, 600 idle, nothing else moved.
	copyFixture(t, "testdata/stat2", filepath.Join(dir, "stat"))
	c, err := s.cpu()
	if err != nil {
		t.Fatal(err)
	}

	// Total delta is 900 ticks; idle (incl. iowait) moved 600.
	if got := c.Idle; got < 66 || got > 67 {
		t.Fatalf("expected idle around 66.7%%, got %.2f", got)
	}
	if got := c.Busy; got < 33 || got > 34 {
		t.Fatalf("expected busy around 33.3%%, got %.2f", got)
	}
	if c.Busy+c.Idle < 99.9 || c.Busy+c.Idle > 100.1 {
		t.Fatalf("busy and idle should account for the whole interval, got %.2f", c.Busy+c.Idle)
	}
}

func TestCPUCountsIowaitAsIdle(t *testing.T) {
	// A machine blocked on slow storage has nothing to run. Counting
	// iowait as busy is the other commonest Linux CPU mistake: a box doing
	// nothing but waiting on a disk reads as pinned.
	dir := t.TempDir()
	write(t, filepath.Join(dir, "stat"), "cpu  100 0 0 100 0 0 0 0\n")
	s := &Sampler{procRoot: dir}
	if _, err := s.cpu(); err == nil {
		t.Fatal("expected no baseline")
	}
	// Only iowait advances, by 100 ticks.
	write(t, filepath.Join(dir, "stat"), "cpu  100 0 0 100 100 0 0 0\n")
	c, err := s.cpu()
	if err != nil {
		t.Fatal(err)
	}
	if c.Busy > 0.1 {
		t.Fatalf("time spent in iowait is not busy; got busy %.2f%%", c.Busy)
	}
}

func TestCPUIgnoresPerCoreLines(t *testing.T) {
	// "cpu0" must not be mistaken for the aggregate "cpu " line -- the
	// prefix differs only by the trailing space, and matching without it
	// would report the first core as the whole machine.
	dir := t.TempDir()
	write(t, filepath.Join(dir, "stat"), "cpu0 999 0 0 1 0 0 0 0\ncpu  100 0 0 100 0 0 0 0\n")
	s := &Sampler{procRoot: dir}
	got, err := s.readCPUTimes()
	if err != nil {
		t.Fatal(err)
	}
	if got.user != 100 {
		t.Fatalf("expected the aggregate line, got the per-core one: %+v", got)
	}
}

func TestRealFilesystemExcludesReadOnlyImages(t *testing.T) {
	// squashfs and iso9660 are always exactly 100% full, which is true and
	// useless -- and would raise a permanent "a disk is nearly full"
	// warning about a filesystem nothing can write to.
	for _, fs := range []string{"squashfs", "iso9660"} {
		if realFilesystem(fs) {
			t.Errorf("%s should not be reported as a disk", fs)
		}
	}
	for _, fs := range []string{"proc", "sysfs", "tmpfs", "devtmpfs", "cgroup2", "overlay"} {
		if realFilesystem(fs) {
			t.Errorf("%s is kernel bookkeeping, not a disk", fs)
		}
	}
	for _, fs := range []string{"ext4", "xfs", "btrfs", "zfs"} {
		if !realFilesystem(fs) {
			t.Errorf("%s is real storage and should be reported", fs)
		}
	}
}

func TestFullNamesWhatItCannotCollect(t *testing.T) {
	s := fixtureSampler(t)
	r := s.Full()

	/* Sensors and services must NOT be listed, which is the opposite of
	 * what this asserted.
	 *
	 * The old reasoning: naming them lets a card say "this platform does
	 * not report sensors" rather than show an empty space. There is no
	 * sensors card, so the only place those strings reached was the
	 * System page's failure banner -- which greeted a healthy machine
	 * with "2 figures could not be read".
	 *
	 * Unavailable is for something that should work and did not. A
	 * collector nobody has written is a missing feature, and reporting it
	 * as a fault on every load is how a working page looks broken.
	 */
	if _, ok := r.Unavailable["sensors"]; ok {
		t.Error("sensors are not built; listing them as unavailable reports a " +
			"missing feature as a failure on every load")
	}
	if _, ok := r.Unavailable["services"]; ok {
		t.Error("services are not built; same as sensors above")
	}
	// The first Full has no CPU baseline, and that should be reported the
	// same way rather than appearing as a zero percentage.
	if r.CPU != nil {
		t.Error("expected no CPU on the first reading")
	}
	if r.Unavailable["cpu"] == "" {
		t.Error("expected the missing CPU baseline to be named")
	}
}

func TestFullSurvivesOneCollectorFailing(t *testing.T) {
	// An unreadable meminfo must not cost the reading its uptime and load:
	// a partial answer is worth more than an error.
	dir := t.TempDir()
	for _, f := range []string{"loadavg", "uptime", "cpuinfo", "os-release"} {
		copyFixture(t, "testdata/"+f, filepath.Join(dir, f))
	}
	s := &Sampler{procRoot: dir}
	r := s.Full()

	if len(r.Load) != 3 {
		t.Fatalf("load should still have been read, got %+v", r.Load)
	}
	if r.Host.UptimeSec == 0 {
		t.Fatal("uptime should still have been read")
	}
	if r.Unavailable["memory"] == "" {
		t.Fatal("the missing meminfo should be named in Unavailable")
	}
}

func copyFixture(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	write(t, to, string(b))
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

/* A failing disk (1.165.0): the kernel remounts the machine's own disk
 * read-only when it can no longer trust it, and ext4 counts the errors it
 * met. Both are read: the mount's options, and /sys/fs/ext4/<device>/. */
func TestADiskReadOnlyAndItsErrors(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	write(t, filepath.Join(dir, "mounts"), "/dev/root "+other+" ext4 ro,relatime 0 0\n"+
		"/dev/sdz1 "+dir+" ext4 rw,relatime,errors=remount-ro 0 0\n"+
		"/dev/sdz2 / vfat rw,ro2,noatime 0 0\n"+
		"/dev/sdz3 "+dir+" ext4 ro\n")
	ds, err := Filesystems(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 4 || !ds[0].ReadOnly || ds[1].ReadOnly || ds[2].ReadOnly || !ds[3].ReadOnly {
		t.Fatalf("read-only from the options: %+v", ds)
	}

	// The device behind a mount, by its number; then what ext4 says of it.
	var st syscall.Stat_t
	if err := syscall.Stat(other, &st); err != nil {
		t.Fatal(err)
	}
	sys := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sys, "dev", "block"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../devices/platform/mmc/block/mmcblk9/mmcblk9p2", filepath.Join(sys, "dev", "block", devNumber(uint64(st.Dev)))); err != nil {
		t.Fatal(err)
	}
	if n, at := DiskErrors(sys, other); n != 0 || at != 0 {
		t.Errorf("no ext4 directory: %d %d", n, at)
	}
	if err := os.MkdirAll(filepath.Join(sys, "fs", "ext4", "mmcblk9p2"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(sys, "fs", "ext4", "mmcblk9p2", "errors_count"), "0\n")
	write(t, filepath.Join(sys, "fs", "ext4", "mmcblk9p2", "last_error_time"), "1760000000\n")
	if n, at := DiskErrors(sys, other); n != 0 || at != 0 {
		t.Errorf("no errors: %d %d", n, at)
	}
	write(t, filepath.Join(sys, "fs", "ext4", "mmcblk9p2", "errors_count"), "7\n")
	if n, at := DiskErrors(sys, other); n != 7 || at != 1760000000 {
		t.Errorf("seven errors: %d %d", n, at)
	}
	if n, _ := DiskErrors(sys, filepath.Join(other, "gone")); n != 0 {
		t.Errorf("a mount that is not there: %d", n)
	}
	// And through the sampler, onto each disk.
	s := &Sampler{procRoot: dir, sysRoot: sys}
	got, err := s.disks()
	if err != nil || got[0].Errors != 7 || got[0].LastError != 1760000000 {
		t.Errorf("the sampler's disks: %+v %v", got, err)
	}
}

func TestDevNumber(t *testing.T) {
	mk := func(maj, min uint64) uint64 {
		return min&0xff | (maj&0xfff)<<8 | (min&^0xff)<<12 | (maj&^0xfff)<<32
	}
	for _, c := range []struct{ maj, min uint64 }{{179, 2}, {259, 1}, {8, 300}, {5000, 70000}} {
		if got, want := devNumber(mk(c.maj, c.min)), fmt.Sprintf("%d:%d", c.maj, c.min); got != want {
			t.Errorf("%s, not %s", got, want)
		}
	}
}
