#!/bin/sh
# Run a command and fail if it changed the machine running it (1.145.7;
# HANDOVER, open item 7).
#
#   sh scripts/leaves-nothing.sh go test ./...
#
# The broker's tests loaded rulesets into this machine's kernel, deleted
# tables named filter and nat, switched IPv4 forwarding and left
# /etc/sysctl.d/90-panel-forwarding.conf; smoke.sh's broker kept a restore
# snapshot in /var/db/panel and made /etc/hostapd. Nothing failed: the
# machine running them was simply changed. This says what changed:
#
# - a file, link or new empty directory under /etc, /var/db, /srv,
#   /usr/local, /opt or /boot, made or changed while the command ran;
# - the kernel's nftables tables, IPv4 forwarding, ping_group_range;
# - a container left behind (podman).
#
# Caches and run-time state the tools keep for themselves (/var/tmp,
# /var/lib/containers, /run) are not the tests' to clean. As not-root most
# of the kernel's state cannot be read, and is not compared.
set -u

state() {
	{
		command -v nft >/dev/null 2>&1 && nft list tables 2>/dev/null | sort | sed 's/^/nft: /'
		for k in net/ipv4/ip_forward net/ipv4/ping_group_range; do
			[ -r "/proc/sys/$k" ] && printf 'sysctl %s: %s\n' "$k" "$(tr -s ' \t' ' ' < "/proc/sys/$k")"
		done
		command -v podman >/dev/null 2>&1 && [ "$(id -u)" = 0 ] &&
			podman ps -a --format '{{.Names}}' 2>/dev/null | sort | sed 's/^/container: /'
	} 2>/dev/null
}

MARK=$(mktemp "${TMPDIR:-/tmp}/leaves-nothing.XXXXXX")
BEFORE=$(state)
sleep 1 # the marker's second must be behind everything the command writes
"$@"
rc=$?
AFTER=$(state)

DIRS=""
for d in /etc /var/db /srv /usr/local /opt /boot; do
	[ -d "$d" ] && DIRS="$DIRS $d"
done
# shellcheck disable=SC2086
FILES=$(find $DIRS -xdev -mindepth 1 \( -type f -o -type l -o \( -type d -empty \) \) -newer "$MARK" 2>/dev/null | sort)
rm -f "$MARK"

bad=0
if [ -n "$FILES" ]; then
	echo "leaves-nothing: written outside the tests' own folders by: $*"
	echo "$FILES" | sed 's/^/  /'
	bad=1
fi
if [ "$BEFORE" != "$AFTER" ]; then
	echo "leaves-nothing: the machine's state changed under: $*"
	diff /dev/fd/3 /dev/fd/4 3<<EOF 4<<EOF2 | grep '^[<>]' | sed 's/^</  was:/; s/^>/  now:/'
$BEFORE
EOF
$AFTER
EOF2
	bad=1
fi
if [ "$bad" = 1 ]; then
	echo "leaves-nothing: put it right on this machine, and keep the tests in their temp tree (internal/testns, smoke.sh's panel.conf)"
	exit 1
fi
exit "$rc"
