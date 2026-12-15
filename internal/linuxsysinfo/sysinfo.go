// Package linuxsysinfo reads the machine's vitals from /proc, producing the
// same sysinfo.Report the OpenBSD collector produces from sysctl.
//
// The type is deliberately shared rather than reinvented: the dashboard, the
// System card and the OpenAPI spec all describe sysinfo.Report, and a second
// near-identical struct would mean two shapes to keep in step for no gain.
// What differs between the platforms is entirely in how the numbers are
// obtained, which is what this package is.
//
// # WHY A SAMPLER AND NOT A FUNCTION
//
// CPU time in /proc/stat is cumulative since boot, so a single read cannot
// say how busy the machine is now -- only how busy it has been on average
// since it started, which is never the question being asked. A percentage
// needs two reads and the interval between them. That makes this a stateful
// sampler rather than a pure function, the same as the OpenBSD one, and for
// the same reason.
//
// # WHAT IS NOT HERE
//
// No sensors and no services. OpenBSD's collector reads hw.sensors and
// rcctl; the Linux equivalents (/sys/class/hwmon, and systemd's units)
// are real work with their own failure modes, and the System card needs
// neither. Their absence is reported through Report.Unavailable rather than
// left as a silently missing field.
package linuxsysinfo

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/sysinfo"
)

// Sampler holds the previous CPU reading so a rate can be computed.
//
// Safe for concurrent use: the HTTP handler that calls Full may be entered
// by more than one request at a time, and two of them interleaving on the
// previous-sample fields would produce a percentage computed against the
// wrong baseline -- a number that looks plausible and is wrong, which is
// worse than an error.
type Sampler struct {
	mu       sync.Mutex
	prev     cpuTimes
	prevOK   bool
	procRoot string // "/proc", overridable for tests
	// sysRoot is "/sys", for the sensors (1.144.0); none, none read.
	sysRoot string
	// What is in the box, read at most once a minute (1.148.0).
	hardwareState
}

// NewSampler returns a sampler reading the real /proc and /sys.
func NewSampler() *Sampler { return &Sampler{procRoot: "/proc", sysRoot: "/sys"} }

// cpuTimes is one reading of the aggregate cpu line in /proc/stat, in the
// kernel's own units (USER_HZ ticks). Only the total and the idle portion
// matter for a busy percentage, but the individual fields are kept because
// sysinfo.CPU reports them.
type cpuTimes struct {
	user, nice, system, idle, iowait, irq, softirq, steal uint64
}

func (c cpuTimes) total() uint64 {
	return c.user + c.nice + c.system + c.idle + c.iowait + c.irq + c.softirq + c.steal
}

// idleAll counts iowait as idle, which is what it is: the processor had
// nothing to run because it was waiting on a disk. Counting it as busy is
// the commonest way a Linux CPU percentage comes out wrong -- a machine
// doing nothing but waiting on slow storage reads as pinned.
func (c cpuTimes) idleAll() uint64 { return c.idle + c.iowait }

// Full collects everything the System card needs.
//
// A failure in one collector never fails the whole reading: a machine with
// an unreadable /proc/meminfo should still report its uptime and its disks.
// Each failure is named in Report.Unavailable instead, which is what the
// card renders when a figure is missing.
func (s *Sampler) Full() sysinfo.Report {
	r := sysinfo.Report{TS: time.Now().UTC(), Unavailable: map[string]string{}}

	if h, err := s.host(); err != nil {
		r.Unavailable["host"] = err.Error()
	} else {
		r.Host = h
	}
	if c, err := s.cpu(); err != nil {
		r.Unavailable["cpu"] = err.Error()
	} else {
		r.CPU = c
	}
	if m, sw, err := s.memory(); err != nil {
		r.Unavailable["memory"] = err.Error()
	} else {
		r.Memory, r.Swap = m, sw
	}
	if l, err := s.load(); err != nil {
		r.Unavailable["load"] = err.Error()
	} else {
		r.Load = l
	}
	if d, err := s.disks(); err != nil {
		r.Unavailable["disks"] = err.Error()
	} else {
		r.Disks = d
	}
	if s.sysRoot != "" {
		r.Sensors = Sensors(s.sysRoot)
	}

	/* (Written before 1.144.0, when the processor's temperature came:
	 * it is reported when it can be read, and nothing is said when it
	 * cannot -- a machine without a thermal zone is not a fault.)
	 *
	 * Sensors and services are NOT reported here, and that is the fix
	 * rather than the omission.
	 *
	 * They used to be listed in Unavailable as "not collected on Linux
	 * yet", reasoning that a sensors card could then say so rather than
	 * show an empty space. There is no sensors card. So the only place
	 * those strings ever reached was the System page's failure banner,
	 * which greeted a perfectly healthy machine with
	 *
	 *   2 figures could not be read.
	 *   sensors: not collected on Linux yet · services: not collected...
	 *
	 * Unavailable means "tried and failed" -- it is what a page shows
	 * when something that should work did not. A collector nobody has
	 * written is not that, and putting it there turns a missing feature
	 * into a reported fault on every load.
	 *
	 * When either is built it will report its own failures through
	 * Unavailable, which is what that field is for.
	 */

	if len(r.Unavailable) == 0 {
		r.Unavailable = nil
	}
	return r
}

func (s *Sampler) host() (sysinfo.Host, error) {
	var h sysinfo.Host

	name, err := os.Hostname()
	if err != nil {
		return h, fmt.Errorf("hostname: %w", err)
	}
	h.Hostname = name

	// uname, for the kernel release and the architecture. os.Hostname does
	// not carry them and /proc/version is a prose sentence rather than
	// fields.
	var u syscall.Utsname
	if err := syscall.Uname(&u); err == nil {
		h.OS = charsToString(u.Sysname[:])
		h.Release = charsToString(u.Release[:])
		h.Machine = charsToString(u.Machine[:])
	}

	// The distribution's own name, which is more use on the page than
	// "Linux": an appliance says Debian, not the kernel it happens to run.
	if pretty := osReleaseField(s.procRoot, "PRETTY_NAME"); pretty != "" {
		h.OS = pretty
	}

	h.NCPU = s.ncpu()
	if model := s.cpuModel(); model != "" {
		h.Model = model
	}

	if up, err := s.uptime(); err == nil {
		h.UptimeSec = int64(up.Seconds())
		boot := time.Now().Add(-up).UTC()
		h.BootTime = &boot
	}

	return h, nil
}

// osReleaseField reads one field out of /etc/os-release. Takes procRoot
// only so a test can point the whole package at a fixture tree; the file
// itself is not under /proc.
func osReleaseField(procRoot, key string) string {
	path := "/etc/os-release"
	if procRoot != "/proc" {
		path = procRoot + "/os-release"
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, key+"=") {
			continue
		}
		return strings.Trim(strings.TrimPrefix(line, key+"="), `"`)
	}
	return ""
}

func (s *Sampler) ncpu() int {
	f, err := os.Open(s.procRoot + "/cpuinfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "processor") {
			n++
		}
	}
	return n
}

func (s *Sampler) cpuModel() string {
	f, err := os.Open(s.procRoot + "/cpuinfo")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		// x86 says "model name"; arm says "Model" or nothing at all, in
		// which case the field is simply absent rather than guessed at.
		for _, key := range []string{"model name", "Model"} {
			if strings.HasPrefix(line, key) {
				if _, v, ok := strings.Cut(line, ":"); ok {
					return strings.TrimSpace(v)
				}
			}
		}
	}
	return ""
}

func (s *Sampler) uptime() (time.Duration, error) {
	b, err := os.ReadFile(s.procRoot + "/uptime")
	if err != nil {
		return 0, err
	}
	// "11.77 9.80" -- seconds up, then seconds idle summed across cores.
	first, _, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	secs, err := strconv.ParseFloat(first, 64)
	if err != nil {
		return 0, fmt.Errorf("uptime: %q: %w", first, err)
	}
	return time.Duration(secs * float64(time.Second)), nil
}

func (s *Sampler) load() ([]float64, error) {
	b, err := os.ReadFile(s.procRoot + "/loadavg")
	if err != nil {
		return nil, err
	}
	// "0.00 0.00 0.00 1/78 472"
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return nil, fmt.Errorf("loadavg: expected at least 3 fields, got %d", len(f))
	}
	out := make([]float64, 3)
	for i := 0; i < 3; i++ {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return nil, fmt.Errorf("loadavg: %q: %w", f[i], err)
		}
		out[i] = v
	}
	return out, nil
}

// cpu returns the percentage split since the previous call. The first call
// after start has no baseline and reports that rather than inventing one --
// a machine that has just booted genuinely does not yet know how busy it
// is, and 0% would be a lie that looks like an answer.
func (s *Sampler) cpu() (*sysinfo.CPU, error) {
	now, err := s.readCPUTimes()
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	prev, ok := s.prev, s.prevOK
	s.prev, s.prevOK = now, true
	s.mu.Unlock()

	if !ok {
		return nil, fmt.Errorf("no previous sample yet; a percentage needs two")
	}

	total := float64(now.total()) - float64(prev.total())
	if total <= 0 {
		// Two reads inside the same tick. Not an error, but there is
		// nothing to divide by.
		return nil, fmt.Errorf("no elapsed processor time between samples")
	}

	pctOf := func(a, b uint64) float64 { return float64(a-b) / total * 100 }
	idle := pctOf(now.idleAll(), prev.idleAll())
	return &sysinfo.CPU{
		User: pctOf(now.user, prev.user),
		Nice: pctOf(now.nice, prev.nice),
		Sys:  pctOf(now.system, prev.system),
		// OpenBSD's "spin" has no Linux counterpart; irq+softirq is the
		// nearest honest equivalent -- time in interrupt handling rather
		// than in a process.
		Spin: pctOf(now.irq, prev.irq),
		Intr: pctOf(now.softirq, prev.softirq),
		Idle: idle,
		Busy: 100 - idle,
	}, nil
}

func (s *Sampler) readCPUTimes() (cpuTimes, error) {
	var c cpuTimes
	f, err := os.Open(s.procRoot + "/stat")
	if err != nil {
		return c, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		// The aggregate line is "cpu " with two spaces; per-core lines are
		// "cpu0", "cpu1". Matching the prefix without the space would take
		// the first core and call it the whole machine.
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		f := strings.Fields(line)[1:]
		vals := make([]uint64, 0, 8)
		for i := 0; i < len(f) && i < 8; i++ {
			v, err := strconv.ParseUint(f[i], 10, 64)
			if err != nil {
				return c, fmt.Errorf("stat: %q: %w", f[i], err)
			}
			vals = append(vals, v)
		}
		if len(vals) < 4 {
			return c, fmt.Errorf("stat: expected at least 4 cpu fields, got %d", len(vals))
		}
		c.user, c.nice, c.system, c.idle = vals[0], vals[1], vals[2], vals[3]
		// Older kernels stop after idle; the rest stay zero rather than
		// being an error.
		if len(vals) > 4 {
			c.iowait = vals[4]
		}
		if len(vals) > 5 {
			c.irq = vals[5]
		}
		if len(vals) > 6 {
			c.softirq = vals[6]
		}
		if len(vals) > 7 {
			c.steal = vals[7]
		}
		return c, nil
	}
	return c, fmt.Errorf("stat: no aggregate cpu line")
}

// memory reads /proc/meminfo. Every value there is in kB despite the field
// being unitless in some kernels' documentation.
func (s *Sampler) memory() (*sysinfo.Memory, *sysinfo.Swap, error) {
	f, err := os.Open(s.procRoot + "/meminfo")
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	vals := map[string]uint64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		key, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		vals[key] = v * 1024
	}

	total, ok := vals["MemTotal"]
	if !ok || total == 0 {
		return nil, nil, fmt.Errorf("meminfo: no MemTotal")
	}

	// MemAvailable, not MemFree. Free excludes the page cache, which the
	// kernel will hand back the moment anything asks for it -- reporting
	// free as "used" is why a healthy Linux box appears to be at 95%
	// memory. MemAvailable is the kernel's own estimate of what a new
	// allocation could actually get, which is the number a person reading
	// a dashboard means.
	avail, ok := vals["MemAvailable"]
	if !ok {
		avail = vals["MemFree"] + vals["Buffers"] + vals["Cached"]
	}
	used := total - avail

	mem := &sysinfo.Memory{
		TotalBytes:  total,
		FreeBytes:   vals["MemFree"],
		ActiveBytes: vals["Active"],
		UsedBytes:   used,
		UsedPct:     float64(used) / float64(total) * 100,
	}

	var sw *sysinfo.Swap
	if st := vals["SwapTotal"]; st > 0 {
		su := st - vals["SwapFree"]
		sw = &sysinfo.Swap{
			TotalBytes: st,
			UsedBytes:  su,
			UsedPct:    float64(su) / float64(st) * 100,
		}
	}
	return mem, sw, nil
}

// disks reports every mounted filesystem worth showing, using statfs for
// the figures and /proc/mounts for the list.
func (s *Sampler) disks() ([]sysinfo.Disk, error) {
	ds, err := Filesystems(s.procRoot)
	if err != nil {
		return nil, err
	}
	for i := range ds {
		ds[i].Errors, ds[i].LastError = DiskErrors(s.sysRoot, ds[i].MountPoint)
	}
	return ds, nil
}

/* DiskErrors is what ext4 has counted against the filesystem mounted at
 * mount (1.165.0): its errors since it was last repaired, and when the
 * last was. ext4 keeps them in the superblock and says them in
 * /sys/fs/ext4/<device>/, which anybody may read; the device is found from
 * the mount point's own device number, so "/dev/root" in /proc/mounts does
 * not hide it. None for a filesystem that is not ext4, or that cannot be
 * read. */
func DiskErrors(sysRoot, mount string) (int, int64) {
	var st syscall.Stat_t
	if err := syscall.Stat(mount, &st); err != nil {
		return 0, 0
	}
	link, err := os.Readlink(filepath.Join(sysRoot, "dev", "block", devNumber(uint64(st.Dev))))
	if err != nil {
		return 0, 0
	}
	dir := filepath.Join(sysRoot, "fs", "ext4", filepath.Base(link))
	n := readInt(filepath.Join(dir, "errors_count"))
	if n <= 0 {
		return 0, 0
	}
	return int(n), readInt(filepath.Join(dir, "last_error_time"))
}

// devNumber is a device number as /sys/dev/block names it, "179:2": Linux's encoding of major and minor.
func devNumber(dev uint64) string {
	major := (dev>>8)&0xfff | (dev>>32)&0xfffff000
	minor := dev&0xff | (dev>>12)&0xffffff00
	return fmt.Sprintf("%d:%d", major, minor)
}

func readInt(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}

/* Filesystems is the disks as the Status page shows them, for anything else
 * that lists them: Media's "use this disk" (1.108.0). procRoot is /proc. */
func Filesystems(procRoot string) ([]sysinfo.Disk, error) {
	f, err := os.Open(procRoot + "/mounts")
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []sysinfo.Disk
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 {
			continue
		}
		dev, mount, fstype := fields[0], fields[1], fields[2]
		ro := false
		if len(fields) > 3 {
			for _, o := range strings.Split(fields[3], ",") {
				ro = ro || o == "ro"
			}
		}
		if !realFilesystem(fstype) {
			continue
		}
		// A device mounted twice (a bind mount, or / also under /mnt)
		// should appear once: the same bytes counted twice would make the
		// busiest-disk figure wrong.
		if seen[dev] {
			continue
		}

		var st syscall.Statfs_t
		if err := syscall.Statfs(mount, &st); err != nil {
			continue
		}
		if st.Blocks == 0 {
			continue
		}
		seen[dev] = true

		bs := uint64(st.Bsize)
		total := st.Blocks * bs
		// Bavail, not Bfree: some space is reserved for root and a normal
		// process cannot have it, so counting it as available overstates
		// what is actually free.
		avail := st.Bavail * bs
		used := total - st.Bfree*bs

		/* The percentage is used/(used+avail), not used/total -- which is
		 * what df(1) reports and is a materially different number. ext4
		 * reserves 5% for root by default, and on a filesystem with a
		 * large reservation the two diverge enormously: this machine's
		 * root disk is 3.7% of total capacity and 51% of what a process
		 * can actually use. The dashboard warns at 90%, so the difference
		 * is between warning in time and never warning at all.
		 *
		 * The reserved blocks are still counted in TotalBytes, because
		 * that is genuinely the size of the disk. Only the percentage --
		 * the figure a person reads as "how full is it" -- uses the
		 * usable denominator. */
		usable := used + avail
		pct := 0.0
		if usable > 0 {
			pct = float64(used) / float64(usable) * 100
		}

		out = append(out, sysinfo.Disk{
			Filesystem: dev,
			MountPoint: mount,
			TotalBytes: total,
			UsedBytes:  used,
			AvailBytes: avail,
			UsedPct:    pct,
			ReadOnly:   ro,
		})
	}
	return out, nil
}

// realFilesystem reports whether a filesystem type represents actual
// storage. /proc/mounts lists dozens of kernel bookkeeping mounts -- proc,
// sysfs, cgroup, devtmpfs, overlay layers -- and every one of them would
// appear on the page as a disk at 0% or 100%, which is noise at best and a
// false "disk nearly full" alarm at worst.
func realFilesystem(t string) bool {
	switch t {
	case "ext2", "ext3", "ext4", "xfs", "btrfs", "f2fs", "jfs", "reiserfs",
		"zfs", "vfat", "exfat", "ntfs", "ntfs3", "ufs", "hfsplus", "apfs":
		return true
	}
	/* Deliberately absent: squashfs and iso9660. Both are read-only
	 * images, so both are always exactly 100% full -- true, and useless.
	 * Worse than useless here: the dashboard warns when a disk passes 90%,
	 * so every squashfs mount would raise a permanent "a disk is nearly
	 * full" alarm about a filesystem nobody can write to and nothing can
	 * be done about. Observed on the machine this was written on, which
	 * mounts three of them. */
	return false
}

// charsToString turns syscall.Utsname's fixed-size C char array into a Go
// string, stopping at the NUL. The element type is int8 on amd64 and uint8
// on arm64, which is why this takes a slice and converts per element rather
// than using unsafe.
func charsToString(ca []int8) string {
	b := make([]byte, 0, len(ca))
	for _, c := range ca {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return string(b)
}
