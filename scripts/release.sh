#!/bin/sh
# Build a release: binaries, files, and an installer that knows where each
# one goes.
#
# # WHY THIS EXISTS
#
# Installing has been a list of `cp` lines in the README, kept by hand.
# At 1.23.3 that list was two modules out of date -- somebody following it
# got a panel with no DHCP page and no VPN page, and neither we nor they
# would have known why. The dev deploy script had them, so the drift was
# invisible from here.
#
# The fix is the same one that worked for the pending band and the nav
# ids: one list, kept complete by a check. `SHARE_ITEMS` below is that
# list, and `deploy-check.mjs` holds it to the modules in the tree.
#
# # WHAT THIS IS NOT
#
# Not a bootable image: scripts/pi-image.sh, r5s-image.sh and
# debian-image.sh make those from the tarball this produces, which
# installs onto a running Debian system with its install.sh.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

VERSION=$(awk -F'= *' '/^VERSION/ {print $2; exit}' Makefile)
OUT=${OUT:-"$ROOT/dist"}
STAGE="$OUT/panel-$VERSION"

# What goes under share/: each line source:destination. The pages and
# every module's manifest -- scripts/deploy-check.mjs fails on a module
# missing from it. (It lived in the Alpine dev deploy script, and was read
# from there, until 1.145.10.)
SHARE_ITEMS="
web:web
modules/net-linux/ui:modules/net/ui
etc/module-net.json:modules/net/module.json
modules/fw-linux/ui:modules/fw/ui
etc/module-fw.json:modules/fw/module.json
modules/dns-linux/ui:modules/dns/ui
etc/module-dns.json:modules/dns/module.json
modules/dhcp-linux/ui:modules/dhcp/ui
etc/module-dhcp.json:modules/dhcp/module.json
modules/vpn-linux/ui:modules/vpn/ui
etc/module-vpn.json:modules/vpn/module.json
etc/module-sys.json:modules/sys/module.json
etc/module-router.json:modules/router/module.json
modules/containers-linux/ui:modules/containers/ui
etc/module-containers.json:modules/containers/module.json
modules/apps-linux/ui:modules/apps/ui
etc/module-apps.json:modules/apps/module.json
modules/nas-linux/ui:modules/nas/ui
etc/module-nas.json:modules/nas/module.json
modules/wifi-linux/ui:modules/wifi/ui
etc/module-wifi.json:modules/wifi/module.json
modules/ap-linux/ui:modules/ap/ui
etc/module-ap.json:modules/ap/module.json
"

# BINARIES and MODULES, which is what the Makefile calls them.
#
# The first version of this read a variable called CMDS, which does not
# exist -- so awk matched nothing, the four core daemons were never built,
# and the release installed a panel with six modules and nothing to
# supervise them. It looked complete: six binaries, six modules, every
# file in place. Caught by counting what landed rather than by reading
# the script.
BINARIES=$(awk -F'= *' '/^BINARIES/ {print $2; exit}' Makefile)
MODULES=$(awk -F'= *' '/^MODULES/ {print $2; exit}' Makefile)
ALL_CMDS="$BINARIES $MODULES"

if [ -z "$BINARIES" ] || [ -z "$MODULES" ]; then
	echo "could not read BINARIES and MODULES from the Makefile" >&2
	exit 1
fi

echo "==> building $VERSION"
rm -rf "$STAGE"
mkdir -p "$STAGE/bin" "$STAGE/share" "$STAGE/etc"

# ARCHITECTURE AND COMPILER, both overridable.
#
# GOARCH was amd64 and CC was musl-gcc, written when there was one machine
# to build for. There are now two in view -- a GK41, which is x86_64, and a
# NanoPi R5S, which is arm64 -- so the pair is parameterised rather than
# duplicated.
#
# They travel together because go-sqlite3 is cgo: the compiler has to match
# both the architecture and the libc of the machine the binaries will run
# on, and a mismatch is not a build error. It links, it ships, and it fails
# to start. Debian's glibc for both (musl, Alpine's, until 1.145.10):
#
#   x86_64  ARCH=amd64 CC=gcc                    (the default)
#   arm64   ARCH=arm64 CC=aarch64-linux-gnu-gcc  (CC follows ARCH if unset)
#
# Verified at 1.73.3 that all ten binaries cross-build for arm64 with
# CGO_ENABLED=1, panel-api and its SQLite included. Building is not running:
# nothing here has executed an arm64 binary.
ARCH="${ARCH:-amd64}"
case "$ARCH" in
arm64) CC="${CC:-aarch64-linux-gnu-gcc}" ;;
*) CC="${CC:-gcc}" ;;
esac

if ! command -v "$CC" >/dev/null 2>&1; then
	echo "$CC not found -- it is needed because go-sqlite3 is cgo and the" >&2
	echo "compiler must match the target's architecture and libc." >&2
	echo "  Debian/Ubuntu, arm64:  apt install gcc-aarch64-linux-gnu" >&2
	echo "  Debian/Ubuntu, amd64:  apt install gcc" >&2
	exit 1
fi

echo "    target: $ARCH via $CC"

# Where a panel looks for new versions (1.174.0, decisions 319-322): the
# download site, built in; panel.conf's update_url can say otherwise. And
# the key their list must be signed with, internal/relsign/keys/release.pub,
# written by `node scripts/release-key.mjs new` (or restore) on this machine.
# Its public half taken from the key on this machine when the tree has none
# (1.174.2): a tree is often unpacked afresh for each version, and anything
# kept in it alone was gone -- twice. And moved from where 1.174.0 kept it.
if command -v node >/dev/null 2>&1; then
	node scripts/release-key.mjs sync "${SIGNING_KEY:-$HOME/.config/panel/release-signing.pem}" | sed 's/^/    /'
fi
UPDATE_URL="${UPDATE_URL:-${DOWNLOAD_URL:-}}"
case "$UPDATE_URL" in
'' | https://*) ;;
*)
	echo "UPDATE_URL must be an https:// address: $UPDATE_URL" >&2
	exit 1
	;;
esac
case "$UPDATE_URL" in
*[!A-Za-z0-9:/._~%-]*)
	echo "UPDATE_URL has a character it cannot be built in with: $UPDATE_URL" >&2
	exit 1
	;;
esac
if [ -z "$UPDATE_URL" ]; then
	echo "    updates: no UPDATE_URL or DOWNLOAD_URL, so this release does not look for new versions by itself"
elif [ ! -s internal/relsign/keys/release.pub ]; then
	echo "    updates: no signing key (node scripts/release-key.mjs new, or restore), so this release does not look for new versions by itself"
else
	echo "    updates: looked for on $UPDATE_URL"
fi
# cgo only where SQLite needs it (1.92.3): the sandbox cannot confine every
# thread of a binary that links cgo. The list is the Makefile's.
CGO_CMDS=$(awk -F'= *' '/^CGO_BINARIES/ {print $2; exit}' Makefile)
if [ -z "$CGO_CMDS" ]; then
	echo "could not read CGO_BINARIES from the Makefile" >&2
	exit 1
fi
for cmd in $ALL_CMDS; do
	cgo=0
	for c in $CGO_CMDS; do [ "$c" = "$cmd" ] && cgo=1; done
	printf '    %s%s\n' "$cmd" "$([ $cgo = 1 ] && echo ' (cgo)')"
	CC="$CC" CGO_ENABLED=$cgo GOOS=linux GOARCH="$ARCH" \
		go build -ldflags "-X main.version=$VERSION -X main.updateURL=$UPDATE_URL" \
		-o "$STAGE/bin/$cmd" "./cmd/$cmd"
done

# The lease script dnsmasq runs so the panel can say what a device is
# (1.91.8). In bin/ with the programs, because that is what install.sh and
# the in-panel upgrade copy into sbin_dir -- and where the broker looks for
# it (server.FindDeviceScript).
install -m 0755 scripts/panel-dhcp-device "$STAGE/bin/panel-dhcp-device"

echo "==> staging files"
printf '%s\n' "$SHARE_ITEMS" | while IFS=: read -r src dst; do
	[ -n "$src" ] || continue
	mkdir -p "$STAGE/share/$(dirname "$dst")"
	cp -r "$ROOT/$src" "$STAGE/share/$dst"
	printf '    %s\n' "$dst"
done

cp etc/panel.conf "$STAGE/etc/panel.conf"
cp etc/panel.service "$STAGE/etc/panel.service"
cp etc/panel.logrotate "$STAGE/etc/panel.logrotate"

# The installer, written here so it ships beside what it installs.
cat > "$STAGE/install.sh" << 'INSTALLER'
#!/bin/sh
# Install the panel onto a running Debian system.
#
# Safe to run over an existing installation: binaries and the web tree are
# replaced, and anything holding state -- panel.conf, the database, the
# rendered configurations -- is left alone. That is what makes this an
# upgrade as well as an install.
set -eu

HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
PREFIX=${PREFIX:-/usr/local}
SHARE="$PREFIX/share/panel"

if [ "$(id -u)" != "0" ]; then
	echo "install.sh must run as root" >&2
	exit 1
fi

# The account the web tier runs as. Created before anything is owned by
# it, and left alone if it exists -- a second adduser would fail and stop
# an upgrade for no reason.
if ! id _panel >/dev/null 2>&1; then
	echo "==> creating the _panel account"
	# DEBIAN REFUSES THE NAME. `_panel` starts with an underscore, which
	# fails adduser's NAME_REGEX, and it answers by printing its usage --
	# so the failure looks like a wrong flag rather than a rejected name.
	# `--allow-bad-names` is the bookworm spelling and `--force-badname`
	# the older one; both are tried, then the plain form for anything that
	# has neither.
	#
	# AND DEBIAN'S adduser EXITS 0 WHEN IT REFUSES. Given flags it does
	# not take (BusyBox's, which this tried first while Alpine was a
	# target), it prints its usage and returns SUCCESS. So chaining these with
	# `||` stops at the first attempt, which appeared to work and created
	# nothing -- the account was missing, the installer refused, and the
	# command it told you to run by hand worked perfectly when you ran it.
	# That is what made this confusing rather than merely broken.
	#
	# So each attempt is judged by whether the account exists afterwards.
	# A command that lies about its exit status cannot be chained on.
	#
	# The name is kept rather than changed. It is the BSD convention for a
	# system account, and it appears throughout this tree and in panel.conf.
	#
	# Found by running this installer inside a real Debian 12 root. It had
	# been written to handle Debian and had never met one.
	# groupadd last: it is shadow's low-level tool and exists wherever
	# useradd does, which on Debian 13 is the only thing that exists.
	addgroup --system _panel 2>/dev/null || groupadd --system _panel 2>/dev/null || true
	# Each attempt judged by whether the ACCOUNT EXISTS afterwards, never
	# by its exit status. See the note above: Debian's adduser can exit 0
	# after refusing, so an `||` chain stops at the first attempt
	# believing it worked.
	for _try in allow force plain useradd; do
		case "$_try" in
		allow)
			adduser --system --no-create-home --ingroup _panel \
				--shell /usr/sbin/nologin --allow-bad-names _panel ;;
		force)
			adduser --system --no-create-home --ingroup _panel \
				--shell /usr/sbin/nologin --force-badname _panel ;;
		plain)
			adduser --system --no-create-home --ingroup _panel \
				--shell /usr/sbin/nologin _panel ;;
		useradd)
			# Shadow's own tool. DEBIAN 13 HAS NO adduser in a minimal
			# root -- the Perl wrappers are not there and useradd is --
			# so on the base an appliance image is most likely built
			# from, every attempt above this one fails for want of a
			# command rather than a flag. It also accepts `_panel`
			# without argument, where adduser needs persuading.
			useradd --system --no-create-home --gid _panel \
				--shell /usr/sbin/nologin _panel ;;
		# `|| true` because a MISSING command exits 127 and `set -e` would
		# take the installer down with it. Debian 13 has no adduser at
		# all, so on the base an appliance is most likely built from the
		# first attempts are missing commands rather than wrong
		# flags -- and the script died at 127 before reaching the one
		# that works.
		#
		# Bookworm survived only because Debian's adduser returns 0 after
		# refusing, so nothing ever exited non-zero there. Two bugs whose
		# symptoms cancelled out on one version and not the other.
		esac >/dev/null 2>&1 || true
		# `if`, not `&& break`: an AND-OR list as the last thing in a loop
		# body makes the loop's status the failure of its left-hand side,
		# which is another way to trip `set -e` on the attempts that are
		# meant to fail.
		if id _panel >/dev/null 2>&1; then
			break
		fi
	done
fi

# Checked, not assumed.
#
# `install -o _panel` fails outright when the account is missing, and it
# fails *partway through* -- binaries copied, directories half made, no
# service. A refusal before anything is touched is a far better outcome
# than an installation somebody has to unpick, so this stops here.
if ! id _panel >/dev/null 2>&1; then
	echo "the _panel account could not be created, and the panel will not" >&2
	echo "run without it. Create it by hand and run this again:" >&2
	echo >&2
	echo "  Debian 12:" >&2
	echo "    addgroup --system _panel" >&2
	echo "    adduser --system --no-create-home --ingroup _panel \\" >&2
	echo "            --shell /usr/sbin/nologin --allow-bad-names _panel" >&2
	echo "  Debian 13, or anywhere without adduser:" >&2
	echo "    groupadd --system _panel" >&2
	echo "    useradd --system --no-create-home --gid _panel \\" >&2
	echo "            --shell /usr/sbin/nologin _panel" >&2
	exit 1
fi

# The account's actual primary group, not a group assumed to share its
# name.
#
# An account called _panel made by hand can easily have a primary group of
# nogroup (Alpine's `adduser -S` did that when none was given) -- and on a
# machine where that had happened, this installer made /etc/panel
# mode 0750 group root while panel-api ran as group 65533. panel-api died
# at startup: the key was readable, the directory holding it was not
# enterable.
#
# Asking the account rather than assuming makes that impossible to get
# wrong, and it is what the panel itself does -- it looks up panel_group
# and uses whatever gid comes back.
PANEL_GROUP=$(id -gn _panel)
echo "==> the _panel account is in group $PANEL_GROUP"
if [ "$PANEL_GROUP" != "_panel" ]; then
	echo "    (not a group called _panel -- panel.conf's panel_group must"
	echo "     say $PANEL_GROUP, or the account must be moved into _panel)"
fi

echo "==> installing binaries to $PREFIX/sbin"
install -d "$PREFIX/sbin"
for f in "$HERE"/bin/*; do
	install -m 0755 "$f" "$PREFIX/sbin/$(basename "$f")"
done

echo "==> installing the web interface and modules to $SHARE"
# Removed and replaced rather than copied over: a page deleted from the
# tree has to disappear from the machine, and `cp -r` leaves it there for
# ever. State does not live here -- everything under $SHARE comes from the
# release.
rm -rf "$SHARE"
install -d "$SHARE"
cp -r "$HERE"/share/. "$SHARE/"

echo "==> directories"
# root:_panel, not root:root.
#
# 0750 without the group is a directory _panel cannot enter, and a file it
# can read inside a directory it cannot enter is unreachable -- which is
# exactly how this shipped: panel.conf and panel.key were both installed
# `-g _panel` and the directory holding them was not, so panel-api died at
# startup with "cannot be entered by group".
#
# It worked before this installer existed because the README said
# `mkdir -p`, which leaves 0755. Tightening the mode without granting the
# group is a narrower permission that locks out the one account that needs
# it.
install -d -m 0750 -o root -g "$PANEL_GROUP" /etc/panel
install -d -m 0750 -o _panel -g "$PANEL_GROUP" /var/db/panel /var/log/panel
install -d -m 0755 /var/db/panel/blocklists
chown -R "_panel:$PANEL_GROUP" /var/db/panel/blocklists
# The owner list (1.156.0): panel-api's, fetched weekly.
install -d -m 0750 -o _panel -g "$PANEL_GROUP" /var/db/panel/owners
# Root-owned and 0700: these hold private keys, and a key readable by the
# account that serves the web interface is one bug away from being served.
install -d -m 0700 -o root -g root /var/db/panel/wg /var/db/panel/net
install -d -m 0700 /etc/wireguard

# The configuration is not replaced. Somebody's edited panel.conf is not
# ours to overwrite, and an upgrade that resets it is an upgrade nobody
# runs twice.
if [ -f /etc/panel/panel.conf ]; then
	echo "==> keeping the existing /etc/panel/panel.conf"
	echo "    the new default is at /etc/panel/panel.conf.new -- compare if"
	echo "    this release added settings"
	install -m 0640 -o root -g "$PANEL_GROUP" "$HERE/etc/panel.conf" /etc/panel/panel.conf.new
else
	echo "==> writing /etc/panel/panel.conf"
	install -m 0640 -o root -g "$PANEL_GROUP" "$HERE/etc/panel.conf" /etc/panel/panel.conf
fi

echo "==> service and log rotation"
# systemd, when it is RUNNING -- /run/systemd/system exists only when
# systemd is PID 1, not merely when its packages are on disk (see
# internal/initsystem). PANEL_INIT=systemd says so where nothing is
# running: an image being assembled in a chroot has no init at all, so
# detection finds nothing, no service file is installed, and the build
# fails afterwards on `systemctl enable` with "Unit panel.service does not
# exist" -- an error about the consequence, three steps from the cause.
# (OpenRC's branch, for Alpine, went at 1.145.10.)
INIT_WANT=${PANEL_INIT:-}
if [ "$INIT_WANT" = systemd ] || { [ -z "$INIT_WANT" ] && [ -d /run/systemd/system ]; }; then
	INIT=systemd
	install -d /etc/systemd/system
	install -m 0644 "$HERE/etc/panel.service" /etc/systemd/system/panel.service
	# Quiet: on a machine where /run/systemd/system exists systemctl does
	# too, so a failure here is an oddity rather than news, and a bare
	# "systemctl: not found" in the middle of an otherwise clean install
	# reads as though something broke.
	systemctl daemon-reload >/dev/null 2>&1 || true
else
	INIT=unknown
	echo "    systemd is not running here, so panel.service was not installed:" >&2
	echo "    it is in $HERE/etc/ -- re-run with PANEL_INIT=systemd to install it" >&2
	echo "    (inside a chroot or an image build there is no init to detect)" >&2
fi
install -d /etc/logrotate.d
install -m 0644 "$HERE/etc/panel.logrotate" /etc/logrotate.d/panel
# The copies of dnsmasq's log logrotate kept before 1.158.0: lookups are
# kept a day at most (decision 257), and the broker keeps the log itself.
rm -f /var/log/dnsmasq.log.[0-9]*

echo
echo "Installed."
echo
case "$INIT" in
systemd)
	echo "    systemctl enable --now panel"
	;;
*)
	echo "    (install a service file first -- see above)"
	;;
esac
cat << 'DONE'

Then create the first account -- there is no default one, and no way to
make one from the browser:

    panelctl -f /etc/panel/panel.conf user add admin -roles admin

The panel answers on https://<this machine> with a certificate it
generates for itself, so the first visit warns about it. Compare the
fingerprint it logged at first start with the one the browser shows:

    grep -A1 fingerprint /var/log/panel/panel.log
DONE
INSTALLER
chmod +x "$STAGE/install.sh"

# ARCH, inside the release, because the FILENAME is not evidence.
#
# The manifest proves the tarball is intact. It says nothing about whether
# the binaries can run here, and an arm64 release uploaded to an x86_64
# appliance passes every check the panel makes: the files are all present,
# every checksum matches, the version reads correctly. It installs, and
# then the panel does not come back.
#
# The unconfirmed-upgrade rule does recover from that on the second boot,
# which is exactly what it is for -- but recovering from a mistake nobody
# can see beforehand is worse than refusing it, and the fact needed to
# refuse is one word.
printf '%s\n' "$ARCH" > "$STAGE/ARCH"

# What was built, for somebody checking a download against what they
# expected rather than trusting the filename.
(cd "$STAGE" && find . -type f | sort | xargs sha256sum > MANIFEST.sha256)

echo "==> packing"
# Named for what it IS. This said "amd64" unconditionally, which was true
# until ARCH became a parameter and would then have put an arm64 build in a
# file called amd64 -- a mislabel nothing detects, because the binaries load
# fine on the build host and fail on the appliance at start.
TARBALL="$OUT/panel-$VERSION-linux-$ARCH.tar.gz"
tar -czf "$TARBALL" -C "$OUT" "panel-$VERSION"
(cd "$OUT" && sha256sum "$(basename "$TARBALL")" > "$(basename "$TARBALL").sha256")

echo
echo "    $TARBALL"
echo "    $(wc -c < "$TARBALL" | tr -d ' ') bytes"
echo
echo "On the appliance:"
echo "    tar -xzf $(basename "$TARBALL")"
echo "    ./panel-$VERSION/install.sh"
