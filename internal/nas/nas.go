// Package nas is what the NAS module knows about disks (1.115.0;
// design/appliances.md, decisions 93-99): which there are, what is on
// them, which the machine itself stands on, and what formatting or
// mounting one would be.
//
// # THE DECIDING IS SEPARATE FROM THE DOING
//
// As in package install: everything here is a pure function over
// directory trees -- /sys, /proc, and udev's records in /run -- so every
// refusal can be tested without a disk. The installer, which formats and
// mounts, asks the same questions again at the moment it acts.
//
// Nothing in this package writes anything.
package nas

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Roots are where the trees are read from; "/" on a machine, a temporary
// directory in a test.
type Roots struct {
	Sys  string // /sys
	Proc string // /proc
	Run  string // /run (udev's database: /run/udev/data)
}

// Machine is the real one.
var Machine = Roots{Sys: "/sys", Proc: "/proc", Run: "/run"}

// Part is a partition, or a disk formatted whole.
type Part struct {
	Name   string `json:"name"` // "sdb1"
	Bytes  int64  `json:"bytes"`
	FSType string `json:"fstype,omitempty"` // as udev read it: btrfs, ext4, exfat, ntfs, vfat, swap...
	Label  string `json:"label,omitempty"`
	UUID   string `json:"uuid,omitempty"`
	/* UUIDSub is a btrfs device's own UUID, which tells the two disks of a
	 * mirror apart (they share UUID, the filesystem's) -- 1.119.0. */
	UUIDSub string `json:"uuid_sub,omitempty"`
	// InBtrfs: the kernel lists it in a mounted btrfs -- in use, mounted by that name or not.
	InBtrfs bool   `json:"in_btrfs,omitempty"`
	Mounted string `json:"mounted,omitempty"` // where, if anywhere
	/* Holders are what uses it beneath the filesystems: an encrypted,
	 * LVM or RAID volume (dm-0, md0) -- in use, though mounted nowhere. */
	Holders []string `json:"holders,omitempty"`
}

// Path is its device file.
func (p Part) Path() string { return "/dev/" + p.Name }

// Disk is a whole disk.
type Disk struct {
	Name      string `json:"name"` // "sdb"
	Bytes     int64  `json:"bytes"`
	Model     string `json:"model,omitempty"`
	Serial    string `json:"serial,omitempty"`
	Removable bool   `json:"removable,omitempty"`
	ReadOnly  bool   `json:"read_only,omitempty"`
	USB       bool   `json:"usb,omitempty"`
	/* System is a disk the machine stands on: it holds /, /boot, the Pi's
	 * firmware, or swap. Never offered to format, mount or eject. */
	System  bool     `json:"system,omitempty"`
	Holders []string `json:"holders,omitempty"` // as a Part's, for the disk as a whole
	Parts   []Part   `json:"parts"`
}

// held is what uses the disk or any of its partitions beneath the filesystems.
func (d Disk) held() []string {
	out := append([]string{}, d.Holders...)
	for _, p := range d.Parts {
		out = append(out, p.Holders...)
	}
	return out
}

// Path is its device file.
func (d Disk) Path() string { return "/dev/" + d.Name }

/* excluded are the block devices that are not disks somebody plugged in:
 * loop, ram, zram, optical, mapper and raid members' assemblies, floppy
 * controllers, and the SD card's boot partitions (mmcblk0boot0) -- as
 * package install excludes them. */
var excludedPrefixes = []string{"loop", "ram", "zram", "sr", "dm-", "md", "fd", "nbd"}

func excluded(name string) bool {
	for _, p := range excludedPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return strings.Contains(name, "boot") || strings.Contains(name, "rpmb")
}

// Disks lists the disks, what is on them, and which the machine stands on.
func Disks(r Roots) ([]Disk, error) {
	dir := filepath.Join(r.Sys, "block")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	mounts := mountsBySource(r.Proc)
	swaps := swapsOf(r.Proc)
	members := btrfsMembers(r)
	var out []Disk
	for _, e := range entries {
		name := e.Name()
		if excluded(name) {
			continue
		}
		base := filepath.Join(dir, name)
		d := Disk{
			Name:      name,
			Bytes:     sectors(base) * 512,
			Model:     strings.TrimSpace(read(base, "device/model")),
			Removable: read(base, "removable") == "1",
			ReadOnly:  read(base, "ro") == "1",
			Holders:   holders(base),
			Parts:     []Part{},
		}
		props := udev(r, base)
		d.Serial = props["ID_SERIAL_SHORT"]
		d.USB = props["ID_BUS"] == "usb"
		if d.Model == "" {
			d.Model = strings.ReplaceAll(props["ID_MODEL"], "_", " ")
		}
		kids, _ := os.ReadDir(base)
		for _, k := range kids {
			if !strings.HasPrefix(k.Name(), name) || k.Name() == name {
				continue
			}
			pb := filepath.Join(base, k.Name())
			pp := udev(r, pb)
			p := Part{Name: k.Name(), Bytes: sectors(pb) * 512, FSType: pp["ID_FS_TYPE"],
				Label: pp["ID_FS_LABEL"], UUID: pp["ID_FS_UUID"], UUIDSub: pp["ID_FS_UUID_SUB"],
				Mounted: mountedOf(mounts, k.Name(), pb), Holders: holders(pb)}
			/* A disk of a mounted btrfs is that btrfs's, whatever udev has
			 * recorded yet: right after `btrfs device add` its record can lag,
			 * and a mirror's second disk is mounted nowhere by name (review,
			 * 1.119.0). So it is never offered as free. */
			if fsid, ok := members[k.Name()]; ok {
				p.FSType, p.UUID, p.InBtrfs = "btrfs", fsid, true
			}
			d.Parts = append(d.Parts, p)
		}
		// A disk formatted whole, with no partition table.
		if len(d.Parts) == 0 && props["ID_FS_TYPE"] != "" {
			p := Part{Name: name, Bytes: d.Bytes, FSType: props["ID_FS_TYPE"],
				Label: props["ID_FS_LABEL"], UUID: props["ID_FS_UUID"], UUIDSub: props["ID_FS_UUID_SUB"],
				Mounted: mountedOf(mounts, name, base)}
			if fsid, ok := members[name]; ok {
				p.FSType, p.UUID, p.InBtrfs = "btrfs", fsid, true
			}
			d.Parts = append(d.Parts, p)
		}
		sort.Slice(d.Parts, func(i, j int) bool { return d.Parts[i].Name < d.Parts[j].Name })
		for _, p := range d.Parts {
			if systemMount(p.Mounted) || swaps["/dev/"+p.Name] {
				d.System = true
			}
		}
		if systemMount(mountedOf(mounts, name, base)) || swaps["/dev/"+name] {
			d.System = true
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

/* btrfsMembers are the partitions of every mounted btrfs, by the kernel's
 * account (/sys/fs/btrfs/<fsid>/devices/<name>): name -> fsid. */
func btrfsMembers(r Roots) map[string]string {
	out := map[string]string{}
	fss, _ := os.ReadDir(filepath.Join(r.Sys, "fs", "btrfs"))
	for _, fs := range fss {
		if !uuidRE.MatchString(fs.Name()) {
			continue
		}
		devs, _ := os.ReadDir(filepath.Join(r.Sys, "fs", "btrfs", fs.Name(), "devices"))
		for _, d := range devs {
			out[d.Name()] = fs.Name()
		}
	}
	return out
}

/* systemMount is a mount the machine stands on: root, /boot and what is
 * under it, /usr, /var. A disk carrying one is not the panel's to
 * format, mount or eject. */
func systemMount(at string) bool {
	switch {
	case at == "":
		return false
	case at == "/", at == "/usr", at == "/var", at == "/boot", strings.HasPrefix(at, "/boot/"):
		return true
	case at == "/run/live/medium", strings.HasPrefix(at, "/run/live/"):
		return true // the live image's own stick
	}
	return false
}

func sectors(base string) int64 {
	n, _ := strconv.ParseInt(read(base, "size"), 10, 64)
	return n
}

func read(base, name string) string {
	b, err := os.ReadFile(filepath.Join(base, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

/* udev is what udev recorded of a block device (its "E:" properties):
 * filesystem type, label and UUID, serial, bus -- read from its database
 * in /run, which needs neither the device nor root. */
func udev(r Roots, sysDir string) map[string]string {
	out := map[string]string{}
	dev := read(sysDir, "dev") // "8:17"
	if dev == "" {
		return out
	}
	f, err := os.Open(filepath.Join(r.Run, "udev", "data", "b"+dev))
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "E:") {
			continue
		}
		if k, v, ok := strings.Cut(line[2:], "="); ok {
			out[k] = v
		}
	}
	return out
}

/* mountedOf is where a block device is mounted, if anywhere: by its
 * name, or by its major:minor -- which is how the root shows when
 * mountinfo calls its source /dev/root (review, 1.115.0). */
func mountedOf(mounts map[string]string, name, sysDir string) string {
	if at := mounts["/dev/"+name]; at != "" {
		return at
	}
	if dev := read(sysDir, "dev"); dev != "" {
		return mounts["#"+dev]
	}
	return ""
}

// holders are the block devices built on this one (/sys/block/X/holders).
func holders(sysDir string) []string {
	entries, _ := os.ReadDir(filepath.Join(sysDir, "holders"))
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

/* mountsBySource is where each device is mounted (the first place), by
 * its source, and by its major:minor as "#8:17". */
func mountsBySource(proc string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(filepath.Join(proc, "self", "mountinfo"))
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		// 36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue
		fields := strings.Fields(sc.Text())
		sep := -1
		for i, f := range fields {
			if f == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || len(fields) < sep+3 || len(fields) < 5 {
			continue
		}
		src, at := fields[sep+2], unescape(fields[4])
		if _, seen := out[src]; !seen && strings.HasPrefix(src, "/dev/") {
			out[src] = at
		}
		if _, seen := out["#"+fields[2]]; !seen && !strings.HasPrefix(fields[2], "0:") {
			out["#"+fields[2]] = at
		}
	}
	return out
}

func swapsOf(proc string) map[string]bool {
	out := map[string]bool{}
	b, err := os.ReadFile(filepath.Join(proc, "swaps"))
	if err != nil {
		return out
	}
	for i, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); i > 0 && len(f) > 0 {
			out[f[0]] = true
		}
	}
	return out
}

// unescape undoes mountinfo's octal escapes (a space is \040).
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// --- names and mount points ----------------------------------------------

/* nameRE is a disk's name in the panel: where it is mounted (/srv/<name>)
 * and the unit that mounts it (srv-<name>.mount). Letters and digits only,
 * so the unit's name needs no systemd escaping, and nothing in a path can
 * be read two ways. */
var nameRE = regexp.MustCompile(`^[a-z][a-z0-9]{0,23}$`)

// ValidName says whether a name may be a disk's.
func ValidName(n string) bool { return nameRE.MatchString(n) }

// MountRoot is where the panel mounts disks: /srv/<name>, beside the
// apps' default folders.
const MountRoot = "/srv"

// MountPoint is where a disk named n is mounted.
func MountPoint(n string) string { return MountRoot + "/" + n }

// UnitName is the systemd unit that mounts a disk named n.
func UnitName(n string) string { return "srv-" + n + ".mount" }

// SuggestName is a name for a disk from its label, or "disk" and a number.
func SuggestName(label string, taken map[string]bool) string {
	var b strings.Builder
	for _, r := range strings.ToLower(label) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' && b.Len() > 0 {
			b.WriteRune(r)
		}
	}
	n := b.String()
	if len(n) > 24 {
		n = n[:24]
	}
	if ValidName(n) && !taken[n] && !reserved[n] {
		return n
	}
	for i := 1; ; i++ {
		c := "disk" + strconv.Itoa(i)
		if !taken[c] {
			return c
		}
	}
}

// reserved are names that are folders the apps use by default.
var reserved = map[string]bool{"media": true, "sync": true, "disks": true}

// --- what may be mounted, and how ----------------------------------------

/* Mountable are the filesystems a disk may be used with as it is
 * (decision 94), and the type systemd is told: the kernel's NTFS driver is
 * ntfs3. */
var Mountable = map[string]string{"btrfs": "btrfs", "ext4": "ext4", "exfat": "exfat", "ntfs": "ntfs3"}

/* Writable says whether apps may write a filesystem (decision 99): one
 * without Linux permissions is mounted so that only root writes it, and
 * every app reads it. */
func Writable(fstype string) bool { return fstype == "btrfs" || fstype == "ext4" }

/* Options are a filesystem's mount options. nofail: a disk unplugged does
 * not stop the machine booting -- systemd reads it in a unit too, and then
 * does not order local-fs.target after the mount. noatime: reading does
 * not write. (Not x-systemd.device-timeout: only the fstab generator reads
 * that; review, 1.115.0.) */
func Options(fstype string) string {
	base := "nofail,noatime"
	switch fstype {
	case "btrfs":
		return base + ",compress=zstd:1"
	case "exfat", "ntfs":
		// No Linux permissions on the disk: root writes, every app reads.
		return base + ",uid=0,gid=0,fmask=0022,dmask=0022"
	}
	return base
}

// UnitHeader marks a mount unit as the panel's, naming its disk.
const UnitHeader = "# panel-nas: "

// MountUnit is the systemd unit that mounts a disk at at (MountPoint).
func MountUnit(name, at, uuid, fstype string) string {
	return UnitHeader + name + "\n" +
		"# Written by the panel's NAS module; removed when the disk is ejected there.\n" +
		"[Unit]\n" +
		"Description=panel: the disk " + name + "\n\n" +
		"[Mount]\n" +
		"What=/dev/disk/by-uuid/" + uuid + "\n" +
		"Where=" + at + "\n" +
		"Type=" + Mountable[fstype] + "\n" +
		"Options=" + Options(fstype) + "\n\n" +
		"[Install]\n" +
		/* At boot, and whenever the disk is plugged in again: it is
		 * mounted again by itself (its device's unit wants it). */
		"WantedBy=local-fs.target " + DeviceUnit("/dev/disk/by-uuid/"+uuid) + "\n"
}

/* DeviceUnit is the name systemd gives a device's unit, as systemd-escape
 * --path --suffix=device makes it: /dev/disk/by-uuid/12-AB is
 * dev-disk-by\x2duuid-12\x2dAB.device. */
func DeviceUnit(path string) string {
	var b strings.Builder
	for i, c := range []byte(strings.Trim(path, "/")) {
		switch {
		case c == '/':
			b.WriteByte('-')
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '.' && i > 0, c == ':':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "\\x%02x", c)
		}
	}
	return b.String() + ".device"
}

// Mounted is a disk the panel mounts, as its unit says.
type Mounted struct {
	Name   string `json:"name"`
	UUID   string `json:"uuid"`
	FSType string `json:"fstype"`
	At     string `json:"at"`
}

/* PanelMounts are the disks the panel mounts: the units in dir it wrote.
 * The unit is the record -- as an app's unit is its record of its
 * folders -- so nothing else is kept that could disagree with it. */
func PanelMounts(dir string) []Mounted {
	var out []Mounted
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		n := e.Name()
		if !strings.HasPrefix(n, "srv-") || !strings.HasSuffix(n, ".mount") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil || !strings.HasPrefix(string(b), UnitHeader) {
			continue
		}
		m := Mounted{}
		for _, line := range strings.Split(string(b), "\n") {
			switch {
			case strings.HasPrefix(line, UnitHeader):
				m.Name = strings.TrimSpace(strings.TrimPrefix(line, UnitHeader))
			case strings.HasPrefix(line, "What=/dev/disk/by-uuid/"):
				m.UUID = strings.TrimPrefix(line, "What=/dev/disk/by-uuid/")
			case strings.HasPrefix(line, "Where="):
				m.At = strings.TrimPrefix(line, "Where=")
			case strings.HasPrefix(line, "Type="):
				m.FSType = strings.TrimPrefix(line, "Type=")
				if m.FSType == "ntfs3" {
					m.FSType = "ntfs"
				}
			}
		}
		if ValidName(m.Name) && m.UUID != "" && UnitName(m.Name) == n {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// --- refusals ------------------------------------------------------------

// Find is the disk called name.
func Find(disks []Disk, name string) (Disk, bool) {
	name = strings.TrimPrefix(name, "/dev/")
	for _, d := range disks {
		if d.Name == name {
			return d, true
		}
	}
	return Disk{}, false
}

// FindPart is the partition called name, and its disk.
func FindPart(disks []Disk, name string) (Disk, Part, bool) {
	name = strings.TrimPrefix(name, "/dev/")
	for _, d := range disks {
		for _, p := range d.Parts {
			if p.Name == name {
				return d, p, true
			}
		}
	}
	return Disk{}, Part{}, false
}

/* CheckFormat refuses formatting a disk, with the reason, or returns nil.
 * typed is what was typed to confirm it: the disk's name (decision 94). */
func CheckFormat(disks []Disk, disk, typed, name string, panel []Mounted) error {
	d, ok := Find(disks, disk)
	switch {
	case !ok:
		return fmt.Errorf("there is no disk %s here", disk)
	case d.System:
		return fmt.Errorf("%s is the disk this machine runs from, and is never formatted here", d.Path())
	case len(d.held()) > 0:
		return fmt.Errorf("%s is in use by %s (an encrypted, LVM or RAID volume); nothing was done",
			d.Path(), strings.Join(d.held(), ", "))
	case d.ReadOnly:
		return fmt.Errorf("%s is read-only", d.Path())
	case d.Bytes < 1<<30:
		return fmt.Errorf("%s is too small to hold anything worth sharing", d.Path())
	}
	for _, p := range d.Parts {
		if p.Mounted != "" {
			return fmt.Errorf("%s is in use (mounted at %s); eject it first", p.Path(), p.Mounted)
		}
		// Mounted or not just now: a disk an app may keep its data on (review, 1.115.0).
		if m, ok := panelFor(panel, p.UUID); ok {
			return fmt.Errorf("%s is the panel's disk %s; eject it first", p.Path(), m.Name)
		}
	}
	if t := strings.TrimPrefix(strings.TrimSpace(typed), "/dev/"); t != d.Name {
		return fmt.Errorf("that does not match %s, so nothing was done", d.Name)
	}
	return checkName(name, names(panel))
}

// panelFor is the panel's disk with this filesystem, if any.
func panelFor(panel []Mounted, uuid string) (Mounted, bool) {
	for _, m := range panel {
		if uuid != "" && m.UUID == uuid {
			return m, true
		}
	}
	return Mounted{}, false
}

func names(panel []Mounted) map[string]bool {
	out := map[string]bool{}
	for _, m := range panel {
		out[m.Name] = true
	}
	return out
}

// CheckMount refuses using a partition as it is, or returns nil.
func CheckMount(disks []Disk, part, name string, panel []Mounted) error {
	d, p, ok := FindPart(disks, part)
	switch {
	case !ok:
		return fmt.Errorf("there is no partition %s here", part)
	case d.System:
		return fmt.Errorf("%s is on the disk this machine runs from", p.Path())
	case len(p.Holders) > 0:
		return fmt.Errorf("%s is in use by %s (an encrypted, LVM or RAID volume)", p.Path(), strings.Join(p.Holders, ", "))
	case p.Mounted != "":
		return fmt.Errorf("%s is already mounted at %s", p.Path(), p.Mounted)
	case p.UUID == "":
		return fmt.Errorf("%s has no filesystem the panel can read; format the disk to use it", p.Path())
	case !uuidRE.MatchString(p.UUID):
		return fmt.Errorf("%s has a filesystem UUID the panel does not use (%q)", p.Path(), p.UUID)
	}
	if m, ok := panelFor(panel, p.UUID); ok {
		return fmt.Errorf("%s is already the panel's disk %s", p.Path(), m.Name)
	}
	if _, ok := Mountable[p.FSType]; !ok {
		return fmt.Errorf("%s is %s, which the panel does not mount; it uses btrfs, ext4, exFAT and NTFS",
			p.Path(), orUnknown(p.FSType))
	}
	return checkName(name, names(panel))
}

func checkName(name string, taken map[string]bool) error {
	switch {
	case !ValidName(name):
		return fmt.Errorf("a disk's name is letters and digits, starting with a letter, up to 24: %q is not", name)
	case reserved[name]:
		return fmt.Errorf("%s is a folder the apps use; choose another name", name)
	case taken[name]:
		return fmt.Errorf("a disk is already called %s", name)
	}
	return nil
}

func orUnknown(s string) string {
	if s == "" {
		return "a filesystem it does not recognise"
	}
	return s
}

// Under says whether path is at or under the mount point at.
func Under(path, at string) bool {
	p := filepath.Clean(path)
	return p == at || strings.HasPrefix(p, at+"/")
}

/* uuidRE is a filesystem UUID as it may go into a unit: hex and dashes
 * for the filesystems the panel mounts (review, 1.115.0). */
var uuidRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// ValidUUID says whether a filesystem UUID may go into a mount unit.
func ValidUUID(u string) bool { return uuidRE.MatchString(u) }

// MountsUnder are the mount points strictly inside path, from proc's mountinfo.
func MountsUnder(proc, path string) []string {
	b, err := os.ReadFile(filepath.Join(proc, "self", "mountinfo"))
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 4 {
			if at := unescape(f[4]); at != path && Under(at, path) {
				out = append(out, at)
			}
		}
	}
	return out
}

// MountedAt says whether something is mounted at path now, from proc's mountinfo.
func MountedAt(proc, path string) bool {
	b, err := os.ReadFile(filepath.Join(proc, "self", "mountinfo"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 4 && unescape(f[4]) == path {
			return true
		}
	}
	return false
}
