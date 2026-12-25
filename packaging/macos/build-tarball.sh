#!/bin/sh
# build-tarball.sh makes the macOS tarball of a release. It runs on macOS and
# builds for the architecture of the Mac (arm64 or amd64), because two
# programs are cgo builds. The jobs darwin and desktop-macos-dmg of
# .github/workflows/release.yml and the job desktop-macos of
# .github/workflows/desktop.yml run it.
#
# Usage:
#   packaging/macos/build-tarball.sh folder -v VERSION -c COMMIT [-d DIGESTS] -g GUESTDIR OUTDIR
#   packaging/macos/build-tarball.sh sign [-s IDENTITY] [-k KEYCHAIN] FOLDER
#   packaging/macos/build-tarball.sh pack FOLDER
#   packaging/macos/build-tarball.sh programs -v VERSION -c COMMIT [-d DIGESTS] BINDIR
#   packaging/macos/build-tarball.sh list ARCH
#
# "folder" makes OUTDIR/sandpit_<VERSION>_darwin_<ARCH> with all files of the
# tarball, and prints its path. This folder must not exist before. GUESTDIR
# is the unpacked artefact sandpit-guest-linux-<ARCH> of
# .github/workflows/guest.yml. The files:
#
#   sandpit, sandpitd, sandpit-vmm      the CLI, the daemon and the helper
#   sandpit-credential-<name>           the built-in credential helpers
#   sandpit-init                        the guest agent, a Linux program
#   git-remote-sandpit                  a link to sandpit
#   lib/sandpit/Image or bzImage        the guest kernel (arm64 or amd64)
#   lib/sandpit/guest/<ARCH>/mke2fs     a guest tool, a Linux program
#   share/...                           the shell completions
#   share/man/...                       the man pages
#   LICENSE, NOTICE, README.md
#
# DIGESTS pins the base templates in the programs: it is the output of
# "make -s base-digests". Without it, the programs use the images that the
# tags name.
#
# "sign" signs the macOS programs in FOLDER and checks the signatures.
# sandpit-vmm gets the entitlements of vz.entitlements. With IDENTITY (a
# Developer ID Application certificate in KEYCHAIN, or in the default
# keychains), the programs get the hardened runtime and a secure time stamp.
# Without IDENTITY, they get an ad hoc signature.
#
# "pack" checks that FOLDER has all files of the tarball and no other file.
# Then it makes FOLDER.tar.gz. Sign and notarise the programs before.
#
# "programs" builds only the programs and sandpit-init into BINDIR.
#
# "list" prints the files of the tarball for ARCH, without the man pages. It
# also runs on Linux.
#
# The variable GO selects the Go command. The default is go.
set -eu

script_dir="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$script_dir/../.." && pwd)"
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$script_dir/common.sh"

usage() {
	cat >&2 <<'USAGE'
Usage:
  packaging/macos/build-tarball.sh folder -v VERSION -c COMMIT [-d DIGESTS] -g GUESTDIR OUTDIR
  packaging/macos/build-tarball.sh sign [-s IDENTITY] [-k KEYCHAIN] FOLDER
  packaging/macos/build-tarball.sh pack FOLDER
  packaging/macos/build-tarball.sh programs -v VERSION -c COMMIT [-d DIGESTS] BINDIR
  packaging/macos/build-tarball.sh list ARCH
USAGE
	exit 2
}

[ $# -ge 1 ] || usage
cmd="$1"
shift
case "$cmd" in
folder | sign | pack | programs | list) ;;
*) usage ;;
esac

version=
commit=
digests=
guestdir=
identity=
keychain=
while getopts 'v:c:d:g:s:k:' opt; do
	case "$opt" in
	v) version="$OPTARG" ;;
	c) commit="$OPTARG" ;;
	d) digests="$OPTARG" ;;
	g) guestdir="$OPTARG" ;;
	s) identity="$OPTARG" ;;
	k) keychain="$OPTARG" ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ $# -eq 1 ] || usage

completions="share/bash-completion/completions/sandpit
share/zsh/site-functions/_sandpit
share/fish/vendor_completions.d/sandpit.fish"

# list_files prints the files of the tarball for the architecture $1, without
# the man pages: there is one for each command.
list_files() {
	kernel="$(kernel_name "$1")"
	for f in $MACOS_PROGRAMS "$GUEST_AGENT" "$GIT_REMOTE_LINK" \
		"lib/sandpit/$kernel" "lib/sandpit/guest/$1/mke2fs" \
		$completions LICENSE NOTICE README.md; do
		echo "$f"
	done | LC_ALL=C sort
}

# check_files checks that the folder $1 has the files of list_files and no
# other file.
check_files() {
	want="$(list_files "$2")"
	got="$(cd "$1" && find . -path ./share/man -prune -o ! -type d -print | sed 's|^\./||' | LC_ALL=C sort)"
	if [ "$got" != "$want" ]; then
		printf 'The files in %s:\n%s\n\nThe files of the tarball:\n%s\n\n' "$1" "$got" "$want" >&2
		fail "$1 does not have the files of the tarball"
	fi
	for f in man1/sandpit.1.gz man8/sandpitd.8.gz; do
		[ -s "$1/share/man/$f" ] || fail "$1 has no share/man/$f"
	done
	[ "$(readlink "$1/$GIT_REMOTE_LINK")" = sandpit ] ||
		fail "$1/$GIT_REMOTE_LINK is not a link to sandpit"
}

# write_share writes the man pages and the shell completions into the folder $1.
write_share() {
	(cd "$repo" && SOURCE_DATE_EPOCH="$(git log -1 --format=%ct)" "${GO:-go}" run ./packaging/man \
		-version "$version" "$1/share/man")
	for f in $completions; do
		mkdir -p "$(dirname "$1/$f")"
		case "$f" in
		*bash*) shell=bash ;;
		*zsh*) shell=zsh ;;
		*) shell=fish ;;
		esac
		"$1/sandpit" completion "$shell" >"$1/$f"
	done
}

check_build_options() {
	[ "$(uname -s)" = Darwin ] || fail "build-tarball.sh $cmd runs only on macOS"
	check_version "$version"
	printf '%s\n' "$commit" | grep -Eq '^[0-9a-f]{7,40}$' ||
		fail "-c must be a Git commit ID"
	case "$digests" in
	*[!a-z0-9:=/,]*) fail "-d must be the output of make -s base-digests" ;;
	esac
}

make_folder() {
	check_build_options
	[ -n "$guestdir" ] || fail "folder needs -g GUESTDIR"
	arch="$(host_arch)"
	mkdir -p "$1"
	dir="$(cd "$1" && pwd)/sandpit_${version}_darwin_$arch"
	[ ! -e "$dir" ] || fail "$dir exists already; remove it first"
	mkdir "$dir"
	install_guest_files "$guestdir" "$dir/lib/sandpit" "$arch"
	build_programs "$dir" "$version" "$commit" "$digests"
	ln -s sandpit "$dir/$GIT_REMOTE_LINK"
	write_share "$dir"
	for f in LICENSE NOTICE README.md; do
		install -m 0644 "$repo/$f" "$dir/$f"
	done
	check_files "$dir" "$arch"
	got="$("$dir/sandpit" --version)" || fail "$dir/sandpit --version failed"
	case "$got" in
	*"$version"*) ;;
	*) fail "$dir/sandpit gives the version '$got', not $version" ;;
	esac
	echo "$dir"
}

make_pack() {
	dir="$(cd "$1" && pwd)"
	name="$(basename "$dir")"
	case "$name" in
	sandpit_*_darwin_arm64) arch=arm64 ;;
	sandpit_*_darwin_amd64) arch=amd64 ;;
	*) fail "the name of the folder must be sandpit_<VERSION>_darwin_<ARCH>" ;;
	esac
	check_files "$dir" "$arch"
	check_signatures "$dir"
	# With COPYFILE_DISABLE and --no-xattrs, the archive has no files and
	# no headers for the extended attributes of macOS.
	COPYFILE_DISABLE=1 tar -C "$(dirname "$dir")" --no-xattrs \
		--uid 0 --gid 0 --uname root --gname wheel \
		-czf "$dir.tar.gz" "$name"
	ls -l "$dir.tar.gz"
}

case "$cmd" in
folder)
	make_folder "$1"
	;;
sign)
	[ -d "$1" ] || fail "$1 does not exist"
	[ -n "$identity" ] ||
		echo "warning: no -s IDENTITY, so the programs get an ad hoc signature" >&2
	sign_programs "$1"
	check_signatures "$1"
	;;
pack)
	[ -d "$1" ] || fail "$1 does not exist"
	make_pack "$1"
	;;
programs)
	check_build_options
	build_programs "$1" "$version" "$commit" "$digests"
	;;
list)
	list_files "$1"
	;;
esac
