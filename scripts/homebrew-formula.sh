#!/bin/sh
# homebrew-formula.sh writes the Homebrew formula of a Sandpit release from
# the template packaging/homebrew/sandpit.rb.
#
# Usage:
#   scripts/homebrew-formula.sh -v VERSION -c CHECKSUMS [-u URL] OUTFILE
#
# Options:
#   -v VERSION       The release version without the "v", for example 1.2.3
#                    or 1.2.3-rc.1.
#   -c CHECKSUMS     The file checksums.txt of the release. The script does
#                    not check its signature.
#   -u URL           The base URL of the downloads. The default is
#                    https://github.com/itbm-labs/sandpit/releases/download/vVERSION.
#
# The formula installs the tarballs sandpit_VERSION_OS_ARCH.tar.gz for macOS
# and Linux on arm64 and amd64. checksums.txt must have all four. When ruby
# is installed, the script also checks the syntax of the formula.
#
# Homebrew installs a formula only from a tap. Put the formula into the
# folder Formula of a tap, with the name sandpit.rb. The homebrew job of
# .github/workflows/release.yml does this.

set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
TEMPLATE="$ROOT/packaging/homebrew/sandpit.rb"

die() {
	echo "homebrew-formula: $*" >&2
	exit 1
}

usage() {
	echo "usage: $0 -v VERSION -c CHECKSUMS [-u URL] OUTFILE" >&2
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

VERSION=""
CHECKSUMS=""
BASE_URL=""
while getopts "v:c:u:h" opt; do
	case "$opt" in
	v) VERSION=$OPTARG ;;
	c) CHECKSUMS=$OPTARG ;;
	u) BASE_URL=$OPTARG ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -eq 1 ] || usage
OUTFILE=$1

# The checks below also keep the characters |, &, \, " and # out of each
# value, so that sed can put the values into the Ruby strings of the
# template.
SEMVER='[0-9]+\.[0-9]+\.[0-9]+'
matches "$VERSION" "$SEMVER(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?" ||
	die "the version must be MAJOR.MINOR.PATCH with an optional pre-release part, for example 1.2.3 or 1.2.3-rc.1"
if [ -z "$BASE_URL" ]; then
	BASE_URL="https://github.com/itbm-labs/sandpit/releases/download/v$VERSION"
fi
BASE_URL=${BASE_URL%/}
matches "$BASE_URL" 'https://[A-Za-z0-9._~/%:+-]+' || die "the base URL must be an https URL with no query"
[ -n "$CHECKSUMS" ] || die "give the checksums.txt of the release with -c"
[ -f "$CHECKSUMS" ] || die "$CHECKSUMS does not exist"
[ -f "$TEMPLATE" ] || die "$TEMPLATE does not exist"

# sum prints the SHA-256 of the file $1 in checksums.txt.
sum() {
	s=$(awk -v f="$1" '$2 == f || $2 == "*" f { print $1 }' "$CHECKSUMS")
	[ -n "$s" ] || die "$CHECKSUMS does not have $1; the formula needs the macOS and the Linux tarballs"
	matches "$s" '[0-9a-f]{64}' || die "$CHECKSUMS has no valid SHA-256 for $1, or has it more than one time"
	printf '%s\n' "$s"
}

set -- -e "s|{{VERSION}}|$VERSION|g"
for os in darwin linux; do
	for arch in arm64 amd64; do
		file="sandpit_${VERSION}_${os}_${arch}.tar.gz"
		sha256=$(sum "$file")
		name=$(printf '%s_%s\n' "$os" "$arch" | tr '[:lower:]' '[:upper:]')
		set -- "$@" -e "s|{{${name}_URL}}|$BASE_URL/$file|g" -e "s|{{${name}_SHA256}}|$sha256|g"
	done
done

mkdir -p "$(dirname "$OUTFILE")"
tmp="$OUTFILE.tmp"
trap 'rm -f "$tmp"' EXIT
sed "$@" "$TEMPLATE" >"$tmp"
if grep -n '{{' "$tmp" >&2; then
	die "$TEMPLATE has a name in double braces that the script does not know"
fi
if command -v ruby >/dev/null 2>&1; then
	ruby -c "$tmp" >/dev/null || die "the formula is not valid Ruby"
fi
mv -f "$tmp" "$OUTFILE"
echo "homebrew-formula: wrote $OUTFILE"
