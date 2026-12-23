#!/bin/sh
# winget-manifest.sh writes the winget manifests of a Sandpit release from
# the templates in packaging/windows/winget.
#
# Usage:
#   scripts/winget-manifest.sh -v VERSION -f amd64=MSI -f arm64=MSI \
#     -p amd64=PRODUCTCODE -p arm64=PRODUCTCODE [-d DATE] [-u URL] OUTDIR
#
# Options:
#   -v VERSION       The release version without the "v", for example 1.2.3
#                    or 1.2.3-rc.1.
#   -f ARCH=MSI      The MSI file of the architecture amd64 or arm64. The
#                    script calculates its SHA-256. The download URL is the
#                    base URL and the name of the file.
#   -p ARCH=CODE     The ProductCode of the MSI, for example
#                    {01234567-89AB-CDEF-0123-456789ABCDEF}. Each build of
#                    the MSI gets a new ProductCode.
#   -d DATE          The release date (YYYY-MM-DD). The default is today
#                    (UTC).
#   -u URL           The base URL of the downloads. The default is
#                    https://github.com/itbm-labs/sandpit/releases/download/vVERSION.
#
# The script writes these files to OUTDIR:
#
#   Sandpit.Sandpit.yaml                 the version manifest
#   Sandpit.Sandpit.installer.yaml       the installer manifest
#   Sandpit.Sandpit.locale.en-US.yaml    the default locale manifest
#
# The MSI version is VERSION without the pre-release part, because an MSI
# version has only three numbers. The UpgradeCode comes from
# packaging/windows/sandpit.wxs. To send the manifests to winget, copy them
# to manifests/s/Sandpit/Sandpit/VERSION in a fork of
# microsoft/winget-pkgs, run "winget validate" on the folder, and open a
# pull request.

set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
TEMPLATES="$ROOT/packaging/windows/winget"
WXS="$ROOT/packaging/windows/sandpit.wxs"
NAMES="Sandpit.Sandpit.yaml Sandpit.Sandpit.installer.yaml Sandpit.Sandpit.locale.en-US.yaml"

die() {
	echo "winget-manifest: $*" >&2
	exit 1
}

usage() {
	echo "usage: $0 -v VERSION -f amd64=MSI -f arm64=MSI -p amd64=CODE -p arm64=CODE [-d DATE] [-u URL] OUTDIR" >&2
	exit 2
}

# matches tells if the value $1 is one line that matches the extended
# regular expression $2 completely.
matches() {
	case "$1" in
	*"
"*) return 1 ;;
	esac
	printf '%s\n' "$1" | grep -Eq "^($2)\$"
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{print $1}'
	else
		die "sha256sum or shasum is not installed"
	fi
}

VERSION=""
DATE=""
BASE_URL=""
AMD64_MSI=""
ARM64_MSI=""
AMD64_CODE=""
ARM64_CODE=""
while getopts "v:f:p:d:u:h" opt; do
	case "$opt" in
	v) VERSION=$OPTARG ;;
	f)
		case "$OPTARG" in
		amd64=*) AMD64_MSI=${OPTARG#amd64=} ;;
		arm64=*) ARM64_MSI=${OPTARG#arm64=} ;;
		*) die "-f needs amd64=MSI or arm64=MSI" ;;
		esac
		;;
	p)
		case "$OPTARG" in
		amd64=*) AMD64_CODE=${OPTARG#amd64=} ;;
		arm64=*) ARM64_CODE=${OPTARG#arm64=} ;;
		*) die "-p needs amd64=CODE or arm64=CODE" ;;
		esac
		;;
	d) DATE=$OPTARG ;;
	u) BASE_URL=$OPTARG ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -eq 1 ] || usage
OUTDIR=$1

# The checks below also keep the characters |, & and \ out of each value,
# so that sed can put the values into the templates.
SEMVER='[0-9]+\.[0-9]+\.[0-9]+'
matches "$VERSION" "$SEMVER(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?" ||
	die "the version must be MAJOR.MINOR.PATCH with an optional pre-release part, for example 1.2.3 or 1.2.3-rc.1"

# An MSI version has three numbers: the first two are at most 255, the
# third is at most 65535.
MSI_VERSION=$(printf '%s\n' "$VERSION" | sed -E 's/^([0-9]+\.[0-9]+\.[0-9]+).*/\1/')
old_ifs=$IFS
IFS=.
# shellcheck disable=SC2086 # split the version at the dots
set -- $MSI_VERSION
IFS=$old_ifs
for n in "$1" "$2" "$3"; do
	[ "${#n}" -le 5 ] || die "the version $VERSION has a number that is too large for an MSI version"
done
if [ "$1" -gt 255 ] || [ "$2" -gt 255 ] || [ "$3" -gt 65535 ]; then
	die "the MSI version $MSI_VERSION is not valid: the first two numbers must be at most 255, the third at most 65535"
fi
# Remove the leading zeros of each number.
MSI_VERSION=$(printf '%s\n' "$MSI_VERSION" | sed -E 's/(^|\.)0+([0-9])/\1\2/g')

if [ -z "$DATE" ]; then
	DATE=$(date -u +%Y-%m-%d)
fi
matches "$DATE" '[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])' ||
	die "the date must be YYYY-MM-DD"

if [ -z "$BASE_URL" ]; then
	BASE_URL="https://github.com/itbm-labs/sandpit/releases/download/v$VERSION"
fi
BASE_URL=${BASE_URL%/}
URL_CHARS='[A-Za-z0-9._~/%:+-]'
matches "$BASE_URL" "https://$URL_CHARS+" || die "the base URL must be an https URL with no query"

GUID='\{[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}\}'
for pair in "amd64:$AMD64_CODE" "arm64:$ARM64_CODE"; do
	matches "${pair#*:}" "$GUID" || die "give the ProductCode of the ${pair%%:*} MSI with -p ${pair%%:*}={GUID}"
done
AMD64_CODE=$(printf '%s\n' "$AMD64_CODE" | tr '[:lower:]' '[:upper:]')
ARM64_CODE=$(printf '%s\n' "$ARM64_CODE" | tr '[:lower:]' '[:upper:]')

[ -f "$WXS" ] || die "$WXS does not exist"
UPGRADE_CODE=$(sed -n 's/.*UpgradeCode="\([0-9A-Fa-f-]*\)".*/\1/p' "$WXS" | head -n 1)
UPGRADE_CODE="{$(printf '%s\n' "$UPGRADE_CODE" | tr '[:lower:]' '[:upper:]')}"
matches "$UPGRADE_CODE" "$GUID" || die "$WXS has no valid UpgradeCode"

# msi_url prints the download URL of an MSI file and checks its name.
msi_url() {
	name=$(basename "$1")
	matches "$name" 'sandpit_[0-9A-Za-z.+-]+_windows_(amd64|arm64)\.msi' ||
		die "$1: the name must be sandpit_VERSION_windows_ARCH.msi"
	printf '%s/%s\n' "$BASE_URL" "$name"
}

[ -n "$AMD64_MSI" ] || die "give the amd64 MSI with -f amd64=MSI"
[ -n "$ARM64_MSI" ] || die "give the arm64 MSI with -f arm64=MSI"
[ -f "$AMD64_MSI" ] || die "$AMD64_MSI does not exist"
[ -f "$ARM64_MSI" ] || die "$ARM64_MSI does not exist"
AMD64_URL=$(msi_url "$AMD64_MSI")
ARM64_URL=$(msi_url "$ARM64_MSI")
case "$AMD64_URL" in *_windows_amd64.msi) ;; *) die "$AMD64_MSI is not the amd64 MSI" ;; esac
case "$ARM64_URL" in *_windows_arm64.msi) ;; *) die "$ARM64_MSI is not the arm64 MSI" ;; esac
AMD64_SHA256=$(sha256 "$AMD64_MSI" | tr '[:lower:]' '[:upper:]')
ARM64_SHA256=$(sha256 "$ARM64_MSI" | tr '[:lower:]' '[:upper:]')
matches "$AMD64_SHA256" '[0-9A-F]{64}' || die "cannot calculate the SHA-256 of $AMD64_MSI"
matches "$ARM64_SHA256" '[0-9A-F]{64}' || die "cannot calculate the SHA-256 of $ARM64_MSI"

RELEASE_NOTES_URL="https://github.com/itbm-labs/sandpit/releases/tag/v$VERSION"

mkdir -p "$OUTDIR"
for name in $NAMES; do
	src="$TEMPLATES/$name"
	dst="$OUTDIR/$name"
	[ -f "$src" ] || die "$src does not exist"
	sed -e "s|{{VERSION}}|$VERSION|g" \
		-e "s|{{MSI_VERSION}}|$MSI_VERSION|g" \
		-e "s|{{RELEASE_DATE}}|$DATE|g" \
		-e "s|{{RELEASE_NOTES_URL}}|$RELEASE_NOTES_URL|g" \
		-e "s|{{UPGRADE_CODE}}|$UPGRADE_CODE|g" \
		-e "s|{{AMD64_URL}}|$AMD64_URL|g" \
		-e "s|{{AMD64_SHA256}}|$AMD64_SHA256|g" \
		-e "s|{{AMD64_PRODUCT_CODE}}|$AMD64_CODE|g" \
		-e "s|{{ARM64_URL}}|$ARM64_URL|g" \
		-e "s|{{ARM64_SHA256}}|$ARM64_SHA256|g" \
		-e "s|{{ARM64_PRODUCT_CODE}}|$ARM64_CODE|g" \
		"$src" >"$dst.tmp"
	if grep -n '{{' "$dst.tmp" >&2; then
		rm -f "$dst.tmp"
		die "$src has a name in double braces that the script does not know"
	fi
	mv -f "$dst.tmp" "$dst"
	echo "winget-manifest: wrote $dst"
done
