#!/bin/sh
# The Unbound file against the Unbound the appliance installs (1.201.2).
#
# 1.201.0 shipped a keyword no Unbound has, because the file had only met
# the build machine's Unbound, and only in its plain shape. This builds
# the upstream release Debian's image suite ships (trixie: 1.22.0), the
# way Debian builds it as far as the file cares (no chroot), once, into a
# cache outside the tree; then runs internal/unboundconf's tests with it
# first on PATH: every shape through its unbound-checkconf, and the live
# test with its unbound and unbound-control.
#
# When the images' SUITE moves, move UNBOUND_VERSION with it.
set -eu
UNBOUND_VERSION=${UNBOUND_VERSION:-1.22.0}
GO=${GO:-go}
cache=${XDG_CACHE_HOME:-$HOME/.cache}/panel/unbound-$UNBOUND_VERSION
root=$(cd "$(dirname "$0")/.." && pwd)

suite=$(sed -n 's/^SUITE=\${SUITE:-\([a-z]*\)}$/\1/p' "$root/scripts/debian-image.sh")
if [ "$suite" != "trixie" ]; then
	echo "FAIL scripts/debian-image.sh builds $suite; UNBOUND_VERSION here is trixie's" >&2
	exit 1
fi

if [ ! -x "$cache/sbin/unbound-checkconf" ]; then
	work=$(mktemp -d)
	trap 'rm -rf "$work"' EXIT
	echo "building Unbound $UNBOUND_VERSION into $cache"
	git clone -q --depth 1 -b "release-$UNBOUND_VERSION" https://github.com/NLnetLabs/unbound "$work/src" 2>/dev/null
	(cd "$work/src" &&
		./configure -q --prefix="$cache" --with-chroot-dir="" --with-libexpat=/usr --with-ssl=/usr --disable-flto >/dev/null &&
		make -j"$(nproc)" >/dev/null 2>&1 && make install >/dev/null 2>&1)
fi
got=$("$cache/sbin/unbound" -V | sed -n 's/^Version //p')
if [ "$got" != "$UNBOUND_VERSION" ]; then
	echo "FAIL the cached Unbound is $got, not $UNBOUND_VERSION" >&2
	exit 1
fi
cd "$root"
out=$(mktemp)
if ! PATH="$cache/sbin:$PATH" UNBOUND_CHECKCONF="$cache/sbin/unbound-checkconf" \
	$GO test -count=1 -v -run 'Unbound|EveryShape|StartsAsDebian' ./internal/unboundconf >"$out" 2>&1; then
	grep -vE '^=== ' "$out" >&2
	rm -f "$out"
	echo "FAIL the file and Unbound $UNBOUND_VERSION" >&2
	exit 1
fi
grep -E 'checked with' "$out" | sed 's/^ */  /'
rm -f "$out"
echo "  ok   the file is one Unbound $UNBOUND_VERSION takes, in every shape, and it answers as it should"
