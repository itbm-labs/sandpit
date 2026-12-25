#!/bin/sh
# release-notes.sh prints the section of CHANGELOG.md for a version. The
# release workflow gives this text to GoReleaser as the release notes.
#
# Usage:
#   scripts/release-notes.sh VERSION
#
# VERSION is MAJOR.MINOR.PATCH with an optional pre-release part, for example
# 0.1.0 or 0.2.0-rc.1. A "v" at the start, as in a Git tag, has no effect.
# A final release needs a section with its version and its date:
#
#   ## [0.1.0] - 2026-01-31
#
# A pre-release with no section of its own gets the section Unreleased.
#
# A relative link does not work on the page of a GitHub release. The script
# changes it to a link to the file at the tag of the release.
#
# The exit code is 0 on success, 1 when the changelog has no such section or
# an empty one, and 2 for bad arguments.

set -eu

if [ "$#" -ne 1 ]; then
	echo "usage: scripts/release-notes.sh VERSION" >&2
	exit 2
fi
version=${1#v}
num='(0|[1-9][0-9]*)'
if ! printf '%s\n' "$version" | grep -Eqx "$num\\.$num\\.$num(-[0-9A-Za-z.-]+)?(\\+[0-9A-Za-z.-]+)?"; then
	echo "release-notes: \"$1\" is not a version, for example 0.1.0 or v0.2.0-rc.1" >&2
	exit 2
fi
top=$(git rev-parse --show-toplevel)
cd "$top"

# section prints the lines below the heading of the version $1, with no link
# definitions. awk exits with 3 when the section does not exist or has only
# headings. The section of a version must have a date.
section() {
	awk -v name="[$1]" '
	/^## / {
		on = 0
		if ($2 == name && (name == "[Unreleased]" ||
			(NF == 4 && $3 == "-" && $4 ~ /^[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]$/)))
			on = 1
		next
	}
	!on || /^\[[^]]+\]: / { next }
	/[^ \t]/ { start = 1 }
	/[^ \t]/ && !/^#/ { text = 1 }
	start { print }
	END { if (!text) exit 3 }' CHANGELOG.md
}

notes=$(section "$version") || notes=
hint="Change the heading \"## [Unreleased]\" to \"## [$version] - YYYY-MM-DD\", with the date of the release."
case ${version%%+*} in
*-*)
	hint="Write the changes into the section \"## [Unreleased]\"."
	[ -n "$notes" ] || notes=$(section Unreleased) || notes=
	;;
esac
if [ -z "$notes" ]; then
	echo "release-notes: CHANGELOG.md has no text for the version $version. $hint" >&2
	exit 1
fi
url="https://github.com/itbm-labs/sandpit/blob/v$version/"
printf '%s\n' "$notes" | sed "s|](\\([^):#][^):]*\\))|](${url}\\1)|g"
