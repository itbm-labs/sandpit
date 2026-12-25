#!/bin/sh
# release-dry-run.sh builds the Linux files of a release on your computer,
# as the release workflow does, and checks them. It publishes nothing and
# signs nothing. The workflow release-dry-run.yml runs it too.
#
# Usage:
#   scripts/release-dry-run.sh [-g FOLDER | -r FOLDER] [-V VERSION] [-c] [-i IMAGE]...
#
#   -g FOLDER  the guest artefacts, in the layout that the start of
#              .goreleaser.yaml tells. Without -g and -r, the script uses
#              files that are not real. The packages then install, and gVisor
#              works, but not the libkrun backend.
#   -r FOLDER  build a published release again. FOLDER has the files of that
#              release, and HEAD must be the commit of its tag. The script takes
#              the guest artefacts and the digests of the base templates from
#              the tarballs. Compare the result with
#              scripts/release-compare.sh FOLDER dist.
#   -V VERSION the version of the snapshot, for example 0.0.1-earlier. With two
#              builds, scripts/test-packages.sh tests an upgrade.
#   -c         build in the container of the release workflow. The result is
#              then the same as on GitHub, because sandpit-vmm depends on the C
#              compiler. The host must be Linux with Docker or Podman and Go.
#   -i IMAGE   install and test the packages in a container of this image, for
#              example debian:12 (scripts/test-packages.sh). You can give this
#              option more than one time.
#
# The files go to dist/. The build is a snapshot: its version is the next
# patch version with the suffix -next. With -r, it is the version of the tag.
#
# The script needs the tools of scripts/release-tools.sh and Go. It uses
# goreleaser from PATH, or it builds the version of release.yml. Without syft in
# PATH, the files have no SBOM.
#
# Environment:
#   CONTAINER_ENGINE  docker (default) or podman.
#   GLIBC_MAX         see make check-glibc. The value is "off" when the guest
#                     artefacts are not real.
#   BASE_DIGESTS      the digests of the base templates (make base-digests). The
#                     default is a build with no digests. -r sets it.

set -eu

cd "$(dirname "$0")/.."
workflow=.github/workflows/release.yml

die() {
	echo "release-dry-run: $*" >&2
	exit 1
}

usage() {
	echo "usage: scripts/release-dry-run.sh [-g FOLDER | -r FOLDER] [-V VERSION] [-c] [-i IMAGE]..." >&2
	exit 2
}

guest="" release="" container="" images=""
while getopts "g:r:V:ci:h" opt; do
	case "$opt" in
	g) guest=$OPTARG ;;
	r) release=$OPTARG ;;
	V) SANDPIT_SNAPSHOT_VERSION=$OPTARG && export SANDPIT_SNAPSHOT_VERSION ;;
	c) container=1 ;;
	i) images="$images $OPTARG" ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -eq 0 ] || usage
[ -z "$guest" ] || [ -z "$release" ] || usage
for dir in "$guest" "$release"; do
	[ -z "$dir" ] || [ -d "$dir" ] || die "$dir is not a folder"
done

# in_container runs this script in the image of the release job. The caches of
# the container stay in .cache/release.
in_container() {
	engine=${CONTAINER_ENGINE:-docker}
	[ "$(uname -s)" = Linux ] || die "-c needs a Linux host"
	image=$(sed -n 's/^ *image: \(ubuntu:[^ ]*@sha256:[0-9a-f]*\)$/\1/p' "$workflow")
	[ -n "$image" ] || die "$workflow names no container image"
	mkdir -p .cache/release
	# SELinux of Fedora and RHEL gives a container no access to other folders.
	set -- run --rm --security-opt label=disable -v "$PWD:/src" -w /src -v "$(go env GOROOT):/usr/local/go:ro" \
		-e GOPATH=/src/.cache/release/go -e GOCACHE=/src/.cache/release/build \
		-e GLIBC_MAX -e BASE_DIGESTS -e SANDPIT_SNAPSHOT_VERSION
	args=""
	# A worktree of Git has its data in another folder.
	git_dir=$(cd "$(git rev-parse --git-common-dir)" && pwd)
	[ "$git_dir" = "$PWD/.git" ] || set -- "$@" -v "$git_dir:$git_dir:ro"
	if [ -n "$guest$release" ]; then
		set -- "$@" -v "$(cd "$guest$release" && pwd):/files:ro"
		args="-${guest:+g}${release:+r} /files"
	fi
	if command -v syft >/dev/null 2>&1; then
		set -- "$@" -v "$(command -v syft):/usr/local/bin/syft:ro"
	fi
	# The files get the owner of the folder. Rootless Podman and Docker show your
	# user as root in the container, so the number of your user is wrong there.
	# shellcheck disable=SC2016 # the shell in the container expands the text.
	"$engine" "$@" "$image" sh -euc '
		trap '\''chown -R --reference=. .cache/release bin dist 2>/dev/null || :'\'' EXIT
		sh scripts/release-tools.sh >/dev/null
		export PATH="/usr/local/go/bin:$PATH"
		git config --global --add safe.directory "*"
		sh scripts/release-dry-run.sh '"$args"
}

# placeholders writes guest artefacts that are not real into the folder $1.
placeholders() {
	echo "release-dry-run: warning: without -g, the guest artefacts are not real, and libkrun does not work in the packages" >&2
	rm -rf "$1"
	for arch in amd64 arm64; do
		mkdir -p "$1/$arch"
		for f in libkrun.so.1 libkrunfw.so.5 mke2fs; do
			echo "This file is not real: it is from release-dry-run.sh." >"$1/$arch/$f"
		done
	done
	echo "This file is not real." >"$1/sandpit-guest-src.tar"
}

# pinned_bases finds the value of BASE_DIGESTS in a program: the digest of each
# base template for each architecture (templates/base.go).
base='(slim|docker|full)/(amd64|arm64)=sha256:[0-9a-f]{64}'
pinned_bases="$base(,$base){5}"

# guest_of_release takes the guest artefacts out of the files of the release $1
# and writes them into the folder $2. It also sets BASE_DIGESTS to the value of
# the release, which is empty when the release has no pinned base templates.
guest_of_release() {
	rm -rf "$2"
	for arch in amd64 arm64; do
		mkdir -p "$2/$arch/x"
		tar -xzf "$1/sandpit_${version}_linux_$arch.tar.gz" -C "$2/$arch/x" --strip-components=1
		BASE_DIGESTS=$(LC_ALL=C grep -aoE "$pinned_bases" "$2/$arch/x/sandpitd" | head -n 1)
		mv "$2/$arch/x/lib/sandpit/libkrun.so.1" "$2/$arch/x/lib/sandpit/libkrunfw.so.5" \
			"$2/$arch/x/lib/sandpit/guest/$arch/mke2fs" "$2/$arch/"
		rm -rf "$2/$arch/x"
	done
	cp "$1/sandpit-guest-src_$version.tar" "$2/sandpit-guest-src.tar"
	export BASE_DIGESTS
}

# build runs GoReleaser.
build() {
	for tool in go git make gcc aarch64-linux-gnu-gcc curl tar; do
		command -v "$tool" >/dev/null 2>&1 || die "$tool is not installed. Install the packages of scripts/release-tools.sh, or use -c."
	done
	want=$(sed -n '/goreleaser-action@/,/args:/s/^ *version: \(v[0-9.]*\)$/\1/p' "$workflow")
	[ -n "$want" ] || die "$workflow names no version of GoReleaser"
	skip=publish,sign
	# release.yml says why there is one task at a time.
	set -- release --clean --parallelism=1
	if [ -n "$release" ]; then
		version=$(git describe --tags --exact-match --match 'v*' 2>/dev/null) ||
			die "HEAD has no version tag. Run: git checkout vX.Y.Z"
		version=${version#v}
		(cd "$release" && sha256sum --ignore-missing --quiet -c checksums.txt) || die "the files in $release do not agree with its checksums.txt"
		guest=$PWD/bin/release-guest
		guest_of_release "$release" "$guest"
	else
		set -- "$@" --snapshot
		if [ -z "$guest" ]; then
			guest=$PWD/bin/release-guest
			placeholders "$guest"
			GLIBC_MAX=${GLIBC_MAX:-off}
			export GLIBC_MAX
		fi
	fi
	if ! command -v syft >/dev/null 2>&1 || ! command -v bsdtar >/dev/null 2>&1; then
		echo "release-dry-run: warning: syft or bsdtar is not installed, so the files have no SBOM" >&2
		skip=$skip,sbom
	fi
	set -- "$@" "--skip=$skip"
	SANDPIT_GUEST_DIR=$(cd "$guest" && pwd)
	export SANDPIT_GUEST_DIR
	if goreleaser --version 2>/dev/null | grep -Eq "GitVersion: *${want}\$|GitVersion: *${want#v}\$"; then
		goreleaser "$@"
	else
		GOFLAGS="" go run "github.com/goreleaser/goreleaser/v2@$want" "$@"
	fi
}

# check_files checks the names, the checksums and the SBOMs of the files.
check_files() (
	cd dist
	sha256sum --ignore-missing --quiet -c checksums.txt || die "a file does not agree with checksums.txt"
	# GitHub changes other characters in the names of release files.
	bad=$(awk '$2 ~ /[^A-Za-z0-9._+-]/ { print $2 }' checksums.txt)
	[ -z "$bad" ] || die "GitHub would change the names of these files: $bad"
	for file in linux_amd64.tar.gz linux_arm64.tar.gz _amd64.deb _arm64.deb .x86_64.rpm .aarch64.rpm; do
		awk -v end="$file" '$2 ~ /^sandpit[_-][0-9]/ && substr($2, length($2) - length(end) + 1) == end { n++ } END { exit n != 1 }' checksums.txt ||
			die "checksums.txt must have one file of Sandpit with the name *$file"
	done
	grep -q ' sandpit-guest-src_.*\.tar$' checksums.txt || die "checksums.txt does not have the source of the guest kernel"
	grep -q ' install\.sh$' checksums.txt || die "checksums.txt does not have the installer"
	for file in *.deb *.rpm *.tar.gz; do
		wc -c "$file" | awk '{ printf "%8.1f MB  %s\n", $1 / 1e6, $2 }'
		case "$skip" in *sbom*) continue ;; esac
		[ -f "$file.sbom.json" ] || die "$file has no SBOM"
		for part in github.com/spf13/cobra "gVisor runsc" libkrun libkrunfw Linux e2fsprogs; do
			grep -q "\"name\": \"$part\"" "$file.sbom.json" || die "the SBOM of $file does not name $part"
		done
	done
	for file in *.deb *.tar.gz; do
		list=$(tar -tzf "$file" 2>/dev/null || dpkg-deb -c "$file" 2>/dev/null) || continue
		for path in lib/sandpit/runsc share/man/man1/sandpit-run.1.gz share/man/man8/sandpitd.8.gz share/bash-completion/completions/sandpit; do
			case "$list" in *"$path"*) ;; *) die "$file does not have $path" ;; esac
		done
	done
)

skip=""
if [ -n "$container" ]; then
	in_container
else
	build
	check_files
fi
echo "release-dry-run: the files of the release are in dist/"
for image in $images; do
	sh scripts/test-packages.sh "$image" dist
done
