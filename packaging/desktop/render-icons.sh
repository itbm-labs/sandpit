#!/bin/sh
# render-icons.sh makes the PNG icons of the desktop app from
# packaging/desktop/icons/sandpit.svg. Run it after a change of the SVG
# file, and commit the PNG files.
#
# Usage: packaging/desktop/render-icons.sh
#
# The script needs rsvg-convert (the Debian and Ubuntu package
# librsvg2-bin). It writes icons/sandpit-<size>.png for each size. The
# Linux packages use the sizes from 16 to 512 pixels (the hicolor icon
# theme). The macOS app uses the sizes 16, 32, 64, 128, 256, 512 and 1024
# (packaging/macos/make-dmg.sh).
set -eu

dir="$(cd "$(dirname "$0")" && pwd)/icons"
command -v rsvg-convert >/dev/null 2>&1 ||
	{ echo "error: rsvg-convert is not installed; install librsvg2-bin" >&2; exit 1; }

for size in 16 24 32 48 64 128 256 512 1024; do
	out="$dir/sandpit-$size.png"
	rsvg-convert -w "$size" -h "$size" -o "$out.new" "$dir/sandpit.svg"
	mv -f "$out.new" "$out"
	echo "$out"
done
