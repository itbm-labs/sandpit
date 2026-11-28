#!/usr/bin/env bash
# build-libkrun.sh builds libkrun for the host architecture.
#
# Usage:
#   packaging/guest/build-libkrun.sh [-j JOBS] [-w WORKDIR] [-d DOWNLOADS] OUTDIR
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
#   OUTDIR/libkrun.so.1   libkrun, with the soname libkrun.so.1.
#   OUTDIR/libkrun.h      The C header of this libkrun version.
#   OUTDIR/SHA256SUMS     The SHA-256 of each file in OUTDIR.
#
# The build is "make INIT_BLOB=0 BLK=1 NET=1" of libkrun:
#   - INIT_BLOB=0: no built-in init. sandpit-init is PID 1 in the guest.
#   - BLK=1: virtio-blk for the base disk and the read-write disk.
#   - NET=1: virtio-net to the Sandpit gateway. TSI stays off.
#
# cargo gets the crates of Cargo.lock first (--locked), then builds with no
# network. libkrun loads libkrunfw.so.5 at run time, so this build does
# not need the kernel.
#
# Requirements: bash, curl, tar, gzip, make, gcc, cargo (CI uses
# RUST_VERSION of VERSIONS), libclang, and binutils.

set -euo pipefail

PROG=build-libkrun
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
need_tools curl tar gzip sha256sum make gcc cargo readelf nm

ARCH=$(host_arch)
TOP="libkrun-$LIBKRUN_VERSION"
ARCHIVE="$DOWNLOADS/$TOP.tar.gz"
fetch_github "$LIBKRUN_REPO" "$LIBKRUN_TAG" "$LIBKRUN_COMMIT" "$LIBKRUN_SHA256" "$TOP" "$ARCHIVE"

BUILD="$WORKDIR/libkrun-$ARCH"
log "extract $TOP into $BUILD"
SRC=$(extract_tar "$ARCHIVE" "$BUILD" "$TOP")

got=$(sed -n 's/^FULL_VERSION *= *//p' "$SRC/Makefile" | head -n 1)
[ "$got" = "$LIBKRUN_VERSION" ] || die "the libkrun Makefile has version $got, not $LIBKRUN_VERSION"

log "$(cargo --version) (CI uses Rust $RUST_VERSION)"
CARGO_HOME=${CARGO_HOME:-$HOME/.cargo}
export CARGO_HOME

log "get the crates of Cargo.lock"
(cd "$SRC" && cargo fetch --locked) >"$BUILD/fetch.log" 2>&1 ||
	{ tail -n 30 "$BUILD/fetch.log" >&2; die "cargo fetch failed; is Cargo.lock up to date?"; }

# The path prefixes keep the build folders of this host out of the library.
# CARGO_BUILD_RUSTFLAGS does not replace the target flags of the libkrun
# .cargo/config.toml.
log "build libkrun with $JOBS jobs (log: $BUILD/build.log)"
CARGO_NET_OFFLINE=true \
	CARGO_BUILD_JOBS="$JOBS" \
	CARGO_BUILD_RUSTFLAGS="--remap-path-prefix=$SRC=/usr/src/$TOP --remap-path-prefix=$CARGO_HOME=/usr/src/cargo" \
	make -C "$SRC" INIT_BLOB=0 BLK=1 NET=1 >"$BUILD/build.log" 2>&1 ||
	{ tail -n 40 "$BUILD/build.log" >&2; die "the libkrun build failed"; }

LIB="$SRC/target/release/libkrun.so.$LIBKRUN_VERSION"
[ -f "$LIB" ] || die "the build made no $LIB"

soname=$(readelf -d "$LIB" | sed -n 's/.*(SONAME).*\[\(.*\)\]/\1/p')
[ "$soname" = "libkrun.so.1" ] || die "libkrun has the soname '$soname', not libkrun.so.1"

# The library must need only the C library and the GCC runtime. Another
# library here means that a feature that Sandpit does not use is on.
for needed in $(readelf -d "$LIB" | sed -n 's/.*(NEEDED).*\[\(.*\)\]/\1/p'); do
	case "$needed" in
	libc.so.6 | libgcc_s.so.1 | libm.so.6 | libdl.so.2 | libpthread.so.0 | librt.so.1 | ld-linux-*.so.*) ;;
	*) die "libkrun needs $needed; Sandpit permits only the C library and libgcc_s" ;;
	esac
done

# The functions that the Sandpit shim calls must be in the library.
for sym in krun_create_ctx krun_set_vm_config krun_disable_implicit_vsock \
	krun_add_vsock krun_add_vsock_port2 krun_add_disk3 krun_add_net_unixgram \
	krun_add_virtiofs3 krun_add_virtiofs4 krun_disable_implicit_init \
	krun_fs_add_overlay_file krun_disable_implicit_console \
	krun_add_virtio_console_default krun_set_balloon_free_page_reporting_mode \
	krun_start_enter; do
	nm -D --defined-only "$LIB" | awk '{print $3}' | grep -qx "$sym" ||
		die "libkrun $LIBKRUN_VERSION has no function $sym"
done

install -m 0644 "$LIB" "$OUTDIR/libkrun.so.1"
install -m 0644 "$SRC/include/libkrun.h" "$OUTDIR/libkrun.h"
write_sums "$OUTDIR"
log "wrote $OUTDIR/libkrun.so.1 and $OUTDIR/libkrun.h"
