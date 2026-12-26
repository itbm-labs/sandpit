package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The API tokens, the principal of a request and its scope.
//
// authenticate (auth.go) puts the principal of each request into the
// request context. The token handlers below make, list and revoke the
// tokens. The hooks check the parts of a request that need more than the
// scope of the operation, and remove the parts of an answer that a token
// below admin must not see.

// TokenStore holds the API tokens (Options.Tokens). *tokens.Store
// implements it.
type TokenStore interface {
	// Create makes a token and returns it with its value.
	Create(opts tokens.CreateOptions) (tokens.Token, string, error)
	// List returns all the tokens, sorted by name.
	List() []tokens.Token
	// Get returns the token with an ID or a name.
	Get(idOrName string) (tokens.Token, error)
	// Revoke removes the token with an ID or a name, and returns it.
	Revoke(idOrName string) (tokens.Token, error)
	// Verify checks a token value and returns its token.
	Verify(value string) (tokens.Token, error)
}

var _ TokenStore = (*tokens.Store)(nil)

// Limits of the checks of host paths.
const (
	// maxGitFile is the largest Git file (.git, commondir, HEAD, gitdir)
	// that the worktree check reads.
	maxGitFile = 4096
	// maxWorktreeEntries is the largest number of linked worktrees that
	// the worktree check reads. A repository with more cannot get a
	// worktree with a run token.
	maxWorktreeEntries = 1000
	// maxPathDepth is the largest number of path elements that the root
	// check walks.
	maxPathDepth = 256
)

// principalKey is the context key of the principal of a request.
type principalKey struct{}

// principal is the caller of a request.
type principal struct {
	// scope is read, run or admin.
	scope string
	// transport is TransportLocal, TransportSSH, TransportTLS
	// or TransportHTTP.
	transport string
	// token is true when the request has a token.
	token     bool
	tokenID   string
	tokenName string
	// roots are the host folders that a run token can use.
	roots []string
	// certSubject is the subject of the client certificate on the TLS
	// listener, made safe to show.
	certSubject string
	// active is the record of the request in the active requests of the
	// token, or nil.
	active *activeRequest
}

// scopeOf returns the scope of the principal of r: read, run or admin. A
// request with no principal in its context has the admin scope, as a
// local request with no token.
func scopeOf(r *http.Request) string {
	if p, ok := r.Context().Value(principalKey{}).(principal); ok && p.scope != "" {
		return p.scope
	}
	return string(api.TokenScopeAdmin)
}

// isAdmin tells if the principal of r has the admin scope.
func isAdmin(r *http.Request) bool {
	return tokens.Scope(scopeOf(r)).Allows(tokens.ScopeAdmin)
}

// withPrincipalScope returns a copy of ctx with a principal that has
// scope. Tests use it to make a request with a token scope.
func withPrincipalScope(ctx context.Context, scope string) context.Context {
	return context.WithValue(ctx, principalKey{}, principal{scope: scope})
}

// callerOf returns the principal of r. A request with no principal (a test
// that calls a handler directly) is a local request with no token.
func callerOf(r *http.Request) principal {
	if p, ok := principalOf(r); ok {
		if p.transport == "" {
			p.transport = transportOf(r)
		}
		return p
	}
	return principal{scope: string(tokens.ScopeAdmin), transport: transportOf(r)}
}

// rootsAllow tells if the principal of r can use the host path. A request
// with the admin scope can use each path. A request with the run scope can
// use a path in the roots of its token only: the path and its real path,
// with the symbolic links resolved, must both be in one root. A run token
// with no roots can use no host path. The read scope can use no host path.
func rootsAllow(r *http.Request, path string) bool {
	switch tokens.Scope(scopeOf(r)) {
	case tokens.ScopeAdmin:
		return true
	case tokens.ScopeRun:
		p, _ := principalOf(r)
		return insideRoots(p.roots, path)
	}
	return false
}

// insideRoots tells if path is in one of roots. The clean path must be
// in the root, and its real path must be in the real path of the same
// root. A part of the path that does not exist yet is added to the real
// path of the part that exists. A path through a broken symbolic link is
// refused.
func insideRoots(roots []string, path string) bool {
	if len(roots) == 0 || path == "" || !filepath.IsAbs(path) || strings.IndexByte(path, 0) >= 0 {
		return false
	}
	path = filepath.Clean(path)
	real, err := realPath(path)
	if err != nil {
		return false
	}
	for _, root := range roots {
		if !filepath.IsAbs(root) {
			continue
		}
		root = filepath.Clean(root)
		if !within(root, path) {
			continue
		}
		realRoot, err := realPath(root)
		if err != nil {
			continue
		}
		if within(realRoot, real) {
			return true
		}
	}
	return false
}

// within tells if path is root or a path in root. Both paths must be
// clean and absolute.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// realPath returns path with the symbolic links resolved. When path does
// not exist, it resolves the deepest part that exists and adds the rest.
// A broken symbolic link gives an error.
func realPath(path string) (string, error) {
	cur, rest := path, ""
	for range maxPathDepth {
		real, err := realpath.Eval(cur)
		if err == nil {
			if rest == "" {
				return real, nil
			}
			return filepath.Join(real, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if _, lerr := os.Lstat(cur); lerr == nil {
			// cur exists, so it is a broken symbolic link.
			return "", errors.New("broken symbolic link")
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
	return "", errors.New("the path is too deep")
}

// apiToken converts a token. The token has no value.
func apiToken(t tokens.Token) api.Token {
	out := api.Token{
		CreatedAt:   t.CreatedAt,
		Description: ptrIf(t.Description),
		ExpiresAt:   timePtr(t.ExpiresAt),
		Id:          t.ID,
		LastUsedAt:  timePtr(t.LastUsedAt),
		Name:        t.Name,
		Roots:       slicePtr(t.Roots),
		Scope:       api.TokenScope(t.Scope),
	}
	if t.Ephemeral {
		out.Ephemeral = ptr(true)
	}
	return out
}

// tokenStore returns the token store, or writes 503 and returns false.
func (s *server) tokenStore(w http.ResponseWriter) (TokenStore, bool) {
	if s.opts.Tokens == nil {
		// writeJSON and not writeError: writeError logs the path of a
		// 5xx answer, and the path can hold a token value that a user
		// gave by mistake.
		writeJSON(w, http.StatusServiceUnavailable, apiErrorBody(unavailable("the token store is not available").
			withHint("Look at the daemon log. Fix or remove the token file, then restart the daemon.")))
		return nil, false
	}
	return s.opts.Tokens, true
}

// tokenError maps an error of the token store to an API error. The
// errors of the store never contain a token value.
func tokenError(err error) *apiError {
	switch {
	case errors.Is(err, tokens.ErrInvalidOptions):
		return invalid("%s", err.Error())
	case errors.Is(err, tokens.ErrNameTaken):
		return conflict("%s", err.Error()).
			withHint("Use another name, or revoke the old token first: sandpit token rm NAME")
	case errors.Is(err, tokens.ErrLimit):
		return conflict("%s", err.Error()).
			withHint("Revoke the tokens that you do not use. Run: sandpit token ls")
	case errors.Is(err, tokens.ErrNotFound):
		return notFound("%s", err.Error()).withHint("Run: sandpit token ls")
	}
	return toAPIError(err)
}

// publishToken sends a token event. The event never has the token value.
func (s *server) publishToken(action string, t tokens.Token, transport string) {
	s.opts.Bus.Publish(events.Event{Type: events.TypeToken, Data: events.TokenEvent{
		Action:    action,
		ID:        t.ID,
		Name:      t.Name,
		Scope:     string(t.Scope),
		Transport: transport,
	}})
}

// ListTokens implements api.ServerInterface. The answer never has a token
// value.
func (s *server) ListTokens(w http.ResponseWriter, r *http.Request) {
	store, ok := s.tokenStore(w)
	if !ok {
		return
	}
	list := store.List()
	out := api.TokenList{Items: make([]api.Token, 0, len(list))}
	for _, t := range list {
		out.Items = append(out.Items, apiToken(t))
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateToken implements api.ServerInterface. It makes a token and gives
// its value once. The idempotency cache does not keep the answer.
func (s *server) CreateToken(w http.ResponseWriter, r *http.Request, _ api.CreateTokenParams) {
	store, ok := s.tokenStore(w)
	if !ok {
		return
	}
	var body api.TokenCreate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	scope, err := tokens.ParseScope(string(body.Scope))
	if err != nil {
		s.writeError(w, r, invalid("scope must be read, run or admin").
			withHint(`For example {"name": "laptop", "scope": "run"}.`))
		return
	}
	expiresIn, err := tokens.ExpiryFromSeconds(body.ExpiresIn)
	if err != nil {
		s.writeError(w, r, tokenError(err))
		return
	}
	tok, value, err := store.Create(tokens.CreateOptions{
		Name:        body.Name,
		Scope:       scope,
		Description: deref(body.Description),
		ExpiresIn:   expiresIn,
		Roots:       deref(body.Roots),
		Ephemeral:   deref(body.Ephemeral),
	})
	if err != nil {
		s.writeError(w, r, tokenError(err))
		return
	}
	caller := callerOf(r)
	s.log.Info("created an API token", "token_id", tok.ID, "token_name", tok.Name, "scope", string(tok.Scope),
		"ephemeral", tok.Ephemeral, "transport", caller.transport, "by_token_id", caller.tokenID)
	s.publishToken(events.TokenCreated, tok, caller.transport)
	writeJSON(w, http.StatusCreated, api.TokenCreated{Token: apiToken(tok), Value: value})
}

// DeleteToken implements api.ServerInterface. The token stops at once:
// the requests that use it now are cancelled. The request that revokes
// its own token gets its answer.
func (s *server) DeleteToken(w http.ResponseWriter, r *http.Request, id string) {
	store, ok := s.tokenStore(w)
	if !ok {
		return
	}
	tok, err := store.Revoke(id)
	if tok.ID == "" {
		s.writeError(w, r, tokenError(err))
		return
	}
	caller := callerOf(r)
	// Revoke removes the token from memory also when it cannot write the
	// file. So the requests stop and the event goes out in both cases.
	cancelled := s.active.cancel(tok.ID, caller.active)
	s.log.Info("revoked an API token", "token_id", tok.ID, "token_name", tok.Name, "scope", string(tok.Scope),
		"transport", caller.transport, "by_token_id", caller.tokenID, "cancelled_requests", cancelled)
	s.publishToken(events.TokenRevoked, tok, caller.transport)
	if err != nil {
		s.writeError(w, r, newError(http.StatusInternalServerError, sandbox.CodeInternal, "%s", err.Error()).
			withHint("The token stops now. Look at the daemon log, and fix the token file."))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// adminKitOptions are the host paths of the kit options. Each one needs
// the admin scope. off is a value that uses no host path, or "".
var adminKitOptions = []struct {
	name string
	get  func(*api.KitOptions) *string
	off  string
}{
	{"ssh_agent_socket", func(o *api.KitOptions) *string { return o.SshAgentSocket }, ""},
	{"ssh_known_hosts", func(o *api.KitOptions) *string { return o.SshKnownHosts }, ""},
	{"git_identity_config", func(o *api.KitOptions) *string { return o.GitIdentityConfig }, "off"},
	{"docker_auth_config", func(o *api.KitOptions) *string { return o.DockerAuthConfig }, ""},
	{"skills_host_store", func(o *api.KitOptions) *string { return o.SkillsHostStore }, ""},
}

// isHostTemplate tells if a template reference names files on the
// daemon host: an OCI layout or a Docker archive.
func isHostTemplate(ref string) bool {
	ref = strings.TrimSpace(ref)
	return strings.HasPrefix(ref, "oci-layout:") || strings.HasPrefix(ref, "docker-archive:")
}

// errOutsideRoots is the error for a host folder that the principal of r
// cannot use. field names the folder; the error does not quote the path.
func errOutsideRoots(r *http.Request, field string) *apiError {
	have := tokens.Scope(scopeOf(r))
	if have != tokens.ScopeRun {
		return insufficientScope(tokens.ScopeRun, have)
	}
	p, _ := principalOf(r)
	if len(p.roots) == 0 {
		return forbidden("%s is a host folder, and the token has no roots", field).
			withHint("A run token with no roots can make only sandboxes with no workspace (mode mountless). Ask an administrator for a token with --root FOLDER.")
	}
	return forbidden("%s is not in the roots of the token", field).
		withHint("Use a folder in the roots of the token. The real path, with the symbolic links resolved, must also be in a root.")
}

// errWorktreeRoots is the error for a new worktree outside the roots of the
// token.
func errWorktreeRoots() *apiError {
	return forbidden("the worktree folder is not in the roots of the token").
		withHint("A new worktree goes into the folder REPO.worktrees next to the repository. Use a token with a root that holds both folders.")
}

// authorizeCreate checks the parts of a create request that need more
// than the scope of the operation, for example host folders. CreateSandbox
// calls it before the kits. It returns nil when the request can go on.
//
// Below the admin scope, a request cannot forward the SSH agent of the
// host, accept a sensitive folder, share the agent configuration of the
// user, use a template or a kit from host files, give the host paths of the
// kit options, or give a model server that the settings do not have. It also
// cannot share the package caches of all projects: a sandbox that it makes
// could then change the packages of projects that are not in its roots. It can
// publish ports on a loopback address only, as in authorizePublish. It can
// add network deny rules, but no allow rules. Each host folder (the
// workspace, the mount sources and the folder of a new worktree) must be in
// the roots of the token.
func (s *server) authorizeCreate(r *http.Request, body *api.SandboxCreate) *apiError {
	traceHook("authorizeCreate")
	have := tokens.Scope(scopeOf(r))
	if have.Allows(tokens.ScopeAdmin) {
		return nil
	}
	if a := body.SshAgent; a != nil && deref(a.Enabled) {
		return insufficientScope(tokens.ScopeAdmin, have).
			withHint("SSH agent forwarding uses the SSH agent of the daemon host. Leave ssh_agent out, or use a token with the admin scope.")
	}
	if e := authorizeModel(r, body.Model); e != nil {
		return e
	}
	if deref(body.AllowSensitiveFolders) {
		return insufficientScope(tokens.ScopeAdmin, have).
			withHint("allow_sensitive_folders gives a sandbox the home folder of the user, or a folder with keys. Use a project folder, or a token with the admin scope.")
	}
	if deref(body.AgentConfig) {
		return insufficientScope(tokens.ScopeAdmin, have).
			withHint("agent_config gives a sandbox files of the home folder of the user. Leave it out, or use a token with the admin scope.")
	}
	if isHostTemplate(deref(body.Template)) {
		return insufficientScope(tokens.ScopeAdmin, have).
			withHint("A token below admin can use only registry templates. Push the template to a registry, or use a token with the admin scope.")
	}
	if deref(body.CacheScope) == api.PackageCacheScopeAll {
		return insufficientScope(tokens.ScopeAdmin, have).
			withHint("The cache scope all shares the package caches with the sandboxes of all projects. Leave cache_scope out, or use a token with the admin scope.")
	}
	for _, k := range deref(body.Kits) {
		if e := needAdminForLayout(r, k.Ref); e != nil {
			return e
		}
	}
	if o := body.KitOptions; o != nil {
		for _, f := range adminKitOptions {
			v := f.get(o)
			if v == nil || *v == "" || f.off != "" && *v == f.off {
				continue
			}
			return insufficientScope(tokens.ScopeAdmin, have).
				withHint("kit_options." + f.name + " is a host path. Leave it out, or use a token with the admin scope.")
		}
	}
	for _, p := range deref(body.Ports) {
		if e := checkPublishHost(have, p.HostIp); e != nil {
			return e
		}
	}
	if len(deref(body.AllowNetwork)) > 0 {
		return insufficientScope(tokens.ScopeAdmin, have).
			withHint("An allow rule gives the sandbox more access to the network, as a policy rule does. Leave allow_network out, or use a token with the admin scope.")
	}
	ws := deref(body.Workspace)
	if ws != "" && !rootsAllow(r, ws) {
		return errOutsideRoots(r, "the workspace")
	}
	if ws != "" && !gitCommonDirInRoots(r, ws) {
		return forbidden("the workspace is a linked Git worktree, and its main Git directory is not in the roots of the token").
			withHint("The sandbox also gets the main Git directory of a linked worktree. Use a token with a root that holds the main Git directory, or give the main work tree as the workspace.")
	}
	for i, mt := range deref(body.Mounts) {
		if !rootsAllow(r, mt.Source) {
			return errOutsideRoots(r, fmt.Sprintf("mounts[%d].source", i))
		}
	}
	if branch := deref(body.Worktree); branch != "" && ws != "" {
		p, _ := principalOf(r)
		if !worktreeInRoots(p.roots, ws, branch) {
			return errWorktreeRoots()
		}
	}
	return nil
}

// authorizeUpdate checks the update of a sandbox with a token below admin:
// the sources of the new mounts must be in the roots of the token.
func (s *server) authorizeUpdate(r *http.Request, body *api.SandboxUpdate) *apiError {
	if tokens.Scope(scopeOf(r)).Allows(tokens.ScopeAdmin) {
		return nil
	}
	if deref(body.AllowSensitiveFolders) {
		return insufficientScope(tokens.ScopeAdmin, tokens.Scope(scopeOf(r))).
			withHint("allow_sensitive_folders gives a sandbox the home folder of the user, or a folder with keys. Use a project folder, or a token with the admin scope.")
	}
	for i, mt := range deref(body.AddMounts) {
		if !rootsAllow(r, mt.Source) {
			return errOutsideRoots(r, fmt.Sprintf("add_mounts[%d].source", i))
		}
	}
	return nil
}

// gitCommonDirInRoots tells if the principal of r can use the main Git
// directory of the workspace ws. When ws is in a linked Git worktree, the
// manager also gives the sandbox the main Git directory of the worktree
// (read and write in the mode direct, read-only in the mode review, and
// the source of the clone in the mode clone). That folder can be outside
// the workspace, so it must also be in the roots of a run token. A
// workspace that is not in a linked worktree, or that the daemon cannot
// read, gives true: the manager checks it again.
func gitCommonDirInRoots(r *http.Request, ws string) bool {
	if isAdmin(r) {
		return true
	}
	info, err := workspace.Inspect(ws)
	if err != nil || info.CommonDir == "" {
		return true
	}
	p, _ := principalOf(r)
	return realInRoots(p.roots, info.CommonDir)
}

// realInRoots tells if the real path of path is in the real path of one of
// roots. It is for a path that the daemon found and that the request does
// not give: such a path can come from a real path, and a root can have a
// symbolic link in its path.
func realInRoots(roots []string, path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	real, err := realPath(filepath.Clean(path))
	return err == nil && insideRoots(realRoots(roots), real)
}

// worktreeCheck returns the check of the worktree of a create request
// (sandbox.CreateRequest.WorktreeAllowed), or nil for the admin scope. A
// sandbox can write the Git files that worktreeInRoots reads, and Git can
// read them in another way. So the manager also checks the folder that it
// got from Git, before a sandbox uses it.
func worktreeCheck(r *http.Request) func(workspace.Info) bool {
	if isAdmin(r) {
		return nil
	}
	p, _ := principalOf(r)
	return func(ws workspace.Info) bool {
		return realInRoots(p.roots, ws.RealPath) && (ws.CommonDir == "" || realInRoots(p.roots, ws.CommonDir))
	}
}

// authorizeWorktreeRemove checks the removal of the worktree of the sandbox
// key with the token of r. The removal deletes a host folder and an entry in
// the main Git directory, so a run token needs both in its roots, as for the
// create of the worktree. The manager checks the rest, and a sandbox that is
// not there.
func (s *server) authorizeWorktreeRemove(r *http.Request, m sandboxManager, key string) *apiError {
	allowed := worktreeCheck(r)
	if allowed == nil {
		return nil
	}
	sb, err := m.Lookup(key)
	if err != nil || sb.Workspace == "" {
		return nil
	}
	ws, err := workspace.Inspect(sb.Workspace)
	if err == nil && !allowed(ws) {
		return forbidden("the worktree of the sandbox is not in the roots of the token").
			withHint("Remove only the sandbox, or use a token with a root that holds the worktree and the main Git directory.")
	}
	return nil
}

// worktreeInRoots tells if a worktree of branch for the workspace ws stays
// in roots. workspace.CreateWorktree uses a linked worktree that has the
// branch, or makes "<main work tree>.worktrees/<branch>". So the work tree, the
// folder "<main work tree>.worktrees", the new folder in it and each linked
// worktree of the branch must be in roots. It reads the Git files of the
// repository with size limits, and gives false when it cannot read them.
//
// The workspace must be in roots as the request gives it. The other
// folders come from its real path, so they must be in the real path of a
// root: a root can have a symbolic link in its path.
func worktreeInRoots(roots []string, ws, branch string) bool {
	if !insideRoots(roots, ws) {
		return false
	}
	real, err := realPath(filepath.Clean(ws))
	if err != nil {
		return false
	}
	roots = realRoots(roots)
	top, ok := findWorkTree(real)
	if !ok || !insideRoots(roots, top) {
		return false
	}
	info, err := workspace.Inspect(top)
	if err != nil {
		return false
	}
	if info.CommonDir != info.GitDir {
		// The .git file of a linked worktree can have a path with a symbolic
		// link, or on Windows a short name such as RUNNER~1. Git resolves it
		// and makes the new folder next to the real main work tree.
		if info.CommonDir, err = realPath(info.CommonDir); err != nil {
			return false
		}
	}
	// A part of the branch name can be a symbolic link in the folder.
	folder := workspace.WorktreeFolder(info, branch)
	if !insideRoots(roots, filepath.Dir(workspace.WorktreeFolder(info, "x"))) || !insideRoots(roots, folder) {
		return false
	}
	common, ok := gitCommonDir(top)
	if !ok {
		return false
	}
	dir := filepath.Join(common, "worktrees")
	f, err := os.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	names, err := f.Readdirnames(maxWorktreeEntries + 1)
	f.Close()
	if err != nil && !errors.Is(err, io.EOF) || len(names) > maxWorktreeEntries {
		return false
	}
	for _, n := range names {
		head, err := readSmall(filepath.Join(dir, n, "HEAD"))
		if err != nil || strings.TrimSpace(head) != "ref: refs/heads/"+branch {
			continue
		}
		back, err := readSmall(filepath.Join(dir, n, "gitdir"))
		if err != nil {
			continue
		}
		p := firstLineOf(back)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, n, p)
		}
		// Git can record a path with a symbolic link in it.
		tree, err := realPath(filepath.Dir(filepath.Clean(p)))
		if err != nil || !insideRoots(roots, tree) {
			return false
		}
	}
	return true
}

// realRoots returns the real path of each root. It leaves out a root that
// is not absolute or that it cannot resolve, so that root allows nothing.
func realRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	for _, root := range roots {
		if !filepath.IsAbs(root) {
			continue
		}
		if real, err := realPath(filepath.Clean(root)); err == nil {
			out = append(out, real)
		}
	}
	return out
}

// findWorkTree returns the top folder of the Git work tree that holds dir:
// the first folder, from dir up, that has a ".git" entry.
func findWorkTree(dir string) (string, bool) {
	for range maxPathDepth {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
	return "", false
}

// gitCommonDir returns the common Git directory of the work tree top. A
// ".git" folder is the common directory. A ".git" file names the Git
// directory of a linked worktree, whose "commondir" file names the common
// directory.
func gitCommonDir(top string) (string, bool) {
	dotgit := filepath.Join(top, ".git")
	fi, err := os.Lstat(dotgit)
	if err != nil {
		return "", false
	}
	if fi.IsDir() {
		return dotgit, true
	}
	if !fi.Mode().IsRegular() {
		return "", false
	}
	data, err := readSmall(dotgit)
	if err != nil {
		return "", false
	}
	gitDir, ok := strings.CutPrefix(firstLineOf(data), "gitdir:")
	gitDir = strings.TrimSpace(gitDir)
	if !ok || gitDir == "" {
		return "", false
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(top, gitDir)
	}
	common, err := readSmall(filepath.Join(gitDir, "commondir"))
	if errors.Is(err, fs.ErrNotExist) {
		return filepath.Clean(gitDir), true
	}
	if err != nil {
		return "", false
	}
	c := firstLineOf(common)
	if c == "" {
		return "", false
	}
	if !filepath.IsAbs(c) {
		c = filepath.Join(gitDir, c)
	}
	return filepath.Clean(c), true
}

// readSmall reads a file of at most maxGitFile bytes.
func readSmall(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxGitFile+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxGitFile {
		return "", errors.New("the file is too large")
	}
	return string(b), nil
}

// firstLineOf returns the first line of s, with no spaces at the ends.
func firstLineOf(s string) string {
	sc := bufio.NewScanner(strings.NewReader(s))
	if sc.Scan() {
		return strings.TrimSpace(sc.Text())
	}
	return ""
}

// routeTemplateImport is the route of a template import.
const routeTemplateImport = "POST /v1/templates/import"

// authorizeRoute checks the arguments of a route that need more than the
// scope of the operation, before the handler reads the body. apiMux calls
// it after authorize. It returns nil when the request can go on.
//
// Below the admin scope, a template import must give its name in the
// query (tag), because the names in an image stream are not known before
// the import. The name cannot be an official template name, the base
// image or an agent template of the settings: a run token must not
// replace a template that other sandboxes use.
func (s *server) authorizeRoute(r *http.Request, pattern string) *apiError {
	if pattern != routeTemplateImport || isAdmin(r) {
		return nil
	}
	have := tokens.Scope(scopeOf(r))
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	if tag == "" {
		return insufficientScope(tokens.ScopeAdmin, have).
			withHint("A token below admin must give the template name: add ?tag=NAME:TAG. The names in the image stream need the admin scope.")
	}
	norm, err := templates.NormaliseRef(tag)
	if err != nil {
		// The manager refuses the tag with a clear error.
		return nil
	}
	if s.reservedTemplate(norm) {
		return insufficientScope(tokens.ScopeAdmin, have).
			withHint("The official templates, the base templates, the base image and the agent templates of the settings need the admin scope. Give another template name.")
	}
	return nil
}

// reservedTemplate tells if the normal reference norm names an official
// template, a base template, or the base image or an agent template of the
// settings.
func (s *server) reservedTemplate(norm string) bool {
	if strings.HasPrefix(norm, officialtemplates.Registry+"/") {
		return true
	}
	st := s.opts.Settings.Get()
	refs := []string{st.BaseImage()}
	for _, b := range officialtemplates.Bases() {
		refs = append(refs, b.Ref)
	}
	for name := range st.Agents {
		if t := st.AgentTemplate(name); t != "" {
			refs = append(refs, t)
		}
	}
	for _, ref := range refs {
		if n, err := templates.NormaliseRef(ref); err == nil && n == norm {
			return true
		}
	}
	return false
}

// authorizePublish checks the host address of a port publish.
// PublishPort calls it after it checked the request. Below the admin
// scope, the host address must be a loopback address. It returns nil when
// the request can go on.
func (s *server) authorizePublish(r *http.Request, body *api.Port) *apiError {
	traceHook("authorizePublish")
	have := tokens.Scope(scopeOf(r))
	if have.Allows(tokens.ScopeAdmin) {
		return nil
	}
	return checkPublishHost(have, body.HostIp)
}

// checkPublishHost refuses a host address that is not a loopback address.
// have is the scope of the request, which is below admin.
func checkPublishHost(have tokens.Scope, hostIP *string) *apiError {
	ip := portfwd.DefaultHostIP()
	if hostIP != nil {
		parsed, err := portfwd.ParseHostIP(*hostIP)
		if err != nil {
			return invalid("host_ip is not a valid host address")
		}
		ip = parsed
	}
	if ip.Unmap().IsLoopback() {
		return nil
	}
	return insufficientScope(tokens.ScopeAdmin, have).
		withHint("A token below admin can publish a port on a loopback address only, for example 127.0.0.1 or ::1.")
}

// authorizePull checks the reference of a template pull. PullTemplate
// calls it. Below the admin scope, the reference must be a registry
// reference. It returns nil when the request can go on.
func (s *server) authorizePull(r *http.Request, ref string) *apiError {
	traceHook("authorizePull")
	have := tokens.Scope(scopeOf(r))
	if have.Allows(tokens.ScopeAdmin) || !isHostTemplate(ref) {
		return nil
	}
	return insufficientScope(tokens.ScopeAdmin, have).
		withHint("A token below admin can pull only registry references. Push the template to a registry, or use a token with the admin scope.")
}

// redactEvent removes the parts of an event that the principal of r must
// not see. It returns false when the event must not be sent. GetEvents
// calls it for each event. The event is a copy, but its data is shared
// with the other streams and the replay buffer of the bus: replace
// e.Data with a new value, and do not change the value that it points
// to.
//
// Below the admin scope, an oauth.browser event keeps the sandbox, the
// decision, the host and the login flag only, and the URL of a browser
// approval loses its query and fragment.
func (s *server) redactEvent(r *http.Request, e *events.Event) bool {
	traceHook("redactEvent")
	if isAdmin(r) {
		return true
	}
	switch d := e.Data.(type) {
	case events.OAuthBrowser:
		e.Data = redactOAuthBrowser(d)
	case *events.OAuthBrowser:
		if d != nil {
			e.Data = redactOAuthBrowser(*d)
		}
	case approvals.Pending:
		e.Data = redactPending(d)
	case *approvals.Pending:
		if d != nil {
			e.Data = redactPending(*d)
		}
	}
	return true
}

// redactOAuthBrowser returns a copy of an oauth.browser event with the
// sandbox, the decision, the host and the login flag only.
func redactOAuthBrowser(d events.OAuthBrowser) events.OAuthBrowser {
	return events.OAuthBrowser{Sandbox: d.Sandbox, Decision: d.Decision, Host: d.Host, Login: d.Login}
}

// redactPending returns a copy of an approval whose browser URL has no
// query, no fragment and no user information. p is a copy, but its
// pointers are shared, so the browser request gets a new value.
func redactPending(p approvals.Pending) approvals.Pending {
	if p.Browser != nil {
		b := *p.Browser
		b.URL = urlWithoutQuery(b.URL)
		p.Browser = &b
	}
	return p
}

// urlWithoutQuery returns u with no query, no fragment and no user
// information. A URL that does not parse gives "".
func urlWithoutQuery(u string) string {
	parsed, err := url.Parse(u)
	if err != nil {
		return ""
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed.String()
}

// redactApproval removes the parts of an approval that the principal of
// r must not see. ListApprovals calls it for each approval. Below the
// admin scope, the URL of a browser approval loses its query and
// fragment.
func (s *server) redactApproval(r *http.Request, a *api.Approval) {
	traceHook("redactApproval")
	if isAdmin(r) || a.Browser == nil {
		return
	}
	b := *a.Browser
	b.Url = urlWithoutQuery(b.Url)
	a.Browser = &b
}

// redactOperation removes the parts of an operation that the principal
// of r must not see. GetOperation and CancelOperation call it. Below the
// admin scope, the login of an OAuth login is left out.
func (s *server) redactOperation(r *http.Request, op *api.Operation) {
	traceHook("redactOperation")
	if isAdmin(r) {
		return
	}
	op.Login = nil
}

// fillSystemInfoRemote sets the daemon ID and the client access of the
// system information. GetSystemInfo calls it.
func (s *server) fillSystemInfoRemote(info *api.SystemInfo, r *http.Request) {
	traceHook("fillSystemInfoRemote")
	info.DaemonId = ptrIf(s.opts.DaemonID)
	p := callerOf(r)
	c := &api.ClientAccess{
		Scope:              api.TokenScope(scopeOf(r)),
		Transport:          api.ClientAccessTransport(p.transport),
		CertificateSubject: ptrIf(p.certSubject),
	}
	if p.token {
		c.TokenId = ptrIf(p.tokenID)
		c.TokenName = ptrIf(p.tokenName)
	}
	info.Client = c
}
