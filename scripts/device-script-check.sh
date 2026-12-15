#!/bin/sh
# panel-dhcp-device records what a device said, and nothing a device can
# say gets it to do anything else (1.91.8).
#
# Run under dash, Debian's /bin/sh, as dnsmasq would run it -- with the
# environment dnsmasq 2.91 was measured to set -- against a scratch
# directory in place of /var/lib/misc/panel-devices.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
SH=$(command -v dash || command -v sh)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/devices"
sed "s|^DIR=/var/lib/misc/panel-devices\$|DIR=$TMP/devices|" \
	"$ROOT/scripts/panel-dhcp-device" > "$TMP/script"
if ! grep -q "^DIR=$TMP/devices\$" "$TMP/script"; then
	echo "  FAIL the script's DIR= line was not found to redirect"
	exit 1
fi

failed=0
fail() { echo "  FAIL $*"; failed=$((failed + 1)); }
ok() { echo "  ok   $*"; }
run() { env -i PATH="$PATH" "$@" "$SH" "$TMP/script" "$ACTION" "$MAC" 192.168.50.150 "${HOST:-}" || fail "exited non-zero"; }
rec() { cat "$TMP/devices/$1" 2>/dev/null || true; }

# A real request, as measured.
ACTION=add MAC=d6:84:c4:b0:fe:3d HOST=espthing
run DNSMASQ_REQUESTED_OPTIONS=1,3,6,12,15,28,42 DNSMASQ_VENDOR_CLASS="udhcp 1.36.1" DNSMASQ_SUPPLIED_HOSTNAME=espthing
r=$(rec d6-84-c4-b0-fe-3d)
case "$r" in
*"options=1,3,6,12,15,28,42"*"vendor=udhcp 1.36.1"*"hostname=espthing"*"seen="*) ok "a request is recorded" ;;
*) fail "a request was not recorded: $r" ;;
esac

# dnsmasq replaying leases at start, and a lease ending: no request behind
# either, and neither may wipe what the device said.
ACTION=old
run
ACTION=del
run DNSMASQ_DATA_MISSING=1
if [ "$(rec d6-84-c4-b0-fe-3d)" = "$r" ]; then ok "a restart or a lease ending keeps the record"; else fail "the record was changed without a request"; fi

# A vendor class with a newline in it must not add a line to the record.
ACTION=add MAC=02:00:00:00:00:02 HOST=
run DNSMASQ_REQUESTED_OPTIONS=1,3 DNSMASQ_VENDOR_CLASS="$(printf 'evil\nhostname=injected')"
if rec 02-00-00-00-00-02 | grep -q '^hostname=injected'; then fail "a newline in the vendor class wrote its own line"; else ok "control characters cannot add lines"; fi

# Shell syntax in a value is data.
run DNSMASQ_REQUESTED_OPTIONS='1,3' DNSMASQ_VENDOR_CLASS='$(touch '"$TMP"'/pwned)`touch '"$TMP"'/pwned2`'
if [ -e "$TMP/pwned" ] || [ -e "$TMP/pwned2" ]; then fail "a vendor class was executed"; else ok "a vendor class is never executed"; fi

# Anything but a MAC names no file.
for bad in "../../etc/x" "02:00:00:00:00:0" "AA:BB:CC:DD:EE:FF" "02:00:00:00:00:02/x"; do
	MAC=$bad
	run DNSMASQ_REQUESTED_OPTIONS=1,3
done
n=$(ls -A "$TMP/devices" | wc -l)
if [ "$n" -eq 2 ]; then ok "only a MAC names a record"; else fail "expected 2 records, found $n:"; ls -A "$TMP/devices" | sed 's/^/         /'; fi

# A long value is cut.
MAC=02:00:00:00:00:03
run DNSMASQ_REQUESTED_OPTIONS=1,3 DNSMASQ_VENDOR_CLASS="$(printf '%0300d' 0)"
len=$(sed -n 's/^vendor=//p' "$TMP/devices/02-00-00-00-00-03" | tr -d '\n' | wc -c)
if [ "$len" -le 100 ]; then ok "a long value is cut to 100"; else fail "a vendor class of $len characters was kept"; fi

echo
if [ "$failed" != 0 ]; then echo "$failed failure(s)"; exit 1; fi
echo "device script: records what a device said, and only that"
