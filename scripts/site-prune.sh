#!/bin/sh
# Keep the download bucket small (1.198.2): the newest KEEP_RELEASES
# versions (default 2 -- the current one and the one before) and nothing
# older. Run by scripts/publish.sh after the upload; by hand too:
#
#   R2_BUCKET=panel-bucket sh scripts/site-prune.sh
#   DRY_RUN=1 R2_BUCKET=panel-bucket sh scripts/site-prune.sh   # says, deletes nothing
#
# Only files named for a version are ever touched -- panel-<X.Y.Z>-...,
# panel-relay-<X.Y.Z>... and their .sha256. latest.json, and anything else
# put in the bucket by hand, stay. And nothing is deleted unless the newest
# version there is this tree's: a prune that ran before its upload finished
# would otherwise count the old ones as current.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
REMOTE=${R2_REMOTE:-r2}
BUCKET=${R2_BUCKET:-}
KEEP=${KEEP_RELEASES:-2}

if [ -z "$BUCKET" ]; then
	echo "R2_BUCKET is not set: the bucket to prune" >&2
	exit 2
fi
case "$KEEP" in
'' | *[!0-9]*)
	echo "KEEP_RELEASES is a number of versions: $KEEP" >&2
	exit 2
	;;
esac
if [ "$KEEP" -eq 0 ]; then
	echo "KEEP_RELEASES=0: the bucket is left as it is"
	exit 0
fi
if ! command -v rclone >/dev/null 2>&1; then
	echo "rclone is not installed (apt install rclone)" >&2
	exit 1
fi

CURRENT=$(sed -n 's/^VERSION = //p' "$ROOT/Makefile")
FILES=$(rclone lsf --files-only --s3-no-check-bucket "$REMOTE:$BUCKET")

# The version in a file's name, or nothing.
version_of() {
	printf '%s\n' "$1" | sed -n -E 's/^panel-(relay-)?([0-9]+\.[0-9]+\.[0-9]+)([-.].*)?$/\2/p'
}

VERSIONS=$(for f in $FILES; do version_of "$f"; done | sort -t. -k1,1n -k2,2n -k3,3n -u)
if [ -z "$VERSIONS" ]; then
	echo "no releases in $REMOTE:$BUCKET: nothing to prune"
	exit 0
fi
NEWEST=$(printf '%s\n' "$VERSIONS" | tail -n 1)
if [ "$NEWEST" != "$CURRENT" ]; then
	echo "the newest release in $REMOTE:$BUCKET is $NEWEST, not this tree's $CURRENT: not pruning" >&2
	exit 1
fi
KEPT=$(printf '%s\n' "$VERSIONS" | tail -n "$KEEP")
TOTAL=$(printf '%s\n' "$VERSIONS" | wc -l)
OLD=""
if [ "$TOTAL" -gt "$KEEP" ]; then
	OLD=$(printf '%s\n' "$VERSIONS" | head -n $((TOTAL - KEEP)))
fi
echo "keeping: $(printf '%s ' $KEPT)"
if [ -z "$OLD" ]; then
	echo "nothing older to remove"
	exit 0
fi

# The files the site offers now (1.207.1): an image of an older version,
# carried while newer releases have none of their own, is kept with its
# .sha256 whatever its version. KEEP_LIST is the site's download/files.json.
OFFERED=""
if [ -n "${KEEP_LIST:-}" ] && [ -f "$KEEP_LIST" ]; then
	OFFERED=$(sed -n 's/.*"file": *"\([^"]*\)".*/\1/p' "$KEEP_LIST")
	[ -n "$OFFERED" ] && echo "offered on the site, kept: $(printf '%s ' $OFFERED)"
fi

n=0
for f in $FILES; do
	v=$(version_of "$f")
	[ -n "$v" ] || continue
	if [ -n "$OFFERED" ] && printf '%s\n' "$OFFERED" | grep -qxF "${f%.sha256}"; then
		continue
	fi
	if printf '%s\n' "$OLD" | grep -qxF "$v"; then
		if [ "${DRY_RUN:-}" = 1 ]; then
			echo "would remove $f"
		else
			rclone deletefile --s3-no-check-bucket "$REMOTE:$BUCKET/$f"
			echo "removed $f"
		fi
		n=$((n + 1))
	fi
done
echo "$n old file(s) of $(printf '%s ' $OLD)$( [ "${DRY_RUN:-}" = 1 ] && echo '(dry run)')"
