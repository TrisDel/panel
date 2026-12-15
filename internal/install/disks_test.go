package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/* These refusals are the whole point of the package. Everything they guard
 * against destroys a disk, so each one is enumerated rather than reasoned
 * about -- the same reason firstboot's branches are.
 */
func fakeBlock(t *testing.T, disks map[string]map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, attrs := range disks {
		base := filepath.Join(root, "block", name)
		if err := os.MkdirAll(filepath.Join(base, "device"), 0o755); err != nil {
			t.Fatal(err)
		}
		for k, v := range attrs {
			if k == "partitions" {
				for _, p := range strings.Fields(v) {
					if err := os.MkdirAll(filepath.Join(base, p), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				continue
			}
			full := filepath.Join(base, k)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

// 512-byte sectors. 1953525168 sectors is a 1TB disk; read as bytes it
// would look like under two gigabytes and be refused as too small --
// quietly disqualifying the right answer.
func TestSizeIsReadInSectorsNotBytes(t *testing.T) {
	root := fakeBlock(t, map[string]map[string]string{
		"sda": {"size": "1953525168", "removable": "0", "ro": "0"},
	})
	got, err := Disks(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	if got[0].Bytes < 900<<30 {
		t.Errorf("1TB disk read as %d bytes (%s)", got[0].Bytes, human(got[0].Bytes))
	}
}

func TestVirtualDevicesAreExcluded(t *testing.T) {
	root := fakeBlock(t, map[string]map[string]string{
		"sda":   {"size": "20000000", "removable": "0", "ro": "0"},
		"loop0": {"size": "200000", "removable": "0", "ro": "1"},
		"ram0":  {"size": "20000", "removable": "0", "ro": "0"},
		"sr0":   {"size": "200", "removable": "1", "ro": "1"},
		"dm-0":  {"size": "20000000", "removable": "0", "ro": "0"},
		"md0":   {"size": "20000000", "removable": "0", "ro": "0"},
		"zram0": {"size": "20000", "removable": "0", "ro": "0"},
		// A floppy controller with no drive still presents fd0, and a real
		// booted machine listed it at 4096 bytes and offered it as the
		// example to type.
		"fd0": {"size": "8", "removable": "1", "ro": "0"},
	})
	got, err := Disks(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "sda" {
		t.Errorf("got %+v, want only sda", got)
	}
}

/* The NanoPi R5S (1.122.0): the eMMC and the SD card are both listed;
 * the eMMC's boot areas, which the kernel shows as disks of their own,
 * are not. */
func TestEMMCBootAreasAreExcluded(t *testing.T) {
	root := fakeBlock(t, map[string]map[string]string{
		"mmcblk0":      {"size": "15269888", "removable": "0", "ro": "0", "partitions": "mmcblk0p1"},
		"mmcblk0boot0": {"size": "8192", "removable": "0", "ro": "1"},
		"mmcblk0boot1": {"size": "8192", "removable": "0", "ro": "1"},
		"mmcblk0rpmb":  {"size": "8192", "removable": "0", "ro": "0"},
		"mmcblk1":      {"size": "62333952", "removable": "0", "ro": "0"},
	})
	got, err := Disks(root)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range got {
		names = append(names, d.Name)
	}
	if strings.Join(names, " ") != "mmcblk0 mmcblk1" {
		t.Errorf("listed %v, want mmcblk0 and mmcblk1 only", names)
	}
}

func TestPartitionsAreListed(t *testing.T) {
	root := fakeBlock(t, map[string]map[string]string{
		"sda": {"size": "20000000", "removable": "0", "ro": "0",
			"partitions": "sda1 sda2 sda3"},
	})
	got, _ := Disks(root)
	if len(got[0].Partitions) != 3 {
		t.Fatalf("%+v", got[0].Partitions)
	}
	if !strings.Contains(got[0].Describe(), "3 partitions, which would be destroyed") {
		t.Errorf("describe = %q", got[0].Describe())
	}
}

/* THE REFUSAL THAT MATTERS MOST.
 *
 * Installing onto the device the machine booted from destroys the
 * installer part way through and leaves nothing that boots -- and it is
 * the easiest mistake to make, because the USB stick is right there in the
 * list looking like a disk.
 */
func TestTheBootedDeviceIsRefused(t *testing.T) {
	disks := []Disk{
		{Name: "sda", Bytes: 500 << 30},
		{Name: "sdb", Bytes: 16 << 30, Removable: true},
	}
	_, err := Choose(disks, "sdb", "sdb")
	if err == nil {
		t.Fatal("installing onto the boot device was allowed")
	}
	if !strings.Contains(err.Error(), "booted from") {
		t.Errorf("the reason should say why: %v", err)
	}
	// And with /dev/ in front, which is how somebody would type it.
	if _, err := Choose(disks, "/dev/sdb", "/dev/sdb"); err == nil {
		t.Error("/dev/sdb was allowed")
	}
}

/* NOTHING IS CHOSEN FOR THE OPERATOR, and the single-disk case is exactly
 * where that is tempting and where being wrong is total.
 */
func TestASingleDiskIsStillNotChosenAutomatically(t *testing.T) {
	disks := []Disk{{Name: "sda", Bytes: 500 << 30}}
	if _, err := Choose(disks, "", ""); err == nil {
		t.Fatal("a disk was chosen with nothing named")
	}
}

func TestAnUnknownDiskIsRefused(t *testing.T) {
	disks := []Disk{{Name: "sda", Bytes: 500 << 30}}
	if _, err := Choose(disks, "sdz", ""); err == nil {
		t.Error("a disk that is not there was accepted")
	}
}

func TestATooSmallOrReadOnlyDiskIsRefused(t *testing.T) {
	disks := []Disk{
		{Name: "sda", Bytes: 1 << 30},
		{Name: "sdb", Bytes: 500 << 30, ReadOnly: true},
	}
	if _, err := Choose(disks, "sda", ""); err == nil {
		t.Error("a 1GB disk was accepted")
	}
	if _, err := Choose(disks, "sdb", ""); err == nil {
		t.Error("a read-only disk was accepted")
	}
}

func TestAGoodDiskIsAccepted(t *testing.T) {
	disks := []Disk{{Name: "sda", Bytes: 500 << 30}, {Name: "sdb", Bytes: 16 << 30}}
	d, err := Choose(disks, "/dev/sda", "sdb")
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "sda" {
		t.Errorf("chose %s", d.Name)
	}
}

/* The device name is typed, not "yes".
 *
 * Somebody who types "sdb" while looking at a screen that says sdb has
 * been asked to READ. Somebody who types "yes" has been asked to agree,
 * which is a different and much weaker thing.
 */
func TestConfirmWantsTheDeviceName(t *testing.T) {
	d := Disk{Name: "sda"}
	for _, ok := range []string{"sda", "/dev/sda", "  sda  "} {
		if err := Confirm(d, ok); err != nil {
			t.Errorf("%q was refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"yes", "y", "", "sdb", "/dev/sdb", "SDA"} {
		if err := Confirm(d, bad); err == nil {
			t.Errorf("%q was accepted as confirmation", bad)
		}
	}
}

func TestNoSysfsIsAnError(t *testing.T) {
	if _, err := Disks(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("a missing /sys should be reported")
	}
}

/* Partition naming, which differs by device family and is where an
 * installer quietly formats the wrong thing.
 */
func TestPartName(t *testing.T) {
	cases := []struct {
		disk string
		n    int
		want string
	}{
		{"sda", 1, "/dev/sda1"},
		{"/dev/sda", 2, "/dev/sda2"},
		{"nvme0n1", 1, "/dev/nvme0n1p1"},
		{"/dev/nvme0n1", 2, "/dev/nvme0n1p2"},
		{"mmcblk0", 1, "/dev/mmcblk0p1"},
		{"vda", 1, "/dev/vda1"},
		// The ambiguity the kernel's rule exists for: without the p this
		// would read as the eleventh namespace, not the first partition.
		{"nvme0n11", 1, "/dev/nvme0n11p1"},
	}
	for _, c := range cases {
		if got := PartName(c.disk, c.n); got != c.want {
			t.Errorf("PartName(%q,%d) = %q, want %q", c.disk, c.n, got, c.want)
		}
	}
}

/* The disk under / (1.122.0): the R5S's card, where the system that
 * `panelctl install` copies is running. Through the device numbers, as
 * the mount table names / "/dev/root"; a partition maps to its disk; an
 * overlay -- a live image -- has no disk. */
func TestRootDisk(t *testing.T) {
	mk := func(t *testing.T, mountinfo string) (string, string) {
		t.Helper()
		proc, sys := t.TempDir(), t.TempDir()
		os.MkdirAll(filepath.Join(proc, "self"), 0o755)
		os.WriteFile(filepath.Join(proc, "self", "mountinfo"), []byte(mountinfo), 0o644)
		// /sys/devices/.../block/mmcblk1/mmcblk1p1, and /sys/dev/block links to it.
		disk := filepath.Join(sys, "devices", "platform", "fe2b0000.mmc", "block", "mmcblk1")
		os.MkdirAll(filepath.Join(disk, "mmcblk1p1"), 0o755)
		os.WriteFile(filepath.Join(disk, "mmcblk1p1", "partition"), []byte("1\n"), 0o644)
		os.MkdirAll(filepath.Join(sys, "dev", "block"), 0o755)
		os.Symlink(filepath.Join(disk, "mmcblk1p1"), filepath.Join(sys, "dev", "block", "179:33"))
		os.Symlink(disk, filepath.Join(sys, "dev", "block", "179:32"))
		return proc, sys
	}
	for _, c := range []struct{ name, mountinfo, want string }{
		{"a partition", "22 1 0:21 / /proc rw - proc proc rw\n" +
			"25 1 179:33 / / rw,noatime - ext4 /dev/root rw\n", "mmcblk1"},
		{"a whole disk", "25 1 179:32 / / rw - ext4 /dev/root rw\n", "mmcblk1"},
		{"a live image's overlay", "25 1 0:30 / / rw - overlay overlay rw\n", ""},
		{"the last mount over / wins", "25 1 179:33 / / rw - ext4 /dev/root rw\n" +
			"40 25 0:30 / / rw - overlay overlay rw\n", ""},
		{"no / at all", "22 1 0:21 / /proc rw - proc proc rw\n", ""},
	} {
		proc, sys := mk(t, c.mountinfo)
		if got := RootDisk(proc, sys); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := RootDisk(t.TempDir(), t.TempDir()); got != "" {
		t.Errorf("no mount table: got %q", got)
	}
}
