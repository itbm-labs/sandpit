#!/bin/sh
# kit-tck.sh runs the conformance suites of the Docker Sandbox Kit
# Specification (kit-tck) against Sandpit.
#
# Usage:
#   scripts/kit-tck.sh [-o DIR] runtime
#   scripts/kit-tck.sh [-o DIR] validate
#   scripts/kit-tck.sh drift
#
# runtime runs "kit-tck runtime" with the adapter of Sandpit
# (test/kittck/adapter). The adapter makes each sandbox of the suite with
# the sandpit CLI, on the daemon that the environment selects
# (SANDPIT_HOST, or the SANDPIT_*_DIR folders of a local daemon). The
# script writes the JSON report to DIR/runtime.json. Then "kit-tck-adapter
# check-report" reads it. The script fails when a check failed and the
# waiver file does not name it.
#
# validate builds kit folders with "sandpit kit build --layout" and runs
# "kit-tck validate" on each OCI layout. The kits are the test kits of the
# suite (KIT_TCK_KITS) and the examples of the specification
# (KIT_TCK_EXAMPLES). The script fails when one kit does not conform.
#
# drift prints the pinned version and the latest version of the
# specification module. It fails when they are not the same.
#
# The script does these steps for runtime and validate:
#
#   1. It builds the adapter to DIR/bin/kit-tck-adapter.
#   2. It builds kit-tck at KIT_TCK_VERSION to DIR/bin/kit-tck. For the
#      version of go.mod, it builds in the module of Sandpit. For another
#      version, it builds in a temporary module, which needs the network.
#   3. It runs the suite.
#
# Environment:
#   GO                 the go command (default go).
#   KIT_TCK_VERSION    the version of the specification module (default: the
#                      version in go.mod).
#   KIT_TCK_TIMEOUT    the time limit of the runtime suite (default 9h).
#   KIT_TCK_WAIVERS    the waiver file of check-report (default
#                      test/kittck/adapter/waivers.txt). An empty value
#                      uses no waivers. When the variable is not set and
#                      the script runs as a user that is not root and does
#                      not have the UID 1000, the default also has the
#                      lines of test/kittck/adapter/waivers-rootless.txt:
#                      the daemon of the user runs the agent with the UID
#                      of the user.
#   KIT_TCK_KITS       the fixture kits of the suite for validate (default
#                      "workload egress").
#   KIT_TCK_EXAMPLES   the example kits of the specification for validate
#                      (default "claude codex"). An empty value builds no
#                      example.
#   SANDPIT            the sandpit program (default bin/sandpit, else
#                      sandpit in PATH).
#   SANDPIT_KIT_TCK_BASE, SANDPIT_KIT_TCK_CLAIM
#                      go to the adapter (see test/kittck/adapter). The
#                      base is also the --base of validate.
#
# DIR is the output folder (default .cache/kit-tck in the repository). The
# script removes the state folder of the adapter (DIR/state) at the start
# of runtime.

set -eu

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
OUT="$ROOT/.cache/kit-tck"
GO=${GO:-go}
MODULE=github.com/docker/sandbox-kit-spec/v3

die() {
	echo "kit-tck: $*" >&2
	exit 1
}

usage() {
	echo "usage: $0 [-o DIR] runtime|validate|drift" >&2
	exit 2
}

while getopts "o:h" opt; do
	case "$opt" in
	o) OUT=$OPTARG ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -eq 1 ] || usage
MODE=$1
case "$MODE" in
runtime | validate | drift) ;;
*) usage ;;
esac

command -v "$GO" >/dev/null 2>&1 || die "$GO is not installed (or not in PATH)"
PINNED=$(cd "$ROOT" && "$GO" list -m -f '{{.Version}}' "$MODULE") || die "cannot read the version of $MODULE in go.mod"
VERSION=${KIT_TCK_VERSION:-$PINNED}

if [ "$MODE" = drift ]; then
	latest=$(cd "$ROOT" && GOFLAGS=-mod=mod "$GO" list -m -f '{{.Version}}' "$MODULE@latest") ||
		die "cannot find the latest version of $MODULE"
	echo "pinned: $PINNED"
	echo "latest: $latest"
	if [ "$latest" != "$PINNED" ]; then
		echo "kit-tck: a new version of the specification is out. Update go.mod, KIT_TCK_VERSION and docs/kits.md, then run make kit-tck and make kit-tck-validate." >&2
		exit 1
	fi
	exit 0
fi

case "$OUT" in
/*) ;;
*) OUT="$(pwd)/$OUT" ;;
esac
mkdir -p "$OUT/bin"
BIN="$OUT/bin"

if [ -z "${SANDPIT:-}" ]; then
	if [ -x "$ROOT/bin/sandpit" ]; then
		SANDPIT="$ROOT/bin/sandpit"
	else
		SANDPIT=$(command -v sandpit) || die "cannot find sandpit: run make build, or set SANDPIT"
	fi
fi
[ -x "$SANDPIT" ] || die "$SANDPIT is not a program"

echo "kit-tck: building the adapter"
(cd "$ROOT" && "$GO" build -o "$BIN/kit-tck-adapter" ./test/kittck/adapter)

echo "kit-tck: building kit-tck $VERSION"
if [ "$VERSION" = "$PINNED" ]; then
	(cd "$ROOT" && "$GO" build -o "$BIN/kit-tck" "$MODULE/cmd/kit-tck")
else
	# go install MODULE@VERSION refuses the module, because its go.mod
	# has a replace directive. A temporary module gets the version.
	src="$OUT/kit-tck-src"
	rm -rf "$src"
	mkdir -p "$src"
	(
		cd "$src" &&
			"$GO" mod init sandpit.invalid/kit-tck-build >/dev/null 2>&1 &&
			GOFLAGS=-mod=mod "$GO" get "$MODULE@$VERSION" &&
			GOFLAGS=-mod=mod "$GO" build -o "$BIN/kit-tck" "$MODULE/cmd/kit-tck"
	) || die "cannot build kit-tck $VERSION"
fi

if [ "$MODE" = runtime ]; then
	waivers=${KIT_TCK_WAIVERS-$ROOT/test/kittck/adapter/waivers.txt}
	uid=$(id -u)
	if [ -z "${KIT_TCK_WAIVERS+set}" ] && [ "$uid" -ne 0 ] && [ "$uid" -ne 1000 ]; then
		waivers="$OUT/waivers.txt"
		cat "$ROOT/test/kittck/adapter/waivers.txt" "$ROOT/test/kittck/adapter/waivers-rootless.txt" >"$waivers"
	fi
	rm -rf "$OUT/state"
	mkdir -p "$OUT/state"
	chmod 700 "$OUT/state"
	report="$OUT/runtime.json"
	rm -f "$report"
	echo "kit-tck: running the runtime suite (this takes a long time)"
	set +e
	SANDPIT_KIT_TCK_SANDPIT="$SANDPIT" SANDPIT_KIT_TCK_STATE="$OUT/state" \
		"$BIN/kit-tck" runtime --adapter "$BIN/kit-tck-adapter" --format json \
		--timeout "${KIT_TCK_TIMEOUT:-9h}" >"$report"
	code=$?
	set -e
	# kit-tck exits with 1 when the runtime does not conform. The report
	# then has the failures, and check-report judges them with the
	# waivers. With no report, the run itself failed.
	[ -s "$report" ] || die "kit-tck runtime wrote no report (exit code $code)"
	if [ -n "$waivers" ]; then
		"$BIN/kit-tck-adapter" check-report --waivers "$waivers" "$report"
	else
		"$BIN/kit-tck-adapter" check-report "$report"
	fi
	exit $?
fi

# validate
moddir=$(cd "$ROOT" && "$GO" mod download -json "$MODULE@$VERSION" |
	sed -n 's/^[[:space:]]*"Dir": "\(.*\)",$/\1/p')
[ -d "$moddir" ] || die "cannot find the folder of $MODULE@$VERSION"
fixtures="$moddir/tck/sandbox/testdata/fixtures"
examples="$moddir/examples"
kits=""
for k in ${KIT_TCK_KITS-workload egress}; do
	[ -d "$fixtures/$k" ] || die "the suite has no fixture kit $k"
	kits="$kits $fixtures/$k"
done
for k in ${KIT_TCK_EXAMPLES-claude codex}; do
	[ -d "$examples/$k" ] || die "the specification has no example kit $k"
	kits="$kits $examples/$k"
done
[ -n "$kits" ] || die "no kit to validate: set KIT_TCK_KITS or KIT_TCK_EXAMPLES"

failed=""
for dir in $kits; do
	name=$(basename "$dir")
	layout="$OUT/layouts/$name"
	tag="sandpit.invalid/kit-tck/$name:validate"
	rm -rf "$layout"
	mkdir -p "$OUT/layouts"
	echo "kit-tck: building $name"
	set -- --no-input kit build -t "$tag" --layout "$layout"
	if [ -n "${SANDPIT_KIT_TCK_BASE:-}" ]; then
		set -- "$@" --base "$SANDPIT_KIT_TCK_BASE"
	fi
	if ! "$SANDPIT" "$@" "$dir"; then
		echo "kit-tck: cannot build $name" >&2
		failed="$failed $name"
		continue
	fi
	# sandpit kit build names the kit in the layout with the reference
	# of -t (the annotation org.opencontainers.image.ref.name of the
	# entry in index.json). kit-tck finds the kit by this name.
	echo "kit-tck: validating $name ($tag)"
	if ! "$BIN/kit-tck" validate --layout "$layout" "$tag"; then
		failed="$failed $name"
	fi
done
if [ -n "$failed" ]; then
	die "these kits do not conform or did not build:$failed"
fi
echo "kit-tck: all kits conform"
