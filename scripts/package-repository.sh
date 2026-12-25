#!/bin/sh
# package-repository.sh makes the apt and the dnf repository of a release.
# GitHub releases serve both, so the project needs no server for them.
#
# Usage:
#   scripts/package-repository.sh key FOLDER
#       For release.yml: put the private OpenPGP key of the packages, from the
#       environment variable SANDPIT_PACKAGE_KEY, into FOLDER, and check that
#       it belongs to the public key packaging/release/packages.asc. It prints
#       the variables SANDPIT_PACKAGE_KEY_FILE and SANDPIT_PACKAGE_GNUPGHOME for
#       GITHUB_ENV. With no private key and no public key, it prints nothing,
#       and the release has no repositories.
#   scripts/package-repository.sh sign FILE.rpm...
#       Sign the .rpm packages that another tool than GoReleaser made.
#   scripts/package-repository.sh apt OUTDIR FILE.deb...
#       Write the apt repository of the packages into OUTDIR.
#   scripts/package-repository.sh dnf -v VERSION [-u URL] OUTDIR FILE.rpm...
#       Write the metadata of the dnf repository into OUTDIR. URL is the
#       address of the releases, for a test with another server.
#
# Without SANDPIT_PACKAGE_GNUPGHOME, "sign", "apt" and "dnf" write nothing.
#
# The apt repository is a flat repository in the files of the release:
#
#   Packages              the list of the packages
#   InRelease             the signed SHA-256 of Packages
#   sandpit.sources       the file for /etc/apt/sources.list.d, with the key
#   sandpit.repo          the file for /etc/yum.repos.d
#   sandpit-packages.asc  the public key
#
# apt reads it at releases/latest/download, so it always gets the files of the
# newest release. A pre-release is never the newest one for GitHub.
#
# dnf asks for the path repodata/repomd.xml, and a file of a release cannot have
# a "/" in its name. But a tag can have one. So the metadata is in the release
# with the tag dnf/repodata, and the address of the repository is
# releases/download/dnf. The metadata has the full address of each package,
# which is a file of the release vVERSION. The job dnf-repository of
# release.yml uploads it.
#
# docs/dev/releasing.md tells how to make the key. The script needs gpg, and
# rpmsign, dpkg-deb or createrepo_c.

set -eu

RELEASES=https://github.com/itbm-labs/sandpit/releases
root=$(cd "$(dirname "$0")/.." && pwd)
# A test can use its own public key.
PUBLIC_KEY=${SANDPIT_PACKAGE_PUBLIC_KEY:-$root/packaging/release/packages.asc}

die() {
	echo "package-repository: $*" >&2
	exit 1
}

usage() {
	echo "usage: $0 key FOLDER | sign FILE.rpm... | apt OUTDIR FILE.deb... | dnf -v VERSION [-u URL] OUTDIR FILE.rpm..." >&2
	exit 2
}

# fingerprint prints the fingerprint of the first key in the output of
# "gpg --with-colons".
fingerprint() {
	awk -F: '$1 == "fpr" { print $10; exit }'
}

prepare_key() {
	if [ -z "${SANDPIT_PACKAGE_KEY:-}" ]; then
		[ ! -s "$PUBLIC_KEY" ] || die "$PUBLIC_KEY exists, but the secret SANDPIT_PACKAGE_KEY is not set." \
			"Computers that use the package repositories would get no updates."
		echo "::notice::The secret SANDPIT_PACKAGE_KEY is not set: the .rpm packages have no signature, and the release has no apt and no dnf repository." >&2
		return
	fi
	[ -s "$PUBLIC_KEY" ] || die "the secret SANDPIT_PACKAGE_KEY is set, but $PUBLIC_KEY does not exist." \
		"Add the public key to the repository. See docs/dev/releasing.md."
	rm -rf "$1"
	(umask 077 && mkdir -p "$1/gnupg" && printf '%s\n' "$SANDPIT_PACKAGE_KEY" >"$1/private.asc")
	dir=$(cd "$1" && pwd)
	GNUPGHOME=$dir/gnupg
	export GNUPGHOME
	gpg --batch --quiet --import "$dir/private.asc" </dev/null || die "the secret SANDPIT_PACKAGE_KEY is not an OpenPGP private key"
	secret=$(gpg --batch --with-colons --list-secret-keys)
	[ "$(printf '%s\n' "$secret" | grep -c '^sec:')" = 1 ] || die "the secret SANDPIT_PACKAGE_KEY must have one private key"
	got=$(printf '%s\n' "$secret" | fingerprint)
	want=$(gpg --batch --with-colons --show-keys "$PUBLIC_KEY" | fingerprint)
	[ "$got" = "$want" ] || die "the key of the secret SANDPIT_PACKAGE_KEY has the fingerprint $got, but $PUBLIC_KEY has $want." \
		"Users could not install the packages."
	# The public key in the repository tells how long the key is good. The secret
	# can have an earlier date.
	gpg --batch --quiet --import "$PUBLIC_KEY" </dev/null
	expires=$(gpg --batch --with-colons --show-keys "$PUBLIC_KEY" | awk -F: '$1 == "pub" { print $7; exit }')
	now=$(date +%s)
	if [ -n "$expires" ] && [ "$expires" -le "$now" ]; then
		die "the key in $PUBLIC_KEY is expired. Extend it. See docs/dev/releasing.md."
	elif [ -n "$expires" ] && [ "$expires" -le "$((now + 120 * 86400))" ]; then
		echo "::warning::The key in $PUBLIC_KEY expires in less than 120 days. Extend it before the next release. See docs/dev/releasing.md." >&2
	fi
	# A key with a passphrase stops here, and not at a question.
	echo test | gpg --batch --quiet --pinentry-mode error --clearsign >/dev/null ||
		die "the key of the secret SANDPIT_PACKAGE_KEY cannot sign. It must have no passphrase."
	echo "SANDPIT_PACKAGE_KEY_FILE=$dir/private.asc"
	echo "SANDPIT_PACKAGE_GNUPGHOME=$GNUPGHOME"
}

# have_key tells if the key of the packages exists, and selects it for gpg.
have_key() {
	[ -n "${SANDPIT_PACKAGE_GNUPGHOME:-}" ] || {
		echo "package-repository: no key of the packages, so there is no $1"
		return 1
	}
	GNUPGHOME=$SANDPIT_PACKAGE_GNUPGHOME
	export GNUPGHOME
}

# public_key prints the public key of the packages in the text form.
public_key() {
	gpg --batch --armor --export-options export-minimal --export
}

sign_rpms() {
	have_key "signature of the packages" || return 0
	name=$(gpg --batch --with-colons --list-secret-keys | fingerprint)
	rpmsign --define "_gpg_name $name" --define "_gpg_digest_algo sha256" --addsign "$@"
}

apt_repository() {
	out=$1
	shift
	[ "$#" -gt 0 ] || usage
	have_key "apt repository" || return 0
	rm -rf "$out"
	mkdir -p "$out"
	for deb in "$@"; do
		[ -f "$deb" ] || die "$deb does not exist"
		dpkg-deb -f "$deb"
		echo "Filename: ${deb##*/}"
		echo "Size: $(($(wc -c <"$deb")))"
		echo "SHA256: $(sha256sum "$deb" | cut -d ' ' -f 1)"
		echo
	done >"$out/Packages"
	arches=$(sed -n 's/^Architecture: //p' "$out/Packages" | sort -u | tr '\n' ' ')
	arches=${arches% }
	# These values never change: apt asks the user when one of them does.
	{
		echo "Origin: Sandpit"
		echo "Label: Sandpit"
		echo "Suite: stable"
		echo "Codename: stable"
		echo "Architectures: $arches"
		echo "Date: $(LC_ALL=C date -u '+%a, %d %b %Y %H:%M:%S UTC')"
		echo "Description: The packages of Sandpit"
		echo "SHA256:"
		echo " $(sha256sum "$out/Packages" | cut -d ' ' -f 1) $(($(wc -c <"$out/Packages"))) Packages"
	} | gpg --batch --quiet --digest-algo SHA512 --clearsign --output "$out/InRelease"
	public_key >"$out/sandpit-packages.asc"
	{
		echo "# The apt repository of Sandpit. Put this file into /etc/apt/sources.list.d."
		echo "Types: deb"
		echo "URIs: $RELEASES/latest/download"
		echo "Suites: /"
		echo "Architectures: $arches"
		echo "Signed-By:"
		# An empty line would end the entry.
		sed -e 's/^$/./' -e 's/^/ /' "$out/sandpit-packages.asc"
	} >"$out/sandpit.sources"
	cat >"$out/sandpit.repo" <<REPO
# The dnf repository of Sandpit. Put this file into /etc/yum.repos.d.
[sandpit]
name=Sandpit
baseurl=$RELEASES/download/dnf
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=$RELEASES/latest/download/sandpit-packages.asc
REPO
	echo "package-repository: wrote the apt repository to $out"
}

dnf_repository() {
	version="" url=$RELEASES
	while getopts "v:u:" opt; do
		case "$opt" in
		v) version=$OPTARG ;;
		u) url=$OPTARG ;;
		*) usage ;;
		esac
	done
	shift $((OPTIND - 1))
	if [ "$#" -lt 2 ] || [ -z "$version" ]; then
		usage
	fi
	out=$1
	shift
	have_key "dnf repository" || return 0
	work=$(mktemp -d)
	trap 'rm -rf "$work"' EXIT
	for rpm in "$@"; do
		[ -f "$rpm" ] || die "$rpm does not exist"
		cp "$rpm" "$work/"
	done
	# The names of the lists have their SHA-256, so an upload never replaces a
	# list that a computer reads at this moment.
	createrepo_c --quiet --no-database --unique-md-filenames --baseurl "$url/download/v$version/" "$work"
	gpg --batch --quiet --digest-algo SHA512 --armor --detach-sign "$work/repodata/repomd.xml"
	rm -rf "$out"
	mkdir -p "$out"
	cp "$work"/repodata/* "$out/"
	echo "package-repository: wrote the dnf repository to $out"
}

[ "$#" -ge 2 ] || usage
cmd=$1
shift
case "$cmd" in
key)
	[ "$#" -eq 1 ] || usage
	prepare_key "$1"
	;;
sign) sign_rpms "$@" ;;
apt) apt_repository "$@" ;;
dnf) dnf_repository "$@" ;;
*) usage ;;
esac
