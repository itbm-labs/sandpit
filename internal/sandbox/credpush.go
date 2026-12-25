package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// New credentials in running sandboxes.
//
// The gateway reads the secrets at request time, so a new value of a secret
// has an effect at once. But the guest of a running sandbox does not have
// the variables of a secret that is new for it, or the credential files of a
// new OAuth login. After a change of a secret, the API server calls
// PushCredential. For each running sandbox that uses the credential, the
// manager then:
//
//  1. Gives the sandbox a binding for a new custom secret, and gives the
//     gateway the new bindings (gateway.Sandbox.SetCreds).
//  2. Changes the variables of the credential for the sessions that start
//     later (guestproto.OpAgentEnv). The values come from guestEnv, so a
//     variable of the user or of the adapter still wins.
//  3. Sends the credential files of the agent, when the credential is the
//     one of its OAuth adapter: the files of the login, and the setup
//     files, which can hold the placeholder of an API key.
//
// A process that runs keeps its environment, and an agent reads its
// credential files at its start. So the result tells for each sandbox if the
// user must start the agent again. A guest agent of an earlier version has
// no OpAgentEnv: then the sandbox needs a restart.
//
// No log line has a value or a placeholder.

// CredentialRestart tells what gives a new credential to the agent of a
// running sandbox.
type CredentialRestart string

const (
	// CredentialRestartNone: the agent can use the credential now.
	CredentialRestartNone CredentialRestart = "none"
	// CredentialRestartAgent: the agent runs since before the change. The
	// next start of the agent has the credential. The sandbox can run on.
	CredentialRestartAgent CredentialRestart = "agent"
	// CredentialRestartSandbox: only the next start of the sandbox has the
	// credential.
	CredentialRestartSandbox CredentialRestart = "sandbox"
)

// CredentialChange is a change of a secret in the store.
type CredentialChange struct {
	// Scope is secrets.ScopeGlobal, the scope of an account, or the name
	// of a sandbox.
	Scope string
	// Name is a built-in credential service, or the name of a custom
	// secret with Custom.
	Name   string
	Custom bool
	// OldVars are the guest variables that a custom secret had before the
	// change. A variable that it does not have any more goes away.
	OldVars []string
}

// CredentialSandbox is a running sandbox that uses a credential.
type CredentialSandbox struct {
	Name    string            `json:"name"`
	Restart CredentialRestart `json:"restart"`
}

// credentialPushTimeout limits the work for one sandbox. It includes the
// wait for another operation of the sandbox.
const credentialPushTimeout = 2 * time.Minute

// PushCredential gives a new, changed or removed credential to the running
// sandboxes that use it, and tells what each of them needs. See New
// credentials in running sandboxes. The sandboxes are:
//
//   - For the global scope: each sandbox that binds the credential, except a
//     sandbox with an account for the service.
//   - For the scope of an account: each sandbox with this account for the
//     service.
//   - For the scope of a sandbox: only the sandbox with that name.
//
// For the first two, a sandbox whose own secret scope has the credential does
// not count, because that one wins.
//
// A helper sandbox is not in the result. A stopped sandbox gets the
// credential at its next start, so it is also not in the result. The result
// is sorted by name.
//
// When ctx ends before the work for a sandbox, the work goes on in the
// background, and the result says CredentialRestartSandbox for a sandbox
// that runs. A sandbox that starts at that time is then not in the result.
func (m *Manager) PushCredential(ctx context.Context, c CredentialChange) []CredentialSandbox {
	return m.impl.pushCredential(ctx, c)
}

func (m *manager) pushCredential(ctx context.Context, c CredentialChange) []CredentialSandbox {
	m.forksGotSecret(c.Scope)
	targets := m.credentialTargets(c)
	type result struct {
		i       int
		restart CredentialRestart
	}
	results := make(chan result, len(targets))
	sem := make(chan struct{}, maxPushes)
	started := 0
	for i, e := range targets {
		if !m.goBackground(func() {
			pctx, cancel := context.WithTimeout(m.ctx, credentialPushTimeout)
			defer cancel()
			select {
			case sem <- struct{}{}:
			case <-pctx.Done():
				results <- result{i, CredentialRestartSandbox}
				return
			}
			defer func() { <-sem }()
			restart, err := m.pushCredentialTo(pctx, e, c)
			if err != nil {
				m.log.Warn("the running sandbox did not get the credential; its next start has it",
					"sandbox", m.entryName(e), "name", c.Name, "err", cleanText(err.Error(), maxErrText))
				restart = CredentialRestartSandbox
			}
			results <- result{i, restart}
		}) {
			break // The daemon stops.
		}
		started++
	}
	got := make([]CredentialRestart, len(targets))
	for range started {
		select {
		case r := <-results:
			got[r.i] = r.restart
			continue
		case <-ctx.Done():
		}
		break
	}
	var out []CredentialSandbox
	for i, e := range targets[:started] {
		sb, _ := m.snapshot(e)
		if got[i] == "" {
			if sb.State != StateRunning || ctx.Err() == nil {
				continue
			}
			got[i] = CredentialRestartSandbox
		}
		out = append(out, CredentialSandbox{Name: sb.Name, Restart: got[i]})
	}
	return out
}

// credentialTargets returns the sandboxes that run or start and that use
// the credential, sorted by name.
func (m *manager) credentialTargets(c CredentialChange) []*entry {
	type target struct {
		name string
		e    *entry
	}
	var targets []target
	account, _ := secrets.ScopeAccount(c.Scope)
	shared := c.Scope == secrets.ScopeGlobal || account != ""
	m.mu.Lock()
	for _, e := range m.byID {
		switch {
		case e.gone || e.sb.Helper != nil:
			continue
		case !shared && e.sb.Name != c.Scope:
			continue
		case shared && !c.Custom && e.sb.Accounts[c.Name] != account:
			continue
		case e.sb.State != StateRunning && e.sb.State != StateStarting:
			continue
		case !c.Custom && keyPlaceholder(e.sb, c.Name) == "":
			continue
		}
		targets = append(targets, target{e.sb.Name, e})
	}
	m.mu.Unlock()
	if shared {
		targets = slices.DeleteFunc(targets, func(t target) bool { return m.ownCredential(t.name, c) })
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].name < targets[j].name })
	out := make([]*entry, len(targets))
	for i, t := range targets {
		out[i] = t.e
	}
	return out
}

// ownCredential tells if the secret scope of the sandbox name has the
// credential, so that the sandbox does not use the one of the global scope or
// of its account.
func (m *manager) ownCredential(name string, c CredentialChange) bool {
	if c.Custom {
		if m.custom == nil {
			return false
		}
		_, ok := m.custom.Get(name, c.Name)
		return ok
	}
	if m.sec == nil {
		return false
	}
	v, err := m.sec.Get(name, c.Name)
	defer clear(v)
	return err == nil && len(v) > 0
}

// pushCredentialTo gives the credential to one sandbox. The result is empty
// when the sandbox does not run any more. It waits while another operation
// of the sandbox runs, for example a start, so that the values of a start
// never replace newer values.
func (m *manager) pushCredentialTo(ctx context.Context, e *entry, c CredentialChange) (CredentialRestart, error) {
	if err := lockEntry(ctx, e); err != nil {
		return "", asError(err, CodeUnavailable)
	}
	defer unlockEntry(e)
	if xerr := m.checkGone(e); xerr != nil {
		return "", nil
	}
	sb, ag := m.snapshot(e)
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	if sb.State != StateRunning || rt == nil {
		return "", nil
	}
	if c.Custom && m.ensureCustom(e) {
		sb, ag = m.snapshot(e)
		// The clone is only for the gateway.
		rt.gsb.SetCreds(cloneSandbox(sb).Creds)
	}
	cctx, cancel := context.WithTimeout(ctx, agentFilesTimeout)
	defer cancel()
	features, err := rt.guestFeatures(cctx)
	if err != nil {
		return "", guestError(sb.Name, err)
	}
	ag.Env = m.personalEnv(sb, ag.Env)
	// The guest gets only the variables of the credential, so the values for
	// the time zone and Docker Engine have no effect here.
	env := guestEnv(sb, ag, m.sec, m.custom, "", m.browserShim(), false, m.mcpGuestEnv(sb))
	changed := false
	hasEnv := slices.Contains(features, guestproto.FeatureAgentEnv)
	if hasEnv {
		if changed, err = m.pushCredentialEnv(cctx, rt, sb, c, env); err != nil {
			return "", err
		}
	}
	login, err := m.pushCredentialFiles(cctx, e, rt, sb, ag, c, env)
	if err != nil {
		return "", err
	}
	switch {
	case !hasEnv:
		// A guest agent of an earlier version. It is not known if the
		// variables changed.
		return CredentialRestartSandbox, nil
	case !changed && !login:
		return CredentialRestartNone, nil
	}
	m.log.Info("gave the credential to the running sandbox", "sandbox", sb.Name, "name", c.Name)
	resp, err := rt.call(cctx, guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
	if err == nil && !resp.Running {
		return CredentialRestartNone, nil
	}
	return CredentialRestartAgent, nil
}

// pushCredentialEnv changes the variables of the credential for the new
// sessions of the guest. env is the environment that a start of the sandbox
// gives now. It returns true when a variable changed.
func (m *manager) pushCredentialEnv(ctx context.Context, rt *runtime, sb *Sandbox, c CredentialChange, env map[string]string) (bool, error) {
	names, gone := m.credentialVars(sb, c)
	req := guestproto.Request{Op: guestproto.OpAgentEnv, Env: map[string]string{}}
	for _, n := range names {
		switch v, ok := env[n]; {
		case n == "TZ":
			// guestEnv has no time zone here.
		case ok:
			req.Env[n] = v
		case gone:
			req.Unset = append(req.Unset, n)
		}
	}
	for _, n := range c.OldVars {
		if _, ok := env[n]; !ok && n != "TZ" && !slices.Contains(names, n) && !slices.Contains(req.Unset, n) {
			req.Unset = append(req.Unset, n)
		}
	}
	if len(req.Env)+len(req.Unset) == 0 {
		return false, nil
	}
	resp, err := rt.call(ctx, req)
	if err != nil {
		return false, guestCallError(sb.Name, resp, err)
	}
	return resp.Changed, nil
}

// credentialVars returns the guest variables of the credential in the
// sandbox. gone is true when the sandbox must not have them any more: the
// secret or its definition is not there, or the secret is an OAuth record,
// which has no variable. When the store cannot tell it, for example because
// a credential helper failed, gone is false, so that the guest keeps the
// variables that it has.
func (m *manager) credentialVars(sb *Sandbox, c CredentialChange) (names []string, gone bool) {
	if c.Custom {
		if m.custom == nil {
			return nil, false
		}
		for _, scope := range []string{sb.Name, secrets.ScopeGlobal} {
			if def, ok := m.custom.Get(scope, c.Name); ok {
				return def.Env, false
			}
		}
		return c.OldVars, true
	}
	svc, ok := credentials.LookupService(c.Name)
	if !ok || m.sec == nil {
		return nil, false
	}
	for _, scope := range secrets.LookupScopes(m.sec, sb.Name, c.Name) {
		v, err := m.sec.Get(scope, c.Name)
		switch {
		case errors.Is(err, secrets.ErrNotFound):
			continue
		case err != nil:
			return svc.EnvVars, false
		}
		oauth := credentials.ValueFormatOf(svc, v) == credentials.ValueOAuth
		clear(v)
		return svc.EnvVars, oauth
	}
	return svc.EnvVars, true
}

// pushCredentialFiles sends the credential files of the agent of the
// sandbox, when the credential is the service of its OAuth adapter. It
// returns true when the guest got its first login for the service: the
// placeholders of an earlier login stay the same, so an agent that has them
// needs nothing.
func (m *manager) pushCredentialFiles(ctx context.Context, e *entry, rt *runtime, sb *Sandbox, ag agentState, c CredentialChange, env map[string]string) (bool, error) {
	ad, ok := sb.adapter(nil)
	if c.Custom || !ok || ad.OAuth == nil || ad.OAuth.Service != c.Name {
		return false, nil
	}
	known := 0
	if m.oauth != nil {
		known = len(m.oauth.Placeholders(sb.Name))
	}
	files, xerr := m.agentFiles(sb)
	if xerr != nil {
		return false, xerr
	}
	login := len(files) > 0
	first := login && len(m.oauth.Placeholders(sb.Name)) > known
	var launch []string
	if !hasWorkloadKit(sb) {
		launch = sb.agentCommand(ag)
	}
	setup, left := m.setupFiles(sb, launch, maps.Clone(env), login)
	m.setSetupWarning(e, left)
	files = m.addFiles(sb, files, noSetupFiles, setup)
	if err := m.sendFiles(ctx, rt, sb, files); err != nil {
		return false, fmt.Errorf("the credential files: %w", err)
	}
	return first, nil
}
