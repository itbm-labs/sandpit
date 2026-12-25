#!/bin/sh
# sign-checksums.sh signs the checksum file of a release and writes the apt
# repository. GoReleaser calls it (see "signs" in .goreleaser.yaml).
#
# Usage: scripts/sign-checksums.sh CHECKSUMS BUNDLE
#
# It makes two signatures:
#
#   BUNDLE          the keyless cosign (Sigstore) signature. In GitHub
#                   Actions, cosign uses the OIDC token of the workflow.
#   CHECKSUMS.sig   the OpenSSH signature, only when the environment
#                   variable SANDPIT_RELEASE_KEY_FILE names the private key
#                   (scripts/release-key.sh prepare). scripts/install.sh and
#                   sandpit upgrade check this one, because ssh-keygen is on
#                   nearly each computer and cosign is not.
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
signer=sandpit-release
dist=$(dirname "$checksums")

cosign sign-blob "--bundle=$bundle" "$checksums" --yes

# A file of an earlier run must not go into the release.
rm -f "$checksums.sig"
if [ -n "${SANDPIT_RELEASE_KEY_FILE:-}" ]; then
	ssh-keygen -Y sign -f "$SANDPIT_RELEASE_KEY_FILE" -n "$signer" "$checksums" </dev/null
	# The signature must be good for the file as the users get it.
	ssh-keygen -Y check-novalidate -n "$signer" -s "$checksums.sig" <"$checksums"
else
	echo "No SANDPIT_RELEASE_KEY_FILE: no OpenSSH signature."
fi

set -- "$dist"/*.deb
for f in "${SANDPIT_GUEST_DIR:-/nonexistent}"/desktop/*.deb; do
	[ ! -f "$f" ] || set -- "$@" "$f"
done
sh "$(dirname "$0")/package-repository.sh" apt "$dist/repository" "$@"
