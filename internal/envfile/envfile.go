// Package envfile reads an environment file (sandpit.yaml) and makes its
// sandboxes with the API of the daemon. It runs on the client side: the
// CLI commands "sandpit env up" and "sandpit env down" use it, and the
// desktop app can use it too. It imports no CLI code.
//
// # The file
//
// An environment file lists the sandboxes of a project:
//
//	version: 1
//	sandboxes:
//	  web:
//	    agent: claude
//	    workspace: .
//	    ports: ["8080:3000"]
//	    network:
//	      allow: ["registry.npmjs.org"]
//	    setup: ["npm ci"]
//
// Find looks for the file: sandpit.yaml in a folder, then in each parent
// folder. The search stops after the first folder that has .git (a file or
// a folder), or at the home folder or the root folder. Load reads at most
// MaxFileSize bytes. The decode is strict: an unknown key, a key that is
// given twice, a YAML alias, a value of the wrong type and a second YAML
// document are errors. Each error tells the file, the line and the column,
// for example "sandpit.yaml:12:7: sandboxes.web.ports[0]: bad port ...".
// Validate checks the values. Relative paths in the file are relative to
// the folder of the file.
//
// The file cannot run a command on the host and cannot hold a secret
// value: there are no keys for them, so the strict decode refuses them. An
// env variable that is a guest variable of a credential service or of a
// custom secret is refused, because a real value there would reach the
// guest. Use the secrets key: secrets.require names secrets that must
// exist, and secrets.custom defines custom secrets of the sandbox. Apply
// asks for their values with Prompter.Secret.
//
// # The local file
//
// A file sandpit.local.yaml in the folder of sandpit.yaml holds the values
// of one person. Load merges it with the shared file before the decode, so
// all checks, the plan and the digest are of the merged file. An error
// names the file that has the bad value. See LocalFileName for the merge
// rules, and LoadOptions for a load with no local file.
//
// # Plan and apply
//
// NewPlan compares the file with the daemon. It finds each sandbox by its
// labels LabelFile and LabelKey. A sandbox with no labels is found by the
// name of the entry, or by its workspace, agent and mode, with a warning.
// Labels are fixed at create, so such a sandbox keeps no labels. Each item
// of the plan tells what Apply changes:
//
//   - A missing sandbox: ask for the values of its custom secrets, create
//     it (stopped, with the labels), define the custom secrets, add its
//     env rules, publish its ports, start it, run the setup lines once,
//     and start the agent with no terminal attached. When a step before
//     the setup fails, Apply removes the new sandbox again, so that the
//     next Apply runs the setup. When a setup line fails, the sandbox
//     stays, and the next Apply continues with that line (setup.go).
//   - A sandbox that exists: the create-time fields that differ from the
//     file are drift (Item.Drift). Apply warns, or with
//     ApplyOptions.Recreate removes the sandbox and makes it again. Apply
//     reconciles the env rules, the published ports and the custom
//     secrets, starts a stopped sandbox and starts the agent. Setup
//     lines that ran do not run again, except after Plan.RerunSetup.
//
// The env rules of a sandbox are the policy rules with the source env and
// the sandbox scope. Apply removes the env rules that the file does not
// have, and adds the missing ones. It publishes the missing ports, and
// removes a published port only when it overlaps a port of the file. It
// never removes a secret.
//
// Item.Sensitive lists the parts of an entry that widen what the sandbox
// can do: a workspace or a mount outside the folder of the file, network
// rules, secrets, SSH agent forwarding, a published port on an address
// that is not a loopback address, the gvisor backend and each MCP server.
// Item.Settings lists the other parts. The caller shows all of them before it
// asks the user (Item.Changes, Item.Details).
//
// Down stops the sandboxes of a file, or removes them with
// DownOptions.Remove. A missing sandbox is not an error.
//
// # MCP servers
//
// The mcp key of the file defines MCP servers, in the form of the mcp key
// of an sbxenv file: a server has a name and a url, or a name, a command
// and args:
//
//	mcp:
//	  servers:
//	    - {name: linear, url: "https://mcp.linear.app/mcp", auth: {oauth: true}}
//	    - {name: fetch, command: uvx, args: [mcp-server-fetch]}
//	sandboxes:
//	  web: {agent: claude, mcp: [linear]}
//
// The mcp key of an entry selects the servers of the sandbox. With
// no mcp key, the sandbox gets all servers of the file. Apply puts each
// server as a definition with the source env in the scope of the sandbox,
// so the definition applies to that sandbox only. The daemon does not
// approve such a definition: the user approves it with "sandpit mcp
// approve". A definition keeps its approval while the file does not change
// it. Apply removes the definitions with the source env of the scope that
// the file does not have. It never changes a definition with the source
// user: when the scope has one with the same name, Apply warns and keeps
// it. Down with DownOptions.Remove removes the definitions with the source
// env of each sandbox that it removes.
//
// # Trust
//
// An agent can change the file in a sandbox in direct mode. So the caller
// must show the plan and ask the user before the first Apply of a file,
// and each time the file changes. TrustStore keeps, for each absolute file
// path, the digest of the plan (Plan.Digest) that the user accepted. It is
// the SHA-256 digest of the normalised file (File.Digest) and of the real
// host paths of the workspaces and the mount sources. The normalised form
// is the decoded content, so a change of a comment or of the layout keeps
// the digest. An agent can also change a symbolic link in the folder of
// the file: then the real path changes, and so does the digest. Apply
// refuses to create a sandbox when a real path changed after NewPlan. The
// store file (paths.EnvTrustFile) has mode 0600, and each change replaces
// it atomically.
//
// # Untrusted text
//
// The file is not trusted. Validate refuses control characters, bidi
// controls and line separators in the values, so that a value cannot hide
// a part of the plan in a terminal. The texts of a plan and of an error
// quote the values of the file. Text from the daemon or the guest goes
// through cleanText. No error, warning or output names a secret value.
package envfile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/devcontainer"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// FileName is the name of an environment file.
const FileName = "sandpit.yaml"

// Version is the schema version of the file.
const Version = 1

// Limits of a file.
const (
	// MaxFileSize is the largest file that Load reads: 256 KiB.
	MaxFileSize = 256 << 10
	// MaxSandboxes is the largest number of entries in a file.
	MaxSandboxes = 16
	// MaxSetupLines is the largest number of setup lines of an entry.
	MaxSetupLines = 16
	// MaxSetupLine is the longest setup line, in bytes.
	MaxSetupLine = 4 << 10
	// MaxRules is the largest number of network rules of an entry: the
	// allow, deny and http items together, with the rules of each
	// repository of github_repos.
	MaxRules = 256
	// MaxEnv is the largest number of env variables of an entry.
	MaxEnv = 64
	// MaxMounts is the largest number of mounts of an entry.
	MaxMounts = 32
	// MaxSecrets is the largest number of names in secrets.require, and
	// also of definitions in secrets.custom.
	MaxSecrets = 32
	// MaxMCPServers is the largest number of MCP servers in mcp.servers.
	MaxMCPServers = 32
)

// Labels that Apply gives each sandbox that it creates.
const (
	// LabelFile holds the absolute path of the environment file.
	LabelFile = "io.sandpit.env.file"
	// LabelKey holds the key of the entry in the file.
	LabelKey = "io.sandpit.env.key"
	// LabelVars holds the version of the env of the entry (varsLabel).
	LabelVars = "io.sandpit.env.vars"
	// LabelKitArgs holds the version of the args of the kits of the entry
	// (kitArgsLabel). An entry with no kits does not have it.
	LabelKitArgs = "io.sandpit.env.kit-args"
	// LabelPorts names the published ports that Apply published (portID). It
	// is noPorts for none, and starts with partialPorts when the sandbox has
	// ports from before the record. A daemon with no api.FeatureUpdateLabels does not
	// have it.
	LabelPorts = "io.sandpit.env.ports"
)

// File is a loaded environment file.
type File struct {
	// Path is the absolute path of the file.
	Path string `json:"-"`
	// Dir is the folder of the file. Relative paths in the file are
	// relative to it.
	Dir string `json:"-"`
	// Local is the absolute path of the local file (LocalPath) that LoadWith
	// merged. Empty means that there is none.
	Local string `json:"-"`
	// Version is the schema version. It must be 1.
	Version int `json:"version"`
	// Sandboxes are the entries, in the order of the file.
	Sandboxes []Spec `json:"sandboxes"`
	// MCP holds the MCP servers of the file. A file with no mcp key has
	// the digest that it had before the key existed.
	MCP MCP `json:"mcp,omitzero"`

	// args are the arguments with their values (args.go).
	args []Arg
	// pos holds the position of each field in the file, by field path,
	// for example "sandboxes.web.ports[0]".
	pos map[string]Pos
}

// Spec is one entry of the file: one sandbox.
type Spec struct {
	// Key is the key of the entry: ^[a-z0-9][a-z0-9-]{0,30}$.
	Key string `json:"key"`
	// Agent is the agent. The default is the key.
	Agent string `json:"agent,omitempty"`
	// Name is the sandbox name. The default comes from the daemon:
	// <agent>-<folder>.
	Name string `json:"name,omitempty"`
	// Workspace is the workspace folder. The default is ".", the folder
	// of the file. A mountless sandbox has no workspace.
	Workspace string `json:"workspace,omitempty"`
	// Mode is direct, clone, mountless or review. The default comes from
	// the daemon.
	Mode string `json:"mode,omitempty"`
	// Template is the template image. The default comes from the agent.
	Template string `json:"template,omitempty"`
	// Backend is auto, gvisor, libkrun, vz, microvm or openvmm. The
	// default comes from the settings of the daemon.
	Backend   string    `json:"backend,omitempty"`
	Resources Resources `json:"resources,omitzero"`
	Mounts    []Mount   `json:"mounts,omitempty"`
	// Shadows are workspace paths that get a sandbox-local folder or file,
	// for example node_modules or .env. With the suffix ":file", the path is
	// a file, also when the workspace does not have it.
	Shadows []string `json:"shadows,omitempty"`
	// Caches are the package caches that the sandbox shares with the
	// other sandboxes of its project, for example npm. A file cannot ask
	// for the caches that all projects share.
	Caches []string `json:"caches,omitempty"`
	// Env are the environment variables of the agent. A guest variable
	// of a secret is not correct here.
	Env map[string]string `json:"env,omitempty"`
	// AgentArgs are the arguments of the agent.
	AgentArgs []string `json:"agent_args,omitempty"`
	// Ports are port specs, as for "sandpit port publish".
	Ports    []string  `json:"ports,omitempty"`
	Network  Network   `json:"network,omitzero"`
	Secrets  Secrets   `json:"secrets,omitzero"`
	SSHAgent *SSHAgent `json:"ssh_agent,omitempty"`
	// Setup are shell lines that run once in the guest, after the first
	// create, as the agent user in the work folder.
	Setup []string `json:"setup,omitempty"`
	// setupRaw has the text of the setup lines with a reference to an
	// argument before the loader put the value in, by the index in the setup
	// list of the file.
	setupRaw map[int]string
	// MCP are the names of the MCP servers of the file (mcp.servers) that
	// the sandbox gets. Nil means all servers of the file. An empty list
	// means none.
	MCP *[]string `json:"mcp,omitempty"`
	// Display is the size of the virtual screen of the sandbox, as
	// WIDTHxHEIGHT. Empty means no display. "display: true" in the file
	// gives the default size.
	Display string `json:"display,omitempty"`
	// Kits are the kits of the sandbox. Mixin kits add to the agent. A
	// workload kit comes first and replaces it.
	Kits []Kit `json:"kits,omitempty"`
	// Devcontainer uses the devcontainer.json file of the workspace: "."
	// looks for the file, and all other values are its path.
	Devcontainer string `json:"devcontainer,omitempty"`
	// Dev is the content of that file. Its variables, ports, mounts and
	// commands are in the entry too (devcontainer.go).
	Dev *devcontainer.Config `json:"devcontainer_file,omitempty"`
	// RejectCapabilities are the optional capability types of the kits to
	// turn off.
	RejectCapabilities []string `json:"reject_capabilities,omitempty"`
	// Model is the model server of the agent. Nil means the setting
	// agent_models of the user.
	Model *ModelServer `json:"model,omitempty"`
	// Ask keeps the permission prompts of the agent. Nil means the setting
	// agent_ask of the user.
	Ask *bool `json:"ask,omitempty"`
}

// Resources are the resource limits of an entry. Zero values mean the
// defaults of the daemon.
type Resources struct {
	CPUs int `json:"cpus,omitempty"`
	// Memory and Disk are sizes such as 8GiB.
	Memory string `json:"memory,omitempty"`
	Disk   string `json:"disk,omitempty"`
}

// Mount is an extra mount of an entry.
type Mount struct {
	// Source is the host path, relative to the folder of the file or
	// absolute.
	Source string `json:"source"`
	// Target is the absolute guest path, or a path that starts with "~/" for
	// the home folder of the sandbox.
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// Network holds the network rules of an entry. They become policy rules
// with the source env and the scope of the sandbox.
type Network struct {
	// Allow and Deny are host patterns, for example "*.npmjs.org" or
	// "api.stripe.com:443". Each one becomes one network rule.
	Allow []string   `json:"allow,omitempty"`
	Deny  []string   `json:"deny,omitempty"`
	HTTP  []HTTPRule `json:"http,omitempty"`
	// Groups are the names of groups of hosts, for example "playwright".
	// Each one becomes one group rule.
	Groups []string `json:"groups,omitempty"`
	// GitHubRepos are repositories on github.com, each as OWNER/NAME, or
	// OWNER/NAME:ro when the sandbox must not push. The sandbox can use no
	// other repository there. Each one becomes the rules of
	// policy.GitHubRepo.
	GitHubRepos []string `json:"github_repos,omitempty"`
}

// ParseGitHubRepo reads an item of Network.GitHubRepos.
func ParseGitHubRepo(s string) (policy.GitHubRepo, error) {
	name, readOnly := strings.CutSuffix(s, ":ro")
	if name == "origin" {
		// An agent can change the remote in the .git folder of the
		// workspace, and the user approves only the text of the file.
		return policy.GitHubRepo{}, errors.New("the word origin has no meaning in this file; give the repository as OWNER/NAME")
	}
	r, err := policy.ParseGitHubRepo(name)
	r.ReadOnly = readOnly
	return r, err
}

// HTTPRule is an HTTP rule of an entry.
type HTTPRule struct {
	// Decision is allow (the default) or deny.
	Decision string   `json:"decision,omitempty"`
	Hosts    []string `json:"hosts"`
	Methods  []string `json:"methods,omitempty"`
	Paths    []string `json:"paths,omitempty"`
}

// Secrets holds the secrets of an entry. The file never holds a value.
type Secrets struct {
	// Require names secrets that must exist, in the global scope or in
	// the scope of the sandbox.
	Require []string `json:"require,omitempty"`
	// Custom defines custom secrets in the scope of the sandbox, by name.
	Custom map[string]CustomSecret `json:"custom,omitempty"`
}

// CustomSecret is the definition of a custom secret, with no value.
type CustomSecret struct {
	// Host is a host that gets the value, with an optional :port. "*." or
	// "**." at the start makes it a wildcard.
	Host string `json:"host,omitempty"`
	// Hosts are more hosts that get the value.
	Hosts []string `json:"hosts,omitempty"`
	// In are the places of a request where the value goes: header, query
	// and body. The default is the header only.
	In []string `json:"in,omitempty"`
	// Env are the guest variables that get the placeholder. The default
	// is the name in upper case, with "_" for each "-" and ".".
	Env []string `json:"env,omitempty"`
	// Prefix is the start of the placeholder. Nil means the default of
	// the daemon.
	Prefix *string `json:"prefix,omitempty"`
}

// AllHosts returns Host and Hosts, in the order of the file.
func (c CustomSecret) AllHosts() []string {
	if c.Host == "" {
		return slices.Clone(c.Hosts)
	}
	return append([]string{c.Host}, c.Hosts...)
}

// SSHAgent is the SSH agent forwarding of an entry.
type SSHAgent struct {
	// Enabled turns the forwarding on. The default is true.
	Enabled bool `json:"enabled"`
	// Keys select the keys that the sandbox can use: a SHA256
	// fingerprint, the path of a public key file or the comment of a key.
	Keys []string `json:"keys,omitempty"`
	// Confirm asks for an approval before each signature. Nil means
	// true.
	Confirm *bool `json:"confirm,omitempty"`
}

// MCP holds the MCP servers of a file.
type MCP struct {
	Servers []MCPServer `json:"servers,omitempty"`
}

// MCPServer is an MCP server of the file. A remote server has a URL. A
// local server has a command, and runs in a helper sandbox, never on the
// host. The file holds no secret value: auth.secret and secrets name
// secrets of the secret store.
type MCPServer struct {
	// Name is the name of the server: 1 to 32 lower-case letters, digits
	// and "-", starting with a letter or a digit.
	Name string `json:"name"`
	// URL is the URL of a remote server.
	URL string `json:"url,omitempty"`
	// Transport is http (the default for a URL), sse, or stdio (the
	// default for a command).
	Transport string `json:"transport,omitempty"`
	// Headers are header values of a remote server that are not secret.
	Headers map[string]string `json:"headers,omitempty"`
	Auth    MCPAuth           `json:"auth,omitzero"`
	// Command is the program of a local server, and Args are its
	// arguments. The helper sandbox runs them with no shell.
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	// Image is the template of the helper sandbox of a local server.
	Image string `json:"image,omitempty"`
	// Env are environment variables of a local server that are not
	// secret.
	Env map[string]string `json:"env,omitempty"`
	// Secrets are environment variables of a local server that get a
	// secret, as variable name to secret name.
	Secrets map[string]string `json:"secrets,omitempty"`
	// Network holds the hosts that the helper sandbox can connect to.
	Network MCPNetwork `json:"network,omitzero"`
	// Resources are the limits of the helper sandbox.
	Resources Resources `json:"resources,omitzero"`
	Tools     MCPTools  `json:"tools,omitzero"`
	// ToolPrefix is a prefix that the gateway adds to each tool name.
	ToolPrefix string `json:"tool_prefix,omitempty"`
	// Timeout is the time limit of one tool call, for example 10m.
	Timeout string `json:"timeout,omitempty"`
	// Agents are the agents that get the server. Empty means all agents.
	Agents []string `json:"agents,omitempty"`
	// Forward are the requests from the server that the gateway passes to
	// the agent: sampling and elicitation.
	Forward []string `json:"forward,omitempty"`
}

// MCPAuth tells how the gateway authenticates to a remote MCP server.
type MCPAuth struct {
	// Secret names the secret that holds the value.
	Secret string `json:"secret,omitempty"`
	// Kind is bearer (the default), header or basic-password.
	Kind string `json:"kind,omitempty"`
	// Header is the header name for the kind header.
	Header string `json:"header,omitempty"`
	// OAuth uses an OAuth login on the host.
	OAuth    bool     `json:"oauth,omitempty"`
	ClientID string   `json:"client_id,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
}

// IsZero tells if a has no authentication.
func (a MCPAuth) IsZero() bool {
	return a.Secret == "" && a.Kind == "" && a.Header == "" && !a.OAuth && a.ClientID == "" && len(a.Scopes) == 0
}

// MCPNetwork holds the network rules of the helper sandbox of a local MCP
// server.
type MCPNetwork struct {
	// Allow are host patterns, as in the policy rules.
	Allow []string `json:"allow,omitempty"`
}

// MCPTools selects the tools of an MCP server that agents can use, with
// the patterns of path.Match. Deny wins.
type MCPTools struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// Pos is a position in the file. Line and Col start at 1. A zero Pos is
// not known.
type Pos struct {
	Line int
	Col  int
	// File is the path of the local file (File.Local) when the position is
	// in that file. Empty means the environment file itself.
	File string
}

// newError returns an Error of the environment file, or of the local file
// when p is in that file.
func newError(file string, p Pos, field, format string, args ...any) *Error {
	if p.File != "" {
		file, p.File = p.File, ""
	}
	return &Error{File: file, Pos: p, Field: field, Msg: fmt.Sprintf(format, args...)}
}

// Error is an error of a file, at a position.
type Error struct {
	// File is the path of the file.
	File string
	// Pos is the position of the value. It can be zero.
	Pos Pos
	// Field is the path of the field, for example "sandboxes.web.ports[0]".
	// It can be empty.
	Field string
	// Msg tells what is wrong.
	Msg string
}

// Error returns "file:line:col: field: message".
func (e *Error) Error() string {
	var b strings.Builder
	if e.Pos.File != "" {
		b.WriteString(e.Pos.File)
	} else {
		b.WriteString(e.File)
	}
	if e.Pos.Line > 0 {
		fmt.Fprintf(&b, ":%d", e.Pos.Line)
		if e.Pos.Col > 0 {
			fmt.Fprintf(&b, ":%d", e.Pos.Col)
		}
	}
	b.WriteString(": ")
	if e.Field != "" {
		b.WriteString(e.Field)
		b.WriteString(": ")
	}
	b.WriteString(e.Msg)
	return b.String()
}

// Lookup returns the entry with the key, or nil.
func (f *File) Lookup(key string) *Spec {
	for i := range f.Sandboxes {
		if f.Sandboxes[i].Key == key {
			return &f.Sandboxes[i]
		}
	}
	return nil
}

// Keys returns the keys of the entries, in the order of the file.
func (f *File) Keys() []string {
	out := make([]string, 0, len(f.Sandboxes))
	for _, s := range f.Sandboxes {
		out = append(out, s.Key)
	}
	return out
}

// Position returns the position of a field, for example
// "sandboxes.web.ports[0]", or a zero Pos.
func (f *File) Position(field string) Pos { return f.pos[field] }

// Digest returns the SHA-256 digest of the normalised file, as
// "sha256:<hex>". The normalised form is the JSON form of the decoded
// file, so comments and the layout of the YAML text do not change it.
func (f *File) Digest() string {
	b, err := json.Marshal(f)
	if err != nil {
		// A File has only strings, numbers, lists and maps with string
		// keys, so Marshal does not fail.
		panic("envfile: " + err.Error())
	}
	h := sha256.New()
	h.Write([]byte("sandpit.yaml\n"))
	h.Write(b)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// agentOf returns the agent of an entry.
func (s *Spec) agentOf() string {
	if s.Agent != "" {
		return s.Agent
	}
	return s.Key
}

// LookupMCP returns the MCP server of the file with the name, or nil.
func (f *File) LookupMCP(name string) *MCPServer {
	for i := range f.MCP.Servers {
		if f.MCP.Servers[i].Name == name {
			return &f.MCP.Servers[i]
		}
	}
	return nil
}

// mcpServers returns the MCP servers of the file that the entry s gets, in
// the order of the file.
func (f *File) mcpServers(s *Spec) []*MCPServer {
	var out []*MCPServer
	for i := range f.MCP.Servers {
		m := &f.MCP.Servers[i]
		if s.MCP == nil || slices.Contains(*s.MCP, m.Name) {
			out = append(out, m)
		}
	}
	return out
}

// sshEnabled tells if the entry forwards the SSH agent.
func (s *Spec) sshEnabled() bool { return s.SSHAgent != nil && s.SSHAgent.Enabled }

// Prompter asks the user. The CLI implements it in the terminal, and the
// desktop app with dialogs.
type Prompter interface {
	// Confirm asks a question with the answers yes and no.
	Confirm(ctx context.Context, question string) (bool, error)
	// Secret asks for a secret value. The answer must not show on the
	// screen.
	Secret(ctx context.Context, prompt string) (string, error)
}

// Output receives the progress of Apply and Down. All its texts are safe
// for a terminal.
type Output interface {
	// Progress tells what happens now for the entry key, for example
	// "Creating the sandbox".
	Progress(key, msg string)
	// Warn tells about a problem that does not stop the work, for
	// example drift.
	Warn(key, msg string)
	// SetupOutput returns the writers for the output of the setup lines
	// of the entry key. The output comes from the guest and is not
	// trusted. A nil writer drops the output.
	SetupOutput(key string) (stdout, stderr io.Writer)
}

// nopOutput is the Output of a nil ApplyOptions.Output.
type nopOutput struct{}

func (nopOutput) Progress(string, string)                   {}
func (nopOutput) Warn(string, string)                       {}
func (nopOutput) SetupOutput(string) (io.Writer, io.Writer) { return nil, nil }

// cleanText makes text from the daemon or the guest safe for a terminal
// and a log line: it replaces control characters, bidi controls, line
// separators and bad UTF-8 with spaces. It cuts the text to at most max
// bytes and then adds "..." to show the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if badRune(r, size) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// badRune tells if a rune must not show in a terminal: a control
// character, a bidi control, a line or paragraph separator, or bad UTF-8
// (size 1).
func badRune(r rune, size int) bool {
	return r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
		unicode.Is(unicode.Bidi_Control, r)
}

// quote returns s in double quotes for a message, with at most max bytes
// of s. Go escapes each rune that is not printable, so a control
// character, a bidi control or a line separator cannot hide text.
func quote(s string, max int) string {
	cut := false
	if len(s) > max {
		s, cut = s[:max], true
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	q := fmt.Sprintf("%q", s)
	if cut {
		q += "..."
	}
	return q
}
