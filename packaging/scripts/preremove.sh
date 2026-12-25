#!/bin/sh
# Pre-remove script of the Sandpit .deb and .rpm packages.
#
# Arguments: "remove", "upgrade" and others (deb), or 0 (rpm erase) or 1
# (rpm upgrade).
#
# On upgrade, the script does nothing: a daemon update does not stop the
# sandboxes, and the post-install script tells what to do.
#
# On remove, the script:
#   1. Names the users who have running sandboxes. It does not stop the
#      sandboxes, because they belong to users, not to the package.
#   2. Stops the daemons, because their programs go away. The sandboxes keep
#      running. Each user keeps the choice to start the daemon at login, for a
#      new install of the package.

set -e

case "${1:-}" in
remove | 0) ;;
*) exit 0 ;;
esac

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

# sandbox_users prints the users who have running sandboxes: each sandbox has a
# helper process sandpit-vmm.
sandbox_users() {
	for p in /proc/[0-9]*; do
		[ "$(cat "$p/comm" 2>/dev/null || :)" != sandpit-vmm ] || stat -c %U "$p" 2>/dev/null || :
	done | sort -u
}

# daemons prints the process IDs of /usr/bin/sandpitd. A process with another
# root folder belongs to a container.
daemons() {
	for p in /proc/[0-9]*; do
		case "$(readlink "$p/exe" 2>/dev/null || :)" in
		/usr/bin/sandpitd | "/usr/bin/sandpitd (deleted)") ;;
		*) continue ;;
		esac
		[ "$(stat -L -c %d:%i "$p/root" 2>/dev/null || :)" = "$(stat -L -c %d:%i /)" ] || continue
		echo "${p##*/}"
	done
}

users=$(sandbox_users | tr '\n' ' ')
if [ -n "$users" ]; then
	cat >&2 <<EOF
sandpit: warning: These users have running sandboxes: ${users% }
sandpit: warning: The sandboxes keep running after the removal, and the
sandpit: warning: command to stop them goes away. To stop them, install the
sandpit: warning: package again. Then each user runs "sandpit stop --all".
EOF
fi

# Stop the user services first: systemd can start a daemon again that only gets
# a signal. SIGTERM is for a daemon that "sandpit daemon start" started without
# systemd.
user_managers stop sandpitd.service
for pid in $(daemons); do
	kill -TERM "$pid" 2>/dev/null || :
done

exit 0
