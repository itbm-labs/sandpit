package agents

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// The first start of an agent.
//
// An agent asks questions at its first start: the colours, the login
// method, the API key of the environment, the trust in the folder, and a
// warning about its own mode with no permission prompts. In a sandbox,
// Sandpit knows the answers. An agent with such questions has a setup
// adapter (Agent.Setup). At each start of a sandbox, the daemon gives the
// adapter the data of the sandbox (SetupInfo), and the adapter returns
// agent files with the answers. The guest agent writes them before the
// agent starts.
//
// The rules of a setup adapter:
//
//   - A value of the user stays. Each file has a Rule (see
//     guestproto.AgentFile), or it has a marker as the files of the OAuth
//     adapters.
//   - The trust in the workspace folder is safe, because the sandbox is
//     the boundary: the hooks and the MCP servers of a workspace run in
//     the sandbox. docs/security.md tells the user about it.
//   - The question about a mode with no permission prompts gets an answer
//     only when the start command turns this mode on. When the user starts
//     the agent with its permission prompts, the agent asks.
//   - The API key gets an approval only when it is the placeholder of the
//     sandbox. A key that the user gives with --env gets none.
//   - Without a credential, the agent shows its first screen, so that the
//     user can log in.
//
// The setting agent_setup turns the adapters off.

// The rules of a GuestFile. They are the constants of package guestproto,
// which this package does not import.
const (
	ruleDefaults = "defaults"
	ruleCreate   = "create"
)

// Setup answers the questions of the first start of an agent.
type Setup struct {
	// Files returns the agent files with the answers.
	Files func(SetupInfo) []GuestFile
}

// SetupInfo is the data of a sandbox for a setup adapter.
type SetupInfo struct {
	// Workdir is the guest path of the folder in which the agent starts.
	Workdir string
	// Command is the start command of the agent with its arguments.
	Command []string
	// Env is the environment of the agent.
	Env map[string]string
	// Key is the placeholder of the API key of the main credential service
	// of the agent (OAuth.Service), or "" when the sandbox has no such key.
	Key string
	// Login tells that the sandbox has an OAuth login for that service.
	Login bool
}

// hasArg tells if the start command has one of the arguments.
func (i SetupInfo) hasArg(args ...string) bool {
	return slices.ContainsFunc(i.Command, func(s string) bool { return slices.Contains(args, s) })
}

// hasEnv tells if one of the variables has a value.
func (i SetupInfo) hasEnv(names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return i.Env[n] != "" })
}

// SetupFiles returns the agent files that answer the questions of the
// first start, or nil when the agent has no setup adapter. The values can
// hold a part of a placeholder, so a log must use GuestFile.LogValue.
func (a Agent) SetupFiles(info SetupInfo) []GuestFile {
	if a.Setup == nil || a.Setup.Files == nil {
		return nil
	}
	files := a.Setup.Files(info)
	out := make([]GuestFile, len(files))
	for i, f := range files {
		out[i] = f.clone()
	}
	return out
}

// Claude Code (@anthropic-ai/claude-code 2.1.332).
//
// Claude Code keeps the end of its first start in ~/.claude.json, key
// hasCompletedOnboarding. The first start asks for the theme and then for
// the login, and it shows notes about security. The key
// customApiKeyResponses holds the last 20 characters of each API key of
// the environment that the user approved or rejected. The key projects
// holds the trust in each folder; the folder of the agent, or a parent
// folder, must be in it.
//
// ~/.claude/settings.json holds the theme, and with
// skipDangerousModePermissionPrompt the answer to the warning of
// --dangerously-skip-permissions. The theme "auto" is the first item of
// the theme question: it follows the colours of the terminal.

// claudeKeySuffix is the number of characters of an API key in
// customApiKeyResponses.
const claudeKeySuffix = 20

// claudeSetup is the setup adapter of claude.
var claudeSetup = &Setup{Files: func(i SetupInfo) []GuestFile {
	state := map[string]json.RawMessage{}
	settings := map[string]json.RawMessage{}
	if i.Workdir != "" {
		state["projects"] = rawJSON(map[string]any{i.Workdir: map[string]any{"hasTrustDialogAccepted": true}})
	}
	if i.Key != "" && i.Env["ANTHROPIC_API_KEY"] == i.Key {
		state["customApiKeyResponses"] = rawJSON(map[string]any{"approved": []string{lastBytes(i.Key, claudeKeySuffix)}})
	}
	if i.Login || i.hasEnv("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY") {
		state["hasCompletedOnboarding"] = rawJSON(true)
		settings["theme"] = rawJSON("auto")
	}
	if i.hasArg("--dangerously-skip-permissions") {
		settings["skipDangerousModePermissionPrompt"] = rawJSON(true)
	}
	return defaultFiles(
		GuestFile{Path: ".claude.json", Merge: state},
		GuestFile{Path: ".claude/settings.json", Merge: settings},
	)
}}

// lastBytes returns the last n bytes of s. A placeholder is ASCII.
func lastBytes(s string, n int) string { return s[max(0, len(s)-n):] }

// defaultFiles gives the rule "defaults" and the JSON format to each file
// that has a value.
func defaultFiles(files ...GuestFile) []GuestFile {
	var out []GuestFile
	for _, f := range files {
		if len(f.Merge) == 0 {
			continue
		}
		f.Rule = ruleDefaults
		if f.Format == "" {
			f.Format = "json"
		}
		out = append(out, f)
	}
	return out
}

// Codex CLI (@openai/codex 0.172.0).
//
// Codex does not read OPENAI_API_KEY for a session with a terminal. It
// needs the key in ~/.codex/auth.json, with the auth_mode "apikey", as
// "codex login --with-api-key" writes it. The tables
// [projects."<folder>"] of ~/.codex/config.toml hold the trust in each
// folder. The trust also sets the approval policy of Codex, so the adapter
// writes it only when the start command turns the approvals off.

// codexSetup is the setup adapter of codex.
var codexSetup = &Setup{Files: func(i SetupInfo) []GuestFile {
	var out []GuestFile
	if i.Key != "" {
		out = append(out, GuestFile{
			Path: ".codex/auth.json",
			Merge: map[string]json.RawMessage{
				"OPENAI_API_KEY": rawJSON(i.Key),
				"auth_mode":      rawJSON("apikey"),
				"last_refresh":   json.RawMessage("null"),
				"tokens":         json.RawMessage("null"),
			},
			Marker: FileMarker,
			Owned:  []string{i.Key},
			Mode:   0o600,
		})
	}
	if i.Workdir != "" && i.hasArg("--dangerously-bypass-approvals-and-sandbox", "--yolo") {
		out = append(out, defaultFiles(GuestFile{
			Path:   ".codex/config.toml",
			Merge:  map[string]json.RawMessage{i.Workdir: rawJSON(map[string]any{"trust_level": "trusted"})},
			Format: "toml-table",
			Under:  "projects",
		})...)
	}
	return out
}}

// Gemini CLI (@google/gemini-cli 0.71.1).
//
// Gemini CLI asks for the login method when ~/.gemini/settings.json has no
// security.auth.selectedType, also with GEMINI_API_KEY in the environment.
// The template turns the folder trust off.

// geminiKeyType is the auth type of an API key in the settings of Gemini
// CLI.
const geminiKeyType = "gemini-api-key"

// geminiSetup is the setup adapter of gemini. It replaces the auth type
// when the credential of the sandbox changed between a login and a key.
// Another auth type, for example "vertex-ai", stays.
var geminiSetup = &Setup{Files: func(i SetupInfo) []GuestFile {
	var auth string
	switch {
	case i.Login:
		auth = geminiAuthType
	case i.hasEnv("GEMINI_API_KEY") && !i.hasEnv("GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_GCA"):
		auth = geminiKeyType
	default:
		return nil
	}
	return defaultFiles(GuestFile{
		Path:  ".gemini/settings.json",
		Merge: map[string]json.RawMessage{"security": rawJSON(map[string]any{"auth": map[string]any{"selectedType": auth}})},
		Owned: []string{geminiAuthType, geminiKeyType},
	})
}}

// Kiro CLI (3.7.1).
//
// Kiro CLI keeps the trust in a folder in
// ~/.kiro/workspace-roots/<id>/permissions.yaml. The ID is the first 16
// hexadecimal digits of the SHA-256 of the path. JSON is also YAML, so the
// adapter makes the file when Kiro CLI has not made it. The setting
// chat.disableTrustAllConfirmation in ~/.kiro/settings/cli.json is the
// answer "do not ask again" to the warning of --trust-all-tools.

// kiroSetup is the setup adapter of kiro.
var kiroSetup = &Setup{Files: func(i SetupInfo) []GuestFile {
	var out []GuestFile
	if i.hasArg("--trust-all-tools", "-a") {
		out = append(out, defaultFiles(GuestFile{
			Path:  ".kiro/settings/cli.json",
			Merge: map[string]json.RawMessage{"chat.disableTrustAllConfirmation": rawJSON(true)},
		})...)
	}
	if i.Workdir != "" {
		sum := sha256.Sum256([]byte(i.Workdir))
		out = append(out, GuestFile{
			Path: ".kiro/workspace-roots/" + hex.EncodeToString(sum[:])[:16] + "/permissions.yaml",
			Merge: map[string]json.RawMessage{
				"rules":            json.RawMessage("[]"),
				"workspaceTrusted": rawJSON(true),
			},
			Rule: ruleCreate,
		})
	}
	return out
}}

// omittedEnv tells if the agent must not get the credential variable name.
func (a Agent) omittedEnv(name string) bool { return slices.Contains(a.OmitEnv, name) }

// CredentialEnv returns the credential variables env of a sandbox without
// the variables that the agent does not use (Agent.OmitEnv). A variable
// stays when it is the only one with its placeholder.
func (a Agent) CredentialEnv(env map[string]string) map[string]string {
	if len(a.OmitEnv) == 0 {
		return env
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if a.omittedEnv(k) {
			other := false
			for k2, v2 := range env {
				other = other || (v2 == v && !a.omittedEnv(k2))
			}
			if other {
				continue
			}
		}
		out[k] = v
	}
	return out
}
