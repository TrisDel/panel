#!/bin/sh
# panel-relay's release holds what a VPS needs (1.151.0): the program for
# amd64 and arm64 -- each built for what its name says -- its unit, its
# man page and install.sh, and the version the Makefile says.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
VERSION=$(awk -F'= *' '/^VERSION/ {print $2; exit}' Makefile)
OUT=$(mktemp -d)
trap 'rm -rf "$OUT"' EXIT INT TERM

OUT="$OUT" sh scripts/relay-release.sh > /dev/null
tar xzf "$OUT/panel-relay-$VERSION.tar.gz" -C "$OUT"
D="$OUT/panel-relay-$VERSION"
failed=0
check() {
	if [ "$2" = "$3" ]; then
		echo "  ok   $1"
	else
		echo "  FAIL $1: expected $2, got $3"
		failed=$((failed + 1))
	fi
}
# The ELF header's machine, two bytes at 18: 3e00 amd64, b700 arm64.
machine() { od -An -tx1 -j18 -N2 "$1" | tr -d ' \n'; }
check "the amd64 program is amd64" "3e00" "$(machine "$D/panel-relay-amd64")"
check "the arm64 program is arm64" "b700" "$(machine "$D/panel-relay-arm64")"
for f in install.sh panel-relay.service panel-relay.8; do
	check "it has $f" yes "$([ -s "$D/$f" ] && echo yes || echo no)"
done
check "install.sh is the install script" yes "$(cmp -s "$D/install.sh" scripts/relay-install.sh && echo yes || echo no)"
check "the unit runs the program install.sh puts in place" yes \
	"$(grep -q '^ExecStart=/usr/local/bin/panel-relay ' "$D/panel-relay.service" && grep -q 'install -m 0755 "$HERE/$BIN" /usr/local/bin/panel-relay' "$D/install.sh" && echo yes || echo no)"
if [ "$(uname -m)" = x86_64 ]; then
	check "it says its version" "panel-relay $VERSION" "$("$D/panel-relay-amd64" version)"
fi
[ "$failed" = 0 ] && echo "relay release: complete" || { echo "relay release: $failed wrong"; exit 1; }
