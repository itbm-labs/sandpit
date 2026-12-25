#!/bin/sh
# test-packages.sh installs the .deb or .rpm package of a release in a
# container of a distribution, starts the daemon there as a normal user, and
# runs one gVisor sandbox. test/packages/container.sh has the steps.
#
# Usage:
#   scripts/test-packages.sh IMAGE FOLDER [EARLIER]
#
# IMAGE is for example debian:12 or fedora:44. FOLDER has the files of the
# release, for example dist after scripts/release-dry-run.sh. The script tests
# the package for the architecture of this computer. EARLIER has the files of an
# earlier version. With it, the script also goes back to this version and
# upgrades again, while a sandbox runs.
#
# The template of the sandbox is the image itself, so the test downloads
# nothing more than the image and the packages that Sandpit needs.
#
# The container is privileged, because rootless gVisor makes user namespaces
# and mounts in it. /home is a volume, because Sandpit cannot put its overlay
# file system on the overlay file system of the container.
#
# On Ubuntu 24.04 and later, the host must permit user namespaces:
#   sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0
#
# Environment:
#   CONTAINER_ENGINE  docker (default) or podman.

set -eu

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ] || [ ! -d "$2" ] || [ ! -d "${3:-/}" ]; then
	echo "usage: scripts/test-packages.sh IMAGE FOLDER [EARLIER]" >&2
	exit 2
fi
image=$1
files=$(cd "$2" && pwd)
earlier=${3:+$(cd "$3" && pwd)}
here=$(cd "$(dirname "$0")/.." && pwd)
engine=${CONTAINER_ENGINE:-docker}

if [ "$(cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns 2>/dev/null || :)" = 1 ]; then
	echo "test-packages: this host does not permit user namespaces. Run: sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0" >&2
	exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
echo "test-packages: test the package in $image"
"$engine" pull --quiet "$image"
"$engine" save -o "$work/image.tar" "$image"
chmod -R a+rX "$work"
"$engine" run --rm --privileged -v /home -v "$files:/release:ro" -v "$work/image.tar:/image.tar:ro" \
	${earlier:+-v "$earlier:/earlier:ro"} \
	-v "$here/test/packages/container.sh:/container.sh:ro" "$image" sh /container.sh
echo "test-packages: the package works in $image"
