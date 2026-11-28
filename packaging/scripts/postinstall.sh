#!/bin/sh
# Post-install script of the Sandpit .deb and .rpm packages.
#
# Arguments: "configure" (deb), or 1 (rpm install) or 2 (rpm upgrade).
#
# The script:
#   1. Installs the AppArmor profiles in /etc/apparmor.d when the host has
#      AppArmor 4.0 or later, and loads them when AppArmor is active.
#   2. Tells the user how to start the daemon.

set -e

case "${1:-}" in
configure | 1 | 2 | "") ;;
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

cat <<'EOF'

Sandpit is installed.

Start the daemon as your own user (not as root):

    systemctl --user daemon-reload
    systemctl --user enable --now sandpitd

Then check the host:

    sandpit doctor

After an upgrade, restart the daemon. The sandboxes keep running:

    systemctl --user restart sandpitd

The gVisor backend needs subordinate user and group IDs for your user in
/etc/subuid and /etc/subgid. See /usr/share/doc/sandpit/docs/install.md.

EOF

exit 0
