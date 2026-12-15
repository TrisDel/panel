#!/bin/sh
# Build an SD-card image for a Raspberry Pi 4 with the panel installed.
#
# (1.110.0; design/appliances.md, decisions 77-79, decided with the
# operator.) Plain Debian for the Pi -- the same way Debian's own Pi images
# are made (raspi.debian.net): linux-image-arm64 and raspi-firmware on a
# FAT partition labelled RASPIFIRM, the root on ext4 labelled RASPIROOT --
# with the panel installed on it. Debian's kernel has Landlock, which the
# Raspberry Pi OS kernel does not, so the panel is confined here as it is
# on a PC.
#
# Write the result with Raspberry Pi Imager ("Use custom") or dd, put the
# card in the Pi, plug a cable in, and power it. At the first boot the card
# grows to fill itself, the machine gets its own SSH keys and name, every
# wired port asks for an address, and the panel starts. The screen shows
# the address; sign in as admin / panel and choose a new password. Then the
# panel asks what the machine is for, as on any fresh install.
#
# # WHAT HAS BEEN RUN, AND WHERE
#
# Written in the development container, which cannot reach Debian's
# mirrors, so the image has not been built there. What the container can
# check, it does: this file parses under dash, and the first-boot script it
# writes is run with stub commands by scripts/pi-image-check.sh. The build
# itself, the boot firmware and the hardware are verified only by building
# it on the operator's machine and booting a Pi -- as debian-image.sh's
# faults were found.
#
# # WHERE TO RUN IT
#
# On Debian, as root, with network. On an amd64 machine it builds the arm64
# system through qemu, which needs qemu-user-static (and binfmt-support on
# releases before trixie; on newer Ubuntu, qemu-user-binfmt, registered with
# the F flag); on a Pi, or any arm64 Debian, it runs natively.
#
#   apt install debootstrap parted dosfstools e2fsprogs xz-utils \
#               debian-archive-keyring qemu-user-static
#
# The script checks all of these first and prints the apt line for what is
# missing.
#
# # USAGE
#
#   sh scripts/pi-image.sh dist/panel-1.110.0-linux-arm64.tar.gz
#
# builds dist/panel-1.110.0-rpi4-trixie.img.xz. SIZE (default 2500M) is the
# image before it grows; XZ=no leaves it uncompressed.
set -eu

RELEASE=${1:-}
SUITE=${SUITE:-trixie}
MIRROR=${MIRROR:-http://deb.debian.org/debian}
SIZE=${SIZE:-2500M}
OUT=${OUT:-dist}
XZ=${XZ:-yes}
ARCH=arm64

if [ "$(id -u)" -ne 0 ]; then
	echo "run it as root: it makes filesystems on a loop device and chroots into them" >&2
	exit 1
fi

if [ -z "$RELEASE" ] || [ ! -f "$RELEASE" ]; then
	# A file that is not there is said so, with the releases that are
	# (1.174.1): the usage alone read as if the command were wrong.
	if [ -n "$RELEASE" ]; then
		echo "no such release file: $RELEASE" >&2
		echo >&2
	fi
	echo "usage: sudo sh $0 dist/panel-<version>-linux-arm64.tar.gz" >&2
	built=$(ls dist/panel-*-linux-arm64.tar.gz 2>/dev/null || true)
	if [ -n "$built" ]; then
		echo >&2
		echo "The arm64 releases built here:" >&2
		for f in $built; do echo "       sudo sh $0 $f" >&2; done
	else
		echo "       build the release first:  make release ARCH=arm64" >&2
	fi
	exit 1
fi

# The release says what it was built for, and the Pi is arm64: an amd64
# release makes a card that boots and whose panel never starts.
RELARCH=$(tar -xzOf "$RELEASE" --wildcards '*/ARCH' 2>/dev/null | tr -d ' \n' || true)
if [ "$RELARCH" != "$ARCH" ]; then
	echo "the release is '${RELARCH:-unknown}'; a Raspberry Pi 4 needs an arm64 release" >&2
	exit 1
fi
# The version, from release.sh's name for the file; only for naming the image.
VERSION=$(basename "$RELEASE" | sed -n 's/^panel-\(.*\)-linux-arm64\.tar\.gz$/\1/p')
[ -n "$VERSION" ] || VERSION=unknown

# EVERYTHING MISSING AT ONCE, and the command that installs it.
HOSTARCH=$(dpkg --print-architecture 2>/dev/null || uname -m)
missing=""
need_cmd() { command -v "$1" >/dev/null 2>&1 || missing="$missing $2"; }
need_cmd debootstrap debootstrap
need_cmd parted parted
need_cmd losetup mount
need_cmd mkfs.vfat dosfstools
need_cmd mkfs.ext4 e2fsprogs
[ "$XZ" = no ] || need_cmd xz xz-utils
KEYRING=""
for k in /usr/share/keyrings/debian-archive-keyring.pgp /usr/share/keyrings/debian-archive-keyring.gpg; do
	[ -f "$k" ] && { KEYRING=$k; break; }
done
[ -n "$KEYRING" ] || missing="$missing debian-archive-keyring"
FOREIGN=no
if [ "$HOSTARCH" != "$ARCH" ] && [ "$HOSTARCH" != aarch64 ]; then
	FOREIGN=yes
	# The kernel runs arm64 programs through qemu only when binfmt says so,
	# and inside a chroot only with the F flag (the interpreter opened when
	# it was registered): trixie's qemu-user-static registers it so; an
	# older dynamic qemu-user-binfmt does not, and the chroot then fails
	# with "No such file or directory" (review, 1.110.0).
	if ! grep -q '^flags:.*F' /proc/sys/fs/binfmt_misc/qemu-aarch64 2>/dev/null; then
		# Newer Ubuntu has no qemu-user-static: its static qemu comes as
		# qemu-user-binfmt, and apt says "no installation candidate" for
		# the old name (1.110.1).
		QEMU=qemu-user-static
		if command -v apt-cache >/dev/null 2>&1 &&
		   ! apt-cache policy qemu-user-static 2>/dev/null | grep -q 'Candidate: [0-9]' &&
		   apt-cache policy qemu-user-binfmt 2>/dev/null | grep -q 'Candidate: [0-9]'; then
			QEMU=qemu-user-binfmt
			echo "qemu-aarch64 must be registered with the F flag; after installing, check:" >&2
			echo "    grep flags /proc/sys/fs/binfmt_misc/qemu-aarch64" >&2
		fi
		missing="$missing $QEMU"
	fi
fi
if [ -n "$missing" ]; then
	echo "missing:$missing" >&2
	echo "    apt install$missing" >&2
	exit 1
fi

mkdir -p "$OUT"
IMG="$OUT/panel-$VERSION-rpi4-$SUITE.img"
WORK=$(mktemp -d /var/tmp/panel-pi.XXXXXX)
ROOT="$WORK/root"
LOOP=""

MOUNTS='dev/pts dev proc sys boot/firmware .'
# On failure: everything let go of, lazily, whatever holds it.
cleanup() {
	for m in $MOUNTS; do
		mountpoint -q "$ROOT/$m" 2>/dev/null && umount -l "$ROOT/$m" 2>/dev/null || true
	done
	[ -n "$LOOP" ] && losetup -d "$LOOP" 2>/dev/null || true
	# Never removed while anything is still mounted under it: with /dev
	# bound in, rm -rf would reach the build machine's own (review, 1.110.0).
	if ! grep -q " $WORK" /proc/self/mounts 2>/dev/null; then
		rm -rf "$WORK"
	else
		echo "left $WORK: something is still mounted under it" >&2
	fi
}
# On success: unmounted in order and for real, or the image is not closed
# and nothing is written from it.
finish() {
	sync
	for m in $MOUNTS; do
		if mountpoint -q "$ROOT/$m" 2>/dev/null; then
			umount "$ROOT/$m" || { echo "could not unmount $ROOT/$m; the image was not written out" >&2; exit 1; }
		fi
	done
	losetup -d "$LOOP"
	LOOP=""
	rm -rf "$WORK"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

echo "==> the card: $SIZE, a FAT boot partition and an ext4 root"
# As Debian's Pi images lay it out: firmware from 4 MiB to 512 MiB, the
# root after it. The Pi's boot ROM reads the first FAT partition of an MBR
# disk; the labels are what fstab and the kernel's command line name, so
# the card works whatever the Pi calls the device it is in.
rm -f "$IMG"
truncate -s "$SIZE" "$IMG"
parted -s "$IMG" mklabel msdos \
	mkpart primary fat32 4MiB 512MiB \
	mkpart primary ext4 512MiB 100%
LOOP=$(losetup --show -fP "$IMG")
# Without udev the partitions' device nodes may not be there yet.
[ -e "${LOOP}p2" ] || { partx -a "$LOOP" 2>/dev/null || true; sleep 1; }
[ -e "${LOOP}p2" ] || { echo "no partitions appeared on $LOOP" >&2; exit 1; }
mkfs.vfat -F 32 -n RASPIFIRM "${LOOP}p1" >/dev/null
mkfs.ext4 -q -L RASPIROOT "${LOOP}p2"
mkdir -p "$ROOT"
mount "${LOOP}p2" "$ROOT"
mkdir -p "$ROOT/boot/firmware"
mount "${LOOP}p1" "$ROOT/boot/firmware"

echo "==> debootstrap $SUITE/$ARCH"
# main and non-free-firmware: raspi-firmware (the Pi's boot files) and the
# Wi-Fi's firmware are in the second. Signatures checked against the
# archive keyring, named rather than inherited.
COMPONENTS=main,non-free-firmware
if [ "$FOREIGN" = yes ]; then
	# Two stages: the first unpacks here, the second runs the target's own
	# dpkg inside it, through qemu.
	debootstrap --arch="$ARCH" --variant=minbase --keyring="$KEYRING" \
		--components="$COMPONENTS" --foreign "$SUITE" "$ROOT" "$MIRROR"
	chroot "$ROOT" /debootstrap/debootstrap --second-stage
else
	debootstrap --arch="$ARCH" --variant=minbase --keyring="$KEYRING" \
		--components="$COMPONENTS" "$SUITE" "$ROOT" "$MIRROR"
fi

cat > "$ROOT/etc/apt/sources.list.d/debian.sources" <<SOURCES
Types: deb
URIs: $MIRROR
Suites: $SUITE $SUITE-updates
Components: main non-free-firmware
Signed-By: $KEYRING

Types: deb
URIs: http://deb.debian.org/debian-security
Suites: $SUITE-security
Components: main non-free-firmware
Signed-By: $KEYRING
SOURCES
rm -f "$ROOT/etc/apt/sources.list"

cat > "$ROOT/etc/fstab" <<'FSTAB'
# The card, by label: the Pi may call it mmcblk0 or, booted from USB, sda.
LABEL=RASPIROOT  /              ext4  rw,noatime  0 1
LABEL=RASPIFIRM  /boot/firmware vfat  rw,noatime  0 2
FSTAB

echo panel > "$ROOT/etc/hostname"
cat > "$ROOT/etc/hosts" <<'HOSTS'
127.0.0.1	localhost
127.0.1.1	panel
::1		localhost ip6-localhost ip6-loopback
HOSTS

# THE WIRED PORT BEFORE ANYTHING ELSE RUNS. The first-boot setup brings every
# port up itself; this is what the Pi's own port does even if that setup
# fails, so there is always a way in over the cable. It is eth0 with
# net.ifnames=0 on the kernel's command line (raspi-firmware's), end0
# without it -- both named, so either way it asks for an address.
mkdir -p "$ROOT/etc/network"
cat > "$ROOT/etc/network/interfaces" <<'IFACES'
# Written by the panel's Pi image; the panel owns this file.
auto lo
iface lo inet loopback

allow-hotplug eth0
iface eth0 inet dhcp

allow-hotplug end0
iface end0 inet dhcp
IFACES

echo "==> packages"
# Each here for a reason:
#   linux-image-arm64   Debian's kernel, which runs the Pi 4 and has Landlock.
#   raspi-firmware      the Pi's boot files; its hooks copy the kernel, the
#                       initrd and the device trees onto the FAT partition
#                       and write config.txt and cmdline.txt.
#   firmware-brcm80211, wireless-regdb
#                       the Pi's own Wi-Fi, so wlan0 exists for later.
#   systemd-timesyncd   the Pi has no clock that survives power-off: without
#                       NTP it starts at the last time it saved, and
#                       certificates, apt and blocklists all care.
#   fdisk               sfdisk, which grows the root at the first boot.
#   dbus                the system bus. The broker starts programs outside
#                       its sandbox with systemd-run --wait --pipe, which
#                       talks to systemd only over it: without it, adding
#                       an SSH login, starting an app or switching
#                       Containers on all failed (1.111.1).
#   the rest            what the PC image carries, for the same reasons
#                       (debian-image.sh): the panel's tools, the DHCP
#                       client, ssh, sudo, and the MAC makers' list.
PKGS="linux-image-arm64 raspi-firmware firmware-brcm80211 wireless-regdb \
systemd-sysv systemd-timesyncd udev kmod initramfs-tools \
dnsmasq unbound dns-root-data nftables wireguard-tools iproute2 ifupdown ca-certificates \
logrotate dhcpcd-base busybox openssh-server iputils-ping openresolv \
ieee-data sudo fdisk e2fsprogs dosfstools dbus"

# Nothing a package installs starts inside the image (policy-rc.d 101); and
# the initramfs does not take the build machine's swap for a resume device,
# which a Pi would then wait for at every boot (review, 1.110.0).
printf '#!/bin/sh\nexit 101\n' > "$ROOT/usr/sbin/policy-rc.d"
chmod 0755 "$ROOT/usr/sbin/policy-rc.d"
mkdir -p "$ROOT/etc/initramfs-tools/conf.d"
echo RESUME=none > "$ROOT/etc/initramfs-tools/conf.d/resume"

mount --bind /dev "$ROOT/dev"
mount --bind /dev/pts "$ROOT/dev/pts"
mount -t proc proc "$ROOT/proc"
mount -t sysfs sys "$ROOT/sys"

# raspi-firmware's hooks write cmdline.txt with the root it finds; in a
# chroot that is the build machine's. Told first, by label.
mkdir -p "$ROOT/etc/default"
cat > "$ROOT/etc/default/raspi-firmware" <<'RASPI'
# The panel's Pi image: the root by label, a console on the screen and on
# the GPIO serial port (ttyS1 on a Pi 4).
ROOTPART=LABEL=RASPIROOT
CONSOLES="ttyS1,115200 tty0"
RASPI

chroot "$ROOT" /bin/sh -eu <<CHROOT
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends -o Dpkg::Options::=--force-confold $PKGS
CHROOT

# The boot files, written again now that everything is in place, and then
# LOOKED FOR: a card without them does not boot, and nothing says why --
# the Pi shows a rainbow and stops.
chroot "$ROOT" /bin/sh -eu <<'CHROOT'
for k in /lib/modules/*; do
	v=$(basename "$k")
	update-initramfs -u -k "$v"
	if [ -x /etc/kernel/postinst.d/z50-raspi-firmware ]; then
		/etc/kernel/postinst.d/z50-raspi-firmware "$v"
	fi
done
CHROOT
for f in config.txt cmdline.txt bcm2711-rpi-4-b.dtb start4.elf fixup4.dat; do
	if [ ! -e "$ROOT/boot/firmware/$f" ]; then
		echo "the Pi's boot partition has no $f: raspi-firmware did not write it, and the card would not boot" >&2
		ls "$ROOT/boot/firmware" >&2
		exit 1
	fi
done
if ! grep -q 'root=LABEL=RASPIROOT' "$ROOT/boot/firmware/cmdline.txt"; then
	echo "cmdline.txt does not name the root by its label:" >&2
	cat "$ROOT/boot/firmware/cmdline.txt" >&2
	exit 1
fi
# What config.txt boots must be there: a missing kernel or initrd is the
# same rainbow (review, 1.110.0).
for f in $(sed -n 's/^\(kernel\|initramfs\)[= ]\([^ ]*\).*/\2/p' "$ROOT/boot/firmware/config.txt"); do
	if [ ! -e "$ROOT/boot/firmware/$f" ]; then
		echo "config.txt boots $f, which is not on the boot partition" >&2
		exit 1
	fi
done
# Said, not assumed: the port is eth0 only with net.ifnames=0; without it
# end0, which the image names too.
grep -q 'net.ifnames=0' "$ROOT/boot/firmware/cmdline.txt" || \
	echo "    note: no net.ifnames=0 on the command line; the Pi's port will be end0"
echo "    boot partition: $(ls "$ROOT/boot/firmware" | wc -l) files; cmdline: $(cat "$ROOT/boot/firmware/cmdline.txt")"

rm -f "$ROOT/usr/sbin/policy-rc.d"

echo "==> making room for the panel"
# As the PC image: dnsmasq in the image and off until Router is switched on;
# /etc/resolv.conf a plain empty file for dhcpcd to fill; networkd and
# resolved never owning what the panel owns.
chroot "$ROOT" /bin/sh -eu <<'CHROOT'
systemctl disable dnsmasq.service 2>/dev/null || true
systemctl mask systemd-resolved.service systemd-networkd.service 2>/dev/null || true
rm -f /etc/resolv.conf
: > /etc/resolv.conf
CHROOT

echo "==> installing the panel INTO THE IMAGE at $ROOT"
echo "    (the output below comes from inside the image, not this machine)"
mkdir -p "$ROOT/tmp/rel"
cp "$RELEASE" "$ROOT/tmp/rel/"
chroot "$ROOT" /bin/sh -eu <<'CHROOT'
cd /tmp/rel
tar -xzf panel-*.tar.gz
cd panel-*/
PANEL_INIT=systemd ./install.sh
mkdir -p /etc/systemd/system/multi-user.target.wants
ln -sf /etc/systemd/system/panel.service \
	/etc/systemd/system/multi-user.target.wants/panel.service
CHROOT
rm -rf "$ROOT/tmp/rel"

echo "==> first boot"
# NOTHING THAT MUST DIFFER BETWEEN CARDS IS MADE HERE. Every card written
# from this image would share it: the SSH host keys (removed; made at the
# first boot), the machine id (emptied; systemd makes one), and the panel's
# own certificate and identity, which the panel makes at its first start.
rm -f "$ROOT"/etc/ssh/ssh_host_*
: > "$ROOT/etc/machine-id"
rm -f "$ROOT/var/lib/dbus/machine-id"

install -d "$ROOT/usr/local/sbin"
cat > "$ROOT/usr/local/sbin/panel-pi-firstboot" <<'FIRSTBOOT'
#!/bin/sh
# The first boot of a card written from the panel's Pi image: grow it,
# name it, give it its keys, make the first account, bring the ports up.
# Once; the last line records that it ran.
set -eu
CONF=/etc/panel/panel.conf
SYSFS=/sys
ROOTDEV=/dev/disk/by-label/RASPIROOT
DONE=/var/lib/panel-pi/firstboot.done

[ -e "$DONE" ] && exit 0

# THE ACCOUNT FIRST, before anything that can take long (as the PC image
# learnt at 1.91.7): admin / panel, the published default. The panel makes
# whoever signs in with it choose another before anything else (1.92.2).
if ! panelctl -f "$CONF" user list 2>/dev/null | grep -q "[a-z]"; then
	printf '%s\n' panel | \
		panelctl -f "$CONF" user add admin -roles admin -display "Administrator" >/dev/null 2>&1 || true
fi

# ITS OWN SSH HOST KEYS: the image carries none, so no two cards share them.
ssh-keygen -A >/dev/null 2>&1 || true

# ITS OWN NAME: panel-<the last four of its first wired port's address>,
# so two Pis on one network are told apart. The first port with a device
# behind it -- eth0 or end0, whatever the kernel called it.
mac=""
for n in "$SYSFS"/class/net/*; do
	[ -e "$n/device" ] || continue
	mac=$(cat "$n/address" 2>/dev/null || true)
	[ -n "$mac" ] && break
done
if [ -n "$mac" ]; then
	name=panel-$(printf '%s' "$mac" | tr -d ':' | tail -c 4)
	printf '%s\n' "$name" > /etc/hostname
	# The kernel's own, directly: no hostname or hostnamectl needed.
	printf '%s' "$name" > /proc/sys/kernel/hostname 2>/dev/null || true
	sed -i "s/^127\.0\.1\.1[[:space:]].*/127.0.1.1	$name/" /etc/hosts
fi

# THE CARD, GROWN TO ITS SIZE. The root partition is the image's 2.5 GB;
# sfdisk moves its end to the end of the card and resize2fs grows the
# filesystem while it is mounted. Tried once: a card already full is left
# as it is.
part=$(readlink -f "$ROOTDEV" 2>/dev/null || true)
pname=${part##*/}
if [ -n "$pname" ] && [ -e "$SYSFS/class/block/$pname/partition" ]; then
	num=$(cat "$SYSFS/class/block/$pname/partition")
	disk=$(basename "$(dirname "$(readlink -f "$SYSFS/class/block/$pname")")")
	echo "panel: growing /dev/$pname to fill /dev/$disk"
	echo ", +" | sfdisk --no-reread --force -N "$num" "/dev/$disk" >/dev/null 2>&1 || true
	partx -u "/dev/$disk" 2>/dev/null || true
	resize2fs "/dev/$pname" >/dev/null 2>&1 || true
else
	echo "panel: the root partition was not found; the card is left at its image size"
fi

# EVERY WIRED PORT A DHCP CLIENT, bounded as on the PC image.
echo "panel: bringing the network ports up -- this can take a minute"
timeout -k 10 150 panelctl -f "$CONF" ifaces up 2>&1 || true

mkdir -p "${DONE%/*}"
: > "$DONE"
echo "panel: first boot done"
FIRSTBOOT
chmod 0755 "$ROOT/usr/local/sbin/panel-pi-firstboot"

cat > "$ROOT/etc/systemd/system/panel-pi-firstboot.service" <<'UNIT'
[Unit]
Description=First boot of the panel's Pi card: grow it, name it, keys, account, ports
ConditionPathExists=!/var/lib/panel-pi/firstboot.done
# Before the panel, which reads the account it makes; before ssh, which
# needs the host keys; before the login prompt, which shows the address;
# before ifupdown's own start, so the port asks for its address under the
# machine's own name, not the image's (review, 1.110.0).
Before=panel.service ssh.service getty@tty1.service serial-getty@ttyS1.service networking.service
After=systemd-udev-trigger.service local-fs.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/panel-pi-firstboot
StandardOutput=journal+console
StandardError=journal+console
TimeoutStartSec=300

[Install]
WantedBy=multi-user.target
UNIT
ln -sf /etc/systemd/system/panel-pi-firstboot.service \
	"$ROOT/etc/systemd/system/multi-user.target.wants/panel-pi-firstboot.service"

# THE SCREEN SAYS WHERE TO GO, and that the account is the browser's
# (1.122.1: read as a console login on the R5S). getty prints /etc/issue above the prompt,
# with the first port's address filled in (\4). Nobody logs in here: root
# is locked, as on an installed PC. The way in is the browser, and SSH for
# the panel's administrators once the Accounts page gives it.
cat > "$ROOT/etc/issue" <<'ISSUE'

  panel on a Raspberry Pi

  open in a browser   https://\4
  and sign in as admin / panel (then choose your own password).

  That account is the panel's, for the browser: there is no login here.
  SSH is for the panel's administrators, given on its Accounts page.

ISSUE

echo "==> tidying"
chroot "$ROOT" /bin/sh -c 'apt-get clean' || true
rm -rf "$ROOT"/var/lib/apt/lists/* "$ROOT"/tmp/* 2>/dev/null || true
finish
trap - EXIT INT TERM

if [ "$XZ" != no ]; then
	echo "==> compressing"
	rm -f "$IMG.xz"
	xz -T0 -6 "$IMG"
	IMG="$IMG.xz"
fi

echo
echo "    $IMG"
echo "    $(wc -c < "$IMG" | tr -d ' ') bytes"
echo
echo "Write it with Raspberry Pi Imager (Choose OS -> Use custom), or:"
echo "    xzcat $IMG | dd of=/dev/sdX bs=4M status=progress conv=fsync"
echo
echo "Then put the card in the Pi, plug its port into your network and power"
echo "it. The first boot grows the card, names the machine panel-XXXX, and"
echo "brings every port up by DHCP; the screen shows the address. Open it in"
echo "a browser and sign in as admin / panel -- a published default, which"
echo "the panel makes you change at once."
