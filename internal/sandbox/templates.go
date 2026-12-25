package sandbox

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/itbm-labs/sandpit/internal/templates"
)

func (m *manager) pullTemplate(ctx context.Context, ref string) (*Operation, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if strings.TrimSpace(ref) == "" {
		return nil, errInvalid("Give an image reference.", "no template reference")
	}
	norm, err := templates.NormaliseRef(ref)
	if err != nil {
		return nil, errInvalid("Use an image reference, oci-layout:/path[:tag] or docker-archive:/path.tar.",
			"bad template reference %q: %s", cleanText(ref, 256), cleanText(err.Error(), maxErrText))
	}
	return m.runOp(OpTemplatePull, norm, "", func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		t, err := m.pull(ctx, nil, norm, m.progress(opID, ""))
		if err != nil {
			return nil, nil, err
		}
		return nil, t, nil
	})
}

func (m *manager) templates() []TemplateInfo {
	if m.tpl == nil {
		return []TemplateInfo{}
	}
	list := m.tpl.List()
	m.mu.Lock()
	used := map[string]bool{}
	for _, e := range m.byID {
		if !e.gone && e.sb.Template.Digest != "" {
			used[e.sb.Template.Digest] = true
		}
	}
	m.mu.Unlock()
	out := make([]TemplateInfo, 0, len(list))
	for _, t := range list {
		out = append(out, TemplateInfo{
			Template: t,
			InUse:    used[t.Digest],
			Agent:    templateAgent(t),
		})
	}
	return out
}

func (m *manager) removeTemplate(key string) error {
	if m.tpl == nil {
		return newError(CodeUnavailable, "", "the template store is not available")
	}
	if key == "" {
		return errInvalid("Give a template ID, digest or reference.", "no template")
	}
	if t, err := m.tpl.Get(key); err == nil && len(t.Refs) <= 1 {
		// A build cache is no reason to keep a template.
		m.dropBuildersOf(m.ctx, t.Digest)
	}
	err := m.tpl.Remove(key, m.digestInUse)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, templates.ErrNotFound):
		return newError(CodeNotFound, "List the templates with: sandpit template ls", "no template %s", quoteKey(key))
	case errors.Is(err, templates.ErrInUse):
		hint := "Remove the sandboxes that use it first."
		if names := m.usersOf(key); len(names) > 0 {
			hint = "Remove the sandboxes that use it first: sandpit rm " + strings.Join(names, " ")
		}
		return newError(CodeConflict, hint, "the template %s is in use", cleanText(key, 256))
	}
	return asError(err, CodeInternal)
}

// pruneTemplatesNow is Manager.PruneTemplates.
func (m *manager) pruneTemplatesNow(ctx context.Context, req TemplatePrune) (*TemplatePruneResult, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if !req.DryRun {
		// As in pruneTemplatesAfter: a create, a recreate or an import can
		// use a template before its sandbox records the digest.
		if name := m.creating(); name != "" {
			return nil, newError(CodeConflict, "Wait until the sandbox is ready, then try again.", "the sandbox %s is being made", name)
		}
		if m.makesImage("") {
			return nil, newError(CodeConflict, "Wait until it ends, then try again.", "a recreate or an import runs")
		}
		if id := m.unknownTemplate(); id != "" {
			return nil, newError(CodeConflict, "Correct the state file and restart the daemon, or remove the sandbox: sandpit rm -f "+id,
				"the state file of sandbox %s is damaged, so the daemon does not know which template the sandbox uses", id)
		}
	}
	res, err := m.tpl.Prune(ctx, templates.PruneOptions{InUse: m.digestInUse, All: req.All, DryRun: req.DryRun})
	if res == nil {
		return nil, asError(err, CodeInternal)
	}
	out := &TemplatePruneResult{LeftoverBytes: res.LeftoverBytes, FreedBytes: res.FreedBytes}
	for _, t := range res.Templates {
		out.Templates = append(out.Templates, TemplateInfo{Template: t, Agent: t.Config.Labels[templates.LabelAgentName]})
	}
	if !req.DryRun {
		m.log.Info("removed templates that no sandbox uses", "templates", len(out.Templates), "bytes", out.FreedBytes)
	}
	if err != nil {
		return out, asError(err, CodeInternal)
	}
	return out, nil
}

// creating returns the name of a sandbox that is being made, or "".
func (m *manager) creating() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.byID {
		if !e.gone && e.sb.State == StateCreating {
			return e.sb.Name
		}
	}
	return ""
}

// unknownTemplate returns the ID of a sandbox that uses a template that the
// manager does not know, or "". The manager cannot read the state file of
// such a sandbox (unreadable.go).
func (m *manager) unknownTemplate() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.byID {
		if !e.gone && e.sb.Repair == RepairStateFile && e.sb.Template.Digest == "" {
			return e.sb.ID
		}
	}
	return ""
}

// usersOf returns the names of the sandboxes that use a template.
func (m *manager) usersOf(key string) []string {
	t, err := m.tpl.Get(key)
	if err != nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for _, e := range m.byID {
		if !e.gone && e.sb.Template.Digest == t.Digest {
			names = append(names, e.sb.Name)
		}
	}
	sort.Strings(names)
	return names
}
