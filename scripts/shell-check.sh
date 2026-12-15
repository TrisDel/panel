#!/bin/sh
# Every shell script parses, and none of them contains a C comment.
#
# `sh -n` checks syntax and passes a script containing `/* ... */`,
# because that is syntactically a command whose name is a glob. At
# runtime it tries to execute /bin, and with `set -eu` the script dies
# there -- halfway through whatever it was doing.
#
# This has now happened twice: once in the logrotate config, where the
# comment was read as a filename and the whole rule silently skipped, and
# once in a setup script (Alpine's, since removed), where it would have
# left a machine half-converted. Both times the tool's own checker said the file was
# fine.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

failed=0

# Every shell script in the tree, including the ones without a .sh name.
FILES="$(ls scripts/*.sh internal/testns/*.sh 2>/dev/null) scripts/panel-dhcp-device"

for f in $FILES; do
	[ -f "$f" ] || continue

	if ! sh -n "$f" 2>/dev/null; then
		echo "  FAIL $f does not parse"
		sh -n "$f" 2>&1 | sed 's/^/         /'
		failed=$((failed + 1))
		continue
	fi

	# `#!` on line 1, or the kernel does not know what runs the file.
	#
	# debian-image.sh carried a ten-line comment ABOVE its `#!/bin/sh`
	# until 1.91.1 -- an edit meant for line 566 that landed at the top.
	# Run as `sh script` it worked, which is why nobody noticed; run as
	# ./script it is not a script at all. And a comment that ends up in
	# the wrong place usually means the code it describes is still in the
	# right place: in that case, a block the comment said was gone.
	if [ "$(head -c 2 "$f")" != "#!" ]; then
		echo "  FAIL $f does not start with #!"
		head -n 1 "$f" | sed 's/^/         line 1: /'
		failed=$((failed + 1))
		continue
	fi

	# A line that opens or closes a C comment. Anchored at the start of
	# the line so a `*/` inside a string or a sed expression does not
	# count -- those are common and harmless.
	if grep -nE '^[[:space:]]*(/\*|\*/)' "$f" > /dev/null 2>&1; then
		echo "  FAIL $f contains a C-style comment"
		grep -nE '^[[:space:]]*(/\*|\*/)' "$f" | sed 's/^/         /'
		echo "         sh -n accepts this; at runtime it executes a glob"
		failed=$((failed + 1))
		continue
	fi

	echo "  ok   $f"
done

echo
if [ "$failed" != "0" ]; then
	echo "$failed failure(s)"
	exit 1
fi
echo "shell: every script parses, and none of them is written in C"
