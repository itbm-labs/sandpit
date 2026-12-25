#!/bin/sh
# sdk-version.sh writes or checks the version of the TypeScript and Python
# SDKs (sdk/typescript and sdk/python).
#
# Usage:
#   scripts/sdk-version.sh VERSION           write VERSION into the SDK files
#   scripts/sdk-version.sh --print [VERSION] print the npm and the Python form
#   scripts/sdk-version.sh --check [VERSION] check that the SDK files have VERSION
#
# VERSION is a Sandpit version: MAJOR.MINOR.PATCH, with an optional
# pre-release part alpha, beta, rc or dev and an optional number, for
# example 1.2.0, 1.2.0-rc.1 or 0.1.0-dev. A "v" at the start, as in the
# Git tag v1.2.0, has no effect. With no VERSION, --print and
# --check use the default version of the Go code (Version in
# internal/version/version.go). The committed SDK files have that version,
# and make sdk-check runs --check.
#
# npm uses the version as it is, with a dot before the number
# (1.2.0-rc1 gives 1.2.0-rc.1). Python uses the PEP 440 form: 1.2.0-rc.1
# gives 1.2.0rc1, 1.2.0-alpha.2 gives 1.2.0a2, and 0.1.0-dev gives
# 0.1.0.dev0.
#
# The files of each SDK whose folder exists:
#   sdk/typescript/package.json       the "version" of the package
#   sdk/typescript/package-lock.json  the "version" of the package (if the file exists)
#   sdk/typescript/src/version.ts     export const VERSION = "...";
#   sdk/python/pyproject.toml         version = "..." in [project] (if it is there)
#   sdk/python/src/sandpit_sdk/_version.py
#                                     __version__ = "..."
# The script writes version.ts and _version.py completely. In the other
# files, it changes only the version. package.json and package-lock.json
# must have the format of npm (two spaces of indentation).
#
# --print writes two lines for a shell or for $GITHUB_ENV:
#   SDK_NPM_VERSION=1.2.0-rc.1
#   SDK_PYTHON_VERSION=1.2.0rc1
#
# Exit codes: 0 on success, 1 when a check fails or a file is not as
# expected, 2 for bad arguments or a bad version.

set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
ts_dir="$root/sdk/typescript"
py_dir="$root/sdk/python"

die() {
	echo "sdk-version.sh: $*" >&2
	exit 1
}

usage() {
	echo "Usage: scripts/sdk-version.sh VERSION | --print [VERSION] | --check [VERSION]" >&2
	exit 2
}

# default_version prints the Version of internal/version/version.go.
default_version() {
	f="$root/internal/version/version.go"
	[ -f "$f" ] || die "$f does not exist"
	v=$(sed -n 's/^[[:space:]]*Version = "\([^"]*\)"[[:space:]]*$/\1/p' "$f" | head -n 1)
	[ -n "$v" ] || die "$f has no line Version = \"...\""
	printf '%s\n' "$v"
}

# convert sets npm_version and py_version from the Sandpit version $1. A
# "v" before the first digit goes away, as in a Git tag (v1.2.0).
convert() {
	v=$1
	case $v in
	v[0-9]*) v=${v#v} ;;
	esac
	core=${v%%-*}
	pre=
	if [ "$core" != "$v" ]; then
		pre=${v#*-}
	fi
	num='(0|[1-9][0-9]*)'
	if ! printf '%s\n' "$core" | grep -Eqx "$num\\.$num\\.$num"; then
		echo "sdk-version.sh: the version \"$v\" is not MAJOR.MINOR.PATCH with an optional pre-release part, for example 1.2.0 or 1.2.0-rc.1" >&2
		exit 2
	fi
	if [ -z "$pre" ]; then
		npm_version=$core
		py_version=$core
		return
	fi
	if ! printf '%s\n' "$pre" | grep -Eqx "(alpha|beta|rc|dev)(\\.?$num)?"; then
		echo "sdk-version.sh: the pre-release part \"$pre\" of \"$v\" must be alpha, beta, rc or dev, with an optional number, for example rc.1" >&2
		exit 2
	fi
	word=$(printf '%s\n' "$pre" | sed 's/[.0-9]*$//')
	n=$(printf '%s\n' "$pre" | sed 's/^[a-z]*\.\{0,1\}//')
	if [ -n "$n" ]; then
		npm_version="$core-$word.$n"
	else
		npm_version="$core-$word"
	fi
	case $word in
	alpha) py_version="${core}a${n:-0}" ;;
	beta) py_version="${core}b${n:-0}" ;;
	rc) py_version="${core}rc${n:-0}" ;;
	dev) py_version="${core}.dev${n:-0}" ;;
	esac
}

# replace_file runs awk with the program $2 and the variable v=$3 on the
# file $1, and replaces the content of the file with the output. awk exits
# with 3 when it does not find the version.
replace_file() {
	tmp="$1.sdk-version.$$"
	if ! awk -v v="$3" "$2" "$1" >"$tmp"; then
		rm -f "$tmp"
		die "$1 has no version in the expected place"
	fi
	cat "$tmp" >"$1"
	rm -f "$tmp"
}

# The awk programs. Each one changes the version and exits with 3 when it
# does not find it. The package.json version is the first key with two
# spaces of indentation. package-lock.json has the version twice: at the
# top, and in the entry "" of "packages".
# shellcheck disable=SC2016 # awk programs, not shell expansions.
awk_package='
!done && /^  "version": "[^"]*"/ { sub(/"version": "[^"]*"/, "\"version\": \"" v "\""); done = 1 }
{ print }
END { if (!done) exit 3 }'
awk_lock='
!top && /^  "version": "[^"]*"/ { sub(/"version": "[^"]*"/, "\"version\": \"" v "\""); top = 1 }
/^    "": \{$/ { root = 1 }
root && /^      "version": "[^"]*"/ { sub(/"version": "[^"]*"/, "\"version\": \"" v "\""); root = 0; pkg = 1 }
root && /^    \}/ { root = 0 }
{ print }
END { if (!top || !pkg) exit 3 }'
# shellcheck disable=SC2016 # an awk program, not shell expansions.
awk_pyproject='
/^[[:space:]]*\[/ { project = ($0 ~ /^[[:space:]]*\[project\][[:space:]]*(#.*)?$/) }
project && !done && /^version[[:space:]]*=[[:space:]]*"[^"]*"/ { sub(/"[^"]*"/, "\"" v "\""); done = 1 }
{ print }'

# The awk programs that print the versions of a file.
# shellcheck disable=SC2016 # awk programs, not shell expansions.
awk_lock_get='
!top && /^  "version": "[^"]*"/ { s = $0; sub(/^  "version": "/, "", s); sub(/".*/, "", s); print s; top = 1 }
/^    "": \{$/ { root = 1 }
root && /^      "version": "[^"]*"/ { s = $0; sub(/^      "version": "/, "", s); sub(/".*/, "", s); print s; root = 0 }
root && /^    \}/ { root = 0 }'
# shellcheck disable=SC2016 # an awk program, not shell expansions.
awk_pyproject_get='
/^[[:space:]]*\[/ { project = ($0 ~ /^[[:space:]]*\[project\][[:space:]]*(#.*)?$/) }
project && /^version[[:space:]]*=[[:space:]]*"[^"]*"/ { s = $0; sub(/^[^"]*"/, "", s); sub(/".*/, "", s); print s; exit }'

# write_text writes the text $2 to the file $1.
write_text() {
	mkdir -p "$(dirname "$1")"
	printf '%s\n' "$2" >"$1.sdk-version.$$"
	mv -f "$1.sdk-version.$$" "$1"
}

ts_version_text() {
	printf '%s\n%s' "// Code generated by scripts/sdk-version.sh. DO NOT EDIT." "export const VERSION = \"$1\";"
}

py_version_text() {
	printf '%s\n%s' "# Code generated by scripts/sdk-version.sh. DO NOT EDIT." "__version__ = \"$1\""
}

# write_versions writes the versions into the files of each SDK.
write_versions() {
	found=
	if [ -f "$ts_dir/package.json" ]; then
		found=1
		replace_file "$ts_dir/package.json" "$awk_package" "$npm_version"
		if [ -f "$ts_dir/package-lock.json" ]; then
			replace_file "$ts_dir/package-lock.json" "$awk_lock" "$npm_version"
		fi
		write_text "$ts_dir/src/version.ts" "$(ts_version_text "$npm_version")"
		echo "sdk/typescript: version $npm_version"
	fi
	if [ -f "$py_dir/pyproject.toml" ]; then
		found=1
		replace_file "$py_dir/pyproject.toml" "$awk_pyproject" "$py_version"
		write_text "$py_dir/src/sandpit_sdk/_version.py" "$(py_version_text "$py_version")"
		echo "sdk/python: version $py_version"
	fi
	if [ -z "$found" ]; then
		echo "sdk-version.sh: no SDK folder has a package.json or a pyproject.toml, so the script changed no file"
	fi
}

# check_value records a failure when the version $2 of the file $1 is not
# $3.
check_value() {
	if [ "$2" != "$3" ]; then
		echo "sdk-version.sh: ${1#"$root"/} has the version \"$2\"; it must be \"$3\"" >&2
		failed=1
	fi
}

# check_versions checks the versions in the files of each SDK.
check_versions() {
	failed=
	found=
	if [ -f "$ts_dir/package.json" ]; then
		found=1
		f="$ts_dir/package.json"
		check_value "$f" "$(sed -n 's/^  "version": "\([^"]*\)".*/\1/p' "$f" | head -n 1)" "$npm_version"
		f="$ts_dir/package-lock.json"
		if [ -f "$f" ]; then
			got=$(awk "$awk_lock_get" "$f")
			check_value "$f" "$(printf '%s\n' "$got" | sed -n 1p)" "$npm_version"
			check_value "$f (packages \"\")" "$(printf '%s\n' "$got" | sed -n 2p)" "$npm_version"
		fi
		f="$ts_dir/src/version.ts"
		if [ ! -f "$f" ] || [ "$(cat "$f")" != "$(ts_version_text "$npm_version")" ]; then
			echo "sdk-version.sh: sdk/typescript/src/version.ts does not exist or does not have the version \"$npm_version\"" >&2
			failed=1
		fi
	fi
	if [ -f "$py_dir/pyproject.toml" ]; then
		found=1
		f="$py_dir/pyproject.toml"
		got=$(awk "$awk_pyproject_get" "$f")
		if [ -n "$got" ]; then
			check_value "$f" "$got" "$py_version"
		fi
		f="$py_dir/src/sandpit_sdk/_version.py"
		if [ ! -f "$f" ] || [ "$(cat "$f")" != "$(py_version_text "$py_version")" ]; then
			echo "sdk-version.sh: sdk/python/src/sandpit_sdk/_version.py does not exist or does not have the version \"$py_version\"" >&2
			failed=1
		fi
	fi
	if [ -z "$found" ]; then
		echo "sdk-version.sh: no SDK folder has a package.json or a pyproject.toml, so there is nothing to check"
		return
	fi
	if [ -n "$failed" ]; then
		echo "sdk-version.sh: to correct the files, run: scripts/sdk-version.sh $version" >&2
		exit 1
	fi
	echo "sdk-version.sh: the SDK files have the version $version (npm $npm_version, Python $py_version)"
}

[ $# -ge 1 ] || usage
mode='write'
case $1 in
--print | --check)
	mode=${1#--}
	shift
	[ $# -le 1 ] || usage
	if [ $# -eq 1 ]; then
		version=$1
	else
		version=$(default_version)
	fi
	;;
-*)
	usage
	;;
*)
	[ $# -eq 1 ] || usage
	version=$1
	;;
esac
convert "$version"

case $mode in
print)
	echo "SDK_NPM_VERSION=$npm_version"
	echo "SDK_PYTHON_VERSION=$py_version"
	;;
check)
	check_versions
	;;
write)
	write_versions
	;;
esac
