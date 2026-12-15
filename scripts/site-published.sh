#!/bin/sh
# What the bucket holds for download (1.209.2), as the site's
# download/files.json is written: each file of a kind with its size and
# its SHA-256 (from the .sha256 beside it). Read by publish.sh before the
# site is built, so a release without images carries the ones the bucket
# has -- the bucket being where the files are, the site only says so.
#
#   sh scripts/site-published.sh > list.json
#
# R2_REMOTE (default r2), R2_BUCKET, DOWNLOAD_URL. Exits non-zero, saying
# why, when the bucket can't be read.
set -eu
REMOTE=${R2_REMOTE:-r2}
BUCKET=${R2_BUCKET:?R2_BUCKET is not set}
command -v rclone >/dev/null 2>&1 || { echo "rclone is not installed" >&2; exit 2; }
LIST=$(rclone lsjson --files-only --s3-no-check-bucket "$REMOTE:$BUCKET") || {
	echo "the bucket $REMOTE:$BUCKET could not be listed" >&2
	exit 1
}
SUMS=""
for f in $(LIST="$LIST" node -e 'for (const x of JSON.parse(process.env.LIST || "[]")) if (/^[A-Za-z0-9._-]+\.sha256$/.test(x.Name)) console.log(x.Name)'); do
	sum=$(rclone cat --s3-no-check-bucket "$REMOTE:$BUCKET/$f" 2>/dev/null | cut -c1-64) || sum=""
	SUMS="$SUMS${f%.sha256} $sum
"
done
LIST="$LIST" SUMS="$SUMS" WHERE="${DOWNLOAD_URL:-}" node -e '
const list = JSON.parse(process.env.LIST || "[]");
const sums = Object.fromEntries((process.env.SUMS || "").split("\n").filter(Boolean).map((l) => l.split(" ")));
const files = list.filter((x) => !x.Name.endsWith(".sha256") && /^[0-9a-f]{64}$/.test(sums[x.Name] || ""))
  .map((x) => ({ file: x.Name, size: x.Size, sum: sums[x.Name] }));
const vers = files.map((f) => (/(\d+\.\d+\.\d+)/.exec(f.file) || [])[1]).filter(Boolean);
const cmp = (a, b) => { const x = a.split(".").map(Number), y = b.split(".").map(Number); for (let i = 0; i < 3; i++) if (x[i] !== y[i]) return x[i] - y[i]; return 0; };
const version = vers.sort(cmp).pop() || "";
let where = process.env.WHERE || "";
if (where && !where.endsWith("/")) where += "/";
process.stdout.write(JSON.stringify({ version, where, files }, null, 1) + "\n");
'
