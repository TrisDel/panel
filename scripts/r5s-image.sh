#!/bin/sh
# Build an SD-card image for a FriendlyElec NanoPi R5S with the panel
# installed (1.122.0).
#
# (design/appliances.md, decisions 132-136, decided with the operator.)
# Plain Debian, as the Pi's card is -- linux-image-arm64, whose device
# trees include the R5S's, and which has Landlock -- started by U-Boot
# built from pinned sources (scripts/r5s-uboot.sh) through an extlinux.conf
# menu. The layout, as inindev/debian-image lays its R5S images out: a GPT,
# U-Boot from 32 KiB, one ext4 root from 16 MiB.
#
# Write it to a card, put the card in the R5S, a cable in the port marked
# WAN, and power it. At the first boot the card grows to fill itself, the
# ports get their names and their own MAC addresses, the machine its SSH
# keys and name, and every port asks for an address; sign in as admin /
# panel and choose a new password. Then `panelctl install /dev/mmcblkN`
# (the eMMC; it lists the disks) copies that system onto the eMMC.
#
# # WHAT HAS BEEN RUN, AND WHERE
#
# Written in the development container, which cannot reach Debian's
# mirrors and has no aarch64 compiler, so neither the image nor U-Boot has
# been built there. What the container can check, it does
# (scripts/r5s-image-check.sh): this file parses under dash, and the
# first-boot script and the boot-menu writer it puts in the image are run
# with stub commands against a scratch tree. The install onto the eMMC's
# layout is run against a loop device (PANEL_DISK_TEST). The build, the
# boot and the hardware are verified on the operator's machine and board.
#
# # WHERE TO RUN IT
#
# On Debian, as root, with network: as pi-image.sh (amd64 through qemu, or
# natively on arm64), and with what r5s-uboot.sh needs to build U-Boot.
# The script checks all of it first and prints the apt line for what is
# missing.
#
# # USAGE
#
#   sh scripts/r5s-image.sh dist/panel-1.122.0-linux-arm64.tar.gz
#
# builds dist/panel-1.122.0-nanopi-r5s-trixie.img.xz, building U-Boot first
# unless UBOOT=dist/u-boot-nanopi-r5s-v2026.07.bin (with its .sha256 beside
# it) is given. SIZE (default 2500M) is the image before it grows; XZ=no
# leaves it uncompressed.
set -eu

RELEASE=${1:-}
SUITE=${SUITE:-trixie}
MIRROR=${MIRROR:-http://deb.debian.org/debian}
SIZE=${SIZE:-2500M}
OUT=${OUT:-dist}
XZ=${XZ:-yes}
UBOOT=${UBOOT:-}
ARCH=arm64
BOARD="NanoPi R5S"
COMPATIBLE=friendlyarm,nanopi-r5s
DTB=rockchip/rk3568-nanopi-r5s.dtb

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

RELARCH=$(tar -xzOf "$RELEASE" --wildcards '*/ARCH' 2>/dev/null | tr -d ' \n' || true)
if [ "$RELARCH" != "$ARCH" ]; then
	echo "the release is '${RELARCH:-unknown}'; the $BOARD needs an arm64 release" >&2
	exit 1
fi
VERSION=$(basename "$RELEASE" | sed -n 's/^panel-\(.*\)-linux-arm64\.tar\.gz$/\1/p')
[ -n "$VERSION" ] || VERSION=unknown

# EVERYTHING MISSING AT ONCE, and the command that installs it.
HOSTARCH=$(dpkg --print-architecture 2>/dev/null || uname -m)
missing=""
need_cmd() { command -v "$1" >/dev/null 2>&1 || missing="$missing $2"; }
need_cmd debootstrap debootstrap
need_cmd parted parted
need_cmd losetup mount
need_cmd mkfs.ext4 e2fsprogs
need_cmd blkid util-linux
[ "$XZ" = no ] || need_cmd xz xz-utils
KEYRING=""
for k in /usr/share/keyrings/debian-archive-keyring.pgp /usr/share/keyrings/debian-archive-keyring.gpg; do
	[ -f "$k" ] && { KEYRING=$k; break; }
done
[ -n "$KEYRING" ] || missing="$missing debian-archive-keyring"
FOREIGN=no
if [ "$HOSTARCH" != "$ARCH" ] && [ "$HOSTARCH" != aarch64 ]; then
	FOREIGN=yes
	# As pi-image.sh: qemu registered with the F flag, or the chroot fails.
	if ! grep -q '^flags:.*F' /proc/sys/fs/binfmt_misc/qemu-aarch64 2>/dev/null; then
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

# U-BOOT: given, or built now from the pinned sources. Checked against its
# sha256 either way; panelctl install checks it again before writing it.
if [ -z "$UBOOT" ]; then
	echo "==> U-Boot, from pinned sources (scripts/r5s-uboot.sh)"
	OUT="$OUT" sh "$(dirname "$0")/r5s-uboot.sh"
	UBOOT=$(ls -t "$OUT"/u-boot-nanopi-r5s-*.bin | head -1)
fi
[ -f "$UBOOT" ] && [ -f "$UBOOT.sha256" ] || {
	echo "U-Boot: $UBOOT and $UBOOT.sha256 are both needed" >&2
	exit 1
}
if [ "$(sha256sum "$UBOOT" | cut -c1-64)" != "$(cut -c1-64 "$UBOOT.sha256")" ]; then
	echo "$UBOOT is not the file its .sha256 names" >&2
	exit 1
fi

mkdir -p "$OUT"
IMG="$OUT/panel-$VERSION-nanopi-r5s-$SUITE.img"
WORK=$(mktemp -d /var/tmp/panel-r5s.XXXXXX)
ROOT="$WORK/root"
LOOP=""

MOUNTS='dev/pts dev proc sys .'
cleanup() {
	for m in $MOUNTS; do
		mountpoint -q "$ROOT/$m" 2>/dev/null && umount -l "$ROOT/$m" 2>/dev/null || true
	done
	[ -n "$LOOP" ] && losetup -d "$LOOP" 2>/dev/null || true
	# Never removed while anything is still mounted under it (as pi-image.sh).
	if ! grep -q " $WORK" /proc/self/mounts 2>/dev/null; then
		rm -rf "$WORK"
	else
		echo "left $WORK: something is still mounted under it" >&2
	fi
}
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

echo "==> the card: $SIZE, U-Boot at 32 KiB and an ext4 root from 16 MiB"
# A GPT, one root partition from 16 MiB flagged bootable (legacy_boot: what
# U-Boot's extlinux scan looks for), U-Boot in the room before it. The
# root's label is the card's, PANELROOT; an install onto the eMMC labels
# its own "panel", so the two are never confused.
rm -f "$IMG"
truncate -s "$SIZE" "$IMG"
parted -s "$IMG" mklabel gpt \
	mkpart panel ext4 16MiB 100% \
	set 1 legacy_boot on
dd if="$UBOOT" of="$IMG" bs=32k seek=1 conv=notrunc status=none
LOOP=$(losetup --show -fP "$IMG")
[ -e "${LOOP}p1" ] || { partx -a "$LOOP" 2>/dev/null || true; sleep 1; }
[ -e "${LOOP}p1" ] || { echo "no partition appeared on $LOOP" >&2; exit 1; }
mkfs.ext4 -q -L PANELROOT "${LOOP}p1"
ROOTUUID=$(blkid -s UUID -o value "${LOOP}p1")
mkdir -p "$ROOT"
mount "${LOOP}p1" "$ROOT"

echo "==> debootstrap $SUITE/$ARCH"
# main and non-free-firmware: the 2.5 GbE ports' firmware (firmware-realtek)
# is in the second.
COMPONENTS=main,non-free-firmware
if [ "$FOREIGN" = yes ]; then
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

# By UUID: the boot menu's root= is read from here (panel-extlinux), and
# panelctl install writes the eMMC's own.
cat > "$ROOT/etc/fstab" <<FSTAB
# The card's root. panel-extlinux names this root in the boot menu.
UUID=$ROOTUUID  /  ext4  rw,noatime,errors=remount-ro  0 1
FSTAB

echo panel > "$ROOT/etc/hostname"
cat > "$ROOT/etc/hosts" <<'HOSTS'
127.0.0.1	localhost
127.0.1.1	panel
::1		localhost ip6-localhost ip6-loopback
HOSTS

# THE PORTS BY WHERE THEY ARE, as printed on the case (decision 135): wan0
# is the SoC's own 1 GbE port, marked WAN; lan1 and lan2 the two 2.5 GbE
# ports on PCIe. Named by udev from their place on the board, so the names
# hold whatever order the drivers come up in. The first boot adds each
# port's own MAC address in a file that sorts before these (decision 136).
mkdir -p "$ROOT/etc/systemd/network"
link() {
	cat > "$ROOT/etc/systemd/network/20-panel-$1.link" <<LINK
# The panel's R5S card: the port marked $2 on the case.
[Match]
Path=$3
[Link]
Name=$1
LINK
}
link wan0 WAN platform-fe2a0000.ethernet
link lan1 LAN1 platform-3c0000000.pcie-pci-0000:01:00.0
link lan2 LAN2 platform-3c0400000.pcie-pci-0001:01:00.0

mkdir -p "$ROOT/etc/network"
cat > "$ROOT/etc/network/interfaces" <<'IFACES'
# Written by the panel's R5S image; the panel owns this file.
auto lo
iface lo inet loopback

allow-hotplug wan0
iface wan0 inet dhcp

allow-hotplug lan1
iface lan1 inet dhcp

allow-hotplug lan2
iface lan2 inet dhcp
IFACES

# THE BOOT MENU'S WRITER, before the kernel is installed, so the kernel's
# own install runs it. Named zz- so it runs after initramfs-tools' hook has
# made the initrd it names.
install -d "$ROOT/usr/sbin" "$ROOT/etc/kernel/postinst.d" "$ROOT/etc/kernel/postrm.d"
cat > "$ROOT/usr/sbin/panel-extlinux" <<'EXTLINUX'
#!/bin/sh
# Writes /boot/extlinux/extlinux.conf, the menu U-Boot starts the system
# from: the newest two kernels that have an initrd and the R5S's device
# tree, the root as /etc/fstab names it. Run by the kernel's install and
# removal (/etc/kernel/post*.d/zz-panel-extlinux); by hand after editing
# fstab. Written by the panel's R5S image; changes to the menu are lost.
set -eu
TREE=${PANEL_EXTLINUX_TREE:-}
DTB=rockchip/rk3568-nanopi-r5s.dtb
CONF=$TREE/boot/extlinux/extlinux.conf

root=$(awk '$1 !~ /^#/ && $2 == "/" { print $1; exit }' "$TREE/etc/fstab")
if [ -z "$root" ]; then
	echo "panel-extlinux: /etc/fstab names no root; the boot menu is left as it is" >&2
	exit 1
fi

kernels=""
for k in $(ls "$TREE/boot" 2>/dev/null | sed -n 's/^vmlinuz-//p' | sort -rV); do
	if [ ! -e "$TREE/boot/initrd.img-$k" ]; then
		echo "panel-extlinux: $k has no initrd yet; not in the menu" >&2
		continue
	fi
	if [ ! -e "$TREE/usr/lib/linux-image-$k/$DTB" ]; then
		echo "panel-extlinux: $k has no $DTB; not in the menu" >&2
		continue
	fi
	kernels="$kernels $k"
done
set -- $kernels
if [ $# -eq 0 ]; then
	echo "panel-extlinux: no kernel with an initrd and $DTB; the boot menu is left as it is" >&2
	exit 1
fi

mkdir -p "${CONF%/*}"
{
	echo "# Written by panel-extlinux; changes here are lost at the next kernel."
	echo "menu title panel"
	echo "prompt 0"
	echo "timeout 20"
	echo "default l0"
	n=0
	for k in "$@"; do
		[ "$n" -lt 2 ] || break
		echo
		echo "label l$n"
		echo "	menu label Debian $k"
		echo "	linux /boot/vmlinuz-$k"
		echo "	initrd /boot/initrd.img-$k"
		echo "	fdtdir /usr/lib/linux-image-$k/"
		echo "	append root=$root rootwait"
		n=$((n + 1))
	done
} > "$CONF.new"
mv "$CONF.new" "$CONF"
echo "panel-extlinux: the boot menu starts $1 from $root"
EXTLINUX
chmod 0755 "$ROOT/usr/sbin/panel-extlinux"
# The hooks never fail a kernel's install or removal: a menu that cannot be
# written is left as it was, which still starts the kernel it named, and
# a failed hook would leave apt half done on a router. They say so.
for d in postinst.d postrm.d; do
	printf '#!/bin/sh\n# The boot menu follows the kernels (the panel'"'"'s R5S image).\n/usr/sbin/panel-extlinux || echo "panel-extlinux: the boot menu was NOT updated; see above" >&2\nexit 0\n' \
		> "$ROOT/etc/kernel/$d/zz-panel-extlinux"
	chmod 0755 "$ROOT/etc/kernel/$d/zz-panel-extlinux"
done

# THE U-BOOT ON THE CARD, for panelctl install to write onto the eMMC: the
# same file, its sha256, and which board it is for.
install -d "$ROOT/usr/lib/panel-uboot"
install -m 0644 "$UBOOT" "$ROOT/usr/lib/panel-uboot/u-boot-rockchip.bin"
printf '%s  u-boot-rockchip.bin\n' "$(cut -c1-64 "$UBOOT.sha256")" > "$ROOT/usr/lib/panel-uboot/u-boot-rockchip.bin.sha256"
echo "$BOARD" > "$ROOT/usr/lib/panel-uboot/board"
echo "$COMPATIBLE" > "$ROOT/usr/lib/panel-uboot/compatible"
[ ! -f "$UBOOT.sources" ] || install -m 0644 "$UBOOT.sources" "$ROOT/usr/lib/panel-uboot/SOURCES"

echo "==> packages"
# As the Pi's card (pi-image.sh says why each is there), less the Pi's own
# boot files and Wi-Fi, and with:
#   firmware-realtek     the 2.5 GbE ports' (RTL8125B) firmware.
#   gdisk, parted, rsync what panelctl install uses to copy the card's system
#                        onto the eMMC: sgdisk, partprobe, the copy.
PKGS="linux-image-arm64 firmware-realtek \
systemd-sysv systemd-timesyncd udev kmod initramfs-tools \
dnsmasq unbound dns-root-data nftables wireguard-tools iproute2 ifupdown ca-certificates \
logrotate dhcpcd-base busybox openssh-server iputils-ping openresolv \
ieee-data sudo fdisk e2fsprogs dbus gdisk parted rsync"

printf '#!/bin/sh\nexit 101\n' > "$ROOT/usr/sbin/policy-rc.d"
chmod 0755 "$ROOT/usr/sbin/policy-rc.d"
mkdir -p "$ROOT/etc/initramfs-tools/conf.d"
echo RESUME=none > "$ROOT/etc/initramfs-tools/conf.d/resume"

mount --bind /dev "$ROOT/dev"
mount --bind /dev/pts "$ROOT/dev/pts"
mount -t proc proc "$ROOT/proc"
mount -t sysfs sys "$ROOT/sys"

chroot "$ROOT" /bin/sh -eu <<CHROOT
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends -o Dpkg::Options::=--force-confold $PKGS
CHROOT

# The initrd and the menu, made again now that everything is in place, and
# then LOOKED FOR: a card without them does not boot, and says so only on
# the serial port.
chroot "$ROOT" /bin/sh -eu <<'CHROOT'
for k in /lib/modules/*; do
	update-initramfs -u -k "$(basename "$k")"
done
/usr/sbin/panel-extlinux
CHROOT
KVER=$(sed -n 's|^[[:space:]]*linux /boot/vmlinuz-||p' "$ROOT/boot/extlinux/extlinux.conf" | head -1)
for f in "boot/vmlinuz-$KVER" "boot/initrd.img-$KVER" "usr/lib/linux-image-$KVER/$DTB"; do
	if [ -z "$KVER" ] || [ ! -e "$ROOT/$f" ]; then
		echo "the card has no /$f, which its boot menu starts:" >&2
		cat "$ROOT/boot/extlinux/extlinux.conf" >&2
		exit 1
	fi
done
grep -q "root=UUID=$ROOTUUID " "$ROOT/boot/extlinux/extlinux.conf" || {
	echo "the boot menu does not start the card's root (UUID=$ROOTUUID):" >&2
	cat "$ROOT/boot/extlinux/extlinux.conf" >&2
	exit 1
}
ls "$ROOT"/usr/lib/firmware/rtl_nic/rtl8125b-2.fw* >/dev/null 2>&1 || {
	echo "firmware-realtek brought no rtl_nic/rtl8125b-2.fw: the 2.5 GbE ports would run without it" >&2
	exit 1
}
echo "    the boot menu starts $KVER from UUID=$ROOTUUID"

rm -f "$ROOT/usr/sbin/policy-rc.d"

echo "==> making room for the panel"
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
# NOTHING THAT MUST DIFFER BETWEEN BOARDS IS MADE HERE (as the Pi's card):
# SSH host keys, the machine id, the panel's identity -- and on the R5S the
# ports' MAC addresses, which the board does not have of its own.
rm -f "$ROOT"/etc/ssh/ssh_host_*
: > "$ROOT/etc/machine-id"
rm -f "$ROOT/var/lib/dbus/machine-id"

install -d "$ROOT/usr/local/sbin"
cat > "$ROOT/usr/local/sbin/panel-r5s-firstboot" <<'FIRSTBOOT'
#!/bin/sh
# The first boot of a card written from the panel's R5S image: the first
# account, the ports' MAC addresses, keys, a name, the card grown, the
# ports up. Once; the last line records that it ran. A system copied onto
# the eMMC carries the record, and does none of it again.
set -eu
CONF=/etc/panel/panel.conf
SYSFS=/sys
NETDIR=/etc/systemd/network
ROOTDEV=/dev/disk/by-label/PANELROOT
DONE=/var/lib/panel-r5s/firstboot.done

[ -e "$DONE" ] && exit 0

# THE ACCOUNT FIRST, before anything that can take long: admin / panel,
# which the panel makes whoever signs in with it change at once.
if ! panelctl -f "$CONF" user list 2>/dev/null | grep -q "[a-z]"; then
	printf '%s\n' panel | \
		panelctl -f "$CONF" user add admin -roles admin -display "Administrator" >/dev/null 2>&1 || true
fi

# THE PORTS' OWN MAC ADDRESSES (decision 136). The R5S has none of its own
# for its 2.5 GbE ports, and the card carries none, so no two boards share
# them: made here, once, locally administered (02 in the first byte) and
# one apart, wan0 lan1 lan2, and kept in a .link file that sorts before
# the image's name-only one -- so every later boot, and the eMMC the
# system is copied onto, keeps them. Set on the ports now as well: they
# are not up yet, and DHCP asks with the address it will keep.
set -- $(od -An -N6 -tx1 /dev/urandom)
first=$(printf '%02x' $(( (0x$1 & 0xfc) | 0x02 )))
last=$(( 0x$6 & 0xfc ))
i=0
for port in wan0:platform-fe2a0000.ethernet \
            lan1:platform-3c0000000.pcie-pci-0000:01:00.0 \
            lan2:platform-3c0400000.pcie-pci-0001:01:00.0; do
	name=${port%%:*} path=${port#*:}
	mac=$(printf '%s:%s:%s:%s:%s:%02x' "$first" "$2" "$3" "$4" "$5" $((last + i)))
	cat > "$NETDIR/10-panel-$name.link" <<LINK
# Made at the first boot: the port's own address, kept from now on.
[Match]
Path=$path
[Link]
Name=$name
MACAddress=$mac
LINK
	ip link set dev "$name" address "$mac" 2>/dev/null || true
	i=$((i + 1))
done
# The initrd's udev reads .link files too: made again, so it agrees.
update-initramfs -u >/dev/null 2>&1 || true

# ITS OWN SSH HOST KEYS.
ssh-keygen -A >/dev/null 2>&1 || true

# ITS OWN NAME: panel-<the last four of the WAN port's address>; the first
# port with a device behind it if there is no wan0.
mac=$(cat "$SYSFS/class/net/wan0/address" 2>/dev/null || true)
if [ -z "$mac" ]; then
	for n in "$SYSFS"/class/net/*; do
		[ -e "$n/device" ] || continue
		mac=$(cat "$n/address" 2>/dev/null || true)
		[ -n "$mac" ] && break
	done
fi
if [ -n "$mac" ]; then
	name=panel-$(printf '%s' "$mac" | tr -d ':' | tail -c 4)
	printf '%s\n' "$name" > /etc/hostname
	printf '%s' "$name" > /proc/sys/kernel/hostname 2>/dev/null || true
	sed -i "s/^127\.0\.1\.1[[:space:]].*/127.0.1.1	$name/" /etc/hosts
fi

# THE CARD, GROWN TO ITS SIZE. A GPT keeps a second copy of itself at the
# end of the disk -- the image's end, until it is moved to the card's
# (sgdisk -e); then the root partition's end moves to the card's end and
# the filesystem grows while mounted.
part=$(readlink -f "$ROOTDEV" 2>/dev/null || true)
pname=${part##*/}
if [ -n "$pname" ] && [ -e "$SYSFS/class/block/$pname/partition" ]; then
	num=$(cat "$SYSFS/class/block/$pname/partition")
	disk=$(basename "$(dirname "$(readlink -f "$SYSFS/class/block/$pname")")")
	echo "panel: growing /dev/$pname to fill /dev/$disk"
	sgdisk -e "/dev/$disk" >/dev/null 2>&1 || true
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
chmod 0755 "$ROOT/usr/local/sbin/panel-r5s-firstboot"

cat > "$ROOT/etc/systemd/system/panel-r5s-firstboot.service" <<'UNIT'
[Unit]
Description=First boot of the panel's R5S card: account, MAC addresses, keys, name, grow, ports
ConditionPathExists=!/var/lib/panel-r5s/firstboot.done
# Before the panel (the account), ssh (the keys), the login prompt (the
# address), and ifupdown (the ports ask under the machine's own name and
# with their own addresses).
Before=panel.service ssh.service getty@tty1.service serial-getty@ttyS2.service networking.service
After=systemd-udev-trigger.service local-fs.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/panel-r5s-firstboot
StandardOutput=journal+console
StandardError=journal+console
TimeoutStartSec=600

[Install]
WantedBy=multi-user.target
UNIT
ln -sf /etc/systemd/system/panel-r5s-firstboot.service \
	"$ROOT/etc/systemd/system/multi-user.target.wants/panel-r5s-firstboot.service"

# THE CONSOLE SAYS WHERE TO GO: the serial port (1500000 baud) and, on a
# screen, the same. Every port's address -- the internet's cable may be in
# any of them -- filled in by agetty, which writes the prompt again when an
# address arrives. The account is the panel's, for the browser: nobody
# logs in here (1.122.1: the operator read admin / panel as a console
# login and was refused).
cat > "$ROOT/etc/issue" <<'ISSUE'

  panel on a NanoPi R5S

  open in a browser   https://<the address below>
     WAN   \4{wan0}
     LAN1  \4{lan1}
     LAN2  \4{lan2}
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
echo "Write it to a card (balenaEtcher, Raspberry Pi Imager 'Use custom', or:"
echo "    xzcat $IMG | dd of=/dev/sdX bs=4M status=progress conv=fsync"
echo "), put it in the R5S, plug the port marked WAN into your network and"
echo "power it. The first boot gives the ports their addresses, names the"
echo "machine panel-XXXX and brings the ports up. Sign in as admin / panel"
echo "(the panel makes you change it at once). To move it onto the eMMC:"
echo "    sudo panelctl install            # lists the disks"
echo "    sudo panelctl install /dev/mmcblkN"
