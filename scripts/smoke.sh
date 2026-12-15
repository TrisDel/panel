#!/bin/sh
#
# smoke.sh -- start the whole panel and check that it works.
#
# Everything else in `make test` reads the tree: it compiles, it type-checks,
# the units pass, the stylesheet obeys its conventions. None of that starts a
# process. The faults this catches are the ones that only exist when the
# pieces are assembled and running:
#
#   0.93.0  the master passes -broker to every module; a module that did not
#           accept the flag exited on exec and was restarted for ever
#   0.94.1  the module recreated its own socket, throwing away the ownership
#           the master had set, and panel-api could not connect to it
#   0.96.1  panel-api serves two http.Servers and shut down one, so the
#           process never exited and the supervisor killed it
#
# Each of those compiled, vetted and unit-tested clean. Each was found by a
# person on a VM. This is the test that would have caught them.
#
# Replaces the OpenBSD smoke.sh and smoke-master.sh removed at 0.98.0, which
# were specific to pf, rcctl and a tree that no longer exists.
#
# Children run as root here because this test creates no accounts. Dropping
# privilege is covered by the unit tests in internal/supervise.
set -e

ROOT=$(cd "$(dirname "$0")/.." && pwd)
# Not under /tmp (1.104.0): the broker is confined now, and /tmp is one of
# the places it may write -- a test tree there would be writable whatever
# the confinement said, and the check that it cannot write sbin_dir (which
# is $T/bin here) would pass for nothing.
T=${PANEL_SMOKE_DIR:-/var/tmp/panel-smoke.$$}
PORT=${PANEL_SMOKE_PORT:-18443}
REDIR=${PANEL_SMOKE_REDIR_PORT:-18080}
BASE="https://127.0.0.1:$PORT"
PASSWORD=a-long-enough-passphrase

pass=0; fail=0
check() {
	if [ "$2" = "$3" ]; then printf '  ok    %s\n' "$1"; pass=$((pass+1))
	else printf '  FAIL  %s (expected %s, got %s)\n' "$1" "$2" "$3"; fail=$((fail+1)); fi
}
# Asserts a condition rather than an equality, for the cases where the
# interesting thing is "not empty" or "under a threshold".
ok() {
	if [ "$2" = yes ]; then printf '  ok    %s\n' "$1"; pass=$((pass+1))
	else printf '  FAIL  %s\n' "$1"; fail=$((fail+1)); fi
}
code() { curl -sk -o /dev/null -w '%{http_code}' "$@"; }
jget() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)" 2>/dev/null || echo ""; }

# mdns_ask asks for panels the way another panel does: from the mDNS port,
# to the group, out of each interface but the loopback, and listens for the
# answer to the group -- which reaches it through the firewall's mDNS rule.
mdns_ask() {
	timeout 8 python3 - <<'PY' 2>/dev/null || echo error
import socket, struct, fcntl, time
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
s.bind(("0.0.0.0", 5353))
s.settimeout(0.5)
ifs = [n for i, n in socket.if_nameindex() if n != "lo"]
q = b"\x00\x00\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00" + b"\x06_panel\x04_tcp\x05local\x00" + b"\x00\x0c\x00\x01"
for n in ifs:
    try:
        addr = socket.inet_ntoa(fcntl.ioctl(s.fileno(), 0x8915, struct.pack("256s", n.encode()[:15]))[20:24])
    except OSError:
        continue
    try:
        s.setsockopt(socket.IPPROTO_IP, socket.IP_ADD_MEMBERSHIP, socket.inet_aton("224.0.0.251") + socket.inet_aton(addr))
    except OSError:
        pass
    s.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_IF, socket.inet_aton(addr))
    s.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_LOOP, 1)
    s.sendto(q, ("224.0.0.251", 5353))
end = time.time() + 3
got = "silent"
while time.time() < end:
    try:
        b, _ = s.recvfrom(9000)
    except OSError:
        continue
    if len(b) > 3 and b[2] & 0x80 and b"_panel" in b:
        got = "answered"
        break
print(got)
PY
}

cleanup() {
	[ -n "$MASTER_PID" ] && kill "$MASTER_PID" 2>/dev/null || true
	[ -n "$PODMAN_PID" ] && kill "$PODMAN_PID" 2>/dev/null || true
	[ -n "$JELLYFIN_PID" ] && kill "$JELLYFIN_PID" 2>/dev/null || true
	[ -n "$SYNCTHING_PID" ] && kill "$SYNCTHING_PID" 2>/dev/null || true
	case "$MEDIA_LIB" in /srv/panel-smoke-*) rm -rf "$MEDIA_LIB" ;; esac
	if [ -n "$PODMAN_TRIED" ]; then
		podman rm -f -t 0 panel-smoke-ours panel-smoke-other >/dev/null 2>&1 || true
		podman rmi -f localhost/panel-smoke:1 >/dev/null 2>&1 || true
	fi
	sleep 1
	# -f, not -x. Linux truncates a process's comm to 15 characters and
	# "panel-mod-sys-linux" is 19, so `pkill -x panel-mod-sys-linux` matches
	# nothing at all -- silently, which is the dangerous part. It was found
	# here: the restart check below killed nothing and passed anyway.
	# Matching the full command line avoids the limit entirely.
	for p in panel-masterd panel-brokerd panel-installd panel-api panel-mod-net-linux panel-mod-sys-linux; do
		pkill -f "$T/bin/$p" 2>/dev/null || true
		pkill -f "$T/libexec/$p" 2>/dev/null || true
	done
	# The accounting table is real kernel state and outlives the process
	# that made it, so a test run must not leave one behind.
	nft delete table inet panel_acct 2>/dev/null || true
	[ -z "$PANEL_SMOKE_KEEP" ] && rm -rf "$T"
	return 0
}
trap cleanup EXIT INT TERM

if [ ! -x "$ROOT/bin/panel-masterd" ]; then
	echo "build first: make build" >&2
	exit 2
fi

# Named up front rather than discovered as a puzzling assertion failure
# forty lines in. Both of these are runtime dependencies of modules this
# test exercises, and a machine without them produces endpoints that answer
# 200 with "unavailable" -- correct behaviour, and completely opaque if you
# do not know the binary is missing. That is exactly how a VM ran for a
# version with no firewall and no traffic accounting.
for dep in ip nft; do
	if ! command -v "$dep" >/dev/null 2>&1; then
		echo "$dep is not on PATH; install it first" >&2
		echo "  Debian/Ubuntu: apt-get install iproute2 nftables" >&2
		exit 2
	fi
done

# Laid out as on a machine (1.106.0): the broker writes the subjects' own
# directories under /etc, not /etc itself.
# panel.conf too: the broker may write its directory (a restore, and
# Router-on, write it), and with panel.conf at $T/panel.conf that was all of
# $T -- which the broker's own start-up check caught, writing $T/bin.
mkdir -p "$T/etc/panel" "$T/etc/network" "$T/etc/dnsmasq.d" "$T/db" "$T/run/mod" "$T/log" "$T/bin" "$T/libexec" \
	"$T/modules/net/ui" "$T/modules/sys" "$T/modules/fw/ui" "$T/modules/dns/ui" "$T/modules/dhcp/ui" "$T/modules/vpn/ui"
# Every key the daemons read, and what it came to (1.145.7): the paths among
# them are checked at the end to be this test's own (internal/conf).
PANEL_CONF_TRACE="$T/log/conf.trace"
export PANEL_CONF_TRACE
cp "$ROOT"/bin/* "$T/bin/"
cp "$T/bin/panel-mod-net-linux" "$T/bin/panel-mod-sys-linux" \
	"$T/bin/panel-mod-fw-linux" "$T/bin/panel-mod-dns-linux" \
	"$T/bin/panel-mod-dhcp-linux" "$T/bin/panel-mod-vpn-linux" \
	"$T/bin/panel-mod-containers-linux" "$T/bin/panel-mod-apps-linux" "$T/bin/panel-mod-nas-linux" \
	"$T/bin/panel-mod-wifi-linux" "$T/bin/panel-mod-ap-linux" "$T/libexec/"
mkdir -p "$T/web" && cp -R "$ROOT"/web/. "$T/web/"
cp "$ROOT"/modules/net-linux/ui/index.js "$T/modules/net/ui/index.js"
cp "$ROOT"/modules/net-linux/ui/interfaces.js "$T/modules/net/ui/interfaces.js"
cp "$ROOT"/modules/fw-linux/ui/index.js "$T/modules/fw/ui/index.js"
cp "$ROOT"/modules/fw-linux/ui/editor.js "$T/modules/fw/ui/editor.js"
cp "$ROOT"/modules/fw-linux/ui/forwards.js "$T/modules/fw/ui/forwards.js"
cp "$ROOT"/modules/fw-linux/ui/reorder.js "$T/modules/fw/ui/reorder.js"
cp "$ROOT"/modules/fw-linux/ui/blocks.js "$T/modules/fw/ui/blocks.js"
cp "$ROOT"/modules/dns-linux/ui/index.js "$T/modules/dns/ui/index.js"
cp "$ROOT"/modules/dns-linux/ui/settings.js "$T/modules/dns/ui/settings.js"
cp "$ROOT"/modules/dns-linux/ui/blocklists.js "$T/modules/dns/ui/blocklists.js"
cp "$ROOT"/modules/dhcp-linux/ui/index.js "$T/modules/dhcp/ui/index.js"
cp "$ROOT"/modules/dhcp-linux/ui/settings.js "$T/modules/dhcp/ui/settings.js"
cp "$ROOT"/modules/vpn-linux/ui/index.js "$T/modules/vpn/ui/index.js"
cp "$ROOT"/modules/vpn-linux/ui/peers.js "$T/modules/vpn/ui/peers.js"
cp "$ROOT"/modules/vpn-linux/ui/import.js "$T/modules/vpn/ui/import.js"

# The real manifests, with only the paths moved. Testing against a
# hand-written copy would prove the copy works.
sed -e "s|/run/panel/mod/net.sock|$T/run/mod/net.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-net-linux|$T/libexec/panel-mod-net-linux|" \
    "$ROOT/etc/module-net.json" > "$T/modules/net/module.json"
sed -e "s|/run/panel/mod/sys.sock|$T/run/mod/sys.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-sys-linux|$T/libexec/panel-mod-sys-linux|" \
    "$ROOT/etc/module-sys.json" > "$T/modules/sys/module.json"
sed -e "s|/run/panel/mod/fw.sock|$T/run/mod/fw.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-fw-linux|$T/libexec/panel-mod-fw-linux|" \
    "$ROOT/etc/module-fw.json" > "$T/modules/fw/module.json"
sed -e "s|/run/panel/mod/dns.sock|$T/run/mod/dns.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-dns-linux|$T/libexec/panel-mod-dns-linux|" \
    "$ROOT/etc/module-dns.json" > "$T/modules/dns/module.json"
sed -e "s|/run/panel/mod/dhcp.sock|$T/run/mod/dhcp.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-dhcp-linux|$T/libexec/panel-mod-dhcp-linux|" \
    "$ROOT/etc/module-dhcp.json" > "$T/modules/dhcp/module.json"
sed -e "s|/run/panel/mod/vpn.sock|$T/run/mod/vpn.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-vpn-linux|$T/libexec/panel-mod-vpn-linux|" \
    "$ROOT/etc/module-vpn.json" > "$T/modules/vpn/module.json"
# Containers (1.107.0), optional, and switched on further down.
mkdir -p "$T/modules/containers/ui"
cp "$ROOT"/modules/containers-linux/ui/index.js "$T/modules/containers/ui/index.js"
sed -e "s|/run/panel/mod/containers.sock|$T/run/mod/containers.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-containers-linux|$T/libexec/panel-mod-containers-linux|" \
    "$ROOT/etc/module-containers.json" > "$T/modules/containers/module.json"
# Apps (1.109.0; Media at 1.108.0), optional, requires Containers; installed further down.
mkdir -p "$T/modules/apps/ui"
cp "$ROOT"/modules/apps-linux/ui/index.js "$T/modules/apps/ui/index.js"
sed -e "s|/run/panel/mod/apps.sock|$T/run/mod/apps.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-apps-linux|$T/libexec/panel-mod-apps-linux|" \
    "$ROOT/etc/module-apps.json" > "$T/modules/apps/module.json"
# NAS (1.115.0), optional; installed with the apps further down.
mkdir -p "$T/modules/nas/ui"
cp "$ROOT"/modules/nas-linux/ui/index.js "$T/modules/nas/ui/index.js"
sed -e "s|/run/panel/mod/nas.sock|$T/run/mod/nas.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-nas-linux|$T/libexec/panel-mod-nas-linux|" \
    "$ROOT/etc/module-nas.json" > "$T/modules/nas/module.json"
# Wi-Fi (1.145.0), optional; the smoke machine has no radio, and its page says so.
mkdir -p "$T/modules/wifi/ui"
cp "$ROOT"/modules/wifi-linux/ui/index.js "$T/modules/wifi/ui/index.js"
sed -e "s|/run/panel/mod/wifi.sock|$T/run/mod/wifi.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-wifi-linux|$T/libexec/panel-mod-wifi-linux|" \
    "$ROOT/etc/module-wifi.json" > "$T/modules/wifi/module.json"
# Access points (1.194.0), optional; there are none here to add.
mkdir -p "$T/modules/ap/ui"
cp "$ROOT"/modules/ap-linux/ui/index.js "$T/modules/ap/ui/index.js"
sed -e "s|/run/panel/mod/ap.sock|$T/run/mod/ap.sock|g" \
    -e "s|/usr/local/sbin/panel-mod-ap-linux|$T/libexec/panel-mod-ap-linux|" \
    "$ROOT/etc/module-ap.json" > "$T/modules/ap/module.json"
# Router has no daemon or paths; DNS and DHCP are left out without it.
mkdir -p "$T/modules/router"
cp "$ROOT/etc/module-router.json" "$T/modules/router/module.json"

# Each module daemon runs in an account of its own (1.147.0, decision 226),
# which the master makes at start -- on a machine. Here no account is made:
# every module runs as nobody, which every system has, so the daemons still
# start unprivileged, with only the capability their manifest hands them,
# and find out here if they need more. nobody's group stands in for the
# module group (set below), and the tree is theirs to pass through.
for m in "$T"/modules/*/module.json; do
	sed -i -e 's|"run_as": "_panel-[a-z]*"|"run_as": "nobody"|' "$m"
done
chmod 0711 "$T"

# Likewise the real panel.conf. A group that exists on this machine stands in
# for _panel, which a development box will not have.
if getent group nogroup >/dev/null 2>&1; then GRP=nogroup; else GRP=$(id -gn); fi
sed -e "s|0.0.0.0:80$|127.0.0.1:$REDIR|" \
    -e "s|0.0.0.0:443|127.0.0.1:$PORT|" \
    -e "s|/etc/panel/panel.crt|$T/panel.crt|" \
    -e "s|/etc/panel/panel.key|$T/panel.key|" \
    -e "s|/var/db/panel/panel.db|$T/db/panel.db|" \
    -e "s|/usr/local/share/panel/modules|$T/modules|" \
    -e "s|/usr/local/share/panel/web|$T/web|" \
    -e "s|/usr/local/sbin$|$T/bin|" \
    -e "s|/usr/local/libexec/panel|$T/libexec|" \
    -e "s|/run/panel/broker.sock|$T/run/broker.sock|" \
    -e "s|/var/log/panel/broker-audit.log|$T/log/audit.log|" \
    -e "s|/var/db/panel/mod|$T/db/mod|" \
    -e "s|/etc/panel/nftables.conf|$T/etc/panel/nftables.conf|" \
    -e "s|/var/db/panel/fw|$T/db/fw|" \
    -e "s|^panel_user      = _panel|panel_user      = root|" \
    -e "s|^panel_group     = _panel|panel_group     = $GRP|" \
    "$ROOT/etc/panel.conf" > "$T/etc/panel/panel.conf"
printf 'dev = yes\ncookie_secure = no\n' >> "$T/etc/panel/panel.conf"
# A machine that routes, as the Pi is (1.98.0: the shipped panel.conf has
# no LAN port now, so a fresh install is not a router). A fresh install
# being asked what it is for is checked in the broker's tests
# (profile_test.go) and ui-smoke; here, that a router is not asked.
printf 'lan_iface = eth1\n' >> "$T/etc/panel/panel.conf"

# The firewall's own paths, and they have to be stated.
#
# panel.conf does not mention fw_conf or fw_state_dir, so the broker fell
# back to its compiled defaults -- /etc/panel/nftables.conf and
# /var/db/panel/fw, both real system paths. This test was writing a ruleset
# outside its temp tree and reading whatever was already there, which is
# how it reported "sharing: on, uplink eth0" while the installed ruleset had
# no NAT table at all: the file was left over from an earlier run and
# ensureRuleset correctly declined to overwrite it.
#
# A test that touches the machine it runs on is a test whose result depends
# on the machine's history.
printf 'fw_conf = %s/etc/panel/nftables.conf\nfw_state_dir = %s/db/fw\n' "$T" "$T" >> "$T/etc/panel/panel.conf"
# SSH accounts (1.93.0) create real Linux users; smoke runs as root on
# whatever machine runs it, so they are off here. The Go tests cover them
# against a fake system; this checks the page is told they are off.
printf 'ssh_accounts = false\n' >> "$T/etc/panel/panel.conf"
# The module group, and the commands that make accounts: nobody's own
# group, and nothing run (1.147.0).
printf 'module_group = %s\nmodule_useradd = /bin/true\nmodule_groupadd = /bin/true\nmodule_usermod = /bin/true\n' \
	"$(id -gn nobody)" >> "$T/etc/panel/panel.conf"
# The upgrade directory, inside the temp tree like everything else.
#
# It defaulted to /var/db/panel/upgrade, so a run wrote to the real system
# location -- which is how a test leaves state behind and how the next run
# finds something it did not create. The first attempt at this line was
# appended before the config was generated, and overwritten by it.
printf 'upgrade_dir = %s/db/upgrade\n' "$T" >> "$T/etc/panel/panel.conf"
# The dnsmasq paths, for the same reason as the firewall's: unset, the
# broker falls back to /etc/dnsmasq.conf and would write to the machine
# running the tests. "true" stands in for the restart command so nothing
# on this host is touched.
printf 'dnsmasq_conf = %s/etc/dnsmasq.d/panel.conf\ndhcp_state_dir = %s/db/dhcp\ndnsmasq_restart = true\n' \
	"$T" "$T" >> "$T/etc/panel/panel.conf"
# dnsmasq's log and pid file (1.158.0): the broker keeps the log to a day,
# and must keep this machine's own alone.
printf 'dnsmasq_log = %s/log/dnsmasq.log\ndnsmasq_pidfile = %s/run/dnsmasq.pid\n' "$T" "$T" >> "$T/etc/panel/panel.conf"
# Yesterday's log, as the panel started it: the broker's keeper, at its
# first look, starts it again for today.
printf 'Oct  1 00:00:01 panel: this log was started 2026-10-01T00:00:01+00:00, at midnight\nOct  1 09:00:00 dnsmasq[9]: query[A] old.example from 10.0.0.2\n' > "$T/log/dnsmasq.log"
# Switching Router starts and stops dnsmasq (1.96.0): recorded here instead.
printf 'dnsmasq_on = touch,%s/db/dhcp/dnsmasq-on\ndnsmasq_off = touch,%s/db/dhcp/dnsmasq-off\n' "$T" "$T" >> "$T/etc/panel/panel.conf"

# /etc/network/interfaces, for the same reason AND one worse: the others
# are files this test WRITES to the host, and this is one it READS from it.
# Left unset the broker reads the real /etc/network/interfaces, so the
# result depends on how the machine running the tests happens to be
# configured.
#
# That is not hypothetical. This suite passed 145/0 for weeks and then
# failed on "the interfaces file is readable" -- because `apt-get install
# ifupdown` had been run on the development container for an unrelated
# reason, which created an /etc/network/interfaces containing a comment
# and a `source` line and no stanzas. The panel read it correctly and
# returned an empty list; the assertion was right and the environment had
# moved underneath it.
#
# Seeded with two stanzas so there is something to read that this test
# owns, rather than whatever the host believes about its own network.
printf 'auto lo\niface lo inet loopback\n\nauto eth0\niface eth0 inet dhcp\n' \
	> "$T/etc/network/interfaces"
printf 'interfaces_conf = %s/etc/network/interfaces\ninterfaces_state_dir = %s/db/net\n' \
	"$T" "$T" >> "$T/etc/panel/panel.conf"

# The Wi-Fi's files (1.145.0) and the pings' setting (1.145.1), in the
# temp tree: the broker makes /etc/hostapd for its sandbox, and widens
# ping_group_range on a kernel that allows no group -- this machine's.
mkdir -p "$T/proc"
printf '1\t0\n' > "$T/proc/ping_group_range"
printf 'hostapd_conf = %s/etc/hostapd/hostapd.conf\nwifi_state_dir = %s/db/wifi\nboot_config = %s/boot/config.txt\n' \
	"$T" "$T" "$T" >> "$T/etc/panel/panel.conf"
# The access points' (1.194.0).
printf 'ap_state_dir = %s/db/ap\n' "$T" >> "$T/etc/panel/panel.conf"
printf 'ping_group_range = %s/proc/ping_group_range\nsysctl_dir = %s/etc/sysctl.d\n' \
	"$T" "$T" >> "$T/etc/panel/panel.conf"
# The firmware's tables, which the master reads for the memory's kind
# (1.148.0): this test's own, and not there, as on a board.
printf 'dmi_tables = %s/sys/DMI\n' "$T" >> "$T/etc/panel/panel.conf"
# The panel's name's certificate (1.150.0): its account and token, and the
# certificate panel-api reads, in the temp tree; Let's Encrypt is never
# asked here -- the Go tests have a CA of their own.
printf 'acme_state_dir = %s/db/acme\nacme_cert_dir = %s/etc/panel/acme\nacme_directory = https://127.0.0.1:1/directory\n' \
	"$T" "$T" >> "$T/etc/panel/panel.conf"
# And everything else the broker writes (1.145.7; HANDOVER item 7): these
# fell back to /var/db/panel and /etc on the machine running the test --
# a restore snapshot left there failed the next run at a different check.
printf '0\n' > "$T/proc/ip_forward"
{
	printf 'ip_forward_proc = %s/proc/ip_forward\n' "$T"
	printf 'blocklist_dir = %s/db/blocklists\nrestore_dir = %s/db/restore\n' "$T" "$T"
	# The owner list (1.156.0): its own directory, and nothing fetched from the internet.
	printf 'owners_dir = %s/db/owners\nowners_url = http://127.0.0.1:1/ip2asn.tsv.gz\n' "$T"
	printf 'split_state_dir = %s/db/split\nwg_state_dir = %s/db/wg\nwg_dir = %s/etc/wireguard\n' "$T" "$T" "$T"
	printf 'ssh_dropin = %s/etc/ssh/sshd_config.d/10-panel-accounts.conf\n' "$T"
} >> "$T/etc/panel/panel.conf"

# Which modules are enabled (1.92.0), and the dpkg database the broker
# reads to say whether a module's packages are installed -- both inside the
# temp tree. The dpkg file is a stand-in naming wireguard-tools installed,
# so enabling the VPN does not depend on whether this container has it:
# the test is of the machinery, and the refusal is exercised by rewriting
# this file further down.
printf 'Package: wireguard-tools\nStatus: install ok installed\n\nPackage: dnsmasq\nStatus: install ok installed\n\nPackage: podman\nStatus: install ok installed\n\nPackage: btrfs-progs\nStatus: install ok installed\n\nPackage: gdisk\nStatus: install ok installed\n\nPackage: samba\nStatus: install ok installed\n\nPackage: samba-vfs-modules\nStatus: install ok installed\n\nPackage: wsdd2\nStatus: install ok installed\n\n' > "$T/dpkg-status"

# Containers (1.107.0): a Podman of the test's own, when this machine has
# one that works -- its API on a socket in the temp tree, an image made from
# busybox (nothing pulled), and two containers: one labelled as the panel's,
# with the unit it runs as, and one not. Switching the module on runs `true`
# instead of systemctl; a unit's start, stop and restart are asked of this
# Podman's API instead of systemd (the broker is confined here, so the
# stand-in does no more than connect to the socket). Every step may fail
# without stopping the smoke: the checks are then skipped, and say so.
PODMAN_PID=
PODMAN_TRIED=
if [ "$(id -u)" = 0 ] && command -v podman >/dev/null 2>&1 && command -v busybox >/dev/null 2>&1 \
	&& command -v curl >/dev/null 2>&1 && podman info >/dev/null 2>&1; then
	PODMAN_TRIED=yes
	if mkdir -p "$T/ctroot/bin" && cp "$(command -v busybox)" "$T/ctroot/bin/busybox" \
		&& ln -sf busybox "$T/ctroot/bin/sleep" \
		&& tar -C "$T/ctroot" -c . | podman import - localhost/panel-smoke:1 >/dev/null 2>&1 \
		&& { podman rm -f -t 0 panel-smoke-ours panel-smoke-other >/dev/null 2>&1 || true; } \
		&& podman run -d --name panel-smoke-ours --label io.panel.module=smoke \
			--label io.panel.unit=panel-smoke-ours.service \
			localhost/panel-smoke:1 /bin/sleep 3600 >/dev/null 2>&1 \
		&& podman run -d --name panel-smoke-other localhost/panel-smoke:1 /bin/sleep 3600 >/dev/null 2>&1
	then
		podman system service --time=0 "unix://$T/run/podman.sock" >/dev/null 2>&1 &
		PODMAN_PID=$!
		# systemctl --no-block ACTION UNIT, as Podman's API: the unit is
		# the container's name with .service.
		printf 'containers_systemctl = sh,-c,u=$3; q=; [ "$2" = start ] || q="?t=1"; exec curl -sf -o /dev/null --unix-socket %s/run/podman.sock -X POST "http://d/v4.0.0/libpod/containers/${u%%.service}/$2$q",systemctl\n' \
			"$T" >> "$T/etc/panel/panel.conf"
	fi
fi
printf 'containers_socket = %s/run/podman.sock\ncontainers_on = true\n' "$T" >> "$T/etc/panel/panel.conf"

# Media (1.108.0): Jellyfin cannot be pulled here, and must not be run on
# the machine running this. So the installer writes its unit into the temp
# tree, with a podman that says the image is already there, a systemctl
# that notes what it is asked, and "nobody" as the account; the broker asks
# a stand-in Jellyfin (scripts/fake-jellyfin, package jellyfintest) with one
# client playing; and the folder is one of this run's own under /srv,
# removed after (a library may not be under /tmp).
mkdir -p "$T/fake" "$T/units" "$T/apps"
printf '#!/bin/sh\necho "podman $*" >> %s/log/fake-podman.log\nexit 0\n' "$T" > "$T/fake/podman"
printf '#!/bin/sh\necho "$*" >> %s/log/installer-systemctl.log\n[ "$1" = is-active ] && exit 3\nexit 0\n' "$T" > "$T/fake/systemctl"
chmod 755 "$T/fake/podman" "$T/fake/systemctl"
MEDIA_LIB=$(mktemp -d /srv/panel-smoke-XXXXXX 2>/dev/null || true)
( cd "$ROOT" && go build -o "$T/fake/fake-jellyfin" ./scripts/fake-jellyfin )
# A password found nowhere else, so a log that has it has it from here.
JF_PASS="smoke-Pa55-$$-jf"
"$T/fake/fake-jellyfin" -port-file "$T/fake/jellyfin.port" -admin-password "$JF_PASS" >/dev/null 2>&1 &
JELLYFIN_PID=$!
i=0; while [ ! -s "$T/fake/jellyfin.port" ] && [ $i -lt 40 ]; do sleep 0.1; i=$((i+1)); done
JF="http://127.0.0.1:$(cat "$T/fake/jellyfin.port")"
# Syncthing's stand-in, its key where the installed one's config.xml would be.
( cd "$ROOT" && go build -o "$T/fake/fake-syncthing" ./scripts/fake-syncthing )
"$T/fake/fake-syncthing" -port-file "$T/fake/syncthing.port" -config "$T/apps/syncthing/config/config.xml" >/dev/null 2>&1 &
SYNCTHING_PID=$!
i=0; while [ ! -s "$T/fake/syncthing.port" ] && [ $i -lt 40 ]; do sleep 0.1; i=$((i+1)); done
ST="http://127.0.0.1:$(cat "$T/fake/syncthing.port")"
ST_PASS="smoke-Pa55-$$-st"
# The installer's are in the environment, which the broker cannot change
# (review, 1.108.0); the master passes it on.
export PANEL_TEST_APPS_UNIT_DIR="$T/units" PANEL_TEST_APPS_DIR="$T/apps"
export PANEL_TEST_APPS_PODMAN="$T/fake/podman" PANEL_TEST_APPS_SYSTEMCTL="$T/fake/systemctl"
export PANEL_TEST_APPS_ACCOUNT=nobody
# No report ships for them yet: smoke cannot download anything to certify.
export PANEL_TEST_APPS_TRUST=jellyfin,syncthing
{
	printf 'media_state_dir = %s/db/media\napps_state_dir = %s/db/apps\n' "$T" "$T"
	printf 'apps_urls = jellyfin=%s, syncthing=%s\n' "$JF" "$ST"
	[ -n "$MEDIA_LIB" ] && printf 'apps_folders = media=%s/films, sync=%s/sync\n' "$MEDIA_LIB" "$MEDIA_LIB"
	# The broker's systemctl, as Containers' is: sh -c, since it may not run files from $T.
	printf 'apps_systemctl = sh,-c,echo "$*" >> %s/log/apps-systemctl.log; [ "$1" = is-active ] && echo active; exit 0,systemctl\n' "$T"
} >> "$T/etc/panel/panel.conf"
# No catching up after an update (1.118.0), and no nightly Debian updates
# (1.129.0): either would run the real apt-get.
printf 'modules_state = %s/db/modules/state.json\ndpkg_status = %s/dpkg-status\nmodules_catch_up = no\nos_updates = no\n' \
	"$T" "$T" >> "$T/etc/panel/panel.conf"

# NAS (1.115.0): the disks are read from a machine of this run's own -- the
# SD card it runs from, and a USB disk with an ext4 partition labelled
# Films -- and mounted under this run's folder in /srv by a systemctl that
# only writes the mount into that machine's mountinfo. Nothing is formatted.
N="$T/nasm"
NAS_MOUNTS="${MEDIA_LIB:-$T/nasm/srv}/mnt"
nasfile() { mkdir -p "$(dirname "$N/$1")"; printf '%s' "$2" > "$N/$1"; }
nasfile sys/block/mmcblk0/size 62521344; nasfile sys/block/mmcblk0/dev 179:0
nasfile sys/block/mmcblk0/ro 0; nasfile sys/block/mmcblk0/removable 0
nasfile sys/block/mmcblk0/mmcblk0p2/size 2000000; nasfile sys/block/mmcblk0/mmcblk0p2/dev 179:2
nasfile run/udev/data/b179:2 "$(printf 'E:ID_FS_TYPE=ext4\nE:ID_FS_UUID=root-uuid\n')"
nasfile sys/block/sdx/size 4194304; nasfile sys/block/sdx/dev 8:240
nasfile sys/block/sdx/ro 0; nasfile sys/block/sdx/removable 0; nasfile sys/block/sdx/device/model "Smoke Disk"
nasfile run/udev/data/b8:240 "$(printf 'E:ID_BUS=usb\nE:ID_SERIAL_SHORT=SMOKE1\n')"
nasfile sys/block/sdx/sdx1/size 4190208; nasfile sys/block/sdx/sdx1/dev 8:241
nasfile run/udev/data/b8:241 "$(printf 'E:ID_FS_TYPE=ext4\nE:ID_FS_LABEL=Films\nE:ID_FS_UUID=films-uuid\n')"
nasfile proc/self/mountinfo "$(printf '20 1 179:2 / / rw - ext4 /dev/mmcblk0p2 rw\n')
"
nasfile proc/swaps "$(printf 'Filename Type Size Used Priority\n')"
mkdir -p "$N/dev"
cat > "$T/fake/nas-systemctl" <<NASSC
#!/bin/sh
echo "\$*" >> $T/log/nas-systemctl.log
n=\${3#srv-}; n=\${n%.mount}
case "\$1 \$2" in
"enable --now") echo "99 20 8:241 / $NAS_MOUNTS/\$n rw - ext4 /dev/sdx1 rw" >> $N/proc/self/mountinfo;;
"disable --now") grep -v " $NAS_MOUNTS/\$n " $N/proc/self/mountinfo > $N/mi; cp $N/mi $N/proc/self/mountinfo;;
esac
exit 0
NASSC
chmod 755 "$T/fake/nas-systemctl"
export PANEL_TEST_NAS_ROOT="$N" PANEL_TEST_NAS_UNITS="$T/units" PANEL_TEST_NAS_MOUNTS="$NAS_MOUNTS" \
	PANEL_TEST_NAS_SYSTEMCTL="$T/fake/nas-systemctl" PANEL_TEST_NAS_SHARE_ACCOUNT=nobody
# Shares (1.116.0): Samba's files in this run's tree, the accounts read from
# a passwd of its own -- where admin's share account already is -- and the
# account tools and systemctl only taking notes.
mkdir -p "$T/nasetc" "$T/samba"
printf 'root:x:0:0:root:/root:/bin/bash\nnas-admin:x:1600:1600:admin, the panel'"'"'s shares:/nonexistent:/usr/sbin/nologin\n' > "$T/nasetc/passwd"
# And tv, an account for shares only (1.119.0): useradd is /bin/true here.
printf 'nas-tv:x:1601:1600:tv, the panel'"'"'s shares:/nonexistent:/usr/sbin/nologin\n' >> "$T/nasetc/passwd"
printf 'panel-nas:x:1600:\n' > "$T/nasetc/group"
{
	printf 'nas_state_dir = %s/db/nas\nnas_smb_conf = %s/samba/smb.conf\nnas_passwd = %s/nasetc/passwd\n' "$T" "$T" "$T"
	printf 'nas_useradd = /bin/true\nnas_userdel = /bin/true\nnas_groupadd = /bin/true\n'
	printf 'nas_systemctl = sh,-c,echo "$*" >> %s/log/nas-svc.log; [ "$1" = is-active ] && exit 3; exit 0,systemctl\n' "$T"
	printf 'nas_smbstatus = sh,%s/nas-smbstatus.sh\n' "$T"
} >> "$T/etc/panel/panel.conf"
# Samba's own account of who is on the shares (1.168.0): admin, on Films.
cat > "$T/nas-smbstatus.sh" <<'SMB'
[ "$1" = --json ] || exit 0
echo '{"sessions": {"1": {"username": "nas-admin", "remote_machine": "192.168.1.5"}}, "tcons": {"a": {"service": "Films", "session_id": "1", "connected_at": "2026-10-09T07:12:00+00:00"}}}'
SMB
printf 'nas_sys = %s/sys\nnas_proc = %s/proc\nnas_run = %s/run\nnas_units = %s/units\n' "$N" "$N" "$N" "$T" \
	>> "$T/etc/panel/panel.conf"

printf '%s\n' "$PASSWORD" | "$T/bin/panelctl" -f "$T/etc/panel/panel.conf" \
	user add admin -roles admin >/dev/null 2>&1
# The data directory as install.sh leaves it: owned by the panel's account,
# 0750 (1.92.4). This test runs everything as root, so it used to be
# root's -- and the master, which gives up reading other accounts' files
# once it has started, could reach it anyway. On the operator's Pi it
# could not, and followed no module change after 1.92.3. Owned by
# somebody else here, the same fault fails the module section below.
chown nobody:nogroup "$T/db" && chmod 0750 "$T/db"
# And one the way the live image makes it, with the published password,
# before the panel has ever started -- which is what a machine installed
# from the ISO before 1.92.2 carries. panel-api's start must catch it.
printf 'panel\n' | "$T/bin/panelctl" -f "$T/etc/panel/panel.conf" \
	user add liveadmin -roles admin >/dev/null 2>&1

echo
echo "starting panel-masterd"
"$T/bin/panel-masterd" -f "$T/etc/panel/panel.conf" > "$T/log/master.log" 2>&1 &
MASTER_PID=$!

# Wait for the api rather than sleeping a fixed time: a slow machine should
# make this slower, not flaky.
i=0
while [ $i -lt 60 ]; do
	[ "$(code "$BASE/api/health")" = 200 ] && break
	i=$((i+1)); sleep 0.25
done

echo
echo "the stack comes up"
check "the api answers" 200 "$(code "$BASE/api/health")"
ok "the certificate was written" "$([ -s "$T/panel.crt" ] && echo yes || echo no)"
ok "its fingerprint is in the log" \
	"$(grep -qi fingerprint "$T/log/master.log" && echo yes || echo no)"
ok "the broker socket exists" "$([ -S "$T/run/broker.sock" ] && echo yes || echo no)"
ok "the net module socket exists" "$([ -S "$T/run/mod/net.sock" ] && echo yes || echo no)"
ok "the sys module socket exists" "$([ -S "$T/run/mod/sys.sock" ] && echo yes || echo no)"
ok "the fw module socket exists" "$([ -S "$T/run/mod/fw.sock" ] && echo yes || echo no)"
ok "the dns module socket exists" "$([ -S "$T/run/mod/dns.sock" ] && echo yes || echo no)"
ok "the dhcp module socket exists" "$([ -S "$T/run/mod/dhcp.sock" ] && echo yes || echo no)"
ok "the vpn module socket exists" "$([ -S "$T/run/mod/vpn.sock" ] && echo yes || echo no)"

# 0.94.1: the module used to delete the master's socket and make its own,
# which came out owned by the module's user instead of the panel group. The
# symptom was every dashboard card reading "not reporting" with nothing in
# the log. The two sockets must agree, because one supervisor made both.
BG=$(stat -c '%G' "$T/run/broker.sock" 2>/dev/null || echo '?')
NG=$(stat -c '%G' "$T/run/mod/net.sock" 2>/dev/null || echo '?')
check "the module socket has the group the master set" "$BG" "$NG"

echo
echo "every daemon is sandboxed on every thread"
# 1.92.3. The sandbox was applied to the calling thread only, and the line
# each daemon logged read /proc/self/status -- the main thread's -- so it
# said "no_new_privs=1" while every other thread had none. The line now
# counts every thread, and this reads it: each confined daemon must report
# all of its threads, and must report at all. The broker is confined too
# since 1.104.0, and checked below with what it checks for itself.
sleep 1
for d in sys net fw dns dhcp vpn panel-api; do
	line=$(grep "$d: sandbox:" "$T/log/master.log" | tail -1)
	ok "$d is confined on every thread" "$(printf '%s' "$line" | python3 -c '
import re,sys
m = re.search(r"no_new_privs on (\d+) of (\d+) threads", sys.stdin.read())
print("yes" if m and m.group(1) == m.group(2) and int(m.group(2)) > 1 else "no")')"
done
# Each module daemon in an account of its own, holding only what its
# manifest hands it (1.147.0, decision 226): here every one as nobody; the
# network module with its one capability, and its accounting table made by
# the nft it runs with it.
for d in sys net fw dns dhcp vpn; do
	want=0
	# net_admin, and net_raw since 1.156.0 (the DNS answers that name connections).
	[ "$d" = net ] && want=2
	[ "$d" = dns ] && want=1
	check "$d runs as its account with $want capabilities" "nobody $want" \
		"$(grep -q "panel: started mod-$d as nobody " "$T/log/master.log" && printf nobody; printf ' '; \
		grep "$d: sandbox:" "$T/log/master.log" | tail -1 | sed -n 's/.*threads, \([0-9]*\) capabilities.*/\1/p')"
done
ok "the net module's nft made its accounting table" \
	"$(grep -q "net: per-device traffic accounting enabled" "$T/log/master.log" && echo yes || echo no)"
ok "the master says it is not confined, and why" \
	"$(grep -q "panel: sandbox: not confined; .*, by design" "$T/log/master.log" && echo yes || echo no)"
# The broker is confined since 1.104.0 (decisions 53-56), and checks for
# itself that it cannot write where the programs root runs are.
line=$(grep "brokerd: sandbox: landlock" "$T/log/master.log" | tail -1)
ok "the broker is confined on every thread" "$(printf '%s' "$line" | python3 -c '
import re,sys
m = re.search(r"no_new_privs on (\d+) of (\d+) threads", sys.stdin.read())
print("yes" if m and m.group(1) == m.group(2) and int(m.group(2)) > 1 else "no")')"
ok "and it cannot write the panel's programs" \
	"$(grep -q "brokerd: sandbox: checked: writing $T/bin is refused" "$T/log/master.log" && echo yes || echo no)"
ok "nor the release the installer installs" \
	"$(grep -q "brokerd: sandbox: checked: writing $T/db/upgrade is refused" "$T/log/master.log" && echo yes || echo no)"
# /etc itself (1.106.0, decision 58): apt's settings, cron, systemd's units.
ok "nor /etc outside the subjects' own places" \
	"$(grep -q "brokerd: sandbox: checked: writing /etc is refused" "$T/log/master.log" && echo yes || echo no)"
ok "and it does not claim more than the kernel gives" \
	"$(grep -q "brokerd: WARNING: sandbox: the broker can write" "$T/log/master.log" && echo no || echo yes)"
# Started only for a job (decision 54): nothing has asked yet.
ok "the installer is not running until it is wanted" \
	"$(grep -q "started installd" "$T/log/master.log" && echo no || echo yes)"
ok "but its socket is there to ask" "$([ -S "$T/run/installer.sock" ] && echo yes || echo no)"
ok "and the broker hands it the installing" \
	"$(grep -q "brokerd: installing and upgrading: by panel-installd" "$T/log/master.log" && echo yes || echo no)"
ok "and nothing else says the sandbox could not be applied" \
	"$(grep -q "could not be applied\|not applied; this tier\|cannot be applied to every thread" "$T/log/master.log" && echo no || echo yes)"

# Who is calling, from the master (1.103.0; decision 53): the broker asks
# it, and a module's own binary started by hand -- root, and the right
# program -- is not that module, because the master did not start it.
ok "the broker asks the master who is calling" \
	"$(grep -q "brokerd: callers: identified by the master" "$T/log/master.log" && echo yes || echo no)"
timeout 3 "$T/libexec/panel-mod-vpn-linux" -socket "$T/run/stray.sock" -broker "$T/run/broker.sock" \
	> "$T/log/stray.log" 2>&1 || true
rm -f "$T/run/stray.sock"
ok "and a module's program started by anybody else is not that module" \
	"$(grep -q "not a daemon the master started" "$T/log/master.log" && echo yes || echo no)"
# The installer answers the broker alone (1.104.0; decision 54): root, on
# its root-only socket, asking it to do something -- this shell -- gets no
# answer, and the installer says why.
ok "the installer does not answer anybody but the broker" "$(python3 - "$T/run/installer.sock" <<'PY'
import socket, sys
s = socket.socket(socket.AF_UNIX)
s.settimeout(5)
try:
    s.connect(sys.argv[1])
    s.sendall(b'{"op":"configure"}\n')
    print("no" if s.recv(4096) else "yes")
except (ConnectionResetError, BrokenPipeError):
    print("yes")
except Exception as e:
    print("no:", e)
PY
)"
ok "and says why" \
	"$(grep -q "installd: refused a connection .*not a daemon the master started" "$T/log/master.log" && echo yes || echo no)"
ok "asking started it, as root and unconfined by design" \
	"$(grep -q "started installd as root" "$T/log/master.log" && grep -q "installd: panel-installd .*not confined, by design" "$T/log/master.log" && echo yes || echo no)"
check "its socket is root's alone" "root:600" "$(stat -c '%U:%a' "$T/run/installer.sock")"

echo
echo "http redirects rather than refusing"
check "plain http is a redirect" 308 "$(code "http://127.0.0.1:$REDIR/")"

echo
echo "a session is required, and then works"
check "the module list refuses an anonymous caller" 401 "$(code "$BASE/api/modules")"
curl -sk -c "$T/cj" -X POST "$BASE/api/session" \
	-H 'Content-Type: application/json' \
	-d "{\"username\":\"admin\",\"password\":\"$PASSWORD\"}" -o "$T/login.json"
CSRF=$(jget 'd["csrf"]' < "$T/login.json")
ok "signing in returns a csrf token" "$([ -n "$CSRF" ] && echo yes || echo no)"
check "the module list answers a session" 200 "$(code -b "$T/cj" "$BASE/api/modules")"

echo
echo "a phone signs in, is paired, and is revoked (1.130.0)"
curl -sk -c "$T/cjp" -X POST "$BASE/api/session" -H 'Content-Type: application/json' \
	-d "{\"username\":\"admin\",\"password\":\"$PASSWORD\",\"device\":{\"name\":\"Smoke phone\"}}" -o "$T/pair.json"
PTOKEN=$(jget 'd.get("phone",{}).get("token","")' < "$T/pair.json")
PID=$(jget 'd.get("phone",{}).get("id","")' < "$T/pair.json")
ok "signing in with a device pairs it and hands over its token" "$([ -n "$PTOKEN" ] && [ -n "$PID" ] && echo yes || echo no)"
ok "and the addresses to try" "$(jget '"yes" if d.get("addresses") else "no"' < "$T/pair.json")"
ok "the token is not in the database" \
	"$(grep -c "$PTOKEN" "$T/db/panel.db" "$T/db/panel.db-wal" 2>/dev/null | awk -F: '{n+=$2} END {print (n==0) ? "yes" : "no"}')"
curl -sk -c "$T/cjp2" -X POST "$BASE/api/session/device" -H 'Content-Type: application/json' \
	-d "{\"token\":\"$PTOKEN\"}" -o "$T/psess.json"
PCSRF=$(jget 'd.get("csrf","")' < "$T/psess.json")
check "the token is swapped for a session" 200 "$(code -b "$T/cjp2" "$BASE/api/session")"
check "which reaches a module" 200 "$(code -b "$T/cjp2" "$BASE/api/m/sys/overview")"
check "and lists this phone" "True" "$(curl -sk -b "$T/cjp2" "$BASE/api/phones" | jget '[p for p in d["phones"] if p["id"]==int('"$PID"')][0]["this"]')"
check "revoked from the phone itself" 200 "$(code -b "$T/cjp2" -H "X-CSRF-Token: $PCSRF" -X DELETE "$BASE/api/phones/$PID")"
check "its session ends" 401 "$(code -b "$T/cjp2" "$BASE/api/session")"
check "its token gives none" 401 "$(code -X POST -H 'Content-Type: application/json' -d "{\"token\":\"$PTOKEN\"}" "$BASE/api/session/device")"
check "and the browser's session lives on" 200 "$(code -b "$T/cj" "$BASE/api/session")"

echo
echo "the Panels page shows the certificate a phone is handed (1.130.1)"
SERVED=$(echo | openssl s_client -connect "127.0.0.1:$PORT" -servername panel 2>/dev/null \
	| openssl x509 -noout -fingerprint -sha256 2>/dev/null | sed 's/.*=//')
SHOWN=$(curl -sk -b "$T/cj" "$BASE/api/fleet" | jget '(d["self"].get("certificate") or {}).get("sha256","")')
ok "the fingerprint served is read" "$([ -n "$SERVED" ] && echo yes || echo no)"
check "and is the one the page shows" "$SERVED" "$SHOWN"

echo
# Root's group may send echoes (1.145.1, decision 220): widened in the
# test's stand-in for /proc, and a file for after a restart.
# The net module's own group (1.147.0): nobody's here, as it runs as nobody.
NETGID=$(id -g nobody)
check "the broker lets the net module's group ping" "$NETGID $NETGID" "$(cat "$T/proc/ping_group_range" | tr -s ' \t\n' ' ' | sed 's/ $//')"
check "and it holds after a restart" "net.ipv4.ping_group_range = $NETGID $NETGID" \
	"$(grep -h '^net.ipv4.ping_group_range' "$T/etc/sysctl.d/90-panel-ping.conf" 2>/dev/null)"
echo "every module is up and proxied"
curl -sk -b "$T/cj" "$BASE/api/modules" -o "$T/modules.json"
# 1.96.0: Router is a module too -- a group, with DNS and DHCP its parts.
check "twelve modules are installed" 12 \
	"$(jget 'len(d["modules"])' < "$T/modules.json")"
# Access points, Apps, Containers, NAS and Wi-Fi are off, so their daemons are not running (1.194.0, 1.107.0, 1.109.0, 1.115.0, 1.145.0).
check "all that are on report available" "False False False True True True False True True True True False" \
	"$(jget '" ".join(str(m["available"]) for m in sorted(d["modules"], key=lambda m: m["id"]))' < "$T/modules.json")"
# A machine that routes (it has lan_iface) has everything on after the
# upgrade (1.96.0, decision 1); Firewall, Router and the VPN are the ones
# that can be switched, and DNS and DHCP go with Router. Containers
# (1.107.0), Apps (1.109.0; Media at 1.108.0), NAS (1.115.0) and Wi-Fi
# (1.145.0) arrive off: an upgrade switches nothing new on; so do Access
# points (1.194.0).
check "all but Access points, Apps, Containers, NAS and Wi-Fi are enabled on a machine that routes" "False False False True True True False True True True True False" \
	"$(jget '" ".join(str(m.get("enabled")) for m in sorted(d["modules"], key=lambda m: m["id"]))' < "$T/modules.json")"
check "and Access points, Apps, Containers, Firewall, NAS, Router, the VPN and Wi-Fi are the optional ones" "ap,apps,containers,fw,nas,router,vpn,wifi" \
	"$(jget '",".join(sorted(m["id"] for m in d["modules"] if not m.get("base") and not m.get("part_of")))' < "$T/modules.json")"
# 1.98.0: the profiles page is for a fresh install that is not a router.
# This one routes, so it is not asked -- and the question was recorded.
curl -sk -b "$T/cj" "$BASE/api/profiles" -o "$T/profiles.json"
check "a machine that routes is not asked what it is for" "False" \
	"$(jget 'd.get("pending")' < "$T/profiles.json")"
ok "whether it was new is recorded beside the modules' state" \
	"$([ -s "$T/db/modules/profile.json" ] && echo yes || echo no)"
check "the net module declares its page" "index.js" \
	"$(jget '[m for m in d["modules"] if m["id"]=="net"][0]["ui"]' < "$T/modules.json")"
check "the page itself is served" 200 "$(code -b "$T/cj" "$BASE/modules/net/index.js")"

echo
echo "the endpoints the dashboard and the network page read"
for e in m/net/overview m/net/clients m/net/facts m/sys/overview m/fw/overview net-devices; do
	check "$e answers" 200 "$(code -b "$T/cj" "$BASE/api/$e")"
done

# The shape matters as much as the status: a 200 carrying nothing useful is
# what a broken module looks like from the outside.
curl -sk -b "$T/cj" "$BASE/api/m/net/overview" -o "$T/overview.json"
ok "the overview reports interfaces" \
	"$([ "$(jget 'len(d.get("interfaces",[]))' < "$T/overview.json")" -gt 0 ] && echo yes || echo no)"
ok "every interface has a role" \
	"$(jget '"yes" if d.get("facts") and all(f.get("role") for f in d["facts"]) else "no"' < "$T/overview.json")"

curl -sk -b "$T/cj" "$BASE/api/m/sys/overview" -o "$T/sys.json"
ok "the machine reports its memory" \
	"$(jget '"yes" if d.get("memory",{}).get("total_bytes") else "no"' < "$T/sys.json")"
ok "and its disks" \
	"$(jget '"yes" if d.get("disks") else "no"' < "$T/sys.json")"

# The connections (1.156.0): the net module, under its own account with
# CAP_NET_RAW and its sandbox, has its packet socket open for the DNS
# answers that name them; and the table answers, or says why not.
curl -sk -b "$T/cj" "$BASE/api/connections" -o "$T/conns.json"
ok "the connections' names are being read from DNS answers" \
	"$(jget '"yes" if d.get("names") == "on" else "no: " + str(d.get("names"))' < "$T/conns.json")"
ok "the connections answer, or say why not" \
	"$(jget '"yes" if isinstance(d.get("connections"), list) or d.get("unavailable") else "no"' < "$T/conns.json")"

# A list, not null: a page that maps over this should get an empty list on a
# fresh install rather than a type error.
curl -sk -b "$T/cj" "$BASE/api/net-devices" -o "$T/devices.json"
ok "the device history is a list even when empty" \
	"$(jget '"yes" if isinstance(d.get("devices"), list) else "no"' < "$T/devices.json")"

echo
echo "the firewall reads through the broker"
# This is the first module whose requests are answered by the privileged
# tier rather than by the module itself, so it is the first time the
# module -> broker -> verb path is exercised end to end by a test.
curl -sk -b "$T/cj" "$BASE/api/m/fw/overview" -o "$T/fw.json"
ok "the overview answers without a broker error" \
	"$(jget '"no" if d.get("unavailable") else "yes"' < "$T/fw.json")"
# fw.ruleset.default: what the Firewall page's reset puts back (1.118.0,
# decision 110), behind a typed confirmation. See 1.0.5 for why it is not
# offered on every visit.
curl -sk -b "$T/cj" "$BASE/api/m/fw/default" -o "$T/fwdef.json"
ok "the day-zero model comes back" \
	"$(jget '"yes" if d.get("model",{}).get("rules") else "no"' < "$T/fwdef.json")"
# The port this panel listens on, not 443 (1.118.0): the Firewall page's
# reset applies this model, and a panel moved off 443 must stay open.
ok "and it admits the panel's own port" \
	"$(jget '"yes" if "'"$PORT"'" in [r.get("port") for r in d["model"]["rules"]] and "443" not in [r.get("port") for r in d["model"]["rules"]] else "no"' < "$T/fwdef.json")"

# Rendering happens in the broker so that nftconf's validation is
# load-bearing rather than advisory -- see 0.99.4.
#
# X-CSRF-Token, because this is a POST. The first version of this check
# omitted it and got back a csrf refusal, which is the protection working
# and the test being wrong -- worth keeping as the reason this header is
# here rather than a mystery to rediscover.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" \
	--data-binary "$(jget 'json.dumps(d["model"])' < "$T/fwdef.json")" \
	"$BASE/api/m/fw/render" -o "$T/fwrender.json"
ok "the model renders to a ruleset" \
	"$(jget '"yes" if d.get("ok") and "table inet" in d.get("body","") else "no"' < "$T/fwrender.json")"

# The appliance establishes its own ruleset at startup, so a machine that
# has just booted is already filtering rather than waiting to be set up.
ok "a fresh appliance is already filtering" \
	"$(jget '"yes" if d.get("live") else "no"' < "$T/fw.json")"
# The page lists rules from the stored model, not from nft's output -- so
# the model reaching it is what decides whether the table has anything in
# it. Without this the page counted rules and showed none.
# Sharing the connection is on by default and derived from whatever holds
# the default route -- so a fresh appliance routes as well as filters. This
# caught a test-isolation bug when added: the assertion passed while the
# installed ruleset had no NAT table, because the broker was writing to
# /etc/panel and reading a file left from an earlier run.
# Read through the *net* module, which is where the toggle lives -- and
# which makes this the test of the cross-module grant as well: net invoking
# fw.sharing.get only works because that verb names net in AlsoFor.
curl -sk -b "$T/cj" "$BASE/api/m/net/sharing" -o "$T/sharing.json"
ok "the appliance shares its connection by default" \
	"$(jget '"yes" if d.get("sharing") else "no"' < "$T/sharing.json")"
ok "and the Interfaces page can read it across modules" \
	"$(jget '"no" if d.get("unavailable") else "yes"' < "$T/sharing.json")"
ok "and the installed ruleset masquerades out of the uplink" \
	"$(grep -q masquerade "$T/etc/panel/nftables.conf" && echo yes || echo no)"

# "Open to the network" (1.95.0), read by the net module from the firewall's
# rules through core.firewall.open (a core verb since 1.96.0, so it answers
# whether or not the Firewall module is on). The panel itself has to be
# among what is open: the page is being read through it.
curl -sk -b "$T/cj" "$BASE/api/m/net/open" -o "$T/open.json"
ok "the Network page can say what is open to the network" \
	"$(jget '"yes" if d.get("sides") and not d.get("unavailable") else "no"' < "$T/open.json")"
ok "and the panel is among it" \
	"$(jget '"yes" if any(i.get("name")=="panel" for s in d.get("sides",[]) for i in s.get("items",[])) else "no"' < "$T/open.json")"

ok "the rules reach the page as a model" \
	"$(jget '"yes" if d.get("model",{}).get("rules") else "no"' < "$T/fw.json")"
ok "and each rule carries an action" \
	"$(jget '"yes" if all(r.get("action") for r in d["model"]["rules"]) else "no"' < "$T/fw.json")"
curl -sk -b "$T/cj" "$BASE/api/m/fw/pending" -o "$T/fwpend.json"

# Extending an unconfirmed change, for somebody still checking.
#
# The route must exist on the module and reach the broker's verb. Asserted
# with nothing pending, which is the answer this machine can give here: a
# polite refusal rather than a 404, because the band offers the button
# against a live commit and a missing route would fail at exactly the
# moment somebody needs more time.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary '{"token":"not-a-real-token"}' \
	"$BASE/api/m/fw/extend" -o "$T/extend.json"
ok "asking for more time reaches the broker rather than 404ing" \
	"$(jget '"yes" if ("ok" in d or "error" in d) else "no"' < "$T/extend.json")"
ok "and refuses a token that is not the pending one" \
	"$(jget '"yes" if d.get("ok") is not True else "no"' < "$T/extend.json")"

# Reordering a rule: the note it leaves, and WHEN the stored model changes.
#
# The page draws its rules from the stored model, and the stored model is
# written only when a commit is CONFIRMED -- rightly, since a model
# describing something that got rolled back would be a lie on disk. That
# timing is what made the first reorder UI look broken: the arrow committed
# a new order into the kernel and the table went on drawing the last
# confirmed one, so the row did not move, and sixty seconds later the
# rollback timer undid it. Two `fw.rollback` records reading "not confirmed
# within the window" on the reporter's machine.
#
# The page compensates by holding the applied order itself for the length of
# the window. That only works while this timing is what it is, so BOTH
# halves are asserted: unchanged at commit, changed at confirm. A future
# change that wrote the model at commit would look correct and would
# silently make the page's overlay wrong.
#
# Two rules of the SAME chain are swapped, because that is the only kind of
# swap that changes anything: the model is one flat array with the chains
# interleaved, and the renderer evaluates each chain separately.
python3 - "$T/fw.json" "$T/reordered.json" <<'PYEOF'
import json, sys
d = json.load(open(sys.argv[1]))
m = d["model"]
rules = m["rules"]
idx = [i for i, r in enumerate(rules) if r["chain"] == "input"]
a, b = idx[0], idx[1]
before = [r["id"] for r in rules]
rules[a], rules[b] = rules[b], rules[a]
json.dump({"model": m, "moved": rules[a]["id"], "over": rules[b]["id"],
	"before": before, "after": [r["id"] for r in rules]},
	open(sys.argv[2], "w"))
PYEOF
MOVED=$(jget 'd["moved"]' < "$T/reordered.json")
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" \
	--data-binary "$(jget 'json.dumps(d["model"])' < "$T/reordered.json")" \
	"$BASE/api/m/fw/render" -o "$T/reorender.json"
ok "a reordered ruleset still renders" \
	"$(jget '"yes" if d.get("ok") else "no"' < "$T/reorender.json")"

NOTE="moved $MOVED from position 2 to 1 in the input chain"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" \
	--data-binary "$(python3 -c '
import json,sys
body=json.load(open(sys.argv[1]))["body"]
model=json.load(open(sys.argv[2]))["model"]
print(json.dumps({"body": body, "model": model, "note": sys.argv[3]}))
' "$T/reorender.json" "$T/reordered.json" "$NOTE")" \
	"$BASE/api/m/fw/commit" -o "$T/reocommit.json"
ok "the reorder commits" \
	"$(jget '"yes" if d.get("token") else "no"' < "$T/reocommit.json")"
# The trail says WHAT the change was, not just that a ruleset was committed.
ok "and the audit trail says what moved where" \
	"$(grep -q "moved $MOVED from position" "$T/log/audit.log" && echo yes || echo no)"
# The rendered ruleset is never written to the trail -- ArgsHash records that
# a ruleset was committed, deliberately not the ruleset. A Detail hook that
# returned the body would satisfy the assertion above and undo the whole log
# discipline in one line, so this is not padding.
ok "and the ruleset itself is not in the trail" \
	"$(grep -q 'table inet filter' "$T/log/audit.log" && echo no || echo yes)"

# Unconfirmed: the stored model is still the OLD order. This is the fact the
# page's overlay exists to paper over, and the one that made the first
# version look like it had done nothing.
curl -sk -b "$T/cj" "$BASE/api/m/fw/overview" -o "$T/fwmid.json"
ok "an unconfirmed reorder leaves the stored model alone" \
	"$(python3 -c '
import json,sys
want=json.load(open(sys.argv[1]))["before"]
got=[r["id"] for r in json.load(open(sys.argv[2]))["model"]["rules"]]
print("yes" if got==want else "no")
' "$T/reordered.json" "$T/fwmid.json")"

# Waiting, in the one answer the app reads (1.130.2), with its token and doors.
RTOKEN=$(jget 'd["token"]' < "$T/reocommit.json")
curl -sk -b "$T/cj" "$BASE/api/pending" -o "$T/allpend.json"
check "/api/pending lists the firewall's change, with its token" "fw $RTOKEN /api/m/fw/confirm" \
	"$(jget '" ".join(next(([i["subject"], i["token"], i["confirm"]] for i in d["pending"] if i["subject"]=="fw"), []))' < "$T/allpend.json")"
# Confirmed: it is the new one.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" \
	--data-binary "$(jget 'json.dumps({"token": d["token"]})' < "$T/reocommit.json")" \
	"$BASE/api/m/fw/confirm" -o /dev/null
check "and once kept, no longer" "no" \
	"$(curl -sk -b "$T/cj" "$BASE/api/pending" | jget '"yes" if any(i["subject"]=="fw" for i in d["pending"]) else "no"')"
curl -sk -b "$T/cj" "$BASE/api/m/fw/overview" -o "$T/fwafter.json"
ok "and confirming it writes the new order to the model" \
	"$(python3 -c '
import json,sys
want=json.load(open(sys.argv[1]))["after"]
got=[r["id"] for r in json.load(open(sys.argv[2]))["model"]["rules"]]
print("yes" if got==want else "no")
' "$T/reordered.json" "$T/fwafter.json")"

# Conntrack, read straight from /proc -- no privilege and no broker. The
# max being nonzero is the real assertion: zero means the module is not
# loaded, which the endpoint reports as unavailable rather than as an idle
# network.
curl -sk -b "$T/cj" "$BASE/api/m/net/connections" -o "$T/conn.json"
# The cheap counters endpoint the chart polls twice a second. Reads sysfs
# directly -- no subprocess -- which is what made 500ms affordable.
curl -sk -b "$T/cj" "$BASE/api/m/net/counters?interface=lo" -o "$T/counters.json"
ok "the counters endpoint answers for a real interface" \
	"$(jget '"yes" if "bytes_in" in d else "no"' < "$T/counters.json")"
# The name becomes part of a /sys path, so this is a security boundary
# rather than tidiness.
ok "and refuses a name that would escape /sys" \
	"$(code -b "$T/cj" "$BASE/api/m/net/counters?interface=../../etc/passwd" | grep -q 400 && echo yes || echo no)"

# The probe the hero's claim now rests on. Asserting it answers coherently
# rather than asserting reachability, which depends on the machine.
curl -sk -b "$T/cj" "$BASE/api/m/net/reachability" -o "$T/reach.json"
ok "the reachability probe answers" \
	"$(jget '"yes" if isinstance(d.get("reachable"), bool) else "no"' < "$T/reach.json")"

ok "the kernel reports its connection tracking" \
	"$(jget '"yes" if d.get("max") else "no"' < "$T/conn.json")"
curl -sk -b "$T/cj" "$BASE/api/m/net/connections/hosts" -o "$T/hosts.json"
ok "and which hosts hold them" \
	"$(jget '"yes" if isinstance(d.get("hosts"), list) else "no"' < "$T/hosts.json")"

ok "nothing is pending before anything is committed" \
	"$(jget '"yes" if d.get("pending") is None else "no"' < "$T/fwpend.json")"

echo
echo "the resolver reports on itself"
# dnsmasq is not running under this test, so the honest answer is that it
# is not -- asserted because a module reporting nothing and a module
# reporting "not running" are different, and the second is what a person
# needs to see.
curl -sk -b "$T/cj" "$BASE/api/m/dns/overview" -o "$T/dns.json"
check "the dns overview answers" 200 "$(code -b "$T/cj" "$BASE/api/m/dns/overview")"
ok "and says so when dnsmasq is not running" \
	"$(jget '"yes" if d.get("unavailable") else "no"' < "$T/dns.json")"
ok "the server list is a list even then" \
	"$(jget '"yes" if isinstance(d.get("servers"), list) else "no"' < "$T/dns.json")"
# -1 means nobody is counting, which is not zero blocked. A page showing
# them alike would say the blocklists were doing nothing.
ok "blocked is -1 when query logging is off" \
	"$(jget '"yes" if d.get("blocked") == -1 else "no"' < "$T/dns.json")"

# The broker keeps dnsmasq's log to today (1.158.0): yesterday's was
# emptied at its first look, a marker first.
ok "the DNS log is today's, started again at midnight" \
	"$(head -1 "$T/log/dnsmasq.log" | grep -q "panel: this log was started $(date +%Y-%m-%d).*, at midnight" && ! grep -q old.example "$T/log/dnsmasq.log" && echo yes || echo no)"
# Today (1.158.0): counted from the log, or why not.
curl -sk -b "$T/cj" "$BASE/api/m/dns/today" -o "$T/dnstoday.json"
ok "today on the DNS page answers, or says why not" \
	"$(jget '"yes" if isinstance(d.get("questions"), int) or d.get("unavailable") else "no: " + str(d)' < "$T/dnstoday.json")"

# The configuration the panel owns, which it writes on a fresh machine and
# serves back for the settings page.
curl -sk -b "$T/cj" "$BASE/api/m/dns/settings" -o "$T/dnsset.json"
ok "the DHCP settings come back" \
	"$(jget '"yes" if d.get("model",{}).get("interface") else "no"' < "$T/dnsset.json")"
ok "and dnsmasq would accept what was written" \
	"$(dnsmasq --test -C "$T/etc/dnsmasq.d/panel.conf" >/dev/null 2>&1 && echo yes || echo no)"
# `is False`, not falsy. The page hides its "no LAN interface is set"
# message on this field, so a field that never arrives is indistinguishable
# from one that arrived saying everything is fine -- and the failure that
# matters is the panel staying quiet on a machine that has no LAN. Testing
# for absence rather than for the value is what makes this assertion about
# the plumbing at all: it travels broker -> module -> page and any of the
# three could drop it silently.
ok "the settings say whether a LAN interface is set" \
	"$(jget '"yes" if d.get("no_lan") is False else "no"' < "$T/dnsset.json")"
ok "it stayed inside the test tree" \
	"$([ -f "$T/etc/dnsmasq.d/panel.conf" ] && echo yes || echo no)"
# Lookups logged for today only (1.158.0, decision 255), through the real
# broker, not through commit-confirm: in dnsmasq's file, and off again.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"mode":"today"}' "$BASE/api/m/dns/querylog" -o "$T/qlog.json"
ok "lookups logged for today only" "$(jget '"yes" if d.get("ok") is True else "no: " + str(d)' < "$T/qlog.json")"
ok "and dnsmasq is told to log them" "$(grep -qx 'log-queries' "$T/etc/dnsmasq.d/panel.conf" && echo yes || echo no)"
ok "and its log is the test tree's" "$(grep -q "log-facility=$T/log/dnsmasq.log" "$T/etc/dnsmasq.d/panel.conf" && echo yes || echo no)"
curl -sk -b "$T/cj" "$BASE/api/m/dns/settings" -o "$T/dnsset2.json"
ok "the settings say for today only" \
	"$(jget '"yes" if d.get("model",{}).get("log_queries") is True and d["model"].get("log_queries_today") is True else "no"' < "$T/dnsset2.json")"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"mode":"off"}' "$BASE/api/m/dns/querylog" -o "$T/qlog.json"
ok "and switched off again" "$(grep -q 'log-queries' "$T/etc/dnsmasq.d/panel.conf" && echo no || echo yes)"

# The DHCP page's own view of the same configuration, plus the occupancy
# figure -- the one thing on that page that cannot be answered from the
# model and has to come from the lease file.
curl -sk -b "$T/cj" "$BASE/api/m/dhcp/overview" -o "$T/dhcp.json"
# The interfaces the file has, which is not the same question as which
# interfaces the kernel has.
curl -sk -b "$T/cj" "$BASE/api/m/net/interfaces" -o "$T/ifs.json"
ok "the interfaces file is readable" \
	"$(jget '"yes" if isinstance(d.get("interfaces"), list) else "no"' < "$T/ifs.json")"

# The whole model, not just the fields the page displays.
#
# This response flattened the model into individual keys and never sent
# the model itself, so the editor -- which needs a whole model to open --
# silently did nothing on every click since the card existed. The page
# looked right, which is why nobody saw it.
ok "the DHCP overview carries the model the editor needs" \
	"$(jget '"yes" if isinstance(d.get("model"), dict) and d["model"].get("interface") else "no"' < "$T/dhcp.json")"

ok "the DHCP pool comes back" \
	"$(jget '"yes" if d.get("from") and d.get("to") else "no"' < "$T/dhcp.json")"
ok "and its size is counted inclusively" \
	"$(jget '"yes" if d.get("size") == 101 else "no"' < "$T/dhcp.json")"

# The default blocklist, which ships configured and off so a fresh
# appliance neither blocks anything unasked nor makes somebody find a URL.
curl -sk -b "$T/cj" "$BASE/api/blocklists" -o "$T/bl.json"
ok "a default blocklist is configured" \
	"$(jget '"yes" if d.get("lists") else "no"' < "$T/bl.json")"
ok "and it is off until somebody enables it" \
	"$(jget '"yes" if not any(b["enabled"] for b in d["lists"]) else "no"' < "$T/bl.json")"

# The audit log names ONE module per record.
#
# Every module runs as root, so a caller keyed by uid alone maps one uid
# to all six -- the firewall module could invoke a VPN verb, and this
# field used to read "sys,net,fw". The broker now checks /proc/<pid>/exe
# against the binary each caller declared, which is the only thing that
# tells the root modules apart.
#
# Asserted against the real broker rather than a reconstruction of its
# logic: the narrowing happens on a live socket and a test of my own copy
# of the rule proves nothing about it.
# Both halves, because "no record has a comma" is trivially true of an
# empty log -- and an empty log is what a badly broken run produces, so
# the assertion would pass hardest exactly when things were worst.
ok "the audit log has records to check" \
	"$(test "$(grep -c '"module":' "$T/log/audit.log" 2>/dev/null || echo 0)" -gt 0 \
		&& echo yes || echo no)"
ok "and each names one module, not a uid's whole set" \
	"$(grep -o '"module":"[^"]*"' "$T/log/audit.log" 2>/dev/null \
		| grep -c ',' | sed 's/^0$/yes/;s/^[1-9].*/no/')"
# Several DIFFERENT modules, which is the part that cannot be faked.
#
# Without narrowing every record carries the same joined string, so one
# distinct value would mean the boundary is not working -- and checking
# only for the absence of a comma would pass on a run where the broker
# refused everything and the log held nothing but "core".
ok "and more than one module appears, so narrowing is real" \
	"$(test "$(grep -o '"module":"[^"]*"' "$T/log/audit.log" 2>/dev/null \
		| sort -u | wc -l)" -ge 3 && echo yes || echo no)"

echo
echo "a release can be uploaded and staged"
# A small release rather than a real 47MB one: what is being checked is
# the wiring -- panel-api spools the upload, the broker stages from a
# fixed path, and the plan comes back -- not the size.
#
# Built the way scripts/release.sh builds one, because inspect() checks
# for that shape and a fixture that drifted from it would pass here and
# fail on a real upload.
mkdir -p "$T/fakerel/panel-9.9.9/bin" "$T/fakerel/panel-9.9.9/share/web"
echo "binary" > "$T/fakerel/panel-9.9.9/bin/panel-api"
echo "// js" > "$T/fakerel/panel-9.9.9/share/web/app.js"
echo "#!/bin/sh" > "$T/fakerel/panel-9.9.9/install.sh"
( cd "$T/fakerel/panel-9.9.9" && find . -type f ! -name MANIFEST.sha256 | sort \
	| xargs sha256sum > MANIFEST.sha256 )
( cd "$T/fakerel" && tar -czf "$T/fakerel.tar.gz" panel-9.9.9 )

# X-CSRF-Token, because this is a POST. Without it the panel answers 403
# and the assertion fails for a reason that has nothing to do with
# upgrades -- which is exactly what the first version of this did.
curl -sk -b "$T/cj" -H "X-CSRF-Token: $CSRF" -X POST \
	--data-binary "@$T/fakerel.tar.gz" \
	"$BASE/api/upgrade/upload" -o "$T/staged.json"
ok "the upload is accepted and staged" \
	"$(jget '"yes" if d.get("ok") else "no"' < "$T/staged.json")"
ok "and its version is read from the release" \
	"$(jget '"yes" if d.get("version") == "9.9.9" else "no"' < "$T/staged.json")"
# Staged by the installer, from the spool, not by the confined broker.
ok "the installer staged it" \
	"$(grep -q "installd: staged release 9.9.9" "$T/log/master.log" && echo yes || echo no)"
# The plan is what makes "restart only if needed" true, so it has to come
# back with the staging rather than be worked out later.
ok "and it says what would change" \
	"$(jget '"yes" if isinstance(d.get("plan"), dict) and d["plan"].get("changed") else "no"' < "$T/staged.json")"

curl -sk -b "$T/cj" "$BASE/api/upgrade" -o "$T/ustate.json"
# Debian's updates (1.129.0): the Maintenance card's state, through the
# real broker -- on by default, this machine's slot between 02:00 and
# 05:00 -- and switched off and on again; nothing installed here
# (os_updates = no: no nightly run).
curl -sk -b "$T/cj" "$BASE/api/os" -o "$T/os.json"
ok "Debian's updates: on, in a night-time slot" \
	"$(jget '"yes" if d.get("auto") is True and "02:00" <= d.get("slot", "") < "05:00" and "restart" in d else "no"' < "$T/os.json")"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"auto":false}' "$BASE/api/os/settings" -o "$T/os-off.json"
ok "Debian's updates: switched off" \
	"$(jget '"yes" if d.get("auto") is False and not d.get("next") else "no"' < "$T/os-off.json")"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"auto":true}' "$BASE/api/os/settings" -o "$T/os-on.json"
ok "Debian's updates: on again" \
	"$(jget '"yes" if d.get("auto") is True and d.get("next") else "no"' < "$T/os-on.json")"
# web/upgrade.js is imported by app.js, so a release that forgot it would
# leave the About page blank with a module-not-found in the console.
# The spool must belong to the account panel-api runs as, or the upload
# fails with "permission denied" on a directory the panel just made.
#
# The smoke test runs every tier as root, so this is trivially true here
# -- kept because it is free and because on a real machine, where the
# tiers differ, it is the assertion that would have caught it.
ok "the upload spool exists" \
	"$([ -d "$T/db/upgrade/spool" ] && echo yes || echo no)"

# Rolling back at any time, not only inside a confirmation window.
#
# Apply saves what it replaces and nothing removes it, so a machine can go
# back long after an upgrade was confirmed -- it just had no way to say so.
# The state endpoint reports what a rollback would reach, and the page
# offers it on that field alone, so a field that never arrives is a button
# that never appears.
#
# Asserted on presence rather than value: `previous` is absent on a machine
# that has never upgraded, which is this one, and that is the CORRECT answer
# here. What would be wrong is the key being unreported in a way the page
# cannot distinguish from "nothing saved".
# The page shows its Restart button when `installed` differs from what is
# running, which is the state a rollback leaves. A field that never arrives
# is a button that never appears -- and 1.60.0 shipped exactly that gap the
# other way round, telling somebody to restart and offering no way to.
# The panel's name (1.150.0, decision 232): none yet, the page says so;
# a name that is not one is refused with why, from the broker, through
# panel-api; and the token stays root's, its directory too.
curl -sk -b "$T/cj" "$BASE/api/certificate" -o "$T/cert.json"
check "the panel has no name yet" "|False" \
	"$(jget 'd.get("name","")+"|"+str(d.get("has_token"))' < "$T/cert.json")"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary '{"name":"not_a.name","email":"","token":"x"}' \
	"$BASE/api/certificate" -o "$T/certbad.json"
ok "a name that is not one is refused, and says why" \
	"$(grep -q 'not a name a certificate' "$T/certbad.json" && echo yes || echo no)"
check "the account's directory is root's alone" "root:700" "$(stat -c '%U:%a' "$T/db/acme")"
check "the certificate's is panel-api's to read" "2750" "$(stat -c '%a' "$T/etc/panel/acme")"
# The relay (1.151.0, decisions 238-243): none joined, and this panel's key
# is what a relay would know it by; a join code that is not one is refused
# before anything is asked of a relay.
curl -sk -b "$T/cj" "$BASE/api/relay" -o "$T/relay.json"
check "no relay is joined, and the panel's key is said" "False|19" \
	"$(jget 'str(d.get("joined"))+"|"+str(len(d.get("key","")))' < "$T/relay.json")"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary '{"code":"K7QM-2XWD-9FPA-ZT3R"}' \
	"$BASE/api/relay/join" -o "$T/relaybad.json" -w '%{http_code}' > "$T/relaybad.code"
check "a join code without its relay is refused, and says what one is" "400|yes" \
	"$(cat "$T/relaybad.code")|$(grep -q 'panel-relay code prints' "$T/relaybad.json" && echo yes || echo no)"
# A backup, end to end: the page POSTs a passphrase and gets an archive.
#
# The whole path crosses three tiers -- panel-api reads the accounts, the
# broker reads the root-only files and seals, and only ciphertext comes
# back -- so each half passing says nothing about the join.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" \
	--data-binary '{"passphrase":"a long enough passphrase"}' \
	"$BASE/api/backup" -o "$T/backup.bin" -D "$T/backup.head"
ok "a backup downloads" \
	"$([ -s "$T/backup.bin" ] && echo yes || echo no)"
ok "and arrives as a named attachment" \
	"$(grep -qi 'content-disposition:.*panelbackup' "$T/backup.head" && echo yes || echo no)"
# THE assertion. Everything else about this feature is arrangement; this is
# the property it exists for, checked on the bytes that left the machine.
ok "and carries no secret in clear" \
	"$(python3 -c '
import sys
b = open(sys.argv[1], "rb").read()
# The password-hash PREFIX, which is bytes([36]) + "pbkdf2-sha512".
# Written this way because a literal dollar inside this shell context is
# interpolated before python sees it -- and spelling it "pbkdf2-sha512"
# instead matches the archive header, which says kdf=pbkdf2-sha512 in
# clear and legitimately so. That distinction cost one red run.
prefix = bytes([36]) + b"pbkdf2-sha512"
bad = [s for s in (b"PrivateKey", b"lan_iface", prefix, b"BEGIN") if s in b]
print("no" if bad else "yes")
' "$T/backup.bin")"
# A short passphrase is refused, and the refusal says what is at stake
# rather than only that a rule failed.
# Previewing a restore of the backup just taken.
#
# Round trip through three tiers: the page uploads, panel-api adds the
# usernames it owns, the broker decrypts and compares. The preview must
# change NOTHING, so panel.conf is compared before and after.
cp "$T/etc/panel/panel.conf" "$T/etc/panel/panel.conf.before"
python3 -c '
import base64, json, sys
print(json.dumps({
  "archive": base64.b64encode(open(sys.argv[1], "rb").read()).decode(),
  "passphrase": "a long enough passphrase",
}))
' "$T/backup.bin" > "$T/preview-req.json"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary "@$T/preview-req.json" \
	"$BASE/api/backup/preview" -o "$T/preview.json"
ok "a backup can be previewed" \
	"$(jget '"yes" if d.get("ok") else "no"' < "$T/preview.json")"
ok "and the preview says which machine it came from" \
	"$(jget '"yes" if d.get("from") else "no"' < "$T/preview.json")"
# THE property. A preview that changed anything would be a restore nobody
# asked for, on a machine somebody is still deciding about.
ok "and previewing changed nothing on disk" \
	"$(cmp -s "$T/etc/panel/panel.conf" "$T/etc/panel/panel.conf.before" && echo yes || echo no)"

# Restoring the backup just taken, onto the machine it came from.
#
# The whole path: decrypt in the broker, write the files, hand the accounts
# up for panel-api to write, keep a snapshot of both. Then undo it, because
# leaving a smoke run's machine restored from its own backup proves nothing
# and the undo is the half that has to work when things are wrong.
python3 -c '
import base64, json, sys
print(json.dumps({
  "archive": base64.b64encode(open(sys.argv[1], "rb").read()).decode(),
  "passphrase": "a long enough passphrase",
}))
' "$T/backup.bin" > "$T/restore-req.json"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary "@$T/restore-req.json" \
	"$BASE/api/backup/restore" -o "$T/restore.json"
ok "a backup restores" \
	"$(jget '"yes" if d.get("ok") else "no"' < "$T/restore.json")"
ok "and says what it replaced" \
	"$(jget '"yes" if d.get("wrote") else "no"' < "$T/restore.json")"
curl -sk -b "$T/cj" "$BASE/api/backup/restore" -o "$T/rstate.json"
ok "and is waiting to be confirmed" \
	"$(jget '"yes" if d.get("pending") else "no"' < "$T/rstate.json")"
# A second restore over an unconfirmed one would snapshot the half-restored
# machine as the thing to go back to.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary "@$T/restore-req.json" \
	"$BASE/api/backup/restore" -o "$T/restore2.json"
ok "a second restore over an unconfirmed one is refused" \
	"$(grep -qi 'already waiting' "$T/restore2.json" && echo yes || echo no)"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary '{}' \
	"$BASE/api/backup/restore/undo" -o "$T/undo.json"
ok "and it can be undone" \
	"$(jget '"yes" if d.get("ok") else "no"' < "$T/undo.json")"
# The account doing all of this must still be able to sign in afterwards.
curl -sk -b "$T/cj" "$BASE/api/m/fw/overview" -o /dev/null -w '%{http_code}' \
	> "$T/afterundo.txt"
ok "and the session still works after the undo" \
	"$([ "$(cat "$T/afterundo.txt")" = "200" ] && echo yes || echo no)"

# Below the floor is refused. The floor is four characters, lowered from
# twelve at the operator's request: how exposed the archive is depends on
# where it goes, which the panel cannot know. One or two characters is
# indistinguishable from no encryption, which it can.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary '{"passphrase":"ab"}' \
	"$BASE/api/backup" -o "$T/backupshort.json"
ok "a passphrase below the floor is refused" \
	"$(grep -qi 'passphrase' "$T/backupshort.json" && echo yes || echo no)"
# And a short-but-allowed one still produces a real archive. A weak
# passphrase must not quietly mean a weaker format.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary '{"passphrase":"abcd"}' \
	"$BASE/api/backup" -o "$T/backupweak.bin"
ok "a short but allowed passphrase still seals a real archive" \
	"$(python3 -c '
import sys
b = open(sys.argv[1], "rb").read()
prefix = bytes([36]) + b"pbkdf2-sha512"
ok = b.startswith(b"PANELBACKUP1") and prefix not in b and b"PrivateKey" not in b
print("yes" if ok else "no")
' "$T/backupweak.bin")"

ok "the upgrade state reports the version on disk" \
	"$(jget '"yes" if isinstance(d.get("installed"), str) and d["installed"] else "no"' \
		< "$T/ustate.json")"
ok "the upgrade state says whether there is a version to roll back to" \
	"$(jget '"yes" if ("previous" in d or d.get("version")) else "no"' \
		< "$T/ustate.json")"
# The route exists and refuses politely rather than 404ing. A machine with
# nothing saved must say so, not fail in a way that reads as a broken panel.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary '{}' \
	"$BASE/api/upgrade/rollback" -o "$T/rollback.json"
ok "rolling back with nothing saved says so rather than failing oddly" \
	"$(jget '"yes" if d.get("ok") is False and "no saved version" in \
		str(d.get("problem", "")) else "no"' < "$T/rollback.json")"

# The About page's device card reads these. A field the sys module does
# not send renders as "-", which looks like a broken page rather than a
# missing fact -- and nothing else checks the shape of this response.
curl -sk -b "$T/cj" "$BASE/api/m/sys/overview" -o "$T/sysov.json"
# The Status page is the shell's own (web/status.js) since 1.176.0
# (decision 326): the sys module serves no page, and its old one is not
# left behind to be found.
ok "the system module serves no page of its own" \
	"$(code -b "$T/cj" "$BASE/modules/sys/index.js" | grep -q 200 && echo no || echo yes)"

# Sharing is a kernel switch as well as a ruleset. nftables NAT rewrites
# packets the kernel has already decided to forward; with ip_forward at 0
# every rule loads and nothing routes, which is what a real machine was
# doing while the page reported sharing as on.
curl -sk -b "$T/cj" "$BASE/api/m/net/sharing" -o "$T/sharing.json"
# The kernel is actually forwarding, not just configured to.
#
# This is checked against /proc rather than against the panel's own
# answer, because the panel reporting sharing as on is exactly what was
# true while nothing routed. ensureRuleset has two exits -- an early one
# for a machine that already has a ruleset, and the end for a fresh one --
# and a version of this fix that covered only one of them looked correct
# in code and failed on real hardware.
# Its stand-ins since 1.145.7 (ip_forward_proc, sysctl_dir): this test
# switched forwarding on for the machine running it, and left its file.
ok "the kernel is forwarding, not merely told to" \
	"$([ "$(cat "$T/proc/ip_forward" 2>/dev/null)" = "1" ] && echo yes || echo no)"
ok "and it will still be after a reboot" \
	"$(grep -q 'ip_forward = 1' "$T/etc/sysctl.d/90-panel-forwarding.conf" 2>/dev/null \
		&& echo yes || echo no)"

ok "sharing reports the kernel's forwarding switch" \
	"$(jget '"yes" if "forwarding" in d else "no"' < "$T/sharing.json")"

# A healthy machine reports nothing unavailable.
#
# sensors and services were listed there as "not collected on Linux yet",
# so the System page opened with "2 figures could not be read" on a
# machine where everything worked. Unavailable is for something that
# should work and did not; an unbuilt collector is a missing feature.
ok "a healthy machine reports no failed collectors" \
	"$(jget '"yes" if not d.get("unavailable") else "no"' < "$T/sysov.json")"

# Home's cards (1.99.0): offered, drawn from a snapshot, then pushed.
# Asked again for a few seconds (1.104.0): a module restarted by an earlier
# section has no card in the snapshot until its first tick, and one run of
# four at 1.104.0 found sys/status not there yet.
for _i in 1 2 3 4 5 6; do
	curl -sk -b "$T/cj" "$BASE/api/home" -o "$T/home.json"
	[ "$(jget '"yes" if "sys/status" in d["cards"] and "net/connections" in d["cards"] else "no"' < "$T/home.json")" = yes ] && break
	sleep 1
done
curl -sk -b "$T/cj" "$BASE/api/channels" -o "$T/chans.json"
# The chart can draw the minute before the page opened.
#
# The persisted history is one point a minute, which gives a 60-second
# window one point -- so the chart used to open empty and fill in from
# the right. The server's in-memory ring is what fixes that, and it only
# works if the samples are actually there.
# Waited for, not raced. The ring needs two readings a second apart
# before it has a single rate, and the first version of this assertion
# asked immediately and saw an empty list -- which looked like the
# sampler was not running.
_ring=0
for _i in 1 2 3 4 5 6 7 8; do
	curl -sk -b "$T/cj" "$BASE/api/net-history?interface=lo" -o "$T/hist.json" 2>/dev/null
	_ring=$(jget 'len(d.get("recent") or [])' < "$T/hist.json" 2>/dev/null || echo 0)
	[ "${_ring:-0}" -ge 2 ] && break
	sleep 1
done
ok "the history carries recent fine-grained samples" \
	"$([ "${_ring:-0}" -ge 2 ] && echo yes || echo no)"

# The coarse tier answers, even when empty.
#
# A month of five-minute buckets is rolled up from the fine tier, so a
# panel that started a minute ago has none -- what matters here is that
# the span is understood and the shape is right, not that there is data.
curl -sk -b "$T/cj" "$BASE/api/net-history?interface=lo&span=month" -o "$T/month.json"
ok "the month span is understood" \
	"$(jget '"yes" if d.get("span") == "month" else "no"' < "$T/month.json")"
ok "and it reports thirty days of retention" \
	"$(jget '"yes" if d.get("retention_days") == 30 else "no"' < "$T/month.json")"

# The panel's own log is on the Logs page.
#
# Every "check the log" message in this tree names /var/log/panel/panel.log,
# and it was the one file the Logs page did not offer -- while offering
# five OpenBSD paths that do not exist on Linux.
curl -sk -b "$T/cj" "$BASE/api/logs" -o "$T/logs.json"
# panelctl can answer "is traffic being stored" without sqlite.
#
# A machine need not have a sqlite binary, and the database is wherever
# panel.conf says. panelctl reads panel.conf and finds it.
ok "panelctl reports on the traffic tiers" \
	"$("$T/bin/panelctl" -f "$T/etc/panel/panel.conf" traffic 2>&1 | grep -q 'five-minute buckets' && echo yes || echo no)"

# DNS and DHCP are one page, and one restart.
#
# dnsmasq is a single process serving both; the panel showed it as two
# pages because it is built as two modules, which is the panel exposing
# its own process boundary as a distinction.
ok "the dns module still serves its own interface" \
	"$(code -b "$T/cj" "$BASE/modules/dns/index.js" | grep -q 200 && echo yes || echo no)"
ok "and the dhcp module does too" \
	"$(code -b "$T/cj" "$BASE/modules/dhcp/index.js" | grep -q 200 && echo yes || echo no)"

# The audit trail can be searched and paged.
#
# It is append-only and only grows, so a page that can only fetch the
# newest 200 rows becomes unusable by arithmetic rather than by design.
curl -sk -b "$T/cj" "$BASE/api/audit?limit=2" -o "$T/audit1.json"
ok "the audit endpoint says whether there is more" \
	"$(jget '"yes" if "more" in d else "no"' < "$T/audit1.json")"
curl -sk -b "$T/cj" "$BASE/api/audit?q=signed" -o "$T/audit2.json"
ok "and it can be searched" \
	"$(jget '"yes" if all("signed" in (e.get("action","") + e.get("detail","") + e.get("target","")).lower() for e in d["entries"]) else "no"' < "$T/audit2.json")"

# The chart's interface choice is stored per account.
#
# A NAME, not a position: interfaces come and go and are not ordered.
curl -sk -b "$T/cj" -X PUT -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" \
	-d '{"traffic_interface":"wg0"}' "$BASE/api/prefs/core" -o /dev/null
curl -sk -b "$T/cj" "$BASE/api/prefs/core" -o "$T/prefs.json"
ok "the chart's interface choice is kept" \
	"$(jget '"yes" if d.get("body",{}).get("traffic_interface") == "wg0" else "no"' < "$T/prefs.json")"

# Split tunnelling: which clients go over the VPN.
#
# Sharing masquerades EVERY client out of the tunnel, which is
# all-or-nothing. This chooses, by marking those clients' packets and
# routing the mark out the tunnel.
curl -sk -b "$T/cj" "$BASE/api/m/vpn/split" -o "$T/split.json"
# The device list the picker reads, with names.
#
# A list of bare addresses is a list nobody can choose from, so the
# panel's own device record carries the name a device gave over DHCP.
curl -sk -b "$T/cj" "$BASE/api/net-devices" -o "$T/devs.json"
ok "the device record carries a name field" \
	"$(jget '"yes" if isinstance(d.get("devices"), list) else "no"' < "$T/devs.json")"

ok "the split-tunnel list can be read" \
	"$(jget '"yes" if "addresses" in d else "no"' < "$T/split.json")"
ok "and it says what is actually routing" \
	"$(jget '"yes" if "routing_live" in d else "no"' < "$T/split.json")"

ok "the panel's own log is offered" \
	"$(jget '"yes" if any(l["id"] == "panel" for l in d["logs"]) else "no"' < "$T/logs.json")"
ok "and the OpenBSD paths are gone" \
	"$(jget '"yes" if not any(l["id"] in ("daemon","maillog","xferlog","secure") for l in d["logs"]) else "no"' < "$T/logs.json")"

ok "Home is offered the modules' cards and the core's" \
	"$(jget '"yes" if {"net/traffic","net/connections","sys/status","core/changes","core/clients"} <= {e["key"] for e in d["catalog"]} else "no"' < "$T/home.json")"
ok "with each card's content in its type's shape" \
	"$(jget '"yes" if d["cards"].get("sys/status",{}).get("type") == "number" and d["cards"]["sys/status"]["number"].get("caption","").startswith("processor load") and d["cards"].get("net/connections",{}).get("type") == "number" else "no"' < "$T/home.json")"
ok "and the channels its changes come on, which this account may read" \
	"$(jget '"yes" if any(c["name"] == "home.cards.net.access" and c.get("permitted") for c in d["channels"]) else "no"' < "$T/chans.json")"
# A subscriber is sent cards as they change: the traffic chart's newest
# point twice a second, which changes every time.
timeout 5 curl -sk -N -b "$T/cj" "$BASE/api/events?ch=home.cards.net.access" \
	> "$T/cards.sse" 2>/dev/null || true
ok "a Home receives its cards as they change" \
	"$([ "$(grep -c '^event: home.cards.net.access' "$T/cards.sse")" -ge 2 ] && grep -q 'net/traffic' "$T/cards.sse" && echo yes || echo no)"
ok "and the old vitals channel is gone" \
	"$(jget '"yes" if not any(c["name"] == "panel.vitals" for c in d["channels"]) else "no"' < "$T/chans.json")"

# The fleet (1.101.0): an identity of its own, answered for the fleet's
# name on the panel's own port; a code from panelctl; mDNS answering.
curl -sk -b "$T/cj" "$BASE/api/fleet" -o "$T/fleet.json"
ok "the panel has a fleet identity of its own" \
	"$(jget '"yes" if len(d["self"]["fingerprint"]) == 64 else "no"' < "$T/fleet.json")"
_fleetcn=$(echo | timeout 5 openssl s_client -connect "127.0.0.1:$PORT" -servername fleet.panel.invalid 2>/dev/null \
	| openssl x509 -noout -subject 2>/dev/null)
_webcn=$(echo | timeout 5 openssl s_client -connect "127.0.0.1:$PORT" -servername localhost 2>/dev/null \
	| openssl x509 -noout -subject 2>/dev/null)
ok "the fleet's name is answered with that identity, and the browser's with the web certificate" \
	"$(echo "$_fleetcn" | grep -q 'panel fleet identity' && ! echo "$_webcn" | grep -q 'panel fleet identity' && echo yes || echo no)"
openssl req -x509 -newkey ed25519 -keyout "$T/stranger.key" -out "$T/stranger.crt" -days 1 -nodes \
	-subj /CN=stranger >/dev/null 2>&1
_code=$(curl -sk --noproxy '*' --cert "$T/stranger.crt" --key "$T/stranger.key" \
	--resolve "fleet.panel.invalid:$PORT:127.0.0.1" -o /dev/null -w '%{http_code}' \
	"https://fleet.panel.invalid:$PORT/fleet/v1/facts" 2>/dev/null || true)
ok "a panel it is not paired with is refused its facts" "$([ "$_code" = 403 ] && echo yes || echo no)"
"$T/bin/panelctl" -f "$T/etc/panel/panel.conf" pair code > "$T/paircode.txt" 2>&1 || true
curl -sk -b "$T/cj" "$BASE/api/fleet" -o "$T/fleet2.json"
ok "panelctl makes a pairing code the panel knows is waiting" \
	"$(grep -qE 'Pairing code: [2-9A-Z]{4}-[2-9A-Z]{4}-[2-9A-Z]{2}' "$T/paircode.txt" && jget '"yes" if (d.get("code") or {}).get("waiting") else "no"' < "$T/fleet2.json" || echo no)"
# Not on the uplink: with Router on, this machine's one port is its WAN,
# and mDNS is silent there (answered once Router is off, below).
ok "mDNS is not spoken on the uplink" "$([ "$(mdns_ask)" = silent ] && echo yes || echo no)"

# The Activity card (1.100.0): offered, and this session's sign-in on it.
curl -sk -b "$T/cj" "$BASE/api/home" -o "$T/home2.json"
ok "Home offers the Health card first, then Traffic and Activity" \
	"$(jget '"yes" if [e["key"] for e in d["catalog"]][:3] == ["core/health","net/traffic","core/activity"] else "no"' < "$T/home2.json")"
# Asked again for a moment: a snapshot has a second to ask for a card
# nobody was watching, and may come back without it.
_signin=no
for _i in 1 2 3 4 5 6; do
	# A phone's session is a sign-in too, by its name since 1.130.4 ("admin’s
	# Smoke phone connected"); the phone section above can fill the newest five.
	[ "$(jget '"yes" if any(r["name"].endswith((" signed in", " connected")) for r in d["cards"]["core/activity"]["list"]["rows"]) else "no"' < "$T/home2.json")" = yes ] && { _signin=yes; break; }
	sleep 0.5
	curl -sk -b "$T/cj" "$BASE/api/home" -o "$T/home2.json"
done
ok "and the sign-in is a line on it" "$_signin"

# The closer look (1.144.0), from the real net and sys modules: the
# household page carries every check for an administrator, the net
# module's line among them, and Home the Health card.
_checks=no
for _i in 1 2 3 4 5 6 7 8 9 10; do
	curl -sk -b "$T/cj" "$BASE/api/household" -o "$T/hh.json"
	[ "$(jget '"yes" if any(c["id"] == "loss" for c in (d.get("checks") or [])) and any(c["id"] == "load" for c in (d.get("checks") or [])) else "no"' < "$T/hh.json")" = yes ] && { _checks=yes; break; }
	sleep 0.5
done
ok "the household page carries the checks, the line and the machine" "$_checks"
ok "and Home the Health card" "$(jget '"yes" if d["cards"].get("core/health", {}).get("type") == "list" else "no"' < "$T/home2.json")"

# A device's internet paused (1.133.0), through the real broker and the
# router's real firewall: this machine is a router here, so the pause is
# in its installed ruleset, first in the forward chain, and resuming takes
# it out. After the Activity card's checks: each is a line on it.
curl -sk -b "$T/cj" "$BASE/api/device-pause" -o "$T/pause.json"
ok "pausing a device: offered on a router, none paused" \
	"$(jget '"yes" if d.get("available") is True and d.get("paused") == [] else "no"' < "$T/pause.json")"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"mac":"AA:BB:CC:00:11:22"}' "$BASE/api/device-pause" -o "$T/pause-set.json"
curl -sk -b "$T/cj" "$BASE/api/device-pause" -o "$T/pause.json"
ok "pausing a device: paused until resumed, with no end time" \
	"$(jget '"yes" if d.get("paused") and d["paused"][0]["mac"] == "aa:bb:cc:00:11:22" and "until" not in d["paused"][0] else "no"' < "$T/pause.json")"
_paused=no
for _i in 1 2 3 4 5 6 7 8 9 10; do
	grep -q 'ether saddr aa:bb:cc:00:11:22 counter name "panel_rule_auto_pause_aabbcc001122" drop' "$T/etc/panel/nftables.conf" && { _paused=yes; break; }
	sleep 0.5
done
ok "pausing a device: in the router's installed firewall" "$_paused"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"mac":"aa:bb:cc:00:11:22","resume":true}' "$BASE/api/device-pause" -o "$T/pause-clear.json"
_resumed=no
for _i in 1 2 3 4 5 6 7 8 9 10; do
	grep -q 'aa:bb:cc:00:11:22' "$T/etc/panel/nftables.conf" || { _resumed=yes; break; }
	sleep 0.5
done
ok "pausing a device: resumed, out of the firewall again" "$_resumed"
# A device kept from a far end (1.157.0), the same way: offered on a
# router, in the installed firewall by the device and the address, ahead
# of the established rule, listed, and out again when let through.
curl -sk -b "$T/cj" "$BASE/api/connections/blocks" -o "$T/blocks.json"
ok "blocking a far end: offered on a router, none blocked" \
	"$(jget '"yes" if d.get("available") is True and d.get("blocked") == [] else "no"' < "$T/blocks.json")"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"mac":"AA:BB:CC:00:11:23","key":"name:www.example.com","addr":"93.184.216.34"}' "$BASE/api/connections/block" -o "$T/block-set.json"
ok "blocking a far end: done" "$(jget '"yes" if d.get("ok") is True else "no: " + str(d)' < "$T/block-set.json")"
curl -sk -b "$T/cj" "$BASE/api/connections/blocks" -o "$T/blocks.json"
ok "blocking a far end: listed for the Firewall page" \
	"$(jget '"yes" if d.get("blocked") and d["blocked"][0]["mac"] == "aa:bb:cc:00:11:23" and d["blocked"][0]["what"] == "www.example.com" and d["blocked"][0]["addrs"] == 1 else "no: " + str(d)' < "$T/blocks.json")"
_blocked=no
for _i in 1 2 3 4 5 6 7 8 9 10; do
	grep -q 'ether saddr aa:bb:cc:00:11:23 ip daddr 93.184.216.34 counter name "panel_rule_auto_blk_aabbcc001123_0" drop' "$T/etc/panel/nftables.conf" && { _blocked=yes; break; }
	sleep 0.5
done
ok "blocking a far end: in the router's installed firewall" "$_blocked"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"mac":"aa:bb:cc:00:11:23","key":"name:www.example.com","undo":true}' "$BASE/api/connections/block" -o "$T/block-clear.json"
_through=no
for _i in 1 2 3 4 5 6 7 8 9 10; do
	grep -q 'aa:bb:cc:00:11:23' "$T/etc/panel/nftables.conf" || { _through=yes; break; }
	sleep 0.5
done
ok "blocking a far end: let through, out of the firewall again" "$_through"
# The net module hears the kernel: an address given to the loopback is
# said on its stream at once, as its cards to ask for again.
timeout 3 curl -s -N --unix-socket "$T/run/mod/net.sock" -H "X-Panel-Grants: net.access" \
	http://module/events > "$T/netev.ndjson" 2>/dev/null &
_evpid=$!
sleep 0.5
ip addr add 10.99.77.3/32 dev lo 2>/dev/null && _lo=yes || _lo=no
sleep 0.5
[ "$_lo" = yes ] && ip addr del 10.99.77.3/32 dev lo 2>/dev/null
wait $_evpid 2>/dev/null || true
ok "the net module says at once what the kernel changed" \
	"$([ "$_lo" = no ] && echo yes || { grep -q '"cards":\["internet","traffic"\]' "$T/netev.ndjson" && echo yes || echo no; })"
ok "and panel-api follows it" \
	"$(grep -q 'events from net:.*forbidden\|events from net: answered' "$T/log/master.log" && echo no || echo yes)"

ok "the system overview names the machine" \
	"$(jget '"yes" if d.get("host", {}).get("hostname") else "no"' < "$T/sysov.json")"
ok "and says how long it has been up" \
	"$(jget '"yes" if d.get("host", {}).get("uptime_sec") is not None else "no"' < "$T/sysov.json")"

# web/rolling.js is imported by app.js, so a release that forgot it would
# leave every page blank with a module-not-found in a console nobody is
# watching -- which is how the About page went blank at 1.28.1.
ok "the rolling-number module is served" \
	"$(code -b "$T/cj" "$BASE/rolling.js" | grep -q 200 && echo yes || echo no)"

# The same for web/devices.js (1.91.10), which app.js also imports.
ok "the devices module is served" \
	"$(code -b "$T/cj" "$BASE/devices.js" | grep -q 200 && echo yes || echo no)"

ok "the upgrade module is served" \
	"$(code -b "$T/cj" "$BASE/upgrade.js" | grep -q 200 && echo yes || echo no)"
ok "the Maintenance module is served" \
	"$(code -b "$T/cj" "$BASE/maint.js" | grep -q 200 && echo yes || echo no)"
ok "the Status page is served" \
	"$(code -b "$T/cj" "$BASE/status.js" | grep -q 200 && echo yes || echo no)"
# Added to a phone's home screen (1.170.0): the manifest and its icon, before signing in.
ok "the manifest is served to anybody, with the app's icons" \
	"$(curl -sk "$BASE/manifest.json" | jget '"yes" if [i["src"] for i in d["icons"]][:2] == ["/brand/icon-192.png", "/brand/icon-512.png"] else "no"')"
check "and its icon" 200 "$(code "$BASE/brand/icon-512.png")"
# Where iOS looks for a home-screen icon (1.172.1): a picture, not the app's page.
ok "the home-screen icon at the root is a picture, to anybody" \
	"$(curl -sk -o /dev/null -w '%{http_code} %{content_type}' "$BASE/apple-touch-icon.png" | grep -q '^200 image/png' && echo yes || echo no)"
ok "and the precomposed one" \
	"$(curl -sk -o /dev/null -w '%{http_code} %{content_type}' "$BASE/apple-touch-icon-precomposed.png" | grep -q '^200 image/png' && echo yes || echo no)"
# The manual (1.171.0, decisions 299-302): at /docs, for this version, and what the ? asks for.
ok "the manual is served at /docs, its own page and not the app" \
	"$(curl -sk "$BASE/docs/" | grep -q '<h1>The manual</h1>' && echo yes || echo no)"
ok "a page of it, and its stylesheet" \
	"$(code "$BASE/docs/nas.html" | grep -q 200 && code "$BASE/docs/site.css" | grep -q 200 && echo yes || echo no)"
ok "the help the ? draws is this version's, with the NAS page's topic" \
	"$(curl -sk "$BASE/docs/help.json" | jget '"yes" if d["version"] == "'"$(awk -F'= *' '/^VERSION/ {print $2; exit}' "$ROOT/Makefile")"'" and d["topics"]["nas"]["page"] == "docs/nas.html" else "no"')"

ok "the staged release survives a reload" \
	"$(jget '"yes" if d.get("staged", {}).get("version") == "9.9.9" else "no"' < "$T/ustate.json")"

# Damaged uploads are the common failure and must be refused with a
# reason, not stored and discovered later.
# Half of it, computed rather than a fixed number of bytes: the fake
# release compresses to a few hundred bytes, so `head -c 1000` copied the
# whole file and the check passed on something that was not truncated.
_relsize=$(wc -c < "$T/fakerel.tar.gz")
head -c $((_relsize / 2)) "$T/fakerel.tar.gz" > "$T/truncated.tar.gz"
curl -sk -b "$T/cj" -H "X-CSRF-Token: $CSRF" -X POST \
	--data-binary "@$T/truncated.tar.gz" \
	"$BASE/api/upgrade/upload" -o "$T/bad.json"
ok "a truncated release is refused" \
	"$(jget '"yes" if d.get("ok") is False else "no"' < "$T/bad.json")"

echo
echo "the vpn reports having no tunnel"
# The state every machine is in until somebody sets one up. It has to read
# as "none yet" rather than as a fault, or the page shows an error on a
# perfectly healthy appliance.
curl -sk -b "$T/cj" "$BASE/api/m/vpn/overview" -o "$T/vpn.json"
check "the vpn overview answers" 200 "$(code -b "$T/cj" "$BASE/api/m/vpn/overview")"
ok "and says there is no tunnel rather than erroring" \
	"$(jget '"yes" if d.get("model") is None and not d.get("unavailable") else "no"' < "$T/vpn.json")"

# The band at the top of every page posts to these. Three modules shipped
# with /pending and neither of the others, so the band appeared, froze at
# its starting number and both buttons 404'd while the change stayed live.
# Asserted per module because the static check cannot see a route that is
# registered but unreachable.
for m in fw dns dhcp vpn net; do
	ok "the $m module answers confirm" \
		"$(code -b "$T/cj" -X POST "$BASE/api/m/$m/confirm" | grep -q 404 && echo no || echo yes)"
	ok "the $m module answers rollback" \
		"$(code -b "$T/cj" -X POST "$BASE/api/m/$m/rollback" | grep -q 404 && echo no || echo yes)"
done

echo
echo "a module is disabled and enabled without a restart"
# design/appliances.md, step 1. The broker records the choice, the master
# stops the daemon within about a second, the page and the proxy stop
# offering it, and nothing else restarts. Then back.
post_module() {
	curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
		-H "X-CSRF-Token: $CSRF" --data-binary "{\"enabled\":$2}" \
		"$BASE/api/modules/$1" -o "$T/modset.json"
}
wait_for() {
	i=0
	while [ $i -lt 40 ]; do
		eval "$1" && return 0
		i=$((i+1)); sleep 0.25
	done
	return 1
}
MASTER_BEFORE=$MASTER_PID
BROKER_BEFORE=$(pgrep -f "$T/bin/panel-brokerd" | head -1)

post_module net false
ok "a base module cannot be disabled" \
	"$(jget '"yes" if d.get("ok") is False and "base" in d.get("problem","") else "no"' < "$T/modset.json")"
post_module fw false
ok "nor the Firewall while Router needs it" \
	"$(jget '"yes" if d.get("ok") is False and "needed by Router" in d.get("problem","") else "no"' < "$T/modset.json")"
post_module dns false
ok "nor DNS on its own: it is part of Router" \
	"$(jget '"yes" if d.get("ok") is False and "part of Router" in d.get("problem","") else "no"' < "$T/modset.json")"

post_module vpn false
ok "disabling the VPN is accepted" "$(jget '"yes" if d.get("ok") and d.get("changed") else "no"' < "$T/modset.json")"
ok "its daemon stops and its socket goes" \
	"$(wait_for '[ ! -S "$T/run/mod/vpn.sock" ]' && echo yes || echo no)"
ok "the choice is recorded in the state file, with who made it" \
	"$(python3 -c 'import json,sys; e=json.load(open(sys.argv[1]))["modules"]["vpn"]; print("yes" if e["enabled"] is False and e["by"]=="admin" else "no")' "$T/db/modules/state.json" 2>/dev/null || echo no)"
curl -sk -b "$T/cj" "$BASE/api/modules" -o "$T/modules2.json"
check "the module list says it is disabled" "False" \
	"$(jget 'str([m for m in d["modules"] if m["id"]=="vpn"][0]["enabled"])' < "$T/modules2.json")"
check "its API answers not enabled" 409 "$(code -b "$T/cj" "$BASE/api/m/vpn/overview")"
check "its page is not served" 404 "$(code -b "$T/cj" "$BASE/modules/vpn/index.js")"
check "the other modules carry on" 200 "$(code -b "$T/cj" "$BASE/api/m/net/overview")"
ok "nothing restarted: the same master" \
	"$(kill -0 "$MASTER_BEFORE" 2>/dev/null && echo yes || echo no)"
check "and the same broker" "$BROKER_BEFORE" "$(pgrep -f "$T/bin/panel-brokerd" | head -1)"
ok "the master could read the module state" \
	"$(grep -q "cannot read the module state" "$T/log/master.log" && echo no || echo yes)"
ok "the master says why it stopped it" \
	"$(grep -q "module vpn disabled: stopped" "$T/log/master.log" && echo yes || echo no)"
curl -sk -b "$T/cj" "$BASE/api/audit?q=core.module" -o "$T/modaudit.json"
ok "the audit trail records who disabled it" \
	"$(jget '"yes" if any(e.get("action")=="core.module.disable" and e.get("target")=="vpn" for e in d.get("entries",[])) else "no"' < "$T/modaudit.json")"
ok "and so does the broker's own trail" \
	"$(grep -q '"verb":"core.modules.set".*disabled module vpn' "$T/log/audit.log" && echo yes || echo no)"

# A package that is not installed is a refusal that names it.
printf 'Package: wireguard-tools\nStatus: deinstall ok config-files\n\nPackage: dnsmasq\nStatus: install ok installed\n\nPackage: podman\nStatus: install ok installed\n\nPackage: btrfs-progs\nStatus: install ok installed\n\nPackage: gdisk\nStatus: install ok installed\n\nPackage: samba\nStatus: install ok installed\n\nPackage: samba-vfs-modules\nStatus: install ok installed\n\nPackage: wsdd2\nStatus: install ok installed\n\n' > "$T/dpkg-status"
post_module vpn true
ok "enabling is refused while wireguard-tools is not installed" \
	"$(jget '"yes" if d.get("ok") is False and "wireguard-tools" in d.get("problem","") else "no"' < "$T/modset.json")"
printf 'Package: wireguard-tools\nStatus: install ok installed\n\nPackage: dnsmasq\nStatus: install ok installed\n\nPackage: podman\nStatus: install ok installed\n\nPackage: btrfs-progs\nStatus: install ok installed\n\nPackage: gdisk\nStatus: install ok installed\n\nPackage: samba\nStatus: install ok installed\n\nPackage: samba-vfs-modules\nStatus: install ok installed\n\nPackage: wsdd2\nStatus: install ok installed\n\n' > "$T/dpkg-status"

post_module vpn true
ok "enabling the VPN is accepted" "$(jget '"yes" if d.get("ok") and d.get("changed") else "no"' < "$T/modset.json")"
# Immediately, not eventually: the call answers once the daemon is up, so
# a page that reads the list next finds it running rather than "not
# running" for the thirty seconds until the next recheck.
check "its daemon is answering as soon as enabling returns" 200 \
	"$(code -b "$T/cj" "$BASE/api/m/vpn/overview")"
check "and its page is served" 200 "$(code -b "$T/cj" "$BASE/modules/vpn/index.js")"
check "the socket has the group the master set" "$BG" "$(stat -c '%G' "$T/run/mod/vpn.sock" 2>/dev/null || echo '?')"

echo
echo "switching Router off and on (1.96.0)"
confirm_fw() {
	curl -sk -b "$T/cj" "$BASE/api/m/fw/pending" -o "$T/rtpend.json"
	curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
		--data-binary "$(jget 'json.dumps({"token": (d.get("pending") or {}).get("token","")})' < "$T/rtpend.json")" \
		"$BASE/api/m/fw/confirm" -o "$T/rtconfirm.json"
}
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"enabled":false}' "$BASE/api/modules/router" -o "$T/modset.json"
ok "switching Router off asks what the LAN port becomes" \
	"$(jget '"yes" if d.get("ok") is False and "LAN port" in d.get("problem","") else "no"' < "$T/modset.json")"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"enabled":false,"lan":"keep"}' "$BASE/api/modules/router" -o "$T/modset.json"
ok "and with the LAN port kept, it is switched off" \
	"$(jget '"yes" if d.get("ok") and d.get("changed") else "no"' < "$T/modset.json")"
ok "the base firewall is installed in the router's place" \
	"$(grep -q '^# panel-mode: host' "$T/etc/panel/nftables.conf" && ! grep -q masquerade "$T/etc/panel/nftables.conf" && echo yes || echo no)"
ok "dnsmasq is stopped, and kept from starting at boot" \
	"$([ -e "$T/db/dhcp/dnsmasq-off" ] && echo yes || echo no)"
ok "DNS and DHCP stop with it" \
	"$(wait_for '[ ! -S "$T/run/mod/dns.sock" ] && [ ! -S "$T/run/mod/dhcp.sock" ]' && echo yes || echo no)"
ok "and the change waits to be confirmed" \
	"$([ -e "$T/db/fw/pending.json" ] && echo yes || echo no)"
confirm_fw
ok "confirmed, it stays off" \
	"$([ ! -e "$T/db/fw/pending.json" ] && python3 -c 'import json,sys; print("yes" if json.load(open(sys.argv[1]))["modules"]["router"]["enabled"] is False else "no")' "$T/db/modules/state.json" || echo no)"
_mdns=silent
for _i in 1 2 3 4 5 6 7 8 9 10; do
	_mdns=$(mdns_ask)
	[ "$_mdns" = answered ] && break
	sleep 1
done
ok "a device that is not a router answers mDNS on its network" "$([ "$_mdns" = answered ] && echo yes || echo no)"
curl -sk -b "$T/cj" "$BASE/api/m/net/open" -o "$T/open2.json"
ok "the Network page reads it as a device that is not a router" \
	"$(jget '"yes" if d.get("router") is False and any(i.get("name")=="panel" for s in d.get("sides",[]) for i in s.get("items",[])) else "no"' < "$T/open2.json")"
curl -sk -b "$T/cj" "$BASE/api/m/net/sharing" -o "$T/sharing2.json"
ok "and has no sharing to offer" "$(jget '"yes" if d.get("router") is False else "no"' < "$T/sharing2.json")"
check "the panel answers throughout" 200 "$(code -b "$T/cj" "$BASE/api/modules")"

post_module router true
ok "switching Router on again is accepted" \
	"$(jget '"yes" if d.get("ok") and d.get("changed") else "no"' < "$T/modset.json")"
ok "its firewall comes back" \
	"$(grep -q '^# panel-mode: router' "$T/etc/panel/nftables.conf" && grep -q masquerade "$T/etc/panel/nftables.conf" && echo yes || echo no)"
ok "dnsmasq is started again" "$([ -e "$T/db/dhcp/dnsmasq-on" ] && echo yes || echo no)"
ok "and DNS and DHCP with it" \
	"$(wait_for '[ -S "$T/run/mod/dns.sock" ] && [ -S "$T/run/mod/dhcp.sock" ]' && echo yes || echo no)"
confirm_fw
ok "confirmed, it stays on" \
	"$([ ! -e "$T/db/fw/pending.json" ] && echo yes || echo no)"
# 1.97.0: the ports a device that is not a router can make its LAN.
curl -sk -b "$T/cj" "$BASE/api/modules/router/lan-ports" -o "$T/lanports.json"
ok "the ports that can become the LAN are listed, with 192.168.50.1 offered" \
	"$(jget '"yes" if d.get("default_addr") == "192.168.50.1" and isinstance(d.get("ports"), list) else "no"' < "$T/lanports.json")"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
	--data-binary '{"keep":true}' "$BASE/api/modules/router/wan-access" -o "$T/wanq.json"
ok "and with nothing asked, there is nothing to answer" \
	"$(jget '"yes" if d.get("ok") is False and "nothing to answer" in d.get("problem","") else "no"' < "$T/wanq.json")"

echo
echo "the published password has to be changed first"
# 1.92.2. The account above was made with `panel` before the panel ran.
curl -sk -c "$T/cjl" -X POST "$BASE/api/session" -H 'Content-Type: application/json' \
	-d '{"username":"liveadmin","password":"panel"}' -o "$T/llogin.json"
LCSRF=$(jget 'd["csrf"]' < "$T/llogin.json")
ok "the start flagged it: the sign-in says a new password is needed" \
	"$(jget '"yes" if d.get("user",{}).get("must_change_password") else "no"' < "$T/llogin.json")"
ok "the master logged which account" \
	"$(grep -q "liveadmin still use the published password" "$T/log/master.log" && echo yes || echo no)"
check "and until then the panel refuses it anything else" 403 "$(code -b "$T/cjl" "$BASE/api/modules")"
check "a module's page included" 403 "$(code -b "$T/cjl" "$BASE/api/m/sys/overview")"
curl -sk -b "$T/cjl" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $LCSRF" \
	--data-binary '{"current":"panel","new":"panel"}' "$BASE/api/session/password" -o "$T/lsame.json"
ok "changing it to itself is refused" "$(jget '"yes" if d.get("error") else "no"' < "$T/lsame.json")"
check "choosing a new one is accepted" 200 "$(code -b "$T/cjl" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $LCSRF" --data-binary '{"current":"panel","new":"one of my own"}' \
	"$BASE/api/session/password")"
check "and then the panel answers" 200 "$(code -b "$T/cjl" "$BASE/api/modules")"
check "the account with its own password was never held up" 200 "$(code -b "$T/cj" "$BASE/api/users")"

echo
echo "the event stream carries events"
# -m bounds the read: an SSE response never ends on its own, so without a
# limit this would hang rather than fail.
curl -sk -b "$T/cj" -N -m 8 "$BASE/api/events" > "$T/events.txt" 2>/dev/null || true
ok "a heartbeat arrives" \
	"$(grep -q 'core.heartbeat' "$T/events.txt" && echo yes || echo no)"

echo
echo "a killed module comes back"
# 0.93.0: a module that exits on exec is restarted for ever and the log fills
# with it. The supervisor's minimum backoff is a second, so this waits.
# -f for the same reason as in cleanup: -x cannot match a name this long.
# Scoped to this test's own libexec path so a panel running elsewhere on the
# machine is not caught by it.
pkill -f "$T/libexec/panel-mod-sys-linux" 2>/dev/null || true
i=0
while [ $i -lt 40 ]; do
	[ "$(code -b "$T/cj" "$BASE/api/m/sys/overview")" = 200 ] && break
	i=$((i+1)); sleep 0.25
done
check "the sys module answers again" 200 "$(code -b "$T/cj" "$BASE/api/m/sys/overview")"
# The supervisor logs "exited after ...: signal: terminated" for a killed
# child and "exited cleanly ...; restarting" for one that returned zero, so
# matching on "restarting" would only pass for the case this test does not
# exercise. What matters is that it noticed the exit at all -- a silent
# restart is how a crash loop hides.
ok "the master logged the exit" \
	"$(grep -q "mod-sys exited" "$T/log/master.log" && echo yes || echo no)"
ok "and started it again" \
	"$([ "$(grep -c "started mod-sys" "$T/log/master.log")" -ge 2 ] && echo yes || echo no)"

echo
echo "SSH accounts, turned off"
ADMIN_ID=$(curl -sk -b "$T/cj" "$BASE/api/users" | jget '[u["id"] for u in d["users"]][0]')
curl -sk -b "$T/cj" "$BASE/api/users/$ADMIN_ID/ssh" -o "$T/ssh.json"
ok "the account page is told SSH accounts are off, and why" \
	"$(jget '"yes" if d.get("available") is False and "ssh_accounts" in d.get("why","") else "no"' < "$T/ssh.json")"
curl -sk -b "$T/cj" "$BASE/api/broker/verbs" -o "$T/verbs.json"
ok "and the broker registered no SSH verbs" \
	"$(jget '"no" if any(v.get("name","").startswith("core.ssh.") for v in (d.get("verbs") or [])) else ("yes" if d.get("verbs") else "no")' < "$T/verbs.json")"

echo
echo "a change awaiting confirmation survives a broker restart"
# 1.92.6, open item 2 since 1.92.0: CommitManager.Recover existed and
# nothing called it, so a broker that restarted mid-window forgot the
# change -- installed for good, unconfirmed, with pending.json left behind.
# Committed here (the rule order from before the reorder above), then the
# broker is killed and the master starts another.
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" \
	--data-binary "$(jget 'json.dumps(d["model"])' < "$T/fw.json")" \
	"$BASE/api/m/fw/render" -o "$T/rrender.json"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" \
	--data-binary "$(python3 -c '
import json,sys
print(json.dumps({"body": json.load(open(sys.argv[1]))["body"],
	"model": json.load(open(sys.argv[2]))["model"], "window_sec": 600,
	"note": "before a broker restart"}))
' "$T/rrender.json" "$T/fw.json")" \
	"$BASE/api/m/fw/commit" -o "$T/rcommit.json"
ok "a change is committed and awaits confirmation" \
	"$(jget '"yes" if d.get("token") else "no"' < "$T/rcommit.json")"
RTOKEN=$(jget 'd.get("token","")' < "$T/rcommit.json")
BROKERS=$(grep -c "started brokerd" "$T/log/master.log")
pkill -f "$T/bin/panel-brokerd" 2>/dev/null || true
i=0
while [ $i -lt 40 ]; do
	[ "$(grep -c "started brokerd" "$T/log/master.log")" -gt "$BROKERS" ] &&
		[ "$(code -b "$T/cj" "$BASE/api/m/fw/pending")" = 200 ] && break
	i=$((i+1)); sleep 0.25
done
ok "the master started another broker" \
	"$([ "$(grep -c "started brokerd" "$T/log/master.log")" -gt "$BROKERS" ] && echo yes || echo no)"
curl -sk -b "$T/cj" "$BASE/api/m/fw/pending" -o "$T/rpend.json"
ok "the new broker still has the change pending, with the same token" \
	"$(python3 -c '
import json,sys
p=(json.load(open(sys.argv[1])).get("pending") or {})
print("yes" if p.get("token")==sys.argv[2] else "no")
' "$T/rpend.json" "$RTOKEN")"
ok "and says it resumed waiting" \
	"$(grep -q "fw: resumed waiting on a commit" "$T/log/master.log" && echo yes || echo no)"
curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' \
	-H "X-CSRF-Token: $CSRF" --data-binary "{\"token\":\"$RTOKEN\"}" \
	"$BASE/api/m/fw/confirm" -o "$T/rconfirm.json"
ok "and it can be confirmed there" \
	"$([ ! -e "$T/db/fw/pending.json" ] && jget '"yes" if d.get("ok", True) and not d.get("error") else "no"' < "$T/rconfirm.json" || echo no)"
# What became of it is a line on the Activity card: seen by the new broker,
# after the old one went (1.100.0).
_kept=no
for _i in 1 2 3 4 5 6 7 8 9 10; do
	curl -sk -b "$T/cj" "$BASE/api/home" -o "$T/home3.json"
	[ "$(jget '"yes" if any(r["name"] == "Firewall rules changed and kept" for r in d["cards"]["core/activity"]["list"]["rows"]) else "no"' < "$T/home3.json")" = yes ] && { _kept=yes; break; }
	sleep 0.5
done
ok "the change kept is a line on the Activity card" "$_kept"

echo
echo "containers"
# 1.107.0: the Containers module, switched on, lists what Podman runs and
# acts on the panel's own containers only, through their units; switched
# off, it stops nothing (a module whose container it is does that).
post_module containers true
ok "switching Containers on is accepted" "$(jget '"yes" if d.get("ok") else "no"' < "$T/modset.json")"
ok "its daemon starts" "$(wait_for '[ -S "$T/run/mod/containers.sock" ]' && echo yes || echo no)"
check "its page is served" 200 "$(code -b "$T/cj" "$BASE/modules/containers/index.js")"
if [ -n "$PODMAN_PID" ]; then
	ctstate() {
		curl -sk -b "$T/cj" "$BASE/api/m/containers/overview" -o "$T/ct.json" || true
		jget "([c['state']+'/'+c.get('module','') for c in d.get('containers',[]) if c['name']=='$1'] or ['gone'])[0]" < "$T/ct.json"
	}
	wait_for '[ "$(ctstate panel-smoke-ours)" = running/smoke ]' >/dev/null || true
	check "it lists the panel's container as the panel's" "running/smoke" "$(ctstate panel-smoke-ours)"
	check "and another as nobody's" "running/" "$(ctstate panel-smoke-other)"
	ok "with Podman's version" "$(jget '"yes" if d.get("podman") else "no"' < "$T/ct.json")"
	ctact() {
		curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
			--data-binary "{\"name\":\"$1\",\"action\":\"$2\"}" "$BASE/api/m/containers/action" -o "$T/ctact.json" || true
	}
	ctact panel-smoke-other stop
	ok "a container the panel did not make is left alone" \
		"$(jget '"yes" if d.get("ok") is False and "not made by the panel" in d.get("problem","") else "no"' < "$T/ctact.json")"
	ctact panel-smoke-ours stop
	ok "the panel's own is stopped, through its unit" "$(jget '"yes" if d.get("ok") else "no"' < "$T/ctact.json")"
	wait_for '[ "$(ctstate panel-smoke-ours)" != running/smoke ]' >/dev/null || true
	check "and is seen stopped" "exited/smoke" "$(ctstate panel-smoke-ours)"
	ctact panel-smoke-ours start
	wait_for '[ "$(ctstate panel-smoke-ours)" = running/smoke ]' >/dev/null || true
	check "and started again" "running/smoke" "$(ctstate panel-smoke-ours)"
	post_module containers false
	ok "switching Containers off is accepted" "$(jget '"yes" if d.get("ok") else "no"' < "$T/modset.json")"
	ok "and stops no container" \
		"$(podman inspect -f '{{.State.Running}}' panel-smoke-ours panel-smoke-other 2>/dev/null | grep -c true | grep -qx 2 && echo yes || echo no)"
	post_module containers true
	wait_for '[ -S "$T/run/mod/containers.sock" ]' >/dev/null || true
else
	echo "  --    no Podman here (or not root): the container checks were not run"
fi

echo
echo "apps"
# 1.109.0 (Media at 1.108.0): Apps is installed and switched on; Jellyfin is
# installed from its catalogue -- set up by the installer and started --
# connected with a password used once, shows what plays and pauses it,
# changes its folder, opens 8096 to the LAN only, and is removed with its
# data. Syncthing is installed with its password, which the panel sets
# with Syncthing's own key; its ports open only then. Both are stand-ins
# (see above), trusted as certified (PANEL_TEST_APPS_TRUST).
if [ -n "$MEDIA_LIB" ]; then
	mjob() { curl -sk -b "$T/cj" "$BASE/api/modules/job" -o "$T/mjob.json" || true; jget 'd["job"]["state"]' < "$T/mjob.json"; }
	steps() { jget '"|".join(s["text"] for s in d["job"]["steps"])' < "$T/mjob.json"; }
	mcall() {
		curl -sk -b "$T/cj" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
			--data-binary "$2" "$BASE/$1" -o "$T/mp.json" || true
	}
	accepted() { jget '"yes" if d.get("ok") else "no: %s" % d' < "$T/mp.json"; }
	jfstate() { curl -s "$JF/_state" | python3 -c "import json,sys; d=json.load(sys.stdin); print($1)" 2>/dev/null || echo ""; }
	ststate() { curl -s "$ST/_state" | python3 -c "import json,sys; d=json.load(sys.stdin); print($1)" 2>/dev/null || echo ""; }
	cat_() { curl -sk -b "$T/cj" "$BASE/api/m/apps/catalogue" -o "$T/mo.json" || true; jget "$1" < "$T/mo.json"; }
	app() { cat_ "[a for a in d.get('apps',[]) if a['id']=='$1'][0].get('$2')"; }
	nft() { grep -q "$1" "$T/etc/panel/nftables.conf" && echo yes || echo no; }

	mcall api/modules/apps/install '{"source":"internet"}'
	ok "installing Apps is accepted" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and it finishes, switching Apps on" "done Checking what is needed|Enabling Self-hosted" "$(mjob) $(steps)"
	curl -sk -b "$T/cj" "$BASE/api/modules" -o "$T/modules.json" || true
	check "Containers came on with it" "True True" \
		"$(jget '" ".join(str(m.get("enabled")) for m in sorted(d["modules"], key=lambda m: m["id"]) if m["id"] in ("apps","containers"))' < "$T/modules.json")"
	ok "its daemon starts" "$(wait_for '[ -S "$T/run/mod/apps.sock" ]' && echo yes || echo no)"
	check "its page is served" 200 "$(code -b "$T/cj" "$BASE/modules/apps/index.js")"
	wait_for '[ "$(app jellyfin offered)" = True ]' >/dev/null || true
	check "the catalogue offers Jellyfin and Syncthing, neither installed" "True False True False" \
		"$(app jellyfin offered) $(app jellyfin installed) $(app syncthing offered) $(app syncthing installed)"
	ok "and lists the disks" "$(cat_ '"yes" if d.get("disks") else "no"')"

	mcall api/m/apps/install '{"id":"jellyfin","folders":{"media":"/etc"}}'
	ok "/etc cannot be Jellyfin's folder" "$(jget '"yes" if d.get("ok") is False else "no"' < "$T/mp.json")"
	mcall api/m/apps/install '{"id":"jellyfin"}'
	ok "installing Jellyfin is accepted" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and it finishes: set up, then started" "done Downloading and setting up Jellyfin 12.1|Starting Jellyfin" "$(mjob) $(steps)"
	U="$T/units/panel-jellyfin.service"
	ok "the installer wrote Jellyfin's unit, marked as the panel's" \
		"$(head -1 "$U" 2>/dev/null | grep -q '^# Written by the panel' && echo yes || echo no)"
	ok "running it as nobody, with the folder read-only at /media" \
		"$(grep -q -- "--user $(id -u nobody):$(id -g nobody) " "$U" && grep -q -- "--volume $MEDIA_LIB/films:/media:ro " "$U" && echo yes || echo no)"
	ok "labelled as the Apps module's" "$(grep -q -- '--label io.panel.module=apps ' "$U" && echo yes || echo no)"
	ok "the folder was made" "$([ -d "$MEDIA_LIB/films" ] && echo yes || echo no)"
	check "Jellyfin's own directories are its account's" nobody "$(stat -c %U "$T/apps/jellyfin/config" 2>/dev/null)"
	ok "systemd was told of the unit" "$(grep -qx daemon-reload "$T/log/installer-systemctl.log" 2>/dev/null && echo yes || echo no)"
	ok "and it was started" \
		"$(grep -q 'enable --now panel-jellyfin.service' "$T/log/apps-systemctl.log" 2>/dev/null && echo yes || echo no)"
	check "the page sees it installed, on, running and answering, not yet connected" "True True active True False" \
		"$(app jellyfin installed) $(app jellyfin on) $(app jellyfin unit) $(app jellyfin answering) $(cat_ "[a for a in d['apps'] if a['id']=='jellyfin'][0]['addon_state']['connected']")"
	# Home's Apps card (1.167.0): one installed, on and answering.
	curl -sk -b "$T/cj" "$BASE/api/m/apps/cards?ids=apps" -o "$T/apps-cards.json" || true
	check "Home's Apps card counts it running" "1 1 0 good" \
		"$(jget '" ".join(str(int(d["cards"]["apps"]["facts"].get(k, 0))) for k in ("installed", "running", "failing")) + " " + d["cards"]["apps"]["level"]' < "$T/apps-cards.json")"
	wait_for 'grep -q "dport 8096" "$T/etc/panel/nftables.conf"' >/dev/null || true
	ok "once the panel has seen Jellyfin has its administrator, 8096 is open on the LAN" "$(nft 'iifname "eth1" tcp dport 8096')"
	ok "and 7359, where its apps find it" "$(nft 'iifname "eth1" udp dport 7359')"
	# This VPN has no tunnel of its own to the house: nothing on wg0.
	ok "and on no other side" \
		"$(grep 'dport 8096' "$T/etc/panel/nftables.conf" | grep -vq 'iifname "eth1"' && echo no || echo yes)"

	mcall api/m/apps/jellyfin/connect '{"username":"admin","password":"wrong"}'
	ok "a wrong Jellyfin password is refused" "$(jget '"yes" if d.get("ok") is False else "no"' < "$T/mp.json")"
	mcall api/m/apps/jellyfin/connect "{\"username\":\"admin\",\"password\":\"$JF_PASS\"}"
	ok "an administrator's password makes a key" "$(accepted)"
	check "the key is root's alone, where Media kept it" 600 "$(stat -c %a "$T/db/media/jellyfin.json" 2>/dev/null)"
	check "Jellyfin has the key, and no sign-in is left" "1 0" "$(jfstate '"%d %d" % (d["keys"], d["signed_in"])')"
	ok "the password is in no file of the panel's" \
		"$(grep -rqF "$JF_PASS" "$T/db" "$T/log" "$T/etc" 2>/dev/null && echo no || echo yes)"
	curl -sk -b "$T/cj" "$BASE/api/m/apps/sessions" -o "$T/ms.json" || true
	check "what is playing" "Heat on Living room" \
		"$(jget '" ".join(s["title"]+" on "+s["device"] for s in d["sessions"] if s["playing"])' < "$T/ms.json")"
	mcall api/m/apps/command '{"session":"s1","command":"pause"}'
	ok "pausing it is sent" "$(accepted)"
	check "Jellyfin was told" "s1 Pause" "$(jfstate '",".join(d["commands"] or [])')"
	mcall api/m/apps/command '{"session":"s1","command":"seek"}'
	ok "a command the panel does not send is refused" "$(jget '"yes" if d.get("ok") is False else "no"' < "$T/mp.json")"

	mcall api/m/apps/folders '{"id":"jellyfin","folders":{"media":"/etc"}}'
	ok "/etc cannot be the folder later either" "$(jget '"yes" if d.get("ok") is False else "no"' < "$T/mp.json")"
	mcall api/m/apps/folders "{\"id\":\"jellyfin\",\"folders\":{\"media\":\"$MEDIA_LIB/more\"}}"
	ok "another folder is accepted" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and the unit is rewritten with it" "done $MEDIA_LIB/more" \
		"$(mjob) $(cat_ "[a for a in d['apps'] if a['id']=='jellyfin'][0]['folders_now']['media']")"
	ok "the old folder is left as it was" "$([ -d "$MEDIA_LIB/films" ] && echo yes || echo no)"

	echo
	echo "nas"
	# 1.115.0: NAS installed; the disks read from this run's machine ($N);
	# the ext4 partition used as it is, as films; Jellyfin's own data moved
	# onto it through the installer, the old copy kept, then moved back
	# onto that old copy and the disk's removed; and the disk ejected once
	# nothing is on it.
	nas_() { curl -sk -b "$T/cj" "$BASE/api/m/nas/state" -o "$T/nas.json" || true; jget "$1" < "$T/nas.json"; }
	mcall api/modules/nas/install '{"source":"internet"}'
	ok "installing NAS is accepted" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and it finishes, switching NAS on" "done Enabling NAS" "$(mjob) $(jget 'd["job"]["steps"][-1]["text"]' < "$T/mjob.json")"
	ok "its daemon starts" "$(wait_for '[ -S "$T/run/mod/nas.sock" ]' && echo yes || echo no)"
	check "its page is served" 200 "$(code -b "$T/cj" "$BASE/modules/nas/index.js")"
	check "it sees the SD card the machine runs from, and the USB disk" "mmcblk0:True sdx:False" \
		"$(nas_ '" ".join("%s:%s" % (x["name"], x["system"]) for x in d["disks"])')"
	check "and offers the USB disk's partition, named from its label" "True films" \
		"$(nas_ '[p for x in d["disks"] for p in x["parts"] if p["name"]=="sdx1"][0].get("can_mount")') $(nas_ '[p for x in d["disks"] for p in x["parts"] if p["name"]=="sdx1"][0].get("suggest")')"
	mcall api/m/nas/format '{"disk":"mmcblk0","typed":"mmcblk0","name":"sd"}'
	ok "the SD card is never formatted" "$(jget '"yes" if d.get("ok") is False and "runs from" in d.get("problem","") else "no"' < "$T/mp.json")"
	mcall api/m/nas/mount '{"part":"sdx1","name":"films"}'
	ok "using it as it is is accepted" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and it finishes" done "$(mjob)"
	ok "the installer wrote its unit, by its UUID, at the mount root" \
		"$(grep -qx "What=/dev/disk/by-uuid/films-uuid" "$T/units/srv-films.mount" && grep -qx "Where=$NAS_MOUNTS/films" "$T/units/srv-films.mount" && echo yes || echo no)"
	ok "and systemd was asked to mount it" "$(grep -qx "enable --now srv-films.mount" "$T/log/nas-systemctl.log" && echo yes || echo no)"
	check "the page sees it mounted, ext4, nothing on it" "True ext4 []" \
		"$(nas_ '[m for m in d["mounts"] if m["name"]=="films"][0]["mounted"]') $(nas_ '[m for m in d["mounts"] if m["name"]=="films"][0]["fstype"]') $(nas_ '[m for m in d["mounts"] if m["name"]=="films"][0]["apps"]')"
	check "the Apps page offers it" "films True True" \
		"$(cat_ '" ".join("%s %s %s" % (x["name"], x["mounted"], x["writable"]) for x in d["nas_disks"])')"

	mcall api/m/apps/move '{"id":"jellyfin","disk":"films"}'
	ok "moving Jellyfin's own data to it is accepted" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and it finishes" done "$(mjob)"
	JD="$NAS_MOUNTS/films/panel-apps/jellyfin"
	check "its unit runs it from there" "$JD" "$(app jellyfin data_now)"
	ok "with its directories, still its account's" "$([ "$(stat -c %U "$JD/config" 2>/dev/null)" = nobody ] && echo yes || echo no)"
	ok "the old copy is kept, and listed" \
		"$([ -d "$T/apps/jellyfin/config" ] && [ "$(cat_ '[c["path"] for c in d["old_copies"]]')" = "['$T/apps/jellyfin']" ] && echo yes || echo no)"
	mcall api/m/nas/eject '{"name":"films"}'
	ok "the disk is not ejected while Jellyfin keeps its data there" \
		"$(jget '"yes" if d.get("ok") is False and "Jellyfin keeps its data on films" in d.get("problem","") else "no"' < "$T/mp.json")"
	mcall api/m/apps/move '{"id":"jellyfin"}'
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "moved back home, onto its old copy" "done $T/apps/jellyfin ['$JD']" \
		"$(mjob) $(app jellyfin data_now) $(cat_ '[c["path"] for c in d["old_copies"]]')"
	mcall api/m/apps/drop "{\"id\":\"jellyfin\",\"path\":\"$JD\"}"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and the disk's copy removed when asked" "done no []" \
		"$(mjob) $([ -e "$JD" ] && echo yes || echo no) $(cat_ '[c["path"] for c in d["old_copies"]]')"
	# Shares (1.116.0): a folder on it shared with admin, who signs in to it
	# with the panel's own password -- whose hash panel-api sends the broker.
	mcall api/m/nas/share "{\"name\":\"Films\",\"path\":\"$NAS_MOUNTS/films/Shared\",\"access\":{\"admin\":\"write\"}}"
	ok "sharing a folder on it is accepted" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and it finishes: the folder made, and shared" "done Making $NAS_MOUNTS/films/Shared ready to share|Sharing it as Films" "$(mjob) $(steps)"
	ok "the folder was made, the share account's" "$([ "$(stat -c %U "$NAS_MOUNTS/films/Shared" 2>/dev/null)" = nobody ] && echo yes || echo no)"
	i=0; while [ $i -lt 80 ] && ! grep -q '^nas-admin:1600:' "$T/db/nas/smbpasswd" 2>/dev/null; do sleep 0.5; i=$((i+1)); done
	ok "admin's share password reached Samba's password file, from panel-api" \
		"$(grep -Eq '^nas-admin:1600:X{32}:[0-9A-F]{32}:' "$T/db/nas/smbpasswd" 2>/dev/null && echo yes || echo no)"
	ok "and no password is in it" "$(grep -qF "$PASSWORD" "$T/db/nas/smbpasswd" "$T/samba/smb.conf" 2>/dev/null && echo no || echo yes)"
	ok "Samba is configured with the share, for admin to change" \
		"$(grep -q '^\[Films\]$' "$T/samba/smb.conf" && grep -q "path = $NAS_MOUNTS/films/Shared" "$T/samba/smb.conf" && grep -q 'write list = nas-admin' "$T/samba/smb.conf" && echo yes || echo no)"
	if command -v testparm >/dev/null 2>&1; then
		ok "and Samba reads it" "$(testparm -s "$T/samba/smb.conf" >/dev/null 2>&1 && echo yes || echo no)"
	fi
	ok "Samba and wsdd were started" "$(grep -q 'enable --now smbd' "$T/log/nas-svc.log" && grep -q 'enable --now wsdd2.service' "$T/log/nas-svc.log" && echo yes || echo no)"
	wait_for 'grep -q "dport 445" "$T/etc/panel/nftables.conf"' >/dev/null || true
	ok "and 445 is open on the LAN" "$(nft 'iifname "eth1" tcp dport 445')"
	check "the page lists it, and admin as able to sign in" "Films True" \
		"$(nas_ '[s["name"] for s in d["shares"]][0]') $(nas_ '[a["share_password"] for a in d["accounts"] if a["name"]=="admin"][0]')"
	# An account for shares only (1.119.0): in panel-api's database, sent to
	# the broker with the others, marked; Samba knows it as nas-<name>.
	mcall api/share-accounts '{"name":"tv","note":"Living-room TV","password":"tv-share-pw-1"}'
	ok "an account for shares only is added" "$(jget '"yes" if d.get("ok") is True else "no"' < "$T/mp.json")"
	# Samba knows the accounts a share is given to: Films, to read.
	i=0; while [ $i -lt 40 ] && [ "$(nas_ '[a["share_only"] for a in d["accounts"] if a["name"]=="tv"][0]')" != True ]; do sleep 0.5; i=$((i+1)); done
	mcall api/m/nas/share "{\"name\":\"Films\",\"was\":\"Films\",\"path\":\"$NAS_MOUNTS/films/Shared\",\"access\":{\"admin\":\"write\",\"tv\":\"read\"}}"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	i=0; while [ $i -lt 80 ] && ! grep -q '^nas-tv:' "$T/db/nas/smbpasswd" 2>/dev/null; do sleep 0.5; i=$((i+1)); done
	ok "and reaches Samba's password file" "$(grep -Eq '^nas-tv:[0-9]+:X{32}:[0-9A-F]{32}:' "$T/db/nas/smbpasswd" 2>/dev/null && echo yes || echo no)"
	check "the page lists it as one for shares only" "True" "$(nas_ '[a["share_only"] for a in d["accounts"] if a["name"]=="tv"][0]')"
	check "a panel account cannot then be given its name" 409 \
		"$(code -b "$T/cj" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' -X POST -d '{"username":"tv","password":"a long enough pass 1","roles":["auditor"]}' "$BASE/api/users")"
	mcall api/share-accounts/tv '{"action":"remove"}'
	i=0; while [ $i -lt 80 ] && grep -q '^nas-tv:' "$T/db/nas/smbpasswd" 2>/dev/null; do sleep 0.5; i=$((i+1)); done
	ok "removed, it is gone from Samba too" "$(grep -q '^nas-tv:' "$T/db/nas/smbpasswd" 2>/dev/null && echo no || echo yes)"
	ok "and from the share" "$(grep -q 'nas-tv' "$T/samba/smb.conf" && echo no || echo yes)"
	# Home's Disks card (1.119.0): films, ext4, all well.
	curl -sk -b "$T/cj" "$BASE/api/home" -o "$T/home-nas.json" || true
	ok "Home offers the Disks card" "$(jget '"yes" if "nas/disks" in [e["key"] for e in d["catalog"]] else "no"' < "$T/home-nas.json")"
	# And its Shares card (1.167.0): one share, its figures for Home's tile.
	ok "Home offers the Shares card" "$(jget '"yes" if "nas/shares" in [e["key"] for e in d["catalog"]] else "no"' < "$T/home-nas.json")"
	# Who is using the shares, for the NAS page (1.168.0): a list, nobody here.
	curl -sk -b "$T/cj" "$BASE/api/m/nas/sessions" -o "$T/nas-who.json" || true
	check "the NAS page reads who is using the shares" "admin 192.168.1.5 Films" \
		"$(jget '" ".join([d["sessions"][0]["user"], d["sessions"][0]["machine"]] + d["sessions"][0]["shares"])' < "$T/nas-who.json")"
	# Not for an account that may not see the NAS: the auditor (since 1.171.0 the household may look, decision 304).
	curl -sk -b "$T/cj" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' -X POST \
		-d '{"username":"hhonly","password":"a long enough pass 2","roles":["auditor"]}' "$BASE/api/users" -o /dev/null || true
	curl -sk -c "$T/cjh" -X POST "$BASE/api/session" -H 'Content-Type: application/json' \
		-d '{"username":"hhonly","password":"a long enough pass 2"}' -o /dev/null || true
	check "nor who is on them for an account that may not see the NAS" 403 "$(code -b "$T/cjh" "$BASE/api/m/nas/sessions")"
	# The household (1.171.0, decisions 304-306): looks, and the real module refuses what it would change.
	curl -sk -b "$T/cj" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' -X POST \
		-d '{"username":"hhlooks","password":"a long enough pass 3","roles":["household"]}' "$BASE/api/users" -o /dev/null || true
	HHCSRF=$(curl -sk -c "$T/cjl" -X POST "$BASE/api/session" -H 'Content-Type: application/json' \
		-d '{"username":"hhlooks","password":"a long enough pass 3"}' | jget 'd.get("csrf", "")')
	check "the household sees who is on the shares" 200 "$(code -b "$T/cjl" "$BASE/api/m/nas/sessions")"
	check "and may not share a folder" 403 "$(code -b "$T/cjl" -H "X-CSRF-Token: $HHCSRF" -H 'Content-Type: application/json' -X POST -d '{"name":"x","path":"/srv/x"}' "$BASE/api/m/nas/share")"
	check "nor read the audit trail" 403 "$(code -b "$T/cjl" "$BASE/api/audit")"
	curl -sk -b "$T/cj" "$BASE/api/m/nas/cards?ids=disks,shares" -o "$T/nas-cards.json" || true
	check "its figures: one share, one person on it, one disk and its size" "1 1 1 yes" \
		"$(jget '"%d %d %d %s" % (d["cards"]["shares"]["facts"]["shares"], d["cards"]["shares"]["facts"]["people"], d["cards"]["disks"]["facts"]["disks"], "yes" if d["cards"]["disks"]["facts"].get("bytes", 0) > 0 else "no")' < "$T/nas-cards.json")"
	mcall api/m/nas/eject '{"name":"films"}'
	ok "the disk is not ejected while a folder on it is shared" \
		"$(jget '"yes" if d.get("ok") is False and "share Films" in d.get("problem","") else "no"' < "$T/mp.json")"
	mcall api/m/nas/share/remove '{"name":"Films"}'
	ok "stopping the share is accepted" "$(accepted)"
	ok "Samba is stopped with the last share gone" "$(grep -q 'disable --now smbd' "$T/log/nas-svc.log" && echo yes || echo no)"
	ok "the folder is left as it was" "$([ -d "$NAS_MOUNTS/films/Shared" ] && echo yes || echo no)"
	rmdir "$NAS_MOUNTS/films/Shared" 2>/dev/null || true
	mcall api/m/nas/eject '{"name":"films"}'
	ok "then it is ejected" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "its unit gone, and unmounted" "done no no" \
		"$(mjob) $([ -e "$T/units/srv-films.mount" ] && echo yes || echo no) $(grep -q " $NAS_MOUNTS/films " "$N/proc/self/mountinfo" && echo yes || echo no)"
	mcall api/modules/nas/remove '{"confirm":"nas"}'
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and NAS is removed" done "$(mjob)"

	mcall api/m/apps/install '{"id":"syncthing"}'
	ok "Syncthing is not installed without its password" "$(jget '"yes" if d.get("ok") is False and "password" in d.get("problem","") else "no"' < "$T/mp.json")"
	mcall api/m/apps/install "{\"id\":\"syncthing\",\"account\":{\"user\":\"anna\",\"password\":\"$ST_PASS\"}}"
	ok "installing Syncthing with its password is accepted" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and it finishes: set up, started, its password set" \
		"done Downloading and setting up Syncthing 2.1.5|Starting Syncthing|Setting the password of Syncthing's web page" "$(mjob) $(steps)"
	check "Syncthing has the name and the password" "anna True" \
		"$(ststate 'd["user"]') $(curl -s "$ST/_check?password=$ST_PASS" | jget 'd["ok"]')"
	ok "its folder is its account's to write" \
		"$([ "$(stat -c %U "$MEDIA_LIB/sync" 2>/dev/null)" = nobody ] && grep -q -- "--volume $MEDIA_LIB/sync:/var/syncthing/Sync " "$T/units/panel-syncthing.service" && echo yes || echo no)"
	ok "the password is in no file of the panel's" \
		"$(grep -rqF "$ST_PASS" "$T/db" "$T/log" "$T/etc" 2>/dev/null && echo no || echo yes)"
	wait_for 'grep -q "dport 8384" "$T/etc/panel/nftables.conf"' >/dev/null || true
	ok "its web page, sync and discovery ports are open on the LAN" \
		"$([ "$(nft 'iifname "eth1" tcp dport 8384')$(nft 'iifname "eth1" tcp dport 22000')$(nft 'iifname "eth1" udp dport 22000')$(nft 'iifname "eth1" udp dport 21027')" = yesyesyesyes ] && echo yes || echo no)"
	mcall api/m/apps/stop '{"id":"syncthing"}'
	ok "stopping Syncthing is accepted" "$(accepted)"
	ok "it was stopped" "$(grep -q 'disable --now panel-syncthing.service' "$T/log/apps-systemctl.log" && echo yes || echo no)"
	wait_for '! grep -q "dport 8384" "$T/etc/panel/nftables.conf"' >/dev/null || true
	ok "and its ports shut, Jellyfin's left open" "$([ "$(nft 'dport 8384')$(nft 'dport 8096')" = noyes ] && echo yes || echo no)"
	check "the page says it is off" False "$(app syncthing on)"

	mcall api/modules/containers/remove '{"confirm":"containers"}'
	ok "Containers cannot be removed while an app is installed" "$(jget '"yes" if d.get("ok") is False and "Self-hosted is installed" in d.get("problem","") else "no"' < "$T/mp.json")"
	mcall api/modules/apps/remove '{"confirm":"apps"}'
	ok "nor can Apps" "$(jget '"yes" if d.get("ok") is False and "remove it on the Self-hosted page first" in d.get("problem","") else "no"' < "$T/mp.json")"

	mcall api/m/apps/remove '{"id":"jellyfin","purge":true,"confirm":"jellyfin"}'
	ok "removing Jellyfin, with its data, is accepted" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "and it finishes" done "$(mjob)"
	ok "its unit and data are gone" "$([ ! -e "$U" ] && [ ! -e "$T/apps/jellyfin" ] && echo yes || echo no)"
	ok "the panel's key is gone, here and in Jellyfin" \
		"$([ ! -e "$T/db/media/jellyfin.json" ] && [ "$(jfstate 'd["keys"]')" = 0 ] && echo yes || echo no)"
	ok "the folders are left" "$([ -d "$MEDIA_LIB/films" ] && [ -d "$MEDIA_LIB/more" ] && echo yes || echo no)"
	wait_for '! grep -q "dport 8096" "$T/etc/panel/nftables.conf"' >/dev/null || true
	ok "8096 and 7359 are closed again" "$(grep -q 'dport \(8096\|7359\)' "$T/etc/panel/nftables.conf" && echo no || echo yes)"
	mcall api/m/apps/remove '{"id":"syncthing","purge":true,"confirm":"syncthing"}'
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "Syncthing is removed too" "done no" "$(mjob) $([ -e "$T/units/panel-syncthing.service" ] && echo yes || echo no)"
	mcall api/modules/apps/remove '{"confirm":"apps","purge":true}'
	ok "and then Apps can be removed" "$(accepted)"
	wait_for '[ "$(mjob)" != running ]' >/dev/null || true
	check "which finishes" done "$(mjob)"
else
	echo "  --    no folder of this run's own could be made under /srv: the Apps checks were not run"
fi

echo
echo "one signal stops everything"
# 0.96.1: panel-api serves two http.Servers and shut down one, so it never
# exited and the supervisor killed it after its grace period -- which the
# init reported as "1 process refused to stop". The number here is the point: the
# grace period is ten seconds, so anything near that means it was killed
# rather than having stopped.
START=$(date +%s%N)
kill -TERM "$MASTER_PID" 2>/dev/null || true
i=0
while [ $i -lt 60 ]; do
	kill -0 "$MASTER_PID" 2>/dev/null || break
	i=$((i+1)); sleep 0.25
done
END=$(date +%s%N)
STOP_MS=$(( (END - START) / 1000000 ))

if kill -0 "$MASTER_PID" 2>/dev/null; then
	printf '  FAIL  the master exited (still running after 15s)\n'; fail=$((fail+1))
	kill -9 "$MASTER_PID" 2>/dev/null || true
else
	printf '  ok    the master exited (%sms)\n' "$STOP_MS"; pass=$((pass+1))
fi
ok "it stopped rather than being killed (under 5s)" \
	"$([ "$STOP_MS" -lt 5000 ] && echo yes || echo no)"
ok "the grace period was not needed" \
	"$(grep -q 'grace period elapsed' "$T/log/master.log" && echo no || echo yes)"

sleep 1
for p in panel-brokerd panel-api panel-mod-net-linux panel-mod-sys-linux; do
	ok "$p stopped" "$(pgrep -f "$T/.*$p" >/dev/null 2>&1 && echo no || echo yes)"
done
ok "nothing still answers on the port" \
	"$([ "$(code "$BASE/api/health")" = 000 ] && echo yes || echo no)"
MASTER_PID=

# Every path a daemon took from panel.conf is this test's own (1.145.7;
# HANDOVER item 7). restore_dir, blocklist_dir, wg_state_dir and others
# fell back to /var/db/panel and /etc, so a run wrote to the machine
# running it, and a restore snapshot left there failed the next run. The
# daemons write what they read to $T/log/conf.trace (internal/conf); a
# new key defaulting to a system path fails here until it is given one in
# $T above, or is added below with the reason it may stay.
echo
echo "the paths the daemons used"
ok "the daemons said which keys they read" \
	"$([ "$(wc -l < "$T/log/conf.trace" 2>/dev/null || echo 0)" -gt 50 ] && echo yes || echo no)"
OUTSIDE=$(awk -F'\t' -v t="$T/" '$2 ~ /^\// && index($2, t) != 1 {print $1 "\t" $2}' "$T/log/conf.trace" 2>/dev/null |
	sort -u | while IFS="$(printf '\t')" read -r k v; do
		case "$k" in
		apps_resolv_conf|debian_keyring) continue ;; # only read: the containers' resolv.conf, apt's keys
		esac
		[ -f "$v" ] && [ -x "$v" ] && continue # a program it runs
		printf '%s=%s ' "$k" "$v"
	done)
check "every path the daemons used is this test's own" "" "$OUTSIDE"

echo
echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
