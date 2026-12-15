#!/bin/sh
# The Pi image's first-boot script does what it says, once (1.110.0).
#
# pi-image.sh writes /usr/local/sbin/panel-pi-firstboot into the image from
# a quoted heredoc; the image cannot be built here (Debian's mirrors are
# refused), so this runs the script exactly as the card would carry it,
# with /sys, /etc and /var pointed at a scratch directory and every
# command it calls a stub that records its arguments -- under dash,
# Debian's /bin/sh. As image-setup-check.sh does for the PC image.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
SRC="$ROOT/scripts/pi-image.sh"
SH=$(command -v dash || command -v sh)

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

awk "/<<'FIRSTBOOT'\$/{f=1;next} /^FIRSTBOOT\$/{f=0} f" "$SRC" > "$TMP/firstboot.sh"
lines=$(wc -l < "$TMP/firstboot.sh")
if [ "$lines" -lt 20 ]; then
	echo "  FAIL extracted $lines lines of panel-pi-firstboot from $SRC"
	exit 1
fi

failed=0
fail() {
	echo "  FAIL $1"
	[ -f "$C/calls" ] && sed 's/^/         called: /' "$C/calls"
	failed=$((failed + 1))
}

# One case: a card whose root is partition $2 of disk $1, with users $3.
run_case() {
	name=$1 disk=$2 part=$3 users=$4
	C="$TMP/$(echo "$name" | tr -c 'a-z0-9' '_')"
	mkdir -p "$C/bin" "$C/etc" "$C/var" "$C/proc" "$C/sys/class/net/bond0" "$C/sys/class/net/end0/device" "$C/sys/block/$disk/$part" "$C/sys/class/block" "$C/dev/disk/by-label"
	# A virtual port first, with no device: not the one the name comes from.
	echo "02:00:00:00:99:99" > "$C/sys/class/net/bond0/address"
	echo "dc:a6:32:12:ab:cd" > "$C/sys/class/net/end0/address"
	echo 2 > "$C/sys/block/$disk/$part/partition"
	ln -s "../../block/$disk/$part" "$C/sys/class/block/$part"
	: > "$C/dev/$part"
	ln -s "../../$part" "$C/dev/disk/by-label/RASPIROOT"
	printf '127.0.0.1\tlocalhost\n127.0.1.1\tpanel\n' > "$C/etc/hosts"
	echo panel > "$C/etc/hostname"
	for c in panelctl ssh-keygen sfdisk partx resize2fs timeout; do
		printf '#!/bin/sh\necho "%s $*" >> "%s/calls"\n' "$c" "$C" > "$C/bin/$c"
		chmod +x "$C/bin/$c"
	done
	# panelctl answers `user list` with what the case says is there.
	printf '#!/bin/sh\necho "panelctl $*" >> "%s/calls"\ncase "$*" in *"user list"*) printf "%%s" "%s";; *"user add"*) cat >/dev/null;; esac\n' \
		"$C" "$users" > "$C/bin/panelctl"
	# timeout runs what it is given, as the real one does.
	printf '#!/bin/sh\necho "timeout $*" >> "%s/calls"\nwhile [ "$1" != panelctl ]; do shift; done\nexec "$@"\n' "$C" > "$C/bin/timeout"
	sed -e "s|CONF=/etc/panel/panel.conf|CONF=$C/etc/panel.conf|" \
	    -e "s|SYSFS=/sys|SYSFS=$C/sys|" \
	    -e "s|ROOTDEV=/dev/disk/by-label/RASPIROOT|ROOTDEV=$C/dev/disk/by-label/RASPIROOT|" \
	    -e "s|DONE=/var/lib/panel-pi/firstboot.done|DONE=$C/var/firstboot.done|" \
	    -e "s|/etc/hostname|$C/etc/hostname|g" -e "s|/etc/hosts|$C/etc/hosts|g" \
	    -e "s|/proc/sys/kernel/hostname|$C/proc/hostname|g" \
	    "$TMP/firstboot.sh" > "$C/run.sh"
	: > "$C/calls"
	if ! out=$(PATH="$C/bin:$PATH" "$SH" "$C/run.sh" 2>&1 </dev/null); then
		fail "panel-pi-firstboot stopped: $name"
		printf '%s\n' "$out" | sed 's/^/         /'
		return
	fi
	echo "  ok   panel-pi-firstboot runs to the end: $name"
}

run_case "a fresh card in the SD slot" mmcblk0 mmcblk0p2 ""
grep -q "^panelctl .*user add admin -roles admin" "$C/calls" || fail "the first account was not made"
grep -q "^ssh-keygen -A" "$C/calls" || fail "no SSH host keys were made"
grep -q "^sfdisk .*-N 2 /dev/mmcblk0" "$C/calls" || fail "the root partition was not grown on /dev/mmcblk0"
grep -q "^resize2fs /dev/mmcblk0p2" "$C/calls" || fail "the root filesystem was not grown"
grep -q "^timeout .*panelctl .*ifaces up" "$C/calls" || fail "the ports were not brought up, or not within a time limit"
[ "$(cat "$C/etc/hostname")" = panel-abcd ] || fail "the machine was named $(cat "$C/etc/hostname"), not panel-abcd"
grep -q "panel-abcd" "$C/etc/hosts" || fail "/etc/hosts does not name panel-abcd"
[ "$(cat "$C/proc/hostname" 2>/dev/null)" = panel-abcd ] || fail "the running name was not set"
[ -e "$C/var/firstboot.done" ] || fail "the first boot was not recorded as done"
# The account before the ports: bringing them up can take minutes.
acct=$(grep -n "user add" "$C/calls" | head -1 | cut -d: -f1)
ports=$(grep -n "ifaces up" "$C/calls" | head -1 | cut -d: -f1)
[ -n "$acct" ] && [ -n "$ports" ] && [ "$acct" -lt "$ports" ] || fail "the account is not made before the ports are brought up"

# Once: a second boot changes nothing.
: > "$C/calls"
PATH="$C/bin:$PATH" "$SH" "$C/run.sh" >/dev/null 2>&1 </dev/null || fail "a second run failed"
[ ! -s "$C/calls" ] || fail "a second boot ran the first-boot steps again"

run_case "a card booted from USB, an account already there" sda sda2 "admin"
grep -q "^sfdisk .*-N 2 /dev/sda" "$C/calls" || fail "the root partition was not grown on /dev/sda"
grep -q "user add" "$C/calls" && fail "a second first account was made"

# Both cards carry the system bus: systemd-run --wait needs it, and the
# broker sends every command that must run outside its sandbox that way
# (1.111.1: the Pi card had none).
for img in pi-image.sh r5s-image.sh debian-image.sh; do
	pkgs=$(awk '/^PKGS="/{f=1} f{print} f&&/"$/{f=0}' "$ROOT/scripts/$img" | tr -d '\\"' | tr ' ' '\n')
	if printf '%s\n' "$pkgs" | grep -qx dbus; then
		echo "  ok   $img installs dbus"
	else
		echo "  FAIL $img does not install dbus: systemd-run --wait has no bus"
		failed=$((failed + 1))
	fi
done

# A release not there: said so, with those that are (1.174.1). As root
# only: the scripts refuse anyone else before they look.
if [ "$(id -u)" = 0 ]; then
	W=$(mktemp -d)
	mkdir -p "$W/dist"
	: > "$W/dist/panel-1.2.3-linux-arm64.tar.gz"
	for img in pi-image.sh r5s-image.sh; do
		out=$(cd "$W" && sh "$ROOT/scripts/$img" dist/panel-9.9.9-linux-arm64.tar.gz 2>&1 || true)
		if printf '%s' "$out" | grep -q "no such release file: dist/panel-9.9.9-linux-arm64.tar.gz" &&
			printf '%s' "$out" | grep -q "sudo sh .*$img dist/panel-1.2.3-linux-arm64.tar.gz"; then
			echo "  ok   $img names a release that is not there, and those that are"
		else
			echo "  FAIL $img on a release that is not there: $out"
			failed=$((failed + 1))
		fi
	done
	rm -rf "$W"
fi

echo
if [ "$failed" != 0 ]; then
	echo "$failed failure(s)"
	exit 1
fi
echo "pi image: the first-boot script does what it says, once"
