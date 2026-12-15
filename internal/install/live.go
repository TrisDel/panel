package install

import (
	"os"
	"path/filepath"
	"strings"
)

/* What this machine is running from (1.139.0; moved here from panelctl so
 * the broker can ask too, for the install page -- decisions 198-200).
 *
 * Roots are /proc, /sys and /run, so a test can point them at a tree. */
type Roots struct {
	Proc, Sys, Run string
}

// Machine is this machine's own.
var Machine = Roots{Proc: "/proc", Sys: "/sys", Run: "/run"}

/* BootedFrom is the disk the live medium is on, or "".
 *
 * live-boot mounts the medium at /run/live/medium, so the mount table says
 * which device it came from. An installed system has no such mount.
 *
 * The partition is mapped to its disk through sysfs: /sys/class/block/sdb1
 * is a link into .../sdb/sdb1, whose directory is the disk. Until 1.139.0
 * this joined "sdb1" and ".." BEFORE following the link -- filepath.Join
 * cleans that to /sys/class/block itself -- so it always answered the
 * partition, never the disk: on the operator's GK41 no disk carried the
 * mark and panelctl said so. Followed first now, then up one. */
func (r Roots) BootedFrom() string {
	mounts, err := os.ReadFile(filepath.Join(r.Proc, "mounts"))
	if err != nil {
		return ""
	}
	dev := ""
	for _, line := range strings.Split(string(mounts), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if f[1] == "/run/live/medium" || f[1] == "/lib/live/mount/medium" {
			dev = f[0]
			break
		}
	}
	if dev == "" || !strings.HasPrefix(dev, "/dev/") {
		return ""
	}
	name := strings.TrimPrefix(dev, "/dev/")
	p, err := filepath.EvalSymlinks(filepath.Join(r.Sys, "class", "block", name))
	if err != nil {
		return name
	}
	if _, err := os.Stat(filepath.Join(p, "partition")); err == nil {
		return filepath.Base(filepath.Dir(p))
	}
	return filepath.Base(p)
}

/* Live says this machine runs the live image: live-boot's own directory,
 * not only whether the medium was found -- a live image whose medium could
 * not be named is still one. */
func (r Roots) Live() bool {
	if _, err := os.Stat(filepath.Join(r.Run, "live")); err == nil {
		return true
	}
	return r.BootedFrom() != ""
}

/* Situation is what an install onto a disk starts from: whether this is
 * the live image, the disk that must not be written (the live medium, or
 * the disk under / on a system running from one -- the R5S's card), the
 * disks, and whether that one was found among them. */
type Situation struct {
	Live      bool
	Protected string
	Marked    bool
	Disks     []Disk
}

// Look reads it.
func (r Roots) Look() (Situation, error) {
	disks, err := Disks(r.Sys)
	if err != nil {
		return Situation{}, err
	}
	s := Situation{Disks: disks, Protected: r.BootedFrom()}
	s.Live = r.Live()
	if s.Protected == "" && !s.Live {
		s.Protected = RootDisk(r.Proc, r.Sys)
	}
	for _, d := range disks {
		if s.Protected != "" && d.Name == s.Protected {
			s.Marked = true
		}
	}
	/* A medium that is not a disk to install onto -- a CD-ROM (sr0), a loop
	 * device -- is never among the disks, so nothing can be marked. Nothing
	 * listed can be it either, so nothing needs excluding: it is accounted for
	 * (1.187.1). A virtual machine running the live image from its CD drive
	 * was refused on the web page as "could not be told apart" for this. */
	if !s.Marked && s.Protected != "" && excluded(s.Protected) {
		s.Marked = true
	}
	return s, nil
}
