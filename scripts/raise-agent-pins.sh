#!/bin/sh
# raise-agent-pins.sh writes newer agent versions into the Dockerfiles of the
# official templates, and updates their checksums with "make agent-pins". The
# job "pins" of agents-latest.yml runs it with the versions that passed the
# tests of that workflow.
#
# Usage:
#   scripts/raise-agent-pins.sh FOLDER
#
# FOLDER has a file for each tested template. The name of the file is the name
# of the template, for example codex, and it has one line: the build argument
# of the version and the version, for example CODEX_VERSION=0.180.0.
#
# The script prints the text of a pull request (Markdown). It prints nothing
# when no version is newer than the pinned one. MAKE gives the command make.

set -eu

die() {
	echo "raise-agent-pins: $*" >&2
	exit 1
}

if [ "$#" -ne 1 ] || [ ! -d "$1" ]; then
	echo "usage: scripts/raise-agent-pins.sh FOLDER" >&2
	exit 2
fi
versions=$(cd "$1" && pwd)
cd "$(git rev-parse --show-toplevel)"

raised="" table=""
for file in "$versions"/*; do
	[ -f "$file" ] || continue
	template=${file##*/}
	line=$(head -n 1 "$file")
	arg=${line%%=*} new=${line#*=}
	# The values come from a registry, and they go into a file and a command.
	case "$template" in *[!a-z0-9-]*) die "bad template name" ;; esac
	case "$arg" in "" | *[!A-Z_]*) die "$template: bad name of the build argument" ;; esac
	case "$new" in "" | *[!0-9A-Za-z.+-]*) die "$template: bad version" ;; esac
	dockerfile=templates/$template/Dockerfile
	[ -f "$dockerfile" ] || die "$dockerfile does not exist"
	old=$(sed -n "s/^ARG $arg=//p" "$dockerfile")
	[ -n "$old" ] || die "$dockerfile has no build argument $arg"
	if [ "$old" = "$new" ] || [ "$(printf '%s\n%s\n' "$old" "$new" | sort -V | tail -n 1)" = "$old" ]; then
		echo "raise-agent-pins: $template has the version $old already" >&2
		continue
	fi
	sed "s/^ARG $arg=.*/ARG $arg=$new/" "$dockerfile" >"$dockerfile.new"
	cat "$dockerfile.new" >"$dockerfile"
	rm -f "$dockerfile.new"
	raised="$raised $template"
	table="$table
| \`$template\` | $old | $new |"
done
[ -n "$raised" ] || exit 0

# The output of make must not go into the text of the pull request.
${MAKE:-make} agent-pins "AGENTS=${raised# }" >&2 ||
	die "make agent-pins failed. A new version can need another version of a dependency: see \"Upgrade an agent\" in docs/dev/ci.md."

cat <<EOF
These agent versions passed the smoke test, the OAuth drift check and the
check of the MCP configuration:

| Template | Pinned version | New version |
| --- | --- | --- |$table

\`make agent-pins\` wrote the checksums.
EOF
