#!/bin/sh
# dco-check.sh looks for commits with no sign-off. A sign-off is a line
# "Signed-off-by: NAME <EMAIL>" in the commit message. It certifies the
# Developer Certificate of Origin (the file DCO). The email address must be
# the address of the author or of the committer of the commit.
#
# Usage:
#   scripts/dco-check.sh [BASE [HEAD]]
#
# The script checks the commits that are in HEAD and not in BASE. BASE is
# origin/main and HEAD is HEAD when you do not give them. The script does
# not check these commits:
#
#   - Merge commits. They have no work of their own.
#   - Commits of Dependabot. A bot cannot certify the origin of code, and
#     these commits change only versions.
#
# This check finds mistakes. It does not prove who made a commit, because
# the author of a commit is only text.
#
# The exit code is 0 when each commit has a sign-off, 1 when a commit has
# none, and 2 when the script cannot read the commits.

set -eu

if [ "$#" -gt 2 ]; then
	echo "usage: scripts/dco-check.sh [BASE [HEAD]]" >&2
	exit 2
fi
base=${1:-origin/main}
head=${2:-HEAD}

# field prints one field of the commit $1 in lower case.
field() {
	git log -1 --no-show-signature --format="$2" "$1" | tr '[:upper:]' '[:lower:]'
}

commits=$(git rev-list --reverse --no-merges --end-of-options "$base..$head") || {
	echo "dco-check: cannot list the commits of $base..$head" >&2
	exit 2
}

checked=0
missing=0
for commit in $commits; do
	if [ "$(field "$commit" %an)" = "dependabot[bot]" ]; then
		continue
	fi
	checked=$((checked + 1))
	# The addresses of the sign-offs, one on each line.
	signed=$(field "$commit" %B | sed -n 's/^signed-off-by: .*<\([^<>]*\)>[[:space:]]*$/\1/p')
	ok=
	for email in "$(field "$commit" %ae)" "$(field "$commit" %ce)"; do
		if [ -n "$email" ] && printf '%s\n' "$signed" | grep -qxF -e "$email"; then
			ok=1
		fi
	done
	if [ -n "$ok" ]; then
		continue
	fi
	if [ "$missing" -eq 0 ]; then
		echo "These commits have no Signed-off-by line of their author or committer:"
	fi
	missing=$((missing + 1))
	# The subject is text of another person, so remove the control
	# characters.
	printf '  %s\n' "$(git log -1 --no-show-signature --format='%h %s' "$commit" | tr -d '[:cntrl:]')"
done

if [ "$missing" -gt 0 ]; then
	cat <<'END'

The sign-off certifies the Developer Certificate of Origin. See the file DCO
and "Sign your commits" in CONTRIBUTING.md. To add your sign-off:

  - to the last commit:              git commit --amend -s
  - to all commits of your branch:   git rebase --signoff main

Then push the branch again with git push --force-with-lease.
END
	exit 1
fi
echo "dco-check: checked $checked commits, all of them have a sign-off"
