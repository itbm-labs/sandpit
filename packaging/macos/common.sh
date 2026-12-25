# common.sh has the lists and the shell functions that build-tarball.sh and
# make-dmg.sh share. The scripts source it, and it does not run by itself.
# A script sets these variables first: script_dir (this folder) and repo (the
# root of the repository). sign also uses identity and keychain.
# shellcheck shell=sh
# shellcheck disable=SC2154 # the variables of the scripts

# The macOS programs of a release. The tarball and Sandpit.app hold the same
# programs. A test (packaging/macos/release_test.go) compares them with the
# Linux archives of .goreleaser.yaml.
#
# sandpitd needs cgo on macOS for the FSEvents source of the file events.
# sandpit-vmm needs cgo for Virtualization.framework.
CGO_PROGRAMS="sandpitd sandpit-vmm"
STATIC_PROGRAMS="sandpit sandpit-credential-1password sandpit-credential-vault sandpit-credential-aws sandpit-credential-gcp sandpit-credential-azure"
# shellcheck disable=SC2034 # the scripts use it
MACOS_PROGRAMS="$STATIC_PROGRAMS $CGO_PROGRAMS"

# The guest agent. It is a Linux program of the architecture of the Mac.
GUEST_AGENT=sandpit-init

# The Git remote helper of clone mode: a symbolic link to sandpit.
# shellcheck disable=SC2034 # the scripts use it
GIT_REMOTE_LINK=git-remote-sandpit

# The oldest macOS of the programs: LSMinimumSystemVersion of Info.plist.
# The vz backend needs macOS 13.
MACOS_MIN=13.0

fail() {
	echo "error: $*" >&2
	exit 1
}

# check_version checks the version $1 of a release. It has no "v" in front:
# 1.4.0 or 1.4.0-rc.1.
check_version() {
	printf '%s\n' "$1" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?$' ||
		fail "-v must be a version such as 1.4.0, with no v in front"
}

# host_arch prints the Go name of the architecture of this Mac.
host_arch() {
	case "$(uname -m)" in
	arm64) echo arm64 ;;
	x86_64) echo amd64 ;;
	*) fail "this script does not know the architecture $(uname -m)" ;;
	esac
}

# macho_arch prints the name of the architecture $1 for lipo.
macho_arch() {
	case "$1" in
	arm64) echo arm64 ;;
	amd64) echo x86_64 ;;
	*) fail "the architecture must be arm64 or amd64" ;;
	esac
}

# kernel_name prints the file name of the guest kernel of the vz backend for
# the architecture $1. VZKernelName in internal/backend/microvm has the same
# names.
kernel_name() {
	case "$1" in
	arm64) echo Image ;;
	amd64) echo bzImage ;;
	*) fail "the architecture must be arm64 or amd64" ;;
	esac
}

# check_program checks that the file $1 is a macOS program for the
# architecture $2.
check_program() {
	if [ ! -f "$1" ] || [ ! -x "$1" ]; then
		fail "$1 does not exist or is not a program"
	fi
	[ "$(lipo -archs "$1" 2>/dev/null | tr -d ' ')" = "$(macho_arch "$2")" ] ||
		fail "$1 is not a macOS program for $2"
}

# check_load_commands checks that the macOS program $1 is for macOS
# $MACOS_MIN, and that it has a UUID. dyld refuses a program that is linked
# with the SDK of macOS 26 and has no LC_UUID.
check_load_commands() {
	load="$(otool -l "$1")" || fail "otool cannot read $1"
	minos="$(printf '%s\n' "$load" | awk '$1 == "cmd" { build = ($2 == "LC_BUILD_VERSION") } build && $1 == "minos" { print $2; exit }')"
	[ "$minos" = "$MACOS_MIN" ] ||
		fail "$1 is for macOS ${minos:-(no LC_BUILD_VERSION)}, not for macOS $MACOS_MIN"
	case "$load" in
	*LC_UUID*) ;;
	*) fail "$1 has no LC_UUID" ;;
	esac
}

# check_elf checks that the file $1 is a Linux program.
check_elf() {
	[ -f "$1" ] || fail "$1 does not exist"
	[ "$(head -c 4 "$1" | od -An -c | tr -d ' ')" = '177ELF' ] ||
		fail "$1 is not a Linux program"
}

# build_programs builds the macOS programs and the guest agent for this Mac
# into the folder $1, with the version $2, the commit $3 and the digests $4
# of the base templates ("" for none). The flags are the flags of
# .goreleaser.yaml.
#
# Go does not know that MACOSX_DEPLOYMENT_TARGET changes the result of the C
# compiler, so it could take an object for another macOS version from its
# cache. The C flags are part of the cache key.
build_programs() {
	go="${GO:-go}"
	goarch="$(host_arch)"
	module=github.com/itbm-labs/sandpit
	BASE_DIGESTS="$4"
	ldflags="-s -w -buildid= -X $module/internal/version.Version=$2 -X $module/internal/version.Commit=$3 -X github.com/itbm-labs/sandpit/templates.defaultBaseDigests=$BASE_DIGESTS"
	mkdir -p "$1"
	bin="$(cd "$1" && pwd)"
	for p in $STATIC_PROGRAMS; do
		(cd "$repo" && CGO_ENABLED=0 GOOS=darwin GOARCH="$goarch" \
			"$go" build -trimpath -ldflags "$ldflags" -o "$bin/$p" "./cmd/$p")
	done
	for p in $CGO_PROGRAMS; do
		(cd "$repo" && CGO_ENABLED=1 GOOS=darwin GOARCH="$goarch" \
			MACOSX_DEPLOYMENT_TARGET="$MACOS_MIN" \
			CGO_CFLAGS="-O2 -g -mmacosx-version-min=$MACOS_MIN" \
			CGO_LDFLAGS="-O2 -g -mmacosx-version-min=$MACOS_MIN" \
			"$go" build -trimpath -ldflags "$ldflags" -o "$bin/$p" "./cmd/$p")
	done
	(cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" \
		"$go" build -trimpath -ldflags "$ldflags" -o "$bin/$GUEST_AGENT" "./cmd/$GUEST_AGENT")
	for p in $MACOS_PROGRAMS; do
		check_program "$bin/$p" "$goarch"
		check_load_commands "$bin/$p"
	done
	check_elf "$bin/$GUEST_AGENT"
}

# install_guest_files copies the guest files of the vz backend from the
# folder $1 into the folder $2 (lib/sandpit), for the architecture $3. $1 is
# the unpacked artefact sandpit-guest-linux-<arch> of guest.yml.
install_guest_files() {
	kernel="$(kernel_name "$3")"
	for f in "$kernel" mke2fs; do
		[ -s "$1/$f" ] || fail "$1/$f does not exist or is empty"
	done
	check_elf "$1/mke2fs"
	mkdir -p "$2/guest/$3"
	install -m 0644 "$1/$kernel" "$2/$kernel"
	install -m 0755 "$1/mke2fs" "$2/guest/$3/mke2fs"
}

# sign signs the files $3... with the entitlements file $1 ("" for none)
# and the options $2 ("" for none). With $identity (a Developer ID
# Application certificate in $keychain, or in the default keychains), the
# signature has a secure time stamp. Without it, the signature is ad hoc.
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

# sign_programs signs the macOS programs in the folder $1. With $identity,
# they get the hardened runtime, which the notary service needs.
sign_programs() {
	runtime=
	if [ -n "$identity" ]; then
		runtime="--options runtime"
	fi
	for p in $MACOS_PROGRAMS; do
		ent=
		if [ "$p" = sandpit-vmm ]; then
			ent="$script_dir/vz.entitlements"
		fi
		sign "$ent" "$runtime" "$1/$p"
	done
}

# check_signatures checks the signatures of the macOS programs in the folder
# $1, and the entitlement of sandpit-vmm.
check_signatures() {
	for p in $MACOS_PROGRAMS; do
		codesign --verify --strict --verbose=2 "$1/$p" || fail "the signature of $1/$p is not valid"
	done
	# Keep the output in a variable: "grep -q" in a pipe can stop codesign
	# with SIGPIPE.
	entitlements="$(codesign -d --entitlements - "$1/sandpit-vmm" 2>/dev/null)"
	case "$entitlements" in
	*com.apple.security.virtualization*) ;;
	*) fail "sandpit-vmm does not have the virtualisation entitlement" ;;
	esac
}
