package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/install"
)

// ubootFixture is a card's U-Boot directory and a device tree saying r5s.
func ubootFixture(t *testing.T, bin []byte) (dir, compat string) {
	t.Helper()
	dir = t.TempDir()
	sum := sha256.Sum256(bin)
	os.WriteFile(filepath.Join(dir, "u-boot-rockchip.bin"), bin, 0o644)
	os.WriteFile(filepath.Join(dir, "u-boot-rockchip.bin.sha256"),
		[]byte(hex.EncodeToString(sum[:])+"  u-boot-rockchip.bin\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "board"), []byte("NanoPi R5S\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "compatible"), []byte("friendlyarm,nanopi-r5s\n"), 0o644)
	compat = filepath.Join(t.TempDir(), "compatible")
	os.WriteFile(compat, []byte("friendlyarm,nanopi-r5s\x00rockchip,rk3568\x00"), 0o444)
	return dir, compat
}

/* The card's U-Boot is written only when it is this board's, the one
 * built (its sha256), and fits before the root; none at all is a PC. */
func TestReadUBoot(t *testing.T) {
	bin := bytes.Repeat([]byte{0xa5}, 9<<20)
	dir, compat := ubootFixture(t, bin)
	u, err := readUBoot(dir, compat)
	if err != nil || u == nil || u.Board != "NanoPi R5S" || !bytes.Equal(u.Bin, bin) {
		t.Fatalf("a good U-Boot: %+v, %v", u, err)
	}

	if u, err := readUBoot(t.TempDir(), compat); u != nil || err != nil {
		t.Errorf("no U-Boot (a PC): got %v, %v; want nil, nil", u, err)
	}

	other := filepath.Join(t.TempDir(), "compatible")
	os.WriteFile(other, []byte("raspberrypi,4-model-b\x00brcm,bcm2711\x00"), 0o444)
	if _, err := readUBoot(dir, other); err == nil || !strings.Contains(err.Error(), "raspberrypi,4-model-b") {
		t.Errorf("another board: %v", err)
	}
	// A prefix of the right name is not the right name.
	os.WriteFile(other, []byte("friendlyarm,nanopi-r5\x00"), 0o444)
	if _, err := readUBoot(dir, other); err == nil {
		t.Error("friendlyarm,nanopi-r5 was taken for friendlyarm,nanopi-r5s")
	}
	if _, err := readUBoot(dir, filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a machine without a device tree was taken for the board")
	}

	os.WriteFile(filepath.Join(dir, "u-boot-rockchip.bin"), append([]byte{1}, bin[1:]...), 0o644)
	if _, err := readUBoot(dir, compat); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("a changed U-Boot: %v", err)
	}

	big, _ := ubootFixture(t, make([]byte, 16<<20))
	if _, err := readUBoot(big, compat); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Errorf("a U-Boot reaching into the root partition: %v", err)
	}

	unnamed, _ := ubootFixture(t, bin)
	os.Remove(filepath.Join(unnamed, "compatible"))
	if _, err := readUBoot(unnamed, compat); err == nil {
		t.Error("a U-Boot that does not say its board was taken")
	}
}

// Every entry of the copied menu starts the new root; a menu without one is refused.
func TestPointExtlinux(t *testing.T) {
	p := filepath.Join(t.TempDir(), "extlinux.conf")
	os.WriteFile(p, []byte("label l0\n\tappend root=UUID=card-uuid rootwait\nlabel l1\n\tappend rootwait root=/dev/mmcblk1p1\n"), 0o644)
	if err := pointExtlinux(p, "emmc-uuid"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if strings.Count(string(b), "root=UUID=emmc-uuid") != 2 || strings.Contains(string(b), "card-uuid") ||
		strings.Contains(string(b), "mmcblk1p1") || !strings.Contains(string(b), "rootwait") {
		t.Errorf("menu after:\n%s", b)
	}
	os.WriteFile(p, []byte("label l0\n\tappend rootwait\n"), 0o644)
	if err := pointExtlinux(p, "x"); err == nil {
		t.Error("a menu naming no root was accepted")
	}
	if err := pointExtlinux(filepath.Join(t.TempDir(), "none"), "x"); err == nil {
		t.Error("a missing menu was accepted")
	}
}

// U-Boot lands at 32 KiB, and what is before and after it is left alone.
func TestWriteUBoot(t *testing.T) {
	dev := filepath.Join(t.TempDir(), "disk")
	disk := bytes.Repeat([]byte{0x11}, 20<<20)
	os.WriteFile(dev, disk, 0o644)
	bin := bytes.Repeat([]byte{0xee}, 3<<20)
	if err := writeUBoot(dev, bin); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dev)
	if len(got) != len(disk) {
		t.Fatalf("the disk is %d bytes, was %d", len(got), len(disk))
	}
	if !bytes.Equal(got[ubootOffset:ubootOffset+len(bin)], bin) {
		t.Error("U-Boot is not at 32 KiB")
	}
	if !bytes.Equal(got[:ubootOffset], disk[:ubootOffset]) || !bytes.Equal(got[ubootOffset+len(bin):], disk[ubootOffset+len(bin):]) {
		t.Error("something outside U-Boot's place was changed")
	}
}

/* The U-Boot layout on a real block device, as TestInstallWrites... does
 * for the PC's: opt-in, needs root and a loop device.
 *
 *	PANEL_DISK_TEST=1 go test ./cmd/panelctl/ -run TestInstallUBoot -v */
func TestInstallUBootLayout(t *testing.T) {
	if os.Getenv("PANEL_DISK_TEST") == "" {
		t.Skip("set PANEL_DISK_TEST=1 to run; needs root and a loop device")
	}
	img := t.TempDir() + "/disk.img"
	if err := exec.Command("truncate", "-s", "1G", img).Run(); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("losetup", "-f", "--show", img).Output()
	if err != nil {
		t.Fatalf("losetup: %v", err)
	}
	dev := strings.TrimSpace(string(out))
	t.Cleanup(func() { _ = exec.Command("losetup", "-d", dev).Run() })
	d := install.Disk{Name: strings.TrimPrefix(dev, "/dev/")}

	src := t.TempDir()
	os.MkdirAll(src+"/boot/extlinux", 0o755)
	os.MkdirAll(src+"/etc", 0o755)
	os.WriteFile(src+"/etc/issue", []byte("panel on a NanoPi R5S\n"), 0o644)
	os.WriteFile(src+"/boot/extlinux/extlinux.conf", []byte("label l0\n\tappend root=UUID=card-uuid rootwait\n"), 0o644)

	if err := partitionAndFormat(d, styleUBoot); err != nil {
		t.Fatalf("partitioning: %v", err)
	}
	root := rootPart(d.Name, styleUBoot)
	if root != install.PartName(d.Name, 1) {
		t.Fatalf("the root is %s, want the first partition", root)
	}
	start, _ := os.ReadFile("/sys/class/block/" + strings.TrimPrefix(root, "/dev/") + "/start")
	if strings.TrimSpace(string(start)) != "32768" {
		t.Errorf("the root starts at sector %q, want 32768 (16 MiB)", strings.TrimSpace(string(start)))
	}
	if _, err := os.Stat(install.PartName(d.Name, 2)); err == nil {
		t.Error("a second partition was made")
	}
	attrs, _ := exec.Command("sgdisk", "-A", "1:get:2", dev).Output()
	if !strings.Contains(string(attrs), "1:2:1") {
		t.Errorf("the root is not flagged bootable: %s", attrs)
	}
	t.Cleanup(func() { _ = exec.Command("sh", "-c", "umount -R "+targetMnt+" 2>/dev/null").Run() })
	if err := mountTarget(root, "", false); err != nil {
		t.Fatal(err)
	}
	if err := copySystem(src); err != nil {
		t.Fatal(err)
	}
	if err := describeFilesystems(root, "", false); err != nil {
		t.Fatal(err)
	}
	bin := bytes.Repeat([]byte{0xee}, 9<<20)
	if err := installUBoot(d, root, &ubootBoard{Board: "NanoPi R5S", Bin: bin}); err != nil {
		t.Fatal(err)
	}
	uuid, _ := uuidOf(root)
	menu, _ := os.ReadFile(targetMnt + "/boot/extlinux/extlinux.conf")
	if !strings.Contains(string(menu), "root=UUID="+uuid) {
		t.Errorf("the menu does not start the new root %s:\n%s", uuid, menu)
	}
	if b, _ := os.ReadFile(targetMnt + "/etc/issue"); len(b) == 0 {
		t.Error("the card's /etc/issue did not come with it")
	}
	exec.Command("umount", "-R", targetMnt).Run()
	// U-Boot is there, and the partition table and filesystem survived it.
	raw, _ := os.ReadFile(img)
	if !bytes.Equal(raw[ubootOffset:ubootOffset+len(bin)], bin) {
		t.Error("U-Boot is not at 32 KiB on the disk")
	}
	if out, err := exec.Command("sgdisk", "-v", dev).CombinedOutput(); err != nil || !strings.Contains(string(out), "No problems found") {
		t.Errorf("the partition table after U-Boot: %v\n%s", err, out)
	}
	if out, err := exec.Command("e2fsck", "-fn", root).CombinedOutput(); err != nil {
		t.Errorf("the root after U-Boot: %v\n%s", err, out)
	}
}

/* Only the eMMC or a card can hold the R5S's system: its boot ROM reads
 * nothing else (1.122.1; an NVMe install was accepted at 1.122.0). */
func TestUBootTargetIsAnMMCDevice(t *testing.T) {
	u := &ubootBoard{Board: "NanoPi R5S"}
	for _, ok := range []string{"mmcblk1", "/dev/mmcblk0", "mmcblk2"} {
		if p := ubootTarget(ok, u); p != "" {
			t.Errorf("%s refused: %s", ok, p)
		}
	}
	for _, no := range []string{"nvme0n1", "/dev/nvme0n1", "sda", "sdb"} {
		if p := ubootTarget(no, u); p == "" || !strings.Contains(p, "eMMC") {
			t.Errorf("%s accepted (%q)", no, p)
		}
	}
}
