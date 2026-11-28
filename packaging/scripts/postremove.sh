#!/bin/sh
# Post-remove script of the Sandpit .deb and .rpm packages.
#
# Arguments: "remove", "purge", "upgrade" and others (deb), or 0 (rpm
# erase) or 1 (rpm upgrade).
#
# On remove, the script unloads and removes the AppArmor profiles that the
# post-install script installed. On upgrade, it does nothing, because the
# new package installs the profiles again.
#
# The script does not remove the data of users (~/.config/sandpit,
# ~/.local/share/sandpit and ~/.local/state/sandpit).

set -e

case "${1:-}" in
remove | purge | 0) ;;
*) exit 0 ;;
esac

PROFILE_DST=/etc/apparmor.d/sandpit

if [ -f "$PROFILE_DST" ]; then
	if command -v apparmor_parser >/dev/null 2>&1 && [ -d /sys/kernel/security/apparmor ]; then
		apparmor_parser --remove "$PROFILE_DST" >/dev/null 2>&1 || true
	fi
	rm -f "$PROFILE_DST"
fi

cat <<'EOF'
Sandpit is removed. Your sandboxes, templates, policy and settings stay in
~/.config/sandpit, ~/.local/share/sandpit and ~/.local/state/sandpit.
Secrets stay in your keychain.
EOF

exit 0
