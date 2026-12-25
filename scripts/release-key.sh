#!/bin/sh
# release-key.sh manages the OpenSSH key that signs checksums.txt of a
# release.
#
# Usage:
#   scripts/release-key.sh add KEY.pub
#       Add the public key to packaging/release/allowed_signers and to
#       scripts/install.sh.
#   scripts/release-key.sh sync
#       Write the keys of allowed_signers into scripts/install.sh again, for
#       example after you removed the line of an old key.
#   scripts/release-key.sh prepare FILE
#       For release.yml: write the private key from the environment variable
#       SANDPIT_RELEASE_KEY to FILE, and check that its public key is in
#       allowed_signers. It prints SANDPIT_RELEASE_KEY_FILE=FILE for
#       GITHUB_ENV. With no private key and no public key, it prints
#       nothing, and the release has only its cosign signature.
#
# docs/dev/releasing.md ("The release key") tells how to make the key.

set -eu

# A relative path is relative to the folder of the caller.
file=${2:-}
case $file in
'' | /*) ;;
*) file=$PWD/$file ;;
esac
cd "$(dirname "$0")/.."
SIGNERS=packaging/release/allowed_signers
INSTALLER=scripts/install.sh
# The identity and the namespace of the signature. scripts/install.sh,
# scripts/sign-checksums.sh and internal/update have the same name.
SIGNER=sandpit-release

die() {
	echo "release-key: $*" >&2
	exit 1
}

usage() {
	echo "usage: $0 add KEY.pub | sync | prepare FILE" >&2
	exit 2
}

# keys prints the lines of allowed_signers with a key.
keys() { grep -v -e '^#' -e '^[[:space:]]*$' "$SIGNERS" || true; }

# public_key prints the type and the data of the public key in the file $1,
# with no comment: a comment often has a user name and a computer name.
public_key() {
	awk 'NR == 1 { print $1, $2 }' "$1"
}

add() {
	key=$(public_key "$1")
	case $key in
	"ssh-ed25519 "?*) ;;
	*) die "$1 is not an ed25519 public key. Make one with: ssh-keygen -t ed25519" ;;
	esac
	ssh-keygen -l -f "$1" >/dev/null || die "ssh-keygen cannot read $1"
	if keys | grep -qF "$key"; then
		die "$SIGNERS has this key already"
	fi
	printf '%s namespaces="%s" %s\n' "$SIGNER" "$SIGNER" "$key" >>"$SIGNERS"
	sync_installer
	echo "Added the key to $SIGNERS and $INSTALLER. Commit both files."
}

# sync_installer writes the keys into the function release_keys of
# install.sh.
sync_installer() {
	new=$(mktemp)
	list=$(mktemp)
	trap 'rm -f "$new" "$list"' EXIT
	keys >"$list"
	awk -v list="$list" '
		/^release_keys\(\) \{$/ { inside = 1 }
		inside && /^EOF$/ { inside = 0; skip = 0; done = 1 }
		!skip { print }
		inside && /<<.EOF.$/ {
			skip = 1
			while ((getline line < list) > 0) print line
		}
		END { exit !done }
	' "$INSTALLER" >"$new" || die "$INSTALLER has no function release_keys"
	cat "$new" >"$INSTALLER"
}

prepare() {
	if [ -z "${SANDPIT_RELEASE_KEY:-}" ]; then
		[ -z "$(keys)" ] || die "$SIGNERS has a public key, but the secret SANDPIT_RELEASE_KEY is not set." \
			"The installer and sandpit upgrade refuse a release with no signature of this key."
		echo "::notice::The secret SANDPIT_RELEASE_KEY is not set: the release has only its cosign signature." >&2
		return
	fi
	rm -f "$1"
	(umask 077 && printf '%s\n' "$SANDPIT_RELEASE_KEY" >"$1")
	# -P: a key with a passphrase stops here, and not at a question.
	ssh-keygen -y -P '' -f "$1" >"$1.pub" </dev/null || {
		rm -f "$1" "$1.pub"
		die "the secret SANDPIT_RELEASE_KEY is not a private OpenSSH key with no passphrase"
	}
	key=$(public_key "$1.pub")
	rm -f "$1.pub"
	if [ -z "$(keys)" ]; then
		echo "::warning::$SIGNERS has no public key, so nobody can check the OpenSSH signature of this release. Add the key: scripts/release-key.sh add KEY.pub" >&2
	elif ! keys | grep -qF "$key"; then
		rm -f "$1"
		die "the public key of the secret SANDPIT_RELEASE_KEY is not in $SIGNERS." \
			"Users cannot check a release with this key. Add it: scripts/release-key.sh add KEY.pub"
	fi
	echo "SANDPIT_RELEASE_KEY_FILE=$1"
}

case ${1:-} in
add)
	[ "$#" -eq 2 ] || usage
	add "$file"
	;;
sync)
	[ "$#" -eq 1 ] || usage
	sync_installer
	;;
prepare)
	[ "$#" -eq 2 ] || usage
	prepare "$file"
	;;
*) usage ;;
esac
