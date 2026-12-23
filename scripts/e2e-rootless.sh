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
#   1. It runs "make build" (not with -n). When SANDPIT_E2E_ORG is set, it
#      adds -tags=e2e to GOFLAGS: only a test build reads
#      SANDPIT_ORG_POLICY_DIR. With -n, make the test build yourself.
#   2. It makes DIR (default /tmp/sandpit-e2e-rootless) and gives it to USER.
#   3. It copies bin/ to DIR/bin, and the file of SANDPIT_E2E_UPSTREAM_CA to
#      DIR/upstream-ca.pem. When USER cannot run SANDPIT_E2E_RUNSC, it copies
#      runsc and its gvisor-bin folder to DIR/gvisor.
#   4. It compiles the tests as root into DIR/e2e.test, and each test
#      program test/e2e/testdata/NAME into DIR/programs/NAME. The tests get
#      each program as SANDPIT_E2E_<NAME>, for example SANDPIT_E2E_EUID.
#   5. When SANDPIT_E2E_ORG is set, it runs TestOrgPrepareBundles as root.
#      The test writes the organisation policy bundles of the tests to
#      DIR-org. Only root can own an organisation policy folder, so the
#      parent folder of DIR must belong to root (as /tmp does). The run
#      gets the folder as SANDPIT_E2E_ORG_BUNDLES.
#   6. It runs DIR/e2e.test as USER, with HOME=DIR/home and a clean
#      environment. REGEX goes to -test.run. Each TESTFLAG goes to the test
#      binary, for example -test.failfast.
#
# GO is the go command (default go). The run keeps each SANDPIT_E2E_*
# variable that is set, SANDPIT_TEST_REQUIRE_IPV6, and the proxy variables
# (HTTPS_PROXY, HTTP_PROXY, NO_PROXY and their lower-case forms). The script
# sets SANDPIT_E2E_BIN, SANDPIT_E2E_RUNSC, SANDPIT_E2E_UPSTREAM_CA,
# SANDPIT_E2E_ORG_BUNDLES and the program variables itself, and does not
# pass SANDPIT_E2E_ORG_PREPARE. With SANDPIT_E2E_MOTO=1, the PATH of the
# run also has the folders of moto_server and aws. The exit code is the
# exit code of the test binary, or 1 when processes of the tests stay after
# the run.
#
# The tests over SSH start the sshd of SANDPIT_E2E_SSHD (for example
# /usr/sbin/sshd) as USER, and run ssh from the PATH of the run. sshd runs
# each command of the tests with the login shell of USER. When
# SANDPIT_E2E_SSHD is set, the script makes sure that USER can run that
# sshd, that ssh is in /usr/local/bin, /usr/bin or /bin, and that the login
# shell of USER is not nologin or false.
#
# With SANDPIT_E2E_KIT_TCK=1, TestKitTCK builds the adapter and kit-tck in
# the repository as USER (see test/e2e/kits_tck_test.go), so USER must be
# able to read the repository. The script then also does these steps:
#
#   - When USER cannot run the go command of GO, it copies the Go toolchain
#     (GOROOT) to DIR/go. The run gets that go command as GO and in PATH,
#     with GOTOOLCHAIN=local and -buildvcs=false in GOFLAGS (the repository
#     belongs to root, so git refuses to read it as USER).
#   - It keeps each KIT_TCK_* variable that is set (also an empty value,
#     for example KIT_TCK_EXAMPLES=), SANDPIT_KIT_TCK_CLAIM, SSL_CERT_FILE
#     and the GOPROXY, GOSUMDB, GOPRIVATE, GONOPROXY and GONOSUMDB
#     variables. It copies the files of KIT_TCK_WAIVERS and SSL_CERT_FILE to
#     DIR when USER cannot read them.
#   - The time limit of the test binary is 13h, not 30m. A -test.timeout
#     TESTFLAG changes it.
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
	if [ -n "${SANDPIT_E2E_ORG:-}" ]; then
		# Only a test build reads SANDPIT_ORG_POLICY_DIR.
		echo "e2e-rootless: make build (a test build, for the organisation policy tests)"
		GOFLAGS="${GOFLAGS:+$GOFLAGS }-tags=e2e" make -C "$REPO" build GO="$GO"
	else
		echo "e2e-rootless: make build"
		make -C "$REPO" build GO="$GO"
	fi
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

# The tests over SSH (test/e2e/sshd_test.go).
if [ -n "${SANDPIT_E2E_SSHD:-}" ]; then
	case "$SANDPIT_E2E_SSHD" in
	/*) ;;
	*) die "SANDPIT_E2E_SSHD must be an absolute path: $SANDPIT_E2E_SSHD" ;;
	esac
	as_user test -x "$SANDPIT_E2E_SSHD" || die "$USER_ARG cannot run $SANDPIT_E2E_SSHD (SANDPIT_E2E_SSHD)"
	as_user sh -c 'command -v ssh' >/dev/null || die "SANDPIT_E2E_SSHD is set, but ssh is not in /usr/local/bin, /usr/bin or /bin"
	shell=$(getent passwd "$TUID" | cut -d: -f7)
	case "$shell" in
	*/nologin | */false) die "the login shell of $USER_ARG is $shell, but sshd runs the commands of the tests with it; give $USER_ARG a shell such as /bin/sh" ;;
	esac
fi

# The kit conformance suites (test/e2e/kits_tck_test.go) run go as USER.
TIMEOUT=30m
GORUN=""
KITVARS=""
if [ "${SANDPIT_E2E_KIT_TCK:-}" = 1 ]; then
	TIMEOUT=13h
	as_user test -r "$REPO/scripts/kit-tck.sh" ||
		die "$USER_ARG cannot read $REPO, but the kit conformance suites build in the repository as $USER_ARG"
	goroot=$("$GO" env GOROOT) || die "cannot find the GOROOT of $GO"
	if as_user test -x "$goroot/bin/go"; then
		GORUN=$goroot/bin
	else
		echo "e2e-rootless: copy the Go toolchain to $DIR/go"
		rm -rf "$DIR/go"
		cp -R "$goroot" "$DIR/go"
		chown -R "$TUID:$TGID" "$DIR/go"
		chmod -R a+rX "$DIR/go"
		GORUN=$DIR/go/bin
	fi
	# copy_readable prints FILE, or the path of a copy in DIR that USER
	# can read.
	copy_readable() {
		if as_user test -r "$1"; then
			printf '%s' "$1"
			return
		fi
		[ -r "$1" ] || die "cannot read $1"
		install -m 0644 -o "$TUID" -g "$TGID" "$1" "$DIR/$2"
		printf '%s' "$DIR/$2"
	}
	if [ -n "${KIT_TCK_WAIVERS:-}" ]; then
		KIT_TCK_WAIVERS=$(copy_readable "$KIT_TCK_WAIVERS" kit-tck-waivers.txt)
	fi
	if [ -n "${SSL_CERT_FILE:-}" ]; then
		SSL_CERT_FILE=$(copy_readable "$SSL_CERT_FILE" ca-bundle.pem)
		KITVARS="SSL_CERT_FILE"
	fi
	# A name has only A-Z, 0-9 and "_". An empty KIT_TCK_* value counts.
	KITVARS="$KITVARS $(env | sed -n 's/^\(KIT_TCK_[A-Z0-9_]*\)=.*/\1/p' | sort -u | tr '\n' ' ')"
	for v in SANDPIT_KIT_TCK_CLAIM GOPROXY GOSUMDB GOPRIVATE GONOPROXY GONOSUMDB; do
		[ -z "$(eval "printf '%s' \"\${$v:-}\"")" ] || KITVARS="$KITVARS $v"
	done
fi

# The tests compile into a folder of root, so that root runs only its own
# copy of the test binary.
echo "e2e-rootless: compile the tests into $DIR/e2e.test"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
(cd "$REPO" && "$GO" test -c -tags e2e -o "$WORK/e2e.test" ./test/e2e)
install -m 0755 -o "$TUID" -g "$TGID" "$WORK/e2e.test" "$DIR/e2e.test"

# The organisation policy bundles. The test does not need runsc, so it
# gets no SANDPIT_E2E_RUNSC: root does not run the copy of runsc in DIR.
ORG=""
if [ -n "${SANDPIT_E2E_ORG:-}" ]; then
	ORG=$DIR-org
	[ ! -L "$ORG" ] || die "$ORG is a symbolic link"
	rm -rf "$ORG"
	echo "e2e-rootless: write the organisation policy bundles to $ORG as root"
	env -i PATH=/usr/local/bin:/usr/bin:/bin "HOME=$WORK" "SANDPIT_E2E_BIN=$DIR/bin" "SANDPIT_E2E_ORG_PREPARE=$ORG" \
		"$WORK/e2e.test" -test.v -test.count=1 -test.run '^TestOrgPrepareBundles$' ||
		die "cannot write the organisation policy bundles to $ORG"
	as_user test -r "$ORG/active/org-policy.yaml" || die "$USER_ARG cannot read $ORG; check the modes of the parent folders of $DIR"
fi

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
# in a value are safe. SET has the names of the variables that the script
# sets.
set -- -test.v -test.count=1 -test.timeout "$TIMEOUT" ${RUN:+-test.run} ${RUN:+"$RUN"} "$@"
set -- "SANDPIT_E2E_BIN=$DIR/bin" "$DIR/e2e.test" "$@"
SET="SANDPIT_E2E_BIN SANDPIT_E2E_UPSTREAM_CA SANDPIT_E2E_RUNSC SANDPIT_E2E_ORG_BUNDLES SANDPIT_E2E_ORG_PREPARE"
for prog in $PROGS; do
	var=SANDPIT_E2E_$(printf '%s' "$prog" | tr 'a-z-' 'A-Z_')
	SET="$SET $var"
	set -- "$var=$DIR/programs/$prog" "$@"
done
[ -z "$CA" ] || set -- "SANDPIT_E2E_UPSTREAM_CA=$CA" "$@"
[ -z "$RUNSC" ] || set -- "SANDPIT_E2E_RUNSC=$RUNSC" "$@"
[ -z "$ORG" ] || set -- "SANDPIT_E2E_ORG_BUNDLES=$ORG" "$@"
# A name has only A-Z, 0-9 and "_", so eval is safe.
for v in $(env | sed -n 's/^\(SANDPIT_E2E_[A-Z0-9_]*\)=.*/\1/p' | sort -u) SANDPIT_TEST_REQUIRE_IPV6 \
	HTTPS_PROXY HTTP_PROXY NO_PROXY https_proxy http_proxy no_proxy; do
	case " $SET " in
	*" $v "*) continue ;;
	esac
	val=$(eval "printf '%s' \"\${$v:-}\"")
	[ -z "$val" ] || set -- "$v=$val" "$@"
done

# The variables of the kit conformance suites. A name has only A-Z, 0-9
# and "_", so eval is safe.
for v in $KITVARS; do
	set -- "$v=$(eval "printf '%s' \"\${$v}\"")" "$@"
done
if [ -n "$GORUN" ]; then
	set -- "GO=$GORUN/go" "GOTOOLCHAIN=local" "GOFLAGS=${GOFLAGS:+$GOFLAGS }-buildvcs=false" "$@"
fi

# TestCredentialHelperAWS with SANDPIT_E2E_MOTO=1 starts moto_server and
# runs aws from PATH.
RUNPATH=$DIR/bin:${GORUN:+$GORUN:}/usr/local/bin:/usr/bin:/bin
if [ "${SANDPIT_E2E_MOTO:-}" = 1 ]; then
	for tool in moto_server aws; do
		p=$(command -v "$tool" 2>/dev/null) || die "SANDPIT_E2E_MOTO=1, but $tool is not in PATH"
		as_user test -x "$p" || die "$USER_ARG cannot run $p"
		RUNPATH=$RUNPATH:$(dirname "$p")
	done
fi

echo "e2e-rootless: run the tests as $USER_ARG (uid $TUID, gid $TGID)"
cd "$DIR"
code=0
setpriv --reuid="$TUID" --regid="$TGID" --init-groups \
	env -i "HOME=$DIR/home" "PATH=$RUNPATH" "$@" || code=$?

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
