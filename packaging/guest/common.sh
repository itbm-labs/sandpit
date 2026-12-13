# common.sh holds the shell functions that the build scripts in this folder
# share. Do not run it. The scripts load it with "source".
#
# Each script must set PROG to its own name before it loads this file.

GUEST_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

die() {
	echo "$PROG: $*" >&2
	exit 1
}

log() {
	echo "$PROG: $*"
}

# load_versions reads packaging/guest/VERSIONS into shell variables. It
# accepts only KEY=VALUE lines with a safe key and value, so the file
# cannot run commands. Each key must start with the name of a component,
# so the file cannot change PATH or another variable of the shell.
load_versions() {
	local file="$GUEST_DIR/VERSIONS" line key value n=0
	[ -f "$file" ] || die "$file does not exist"
	while IFS= read -r line || [ -n "$line" ]; do
		n=$((n + 1))
		case "$line" in
		"" | "#"*) continue ;;
		esac
		key=${line%%=*}
		value=${line#*=}
		[[ "$line" == *=* ]] || die "VERSIONS line $n is not KEY=VALUE"
		[[ "$key" =~ ^(LIBKRUN|LIBKRUNFW|KERNEL|E2FSPROGS|MOBY|CHECK_CONFIG|RUST|OPENVMM|PROTOC)_[A-Z0-9_]+$ ]] ||
			die "VERSIONS line $n has a bad key"
		[[ "$value" =~ ^[A-Za-z0-9._:/@+-]*$ ]] || die "VERSIONS line $n has a bad value"
		printf -v "$key" '%s' "$value"
	done <"$file"
}

# need_tools stops the script when a tool is not installed.
need_tools() {
	local tool
	for tool in "$@"; do
		command -v "$tool" >/dev/null 2>&1 || die "$tool is not installed"
	done
}

# host_arch prints the Go name of the host architecture: amd64 or arm64.
host_arch() {
	case "$(uname -m)" in
	x86_64 | amd64) echo amd64 ;;
	aarch64 | arm64) echo arm64 ;;
	*) die "unsupported host architecture $(uname -m)" ;;
	esac
}

# default_jobs prints the number of CPUs.
default_jobs() {
	nproc 2>/dev/null || echo 2
}

sha256_of() {
	sha256sum "$1" | awk '{print $1}'
}

# have_file returns 0 when the file exists and has the SHA-256.
have_file() {
	[ -f "$1" ] && [ "$(sha256_of "$1")" = "$2" ]
}

# curl_get downloads a URL to a file over HTTPS only.
curl_get() {
	curl -fsSL --retry 3 --proto '=https' --tlsv1.2 -o "$2" "$1"
}

# check_part checks the SHA-256 of DEST.part and renames it to DEST. It
# removes DEST.part and stops the script when the SHA-256 is not correct.
check_part() {
	local dest=$1 want=$2 what=$3
	if [ "$(sha256_of "$dest.part")" != "$want" ]; then
		rm -f "$dest.part"
		die "$what: the SHA-256 does not agree with the pinned value"
	fi
	mv -f "$dest.part" "$dest"
}

# fetch_url downloads URL to DEST and checks its SHA-256. A file in DEST
# with the correct SHA-256 is used again.
fetch_url() {
	local url=$1 want=$2 dest=$3
	if have_file "$dest" "$want"; then
		log "use $dest"
		return
	fi
	mkdir -p "$(dirname "$dest")"
	log "download $url"
	curl_get "$url" "$dest.part" || { rm -f "$dest.part"; die "cannot download $url"; }
	check_part "$dest" "$want" "$url"
}

# fetch_github gets the tag archive of a GitHub project and checks it
# against the pinned SHA-256.
#
# Arguments: REPO TAG COMMIT SHA256 PREFIX DEST. PREFIX is the top folder
# in the archive, for example libkrun-1.19.8.
#
# The script first downloads the archive from github.com. If the download
# fails, and GUEST_GIT_FALLBACK is not 0, it gets the tag with Git and
# makes the same archive with "git archive" and "gzip -n", as GitHub does.
# Both ways must give the pinned SHA-256. Use the Git way where a proxy
# blocks the archive download but permits Git.
fetch_github() {
	local repo=$1 tag=$2 commit=$3 want=$4 prefix=$5 dest=$6
	local url="https://github.com/$repo/archive/refs/tags/$tag.tar.gz"
	if have_file "$dest" "$want"; then
		log "use $dest"
		return
	fi
	mkdir -p "$(dirname "$dest")"
	rm -f "$dest.part"
	log "download $url"
	if curl_get "$url" "$dest.part"; then
		check_part "$dest" "$want" "$url"
		return
	fi
	rm -f "$dest.part"
	[ "${GUEST_GIT_FALLBACK:-1}" != "0" ] ||
		die "cannot download $url (GUEST_GIT_FALLBACK=0)"
	log "cannot download $url; get tag $tag with Git"
	need_tools git gzip
	local tmp got
	# Each error path removes the temporary clone, which can be large.
	tmp=$(mktemp -d "$(dirname "$dest")/git.XXXXXX")
	git -C "$tmp" init -q || { rm -rf "$tmp"; die "git init failed"; }
	git -C "$tmp" fetch -q --depth 1 --no-tags "https://github.com/$repo" "refs/tags/$tag" ||
		{ rm -rf "$tmp"; die "cannot fetch tag $tag of $repo"; }
	got=$(git -C "$tmp" rev-parse 'FETCH_HEAD^{commit}') || got="(no commit)"
	if [ "$got" != "$commit" ]; then
		rm -rf "$tmp"
		die "tag $tag of $repo points to $got, not to the pinned commit $commit"
	fi
	# These settings make the archive the same as the GitHub archive,
	# whatever the Git configuration of the user is.
	git -C "$tmp" -c core.autocrlf=false -c core.eol=lf -c tar.umask=0002 \
		archive --format=tar --prefix="$prefix/" -o "$tmp/src.tar" "$commit" ||
		{ rm -rf "$tmp"; die "git archive failed for $repo"; }
	gzip -cn "$tmp/src.tar" >"$dest.part" ||
		{ rm -rf "$tmp" "$dest.part"; die "gzip failed for $repo"; }
	rm -rf "$tmp"
	check_part "$dest" "$want" "the archive of $repo $tag that Git made"
}

# extract_tar removes INTO/TOP, extracts a verified archive into INTO and
# prints the path INTO/TOP. It stops when the archive has no folder TOP.
extract_tar() {
	local archive=$1 into=$2 top=$3
	rm -rf "${into:?}/$top"
	mkdir -p "$into"
	tar -xf "$archive" -C "$into" --no-same-owner
	[ -d "$into/$top" ] || die "$archive has no folder $top"
	echo "$into/$top"
}

# write_sums writes a SHA256SUMS file for the files in a folder.
write_sums() {
	local dir=$1 files
	mapfile -t files < <(cd "$dir" && find . -maxdepth 1 -type f ! -name 'SHA256SUMS*' -printf '%P\n' | LC_ALL=C sort)
	[ "${#files[@]}" -gt 0 ] || return 0
	(cd "$dir" && sha256sum -- "${files[@]}" >SHA256SUMS.part && mv -f SHA256SUMS.part SHA256SUMS)
}
