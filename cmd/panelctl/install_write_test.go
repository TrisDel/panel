package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"panel/internal/install"
)

/* The partition-and-copy mechanics, against a real block device.
 *
 * OPT-IN, not skipped silently: this needs root, a loop device and
 * sgdisk, none of which are a given, and a test that quietly passes when
 * it could not run is the fault this tree has recorded six times. Run it
 * deliberately:
 *
 *	PANEL_DISK_TEST=1 go test ./cmd/panelctl/ -run TestInstallWrites -v
 *
 * What it does NOT cover is grub-install, which needs the target to be a
 * bootable system rather than a directory of files. That part is verified
 * by booting, not here.
 */
func TestInstallWritesAPartitionedDisk(t *testing.T) {
	if os.Getenv("PANEL_DISK_TEST") == "" {
		t.Skip("set PANEL_DISK_TEST=1 to run; needs root and a loop device")
	}
	for _, tool := range []string{"sgdisk", "mkfs.ext4", "mkfs.vfat", "losetup", "blkid"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is needed and not here", tool)
		}
	}

	img := t.TempDir() + "/disk.img"
	if err := exec.Command("truncate", "-s", "3G", img).Run(); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("losetup", "-f", "--show", img).Output()
	if err != nil {
		t.Fatalf("losetup: %v", err)
	}
	dev := strings.TrimSpace(string(out))
	t.Cleanup(func() { _ = exec.Command("losetup", "-d", dev).Run() })

	// A small tree standing in for the running system.
	src := t.TempDir()
	for _, d := range []string{"/etc", "/usr/local/sbin", "/etc/systemd/system"} {
		if err := os.MkdirAll(src+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(src+"/etc/hostname", []byte("panel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src+"/usr/local/sbin/panel-console", []byte("live only\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	d := install.Disk{Name: strings.TrimPrefix(dev, "/dev/")}
	esp := install.PartName(d.Name, 1)
	root := install.PartName(d.Name, 2)

	/* The UEFI layout is created and checked, then the rest of the run
	 * uses the BIOS path -- because mounting the ESP needs a vfat module
	 * the development container's kernel does not have. Said plainly
	 * rather than quietly skipped: what is verified here is that the
	 * partitions are made and formatted, not that a FAT filesystem
	 * mounts. */
	if err := partitionAndFormat(d, styleUEFI); err != nil {
		t.Fatalf("partitioning (uefi): %v", err)
	}
	for _, part := range []string{esp, root} {
		if _, err := os.Stat(part); err != nil {
			t.Fatalf("%s was not created: %v", part, err)
		}
	}
	if out, err := exec.Command("blkid", "-s", "TYPE", "-o", "value", esp).Output(); err != nil ||
		strings.TrimSpace(string(out)) != "vfat" {
		t.Errorf("the ESP is %q, want vfat (%v)", strings.TrimSpace(string(out)), err)
	}

	if err := partitionAndFormat(d, styleBIOS); err != nil {
		t.Fatalf("partitioning (bios): %v", err)
	}
	t.Cleanup(func() { _ = exec.Command("sh", "-c", "umount -R "+targetMnt+" 2>/dev/null").Run() })
	if err := mountTarget(root, esp, false); err != nil {
		t.Fatalf("mounting: %v", err)
	}
	if err := copySystem(src); err != nil {
		t.Fatalf("copying: %v", err)
	}
	if err := describeFilesystems(root, esp, false); err != nil {
		t.Fatalf("fstab: %v", err)
	}
	if err := makeItNotALiveImage(); err != nil {
		t.Fatalf("stripping the live parts: %v", err)
	}

	// The copy arrived.
	if b, err := os.ReadFile(targetMnt + "/etc/hostname"); err != nil || string(b) != "panel\n" {
		t.Errorf("hostname did not copy: %q %v", b, err)
	}
	// fstab names the root BY UUID, not by device: /dev/sda is whatever
	// the kernel enumerated first, and adding a disk renames it.
	fstab, err := os.ReadFile(targetMnt + "/etc/fstab")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fstab), "UUID=") {
		t.Errorf("fstab does not use UUIDs:\n%s", fstab)
	}
	if strings.Contains(string(fstab), dev) {
		t.Errorf("fstab names a device that can be renamed:\n%s", fstab)
	}
	if strings.Contains(string(fstab), "/boot/efi") {
		t.Errorf("a BIOS install should not mount an ESP:\n%s", fstab)
	}
	// And the live-only parts are gone from the installed copy.
	if _, err := os.Stat(targetMnt + "/usr/local/sbin/panel-console"); !os.IsNotExist(err) {
		t.Error("the live console was installed onto the disk")
	}
}
