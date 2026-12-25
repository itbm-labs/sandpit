package clienttest

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The MCP gateway. The fake keeps the MCP server definitions in memory,
// and it runs no MCP server. These are its rules:
//
//   - A definition has the checks of the daemon (mcpdef.Validate). The
//     scope is "global" or the name of a sandbox; "sandbox:<name>" is
//     the same as <name>. A scope holds at most 64 definitions.
//   - A definition from the API has the source user, unless the body
//     gives the source env. A definition with the source env must have a
//     sandbox scope. The approval follows the rules of the daemon: a new
//     definition with the source user is approved, a change of forward
//     needs a new approval, and a definition that waits for approval
//     keeps waiting after a change. A definition with the source env is
//     approved only when it replaces an approved definition with the same
//     spec.
//   - The auth state is "secret" when the secret of auth.secret exists in
//     the sandbox scope or the global scope, else "missing". A server
//     with auth.oauth is "oauth" after a fake login (mcplogin.go), else
//     "login_needed".
//   - DELETE also removes the helper sandboxes of the server.
//   - GET /v1/sandboxes/{id}/mcp lists the definitions that the sandbox
//     can use: the global definitions, and the definitions of its scope
//     in their place. A definition for other agents is not in the list.
//     The state is needs_approval, disabled or needs_login when the
//     definition says so, else ready for a sandbox that runs and stopped
//     for another one. SetMCPStatus replaces the state of a server.
//     Only a sandbox that runs and has the MCP gateway gives tools: the
//     tools of SetMCPTools.
//   - The mcp_gateway setting starts as true. A sandbox made with mcp
//     false has no MCP gateway. The fake keeps this by sandbox name.

// mcpState is the MCP data of one fake daemon. s.mu guards it.
type mcpState struct {
	// defs are the definitions by "<scope>/<name>".
	defs map[string]api.McpServer
	// noMCP holds the names of the sandboxes made with mcp false.
	noMCP map[string]bool
	// gateway is the mcp_gateway setting.
	gateway bool
	// status holds the states of SetMCPStatus, by sandbox name and then
	// by server name.
	status map[string]map[string]api.McpServerStatus
	// tools holds the tools of SetMCPTools, by sandbox name.
	tools map[string][]api.McpTool
	// logins holds the OAuth logins of the servers (mcplogin.go), by
	// "<scope>/<name>".
	logins map[string]string
}

// mcpStates holds the MCP data of each fake daemon. Server has no field
// for it, so the fake keeps it here. A weak pointer is the key, so the
// data goes away with the server.
var mcpStates struct {
	mu sync.Mutex
	m  map[weak.Pointer[Server]]*mcpState
}

// mcpData returns the MCP data of s. It makes the data on the first call.
func (s *Server) mcpData() *mcpState {
	wp := weak.Make(s)
	mcpStates.mu.Lock()
	defer mcpStates.mu.Unlock()
	if st := mcpStates.m[wp]; st != nil {
		return st
	}
	if mcpStates.m == nil {
		mcpStates.m = map[weak.Pointer[Server]]*mcpState{}
	}
	st := &mcpState{
		defs:    map[string]api.McpServer{},
		noMCP:   map[string]bool{},
		gateway: true,
		status:  map[string]map[string]api.McpServerStatus{},
		tools:   map[string][]api.McpTool{},
		logins:  map[string]string{},
	}
	mcpStates.m[wp] = st
	runtime.AddCleanup(s, func(wp weak.Pointer[Server]) {
		mcpStates.mu.Lock()
		delete(mcpStates.m, wp)
		mcpStates.mu.Unlock()
	}, wp)
	return st
}

// AddMCPServer adds or replaces a definition with no check, for example a
// definition from an environment file or one that waits for approval.
// srv must have a name and a scope. A nil source is user, and a nil
// approved or enabled is true. Do not call it between Lock and Unlock.
func (s *Server) AddMCPServer(srv api.McpServer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	scope, err := mcpdef.NormaliseScope(deref(srv.Scope))
	if err != nil {
		scope = deref(srv.Scope)
	}
	srv.Scope = ptr(scope)
	if srv.Source == nil {
		srv.Source = ptr(api.McpServerSourceUser)
	}
	if srv.Approved == nil {
		srv.Approved = ptr(true)
	}
	if srv.Enabled == nil {
		srv.Enabled = ptr(true)
	}
	if srv.CreatedAt == nil {
		srv.CreatedAt = ptr(time.Now().UTC().Truncate(time.Second))
	}
	srv.AuthState = nil
	s.mcpData().defs[scope+"/"+deref(srv.Name)] = srv
}

// MCPServers returns the definitions, sorted by scope and name, with no
// auth state. Do not call it between Lock and Unlock.
func (s *Server) MCPServers() []api.McpServer {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.mcpData()
	out := make([]api.McpServer, 0, len(st.defs))
	for _, k := range sortedMCPKeys(st.defs) {
		out = append(out, st.defs[k])
	}
	return out
}

// SetMCPStatus sets the state of servers in the sandbox with the name
// sandbox, by the name of each server. The fake keeps the name, the
// scope and the transport of the definition. Do not call it between
// Lock and Unlock.
func (s *Server) SetMCPStatus(sandbox string, list ...api.McpServerStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.mcpData()
	m := st.status[sandbox]
	if m == nil {
		m = map[string]api.McpServerStatus{}
		st.status[sandbox] = m
	}
	for _, v := range list {
		m[v.Name] = v
	}
}

// SetMCPTools sets the tools of the sandbox with the name sandbox. Do not
// call it between Lock and Unlock.
func (s *Server) SetMCPTools(sandbox string, tools ...api.McpTool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mcpData().tools[sandbox] = slices.Clone(tools)
}

// sortedMCPKeys returns the keys of defs: the global scope first, then
// the sandbox scopes, and the names in each scope, as the daemon sorts.
func sortedMCPKeys(defs map[string]api.McpServer) []string {
	keys := slices.Collect(maps.Keys(defs))
	slices.SortFunc(keys, func(a, b string) int {
		sa, na, _ := strings.Cut(a, "/")
		sb, nb, _ := strings.Cut(b, "/")
		if (sa == mcpdef.ScopeGlobal) != (sb == mcpdef.ScopeGlobal) {
			if sa == mcpdef.ScopeGlobal {
				return -1
			}
			return 1
		}
		if c := strings.Compare(sa, sb); c != 0 {
			return c
		}
		return strings.Compare(na, nb)
	})
	return keys
}

// mcpInvalid returns the 400 answer of an error of mcpdef.
func mcpInvalid(err error) *api.Error {
	return &api.Error{Code: "invalid_argument", Message: err.Error()}
}

// mcpNotFound returns the 404 answer of a definition that does not exist,
// with the text of the daemon.
func mcpNotFound(scope, name string) *api.Error {
	return &api.Error{Code: "not_found", Message: fmt.Sprintf("%s: %s/%s", mcpdef.ErrNotFound, scope, name)}
}

// mcpKey checks the scope and the name of a request, as the daemon does.
// It returns the normal scope.
func mcpKey(scope, name string) (string, *api.Error) {
	// Validate checks the name, then the scope, then the other fields.
	err := mcpdef.Validate(mcpdef.Server{Name: name, Scope: scope, Source: mcpdef.SourceUser})
	var fe *mcpdef.FieldError
	if errors.As(err, &fe) && (fe.Field == "name" || fe.Field == "scope") {
		return "", mcpInvalid(err)
	}
	norm, _ := mcpdef.NormaliseScope(scope)
	return norm, nil
}

// mcpDefOf returns the mcpdef form of a definition, for the checks of
// the daemon.
func mcpDefOf(srv api.McpServer) (mcpdef.Server, *api.Error) {
	out := mcpdef.Server{
		Name:         deref(srv.Name),
		Scope:        deref(srv.Scope),
		Source:       mcpdef.Source(deref(srv.Source)),
		Approved:     deref(srv.Approved),
		Transport:    mcpdef.Transport(srv.Transport),
		URL:          deref(srv.Url),
		Headers:      deref(srv.Headers),
		Command:      deref(srv.Command),
		Image:        deref(srv.Image),
		Env:          deref(srv.Env),
		Secrets:      deref(srv.Secrets),
		NetworkAllow: deref(srv.NetworkAllow),
		Tools:        mcpdef.ToolFilter{Allow: deref(srv.ToolsAllow), Deny: deref(srv.ToolsDeny)},
		ToolPrefix:   deref(srv.ToolPrefix),
		Agents:       deref(srv.Agents),
		Enabled:      deref(srv.Enabled),
	}
	if srv.TimeoutSeconds != nil {
		v, limit := int64(*srv.TimeoutSeconds), int64(mcpdef.MaxTimeout/time.Second)
		if v < 0 || v > limit {
			return mcpdef.Server{}, &api.Error{Code: "invalid_argument",
				Message: fmt.Sprintf("timeout_seconds: use a whole number of seconds from 0 to %d", limit)}
		}
		out.Timeout = time.Duration(v) * time.Second
	}
	if a := srv.Auth; a != nil {
		out.Auth = mcpdef.Auth{Secret: deref(a.Secret), Kind: mcpdef.AuthKind(deref(a.Kind)), Header: deref(a.Header),
			OAuth: deref(a.Oauth), ClientID: deref(a.ClientId), Scopes: deref(a.Scopes)}
	}
	if r := srv.Resources; r != nil {
		out.Resources = mcpdef.Resources{CPUs: deref(r.Cpus), MemoryBytes: deref(r.MemoryBytes), DiskBytes: deref(r.DiskBytes)}
	}
	for _, f := range deref(srv.Forward) {
		out.Forward = append(out.Forward, string(f))
	}
	return out, nil
}

// sameMCPForward tells if a and b have the same forward values, in any
// order.
func sameMCPForward(a, b *[]api.McpForward) bool {
	x, y := slices.Clone(deref(a)), slices.Clone(deref(b))
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

// mcpAuthState returns the auth state of a definition. The caller holds
// s.mu.
func (s *Server) mcpAuthState(srv api.McpServer) api.McpServerAuthState {
	a := srv.Auth
	switch {
	case a != nil && deref(a.Oauth) && s.mcpLoggedIn(srv):
		return api.McpServerAuthStateOauth
	case a != nil && deref(a.Oauth):
		return api.McpServerAuthStateLoginNeeded
	case a != nil && deref(a.Secret) != "":
		name := deref(a.Secret)
		if _, ok := s.Secrets[deref(srv.Scope)+"/"+name]; ok {
			return api.McpServerAuthStateSecret
		}
		if _, ok := s.Secrets[mcpdef.ScopeGlobal+"/"+name]; ok {
			return api.McpServerAuthStateSecret
		}
		return api.McpServerAuthStateMissing
	}
	return api.McpServerAuthStateNone
}

// mcpAnswer returns a definition for an answer, with its auth state. The
// caller holds s.mu.
func (s *Server) mcpAnswer(srv api.McpServer) api.McpServer {
	srv.AuthState = ptr(s.mcpAuthState(srv))
	return srv
}

// mcpMerged returns the definitions that a sandbox can use, sorted by
// name: the global definitions, and the definitions of the sandbox scope
// in their place. The caller holds s.mu.
func (s *Server) mcpMerged(sandbox string) []api.McpServer {
	st := s.mcpData()
	byName := map[string]api.McpServer{}
	for _, srv := range st.defs {
		scope := deref(srv.Scope)
		if scope != mcpdef.ScopeGlobal && scope != sandbox {
			continue
		}
		if old, ok := byName[deref(srv.Name)]; ok && deref(old.Scope) != mcpdef.ScopeGlobal {
			continue
		}
		byName[deref(srv.Name)] = srv
	}
	out := slices.Collect(maps.Values(byName))
	slices.SortFunc(out, func(a, b api.McpServer) int { return strings.Compare(deref(a.Name), deref(b.Name)) })
	return out
}

// ListMcpServers implements api.ServerInterface.
func (s *Server) ListMcpServers(w http.ResponseWriter, _ *http.Request, params api.ListMcpServersParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	scope := deref(params.Scope)
	if scope != "" {
		norm, err := mcpdef.NormaliseScope(scope)
		if err != nil {
			writeAPIError(w, mcpInvalid(err))
			return
		}
		scope = norm
	}
	var list []api.McpServer
	if name := deref(params.Sandbox); name != "" {
		if sb := s.find(name); sb != nil {
			name = sb.Name
		}
		norm, err := mcpdef.NormaliseScope(name)
		if err != nil || norm == mcpdef.ScopeGlobal {
			writeAPIError(w, &api.Error{Code: "invalid_argument", Message: "sandbox: give the name of a sandbox"})
			return
		}
		list = s.mcpMerged(norm)
	} else {
		st := s.mcpData()
		for _, k := range sortedMCPKeys(st.defs) {
			list = append(list, st.defs[k])
		}
	}
	out := api.McpServerList{Items: []api.McpServer{}}
	for _, srv := range list {
		if scope == "" || deref(srv.Scope) == scope {
			out.Items = append(out.Items, s.mcpAnswer(srv))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// GetMcpServer implements api.ServerInterface.
func (s *Server) GetMcpServer(w http.ResponseWriter, _ *http.Request, scope api.McpScope, name api.McpName) {
	s.mu.Lock()
	defer s.mu.Unlock()
	norm, e := mcpKey(scope, name)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	srv, ok := s.mcpData().defs[norm+"/"+name]
	if !ok {
		writeAPIError(w, mcpNotFound(norm, name))
		return
	}
	writeJSON(w, http.StatusOK, s.mcpAnswer(srv))
}

// PutMcpServer implements api.ServerInterface.
func (s *Server) PutMcpServer(w http.ResponseWriter, r *http.Request, scope api.McpScope, name api.McpName, _ api.PutMcpServerParams) {
	var spec api.McpServerSpec
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad JSON body: "+err.Error(), "")
		return
	}
	// The spec fields have the same names in McpServer.
	var srv api.McpServer
	if data, err := json.Marshal(spec); err != nil || json.Unmarshal(data, &srv) != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad JSON body", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	norm, e := mcpKey(scope, name)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	source := api.McpServerSourceUser
	switch deref(spec.Source) {
	case "", api.McpServerSourceUser:
	case api.McpServerSourceEnv:
		if norm == mcpdef.ScopeGlobal {
			writeAPIError(w, &api.Error{Code: "invalid_argument", Message: "a definition with the source env must have a sandbox scope"})
			return
		}
		source = api.McpServerSourceEnv
	default:
		writeAPIError(w, &api.Error{Code: "invalid_argument", Message: "source must be user or env"})
		return
	}
	srv.Name, srv.Scope, srv.Source = ptr(name), ptr(norm), ptr(source)
	if srv.Enabled == nil {
		srv.Enabled = ptr(true)
	}
	if a := srv.Auth; a != nil && deref(a.Secret) != "" && a.Kind == nil {
		a.Kind = ptr(api.McpAuthKindBearer)
	}
	if srv.Forward != nil {
		f := slices.Clone(*srv.Forward)
		slices.Sort(f)
		srv.Forward = &f
	}
	def, e := mcpDefOf(srv)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	if err := mcpdef.Validate(def); err != nil {
		writeAPIError(w, mcpInvalid(err))
		return
	}
	st := s.mcpData()
	key := norm + "/" + name
	old, exists := st.defs[key]
	if !exists {
		n := 0
		for _, d := range st.defs {
			if deref(d.Scope) == norm {
				n++
			}
		}
		if n >= mcpdef.MaxServersPerScope {
			writeAPIError(w, &api.Error{Code: "conflict", Message: fmt.Sprintf("%s: the scope %s has %d MCP servers; remove one first",
				mcpdef.ErrLimit, norm, mcpdef.MaxServersPerScope)})
			return
		}
		srv.CreatedAt = ptr(time.Now().UTC().Truncate(time.Second))
	} else {
		srv.CreatedAt = old.CreatedAt
	}
	switch {
	case source == api.McpServerSourceEnv && !exists:
		srv.Approved = ptr(false)
	case source == api.McpServerSourceEnv:
		oldDef, e := mcpDefOf(old)
		if e != nil {
			writeAPIError(w, e)
			return
		}
		srv.Approved = ptr(oldDef.Approved && oldDef.SameSpec(def))
	case !exists:
		srv.Approved = ptr(true)
	case !sameMCPForward(old.Forward, srv.Forward):
		srv.Approved = ptr(false)
	case deref(old.Source) == api.McpServerSourceUser:
		srv.Approved = ptr(deref(old.Approved))
	default:
		srv.Approved = ptr(true)
	}
	st.defs[key] = srv
	writeJSON(w, http.StatusOK, s.mcpAnswer(srv))
}

// DeleteMcpServer implements api.ServerInterface.
func (s *Server) DeleteMcpServer(w http.ResponseWriter, _ *http.Request, scope api.McpScope, name api.McpName) {
	s.mu.Lock()
	defer s.mu.Unlock()
	norm, e := mcpKey(scope, name)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	st := s.mcpData()
	key := norm + "/" + name
	if _, ok := st.defs[key]; !ok {
		writeAPIError(w, mcpNotFound(norm, name))
		return
	}
	delete(st.defs, key)
	delete(st.logins, key)
	for id, sb := range s.Sandboxes {
		if sb.Helper != nil && sb.Helper.Server == key {
			delete(s.Sandboxes, id)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// ApproveMcpServer implements api.ServerInterface.
func (s *Server) ApproveMcpServer(w http.ResponseWriter, _ *http.Request, scope api.McpScope, name api.McpName, _ api.ApproveMcpServerParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	norm, e := mcpKey(scope, name)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	st := s.mcpData()
	key := norm + "/" + name
	srv, ok := st.defs[key]
	if !ok {
		writeAPIError(w, mcpNotFound(norm, name))
		return
	}
	srv.Approved = ptr(true)
	st.defs[key] = srv
	writeJSON(w, http.StatusOK, s.mcpAnswer(srv))
}

// GetSandboxMcp implements api.ServerInterface.
func (s *Server) GetSandboxMcp(w http.ResponseWriter, _ *http.Request, id api.SandboxID, params api.GetSandboxMcpParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	st := s.mcpData()
	out := api.SandboxMcp{GatewayUrl: netconf.MCPURL, Servers: []api.McpServerStatus{}}
	wantTools := deref(params.Tools)
	if wantTools {
		out.Tools = &[]api.McpTool{}
	}
	if sb.Helper != nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	out.Enabled = st.gateway && !st.noMCP[sb.Name]
	running := sb.State == api.SandboxStateRunning
	for _, srv := range s.mcpMerged(sb.Name) {
		if agents := deref(srv.Agents); len(agents) > 0 && !slices.Contains(agents, sb.Agent) {
			continue
		}
		out.Servers = append(out.Servers, s.mcpStatus(sb.Name, srv, running))
	}
	if wantTools && out.Enabled && running {
		out.Tools = ptr(append([]api.McpTool{}, st.tools[sb.Name]...))
	}
	writeJSON(w, http.StatusOK, out)
}

// mcpStatus returns the state of a server in a sandbox. The caller holds
// s.mu.
func (s *Server) mcpStatus(sandbox string, srv api.McpServer, running bool) api.McpServerStatus {
	name := deref(srv.Name)
	out := api.McpServerStatus{Name: name, Scope: deref(srv.Scope), Transport: srv.Transport, State: api.McpServerStatusStateStopped}
	switch {
	case !deref(srv.Approved):
		out.State = api.McpServerStatusStateNeedsApproval
	case !deref(srv.Enabled):
		out.State = api.McpServerStatusStateDisabled
	case srv.Auth != nil && deref(srv.Auth.Oauth) && !s.mcpLoggedIn(srv):
		out.State = api.McpServerStatusStateNeedsLogin
	case running:
		out.State = api.McpServerStatusStateReady
	}
	if v, ok := s.mcpData().status[sandbox][name]; ok {
		v.Name, v.Scope, v.Transport = out.Name, out.Scope, out.Transport
		out = v
	}
	if srv.Transport == api.McpTransportStdio && out.Helper == nil {
		out.Helper = ptr(sandbox + "-mcp-" + name)
	}
	return out
}

// createMCPOptions applies the MCP gateway settings of a create request to
// sb, the new sandbox. CreateSandbox calls it with s.mu held, after
// createKitOptions. A sandbox made with mcp false has no MCP gateway.
func (s *Server) createMCPOptions(req *api.SandboxCreate, sb *api.Sandbox) {
	st := s.mcpData()
	if req.Mcp != nil && !*req.Mcp {
		st.noMCP[sb.Name] = true
		return
	}
	delete(st.noMCP, sb.Name)
}

// filterHelpers applies the helpers parameter of a list request: the
// helper sandboxes that run local MCP servers and the builder sandboxes are
// in the list only with helpers=true. ListSandboxes calls it with s.mu held.
func (s *Server) filterHelpers(params api.ListSandboxesParams, list []api.Sandbox) []api.Sandbox {
	if deref(params.Helpers) {
		return list
	}
	out := make([]api.Sandbox, 0, len(list))
	for _, sb := range list {
		if sb.Helper == nil && sb.Builder == nil {
			out = append(out, sb)
		}
	}
	return out
}

// fillSystemInfoMCP sets the MCP fields of the system information.
// GetSystemInfo calls it with s.mu held.
func (s *Server) fillSystemInfoMCP(info *api.SystemInfo) {
	st := s.mcpData()
	info.Mcp = &api.SystemMcpInfo{Gateway: st.gateway, Servers: len(st.defs)}
}

// fillSettingsMCP sets the MCP fields of the daemon settings.
// GetDaemonSettings and UpdateDaemonSettings call it with s.mu held.
func (s *Server) fillSettingsMCP(out *api.DaemonSettings) {
	out.McpGateway = ptr(s.mcpData().gateway)
}

// updateSettingsMCP applies the MCP fields of a settings change.
// UpdateDaemonSettings calls it with s.mu held, before the other changes.
// A non-nil error stops the change.
func (s *Server) updateSettingsMCP(u api.DaemonSettingsUpdate) *api.Error {
	if u.McpGateway != nil {
		s.mcpData().gateway = *u.McpGateway
	}
	return nil
}
