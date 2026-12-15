#!/bin/sh
# Put the website's downloads in an R2 bucket (1.172.0; design/appliances.md,
# decision 311). The site itself goes on a Cloudflare Worker, which serves
# files of 25 MiB at most; the images are hundreds of MB, so they live in a
# bucket of their own, on its own address, and the download page links there.
#
#   SIGNING_KEY=~/.config/panel/release-signing.pem \
#     DOWNLOAD_URL=https://downloads.example.com make site
#   R2_BUCKET=panel-downloads sh scripts/site-upload.sh
#
# With the releases goes latest.json, signed: what each panel reads once a
# day to find a new version (1.174.0, decisions 319-322).
#
# With rclone, which uploads a large file in parts (R2's S3 API); set it up
# once as Cloudflare's guide says, a remote called "r2" (R2_REMOTE for
# another name). DRY_RUN=1 says what it would do and does nothing.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
FROM=${SITE_UPLOADS:-"$ROOT/dist/site-uploads"}
REMOTE=${R2_REMOTE:-r2}
BUCKET=${R2_BUCKET:-}

if [ -z "$BUCKET" ]; then
	echo "R2_BUCKET is not set: the bucket the downloads go in" >&2
	exit 2
fi
if [ ! -d "$FROM" ] || [ -z "$(ls -A "$FROM")" ]; then
	echo "nothing to upload in $FROM: make the site with DOWNLOAD_URL set first" >&2
	exit 2
fi
if [ "${DRY_RUN:-}" = 1 ]; then
	for f in "$FROM"/*; do
		echo "would put $(basename "$f") in $REMOTE:$BUCKET"
	done
	exit 0
fi
if ! command -v rclone >/dev/null 2>&1; then
	echo "rclone is not installed (apt install rclone), or use DRY_RUN=1 to see the files" >&2
	exit 1
fi
# rclone set up, with the remote (1.174.0): said how, rather than rclone's own words.
if ! rclone listremotes 2>/dev/null | grep -qx "$REMOTE:"; then
	cat >&2 <<EOF
rclone has no remote called "$REMOTE". Once, with an R2 API token (Object Read
& Write, for this bucket) from the Cloudflare dashboard, R2, Manage R2 API Tokens,
add to ~/.config/rclone/rclone.conf (then chmod 600 it):

  [$REMOTE]
  type = s3
  provider = Cloudflare
  access_key_id = <the token's Access Key ID>
  secret_access_key = <its Secret Access Key>
  endpoint = https://<account id>.r2.cloudflarestorage.com
  acl = private

and see that it reaches the bucket: rclone ls $REMOTE:$BUCKET
EOF
	exit 1
fi
# --s3-no-check-bucket: the bucket exists; asking to make it needs a wider token.
# The releases and images first, and the list naming them last, so a panel
# looking in between does not find a list whose release is not there yet
# (1.174.0). The list is not to be kept by a cache: a panel asks for it each day.
rclone copy --s3-no-check-bucket --progress --exclude 'latest.json*' "$FROM" "$REMOTE:$BUCKET"
if [ -f "$FROM/latest.json" ]; then
	rclone copy --s3-no-check-bucket --header-upload "Cache-Control: no-cache" \
		--include 'latest.json.sig' --include 'latest.json' "$FROM" "$REMOTE:$BUCKET"
fi
echo "the downloads are in $REMOTE:$BUCKET"
