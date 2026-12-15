// Package install works out which disk an appliance would be installed
// onto, and refuses the ones it must not touch.
//
// # THE DECIDING IS SEPARATE FROM THE DOING
//
// Everything here is a pure function over a directory tree, so every
// refusal can be tested without a disk. That split is what made
// `internal/firstboot` verifiable, and it matters far more here: the thing
// on the other side of these decisions destroys a disk, and it runs on
// hardware nobody can attach a debugger to.
//
// Nothing in this package writes anything.
package install

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Disk is a block device somebody might install onto.
type Disk struct {
	Name       string // "sda", not "/dev/sda"
	Bytes      int64
	Model      string
	Removable  bool
	ReadOnly   bool
	Partitions []string
}

// Path is the device file for this disk.
func (d Disk) Path() string { return "/dev/" + d.Name }

// Describe is one line for somebody deciding, naming what is on it.
func (d Disk) Describe() string {
	s := fmt.Sprintf("%-10s %8s", d.Path(), human(d.Bytes))
	if d.Model != "" {
		s += "  " + d.Model
	}
	if d.Removable {
		s += "  (removable)"
	}
	switch n := len(d.Partitions); {
	case n == 1:
		s += "  -- 1 partition, which would be destroyed"
	case n > 1:
		s += fmt.Sprintf("  -- %d partitions, which would be destroyed", n)
	default:
		s += "  -- no partitions"
	}
	return s
}

/* Disks lists the real block devices, in a stable order.
 *
 * root is the sysfs mount point so this can be tested against a directory.
 *
 * Excluded by name: loop (the squashfs this very image runs from), ram and
 * zram, sr (optical), dm- and md (mapper and raid, which are made of other
 * devices and are not a thing to partition here), and fd -- a floppy
 * controller that no longer has a drive attached still presents fd0, and a
 * booted machine listed it at 4096 bytes and then offered it as the
 * example to type. Choose refuses it for size anyway; a listing that
 * suggests it is still wrong. A `device` symlink is not
 * usable as the test the way it is for network ports -- virtual block
 * devices have one too -- so the names are the test, and they are the names
 * the kernel has used for decades.
 */
func Disks(root string) ([]Disk, error) {
	dir := filepath.Join(root, "block")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Disk
	for _, e := range entries {
		name := e.Name()
		if excluded(name) {
			continue
		}
		base := filepath.Join(dir, name)

		/* size is in 512-byte sectors, ALWAYS, whatever the device's own
		 * block size is. Reading it as bytes understates every disk by a
		 * factor of 512 -- a 500GB disk reads as under a gigabyte, which
		 * looks like a tiny device somebody should not install onto and
		 * would quietly disqualify the right answer. */
		sectors, _ := strconv.ParseInt(readTrim(base, "size"), 10, 64)

		var parts []string
		if kids, err := os.ReadDir(base); err == nil {
			for _, k := range kids {
				if strings.HasPrefix(k.Name(), name) && k.Name() != name {
					parts = append(parts, k.Name())
				}
			}
		}
		sort.Strings(parts)

		out = append(out, Disk{
			Name:       name,
			Bytes:      sectors * 512,
			Model:      strings.TrimSpace(readTrim(base, "device/model")),
			Removable:  readTrim(base, "removable") == "1",
			ReadOnly:   readTrim(base, "ro") == "1",
			Partitions: parts,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

var excludedPrefixes = []string{"loop", "ram", "zram", "sr", "dm-", "md", "fd"}

/* An eMMC's hardware boot areas (1.122.0, the NanoPi R5S): the kernel
 * lists mmcblk0boot0 and mmcblk0boot1 as disks of their own, a few MB
 * each, beside mmcblk0 -- and, on older kernels, mmcblk0rpmb. They are
 * part of the eMMC, not somewhere to install. */
var emmcAreaRE = regexp.MustCompile(`^mmcblk[0-9]+(boot[0-9]+|rpmb)$`)

func excluded(name string) bool {
	for _, p := range excludedPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return emmcAreaRE.MatchString(name)
}

// MinBytes is the smallest disk worth installing onto. The release is
// around 50MB and Debian underneath it a good deal more; four gigabytes is
// comfortable and rules out the SD card somebody left in the reader.
const MinBytes = 4 << 30

/* Choose picks the disk to install onto, or explains why it will not.
 *
 * `named` is what the operator asked for -- "sda" or "/dev/sda". `booted`
 * is the device this machine is running from, which is the one refusal
 * that really matters: installing onto the USB stick you booted from
 * destroys the installer mid-install and leaves nothing that boots.
 *
 * NOTHING IS CHOSEN FOR THE OPERATOR. With one disk it would be tempting
 * to pick it, and that is exactly the case where being wrong is total --
 * a machine with one disk is a machine whose only disk has something on
 * it. The operator names the device; this says yes or no.
 */
func Choose(disks []Disk, named, booted string) (Disk, error) {
	want := strings.TrimPrefix(strings.TrimSpace(named), "/dev/")
	if want == "" {
		return Disk{}, fmt.Errorf("no disk named: say which one, as it is " +
			"listed above. Nothing is chosen for you, because on a machine " +
			"with one disk the wrong guess is total")
	}
	boot := strings.TrimPrefix(strings.TrimSpace(booted), "/dev/")

	var d Disk
	found := false
	for _, c := range disks {
		if c.Name == want {
			d, found = c, true
			break
		}
	}
	if !found {
		return Disk{}, fmt.Errorf("there is no disk called %q here", named)
	}
	if boot != "" && d.Name == boot {
		return Disk{}, fmt.Errorf("%s is the device this machine booted from. "+
			"Installing onto it would destroy the installer part way through "+
			"and leave nothing that boots", d.Path())
	}
	if d.ReadOnly {
		return Disk{}, fmt.Errorf("%s is read-only", d.Path())
	}
	if d.Bytes < MinBytes {
		return Disk{}, fmt.Errorf("%s is %s, and an install needs at least %s",
			d.Path(), human(d.Bytes), human(MinBytes))
	}
	return d, nil
}

/* Confirm is the phrase somebody has to type.
 *
 * The device name, not "yes". The restore card's principle applied to the
 * one operation in this tree that cannot be undone: somebody who types
 * "sdb" when they are looking at a screen that says sdb has been asked to
 * read, and somebody who types "yes" has been asked to agree.
 */
func Confirm(d Disk, typed string) error {
	got := strings.TrimSpace(typed)
	if got == d.Name || got == d.Path() {
		return nil
	}
	return fmt.Errorf("that does not match %s, so nothing was done", d.Path())
}

/* RootDisk is the disk the running system's / is on, or "" (1.122.0).
 *
 * A live image's / is an overlay with no disk under it, and the medium it
 * came from is found another way (panelctl's bootedFrom). A system running
 * from a disk -- the NanoPi R5S's card, whose system `panelctl install`
 * copies onto the eMMC -- has / on a partition: the one disk that must
 * never be offered, since writing it destroys the system being copied.
 *
 * Read from the mount table's device numbers rather than its device name:
 * / is often "/dev/root" there, a name with no file behind it. procRoot
 * and sysRoot are /proc and /sys, so a test can point them at a tree. */
func RootDisk(procRoot, sysRoot string) string {
	b, err := os.ReadFile(filepath.Join(procRoot, "self", "mountinfo"))
	if err != nil {
		return ""
	}
	dev := ""
	for _, line := range strings.Split(string(b), "\n") {
		// id parent major:minor root mountpoint ...
		f := strings.Fields(line)
		if len(f) >= 5 && f[4] == "/" {
			dev = f[2] // the last wins: a later mount over / hides the earlier
		}
	}
	if dev == "" {
		return ""
	}
	p, err := filepath.EvalSymlinks(filepath.Join(sysRoot, "dev", "block", dev))
	if err != nil {
		return "" // no block device: an overlay, tmpfs, a network root
	}
	if _, err := os.Stat(filepath.Join(p, "partition")); err == nil {
		return filepath.Base(filepath.Dir(p))
	}
	return filepath.Base(p)
}

func readTrim(base, name string) string {
	b, err := os.ReadFile(filepath.Join(base, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Size is the disk's size as a person reads it: "500GB".
func (d Disk) Size() string { return human(d.Bytes) }

func human(n int64) string {
	switch {
	case n >= 1<<40:
		return fmt.Sprintf("%.1fTB", float64(n)/float64(int64(1)<<40))
	case n >= 1<<30:
		return fmt.Sprintf("%.0fGB", float64(n)/float64(int64(1)<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0fMB", float64(n)/float64(int64(1)<<20))
	default:
		return fmt.Sprintf("%dB", n)
	}
}

/* PartName is the device file for the nth partition of a disk.
 *
 * `sda` + 1 is `sda1`, but `nvme0n1` + 1 is `nvme0n1p1` and `mmcblk0` + 1
 * is `mmcblk0p1`. The rule the kernel uses is: insert a `p` when the disk
 * name already ends in a digit, because `nvme0n11` would otherwise be
 * ambiguous between the eleventh namespace and the first partition.
 *
 * Getting this wrong means formatting a device that does not exist, or --
 * worse -- one that does and is not the one intended. The GK41 in front of
 * this is /dev/sda, which is the case that hides the bug; an NVMe machine
 * is where it would surface.
 */
func PartName(disk string, n int) string {
	d := strings.TrimPrefix(disk, "/dev/")
	sep := ""
	if len(d) > 0 && d[len(d)-1] >= '0' && d[len(d)-1] <= '9' {
		sep = "p"
	}
	return fmt.Sprintf("/dev/%s%s%d", d, sep, n)
}
