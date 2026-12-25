package agents

import (
	"encoding/json"
	"slices"
)

// New returns a copy of a that Sandpit supports. Package agentdef uses it
// for the adapter of an agent that an agent file describes.
func New(a Agent) Agent {
	a = a.clone()
	a.available = true
	return a
}

// ReplaceFlags returns argv with the flags with in the place of the flags
// old. When argv does not have the flags old next to each other, with goes
// to the end of argv.
func ReplaceFlags(argv, old, with []string) []string {
	if len(old) > 0 {
		for i := 0; i+len(old) <= len(argv); i++ {
			if slices.Equal(argv[i:i+len(old)], old) {
				return slices.Concat(argv[:i], with, argv[i+len(old):])
			}
		}
	}
	return slices.Concat(argv, with)
}

// MCPFile describes the configuration file in which an agent reads its MCP
// servers. Adapter makes the MCP adapter of the agent from it.
type MCPFile struct {
	// Path is the path of the file, relative to the home folder.
	Path string
	// TOML tells that the file is a TOML file, and not a JSON file.
	TOML bool
	// Under is the key of the servers, for example "mcpServers". A dot
	// separates the names of nested keys.
	Under string
	// URLKey is the key of an entry that holds the URL of the server.
	URLKey string
	// Type is the value of the key "type" of an entry. Empty means that
	// the entry does not have the key.
	Type string
}

// Adapter returns the MCP adapter for the file.
func (f MCPFile) Adapter() *MCPAdapter {
	entry := func(url, token string) map[string]any {
		e := map[string]any{f.URLKey: url, "headers": mcpAuthHeaders(token)}
		if f.Type != "" {
			e["type"] = f.Type
		}
		return e
	}
	if !f.TOML {
		return &MCPAdapter{Files: mcpJSONFile(f.Path, f.Under, entry)}
	}
	return &MCPAdapter{Files: func(url, token string) []GuestFile {
		return []GuestFile{{
			Path:   f.Path,
			Merge:  map[string]json.RawMessage{MCPEntryName: rawJSON(entry(url, token))},
			Mode:   0o600,
			Format: "toml-table",
			Under:  f.Under,
		}}
	}}
}
