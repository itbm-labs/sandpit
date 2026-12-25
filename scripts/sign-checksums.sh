#!/bin/sh
# sign-checksums.sh signs the checksum file of a release and writes the apt
# repository. GoReleaser calls it (see "signs" in .goreleaser.yaml).
#
# Usage: scripts/sign-checksums.sh CHECKSUMS BUNDLE
#
#   BUNDLE   the keyless cosign (Sigstore) signature. In GitHub Actions,
#            cosign uses the OIDC token of the workflow.
#
# The apt repository goes to the folder "repository" next to CHECKSUMS, only
# when the key of the packages exists (scripts/package-repository.sh). It has
# the .deb packages of the release, also the ones of the desktop app.

set -eu

[ "$#" -eq 2 ] || {
	echo "usage: $0 CHECKSUMS BUNDLE" >&2
	exit 2
}
checksums=$1
bundle=$2
dist=$(dirname "$checksums")

cosign sign-blob "--bundle=$bundle" "$checksums" --yes

set -- "$dist"/*.deb
for f in "${SANDPIT_GUEST_DIR:-/nonexistent}"/desktop/*.deb; do
	[ ! -f "$f" ] || set -- "$@" "$f"
done
sh "$(dirname "$0")/package-repository.sh" apt "$dist/repository" "$@"
