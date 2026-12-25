// Package agentdef reads an agent file: one YAML file with which a user
// adds an agent of their own, or changes a built-in agent, with no Go code.
//
// # The file
//
//	version: 1
//	name: aider
//	description: Aider, a pair programmer that edits files
//	build:
//	  install: ["uv tool install aider-chat==0.86.2"]
//	command: [aider]
//	permission_flags: [--yes-always]
//	prompt: [aider, --message, "{prompt}"]
//	resume: [--restore-chat-history]
//	services: [openai]
//	hosts: ["api.openai.com:443"]
//
// The folder examples/agents has complete files.
//
// Parse decodes the file. The decode is strict: an unknown key, a key that
// is given two times, a YAML alias, a value of the wrong type and a second
// YAML document are errors. Each error tells the file, the line and the
// column, for example "aider.yaml:11:9: hosts[0]: bad host pattern ...". JSON
// is also valid, because YAML includes it. docs/schemas/agent.schema.json is
// the JSON schema of the file, for an editor; a test keeps it the same as
// the decoder.
//
// # Where the sandbox comes from
//
// An agent has one base:
//
//   - image: a template reference, as in --template.
//   - build: a base image and install lines. The daemon makes the template
//     at the first create, in a sandbox with no credentials (package
//     sandbox).
//   - kits: kit references. The workload kit gives the image and the
//     commands, and the user approves the permissions of the kits.
//   - extends: a built-in agent, which gives each value that the file does
//     not set. A file whose name is the name of a built-in agent changes
//     that agent. An image or a build can also be set.
//
// Definition.Adapter makes the agent adapter (package agents) from the
// file. The OCI labels of an image do not change an agent that extends no
// built-in agent, and the labels of an image that the file gives change no
// agent. So the file shows all that the agent gets.
//
// # The store
//
// The daemon keeps each file as it is in the folder paths.AgentsDir, with
// the name of the agent (Store). It reads the file for each use, so a change
// of the user in an editor works at once. A sandbox keeps a copy of the
// definition: a change or a removal of the file does not change a sandbox
// that exists.
//
// # Trust
//
// A file can come from the internet. It cannot run a command on the host. But
// it gives an agent hosts and credential services, so a client must show them
// and ask the user before it sends such a file to the daemon. It can also name
// an image in a path of the host, which the daemon reads: a client must refuse
// such a reference (Definition.HostRefs) in a file that is not from the user.
// A file must not hold a secret: Parse refuses a value of a credential
// variable that looks like a real key.
package agentdef

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Version is the version of the file format.
const Version = 1

// Limits of an agent file.
const (
	// MaxFileSize is the largest agent file in bytes.
	MaxFileSize = 256 << 10
	// MaxName is the longest name of an agent in bytes.
	MaxName = 32

	maxDescription = 200
	maxList        = 128
	maxArg         = 4 << 10
	maxEnvValue    = 32 << 10
	maxInstall     = 64
	maxInstallLine = 16 << 10
	maxRef         = 1 << 10
	maxPath        = 512
)

// Placeholders of an agent file.
const (
	// FlagsPlaceholder is the item of a command that the permission flags
	// replace.
	FlagsPlaceholder = "{permission_flags}"
	// BuiltinPlaceholder is the item of Services and of Hosts that the
	// values of the built-in agent replace.
	BuiltinPlaceholder = "{builtin}"
	// workspacePlaceholder and homePlaceholder are texts in the content of
	// a file that the guest paths of the workspace and of the home folder
	// replace.
	workspacePlaceholder = "{workspace}"
	homePlaceholder      = "{home}"
)

// Users of an install line.
const (
	UserRoot  = "root"
	UserAgent = "agent"
)

// Definition is the content of an agent file. The state file of a sandbox
// holds a copy of it.
type Definition struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Extends is the built-in agent that gives the values that the file does
	// not set, or empty. Parse sets it for a file with the name of a
	// built-in agent.
	Extends string `json:"extends,omitempty"`

	// Image is a template reference. At most one of Image, Build and Kits
	// is set.
	Image string `json:"image,omitempty"`
	Build *Build `json:"build,omitempty"`
	Kits  []Kit  `json:"kits,omitempty"`

	// Command is the start command, and Prompt the command for one prompt.
	// An item FlagsPlaceholder stands for the permission flags; without
	// one, the flags go to the end. Nil means the value of Extends.
	Command []string `json:"command,omitempty"`
	Prompt  []string `json:"prompt,omitempty"`
	// Resume are the arguments after Command that open the last
	// conversation.
	Resume []string `json:"resume,omitempty"`
	// PermissionFlags are the flags that let the agent work with no
	// question. Nil means the flags of Extends, and an empty list no flags.
	PermissionFlags []string `json:"permission_flags"`

	Env map[string]string `json:"env,omitempty"`
	// Services are credential services, and Hosts are host patterns. Nil
	// means the values of Extends.
	Services []string `json:"services"`
	Hosts    []string `json:"hosts"`

	// Files are text files in the home folder of the agent user.
	Files []File `json:"files,omitempty"`
	// WorkspaceTrust is the file that tells the agent that the user trusts
	// the workspace, or nil.
	WorkspaceTrust *File `json:"workspace_trust,omitempty"`
	// State are the paths that a saved template leaves out.
	State []string `json:"state,omitempty"`
	// MCP is the file in which the agent reads its MCP servers, or nil.
	MCP *MCP `json:"mcp,omitempty"`
	// Model tells how the agent uses another model server. Nil means the
	// value of Extends.
	Model *Model `json:"model,omitempty"`
}

// Build tells how the daemon makes the template of an agent.
type Build struct {
	// Base is the template reference of the base image. Empty means the
	// template of the built-in agent of the definition, or the base image of
	// the daemon settings when it has none.
	Base string `json:"base,omitempty"`
	// Install are shell lines that run in the base image, in this order.
	Install []Install `json:"install"`
	// Hosts are host patterns that the build can reach, in addition to the
	// network policy.
	Hosts []string `json:"hosts,omitempty"`
}

// Install is one install line.
type Install struct {
	Run string `json:"run"`
	// User is UserRoot or UserAgent.
	User string `json:"user"`
}

// Kit is one kit of an agent.
type Kit struct {
	Ref  string            `json:"ref"`
	Args map[string]string `json:"args,omitempty"`
}

// File is one text file in the home folder of the agent user.
type File struct {
	// Path starts with "~/".
	Path string `json:"path"`
	Text string `json:"text"`
	// Mode holds the permission bits. Zero means 0o600.
	Mode uint32 `json:"mode,omitempty"`
	// Overwrite writes the file at each start of the sandbox. Without it, a
	// file that exists stays.
	Overwrite bool `json:"overwrite,omitempty"`
}

// MCP is the file in which an agent reads its MCP servers.
type MCP struct {
	// Path starts with "~/". A name that ends with .toml is a TOML file,
	// and each other file is a JSON file.
	Path string `json:"path"`
	// Key is the key of the servers, for example "mcpServers".
	Key string `json:"key"`
	// URLKey is the key of a server that holds its URL.
	URLKey string `json:"url_key,omitempty"`
	// Type is the value of the key "type" of a server, or empty.
	Type string `json:"type,omitempty"`
}

// Clone returns a deep copy of d.
func (d *Definition) Clone() *Definition {
	if d == nil {
		return nil
	}
	c, err := decodeJSON(d)
	if err != nil {
		// A struct of texts, lists and maps always encodes.
		panic("agentdef: " + err.Error())
	}
	return c
}

// Equal tells if d and o have the same values. Each of them can be nil.
func (d *Definition) Equal(o *Definition) bool {
	if d == nil || o == nil {
		return d == o
	}
	a, errA := json.Marshal(d)
	b, errB := json.Marshal(o)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// Digest returns the SHA-256 of the values of d as hexadecimal digits, or ""
// for nil. Equal definitions have the same digest.
func (d *Definition) Digest() string {
	if d == nil {
		return ""
	}
	data, err := json.Marshal(d)
	if err != nil {
		// A struct of texts, lists and maps always encodes.
		panic("agentdef: " + err.Error())
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Error is an error at one place of an agent file.
type Error struct {
	// File is the name of the file, as the caller gave it.
	File string
	// Line and Col start at 1. Zero means that the place is not known.
	Line, Col int
	// Field is the path of the value, for example "build.install[1]".
	Field string
	Msg   string
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(e.File)
	if e.Line > 0 {
		fmt.Fprintf(&b, ":%d", e.Line)
		if e.Col > 0 {
			fmt.Fprintf(&b, ":%d", e.Col)
		}
	}
	b.WriteString(": ")
	if e.Field != "" {
		b.WriteString(e.Field + ": ")
	}
	b.WriteString(e.Msg)
	return b.String()
}

// Errors returns each *Error in err, which can be a joined error.
func Errors(err error) []*Error {
	var one *Error
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var out []*Error
		for _, e := range joined.Unwrap() {
			out = append(out, Errors(e)...)
		}
		return out
	}
	if errors.As(err, &one) {
		return []*Error{one}
	}
	return nil
}
