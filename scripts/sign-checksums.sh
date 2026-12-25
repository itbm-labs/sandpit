#!/bin/sh
# sign-checksums.sh signs the checksum file of a release. GoReleaser calls it
# (see "signs" in .goreleaser.yaml).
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

set -eu

[ "$#" -eq 2 ] || {
	echo "usage: $0 CHECKSUMS BUNDLE" >&2
	exit 2
}
checksums=$1
bundle=$2
signer=sandpit-release

cosign sign-blob "--bundle=$bundle" "$checksums" --yes

# A file of an earlier run must not go into the release.
rm -f "$checksums.sig"
if [ -z "${SANDPIT_RELEASE_KEY_FILE:-}" ]; then
	echo "No SANDPIT_RELEASE_KEY_FILE: no OpenSSH signature."
	exit 0
fi
ssh-keygen -Y sign -f "$SANDPIT_RELEASE_KEY_FILE" -n "$signer" "$checksums" </dev/null
# The signature must be good for the file as the users get it.
ssh-keygen -Y check-novalidate -n "$signer" -s "$checksums.sig" <"$checksums"
