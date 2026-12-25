#!/bin/sh
# mcp-config-check.sh checks that each agent reads the MCP gateway entry
# that Sandpit writes into its configuration file (see
# internal/agents/mcp.go and internal/guest/agent/agentfiles.go).
#
# Usage:
#   scripts/mcp-config-check.sh [--latest] [AGENT]...
#
# AGENT is claude, codex, gemini, copilot, droid, opencode or pi. The
# default is all of them. The script:
#
#   1. installs the npm package of each agent, with the pinned version of
#      the Dockerfile of its official template (templates/<template>/
#      Dockerfile), into a temporary folder. With --latest, it installs
#      the latest npm version of each agent. The workflow
#      .github/workflows/agents-latest.yml uses --latest;
#   2. runs the Go test TestWriteMCPConfigHome, which writes a home folder
#      for each agent with the code of the guest agent: first an MCP entry
#      of the user, "user-docs", then the entry of Sandpit, "mcp-gateway";
#   3. runs the MCP commands of each agent with that home folder, and
#      checks that the agent lists both entries, with the URL of the
#      gateway and the type of a remote server.
#
# The commands of the agents try to connect to the servers. The names do
# not resolve, so each server shows as not connected. That is correct.
# The script never logs in and sends no prompt.
#
# Kiro CLI, Antigravity CLI, Cursor CLI, Goose and Grok Build have no npm
# package with their command, so the script does not check them. Their
# entries have the documented form of each vendor.
#
# The script runs on Linux, because the guest agent is Linux code. The
# exit code is 0 when each agent reads both entries, 1 when a check or an
# install fails, and 2 for a usage error.
#
# Environment:
#   NPM      the npm command (default: npm)
#   GO       the go command (default: go)
#   TMPDIR   the folder for the packages (about 1 GB)
#   TIMEOUT  the time limit of each agent command in seconds (default: 120)

set -eu

NPM="${NPM:-npm}"
GO="${GO:-go}"
TIMEOUT="${TIMEOUT:-120}"

ROOT=$(cd "$(dirname "$0")/.." && pwd)
GATEWAY_URL="http://mcp.sandpit.internal:8811/mcp"
USER_URL="https://user-docs.invalid/mcp"

usage() {
	echo "usage: $0 [--latest] [claude|codex|gemini|copilot|droid|opencode|pi]..." >&2
	exit 2
}

AGENTS=""
LATEST=0
for a in "$@"; do
	case "$a" in
	claude | codex | gemini | copilot | droid | opencode | pi) AGENTS="$AGENTS $a" ;;
	--latest) LATEST=1 ;;
	-h | --help) usage ;;
	*) echo "mcp-config-check: unknown agent $a" >&2 && usage ;;
	esac
done
[ -n "$AGENTS" ] || AGENTS="claude codex gemini copilot droid opencode pi"

case "$TIMEOUT" in
"" | *[!0-9]*) echo "mcp-config-check: TIMEOUT is not a number of seconds" >&2 && usage ;;
esac

# pinned_version prints the value of "ARG <name>=" in the Dockerfile of a
# template.
pinned_version() {
	v=$(sed -n "s/^ARG $2=//p" "$ROOT/templates/$1/Dockerfile")
	case "$v" in
	"" | *[!0-9A-Za-z.+-]*)
		echo "mcp-config-check: no pinned version $2 in templates/$1/Dockerfile" >&2
		exit 1
		;;
	esac
	echo "$v"
}

# latest_version prints the latest npm version of a package.
latest_version() {
	v=$("$NPM" view "$1" version 2>/dev/null) || v=""
	case "$v" in
	"" | *[!0-9A-Za-z.+-]*)
		echo "mcp-config-check: npm gave no good latest version of $1" >&2
		exit 1
		;;
	esac
	echo "$v"
}

# package prints the npm package of an agent with its pinned version, or
# with its latest version for --latest.
package() {
	case "$1" in
	claude) name=@anthropic-ai/claude-code template=claude-code arg=CLAUDE_CODE_VERSION ;;
	codex) name=@openai/codex template=codex arg=CODEX_VERSION ;;
	gemini) name=@google/gemini-cli template=gemini arg=GEMINI_CLI_VERSION ;;
	copilot) name=@github/copilot template=copilot arg=COPILOT_VERSION ;;
	droid) name=@factory/cli template=droid arg=DROID_VERSION ;;
	opencode) name=opencode-ai template=opencode arg=OPENCODE_VERSION ;;
	pi) name=@earendil-works/pi-coding-agent template=pi arg=PI_VERSION ;;
	esac
	if [ "$LATEST" = 1 ]; then
		v=$(latest_version "$name") || exit 1
	else
		v=$(pinned_version "$template" "$arg") || exit 1
	fi
	echo "$name@$v"
}

WORK=$(mktemp -d "${TMPDIR:-/tmp}/sandpit-mcp-check.XXXXXX")
trap 'rm -rf "$WORK"' EXIT INT TERM
PREFIX="$WORK/npm"
HOMES="$WORK/homes"
CWD="$WORK/work"
mkdir -p "$PREFIX" "$HOMES" "$CWD"

# The package of each agent goes into the variable package_AGENT, so that
# the script asks npm for the latest version only once.
PACKAGES=""
for a in $AGENTS; do
	p=$(package "$a")
	eval "package_$a=\$p"
	PACKAGES="$PACKAGES $p"
done
echo "mcp-config-check: installing$PACKAGES"
# shellcheck disable=SC2086 # one word for each package
if ! "$NPM" install --global --prefix "$PREFIX" --no-audit --no-fund --loglevel=error $PACKAGES >"$WORK/npm.log" 2>&1; then
	cat "$WORK/npm.log" >&2
	echo "mcp-config-check: npm install failed" >&2
	exit 1
fi

echo "mcp-config-check: writing the agent files with the guest agent code"
if ! (cd "$ROOT" && SANDPIT_MCP_CHECK_HOME="$HOMES" "$GO" test ./internal/guest/agent -run '^TestWriteMCPConfigHome$' -count=1 >"$WORK/go.log" 2>&1); then
	cat "$WORK/go.log" >&2
	echo "mcp-config-check: the Go test that writes the agent files failed" >&2
	exit 1
fi

# The template of Gemini CLI turns folder trust off. Here the user
# settings trust the folder of the commands, which has the same effect
# for the MCP servers.
if [ -d "$HOMES/gemini/.gemini" ]; then
	printf '{"%s": "TRUST_FOLDER"}\n' "$CWD" >"$HOMES/gemini/.gemini/trustedFolders.json"
fi

# run_agent AGENT ARG... runs the command of an agent with the arguments,
# its home folder and a clean environment, and writes the output to $OUT. The output has the token of
# the test, so the script shows it only with the token hidden.
OUT="$WORK/out"
run_agent() {
	agent=$1
	shift
	(cd "$CWD" && env -i PATH="$PREFIX/bin:$(dirname "$(command -v node)"):/usr/bin:/bin" \
		HOME="$HOMES/$agent" TERM=dumb NO_COLOR=1 CI=1 \
		DISABLE_AUTOUPDATER=1 CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 \
		CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1 ENABLE_CLAUDEAI_MCP_SERVERS=false \
		COPILOT_AUTO_UPDATE=false COPILOT_TELEMETRY_DISABLED=true OPENCODE_DISABLE_AUTOUPDATE=1 \
		FACTORY_DROID_AUTO_UPDATE_ENABLED=false PI_OFFLINE=1 \
		timeout "$TIMEOUT" "$PREFIX/bin/$agent" "$@" </dev/null >"$OUT" 2>&1) || true
}

# expect checks that the last output has each text.
FAILED=0
expect() {
	agent=$1
	what=$2
	shift 2
	for text in "$@"; do
		if ! grep -qF -- "$text" "$OUT"; then
			echo "mcp-config-check: $agent: $what has no \"$text\":" >&2
			sed 's/sandpit-mcp-[0-9a-f]*/sandpit-mcp-<token>/g' "$OUT" >&2
			FAILED=1
			return 1
		fi
	done
	return 0
}

# expect_one checks that the last output has one of the texts at least.
expect_one() {
	agent=$1
	what=$2
	shift 2
	for text in "$@"; do
		if grep -qF -- "$text" "$OUT"; then
			return 0
		fi
	done
	echo "mcp-config-check: $agent: $what has none of the texts: $*" >&2
	sed 's/sandpit-mcp-[0-9a-f]*/sandpit-mcp-<token>/g' "$OUT" >&2
	FAILED=1
	return 1
}

for a in $AGENTS; do
	ok=1
	case "$a" in
	claude)
		run_agent claude mcp get mcp-gateway
		# Newer versions of Claude Code hide the values of the headers.
		expect claude "claude mcp get" "Type: http" "URL: $GATEWAY_URL" &&
			expect_one claude "claude mcp get" "Authorization: Bearer sandpit-mcp-" "Authorization: [REDACTED]" || ok=0
		run_agent claude mcp list
		expect claude "claude mcp list" "mcp-gateway: $GATEWAY_URL (HTTP)" "user-docs: $USER_URL (HTTP)" || ok=0
		;;
	codex)
		run_agent codex mcp get mcp-gateway --json
		expect codex "codex mcp get" '"type": "streamable_http"' "\"url\": \"$GATEWAY_URL\"" '"Authorization": "Bearer sandpit-mcp-' || ok=0
		run_agent codex mcp list
		expect codex "codex mcp list" "mcp-gateway" "user-docs" "$USER_URL" || ok=0
		;;
	gemini)
		run_agent gemini mcp list
		expect gemini "gemini mcp list" "mcp-gateway: $GATEWAY_URL (http)" "user-docs: $USER_URL (http)" || ok=0
		;;
	copilot)
		run_agent copilot mcp get mcp-gateway
		expect copilot "copilot mcp get" "Type: http" "URL: $GATEWAY_URL" "Authorization:" "Tools: * (all)" || ok=0
		run_agent copilot mcp list
		expect copilot "copilot mcp list" "mcp-gateway (http)" "user-docs (http)" || ok=0
		;;
	droid)
		# Droid shows the transport of each server, and not its URL.
		run_agent droid mcp list
		expect droid "droid mcp list" "mcp-gateway" "user-docs" " http " || ok=0
		;;
	opencode)
		run_agent opencode mcp list
		expect opencode "opencode mcp list" "mcp-gateway" "$GATEWAY_URL" "user-docs" "$USER_URL" || ok=0
		;;
	pi)
		run_agent pi mcp list
		expect pi "pi mcp list" "mcp-gateway" "$GATEWAY_URL" "user-docs" "$USER_URL" || ok=0
		;;
	esac
	if [ "$ok" = 1 ]; then
		eval "p=\$package_$a"
		echo "mcp-config-check: $a ($p): reads mcp-gateway and keeps user-docs"
	fi
done

if [ "$FAILED" != 0 ]; then
	echo "mcp-config-check: FAILED" >&2
	exit 1
fi
echo "mcp-config-check: all agents read the MCP gateway entry"
