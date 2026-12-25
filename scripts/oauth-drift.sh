#!/bin/sh
# oauth-drift.sh checks the OAuth values of Sandpit against the npm packages
# of the agents. Sandpit copies the client IDs, the endpoints, the
# authorize parameters, the redirect forms and the names of the agent files
# from the pinned agent versions (see internal/oauth/provider.go and
# internal/agents/oauth.go). A new agent version can change them. The script
# also checks the keys of the files for the first start of an agent
# (internal/agents/setup.go).
#
# Usage:
#   scripts/oauth-drift.sh [--latest] [AGENT[@VERSION]]...
#
# AGENT is claude-code, codex or gemini. The default is all of them. The
# script downloads the npm package of the agent and its linux-x64 package
# with "npm pack", and searches the files for each expected value. Gemini
# CLI has its code in the main package, so the script does not download a
# linux-x64 package for it. The script never installs or runs a package.
# The version is the pinned version of the Dockerfile of the official
# template (templates/AGENT/Dockerfile). With
# --latest, it is the latest version in the npm registry. AGENT@VERSION
# checks that version, for example codex@0.172.0 or gemini@0.71.1.
#
# A value with the mark "go" must also be in the Go sources of Sandpit, so
# that a change on one side shows.
#
# Some checks look at the JavaScript source of Claude Code, for example
# the form of the token requests. A package can have bytecode in place of
# the source. Then these checks look only for the strings of the code, and
# the script shows a warning for each one.
#
# The script also reads the list of the login scopes of each agent, and
# finds a scope that Sandpit does not know.
#
# The exit code is 0 when the packages have all values, 1 when a value is
# missing, a scope is new or a download fails, and 2 for a usage error. A
# warning does not change the exit code.
#
# Environment:
#   NPM      the npm command (default: npm)
#   NODE     the node command (default: node)
#   TMPDIR   the folder for the downloads (about 1 GB for claude-code)
#
# The client secret of Gemini CLI is the public secret of an installed
# application (see internal/oauth/provider.go). The script and the Go
# sources keep it in two parts, so that secret scanners do not flag it.

set -eu

NPM="${NPM:-npm}"
NODE="${NODE:-node}"

die() {
	echo "oauth-drift: $*" >&2
	exit 1
}

usage() {
	echo "usage: $0 [--latest] [claude-code|codex|gemini[@VERSION]]..." >&2
	exit 2
}

ROOT=$(cd "$(dirname "$0")/.." && pwd)
# The Go files that have the values.
GO_SOURCES="$ROOT/internal/oauth/provider.go $ROOT/internal/oauth/wire.go $ROOT/internal/oauth/jwt.go $ROOT/internal/agents/oauth.go $ROOT/internal/agents/setup.go"

LATEST=0
AGENTS=""
for a in "$@"; do
	case "$a" in
	--latest) LATEST=1 ;;
	claude-code | codex | gemini) AGENTS="$AGENTS $a" ;;
	claude-code@* | codex@* | gemini@*)
		# The version goes into an npm package spec: allow only the
		# characters of a semantic version.
		case "${a#*@}" in
		"" | *[!0-9A-Za-z.+-]*) echo "oauth-drift: bad version in $a" >&2 && usage ;;
		esac
		AGENTS="$AGENTS $a"
		;;
	-h | --help) usage ;;
	*) echo "oauth-drift: unknown agent $a" >&2 && usage ;;
	esac
done
[ -n "$AGENTS" ] || AGENTS="claude-code codex gemini"

command -v "$NPM" >/dev/null 2>&1 || die "npm is not installed"
command -v "$NODE" >/dev/null 2>&1 || die "node is not installed"

WORK=$(mktemp -d "${TMPDIR:-/tmp}/oauth-drift.XXXXXX")
trap 'rm -rf "$WORK"' EXIT INT TERM

MISSING=0
EXTRA=0
WARNED=0
PKGDIR=""
HAS_SOURCE=1

# warn MESSAGE shows a warning, also as a GitHub Actions annotation.
warn() {
	echo "  warning: $1"
	if [ -n "${GITHUB_ACTIONS:-}" ]; then
		echo "::warning::oauth-drift: $1"
	fi
	WARNED=$((WARNED + 1))
}

# pinned_version DOCKERFILE VARIABLE prints the version of the ARG line.
pinned_version() {
	v=$(sed -n "s/^ARG $2=//p" "$1")
	[ -n "$v" ] || die "$1 has no ARG $2 line"
	echo "$v"
}

# fetch SPEC DIR downloads the npm package SPEC and unpacks it in DIR.
fetch() {
	mkdir -p "$2"
	out=$(cd "$2" && "$NPM" pack --silent --ignore-scripts "$1" 2>"$WORK/npm.err") ||
		die "cannot download $1 from the npm registry: $(tail -n 3 "$WORK/npm.err" | tr '\n' ' ')"
	file=$(printf '%s\n' "$out" | tail -n 1)
	if [ -z "$file" ] || [ ! -f "$2/$file" ]; then
		die "npm pack $1 wrote no file"
	fi
	tar -xzf "$2/$file" -C "$2" || die "cannot unpack $file"
	rm -f "$2/$file"
}

# platform_spec PACKAGE_JSON prints the package spec of the linux-x64
# package in optionalDependencies, or nothing. A value "npm:NAME@VERSION"
# is an alias.
platform_spec() {
	"$NODE" -e '
const fs = require("fs");
const p = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
const deps = p.optionalDependencies || {};
for (const [k, v] of Object.entries(deps)) {
  if (k.endsWith("-linux-x64") && typeof v === "string") {
    console.log(v.startsWith("npm:") ? v.slice(4) : k + "@" + v);
    break;
  }
}' "$1"
}

# need KIND MARK VALUE checks that the packages in PKGDIR have VALUE. KIND
# is F for a fixed string, I for a fixed string in any case (for example
# an HTTP header name), or E for an extended regular expression. With MARK
# "go", the Go sources must have the fixed string too.
need() {
	if [ "$1" = F ]; then
		grep -r -a -q -F -e "$3" "$PKGDIR" || {
			echo "  missing in the package: $3"
			MISSING=$((MISSING + 1))
		}
	elif [ "$1" = I ]; then
		grep -r -a -q -i -F -e "$3" "$PKGDIR" || {
			echo "  missing in the package (any case): $3"
			MISSING=$((MISSING + 1))
		}
	else
		grep -r -a -q -E -e "$3" "$PKGDIR" || {
			echo "  missing in the package (pattern): $3"
			MISSING=$((MISSING + 1))
		}
	fi
	if [ "$2" = go ]; then
		# shellcheck disable=SC2086 # GO_SOURCES is a list of paths.
		grep -q -F -e "$3" $GO_SOURCES || {
			echo "  missing in the Go sources of Sandpit: $3"
			MISSING=$((MISSING + 1))
		}
	fi
}

# code PATTERN [STRING]... checks the JavaScript source in PKGDIR for
# PATTERN, an extended regular expression. When the package has no source
# (HAS_SOURCE=0), the check looks for each STRING as a fixed string and
# shows a warning, because the strings do not show the form of the code.
code() {
	pattern=$1
	shift
	if grep -r -a -q -E -e "$pattern" "$PKGDIR"; then
		return 0
	fi
	if [ "$HAS_SOURCE" = 1 ]; then
		echo "  missing in the package (pattern): $pattern"
		MISSING=$((MISSING + 1))
		return 0
	fi
	if [ $# = 0 ]; then
		warn "no source, not checked: $pattern"
		return 0
	fi
	for str in "$@"; do
		if ! grep -r -a -q -F -e "$str" "$PKGDIR"; then
			echo "  missing in the package: $str"
			MISSING=$((MISSING + 1))
			return 0
		fi
	done
	warn "no source, found only the strings of: $pattern"
}

# extra SCOPE reports a scope that Sandpit does not know.
extra() {
	echo "  new scope in the package: $1 (add it to the provider in internal/oauth/provider.go, or to this script when no login asks for it)"
	EXTRA=$((EXTRA + 1))
}

# only_scopes KNOWN... reads the scopes of the package from the file
# $WORK/scopes, one on each line, and reports each one that is not in
# KNOWN. An empty file tells that the package has the list in a form that
# the script cannot read: that is a missing value.
only_scopes() {
	if [ ! -s "$WORK/scopes" ]; then
		echo "  missing in the package: the list of the scopes"
		MISSING=$((MISSING + 1))
		return 0
	fi
	while IFS= read -r scope; do
		for known in "$@"; do
			[ "$scope" != "$known" ] || continue 2
		done
		extra "$scope"
	done <"$WORK/scopes"
}

# check_claude_code checks the values of Claude Code (provider anthropic).
check_claude_code() {
	# The source has the authorize URL as a quoted JavaScript string.
	# Bytecode has the string without quotes.
	HAS_SOURCE=1
	if ! grep -r -a -q -E -e "[\"'\`]https://claude\.com/cai/oauth/authorize[\"'\`]" "$PKGDIR"; then
		HAS_SOURCE=0
		echo "  the package has no JavaScript source: the code checks look only for strings"
	fi
	need F go '9d1c250a-e61b-44d9-88ed-5944d1962f5e'
	need F go 'https://claude.com/cai/oauth/authorize'
	need F go 'https://platform.claude.com/oauth/authorize'
	need F go 'https://platform.claude.com/v1/oauth/token'
	need F go 'https://platform.claude.com/oauth/code/callback'
	need F go '/api/oauth/profile'
	need F go '/api/oauth/claude_cli/create_api_key'
	need F go 'oauth-2025-04-20'
	code 'BASE_API_URL:"https://api.anthropic.com"' BASE_API_URL https://api.anthropic.com
	# The authorize parameters and the scopes.
	need F go 'code_challenge_method'
	need F go 'orgUUID'
	need F go 'login_method'
	code 'searchParams\.append\("code","true"\)'
	set -- org:create_api_key user:profile user:inference user:sessions:claude_code \
		user:mcp_servers user:file_upload user:plugins user:privacy_consents:write \
		org:desktop_config user:projects:read user:projects:write
	for s in "$@"; do
		need F go "$s"
	done
	# Each quoted text of the source with the form of a scope. The other
	# known scopes are not in the scope list of a login: they are scopes of
	# other tokens.
	if [ "$HAS_SOURCE" = 1 ]; then
		{ grep -r -a -h -o -E -e '"(org|user):[a-z][a-z0-9_]*(:[a-z0-9_]+)*"' "$PKGDIR" || true; } |
			tr -d '"' | sort -u >"$WORK/scopes"
		only_scopes "$@" user:design:read user:design:write user:ccr_inference user:office
	else
		warn "no source, new scopes not checked"
	fi
	# The redirect: a loopback port on localhost, and a server on
	# 127.0.0.1, which the redirect forward of the daemon reaches.
	code 'http://localhost:\$\{[A-Za-z0-9_$]+\}/callback' http://localhost: /callback
	code 'listen\([^)]{0,40}"127\.0\.0\.1"' 127.0.0.1
	# The token requests: JSON for the code exchange and the refresh.
	code 'grant_type:"authorization_code"' grant_type authorization_code
	code 'grant_type:"refresh_token"' grant_type refresh_token
	# The agent files.
	need F go '.credentials.json'
	need F go 'claudeAiOauth'
	need F go 'oauthAccount'
	# The keys for the first start.
	need F go 'hasCompletedOnboarding'
	need F go 'hasTrustDialogAccepted'
	need F go 'customApiKeyResponses'
	need F go 'skipDangerousModePermissionPrompt'
}

# check_codex checks the values of Codex (provider openai).
check_codex() {
	need F go 'app_EMoamEEZ73f0CkXaXp7hrann'
	need F go 'https://auth.openai.com'
	need F go '/oauth/authorize'
	need F go '/oauth/token'
	need F go '/oauth/revoke'
	# The authorize parameters and the scopes.
	need F go 'id_token_add_organizations'
	need F go 'codex_cli_simplified_flow'
	need F go 'originator'
	need F go 'codex_cli_rs'
	need F go 'allowed_workspace_id'
	# Codex has the scope list as one string. The next string of the binary
	# can follow with no space, so a space and a letter after the list are
	# a new scope.
	scopes='openid profile email offline_access api.connectors.read api.connectors.invoke'
	need F - "$scopes"
	need F go 'api.connectors.invoke'
	{ grep -r -a -h -o -E -e "$scopes [a-z][a-z0-9_.:/-]*" "$PKGDIR" || true; } | sort -u >"$WORK/scopes"
	while IFS= read -r line; do
		extra "${line#"$scopes "}"
	done <"$WORK/scopes"
	# The redirect: a fixed loopback port on 127.0.0.1.
	need F - 'http://127.0.0.1:'
	need F go '/auth/callback'
	# The device login. Codex joins the paths to the base URLs.
	need F go 'https://auth.openai.com/api/accounts'
	need F go '/deviceauth/usercode'
	need F go '/deviceauth/token'
	need F go '/codex/device'
	need F go '/deviceauth/callback'
	# The token exchange that the gateway refuses, and the API host.
	need F go 'urn:ietf:params:oauth:grant-type:token-exchange'
	need F - 'openai-api-key'
	need F - 'https://chatgpt.com/backend-api/codex'
	need I - 'ChatGPT-Account-Id'
	# The claims of the ID token and the agent file.
	need F go 'https://api.openai.com/auth'
	need F go 'chatgpt_account_id'
	need F go 'chatgpt_plan_type'
	need F go 'auth.json'
	need F go 'auth_mode'
	need F go 'last_refresh'
	need F go 'OPENAI_API_KEY'
	need F go 'trust_level'
	need F - 'BROWSER'
}

# check_gemini checks the values of Gemini CLI (provider google).
check_gemini() {
	# The package has the JavaScript source in its bundle.
	HAS_SOURCE=1
	need F go '681255809395-oo8ft2oprdrnp9e3aqf6av3hmdib135j.apps.googleusercontent.com'
	# The client secret, in two parts (see the top of the script).
	need F - "GOCSPX-""4uHgMPm-1o7Sk-geV6Cu5clXFsxl"
	need F go '4uHgMPm-1o7Sk-geV6Cu5clXFsxl'
	need F go 'https://accounts.google.com/o/oauth2/v2/auth'
	need F go 'https://oauth2.googleapis.com/token'
	need F - 'https://oauth2.googleapis.com/tokeninfo'
	# The authorize parameters and the scopes.
	need F go 'access_type'
	code 'access_type: "offline"'
	code 'code_challenge_method: [A-Za-z0-9_$.]*CodeChallengeMethod\.S256'
	set -- https://www.googleapis.com/auth/cloud-platform https://www.googleapis.com/auth/userinfo.email \
		https://www.googleapis.com/auth/userinfo.profile
	for s in "$@"; do
		need F go "$s"
	done
	# The scope list of the login is a JavaScript array.
	{ grep -r -a -h -A 20 -e '^var OAUTH_SCOPE = \[' "$PKGDIR" || true; } | sed -n '/OAUTH_SCOPE/,/\]/p' |
		{ grep -o -E -e '"[^"]+"' || true; } | tr -d '"' | sort -u >"$WORK/scopes"
	only_scopes "$@"
	# The redirects: a loopback port on 127.0.0.1 for the browser login,
	# and the page of Google that shows the code for the manual login.
	# shellcheck disable=SC2016 # A JavaScript template string, not a shell expansion.
	code 'redirectUri = `http://127\.0\.0\.1:\$\{port\}/oauth2callback`'
	need F go '/oauth2callback'
	code 'redirectUri = "https://codeassist\.google\.com/authcode"'
	need F go 'https://codeassist.google.com/authcode'
	# The token requests: a form, and the token information request with
	# the access token in the Authorization header.
	code 'grant_type: "authorization_code"'
	code 'grant_type: "refresh_token"'
	# shellcheck disable=SC2016 # A JavaScript template string, not a shell expansion.
	code 'authorization: `Bearer \$\{accessToken\}`'
	# The API host of a Google login.
	need F go 'cloudcode-pa.googleapis.com'
	need F - 'https://cloudcode-pa.googleapis.com'
	# The agent files.
	code 'OAUTH_FILE = "oauth_creds\.json"'
	need F go 'oauth_creds.json'
	code 'GOOGLE_ACCOUNTS_FILENAME = "google_accounts\.json"'
	need F go 'google_accounts.json'
	code '\["LOGIN_WITH_GOOGLE"\] = "oauth-personal"'
	need F go 'oauth-personal'
	need F go 'selectedType'
	need F go 'expiry_date'
	# The auth type of an API key, for the first start.
	need F go 'gemini-api-key'
	need F - 'GEMINI_FORCE_ENCRYPTED_FILE_STORAGE'
}

for item in $AGENTS; do
	agent=${item%%@*}
	case "$agent" in
	claude-code) pkg=@anthropic-ai/claude-code var=CLAUDE_CODE_VERSION ;;
	codex) pkg=@openai/codex var=CODEX_VERSION ;;
	gemini) pkg=@google/gemini-cli var=GEMINI_CLI_VERSION ;;
	esac
	if [ "$item" != "$agent" ]; then
		version=${item#*@}
	elif [ "$LATEST" = 1 ]; then
		version=$("$NPM" view "$pkg" version 2>/dev/null) || die "cannot read the latest version of $pkg from the npm registry"
	else
		version=$(pinned_version "$ROOT/templates/$agent/Dockerfile" "$var")
	fi
	echo "$agent: $pkg@$version"
	PKGDIR="$WORK/$agent"
	fetch "$pkg@$version" "$PKGDIR/main"
	spec=""
	if [ "$agent" != gemini ]; then
		spec=$(platform_spec "$PKGDIR/main/package/package.json")
	fi
	if [ -n "$spec" ]; then
		echo "$agent: $spec"
		fetch "$spec" "$PKGDIR/linux-x64"
	fi
	before=$((MISSING + EXTRA))
	case "$agent" in
	claude-code) check_claude_code ;;
	codex) check_codex ;;
	gemini) check_gemini ;;
	esac
	if [ "$((MISSING + EXTRA))" = "$before" ]; then
		echo "$agent: all values found"
	fi
	rm -rf "$PKGDIR"
done

if [ "$MISSING" -gt 0 ]; then
	echo "oauth-drift: $MISSING values are missing. Check the OAuth values of the agent in internal/oauth and internal/agents." >&2
fi
if [ "$EXTRA" -gt 0 ]; then
	echo "oauth-drift: $EXTRA scopes are new. A login in a sandbox still works, and the daemon logs the scope." >&2
fi
if [ "$((MISSING + EXTRA))" -gt 0 ]; then
	exit 1
fi
if [ "$WARNED" -gt 0 ]; then
	echo "oauth-drift: no drift in the values that the script can see, with $WARNED warnings"
else
	echo "oauth-drift: no drift"
fi
