#!/bin/sh
# Every picture on the website, in both themes, into site/img as WebP
# (1.199.1). Needs Playwright with Chromium, and Python with Pillow.
set -eu
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
cd "$ROOT"
for scheme in light dark; do
	node scripts/site-shots/shots.cjs "$TMP" home "$scheme" wide
	for p in network household nas apps; do
		node scripts/site-shots/shots.cjs "$TMP" "$p" "$scheme" phone
	done
	node scripts/site-shots/shots.cjs "$TMP" sort "$scheme" mid
done
python3 - "$TMP" "$ROOT/site/img" <<'PY'
import sys
from PIL import Image
src, dst = sys.argv[1], sys.argv[2]
names = {'home-wide': 'home-wide', 'network-phone': 'network-phone', 'household-phone': 'household-phone',
         'nas-phone': 'nas-phone', 'apps-phone': 'apps-phone', 'sort-mid': 'new-devices'}
for shot, name in names.items():
    for scheme in ('light', 'dark'):
        Image.open(f'{src}/{shot}-{scheme}.png').convert('RGB').save(f'{dst}/{name}-{scheme}.webp', 'WEBP', quality=86, method=6)
        print(f'site/img/{name}-{scheme}.webp')
PY
