package server

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/mcpgw"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The MCP gateway: the MCP server definitions, the MCP state of a sandbox
// and the hooks of the MCP fields. The handlers use the MCP gateway of the
// daemon (Options.MCP). When the daemon has no MCP gateway, for example
// because the MCP server file had an error at the start, each endpoint
// answers 503 unavailable. The mcp_gateway setting does not need the MCP
// gateway: it tells if new sandboxes get it.
//
// A definition holds values that are not secret: header values,
// environment variables and command arguments. A definition names its
// secrets. No answer holds a secret value.

// MCPService is the MCP gateway (Options.MCP). *mcpgw.Service satisfies
// it.
type MCPService interface {
	// List returns the definitions of a scope ("" for all scopes), or
	// the definitions that a sandbox can use.
	List(scope, sandbox string) ([]mcpdef.Server, error)
	// Get returns one definition.
	Get(scope, name string) (mcpdef.Server, error)
	// Put adds or replaces a definition.
	Put(srv mcpdef.Server) (mcpdef.Server, error)
	// Approve approves a definition.
	Approve(scope, name string) (mcpdef.Server, error)
	// Remove removes a definition, its helper sandboxes and its OAuth
	// login.
	Remove(ctx context.Context, scope, name string) (mcpdef.Server, error)
	// Count returns the number of definitions.
	Count() int
	// AuthStates returns the auth state of each definition, as
	// McpServer.auth_state, or "" when it is not known.
	AuthStates(list []mcpdef.Server) []string
	// Status returns the MCP state of a sandbox.
	Status(ctx context.Context, sb mcpgw.Sandbox, tools bool) mcpgw.SandboxStatus
	// HelperName returns the name of the helper sandbox of a stdio
	// server for a sandbox.
	HelperName(parent, server string) string
}

var _ MCPService = (*mcpgw.Service)(nil)

// mcpService returns the MCP gateway, or writes 503 when the daemon has
// none.
func (s *server) mcpService(w http.ResponseWriter, r *http.Request) (MCPService, bool) {
	if s.opts.MCP == nil {
		s.writeError(w, r, unavailable("the MCP gateway of the daemon is not available").
			withHint("Look for the cause in the daemon log (sandpit daemon logs). Correct or remove the MCP server file, then restart the daemon."))
		return nil, false
	}
	return s.opts.MCP, true
}

// mcpError maps an error of the MCP gateway to an API error. The texts of
// the errors hold no value of a header, a variable or a command argument.
func mcpError(err error) error {
	var fe *mcpgw.FileError
	switch {
	case errors.As(err, &fe):
		if errors.Is(fe.Err, mcpdef.ErrInvalid) {
			return conflict("%s", err.Error()).withHint("Correct or remove the MCP server file, then try again.")
		}
		return newError(http.StatusInternalServerError, sandbox.CodeInternal, "%s", err.Error()).
			withHint("Look for the cause in the daemon log (sandpit daemon logs).")
	case errors.Is(err, mcpdef.ErrNotFound):
		return notFound("%s", err.Error())
	case errors.Is(err, mcpdef.ErrInvalid):
		return invalid("%s", err.Error())
	case errors.Is(err, mcpdef.ErrLimit):
		return conflict("%s", err.Error())
	}
	return err
}

// ListMcpServers implements api.ServerInterface. The sandbox parameter is
// the ID or the name of a sandbox.
func (s *server) ListMcpServers(w http.ResponseWriter, r *http.Request, params api.ListMcpServersParams) {
	svc, ok := s.mcpService(w, r)
	if !ok {
		return
	}
	sb := deref(params.Sandbox)
	if sb != "" {
		sb = s.sandboxName(r.Context(), sb)
	}
	list, err := svc.List(deref(params.Scope), sb)
	if err != nil {
		s.writeError(w, r, mcpError(err))
		return
	}
	writeJSON(w, http.StatusOK, api.McpServerList{Items: apiMcpServers(list, svc.AuthStates(list))})
}

// GetMcpServer implements api.ServerInterface.
func (s *server) GetMcpServer(w http.ResponseWriter, r *http.Request, scope api.McpScope, name api.McpName) {
	svc, ok := s.mcpService(w, r)
	if !ok {
		return
	}
	srv, err := svc.Get(scope, name)
	if err != nil {
		s.writeError(w, r, mcpError(err))
		return
	}
	writeJSON(w, http.StatusOK, apiMcpServerOf(svc, srv))
}

// PutMcpServer implements api.ServerInterface. A definition from the API
// has the source user, unless the body gives the source env (sandpit env
// up).
func (s *server) PutMcpServer(w http.ResponseWriter, r *http.Request, scope api.McpScope, name api.McpName, _ api.PutMcpServerParams) {
	svc, ok := s.mcpService(w, r)
	if !ok {
		return
	}
	var body api.McpServerSpec
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	srv, e := mcpServerFromSpec(scope, name, body)
	if e != nil {
		s.writeError(w, r, e)
		return
	}
	out, err := svc.Put(srv)
	if err != nil {
		s.writeError(w, r, mcpError(err))
		return
	}
	writeJSON(w, http.StatusOK, apiMcpServerOf(svc, out))
}

// DeleteMcpServer implements api.ServerInterface.
func (s *server) DeleteMcpServer(w http.ResponseWriter, r *http.Request, scope api.McpScope, name api.McpName) {
	svc, ok := s.mcpService(w, r)
	if !ok {
		return
	}
	if _, err := svc.Remove(r.Context(), scope, name); err != nil {
		s.writeError(w, r, mcpError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ApproveMcpServer implements api.ServerInterface.
func (s *server) ApproveMcpServer(w http.ResponseWriter, r *http.Request, scope api.McpScope, name api.McpName, _ api.ApproveMcpServerParams) {
	svc, ok := s.mcpService(w, r)
	if !ok {
		return
	}
	out, err := svc.Approve(scope, name)
	if err != nil {
		s.writeError(w, r, mcpError(err))
		return
	}
	writeJSON(w, http.StatusOK, apiMcpServerOf(svc, out))
}

// GetSandboxMcp implements api.ServerInterface. It lists the servers that
// the sandbox can use, with their state. Only a sandbox that runs and has
// the MCP gateway gives tools: a status request must not start the
// servers of a sandbox that does not run. A helper sandbox has no MCP
// gateway and no servers.
func (s *server) GetSandboxMcp(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.GetSandboxMcpParams) {
	svc, ok := s.mcpService(w, r)
	if !ok {
		return
	}
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	sb, err := m.Lookup(id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := api.SandboxMcp{GatewayUrl: netconf.MCPURL, Servers: []api.McpServerStatus{}}
	wantTools := deref(params.Tools)
	if wantTools {
		out.Tools = &[]api.McpTool{}
	}
	if sb.Helper != nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	out.Enabled = !sb.NoMCP && s.opts.Settings.Get().MCPGatewayEnabled()
	tools := wantTools && out.Enabled && sb.State == sandbox.StateRunning
	st := svc.Status(r.Context(), mcpgw.Sandbox{ID: sb.ID, Name: sb.Name, Agent: sb.Agent}, tools)
	for _, srv := range st.Servers {
		out.Servers = append(out.Servers, apiMcpServerStatus(svc, sb.Name, srv))
	}
	if tools {
		list := make([]api.McpTool, 0, len(st.Tools))
		for _, t := range st.Tools {
			list = append(list, api.McpTool{
				Server:       t.Server,
				Name:         t.Name,
				UpstreamName: ptrIf(t.UpstreamName),
				Description:  ptrIf(t.Description),
				Allowed:      t.Allowed,
			})
		}
		out.Tools = &list
	}
	writeJSON(w, http.StatusOK, out)
}

// apiMcpServerStatus converts the state of a server in a sandbox. When
// the state has no error, the warnings of the broker go in the error
// field: for example about a sandbox definition that hides the global
// definition with the same name. The broker cleans these texts.
func apiMcpServerStatus(svc MCPService, parent string, srv mcpgw.ServerStatus) api.McpServerStatus {
	out := api.McpServerStatus{
		Name:      srv.Name,
		Scope:     srv.Scope,
		Transport: api.McpTransport(srv.Transport),
		State:     api.McpServerStatusState(srv.State),
		Tools:     max(srv.Tools, 0),
	}
	text := srv.Error
	if text == "" {
		text = strings.Join(srv.Warnings, " ")
	}
	out.Error = ptrIf(text)
	if !srv.LastCallAt.IsZero() {
		out.LastCallAt = ptr(srv.LastCallAt.UTC())
	}
	if l := srv.Last; l != nil {
		out.LastResult = &api.McpServerResult{
			State: api.McpServerResultState(l.State),
			Error: ptrIf(l.Error),
			Tools: max(l.Tools, 0),
			At:    l.At.UTC(),
		}
	}
	if srv.Transport == mcpdef.TransportStdio {
		out.Helper = ptrIf(svc.HelperName(parent, srv.Scope+"/"+srv.Name))
	}
	return out
}

// apiMcpServerOf converts one definition, with its auth state.
func apiMcpServerOf(svc MCPService, srv mcpdef.Server) api.McpServer {
	return apiMcpServers([]mcpdef.Server{srv}, svc.AuthStates([]mcpdef.Server{srv}))[0]
}

// apiMcpServers converts definitions. states are their auth states, in
// the same order. A missing or empty state leaves auth_state out.
func apiMcpServers(list []mcpdef.Server, states []string) []api.McpServer {
	out := make([]api.McpServer, len(list))
	for i, srv := range list {
		var state string
		if i < len(states) {
			state = states[i]
		}
		out[i] = apiMcpServer(srv, state)
	}
	return out
}

// apiMcpServer converts one definition.
func apiMcpServer(srv mcpdef.Server, authState string) api.McpServer {
	out := api.McpServer{
		Name:         ptr(srv.Name),
		Scope:        ptr(srv.Scope),
		Source:       ptr(api.McpServerSource(srv.Source)),
		Approved:     ptr(srv.Approved),
		CreatedAt:    timePtr(srv.CreatedAt),
		Transport:    api.McpTransport(srv.Transport),
		Url:          ptrIf(srv.URL),
		Headers:      mapPtr(srv.Headers),
		Command:      slicePtr(srv.Command),
		Image:        ptrIf(srv.Image),
		Env:          mapPtr(srv.Env),
		Secrets:      mapPtr(srv.Secrets),
		NetworkAllow: slicePtr(srv.NetworkAllow),
		ToolsAllow:   slicePtr(srv.Tools.Allow),
		ToolsDeny:    slicePtr(srv.Tools.Deny),
		ToolPrefix:   ptrIf(srv.ToolPrefix),
		Agents:       slicePtr(srv.Agents),
		Enabled:      ptr(srv.Enabled),
	}
	if srv.Timeout > 0 {
		out.TimeoutSeconds = ptr(int(srv.Timeout / time.Second))
	}
	if a := srv.Auth; !a.IsZero() {
		out.Auth = &api.McpAuth{
			Secret:   ptrIf(a.Secret),
			Header:   ptrIf(a.Header),
			ClientId: ptrIf(a.ClientID),
			Scopes:   slicePtr(a.Scopes),
			Oauth:    ptrIf(a.OAuth),
		}
		if a.Kind != "" {
			out.Auth.Kind = ptr(api.McpAuthKind(a.Kind))
		}
	}
	if r := srv.Resources; r != (mcpdef.Resources{}) {
		out.Resources = &api.Resources{Cpus: ptrIf(r.CPUs), MemoryBytes: ptrIf(r.MemoryBytes), DiskBytes: ptrIf(r.DiskBytes)}
	}
	if len(srv.Forward) > 0 {
		f := make([]api.McpForward, len(srv.Forward))
		for i, v := range srv.Forward {
			f[i] = api.McpForward(v)
		}
		out.Forward = &f
	}
	if authState != "" {
		out.AuthState = ptr(api.McpServerAuthState(authState))
	}
	return out
}

// mapPtr returns a copy of m, or nil for an empty map.
func mapPtr(m map[string]string) *map[string]string {
	if len(m) == 0 {
		return nil
	}
	c := maps.Clone(m)
	return &c
}

// mcpServerFromSpec converts the body of a put request. The MCP gateway
// checks the definition. This function refuses only a value that does not
// fit in a definition, and the source env in the global scope: an
// environment file gives definitions to its own sandboxes only.
func mcpServerFromSpec(scope, name string, b api.McpServerSpec) (mcpdef.Server, *apiError) {
	source := mcpdef.SourceUser
	switch src := deref(b.Source); src {
	case "", api.McpServerSourceUser:
	case api.McpServerSourceEnv:
		if norm, err := mcpdef.NormaliseScope(scope); err == nil && norm == mcpdef.ScopeGlobal {
			return mcpdef.Server{}, invalid("a definition with the source env must have a sandbox scope").
				withHint("Put the definition in the scope of one sandbox, or leave out the source.")
		}
		source = mcpdef.SourceEnv
	default:
		v := string(src)
		if len(v) > 32 {
			v = v[:32]
		}
		return mcpdef.Server{}, invalid("source must be user or env, not %q", v)
	}
	srv := mcpdef.Server{
		Name:         name,
		Scope:        scope,
		Source:       source,
		Transport:    mcpdef.Transport(b.Transport),
		URL:          deref(b.Url),
		Headers:      deref(b.Headers),
		Command:      deref(b.Command),
		Image:        deref(b.Image),
		Env:          deref(b.Env),
		Secrets:      deref(b.Secrets),
		NetworkAllow: deref(b.NetworkAllow),
		Tools:        mcpdef.ToolFilter{Allow: deref(b.ToolsAllow), Deny: deref(b.ToolsDeny)},
		ToolPrefix:   deref(b.ToolPrefix),
		Agents:       deref(b.Agents),
		Enabled:      b.Enabled == nil || *b.Enabled,
	}
	if b.TimeoutSeconds != nil {
		// Check the range before the multiplication, which can overflow.
		v, limit := int64(*b.TimeoutSeconds), int64(mcpdef.MaxTimeout/time.Second)
		if v < 0 || v > limit {
			return mcpdef.Server{}, invalid("timeout_seconds: use a whole number of seconds from 0 to %d", limit)
		}
		srv.Timeout = time.Duration(v) * time.Second
	}
	if a := b.Auth; a != nil {
		srv.Auth = mcpdef.Auth{
			Secret:   deref(a.Secret),
			Kind:     mcpdef.AuthKind(deref(a.Kind)),
			Header:   deref(a.Header),
			OAuth:    deref(a.Oauth),
			ClientID: deref(a.ClientId),
			Scopes:   deref(a.Scopes),
		}
	}
	if r := b.Resources; r != nil {
		srv.Resources = mcpdef.Resources{CPUs: deref(r.Cpus), MemoryBytes: deref(r.MemoryBytes), DiskBytes: deref(r.DiskBytes)}
	}
	if b.Forward != nil {
		for _, f := range *b.Forward {
			srv.Forward = append(srv.Forward, string(f))
		}
	}
	return srv, nil
}

// createMCPOptions adds the MCP gateway and the credential settings of a
// create request to req. CreateSandbox calls it after the kits. The value
// false of mcp turns the MCP gateway off for the sandbox, and the value
// false of credentials gives it no credentials.
func (s *server) createMCPOptions(body *api.SandboxCreate, req *sandbox.CreateRequest) {
	traceHook("createMCPOptions")
	req.NoMCP = body.Mcp != nil && !*body.Mcp
	req.NoCredentials = body.Credentials != nil && !*body.Credentials
}

// filterHelpers applies the helpers parameter of a list request. The
// helper sandboxes that run local MCP servers and the builder sandboxes are
// in the list only with helpers=true. ListSandboxes calls it.
func (s *server) filterHelpers(params api.ListSandboxesParams, list []*sandbox.Sandbox) []*sandbox.Sandbox {
	traceHook("filterHelpers")
	if deref(params.Helpers) {
		return list
	}
	out := make([]*sandbox.Sandbox, 0, len(list))
	for _, sb := range list {
		if sb != nil && sb.Helper == nil && sb.Builder == nil {
			out = append(out, sb)
		}
	}
	return out
}

// fillSandboxHelper sets the helper field of a helper sandbox. apiSandbox
// calls it.
func fillSandboxHelper(out *api.Sandbox, sb *sandbox.Sandbox) {
	traceHook("fillSandboxHelper")
	if sb == nil || sb.Helper == nil {
		return
	}
	out.Helper = &api.SandboxHelper{
		Kind:   api.SandboxHelperKind(sb.Helper.Kind),
		Parent: sb.Helper.Parent,
		Server: sb.Helper.Server,
	}
}

// fillRecordMCP sets the MCP fields of a network record. apiRecord calls
// it.
func fillRecordMCP(out *api.NetworkRecord, r audit.Record) {
	traceHook("fillRecordMCP")
	out.McpServer = ptrIf(r.MCPServer)
	out.McpTool = ptrIf(r.MCPTool)
	out.McpMethod = ptrIf(r.MCPMethod)
}

// fillSystemInfoMCP sets the MCP fields of the system information.
// GetSystemInfo calls it. A daemon with no MCP gateway has no MCP fields.
func (s *server) fillSystemInfoMCP(info *api.SystemInfo) {
	traceHook("fillSystemInfoMCP")
	if s.opts.MCP == nil {
		return
	}
	info.Mcp = &api.SystemMcpInfo{
		Gateway: s.opts.Settings.Get().MCPGatewayEnabled(),
		Servers: s.opts.MCP.Count(),
	}
}

// fillSettingsMCP sets the MCP fields of the daemon settings.
// GetDaemonSettings and UpdateDaemonSettings call it.
func (s *server) fillSettingsMCP(out *api.DaemonSettings) {
	traceHook("fillSettingsMCP")
	out.McpGateway = ptr(s.opts.Settings.Get().MCPGatewayEnabled())
}

// updateSettingsMCP applies the MCP fields of a settings change. It adds
// the changed values to attrs, for the log line of the change.
// UpdateDaemonSettings calls it before the other changes. A sandbox gets
// the new value at its next start.
func (s *server) updateSettingsMCP(body api.DaemonSettingsUpdate, attrs *[]any) *apiError {
	traceHook("updateSettingsMCP")
	if body.McpGateway == nil {
		return nil
	}
	v := *body.McpGateway
	if err := s.opts.Settings.SetMCPGateway(v); err != nil {
		return toAPIError(err)
	}
	*attrs = append(*attrs, "mcp_gateway", v)
	return nil
}
