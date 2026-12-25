#!/bin/sh
# release-tools.sh installs the packages that a build of the release needs.
# It is for the Ubuntu 22.04 container of the workflows release.yml and
# release-dry-run.yml, and for the same container on your computer
# (scripts/release-dry-run.sh -c). Run it as root.
#
#   - gcc and the arm64 cross compiler build sandpit-vmm against glibc 2.35.
#     apt installs the C library of the target (libc6-dev-arm64-cross) only as
#     a recommended package, so the list has it.
#   - The hooks of GoReleaser use make and readelf (binutils).
#   - scripts/fetch-runsc.sh uses curl and zstd.
#   - packaging/sbom uses bsdtar (libarchive-tools).
#   - openssh-client has ssh-keygen, for signatures.
#   - scripts/package-repository.sh uses gpg, createrepo_c and
#     rpmsign (rpm).

set -eu

apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
	binutils ca-certificates createrepo-c curl gcc gcc-aarch64-linux-gnu git gpg gpg-agent \
	gzip libarchive-tools libc6-dev libc6-dev-arm64-cross make openssh-client rpm \
	tar xz-utils zstd
