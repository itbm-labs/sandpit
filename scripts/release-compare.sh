#!/bin/sh
# release-compare.sh compares two builds of the same release, for example the
# published files of a release with your own build of it
# (scripts/release-dry-run.sh -c -r FOLDER).
#
# Usage:
#   scripts/release-compare.sh PUBLISHED BUILT
#
# Each folder has a file checksums.txt. The script reads the SHA-256 of each
# file from it, and checks the files that the folder has. Each file of BUILT
# must be the same in PUBLISHED. When a tarball or a package is not the same,
# the script names the files in it that differ. For that, both folders must
# have the file, and bsdtar (libarchive-tools) must be installed.
#
# A published .rpm package can have a signature, and your build has no key to
# make it. The script compares the packages without their signature header, and
# their SBOMs without the SHA-256 of the package.
#
# Files that only PUBLISHED has are not an error: your build has no files for
# macOS and Windows and no desktop app.
#
# The exit code is 0 when all files are the same, 1 when a file differs, and 2
# for bad arguments.

set -eu

if [ "$#" -ne 2 ] || [ ! -f "$1/checksums.txt" ] || [ ! -f "$2/checksums.txt" ]; then
	echo "usage: scripts/release-compare.sh PUBLISHED BUILT (two folders with a file checksums.txt)" >&2
	exit 2
fi
published=$(cd "$1" && pwd)
built=$(cd "$2" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

for dir in "$published" "$built"; do
	[ -s "$dir/checksums.txt" ] || {
		echo "release-compare: $dir/checksums.txt is empty" >&2
		exit 1
	}
	# With no file of the list in the folder, sha256sum gives an error, but
	# the list is sufficient to compare.
	(cd "$dir" && LC_ALL=C sha256sum --ignore-missing --quiet -c checksums.txt >"$work/failed" 2>/dev/null) || :
	if [ -s "$work/failed" ]; then
		cat "$work/failed" >&2
		echo "release-compare: the files in $dir do not agree with its checksums.txt" >&2
		exit 1
	fi
done

# sum_of prints the SHA-256 of the file $2 in the list $1.
sum_of() {
	awk -v f="$2" '$2 == f || $2 == "*" f { print $1; exit }' "$1"
}

# content writes the names, the modes, the times and the SHA-256 of the files in
# the archive $1 to the file $2. A folder has no time in the list: a folder that
# is not in the archive gets the time of the extraction.
content() {
	rm -rf "$work/x"
	mkdir "$work/x"
	case "$1" in
	*.deb)
		mkdir "$work/x/DEBIAN"
		bsdtar -xOf "$1" 'data.tar*' | bsdtar -xf - -C "$work/x"
		bsdtar -xOf "$1" 'control.tar*' | bsdtar -xf - -C "$work/x/DEBIAN"
		;;
	*) bsdtar -xf "$1" -C "$work/x" ;;
	esac
	(cd "$work/x" && find . -type f -exec sha256sum {} + | sort -k2 &&
		find . -type d -exec stat -c 'mode %A  %n' {} + | sort -k3 &&
		find . ! -type d -exec stat -c 'mode %A %Y  %n' {} + | sort -k4) >"$2"
	chmod -R u+w "$work/x"
}

# unsigned_rpm prints the SHA-256 of the .rpm package $1 without its lead and
# its signature header. The signature header starts after the 96 bytes of the
# lead. It has 16 bytes with the number of its entries (16 bytes for each) and
# the size of its data, and it ends at a multiple of 8 bytes.
unsigned_rpm() {
	numbers=$(od -An -v -tu1 -j 96 -N 16 "$1" | tr -s ' \n' ' ')
	# shellcheck disable=SC2086 # 16 numbers.
	set -- "$1" $numbers
	if [ "$#" -ne 17 ] || [ "$2 $3 $4" != "142 173 232" ]; then
		echo "$1 is not an .rpm package"
		return
	fi
	entries=$((${10} * 16777216 + ${11} * 65536 + ${12} * 256 + ${13}))
	size=$((${14} * 16777216 + ${15} * 65536 + ${16} * 256 + ${17}))
	tail -c "+$((96 + (16 + entries * 16 + size + 7) / 8 * 8 + 1))" "$1" | sha256sum
}

# unsigned_sbom prints the SBOM $2 in the folder $1 without the SHA-256 of its
# package.
unsigned_sbom() {
	sum=$(sum_of "$1/checksums.txt" "${2%.sbom.json}")
	sed "s/${sum:-no package}/SHA-256/g" "$1/$2"
}

same=0 different=0
while read -r sum name; do
	name=${name#\*}
	other=$(sum_of "$published/checksums.txt" "$name")
	if [ "$sum" = "$other" ]; then
		same=$((same + 1))
		echo "same       $name"
		continue
	fi
	case "$name" in
	*.rpm)
		if [ -f "$published/$name" ] && [ -f "$built/$name" ] &&
			[ "$(unsigned_rpm "$published/$name")" = "$(unsigned_rpm "$built/$name")" ]; then
			same=$((same + 1))
			echo "same       $name (without the signature)"
			continue
		fi
		;;
	*.rpm.sbom.json)
		if [ -f "$published/$name" ] && [ -f "$built/$name" ] &&
			[ "$(unsigned_sbom "$published" "$name")" = "$(unsigned_sbom "$built" "$name")" ]; then
			same=$((same + 1))
			echo "same       $name (without the signature of the package)"
			continue
		fi
		;;
	esac
	different=$((different + 1))
	if [ -z "$other" ]; then
		echo "NEW        $name is only in $built"
		continue
	fi
	echo "DIFFERENT  $name"
	case "$name" in
	*.tar.gz | *.deb | *.rpm)
		if [ -f "$published/$name" ] && [ -f "$built/$name" ] && command -v bsdtar >/dev/null 2>&1; then
			content "$published/$name" "$work/a"
			content "$built/$name" "$work/b"
			if cmp -s "$work/a" "$work/b"; then
				echo "             the files in it are the same, but their order or the data of the archive differs"
			else
				diff "$work/a" "$work/b" | sed -n 's/^[<>] .* \{1,2\}\.\//             /p' | sort -u
			fi
		fi
		;;
	*.json)
		[ ! -f "$published/$name" ] || [ ! -f "$built/$name" ] || diff "$published/$name" "$built/$name" | head -n 20 || :
		;;
	esac
done <"$built/checksums.txt"
while read -r sum name; do
	name=${name#\*}
	[ -n "$(sum_of "$built/checksums.txt" "$name")" ] || echo "not built  $name"
done <"$published/checksums.txt"

if [ "$different" -ne 0 ]; then
	echo "release-compare: $different files are different, and $same files are the same" >&2
	exit 1
fi
echo "release-compare: all $same files are the same"
