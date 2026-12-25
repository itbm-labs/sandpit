package guestproto

import "encoding/json"

// The BROWSER shim and the agent files.
//
// When Config.Browser is set, the guest agent listens on BrowserSocket and
// makes the shim BrowserShim: a symbolic link to sandpit-init in the gVisor
// backend, and a copy of sandpit-init (mode 0755) in a microVM, where the
// boot share is gone after stage 0. The guest gets BROWSER=BrowserShim.
// When a guest program opens a URL, the shim sends the URL to the guest
// agent, and the guest agent gives it to the daemon on an OpBrowserAccept
// stream:
//
//   - OpBrowserAccept: the guest answers at once. When the shim connects,
//     the guest writes one BrowserOpen frame. The daemon checks the URL
//     and writes one BrowserResult frame. Then the stream ends. The daemon
//     keeps one such call open, so that the guest never opens a stream.
//
// The agent files are files in the home folder of the agent user, for
// example the credential file of an agent. The guest agent writes the
// files of Config.Files before the agent starts. OpAgentFiles writes the
// files of Request.Files in a running sandbox, and the guest answers with
// one Response frame.
//
// A BrowserOpen frame comes from the guest and is untrusted. The URL can
// be anything, and the daemon opens it only after its checks.

// Operations and features of the BROWSER shim and the agent files.
const (
	// OpBrowserAccept waits for one URL from the BROWSER shim. Feature:
	// FeatureBrowser.
	OpBrowserAccept = "browser.accept"
	// FeatureBrowser is the feature of OpBrowserAccept.
	FeatureBrowser = "browser"
	// OpAgentFiles writes the agent files of Request.Files. Feature:
	// FeatureAgentFiles.
	OpAgentFiles = "agent.files"
	// FeatureAgentFiles is the feature of OpAgentFiles.
	FeatureAgentFiles = "agent-files"
	// FeatureAgentFiles2 tells that the guest agent reads the fields
	// AgentFile.Format, AgentFile.Under and AgentFile.OwnedPrefix. The
	// daemon sends these fields only to a guest agent with this feature:
	// an older guest agent ignores them.
	FeatureAgentFiles2 = "agent-files-2"
	// FeatureAgentFiles3 tells that the guest agent reads the fields
	// AgentFile.Rule and AgentFile.Owned. The daemon sends a file with a
	// Rule only to a guest agent with this feature. An older guest agent
	// ignores Owned, and then it keeps the file.
	FeatureAgentFiles3 = "agent-files-3"
)

// Rules of an agent file (AgentFile.Rule).
const (
	// AgentFileRuleDefaults writes only the values that the file does not
	// have. The guest agent merges the objects of a JSON file at each
	// depth. In a TOML file, it adds only the tables that the file does
	// not have.
	AgentFileRuleDefaults = "defaults"
	// AgentFileRuleCreate writes the file only when it does not exist.
	// The guest agent does not read a file that exists, so it can have
	// another format, for example YAML.
	AgentFileRuleCreate = "create"
)

// Formats of an agent file (AgentFile.Format).
const (
	// AgentFileFormatJSON is a JSON file. The empty value is the same.
	AgentFileFormatJSON = "json"
	// AgentFileFormatTOMLTable is a TOML file. The guest agent writes the
	// merge keys as tables under the table AgentFile.Under.
	AgentFileFormatTOMLTable = "toml-table"
)

// The guest paths of the BROWSER shim. The folder is on a tmpfs of 64 KiB
// in the gVisor backend, and a folder in the /run tmpfs of a microVM.
// Sandpit makes it, so a mount or a shadow folder must not cover it.
const (
	BrowserSocketDir = "/run/sandpit-browser"
	BrowserSocket    = BrowserSocketDir + "/browser.sock"
	// BrowserShim is a symbolic link to sandpit-init, or a copy of it in a
	// microVM. sandpit-init runs as the shim when its program name is the
	// base name of BrowserShim.
	BrowserShim = BrowserSocketDir + "/sandpit-browser"
)

// Limits of the BROWSER shim and the agent files.
const (
	// MaxBrowserURL is the longest URL in bytes.
	MaxBrowserURL = 8 << 10
	// MaxAgentFiles is the largest number of agent files of a config or a
	// request.
	MaxAgentFiles = 8
	// MaxAgentFileSize is the largest size of the merge keys and values of
	// an agent file in bytes.
	MaxAgentFileSize = 64 << 10
	// MaxAgentFileData is the largest file in the guest in bytes, before
	// and after the merge. An agent keeps its own data in some of the
	// files, for example Claude Code in ~/.claude.json, so the limit is
	// much larger than MaxAgentFileSize.
	MaxAgentFileData = 4 << 20
	// MaxAgentFileOwned is the largest number of AgentFile.Owned values.
	MaxAgentFileOwned = 16
	// MaxAgentFilePath is the longest AgentFile.Path in bytes.
	MaxAgentFilePath = 256
)

// BrowserOpen is the frame of the guest on an OpBrowserAccept stream after
// the shim connects. The guest agent gets the PID from the peer
// credentials of the connection, and the command and the user from that
// process. The data is untrusted.
type BrowserOpen struct {
	URL     string `json:"url"`
	PID     int    `json:"pid"`
	Command string `json:"command"`
	User    string `json:"user"`
}

// BrowserResult is the answer of the daemon to a BrowserOpen frame.
type BrowserResult struct {
	// Opened tells that the host browser opened the URL.
	Opened bool `json:"opened"`
	// Message tells the user why the URL did not open, or what to do.
	Message string `json:"message,omitempty"`
}

// AgentFile is one agent file.
type AgentFile struct {
	// Path is relative to the home folder of the agent user, for example
	// ".claude/.credentials.json". It has at most MaxAgentFilePath bytes
	// and no ".." name.
	Path string `json:"path"`
	// Merge holds the top-level JSON keys to write into the file. The
	// guest agent keeps the other keys of the file.
	Merge map[string]json.RawMessage `json:"merge"`
	// KeepIfSet keeps the value of a key that the file has already.
	KeepIfSet bool `json:"keep_if_set,omitempty"`
	// Marker is a JSON key that marks the values that Sandpit writes. The
	// guest agent keeps a file when a merged key holds a value with no
	// marker, because Sandpit did not write that value.
	Marker string `json:"marker,omitempty"`
	// Mode holds the permission bits of the file, for example 0o600.
	Mode uint32 `json:"mode,omitempty"`
	// Format is the format of the file: AgentFileFormatJSON (also the
	// empty value) or AgentFileFormatTOMLTable. A file with Under needs a
	// format.
	Format string `json:"format,omitempty"`
	// Under tells where the merge keys go: the JSON object path or the
	// TOML table name, for example "mcpServers". Empty means the top
	// level of a JSON file.
	Under string `json:"under,omitempty"`
	// OwnedPrefix marks the entries that belong to Sandpit: the guest
	// agent replaces an entry whose value starts with this prefix, and
	// keeps the other entries.
	OwnedPrefix string `json:"owned_prefix,omitempty"`
	// Rule tells when the guest agent writes a value: empty, or
	// AgentFileRuleDefaults or AgentFileRuleCreate.
	Rule string `json:"rule,omitempty"`
	// Owned holds text values that Sandpit writes, for example the
	// placeholder of an API key. With AgentFileRuleDefaults, the guest
	// agent replaces such a value. With Marker, the file belongs to
	// Sandpit when a top-level key has such a value or a value with the
	// marker, and the guest agent then replaces all merge keys.
	Owned []string `json:"owned,omitempty"`
}
