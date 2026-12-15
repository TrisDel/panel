#!/bin/sh
# Build a bootable Debian image with the panel on it.
#
# Produces a live ISO: it boots, runs from RAM, and installs nothing. The
# installer is inside it, so the same image can be used to look at a machine
# and then to commit to it -- which is the order that makes sense when the
# first question is whether the hardware works at all.
#
# # WHAT HAS BEEN RUN, AND WHERE
#
# It cannot be built in the development container -- Debian's mirrors are
# refused there -- so every build of it has happened on the operator's
# Debian machine, and faults have been found by running it: the usage text
# (1.75.1), missing Realtek firmware (1.76.2), a DHCP client that was not in
# the image (1.76.x), the uplink never getting an address (1.80.0). It has
# booted on the GK41 and in qemu.
#
# What the container CAN check, it does: this file parses under dash, and
# the first-boot setup script it writes is run with stub commands by
# scripts/image-setup-check.sh. Anything that needs a real kernel, a real
# NIC or real firmware is only ever verified on the machine.
#
# # WHERE TO RUN IT
#
# On Debian, as root, with network. It needs debootstrap, squashfs-tools,
# xorriso and grub for both firmware styles. The build host's architecture
# must match ARCH, because debootstrap runs the target's own dpkg.
#
#   apt install debootstrap squashfs-tools xorriso grub-common grub-pc-bin \
#               grub-efi-amd64-bin mtools dosfstools debian-archive-keyring
#
# The script checks all of these before it starts and prints the apt line
# for whatever is missing, so this comment is a convenience rather than
# something anybody has to find.
#
# # USAGE
#
#   sh scripts/debian-image.sh dist/panel-1.74.2-linux-amd64.tar.gz
#
set -eu

RELEASE=${1:-}
SUITE=${SUITE:-trixie}
ARCH=${ARCH:-amd64}
MIRROR=${MIRROR:-http://deb.debian.org/debian}

# FIRMWARE=nonfree (the default) or free.
#
# Non-free firmware is INCLUDED, and that is a reversal. The first version
# left it out on the reasoning that shipping it is a licensing decision
# rather than a default.
#
# Debian itself decided otherwise. Since bookworm the official installer
# images carry non-free-firmware, following the 2022 general resolution --
# so leaving it out is not "Debian's default", it is more restrictive than
# Debian, and the `non-free-firmware` component exists precisely because
# those packages are redistributable.
#
# And the argument is stronger here than for a general-purpose install.
# THIS IS A ROUTER. A missing graphics blob is an annoyance; a network
# interface that does not come up is a machine with no way in and no way to
# fix it -- the appliance equivalent of a brick. The whole live-image plan
# exists to find out whether the hardware works, and shipping an image that
# cannot see half the NICs on the market answers that question wrongly.
#
# FIRMWARE=free builds without it for anybody who wants a wholly free
# image, and the two produce differently named files so they cannot be
# confused after the fact.
FIRMWARE=${FIRMWARE:-nonfree}
case "$FIRMWARE" in
nonfree)
	COMPONENTS="main,contrib,non-free-firmware"
	# firmware-linux is NOT enough on a router.
	#
	# It pulls firmware-linux-free and firmware-linux-nonfree, and
	# firmware-linux-nonfree is graphics and miscellaneous -- it does NOT
	# carry Realtek NIC firmware, which lives in firmware-realtek. Both
	# boards in view here are Realtek, and a live image whose whole job is
	# to answer "does the network hardware work" must not fail that
	# question because of a package boundary.
	#
	# The rest are the families that actually turn up on small router
	# boards. Listed by name rather than by a metapackage because the
	# metapackage is what was already not enough.
	FIRMWARE_PKGS="firmware-linux firmware-realtek firmware-atheros \
firmware-iwlwifi firmware-misc-nonfree"
	SUFFIX=""
	;;
free)
	COMPONENTS="main"
	FIRMWARE_PKGS="firmware-linux-free"
	SUFFIX="-free"
	;;
*)
	echo "FIRMWARE must be nonfree or free, not $FIRMWARE" >&2
	exit 1
	;;
esac
OUT=${OUT:-dist}
WORK=${WORK:-/var/tmp/panel-image}

# ROOT FIRST, because debootstrap and the mounts below need it and the
# failure without it arrives late and obscurely -- somewhere inside
# debootstrap, after a few minutes of downloading.
if [ "$(id -u)" -ne 0 ]; then
	echo "this needs root: debootstrap unpacks a filesystem and this mounts" >&2
	echo "/dev, /proc and /sys into it." >&2
	echo >&2
	echo "    sudo sh $0 $*" >&2
	exit 1
fi

if [ -z "$RELEASE" ] || [ ! -f "$RELEASE" ]; then
	# TWO COMMANDS, NUMBERED. The first version of this printed
	#
	#     usage: ... <panel-release.tar.gz>
	#       build one first:  ARCH=amd64 CC=gcc sh scripts/release.sh
	#
	# and the second line was read as something to append to the first --
	# which it looks exactly like. Somebody ran them joined together and
	# got the usage message again, which says nothing about what went
	# wrong. Numbered, on separate lines, with the resulting filename
	# spelled out.
	if [ -n "$RELEASE" ]; then
		echo "no such release file: $RELEASE" >&2
		echo >&2
	fi
	echo "usage: sudo sh $0 <panel-release.tar.gz>" >&2
	echo >&2
	echo "Two steps, run separately:" >&2
	echo >&2
	echo "  1. build a release" >&2
	echo "       ARCH=$ARCH CC=gcc sh scripts/release.sh" >&2
	echo >&2
	echo "  2. build an image from it" >&2
	echo "       sudo sh $0 dist/panel-<version>-linux-$ARCH.tar.gz" >&2
	echo >&2
	if [ -d dist ]; then
		found=$(ls dist/panel-*-linux-"$ARCH".tar.gz 2>/dev/null | head -1 || true)
		if [ -n "$found" ]; then
			echo "The one already built here:" >&2
			echo "       sudo sh $0 $found" >&2
			echo >&2
		fi
	fi
	exit 1
fi
RELEASE=$(cd "$(dirname "$RELEASE")" && pwd)/$(basename "$RELEASE")

# The release names the architecture it was built for, and a mismatch here
# produces an image that boots and whose panel will not start -- the same
# fault the upgrade path refuses at 1.73.3, so it is refused here too.
if ! tar -tzf "$RELEASE" | grep -q '/ARCH$'; then
	echo "that release predates 1.73.3 and does not say what it was built" >&2
	echo "for; build a current one rather than guessing." >&2
	exit 1
fi
RELARCH=$(tar -xzOf "$RELEASE" --wildcards '*/ARCH' | tr -d ' \n')
if [ "$RELARCH" != "$ARCH" ]; then
	echo "the release is $RELARCH and this image is $ARCH." >&2
	exit 1
fi

# EVERYTHING MISSING AT ONCE, and the command that installs it.
#
# This used to report the first missing tool and say "see the apt line at
# the top of this script" -- which means opening the file to find out what
# to type, and then discovering the next missing tool on the rerun, four
# times over. The error should carry its own remedy.
#
# The grub MODULE DIRECTORIES are checked too, not just the commands.
# grub-mkrescue comes from grub-common and runs happily without the
# per-firmware module trees; it then fails deep in the build, after
# debootstrap has downloaded a few hundred megabytes, with a message about
# a format rather than a package.
MISSING=
need_cmd() {
	command -v "$1" >/dev/null 2>&1 || MISSING="$MISSING $2"
}
need_dir() {
	[ -d "$1" ] || MISSING="$MISSING $2"
}
need_cmd debootstrap debootstrap
need_cmd mksquashfs squashfs-tools
need_cmd xorriso xorriso
need_cmd grub-mkrescue grub-common
need_dir /usr/lib/grub/i386-pc grub-pc-bin
need_dir /usr/lib/grub/x86_64-efi grub-efi-amd64-bin
need_cmd mcopy mtools
need_cmd mkfs.vfat dosfstools

# THE ARCHIVE KEYRING, checked rather than warned about.
#
# Without it debootstrap prints
#
#     W: Cannot check Release signature; keyring file not available
#
# and CARRIES ON. The result is a root filesystem assembled from packages
# nobody verified, inside an image that boots a router. A warning in the
# middle of several minutes of scrolling download output is not a decision
# anybody makes; it is one they scroll past.
#
# On Debian the keyring arrives with debootstrap. Elsewhere -- building a
# Debian image on Ubuntu, for instance -- it does not, which is how this was
# noticed.
# Both spellings. Trixie ships debian-archive-keyring.pgp beside the .gpg,
# and a later release may well drop the older one -- checking only for .gpg
# would then report a missing package that is installed.
KEYRING=${KEYRING:-}
if [ -z "$KEYRING" ]; then
	for k in /usr/share/keyrings/debian-archive-keyring.gpg \
		/usr/share/keyrings/debian-archive-keyring.pgp; do
		if [ -f "$k" ]; then
			KEYRING=$k
			break
		fi
	done
fi
if [ -z "$KEYRING" ] || [ ! -f "$KEYRING" ]; then
	MISSING="$MISSING debian-archive-keyring"
fi

if [ -n "$MISSING" ]; then
	# Deduplicated: one package can supply several of the things above.
	PKGLIST=$(echo "$MISSING" | tr " " "\n" | grep -v "^$" | sort -u | tr "\n" " ")
	echo "missing:$MISSING" >&2
	echo >&2
	echo "    sudo apt install $PKGLIST" >&2
	exit 1
fi

ROOT="$WORK/root"
ISO="$WORK/iso"
rm -rf "$WORK"
mkdir -p "$ROOT" "$ISO/live" "$ISO/boot/grub" "$OUT"

echo "==> debootstrap $SUITE/$ARCH"
# --variant=minbase: no recommends, no tasks. An appliance should carry what
# it was given and nothing that came along for the ride.
# --keyring explicitly, so signature checking is a thing this script asked
# for rather than a default it inherited and might silently lose.
debootstrap --arch="$ARCH" --variant=minbase --keyring="$KEYRING" \
	--components="$COMPONENTS" "$SUITE" "$ROOT" "$MIRROR"

# debootstrap writes a sources list with main only, whatever it was told to
# fetch with. Without this the firmware package below is not findable, and
# neither is anything the operator adds later.
cat > "$ROOT/etc/apt/sources.list.d/debian.sources" <<SOURCES
Types: deb
URIs: $MIRROR
Suites: $SUITE $SUITE-updates
Components: $(echo "$COMPONENTS" | tr "," " ")
Signed-By: $KEYRING

Types: deb
URIs: http://deb.debian.org/debian-security
Suites: $SUITE-security
Components: $(echo "$COMPONENTS" | tr "," " ")
Signed-By: $KEYRING
SOURCES
rm -f "$ROOT/etc/apt/sources.list"

echo "==> packages"
# Deliberately explicit. Each of these is here because something in the
# panel needs it, and the list is short enough to justify every line:
#
#   linux-image-*      the kernel. Without it the image is not bootable.
#   $FIRMWARE_PKGS     the non-free firmware, named per family. See the
#                      FIRMWARE block at the top: the obvious metapackage
#                      leaves out the NIC blobs this hardware needs.
#   live-boot          the initramfs hooks that boot from a squashfs.
#   systemd-sysv       PID 1, and the unit the panel installs needs it.
#   dnsmasq            DHCP and DNS, which the panel drives.
#   nftables           the firewall the panel writes.
#   wireguard-tools    the VPN.
#   iproute2           interface and route reading.
#   ifupdown           /etc/network/interfaces, which the panel owns.
#   ca-certificates    for fetching blocklists over https.
#   logrotate          the fragment install.sh drops in.
#   dhcpcd-base        the DHCP client. `ifup` uses it for every port
#                      (1.98.0), and while nothing answers it gives the
#                      port a link-local address (169.254.x.x) and keeps
#                      asking -- so a laptop plugged straight in can still
#                      reach the panel (design/appliances.md, step 3, 2b).
#                      Also `panelctl ifaces detect`'s probe: `dhcpcd -T`
#                      means "discover and report, configure nothing".
#   busybox            udhcpc, the probe's fallback -- and the reason it
#                      is back after being removed at 1.80.0.
#
# NO isc-dhcp-client SINCE 1.98.0. ifupdown uses dhclient in preference
# to dhcpcd whenever it is installed, and dhclient has no link-local
# fallback: a port with no DHCP server got no address at all, and the
# machine could not be reached. (1.80.0 bet the probe on dhclient alone and
# lost -- it has no -timeout -- so the probe keeps dhcpcd with busybox
# behind it.)
#   openssh-server     so the default account reaches a shell as well as a
#                      browser. Same password, said on the console.
#   sudo               what a panel administrator's SSH login uses to act
#                      as root, asking for their panel password (1.93.0).
#                      Without it they can log in and do nothing as root.
#   dbus               the system bus: the broker starts programs outside
#                      its sandbox with systemd-run --wait --pipe, which
#                      needs it (1.111.1; the Pi card was found without).
#   ieee-data          the IEEE's list of who owns which MAC prefix, for
#                      the maker shown under each device (1.91.8). Read
#                      from /usr/share/ieee-data; without it, no makers.
PKGS="linux-image-$ARCH $FIRMWARE_PKGS live-boot systemd-sysv \
dnsmasq unbound dns-root-data nftables wireguard-tools iproute2 ifupdown ca-certificates \
logrotate dhcpcd-base busybox openssh-server iputils-ping \
gdisk dosfstools e2fsprogs rsync grub-efi-amd64 grub-pc-bin parted \
openresolv ieee-data sudo dbus"

mount --bind /dev "$ROOT/dev"
mount -t proc proc "$ROOT/proc"
mount -t sysfs sys "$ROOT/sys"
cleanup() {
	umount -l "$ROOT/dev" "$ROOT/proc" "$ROOT/sys" 2>/dev/null || true
}
trap cleanup EXIT

chroot "$ROOT" /bin/sh -eu <<CHROOT
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends $PKGS
CHROOT

# WHAT FIRMWARE ACTUALLY LANDED, printed rather than assumed.
#
# A firmware package that is named wrongly fails the install above and is
# loud. A package that installs but does not carry the blob THIS hardware
# wants is silent, and the symptom appears later as an interface that does
# not exist -- which reads as a hardware fault rather than a packaging one.
# Listing them here means the build output says what the image can see.
echo "    firmware installed:"
chroot "$ROOT" /bin/sh -c "dpkg-query -W -f='      \${Package}\n' \
	'firmware-*' 2>/dev/null" || true

echo "==> making room for dnsmasq on :53, and keeping it off"
# systemd-resolved binds :53 and dnsmasq then cannot start. The failure is
# quiet in the worst way -- the panel writes its configuration, reports the
# change applied, and nothing resolves -- so it is disabled at build time
# rather than left for somebody to discover.
#
# DNSMASQ IS IN THE IMAGE AND OFF (1.98.0). A fresh machine is not a router
# (design/appliances.md, decisions 1 and 6); switching Router on starts it
# and keeps it starting at boot (dnsmasq_on). In the image so that choosing
# Router needs no internet (the operator's choice at 1.97.2).
#
# /etc/resolv.conf is a real file, not a symlink into resolved's stub, and
# EMPTY: the machine uses the DNS its network gives it (decision 2), which
# dhcpcd writes here through openresolv. It used to name 127.0.0.1 -- this
# machine's own dnsmasq -- which a machine that is not a router does not run.
chroot "$ROOT" /bin/sh -eu <<'CHROOT'
systemctl disable systemd-resolved.service 2>/dev/null || true
systemctl mask systemd-resolved.service 2>/dev/null || true
systemctl disable dnsmasq.service 2>/dev/null || true
rm -f /etc/resolv.conf
: > /etc/resolv.conf

# networkd must not manage interfaces either: the panel owns
# /etc/network/interfaces through ifupdown, and two owners of one file give
# a machine whose network configuration reverts for reasons nobody can see.
systemctl disable systemd-networkd.service 2>/dev/null || true
systemctl mask systemd-networkd.service 2>/dev/null || true
CHROOT

# Everything from here to the squash happens INSIDE the image, not on the
# machine running this script. The installer's own output says "Installed."
# and describes a panel on "this machine", which is true of the filesystem
# being built and reads alarmingly like the build host. Marked so nobody
# has to wonder what just got installed where.
echo "==> installing the panel INTO THE IMAGE at $ROOT"
echo "    (the output below comes from inside the image, not this machine)"
mkdir -p "$ROOT/tmp/rel"
cp "$RELEASE" "$ROOT/tmp/rel/"
# PANEL_INIT=systemd, because there is no init running in here to detect.
# Without it install.sh correctly reports that it cannot tell, installs no
# service file, and the `systemctl enable` below fails with "Unit
# panel.service does not exist" -- an error about the consequence rather
# than the cause.
#
# systemctl enable is done by hand rather than through `systemctl` itself,
# which would want to talk to a running systemd: the symlink IS what
# enabling means, and making it directly is what every image build does.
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

echo "==> console credentials"
# A PASSWORD GENERATED AT FIRST BOOT AND PRINTED ABOVE THE LOGIN PROMPT.
#
# The first image booted on real hardware and reached a login prompt nobody
# had a password for. debootstrap leaves root locked, live-config is not
# installed, so there was no account at all -- the machine ran perfectly and
# could not be used.
#
# The alternatives were worse:
#
#   A fixed password baked into the image is a published credential on
#   every appliance built from it, and this image is meant to be handed to
#   other people.
#
#   A password generated at BUILD time means the ISO and the note saying how
#   to get into it are two separate things, and the second one gets lost.
#
# Generated on the machine, at every boot, and written into /etc/issue,
# which getty prints directly above the prompt. It is on the screen of
# whoever is standing at the machine, which for a live image is exactly the
# right audience -- and a new one after every reboot, so it is worth nothing
# to anybody who saw an earlier one.
#
# This is the LIVE image only. It is not in install.sh and an installed
# appliance does not get it.
install -d "$ROOT/usr/local/sbin"
cat > "$ROOT/usr/local/sbin/panel-live-credentials" <<'CRED'
#!/bin/sh
# Show the login above the console prompt.
#
# IT NO LONGER MAKES A PASSWORD. It used to generate a random one, and
# `panel-live-setup` separately set root to the fixed PANEL_PASS -- two
# scripts setting the same password to different values, with whichever ran
# last winning and the console reading the file the random one wrote.
#
# That is why the screen kept showing a generated password after the switch
# to a fixed default: the intended change was made in one of the two places
# and the other went on doing what it always had. An operator rebuilt three
# times and saw the old behaviour each time.
#
# One place sets it now -- panel-live-setup, which is also where the panel
# account is created with the same password. This only reports.
set -eu
PW=$(sed -n 's/^PANEL_PASS=//p' /run/panel-credentials 2>/dev/null | tail -1)
[ -n "$PW" ] || PW="(not set yet)"
cat > /etc/issue <<ISSUE

  panel live image -- running from RAM, nothing on this machine is changed.

  log in as   root
  password    $PW

ISSUE
CRED
chmod 0755 "$ROOT/usr/local/sbin/panel-live-credentials"

cat > "$ROOT/etc/systemd/system/panel-live-credentials.service" <<'UNIT'
[Unit]
Description=Print the login at the console
# AFTER the setup, which is now the only thing that sets the password and
# the only thing that writes /run/panel-credentials. Reporting before the
# value exists is how the screen came to disagree with the machine in the
# first place.
After=panel-live-setup.service
# Wants, not Requires (1.91.7): the password is set first thing, so it is
# there even if the setup later fails or times out -- and Requires would
# then skip this unit and hide the login from the screen.
Wants=panel-live-setup.service
# Before the prompt exists, or the password appears under a login screen
# somebody is already looking at.
Before=getty.target
Before=getty@tty1.service
Before=serial-getty@ttyS0.service
DefaultDependencies=no
After=systemd-remount-fs.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/panel-live-credentials

[Install]
WantedBy=getty.target
UNIT
chroot "$ROOT" /bin/sh -eu <<'CHROOT'
mkdir -p /etc/systemd/system/getty.target.wants
ln -sf /etc/systemd/system/panel-live-credentials.service \
	/etc/systemd/system/getty.target.wants/panel-live-credentials.service
CHROOT

echo "==> ssh"
# DEBIAN REFUSES A ROOT PASSWORD OVER SSH BY DEFAULT.
#
# `PermitRootLogin prohibit-password` is what the shipped sshd_config says,
# so root with a password is declined -- and the console would have
# advertised `ssh root@... / panel` for a login the machine does not allow.
# A screen promising something that does not work is the fault this whole
# file keeps recording.
#
# Both a drop-in and an edit of the shipped line: bookworm and later Include
# sshd_config.d at the TOP of the file precisely so drop-ins win, and in
# sshd_config the FIRST occurrence of a keyword wins -- so appending would
# have done nothing. Doing both means it does not matter which of those is
# true on the suite being built.
install -d "$ROOT/etc/ssh/sshd_config.d"
cat > "$ROOT/etc/ssh/sshd_config.d/panel-live.conf" <<'SSHD'
# Live image only: a known root password is the point here, and the reason
# it is acceptable is that this image writes nothing and is meant for a
# bench. An installed appliance should not ship this file.
PermitRootLogin yes
SSHD
if [ -f "$ROOT/etc/ssh/sshd_config" ]; then
	sed -i 's/^#*[[:space:]]*PermitRootLogin[[:space:]].*/PermitRootLogin yes/' \
		"$ROOT/etc/ssh/sshd_config"
fi

echo "==> first-boot setup and console"
# THE MACHINE BRINGS ITS PORTS UP ITSELF, and becomes nothing yet (1.98.0;
# design/appliances.md, decisions 1 and 6). Every port is a DHCP client
# (`panelctl ifaces up`); the console shows the addresses; after the first
# sign-in the panel asks what the machine is for. Until 1.98.0 this worked
# out which port was the uplink and made the other the LAN, so a machine
# with two cables became a router without anybody choosing it.
cat > "$ROOT/usr/local/sbin/panel-live-setup" <<'SETUP'
#!/bin/sh
# Work out what this machine is plugged into, write it down, bring it up.
set -eu
CONF=/etc/panel/panel.conf

# THE DEFAULT ACCOUNT, because people expect a username and a password.
#
# Seeded here rather than left to the first browser visit: on a live image
# somebody plugs in, looks at the screen, and expects to sign in with what
# it says. The same password is set for root so ssh works the same way.
#
# It is a DEFAULT and it is published in this script, which is the whole
# point and also the whole risk. Fine on a bench and behind a home router.
# On an installed appliance whose uplink may one day face the internet it
# is the difference between a product and a liability, and the usual answer
# -- ship the default, force a change at first sign-in -- belongs with the
# installed path rather than here.
PANEL_USER=${PANEL_USER:-admin}
PANEL_PASS=${PANEL_PASS:-panel}

if ! panelctl -f "$CONF" user list 2>/dev/null | grep -q "[a-z]"; then
	printf '%s\n' "$PANEL_PASS" | \
		panelctl -f "$CONF" user add "$PANEL_USER" -roles admin \
			-display "Administrator" >/dev/null 2>&1 || true
fi
printf 'root:%s\n' "$PANEL_PASS" | chpasswd 2>/dev/null || true
# The single record of what the password is, for the console and for
# /etc/issue. Written by the one script that sets it, so the screen cannot
# disagree with the machine.
printf 'PANEL_USER=%s\nPANEL_PASS=%s\n' "$PANEL_USER" "$PANEL_PASS" \
	> /run/panel-credentials
chmod 0600 /run/panel-credentials
printf '%s' "$PANEL_PASS" > /run/panel-root-pw
chmod 0600 /run/panel-root-pw

# THE PORTS, after the password (1.91.7).
#
# Detection used to come first, and on Debian 13 a DHCP probe that never
# ended held this script for minutes -- with root still locked, the console
# not started and the screen black. Nothing on the screen said why; it took
# a debug shell to find `dhcpcd enp2s0 [ip4] [ip6]` at 01:41. Now:
#
#   the password is set BEFORE anything that can take long, so a slow or
#   stuck detection never leaves a machine nobody can log in to;
#
#   what detection says goes to the console as well as to the file (the
#   unit's output goes to the console), so a slow boot says what it is
#   doing -- "asking again (2 of 4)" -- instead of showing nothing;
#
#   it has a time limit. panelctl bounds each probe itself; this bounds the
#   whole, whatever goes wrong. SIGTERM makes panelctl stop its probes and
#   exit; -k is the last resort if even that does not happen.
echo "panel: bringing the network ports up -- this can take a minute"
timeout -k 10 150 panelctl -f "$CONF" ifaces up 2>&1 \
	| tee /run/panel-ports.txt || true
echo "panel: port setup done"

# WHAT USED TO BE HERE, and why it is gone (1.98.0): `ifaces detect
# --apply`, which decided the uplink and the house side and gave the house
# side 192.168.50.1. Choosing a LAN port is switching Router on now, on the
# panel. A port nothing answers on gets a link-local address from dhcpcd
# instead, which the console shows.
SETUP
chmod 0755 "$ROOT/usr/local/sbin/panel-live-setup"


# THE CONSOLE, which replaces the login prompt.
#
# A live image asks somebody to look at a screen and decide something. A
# login prompt is a question with no answer printed anywhere, and it was
# the first thing this image got wrong -- it booted perfectly and could not
# be used.
#
# So tty1 shows what the machine found and what can be done about it. The
# root password is still generated and still shown, because the other
# consoles keep an ordinary login and somebody may want one.
cat > "$ROOT/usr/local/sbin/panel-console" <<'CONSOLE'
#!/bin/sh
# What this machine found, and what can be done about it.
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
CONF=/etc/panel/panel.conf
PANEL_USER=admin
PANEL_PASS=panel

addr_of() {
	ip -4 -o addr show dev "$1" 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | head -1
}
key_of() {
	sed -n "s/^[[:space:]]*$1[[:space:]]*=[[:space:]]*//p" "$CONF" 2>/dev/null | tail -1
}

while true; do
	lan=$(key_of lan_iface)
	clear 2>/dev/null
	echo
	echo "  panel -- live image. Running from RAM; the disk is untouched."
	echo
	# EVERY PORT AND ITS ADDRESS (1.98.0). Not "uplink" and "house side":
	# the machine is not a router until somebody switches Router on.
	ports=$(ls /sys/class/net 2>/dev/null | while read -r n; do
		[ -e "/sys/class/net/$n/device" ] && echo "$n"; done)
	for i in $ports; do
		a=$(addr_of "$i")
		note=""
		case "$a" in
		169.254.*) note="  (link-local: nothing answered DHCP)" ;;
		"") a="no address"; [ "$(cat "/sys/class/net/$i/carrier" 2>/dev/null)" = 1 ] \
			|| a="no cable" ;;
		esac
		[ "$i" = "$lan" ] && note="  (Router's LAN)"
		printf '  %-12s %s%s\n' "$i" "$a" "$note"
	done
	echo
	# THE PORT THE PANEL ACTUALLY LISTENS ON, read from the same file the
	# panel reads. This said 8443 unconditionally while the shipped
	# panel.conf sets `listen = 0.0.0.0:443`, so the console handed out a
	# URL for a port nothing served -- and the operator never discovered
	# that plain http already redirects, because they were told to type a
	# port instead of the bare address.
	port=$(key_of listen | sed 's/.*://')
	[ -n "$port" ] || port=443

	# A heading with nothing under it is worse than saying so. A port can
	# be assigned and have no address yet -- DHCP still running, or a LAN
	# whose address has not been brought up -- and an empty list there
	# reads as a broken screen rather than as a machine still working.
	any=""
	first=""
	for i in $ports; do
		a=$(addr_of "$i")
		if [ -n "$a" ]; then
			[ -z "$first" ] && first=$a
			[ -z "$any" ] && { echo "  Open the panel in a browser:"; any=yes; }
			if [ "$port" = 443 ]; then
				# No port to type, and plain http redirects to it.
				echo "      https://$a        (or just $a)"
			else
				echo "      https://$a:$port"
			fi
		fi
	done
	if [ -z "$any" ]; then
		echo "  No address yet, so the panel cannot be reached from a browser."
		echo "  Plug a cable in and choose 'ports' to look again."
	else
		echo
		echo "      sign in as   $PANEL_USER / $PANEL_PASS  (then choose your own)"
		echo "      ssh          root@$first / $PANEL_PASS  (live only;"
		echo "                   an install locks root)"
	fi
	echo
	echo "  status    why the panel can or cannot be reached"
	echo "  install   list the disks and what an install would do"
	echo "  ports     look at the network ports again"
	pw=$(cat /run/panel-root-pw 2>/dev/null)
	if [ -n "$pw" ]; then
		echo "  shell     a root shell    (other consoles: root / $pw)"
	else
		# Said, not left blank. An empty pair of brackets reads as a
		# password of nothing, which is both wrong and alarming; this says
		# the password was not made, which somebody can act on.
		echo "  shell     a root shell    (no password was generated)"
	fi
	echo
	printf "  > "
	# EOF is not a command. A closed input -- a serial cable pulled, a
	# console redirected -- otherwise spins this loop redrawing the screen
	# as fast as it can, which looks like a crashed machine and is one of
	# the few things here that can make a router unusable from the front.
	if ! read -r cmd rest 2>/dev/null; then
		sleep 5
		continue
	fi
	case "$cmd" in
	install)
		echo
		panelctl -f "$CONF" install $rest 2>&1 | sed 's/^/  /'
		echo
		printf "  press enter "; read -r _ 2>/dev/null || true
		;;
	status)
		# WHAT THE MACHINE KNOWS ABOUT ITSELF.
		#
		# "I cannot reach the panel" has several causes that look identical
		# from a browser: the service not running, nothing listening, the
		# firewall dropping it, or the wrong address. Each of those is one
		# command away ON THE MACHINE, and asking somebody to run four
		# commands and paste the output is asking them to debug.
		#
		# Verified in qemu before shipping: a booted machine reports the
		# service active, *:443 and *:80 listening, and answers on
		# loopback.
		echo
		echo "  service:  $(systemctl is-active panel.service 2>/dev/null)"
		echo
		echo "  listening:"
		ss -lntp 2>/dev/null | awk 'NR>1 {print "    " $4 "  " $6}' | head -6
		echo
		echo "  firewall accepts:"
		nft list chain inet filter input 2>/dev/null \
			| grep -E "dport (80|443|22) " | sed 's/^/    /' | head -4
		echo
		printf "  answers on loopback: "
		if busybox wget -q -O- --no-check-certificate https://127.0.0.1/ >/dev/null 2>&1; then
			echo "yes -- so anything that cannot reach it is between here and there"
		else
			echo "NO -- the panel itself is not answering; see the journal:"
			echo "      journalctl -u panel -n 40"
		fi
		echo
		printf "  press enter "; read -r _ 2>/dev/null || true
		;;
	ports)
		echo
		panelctl -f "$CONF" ifaces up 2>&1 | sed 's/^/  /'
		echo
		printf "  press enter "; read -r _ 2>/dev/null || true
		;;
	shell)
		echo
		/bin/sh -l
		;;
	"")
		;;
	*)
		echo "  not a command: $cmd"
		sleep 1
		;;
	esac
done
CONSOLE
chmod 0755 "$ROOT/usr/local/sbin/panel-console"

cat > "$ROOT/etc/systemd/system/panel-live-setup.service" <<'UNIT'
[Unit]
Description=Work out what this machine is plugged into and bring it up
# Before the panel, because it writes the configuration the panel reads at
# start -- and before the console, which reports what it decided.
#
# BOTH GETTYS. Ordering only against getty@tty1 was enough on a machine
# with a screen and wrong on a serial console: booted in qemu the console
# drew "uplink not found" and only showed the port on its SECOND draw,
# because the setup was still running. A headless board is exactly where
# somebody is reading a serial console, and exactly where that first screen
# would be believed.
Before=panel.service
Before=getty@tty1.service
Before=serial-getty@ttyS0.service
After=systemd-udev-settle.service
Wants=systemd-udev-settle.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/panel-live-setup
# ON THE SCREEN (1.91.7). The boot is quiet and getty waits for this unit,
# so for as long as it runs this output is the only thing anybody sees.
StandardOutput=journal+console
StandardError=journal+console
# The script bounds detection at 150 s; this bounds the script, so nothing
# in it can hold the console back for ever. systemd kills the whole cgroup.
TimeoutStartSec=240

[Install]
WantedBy=multi-user.target
UNIT

# Autologin on tty1 running the console instead of a login prompt.
mkdir -p "$ROOT/etc/systemd/system/getty@tty1.service.d"
cat > "$ROOT/etc/systemd/system/getty@tty1.service.d/panel-console.conf" <<'UNIT'
[Service]
# The empty ExecStart= first is required: without it systemd APPENDS a
# second command rather than replacing the one the unit shipped with, and
# the login prompt comes back alongside the console.
ExecStart=
# --login-program runs the console INSTEAD of /bin/login, rather than
# logging in and relying on a shell profile to launch it. Shell profiles
# are read differently by sh and bash and only by login shells; this has
# none of that to be wrong about. agetty passes the user name as an
# argument, which the console ignores.
ExecStart=-/sbin/agetty --autologin root --noclear \
	--login-program /usr/local/sbin/panel-console %I $TERM
Type=idle
UNIT

chroot "$ROOT" /bin/sh -eu <<'CHROOT'
mkdir -p /etc/systemd/system/multi-user.target.wants
ln -sf /etc/systemd/system/panel-live-setup.service \
	/etc/systemd/system/multi-user.target.wants/panel-live-setup.service
CHROOT

echo "==> squashing"
cleanup
trap - EXIT
mksquashfs "$ROOT" "$ISO/live/filesystem.squashfs" -comp xz -noappend

cp "$ROOT"/boot/vmlinuz-* "$ISO/live/vmlinuz"
cp "$ROOT"/boot/initrd.img-* "$ISO/live/initrd"

# `nonetworking` ON EVERY ENTRY (1.91.7). Without it live-boot's Netbase
# step rewrites /etc/network/interfaces at every boot with
# `allow-hotplug <port>` / `iface <port> inet dhcp` for EVERY en*/eth* port,
# and networking.service then runs dhclient on all of them. Found on a VM:
# a dhclient on each port since boot, started by nothing in the panel,
# racing the detection probes and free to put a DHCP address on the house
# side. The panel owns that file; this keeps the one in the image.
# scripts/image-setup-check.sh fails if an entry lacks it.
cat > "$ISO/boot/grub/grub.cfg" <<'GRUB'
set timeout=5
set default=0
menuentry "panel (live -- changes nothing on disk)" {
    linux /live/vmlinuz boot=live components nonetworking quiet
    initrd /live/initrd
}
menuentry "panel (live, verbose)" {
    linux /live/vmlinuz boot=live components nonetworking
    initrd /live/initrd
}
GRUB

echo "==> building the iso"
# grub-mkrescue, not a hand-written xorriso line.
#
# THE FIRST VERSION PRODUCED AN ISO WITH NO PARTITION TABLE. It passed
# `-isohybrid-gpt-basdat` without an MBR to go with it, so the image had no
# boot signature at all -- balena Etcher said "no partition table present
# and might not boot", and it was right. Measured afterwards:
#
#   hand-written xorriso : bytes at 0x1FE = 0000, no partition table
#   grub-mkrescue        : bytes at 0x1FE = 55aa, GPT with an EFI System
#                          Partition, El Torito entries for BIOS and UEFI
#
# It also required mtools and dosfstools and then never built the FAT image
# they exist for, so UEFI boot from a stick would have failed too -- a
# second fault hidden behind the first.
#
# grub-mkrescue does all of it: the hybrid MBR, the GPT, the FAT EFI image,
# and both El Torito entries. It is the tool for this and the hand-written
# version was reinventing it badly. Being able to read the arguments is
# worth less than the thing booting.
# The release's version in the name (1.171.0), so the website's download
# page (scripts/site.mjs) can tell which release an image was made from.
RELVER=$(tar -tzf "$RELEASE" | sed -n 's|^panel-\([^/]*\)/.*|\1|p' | head -1)
ISOOUT="$OUT/panel-$RELVER-$SUITE-$ARCH-live$SUFFIX.iso"
grub-mkrescue -o "$ISOOUT" "$ISO" -- -volid PANEL

echo
echo "    $ISOOUT"
echo "    $(wc -c < "$ISOOUT" | tr -d ' ') bytes"
echo
echo "Write it to a stick and boot the machine:"
echo "    dd if=$ISOOUT of=/dev/sdX bs=4M status=progress conv=fsync"
echo
echo "It runs from RAM and writes nothing."
echo
# What the machine does when it boots -- said as it is. This used to tell
# people to log in as root with a password generated at every boot and to
# run `ifaces detect` first; both had stopped being true, and a message
# describing a different machine is worse than none (fixed at 1.91.5).
echo "At boot every port asks for a DHCP lease (one nothing answers on gets a"
echo "169.254.x.x address), and the console shows the addresses and the"
echo "sign-in: admin / panel for the panel, and root / panel over ssh. Those"
echo "are published defaults -- change them. After signing in, the panel asks"
echo "what the machine is for: Router, or decide later."
echo "The console's 'install' puts the machine onto a disk."
echo
if [ "$FIRMWARE" = free ]; then
	echo "This image has NO non-free firmware. If a network port does not"
	echo "appear, that is the first thing to suspect -- rebuild without"
	echo "FIRMWARE=free."
else
	echo "This image includes non-free firmware, as Debian's own installer"
	echo "has since bookworm. Build with FIRMWARE=free for one without."
fi
