package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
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

// templateChoice is the template of a new sandbox that has no template
// reference in its request.
type templateChoice struct {
	// ref is the reference of the template. It is not normalised. It is
	// empty when version is not nil.
	ref string
	// version is not nil when the daemon must ask the vendor of the agent
	// first (resolveVersion).
	version *agentVersion
	// build makes the template ref of an agent file with install lines, or
	// is nil.
	build *agentBuild
}

// defaultTemplate returns the template of a new sandbox that has no
// template reference in its request. want is the short name of the base
// template of the request, or "". The agent file wins over the settings,
// because the settings have the template of the built-in agent.
func (m *manager) defaultTemplate(ag agents.Agent, def *agentdef.Definition, s config.Settings, want string, disp display.Size) (templateChoice, *Error) {
	none := templateChoice{}
	if def != nil && want != "" && (def.Image != "" || def.Build != nil && def.Build.Base != "") {
		return none, errInvalid("Leave the template out, or change the agent file.",
			"the image of the agent %s comes from its agent file, so it cannot start from the base template %s", ag.Name, want)
	}
	if def != nil && def.Image != "" {
		return templateChoice{ref: def.Image}, nil
	}
	var c templateChoice
	if def != nil && def.Build != nil && def.Build.Base != "" {
		c.ref = def.Build.Base
	} else {
		owner := templateOwner(ag.Name, def, s)
		if want == "" {
			c.ref = s.AgentTemplate(owner)
		}
		if c.ref == "" {
			base, xerr := selectBase(s, owner, want, disp)
			if xerr != nil {
				return none, xerr
			}
			if def == nil {
				c.ref, c.version = m.agentTemplate(ag, s, base)
			} else if builtin, ok := agents.Lookup(def.Extends); ok {
				c.ref, c.version = m.agentTemplate(builtin, s, base)
			} else {
				c.ref = base
			}
		}
	}
	if def == nil || def.Build == nil {
		if c.ref == "" && c.version == nil {
			return none, errInvalid("Give a template with --template.", "the agent %s has no default template", ag.Name)
		}
		return c, nil
	}
	c.build = &agentBuild{agent: ag.Name, build: def.Build}
	if c.version == nil {
		ref, err := c.build.setBase(c.ref)
		if err != nil {
			return none, asError(err, CodeInvalid)
		}
		c.ref = ref
	}
	return c, nil
}

// templateOwner returns the name of the agent whose settings select the
// template of the agent name with the agent file def, or nil. An agent that
// extends a built-in agent uses its template, so it also uses the settings
// of the built-in agent when it has none of its own.
func templateOwner(name string, def *agentdef.Definition, s config.Settings) string {
	if def == nil || def.Extends == "" || strings.TrimSpace(s.Agents[name].Template) != "" {
		return name
	}
	return def.Extends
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
	if sb.Definition == nil || sb.Helper != nil || hasWorkloadKit(sb) {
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

	// Setting is the setting agents.<name>.version: config.VersionPinned,
	// config.VersionLatest or a version number. It is empty for an agent
	// with no version, and when CustomTemplate is true.
	Setting string
	// Version is the version of the agent in a new sandbox. It is empty
	// when Sandpit does not know it: for the newest version before the
	// first check, and for a template that does not tell its version.
	Version string
	// PinnedVersion is the version that the Sandpit project tested.
	PinnedVersion string
	// LatestVersion is the newest version of the vendor at the time
	// CheckedAt. It is empty before the first check.
	LatestVersion string
	CheckedAt     time.Time
	// CheckError is the error of the check of this call, or nil.
	CheckError *Error
	// Bases are the base templates (slim, docker, full) on which the store
	// has the template with this version. A sandbox can select another base
	// template than the settings, and the daemon uses full when the registry
	// does not have the other ones (baseFallback).
	Bases []string
}

// Agents returns the agents that a create request can name, sorted by name:
// the built-in agents and the agents of the user, with the version that a
// new sandbox gets. With check, the daemon first asks the vendors of the
// agents for the newest version; a failed check is in AgentInfo.CheckError.
func (m *Manager) Agents(ctx context.Context, check bool) ([]AgentInfo, error) {
	return m.impl.listAgents(ctx, check)
}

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

func (m *manager) listAgents(ctx context.Context, check bool) ([]AgentInfo, error) {
	failed := map[string]*Error{}
	if check {
		failed = m.checkVersions(ctx)
	}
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
		info := m.describeAgent(n, slices.Contains(builtin, n), byName[n], s)
		info.CheckError = failed[n]
		out = append(out, info)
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
	owner := templateOwner(name, def, s)
	info.CustomTemplate = s.AgentTemplate(owner) != "" || def != nil && (def.Image != "" || def.Build != nil || def.Extends == "")
	c, xerr := m.defaultTemplate(info.Agent, def, s, "", display.Size{})
	if xerr != nil {
		info.Err = xerr
		return info
	}
	info.Template = c.ref
	if norm, err := templates.NormaliseRef(c.ref); err == nil {
		info.Template = norm
	}
	m.describeVersion(&info, def, s)
	if m.tpl != nil && info.Template != "" {
		if t, err := m.tpl.Get(info.Template); err == nil {
			info.TemplateReady, info.TemplateID = true, t.ID
			if info.Version == "" {
				info.Version = templates.AgentVersion(t.Config.Labels)
			}
		}
		if !info.CustomTemplate {
			info.Bases = m.storedBases(info.Template)
		}
	}
	return info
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
