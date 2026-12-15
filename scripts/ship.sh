#!/bin/sh
# Everything for a release, in order, with its progress (1.198.2): the
# signing key's public half, the releases for amd64 and arm64, the Pi, R5S
# and PC images, panel-relay, then the site and its downloads published
# and the bucket pruned to the newest two versions. `make ship` runs it.
#
#   sh scripts/ship.sh                 everything
#   sh scripts/ship.sh --list          the steps, and what each runs
#   sh scripts/ship.sh --plan          what would run, and nothing run
#   sh scripts/ship.sh --from r5s      from a step on (after one failed)
#   sh scripts/ship.sh --only publish  one step, or several: --only pi,r5s
#   sh scripts/ship.sh --skip pc       all but these
#   sh scripts/ship.sh --updates       the releases and the site only: no
#                                      images, no panel-relay (make updates)
#
# Settings: from the environment, or ~/.config/panel/ship.env (SHIP_ENV for
# another file), a shell file of NAME=value lines:
#
#   DOWNLOAD_URL=https://downloads.example.com
#   R2_BUCKET=panel-bucket
#   TURNSTILE_SITE_KEY=0x...            (optional: the contact form)
#   SIGNING_KEY=~/.config/panel/release-signing.pem   (this by default)
#   KEEP_RELEASES=2                     (versions kept in the bucket; 0: all)
#   SITE_URL=https://panel.example.com  (the site: a release without images
#                                        keeps offering the last ones from it)
#
# The images need root: sudo is asked for once at the start and kept fresh
# while the build runs. Each step's output goes to dist/ship-logs/; on a
# terminal, the line below the step says what it is doing now.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

# --- settings ------------------------------------------------------------
ENVFILE=${SHIP_ENV:-"$HOME/.config/panel/ship.env"}
if [ -f "$ENVFILE" ]; then
	# shellcheck disable=SC1090
	set -a
	. "$ENVFILE"
	set +a
fi
SIGNING_KEY=${SIGNING_KEY:-"$HOME/.config/panel/release-signing.pem"}
case "$SIGNING_KEY" in "~/"*) SIGNING_KEY="$HOME/${SIGNING_KEY#\~/}" ;; esac
export SIGNING_KEY
VERSION=$(sed -n 's/^VERSION = //p' Makefile)
AMD="dist/panel-$VERSION-linux-amd64.tar.gz"
ARM="dist/panel-$VERSION-linux-arm64.tar.gz"
LOGS="dist/ship-logs"
export AMD ARM

# --- the steps -----------------------------------------------------------
# name|title|needs root|command
STEPS='key|Signing key restored|no|node scripts/release-key.mjs restore "$SIGNING_KEY"
amd64|Release, amd64|no|make release
arm64|Release, arm64|no|make release ARCH=arm64
pi|Raspberry Pi image|yes|sh scripts/pi-image.sh "$ARM"
r5s|NanoPi R5S image|yes|sh scripts/r5s-image.sh "$ARM"
pc|PC image (amd64)|yes|sh scripts/debian-image.sh "$AMD"
relay|panel-relay|no|make relay
publish|Site and downloads published, bucket pruned|no|make publish'

names() { printf '%s\n' "$STEPS" | cut -d'|' -f1; }
field() { printf '%s\n' "$STEPS" | awk -F'|' -v n="$1" -v f="$2" '$1 == n { print $f }'; }

usage() {
	sed -n '2,/^set -eu/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
	exit "${1:-0}"
}

# --- arguments -----------------------------------------------------------
FROM="" ONLY="" SKIP="" PLAN=0
while [ $# -gt 0 ]; do
	case "$1" in
	--from) FROM=${2:-}; shift 2 ;;
	--from=*) FROM=${1#*=}; shift ;;
	--only) ONLY=${2:-}; shift 2 ;;
	--only=*) ONLY=${1#*=}; shift ;;
	--skip) SKIP=${2:-}; shift 2 ;;
	--skip=*) SKIP=${1#*=}; shift ;;
	--plan | --dry-run) PLAN=1; shift ;;
	# The releases and the site (1.207.1): images and panel-relay as last published.
	--updates) SKIP="pi,r5s,pc,relay"; shift ;;
	--list)
		printf '%s\n' "$STEPS" | awk -F'|' '{ printf "  %-8s %-46s %s%s\n", $1, $2, $4, ($3 == "yes" ? "   (as root)" : "") }'
		exit 0
		;;
	-h | --help) usage 0 ;;
	*) echo "not an option: $1 (--help says which there are)" >&2; exit 2 ;;
	esac
done
for s in $(printf '%s' "$FROM,$ONLY,$SKIP" | tr ',' ' '); do
	if ! names | grep -qxF "$s"; then
		echo "no step called $s; the steps: $(names | tr '\n' ' ')" >&2
		exit 2
	fi
done

# The steps to run, in order.
SELECTED=""
started=0
[ -z "$FROM" ] && started=1
for s in $(names); do
	[ "$s" = "$FROM" ] && started=1
	[ "$started" = 1 ] || continue
	if [ -n "$ONLY" ] && ! printf '%s\n' "$ONLY" | tr ',' '\n' | grep -qxF "$s"; then continue; fi
	if [ -n "$SKIP" ] && printf '%s\n' "$SKIP" | tr ',' '\n' | grep -qxF "$s"; then continue; fi
	SELECTED="$SELECTED $s"
done
SELECTED=${SELECTED# }
if [ -z "$SELECTED" ]; then
	echo "no steps left to run" >&2
	exit 2
fi
has() { case " $SELECTED " in *" $1 "*) return 0 ;; esac; return 1; }
TOTAL=$(printf '%s\n' $SELECTED | wc -l | tr -d ' ')

# --- how it looks --------------------------------------------------------
if [ -t 1 ]; then
	TTY=1
	B=$(printf '\033[1m') D=$(printf '\033[2m') G=$(printf '\033[32m') R=$(printf '\033[31m') Y=$(printf '\033[33m') N=$(printf '\033[0m')
else
	TTY=0 B="" D="" G="" R="" Y="" N=""
fi
cols() { c=$(stty size 2>/dev/null | cut -d' ' -f2); [ -n "$c" ] && [ "$c" -gt 40 ] 2>/dev/null && echo "$c" || echo 100; }
ESC=$(printf '\033')
clock() { printf '%d:%02d' $(($1 / 60)) $(($1 % 60)); }
say() { printf '%s\n' "$*"; }
problem() { printf '%s%s%s\n' "$R" "$*" "$N" >&2; }

say "${B}panel $VERSION${N}: $(printf '%s ' $SELECTED)"

if [ "$PLAN" = 1 ]; then
	i=0
	for s in $SELECTED; do
		i=$((i + 1))
		cmd=$(field "$s" 4)
		[ "$(field "$s" 3)" = yes ] && cmd="sudo $cmd"
		printf '  [%d/%d] %-46s %s\n' "$i" "$TOTAL" "$(field "$s" 2)" "$(eval "printf '%s' \"$cmd\"")"
	done
	exit 0
fi

# --- before anything: what each step will need ----------------------------
missing=""
need() { command -v "$1" >/dev/null 2>&1 || missing="$missing
  $1: $2"; }
need node "Node.js"
need make "make"
if has amd64 || has arm64 || has relay; then need go "Go"; need gcc "gcc"; fi
if has arm64; then need aarch64-linux-gnu-gcc "the arm64 cross compiler (apt install gcc-aarch64-linux-gnu)"; fi
if has pi || has r5s || has pc; then need sudo "sudo"; need xz "xz-utils"; fi
if has key || has publish; then
	[ -f "$SIGNING_KEY" ] || missing="$missing
  the signing key: $SIGNING_KEY is not there (node scripts/release-key.mjs new makes one, once)"
fi
if has publish || has amd64 || has arm64; then
	[ -n "${DOWNLOAD_URL:-}" ] || missing="$missing
  DOWNLOAD_URL: not set (in $ENVFILE or the environment); a release without it never looks for updates"
fi
if has publish; then
	[ -n "${R2_BUCKET:-}" ] || missing="$missing
  R2_BUCKET: not set (in $ENVFILE or the environment)"
	need rclone "rclone (apt install rclone), with a remote called ${R2_REMOTE:-r2}"
	if command -v rclone >/dev/null 2>&1 && ! rclone listremotes 2>/dev/null | grep -qx "${R2_REMOTE:-r2}:"; then
		missing="$missing
  rclone has no remote called ${R2_REMOTE:-r2} (sh scripts/site-upload.sh says how to add it)"
	fi
	command -v wrangler >/dev/null 2>&1 || need npx "wrangler, or npx to run it"
fi
# The images read the releases: built in this run, or there already.
for pair in "pi:$ARM" "r5s:$ARM" "pc:$AMD"; do
	s=${pair%%:*} f=${pair#*:}
	if has "$s"; then
		case "$f" in *amd64*) b=amd64 ;; *) b=arm64 ;; esac
		has "$b" || [ -f "$f" ] || missing="$missing
  $f: the $s image is made from it; run the $b step too"
	fi
done
if [ -n "$missing" ]; then
	problem "Not ready:$missing"
	exit 1
fi
# DOWNLOAD_URL goes to the releases too: what a panel fetches its updates from.
export DOWNLOAD_URL="${DOWNLOAD_URL:-}" R2_BUCKET="${R2_BUCKET:-}" TURNSTILE_SITE_KEY="${TURNSTILE_SITE_KEY:-}"
mkdir -p "$LOGS"
free=$(df -Pk dist | awk 'NR == 2 { print int($4 / 1048576) }')
if [ -n "$free" ] && [ "$free" -lt 15 ] && { has pi || has r5s || has pc; }; then
	say "${Y}Only ${free} GB free under dist/; the images need about 15.${N}"
fi

# Root, once, for the images: asked now, and kept fresh while the build runs.
KEEPALIVE=""
if has pi || has r5s || has pc; then
	say "${D}The images need root; sudo asks once:${N}"
	sudo -v
	(while kill -0 $$ 2>/dev/null; do sudo -n true 2>/dev/null; sleep 50; done) &
	KEEPALIVE=$!
fi

PID=""
cleanup() {
	[ -n "$KEEPALIVE" ] && kill "$KEEPALIVE" 2>/dev/null || true
}
interrupted() {
	if [ -n "$PID" ]; then
		pkill -TERM -P "$PID" 2>/dev/null || true
		kill -TERM "$PID" 2>/dev/null || true
	fi
	[ "$TTY" = 1 ] && printf '\r\033[K'
	problem "Stopped. To go on from where it was: sh scripts/ship.sh --from ${CURRENT:-key}"
	cleanup
	exit 130
}
trap interrupted INT TERM
trap cleanup EXIT

# --- running -------------------------------------------------------------
START=$(date +%s)
SUMMARY=""
i=0
for s in $SELECTED; do
	i=$((i + 1))
	CURRENT=$s
	title=$(field "$s" 2)
	cmd=$(field "$s" 4)
	[ "$(field "$s" 3)" = yes ] && cmd="sudo -n $cmd"
	log="$LOGS/$(printf '%02d' "$i")-$s.log"
	t0=$(date +%s)
	{
		echo "# panel $VERSION, $title"
		echo "# $(date)"
		echo "# $(eval "printf '%s' \"$cmd\"")"
		echo
	} >"$log"
	say "${B}[$i/$TOTAL]${N} $title"
	sh -c "$cmd" >>"$log" 2>&1 </dev/null &
	PID=$!
	beat=0
	while kill -0 "$PID" 2>/dev/null; do
		el=$(($(date +%s) - t0))
		if [ "$TTY" = 1 ]; then
			w=$(($(cols) - 12))
			last=$(tail -c 2000 "$log" 2>/dev/null | tr '\r' '\n' | grep -v '^[[:space:]]*$' | tail -n 1 | sed "s/$ESC\[[0-9;]*[A-Za-z]//g; s/$ESC//g" | cut -c1-"$w")
			printf '\r\033[K  %s%6s%s  %s%s%s' "$Y" "$(clock "$el")" "$N" "$D" "$last" "$N"
		elif [ $((el - beat)) -ge 60 ]; then
			beat=$el
			say "  ... $(clock "$el")"
		fi
		sleep 1
	done
	set +e
	wait "$PID"
	rc=$?
	set -e
	PID=""
	el=$(($(date +%s) - t0))
	[ "$TTY" = 1 ] && printf '\r\033[K'
	if [ "$rc" -ne 0 ]; then
		problem "  failed after $(clock "$el") (exit $rc). The end of $log:"
		tail -n 25 "$log" | sed 's/^/    /' >&2
		say ""
		say "Fix it, then go on from this step: ${B}sh scripts/ship.sh --from $s${N}"
		exit 1
	fi
	# What it made, where it is.
	made=""
	case "$s" in
	amd64) made=$AMD ;;
	arm64) made=$ARM ;;
	pi) made=$(ls dist/panel-"$VERSION"-rpi4-*.img.xz 2>/dev/null | head -n 1) ;;
	r5s) made=$(ls dist/panel-"$VERSION"-nanopi-r5s-*.img.xz 2>/dev/null | head -n 1) ;;
	pc) made=$(ls dist/panel-"$VERSION"-*-amd64-live*.iso 2>/dev/null | head -n 1) ;;
	relay) made=$(ls dist/panel-relay-"$VERSION".tar.gz 2>/dev/null | head -n 1) ;;
	esac
	extra=""
	if [ -n "$made" ] && [ -f "$made" ]; then
		extra="  ${D}$made, $(du -h "$made" | cut -f1)${N}"
	elif [ -n "$made" ]; then
		extra="  ${Y}(no $made found)${N}"
	fi
	say "  ${G}done${N} in $(clock "$el")$extra"
	SUMMARY="$SUMMARY
$(printf '  %-46s %8s' "$title" "$(clock "$el")")"
done

say ""
say "${G}${B}panel $VERSION: done${N} in $(clock $(($(date +%s) - START)))$SUMMARY"
if has publish; then
	say "  ${DOWNLOAD_URL:-}  ${D}(logs: $LOGS)${N}"
else
	say "  ${D}logs: $LOGS${N}"
fi
