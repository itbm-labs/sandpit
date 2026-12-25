package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	"github.com/itbm-labs/sandpit/internal/templates/agentversions"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The versions of the agents.
//
// The setting agents.<name>.version selects the version of an agent in new
// sandboxes. "pinned" is the version of the Dockerfile, and needs no
// request. For "latest" and a version number, the daemon asks the vendor
// of the agent (package agentversions), and keeps the checksums of the
// version in a record.
//
// A sandbox keeps its template, so it also keeps the version of its agent.
// The name of a template has a hash of the version, so the templates of
// two versions can be in the store at the same time.

const (
	// latestMaxAge is the time that a create with the setting "latest" uses
	// the answer of the last check.
	latestMaxAge = 24 * time.Hour
	// latestTimeout limits the requests of a create with the setting
	// "latest", which can also use an older version.
	latestTimeout = 20 * time.Second
	// versionTimeout limits the requests for a version that a user asked
	// for, and for a check of all the agents.
	versionTimeout = time.Minute
)

// agentVersions finds the versions of the agents. agentversions.Versions
// implements it.
type agentVersions interface {
	Known(tp officialtemplates.Template) (version string, checked time.Time)
	Latest(ctx context.Context, tp officialtemplates.Template) (string, error)
	Recorded(tp officialtemplates.Template, version string) (officialtemplates.Template, bool)
	All(tp officialtemplates.Template) []officialtemplates.Template
	Template(ctx context.Context, tp officialtemplates.Template, version string) (officialtemplates.Template, error)
}

// agentVersion is a version of an agent that needs a request to the vendor.
type agentVersion struct {
	tp officialtemplates.Template
	// version is config.VersionLatest or a version number.
	version string
	// base is the base image of the template.
	base string
}

// AgentInfo is an agent and the version that a new sandbox gets.
type AgentInfo struct {
	Name        string
	Description string
	// Setting is the setting agents.<name>.version: config.VersionPinned,
	// config.VersionLatest or a version number. It is empty for an agent
	// with no version (shell), and when CustomTemplate is true.
	Setting string
	// CustomTemplate tells that the settings have a template for the agent.
	CustomTemplate bool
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
	// Template is the reference of the template of a new sandbox. It is
	// empty when Sandpit must ask the vendor first.
	Template string
	// TemplateID is the ID of the template in the template store, or empty
	// when the store does not have it.
	TemplateID string
	// Bases are the base templates (slim, docker, full) on which the store
	// has the template with this version. A sandbox can select another base
	// template than the settings, and the daemon uses full when the registry
	// does not have the other ones (baseFallback).
	Bases []string
}

// agentTemplate returns the reference of the default template of an agent on
// the base image base, with the version of the settings. When the daemon must
// ask the vendor first, the reference is empty, and the result is the
// version.
func (m *manager) agentTemplate(ag agents.Agent, s config.Settings, base string) (string, *agentVersion) {
	tp, ok := officialtemplates.ForAgent(ag.Name)
	v := s.AgentVersion(ag.Name)
	if !ok || v == config.VersionPinned {
		return ag.TemplateFor(base), nil
	}
	want := &agentVersion{tp: tp, version: v, base: base}
	if v == config.VersionLatest {
		known, checked := m.versions.Known(tp)
		if age := time.Since(checked); known == "" || age < 0 || age > latestMaxAge {
			return "", want
		}
		v = known
	}
	t, ok := m.versions.Recorded(tp, v)
	if !ok {
		return "", want
	}
	ref, err := t.Ref(base)
	if err != nil {
		return "", want
	}
	return ref, nil
}

// resolveVersion asks the vendor for the version w of the sandbox e, and
// returns the reference of its template. When the newest version is not
// available, the sandbox gets an older one, and the result has a warning:
// a vendor or a network that is down must not stop a new sandbox. A
// version number of the settings has no such choice. A forced remove of e
// stops the requests.
func (m *manager) resolveVersion(ctx context.Context, e *entry, w *agentVersion, progress func(string)) (ref, warning string, err error) {
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return "", "", newError(CodeUnavailable, "", "the version of %s was not looked up: %v", w.tp.Agent, errPullRemoved)
	}
	defer done()
	limit := versionTimeout
	if w.version == config.VersionLatest {
		limit = latestTimeout
	}
	t, err := m.findVersion(cctx, w.tp, w.version, limit, progress)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return "", "", err
		case errors.Is(context.Cause(cctx), errPullRemoved):
			return "", "", newError(CodeUnavailable, "", "the version of %s was not looked up: %v", w.tp.Agent, errPullRemoved)
		case w.version != config.VersionLatest:
			return "", "", err
		}
		t = m.fallbackVersion(w.tp, w.base)
		warning = fmt.Sprintf("Sandpit could not get the newest version of %s, so this sandbox has the version %s. The error: %s",
			w.tp.Agent, templateVersion(t), asError(err, CodeUnavailable).Message)
		progress(warning)
	}
	if ref, err = t.Ref(w.base); err != nil {
		return "", "", newError(CodeInternal, "", "cannot name the template of %s: %s", w.tp.Agent, cleanText(err.Error(), maxErrText))
	}
	return ref, warning, nil
}

// findVersion returns the template with a version of the agent, and asks
// the vendor when that is necessary. version is a value of the setting. An
// error is an *Error, or the error of ctx.
func (m *manager) findVersion(ctx context.Context, tp officialtemplates.Template, version string, limit time.Duration, progress func(string)) (officialtemplates.Template, error) {
	if version == config.VersionPinned {
		return tp.Pinned(), nil
	}
	none := officialtemplates.Template{}
	vctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	fail := func(v string, err error) (officialtemplates.Template, error) {
		if ctx.Err() != nil {
			return none, ctx.Err()
		}
		return none, versionError(tp, v, limit, err)
	}
	if version == config.VersionLatest {
		progress("looking for the newest version of " + tp.Agent)
		v, err := m.versions.Latest(vctx, tp)
		if err != nil {
			return fail("", err)
		}
		version = v
	}
	if _, ok := m.versions.Recorded(tp, version); !ok {
		progress(fmt.Sprintf("getting the checksums of %s %s", tp.Agent, version))
	}
	t, err := m.versions.Template(vctx, tp, version)
	if err != nil {
		return fail(version, err)
	}
	return t, nil
}

// fallbackVersion returns the highest version of the agent that needs no
// request to the vendor. A version whose template is in the store comes
// first, because the vendor can be down.
func (m *manager) fallbackVersion(tp officialtemplates.Template, base string) officialtemplates.Template {
	var best officialtemplates.Template
	bestVersion, bestStored := "", false
	for _, t := range m.versions.All(tp) {
		v := templateVersion(t)
		stored := m.hasAgentTemplate(t, base)
		if bestVersion == "" || stored && !bestStored ||
			stored == bestStored && officialtemplates.CompareVersions(v, bestVersion) > 0 {
			best, bestVersion, bestStored = t, v, stored
		}
	}
	return best
}

// hasAgentTemplate tells if the store has the official agent template t on
// the base image base, or on the image that a create uses when the registry
// does not have base (baseFallback).
func (m *manager) hasAgentTemplate(t officialtemplates.Template, base string) bool {
	images := []string{base}
	if b, ok := officialtemplates.BaseByRef(base); ok {
		if full, ok := b.Fallback(); ok {
			images = append(images, full.Ref)
		}
	}
	return slices.ContainsFunc(images, func(image string) bool {
		ref, err := t.Ref(image)
		return err == nil && m.hasTemplate(ref)
	})
}

// templateVersion returns the version of the agent of an official
// template.
func templateVersion(tp officialtemplates.Template) string {
	r, err := tp.Release()
	if err != nil {
		return ""
	}
	return r.Version
}

func isPinned(tp officialtemplates.Template) bool {
	return templateVersion(tp) == templateVersion(tp.Pinned())
}

// pinnedCommand returns the command that selects the pinned version.
func pinnedCommand(tp officialtemplates.Template) string {
	return "sandpit agent update " + tp.Agent + " --version " + config.VersionPinned
}

// versionError maps an error of the package agentversions. version is
// empty for the newest version.
func versionError(tp officialtemplates.Template, version string, limit time.Duration, err error) *Error {
	what := "the newest version of " + tp.Agent
	if version != "" {
		what = "the version " + version + " of " + tp.Agent
	}
	msg := fmt.Sprintf("cannot get %s: %s", what, cleanText(err.Error(), maxErrText))
	var ve *agentversions.Error
	var le *agentlayer.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return newError(CodeUnavailable, "Check the network, then try again. Or use the version that Sandpit was tested with: "+pinnedCommand(tp),
			"cannot get %s: there was no answer in %s", what, limit)
	case errors.As(err, &ve):
		code, hint := CodeUnavailable, ""
		switch ve.Reason {
		case agentversions.ReasonNotFound:
			code, hint = CodeNotFound, "Check the version number. For the newest version, run: sandpit agent update "+tp.Agent
		case agentversions.ReasonUnsupported:
			hint = "Upgrade Sandpit, or use the version that Sandpit was tested with: " + pinnedCommand(tp)
		case agentversions.ReasonChanged:
			hint = "Do not use this version. Use the version that Sandpit was tested with: " + pinnedCommand(tp)
		default:
			hint = "A proxy or a filter in the network can change an answer. Try again later, or in another network."
		}
		return newError(code, hint, "%s", cleanText(ve.Error(), maxErrText))
	case errors.As(err, &le):
		hint := downloadHint(le, "try again")
		if le.Reason == agentlayer.ReasonStatus && (le.Status == http.StatusForbidden || le.Status == http.StatusTooManyRequests) {
			hint = le.Host + " refused the request. It can limit the number of requests of one computer. Try again in one hour."
		}
		return newError(CodeUnavailable, hint, "%s", msg)
	}
	return newError(CodeInternal, "", "%s", msg)
}

func (m *manager) agentList(ctx context.Context, check bool) []AgentInfo {
	failed := map[string]*Error{}
	if check {
		failed = m.checkVersions(ctx)
	}
	s := m.settings()
	out := []AgentInfo{}
	for _, name := range availableAgents() {
		ag, _ := agents.Lookup(name)
		a := AgentInfo{Name: name, Description: ag.Description, CheckError: failed[name]}
		tp, versioned := officialtemplates.ForAgent(name)
		if versioned {
			a.PinnedVersion = templateVersion(tp)
			a.LatestVersion, a.CheckedAt = m.versions.Known(tp)
		}
		if a.Template = s.AgentTemplate(name); a.Template != "" {
			a.CustomTemplate = true
			if r, err := templates.NormaliseRef(a.Template); err == nil {
				a.Template = r
			}
		} else {
			a.Template, _ = m.agentTemplate(ag, s, s.AgentBase(name))
			if versioned {
				switch a.Setting = s.AgentVersion(name); a.Setting {
				case config.VersionPinned:
					a.Version = a.PinnedVersion
				case config.VersionLatest:
					a.Version = a.LatestVersion
				default:
					a.Version = a.Setting
				}
			}
		}
		if m.tpl != nil && a.Template != "" {
			if t, err := m.tpl.Get(a.Template); err == nil {
				a.TemplateID = t.ID
				if a.Version == "" {
					a.Version = templates.AgentVersion(t.Config.Labels)
				}
			}
			if !a.CustomTemplate {
				a.Bases = m.storedBases(a.Template)
			}
		}
		out = append(out, a)
	}
	return out
}

// storedBases returns the names of the base templates on which the store has
// the template ref: an official agent template, or a base template itself.
func (m *manager) storedBases(ref string) []string {
	tp, _, agent := m.officialTemplate(ref)
	var out []string
	for _, b := range officialtemplates.Bases() {
		r := b.Ref
		if agent {
			var err error
			if r, err = tp.Ref(b.Ref); err != nil {
				continue
			}
		} else if _, ok := officialtemplates.BaseByRef(ref); !ok {
			break
		}
		if m.hasTemplate(r) {
			out = append(out, b.Name)
		}
	}
	return out
}

// checkVersions asks the vendor of each agent for the newest version, all
// at the same time. The result has the agents with an error.
func (m *manager) checkVersions(ctx context.Context) map[string]*Error {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	var mu sync.Mutex
	failed := map[string]*Error{}
	var wg sync.WaitGroup
	for _, tp := range officialtemplates.All() {
		wg.Go(func() {
			if _, err := m.versions.Latest(ctx, tp); err != nil {
				mu.Lock()
				defer mu.Unlock()
				failed[tp.Agent] = versionError(tp, "", versionTimeout, err)
			}
		})
	}
	wg.Wait()
	return failed
}

func (m *manager) updateAgent(name, version string) (*Operation, error) {
	ag, xerr := lookupAgent(name)
	if xerr != nil {
		return nil, xerr
	}
	tp, ok := officialtemplates.ForAgent(ag.Name)
	if !ok {
		return nil, errInvalid("Its template is the base image. To get a new base image, run: sandpit template pull "+cleanText(m.settings().AgentBase(ag.Name), 256),
			"the agent %s has no version", ag.Name)
	}
	if version != "" {
		v, err := config.ParseAgentVersion(ag.Name, version)
		if err != nil {
			return nil, errInvalid("Give pinned, latest or a version number.", "%s", cleanText(err.Error(), maxErrText))
		}
		version = v
	}
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if xerr := m.checkNoAgentTemplate(ag.Name); xerr != nil {
		return nil, xerr
	}
	return m.runOp(OpAgentUpdate, ag.Name, "", func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		t, err := m.runAgentUpdate(ctx, tp, version, opID)
		return nil, t, err
	})
}

// checkNoAgentTemplate returns an error when the settings have a template
// for the agent: the version of the agent is then the one of the template.
func (m *manager) checkNoAgentTemplate(name string) *Error {
	ref := m.settings().AgentTemplate(name)
	if ref == "" {
		return nil
	}
	return errAgentTemplate(name, ref)
}

func errAgentTemplate(name, ref string) *Error {
	return newError(CodeConflict, "To use the template of Sandpit, remove the key agents."+name+" from the settings file. To update your own template, build or pull it again.",
		"the settings have the template %s for the agent %s, so Sandpit cannot change its version", cleanText(ref, 256), name)
}

// runAgentUpdate is the operation of updateAgent. The setting changes only
// when the template is ready, so that a failed update leaves the agent as
// it was.
func (m *manager) runAgentUpdate(ctx context.Context, tp officialtemplates.Template, version, opID string) (*templates.Template, error) {
	progress := m.progress(opID, "")
	s := m.settings()
	setting := version
	want := version
	if want == "" {
		want = config.VersionLatest
	}
	t, err := m.findVersion(ctx, tp, want, versionTimeout, progress)
	if err != nil {
		return nil, err
	}
	if version == "" {
		if t, setting, err = m.newerVersion(ctx, tp, t, s.AgentVersion(tp.Agent), progress); err != nil {
			return nil, err
		}
	}
	ref, err := t.Ref(s.AgentBase(tp.Agent))
	if err != nil {
		return nil, newError(CodeInternal, "", "cannot name the template of %s: %s", tp.Agent, cleanText(err.Error(), maxErrText))
	}
	progress(fetchText(ref))
	got, err := m.pull(ctx, nil, ref, false, progress)
	if err != nil {
		return nil, err
	}
	m.warnOp(opID, got.warning)
	made := got.tpl
	if m.settings().AgentVersion(tp.Agent) == setting && m.settings().AgentTemplate(tp.Agent) == "" {
		return made, nil
	}
	if m.setAgentVersion == nil {
		return nil, newError(CodeUnavailable, "", "the settings of this daemon cannot change")
	}
	if err := m.setAgentVersion(tp.Agent, setting); err != nil {
		if errors.Is(err, config.ErrAgentTemplate) {
			// The settings changed during the update.
			return nil, errAgentTemplate(tp.Agent, m.settings().AgentTemplate(tp.Agent))
		}
		return nil, newError(CodeInternal, "Correct the settings file, or set agents."+tp.Agent+".version to "+setting+" in it.",
			"the template with %s %s is ready, but Sandpit cannot write the settings: %s", tp.Agent, templateVersion(t), cleanText(err.Error(), maxErrText))
	}
	return made, nil
}

// newerVersion selects the version of an update to the newest version. now
// is the setting of the agent, and newest the template with the newest
// version. It returns the template and the new setting. An agent with a
// higher version keeps it: the vendor can offer an old version again, and
// the pinned version can be a pre-release.
func (m *manager) newerVersion(ctx context.Context, tp, newest officialtemplates.Template, now string, progress func(string)) (officialtemplates.Template, string, error) {
	if now == config.VersionLatest {
		return newest, now, nil
	}
	current := now
	if now == config.VersionPinned {
		current = templateVersion(tp.Pinned())
	}
	v := templateVersion(newest)
	if officialtemplates.CompareVersions(v, current) > 0 {
		if isPinned(newest) {
			return newest, config.VersionPinned, nil
		}
		return newest, v, nil
	}
	t, err := m.findVersion(ctx, tp, now, versionTimeout, progress)
	return t, now, err
}
