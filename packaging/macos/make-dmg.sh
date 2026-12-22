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
# programs sandpit-desktop, sandpit, sandpitd and sandpit-vmm, and the
# Linux guest agent sandpit-init. GUESTDIR holds the guest kernel (Image)
# and the guest tools (mke2fs) of the guest artefacts. Without GUESTDIR,
# the app has no guest files, and the vz backend does not work. The
# release always gives GUESTDIR.
#
# "dmg" makes these files from OUTDIR/Sandpit.app:
#   OUTDIR/Sandpit_<VERSION>_darwin_<ARCH>.app.zip  the update archive
#   OUTDIR/Sandpit_<VERSION>_darwin_<ARCH>.dmg      the disk image
# Notarise and staple Sandpit.app between the two steps, so that the
# archive and the disk image hold the stapled app.
#
# The layout of the app bundle:
#   Contents/MacOS/sandpit-desktop   the app (CFBundleExecutable)
#   Contents/MacOS/sandpit           the CLI
#   Contents/MacOS/sandpitd          the daemon
#   Contents/MacOS/sandpit-vmm       the sandbox helper (vz.entitlements)
#   Contents/Resources/lib/sandpit/  Image, sandpit-init and
#                                    guest/<ARCH>/mke2fs
#   Contents/lib                     a link to Resources/lib
#   Contents/Resources/Sandpit.icns  the icon
# The app finds the CLI and the daemon next to its program. The daemon
# finds the files of the vz backend in ../lib/sandpit from its folder,
# which is the link Contents/lib.
#
# With IDENTITY (a Developer ID Application certificate in KEYCHAIN, or in
# the default keychains), the programs get a signature with the hardened
# runtime and a secure time stamp. Without IDENTITY, they get an ad hoc
# signature: the app then works only on the Mac that made it, or after
# the user allows it in System Settings.
set -eu

script_dir="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$script_dir/../.." && pwd)"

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

fail() {
	echo "error: $*" >&2
	exit 1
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
arch=arm64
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
# The version of the release, with no "v" in front: 1.4.0 or 1.4.0-rc.1.
printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?$' ||
	fail "-v must be a version such as 1.4.0, with no v in front"
case "$arch" in
arm64 | amd64) ;;
*) fail "-a must be arm64 or amd64" ;;
esac
# The architecture name of lipo.
case "$arch" in
arm64) macho=arm64 ;;
amd64) macho=x86_64 ;;
esac
# The version keys of Info.plist take three numbers only.
short="$(printf '%s\n' "$version" | sed -E 's/^([0-9]+\.[0-9]+\.[0-9]+).*/\1/')"
app="$out/Sandpit.app"
name="Sandpit_${version}_darwin_${arch}"

# sign signs the files $3... with the entitlements file $1 ("" for none)
# and the options $2 ("" for none).
sign() {
	ent="$1"
	opts="$2"
	shift 2
	set -- --force "$@"
	if [ -n "$ent" ]; then
		set -- --entitlements "$ent" "$@"
	fi
	if [ -n "$identity" ]; then
		if [ -n "$keychain" ]; then
			set -- --keychain "$keychain" "$@"
		fi
		# shellcheck disable=SC2086
		codesign --timestamp $opts --sign "$identity" "$@"
	else
		codesign --sign - "$@"
	fi
}

make_app() {
	[ -n "$bindir" ] || fail "app needs -b BINDIR"
	for f in sandpit-desktop sandpit sandpitd sandpit-vmm; do
		if [ ! -f "$bindir/$f" ] || [ ! -x "$bindir/$f" ]; then
			fail "$bindir/$f does not exist or is not a program"
		fi
		lipo -archs "$bindir/$f" 2>/dev/null | tr ' ' '\n' | grep -qx "$macho" ||
			fail "$bindir/$f is not a macOS program for $arch"
	done

	rm -rf "$app"
	mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources/lib/sandpit"
	cp "$script_dir/Info.plist" "$app/Contents/Info.plist"
	plutil -replace CFBundleShortVersionString -string "$short" "$app/Contents/Info.plist"
	plutil -replace CFBundleVersion -string "$short" "$app/Contents/Info.plist"
	plutil -lint "$app/Contents/Info.plist" >/dev/null
	printf 'APPL????' >"$app/Contents/PkgInfo"
	for f in sandpit-desktop sandpit sandpitd sandpit-vmm; do
		install -m 0755 "$bindir/$f" "$app/Contents/MacOS/$f"
	done

	# The files of the vz backend. sandpit-init and mke2fs are Linux
	# programs for the guest, so they stay out of Contents/MacOS.
	lib="$app/Contents/Resources/lib/sandpit"
	if [ -f "$bindir/sandpit-init" ]; then
		[ "$(head -c 4 "$bindir/sandpit-init" | od -An -c | tr -d ' ')" = '177ELF' ] ||
			fail "$bindir/sandpit-init is not a Linux program"
		install -m 0755 "$bindir/sandpit-init" "$lib/sandpit-init"
	fi
	if [ -n "$guestdir" ]; then
		for f in Image mke2fs; do
			[ -s "$guestdir/$f" ] || fail "$guestdir/$f does not exist or is empty"
		done
		[ -f "$lib/sandpit-init" ] || fail "$bindir/sandpit-init does not exist; the vz backend needs it"
		install -m 0644 "$guestdir/Image" "$lib/Image"
		mkdir -p "$lib/guest/$arch"
		install -m 0755 "$guestdir/mke2fs" "$lib/guest/$arch/mke2fs"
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
	sign "$script_dir/vz.entitlements" "$runtime" "$app/Contents/MacOS/sandpit-vmm"
	sign "" "$runtime" "$app/Contents/MacOS/sandpit" "$app/Contents/MacOS/sandpitd"
	sign "$script_dir/app.entitlements" "$runtime" "$app"

	codesign --verify --deep --strict --verbose=2 "$app"
	# Keep the output in a variable: "grep -q" in a pipe can stop codesign
	# with SIGPIPE.
	entitlements="$(codesign -d --entitlements - "$app/Contents/MacOS/sandpit-vmm" 2>/dev/null)"
	case "$entitlements" in
	*com.apple.security.virtualization*) ;;
	*) fail "sandpit-vmm does not have the virtualisation entitlement" ;;
	esac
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
