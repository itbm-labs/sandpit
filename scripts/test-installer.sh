#!/bin/sh
# test-installer.sh tests scripts/install.sh in containers of the
# distributions that it supports, with their shells and package managers.
#
# Usage:
#   scripts/test-installer.sh [IMAGE...]
#
# The default is one image of each distribution. The test program runs its
# own server for made-up releases (test/installer), so the tests need no
# release of Sandpit. The containers get their tools (curl, sudo and other
# shells) from the network.
#
# Environment:
#   CONTAINER_ENGINE       docker (default) or podman.
#   OUT                    make the files in this folder, and start no
#                          container. Then "sh OUT/container.sh" runs the
#                          tests in a computer that you can throw away.
#   SANDPIT_INSTALLER_SH   test with only this shell, for example dash.

set -eu

cd "$(dirname "$0")/.."
engine=${CONTAINER_ENGINE:-docker}
if [ "$#" -eq 0 ]; then
	set -- debian:12 debian:13 ubuntu:22.04 ubuntu:24.04 fedora:44 almalinux:9 alpine:3.22 archlinux:latest
fi

out=${OUT:-}
if [ -z "$out" ]; then
	out=$(mktemp -d)
	trap 'rm -rf "$out"' EXIT
fi
mkdir -p "$out/packages"
GOOS=linux CGO_ENABLED=0 "${GO:-go}" test -c -o "$out/installer.test" ./test/installer
cp scripts/install.sh test/installer/container.sh "$out/"
arch=$("${GO:-go}" env GOARCH)

# Packages with only the program sandpit. Their names are the names of the
# packages of a release (file_name_template in .goreleaser.yaml).
for version in 0.1.0 0.2.0-rc.1; do
	dir=$out/packages/$version
	mkdir -p "$dir"
	cat >"$out/sandpit" <<SH
#!/bin/sh
[ "\$1" != --version ] || echo "sandpit version $version (0123456789ab)"
SH
	chmod 0755 "$out/sandpit"
	cat >"$out/nfpm.yaml" <<YAML
name: sandpit
arch: $arch
version: $version
maintainer: The Sandpit Authors <itbm-labs@users.noreply.github.com>
description: A made-up package for the tests of install.sh.
contents:
  - src: $out/sandpit
    dst: /usr/bin/sandpit
YAML
	for format in deb rpm; do
		make --no-print-directory nfpm NFPM_ARGS="package --config $out/nfpm.yaml --packager $format --target $dir/"
	done
	for file in "$dir"/*"~"*; do
		[ ! -e "$file" ] || mv "$file" "$dir/$(basename "$file" | tr '~' '-')"
	done
done
rm -f "$out/sandpit" "$out/nfpm.yaml"
chmod -R a+rX "$out"
[ -z "${OUT:-}" ] || exit 0

failed=
for image in "$@"; do
	"$engine" run --rm -e SANDPIT_INSTALLER_SH -v "$out:/installer:ro" "$image" sh /installer/container.sh || failed="$failed $image"
done
[ -z "$failed" ] || {
	echo "error: the tests failed in:$failed" >&2
	exit 1
}
