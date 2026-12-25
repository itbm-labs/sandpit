#!/bin/sh
# aur-package.sh writes the files of the AUR package sandpit-bin of a release:
# PKGBUILD, .SRCINFO and sandpit-bin.install. The package installs the files of
# the .deb package.
#
# Usage:
#   scripts/aur-package.sh -v VERSION -c CHECKSUMS OUTDIR
#
#   -v VERSION    The release version without the "v", for example 1.2.3. The
#                 AUR gets no pre-release.
#   -c CHECKSUMS  The file checksums.txt of the release. The script does not
#                 check its signature.
#
# sandpit-bin.install has the scripts of the .deb package (packaging/scripts), so
# that pacman does the same steps as apt.

set -eu

root=$(cd "$(dirname "$0")/.." && pwd)

die() {
	echo "aur-package: $*" >&2
	exit 1
}

usage() {
	echo "usage: $0 -v VERSION -c CHECKSUMS OUTDIR" >&2
	exit 2
}

# matches tells if the value $1 is one line that matches the extended regular
# expression $2 completely.
matches() {
	case "$1" in
	*"
"*) return 1 ;;
	esac
	printf '%s\n' "$1" | grep -Eqx "$2"
}

version="" checksums=""
while getopts "v:c:h" opt; do
	case "$opt" in
	v) version=$OPTARG ;;
	c) checksums=$OPTARG ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -eq 1 ] || usage
out=$1
matches "$version" '[0-9]+\.[0-9]+\.[0-9]+' || die "the version must be MAJOR.MINOR.PATCH, for example 1.2.3"
[ -f "$checksums" ] || die "give the checksums.txt of the release with -c"

# sum prints the SHA-256 of the file $1 in checksums.txt.
sum() {
	s=$(awk -v f="$1" '$2 == f || $2 == "*" f { print $1 }' "$checksums")
	matches "$s" '[0-9a-f]{64}' || die "$checksums has no valid SHA-256 for $1, or has it more than one time"
	printf '%s\n' "$s"
}
amd64=$(sum "sandpit_${version}_amd64.deb")
arm64=$(sum "sandpit_${version}_arm64.deb")

mkdir -p "$out"
sed -e "s/{{VERSION}}/$version/" -e "s/{{AMD64_SHA256}}/$amd64/" -e "s/{{ARM64_SHA256}}/$arm64/" \
	"$root/packaging/aur/PKGBUILD" >"$out/PKGBUILD"
if grep -n '{{' "$out/PKGBUILD" >&2; then
	die "packaging/aur/PKGBUILD has a name in double braces that the script does not know"
fi

# Each function runs in its own shell, because the scripts use "exit". They get
# the same argument as in an .rpm package.
{
	echo "# The functions have the scripts of packaging/scripts of the Sandpit repository."
	for f in "post_install 1 postinstall" "post_upgrade 2 postinstall" "pre_remove 0 preremove" "post_remove 0 postremove"; do
		# shellcheck disable=SC2086 # three words.
		set -- $f
		printf '\n%s() (\n\tset -- %s\n' "$1" "$2"
		grep -v '^#' "$root/packaging/scripts/$3.sh"
		echo ")"
	done
} >"$out/sandpit-bin.install"

# makepkg --printsrcinfo prints the same text, but only Arch Linux has it.
url=https://github.com/itbm-labs/sandpit
cat >"$out/.SRCINFO" <<EOF
pkgbase = sandpit-bin
	pkgdesc = Sandboxes for coding agents
	pkgver = $version
	pkgrel = 1
	url = $url
	install = sandpit-bin.install
	arch = x86_64
	arch = aarch64
	license = Apache-2.0
	depends = glibc
	depends = libgcc
	depends = shadow
	optdepends = git: clone mode
	optdepends = org.freedesktop.secrets: keep the secrets in a keychain
	provides = sandpit
	conflicts = sandpit
	options = !strip
	options = !debug
	source_x86_64 = $url/releases/download/v$version/sandpit_${version}_amd64.deb
	sha256sums_x86_64 = $amd64
	source_aarch64 = $url/releases/download/v$version/sandpit_${version}_arm64.deb
	sha256sums_aarch64 = $arm64

pkgname = sandpit-bin
EOF
echo "aur-package: wrote $out"
