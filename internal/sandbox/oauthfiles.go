package sandbox

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// OAuth logins of agents.
//
// The daemon keeps the real tokens of an OAuth login on the host (package
// oauth). The manager reaches that part of the daemon through
// Options.OAuth. With nil hooks, no sandbox gets the BROWSER shim or agent
// files.
//
// At each start, the manager asks the hooks for the placeholder tokens of
// the sandbox for the OAuth service of its agent adapter
// (agents.Agent.OAuth), when the sandbox binds that service. The adapter
// makes the credential files of the agent from the placeholders, and the
// files go into guestproto.Config.Files. The guest agent writes them
// before the agent starts. pushAgentFiles sends the same files to a
// running sandbox (guestproto.OpAgentFiles), for example after a login.
// When the setting oauth.browser_shim is on, the guest gets
// guestproto.Config.Browser and BROWSER=guestproto.BrowserShim. Remove
// calls OAuthHooks.Forget.
//
// MCP gateway entries. At each start of a sandbox with the MCP gateway
// (mcpGateway), startFiles adds the files of the MCP adapter of its agent
// (agents.Agent.MCPFiles): one entry agents.MCPEntryName with
// netconf.MCPURL and the token of the sandbox (Sandbox.MCPToken), in the
// configuration file of the agent. guestEnv sets the guest variables
// agents.GuestEnvMCPURL and agents.GuestEnvMCPToken, and the start adds
// them to the kit hooks that declare them (kitMCPEnv). With the gateway
// off, startFiles sends the removal files of the adapter: the guest agent
// removes an entry of Sandpit, for example from a saved template, and
// keeps an entry of the user. The same is true for an agent that needs a
// server behind the gateway (agents.MCPAdapter.NeedsServers) while there is
// none (Options.MCPServers). The MCP files need a guest agent with
// guestproto.FeatureAgentFiles2. At a start the guest agent is the one of
// the daemon. pushAgentFiles leaves such files out for an older guest
// agent of a running sandbox, with a warning.
//
// No log line, event or error of this file contains a placeholder, a
// token or a value of an agent file.

// OAuthHooks connect the manager to the OAuth logins of the daemon. The
// daemon gives its oauth.Manager. The methods must be safe for concurrent
// use, and the texts of their errors must not contain a token.
type OAuthHooks interface {
	// GuestTokens returns the placeholder tokens of the sandbox for the
	// credential service. ok is false when the sandbox has no OAuth login
	// for the service, in its own secret scope or in the global scope.
	GuestTokens(sandbox, service string) (oauth.GuestTokens, bool, error)
	// Placeholders returns all OAuth placeholders that the sandbox got.
	Placeholders(sandbox string) []string
	// HandleBrowser checks a URL that a program of the sandbox opened
	// with the BROWSER shim, and opens it on the host when the checks
	// pass. The URL and the process come from the guest.
	HandleBrowser(ctx context.Context, r oauth.BrowserRequest) oauth.BrowserResult
	// Forget removes the placeholders of the sandbox. Remove and a failed
	// create call it.
	Forget(sandbox string)
}

// agentFilesTimeout limits the OpAgentFiles call of pushAgentFiles.
const agentFilesTimeout = 30 * time.Second

// browserShim tells if the sandboxes that start get the BROWSER shim:
// the setting oauth.browser_shim is on, and the daemon has OAuth hooks to
// answer the shim.
func (m *manager) browserShim() bool {
	return m.oauth != nil && m.settings().BrowserShimEnabled()
}

// oauthAdapter returns the OAuth adapter of the agent of a sandbox when
// the sandbox binds its service.
func oauthAdapter(sb *Sandbox) (agents.Agent, bool) {
	ag, ok := sb.adapter(nil)
	if !ok || ag.OAuth == nil || sb.Creds == nil {
		return agents.Agent{}, false
	}
	for _, b := range sb.Creds.Bindings {
		if !b.Custom && b.Service == ag.OAuth.Service {
			return ag, true
		}
	}
	return agents.Agent{}, false
}

// agentFiles returns the agent files of the OAuth adapter of a sandbox. It
// returns no files and no error when the daemon has no OAuth hooks, when
// the agent has no OAuth adapter, when the sandbox does not bind its
// service, or when the sandbox has no login for the service.
func (m *manager) agentFiles(sb *Sandbox) ([]guestproto.AgentFile, *Error) {
	if m.oauth == nil {
		return nil, nil
	}
	ag, ok := oauthAdapter(sb)
	if !ok {
		return nil, nil
	}
	service := ag.OAuth.Service
	tokens, ok, err := m.oauth.GuestTokens(sb.Name, service)
	if err != nil {
		return nil, newError(CodeUnavailable, "", "cannot get the OAuth placeholders of sandbox %s for the service %s: %s",
			sb.Name, service, cleanText(err.Error(), maxErrText))
	}
	if !ok {
		return nil, nil
	}
	files, err := ag.AgentFiles(agentTokens(tokens))
	if err != nil {
		return nil, newError(CodeInternal, "", "cannot make the agent files of sandbox %s for the service %s: %s",
			sb.Name, service, cleanText(err.Error(), maxErrText))
	}
	out := guestAgentFiles(files)
	if key := keyPlaceholder(sb, service); key != "" {
		// A file with the placeholder of the API key belongs to Sandpit
		// (agents.Setup), so the login replaces it.
		for i := range out {
			if out[i].Marker != "" {
				out[i].Owned = []string{key}
			}
		}
	}
	if err := guestproto.ValidateAgentFiles(out); err != nil {
		return nil, newError(CodeInternal, "", "the agent files of sandbox %s are not valid: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	return out, nil
}

// startFiles returns the agent files for guestproto.Config.Files at a
// start: the files of the OAuth adapter, then the MCP files (mcpFiles),
// then the setup files (setupFiles). For a kit sandbox, setup are the setup
// files, which it gets later. left are the setup files that setupFiles
// leaves out. launch is the start command of the agent, and env is its
// environment. An error of the OAuth files goes to
// the log, and the sandbox starts with no OAuth files: the agent can still
// use an API key or a login in the sandbox. MCP files and setup files that
// do not go with the other files go to the log, and the sandbox starts
// without them.
func (m *manager) startFiles(sb *Sandbox, launch []string, env map[string]string) (files, setup []guestproto.AgentFile, left []string) {
	files, xerr := m.agentFiles(sb)
	if xerr != nil {
		m.log.Warn("the sandbox starts with no agent files", "sandbox", sb.Name, "err", xerr.Message)
		files = nil
	}
	login := len(files) > 0
	files = m.addFiles(sb, files, "the sandbox starts with no MCP gateway entry", m.mcpFiles(sb))
	setup, left = m.setupFiles(sb, launch, env, login)
	if sb.Kit != nil {
		return files, setup, left
	}
	return m.addFiles(sb, files, noSetupFiles, setup), nil, left
}

// noSetupFiles is the log message for setup files that a guest does not get.
const noSetupFiles = "the sandbox does not get the answers to the first questions of the agent"

// addFiles returns files with more. When the files do not go together, it
// writes the message msg to the log, and returns files.
func (m *manager) addFiles(sb *Sandbox, files []guestproto.AgentFile, msg string, more []guestproto.AgentFile) []guestproto.AgentFile {
	if len(more) == 0 {
		return files
	}
	all := append(slices.Clip(files), more...)
	if err := guestproto.ValidateAgentFiles(all); err != nil {
		m.log.Warn(msg, "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
		return files
	}
	return all
}

// mcpGateway tells if a start of the sandbox gets the MCP gateway entry
// and variables: the sandbox is not a helper, the create did not turn the
// gateway off (Sandbox.NoMCP), the sandbox has a valid token, and the
// setting mcp.gateway is on.
func (m *manager) mcpGateway(sb *Sandbox) bool {
	return sb.Helper == nil && !sb.NoMCP && validMCPToken(sb.MCPToken) && m.settings().MCPGatewayEnabled()
}

// mcpFiles returns the MCP files of the agent adapter of a sandbox for a
// start: the entry with the URL and the token when the sandbox has the
// MCP gateway, else the removal files. An agent that shows an error for a
// gateway with no servers gets the entry only when a server exists. A helper
// sandbox and an agent with no MCP adapter get no files.
func (m *manager) mcpFiles(sb *Sandbox) []guestproto.AgentFile {
	if sb.Helper != nil {
		return nil
	}
	ag, ok := sb.adapter(nil)
	if !ok || ag.MCP == nil {
		return nil
	}
	if m.mcpGateway(sb) && (!ag.MCP.NeedsServers || m.hasMCPServers(sb)) {
		return guestAgentFiles(ag.MCPFiles(netconf.MCPURL, sb.MCPToken))
	}
	return guestAgentFiles(ag.MCPRemovalFiles(netconf.MCPURL))
}

// mcpGuestEnv returns the guest variables of the MCP gateway of a
// sandbox, or nil when it has no gateway (mcpGateway).
func (m *manager) mcpGuestEnv(sb *Sandbox) map[string]string {
	if !m.mcpGateway(sb) {
		return nil
	}
	return map[string]string{agents.GuestEnvMCPURL: netconf.MCPURL, agents.GuestEnvMCPToken: sb.MCPToken}
}

// supportedFiles leaves out the files that need a feature that the guest
// agent does not have: guestproto.FeatureAgentFiles2
// (guestproto.AgentFile.NeedsFiles2) or guestproto.FeatureAgentFiles3
// (guestproto.AgentFile.NeedsFiles3). It returns the files to send and the
// number of files that it left out.
func supportedFiles(files []guestproto.AgentFile, features []string) ([]guestproto.AgentFile, int) {
	has2 := slices.Contains(features, guestproto.FeatureAgentFiles2)
	has3 := slices.Contains(features, guestproto.FeatureAgentFiles3)
	if has2 && has3 {
		return files, 0
	}
	out := make([]guestproto.AgentFile, 0, len(files))
	for _, f := range files {
		if (has2 || !f.NeedsFiles2()) && (has3 || !f.NeedsFiles3()) {
			out = append(out, f)
		}
	}
	return out, len(files) - len(out)
}

// pushAgentFiles sends the agent files of the OAuth adapter to the guest
// of a running sandbox (guestproto.OpAgentFiles), for example after a
// login on the host or in the sandbox. It waits while another operation of
// the sandbox runs, for example a start, so that the files of a start
// never replace newer files. A sandbox that does not run gets the files at
// its next start, so it is not an error. A sandbox with no files to write
// gets no call.
func (m *manager) pushAgentFiles(ctx context.Context, e *entry) error {
	return m.pushFiles(ctx, e, m.agentFiles)
}

// hasMCPServers tells if the MCP gateway has a server for the sandbox. It
// is true when the daemon cannot tell it yet.
func (m *manager) hasMCPServers(sb *Sandbox) bool {
	return m.mcpServers == nil || m.mcpServers(sb.Name, sb.Agent)
}

// MCPServersChanged tells the manager that the MCP servers of the scope
// (secrets.ScopeGlobal or a sandbox name) changed. The running sandboxes
// whose agent gets the gateway entry only with a server get the new
// configuration file in the background. The agent reads it at its next
// start. A stopped sandbox gets the file at its next start.
func (m *Manager) MCPServersChanged(scope string) { m.impl.mcpServersChanged(scope) }

func (m *manager) mcpServersChanged(scope string) {
	m.forksGotServer(scope)
	m.mu.Lock()
	var targets []*entry
	for _, e := range m.byID {
		if e.gone || (e.sb.State != StateRunning && e.sb.State != StateStarting) {
			continue
		}
		if scope != secrets.ScopeGlobal && e.sb.Name != scope {
			continue
		}
		if ag, ok := e.sb.adapter(nil); ok && ag.MCP != nil && ag.MCP.NeedsServers {
			targets = append(targets, e)
		}
	}
	m.mu.Unlock()
	for _, e := range targets {
		m.goBackground(func() {
			ctx, cancel := context.WithTimeout(context.Background(), agentFilesTimeout)
			defer cancel()
			err := m.pushFiles(ctx, e, func(sb *Sandbox) ([]guestproto.AgentFile, *Error) { return m.mcpFiles(sb), nil })
			if err != nil {
				m.log.Warn("the sandbox did not get the new MCP gateway entry; its next start writes it",
					"sandbox", m.entryName(e), "err", cleanText(err.Error(), maxErrText))
			}
		})
	}
}

// pushFiles sends the agent files that make returns for the sandbox to its
// guest. See pushAgentFiles.
func (m *manager) pushFiles(ctx context.Context, e *entry, files func(*Sandbox) ([]guestproto.AgentFile, *Error)) error {
	if err := lockEntry(ctx, e); err != nil {
		return asError(err, CodeUnavailable)
	}
	defer unlockEntry(e)
	if xerr := m.checkGone(e); xerr != nil {
		return xerr
	}
	sb, _ := m.snapshot(e)
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	if sb.State != StateRunning || rt == nil {
		return nil
	}
	list, xerr := files(sb)
	if xerr != nil {
		return xerr
	}
	return m.sendFiles(ctx, rt, sb, list)
}

// sendFiles sends agent files to the guest of a running sandbox. No files
// means no call. The caller holds the operation lock.
func (m *manager) sendFiles(ctx context.Context, rt *runtime, sb *Sandbox, list []guestproto.AgentFile) error {
	if len(list) == 0 {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, agentFilesTimeout)
	defer cancel()
	features, err := rt.guestFeatures(cctx)
	if err != nil {
		return guestError(sb.Name, err)
	}
	if !slices.Contains(features, guestproto.FeatureAgentFiles) {
		return newError(CodeUnavailable, "Stop and start the sandbox: the next start writes the files. Run: sandpit stop "+sb.Name+" && sandpit start "+sb.Name,
			"the guest agent of sandbox %s cannot write agent files", sb.Name)
	}
	list, left := supportedFiles(list, features)
	if left > 0 {
		m.log.Warn("the guest agent of the sandbox is too old for some agent files; the next start writes them",
			"sandbox", sb.Name, "files", left)
	}
	if len(list) == 0 {
		return nil
	}
	resp, err := rt.call(cctx, guestproto.Request{Op: guestproto.OpAgentFiles, Files: list})
	if err != nil && resp.Error == "" {
		return guestError(sb.Name, err)
	}
	if err != nil || !resp.OK {
		// The guest agent answered with an error.
		return newError(CodeUnavailable, "See the logs of the sandbox: sandpit logs "+sb.Name,
			"the guest agent of sandbox %s did not write the agent files: %s", sb.Name, cleanText(resp.Error, maxErrText))
	}
	m.log.Info("sent the agent files to the sandbox", "sandbox", sb.Name, "files", len(list))
	return nil
}

// forgetOAuth removes the OAuth placeholders of a removed sandbox.
func (m *manager) forgetOAuth(name string) {
	if m.oauth != nil {
		m.oauth.Forget(name)
	}
}

// agentTokens converts the placeholders of package oauth for package
// agents.
func agentTokens(t oauth.GuestTokens) agents.GuestTokens {
	return agents.GuestTokens{
		Access:    t.Access,
		Refresh:   t.Refresh,
		ID:        t.ID,
		ExpiresAt: t.ExpiresAt,
		Scopes:    slices.Clone(t.Scopes),
		Account: agents.GuestAccount{
			Email:   t.Account.Email,
			ID:      t.Account.ID,
			OrgID:   t.Account.OrgID,
			OrgName: t.Account.OrgName,
			Plan:    t.Account.Plan,
			Tier:    t.Account.Tier,
		},
	}
}

// guestAgentFiles converts the agent files of package agents for the
// guest protocol.
func guestAgentFiles(files []agents.GuestFile) []guestproto.AgentFile {
	if len(files) == 0 {
		return nil
	}
	out := make([]guestproto.AgentFile, len(files))
	for i, f := range files {
		out[i] = guestproto.AgentFile{Path: f.Path, Merge: f.Merge, KeepIfSet: f.KeepIfSet, Marker: f.Marker, Mode: f.Mode,
			Format: f.Format, Under: f.Under, OwnedPrefix: f.OwnedPrefix, Rule: f.Rule, Owned: f.Owned}
	}
	return out
}

// kitMCPEnv adds the guest variables of the MCP gateway (mcpGuestEnv) to
// each kit hook of tr that declares them (kits.Translation.InstallEnv and
// StartupEnv). A kit hook gets only its declared variables, so the guest
// variables do not reach it otherwise. A value that the hook has already
// gets the value of the daemon.
func kitMCPEnv(tr *kits.Translation, env map[string]string) {
	if tr == nil || len(env) == 0 {
		return
	}
	add := func(hooks []guestproto.KitHook, declared [][]string) {
		for i := range hooks {
			if i >= len(declared) {
				return
			}
			for _, name := range declared[i] {
				v, ok := env[name]
				if !ok {
					continue
				}
				hooks[i].Env = slices.DeleteFunc(hooks[i].Env, func(item string) bool {
					return strings.HasPrefix(item, name+"=")
				})
				hooks[i].Env = append(hooks[i].Env, name+"="+v)
			}
		}
	}
	add(tr.Config.Install, tr.InstallEnv)
	add(tr.Config.Startup, tr.StartupEnv)
}
