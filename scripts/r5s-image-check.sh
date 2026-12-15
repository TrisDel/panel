#!/bin/sh
# The R5S image's own scripts do what they say (1.122.0).
#
# r5s-image.sh writes two scripts into the image from quoted heredocs: the
# first-boot script and panel-extlinux, the boot menu's writer. The image
# cannot be built here (no Debian mirrors, no aarch64 compiler), so this
# runs both exactly as the card would carry them, under dash, with /sys,
# /etc and /var pointed at a scratch directory and the commands they call
# stubs that record their arguments -- as pi-image-check.sh does for the
# Pi's card.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
SRC="$ROOT/scripts/r5s-image.sh"
SH=$(command -v dash || command -v sh)

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

failed=0
fail() {
	echo "  FAIL $1"
	[ -n "${C:-}" ] && [ -f "$C/calls" ] && sed 's/^/         called: /' "$C/calls"
	failed=$((failed + 1))
}
ok() { echo "  ok   $1"; }
# okif: ok, when nothing failed since mark.
mark() { since=$failed; }
okif() { [ "$failed" = "$since" ] && ok "$1"; return 0; }

for s in r5s-image.sh r5s-uboot.sh; do
	if "$SH" -n "$ROOT/scripts/$s"; then ok "$s parses under $(basename "$SH")"; else fail "$s does not parse"; fi
done

extract() {
	awk "/<<'$1'\$/{f=1;next} /^$1\$/{f=0} f" "$SRC" > "$2"
	n=$(wc -l < "$2")
	[ "$n" -ge "${3:-20}" ] || { echo "  FAIL extracted $n lines of $1 from $SRC"; exit 1; }
}
extract FIRSTBOOT "$TMP/firstboot.sh"
extract EXTLINUX "$TMP/extlinux.sh"

# ---- the first boot -------------------------------------------------------

C="$TMP/fb"
mkdir -p "$C/bin" "$C/etc/network" "$C/var" "$C/proc" "$C/sys/class/block" "$C/dev/disk/by-label"
for p in wan0 lan1 lan2; do
	mkdir -p "$C/sys/class/net/$p/device"
	echo "aa:bb:cc:00:00:0$p" | tr -d 'wanl' > "$C/sys/class/net/$p/address"
done
mkdir -p "$C/sys/class/net/wg0"   # no device: not a port
echo "00:00:00:00:00:00" > "$C/sys/class/net/wg0/address"
mkdir -p "$C/sys/block/mmcblk1/mmcblk1p1"
echo 1 > "$C/sys/block/mmcblk1/mmcblk1p1/partition"
ln -s "../../block/mmcblk1/mmcblk1p1" "$C/sys/class/block/mmcblk1p1"
: > "$C/dev/mmcblk1p1"
ln -s "../../mmcblk1p1" "$C/dev/disk/by-label/PANELROOT"
printf '127.0.0.1\tlocalhost\n127.0.1.1\tpanel\n' > "$C/etc/hosts"
echo panel > "$C/etc/hostname"
# Six known bytes for /dev/urandom: 13 is odd (multicast) and not local;
# the last, 0x47, has its low bits set -- both must be put right.
printf '\023\042\063\104\125\107' > "$C/urandom"
for c in ssh-keygen sfdisk sgdisk partx resize2fs update-initramfs; do
	printf '#!/bin/sh\necho "%s $*" >> "%s/calls"\n' "$c" "$C" > "$C/bin/$c"
done
printf '#!/bin/sh\necho "panelctl $*" >> "%s/calls"\ncase "$*" in *"user add"*) cat >/dev/null;; esac\n' "$C" > "$C/bin/panelctl"
printf '#!/bin/sh\necho "timeout $*" >> "%s/calls"\nwhile [ "$1" != panelctl ]; do shift; done\nexec "$@"\n' "$C" > "$C/bin/timeout"
# ip link set dev X address M: the kernel's address changes, as it would.
printf '#!/bin/sh\necho "ip $*" >> "%s/calls"\n[ "$5" = address ] && echo "$6" > "%s/sys/class/net/$4/address"\nexit 0\n' "$C" "$C" > "$C/bin/ip"
chmod +x "$C/bin/"*
sed -e "s|CONF=/etc/panel/panel.conf|CONF=$C/etc/panel.conf|" \
    -e "s|SYSFS=/sys|SYSFS=$C/sys|" \
    -e "s|NETDIR=/etc/systemd/network|NETDIR=$C/etc/network|" \
    -e "s|ROOTDEV=/dev/disk/by-label/PANELROOT|ROOTDEV=$C/dev/disk/by-label/PANELROOT|" \
    -e "s|DONE=/var/lib/panel-r5s/firstboot.done|DONE=$C/var/firstboot.done|" \
    -e "s|/dev/urandom|$C/urandom|" \
    -e "s|/etc/hostname|$C/etc/hostname|g" -e "s|/etc/hosts|$C/etc/hosts|g" \
    -e "s|/proc/sys/kernel/hostname|$C/proc/hostname|g" \
    "$TMP/firstboot.sh" > "$C/run.sh"
: > "$C/calls"
if out=$(PATH="$C/bin:$PATH" "$SH" "$C/run.sh" 2>&1 </dev/null); then
	ok "panel-r5s-firstboot runs to the end"
else
	fail "panel-r5s-firstboot stopped"
	printf '%s\n' "$out" | sed 's/^/         /'
fi

mark
grep -q "^panelctl .*user add admin -roles admin" "$C/calls" || fail "the first account was not made"
# The MACs: the first byte local and unicast (0x13 -> 0x12: bit 1 set,
# bit 0 clear), the random middle, and one apart from a last byte with its
# low bits cleared (0x47 -> 0x44).
want_wan=12:22:33:44:55:44 want_lan1=12:22:33:44:55:45 want_lan2=12:22:33:44:55:46
for pw in wan0:$want_wan lan1:$want_lan1 lan2:$want_lan2; do
	p=${pw%%:*} mac=${pw#*:}
	f="$C/etc/network/10-panel-$p.link"
	if [ ! -f "$f" ]; then
		fail "no 10-panel-$p.link was made"
		continue
	fi
	grep -qx "Name=$p" "$f" && grep -qx "MACAddress=$mac" "$f" ||
		fail "10-panel-$p.link does not name $p with $mac:$(sed 's/^/ /' "$f" | tr '\n' ' ')"
	grep -q "^ip link set dev $p address $mac" "$C/calls" || fail "$p was not given $mac now"
done
# Each port's .link matches the place the image's own name-only one does.
for p in wan0 lan1 lan2; do
	img=$(awk -v n="$p" '$1 == "link" && $2 == n { print $4 }' "$SRC")
	fb=$(sed -n 's/^Path=//p' "$C/etc/network/10-panel-$p.link" 2>/dev/null)
	[ -n "$img" ] && [ "$img" = "$fb" ] || fail "$p: the image names it at '$img', the first boot at '$fb'"
done
grep -q "^update-initramfs -u" "$C/calls" || fail "the initrd was not made again with the new .link files"
grep -q "^ssh-keygen -A" "$C/calls" || fail "no SSH host keys were made"
[ "$(cat "$C/etc/hostname")" = panel-5544 ] || fail "the machine was named $(cat "$C/etc/hostname"), not panel-5544 (wan0's new address)"
grep -q "panel-5544" "$C/etc/hosts" || fail "/etc/hosts does not name panel-5544"
[ "$(cat "$C/proc/hostname" 2>/dev/null)" = panel-5544 ] || fail "the running name was not set"
# The GPT's backup moved to the card's end before the partition grows.
sg=$(grep -n "^sgdisk -e /dev/mmcblk1" "$C/calls" | head -1 | cut -d: -f1)
sf=$(grep -n "^sfdisk .*-N 1 /dev/mmcblk1" "$C/calls" | head -1 | cut -d: -f1)
[ -n "$sg" ] && [ -n "$sf" ] && [ "$sg" -lt "$sf" ] || fail "the card was not grown (sgdisk -e, then sfdisk -N 1 on /dev/mmcblk1)"
grep -q "^resize2fs /dev/mmcblk1p1" "$C/calls" || fail "the root filesystem was not grown"
grep -q "^timeout .*panelctl .*ifaces up" "$C/calls" || fail "the ports were not brought up, or not within a time limit"
# The account before the ports; the addresses before the ports ask.
acct=$(grep -n "user add" "$C/calls" | head -1 | cut -d: -f1)
macs=$(grep -n "^ip link set" "$C/calls" | tail -1 | cut -d: -f1)
ports=$(grep -n "ifaces up" "$C/calls" | head -1 | cut -d: -f1)
[ -n "$acct" ] && [ -n "$macs" ] && [ -n "$ports" ] && [ "$acct" -lt "$ports" ] && [ "$macs" -lt "$ports" ] ||
	fail "the account and the addresses are not made before the ports are brought up"
[ -e "$C/var/firstboot.done" ] || fail "the first boot was not recorded as done"
okif "panel-r5s-firstboot: account, addresses, keys, name, grown, ports"

# Once: a second boot -- or the eMMC the system was copied onto -- changes nothing.
mark
cp "$C/etc/network/10-panel-wan0.link" "$TMP/wan0.before"
: > "$C/calls"
PATH="$C/bin:$PATH" "$SH" "$C/run.sh" >/dev/null 2>&1 </dev/null || fail "a second run failed"
[ ! -s "$C/calls" ] || fail "a second boot ran the first-boot steps again"
cmp -s "$TMP/wan0.before" "$C/etc/network/10-panel-wan0.link" || fail "a second boot changed wan0's address"
okif "panel-r5s-firstboot: once"

# ---- the boot menu --------------------------------------------------------

C="$TMP/ext"
T="$C/tree"
mkdir -p "$T/boot/extlinux" "$T/etc"
kernel() { # version initrd? dtb?
	: > "$T/boot/vmlinuz-$1"
	[ "$2" = no ] || : > "$T/boot/initrd.img-$1"
	[ "$3" = no ] || { mkdir -p "$T/usr/lib/linux-image-$1/rockchip"; : > "$T/usr/lib/linux-image-$1/rockchip/rk3568-nanopi-r5s.dtb"; }
}
kernel 6.12.43+deb13-arm64 yes yes
kernel 6.12.48+deb13-arm64 yes yes
kernel 6.12.9+deb13-arm64 yes yes     # older: 9 < 43, by version, not by text
kernel 6.12.50+deb13-arm64 no yes     # newest, its initrd not made yet
kernel 6.12.49+deb13-arm64 yes no     # no device tree for the board
printf '# UUID=old / ext4\nUUID=1234-abcd  /  ext4  rw  0 1\n' > "$T/etc/fstab"
menu() { PANEL_EXTLINUX_TREE="$T" "$SH" "$TMP/extlinux.sh" >"$C/out" 2>&1; }
if menu; then ok "panel-extlinux writes a menu"; else fail "panel-extlinux stopped: $(cat "$C/out")"; fi
M="$T/boot/extlinux/extlinux.conf"
mark
l0=$(awk '/^label l0/{f=1} f&&/linux /{print $2; exit}' "$M" 2>/dev/null)
l1=$(awk '/^label l1/{f=1} f&&/linux /{print $2; exit}' "$M" 2>/dev/null)
[ "$l0" = /boot/vmlinuz-6.12.48+deb13-arm64 ] || fail "the menu starts '$l0', want 6.12.48 (the newest with an initrd and the device tree)"
[ "$l1" = /boot/vmlinuz-6.12.43+deb13-arm64 ] || fail "the second entry is '$l1', want 6.12.43"
[ "$(grep -c '^label' "$M")" = 2 ] || fail "the menu has $(grep -c '^label' "$M") entries, want 2"
grep -q "^	append root=UUID=1234-abcd rootwait$" "$M" || fail "the menu does not start fstab's root (UUID=1234-abcd)"
grep -q "^	fdtdir /usr/lib/linux-image-6.12.48+deb13-arm64/$" "$M" || fail "the menu does not take the device tree from the kernel's own directory"
grep -q "^	initrd /boot/initrd.img-6.12.48+deb13-arm64$" "$M" || fail "the menu does not name the kernel's initrd"
okif "panel-extlinux: the newest two good kernels, fstab's root"

mark
# fstab changed (as panelctl install writes the eMMC's): the menu follows.
printf 'UUID=emmc-5678  /  ext4  errors=remount-ro  0 1\n' > "$T/etc/fstab"
menu || fail "panel-extlinux stopped after fstab changed"
grep -q "root=UUID=emmc-5678 " "$M" && ! grep -q 1234-abcd "$M" || fail "the menu did not follow fstab's new root"

# Nothing it can write: the menu is left as it was, and it says so.
cp "$M" "$C/before"
printf '# nothing\n' > "$T/etc/fstab"
if menu; then fail "panel-extlinux succeeded with no root in fstab"; fi
cmp -s "$C/before" "$M" || fail "a failed run changed the menu"
printf 'UUID=emmc-5678  /  ext4  rw  0 1\n' > "$T/etc/fstab"
rm -f "$T"/boot/initrd.img-*
if menu; then fail "panel-extlinux succeeded with no kernel that has an initrd"; fi
cmp -s "$C/before" "$M" || fail "a failed run changed the menu"
grep -q "no kernel with an initrd" "$C/out" || fail "it did not say why it wrote nothing: $(cat "$C/out")"
okif "panel-extlinux: follows fstab; leaves the menu alone when it cannot write a good one"

# The kernel's hooks never fail an install or removal.
grep -q 'panel-extlinux || echo' "$SRC" && grep -q 'exit 0' "$SRC" || fail "the kernel's hooks can fail a kernel's install"

# ---- the console's text ---------------------------------------------------

# Every port's address, and that admin / panel is the browser's (1.122.1:
# read as a console login).
mark
extract ISSUE "$TMP/issue" 5
for p in wan0 lan1 lan2; do
	grep -qF "\\4{$p}" "$TMP/issue" || fail "the console does not show $p's address"
done
grep -q "browser" "$TMP/issue" && grep -q "no login here" "$TMP/issue" ||
	fail "the console does not say the account is the browser's"
okif "the console shows every port's address, and where to sign in"

# ---- U-Boot's pins --------------------------------------------------------

mark
U="$ROOT/scripts/r5s-uboot.sh"
for v in UBOOT_COMMIT TFA_COMMIT RKBIN_COMMIT; do
	grep -Eq "^$v=[0-9a-f]{40}$" "$U" || fail "r5s-uboot.sh: $v is not a full commit"
done
grep -Eq '^DDR_SHA256=[0-9a-f]{64}$' "$U" || fail "r5s-uboot.sh: the DDR blob has no sha256"
grep -q 'rev-parse HEAD' "$U" || fail "r5s-uboot.sh does not check the commits it fetched"
okif "r5s-uboot.sh: every source pinned to a commit, the blob to a sha256"

echo
if [ "$failed" != 0 ]; then
	echo "$failed failure(s)"
	exit 1
fi
echo "r5s image: the first boot and the boot menu do what they say"
