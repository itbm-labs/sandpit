#!/bin/sh
# make-dmg.sh makes the macOS desktop app of Sandpit: the app bundle
# Sandpit.app, the update archive of the app and the disk image (.dmg).
# It runs on macOS. The release job (.github/workflows/release.yml) and
# the desktop-macos job (.github/workflows/desktop.yml) run it.
#
# Usage:
#   packaging/macos/make-dmg.sh app -v VERSION -b BINDIR [-g GUESTDIR]
#       [-a ARCH] [-s IDENTITY] [-k KEYCHAIN] OUTDIR
#   packaging/macos/make-dmg.sh dmg -v VERSION [-a ARCH] [-s IDENTITY]
#       [-k KEYCHAIN] OUTDIR
#
# "app" makes OUTDIR/Sandpit.app and signs it. BINDIR holds the macOS
# programs and the Linux guest agent sandpit-init of build-tarball.sh, and
# sandpit-desktop. GUESTDIR holds the guest kernel (Image, or bzImage on
# amd64) and the guest tools (mke2fs) of the guest artefacts. Without
# GUESTDIR, the app has no guest files, and the vz backend does not work.
# The release always gives GUESTDIR.
#
# ARCH is arm64 or amd64. The default is the architecture of this Mac.
#
# "dmg" makes these files from OUTDIR/Sandpit.app:
#   OUTDIR/Sandpit_<VERSION>_darwin_<ARCH>.app.zip  the update archive
#   OUTDIR/Sandpit_<VERSION>_darwin_<ARCH>.dmg      the disk image
# Notarise and staple Sandpit.app between the two steps, so that the
# archive and the disk image hold the stapled app.
#
# The layout of the app bundle:
#   Contents/MacOS/sandpit-desktop       the app (CFBundleExecutable)
#   Contents/MacOS/sandpit               the CLI
#   Contents/MacOS/sandpitd              the daemon
#   Contents/MacOS/sandpit-vmm           the sandbox helper (vz.entitlements)
#   Contents/MacOS/sandpit-credential-*  the credential helpers
#   Contents/MacOS/git-remote-sandpit    a link to sandpit
#   Contents/Resources/lib/sandpit/      Image or bzImage, sandpit-init and
#                                        guest/<ARCH>/mke2fs
#   Contents/lib                         a link to Resources/lib
#   Contents/Resources/Sandpit.icns      the icon
# The app finds the CLI and the daemon next to its program. The daemon
# finds the credential helpers next to its program, and the files of the vz
# backend in ../lib/sandpit from its folder, which is the link Contents/lib.
# codesign takes the link git-remote-sandpit as a resource of the bundle.
#
# With IDENTITY (a Developer ID Application certificate in KEYCHAIN, or in
# the default keychains), the programs get a signature with the hardened
# runtime and a secure time stamp. Without IDENTITY, they get an ad hoc
# signature: the app then works only on the Mac that made it, or after
# the user allows it in System Settings.
set -eu

script_dir="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$script_dir/../.." && pwd)"
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$script_dir/common.sh"

usage() {
	cat >&2 <<'USAGE'
Usage:
  packaging/macos/make-dmg.sh app -v VERSION -b BINDIR [-g GUESTDIR]
      [-a ARCH] [-s IDENTITY] [-k KEYCHAIN] OUTDIR
  packaging/macos/make-dmg.sh dmg -v VERSION [-a ARCH] [-s IDENTITY]
      [-k KEYCHAIN] OUTDIR
USAGE
	exit 2
}

[ $# -ge 1 ] || usage
cmd="$1"
shift
case "$cmd" in
app | dmg) ;;
*) usage ;;
esac

version=
bindir=
guestdir=
arch=
identity=
keychain=
while getopts 'v:b:g:a:s:k:' opt; do
	case "$opt" in
	v) version="$OPTARG" ;;
	b) bindir="$OPTARG" ;;
	g) guestdir="$OPTARG" ;;
	a) arch="$OPTARG" ;;
	s) identity="$OPTARG" ;;
	k) keychain="$OPTARG" ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ $# -eq 1 ] || usage
out="$1"

[ "$(uname -s)" = Darwin ] || fail "make-dmg.sh runs only on macOS"
check_version "$version"
[ -n "$arch" ] || arch="$(host_arch)"
macho_arch "$arch" >/dev/null
# The version keys of Info.plist take three numbers only.
short="$(printf '%s\n' "$version" | sed -E 's/^([0-9]+\.[0-9]+\.[0-9]+).*/\1/')"
app="$out/Sandpit.app"
name="Sandpit_${version}_darwin_${arch}"

make_app() {
	[ -n "$bindir" ] || fail "app needs -b BINDIR"
	for f in sandpit-desktop $MACOS_PROGRAMS; do
		check_program "$bindir/$f" "$arch"
	done

	rm -rf "$app"
	mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources/lib/sandpit"
	cp "$script_dir/Info.plist" "$app/Contents/Info.plist"
	plutil -replace CFBundleShortVersionString -string "$short" "$app/Contents/Info.plist"
	plutil -replace CFBundleVersion -string "$short" "$app/Contents/Info.plist"
	plutil -lint "$app/Contents/Info.plist" >/dev/null
	printf 'APPL????' >"$app/Contents/PkgInfo"
	for f in sandpit-desktop $MACOS_PROGRAMS; do
		install -m 0755 "$bindir/$f" "$app/Contents/MacOS/$f"
	done
	# The Git remote helper of clone mode.
	ln -s sandpit "$app/Contents/MacOS/$GIT_REMOTE_LINK"

	# The files of the vz backend. sandpit-init and mke2fs are Linux
	# programs for the guest, so they stay out of Contents/MacOS.
	lib="$app/Contents/Resources/lib/sandpit"
	check_elf "$bindir/$GUEST_AGENT"
	install -m 0755 "$bindir/$GUEST_AGENT" "$lib/$GUEST_AGENT"
	if [ -n "$guestdir" ]; then
		install_guest_files "$guestdir" "$lib" "$arch"
	else
		echo "warning: no -g GUESTDIR, so Sandpit.app has no guest files and the vz backend does not work" >&2
	fi
	# The daemon looks for the files in ../lib/sandpit from its folder.
	ln -s Resources/lib "$app/Contents/lib"

	# The icon, from the PNG files of packaging/desktop/icons.
	icons="$repo/packaging/desktop/icons"
	set_dir="$out/Sandpit.iconset"
	rm -rf "$set_dir"
	mkdir -p "$set_dir"
	for s in 16 32 128 256 512; do
		cp "$icons/sandpit-$s.png" "$set_dir/icon_${s}x${s}.png"
		cp "$icons/sandpit-$((s * 2)).png" "$set_dir/icon_${s}x${s}@2x.png"
	done
	iconutil -c icns -o "$app/Contents/Resources/Sandpit.icns" "$set_dir"
	rm -rf "$set_dir"
	cp "$repo/LICENSE" "$repo/NOTICE" "$app/Contents/Resources/"

	# Sign the inner programs first, then the bundle. The signature of
	# the bundle covers sandpit-desktop and seals all other files.
	runtime=
	if [ -n "$identity" ]; then
		runtime="--options runtime"
	else
		echo "warning: no -s IDENTITY, so Sandpit.app gets an ad hoc signature" >&2
	fi
	sign_programs "$app/Contents/MacOS"
	sign "$script_dir/app.entitlements" "$runtime" "$app"

	codesign --verify --deep --strict --verbose=2 "$app"
	check_signatures "$app/Contents/MacOS"
	"$app/Contents/MacOS/sandpit-desktop" --version
	echo "$app"
}

make_dmg() {
	[ -d "$app" ] || fail "$app does not exist; run make-dmg.sh app first"
	codesign --verify --deep --strict "$app" || fail "the signature of $app is not valid"

	# The update archive holds only Sandpit.app (sandpit-update-manifest
	# checks this). It has no resource forks and no extended attributes:
	# ditto would add them as extra files, and the updater would put
	# these files into the bundle.
	rm -f "$out/$name.app.zip"
	ditto -c -k --norsrc --noextattr --noqtn --noacl --keepParent "$app" "$out/$name.app.zip"

	# The disk image shows Sandpit.app and a link to /Applications.
	stage="$out/dmg-stage"
	rm -rf "$stage" "$out/$name.dmg"
	mkdir -p "$stage"
	ditto "$app" "$stage/Sandpit.app"
	ln -s /Applications "$stage/Applications"
	hdiutil create -volname Sandpit -srcfolder "$stage" -fs HFS+ -format UDZO -ov "$out/$name.dmg"
	rm -rf "$stage"
	if [ -n "$identity" ]; then
		sign "" "" "$out/$name.dmg"
		codesign --verify --strict --verbose=2 "$out/$name.dmg"
	fi
	hdiutil verify "$out/$name.dmg"
	ls -l "$out/$name.app.zip" "$out/$name.dmg"
}

mkdir -p "$out"
out="$(cd "$out" && pwd)"
app="$out/Sandpit.app"
case "$cmd" in
app) make_app ;;
dmg) make_dmg ;;
esac
