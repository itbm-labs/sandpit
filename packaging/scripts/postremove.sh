#!/bin/sh
# Post-remove script of the Sandpit .deb and .rpm packages.
#
# Arguments: "remove", "purge", "upgrade" and others (deb), or 0 (rpm
# erase) or 1 (rpm upgrade).
#
# On remove, the script unloads and removes the AppArmor profiles that the
# post-install script installed, and tells the systemd user managers that the
# user unit is gone. On upgrade, it does nothing, because the new package does
# these steps for its own files.
#
# The script does not remove the data of users (~/.config/sandpit,
# ~/.local/share/sandpit and ~/.local/state/sandpit).

set -e

case "${1:-}" in
remove | purge | 0) ;;
*) exit 0 ;;
esac

PROFILE_DST=/etc/apparmor.d/sandpit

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

if [ -f "$PROFILE_DST" ]; then
	if command -v apparmor_parser >/dev/null 2>&1 && [ -d /sys/kernel/security/apparmor ]; then
		apparmor_parser --remove "$PROFILE_DST" >/dev/null 2>&1 || true
	fi
	rm -f "$PROFILE_DST"
fi

user_managers daemon-reload

cat <<'EOF'
Sandpit is removed. Your sandboxes, templates, policy and settings stay in
~/.config/sandpit, ~/.local/share/sandpit and ~/.local/state/sandpit.
Secrets stay in your keychain. To remove all of this, install the package
again and run: sandpit uninstall
EOF

exit 0
