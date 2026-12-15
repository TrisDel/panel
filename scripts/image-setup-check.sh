#!/bin/sh
# The live image's first-boot script runs to the end.
#
# debian-image.sh writes /usr/local/sbin/panel-live-setup into the image
# from a quoted heredoc. The image cannot be built here -- Debian's mirrors
# are refused -- so until 1.91.1 nothing ever ran that script except a
# real boot, and `sh -n` on debian-image.sh cannot see into it as code.
#
# That let a line survive which read `ip addr add "$LAN_ADDR/$LAN_CIDR"`
# with neither variable set anywhere. Under the script's own `set -eu` it
# stopped there on every machine where a LAN port was found, and
# panel-live-credentials -- which Requires the setup unit -- was skipped.
#
# So: extract the script exactly as the image would carry it, point it at
# a scratch directory instead of /etc and /run, replace the commands it
# calls with stubs that record their arguments, and run it under dash --
# Debian's /bin/sh -- in the cases a real boot meets. Each must exit 0.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
SRC="$ROOT/scripts/debian-image.sh"
SH=$(command -v dash || command -v sh)

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

awk "/<<'SETUP'\$/{f=1;next} /^SETUP\$/{f=0} f" "$SRC" > "$TMP/setup.sh"
lines=$(wc -l < "$TMP/setup.sh")
if [ "$lines" -lt 10 ]; then
	# Counted, and too few is a failure: a renamed heredoc marker would
	# otherwise extract nothing and "run" an empty script successfully.
	echo "  FAIL extracted $lines lines of panel-live-setup from $SRC"
	echo "         the heredoc marker <<'SETUP' ... SETUP was not found"
	exit 1
fi

mkdir -p "$TMP/bin" "$TMP/etc" "$TMP/run"
for c in panelctl chpasswd ip ifup ifdown; do
	printf '#!/bin/sh\necho "%s $*" >> "%s/calls"\n' "$c" "$TMP" > "$TMP/bin/$c"
	chmod +x "$TMP/bin/$c"
done

sed -e "s|CONF=/etc/panel/panel.conf|CONF=$TMP/etc/panel.conf|" \
    -e "s|/run/|$TMP/run/|g" \
    "$TMP/setup.sh" > "$TMP/setup.run.sh"

failed=0
ran=0
run_case() {
	name=$1
	conf=$2
	printf '%s' "$conf" > "$TMP/etc/panel.conf"
	cp "$TMP/etc/panel.conf" "$TMP/conf.before"
	: > "$TMP/calls"
	if out=$(PATH="$TMP/bin:$PATH" "$SH" "$TMP/setup.run.sh" 2>&1); then
		echo "  ok   panel-live-setup runs to the end: $name"
	else
		echo "  FAIL panel-live-setup stopped: $name"
		printf '%s\n' "$out" | sed 's/^/         /'
		failed=$((failed + 1))
	fi
	# THE PASSWORD BEFORE THE PORTS (1.91.7). Detection can take minutes on
	# a bad day; root must not stay locked while it does.
	pw=$(grep -n '^chpasswd' "$TMP/calls" | head -1 | cut -d: -f1)
	det=$(grep -n '^panelctl .*ifaces up' "$TMP/calls" | head -1 | cut -d: -f1)
	if [ -z "$pw" ] || [ -z "$det" ] || [ "$pw" -gt "$det" ]; then
		echo "  FAIL the password is not set before the ports are brought up: $name"
		sed 's/^/         called: /' "$TMP/calls"
		failed=$((failed + 1))
	fi
	# NOTHING DECIDES THE MACHINE IS A ROUTER (1.98.0, decisions 1 and 6):
	# no detection writing wan_iface and lan_iface at boot, and panel.conf
	# as it was.
	if grep -q 'ifaces detect' "$TMP/calls"; then
		echo "  FAIL panel-live-setup still runs detection: $name"
		failed=$((failed + 1))
	fi
	if ! cmp -s "$TMP/etc/panel.conf" "$TMP/conf.before"; then
		echo "  FAIL panel-live-setup changed panel.conf: $name"
		failed=$((failed + 1))
	fi
	ran=$((ran + 1))
}

run_case "Router's LAN port is set (an installed router)" 'lan_iface = enp3s0
'
run_case "no LAN port (a fresh install)" 'lan_iface =
'
run_case "panel.conf has no lan_iface line at all" '# nothing
'

# DETECTION IS BOUNDED (1.91.7). A probe that never ended held the boot,
# the console and the login for minutes; nothing here can simulate that, so
# the line that prevents it is required to be there.
if ! grep -q '^timeout .*panelctl .*ifaces up' "$TMP/setup.sh"; then
	echo "  FAIL panel-live-setup brings the ports up without a time limit"
	failed=$((failed + 1))
fi

# EVERY BOOT ENTRY SAYS `nonetworking` (1.91.7). Without it live-boot
# rewrites /etc/network/interfaces with dhcp on every port, and a dhclient
# on the house side races detection.
awk "/<<'GRUB'\$/{f=1;next} /^GRUB\$/{f=0} f" "$SRC" > "$TMP/grub.cfg"
entries=$(grep -c '^[[:space:]]*linux ' "$TMP/grub.cfg" || true)
if [ "$entries" -eq 0 ]; then
	echo "  FAIL no boot entries found in the grub.cfg heredoc of $SRC"
	failed=$((failed + 1))
elif grep '^[[:space:]]*linux ' "$TMP/grub.cfg" | grep -vq ' nonetworking'; then
	echo "  FAIL a boot entry lets live-boot rewrite /etc/network/interfaces:"
	grep '^[[:space:]]*linux ' "$TMP/grub.cfg" | grep -v ' nonetworking' | sed 's/^/         /'
	failed=$((failed + 1))
else
	echo "  ok   all $entries boot entries keep the image's /etc/network/interfaces"
fi

if [ "$ran" -eq 0 ]; then
	echo "  FAIL no case ran"
	exit 1
fi

echo
if [ "$failed" != "0" ]; then
	echo "$failed failure(s)"
	exit 1
fi
echo "image: the first-boot script ran to the end in $ran case(s)"
