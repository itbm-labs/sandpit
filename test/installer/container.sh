#!/bin/sh
# container.sh runs the tests of scripts/install.sh in a new container.
# scripts/test-installer.sh starts it as root. Do not run it on your own
# computer: it installs packages and makes a user.
#
# The folder of this script has installer.test (the test program),
# install.sh and packages/ (from scripts/test-installer.sh). With
# SANDPIT_INSTALLER_SH, for example "dash", the tests use only that shell.

set -eu

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck disable=SC1091
. /etc/os-release
echo "== ${PRETTY_NAME:-$ID}"

# The tools of the script, and more shells to test it with.
case " $ID ${ID_LIKE:-} " in
*" debian "* | *" ubuntu "*)
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -q
	apt-get install -yq --no-install-recommends busybox curl ksh mksh openssh-client openssl sudo wget zsh
	# Debian 13 has no yash.
	! apt-cache show yash >/dev/null 2>&1 || apt-get install -yq --no-install-recommends yash
	;;
*" fedora "* | *" rhel "*)
	# Some images have curl-minimal, which is enough.
	dnf install -yq findutils gawk gzip mksh openssh-clients openssl sudo tar wget zsh
	have_curl=$(command -v curl || true)
	[ -n "$have_curl" ] || dnf install -yq curl
	;;
*" alpine "*)
	apk add -q bash curl dash mksh openssh-keygen openssl sudo yash zsh
	;;
*" arch "*)
	pacman -Syq --noconfirm --needed busybox curl dash openssh openssl sudo wget zsh
	;;
*)
	echo "container.sh does not know the distribution $ID" >&2
	exit 1
	;;
esac

if command -v useradd >/dev/null; then
	useradd -m user
else
	adduser -D user
fi
echo 'user ALL=(ALL) NOPASSWD: ALL' >/etc/sudoers.d/user
chmod 0440 /etc/sudoers.d/user

export SANDPIT_INSTALLER_SCRIPT="$here/install.sh" SANDPIT_INSTALLER_PACKAGES="$here/packages"
cd /tmp
# The tests that change the system need root. The other tests run as the
# user, as on a real computer.
SANDPIT_INSTALLER_SYSTEM=1 "$here/installer.test" -test.v -test.run '^TestSystem(Package|Tarball)$'
# The script looks for the program loader of glibc. TestSystemTarball checks
# its message on a system with no glibc. The other tests have made-up
# programs that need no glibc, so there an empty file is enough.
case $(uname -m) in
aarch64) loader=/lib/ld-linux-aarch64.so.1 ;;
*) loader=/lib64/ld-linux-x86-64.so.2 ;;
esac
if [ ! -e "$loader" ]; then
	mkdir -p "${loader%/*}"
	: >"$loader"
fi
sudo -u user env SANDPIT_INSTALLER_SCRIPT="$SANDPIT_INSTALLER_SCRIPT" \
	SANDPIT_INSTALLER_SH="${SANDPIT_INSTALLER_SH:-}" HOME=/home/user "$here/installer.test" -test.v
