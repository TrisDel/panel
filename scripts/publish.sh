#!/bin/sh
# The website and its downloads, published (1.174.0): the site made, with
# the signed list a panel reads each day; the downloads put in their R2
# bucket, the list last; then the site deployed to its Cloudflare Worker
# (site/wrangler.toml), last, so no page links a file not there yet.
#
#   SIGNING_KEY=~/.config/panel/release-signing.pem \
#   DOWNLOAD_URL=https://downloads.example.com R2_BUCKET=panel-bucket \
#     make publish
#
# Wrangler signs in with `wrangler login` once, or CLOUDFLARE_API_TOKEN.
# TURNSTILE_SITE_KEY puts the contact form on the site (1.181.0; README,
# "The website's contact form"); without it, the site has none.
# DRY_RUN=1 makes the site and says what it would upload and deploy.
#
# PAGES_ONLY=1 SITE_URL=https://<the site> make publish (1.205.4): the
# pages again -- the manual, home, changelog -- beside the release already
# published, read from the site's own download page: no release to build,
# nothing uploaded, latest.json and the bucket left as they are, and the
# version shown the published one. For a change to the words alone.
# Last, the bucket is pruned to the newest KEEP_RELEASES versions (default
# 2, the current and the one before; 0 keeps everything): scripts/site-prune.sh.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

missing=""
if [ "${PAGES_ONLY:-}" = 1 ]; then
	[ -n "${SITE_URL:-}" ] || missing="$missing SITE_URL (the published site, whose downloads stay)"
	[ -z "$missing" ] || { echo "not set:$missing" >&2; exit 2; }
fi
[ "${PAGES_ONLY:-}" = 1 ] || [ -n "${DOWNLOAD_URL:-}" ] || missing="$missing DOWNLOAD_URL (the bucket's address)"
[ "${PAGES_ONLY:-}" = 1 ] || [ -n "${R2_BUCKET:-}" ] || missing="$missing R2_BUCKET (the bucket's name)"
[ "${PAGES_ONLY:-}" = 1 ] || [ -n "${SIGNING_KEY:-}" ] || missing="$missing SIGNING_KEY (the key that signs latest.json)"
if [ -n "$missing" ]; then
	echo "not set:$missing" >&2
	exit 2
fi

# Wrangler: installed, or through npx.
if command -v wrangler >/dev/null 2>&1; then
	WRANGLER="wrangler"
elif command -v npx >/dev/null 2>&1; then
	WRANGLER="npx --yes wrangler@4"
else
	echo "wrangler is not installed (npm install -g wrangler), and there is no npx to run it" >&2
	exit 1
fi

OUT=${SITE_OUT:-"$ROOT/dist/site"}
# A release without its images (1.207.1): the ones last published are
# carried, read from the site itself -- which needs its address. Without
# it they would leave the download page, and later the bucket.
VERSION=$(sed -n 's/^VERSION = //p' "$ROOT/Makefile")
NOPRUNE=""
# What the bucket holds (1.209.2): the files a release without images
# carries, read where they are. Unreadable, the site is asked (SITE_URL).
if [ "${PAGES_ONLY:-}" != 1 ] && [ -n "${R2_BUCKET:-}" ] && command -v rclone >/dev/null 2>&1; then
	mkdir -p "$(dirname "$OUT")"
	if sh scripts/site-published.sh > "$OUT.published.json"; then
		export PUBLISHED_LIST="$OUT.published.json"
		echo "==> the bucket holds: $(sed -n 's/.*"file": *"\([^"]*\)".*/\1/p' "$PUBLISHED_LIST" | tr '\n' ' ')"
	else
		echo "WARNING: the bucket's files could not be listed; asking the site instead" >&2
	fi
fi
if [ "${PAGES_ONLY:-}" != 1 ] && [ -z "${SITE_URL:-}" ] && [ -z "${PUBLISHED_LIST:-}" ] && ls "${SITE_DIST:-$ROOT/dist}/panel-$VERSION"-linux-*.tar.gz >/dev/null 2>&1 && ! ls "${SITE_DIST:-$ROOT/dist}/panel-$VERSION"-*.img.xz "${SITE_DIST:-$ROOT/dist}/panel-$VERSION"-*.iso >/dev/null 2>&1; then
	echo "WARNING: no images of $VERSION in dist/, the bucket can't be listed and SITE_URL is not set:" >&2
	echo "the images published before can't be found, so the bucket isn't pruned. Set SITE_URL in ~/.config/panel/ship.env." >&2
	NOPRUNE=1
fi
echo "==> the site"
PUBLISHING=1 node scripts/site.mjs site "$OUT"
if [ "${PAGES_ONLY:-}" = 1 ]; then
	echo "==> the pages alone, to its Worker (no downloads, latest.json and the bucket as they are)"
	if [ "${DRY_RUN:-}" = 1 ]; then
		echo "would run: $WRANGLER deploy --config site/wrangler.toml"
		exit 0
	fi
	$WRANGLER deploy --config site/wrangler.toml
	exit 0
fi
# Nothing built to download (a change to the pages alone): the site still goes.
if [ -d "$OUT-uploads" ] && [ -n "$(ls -A "$OUT-uploads")" ]; then
	echo "==> the downloads, to $R2_BUCKET"
	SITE_UPLOADS="$OUT-uploads" sh scripts/site-upload.sh
else
	echo "==> no downloads in dist/ for this version: the pages alone"
fi
echo "==> the site, to its Worker"
if [ "${DRY_RUN:-}" = 1 ]; then
	echo "would run: $WRANGLER deploy --config site/wrangler.toml"
	echo "==> the bucket, pruned (dry run)"
	[ -n "$NOPRUNE" ] || { command -v rclone >/dev/null 2>&1 && KEEP_LIST="$OUT/download/files.json" sh scripts/site-prune.sh || true; }
	exit 0
fi
$WRANGLER deploy --config site/wrangler.toml
# After the deploy, so the page still up until now never links a removed file.
echo "==> the bucket, pruned to the newest ${KEEP_RELEASES:-2} releases"
if [ -n "$NOPRUNE" ]; then
	echo "==> the bucket, not pruned: the images published before couldn't be found, and would go"
	exit 0
fi
KEEP_LIST="$OUT/download/files.json" sh scripts/site-prune.sh || echo "WARNING: the bucket was not pruned; the site and its downloads are published" >&2
