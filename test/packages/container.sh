#!/bin/sh
# container.sh tests the Sandpit package of a release in a computer that you
# can throw away. scripts/test-packages.sh runs it as root in a container
# with:
#
#   /release    the files of the release: the packages and checksums.txt
#   /image.tar  the image of the container (docker save), for the sandbox
#   /earlier    optional: the files of an earlier version, as in /release
#
# The script:
#   1. installs the package with the package manager of the distribution,
#   2. compares the installed files with the package, and the versions of the
#      programs,
#   3. starts the daemon as the user "tester" and reads sandpit doctor --json,
#   4. runs one gVisor sandbox that reads and writes the folder of the user,
#   5. with /earlier: goes back to the earlier version and upgrades again. The
#      sandbox runs all the time, and the data of the user stays,
#   6. removes the package.

set -eu

say() {
	printf '\n== %s\n' "$*"
}

die() {
	echo "error: $*" >&2
	exit 1
}

# as_user runs the command line $1 as the user tester.
as_user() {
	su - tester -c "$1"
}

# show_logs prints what helps to find the cause of a failure.
show_logs() {
	code=$?
	[ "$code" -ne 0 ] || return 0
	set +e
	say "The test failed. The log of the daemon:"
	as_user "tail -n 100 ~/.local/state/sandpit/sandpitd.log" 2>&1
	say "doctor"
	as_user "sandpit doctor" 2>&1
	exit "$code"
}
trap show_logs EXIT

# shellcheck disable=SC1091 # a file of the distribution.
. /etc/os-release
case "$(uname -m)" in
x86_64) deb_arch=amd64 rpm_arch=x86_64 ;;
aarch64) deb_arch=arm64 rpm_arch=aarch64 ;;
*) die "no package for $(uname -m)" ;;
esac

# package_of prints the package for this computer in the folder $1, and checks it
# against checksums.txt.
package_of() {
	if [ "$kind" = deb ]; then
		set -- "$1"/sandpit_[0-9]*_"$deb_arch".deb
	else
		set -- "$1"/sandpit-[0-9]*."$rpm_arch".rpm
	fi
	if [ "$#" -ne 1 ] || [ ! -f "$1" ]; then
		die "there must be one $kind package for $rpm_arch, not: $*"
	fi
	(cd "${1%/*}" && grep " ${1##*/}\$" checksums.txt | sha256sum -c - >&2) || die "$1 does not agree with checksums.txt"
	echo "$1"
}

if command -v apt-get >/dev/null 2>&1; then
	kind=deb
else
	kind=rpm
fi

say "Install the package on ${PRETTY_NAME:-this distribution} ($rpm_arch)"
package=$(package_of /release)
if [ "$kind" = deb ]; then
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -q
	apt-get install -q -y --no-install-recommends "$package"
	version=$(dpkg-deb -f "$package" Version)
	changed=$(dpkg --verify sandpit)
else
	dnf install -y --setopt=install_weak_deps=False "$package"
	command -v su >/dev/null 2>&1 || dnf install -y util-linux
	# newuidmap in the container images of Fedora and Rocky Linux lost its file
	# capabilities. An installed system has them.
	rpm --setcaps shadow-utils
	version=$(rpm -q --qf '%{VERSION}' sandpit)
	changed=$(rpm --verify sandpit) || :
fi
# dpkg and rpm name a file that is not as in the package. A container image
# can leave out the documentation.
changed=$(printf '%s\n' "$changed" | grep -v ' /usr/share/\(doc\|licenses\|man\)/' || :)
[ -z "$changed" ] || die "these installed files are not as in the package:
$changed"

say "Versions"
# The package has the version 1.2.3~rc.1, and the programs have 1.2.3-rc.1.
want=$(printf '%s' "$version" | tr '~' '-')
for program in sandpit sandpitd; do
	got=$("$program" --version)
	echo "$got"
	case "$got" in
	*" $want "* | *" $want") ;;
	*) die "$program has not the version $want of the package" ;;
	esac
done
sandpit version
/usr/lib/sandpit/runsc --version
[ -x /usr/bin/git-remote-sandpit ] || die "git-remote-sandpit is not in the package, or its link does not work"

say "Start the daemon as a normal user"
useradd -m -s /bin/sh tester
grep -q '^tester:' /etc/subuid || echo 'tester:100000:65536' >>/etc/subuid
grep -q '^tester:' /etc/subgid || echo 'tester:100000:65536' >>/etc/subgid
# udev gives this device the mode 0666 on a normal host. A container has no
# udev.
[ ! -c /dev/net/tun ] || chmod 0666 /dev/net/tun
as_user "sandpit daemon start"

say "sandpit doctor"
# doctor returns 1 when a check fails. A container has no /dev/kvm for the user
# and no secret store, so only the checks of gVisor and of the daemon count.
as_user "sandpit doctor --json > doctor.json || :"
as_user "sandpit doctor || :"
status_of() {
	tr -d '\n' </home/tester/doctor.json | tr '{' '\n' |
		sed -n 's/.*"name": *"'"$1"'", *"status": *"\([a-z]*\)".*/\1/p' | head -n 1
}
for name in runsc newuidmap newgidmap subuid subgid "user namespaces" daemon "backend gvisor"; do
	status=$(status_of "$name")
	case "$status" in
	ok | warn | info) ;;
	*) die "the check \"$name\" of sandpit doctor has the status ${status:-(none)}" ;;
	esac
done

say "Run one gVisor sandbox"
as_user "sandpit template pull --tag package-test:1 docker-archive:/image.tar"
as_user "mkdir -p project && echo from-the-host > project/in.txt"
as_user "sandpit create shell project --name package-test --backend gvisor --template package-test:1 --no-input"
as_user "sandpit exec package-test -- sh -c 'cat in.txt && . /etc/os-release && echo \$ID > out.txt'" | tee /tmp/exec.out
grep -q '^from-the-host$' /tmp/exec.out || die "the sandbox does not see the files of the user"
[ "$(cat /home/tester/project/out.txt)" = "$ID" ] || die "the sandbox did not write out.txt into the folder of the user"
as_user "sandpit ls"

# helper prints the process IDs of the helper of the sandbox. The helper starts
# itself again from /proc/self/exe, so its name in /proc is not sandpit-vmm.
# After an upgrade, the name of its program has a suffix.
helper() {
	for p in /proc/[0-9]*; do
		case "$(readlink "$p/exe" 2>/dev/null || :)" in
		/usr/lib/sandpit/sandpit-vmm*) echo "${p##*/}" ;;
		esac
	done
}

# change_version installs the package $1 over the present one, and checks that
# the sandbox and the data of the user stay.
change_version() {
	if [ "$kind" = deb ]; then
		apt-get install -q -y --no-install-recommends --allow-downgrades "$1" >/tmp/change.out 2>&1 || die "$(cat /tmp/change.out)"
		want=$(dpkg-deb -f "$1" Version | tr '~' '-')
	else
		# rpm 6 refuses a package with no signature. The packages of a dry run
		# have none.
		rpm -U --oldpackage --nosignature "$1" >/tmp/change.out 2>&1 || die "$(cat /tmp/change.out)"
		want=$(rpm -qp --qf '%{VERSION}' "$1" | tr '~' '-')
	fi
	cat /tmp/change.out
	# apt gives dpkg a terminal, so its lines end with a carriage return.
	tr -d '\r' </tmp/change.out >/tmp/change.txt
	if ! grep -q '^ *tester$' /tmp/change.txt || ! grep -q 'sandpit daemon restart' /tmp/change.txt; then
		die "the package does not tell that the user tester must restart the daemon"
	fi
	[ "$(helper)" = "$before" ] || die "the change of the version stopped the sandbox"
	as_user "sandpit daemon restart"
	as_user "sandpit version" | tee /tmp/version.out
	[ "$(grep -c -- "$want" /tmp/version.out)" -ge 2 ] || die "the CLI and the daemon do not both have the version $want"
	[ "$(helper)" = "$before" ] || die "the restart of the daemon stopped the sandbox"
	as_user "sandpit exec package-test -- cat out.txt" | grep -qx "$ID" || die "the sandbox does not work after the change of the version"
}

if [ -d /earlier ]; then
	before=$(helper)
	[ -n "$before" ] || die "the sandbox has no helper process"
	say "Go back to the earlier version, while the sandbox runs"
	change_version "$(package_of /earlier)"
	say "Upgrade again"
	change_version "$package"
fi
as_user "sandpit rm --force package-test"
as_user "sandpit daemon stop"

say "Remove the package"
if [ "$kind" = deb ]; then
	apt-get remove -q -y sandpit
else
	dnf remove -y sandpit
fi
for path in /usr/bin/sandpit /usr/bin/sandpitd /usr/lib/sandpit /usr/lib/systemd/user/sandpitd.service; do
	[ ! -e "$path" ] || die "$path is still there after the package is removed"
done
[ -d /home/tester/.local/share/sandpit ] || die "the removal of the package deleted the data of the user"

say "The package works on ${PRETTY_NAME:-this distribution}"
