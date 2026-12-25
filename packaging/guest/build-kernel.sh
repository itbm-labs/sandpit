#!/usr/bin/env bash
# build-kernel.sh builds the Sandpit guest kernel for the host architecture.
#
# Usage:
#   packaging/guest/build-kernel.sh [-j JOBS] [-w WORKDIR] [-d DOWNLOADS] [-k] OUTDIR
#
#   -j JOBS       The number of parallel jobs. The default is the number of
#                 CPUs.
#   -w WORKDIR    The build folder. The default is /tmp/sandpit-guest
#                 (or $TMPDIR/sandpit-guest).
#   -d DOWNLOADS  The folder for the source archives. The default is
#                 WORKDIR/downloads. A second run uses the archives again.
#   -k            Make and check the kernel configuration only. Do not
#                 build the kernel.
#
# The script uses one kernel source tree for two outputs:
#
#   OUTDIR/libkrunfw.so.5    libkrunfw with the kernel in it, for libkrun
#                            on Linux.
#   OUTDIR/Image             arm64 only: the uncompressed kernel for
#                            Virtualization.framework on macOS.
#   OUTDIR/vmlinux           amd64 only: the uncompressed kernel.
#   OUTDIR/bzImage           amd64 only: the same kernel in the bzImage
#                            format, for Virtualization.framework on Intel
#                            Macs.
#   OUTDIR/kernel.config     The final kernel configuration.
#   OUTDIR/check-config.txt  The report of the Moby check-config.sh.
#   OUTDIR/SHA256SUMS        The SHA-256 of each file in OUTDIR.
#
# The steps:
#   1. Download libkrunfw and its kernel source, and check them against
#      packaging/guest/VERSIONS.
#   2. Merge packaging/guest/sandpit.config over the libkrunfw
#      configuration, and check that each option has its value. The
#      options in PINNED must be in sandpit.config. The script checks this
#      before step 1. Before the merge, apply the Sandpit patches in
#      packaging/guest/patches to the kernel source.
#   3. Run contrib/check-config.sh of the Moby project on the result. The
#      script stops when an option that Docker Engine needs is missing.
#   4. Build the kernel and libkrunfw with the libkrunfw Makefile. On
#      amd64, also build the bzImage of the same kernel.
#
# Requirements: bash, curl, tar, gzip, make, gcc, flex, bison, bc, patch,
# libelf-dev, python3 with pyelftools, and binutils.

set -euo pipefail

PROG=build-kernel
# shellcheck source=packaging/guest/common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

usage() {
	echo "usage: $0 [-j JOBS] [-w WORKDIR] [-d DOWNLOADS] [-k] OUTDIR" >&2
	exit 2
}

JOBS=$(default_jobs)
WORKDIR="${TMPDIR:-/tmp}/sandpit-guest"
DOWNLOADS=""
CONFIG_ONLY=0
while getopts "j:w:d:kh" opt; do
	case "$opt" in
	j) JOBS=$OPTARG ;;
	w) WORKDIR=$OPTARG ;;
	d) DOWNLOADS=$OPTARG ;;
	k) CONFIG_ONLY=1 ;;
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

# Other Sandpit code needs these options. sandpit.config must give each
# line for all architectures (with no "#amd64 " or "#arm64 " prefix), and
# step 2 checks each value in the final .config:
#
#   CONFIG_TUN=y                     sandpit-init makes a TAP device for
#                                    the network over vsock (OpenVMM on
#                                    Windows).
#   CONFIG_OVERLAY_FS_REDIRECT_DIR   off: by default, the overlay writes no
#                                    redirect entries in an upper layer.
#   CONFIG_OVERLAY_FS_METACOPY       off: by default, the overlay writes no
#                                    metacopy entries in an upper layer.
#
# Review mode and "sandpit template save" read the upper layer. They need
# entries that hold all of their data. The root overlay of a microVM gives
# no redirect_dir or metacopy mount option, so it uses these defaults.
PINNED=(
	"CONFIG_TUN=y"
	"# CONFIG_OVERLAY_FS_REDIRECT_DIR is not set"
	"# CONFIG_OVERLAY_FS_METACOPY is not set"
)
for line in "${PINNED[@]}"; do
	grep -qxF -- "$line" "$GUEST_DIR/sandpit.config" ||
		die "sandpit.config must have the line \"$line\" for all architectures"
done

need_tools curl tar gzip sha256sum awk sed make gcc flex bison bc patch python3 readelf
# The libkrunfw Makefile runs bin2cbundle.py at the end of the long build.
# Check its Python module now.
if [ "$CONFIG_ONLY" = 0 ] && ! python3 -c 'import elftools' 2>/dev/null; then
	die "python3 cannot import elftools; install python3-pyelftools"
fi

ARCH=$(host_arch)
case "$ARCH" in
amd64) KARCH=x86_64 ;;
arm64) KARCH=aarch64 ;;
esac

# kmake runs make for the kernel and libkrunfw on the host architecture.
# The libkrunfw and kernel Makefiles read ARCH and CROSS_COMPILE from the
# environment: with ARCH=amd64, libkrunfw looks for config-libkrunfw_amd64.
# The libkrunfw Makefile also gives its MAKEFLAGS to the kernel make as
# words. Thus kmake removes these variables from the environment of make.
kmake() {
	env -u ARCH -u CROSS_COMPILE -u MAKEFLAGS -u MFLAGS -u MAKELEVEL make "$@"
}

# The archive names and their top folders, as GitHub makes them.
FW_TOP="libkrunfw-$LIBKRUNFW_VERSION"
# load_versions sets KERNEL_TAG.
# shellcheck disable=SC2153
KERNEL_TOP="linux-${KERNEL_TAG#v}"
FW_ARCHIVE="$DOWNLOADS/$FW_TOP.tar.gz"
KERNEL_ARCHIVE="$DOWNLOADS/$KERNEL_TOP.tar.gz"

# Step 1: the sources.
fetch_github "$LIBKRUNFW_REPO" "$LIBKRUNFW_TAG" "$LIBKRUNFW_COMMIT" "$LIBKRUNFW_SHA256" "$FW_TOP" "$FW_ARCHIVE"
fetch_github "$KERNEL_REPO" "$KERNEL_TAG" "$KERNEL_COMMIT" "$KERNEL_SHA256" "$KERNEL_TOP" "$KERNEL_ARCHIVE"

BUILD="$WORKDIR/kernel-$ARCH"
log "extract $FW_TOP into $BUILD"
FW_SRC=$(extract_tar "$FW_ARCHIVE" "$BUILD" "$FW_TOP")

# makefile_value prints the value of "NAME = value" in the libkrunfw Makefile.
makefile_value() {
	sed -n "s/^$1 *= *//p" "$FW_SRC/Makefile" | head -n 1
}

# The libkrunfw Makefile names its kernel source. It must be the pinned one.
[ "$(makefile_value FULL_VERSION)" = "$LIBKRUNFW_VERSION" ] ||
	die "the libkrunfw Makefile has version $(makefile_value FULL_VERSION), not $LIBKRUNFW_VERSION"
[ "$(makefile_value KERNEL_VERSION)" = "$KERNEL_VERSION" ] ||
	die "libkrunfw $LIBKRUNFW_VERSION uses kernel $(makefile_value KERNEL_VERSION), not $KERNEL_VERSION"
[ "$KERNEL_TAG" = "v$LIBKRUNFW_VERSION-$KERNEL_VERSION" ] ||
	die "KERNEL_TAG must be v$LIBKRUNFW_VERSION-$KERNEL_VERSION for libkrunfw $LIBKRUNFW_VERSION"
[ -f "$FW_SRC/config-libkrunfw_$KARCH" ] || die "libkrunfw has no configuration for $KARCH"

# Put the verified kernel archive where the libkrunfw Makefile looks for it,
# so that the Makefile does not download it again. The Makefile extracts
# it, copies config-libkrunfw_<arch> to .config and runs olddefconfig.
mkdir -p "$FW_SRC/tarballs"
cp "$KERNEL_ARCHIVE" "$FW_SRC/tarballs/$KERNEL_TAG.tar.gz"
log "prepare the kernel source"
(cd "$FW_SRC" && kmake "$KERNEL_TOP") >"$BUILD/prepare.log" 2>&1 ||
	{ tail -n 30 "$BUILD/prepare.log" >&2; die "cannot prepare the kernel source"; }
KSRC="$FW_SRC/$KERNEL_TOP"
# An old archive time stops make from extracting the source again over the
# merged configuration.
touch -d @0 "$FW_SRC/tarballs/$KERNEL_TAG.tar.gz"

# The Sandpit patches of the kernel, in the sequence of their names. A patch
# must apply with no fuzz: after a change of the kernel version, make the
# patch again.
for patch in "$GUEST_DIR"/patches/*.patch; do
	log "apply $(basename "$patch")"
	patch -d "$KSRC" -p1 -F0 --no-backup-if-mismatch <"$patch" >"$BUILD/patch.log" 2>&1 ||
		{ cat "$BUILD/patch.log" >&2; die "cannot apply $patch"; }
done

# Step 2: the Sandpit configuration fragment. Keep the lines for this
# architecture and remove their prefix. Drop the lines of the other
# architecture.
FRAGMENT="$BUILD/sandpit-$ARCH.config"
sed -e "s/^#$ARCH //" -e '/^#\(amd64\|arm64\) /d' "$GUEST_DIR/sandpit.config" >"$FRAGMENT"
log "merge sandpit.config over config-libkrunfw_$KARCH"
(cd "$KSRC" && scripts/kconfig/merge_config.sh -m .config "$FRAGMENT") >"$BUILD/merge.log" 2>&1 ||
	{ tail -n 30 "$BUILD/merge.log" >&2; die "cannot merge sandpit.config"; }
kmake -C "$KSRC" olddefconfig >>"$BUILD/merge.log" 2>&1 ||
	{ tail -n 30 "$BUILD/merge.log" >&2; die "make olddefconfig failed"; }

# check_option LINE CONFIG returns 1 and prints the problem when the
# configuration file CONFIG does not have the value of LINE. LINE is
# "CONFIG_X=value" or "# CONFIG_X is not set". An option that is off can be
# missing from CONFIG: Kconfig does not write an option when its
# dependencies are not met. The function ignores other lines.
check_option() {
	local line=$1 config=$2 sym got
	case "$line" in
	CONFIG_*=*)
		grep -qxF -- "$line" "$config" && return 0
		sym=${line%%=*}
		got=$(grep -E "^(# )?${sym}[= ]" "$config" || echo "(not in .config)")
		echo "$PROG: sandpit.config wants $line, the result is $got" >&2
		return 1
		;;
	"# CONFIG_"*" is not set")
		sym=${line#\# }
		sym=${sym%% *}
		grep -q "^$sym=" "$config" || return 0
		echo "$PROG: sandpit.config wants $sym off, the result is $(grep "^$sym=" "$config")" >&2
		return 1
		;;
	esac
	return 0
}

# Each option of the fragment must have its value in the final .config.
# Kconfig drops an option when its dependencies are not met.
bad=0
while IFS= read -r line; do
	check_option "$line" "$KSRC/.config" || bad=1
done <"$FRAGMENT"
[ "$bad" = 0 ] || die "the kernel configuration does not have all the options of sandpit.config"
# The fragment holds the pinned options, so the loop above checked them
# already. This second check makes sure that a change of the loop cannot
# skip them.
for line in "${PINNED[@]}"; do
	check_option "$line" "$KSRC/.config" || die "the kernel configuration does not have the pinned option \"$line\""
done
log "the pinned options have their values: CONFIG_TUN=y, CONFIG_OVERLAY_FS_REDIRECT_DIR off, CONFIG_OVERLAY_FS_METACOPY off"
cp "$KSRC/.config" "$OUTDIR/kernel.config"
log "wrote $OUTDIR/kernel.config"

# Step 3: the Moby check-config.sh. Its exit code also covers the build
# host (cgroup mounts, AppArmor and key limits), but the guest kernel does
# not run on the build host. Thus this step checks only the kernel options
# in the report. A small uname wrapper gives the script the guest kernel
# version, because some of its checks depend on the version.
CHECK_SCRIPT="$DOWNLOADS/check-config-$MOBY_TAG.sh"
fetch_url "$CHECK_CONFIG_URL" "$CHECK_CONFIG_SHA256" "$CHECK_SCRIPT"
mkdir -p "$BUILD/uname"
cat >"$BUILD/uname/uname" <<EOF
#!/bin/sh
if [ "\$1" = "-r" ]; then echo "$KERNEL_VERSION"; else exec "$(command -v uname)" "\$@"; fi
EOF
chmod 0755 "$BUILD/uname/uname"
set +e
PATH="$BUILD/uname:$PATH" NO_COLOR=1 sh "$CHECK_SCRIPT" "$OUTDIR/kernel.config" >"$OUTDIR/check-config.txt" 2>&1
check_status=$?
set -e
# The "Generally Necessary" section ends at the "Optional Features" line.
missing=$(sed -n '/^Generally Necessary:/,/^Optional Features:/p' "$OUTDIR/check-config.txt" |
	grep -E 'CONFIG_[A-Z0-9_]+: missing' || true)
if [ -n "$missing" ]; then
	echo "$missing" >&2
	die "the kernel configuration does not have all the options that Docker Engine needs (see $OUTDIR/check-config.txt)"
fi
grep -q 'CONFIG_OVERLAY_FS: enabled' "$OUTDIR/check-config.txt" ||
	die "the kernel configuration has no overlay file system for Docker Engine"
log "check-config.sh: all generally necessary options are set (script exit code $check_status; it also checks the build host)"

if [ "$CONFIG_ONLY" = 1 ]; then
	write_sums "$OUTDIR"
	log "configuration only: done"
	exit 0
fi

# Step 4: the kernel and libkrunfw. The libkrunfw Makefile builds the
# kernel, puts the kernel into kernel.c and links libkrunfw.so. That
# Makefile gives its MAKEFLAGS to the kernel make as words. Thus run make
# in the folder, without "-C", because "-C" adds "w" to MAKEFLAGS.
log "build the kernel and libkrunfw with $JOBS jobs (log: $BUILD/build.log)"
(cd "$FW_SRC" && kmake -j"$JOBS") >"$BUILD/build.log" 2>&1 ||
	{ tail -n 40 "$BUILD/build.log" >&2; die "the kernel build failed"; }
cmp -s "$KSRC/.config" "$OUTDIR/kernel.config" ||
	die "the kernel build changed .config; the result does not agree with kernel.config"

FW_LIB="$FW_SRC/libkrunfw.so.$LIBKRUNFW_VERSION"
[ -f "$FW_LIB" ] || die "the build made no $FW_LIB"
soname=$(readelf -d "$FW_LIB" | sed -n 's/.*(SONAME).*\[\(.*\)\]/\1/p')
[ "$soname" = "libkrunfw.so.5" ] || die "libkrunfw has the soname '$soname', not libkrunfw.so.5"
install -m 0644 "$FW_LIB" "$OUTDIR/libkrunfw.so.5"

# Virtualization.framework on an Intel Mac boots only a bzImage. The build
# gives the kernel make the same KBUILD values as the libkrunfw Makefile, so
# that make compresses the vmlinux of libkrunfw and does not link it again.
if [ "$ARCH" = amd64 ]; then
	log "build the bzImage"
	timestamp=$(sed -n 's/^TIMESTAMP *= *"\(.*\)"$/\1/p' "$FW_SRC/Makefile")
	[ -n "$timestamp" ] || die "the libkrunfw Makefile has no TIMESTAMP"
	vmlinux_sum=$(sha256sum <"$KSRC/vmlinux")
	kmake -C "$KSRC" -j"$JOBS" KBUILD_BUILD_TIMESTAMP="$timestamp" KBUILD_BUILD_USER=root \
		KBUILD_BUILD_HOST=libkrunfw bzImage >>"$BUILD/build.log" 2>&1 ||
		{ tail -n 40 "$BUILD/build.log" >&2; die "the build of the bzImage failed"; }
	[ "$(sha256sum <"$KSRC/vmlinux")" = "$vmlinux_sum" ] ||
		die "the build of the bzImage changed vmlinux; the bzImage and libkrunfw have different kernels"
fi

rm -f "$OUTDIR/Image" "$OUTDIR/vmlinux" "$OUTDIR/bzImage"
case "$ARCH" in
arm64) install -m 0644 "$KSRC/arch/arm64/boot/Image" "$OUTDIR/Image" ;;
amd64)
	install -m 0644 "$KSRC/vmlinux" "$OUTDIR/vmlinux"
	install -m 0644 "$KSRC/arch/x86/boot/bzImage" "$OUTDIR/bzImage"
	;;
esac

write_sums "$OUTDIR"
log "wrote these files to $OUTDIR:"
cat "$OUTDIR/SHA256SUMS"
