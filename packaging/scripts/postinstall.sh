#!/bin/sh
# Post-install script of the Sandpit .deb and .rpm packages.
#
# Arguments: "configure" and the old version (deb), or 1 (rpm install) or 2
# (rpm upgrade). For deb, the old version is empty at the first install. A
# downgrade has the same arguments as an upgrade.
#
# The script:
#   1. Installs the AppArmor profiles in /etc/apparmor.d when the host has
#      AppArmor 4.0 or later, and loads them when AppArmor is active.
#   2. Tells the systemd user managers about the new user unit.
#   3. Tells the user how to start the daemon, or, after an upgrade, which
#      users must restart it. It restarts no daemon itself, because a daemon
#      can be in the middle of the download or of the build of a template.

set -e

upgrade=""
case "${1:-}" in
configure) [ -z "${2:-}" ] || upgrade=1 ;;
2) upgrade=1 ;;
1 | "") ;;
*) exit 0 ;;
esac

PROFILE_SRC=/usr/share/sandpit/apparmor/sandpit
PROFILE_DST=/etc/apparmor.d/sandpit

apparmor_active() {
	if command -v aa-enabled >/dev/null 2>&1; then
		aa-enabled --quiet 2>/dev/null && return 0
		return 1
	fi
	[ -r /sys/module/apparmor/parameters/enabled ] &&
		[ "$(cat /sys/module/apparmor/parameters/enabled)" = "Y" ]
}

# user_managers runs "systemctl --user" with the arguments in each systemd user
# manager that runs.
user_managers() {
	command -v systemctl >/dev/null 2>&1 || return 0
	systemctl --no-legend --plain list-units 'user@*.service' 2>/dev/null |
		sed -n 's/^ *user@\([0-9][0-9]*\)\.service .*/\1/p' |
		while read -r uid; do
			SYSTEMD_BUS_TIMEOUT=15s systemctl --user --machine="$uid@.host" "$@" </dev/null >/dev/null 2>&1 || :
		done
}

# daemon_users prints the users who run /usr/bin/sandpitd, one on each line.
# After an upgrade, the kernel shows the old file with " (deleted)". A process
# with another root folder belongs to a container.
daemon_users() {
	for p in /proc/[0-9]*; do
		case "$(readlink "$p/exe" 2>/dev/null || :)" in
		/usr/bin/sandpitd | "/usr/bin/sandpitd (deleted)") ;;
		*) continue ;;
		esac
		[ "$(stat -L -c %d:%i "$p/root" 2>/dev/null || :)" = "$(stat -L -c %d:%i /)" ] || continue
		stat -c %U "$p" 2>/dev/null || :
	done | sort -u
}

# The profiles use the "userns" rule, which needs AppArmor 4.0. Older
# AppArmor versions do not restrict user namespaces, so they need no profile.
if [ -f "$PROFILE_SRC" ] && [ -f /etc/apparmor.d/abi/4.0 ]; then
	install -m 0644 "$PROFILE_SRC" "$PROFILE_DST"
	if apparmor_active && command -v apparmor_parser >/dev/null 2>&1; then
		if ! apparmor_parser --replace --write-cache "$PROFILE_DST"; then
			echo "sandpit: warning: could not load the AppArmor profiles in $PROFILE_DST" >&2
		fi
	fi
fi

# Without this, "systemctl --user" of a user who is logged in does not find a
# new unit, and it keeps an old one.
user_managers daemon-reload

if [ -n "$upgrade" ]; then
	users=$(daemon_users | tr '\n' ' ')
	[ -n "$users" ] || exit 0
	cat <<EOF

Sandpit has a new version. The daemon of these users is still the old one:

    ${users% }

Each of these users runs this command. The sandboxes keep running:

    sandpit daemon restart

EOF
	exit 0
fi

cat <<'EOF'

Sandpit is installed.

Start the daemon as your own user (not as root):

    systemctl --user enable --now sandpitd

Then check the host:

    sandpit doctor

The gVisor backend needs subordinate user and group IDs for your user in
/etc/subuid and /etc/subgid. See /usr/share/doc/sandpit/docs/install.md.

EOF

exit 0
