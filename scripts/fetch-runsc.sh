#!/bin/sh
# fetch-runsc.sh downloads a pinned gVisor release for the Linux packages and
# for the end-to-end tests.
#
# Usage:
#   scripts/fetch-runsc.sh [-a ARCH]... OUTDIR
#
# ARCH is amd64, arm64 or host. The default is amd64 and arm64. For each
# architecture, the script writes:
#
#   OUTDIR/<arch>/runsc          the runsc binary
#   OUTDIR/<arch>/gvisor-bin/    the helper binaries that runsc needs, but not
#                                the ones that Sandpit never uses (UNUSED)
#   OUTDIR/<arch>/RELEASE        the release name and the archive SHA-512
#
# The script downloads gvisor.tar.zstd (or gvisor.tar.bz2 when zstd is not
# installed) from the official gVisor release bucket. It checks the archive
# against the .sha512 file of the bucket and against the SHA-512 that this
# script pins. A second run with the same release does nothing.
#
# Environment:
#   GVISOR_RELEASE   another release, for example 20261116. With another
#                    release, set GVISOR_SHA512_<FORMAT>_<ARCH>, for example
#                    GVISOR_SHA512_ZSTD_AMD64, or set GVISOR_ALLOW_UNPINNED=1
#                    to trust only the .sha512 file of the bucket.
#   GVISOR_FORMAT    zstd or bz2. The default is zstd when zstd is installed.

set -eu

# With another release, also change TestedRelease in
# internal/backend/gvisor/runscpath: sandpit doctor names it.
PINNED_RELEASE=20261116
# SHA-512 of the release archives of PINNED_RELEASE.
PIN_ZSTD_AMD64=a34261504066142b6c1cc4d1813bb2d092761675416e350edc98c4cc66469b63b6f41acdeed09681b6c717c00e80e437f5f2f9c8d37705b8a9260632867c2b7d
PIN_ZSTD_ARM64=4f95f25e09e856dd868e05a1ea5ee394bbe0ad0843ece141d161ac592385ee61eb654575c3b71fc6eab974eaa51028ed1a736f4821b4d462c3470b1e6616d5f3
PIN_BZ2_AMD64=c87d792d5842efb70c38ee822124cfe0821a547715e7abcf3f2b14997cd02784edaa0b91e238ec5c27a25a1b9e00bf98113398eb62a0778d8d20d4e222f8b0e0
PIN_BZ2_ARM64=a64ce2d5ba6825a0a6459ee6a9ce40164749c2d276a945b885673988c4e545e66b2f4ef3a08e068a26cca676061c8c5e8ba982156feb786f0eab995f5b8b854d

# The helper binaries that Sandpit never uses. They are more than half of the
# folder gvisor-bin (89 MB): the packages and the end-to-end tests do without
# them. checkpointgofer saves a checkpoint of runsc to a remote storage,
# runsc-metric-server is for "runsc metric-server", and runsc-netgofer is for
# the flag --netgofer of runsc.
UNUSED="checkpointgofer runsc-metric-server runsc-netgofer"

BUCKET=https://storage.googleapis.com/gvisor/releases/release

RELEASE="${GVISOR_RELEASE:-$PINNED_RELEASE}"

die() {
	echo "fetch-runsc: $*" >&2
	exit 1
}

usage() {
	echo "usage: $0 [-a amd64|arm64|host]... OUTDIR" >&2
	exit 2
}

host_arch() {
	case "$(uname -m)" in
	x86_64 | amd64) echo amd64 ;;
	aarch64 | arm64) echo arm64 ;;
	*) die "unsupported host architecture $(uname -m)" ;;
	esac
}

ARCHES=""
while getopts "a:h" opt; do
	case "$opt" in
	a)
		case "$OPTARG" in
		host) ARCHES="$ARCHES $(host_arch)" ;;
		amd64 | arm64) ARCHES="$ARCHES $OPTARG" ;;
		*) die "unknown architecture $OPTARG: use amd64, arm64 or host" ;;
		esac
		;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -eq 1 ] || usage
OUTDIR=$1
[ -n "$ARCHES" ] || ARCHES="amd64 arm64"

case "$RELEASE" in
*[!0-9.]* | "") die "GVISOR_RELEASE must be a release name such as 20261116" ;;
esac

FORMAT="${GVISOR_FORMAT:-}"
if [ -z "$FORMAT" ]; then
	if command -v zstd >/dev/null 2>&1; then
		FORMAT=zstd
	else
		FORMAT=bz2
	fi
fi
case "$FORMAT" in
zstd) TAR_DECOMPRESS="--zstd" ;;
bz2) TAR_DECOMPRESS="-j" ;;
*) die "GVISOR_FORMAT must be zstd or bz2" ;;
esac

for tool in curl tar sha512sum; do
	command -v "$tool" >/dev/null 2>&1 || die "$tool is not installed"
done

# pinned_sha512 prints the pinned SHA-512 for a format and an architecture.
pinned_sha512() {
	fmt_upper=$(echo "$1" | tr '[:lower:]' '[:upper:]')
	arch_upper=$(echo "$2" | tr '[:lower:]' '[:upper:]')
	override=$(eval "echo \"\${GVISOR_SHA512_${fmt_upper}_${arch_upper}:-}\"")
	if [ -n "$override" ]; then
		echo "$override"
		return
	fi
	if [ "$RELEASE" = "$PINNED_RELEASE" ]; then
		eval "echo \"\${PIN_${fmt_upper}_${arch_upper}}\""
	fi
}

# has_unused tells if the folder $1 has a binary of UNUSED, from an earlier
# version of this script.
has_unused() {
	for f in $UNUSED; do
		[ ! -e "$1/gvisor-bin/$f" ] || return 0
	done
	return 1
}

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT INT TERM

for arch in $ARCHES; do
	case "$arch" in
	amd64) garch=x86_64 ;;
	arm64) garch=aarch64 ;;
	esac
	archive="gvisor.tar.$FORMAT"
	url="$BUCKET/$RELEASE/$garch/$archive"
	dest="$OUTDIR/$arch"
	want=$(pinned_sha512 "$FORMAT" "$arch")

	if [ -z "$want" ] && [ "${GVISOR_ALLOW_UNPINNED:-}" != "1" ]; then
		die "no pinned SHA-512 for release $RELEASE ($FORMAT, $arch); set GVISOR_SHA512_$(echo "$FORMAT" | tr '[:lower:]' '[:upper:]')_$(echo "$arch" | tr '[:lower:]' '[:upper:]') or GVISOR_ALLOW_UNPINNED=1"
	fi

	if [ -n "$want" ] && [ -x "$dest/runsc" ] && [ -f "$dest/RELEASE" ] &&
		[ "$(cat "$dest/RELEASE")" = "$RELEASE $want" ] && ! has_unused "$dest"; then
		echo "fetch-runsc: $dest has release $RELEASE"
		continue
	fi

	work="$TMP/$arch"
	mkdir -p "$work/extract"
	echo "fetch-runsc: download $url"
	# The archive has 65 MB or more, so show the progress to a person.
	progress=-sS
	if [ -t 2 ]; then
		progress=--progress-bar
	fi
	curl -fL "$progress" --retry 3 --proto '=https' --tlsv1.2 -o "$work/$archive" "$url"
	curl -fsSL --retry 3 --proto '=https' --tlsv1.2 -o "$work/$archive.sha512" "$url.sha512"

	# The .sha512 file has the form "<hex>  gvisor.tar.zstd".
	bucket_sum=$(awk '{print $1; exit}' "$work/$archive.sha512")
	actual=$(sha512sum "$work/$archive" | awk '{print $1}')
	[ "$actual" = "$bucket_sum" ] || die "$archive ($arch): SHA-512 does not agree with $url.sha512"
	if [ -n "$want" ]; then
		[ "$actual" = "$want" ] || die "$archive ($arch): SHA-512 does not agree with the pinned value"
	else
		echo "fetch-runsc: warning: release $RELEASE is not pinned; only the bucket .sha512 file was checked" >&2
		want=$actual
	fi

	# Extract only runsc and its helper folder. GNU tar refuses absolute
	# names and ".." in member names by default.
	tar -x $TAR_DECOMPRESS --no-same-owner --no-same-permissions \
		-f "$work/$archive" -C "$work/extract" runsc gvisor-bin
	[ -f "$work/extract/runsc" ] || die "$archive ($arch) has no runsc binary"
	[ -d "$work/extract/gvisor-bin" ] || die "$archive ($arch) has no gvisor-bin folder"
	for f in $UNUSED; do
		rm -f "$work/extract/gvisor-bin/$f"
	done

	rm -rf "$dest"
	mkdir -p "$dest"
	mv "$work/extract/runsc" "$work/extract/gvisor-bin" "$dest/"
	chmod 0755 "$dest/runsc" "$dest/gvisor-bin"
	find "$dest/gvisor-bin" -type f -exec chmod 0755 {} +
	echo "$RELEASE $want" >"$dest/RELEASE"
	rm -rf "$work"
	echo "fetch-runsc: wrote $dest (release $RELEASE)"
done
