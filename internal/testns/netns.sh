#!/bin/sh
# Run a command where it cannot change the machine's network or its
# /etc/sysctl.d (1.145.7; HANDOVER, open item 7).
#
#   sh internal/testns/netns.sh sh scripts/smoke.sh     (make smoke)
#   testns.Main, for a Go package's tests               (embedded)
#
# The tests and smoke.sh's broker load rulesets with the real nft, delete
# tables, switch IPv4 forwarding, and run containers whose network does the
# same; nftables and the net.* sysctls belong to a network namespace. So,
# as root, the command runs in a network namespace of its own -- lo, and an
# eth0 holding the default route on TEST-NET-1 (a veth pair: not every
# kernel has the dummy driver), since what was written against a machine
# with an uplink expects one -- and a mount namespace with an empty tmpfs
# over /etc/sysctl.d. Not root, no unshare, or a kernel that refuses: the
# command runs as it is, and scripts/leaves-nothing.sh says what it left.
set -u

if [ "${PANEL_TESTNS:-}" != 1 ]; then
	if [ "$(id -u)" = 0 ] && command -v unshare >/dev/null 2>&1 &&
		unshare --net --mount --propagation private true 2>/dev/null; then
		PANEL_TESTNS=1
		export PANEL_TESTNS
		exec unshare --net --mount --propagation private -- sh "$0" "$@"
	fi
	exec "$@"
fi

ip link set lo up 2>/dev/null || true
if ip link add eth0 type veth peer name eth0-peer 2>/dev/null; then
	ip link set eth0-peer up
	ip addr add 192.0.2.2/24 dev eth0 && ip link set eth0 up && ip route add default via 192.0.2.1
fi
if ! mount -t tmpfs -o mode=0755 panel-testns /etc/sysctl.d; then
	echo "netns.sh: /etc/sysctl.d could not be hidden" >&2
	exit 125
fi
exec "$@"
