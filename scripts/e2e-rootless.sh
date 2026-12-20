#!/bin/sh
# e2e-rootless.sh runs the end-to-end tests as a user without root, so that
# the daemon and the gVisor sandboxes run rootless. Run it as root.
#
# Usage:
#   scripts/e2e-rootless.sh [-n] [-d DIR] [-r REGEX] USER [TESTFLAG]...
#
# USER is the name or the UID of the test user. The user must have
# subordinate IDs in /etc/subuid and /etc/subgid, and newuidmap and
# newgidmap must be installed.
#
# The script does these steps:
#
#   1. It runs "make build" (not with -n).
#   2. It makes DIR (default /tmp/sandpit-e2e-rootless) and gives it to USER.
#   3. It copies bin/ to DIR/bin, and the file of SANDPIT_E2E_UPSTREAM_CA to
#      DIR/upstream-ca.pem. When USER cannot run SANDPIT_E2E_RUNSC, it copies
#      runsc and its gvisor-bin folder to DIR/gvisor.
#   4. It compiles the tests as root into DIR/e2e.test, and each test
#      program test/e2e/testdata/NAME into DIR/programs/NAME. The tests get
#      each program as SANDPIT_E2E_<NAME>, for example SANDPIT_E2E_EUID.
#   5. It runs DIR/e2e.test as USER, with HOME=DIR/home and a clean
#      environment. REGEX goes to -test.run. Each TESTFLAG goes to the test
#      binary, for example -test.failfast.
#
# GO is the go command (default go). The run keeps these variables when they
# are set: SANDPIT_E2E_RUNSC, SANDPIT_E2E_REQUIRE, SANDPIT_E2E_UPSTREAM_CA,
# SANDPIT_E2E_TEMPLATE, SANDPIT_E2E_BACKEND, SANDPIT_E2E_DOCKER_TEMPLATE,
# SANDPIT_E2E_GIT_TEMPLATE, SANDPIT_E2E_AGENT_TEMPLATES,
# SANDPIT_TEST_REQUIRE_IPV6, and the proxy variables (HTTPS_PROXY,
# HTTP_PROXY, NO_PROXY and their lower-case forms). The exit code is the exit
# code of the test binary, or 1 when processes of the tests stay after the
# run.
#
# Example (sudo -E keeps the environment, and GO gives the go command,
# because sudo can change PATH):
#   sudo -E GO="$(command -v go)" scripts/e2e-rootless.sh -r 'TestLifecycle|TestWorkspace' sandtest

set -eu

DIR=/tmp/sandpit-e2e-rootless
RUN=""
GO=${GO:-go}
BUILD=1

die() {
	echo "e2e-rootless: $*" >&2
	exit 1
}

usage() {
	echo "usage: $0 [-n] [-d DIR] [-r REGEX] USER [TESTFLAG]..." >&2
	exit 2
}

while getopts "d:r:nh" opt; do
	case "$opt" in
	d) DIR=$OPTARG ;;
	r) RUN=$OPTARG ;;
	n) BUILD=0 ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -ge 1 ] || usage
USER_ARG=$1
shift

[ "$(id -u)" -eq 0 ] || die "run this script as root, so that it can give the files to $USER_ARG"
for tool in setpriv "$GO" make; do
	command -v "$tool" >/dev/null 2>&1 || die "$tool is not installed (or not in PATH)"
done

TUID=$(id -u "$USER_ARG" 2>/dev/null) || die "no user $USER_ARG"
TGID=$(id -g "$USER_ARG")
[ "$TUID" -ne 0 ] || die "$USER_ARG is root; give a user without root"

case "$DIR" in
/*) ;;
*) die "DIR must be an absolute path: $DIR" ;;
esac
[ ! -L "$DIR" ] || die "$DIR is a symbolic link"

REPO=$(cd "$(dirname "$0")/.." && pwd)

# as_user runs a command as the test user, with a clean environment.
as_user() {
	setpriv --reuid="$TUID" --regid="$TGID" --init-groups env -i PATH=/usr/local/bin:/usr/bin:/bin "$@"
}

if [ "$BUILD" -eq 1 ]; then
	echo "e2e-rootless: make build"
	make -C "$REPO" build GO="$GO"
fi
for b in sandpit sandpitd sandpit-vmm sandpit-init; do
	[ -x "$REPO/bin/$b" ] || die "$REPO/bin/$b is missing; run \"make build\""
done

mkdir -p "$DIR/bin" "$DIR/home"
chown "$TUID:$TGID" "$DIR" "$DIR/bin" "$DIR/home"
chmod 0755 "$DIR" "$DIR/bin"
chmod 0700 "$DIR/home"
for b in sandpit sandpitd sandpit-vmm sandpit-init; do
	install -m 0755 -o "$TUID" -g "$TGID" "$REPO/bin/$b" "$DIR/bin/$b"
done
# The built-in credential helpers go next to sandpitd, where the daemon
# finds them.
for b in "$REPO"/bin/sandpit-credential-*; do
	[ -x "$b" ] || continue
	install -m 0755 -o "$TUID" -g "$TGID" "$b" "$DIR/bin/${b##*/}"
done
as_user test -x "$DIR/bin/sandpitd" || die "$USER_ARG cannot run $DIR/bin/sandpitd; check the modes of the parent folders of $DIR"

CA=""
if [ -n "${SANDPIT_E2E_UPSTREAM_CA:-}" ]; then
	[ -r "$SANDPIT_E2E_UPSTREAM_CA" ] || die "cannot read SANDPIT_E2E_UPSTREAM_CA ($SANDPIT_E2E_UPSTREAM_CA)"
	CA=$DIR/upstream-ca.pem
	install -m 0644 -o "$TUID" -g "$TGID" "$SANDPIT_E2E_UPSTREAM_CA" "$CA"
fi

RUNSC=""
if [ -n "${SANDPIT_E2E_RUNSC:-}" ]; then
	RUNSC=$SANDPIT_E2E_RUNSC
	if ! as_user test -x "$RUNSC"; then
		src=$(dirname "$RUNSC")
		[ -d "$src/gvisor-bin" ] || die "$USER_ARG cannot run $RUNSC, and $src has no gvisor-bin folder to copy"
		rm -rf "$DIR/gvisor"
		mkdir -p "$DIR/gvisor"
		cp "$RUNSC" "$DIR/gvisor/runsc"
		cp -R "$src/gvisor-bin" "$DIR/gvisor/gvisor-bin"
		chown -R "$TUID:$TGID" "$DIR/gvisor"
		chmod -R a+rX "$DIR/gvisor"
		RUNSC=$DIR/gvisor/runsc
	fi
fi

echo "e2e-rootless: compile the tests into $DIR/e2e.test"
(cd "$REPO" && "$GO" test -c -tags e2e -o "$DIR/e2e.test" ./test/e2e)
chown "$TUID:$TGID" "$DIR/e2e.test"
chmod 0755 "$DIR/e2e.test"

# The test programs: each folder of test/e2e/testdata with a main.go.
PROGS=""
for src in "$REPO"/test/e2e/testdata/*/main.go; do
	[ -f "$src" ] || continue
	prog=$(basename "$(dirname "$src")")
	case "$prog" in
	[a-z]*[!a-z0-9-]* | [!a-z]*) die "test/e2e/testdata/$prog: a program name has only a-z, 0-9 and -" ;;
	esac
	PROGS="$PROGS $prog"
done
mkdir -p "$DIR/programs"
chown "$TUID:$TGID" "$DIR/programs"
chmod 0755 "$DIR/programs"
for prog in $PROGS; do
	(cd "$REPO" && CGO_ENABLED=0 "$GO" build -o "$DIR/programs/$prog" "./test/e2e/testdata/$prog")
	chown "$TUID:$TGID" "$DIR/programs/$prog"
	chmod 0755 "$DIR/programs/$prog"
done

# The environment of the run. Each value is one argument of env, so spaces
# in a value are safe.
set -- -test.v -test.count=1 -test.timeout 30m ${RUN:+-test.run} ${RUN:+"$RUN"} "$@"
set -- "SANDPIT_E2E_BIN=$DIR/bin" "$DIR/e2e.test" "$@"
for prog in $PROGS; do
	set -- "SANDPIT_E2E_$(printf '%s' "$prog" | tr 'a-z-' 'A-Z_')=$DIR/programs/$prog" "$@"
done
[ -z "$CA" ] || set -- "SANDPIT_E2E_UPSTREAM_CA=$CA" "$@"
[ -z "$RUNSC" ] || set -- "SANDPIT_E2E_RUNSC=$RUNSC" "$@"
for v in SANDPIT_E2E_REQUIRE SANDPIT_E2E_TEMPLATE SANDPIT_E2E_BACKEND SANDPIT_E2E_DOCKER_TEMPLATE \
	SANDPIT_E2E_GIT_TEMPLATE SANDPIT_E2E_AGENT_TEMPLATES SANDPIT_TEST_REQUIRE_IPV6 \
	HTTPS_PROXY HTTP_PROXY NO_PROXY https_proxy http_proxy no_proxy; do
	val=$(eval "printf '%s' \"\${$v:-}\"")
	[ -z "$val" ] || set -- "$v=$val" "$@"
done

echo "e2e-rootless: run the tests as $USER_ARG (uid $TUID, gid $TGID)"
cd "$DIR"
code=0
setpriv --reuid="$TUID" --regid="$TGID" --init-groups \
	env -i "HOME=$DIR/home" "PATH=$DIR/bin:/usr/local/bin:/usr/bin:/bin" "$@" || code=$?

# The tests stop their daemons and sandboxes. Tell about processes that stay:
# the processes of the binaries in DIR, and runsc processes of the user or of
# its subordinate IDs (the runsc sandbox and gofer run as guest root).
name=$(id -un "$TUID")
sub=$(awk -F: -v n="$name" -v u="$TUID" '($1 == n || $1 == u) { print $2, $3; exit }' /etc/subuid)
left=$(ps -eo pid=,uid=,stat=,args= | awk -v dir="$DIR/" -v uid="$TUID" -v subids="$sub" -v self="$$" '
	BEGIN { split(subids, r, " ") }
	$1 == self || $3 ~ /^Z/ || $4 ~ /awk$/ { next }
	index($0, dir "bin/") || index($0, dir "e2e.test") { print; next }
	$0 ~ /runsc|sandpit-vmm|sandpitd/ && ($2 == uid || (r[2] > 0 && $2 >= r[1] && $2 < r[1] + r[2])) { print }
' || true)
if [ -n "$left" ]; then
	echo "e2e-rootless: these processes of $USER_ARG are left:" >&2
	echo "$left" >&2
	[ "$code" -ne 0 ] || code=1
fi
exit "$code"
