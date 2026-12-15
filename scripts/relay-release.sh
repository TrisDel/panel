#!/bin/sh
# Build panel-relay's release (1.151.0; panel-relay(8)): the program for
# amd64 and arm64, its unit, its man page, and install.sh, in
# dist/panel-relay-<version>.tar.gz -- for the VPS, not for a panel.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

VERSION=$(awk -F'= *' '/^VERSION/ {print $2; exit}' Makefile)
OUT=${OUT:-"$ROOT/dist"}
STAGE="$OUT/panel-relay-$VERSION"
GO=${GO:-go}

rm -rf "$STAGE"
mkdir -p "$STAGE"
for arch in amd64 arm64; do
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch $GO build -trimpath \
		-ldflags "-s -w -X main.version=$VERSION" -o "$STAGE/panel-relay-$arch" ./cmd/panel-relay
done
cp etc/panel-relay.service man/panel-relay.8 "$STAGE/"
cp scripts/relay-install.sh "$STAGE/install.sh"
tar czf "$OUT/panel-relay-$VERSION.tar.gz" -C "$OUT" "panel-relay-$VERSION"
rm -rf "$STAGE"
echo "$OUT/panel-relay-$VERSION.tar.gz"
