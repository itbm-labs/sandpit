package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The agents of the user: the agent files of package agentdef.
//
// A create reads the file of the agent. A file with the name of a built-in
// agent wins over the built-in agent. The sandbox keeps a copy of the
// definition (Sandbox.Definition), and each later start uses the copy, so a
// change or a removal of the file changes only new sandboxes. A helper
// sandbox never uses an agent file.

// maxFileErrors is the number of errors of an agent file in one message.
const maxFileErrors = 3

// resolveAgent finds the agent of a create request: the agent file of the
// user, else the built-in agent. The definition is nil for a built-in agent.
// The adapter has no template labels.
func (m *manager) resolveAgent(name string) (agents.Agent, *agentdef.Definition, *Error) {
	e, err := m.agents.Get(name)
	switch {
	case errors.Is(err, agentdef.ErrNotFound):
		ag, xerr := lookupAgent(name)
		if xerr != nil && xerr.Code == CodeInvalid {
			xerr.Hint = m.agentsHint(name)
		}
		return ag, nil, xerr
	case err != nil:
		return agents.Agent{}, nil, agentFileError(name, err)
	}
	return e.Def.Adapter(nil), e.Def, nil
}

// agentsHint is the hint for the unknown agent name: the agents that the user
// probably means, the names of the agents, and how to add one.
func (m *manager) agentsHint(name string) string {
	names := availableAgents()
	if list, err := m.agents.List(); err == nil {
		for _, e := range list {
			if !slices.Contains(names, e.Name) {
				names = append(names, e.Name)
			}
		}
	}
	return unknownAgentHint(name, names) + " To add an agent of your own, run: sandpit agent add FILE"
}

// agentFileError returns the error of an agent file that is not valid.
func agentFileError(name string, err error) *Error {
	return newError(CodeInvalid, "Correct the file, or remove it with: sandpit agent rm "+name,
		"the agent file of %s is not valid: %s", name, agentFileText(err))
}

// agentFileText returns the first errors of an agent file, with their
// places.
func agentFileText(err error) string {
	text := err.Error()
	if list := agentdef.Errors(err); len(list) > 0 {
		var parts []string
		for _, e := range list[:min(len(list), maxFileErrors)] {
			parts = append(parts, e.Error())
		}
		if n := len(list) - maxFileErrors; n > 0 {
			parts = append(parts, fmt.Sprintf("and %d %s", n, plural(int64(n), "more error", "more errors")))
		}
		text = strings.Join(parts, "; ")
	}
	return cleanText(text, maxErrText)
}

// adapter returns the adapter of the agent of the sandbox: the one of the
// agent file that the sandbox was made with, else the built-in one. labels
// are the labels of its template, or nil. The model server of the sandbox
// changes the credential services and the rules of the adapter.
func (sb *Sandbox) adapter(labels map[string]string) (agents.Agent, bool) {
	if sb.Definition != nil {
		return sb.Model.apply(sb.Definition.Adapter(labels)), true
	}
	ag, ok := agents.Lookup(sb.Agent)
	if ok {
		ag = sb.Model.apply(ag.WithLabels(labels))
	}
	return ag, ok
}

// defaultTemplate returns the template of a new sandbox that has no
// template in its request, and the build that makes it, or nil. The agent
// file wins over the settings, because the settings have the template of
// the built-in agent. The reference is not normalised.
func defaultTemplate(ag agents.Agent, def *agentdef.Definition, s config.Settings) (string, *agentBuild, *Error) {
	if def != nil && def.Image != "" {
		return def.Image, nil, nil
	}
	ref := s.Agents[ag.Name]
	switch {
	case ref != "":
	case def == nil:
		ref = ag.TemplateFor(s.BaseImage())
	case def.Extends == "":
		ref = s.BaseImage()
	default:
		// An agent that extends a built-in agent uses its template, so it
		// also uses the template that the user gave the built-in agent.
		if ref = s.Agents[def.Extends]; ref == "" {
			ref = ag.TemplateFor(s.BaseImage())
		}
	}
	if def == nil || def.Build == nil {
		if ref == "" {
			return "", nil, errInvalid("Give a template with --template.", "the agent %s has no default template", ag.Name)
		}
		return ref, nil, nil
	}
	if def.Build.Base != "" {
		ref = def.Build.Base
	}
	base, err := templates.NormaliseRef(ref)
	if err != nil {
		return "", nil, errInvalid("Correct build.base in the agent file.", "bad base image %q of the agent %s: %s",
			cleanText(ref, 256), ag.Name, cleanText(err.Error(), maxErrText))
	}
	b := &agentBuild{agent: ag.Name, base: base, install: def.Build.Install, hosts: def.Build.Hosts}
	return def.Build.Ref(ag.Name, base), b, nil
}

// definitionKits returns the kits of an agent file, as a create request has
// them.
func definitionKits(def *agentdef.Definition) []kits.RefArgs {
	if def == nil {
		return nil
	}
	out := make([]kits.RefArgs, 0, len(def.Kits))
	for _, k := range def.Kits {
		out = append(out, kits.RefArgs{Ref: k.Ref, Args: k.Args})
	}
	return out
}

// seedFiles returns the files of the agent file of a sandbox for
// guestproto.Config.Seeds at a start. When they are not valid, for example
// because the paths of the workspace make them too large, the log has the
// error, and the sandbox starts with no such files.
func (m *manager) seedFiles(sb *Sandbox) []guestproto.SeedFile {
	if sb.Definition == nil || sb.Helper != nil || sb.Kit != nil {
		return nil
	}
	_, home, _, _ := m.agentIdentity(sb)
	files := sb.Definition.SeedFiles(sb.Workdir, home)
	if err := guestproto.ValidateSeeds(files); err != nil {
		m.log.Warn("the sandbox starts with no files of its agent file", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
		return nil
	}
	return files
}

// definitionWarning tells that the agent file changed after the create of a
// sandbox that exists, or returns "". def is the definition now.
func definitionWarning(sb *Sandbox, def *agentdef.Definition) string {
	if sb.Definition.Equal(def) {
		return ""
	}
	return "The agent file of " + sb.Agent + " changed after this sandbox was made, and the sandbox keeps the earlier values. " +
		"To use the new values, remove the sandbox (sandpit rm " + sb.Name + ") and start the agent again."
}

// agentChanged tells if the agent file of a sandbox is not the same as at
// its create. A file that is not valid now is a change.
func (m *manager) agentChanged(e *entry) bool {
	m.mu.Lock()
	name, def, helper := e.sb.Agent, e.sb.Definition, e.sb.Helper != nil
	m.mu.Unlock()
	if helper {
		return false
	}
	now, err := m.agents.Get(name)
	if errors.Is(err, agentdef.ErrNotFound) {
		return def != nil
	}
	return err != nil || !def.Equal(now.Def)
}

// AgentInfo tells about an agent that a create request can name.
type AgentInfo struct {
	Name string
	// Builtin tells that Sandpit has an agent with this name. With File, the
	// file changes the built-in agent.
	Builtin bool
	// File is the agent file of the user, or nil.
	File *agentdef.Entry
	// Err tells why the agent file is not valid. A create with the agent
	// fails with it, and the fields below are empty.
	Err *Error
	// Agent is the adapter, with no labels of a template.
	Agent agents.Agent
	// Template is the template of a new sandbox, or empty for an agent that
	// kits make.
	Template string
	// CustomTemplate tells that the settings or the agent file give the
	// template.
	CustomTemplate bool
	// TemplateReady tells that the template is on the host, and TemplateID
	// is then its ID.
	TemplateReady bool
	TemplateID    string
	// Official is the name of the official template that the CLI must build
	// before a create with the agent, or empty.
	Official string
}

// Agents returns the agents that a create request can name, sorted by name:
// the built-in agents and the agents of the user.
func (m *Manager) Agents() ([]AgentInfo, error) { return m.impl.listAgents() }

// Agent returns one agent.
func (m *Manager) Agent(name string) (AgentInfo, error) { return m.impl.agentInfo(name) }

// PutAgent checks the agent file text and keeps it. origin tells where it
// comes from, or is empty. Without replace, an agent file with the same name
// is a conflict. The sandboxes that exist do not change.
func (m *Manager) PutAgent(text, origin string, replace bool) (AgentInfo, error) {
	return m.impl.putAgent(text, origin, replace)
}

// RemoveAgent removes the agent file of an agent, and the templates that
// the daemon made from it and that no sandbox uses. The sandboxes that
// exist do not change.
func (m *Manager) RemoveAgent(name string) error { return m.impl.removeAgent(name) }

func (m *manager) listAgents() ([]AgentInfo, error) {
	files, err := m.agents.List()
	if err != nil {
		return nil, newError(CodeInternal, "", "cannot read the folder of the agent files: %s", cleanText(err.Error(), maxErrText))
	}
	names := availableAgents()
	builtin := slices.Clone(names)
	byName := map[string]*agentdef.Entry{}
	for i := range files {
		byName[files[i].Name] = &files[i]
		if !slices.Contains(names, files[i].Name) {
			names = append(names, files[i].Name)
		}
	}
	slices.Sort(names)
	s := m.settings()
	out := make([]AgentInfo, 0, len(names))
	for _, n := range names {
		out = append(out, m.describeAgent(n, slices.Contains(builtin, n), byName[n], s))
	}
	return out, nil
}

func (m *manager) agentInfo(name string) (AgentInfo, error) {
	builtin := slices.Contains(availableAgents(), name)
	e, err := m.agents.Get(name)
	switch {
	case errors.Is(err, agentdef.ErrNotFound) && !builtin:
		return AgentInfo{}, newError(CodeNotFound, m.agentsHint(name), "no agent %s", quoteKey(name))
	case errors.Is(err, agentdef.ErrNotFound):
		return m.describeAgent(name, builtin, nil, m.settings()), nil
	}
	return m.describeAgent(name, builtin, &e, m.settings()), nil
}

// describeAgent makes the AgentInfo of an agent. file is its agent file, or
// nil.
func (m *manager) describeAgent(name string, builtin bool, file *agentdef.Entry, s config.Settings) AgentInfo {
	info := AgentInfo{Name: name, Builtin: builtin, File: file}
	var def *agentdef.Definition
	if file != nil {
		if file.Err != nil {
			info.Err = agentFileError(name, file.Err)
			return info
		}
		def = file.Def
		info.Agent = def.Adapter(nil)
	} else {
		info.Agent, _ = agents.Lookup(name)
	}
	if def != nil && len(def.Kits) > 0 {
		info.CustomTemplate = true
		return info
	}
	ref, build, xerr := defaultTemplate(info.Agent, def, s)
	if xerr != nil {
		info.Err = xerr
		return info
	}
	if norm, err := templates.NormaliseRef(ref); err == nil {
		ref = norm
	}
	info.Template = ref
	info.CustomTemplate = ref != builtinTemplate(info.Agent, def, s)
	if m.tpl != nil {
		if t, err := m.tpl.Get(ref); err == nil {
			info.TemplateReady, info.TemplateID = true, t.ID
			return info
		}
	}
	need := ref
	if build != nil {
		need = build.base
	}
	if base := s.BaseImage(); officialtemplates.IsCurrent(need, base) && m.checkOfficial(need, base) != nil {
		info.Official, _, _ = officialtemplates.ParseRef(need)
	}
	return info
}

// builtinTemplate returns the template that Sandpit gives an agent when the
// settings and the agent file give none.
func builtinTemplate(ag agents.Agent, def *agentdef.Definition, s config.Settings) string {
	if def != nil {
		if def.Extends == "" {
			return ""
		}
		ag, _ = agents.Lookup(def.Extends)
	}
	ref := ag.TemplateFor(s.BaseImage())
	if norm, err := templates.NormaliseRef(ref); err == nil {
		ref = norm
	}
	return ref
}

func (m *manager) putAgent(text, origin string, replace bool) (AgentInfo, error) {
	e, err := m.agents.Put(text, origin, replace)
	var bad *agentdef.Error
	switch {
	case errors.Is(err, agentdef.ErrExists):
		return AgentInfo{}, newError(CodeConflict, "To replace the file, use: sandpit agent add --replace", "an agent file for this agent exists")
	case errors.As(err, &bad):
		return AgentInfo{}, errInvalid("Correct the file. The keys are in docs/agents.md.", "the agent file is not valid: %s", agentFileText(err))
	case err != nil:
		return AgentInfo{}, newError(CodeInternal, "", "cannot write the agent file: %s", cleanText(err.Error(), maxErrText))
	}
	m.log.Info("agent file added", "agent", e.Name, "origin", cleanText(origin, 256), "replace", replace)
	m.goBackground(func() { m.pruneAgentTemplates(e.Name) })
	return m.agentInfo(e.Name)
}

func (m *manager) removeAgent(name string) error {
	err := m.agents.Remove(name)
	switch {
	case errors.Is(err, agentdef.ErrNotFound):
		if slices.Contains(availableAgents(), name) {
			return newError(CodeNotFound, "See the agents with: sandpit agent ls", "%s is a built-in agent, and no agent file changes it", name)
		}
		return newError(CodeNotFound, "See the agents with: sandpit agent ls", "no agent %s", quoteKey(name))
	case err != nil:
		return newError(CodeInternal, "", "cannot remove the agent file of %s: %s", name, cleanText(err.Error(), maxErrText))
	}
	m.log.Info("agent file removed", "agent", name)
	m.goBackground(func() { m.pruneAgentTemplates(name) })
	return nil
}
