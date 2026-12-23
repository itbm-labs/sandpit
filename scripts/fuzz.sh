#!/bin/sh
# fuzz.sh runs each Go fuzz target (func FuzzXxx) of the module for a short
# time. Go can fuzz only one target at a time, so the script runs one
# "go test -fuzz" command for each target.
#
# Usage:
#   scripts/fuzz.sh [PACKAGE_DIR]...
#
# With no argument, the script finds all fuzz targets in the module and in
# the nested desktop module, except in test/e2e and desktop/test/e2e. The
# end-to-end tests use a build tag. The script skips node_modules folders.
# It runs a target in desktop/ with "go test -C desktop", because desktop/
# is a separate Go module.
#
# Environment:
#   FUZZTIME   the time for each target, for example 10s or 1m (default 10s)
#   FUZZSHARD  a part of the targets, for example 2/4 for the second of
#              four parts (default 1/1, all targets). CI runs the parts at
#              the same time.
#   GO         the go command (default go)

set -eu

FUZZTIME="${FUZZTIME:-10s}"
GO="${GO:-go}"
FUZZSHARD="${FUZZSHARD:-1/1}"
shard=${FUZZSHARD%/*}
shards=${FUZZSHARD#*/}
if ! [ "$shard" -ge 1 ] 2>/dev/null || ! [ "$shard" -le "$shards" ] 2>/dev/null; then
	echo "fuzz: FUZZSHARD must be PART/PARTS, for example 2/4, not $FUZZSHARD" >&2
	exit 2
fi

cd "$(dirname "$0")/.."

if [ "$#" -gt 0 ]; then
	dirs="$*"
else
	dirs=$(grep -rlE --include='*_test.go' --exclude-dir=node_modules '^func Fuzz[A-Za-z0-9_]*\(' . 2>/dev/null |
		grep -v -e '^\./test/e2e/' -e '^\./desktop/test/e2e/' | xargs -r -n1 dirname | sort -u)
fi

if [ -z "$dirs" ]; then
	echo "fuzz: no fuzz targets found"
	exit 0
fi

failed=0
count=0
seen=0
for dir in $dirs; do
	case "$dir" in
	./*) pkg=$dir ;;
	*) pkg=./$dir ;;
	esac
	names=$(grep -hoE '^func Fuzz[A-Za-z0-9_]*\(' "$pkg"/*_test.go | sed -e 's/^func //' -e 's/($//' | sort -u)
	for name in $names; do
		seen=$((seen + 1))
		if [ $((seen % shards)) -ne $((shard % shards)) ]; then
			continue
		fi
		count=$((count + 1))
		echo "fuzz: $pkg $name for $FUZZTIME"
		case "$pkg" in
		./desktop/*) set -- -C desktop "./${pkg#./desktop/}" ;;
		*) set -- "$pkg" ;;
		esac
		# -C must be the first flag of go test. Go reads the flags after
		# the package too.
		if ! "$GO" test "$@" -run='^$' -fuzz="^${name}\$" -fuzztime="$FUZZTIME"; then
			echo "fuzz: FAIL $pkg $name" >&2
			failed=$((failed + 1))
		fi
	done
done

echo "fuzz: $count of $seen targets, $failed failed"
[ "$failed" -eq 0 ]
