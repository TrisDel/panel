package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"panel/internal/install"
	"panel/internal/store"
)

/* Writing the machine onto a disk.
 *
 * # THE ORDER MATTERS AND IS NOT ARBITRARY
 *
 * Partition, format, mount, copy, describe, bootloader, unmount. Each step
 * is reported as it happens, because this takes minutes and a silent
 * installer is indistinguishable from a hung one -- and the one thing
 * somebody must not do here is reach for the power switch.
 *
 * Every command is run through `run`, which prints what it is about to do
 * and returns the tool's own output on failure. An installer that says
 * "failed" without saying what failed leaves a half-written disk and no
 * way to reason about it.
 *
 * # WHAT IS NOT DONE
 *
 * No swap, no LVM, no encryption, no separate /home. A router appliance
 * that boots is the goal; every additional structure is another thing to
 * get wrong unattended, and none of them are needed to route packets.
 */

const targetMnt = "/run/panel-install-target"

func run(what string, name string, args ...string) error {
	fmt.Printf("    %s\n", what)
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s failed: %w\n      %s %s\n      %s",
			what, err, name, strings.Join(args, " "),
			strings.TrimSpace(string(out)))
	}
	return nil
}

// needTools refuses before touching the disk rather than part way through.
//
// A missing mkfs.vfat discovered after the partition table has been written
// leaves a disk that is neither what it was nor what it should be.
func needTools(s bootStyle) error {
	need := []string{"sgdisk", "mkfs.ext4", "partprobe", "blkid"}
	switch s {
	case styleUEFI:
		need = append(need, "grub-install", "grub-mkconfig", "mkfs.vfat")
	case styleBIOS:
		need = append(need, "grub-install", "grub-mkconfig")
	}
	var missing []string
	for _, t := range need {
		if _, err := exec.LookPath(t); err != nil {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("this image is missing %s, so the install would fail "+
			"part way through. Nothing has been changed",
			strings.Join(missing, ", "))
	}
	return nil
}

/* writeInstall writes the disk. live: this is a live image, whose
 * live-only parts are removed from the copy; a system running from a
 * card (the R5S) has none, and its screen's /etc/issue stays. */
func writeInstall(d install.Disk, s bootStyle, ub *ubootBoard, live bool, dbPath string) error {
	if err := needTools(s); err != nil {
		return err
	}
	uefi := s == styleUEFI

	esp := install.PartName(d.Name, 1)
	root := rootPart(d.Name, s)

	fmt.Println()
	fmt.Println("  writing -- do not switch the machine off")
	fmt.Println()

	if err := partitionAndFormat(d, s); err != nil {
		return err
	}
	if err := mountTarget(root, esp, uefi); err != nil {
		return err
	}
	defer func() {
		_ = exec.Command("sh", "-c", "umount -R "+targetMnt+" 2>/dev/null").Run()
	}()

	if err := copySystem("/"); err != nil {
		return err
	}
	if err := describeFilesystems(root, esp, uefi); err != nil {
		return err
	}
	if live {
		if err := makeItNotALiveImage(); err != nil {
			return err
		}
	}
	/* The published passwords do not survive onto the disk (1.92.2).
	 * A failure here stops the install: a machine that boots with
	 * `panel` for root over ssh is the thing being prevented, and "it
	 * installed, mostly" would hide exactly that. */
	livePass, _ := os.ReadFile("/run/panel-root-pw")
	if err := dropPublishedPasswords(targetMnt, dbPath, string(livePass)); err != nil {
		return fmt.Errorf("the live image's passwords could not be removed: %w", err)
	}
	if s == styleUBoot {
		return installUBoot(d, root, ub)
	}
	return installBootloader(d, uefi)
}

/* installUBoot: the boot menu pointed at the new root, then U-Boot
 * written -- last, so a disk whose menu could not be written has no
 * U-Boot to start a menu that is wrong. */
func installUBoot(d install.Disk, root string, ub *ubootBoard) error {
	uuid, err := uuidOf(root)
	if err != nil {
		return err
	}
	if err := pointExtlinux(targetMnt+"/boot/extlinux/extlinux.conf", uuid); err != nil {
		return err
	}
	return writeUBoot(d.Path(), ub.Bin)
}

/* partitionAndFormat lays the disk out. Separated from writeInstall so it
 * can be run against a loop device in a test rather than only inside a
 * virtual machine.
 */
func partitionAndFormat(d install.Disk, s bootStyle) error {
	uefi := s == styleUEFI
	esp := install.PartName(d.Name, 1)
	root := rootPart(d.Name, s)

	/* Everything the kernel might still hold open on this disk, released
	 * first. A mounted partition makes sgdisk's re-read fail and leaves
	 * the old table in the kernel while the disk has a new one, which is
	 * how a format lands on the wrong device. */
	_ = exec.Command("sh", "-c",
		fmt.Sprintf("umount -R %s 2>/dev/null; for p in %s*; do umount $p 2>/dev/null; done",
			targetMnt, d.Path())).Run()

	if err := run("clearing the partition table", "sgdisk", "--zap-all", d.Path()); err != nil {
		return err
	}
	/* The layout of the way this live image started (decision 126): an
	 * EFI partition for UEFI, a BIOS boot partition for grub's core image
	 * otherwise. (Until 1.121.0 this said an ESP was made on BIOS
	 * machines too; it never was.) A machine started the other way than
	 * it was installed does not find it: start the live image the way the
	 * machine will boot. */
	switch s {
	case styleUBoot:
		/* One root partition from 16 MiB (sector 32768): U-Boot lives
		 * before it, from 32 KiB. Bootable (the legacy-BIOS attribute,
		 * bit 2), which is what U-Boot's extlinux scan looks for. */
		if err := run("making a root partition after the room for U-Boot", "sgdisk",
			"-n", "1:32768:0", "-t", "1:8300", "-c", "1:panel", "-A", "1:set:2",
			d.Path()); err != nil {
			return err
		}
	case styleUEFI:
		if err := run("making an EFI partition and a root partition", "sgdisk",
			"-n", "1:0:+512M", "-t", "1:ef00", "-c", "1:EFI",
			"-n", "2:0:0", "-t", "2:8300", "-c", "2:panel",
			d.Path()); err != nil {
			return err
		}
	default:
		if err := run("making a BIOS boot partition and a root partition", "sgdisk",
			"-n", "1:0:+2M", "-t", "1:ef02", "-c", "1:bios",
			"-n", "2:0:0", "-t", "2:8300", "-c", "2:panel",
			d.Path()); err != nil {
			return err
		}
	}
	if err := run("telling the kernel about the new table", "partprobe", d.Path()); err != nil {
		return err
	}
	// udev needs a moment to create the device nodes; formatting a node
	// that does not exist yet fails in a way that reads as a bad disk.
	_ = exec.Command("udevadm", "settle").Run()

	if uefi {
		if err := run("formatting the EFI partition", "mkfs.vfat", "-F", "32", esp); err != nil {
			return err
		}
	}
	if err := run("formatting the root partition", "mkfs.ext4", "-q", "-F", "-L", "panel", root); err != nil {
		return err
	}

	return nil
}

// mountTarget puts the new root, and its ESP, where the copy expects them.
func mountTarget(root, esp string, uefi bool) error {
	if err := os.MkdirAll(targetMnt, 0o755); err != nil {
		return err
	}
	if err := run("mounting the new root", "mount", root, targetMnt); err != nil {
		return err
	}
	if uefi {
		if err := os.MkdirAll(targetMnt+"/boot/efi", 0o755); err != nil {
			return err
		}
		if err := run("mounting the EFI partition", "mount", esp, targetMnt+"/boot/efi"); err != nil {
			return err
		}
	}
	return nil
}

/* copySystem copies the running system onto the new root.
 *
 * `src` is "/" in earnest. It is a parameter so the partition-and-copy
 * mechanics can be exercised against a small tree on a loop device rather
 * than only inside a virtual machine copying two gigabytes, which is the
 * difference between a test that runs and one that gets abandoned.
 *
 * The live system is a squashfs with a writable overlay, and `/` is the
 * merged view of both -- so copying `/` copies exactly what is running,
 * including anything changed since boot. That is the behaviour wanted: the
 * machine somebody has just been looking at is the machine they get.
 *
 * The excludes are the kernel's own filesystems and the live plumbing.
 * `--one-file-system` is the belt to that braces: without it a bind mount
 * or the target itself would be copied into the target, which fills the
 * disk and is a classic way to make an installer appear to hang.
 */
func copySystem(src string) error {
	/* A TRAILING SLASH, always.
	 *
	 * rsync copies the CONTENTS of a source that ends in "/" and the
	 * DIRECTORY ITSELF when it does not -- so `rsync /src /target/` makes
	 * `/target/src/...`. In earnest src is "/", which has one, so this
	 * never showed; the first test to pass a plain path got an empty
	 * target and an fstab written into a directory that was not there.
	 *
	 * Normalised here rather than left to every caller to remember, which
	 * is the kind of thing a caller remembers until it does not.
	 */
	if !strings.HasSuffix(src, "/") {
		src += "/"
	}
	fmt.Println("    copying the system -- this is the slow part, several minutes")
	args := []string{"-aHAXx", "--numeric-ids", "--info=progress2",
		"--exclude=/proc/*", "--exclude=/sys/*", "--exclude=/dev/*",
		"--exclude=/run/*", "--exclude=/tmp/*", "--exclude=/mnt/*",
		"--exclude=/media/*", "--exclude=/lost+found",
		"--exclude=/lib/live/mount", "--exclude=/run/live",
		src, targetMnt + "/",
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		// cp -a is in coreutils and always there. -x keeps it on one
		// filesystem, which is what --one-file-system does for rsync.
		return run("copying with cp", "sh", "-c",
			"cd "+src+" && tar --one-file-system -cf - "+
				"--exclude=./proc/* --exclude=./sys/* --exclude=./dev/* "+
				"--exclude=./run/* --exclude=./tmp/* --exclude=./mnt/* "+
				". | tar -xf - -C "+targetMnt)
	}
	cmd := exec.Command("rsync", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("copying the system failed: %w", err)
	}
	for _, d := range []string{"/proc", "/sys", "/dev", "/run", "/tmp", "/mnt"} {
		_ = os.MkdirAll(targetMnt+d, 0o755)
	}
	_ = os.Chmod(targetMnt+"/tmp", 0o1777)
	return nil
}

/* describeFilesystems writes fstab, by UUID.
 *
 * Not by device name: /dev/sda is whatever the kernel enumerated first this
 * boot, and adding a second disk renames it. A router that stops booting
 * because somebody plugged in a USB drive is a router nobody trusts.
 */
func describeFilesystems(root, esp string, uefi bool) error {
	rootUUID, err := uuidOf(root)
	if err != nil {
		return err
	}
	body := "# Written by panelctl install.\n" +
		"# By UUID: device names depend on enumeration order and change when\n" +
		"# a disk is added.\n" +
		fmt.Sprintf("UUID=%s  /  ext4  errors=remount-ro  0  1\n", rootUUID)
	if uefi {
		espUUID, err := uuidOf(esp)
		if err != nil {
			return err
		}
		// nofail: a missing ESP should not stop the machine booting. It
		// can be repaired from a running system; it cannot be repaired
		// from a boot that stopped at an fsck prompt.
		body += fmt.Sprintf("UUID=%s  /boot/efi  vfat  umask=0077,nofail  0  1\n", espUUID)
	}
	fmt.Println("    writing /etc/fstab")
	return os.WriteFile(targetMnt+"/etc/fstab", []byte(body), 0o644)
}

func uuidOf(dev string) (string, error) {
	out, err := exec.Command("blkid", "-s", "UUID", "-o", "value", dev).Output()
	if err != nil {
		return "", fmt.Errorf("reading the UUID of %s: %w", dev, err)
	}
	u := strings.TrimSpace(string(out))
	if u == "" {
		return "", fmt.Errorf("%s has no UUID, so fstab cannot name it", dev)
	}
	return u, nil
}

/* makeItNotALiveImage removes the parts that only make sense in RAM.
 *
 * The live console, its autologin and the credentials service exist so
 * somebody can look at a machine that writes nothing. On an installed
 * appliance they are wrong in a way that matters: a console anybody can
 * walk up to and a published root password on a box with a real uplink.
 *
 * The PANEL ITSELF and its configuration stay -- including the accounts
 * created while trying it out, which is the point of installing the
 * machine you were just looking at.
 */
func makeItNotALiveImage() error {
	fmt.Println("    removing the live-only parts")
	for _, p := range []string{
		"/etc/systemd/system/getty@tty1.service.d/panel-console.conf",
		"/etc/systemd/system/serial-getty@ttyS0.service.d/panel-console.conf",
		"/etc/systemd/system/panel-live-credentials.service",
		"/etc/systemd/system/getty.target.wants/panel-live-credentials.service",
		"/etc/systemd/system/panel-live-setup.service",
		"/etc/systemd/system/multi-user.target.wants/panel-live-setup.service",
		"/usr/local/sbin/panel-console",
		"/usr/local/sbin/panel-live-credentials",
		"/usr/local/sbin/panel-live-setup",
		"/etc/ssh/sshd_config.d/panel-live.conf",
		"/etc/issue",
	} {
		_ = os.RemoveAll(targetMnt + p)
	}
	// live-boot in an installed system tries to find a squashfs that is
	// not there and delays the boot while it looks.
	_ = exec.Command("chroot", targetMnt, "sh", "-c",
		"DEBIAN_FRONTEND=noninteractive apt-get -y purge live-boot live-boot-initramfs-tools >/dev/null 2>&1 || true").Run()
	return nil
}

/* installBootloader puts grub on the disk and points it at the new root.
 *
 * Run inside a chroot with /proc, /sys and /dev bound, because grub reads
 * all three: it finds the root device through /proc/mounts and the
 * firmware type through /sys.
 */
func installBootloader(d install.Disk, uefi bool) error {
	for _, m := range []struct{ what, where string }{
		{"/dev", "/dev"}, {"/proc", "/proc"}, {"/sys", "/sys"},
	} {
		if err := run("binding "+m.what, "mount", "--bind", m.what, targetMnt+m.where); err != nil {
			return err
		}
	}
	if uefi {
		_ = exec.Command("mount", "--bind", "/sys/firmware/efi/efivars",
			targetMnt+"/sys/firmware/efi/efivars").Run()
		/* --removable writes the fallback path EFI/BOOT/BOOTX64.EFI as
		 * well as an NVRAM entry. Firmware that forgets its boot entries
		 * -- which small x86 boxes do, on a flat CMOS battery -- still
		 * finds this. It costs nothing and it is the difference between a
		 * machine that boots and one that shows a firmware menu. */
		if err := run("installing the bootloader (UEFI)", "chroot", targetMnt,
			"grub-install", "--target=x86_64-efi", "--efi-directory=/boot/efi",
			"--bootloader-id=panel", "--removable", "--recheck"); err != nil {
			return err
		}
	} else {
		if err := run("installing the bootloader (BIOS)", "chroot", targetMnt,
			"grub-install", "--target=i386-pc", "--recheck", d.Path()); err != nil {
			return err
		}
	}
	if err := run("writing the boot menu", "chroot", targetMnt,
		"sh", "-c", "grub-mkconfig -o /boot/grub/grub.cfg >/dev/null 2>&1"); err != nil {
		return err
	}
	return nil
}

/* dropPublishedPasswords removes the live image's published credentials
 * from an installed tree (1.92.2). The operator's choice, over asking at
 * install: installing asks nothing (design/appliances.md), and the
 * appliance is set up over the network, not at a monitor.
 *
 *   root      locked. Its password was `panel`, set by panel-live-setup
 *             and copied onto the disk with everything else. Locking
 *             leaves key-based ssh as it would be on a stock Debian.
 *   ssh       the image rewrote sshd_config's PermitRootLogin to `yes`;
 *             that line goes back to Debian's default, commented out.
 *             (The image's own drop-in file is removed with the other
 *             live-only parts.)
 *   panel     every account whose password is the published one, or the
 *             one this live image actually used, must choose a new one at
 *             its next sign-in. panel-api also checks for the published
 *             one at every start, which is what reaches machines
 *             installed before this.
 *
 * root is the directory the installed system is mounted at, so a test can
 * point it at a tree of its own.
 */
func dropPublishedPasswords(root, dbPath, livePass string) error {
	// root's password: `usermod -L` in the installed system, which is the
	// shadow file of the disk rather than of the live image.
	if out, err := exec.Command("chroot", root, "usermod", "-L", "root").CombinedOutput(); err != nil {
		return fmt.Errorf("locking root: %v: %s", err, strings.TrimSpace(string(out)))
	}
	fmt.Println("    root's password is locked; ssh as root needs a key, as on stock Debian")

	if err := restoreSSHRootDefault(filepath.Join(root, "etc/ssh/sshd_config")); err != nil {
		return err
	}

	db := filepath.Join(root, dbPath)
	if _, err := os.Stat(db); err != nil {
		// No database: no accounts to flag. A live image always has one;
		// saying so costs nothing if one ever does not.
		fmt.Println("    no panel database was copied, so there are no accounts to check")
		return nil
	}
	st, err := store.Open(db)
	if err != nil {
		return fmt.Errorf("opening the installed panel database: %w", err)
	}
	defer st.Close()
	names, err := st.FlagPasswords(context.Background(),
		[]string{store.PublishedPassword, strings.TrimSpace(livePass)})
	if err != nil {
		return err
	}
	for _, n := range names {
		fmt.Printf("    panel account %q must choose a new password at its first sign-in\n", n)
	}
	return nil
}

// sshRootYes is the line the live image writes (scripts/debian-image.sh).
var sshRootYes = regexp.MustCompile(`(?m)^[ \t]*PermitRootLogin[ \t]+yes[ \t]*$`)

// restoreSSHRootDefault puts Debian's commented default back in place of
// the image's `PermitRootLogin yes`. A file without that line is left
// exactly as it is.
func restoreSSHRootDefault(path string) error {
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !sshRootYes.Match(body) {
		return nil
	}
	fixed := sshRootYes.ReplaceAll(body, []byte("#PermitRootLogin prohibit-password"))
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, fixed, info.Mode().Perm()); err != nil {
		return err
	}
	fmt.Println("    ssh: PermitRootLogin is back to Debian's default")
	return nil
}
