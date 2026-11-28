#!/bin/sh
# Pre-remove script of the Sandpit .deb and .rpm packages.
#
# Arguments: "remove", "upgrade" and others (deb), or 0 (rpm erase) or 1
# (rpm upgrade).
#
# On remove, the script warns when sandboxes run. It does not stop them,
# because they belong to users, not to the package. On upgrade, it does
# nothing: a daemon update does not stop the sandboxes.

set -e

case "${1:-}" in
remove | 0) ;;
*) exit 0 ;;
esac

if command -v pgrep >/dev/null 2>&1 && pgrep -x sandpit-vmm >/dev/null 2>&1; then
	cat >&2 <<'MSG'
sandpit: warning: Sandpit sandboxes are running. They keep running after
sandpit: warning: the removal. To stop them first, each user runs
sandpit: warning: "sandpit ls" and "sandpit stop NAME".
MSG
fi

exit 0
