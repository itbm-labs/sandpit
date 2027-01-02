#!/bin/sh
# release-check.sh checks that the version and the documentation are ready
# for a release. The release packages contain README.md and docs/, so a
# wrong sentence there stays on the computers of the users.
#
# Usage:
#   scripts/release-check.sh [--sdk] VERSION
#
# VERSION is the version of the tag, for example 0.1.0 or v0.2.0-rc.1. The
# script checks these things:
#
#   - VERSION is a semantic version (MAJOR.MINOR.PATCH with optional
#     pre-release and build metadata).
#   - No Markdown or YAML file of the repository says that there is no
#     release yet. A pre-release can have this text, because users do not get
#     it by default.
#   - With --sdk: no file says that the SDK packages are not on npm or PyPI.
#     The release workflow uses --sdk when its SDK jobs are on.
#
# The exit code is 0 when all is ready, 1 when a check fails, and 2 for bad
# arguments.

set -eu

usage() {
	echo "usage: scripts/release-check.sh [--sdk] VERSION" >&2
	exit 2
}

sdk=
if [ "${1-}" = --sdk ]; then
	sdk=1
	shift
fi
[ "$#" -eq 1 ] || usage
version=${1#v}
num='(0|[1-9][0-9]*)'
if ! printf '%s\n' "$version" | grep -Eqx "$num\\.$num\\.$num(-[0-9A-Za-z.-]+)?(\\+[0-9A-Za-z.-]+)?"; then
	echo "release-check: \"$1\" is not a version, for example 0.1.0 or v0.2.0-rc.1" >&2
	exit 2
fi
top=$(git rev-parse --show-toplevel)
cd "$top"

failed=

# find_text prints FILE:LINE: TEXT for each place that matches the extended
# regular expression $1. The expression is in lower case. A text can start on
# one line and end on the next one: the script then prints the second line.
# The page about releases tells about this script, so it does not count.
find_text() {
	# shellcheck disable=SC2016 # an awk program, not shell expansions.
	git ls-files -z -- '*.md' '*.yml' '*.yaml' ':!docs/dev/releasing.md' |
		xargs -0 awk -v re="$1" '
		FNR == 1 { before = "" }
		{
			line = tolower($0)
			gsub(/^[ \t>#]+|[ \t]+$/, "", line)
			if (line ~ re || (before !~ re && (before " " line) ~ re))
				print FILENAME ":" FNR ": " $0
			before = line
		}' /dev/null
}

# check fails with the message $2 when a file has a text that matches $1.
check() {
	found=$(find_text "$1") || {
		echo "release-check: cannot read the files of the repository" >&2
		exit 1
	}
	if [ -n "$found" ]; then
		failed=1
		printf '%s\n%s\n\n' "$2" "$found" >&2
	fi
}

case ${version%%+*} in
*-*) ;;
*)
	check 'no (final )?release yet|first release (is|will|has)|(until|before|after) the first release' \
		"These texts say that there is no release. Change them before you publish the release v$version:"
	;;
esac
if [ -n "$sdk" ]; then
	check 'not (yet )?on (npm|pypi)|not published yet|npm and pypi packages .*not published' \
		"These texts say that the SDK packages are not published. Change them before you publish the release v$version:"
fi

if [ -n "$failed" ]; then
	exit 1
fi
echo "release-check: the documentation is ready for the version $version"
