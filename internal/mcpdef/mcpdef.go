// Package mcpdef keeps the MCP server definitions of the MCP gateway.
//
// A definition tells the gateway how to reach one MCP server. A remote
// server has a URL (TransportHTTP or TransportSSE). A local server has a
// command (TransportStdio). A local server runs in a helper sandbox, never
// on the host.
//
// # Scopes
//
// Each definition has a scope. ScopeGlobal applies to all sandboxes. A
// sandbox scope is the name of one sandbox, and applies to that sandbox
// only. "sandbox:<name>" is another form of the sandbox scope <name>, and
// NormaliseScope changes it to <name>. "global" is a reserved sandbox name,
// so the two kinds of scope cannot be confused. In a sandbox, a definition
// of the sandbox scope replaces a global definition that has the same
// name.
//
// # Approval
//
// The gateway serves only a definition that is approved and enabled
// (Store.ForSandbox). The Store sets the approval with these rules:
//
//   - A new definition from the user (SourceUser) is approved at once.
//   - A definition from the user that replaces another definition and
//     changes Forward is not approved. It waits for Store.Approve.
//   - A definition from the user that replaces a definition of the user
//     that waits for Store.Approve, and keeps its Forward, waits too.
//   - A new definition from an environment file (SourceEnv) waits for
//     Store.Approve.
//   - A definition from an environment file that replaces another
//     definition keeps the approval only when it does not change the
//     definition (SameSpec).
//
// Store.Approve approves a definition. The approval stays until a change
// that these rules name.
//
// # The file
//
// The Store keeps the definitions in a YAML file, usually paths.MCPFile.
// The file has mode 0600 and holds at most MaxFileSize bytes. The Store
// replaces the file atomically. The keys of a definition in the file are
// the field names of McpServer in the API, for example tools_allow and
// timeout_seconds. The file holds no secret value: a definition names a
// secret (Auth.Secret, Secrets), and the gateway reads the value from the
// secret store when it connects. Validate refuses header names, query
// parameter names and environment variable names that look like
// credentials, so that a secret value does not go into the file by
// mistake.
//
// The values of headers, environment variables and command arguments are
// not secret, but the package never puts them in an error message, and
// Server.LogValue leaves them out.
package mcpdef

import (
	"errors"
	"log/slog"
	"maps"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Transport is the way that the gateway talks to an MCP server.
type Transport string

// Transports.
const (
	// TransportHTTP is Streamable HTTP, the HTTP transport of the current
	// MCP protocol.
	TransportHTTP Transport = "http"
	// TransportSSE is the old HTTP transport with server-sent events.
	TransportSSE Transport = "sse"
	// TransportStdio is a local program that reads requests on its
	// standard input. It runs in a helper sandbox.
	TransportStdio Transport = "stdio"
)

// Remote tells if t is a transport of a remote server: TransportHTTP or
// TransportSSE.
func (t Transport) Remote() bool { return t == TransportHTTP || t == TransportSSE }

// Source tells where a definition comes from.
type Source string

// Sources.
const (
	// SourceUser is a definition from the CLI, the API or the desktop
	// app.
	SourceUser Source = "user"
	// SourceEnv is a definition from an environment file (sandpit env
	// up).
	SourceEnv Source = "env"
)

// AuthKind tells how the gateway sends the secret of Auth.Secret to a
// remote server.
type AuthKind string

// Auth kinds.
const (
	// AuthBearer sends "Authorization: Bearer <value>".
	AuthBearer AuthKind = "bearer"
	// AuthHeader sends the value in the header Auth.Header.
	AuthHeader AuthKind = "header"
	// AuthBasicPassword sends the value as the password of HTTP basic
	// authentication.
	AuthBasicPassword AuthKind = "basic-password"
)

// Forward values: the requests from a server to the client that the
// gateway passes to the guest.
const (
	// ForwardSampling lets the server use the model of the agent
	// (sampling/createMessage).
	ForwardSampling = "sampling"
	// ForwardElicitation lets the server ask the user a question
	// (elicitation/create).
	ForwardElicitation = "elicitation"
)

// Scopes.
const (
	// ScopeGlobal is the scope of the definitions that apply to all
	// sandboxes.
	ScopeGlobal = "global"
	// SandboxScopePrefix starts the long form of a sandbox scope,
	// "sandbox:<name>".
	SandboxScopePrefix = "sandbox:"
)

// Limits.
const (
	// MaxFileSize is the largest size of the file of the Store, 1 MiB.
	MaxFileSize = 1 << 20
	// FileVersion is the version of the file format.
	FileVersion = 1
	// MaxServersPerScope is the largest number of definitions in one
	// scope.
	MaxServersPerScope = 64
	// MaxName is the longest server name.
	MaxName = 32
	// MaxURL is the longest URL in bytes.
	MaxURL = 2048
	// MaxHeaders is the largest number of headers of a definition.
	MaxHeaders = 32
	// MaxHeaderName is the longest header name in bytes.
	MaxHeaderName = 128
	// MaxHeaderValue is the longest header value in bytes.
	MaxHeaderValue = 4096
	// MaxCommand is the largest number of items in Command: the program
	// and its arguments.
	MaxCommand = 64
	// MaxArg is the longest item of Command in bytes.
	MaxArg = 4096
	// MaxEnv is the largest number of environment variables in Env.
	MaxEnv = 64
	// MaxEnvName is the longest environment variable name in bytes.
	MaxEnvName = 128
	// MaxEnvValue is the longest value in Env in bytes.
	MaxEnvValue = 4096
	// MaxSecrets is the largest number of variables in Secrets.
	MaxSecrets = 32
	// MaxSecretName is the longest secret name in bytes.
	MaxSecretName = 128
	// MaxNetworkAllow is the largest number of host patterns in
	// NetworkAllow.
	MaxNetworkAllow = 64
	// MaxImage is the longest template reference in bytes.
	MaxImage = 512
	// MaxToolPatterns is the largest number of patterns in each list of
	// a ToolFilter.
	MaxToolPatterns = 128
	// MaxToolPattern is the longest tool pattern in bytes.
	MaxToolPattern = 128
	// MaxToolPrefix is the longest ToolPrefix in bytes.
	MaxToolPrefix = 32
	// MaxToolName is the longest tool name in bytes that ToolAllowed
	// accepts.
	MaxToolName = 128
	// MaxTimeout is the longest Timeout.
	MaxTimeout = time.Hour
	// MaxAgents is the largest number of agents in Agents.
	MaxAgents = 16
	// MaxOAuthScopes is the largest number of OAuth scopes in
	// Auth.Scopes.
	MaxOAuthScopes = 32
	// MaxOAuthScope is the longest OAuth scope in bytes.
	MaxOAuthScope = 128
	// MaxClientID is the longest Auth.ClientID in bytes.
	MaxClientID = 2048
	// MaxCPUs is the largest Resources.CPUs.
	MaxCPUs = 1024
	// MinMemory and MaxMemory are the limits of a Resources.MemoryBytes
	// that is not 0.
	MinMemory = 64 << 20
	MaxMemory = 1 << 40
	// MinDisk and MaxDisk are the limits of a Resources.DiskBytes that
	// is not 0.
	MinDisk = 64 << 20
	MaxDisk = 64 << 40
)

// Errors. Use errors.Is to test for them.
var (
	// ErrNotFound is the error when a definition does not exist.
	ErrNotFound = errors.New("the MCP server does not exist")
	// ErrInvalid is the error of a definition or a file that is not
	// valid. A *FieldError wraps it.
	ErrInvalid = errors.New("the MCP server definition is not valid")
	// ErrLimit is the error when a change goes over MaxServersPerScope
	// or MaxFileSize.
	ErrLimit = errors.New("the MCP server definitions are at their limit")
)

// FieldError tells which field of a definition is not valid. It wraps
// ErrInvalid. Msg never holds the value of a header, an environment
// variable or a command argument.
type FieldError struct {
	// Field is the name of the field, as in the file and in the API, for
	// example "url" or "auth.secret".
	Field string
	// Msg tells what is wrong and what to do.
	Msg string
}

// Error returns "<field>: <message>".
func (e *FieldError) Error() string {
	if e.Field == "" {
		return e.Msg
	}
	return e.Field + ": " + e.Msg
}

// Unwrap returns ErrInvalid.
func (e *FieldError) Unwrap() error { return ErrInvalid }

// Auth tells how the gateway authenticates to a remote server. The guest
// never gets the secret. Use Secret or OAuth, not both. A zero Auth means
// no authentication.
type Auth struct {
	// Secret is the name of a credential service or a custom secret that
	// holds the value. The gateway looks for it in the sandbox scope,
	// then in the global scope.
	Secret string
	// Kind tells how the value goes to the server. An empty Kind with a
	// Secret means AuthBearer.
	Kind AuthKind
	// Header is the header name for AuthHeader, for example "X-Api-Key".
	Header string
	// OAuth uses an OAuth login on the host. The tokens stay in the
	// secret store of the host.
	OAuth bool
	// ClientID is the OAuth client ID, for a server that does not
	// register clients, or the https URL of a client ID metadata
	// document.
	ClientID string
	// Scopes are the OAuth scopes to ask for.
	Scopes []string
}

// IsZero tells if a has no authentication.
func (a Auth) IsZero() bool {
	return a.Secret == "" && a.Kind == "" && a.Header == "" && !a.OAuth && a.ClientID == "" && len(a.Scopes) == 0
}

// ToolFilter selects the tools of a server that agents can use. The
// patterns use the syntax of path.Match. A tool that matches a pattern of
// Deny is blocked. Else, an empty Allow allows all tools, and a list
// allows the tools that match one of its patterns.
type ToolFilter struct {
	Allow []string
	Deny  []string
}

// Resources are the limits of the helper sandbox of a stdio server. A zero
// value means the setting mcp.helper.resources.
type Resources struct {
	CPUs        int
	MemoryBytes int64
	DiskBytes   int64
}

// Server is one MCP server definition.
type Server struct {
	// Name is the name of the server: 1 to MaxName lower-case letters,
	// digits and "-", starting with a letter or a digit.
	Name string
	// Scope is ScopeGlobal or the name of a sandbox. An empty scope is
	// ScopeGlobal.
	Scope string
	// Source tells where the definition comes from.
	Source Source
	// Approved is set by the Store (see the package documentation).
	// Store.Put does not read it.
	Approved bool
	// CreatedAt is set by the Store when it adds the definition.
	// Store.Put does not read it.
	CreatedAt time.Time

	// Transport is the transport of the server.
	Transport Transport
	// URL is the URL of a remote server: https, or http to an IP
	// address. It has no user information and no fragment.
	URL string
	// Headers are header values for a remote server that are not secret.
	// Validate refuses Authorization, Cookie, the headers that the
	// gateway sets and names that look like credentials.
	Headers map[string]string
	// Auth tells how the gateway authenticates to a remote server.
	Auth Auth

	// Command is the program and its arguments of a stdio server. The
	// helper sandbox runs it with no shell.
	Command []string
	// Image is the template of the helper sandbox. Empty means the
	// setting templates.base_image.
	Image string
	// Env are environment variables of a stdio server that are not
	// secret. Validate refuses names that look like credentials.
	Env map[string]string
	// Secrets are environment variables of a stdio server that get a
	// secret, as variable name to secret name. The helper sandbox gets a
	// placeholder, and the gateway of the helper puts the value in the
	// requests to the hosts of the secret.
	Secrets map[string]string
	// NetworkAllow are the host patterns (the syntax of policy rules)
	// that the helper sandbox can connect to.
	NetworkAllow []string
	// Resources are the limits of the helper sandbox.
	Resources Resources

	// Tools selects the tools that agents can use.
	Tools ToolFilter
	// ToolPrefix is a prefix that the gateway adds to each tool name.
	ToolPrefix string
	// Timeout is the time limit of one tool call, in whole seconds, at
	// most MaxTimeout. 0 means the setting mcp.call_timeout.
	Timeout time.Duration
	// Agents are the agents that get the server. Empty means all
	// agents.
	Agents []string
	// Enabled is false when the user turned the server off.
	Enabled bool
	// Forward are the requests from the server to the client that the
	// gateway passes to the guest: ForwardSampling and
	// ForwardElicitation. Empty means none.
	Forward []string
}

// Key returns "<scope>/<name>".
func (s Server) Key() string { return s.Scope + "/" + s.Name }

// RuleID returns the rule ID of the policy decisions for the server,
// "mcp:<scope>/<name>".
func (s Server) RuleID() string { return "mcp:" + s.Key() }

// HostPort returns the host and the port of the URL of a remote server.
// The host is in lower case, and an IPv6 address has no brackets. The port
// is 443 for https and 80 for http when the URL has none. HostPort returns
// "" and 0 for a stdio server or a URL that is not valid.
func (s Server) HostPort() (string, uint16) {
	if !s.Transport.Remote() {
		return "", 0
	}
	u, err := url.Parse(s.URL)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", 0
	}
	var port uint16
	switch u.Scheme {
	case "https":
		port = 443
	case "http":
		port = 80
	default:
		return "", 0
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return "", 0
		}
		port = uint16(n)
	}
	return strings.ToLower(u.Hostname()), port
}

// ToolAllowed tells if agents can use the tool name of the server. name is
// the tool name of the server, with no ToolPrefix. A name that is not 1 to
// MaxToolName letters, digits, "_", "." and "-" is never allowed, so that a
// pattern cannot miss it.
func (s Server) ToolAllowed(name string) bool {
	if !validToolName(name) {
		return false
	}
	for _, p := range s.Tools.Deny {
		if ok, err := path.Match(p, name); ok || err != nil {
			return false
		}
	}
	if len(s.Tools.Allow) == 0 {
		return true
	}
	for _, p := range s.Tools.Allow {
		if ok, err := path.Match(p, name); ok && err == nil {
			return true
		}
	}
	return false
}

// AllowsForward tells if Forward has kind, for example ForwardSampling.
func (s Server) AllowsForward(kind string) bool { return slices.Contains(s.Forward, kind) }

// Clone returns a deep copy of s.
func (s Server) Clone() Server {
	s.Headers = maps.Clone(s.Headers)
	s.Auth.Scopes = slices.Clone(s.Auth.Scopes)
	s.Command = slices.Clone(s.Command)
	s.Env = maps.Clone(s.Env)
	s.Secrets = maps.Clone(s.Secrets)
	s.NetworkAllow = slices.Clone(s.NetworkAllow)
	s.Tools.Allow = slices.Clone(s.Tools.Allow)
	s.Tools.Deny = slices.Clone(s.Tools.Deny)
	s.Agents = slices.Clone(s.Agents)
	s.Forward = slices.Clone(s.Forward)
	return s
}

// SameSpec tells if s and o define the same server: all fields are equal
// except Name, Scope, Source, Approved and CreatedAt. A nil and an empty
// map or list are equal.
func (s Server) SameSpec(o Server) bool {
	return s.Transport == o.Transport && s.URL == o.URL && maps.Equal(s.Headers, o.Headers) &&
		s.Auth.Secret == o.Auth.Secret && s.Auth.Kind == o.Auth.Kind && s.Auth.Header == o.Auth.Header &&
		s.Auth.OAuth == o.Auth.OAuth && s.Auth.ClientID == o.Auth.ClientID && slices.Equal(s.Auth.Scopes, o.Auth.Scopes) &&
		slices.Equal(s.Command, o.Command) && s.Image == o.Image && maps.Equal(s.Env, o.Env) &&
		maps.Equal(s.Secrets, o.Secrets) && slices.Equal(s.NetworkAllow, o.NetworkAllow) && s.Resources == o.Resources &&
		slices.Equal(s.Tools.Allow, o.Tools.Allow) && slices.Equal(s.Tools.Deny, o.Tools.Deny) &&
		s.ToolPrefix == o.ToolPrefix && s.Timeout == o.Timeout && slices.Equal(s.Agents, o.Agents) &&
		s.Enabled == o.Enabled && sameForward(s.Forward, o.Forward)
}

// sameServer tells if a and b are the same in all fields.
func sameServer(a, b Server) bool {
	return a.Name == b.Name && a.Scope == b.Scope && a.Source == b.Source && a.Approved == b.Approved &&
		a.CreatedAt.Equal(b.CreatedAt) && a.SameSpec(b)
}

// sameForward tells if a and b have the same Forward values, in any order.
func sameForward(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, v := range a {
		if !slices.Contains(b, v) {
			return false
		}
	}
	for _, v := range b {
		if !slices.Contains(a, v) {
			return false
		}
	}
	return true
}

// approvedAfterPut returns the approval of s when it replaces old, or when
// it is new (old is nil). The package documentation gives the rules.
func approvedAfterPut(old *Server, s Server) bool {
	if s.Source == SourceEnv {
		return old != nil && old.Approved && old.SameSpec(s)
	}
	switch {
	case old == nil:
		return true
	case !sameForward(old.Forward, s.Forward):
		return false
	case old.Source == SourceUser:
		return old.Approved
	}
	return true
}

// LogValue returns the attributes of s for a log record: the key, the
// source, the transport, the state, and the host of a remote server or the
// program of a stdio server. It leaves out the URL path and query, the
// header values, the environment and the command arguments.
func (s Server) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("server", s.Key()),
		slog.String("source", string(s.Source)),
		slog.String("transport", string(s.Transport)),
		slog.Bool("approved", s.Approved),
		slog.Bool("enabled", s.Enabled),
	}
	if host, port := s.HostPort(); host != "" {
		attrs = append(attrs, slog.String("host", host), slog.Int("port", int(port)))
	}
	if len(s.Command) > 0 {
		attrs = append(attrs, slog.String("program", cleanText(path.Base(s.Command[0]), 64)))
	}
	return slog.GroupValue(attrs...)
}

// NormaliseScope checks a scope and returns its normal form: ScopeGlobal,
// or the name of a sandbox. An empty scope is ScopeGlobal, and
// "sandbox:<name>" is <name>. A sandbox name follows the rules of the
// daemon: 2 to 63 letters, digits, "-" and ".", where each part between
// periods starts and ends with a letter or a digit. The reserved names
// (default, global, system) and names that look like a sandbox ID are not
// valid.
func NormaliseScope(scope string) (string, error) {
	if scope == "" || scope == ScopeGlobal {
		return ScopeGlobal, nil
	}
	name := strings.TrimPrefix(scope, SandboxScopePrefix)
	if msg := checkSandboxName(name); msg != "" {
		return "", &FieldError{Field: "scope", Msg: msg}
	}
	return name, nil
}

// lessServer orders definitions: the global scope first, then the sandbox
// scopes by name, then the names in each scope.
func lessServer(a, b Server) int {
	if a.Scope != b.Scope {
		switch {
		case a.Scope == ScopeGlobal:
			return -1
		case b.Scope == ScopeGlobal:
			return 1
		}
		return strings.Compare(a.Scope, b.Scope)
	}
	return strings.Compare(a.Name, b.Name)
}
