package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Limits of the MCP data that the app sends to the front end. The tool
// names and descriptions come from the MCP servers, and the error of a
// server can quote the server, so they are untrusted. A definition from an
// environment file comes from a project. The app cleans each text and
// cuts it, and the lists have these limits. Show the text only as escaped
// text.
const (
	// MaxMcpServers is the most MCP server definitions that List
	// returns.
	MaxMcpServers = 1024
	// MaxMcpStatus is the most servers of the MCP state of a sandbox that
	// the app shows. A sandbox can use at most 64 global and 64 sandbox
	// definitions.
	MaxMcpStatus = 256
	// MaxMcpTools is the most tools of a sandbox that the app shows. It
	// is the limit of the MCP gateway.
	MaxMcpTools = 2048
	// MaxMcpText is the most bytes of text of one list of definitions or
	// of one MCP state that the app shows. The app leaves out the entries
	// over this budget and counts them.
	MaxMcpText = 512 << 10
	// MaxMcpDescription is the longest tool description in bytes that
	// the app shows, before the "..." of a cut.
	MaxMcpDescription = 2048

	// maxMcpList is the most items of one list field of a definition.
	maxMcpList = 128
	// maxMcpArg is the longest item of the program of a stdio server in
	// bytes, as in mcpdef. The approval shows each item in full.
	maxMcpArg = mcpdef.MaxArg
	// Longest texts in bytes, before the "..." of a cut.
	maxMcpItem     = 1024
	maxMcpShortTxt = 256
	maxMcpError    = 1024
	maxMcpWord     = 32
)

// mcpNameRE is the form of the name of an MCP server definition, as in the
// API (McpName).
var mcpNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// McpServer is an MCP server definition for the front end, with cleaned
// text. It has the names of the headers and of the environment variables
// of the server, not their values. A definition from an environment file
// comes from a project: show it only as escaped text.
type McpServer struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
	// Source is user (the CLI, the API or the app) or env (an
	// environment file).
	Source string `json:"source"`
	// Approved is false for a definition that waits for an approval. The
	// gateway never uses it.
	Approved bool `json:"approved"`
	// Enabled is false when the user turned the server off.
	Enabled bool `json:"enabled"`
	// Transport is http, sse or stdio.
	Transport string `json:"transport"`
	// URL is the URL of a remote server.
	URL string `json:"url"`
	// Command is the program and its arguments of a stdio server.
	Command []string `json:"command"`
	// Image is the template of the helper sandbox of a stdio server.
	Image string `json:"image"`
	// Headers are the names of the headers of a remote server.
	Headers []string `json:"headers"`
	// Env are the names of the environment variables of a stdio server.
	Env []string `json:"env"`
	// Secrets are the environment variables of a stdio server that get a
	// secret, as "VARIABLE=secret".
	Secrets []string `json:"secrets"`
	// NetworkAllow are the hosts that the helper sandbox can connect to.
	NetworkAllow []string `json:"network_allow"`
	// AuthSecret is the secret of the authentication, or "".
	AuthSecret string `json:"auth_secret"`
	// AuthKind is bearer, header or basic-password for AuthSecret.
	AuthKind string `json:"auth_kind"`
	// AuthHeader is the header of the kind header.
	AuthHeader string `json:"auth_header"`
	// OAuth tells that the server uses an OAuth login on the host.
	OAuth bool `json:"oauth"`
	// ClientID is the OAuth client ID, or "".
	ClientID string `json:"client_id"`
	// Scopes are the OAuth scopes.
	Scopes []string `json:"scopes"`
	// AuthState is none, secret, missing, oauth, login_needed or
	// login_expired.
	AuthState      string   `json:"auth_state"`
	ToolsAllow     []string `json:"tools_allow"`
	ToolsDeny      []string `json:"tools_deny"`
	ToolPrefix     string   `json:"tool_prefix"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	// Agents are the agents that get the server. Empty means all agents.
	Agents []string `json:"agents"`
	// Forward are the requests from the server that the gateway passes
	// to the guest: sampling and elicitation.
	Forward []string `json:"forward"`
	// CreatedAt is the time of the definition (RFC 3339), or "".
	CreatedAt string `json:"created_at"`
}

// McpServerList is a list of MCP server definitions.
type McpServerList struct {
	Items []McpServer `json:"items"`
	// More counts the definitions that the app left out (MaxMcpServers,
	// MaxMcpText).
	More int `json:"more"`
}

// McpRemoteRequest asks for a new remote MCP server definition.
type McpRemoteRequest struct {
	// Name is 1 to 32 lower-case letters, digits and "-".
	Name string `json:"name"`
	// Scope is global or the name of a sandbox. Empty: global.
	Scope string `json:"scope"`
	// Transport is http (Streamable HTTP) or sse. Empty: http.
	Transport string `json:"transport"`
	// URL is the https URL of the server.
	URL string `json:"url"`
	// Auth is none, secret or oauth. Empty: none.
	Auth string `json:"auth"`
	// Secret is the name of the secret for the auth secret.
	Secret string `json:"secret"`
	// Kind is bearer, header or basic-password for the auth secret.
	// Empty: bearer.
	Kind string `json:"kind"`
	// Header is the header name for the kind header.
	Header string `json:"header"`
	// ClientID is the OAuth client ID for the auth oauth, or "".
	ClientID string `json:"client_id"`
	// Scopes are the OAuth scopes for the auth oauth.
	Scopes []string `json:"scopes"`
}

// McpChange is the result of SetEnabled.
type McpChange struct {
	// Server is the definition that applies now.
	Server McpServer `json:"server"`
	// Note tells more about the change, or is "".
	Note string `json:"note"`
}

// McpStatus is the state of one MCP server in a sandbox, with cleaned
// text.
type McpStatus struct {
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	Transport string `json:"transport"`
	// State is ready, starting, stopped, failed, needs_approval,
	// needs_login, denied or disabled.
	State string `json:"state"`
	// Tools is the number of tools that the agents can use.
	Tools int `json:"tools"`
	// Helper is the name of the helper sandbox of a stdio server.
	Helper string `json:"helper"`
	// Error is the last error of the server. It is untrusted text.
	Error string `json:"error"`
	// LastCallAt is the time of the last tool call (RFC 3339), or "".
	LastCallAt string `json:"last_call_at"`
	// LastResult is the last known result of a server with the state
	// stopped, or nil.
	LastResult *McpResult `json:"last_result,omitempty"`
}

// McpResult is the last known result of an MCP server in a sandbox, with
// cleaned text. The error can come from the server.
type McpResult struct {
	// State is ready, starting, stopped, failed, needs_login or denied.
	State string `json:"state"`
	Tools int    `json:"tools"`
	Error string `json:"error"`
	// At is the time of the result (RFC 3339).
	At string `json:"at"`
}

// McpTool is a tool of an MCP server, with cleaned text. The name and
// the description come from the server: show them only as escaped text.
type McpTool struct {
	Name         string `json:"name"`
	Server       string `json:"server"`
	UpstreamName string `json:"upstream_name"`
	Description  string `json:"description"`
	// Allowed is false for a tool that the definition blocks.
	Allowed bool `json:"allowed"`
}

// SandboxMcp is the MCP state of a sandbox, with cleaned text.
type SandboxMcp struct {
	// Enabled tells that the sandbox has the MCP gateway.
	Enabled bool `json:"enabled"`
	// GatewayURL is the address of the gateway in the sandbox.
	GatewayURL string `json:"gateway_url"`
	// Servers are the servers that the sandbox can use.
	Servers []McpStatus `json:"servers"`
	// MoreServers counts the servers that the app left out.
	MoreServers int `json:"more_servers"`
	// ToolsListed tells that Tools has the list of the daemon.
	ToolsListed bool `json:"tools_listed"`
	// Tools are the tools of the servers that are ready.
	Tools []McpTool `json:"tools"`
	// MoreTools counts the tools that the app left out.
	MoreTools int `json:"more_tools"`
}

// McpService manages the MCP server definitions of the MCP gateway and
// their OAuth logins on the host, and shows the MCP state of a sandbox.
// Each method checks its input: a name has the form of the API, a scope is
// global or a sandbox name, and a new remote server has an https URL. No
// error text contains a login code.
type McpService struct {
	d *Deps
}

// List returns the MCP server definitions. With a sandbox name or ID, it
// returns the definitions that the sandbox can use: a definition of the
// sandbox scope hides the global one with the same name.
func (s *McpService) List(ctx context.Context, sandbox string) (*McpServerList, error) {
	var params *api.ListMcpServersParams
	if sandbox != "" {
		if err := checkID("sandbox", sandbox); err != nil {
			return nil, err
		}
		params = &api.ListMcpServersParams{Sandbox: &sandbox}
	}
	list, err := s.d.Client.ListMCPServers(ctx, params)
	if err != nil {
		return nil, err
	}
	return cleanMcpServers(list), nil
}

// Get returns one MCP server definition.
func (s *McpService) Get(ctx context.Context, scope, name string) (*McpServer, error) {
	scope, err := checkMcpKey(scope, name)
	if err != nil {
		return nil, err
	}
	srv, err := s.d.Client.MCPServer(ctx, scope, name)
	if err != nil {
		return nil, err
	}
	if srv == nil {
		return &McpServer{}, nil
	}
	// The user reads this definition before an approval, so Get never
	// returns a part of it.
	out, ok := cleanMcpServer(srv, &textBudget{left: MaxMcpText})
	if !ok {
		hint := "See it with: sandpit mcp inspect " + name
		if scope != mcpdef.ScopeGlobal {
			hint += " --sandbox " + scope
		}
		return nil, &Error{
			Code:    CodeInvalid,
			Message: fmt.Sprintf("the definition of the MCP server %s is too large to show", name),
			Hint:    hint,
		}
	}
	return &out, nil
}

// AddRemote adds a remote MCP server definition. The URL must use https.
// It refuses a name that the scope has already, so that it never replaces
// a definition. The new definition is on and approved.
func (s *McpService) AddRemote(ctx context.Context, req McpRemoteRequest) (*McpServer, error) {
	scope, spec, err := remoteSpec(req)
	if err != nil {
		return nil, err
	}
	_, err = s.d.Client.MCPServer(ctx, scope, req.Name)
	switch {
	case err == nil:
		return nil, &Error{
			Code:    CodeConflict,
			Message: fmt.Sprintf("the MCP server %s exists in the %s", req.Name, mcpScopeText(scope)),
			Hint:    "Use another name, or remove the server first.",
		}
	case !client.IsNotFound(err):
		return nil, err
	}
	srv, err := s.d.Client.PutMCPServer(ctx, scope, req.Name, spec)
	if err != nil {
		return nil, err
	}
	return cleanMcpOne(srv), nil
}

// remoteSpec checks a request for a remote server and returns its scope
// and its spec. The spec has no source, so the daemon gives it the source
// user.
func remoteSpec(req McpRemoteRequest) (string, api.McpServerSpec, error) {
	var spec api.McpServerSpec
	scope, err := checkMcpKey(req.Scope, req.Name)
	if err != nil {
		return "", spec, err
	}
	def := mcpdef.Server{Name: req.Name, Scope: scope, Source: mcpdef.SourceUser, Enabled: true}
	switch req.Transport {
	case "", string(mcpdef.TransportHTTP):
		def.Transport = mcpdef.TransportHTTP
	case string(mcpdef.TransportSSE):
		def.Transport = mcpdef.TransportSSE
	default:
		return "", spec, invalidf("the transport must be http or sse")
	}
	if len(req.URL) > mcpdef.MaxURL {
		return "", spec, invalidf("the URL is longer than %d bytes", mcpdef.MaxURL)
	}
	if !strings.HasPrefix(req.URL, "https://") {
		return "", spec, invalidf("the URL must start with https://")
	}
	def.URL = req.URL
	if len(req.Scopes) > mcpdef.MaxOAuthScopes {
		return "", spec, invalidf("give at most %d OAuth scopes", mcpdef.MaxOAuthScopes)
	}
	switch req.Auth {
	case "", "none":
		if req.Secret != "" || req.Kind != "" || req.Header != "" || req.ClientID != "" || len(req.Scopes) > 0 {
			return "", spec, invalidf("an MCP server with no authentication has no secret, client ID or scopes")
		}
	case "secret":
		if req.ClientID != "" || len(req.Scopes) > 0 {
			return "", spec, invalidf("only an OAuth login has a client ID and scopes")
		}
		def.Auth = mcpdef.Auth{Secret: req.Secret, Kind: mcpdef.AuthKind(req.Kind), Header: req.Header}
		if def.Auth.Kind == "" {
			def.Auth.Kind = mcpdef.AuthBearer
		}
		if req.Secret == "" {
			return "", spec, invalidf("give the name of the secret")
		}
	case "oauth":
		if req.Secret != "" || req.Kind != "" || req.Header != "" {
			return "", spec, invalidf("an OAuth login has no secret")
		}
		def.Auth = mcpdef.Auth{OAuth: true, ClientID: req.ClientID, Scopes: slices.Clone(req.Scopes)}
	default:
		return "", spec, invalidf("the authentication must be none, secret or oauth")
	}
	if err := mcpdef.Validate(def); err != nil {
		return "", spec, mcpFieldError(err)
	}
	spec = api.McpServerSpec{
		Transport: api.McpTransport(def.Transport),
		Url:       ptr(def.URL),
		Enabled:   ptr(true),
	}
	switch {
	case def.Auth.OAuth:
		a := &api.McpAuth{Oauth: ptr(true)}
		if def.Auth.ClientID != "" {
			a.ClientId = ptr(def.Auth.ClientID)
		}
		if len(def.Auth.Scopes) > 0 {
			a.Scopes = ptr(slices.Clone(def.Auth.Scopes))
		}
		spec.Auth = a
	case def.Auth.Secret != "":
		a := &api.McpAuth{Secret: ptr(def.Auth.Secret), Kind: ptr(api.McpAuthKind(def.Auth.Kind))}
		if def.Auth.Header != "" {
			a.Header = ptr(def.Auth.Header)
		}
		spec.Auth = a
	}
	return scope, spec, nil
}

// mcpFieldError converts an error of mcpdef.Validate to an *Error. The
// message of mcpdef never holds a header value.
func mcpFieldError(err error) error {
	return &Error{Code: CodeInvalid, Message: cleanText(err.Error(), maxErrorText)}
}

// Approve approves an MCP server definition, so that the gateway can use
// it. Show the definition to the user first (Get): it can come from an
// environment file of a project that the user does not control.
func (s *McpService) Approve(ctx context.Context, scope, name string) (*McpServer, error) {
	scope, err := checkMcpKey(scope, name)
	if err != nil {
		return nil, err
	}
	srv, err := s.d.Client.ApproveMCPServer(ctx, scope, name)
	if err != nil {
		return nil, err
	}
	return cleanMcpOne(srv), nil
}

// SetEnabled turns an MCP server definition on or off, as "sandpit mcp
// enable" and "sandpit mcp disable" do. With the scope of a sandbox that
// has no definition with the name, it turns the global definition off for
// that sandbox only: it adds a copy of the global definition to the scope
// of the sandbox, turned off. To turn the server on again, it removes that
// copy. It does not change a definition from an environment file that
// waits for an approval.
func (s *McpService) SetEnabled(ctx context.Context, scope, name string, on bool) (*McpChange, error) {
	scope, err := checkMcpKey(scope, name)
	if err != nil {
		return nil, err
	}
	c := s.d.Client
	srv, err := c.MCPServer(ctx, scope, name)
	switch {
	case client.IsNotFound(err) && scope != mcpdef.ScopeGlobal:
		return s.sandboxEnabled(ctx, scope, name, on)
	case err != nil:
		return nil, err
	}
	fromEnv := srv.Source != nil && *srv.Source == api.McpServerSourceEnv
	if fromEnv && !mcpApproved(srv) {
		// A put approves a definition from an environment file. A
		// change of the on/off state must not approve it with no check
		// by the user.
		return nil, &Error{
			Code:    CodeConflict,
			Message: fmt.Sprintf("the MCP server %s comes from an environment file and waits for an approval", name),
			Hint:    "Check the definition and approve it first.",
		}
	}
	if on && scope != mcpdef.ScopeGlobal && !fromEnv && !mcpOn(srv) && !mcpHasLogin(srv) {
		// A copy of the global definition that a turn-off for one
		// sandbox made: remove it, so that the sandbox uses the global
		// definition again.
		g, gerr := c.MCPServer(ctx, mcpdef.ScopeGlobal, name)
		if gerr == nil && sameMcpSpec(srv, g) {
			if err := c.DeleteMCPServer(ctx, scope, name); err != nil {
				return nil, err
			}
			note := fmt.Sprintf("Sandbox %s uses the global definition of the MCP server %s again.", scope, name)
			if !mcpOn(g) {
				note += " The global definition is off."
			}
			return &McpChange{Server: *cleanMcpOne(g), Note: note}, nil
		}
	}
	if mcpOn(srv) == on {
		return &McpChange{Server: *cleanMcpOne(srv), Note: fmt.Sprintf("The MCP server %s is %s for the %s.", name, onOff(on), mcpScopeText(scope))}, nil
	}
	spec, err := mcpSpecOf(srv)
	if err != nil {
		return nil, err
	}
	spec.Enabled = &on
	out, err := c.PutMCPServer(ctx, scope, name, spec)
	if err != nil {
		return nil, err
	}
	note := ""
	if fromEnv {
		note = "The definition came from an environment file. It now has the source user, so \"sandpit env down\" does not remove it."
	}
	return &McpChange{Server: *cleanMcpOne(out), Note: note}, nil
}

// sandboxEnabled turns the global definition name on or off for the
// sandbox scope, which has no definition with that name.
func (s *McpService) sandboxEnabled(ctx context.Context, scope, name string, on bool) (*McpChange, error) {
	c := s.d.Client
	g, err := c.MCPServer(ctx, mcpdef.ScopeGlobal, name)
	if err != nil {
		if client.IsNotFound(err) {
			return nil, errorf(CodeNotFound, "the MCP server %s does not exist in the scope of sandbox %s or in the global scope", name, scope)
		}
		return nil, err
	}
	switch {
	case on == mcpOn(g):
		return &McpChange{Server: *cleanMcpOne(g), Note: fmt.Sprintf("The MCP server %s is %s for sandbox %s (the global definition).", name, onOff(on), scope)}, nil
	case on:
		return nil, &Error{
			Code:    CodeConflict,
			Message: fmt.Sprintf("the global definition of the MCP server %s is off", name),
			Hint:    "Turn it on for all sandboxes on the MCP servers screen.",
		}
	}
	spec, err := mcpSpecOf(g)
	if err != nil {
		return nil, err
	}
	spec.Enabled = ptr(false)
	out, err := c.PutMCPServer(ctx, scope, name, spec)
	if err != nil {
		return nil, err
	}
	return &McpChange{
		Server: *cleanMcpOne(out),
		Note:   fmt.Sprintf("The MCP server %s is off for sandbox %s. Sandpit added a copy of the global definition to the scope of the sandbox, turned off.", name, scope),
	}, nil
}

// Remove removes an MCP server definition. The daemon also stops and
// removes the helper sandboxes of the server and removes its OAuth
// tokens.
func (s *McpService) Remove(ctx context.Context, scope, name string) error {
	scope, err := checkMcpKey(scope, name)
	if err != nil {
		return err
	}
	return s.d.Client.DeleteMCPServer(ctx, scope, name)
}

// Login starts the OAuth login of a remote MCP server on the host. method
// is browser or manual. The operation carries the sign-in URL; give its ID
// to Wait, SubmitLoginCode or CancelLogin. The browser method needs a
// browser on the host of the daemon, so the app refuses it for a remote
// daemon.
func (s *McpService) Login(ctx context.Context, scope, name, method string) (*api.Operation, error) {
	scope, err := checkMcpKey(scope, name)
	if err != nil {
		return nil, err
	}
	m := api.McpLoginRequestMethod(method)
	switch m {
	case api.McpLoginRequestMethodBrowser:
		if s.d.Client.Remote() {
			return nil, &Error{
				Code:    CodeInvalid,
				Message: "the browser sign-in works only with the daemon on this computer",
				Hint:    "Use the manual sign-in.",
			}
		}
	case api.McpLoginRequestMethodManual:
	default:
		return nil, invalidf("the login method must be browser or manual")
	}
	return s.d.Client.StartMCPLogin(ctx, scope, name, api.McpLoginRequest{Method: m})
}

// SubmitLoginCode gives the answer of a manual login: the full address
// that the browser shows after the sign-in, its query, or CODE#STATE. No
// error text contains the answer.
func (s *McpService) SubmitLoginCode(ctx context.Context, opID, code string) (*api.Operation, error) {
	if err := checkID("operation", opID); err != nil {
		return nil, err
	}
	if code == "" || len(code) > maxLoginCode {
		return nil, invalidf("the answer must have 1 to %d bytes", maxLoginCode)
	}
	op, err := s.d.Client.SubmitOperationCode(ctx, opID, code)
	return op, scrubCode(err, code)
}

// CancelLogin cancels a login that did not end.
func (s *McpService) CancelLogin(ctx context.Context, opID string) (*api.Operation, error) {
	if err := checkID("operation", opID); err != nil {
		return nil, err
	}
	return s.d.Client.CancelOperation(ctx, opID)
}

// Logout removes the OAuth tokens of a remote MCP server.
func (s *McpService) Logout(ctx context.Context, scope, name string) error {
	scope, err := checkMcpKey(scope, name)
	if err != nil {
		return err
	}
	return s.d.Client.DeleteMCPLogin(ctx, scope, name)
}

// Sandbox returns the MCP state of a sandbox: the servers that it can use
// and their state. With tools, the daemon also lists the tools of each
// server that is ready, which can take up to 30 seconds.
func (s *McpService) Sandbox(ctx context.Context, id string, tools bool) (*SandboxMcp, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	m, err := s.d.Client.SandboxMCP(ctx, id, tools)
	if err != nil {
		return nil, err
	}
	return cleanSandboxMcp(m), nil
}

// checkMcpKey checks the scope and the name of a definition. It returns
// the normal form of the scope: global or a sandbox name. An empty scope
// is global.
func checkMcpKey(scope, name string) (string, error) {
	if !mcpNameRE.MatchString(name) {
		return "", invalidf("the MCP server name is not valid: use 1 to 32 lower-case letters, digits and -, and start with a letter or a digit")
	}
	if len(scope) > 256 || hasControl(scope) {
		return "", invalidf("the scope is not valid")
	}
	norm, err := mcpdef.NormaliseScope(scope)
	if err != nil {
		return "", mcpFieldError(err)
	}
	return norm, nil
}

// scrubCode makes sure that an error does not contain the answer of a
// manual login, or the code in it (see scrub). The daemon never puts them
// in an error, so this is a second line of defence.
func scrubCode(err error, answer string) error {
	if err == nil {
		return nil
	}
	e := AsError(err)
	for _, part := range answerParts(answer) {
		if strings.Contains(err.Error(), part) || containsSecret(e.Message, part) || containsSecret(e.Hint, part) {
			return &Error{Code: e.Code, Message: "the daemon refused the answer"}
		}
	}
	return e
}

// answerParts returns the private parts of the answer of a manual login:
// the answer and the code in it. The answer is an address, its query or
// CODE#STATE. A part shorter than 4 bytes is left out, because it can be
// in any text.
func answerParts(answer string) []string {
	parts := []string{answer}
	a := strings.TrimSpace(answer)
	if _, q, ok := strings.Cut(a, "?"); ok {
		a = q
	}
	if i := strings.Index(a, "code="); i >= 0 && (i == 0 || a[i-1] == '&') {
		code, _, _ := strings.Cut(a[i+len("code="):], "&")
		code, _, _ = strings.Cut(code, "#")
		parts = append(parts, code)
		if u, err := url.QueryUnescape(code); err == nil {
			parts = append(parts, u)
		}
	} else if code, _, ok := strings.Cut(a, "#"); ok {
		parts = append(parts, code)
	}
	out := parts[:0]
	for _, p := range parts {
		if len(p) >= 4 && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// mcpScopeText describes a scope for a message: "global scope" or
// "scope of sandbox S".
func mcpScopeText(scope string) string {
	if scope == mcpdef.ScopeGlobal {
		return "global scope"
	}
	return "scope of sandbox " + scope
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// mcpOn tells if a definition is on. A definition with no value is on, as
// in the daemon.
func mcpOn(srv *api.McpServer) bool { return srv.Enabled == nil || *srv.Enabled }

func mcpApproved(srv *api.McpServer) bool { return srv.Approved != nil && *srv.Approved }

// mcpHasLogin tells if a definition has OAuth tokens on the host.
func mcpHasLogin(srv *api.McpServer) bool {
	return srv.AuthState != nil && (*srv.AuthState == api.McpServerAuthStateOauth || *srv.AuthState == api.McpServerAuthStateLoginExpired)
}

// mcpSpecOf returns the spec of a definition: the definition without the
// fields that the daemon sets. It also leaves out the source, so that a
// put of the spec gives the source user.
func mcpSpecOf(srv *api.McpServer) (api.McpServerSpec, error) {
	var spec api.McpServerSpec
	b, err := json.Marshal(srv)
	if err != nil {
		return spec, err
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		return spec, err
	}
	spec.Source = nil
	return spec, nil
}

// sameMcpSpec tells if two definitions have the same spec, apart from the
// enabled field.
func sameMcpSpec(x, y *api.McpServer) bool {
	sx, err1 := mcpSpecOf(x)
	sy, err2 := mcpSpecOf(y)
	if err1 != nil || err2 != nil {
		return false
	}
	sx.Enabled, sy.Enabled = nil, nil
	bx, err1 := json.Marshal(sx)
	by, err2 := json.Marshal(sy)
	return err1 == nil && err2 == nil && string(bx) == string(by)
}

// cleanMcpServers returns the cleaned definitions of a list.
func cleanMcpServers(list []api.McpServer) *McpServerList {
	b := &textBudget{left: MaxMcpText}
	out := &McpServerList{Items: make([]McpServer, 0, min(len(list), MaxMcpServers))}
	for i := range list {
		if len(out.Items) >= MaxMcpServers {
			out.More += len(list) - i
			break
		}
		srv, ok := cleanMcpServer(&list[i], b)
		if !ok {
			out.More++
			continue
		}
		out.Items = append(out.Items, srv)
	}
	return out
}

// cleanMcpOne returns one cleaned definition.
func cleanMcpOne(srv *api.McpServer) *McpServer {
	if srv == nil {
		return &McpServer{}
	}
	out, _ := cleanMcpServer(srv, &textBudget{left: MaxMcpText})
	return &out
}

// cleanMcpServer returns a cleaned copy of a definition. It returns false
// when the budget has no room for it; the copy then has the text up to
// that point.
func cleanMcpServer(srv *api.McpServer, b *textBudget) (McpServer, bool) {
	t := mcpTake{b: b, ok: true}
	out := McpServer{
		Name:      t.text(deref(srv.Name), maxMcpWord+3),
		Scope:     t.text(deref(srv.Scope), maxMcpShortTxt),
		Source:    t.text(string(derefOr(srv.Source, api.McpServerSourceUser)), maxMcpWord),
		Approved:  mcpApproved(srv),
		Enabled:   mcpOn(srv),
		Transport: t.text(string(srv.Transport), maxMcpWord),
		URL:       t.text(deref(srv.Url), mcpdef.MaxURL),
		Command:   t.list(deref(srv.Command), maxMcpArg),
		Image:     t.text(deref(srv.Image), maxMcpItem),
		Headers:   t.list(sortedKeys(deref(srv.Headers)), maxMcpShortTxt),
		Env:       t.list(sortedKeys(deref(srv.Env)), maxMcpShortTxt),
		Secrets:   t.list(pairs(deref(srv.Secrets)), maxMcpShortTxt*2),
		// NetworkAllow are host patterns.
		NetworkAllow:   t.list(deref(srv.NetworkAllow), maxMcpShortTxt),
		ToolsAllow:     t.list(deref(srv.ToolsAllow), maxMcpShortTxt),
		ToolsDeny:      t.list(deref(srv.ToolsDeny), maxMcpShortTxt),
		ToolPrefix:     t.text(deref(srv.ToolPrefix), maxMcpShortTxt),
		TimeoutSeconds: max(deref(srv.TimeoutSeconds), 0),
		Agents:         t.list(deref(srv.Agents), maxMcpShortTxt),
		Scopes:         []string{},
	}
	if srv.AuthState != nil {
		out.AuthState = t.text(string(*srv.AuthState), maxMcpWord)
	}
	if a := srv.Auth; a != nil {
		out.OAuth = a.Oauth != nil && *a.Oauth
		out.AuthSecret = t.text(deref(a.Secret), maxMcpShortTxt)
		if a.Kind != nil {
			out.AuthKind = t.text(string(*a.Kind), maxMcpWord)
		}
		out.AuthHeader = t.text(deref(a.Header), maxMcpShortTxt)
		out.ClientID = t.text(deref(a.ClientId), mcpdef.MaxClientID)
		out.Scopes = t.list(deref(a.Scopes), maxMcpShortTxt)
	}
	fw := make([]string, 0, len(deref(srv.Forward)))
	for _, f := range deref(srv.Forward) {
		fw = append(fw, string(f))
	}
	out.Forward = t.list(fw, maxMcpWord)
	if srv.CreatedAt != nil && !srv.CreatedAt.IsZero() {
		out.CreatedAt = srv.CreatedAt.UTC().Format(time.RFC3339)
	}
	return out, t.ok
}

// cleanSandboxMcp returns a cleaned copy of the MCP state of a sandbox.
func cleanSandboxMcp(m *api.SandboxMcp) *SandboxMcp {
	out := &SandboxMcp{Servers: []McpStatus{}, Tools: []McpTool{}}
	if m == nil {
		return out
	}
	b := &textBudget{left: MaxMcpText}
	t := mcpTake{b: b, ok: true}
	out.Enabled = m.Enabled
	out.GatewayURL = t.text(m.GatewayUrl, maxMcpItem)
	for i, st := range m.Servers {
		if len(out.Servers) >= MaxMcpStatus {
			out.MoreServers += len(m.Servers) - i
			break
		}
		ts := mcpTake{b: b, ok: true}
		cs := McpStatus{
			Name:      ts.text(st.Name, maxMcpWord+3),
			Scope:     ts.text(st.Scope, maxMcpShortTxt),
			Transport: ts.text(string(st.Transport), maxMcpWord),
			State:     ts.text(string(st.State), maxMcpWord),
			Tools:     max(st.Tools, 0),
			Helper:    ts.text(deref(st.Helper), maxMcpShortTxt),
			Error:     ts.text(deref(st.Error), maxMcpError),
		}
		if st.LastCallAt != nil && !st.LastCallAt.IsZero() {
			cs.LastCallAt = st.LastCallAt.UTC().Format(time.RFC3339)
		}
		if r := st.LastResult; r != nil {
			cs.LastResult = &McpResult{
				State: ts.text(string(r.State), maxMcpWord),
				Tools: max(r.Tools, 0),
				Error: ts.text(deref(r.Error), maxMcpError),
				At:    r.At.UTC().Format(time.RFC3339),
			}
		}
		if !ts.ok {
			out.MoreServers++
			continue
		}
		out.Servers = append(out.Servers, cs)
	}
	if m.Tools == nil {
		return out
	}
	out.ToolsListed = true
	tools := *m.Tools
	for i, tool := range tools {
		if len(out.Tools) >= MaxMcpTools {
			out.MoreTools += len(tools) - i
			break
		}
		tt := mcpTake{b: b, ok: true}
		ct := McpTool{
			Name:         tt.text(tool.Name, maxMcpShortTxt),
			Server:       tt.text(tool.Server, maxMcpShortTxt),
			UpstreamName: tt.text(deref(tool.UpstreamName), maxMcpShortTxt),
			Description:  tt.text(deref(tool.Description), MaxMcpDescription),
			Allowed:      tool.Allowed,
		}
		if !tt.ok {
			out.MoreTools++
			continue
		}
		out.Tools = append(out.Tools, ct)
	}
	return out
}

// mcpTake takes cleaned text from a budget. ok becomes false when the
// budget has no room for a text; the text is then "".
type mcpTake struct {
	b  *textBudget
	ok bool
}

func (t *mcpTake) text(s string, max int) string {
	c, ok := t.b.take(s, max)
	if !ok {
		t.ok = false
	}
	return c
}

// list cleans the items of a list, at most maxMcpList of them. An item
// that is empty after the clean is left out. ok becomes false when the
// list has more items.
func (t *mcpTake) list(items []string, max int) []string {
	out := make([]string, 0, min(len(items), maxMcpList))
	for _, s := range items {
		if len(out) >= maxMcpList {
			t.ok = false
			break
		}
		if c := t.text(s, max); c != "" {
			out = append(out, c)
		}
	}
	return out
}

// pairs returns the entries of m as sorted "key=value" texts.
func pairs(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		out = append(out, k+"="+m[k])
	}
	return out
}

// sortedKeys returns the keys of m, sorted.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// deref returns the value of p, or the zero value.
func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// derefOr returns the value of p, or def.
func derefOr[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}
