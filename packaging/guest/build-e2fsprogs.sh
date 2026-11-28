#!/usr/bin/env bash
# build-e2fsprogs.sh builds a static mke2fs for the guest tools.
#
# Usage:
#   packaging/guest/build-e2fsprogs.sh [-j JOBS] [-w WORKDIR] [-d DOWNLOADS] OUTDIR
#
#   -j JOBS       The number of parallel jobs. The default is the number of
#                 CPUs.
#   -w WORKDIR    The build folder. The default is /tmp/sandpit-guest
#                 (or $TMPDIR/sandpit-guest).
#   -d DOWNLOADS  The folder for the source archives. The default is
#                 WORKDIR/downloads.
#
# The script writes:
#
#   OUTDIR/mke2fs       mke2fs, statically linked with musl.
#   OUTDIR/SHA256SUMS   The SHA-256 of each file in OUTDIR.
#
# sandpit-init runs this mke2fs in the guest on the first boot, to format
# the read-write disk. The builder VM also uses it for the base disks. The
# binary needs no shared library and no file from the guest image.
#
# Requirements: bash, curl, tar, xz, make, gcc, musl-gcc (Debian and
# Ubuntu package musl-tools), the Linux kernel headers (linux-libc-dev) and
# binutils.

set -euo pipefail

PROG=build-e2fsprogs
# shellcheck source=packaging/guest/common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

usage() {
	echo "usage: $0 [-j JOBS] [-w WORKDIR] [-d DOWNLOADS] OUTDIR" >&2
	exit 2
}

JOBS=$(default_jobs)
WORKDIR="${TMPDIR:-/tmp}/sandpit-guest"
DOWNLOADS=""
while getopts "j:w:d:h" opt; do
	case "$opt" in
	j) JOBS=$OPTARG ;;
	w) WORKDIR=$OPTARG ;;
	d) DOWNLOADS=$OPTARG ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -eq 1 ] || usage
[[ "$JOBS" =~ ^[1-9][0-9]*$ ]] || die "JOBS must be a positive number"

mkdir -p "$1" "$WORKDIR"
OUTDIR=$(cd "$1" && pwd)
WORKDIR=$(cd "$WORKDIR" && pwd)
DOWNLOADS=${DOWNLOADS:-$WORKDIR/downloads}

load_versions
need_tools curl tar xz sha256sum make gcc musl-gcc readelf strip

ARCH=$(host_arch)
TOP="e2fsprogs-$E2FSPROGS_VERSION"
ARCHIVE="$DOWNLOADS/$TOP.tar.xz"
fetch_url "$E2FSPROGS_URL" "$E2FSPROGS_SHA256" "$ARCHIVE"

BUILD="$WORKDIR/e2fsprogs-$ARCH"
log "extract $TOP into $BUILD"
SRC=$(extract_tar "$ARCHIVE" "$BUILD" "$TOP")
OBJ="$BUILD/obj"
rm -rf "$OBJ"
mkdir -p "$OBJ"

# musl-gcc does not search /usr/include, because the glibc headers are
# there. mke2fs needs the Linux kernel headers (package linux-libc-dev),
# so give musl-gcc a folder with only those headers.
KHDR="$BUILD/kernel-headers"
rm -rf "$KHDR"
mkdir -p "$KHDR"
multiarch=$(gcc -print-multiarch 2>/dev/null || true)
for dir in /usr/include/linux /usr/include/asm-generic; do
	[ -d "$dir" ] || die "$dir does not exist; install the Linux kernel headers (linux-libc-dev)"
	ln -s "$dir" "$KHDR/"
done
if [ -n "$multiarch" ] && [ -d "/usr/include/$multiarch/asm" ]; then
	ln -s "/usr/include/$multiarch/asm" "$KHDR/asm"
elif [ -d /usr/include/asm ]; then
	ln -s /usr/include/asm "$KHDR/asm"
else
	die "cannot find the asm folder of the Linux kernel headers"
fi

# Only mke2fs and the libraries that it needs. The private uuid and blkid
# libraries keep the binary free of host libraries. No libarchive (mke2fs
# -d with a tar file), because it loads the library at run time.
log "configure $TOP (log: $BUILD/configure.log)"
(cd "$OBJ" && "$SRC/configure" \
	CC=musl-gcc \
	CFLAGS="-O2 -isystem $KHDR -ffile-prefix-map=$SRC=/usr/src/$TOP -ffile-prefix-map=$OBJ=/usr/src/$TOP" \
	--disable-nls \
	--disable-elf-shlibs \
	--disable-bsd-shlibs \
	--disable-fuse2fs \
	--disable-fsck \
	--disable-e2initrd-helper \
	--disable-uuidd \
	--disable-debugfs \
	--disable-imager \
	--disable-resizer \
	--disable-defrag \
	--disable-tdb \
	--disable-backtrace \
	--enable-libuuid \
	--enable-libblkid \
	--without-libarchive \
	--without-udev-rules-dir \
	--without-crond-dir \
	--without-systemd-unit-dir) >"$BUILD/configure.log" 2>&1 ||
	{ tail -n 30 "$BUILD/configure.log" >&2; die "configure failed"; }

log "build mke2fs with $JOBS jobs (log: $BUILD/build.log)"
(make -C "$OBJ" -j"$JOBS" libs && make -C "$OBJ/misc" -j"$JOBS" mke2fs.static) >"$BUILD/build.log" 2>&1 ||
	{ tail -n 40 "$BUILD/build.log" >&2; die "the mke2fs build failed"; }

BIN="$OBJ/misc/mke2fs.static"
[ -f "$BIN" ] || die "the build made no $BIN"
# A static binary has no dynamic section and no program interpreter.
if readelf -d "$BIN" | grep -q NEEDED || readelf -l "$BIN" | grep -q 'program interpreter'; then
	die "mke2fs is not statically linked"
fi
"$BIN" -V >"$BUILD/version.txt" 2>&1 || true
grep -q "mke2fs $E2FSPROGS_VERSION" "$BUILD/version.txt" ||
	die "mke2fs does not report version $E2FSPROGS_VERSION"

install -m 0755 "$BIN" "$OUTDIR/mke2fs"
strip "$OUTDIR/mke2fs"
write_sums "$OUTDIR"
log "wrote $OUTDIR/mke2fs"
