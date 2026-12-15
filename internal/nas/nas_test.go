package nas_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "panel/internal/nas"
	"panel/internal/nas/nastest"
)

func TestDisksAreReadWithWhatIsOnThem(t *testing.T) {
	ds, err := Disks(nastest.Machine(t))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, d := range ds {
		names = append(names, d.Name)
	}
	if strings.Join(names, ",") != "mmcblk0,sda,sdb,sdc,sdd" {
		t.Fatalf("disks: %v", names)
	}
	sd, _ := Find(ds, "mmcblk0")
	if !sd.System {
		t.Error("the SD card the machine runs from is not marked as its own")
	}
	sda, _ := Find(ds, "sda")
	if sda.System || !sda.USB || sda.Serial != "WX12345" || sda.Model != "Elements 25A3" || sda.Bytes != 1953525168*512 {
		t.Errorf("sda: %+v", sda)
	}
	if len(sda.Parts) != 1 || sda.Parts[0].FSType != "exfat" || sda.Parts[0].UUID != "1234-5678" {
		t.Errorf("sda's partition: %+v", sda.Parts)
	}
	if p := sd.Parts[1]; p.Name != "mmcblk0p2" || p.Mounted != "/" {
		t.Errorf("the root, mounted as /dev/root: %+v", p)
	}
	if sdd, _ := Find(ds, "sdd"); sdd.System || len(sdd.Parts) != 1 || strings.Join(sdd.Parts[0].Holders, ",") != "dm-0" {
		t.Errorf("an encrypted disk: %+v", sdd)
	}
	if sdc, _ := Find(ds, "sdc"); !sdc.System {
		t.Error("a disk with the machine's swap on it is not marked as its own")
	}
}

func TestWhatIsRefused(t *testing.T) {
	ds, _ := Disks(nastest.Machine(t))
	var none []Mounted
	films := []Mounted{{Name: "films", UUID: "1234-5678", FSType: "exfat", At: "/srv/films"}}
	for name, err := range map[string]error{
		"the SD card":        CheckFormat(ds, "mmcblk0", "mmcblk0", "films", none),
		"a wrong name typed": CheckFormat(ds, "sdb", "sda", "films", none),
		"yes typed":          CheckFormat(ds, "sdb", "yes", "films", none),
		"a bad name":         CheckFormat(ds, "sdb", "sdb", "My Films", none),
		"an apps' folder":    CheckFormat(ds, "sdb", "sdb", "media", none),
		"a name taken":       CheckFormat(ds, "sdb", "sdb", "films", films),
		"the panel's disk":   CheckFormat(ds, "sda", "sda", "other", films),
		"mounted again":      CheckMount(ds, "sda1", "other", films),
		"an encrypted disk":  CheckFormat(ds, "sdd", "sdd", "vault", none),
		"what it holds":      CheckMount(ds, "sdd1", "vault", none),
		"swap's disk":        CheckFormat(ds, "sdc", "sdc", "films", none),
		"no such disk":       CheckFormat(ds, "sdz", "sdz", "films", none),
		"the SD's root":      CheckMount(ds, "mmcblk0p2", "root", none),
		"the SD's spare":     CheckMount(ds, "mmcblk0p3", "spare", none),
		"swap as a disk":     CheckMount(ds, "sdc1", "old", none),
		"a blank disk":       CheckMount(ds, "sdb", "blank", none),
	} {
		if err == nil {
			t.Errorf("%s was not refused", name)
		}
	}
	// A filesystem the panel could mount, with a volume made over it (dm-1): in use.
	held := []Disk{{Name: "sde", Bytes: 2 << 30, Parts: []Part{{Name: "sde1", FSType: "ext4", UUID: "e1", Holders: []string{"dm-1"}}}}}
	if err := CheckMount(held, "sde1", "held", none); err == nil || !strings.Contains(err.Error(), "dm-1") {
		t.Errorf("a held partition: %v", err)
	}
	if err := CheckFormat(ds, "sdb", "/dev/sdb", "films", none); err != nil {
		t.Errorf("formatting the blank disk: %v", err)
	}
	if err := CheckMount(ds, "sda1", "films", none); err != nil {
		t.Errorf("using the exFAT partition as it is: %v", err)
	}
}

func TestAMountUnitIsReadBack(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, UnitName("films")), []byte(MountUnit("films", "/srv/films", "1234-5678", "ntfs")), 0o644)
	os.WriteFile(filepath.Join(dir, "srv-other.mount"), []byte("[Mount]\nWhat=/x\n"), 0o644) // not the panel's
	got := PanelMounts(dir)
	if len(got) != 1 || got[0] != (Mounted{Name: "films", UUID: "1234-5678", FSType: "ntfs", At: "/srv/films"}) {
		t.Errorf("read back: %+v", got)
	}
	u := MountUnit("films", "/srv/films", "1234-5678", "ntfs")
	if !strings.Contains(u, "Type=ntfs3\n") || !strings.Contains(u, "nofail") || !strings.Contains(u, "dmask=0022") {
		t.Errorf("an NTFS unit: %s", u)
	}
	if !strings.Contains(u, "WantedBy=local-fs.target dev-disk-by\\x2duuid-1234\\x2d5678.device\n") {
		t.Errorf("not mounted again when plugged in: %s", u)
	}
	if got := DeviceUnit("/dev/disk/by-uuid/a b.c"); got != `dev-disk-by\x2duuid-a\x20b.c.device` {
		t.Errorf("escaped: %s", got)
	}
	if Writable("exfat") || !Writable("btrfs") {
		t.Error("which filesystems apps may write")
	}
}

func TestNames(t *testing.T) {
	if n := SuggestName("My Films!", nil); n != "myfilms" {
		t.Errorf("from a label: %q", n)
	}
	if n := SuggestName("media", nil); n != "disk1" {
		t.Errorf("an apps' folder's name: %q", n)
	}
	if n := SuggestName("", map[string]bool{"disk1": true}); n != "disk2" {
		t.Errorf("none: %q", n)
	}
	if !Under("/srv/films/jellyfin", "/srv/films") || Under("/srv/filmsx", "/srv/films") || !Under("/srv/films", "/srv/films") {
		t.Error("Under")
	}
}

func TestWhatIsMountedInsideAFolder(t *testing.T) {
	proc := t.TempDir()
	os.MkdirAll(filepath.Join(proc, "self"), 0o755)
	os.WriteFile(filepath.Join(proc, "self", "mountinfo"), []byte("20 1 179:2 / / rw - ext4 /dev/root rw\n"+
		"30 20 8:1 / /srv/media/usb\\040stick rw - exfat /dev/sda1 rw\n"), 0o644)
	if got := MountsUnder(proc, "/srv/media"); len(got) != 1 || got[0] != "/srv/media/usb stick" {
		t.Errorf("under /srv/media: %v", got)
	}
	if got := MountsUnder(proc, "/srv/media/usb stick"); len(got) != 0 {
		t.Errorf("the mount itself is not inside itself: %v", got)
	}
	if !MountedAt(proc, "/srv/media/usb stick") || MountedAt(proc, "/srv/media") {
		t.Error("MountedAt")
	}
	if ValidUUID("12\nWhat=/etc") || !ValidUUID("1234-ABCD") {
		t.Error("ValidUUID")
	}
}
