#!/bin/sh
# install.sh installs, updates and removes Sandpit on Linux and macOS.
#
# Usage:
#   curl -fsSL https://github.com/itbm-labs/sandpit/releases/latest/download/install.sh | sh
#   curl -fsSL https://github.com/itbm-labs/sandpit/releases/latest/download/install.sh | sh -s -- OPTION...
#
# "sh install.sh --help" shows the options. docs/install.md tells more.
#
# The script:
#   1. Finds the system, the architecture and the distribution.
#   2. Downloads checksums.txt of the release, checks its signature, and
#      reads the names and the SHA-256 of the files from it.
#   3. Downloads the .deb or .rpm package, or the tarball for the other
#      systems, and checks its SHA-256.
#   4. Installs the package with sudo. For a tarball it uses no sudo: it
#      puts the release into PREFIX/lib/sandpit, and links to the commands
#      into PREFIX/bin.
#   5. Offers to run "sandpit setup".
#
# The script must work with each POSIX shell: dash, BusyBox ash, bash and
# zsh, and with the tools of macOS. All code is in functions, and the last
# line calls main. So a download that stops in the middle runs nothing.
#
# Environment:
#   SANDPIT_INSTALL_URL   another place for the releases, for example a
#                         mirror. The default is
#                         https://github.com/itbm-labs/sandpit/releases.

usage() {
	cat <<'EOF'
Install, update or remove Sandpit.

Usage: install.sh [OPTION]...

Options:
  --version VERSION  install this version, for example 0.2.0 or 0.3.0-rc.1
                     (the default is the latest release)
  --prefix FOLDER    install the tarball into FOLDER, with no sudo and no
                     package (the default without a package is ~/.local, and
                     /usr/local for root)
  --no-setup         do not offer to run "sandpit setup"
  --skip-signature   go on when this computer cannot check the signature of
                     the release; the SHA-256 of the files is still checked
  --dry-run          show what the script would do, and change nothing
  --uninstall        remove the programs of Sandpit; your sandboxes, settings
                     and secrets stay
  -h, --help         show this text
EOF
}

# release_keys prints the public keys that sign the releases. The lines are
# the keys of packaging/release/allowed_signers. scripts/release-key.sh
# writes both, and a test compares them. With no key, a release has only its
# cosign signature.
release_keys() {
	cat <<'EOF'
EOF
}

REPOSITORY_URL=https://github.com/itbm-labs/sandpit
DOCS_URL=$REPOSITORY_URL/blob/main/docs/install.md
# The identity and the namespace of the OpenSSH signature.
SIGNER=sandpit-release
# The oldest glibc of the release files.
GLIBC_MIN=2.34

# ---- Messages ----

say() { printf '%s\n' "$*"; }
warn() { printf 'Warning: %s\n' "$*" >&2; }

# die prints an error, and each other argument as a line below it.
die() {
	printf 'Error: %s\n' "$1" >&2
	shift
	for line in "$@"; do
		printf '%s\n' "$line" >&2
	done
	exit 1
}

# bad_usage is for wrong options.
bad_usage() {
	printf 'Error: %s\nSee: install.sh --help\n' "$1" >&2
	exit 2
}

have() { command -v "$1" >/dev/null 2>&1; }

# quote prints a command, so that the user can copy it into a shell.
quote() {
	sep=
	for word in "$@"; do
		case $word in
		'' | *[!A-Za-z0-9_./:=@%+,-]*)
			word="'$(printf '%s' "$word" | sed "s/'/'\\\\''/g")'"
			;;
		esac
		printf '%s%s' "$sep" "$word"
		sep=' '
	done
}

# find_terminal tells if the script can ask questions. With "curl | sh", the
# standard input is the script, so the answers come from /dev/tty.
find_terminal() {
	terminal=
	if [ -z "${CI:-}" ] && [ -t 2 ] && (: </dev/tty) 2>/dev/null; then
		terminal=yes
	fi
}

# ask asks a yes or no question. The answer of the Enter key is $2 (y or n).
ask() {
	keys='[y/N]'
	[ "$2" = y ] && keys='[Y/n]'
	tries=0
	while [ "$tries" -lt 5 ]; do
		tries=$((tries + 1))
		printf '%s %s ' "$1" "$keys" >&2
		# The read command of yash goes on after Ctrl-C when there is a trap. A
		# subshell has no traps: it stops, and then the trap of the script runs.
		answer=$(
			trap - INT TERM HUP
			read -r line </dev/tty && printf '%s' "$line"
		) || {
			echo >&2
			return 1
		}
		case $answer in
		'')
			[ "$2" = y ] || return 1
			return 0
			;;
		[Yy] | [Yy][Ee][Ss]) return 0 ;;
		[Nn] | [Nn][Oo]) return 1 ;;
		esac
		echo 'Type y for yes or n for no, then press Enter.' >&2
	done
	return 1
}

# ---- The clean-up ----

# cleanup removes the temporary folders. When the script stops between the
# two renames of a tarball install, it puts the old version back. The traps
# of main call it and interrupted.
# shellcheck disable=SC2317,SC2329
cleanup() {
	if [ -n "$swap" ] && [ ! -e "$swap" ] && [ -e "$swap.old" ]; then
		mv "$swap.old" "$swap"
	fi
	[ -z "$tmp" ] || rm -rf "$tmp"
	[ -z "$staging" ] || rm -rf "$staging"
}

# shellcheck disable=SC2317,SC2329
interrupted() {
	trap - EXIT
	trap '' INT TERM HUP
	cleanup
	echo >&2
	echo 'Stopped.' >&2
	# With exit, zsh can go on to wait for the answer to its question.
	exec /bin/sh -c 'exit 130'
}

# ---- The system ----

# find_system sets os, arch, distribution (for the user), family and, on
# Linux, glibc.
find_system() {
	glibc=
	family=
	machine=$(uname -m)
	case $(uname -s) in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	MINGW* | MSYS* | CYGWIN*)
		die 'this script is for Linux and macOS, not for Windows.' "See $DOCS_URL#windows"
		;;
	*) die "Sandpit has no files for $(uname -s). It works on Linux and macOS." ;;
	esac
	case $machine in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "Sandpit has no files for the processor $machine. It works on x86-64 and Arm64." ;;
	esac

	if [ "$os" = darwin ]; then
		# A shell that runs under Rosetta on Apple silicon says x86_64.
		if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then
			arch=arm64
		fi
		distribution="macOS $(sw_vers -productVersion 2>/dev/null || true)"
		return
	fi

	if [ "$(getconf LONG_BIT 2>/dev/null || echo 64)" = 32 ]; then
		die 'this is a 32-bit system on a 64-bit processor. Sandpit needs a 64-bit system.'
	fi
	id=
	distribution=Linux
	if [ -r /etc/os-release ]; then
		# A subshell, so that the names of the file do not change this script.
		# shellcheck disable=SC1091
		id=$(. /etc/os-release && printf '%s' "${ID:-} ${ID_LIKE:-}")
		# shellcheck disable=SC1091
		distribution=$(. /etc/os-release && printf '%s' "${PRETTY_NAME:-${NAME:-Linux}}")
	fi
	for word in $id; do
		case $word in
		debian | ubuntu) family=debian ;;
		fedora | rhel | centos) family=fedora ;;
		nixos) family=nixos ;;
		esac
		[ -z "$family" ] || break
	done
	glibc=$(getconf GNU_LIBC_VERSION 2>/dev/null | sed -n 's/^glibc \([0-9][0-9]*\.[0-9][0-9]*\).*/\1/p' || true)
}

# check_system stops on a Linux system where the release files cannot run.
check_system() {
	[ "$os" = linux ] || return 0
	case $arch in
	amd64) loader=/lib64/ld-linux-x86-64.so.2 ;;
	arm64) loader=/lib/ld-linux-aarch64.so.1 ;;
	esac
	source_build="Build Sandpit from source on this system: $DOCS_URL#install-from-source"
	if [ "$family" = nixos ] || [ ! -e "$loader" ]; then
		die "the release files need the GNU C library (glibc) at $loader, and $distribution does not have it there." \
			"$source_build"
	fi
	if [ -n "$glibc" ] && ! version_at_least "$glibc" "$GLIBC_MIN"; then
		die "the release files need glibc $GLIBC_MIN or later, and $distribution has glibc $glibc." \
			"$source_build"
	fi
}

# version_at_least compares two versions of the form MAJOR.MINOR.
version_at_least() {
	[ "${1%%.*}" -gt "${2%%.*}" ] || { [ "${1%%.*}" -eq "${2%%.*}" ] && [ "${1#*.}" -ge "${2#*.}" ]; }
}

# newer tells if the release version $1 is newer than $2. It does not
# compare the pre-release parts of two pre-releases of one version.
newer() {
	left=${1%%-*} right=${2%%-*}
	if [ "$left" = "$right" ]; then
		[ "$left" = "$1" ] && [ "$right" != "$2" ]
		return
	fi
	for _ in 1 2 3; do
		[ "${left%%.*}" -eq "${right%%.*}" ] || {
			[ "${left%%.*}" -gt "${right%%.*}" ]
			return
		}
		left=${left#*.} right=${right#*.}
	done
	return 1
}

# find_root sets root to the command that runs a command as root: empty for
# root itself. It returns 1 when there is no such command.
find_root() {
	root=
	[ "$(id -u)" -ne 0 ] || return 0
	for root in sudo doas; do
		have "$root" && return 0
	done
	root=
	return 1
}

# choose_way sets way: deb or rpm for a package, else tarball.
choose_way() {
	way=tarball
	if [ -n "$prefix" ] || [ "$os" = darwin ]; then
		return
	fi
	# A tarball install of this user stays a tarball install: its folder
	# comes first in PATH.
	if [ "$(id -u)" -ne 0 ] && is_release "$HOME/.local/lib/sandpit"; then
		return
	fi
	case $family in
	debian) have apt-get && have dpkg && way=deb ;;
	fedora)
		# An image-based system such as Fedora Silverblue has dnf, but /usr is
		# read-only.
		have dnf && have rpm && [ ! -e /run/ostree-booted ] && way=rpm
		;;
	esac
	if [ "$way" != tarball ] && ! find_root; then
		say 'This computer has no sudo command, so the script installs Sandpit only for your user, with no package.'
		way=tarball
	fi
}

# set_folders sets prefix, bin and lib of a tarball install.
set_folders() {
	if [ -z "$prefix" ]; then
		if [ "$(id -u)" -eq 0 ]; then
			prefix=/usr/local
		else
			prefix=$HOME/.local
		fi
	fi
	bin=$prefix/bin
	lib=$prefix/lib/sandpit
}

# is_release tells if a folder has the files of a release tarball.
is_release() {
	[ -f "$1/sandpit" ] && [ -f "$1/sandpitd" ] && [ -f "$1/sandpit-init" ] && [ -d "$1/lib/sandpit" ]
}

# program_version prints the version of a sandpit program, or nothing.
program_version() {
	"$1" --version 2>/dev/null | sed -n 's/^sandpit version \([0-9A-Za-z.+-]*\).*/\1/p' | head -n 1
}

# local_sandpit runs the installed program for the daemon of this computer.
# "sandpit host use" and SANDPIT_HOST can select another computer, and the
# script must not touch the daemon and the sandboxes there.
local_sandpit() {
	"$program" --host local "$@" </dev/null
}

# is_sudo tells if a user runs the script with sudo. The daemon and the data
# are then of that user, and not of root.
is_sudo() { [ "$(id -u)" -eq 0 ] && [ -n "${SUDO_USER:-}" ]; }

# ---- The download ----

find_tools() {
	if have curl; then
		downloader=curl
	elif have wget; then
		downloader=wget
	else
		die 'this script needs curl or wget. Install one of them with your package manager.'
	fi
	if have sha256sum; then
		hasher=sha256sum
	elif have shasum; then
		hasher=shasum
	elif have openssl; then
		hasher=openssl
	else
		die 'this script needs sha256sum, shasum or openssl to check the download.'
	fi
}

# fetch downloads $1 to the file $2. With a third argument, it shows the
# progress in the terminal. It returns 4 when the server has no such file,
# and 1 for another error, which it prints.
fetch() {
	rm -f "$2"
	log=$tmp/download.log
	: >"$log"
	if [ "$downloader" = curl ]; then
		# The redirects of GitHub go to other hosts, but never to http.
		set -- "$1" "$2" "${3:-}" -SL --proto "$protocols" --proto-redir "$protocols" --retry 3 \
			--connect-timeout 30 --speed-limit 1 --speed-time 60 -w '%{http_code}' -o "$2"
		url=$1 file=$2 show=$3
		shift 3
		if [ -n "$show" ] && [ -n "$terminal" ]; then
			status=$(curl --progress-bar "$@" "$url") || return 1
		else
			status=$(curl -s "$@" "$url" 2>"$log") || {
				cat "$log" >&2
				return 1
			}
		fi
	else
		fetch_wget "$1" "$2" "${3:-}" || return 1
	fi
	case $status in
	200) return 0 ;;
	404)
		rm -f "$file"
		return 4
		;;
	esac
	echo "The server answered with the HTTP status $status." >&2
	return 1
}

# fetch_wget is fetch with wget. It sets file and status. wget has no option
# as --proto-redir of curl: it also follows a redirect from https to http.
# So the script follows each redirect itself.
fetch_wget() {
	url=$1 file=$2 show='' hops=0
	if [ -n "$3" ] && [ -n "$terminal" ]; then
		# wget2 shows no progress when its messages go to a file.
		case $(wget --help 2>&1) in
		*Wget2*) ;;
		*--show-progress*) show=yes ;;
		esac
	fi
	while :; do
		# wget2 leaves lock files in the folder of the temporary files, and
		# makes a folder for its data.
		ended=0
		if [ -n "$show" ]; then
			TMPDIR=$tmp XDG_DATA_HOME=$tmp wget --show-progress -o "$log" --tries=3 --timeout=60 \
				--max-redirect=0 -S -O "$file" "$url" || ended=$?
		else
			TMPDIR=$tmp XDG_DATA_HOME=$tmp wget --tries=3 --timeout=60 \
				--max-redirect=0 -S -O "$file" "$url" >"$log" 2>&1 || ended=$?
		fi
		# wget2 has the exit code 0 for a redirect that it does not follow.
		status=$(sed -n -E 's/^ *HTTP(\/[0-9.]+| response) (30[12378])( .*)?$/\2/p' "$log" | tail -n 1)
		if [ -n "$status" ]; then
			rm -f "$file"
			hops=$((hops + 1))
			if [ "$hops" -gt 10 ]; then
				echo 'The server sends too many redirects.' >&2
				return 1
			fi
			url=$(next_address "$url") || return 1
			continue
		fi
		# wget2 has the exit code 0 also for some errors, for example 403. It
		# then writes no file.
		if [ "$ended" -eq 0 ] && [ -e "$file" ]; then
			status=200
			return 0
		fi
		# GNU wget says "ERROR 404: Not Found.", wget2 "HTTP ERROR response
		# 404 Not Found" and BusyBox "HTTP/1.1 404".
		if grep -Eq '(ERROR|response|HTTP/[0-9.]+) 404' "$log"; then
			status=404
			return 0
		fi
		if grep -Eiq '(unrecogni[sz]ed|unknown|invalid) option' "$log"; then
			# For example the wget of BusyBox.
			die 'the wget of this computer cannot check the redirects of the server.' \
				'Install curl with your package manager, then run the script again.'
		fi
		tail -n 3 "$log" >&2
		return 1
	done
}

# next_address prints the address to which the server sent the request for $1.
# It permits only the addresses that SANDPIT_INSTALL_URL can have. Its name is
# not "redirect": that is an alias in ksh, for example on macOS.
next_address() {
	to=$(sed -n -E 's/^ *[Ll]ocation: *([^[:space:]]+).*$/\1/p' "$log" | tail -n 1)
	host=${1#*://}
	case $to in
	//*) to=${1%%:*}:$to ;;
	/*) to=${1%%:*}://${host%%/*}$to ;;
	esac
	host=${to#*://}
	host=${host%%[/?#]*}
	good=
	case $to in
	https://?*) good=yes ;;
	http://127.0.0.1:* | http://localhost:*) [ "$protocols" = '=https' ] || good=yes ;;
	esac
	case $host in
	*@*) good= ;;
	esac
	if [ -z "$good" ]; then
		echo "The server sends the download to another address, which is not an https address: ${to:-(none)}" >&2
		return 1
	fi
	printf '%s' "$to"
}

sha256() {
	case $hasher in
	sha256sum) sha256sum <"$1" ;;
	shasum) shasum -a 256 <"$1" ;;
	openssl) openssl dgst -sha256 -r <"$1" ;;
	esac | sed 's/[^0-9a-f].*//'
}

# get_checksums downloads checksums.txt, sets version and checks the
# signature.
get_checksums() {
	if [ -n "$version" ]; then
		release=$url_base/download/v$version
	else
		release=$url_base/latest/download
	fi
	code=0
	fetch "$release/checksums.txt" "$tmp/checksums.txt" || code=$?
	case $code in
	0) ;;
	4)
		if [ -n "$version" ]; then
			die "there is no release of Sandpit with the version $version." "The releases are at $url_base"
		fi
		die 'there is no release of Sandpit yet, so there is nothing to download.' \
			"To build Sandpit from source, see $DOCS_URL#install-from-source" \
			"To install a pre-release, look for its version at $url_base and use --version."
		;;
	*) die "cannot download $release/checksums.txt." 'Check your network and your proxy, then run the script again.' ;;
	esac

	if [ -z "$version" ]; then
		# The names of the files have the version. The next downloads use the
		# address of this version, also when a new release comes out now.
		version=$(sed -n "s/^[0-9a-f]\{64\} [ *]sandpit_\([0-9][0-9A-Za-z.-]*\)_linux_$arch\.tar\.gz\$/\1/p" "$tmp/checksums.txt" | head -n 1)
		valid_version "$version" || die "$release/checksums.txt is not the checksum file of a Sandpit release."
		release=$url_base/download/v$version
	fi
	check_signature
}

valid_version() {
	case $1 in
	'' | *[!0-9A-Za-z.-]*) return 1 ;;
	esac
	printf '%s\n' "$1" | grep -Eqx '(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?'
}

# check_signature checks the signature of checksums.txt. checksums.txt has
# the SHA-256 of all files, so its signature covers them too.
check_signature() {
	keys=$(release_keys)
	if [ -n "$keys" ] && have ssh-keygen && can_verify; then
		code=0
		fetch "$release/checksums.txt.sig" "$tmp/checksums.txt.sig" || code=$?
		case $code in
		0) ;;
		4) die "the release $version has no signature ($release/checksums.txt.sig), so it is possibly not from the Sandpit project. Nothing is installed." ;;
		*) die "cannot download $release/checksums.txt.sig." ;;
		esac
		printf '%s\n' "$keys" >"$tmp/allowed_signers"
		if ! ssh-keygen -Y verify -f "$tmp/allowed_signers" -I "$SIGNER" -n "$SIGNER" -s "$tmp/checksums.txt.sig" \
			<"$tmp/checksums.txt" >"$tmp/verify.log" 2>&1; then
			cat "$tmp/verify.log" >&2
			die "the signature of the release $version is wrong, so its files are possibly not from the Sandpit project. Nothing is installed."
		fi
		say "The signature of the release $version is good."
		return
	fi
	if have cosign; then
		code=0
		fetch "$release/checksums.txt.sigstore.json" "$tmp/checksums.txt.sigstore.json" || code=$?
		[ "$code" -eq 0 ] || die "cannot download the cosign signature of the release $version."
		if ! cosign verify-blob --bundle "$tmp/checksums.txt.sigstore.json" \
			--certificate-identity "$REPOSITORY_URL/.github/workflows/release.yml@refs/tags/v$version" \
			--certificate-oidc-issuer https://token.actions.githubusercontent.com \
			"$tmp/checksums.txt" >"$tmp/verify.log" 2>&1; then
			cat "$tmp/verify.log" >&2
			die "the cosign signature of the release $version is wrong, so its files are possibly not from the Sandpit project. Nothing is installed."
		fi
		say "The cosign signature of the release $version is good."
		return
	fi
	if [ -z "$keys" ]; then
		say "The script checks the SHA-256 of the download. To check also the signature of the release, install cosign first."
	elif [ -n "$skip_signature" ]; then
		warn 'the signature of the release is not checked (--skip-signature).'
	else
		die 'this computer cannot check the signature of the release. Nothing is installed.' \
			'Install OpenSSH 8.1 or later (ssh-keygen) or cosign, then run the script again.' \
			'To install with no check of the signature, use --skip-signature.'
	fi
}

# can_verify tells if ssh-keygen knows "-Y verify" (OpenSSH 8.1). An older
# one writes its usage, which starts with "unknown option".
can_verify() {
	case $(ssh-keygen -Y verify 2>&1 </dev/null || true) in
	*[Uu]nknown\ option* | *illegal\ option* | *invalid\ option*) return 1 ;;
	esac
}

# checksum_of prints the SHA-256 of the file $1 in checksums.txt.
checksum_of() {
	awk -v f="$1" '($2 == f || $2 == "*" f) && $1 ~ /^[0-9a-f]+$/ && length($1) == 64 { print $1; exit }' "$tmp/checksums.txt"
}

# find_file sets name and sum to the file of the release for this computer.
# It looks for the exact names of this version. So a server that gives the
# signed checksums.txt of another version does not pass.
find_file() {
	case $arch in
	amd64) rpm_arch=x86_64 ;;
	arm64) rpm_arch=aarch64 ;;
	esac
	case $way in
	deb) name=sandpit_${version}_$arch.deb ;;
	rpm)
		# An .rpm package writes each other "-" of a pre-release as "_".
		number=${version%%-*}
		rest=${version#"$number"}
		rest=${rest#-}
		name=sandpit-$number${rest:+"-$(printf '%s' "$rest" | tr '-' '_')"}-1.$rpm_arch.rpm
		;;
	*) name=sandpit_${version}_${os}_$arch.tar.gz ;;
	esac
	sum=$(checksum_of "$name")
	[ -z "$sum" ] || return 0
	if [ "$os" = darwin ]; then
		die "the release $version has no files for macOS ($arch) yet." "To build Sandpit from source, see $DOCS_URL#macos"
	fi
	die "the release $version has no file $name for this computer." "The files are at $url_base/tag/v$version"
}

# get_file downloads the file of find_file to the folder $1, and checks it.
get_file() {
	say "Downloading $name"
	code=0
	fetch "$release/$name" "$1/$name" show || code=$?
	[ "$code" -eq 0 ] || die "cannot download $release/$name." 'Check your network and your proxy, then run the script again.'
	if [ "$(sha256 "$1/$name")" != "$sum" ]; then
		rm -f "$1/$name"
		die "the download of $name does not agree with its SHA-256 in checksums.txt. Nothing is installed." \
			'The download is possibly not complete, or a proxy changed it. Run the script again.'
	fi
	say 'The SHA-256 of the download is good.'
}

# ---- The install ----

# as_root shows a command, and runs it as root. The command cannot read the
# standard input, because with "curl | sh" it is this script.
as_root() {
	if [ -n "$root" ]; then
		set -- "$root" "$@"
	fi
	say "Running: $(quote "$@")"
	if [ -n "$terminal" ]; then
		"$@" </dev/tty
	else
		"$@" </dev/null
	fi
}

install_package() {
	find_root || die 'this computer has no sudo command.' 'Run the script as root, or use --prefix to install only for your user.'
	if [ -n "$dry_run" ]; then
		say "Would download: $release/$name"
		case $way in
		deb) say "Would run: $(quote ${root:+"$root"} apt-get install -y "./$name")" ;;
		rpm) say "Would run: $(quote ${root:+"$root"} dnf install -y "./$name")" ;;
		esac
		return
	fi
	get_file "$tmp"
	# The package manager reads the file as another user.
	chmod 0755 "$tmp"
	chmod 0644 "$tmp/$name"
	case $way in
	deb)
		set -- apt-get install -y
		[ -z "$wanted" ] || set -- "$@" --allow-downgrades
		if ! as_root "$@" "$tmp/$name"; then
			# A new computer often has no package lists yet, so apt does not
			# find the packages that Sandpit needs.
			say 'The install failed. Updating the package lists, then trying again.'
			as_root apt-get update || true
			as_root "$@" "$tmp/$name" || die 'apt-get cannot install the package. Its messages are above.'
		fi
		;;
	rpm)
		as_root dnf install -y "$tmp/$name" || die 'dnf cannot install the package. Its messages are above.'
		if [ "$(program_version /usr/bin/sandpit)" != "$version" ]; then
			# "dnf install" does not put an older version in place.
			as_root dnf downgrade -y "$tmp/$name" || die 'dnf cannot install the older package. Its messages are above.'
		fi
		;;
	esac
	program=/usr/bin/sandpit
	[ "$(program_version "$program")" = "$version" ] || die "$program does not have the version $version after the install."
	say "Sandpit $version is installed."
}

install_tarball() {
	if [ -e "$lib" ] && ! is_release "$lib"; then
		die "the folder $lib exists, and it is not from this script." 'Remove it, or select another folder with --prefix.'
	fi
	for link in sandpit git-remote-sandpit; do
		if [ -e "$bin/$link" ] && [ ! -L "$bin/$link" ]; then
			die "the file $bin/$link exists, and it is not from this script." 'Remove it, or select another folder with --prefix.'
		fi
	done
	if [ -n "$dry_run" ]; then
		say "Would download: $release/$name"
		say "Would install the release into: $lib"
		say "Would make the links: $bin/sandpit and $bin/git-remote-sandpit"
		return
	fi
	if ! mkdir -p "$bin" "$prefix/lib" 2>/dev/null || [ ! -w "$bin" ] || [ ! -w "$prefix/lib" ]; then
		die "your user cannot write to $prefix." 'Select another folder with --prefix, for example --prefix ~/.local, or run the script as root.'
	fi
	# The new files go next to the old folder, so that a rename puts them in
	# place. A running sandbox keeps the old files.
	staging=$(mktemp -d "$prefix/lib/.sandpit-new.XXXXXX")
	get_file "$staging"
	tar -xzof "$staging/$name" -C "$staging" || die "cannot extract $name. Is the disk full?"
	new=$staging/${name%.tar.gz}
	is_release "$new" || die "$name does not have the files of a Sandpit release."
	got=$(program_version "$new/sandpit")
	[ "$got" = "$version" ] || die "the programs of $name do not work on this computer (sandpit --version gives \"$got\")." 'Nothing is installed.'
	chmod 0755 "$new"

	rm -rf "$lib.old"
	swap=$lib
	if [ -e "$lib" ]; then
		mv "$lib" "$lib.old"
	fi
	if ! mv "$new" "$lib"; then
		die "cannot move the new files to $lib. The old version stays."
	fi
	swap=
	for link in sandpit git-remote-sandpit; do
		ln -s ../lib/sandpit/sandpit "$staging/$link"
		mv -f "$staging/$link" "$bin/$link"
	done
	rm -rf "$staging"
	staging=
	program=$bin/sandpit
	say "Sandpit $version is installed in $lib."
}

# in_path tells if a folder is in PATH.
in_path() {
	case :$PATH: in
	*:"$1":*) return 0 ;;
	esac
	return 1
}

# offer_path adds the folder of the commands to PATH, in the start file of
# the shell, after a question.
offer_path() {
	in_path "$bin" && return 0
	shell=$(basename "${SHELL:-sh}")
	file=
	add="export PATH=$(quote "$bin"):\"\$PATH\""
	case $shell in
	bash)
		file=$HOME/.bashrc
		# On macOS, a terminal starts a login shell. It reads only the first
		# of these files, so a new .bash_profile would hide the .profile of
		# the user.
		if [ "$os" = darwin ]; then
			file=$HOME/.bash_profile
			for f in .bash_profile .bash_login .profile; do
				if [ -f "$HOME/$f" ]; then
					file=$HOME/$f
					break
				fi
			done
		fi
		;;
	zsh) file=${ZDOTDIR:-$HOME}/.zshrc ;;
	fish)
		file=${XDG_CONFIG_HOME:-$HOME/.config}/fish/conf.d/sandpit.fish
		add="fish_add_path $(quote "$bin")"
		;;
	esac
	new_terminal=yes
	if [ -n "$file" ] && [ -f "$file" ] && grep -Fqx "$add # added by the Sandpit installer" "$file"; then
		return 0
	fi
	if [ -n "$file" ] && [ -n "$terminal" ] && [ "$(id -u)" -ne 0 ] &&
		ask "The folder $bin is not in your PATH. Add it in $file?" y; then
		if mkdir -p "$(dirname "$file")" && printf '\n%s # added by the Sandpit installer\n' "$add" >>"$file"; then
			return 0
		fi
		warn "cannot write $file."
	fi
	new_terminal=
	say "The folder $bin is not in your PATH. To add it, put this line into the start file of your shell:"
	say "  $add"
}

# check_other warns when another sandpit comes first in PATH.
check_other() {
	first=$(command -v sandpit 2>/dev/null || true)
	case $first in
	/*) ;;
	*) return 0 ;;
	esac
	# /bin can be a link to /usr/bin.
	real=$(cd "$(dirname "$first")" && pwd -P)/sandpit
	if [ "$first" != "$program" ] && [ "$real" != "$(cd "$(dirname "$program")" && pwd -P)/sandpit" ]; then
		warn "$first comes before $program in your PATH. Remove the other install, or change your PATH."
	fi
}

# offer_setup runs "sandpit setup" after a question, or shows the command.
offer_setup() {
	command=sandpit
	[ "$way" = tarball ] && ! in_path "$bin" && command=$(quote "$program")
	if [ -n "$dry_run" ]; then
		[ -n "$no_setup" ] || say 'Would offer to run: sandpit setup'
		return
	fi
	if is_sudo; then
		say 'Next, prepare this computer. Run this command as your own user, with no sudo:'
		say "  $command setup"
		return
	fi
	if [ -z "$no_setup" ] && [ -n "$terminal" ] &&
		ask 'Prepare this computer now? This starts the daemon and asks for your agent (sandpit setup).' y; then
		code=0
		(
			if [ -n "$user_locale" ]; then
				# shellcheck disable=SC2030
				LC_ALL=$user_locale
			else
				unset LC_ALL
			fi
			exec "$program" setup </dev/tty
		) || code=$?
		[ "$code" -eq 0 ] || say "The setup is not complete. To go on, run: $command setup"
	else
		say 'Next, prepare this computer and start the daemon:'
		say "  $command setup"
	fi
	if [ "$way" = tarball ] && ! in_path "$bin" && [ -n "$new_terminal" ]; then
		say "To use the command sandpit, open a new terminal."
	fi
}

# check_daemon tells when the daemon runs another version than the installed
# one. An update does not start the daemon again, but setup does.
check_daemon() {
	if [ -n "$dry_run" ] || is_sudo; then
		return
	fi
	old=$(local_sandpit daemon status 2>/dev/null | sed -n 's/^The daemon runs: version \([^,]*\),.*/\1/p')
	now=$(program_version "$program")
	if [ -n "$old" ] && [ "$old" != "$now" ]; then
		say "The daemon still runs version $old. To start version $now, run this command. The sandboxes keep running."
		say "  $command daemon restart"
	fi
}

do_install() {
	find_system
	check_system
	find_tools
	choose_way
	[ "$way" != tarball ] || set_folders
	say "System: $distribution ($os, $arch)"
	if [ "$os" = darwin ] && [ -z "$wanted_prefix" ] && have brew && brew list --formula sandpit >/dev/null 2>&1; then
		die 'Homebrew installed Sandpit on this computer.' 'To update it, run: brew upgrade sandpit'
	fi
	tmp=$(mktemp -d)
	get_checksums
	say "Version: $version"

	program=/usr/bin/sandpit
	[ "$way" != tarball ] || program=$bin/sandpit
	installed=
	[ ! -x "$program" ] || installed=$(program_version "$program")
	if [ "$installed" = "$version" ]; then
		say "Sandpit $version is installed already ($program)."
	elif [ -z "$wanted" ] && valid_version "$installed" && newer "$installed" "$version"; then
		say "Sandpit $installed is installed ($program). It is newer than the latest release, so the script does not change it."
	else
		find_file
		if [ "$way" = tarball ]; then
			install_tarball
		else
			install_package
		fi
	fi
	new_terminal=
	if [ -z "$dry_run" ]; then
		[ "$way" != tarball ] || offer_path
		check_other
	fi
	offer_setup
	check_daemon
}

# ---- The removal ----

# has_service tells if a service starts the daemon of this install at login.
# The unit of a package has the path /usr/bin/sandpitd. "sandpit daemon
# install" writes a file for the daemon of a tarball.
has_service() {
	[ "$way" = tarball ] || return 0
	real=$(cd "$lib" && pwd -P)
	for file in "$HOME/.config/systemd/user/sandpitd.service" \
		"$HOME/Library/LaunchAgents/io.github.itbm-labs.sandpit.sandpitd.plist"; do
		[ ! -f "$file" ] || ! grep -Fq -e "$lib/sandpitd" -e "$real/sandpitd" "$file" || return 0
	done
	return 1
}

# remove_service removes the service of the daemon. Else the computer starts
# a program that is not there at each login.
remove_service() {
	has_service || return 0
	message=$(local_sandpit daemon uninstall 2>&1) && return 0
	case $message in
	*'no per-user service manager'*) ;;
	*) warn "cannot remove the service of the daemon. $message" ;;
	esac
}

# find_other_daemon sets other to the program of the daemon that runs, when
# it is from another install. Else, and when the script cannot find the
# program, other is empty.
find_other_daemon() {
	other=
	pid=$(printf '%s\n' "$1" | sed -n 's/^The daemon runs: .* PID \([0-9][0-9]*\),.*/\1/p')
	[ -n "$pid" ] || return 0
	if [ "$os" = linux ]; then
		found=$(readlink "/proc/$pid/exe" 2>/dev/null || true)
	else
		found=$(ps -o comm= -p "$pid" 2>/dev/null || true)
	fi
	case $found in
	/*) ;;
	*) return 0 ;;
	esac
	if [ "$way" = tarball ]; then
		# After an update, the old daemon runs from the folder .old.
		real=$(cd "$lib" && pwd -P)
		case $found in
		"$lib"/* | "$lib".old/* | "$real"/* | "$real".old/*) return 0 ;;
		esac
	else
		case $found in
		/usr/bin/sandpitd*) return 0 ;;
		esac
	fi
	other=$found
}

# stop_daemon stops the daemon and removes its service, before the programs
# go. It stops the script while sandboxes run, because nothing could stop
# them after the removal.
stop_daemon() {
	if is_sudo; then
		warn 'run with sudo, the script does not stop the daemon of your user. First run: sandpit daemon uninstall, then: sandpit daemon stop'
		return
	fi
	if [ -n "$dry_run" ]; then
		say "Would run: $(quote "$program" --host local daemon stop)"
		! has_service || say "Would run: $(quote "$program" --host local daemon uninstall)"
		return
	fi
	if ! info=$(local_sandpit daemon status 2>/dev/null); then
		remove_service
		return
	fi
	find_other_daemon "$info"
	if [ -n "$other" ]; then
		say "The daemon that runs is from another install ($other). The script does not stop it."
		[ "$way" != tarball ] || remove_service
		return
	fi
	running=$(local_sandpit ls -q) || die 'cannot see which sandboxes run. Nothing is removed.'
	running=$(printf '%s' "$running" | tr '\n' ' ')
	if [ -n "$running" ]; then
		if [ -z "$terminal" ] || ! ask "These sandboxes run: $running. Stop them?" y; then
			die 'there are sandboxes that run. Nothing is removed.' "Stop them first: sandpit stop $running"
		fi
		# The names of sandboxes have no spaces.
		# shellcheck disable=SC2086
		local_sandpit stop $running || die 'cannot stop the sandboxes. Nothing is removed.'
	fi
	local_sandpit daemon stop || die 'cannot stop the daemon. Nothing is removed.' \
		'Stop it first, then run the script again. To see what is wrong: sandpit doctor'
	remove_service
}

# find_data sets config, data and state to the folders of the user, as
# package internal/paths does.
find_data() {
	config=${SANDPIT_CONFIG_DIR:-$(xdg "${XDG_CONFIG_HOME:-}" .config)}
	data=${SANDPIT_DATA_DIR:-$(xdg "${XDG_DATA_HOME:-}" .local/share)}
	state=${SANDPIT_STATE_DIR:-$(xdg "${XDG_STATE_HOME:-}" .local/state)}
}

xdg() {
	case $1 in
	/*) printf '%s/sandpit' "$1" ;;
	*) printf '%s/%s/sandpit' "$HOME" "$2" ;;
	esac
}

# any tells if one of the files exists.
any() {
	for file in "$@"; do
		[ ! -e "$file" ] || return 0
	done
	return 1
}

# confirm_uninstall tells what stays. Only "sandpit uninstall" can remove the
# sandboxes and the templates in the right way, so this comes first.
confirm_uninstall() {
	say 'This removes the programs of Sandpit. Your sandboxes, templates, settings and secrets stay.'
	any "$data"/sandboxes/* "$data"/templates/rootfs/* "$data"/templates/disks/* || return 0
	say 'To remove them too, first run "sandpit uninstall". It shows what goes, and asks. After the removal of the programs, this command is not there.'
	if [ -n "$terminal" ] && [ -z "$dry_run" ] && ! ask 'Remove the programs now?' y; then
		say 'Nothing is removed.'
		exit
	fi
}

# remove_completion removes the files that "sandpit setup" wrote for the Tab
# key, when no other sandpit uses them. The lines in .zshrc do nothing when
# there is no sandpit.
remove_completion() {
	! have sandpit || return 0
	for file in "${XDG_DATA_HOME:-$HOME/.local/share}/bash-completion/completions/sandpit" \
		"${XDG_CONFIG_HOME:-$HOME/.config}/fish/completions/sandpit.fish"; do
		if [ -f "$file" ] && grep -Eq '__(start_sandpit|sandpit_perform_completion)' "$file"; then
			rm -f "$file" || warn "cannot remove $file."
		fi
	done
}

# show_data shows how to remove the folders of the user.
show_data() {
	say 'The programs of Sandpit are removed. Your sandboxes, templates, settings and secrets stay.'
	set --
	for file in "$config" "$data" "$state"; do
		[ ! -d "$file" ] || set -- "$@" "$file"
	done
	if [ -n "$other" ]; then
		say 'The other install of Sandpit uses them.'
	elif [ "$#" -gt 0 ]; then
		say 'To remove them too, run this command. It needs root, because some files of a sandbox belong to other user IDs:'
		if [ "$(id -u)" -eq 0 ]; then
			say "  $(quote rm -rf "$@")"
		else
			say "  $(quote sudo rm -rf "$@")"
		fi
	fi
	say "For more, see $DOCS_URL#remove-sandpit"
}

do_uninstall() {
	find_system
	choose_way
	find_data
	other=
	# A package that is not there: look for a tarball.
	case $way in
	deb) dpkg -s sandpit >/dev/null 2>&1 || way=tarball ;;
	rpm) rpm -q sandpit >/dev/null 2>&1 || way=tarball ;;
	esac
	if [ "$way" = tarball ]; then
		set_folders
		is_release "$lib" || die "there is no Sandpit in $lib." 'For an install in another folder, use --prefix FOLDER.'
		program=$lib/sandpit
		if [ -z "$dry_run" ] && { [ ! -w "$prefix/lib" ] || [ ! -w "$lib" ]; }; then
			die "your user cannot remove $lib. Nothing is removed." 'Run the script as the user who installed it, for example as root.'
		fi
		confirm_uninstall
		stop_daemon
		if [ -n "$dry_run" ]; then
			say "Would remove: $lib, $lib.old and the links in $bin"
			return
		fi
		for link in sandpit git-remote-sandpit; do
			if [ -L "$bin/$link" ] && [ "$(readlink "$bin/$link")" = ../lib/sandpit/sandpit ]; then
				rm -f "$bin/$link"
			fi
		done
		rm -rf "$lib" "$lib.old"
	else
		find_root || die 'this computer has no sudo command. Run the script as root.'
		program=/usr/bin/sandpit
		confirm_uninstall
		stop_daemon
		case $way in
		deb) set -- apt-get remove -y sandpit ;;
		rpm) set -- dnf remove -y sandpit ;;
		esac
		if [ -n "$dry_run" ]; then
			say "Would run: $(quote ${root:+"$root"} "$@")"
			return
		fi
		as_root "$@" || die 'the package manager cannot remove the package. Its messages are above.'
	fi
	remove_completion
	show_data
}

main() {
	set -eu
	# shellcheck disable=SC2031
	user_locale=${LC_ALL:-}
	LC_ALL=C
	export LC_ALL
	umask 022
	# The script works only with the daemon of this computer.
	unset SANDPIT_HOST
	version='' wanted='' prefix='' wanted_prefix='' no_setup='' dry_run='' uninstall='' skip_signature=''
	tmp='' staging='' swap='' new_terminal='' root='' way=''
	while [ "$#" -gt 0 ]; do
		case $1 in
		--version | --prefix)
			[ "$#" -ge 2 ] || bad_usage "$1 needs a value."
			case $1 in
			--version) version=$2 ;;
			--prefix) prefix=$2 ;;
			esac
			[ -n "$2" ] || bad_usage "$1 needs a value."
			shift
			;;
		--version=?*) version=${1#*=} ;;
		--prefix=?*) prefix=${1#*=} ;;
		--no-setup) no_setup=yes ;;
		--skip-signature) skip_signature=yes ;;
		--dry-run) dry_run=yes ;;
		--uninstall) uninstall=yes ;;
		-h | --help)
			usage
			return
			;;
		*) bad_usage "unknown option: $1" ;;
		esac
		shift
	done
	version=${version#v}
	if [ -n "$version" ]; then
		wanted=yes
		valid_version "$version" || bad_usage "\"$version\" is not a version, for example 0.2.0."
	fi
	[ -n "${HOME:-}" ] || die 'the variable HOME is not set.'
	# The shell of the user does not expand the "~" of --prefix=~/FOLDER.
	# shellcheck disable=SC2088
	case $prefix in
	'') ;;
	/*) ;;
	"~/"*) prefix=$HOME/${prefix#??} ;;
	*) prefix=$(pwd)/$prefix ;;
	esac
	case $prefix in
	?*/) prefix=${prefix%/} ;;
	esac
	wanted_prefix=$prefix

	url_base=${SANDPIT_INSTALL_URL:-$REPOSITORY_URL/releases}
	url_base=${url_base%/}
	case $url_base in
	*@*) die 'SANDPIT_INSTALL_URL must not have a user name.' ;;
	https://*) protocols='=https' ;;
	http://127.0.0.1:* | http://localhost:*) protocols='=http,https' ;;
	*) die 'SANDPIT_INSTALL_URL must be an https address.' ;;
	esac

	trap cleanup EXIT
	trap interrupted INT TERM HUP
	find_terminal
	[ -z "$dry_run" ] || say 'Dry run: the script changes nothing.'
	if [ -n "$uninstall" ]; then
		do_uninstall
	else
		do_install
	fi
}

# The braces make a cut line a syntax error, so that the script never runs
# without its options.
{
	main "$@"
	exit
}
