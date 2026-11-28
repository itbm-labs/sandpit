#!/bin/sh
# fuzz.sh runs each Go fuzz target (func FuzzXxx) of the module for a short
# time. Go can fuzz only one target at a time, so the script runs one
# "go test -fuzz" command for each target.
#
# Usage:
#   scripts/fuzz.sh [PACKAGE_DIR]...
#
# With no argument, the script finds all fuzz targets in the module, except
# in test/e2e. The end-to-end tests use the e2e build tag.
#
# Environment:
#   FUZZTIME   the time for each target, for example 10s or 1m (default 10s)
#   GO         the go command (default go)

set -eu

FUZZTIME="${FUZZTIME:-10s}"
GO="${GO:-go}"

cd "$(dirname "$0")/.."

if [ "$#" -gt 0 ]; then
	dirs="$*"
else
	dirs=$(grep -rlE --include='*_test.go' '^func Fuzz[A-Za-z0-9_]*\(' . 2>/dev/null |
		grep -v '^\./test/e2e/' | xargs -r -n1 dirname | sort -u)
fi

if [ -z "$dirs" ]; then
	echo "fuzz: no fuzz targets found"
	exit 0
fi

failed=0
count=0
for dir in $dirs; do
	case "$dir" in
	./*) pkg=$dir ;;
	*) pkg=./$dir ;;
	esac
	names=$(grep -hoE '^func Fuzz[A-Za-z0-9_]*\(' "$pkg"/*_test.go | sed -e 's/^func //' -e 's/($//' | sort -u)
	for name in $names; do
		count=$((count + 1))
		echo "fuzz: $pkg $name for $FUZZTIME"
		if ! "$GO" test -run='^$' -fuzz="^${name}\$" -fuzztime="$FUZZTIME" "$pkg"; then
			echo "fuzz: FAIL $pkg $name" >&2
			failed=$((failed + 1))
		fi
	done
done

echo "fuzz: $count targets, $failed failed"
[ "$failed" -eq 0 ]
