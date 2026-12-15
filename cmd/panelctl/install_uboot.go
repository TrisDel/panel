package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"panel/internal/install"
)

/* The third way a machine starts (1.122.0; design/appliances.md, decisions
 * 132-136, the operator's answers): U-Boot and extlinux, for the NanoPi
 * R5S. Its card (scripts/r5s-image.sh) runs the panel as the Pi's does;
 * `panelctl install` then copies that running system onto the eMMC, as it
 * copies a live image onto a PC's disk.
 *
 * The board's boot ROM reads U-Boot from 32 KiB into the eMMC or the card;
 * U-Boot reads /boot/extlinux/extlinux.conf from the first partition it
 * finds one on, the card before the eMMC. So the disk is: a GPT, U-Boot
 * from 32 KiB, and one ext4 root partition from 16 MiB, flagged bootable.
 * The U-Boot written is the one the card carries, in ubootDir with its
 * sha256 -- built from pinned sources by scripts/r5s-uboot.sh -- and only
 * onto the board it was built for. */

// The R5S card's U-Boot and what it is for (scripts/r5s-image.sh writes them).
var (
	ubootDir     = "/usr/lib/panel-uboot"
	dtCompatible = "/proc/device-tree/compatible"
)

const (
	ubootOffset   = 32 << 10 // where the boot ROM looks: sector 64
	ubootRootFrom = 16 << 20 // the root partition's start; U-Boot ends before it
)

type bootStyle int

const (
	styleBIOS bootStyle = iota
	styleUEFI
	styleUBoot
)

// ubootBoard is a card's U-Boot, checked.
type ubootBoard struct {
	Board      string // "NanoPi R5S", for people
	Compatible string // "friendlyarm,nanopi-r5s", the device tree's
	Bin        []byte
}

/* readUBoot is the U-Boot in dir, or nil when there is none (a PC). An
 * error when there is one and it must not be written: not this board's,
 * not what was built (its sha256), or too big for the room before the
 * root partition. Said before anything is written, not part way. */
func readUBoot(dir, compatPath string) (*ubootBoard, error) {
	bin, err := os.ReadFile(filepath.Join(dir, "u-boot-rockchip.bin"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading this card's U-Boot: %w", err)
	}
	u := &ubootBoard{
		Board:      readLine(filepath.Join(dir, "board")),
		Compatible: readLine(filepath.Join(dir, "compatible")),
		Bin:        bin,
	}
	if u.Board == "" || u.Compatible == "" {
		return nil, fmt.Errorf("this card's U-Boot does not say which board it is for (%s/board, %s/compatible)", dir, dir)
	}
	// The board this is, from its device tree: a NUL-separated list.
	dt, _ := os.ReadFile(compatPath)
	if !hasCompatible(dt, u.Compatible) {
		this := strings.Join(strings.FieldsFunc(string(dt), func(r rune) bool { return r == 0 }), ", ")
		if this == "" {
			this = "a machine without a device tree"
		}
		return nil, fmt.Errorf("this card's U-Boot is for the %s (%s), and this is %s. Nothing has been changed",
			u.Board, u.Compatible, this)
	}
	want := strings.Fields(readLine(filepath.Join(dir, "u-boot-rockchip.bin.sha256")))
	sum := sha256.Sum256(bin)
	if len(want) == 0 || !strings.EqualFold(want[0], hex.EncodeToString(sum[:])) {
		return nil, fmt.Errorf("this card's U-Boot is not the one that was built for it (its sha256 differs). Nothing has been changed")
	}
	if len(bin) == 0 || ubootOffset+len(bin) > ubootRootFrom {
		return nil, fmt.Errorf("this card's U-Boot is %d bytes, which does not fit between 32 KiB and 16 MiB", len(bin))
	}
	return u, nil
}

func hasCompatible(dt []byte, want string) bool {
	for _, c := range bytes.Split(dt, []byte{0}) {
		if string(bytes.TrimSpace(c)) == want {
			return true
		}
	}
	return false
}

func readLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

/* detectStyle is how this machine starts, which decides the layout. UEFI
 * when the kernel came up through it; U-Boot when the running system
 * carries one for this board; BIOS otherwise. */
func detectStyle() (bootStyle, *ubootBoard, error) {
	if _, err := os.Stat("/sys/firmware/efi"); err == nil {
		return styleUEFI, nil, nil
	}
	u, err := readUBoot(ubootDir, dtCompatible)
	if err != nil {
		return styleBIOS, nil, err
	}
	if u != nil {
		return styleUBoot, u, nil
	}
	return styleBIOS, nil, nil
}

func styleName(s bootStyle, u *ubootBoard) string {
	switch s {
	case styleUEFI:
		return "GPT, UEFI"
	case styleUBoot:
		return "GPT, U-Boot for the " + u.Board
	}
	return "GPT, BIOS"
}

// rootPart is where the root goes: after the EFI or BIOS partition, or first.
func rootPart(disk string, s bootStyle) string {
	if s == styleUBoot {
		return install.PartName(disk, 1)
	}
	return install.PartName(disk, 2)
}

/* ubootTarget says why a disk cannot hold a U-Boot board's system, or ""
 * (1.122.1). The RK3568's boot ROM reads its first loader from the eMMC
 * or a card -- an MMC device -- and never from NVMe or USB: the operator
 * installed onto the R5S's NVMe at 1.122.0, which was accepted, written,
 * and could not have started. Decided with him: the system goes on the
 * eMMC; an NVMe disk is for data. */
func ubootTarget(name string, u *ubootBoard) string {
	if strings.HasPrefix(strings.TrimPrefix(name, "/dev/"), "mmcblk") {
		return ""
	}
	return fmt.Sprintf("the %s starts only from its eMMC or a card, so /dev/%s cannot hold its system. "+
		"Install onto the eMMC; /dev/%s can be the NAS's, for data. Nothing has been changed",
		u.Board, strings.TrimPrefix(name, "/dev/"), strings.TrimPrefix(name, "/dev/"))
}

var extlinuxRootRE = regexp.MustCompile(`\broot=\S+`)

/* pointExtlinux makes the copied boot menu start the new root. The copy's
 * names the card's root by UUID, and the new root has its own; the
 * kernel's hook (panel-extlinux) reads fstab, already the disk's, at the
 * next kernel update. Every entry is changed, and none found is an error:
 * a menu that starts the card's root would boot the card's system while
 * it is in, and nothing once it is out. */
func pointExtlinux(path, rootUUID string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the copied system has no boot menu (%s): %w", path, err)
	}
	if !extlinuxRootRE.Match(b) {
		return fmt.Errorf("the boot menu %s names no root=", path)
	}
	fixed := extlinuxRootRE.ReplaceAll(b, []byte("root=UUID="+rootUUID))
	fmt.Printf("    pointing the boot menu at the new root (UUID=%s)\n", rootUUID)
	return os.WriteFile(path, fixed, 0o644)
}

/* writeUBoot puts U-Boot at 32 KiB into the disk and reads it back. After
 * the partition table (which ends at 17 KiB) and before the root (16 MiB):
 * neither is touched. dev is a file so a test can use one. */
func writeUBoot(dev string, bin []byte) error {
	fmt.Printf("    writing U-Boot (%d KiB) at 32 KiB\n", len(bin)>>10)
	f, err := os.OpenFile(dev, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("opening %s for U-Boot: %w", dev, err)
	}
	defer f.Close()
	if _, err := f.WriteAt(bin, ubootOffset); err != nil {
		return fmt.Errorf("writing U-Boot: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("writing U-Boot out: %w", err)
	}
	back := make([]byte, len(bin))
	if _, err := f.ReadAt(back, ubootOffset); err != nil {
		return fmt.Errorf("reading U-Boot back: %w", err)
	}
	if !bytes.Equal(back, bin) {
		return fmt.Errorf("U-Boot read back differs from what was written")
	}
	return nil
}
