package sandbox

import (
	"context"
	"path/filepath"
	"slices"
	"time"

	"github.com/itbm/sandpit/internal/agents"
	"github.com/itbm/sandpit/internal/guestproto"
	"github.com/itbm/sandpit/internal/oauth"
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
// No log line, event or error of this file contains a placeholder or a
// value of an agent file.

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
	ag, ok := agents.Lookup(sb.Agent)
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
	if err := guestproto.ValidateAgentFiles(out); err != nil {
		return nil, newError(CodeInternal, "", "the agent files of sandbox %s are not valid: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	return out, nil
}

// startFiles returns the agent files for guestproto.Config.Files at a
// start. An error goes to the log, and the sandbox starts with no agent
// files: the agent can still use an API key or a login in the sandbox.
func (m *manager) startFiles(sb *Sandbox) []guestproto.AgentFile {
	files, xerr := m.agentFiles(sb)
	if xerr != nil {
		m.log.Warn("the sandbox starts with no agent files", "sandbox", sb.Name, "err", xerr.Message)
		return nil
	}
	return files
}

// pushAgentFiles sends the agent files of the OAuth adapter to the guest
// of a running sandbox (guestproto.OpAgentFiles), for example after a
// login on the host or in the sandbox. It waits while another operation of
// the sandbox runs, for example a start, so that the files of a start
// never replace newer files. A sandbox that does not run gets the files at
// its next start, so it is not an error. A sandbox with no files to write
// gets no call.
func (m *manager) pushAgentFiles(ctx context.Context, e *entry) error {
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
	files, xerr := m.agentFiles(sb)
	if xerr != nil {
		return xerr
	}
	if len(files) == 0 {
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
	resp, err := rt.call(cctx, guestproto.Request{Op: guestproto.OpAgentFiles, Files: files})
	if err != nil && resp.Error == "" {
		return guestError(sb.Name, err)
	}
	if err != nil || !resp.OK {
		// The guest agent answered with an error.
		return newError(CodeUnavailable, "See the helper log: "+filepath.Join(m.paths.SandboxRuntimeDir(sb.ID), "vmm.log"),
			"the guest agent of sandbox %s did not write the agent files: %s", sb.Name, cleanText(resp.Error, maxErrText))
	}
	m.log.Info("sent the agent files to the sandbox", "sandbox", sb.Name, "files", len(files))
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
			Format: f.Format, Under: f.Under, OwnedPrefix: f.OwnedPrefix}
	}
	return out
}
