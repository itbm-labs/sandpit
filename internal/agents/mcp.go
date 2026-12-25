package agents

import (
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// MCP gateway entries of the agents.
//
// The guest of each sandbox that is not a helper can reach the MCP gateway
// at netconf.MCPURL. The daemon gives the guest two variables at each
// start, with the names of the kit contract: GuestEnvMCPURL holds the URL
// of the gateway, and GuestEnvMCPToken holds the token of the sandbox. A
// client sends the token in the header "Authorization: Bearer <token>".
//
// An agent that reads its MCP servers from a configuration file has an
// MCP adapter (Agent.MCP). The adapter makes one agent file with one
// entry, MCPEntryName, in the place where the agent reads its MCP servers.
// The guest agent merges the entry into the file and keeps the entries of
// the user (see guestproto.AgentFile.Under and OwnedPrefix). The shell
// agent has no adapter: a program in a shell sandbox reads the variables.
//
// The entry of an MCP adapter holds the token, so the guest agent writes
// the file with mode 0600. The token works only in its own sandbox: the
// gateway of another sandbox refuses it.
//
// Docker Agent ("docker-agent") also has no adapter. Its configuration
// file is also its agent file, and an entry in that file must have a
// reference from an agent. Thus the guest agent cannot remove a stale
// entry safely. Instead, the official template makes the agent file
// DockerAgentFile with the entry MCPEntryName. The entry reads the two
// variables when Docker Agent runs. The gateway has a private address, so
// the entry sets allow_private_ips: Docker Agent does not connect to a
// private address without it. When the gateway is off, the variables
// are not set, so the entry cannot start. Docker Agent then shows a
// warning and continues with its other tools. The file holds no token.

// MCPEntryName is the name of the MCP server entry that Sandpit writes
// into the configuration of an agent.
const MCPEntryName = "mcp-gateway"

// The guest variables of the MCP gateway. They have the names of the kit
// contract, so that kit hooks can use them with no change.
const (
	// GuestEnvMCPURL holds the URL of the MCP gateway.
	GuestEnvMCPURL = "MCP_GATEWAY_URL"
	// GuestEnvMCPToken holds the token that the guest sends to the MCP
	// gateway (the sentinel of the kit contract).
	GuestEnvMCPToken = "MCP_SENTINEL_TOKEN_NAME"
)

// MCPAdapter writes the MCP gateway entry into the configuration file of
// an agent.
type MCPAdapter struct {
	// Files returns the agent files with the entry MCPEntryName for the
	// URL of the gateway and the token of the sandbox. The files set
	// Format and Under, and a JSON file sets OwnedPrefix (see
	// MCPOwnedPrefix). Only a guest agent with
	// guestproto.FeatureAgentFiles2 can write them.
	Files func(url, token string) []GuestFile
	// NeedsServers tells that the agent shows an error for a server with
	// no tools, no prompts and no resources. The sandbox then gets the
	// entry only when the gateway has a server for it. The other agents
	// accept such a server, and then see a new server with no restart.
	NeedsServers bool
}

// MCPFiles returns the agent files with the MCP gateway entry of the
// agent, or nil when the agent has no MCP adapter. The values of the
// files hold the token, so a log must use GuestFile.LogValue.
func (a Agent) MCPFiles(gatewayURL, token string) []GuestFile {
	if a.MCP == nil || a.MCP.Files == nil {
		return nil
	}
	files := a.MCP.Files(gatewayURL, token)
	out := make([]GuestFile, len(files))
	for i, f := range files {
		out[i] = f.clone()
	}
	return out
}

// MCPRemovalFiles returns the agent files that remove the MCP gateway
// entry of the agent: each merge key has the value null. The guest agent
// removes only an entry that Sandpit wrote, and keeps an entry of the
// user with the same name. It returns nil when the agent has no MCP
// adapter.
func (a Agent) MCPRemovalFiles(gatewayURL string) []GuestFile {
	files := a.MCPFiles(gatewayURL, "")
	for i := range files {
		files[i].Mode = 0
		for _, k := range slices.Sorted(maps.Keys(files[i].Merge)) {
			files[i].Merge[k] = json.RawMessage("null")
		}
	}
	return files
}

// MCPOwnedPrefix returns the owned prefix of the MCP entries for the URL
// of the gateway: the scheme, the host and the next character, for
// example "http://mcp.sandpit.internal:". An entry with a URL that starts
// with it belongs to Sandpit, also after a change of the port or the
// path. It returns "" for a URL with no scheme or host.
func MCPOwnedPrefix(gatewayURL string) string {
	u, err := url.Parse(gatewayURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	host, sep := u.Host, "/"
	if port := u.Port(); port != "" {
		host, sep = strings.TrimSuffix(host, ":"+port), ":"
	}
	return u.Scheme + "://" + host + sep
}

// mcpJSONFile returns a function that makes a JSON agent file with the
// entry MCPEntryName under the key path under. entry makes the value of
// the entry.
func mcpJSONFile(path, under string, entry func(url, token string) map[string]any) func(url, token string) []GuestFile {
	return func(gatewayURL, token string) []GuestFile {
		return []GuestFile{{
			Path:        path,
			Merge:       map[string]json.RawMessage{MCPEntryName: rawJSON(entry(gatewayURL, token))},
			Mode:        0o600,
			Format:      "json",
			Under:       under,
			OwnedPrefix: MCPOwnedPrefix(gatewayURL),
		}}
	}
}

// mcpAuthHeaders returns the HTTP headers with the token.
func mcpAuthHeaders(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// The MCP adapters of the agents. Each comment names the documented form
// of the entry; scripts/mcp-config-check.sh checks each agent with its
// pinned version.
var (
	// claudeMCP: Claude Code reads ~/.claude.json, the key mcpServers,
	// with "type": "http" for a remote server.
	claudeMCP = &MCPAdapter{Files: mcpJSONFile(".claude.json", "mcpServers", func(u, t string) map[string]any {
		return map[string]any{"type": "http", "url": u, "headers": mcpAuthHeaders(t)}
	})}
	// codexMCP: Codex reads ~/.codex/config.toml, the tables
	// [mcp_servers.<name>] with url and http_headers for a streamable
	// HTTP server. The guest agent keeps its tables in a block, so the
	// file has no OwnedPrefix.
	codexMCP = &MCPAdapter{Files: func(u, t string) []GuestFile {
		return []GuestFile{{
			Path:   ".codex/config.toml",
			Merge:  map[string]json.RawMessage{MCPEntryName: rawJSON(map[string]any{"url": u, "http_headers": mcpAuthHeaders(t)})},
			Mode:   0o600,
			Format: "toml-table",
			Under:  "mcp_servers",
		}}
	}}
	// geminiMCP: Gemini CLI reads ~/.gemini/settings.json, the key
	// mcpServers, with httpUrl for a streamable HTTP server. It shows "MCP
	// issues detected" for a gateway with no servers.
	geminiMCP = &MCPAdapter{NeedsServers: true, Files: mcpJSONFile(".gemini/settings.json", "mcpServers", func(u, t string) map[string]any {
		return map[string]any{"httpUrl": u, "headers": mcpAuthHeaders(t)}
	})}
	// copilotMCP: GitHub Copilot CLI reads ~/.copilot/mcp-config.json,
	// the key mcpServers, with "type": "http" and the tools to allow.
	copilotMCP = &MCPAdapter{Files: mcpJSONFile(".copilot/mcp-config.json", "mcpServers", func(u, t string) map[string]any {
		return map[string]any{"type": "http", "url": u, "headers": mcpAuthHeaders(t), "tools": []string{"*"}}
	})}
	// opencodeMCP: OpenCode reads ~/.config/opencode/opencode.json, the
	// key mcp, with "type": "remote".
	opencodeMCP = &MCPAdapter{Files: mcpJSONFile(".config/opencode/opencode.json", "mcp", func(u, t string) map[string]any {
		return map[string]any{"type": "remote", "url": u, "enabled": true, "headers": mcpAuthHeaders(t)}
	})}
	// kiroMCP: Kiro CLI reads ~/.kiro/settings/mcp.json, the key
	// mcpServers, with url for a remote server.
	kiroMCP = &MCPAdapter{Files: mcpJSONFile(".kiro/settings/mcp.json", "mcpServers", func(u, t string) map[string]any {
		return map[string]any{"url": u, "headers": mcpAuthHeaders(t)}
	})}
	// antigravityMCP: the Antigravity CLI reads
	// ~/.gemini/config/mcp_config.json, the key mcpServers, with serverUrl
	// for a remote server.
	antigravityMCP = &MCPAdapter{Files: mcpJSONFile(".gemini/config/mcp_config.json", "mcpServers", func(u, t string) map[string]any {
		return map[string]any{"serverUrl": u, "headers": mcpAuthHeaders(t)}
	})}
	// cursorMCP: Cursor CLI reads ~/.cursor/mcp.json, the key mcpServers,
	// with url for a remote server.
	cursorMCP = &MCPAdapter{Files: mcpJSONFile(".cursor/mcp.json", "mcpServers", func(u, t string) map[string]any {
		return map[string]any{"url": u, "headers": mcpAuthHeaders(t)}
	})}
	// droidMCP: Droid reads ~/.factory/mcp.json, the key mcpServers, with
	// "type": "http" for a streamable HTTP server.
	droidMCP = &MCPAdapter{Files: mcpJSONFile(".factory/mcp.json", "mcpServers", func(u, t string) map[string]any {
		return map[string]any{"type": "http", "url": u, "headers": mcpAuthHeaders(t), "disabled": false}
	})}
	// gooseMCP: Goose keeps its extensions in a YAML file, which the guest
	// agent cannot change. It also reads the files that the variable
	// GOOSE_ADDITIONAL_CONFIG_FILES names, so the entry has its own JSON
	// file, and the goose script of the template sets the variable.
	gooseMCP = &MCPAdapter{Files: mcpJSONFile(".config/goose/sandpit.json", "extensions", func(u, t string) map[string]any {
		return map[string]any{
			"enabled": true, "type": "streamable_http", "name": MCPEntryName,
			"description": "The MCP servers of the Sandpit MCP gateway",
			"uri":         u, "headers": mcpAuthHeaders(t), "timeout": 300,
		}
	})}
	// grokMCP: Grok Build reads ~/.grok/config.toml, the tables
	// [mcp_servers.<name>] with url and headers. As for codex, the guest
	// agent keeps its tables in a block.
	grokMCP = &MCPAdapter{Files: func(u, t string) []GuestFile {
		return []GuestFile{{
			Path:   ".grok/config.toml",
			Merge:  map[string]json.RawMessage{MCPEntryName: rawJSON(map[string]any{"url": u, "headers": mcpAuthHeaders(t)})},
			Mode:   0o600,
			Format: "toml-table",
			Under:  "mcp_servers",
		}}
	}}
	// piMCP: Pi reads ~/.pi/agent/mcp.json, the key mcpServers, with url
	// for a streamable HTTP server.
	piMCP = &MCPAdapter{Files: mcpJSONFile(".pi/agent/mcp.json", "mcpServers", func(u, t string) map[string]any {
		return map[string]any{"url": u, "headers": mcpAuthHeaders(t)}
	})}
)
