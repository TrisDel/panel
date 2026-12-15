// Package nastest is a machine's disks in a directory, for tests.
package nastest

import (
	"os"
	"path/filepath"
	"testing"

	"panel/internal/nas"
)

/* Machine is a machine in a directory: the Pi's SD card, which it runs from; a USB
 * disk with an exFAT partition; a blank USB disk; and swap on a third. */
func Machine(t *testing.T) nas.Roots {
	t.Helper()
	root := t.TempDir()
	r := nas.Roots{Sys: filepath.Join(root, "sys"), Proc: filepath.Join(root, "proc"), Run: filepath.Join(root, "run")}
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(s), 0o644)
	}
	disk := func(name, dev string, sectors string, model string, parts map[string][2]string) {
		b := filepath.Join(r.Sys, "block", name)
		write(filepath.Join(b, "size"), sectors)
		write(filepath.Join(b, "dev"), dev)
		write(filepath.Join(b, "removable"), "0")
		write(filepath.Join(b, "ro"), "0")
		if model != "" {
			write(filepath.Join(b, "device/model"), model)
		}
		for p, v := range parts {
			write(filepath.Join(b, p, "size"), "2000000")
			write(filepath.Join(b, p, "dev"), v[0])
			if v[1] != "" {
				write(filepath.Join(r.Run, "udev/data/b"+v[0]), v[1])
			}
		}
	}
	disk("mmcblk0", "179:0", "62521344", "", map[string][2]string{
		"mmcblk0p1": {"179:1", "E:ID_FS_TYPE=vfat\nE:ID_FS_LABEL=RASPIFIRM\nE:ID_FS_UUID=AAAA-BBBB\n"},
		"mmcblk0p2": {"179:2", "E:ID_FS_TYPE=ext4\nE:ID_FS_LABEL=RASPIROOT\nE:ID_FS_UUID=root-uuid\n"},
		// A partition on the card, not mounted: still the machine's disk.
		"mmcblk0p3": {"179:3", "E:ID_FS_TYPE=ext4\nE:ID_FS_LABEL=spare\nE:ID_FS_UUID=spare-uuid\n"},
	})
	write(filepath.Join(r.Sys, "block/mmcblk0boot0/size"), "8192") // the card's boot area: not a disk
	disk("sda", "8:0", "1953525168", "Elements 25A3", map[string][2]string{
		"sda1": {"8:1", "E:ID_FS_TYPE=exfat\nE:ID_FS_LABEL=My Films!\nE:ID_FS_UUID=1234-5678\n"},
	})
	write(filepath.Join(r.Run, "udev/data/b8:0"), "E:ID_BUS=usb\nE:ID_SERIAL_SHORT=WX12345\n")
	disk("sdb", "8:16", "976773168", "Blank", nil)
	disk("sdc", "8:32", "976773168", "Old", map[string][2]string{"sdc1": {"8:33", "E:ID_FS_TYPE=swap\nE:ID_FS_UUID=sw\n"}})
	disk("loop0", "7:0", "1000", "", nil)
	// An encrypted disk, open: mounted nowhere, yet in use.
	disk("sdd", "8:48", "976773168", "Vault", map[string][2]string{"sdd1": {"8:49", "E:ID_FS_TYPE=crypto_LUKS\nE:ID_FS_UUID=luks\n"}})
	write(filepath.Join(r.Sys, "block/sdd/sdd1/holders/dm-0"), "")
	write(filepath.Join(r.Proc, "self/mountinfo"),
		// The root as the Pi's kernel names it: /dev/root, known by its major:minor.
		"20 1 179:2 / / rw,noatime - ext4 /dev/root rw\n"+
			"21 20 179:1 / /boot/firmware rw - vfat /dev/mmcblk0p1 rw\n"+
			"22 20 0:5 / /proc rw - proc proc rw\n")
	write(filepath.Join(r.Proc, "swaps"), "Filename Type Size Used Priority\n/dev/sdc1 partition 100 0 -2\n")
	return r
}
