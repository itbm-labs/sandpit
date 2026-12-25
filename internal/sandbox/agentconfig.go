package sandbox

import (
	"bytes"
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agentconfig"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The configuration of the user for the agent (guestproto.AgentConfig).
//
// The user turns it on with the setting agent_config, or for one sandbox with
// CreateRequest.AgentConfig. Each start copies the files of the fixed list
// agents.UserConfig from the home folder of the user that runs the daemon to
// the folder agent-config of the sandbox (package agentconfig), and the guest
// sees this folder read-only at guestproto.AgentConfigDir. So a change on the
// host shows at the next start, and the sandbox never sees the folder of the
// user.
//
//   - The guest agent gets a configuration also with the setting off: it
//     removes the files of an earlier start.
//   - A file in the workspace or in a mount of the host gets nothing. Sandpit
//     never writes these files to the host.
//   - The copy follows no link that a program in a sandbox can make
//     (writableFolders, and links.go of package agentconfig).
//   - A sandbox with a workload kit has no agent of an adapter that Sandpit
//     can rely on, and a helper sandbox has no agent: they get no
//     configuration.
//   - An error does not stop the start. The sandbox gets a warning.

// agentConfigPrefix starts each warning about the configuration of the user.
const agentConfigPrefix = "Your configuration of the agent: "

// takesAgentConfig tells if the sandbox can get the configuration of the
// user.
func takesAgentConfig(sb *Sandbox) (*agents.UserConfig, bool) {
	if sb.Helper != nil || hasWorkloadKit(sb) {
		return nil, false
	}
	ag, ok := agents.Lookup(sb.Agent)
	return ag.UserConfig, ok && ag.UserConfig != nil
}

// sharesAgentConfig tells if the next start of sb gets the configuration of
// the user. The value of the sandbox wins over the setting.
func (m *manager) sharesAgentConfig(sb *Sandbox) bool {
	switch _, ok := takesAgentConfig(sb); {
	case !ok:
		return false
	case sb.AgentConfig != nil:
		return *sb.AgentConfig
	default:
		return m.settings().AgentConfigShared()
	}
}

// fillAgentConfig sets AgentConfig of the copy sb to the value of the next
// start.
func (m *manager) fillAgentConfig(sb *Sandbox) {
	if sb != nil {
		sb.AgentConfig = new(m.sharesAgentConfig(sb))
	}
}

// copyBool returns a copy of b.
func copyBool(b *bool) *bool {
	if b == nil {
		return nil
	}
	return new(*b)
}

// checkAgentConfigRequest refuses a create that asks for the configuration of
// the user for a sandbox that cannot have it.
func checkAgentConfigRequest(req CreateRequest, ag agents.Agent) *Error {
	if req.AgentConfig == nil || !*req.AgentConfig {
		return nil
	}
	if req.helper != nil {
		return errKitAgentConfig()
	}
	if ag.UserConfig == nil {
		return errInvalid("Leave out --agent-config (agent_config in the API).", "the agent %s has no configuration that Sandpit can share", ag.Name)
	}
	return nil
}

// errKitAgentConfig is the error for a sandbox whose workload is not a
// built-in agent.
func errKitAgentConfig() *Error {
	return errInvalid("Leave out --agent-config (agent_config in the API).", "a sandbox with a workload kit cannot get your configuration of the agent")
}

// checkReuseAgentConfig refuses a create that gives another value than the
// sandbox sb that the create uses. The caller holds m.mu.
func (m *manager) checkReuseAgentConfig(sb *Sandbox, want *bool) *Error {
	if want == nil || *want == m.sharesAgentConfig(sb) {
		return nil
	}
	has := "without"
	if m.sharesAgentConfig(sb) {
		has = "with"
	}
	return newError(CodeConflict,
		"Remove the sandbox (sandpit rm "+sb.Name+") and make it again, or give another name.",
		"sandbox %s exists %s your configuration of the agent", sb.Name, has)
}

// addAgentConfig puts the configuration of the user in the spec of a start of
// the sandbox of e.
func (m *manager) addAgentConfig(e *entry, spec *backend.Spec) {
	sb, _ := m.snapshot(e)
	m.setAgentConfigWarnings(e, nil)
	dir := filepath.Join(spec.DataDir, "agent-config")
	if err := os.RemoveAll(dir); err != nil {
		m.log.Warn("cannot remove the earlier copy of the agent configuration", "sandbox", sb.Name, "err", err)
	}
	uc, ok := takesAgentConfig(sb)
	if !ok {
		return
	}
	cfg := &guestproto.AgentConfig{}
	home := spec.Guest.AgentHome
	free := func(rel string) bool { return home != "" && !inHostFolder(sb, path.Join(home, rel)) }
	if uc.Target != "" && free(uc.Target) {
		cfg.Files = []guestproto.AgentConfigFile{{Path: uc.Target}}
	}
	for _, d := range uc.Folders {
		if free(d.Path) {
			cfg.Dirs = append(cfg.Dirs, d.Path)
		}
	}
	spec.Guest.AgentConfig = cfg
	var res agentconfig.Result
	if m.sharesAgentConfig(sb) {
		var err error
		if res, err = m.stageAgentConfig(uc, dir); err != nil {
			m.log.Warn("cannot copy the configuration of the user for the agent", "sandbox", sb.Name, "err", err)
			m.setAgentConfigWarnings(e, []string{"the sandbox does not get it, because the copy failed: " + err.Error()})
			res = agentconfig.Result{}
			_ = os.RemoveAll(dir) // No half copy under the skills.
		}
	}
	m.addSkills(e, sb, dir, &res)
	if res.Text == "" && len(res.Links) == 0 && len(res.Notes) == 0 {
		return
	}
	notes := res.Notes
	if res.Text != "" {
		if len(cfg.Files) > 0 {
			cfg.Files[0].Text = res.Text
		} else {
			notes = append(notes, "the sandbox does not get your instructions, because ~/"+uc.Target+" of the sandbox is in a folder of the host")
		}
	}
	for _, l := range res.Links {
		if slices.ContainsFunc(cfg.Dirs, func(d string) bool { return guestWithin(l, d) }) && free(l) {
			cfg.Links = append(cfg.Links, l)
		}
	}
	if n := len(res.Links) - len(cfg.Links); n > 0 {
		notes = append(notes, "the sandbox does not get some of the skills or commands, because their folder in the sandbox is a folder of the host")
	}
	if len(cfg.Links) > 0 {
		spec.Mounts = append(spec.Mounts, backend.Mount{Source: dir, Destination: guestproto.AgentConfigDir, ReadOnly: true})
	}
	m.setAgentConfigWarnings(e, notes)
}

// stageAgentConfig makes the copy in the folder dir.
func (m *manager) stageAgentConfig(uc *agents.UserConfig, dir string) (agentconfig.Result, error) {
	home, err := m.userHome()
	if err != nil {
		return agentconfig.Result{}, err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return agentconfig.Result{}, err
	}
	return agentconfig.Stage(home, uc, dir, m.writableFolders())
}

// writableFolders returns the folders of the host that a sandbox can change:
// the writable mounts of all sandboxes, with their workspaces. A program in a
// sandbox can make links there.
func (m *manager) writableFolders() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, e := range m.byID {
		for _, mt := range e.sb.Mounts {
			if !mt.ReadOnly {
				out = append(out, mt.Source)
			}
		}
	}
	return out
}

// inHostFolder tells if the guest path p is in the workspace of sb or in one
// of its mounts.
func inHostFolder(sb *Sandbox, p string) bool {
	if sb.Workdir != "" && guestWithin(p, sb.Workdir) {
		return true
	}
	return slices.ContainsFunc(sb.Mounts, func(mt backend.Mount) bool { return guestWithin(p, mt.Destination) })
}

// setAgentConfigWarnings replaces the warnings about the configuration of the
// user. The names of files come from the host.
func (m *manager) setAgentConfigWarnings(e *entry, notes []string) {
	m.replaceWarnings(e, agentConfigPrefix, notes)
}

// replaceWarnings replaces the warnings of the sandbox that start with prefix.
func (m *manager) replaceWarnings(e *entry, prefix string, notes []string) {
	old := func(w string) bool { return strings.HasPrefix(w, prefix) }
	m.mu.Lock()
	has := slices.ContainsFunc(e.sb.Warnings, old)
	m.mu.Unlock()
	if !has && len(notes) == 0 {
		return
	}
	m.update(e, func(s *Sandbox) {
		s.Warnings = slices.DeleteFunc(s.Warnings, old)
		for _, n := range notes {
			s.Warnings = append(s.Warnings, prefix+cleanText(n, maxErrText)+".")
		}
	})
}

// warnAgentConfigGuest adds a warning when the guest agent of a driver
// plug-in is too old for the configuration of the user. The guest agent of the
// other backends is the one of the daemon.
func (m *manager) warnAgentConfigGuest(e *entry, cfg *guestproto.AgentConfig) {
	if cfg == nil || len(cfg.Links) == 0 && !slices.ContainsFunc(cfg.Files, func(f guestproto.AgentConfigFile) bool { return f.Text != "" }) {
		return
	}
	m.mu.Lock()
	builtin, rt := builtinBackend(e.sb.Backend), e.rt
	m.mu.Unlock()
	if builtin || rt == nil {
		return
	}
	m.goBackground(func() {
		ctx, cancel := context.WithTimeout(rt.ctx, agentFilesTimeout)
		defer cancel()
		features, err := rt.guestFeatures(ctx)
		if err == nil && !slices.Contains(features, guestproto.FeatureAgentConfig) {
			m.addWarning(e, agentConfigPrefix+"the sandbox does not get it, because the guest agent of the driver plug-in is too old.")
		}
	})
}

// agentConfigScrubber removes the configuration of the user from a template
// that the user saves: the section of the instruction file, and the links to
// guestproto.AgentConfigDir. A template can go to other persons.
type agentConfigScrubber struct {
	// files are the absolute guest paths of the instruction files.
	files []string
}

// agentConfigScrub returns the scrubber for a sandbox with the home folders
// homes. A template can have the section of another agent, so the scrubber
// reads the files of all adapters.
func agentConfigScrub(homes []string) agentConfigScrubber {
	var s agentConfigScrubber
	for _, ag := range agents.Builtin() {
		if ag.UserConfig == nil || ag.UserConfig.Target == "" {
			continue
		}
		for _, h := range homes {
			s.files = append(s.files, path.Join(h, ag.UserConfig.Target))
		}
	}
	return s
}

func (s agentConfigScrubber) Match(p string) bool { return slices.Contains(s.files, p) }

func (s agentConfigScrubber) Scrub(_ string, data []byte) ([]byte, bool) {
	out, found := guestproto.RemoveAgentConfig(data)
	if !found {
		return data, false
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, true
	}
	return out, false
}

func (s agentConfigScrubber) DropLink(_, link string) bool {
	return guestWithin(path.Clean(link), guestproto.AgentConfigDir)
}
