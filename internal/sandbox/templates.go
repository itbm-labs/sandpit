package sandbox

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/itbm-labs/sandpit/internal/templates"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

func (m *manager) pullTemplate(ctx context.Context, ref string) (*Operation, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if strings.TrimSpace(ref) == "" {
		return nil, errInvalid("Give an image reference.", "no template reference")
	}
	if b, ok := officialtemplates.LookupBase(ref); ok {
		ref = b.Ref
	}
	norm, err := templates.NormaliseRef(ref)
	if err != nil {
		return nil, errInvalid("Use an image reference, oci-layout:/path[:tag] or docker-archive:/path.tar.",
			"bad template reference %q: %s", cleanText(ref, 256), cleanText(err.Error(), maxErrText))
	}
	return m.runOp(OpTemplatePull, norm, "", func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		got, err := m.pull(ctx, nil, norm, true, m.progress(opID, ""))
		if err != nil {
			return nil, nil, err
		}
		return nil, got.tpl, nil
	})
}

func (m *manager) templates() []TemplateInfo {
	if m.tpl == nil {
		return []TemplateInfo{}
	}
	list, space := m.tpl.List(), m.tpl.Space()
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
			Agent:    t.Config.Labels[templates.LabelAgentName],
			Space:    space[t.Digest],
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
	if b, ok := officialtemplates.LookupBase(key); ok {
		key = b.Ref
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
