package sandbox

import (
	"errors"
	"fmt"
	goruntime "runtime"
	"slices"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The base templates: slim, docker and full (package officialtemplates).
//
// A create request can have a short name in the place of a template. For an
// agent with an official template, the short name selects the base image of
// that template. For the shell agent, it selects the template itself. With
// no short name, agents.<name>.template or templates.base_image decide, and
// the default is docker (officialtemplates.DefaultBase).
//
// The images slim and docker are newer than full. A registry mirror can have
// only full, which has all that the other ones have. So when the registry
// has no such image, the daemon uses full and tells it. A release build pins
// the images by digest, and then there is no such choice.

// baseImages returns the base images that the daemon makes official agent
// templates on: the one of the settings, and the base templates.
func baseImages(s config.Settings) []string {
	out := []string{s.BaseImage()}
	for _, b := range officialtemplates.Bases() {
		if !slices.Contains(out, b.Ref) {
			out = append(out, b.Ref)
		}
	}
	return out
}

// basePin returns the digest that this Sandpit version pins for the image
// ref, or "" when ref is not a base template or has no pin.
func basePin(ref string) string {
	b, ok := officialtemplates.BaseByRef(ref)
	if !ok {
		return ""
	}
	return b.Digest(goruntime.GOARCH)
}

// goneHint is the hint for a pinned base image that the registry does not
// have any more. A pull of the tag puts another image into the store, which
// Derive then uses.
func goneHint(ref string) string {
	return "Upgrade Sandpit, or get the newest image: sandpit template pull " + ref + ". Then try again."
}

// selectBase returns the base image for the default template of the agent.
// want is the short name of the request, or "" when the settings decide.
//
// Only the full base template has the programs of a display. So a sandbox
// with a display gets full when the request does not select a base template.
func selectBase(s config.Settings, agent, want string, disp display.Size) (string, *Error) {
	base := s.AgentBase(agent)
	if b, ok := officialtemplates.LookupBase(want); ok {
		base = b.Ref
	}
	if disp.IsZero() {
		return base, nil
	}
	b, ok := officialtemplates.BaseByRef(base)
	if !ok || b.Name == officialtemplates.BaseFull {
		return base, nil
	}
	if want != "" {
		return "", errInvalid("Leave the template out, or use --template "+officialtemplates.BaseFull+".",
			"the base template %s has no display", b.Name)
	}
	full, _ := officialtemplates.LookupBase(officialtemplates.BaseFull)
	return full.Ref, nil
}

// baseOf returns the short name of the base template that the template t
// starts from, or "" when t does not tell it.
func baseOf(t *templates.Template) string {
	b, ok := officialtemplates.LookupBase(t.Config.Labels[officialtemplates.LabelBase])
	if !ok {
		return ""
	}
	return b.Name
}

// checkReuseBase checks the base template of a request that finds a sandbox
// that exists. want is the short name of the request, or "". The template is
// fixed at create.
func checkReuseBase(sb *Sandbox, want string) *Error {
	if want == "" || officialtemplates.BaseCovers(sb.Template.Base, want) {
		return nil
	}
	hint := "The template is fixed at create. Remove the sandbox (sandpit rm " + sb.Name + ") and make it again, or give another name with --name."
	if want == officialtemplates.BaseDocker {
		hint = "To add Docker to this sandbox, start it with no --template and run: sandpit exec -u root " + sb.Name + " -- sandpit-add-docker. Or make a sandbox with another name (--name)."
	}
	return newError(CodeConflict, hint, "sandbox %s exists with the base template %s, which does not have all that %s has", sb.Name, sb.Template.Base, want)
}

// checkShortName returns an error when the name of a new template is the
// short name of a base template: a create with that name uses the base
// template, never the new one.
func checkShortName(name string) *Error {
	if b, ok := officialtemplates.LookupBase(name); ok {
		return errInvalid("Give another name, such as my-template:1.", "%q is the name of a base template of Sandpit", b.Name)
	}
	return nil
}

// fallback tells what to use when a pull of a template failed with err.
type fallback struct {
	// ref is the reference of the template, and base its base image when
	// it is an official one.
	ref, base string
	// stored is the template when the store has it.
	stored *templates.Template
	// warn is the text for the log and for the user.
	warn string
}

// baseFallback returns the template to use when the daemon cannot get the
// base image base of the template ref from the registry, because of err. tp
// is the official template of ref, or nil when ref is the base image itself.
// ok is false when the error stays.
//
// When the registry does not have the image, that is the same template on the
// full base image: the one of the store, or with refresh a new one. For
// another error, for example with no network, it is that template only when
// the store has it: an earlier sandbox used it then. With refresh, the caller
// asked for a new image, so such an error stays.
func (m *manager) baseFallback(tp *officialtemplates.Template, base string, refresh bool, err error) (_ fallback, ok bool) {
	b, ok := officialtemplates.BaseByRef(base)
	if !ok {
		return fallback{}, false
	}
	full, ok := b.Fallback()
	if !ok {
		return fallback{}, false
	}
	f := fallback{ref: full.Ref, base: full.Ref}
	if tp != nil {
		r, rerr := tp.Ref(full.Ref)
		if rerr != nil {
			return fallback{}, false
		}
		f.ref = r
	}
	if !refresh {
		if t, gerr := m.tpl.Get(f.ref); gerr == nil {
			f.stored = t
		}
	}
	if errors.Is(err, templates.ErrNoImage) {
		f.warn = fmt.Sprintf("the registry does not have the image %s, so Sandpit uses %s, which has all that the other one has but is larger", base, full.Ref)
		return f, true
	}
	var le *agentlayer.Error
	if f.stored == nil || errors.As(err, &le) || isDiskFullText(err) {
		return fallback{}, false
	}
	f.warn = fmt.Sprintf("the registry did not give the image %s, so Sandpit uses the template %s, which this computer has; the error: %s", base, f.ref, cleanText(err.Error(), maxErrText))
	return f, true
}
