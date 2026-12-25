package officialtemplates

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
)

// The project publishes three base templates, which templates/base/Dockerfile
// makes. Each one has the layers of the one before it:
//
//	slim    base:1-slim    Git, GitHub CLI, Python, Node.js: what each agent needs
//	docker  base:1-docker  slim and Docker Engine
//	full    base:1         docker, more languages, databases, a browser and a display
//
// The names slim, docker and full are short names: a user can write them in
// the place of a template reference (sandpit run claude --template docker)
// and of templates.base_image. For an agent with an official template, the
// short name selects the base image of that template.
//
// The default is docker: each sandbox can run a Docker Engine of its own, with
// no option. A user with a slow connection or a small disk can select slim.

// The short names of the base templates.
const (
	BaseSlim   = "slim"
	BaseDocker = "docker"
	BaseFull   = "full"

	// DefaultBase is the base template of a sandbox when the user and the
	// settings do not select one. The agent Dockerfiles and docker-bake.hcl
	// name it too.
	DefaultBase = BaseDocker
)

// LabelBase is the image label with the short name of the base template that
// an image starts from. The images of earlier builds do not have it.
const LabelBase = "io.sandpit.template.base"

// defaultBaseImage is the reference of the full base template. The other
// ones have the same reference with "-slim" or "-docker" at the end of the
// tag. Packagers set it with -ldflags -X (see the package documentation).
// When it has a digest, it names one image, and all the short names mean
// that image.
var defaultBaseImage = "ghcr.io/itbm-labs/sandpit/base:1"

// defaultBaseDigests pins the base templates: a comma-separated list of
// NAME/ARCH=DIGEST, for example "slim/amd64=sha256:...". A digest is the one
// of the image for one platform, not of the index. The release build sets it
// with -ldflags -X (make base-digests prints the value). It has all the
// images or it is empty: then the first use of a base template gets the image
// that its tag names.
var defaultBaseDigests = ""

// BaseTemplate is a base template of the project.
type BaseTemplate struct {
	// Name is the short name.
	Name string
	// Ref is the normalised reference, for example
	// "ghcr.io/itbm-labs/sandpit/base:1-slim".
	Ref string

	// digests has the pinned digest for each architecture, or is empty.
	digests map[string]string
}

// baseNames are the short names. Each base template has all that the ones
// before it have.
var baseNames = []string{BaseSlim, BaseDocker, BaseFull}

// baseArchs are the architectures of the base templates.
var baseArchs = []string{"amd64", "arm64"}

var baseDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// bases are the base templates, in the order of baseNames.
var bases = mustBases()

func mustBases() []BaseTemplate {
	b, err := makeBases(defaultBaseImage, defaultBaseDigests)
	if err != nil {
		panic("officialtemplates: " + err.Error())
	}
	return b
}

// ReplaceBases replaces the base templates by the ones of a build with other
// values of defaultBaseImage and defaultBaseDigests, until restore runs. It
// is only for tests: it is not safe when another goroutine uses this package.
func ReplaceBases(image, digests string) (restore func(), err error) {
	b, err := makeBases(image, digests)
	if err != nil {
		return nil, err
	}
	old := bases
	bases = b
	return func() { bases = old }, nil
}

// makeBases returns the base templates for the values of defaultBaseImage
// and defaultBaseDigests.
func makeBases(image, digests string) ([]BaseTemplate, error) {
	full, err := normaliseBaseRef(image)
	if err != nil {
		return nil, fmt.Errorf("the default base image %q is not valid: %w", image, err)
	}
	one := strings.Contains(full, "@")
	out := make([]BaseTemplate, len(baseNames))
	for i, n := range baseNames {
		out[i] = BaseTemplate{Name: n, Ref: full}
		if n != BaseFull && !one {
			out[i].Ref += "-" + n
			if _, err := normaliseBaseRef(out[i].Ref); err != nil {
				return nil, fmt.Errorf("the default base image %q is not valid: %w", image, err)
			}
		}
	}
	if digests == "" {
		return out, nil
	}
	if one {
		return nil, fmt.Errorf("the default base image %q has a digest, so it cannot have the pinned digests %q", image, digests)
	}
	n := 0
	for _, e := range strings.Split(digests, ",") {
		key, d, _ := strings.Cut(e, "=")
		name, arch, _ := strings.Cut(key, "/")
		i := slices.Index(baseNames, name)
		if i < 0 || !slices.Contains(baseArchs, arch) || !baseDigestRe.MatchString(d) || out[i].digests[arch] != "" {
			return nil, fmt.Errorf("the pinned digests of the base images are not valid: %q", e)
		}
		if out[i].digests == nil {
			out[i].digests = map[string]string{}
		}
		out[i].digests[arch] = d
		n++
	}
	if n != len(baseNames)*len(baseArchs) {
		return nil, fmt.Errorf("the pinned digests of the base images are not complete: %q", digests)
	}
	return out, nil
}

// Bases returns the base templates: slim, docker and full. Each one has all
// that the ones before it have.
func Bases() []BaseTemplate { return slices.Clone(bases) }

// BaseNames returns the short names of the base templates, for help and
// error texts.
func BaseNames() []string { return slices.Clone(baseNames) }

// LookupBase returns the base template with the short name name.
func LookupBase(name string) (BaseTemplate, bool) {
	i := slices.Index(baseNames, strings.TrimSpace(name))
	if i < 0 {
		return BaseTemplate{}, false
	}
	return bases[i], true
}

// BaseByRef returns the base template with the reference ref.
func BaseByRef(ref string) (BaseTemplate, bool) {
	n, err := imageref.Normalise(strings.TrimSpace(ref))
	if err != nil {
		return BaseTemplate{}, false
	}
	// With one image for all the short names, this is the full one.
	for _, b := range slices.Backward(bases) {
		if b.Ref == n {
			return b, true
		}
	}
	return BaseTemplate{}, false
}

// Digest returns the pinned digest of the image for the architecture arch,
// or "" when the build has no pins.
func (b BaseTemplate) Digest(arch string) string { return b.digests[arch] }

// Fallback returns the base template to use when the registry does not have
// the tag of b: the full one, which has all that b has. A registry mirror
// can have only the tag of the full base template. ok is false for the full
// base template, and for a pinned one: a registry must not be able to change
// a pinned image.
func (b BaseTemplate) Fallback() (_ BaseTemplate, ok bool) {
	full := bases[len(bases)-1]
	if b.Ref == full.Ref || len(b.digests) > 0 {
		return BaseTemplate{}, false
	}
	return full, true
}

// BaseCovers tells if a template that starts from the base template have has
// all that the base template want has. Both are short names. It is also true
// when one of them is not a short name, for example for an image of an
// earlier build with no LabelBase: nothing is known then.
func BaseCovers(have, want string) bool {
	h, w := slices.Index(baseNames, have), slices.Index(baseNames, want)
	return h < 0 || w < 0 || h >= w
}

// DefaultBaseImage returns the reference of DefaultBase,
// "ghcr.io/itbm-labs/sandpit/base:1-docker" unless the build changed it.
func DefaultBaseImage() string { return baseRef(DefaultBase) }

// baseRef returns the reference of the base template with the short name name,
// which must exist.
func baseRef(name string) string { return bases[slices.Index(baseNames, name)].Ref }

// BaseImage returns the reference of the base image for setting, the value of
// templates.base_image: a short name, a reference, or empty for
// DefaultBaseImage.
func BaseImage(setting string) string {
	s := strings.TrimSpace(setting)
	if s == "" {
		return DefaultBaseImage()
	}
	if b, ok := LookupBase(s); ok {
		return b.Ref
	}
	return s
}

// BuilderImage returns the reference of the template of the builder sandbox
// for setting, the value of templates.base_image: the base image, as for each
// other sandbox. Only for the slim base template it is the docker one, because
// the builder sandbox needs Docker. An image of the user must have Docker
// itself.
func BuilderImage(setting string) string {
	base := BaseImage(setting)
	if b, ok := BaseByRef(base); ok && b.Name == BaseSlim {
		return baseRef(BaseDocker)
	}
	return base
}

// NormaliseBase checks a base image, a short name or a reference, and returns
// the normalised reference, for example "docker.io/library/debian:13" for
// "debian:13". The reference must name a registry image: the builder sandbox
// and the bake file use it. An official agent template name is not a valid
// base.
func NormaliseBase(base string) (string, error) {
	if b, ok := LookupBase(base); ok {
		return b.Ref, nil
	}
	return normaliseBaseRef(base)
}
