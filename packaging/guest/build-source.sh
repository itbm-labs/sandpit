#!/usr/bin/env bash
# build-source.sh writes the source archive of the GPL parts of the guest
# artefacts. A release that contains libkrunfw.so.5, the guest kernel or
# mke2fs must also publish this archive. The release workflow
# (.github/workflows/release.yml) runs this script.
#
# Usage:
#   packaging/guest/build-source.sh [-d DOWNLOADS] -c ARCH=FILE... OUTFILE
#
#   -d DOWNLOADS  The folder for the source archives. The default is
#                 /tmp/sandpit-guest/downloads (or
#                 $TMPDIR/sandpit-guest/downloads), the default of the
#                 build scripts. The script uses an archive in this folder
#                 again when it has the pinned SHA-256.
#   -c ARCH=FILE  The final kernel configuration (kernel.config) of the
#                 guest artefacts for ARCH (amd64 or arm64). Give it one
#                 time for each architecture of the release.
#
# OUTFILE is a tar file with no compression, because the source archives
# in it are compressed already. It has one folder, sandpit-guest-src:
#
#   linux-<tag>.tar.gz      The kernel source of libkrunfw: Linux with the
#                           libkrunfw patches (GPL-2.0).
#   libkrunfw-<ver>.tar.gz  libkrunfw: the library code (LGPL-2.1) and the
#                           kernel patches (GPL-2.0).
#   e2fsprogs-<ver>.tar.xz  e2fsprogs, the source of mke2fs (GPL-2.0, with
#                           libraries under LGPL-2.0, BSD-3-Clause and MIT).
#   kernel-<arch>.config    The final kernel configuration of each
#                           architecture.
#   packaging/guest/        VERSIONS, sandpit.config (the Sandpit kernel
#                           configuration fragment), the Sandpit kernel
#                           patches (GPL-2.0) and the build scripts.
#   README                  How to build the files again.
#   SHA256SUMS              The SHA-256 of each file.
#
# The same inputs give the same tar file. The file times in the tar file
# are SOURCE_DATE_EPOCH, or 0 when it is not set.
#
# Requirements: bash, curl, GNU tar, gzip and sha256sum. Git also, when a
# proxy blocks the archive downloads from github.com (see fetch_github in
# common.sh).

set -euo pipefail

PROG=build-source
# shellcheck source=packaging/guest/common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

usage() {
	echo "usage: $0 [-d DOWNLOADS] -c ARCH=FILE... OUTFILE" >&2
	exit 2
}

DOWNLOADS="${TMPDIR:-/tmp}/sandpit-guest/downloads"
CONFIGS=()
while getopts "d:c:h" opt; do
	case "$opt" in
	d) DOWNLOADS=$OPTARG ;;
	c) CONFIGS+=("$OPTARG") ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -eq 1 ] || usage
[ "${#CONFIGS[@]}" -gt 0 ] || die "give the kernel configuration of each architecture with -c ARCH=FILE"
OUTFILE=$1

load_versions
need_tools curl tar gzip sha256sum find sort

EPOCH=${SOURCE_DATE_EPOCH:-0}
[[ "$EPOCH" =~ ^[0-9]+$ ]] || die "SOURCE_DATE_EPOCH must be a number of seconds"

# Check the kernel configurations before the long downloads.
seen=" "
for spec in "${CONFIGS[@]}"; do
	[[ "$spec" == *=* ]] || die "-c needs ARCH=FILE, not $spec"
	arch=${spec%%=*}
	file=${spec#*=}
	case "$arch" in
	amd64 | arm64) ;;
	*) die "-c $spec: the architecture must be amd64 or arm64" ;;
	esac
	[[ "$seen" != *" $arch "* ]] || die "-c gives the configuration of $arch two times"
	seen="$seen$arch "
	[ -s "$file" ] || die "$file does not exist or is empty"
	grep -q '^CONFIG_' "$file" || die "$file is not a kernel configuration"
done

mkdir -p "$DOWNLOADS" "$(dirname "$OUTFILE")"
DOWNLOADS=$(cd "$DOWNLOADS" && pwd)

# The archive names and their top folders, as the build scripts use them.
# A build script that gets this folder with -d uses these archives again.
FW_TOP="libkrunfw-$LIBKRUNFW_VERSION"
# load_versions sets KERNEL_TAG.
# shellcheck disable=SC2153
KERNEL_TOP="linux-${KERNEL_TAG#v}"
E2FS_TOP="e2fsprogs-$E2FSPROGS_VERSION"
ARCHIVES=("$FW_TOP.tar.gz" "$KERNEL_TOP.tar.gz" "$E2FS_TOP.tar.xz")

fetch_github "$LIBKRUNFW_REPO" "$LIBKRUNFW_TAG" "$LIBKRUNFW_COMMIT" "$LIBKRUNFW_SHA256" "$FW_TOP" "$DOWNLOADS/$FW_TOP.tar.gz"
fetch_github "$KERNEL_REPO" "$KERNEL_TAG" "$KERNEL_COMMIT" "$KERNEL_SHA256" "$KERNEL_TOP" "$DOWNLOADS/$KERNEL_TOP.tar.gz"
fetch_url "$E2FSPROGS_URL" "$E2FSPROGS_SHA256" "$DOWNLOADS/$E2FS_TOP.tar.xz"

STAGE=$(mktemp -d "${TMPDIR:-/tmp}/sandpit-guest-src.XXXXXX")
trap 'rm -rf "$STAGE"' EXIT
TOP="$STAGE/sandpit-guest-src"
mkdir -p "$TOP/packaging/guest"

# A hard link saves a copy of the large kernel archive. The download
# folder can be on another file system, so a copy is the fallback.
for name in "${ARCHIVES[@]}"; do
	ln "$DOWNLOADS/$name" "$TOP/$name" 2>/dev/null || cp "$DOWNLOADS/$name" "$TOP/$name"
done

# The final kernel configuration of each architecture.
for spec in "${CONFIGS[@]}"; do
	cp "${spec#*=}" "$TOP/kernel-${spec%%=*}.config"
done

# The scripts and the configuration fragment that built the artefacts.
cp "$GUEST_DIR/VERSIONS" "$GUEST_DIR/sandpit.config" "$GUEST_DIR/README.md" \
	"$GUEST_DIR/common.sh" "$GUEST_DIR"/build-*.sh "$TOP/packaging/guest/"
mkdir "$TOP/packaging/guest/patches"
cp "$GUEST_DIR"/patches/*.patch "$TOP/packaging/guest/patches/"

cat >"$TOP/README" <<EOF
Source code of the Sandpit guest artefacts
==========================================

This archive has the source code of the GPL and LGPL parts of a Sandpit
release:

- libkrunfw.so.5 and the guest kernel (Image, vmlinux and bzImage). They
  come from $KERNEL_TOP.tar.gz (Linux $KERNEL_VERSION with the
  libkrunfw patches, GPL-2.0), packaging/guest/patches (the Sandpit
  patches, GPL-2.0) and $FW_TOP.tar.gz (the library code,
  LGPL-2.1).
- The static mke2fs of the guest tools. It comes from
  $E2FS_TOP.tar.xz (GPL-2.0, with libraries under LGPL-2.0,
  BSD-3-Clause and MIT).

kernel-<arch>.config is the final kernel configuration of each
architecture. The folder packaging/guest has the build scripts, the
pinned versions (VERSIONS), the Sandpit kernel configuration fragment
(sandpit.config) and the Sandpit kernel patches (patches).

To build the files again on Linux, for the architecture of the host:

1. Install the build tools. packaging/guest/README.md lists them.
2. Build the kernel and libkrunfw. Give this folder as the download
   folder:

     packaging/guest/build-kernel.sh -d "\$PWD" out

3. Build mke2fs:

     packaging/guest/build-e2fsprogs.sh -d "\$PWD" out

The scripts use the archives in this folder, because the archives have
the pinned SHA-256 values. SHA256SUMS has the SHA-256 of each file.
EOF

# SHA256SUMS has each file, with paths relative to the top folder.
(
	cd "$TOP"
	find . -type f ! -name SHA256SUMS -printf '%P\n' | LC_ALL=C sort >"$STAGE/files"
	xargs -d '\n' sha256sum -- <"$STAGE/files" >SHA256SUMS
)

# Fixed names, owners, modes and times give the same tar file each time.
rm -f "$OUTFILE.part"
TZ=UTC LC_ALL=C tar --sort=name --format=gnu --owner=0 --group=0 --numeric-owner \
	--mode='u+rwX,go+rX,go-w' --mtime="@$EPOCH" \
	-C "$STAGE" -cf "$OUTFILE.part" sandpit-guest-src ||
	{ rm -f "$OUTFILE.part"; die "cannot write $OUTFILE"; }
mv -f "$OUTFILE.part" "$OUTFILE"
log "wrote $OUTFILE"
