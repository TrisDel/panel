#!/bin/sh
# Build U-Boot for the NanoPi R5S, from pinned sources (1.122.0).
#
# (design/appliances.md, decision 132, decided with the operator: built by
# us, as inindev/uboot-rockchip builds it, with every source pinned.)
# Mainline U-Boot, Arm's own Trusted Firmware for the BL31 -- both open --
# and one closed piece: Rockchip's DDR set-up blob from rkbin, which brings
# the memory up before anything else can run. Each source is fetched at a
# tag or commit and checked against the commit it must be (a tag can be
# moved; a commit cannot), and the blob against its sha256.
#
# The same three versions inindev/uboot-rockchip builds the R5S's with
# (U-Boot v2026.07, TF-A lts-v2.14.1, rkbin as of June 2026), so what is
# built here is a combination known to start the board.
#
# # USAGE
#
#   sh scripts/r5s-uboot.sh              -> dist/u-boot-nanopi-r5s-v2026.07.bin
#                                           and its .sha256
#
# On Debian, amd64 (cross-compiling) or arm64 (natively); not as root
# necessarily. scripts/r5s-image.sh runs it when it is given no U-Boot.
# The sources are kept in $CACHE (default /var/tmp/panel-uboot) so a
# second build fetches nothing. SOURCE_DATE_EPOCH is the U-Boot commit's
# time, so two builds of the same sources give the same file.
#
# # WHAT HAS BEEN RUN, AND WHERE
#
# Written in the development container, which has no aarch64 compiler and
# cannot fetch one; the pins were checked there against the sources
# themselves (the commits, the defconfig, the blob's name and sha256). The
# build itself runs first on the operator's machine.
set -eu

OUT=${OUT:-dist}
CACHE=${CACHE:-/var/tmp/panel-uboot}

UBOOT_URL=https://github.com/u-boot/u-boot.git
UBOOT_TAG=v2026.07
UBOOT_COMMIT=ece349ade2973e220f524ce59e59711cc919263f
UBOOT_DEFCONFIG=nanopi-r5s-rk3568_defconfig

TFA_URL=https://github.com/ARM-software/arm-trusted-firmware.git
TFA_TAG=lts-v2.14.1
TFA_COMMIT=e82c7ced9e76aea35b176e608d67dfe5ebe1c569
TFA_PLAT=rk3568

RKBIN_URL=https://github.com/rockchip-linux/rkbin.git
RKBIN_COMMIT=3e288fe814e059dd06833495f845cab04ac20a5c
DDR_BLOB=bin/rk35/rk3568_ddr_1560MHz_v1.26.bin
DDR_SHA256=acb4e054298f0f0c8471dd3d45de07a1c77b67e687ec6e77ede365a087f1d95a

NAME=u-boot-nanopi-r5s-$UBOOT_TAG.bin

# The compiler: native on arm64, aarch64-linux-gnu- elsewhere.
HOSTARCH=$(dpkg --print-architecture 2>/dev/null || uname -m)
case "$HOSTARCH" in
arm64 | aarch64) CROSS=${CROSS_COMPILE:-} ;;
*) CROSS=${CROSS_COMPILE:-aarch64-linux-gnu-} ;;
esac

# EVERYTHING MISSING AT ONCE, and the command that installs it.
missing=""
need_cmd() { command -v "$1" >/dev/null 2>&1 || missing="$missing $2"; }
need_file() { [ -e "$1" ] || missing="$missing $2"; }
need_cmd git git
need_cmd make make
need_cmd gcc gcc
need_cmd "${CROSS}gcc" gcc-aarch64-linux-gnu
need_cmd bc bc
need_cmd bison bison
need_cmd flex flex
need_cmd swig swig
need_cmd python3 python3
need_cmd sha256sum coreutils
python3 -c 'import elftools' 2>/dev/null || missing="$missing python3-pyelftools"
python3 -c 'import setuptools' 2>/dev/null || missing="$missing python3-setuptools"
need_file /usr/include/openssl/ssl.h libssl-dev
need_file /usr/include/gnutls/gnutls.h libgnutls28-dev
need_file /usr/include/uuid/uuid.h uuid-dev
[ -n "$(find /usr/include -maxdepth 2 -name Python.h 2>/dev/null | head -1)" ] || missing="$missing python3-dev"
if [ -n "$missing" ]; then
	echo "missing:$missing" >&2
	echo "    apt install$missing" >&2
	exit 1
fi

mkdir -p "$CACHE" "$OUT"

# at DIR COMMIT: DIR is a git checkout at COMMIT, nothing missing or changed. Quietly false for a
# directory that is not one -- an earlier run interrupted half-way leaves a
# .git with nothing in it, and git says "not a git repository" (1.208.2).
at() {
	[ "$(git -C "$1" rev-parse HEAD 2>/dev/null)" = "$2" ] || return 1
	# ...and whole (1.209.0): the operator's TF-A was at the commit with
	# bl31/bl31_context_mgmt.c missing, and "No rule to make target" it.
	# Build output is ignored: TF-A's build/ is git-ignored.
	[ -z "$(git -C "$1" status --porcelain --untracked-files=no 2>/dev/null)" ]
}

# fetch DIR URL TAG COMMIT: the tag, shallow, and it must be that commit.
# A checkout that is not at it -- broken, or something else -- is fetched
# again from nothing, once; still not at the commit, nothing is built.
fetch() {
	dir=$1 url=$2 tag=$3 commit=$4
	at "$dir" "$commit" && return 0
	[ -e "$dir" ] && echo "    $dir is not at $commit: fetching it again"
	rm -rf "$dir"
	git clone -q --depth 1 --branch "$tag" "$url" "$dir"
	if ! at "$dir" "$commit"; then
		echo "$url $tag is $(git -C "$dir" rev-parse HEAD 2>/dev/null || echo nothing) here, not $commit: not building from it" >&2
		exit 1
	fi
}

# fetch_rkbin: rkbin by commit, and only the directory the blob is in: it
# is large. The same: again from nothing when it is not at the commit.
fetch_rkbin() {
	dir=$CACHE/rkbin
	at "$dir" "$RKBIN_COMMIT" && return 0
	[ -e "$dir" ] && echo "    $dir is not at $RKBIN_COMMIT: fetching it again"
	rm -rf "$dir"
	git init -q "$dir"
	git -C "$dir" remote add origin "$RKBIN_URL"
	git -C "$dir" fetch -q --depth 1 --filter=blob:none origin "$RKBIN_COMMIT"
	git -C "$dir" sparse-checkout set "${DDR_BLOB%/*}"
	git -C "$dir" checkout -q FETCH_HEAD
	if ! at "$dir" "$RKBIN_COMMIT"; then
		echo "rkbin could not be fetched at $RKBIN_COMMIT from $RKBIN_URL" >&2
		exit 1
	fi
}

echo "==> sources (pinned)"
fetch "$CACHE/u-boot" "$UBOOT_URL" "$UBOOT_TAG" "$UBOOT_COMMIT"
fetch "$CACHE/tf-a" "$TFA_URL" "$TFA_TAG" "$TFA_COMMIT"
fetch_rkbin
TPL="$CACHE/rkbin/$DDR_BLOB"
if [ "$(sha256sum "$TPL" | cut -c1-64)" != "$DDR_SHA256" ]; then
	echo "$DDR_BLOB is not the blob that was pinned (sha256 $DDR_SHA256)" >&2
	exit 1
fi
echo "    U-Boot $UBOOT_TAG ($UBOOT_COMMIT)"
echo "    TF-A $TFA_TAG ($TFA_COMMIT)"
echo "    rkbin $RKBIN_COMMIT: $DDR_BLOB"

SOURCE_DATE_EPOCH=$(git -C "$CACHE/u-boot" log -1 --format=%ct)
export SOURCE_DATE_EPOCH
JOBS=$(nproc 2>/dev/null || echo 2)

echo "==> TF-A's BL31 for $TFA_PLAT"
# From clean, as U-Boot is (1.208.2): a build/ left by another TF-A
# version holds dependency files naming sources this one doesn't have
# ("No rule to make target 'bl31/bl31_context_mgmt.c'").
rm -rf "$CACHE/tf-a/build"
make -s -C "$CACHE/tf-a" CROSS_COMPILE="$CROSS" PLAT="$TFA_PLAT" -j"$JOBS" bl31
BL31="$CACHE/tf-a/build/$TFA_PLAT/release/bl31/bl31.elf"
[ -f "$BL31" ] || { echo "TF-A built no $BL31" >&2; exit 1; }

echo "==> U-Boot ($UBOOT_DEFCONFIG)"
make -s -C "$CACHE/u-boot" CROSS_COMPILE="$CROSS" distclean
make -s -C "$CACHE/u-boot" CROSS_COMPILE="$CROSS" "$UBOOT_DEFCONFIG"
make -s -C "$CACHE/u-boot" CROSS_COMPILE="$CROSS" BL31="$BL31" ROCKCHIP_TPL="$TPL" -j"$JOBS"
BIN="$CACHE/u-boot/u-boot-rockchip.bin"
[ -f "$BIN" ] || { echo "U-Boot built no u-boot-rockchip.bin" >&2; exit 1; }

# It goes at 32 KiB, before the root partition at 16 MiB.
size=$(wc -c < "$BIN" | tr -d ' ')
if [ "$size" -lt 65536 ] || [ "$size" -gt $((16 * 1024 * 1024 - 32 * 1024)) ]; then
	echo "u-boot-rockchip.bin is $size bytes, which does not fit between 32 KiB and 16 MiB" >&2
	exit 1
fi

cp "$BIN" "$OUT/$NAME"
(cd "$OUT" && sha256sum "$NAME" > "$NAME.sha256")
cat > "$OUT/$NAME.sources" <<SOURCES
U-Boot $UBOOT_TAG $UBOOT_COMMIT $UBOOT_URL ($UBOOT_DEFCONFIG)
TF-A $TFA_TAG $TFA_COMMIT $TFA_URL (PLAT=$TFA_PLAT, bl31)
rkbin $RKBIN_COMMIT $RKBIN_URL ($DDR_BLOB, sha256 $DDR_SHA256)
SOURCE_DATE_EPOCH=$SOURCE_DATE_EPOCH
SOURCES

echo
echo "    $OUT/$NAME ($size bytes)"
echo "    $(cat "$OUT/$NAME.sha256")"
