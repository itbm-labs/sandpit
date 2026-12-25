package sandbox

import (
	"maps"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/signing"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The base image of a create (CreateRequest.BaseImage).
//
// A user can bring an image with the tools of a project, for example the
// image of a dev container. The daemon then makes the official template of
// the agent on that image, in the same way as on the base image of the
// settings (official.go). The guest agent makes the agent user in each image.

// maxExtraBases is the number of base images of create requests that the
// manager keeps for officialTemplate.
const maxExtraBases = 64

// withBaseImage returns the settings s for a create with the base image
// image: the default template of the agent is then the official template on
// that image. template is the template of the request. An empty image gives
// s as it is.
func (m *manager) withBaseImage(s config.Settings, agent, image, template string) (config.Settings, *Error) {
	if strings.TrimSpace(image) == "" {
		return s, nil
	}
	if template != "" {
		return s, errInvalid("Give the template or the base image, not both.", "a create cannot have a template and a base image")
	}
	base, err := officialtemplates.NormaliseBase(image)
	if err != nil {
		return s, errInvalid("Give a registry reference, for example mcr.microsoft.com/devcontainers/base:debian.",
			"bad base image %q: %s", cleanText(image, 256), cleanText(err.Error(), maxErrText))
	}
	if b, ok := officialtemplates.LookupBase(base); ok {
		base = b.Ref
	}
	if xerr := m.checkSignedBase(base); xerr != nil {
		return s, xerr
	}
	s.Agents = maps.Clone(s.Agents)
	if a, ok := s.Agents[agent]; ok {
		a.Template = ""
		s.Agents[agent] = a
	}
	s.Templates.BaseImage = base
	m.noteBase(base)
	return s, nil
}

// checkSignedBase checks the base image base against the signature rules.
// The template that the daemon makes on it has an official name, and these
// names are not in the rules. So the rules count for the base image: an
// image that needs a signature must be in the store, where a pull checked
// it.
func (m *manager) checkSignedBase(base string) *Error {
	needs := m.signatureNeeds(base)
	if len(needs) == 0 {
		return nil
	}
	if m.tpl != nil {
		if t, err := m.tpl.Get(base); err == nil && signing.Met(needs, t.SignedBy) {
			return nil
		}
	}
	xerr := errUnsigned(base)
	xerr.Hint = "Pull the image first, so that Sandpit looks for a signature: sandpit template pull " + cleanText(base, 256)
	return xerr
}

// noteBase keeps the base image base, so that officialTemplate finds the
// templates on it.
func (m *manager) noteBase(base string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.extraBases = slices.DeleteFunc(slices.Clone(m.extraBases), func(b string) bool { return b == base })
	m.extraBases = append(m.extraBases, base)
	if n := len(m.extraBases) - maxExtraBases; n > 0 {
		m.extraBases = m.extraBases[n:]
	}
}

// officialBases returns the base images that the daemon makes official agent
// templates on: the ones of baseImages, and the ones of create requests.
func (m *manager) officialBases() []string {
	out := baseImages(m.settings())
	m.mu.Lock()
	defer m.mu.Unlock()
	return append(out, m.extraBases...)
}
