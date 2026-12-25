# Installs the packages and the shell of the personal setup, as root.
# Arguments: the agent user, the shell or "", then the packages.
set -eu
user=$1
shell=$2
shift 2
if [ -n "$shell" ] && ! command -v "$shell" >/dev/null 2>&1; then
	set -- "$@" "$shell"
fi
if [ $# -gt 0 ]; then
	if command -v apt-get >/dev/null 2>&1; then
		export DEBIAN_FRONTEND=noninteractive
		apt-get update -q
		apt-get install -q -y --no-install-recommends "$@"
		rm -rf /var/lib/apt/lists/*
	elif command -v dnf >/dev/null 2>&1; then
		dnf install -q -y "$@"
		dnf clean -q all
	elif command -v apk >/dev/null 2>&1; then
		apk add --no-cache "$@"
	elif command -v zypper >/dev/null 2>&1; then
		zypper --quiet --non-interactive install "$@"
	elif command -v pacman >/dev/null 2>&1; then
		pacman -Sy --noconfirm --needed "$@"
	else
		echo "The template has no package manager that Sandpit knows: apt-get, dnf, apk, zypper or pacman." >&2
		exit 1
	fi
fi
[ -n "$shell" ] || exit 0
file=$(command -v "$shell") || {
	echo "The packages have no program with the name $shell. Add the package of the shell to personal.packages." >&2
	exit 1
}
if ! grep -qxF "$file" /etc/shells 2>/dev/null; then
	echo "$file" >>/etc/shells
fi
if command -v usermod >/dev/null 2>&1; then
	usermod -s "$file" "$user"
else
	sed -i "s|^\($user:.*:\)[^:]*\$|\1$file|" /etc/passwd
fi
