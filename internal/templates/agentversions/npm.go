package agentversions

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

const (
	npmRegistry = "https://registry.npmjs.org"
	npmHost     = "registry.npmjs.org:443"
	// maxManifest limits the metadata of one version of an npm package. The
	// ones of the agents have less than 10 KiB.
	maxManifest = 1 << 20
)

// npm finds the versions of an agent in the npm registry.
type npm struct{}

func (npm) latest(ctx context.Context, s *Source, tp officialtemplates.Template) (string, error) {
	pins, err := tp.Pins()
	if err != nil {
		return "", err
	}
	p, err := mainPackage(tp, pins)
	if err != nil {
		return "", err
	}
	m, err := s.manifest(ctx, p.Package, "latest")
	if err != nil {
		return "", err
	}
	return m.Version, nil
}

func (npm) release(ctx context.Context, s *Source, tp officialtemplates.Template, version string) (map[string]string, error) {
	arg, err := tp.VersionArg()
	if err != nil {
		return nil, err
	}
	args := map[string]string{arg: version}
	pins, err := tp.PinsWith(args)
	if err != nil {
		return nil, err
	}
	p, err := mainPackage(tp, pins)
	if err != nil {
		return nil, err
	}
	m, err := s.manifest(ctx, p.Package, p.Version)
	if err != nil {
		return nil, notFound(err, http.StatusNotFound)
	}
	for k, v := range dependencyVersions(pins, m) {
		args[k] = v
	}
	if pins, err = tp.PinsWith(args); err != nil {
		return nil, err
	}
	sums, err := s.Integrity(ctx, pins)
	if err != nil {
		return nil, err
	}
	maps.Copy(args, sums)
	return args, nil
}

// mainPackage returns the pin of the package of the agent.
func mainPackage(tp officialtemplates.Template, pins []officialtemplates.Pin) (officialtemplates.Pin, error) {
	i := slices.IndexFunc(pins, func(p officialtemplates.Pin) bool { return p.Package != "" && p.Parent == "" })
	if i < 0 {
		return officialtemplates.Pin{}, fmt.Errorf("the %s template has no npm package", tp.Name)
	}
	return pins[i], nil
}

// dependencyVersions selects the version of each dependency with its own
// versions, for the package of the agent with the manifest m. The result
// has the build arguments. It keeps the version of the template when the
// package accepts it, because the project tested this one. Otherwise it
// takes the lowest version that the package accepts, so that the result is
// always the same. When it cannot select a version, checkDependencies
// gives the error.
func dependencyVersions(pins []officialtemplates.Pin, m *manifest) map[string]string {
	out := map[string]string{}
	for _, p := range pins {
		if p.VersionArg == "" || out[p.VersionArg] != "" {
			continue
		}
		out[p.VersionArg] = p.Version
		need, _ := m.need(p.Dependency)
		_, need = splitAlias(need)
		if ok, err := officialtemplates.Satisfies(p.Version, need); ok || err != nil {
			continue
		}
		if v, err := officialtemplates.LowestVersion(need); err == nil {
			out[p.VersionArg] = v
		}
	}
	return out
}

// Integrity returns the integrity value of the npm registry for each pin
// with a package. The keys are the build arguments. It also checks that the
// packages need the versions of the pins, and no package that the template
// does not have.
func (s *Source) Integrity(ctx context.Context, pins []officialtemplates.Pin) (map[string]string, error) {
	manifests := make([]*manifest, len(pins))
	err := each(ctx, len(pins), func(ctx context.Context, i int) error {
		p := pins[i]
		if p.Package == "" {
			return nil
		}
		m, err := s.manifest(ctx, p.Package, p.Version)
		if err != nil {
			return err
		}
		if m.Version != p.Version {
			return fail(ReasonMetadata, "the registry has the version %q for %s %s", clip(m.Version), p.Package, p.Version)
		}
		if m.Dist.Tarball != p.URL {
			return fail(ReasonMetadata, "the registry has the archive of %s %s at %q, not at %s", p.Package, p.Version, clip(m.Dist.Tarball), p.URL)
		}
		manifests[i] = m
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := checkDependencies(pins, manifests); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i, m := range manifests {
		if m != nil {
			out[pins[i].Arg] = m.Dist.Integrity
		}
	}
	return out, nil
}

// manifest is the part of the package.json of a package version in the npm
// registry that this package reads.
type manifest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Dist    struct {
		Integrity string `json:"integrity"`
		Tarball   string `json:"tarball"`
	} `json:"dist"`
	Dependencies         map[string]string `json:"dependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
}

// need returns the version range of a dependency.
func (m *manifest) need(name string) (string, bool) {
	if v, ok := m.OptionalDependencies[name]; ok {
		return v, true
	}
	v, ok := m.Dependencies[name]
	return v, ok
}

// manifest gets the metadata of a package version. version can also be the
// tag "latest".
func (s *Source) manifest(ctx context.Context, name, version string) (*manifest, error) {
	b, err := s.docs.Document(ctx, "the metadata of "+name+" "+version, npmRegistry+"/"+name+"/"+version, []string{npmHost}, maxManifest)
	if err != nil {
		return nil, err
	}
	m, err := parseManifest(b, name)
	if err != nil {
		return nil, fail(ReasonMetadata, "%s %s: %w", name, version, err)
	}
	return m, nil
}

// integrityValue is an integrity value with one SHA-512.
var integrityValue = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)

// parseManifest reads the metadata of a version of the package name.
func parseManifest(b []byte, name string) (*manifest, error) {
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("read the metadata: %w", err)
	}
	if m.Name != name {
		return nil, fmt.Errorf("the metadata is for the package %q", clip(m.Name))
	}
	if !integrityValue.MatchString(m.Dist.Integrity) {
		return nil, fmt.Errorf("the registry has no sha512 value: %q", clip(m.Dist.Integrity))
	}
	return &m, nil
}

// checkDependencies checks that each dependency in pins has a version that
// the other packages of the template need, and that at least one of them
// needs it. npm puts the dependencies of a dependency next to it, so each
// package counts. A package can also need no other package: only an
// optional dependency can be missing in the layer. manifests[i] is the
// manifest of pins[i], or nil.
func checkDependencies(pins []officialtemplates.Pin, manifests []*manifest) error {
	have := map[string]bool{}
	for i, p := range pins {
		if p.Parent == "" || manifests[i] == nil {
			continue
		}
		have[p.Dependency] = true
		needed := false
		for j, m := range manifests {
			if m == nil || j == i {
				continue
			}
			need, ok := m.need(p.Dependency)
			if !ok {
				continue
			}
			needed = true
			if err := checkVersion(p, need); err != nil {
				return fail(ReasonUnsupported, "%s %s needs %s %s: %w", pins[j].Package, pins[j].Version, p.Dependency, clip(need), err)
			}
		}
		if !needed {
			return fail(ReasonUnsupported, "no package needs %s any more", p.Dependency)
		}
	}
	for i, m := range manifests {
		if m == nil || pins[i].Locked {
			// The lock file has the dependencies of a locked package.
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(m.Dependencies)) {
			// Some versions of npm list an optional dependency two times.
			if _, optional := m.OptionalDependencies[name]; !optional && !have[name] && !slices.Contains(pins[i].Without, name) {
				return fail(ReasonUnsupported, "%s %s needs the package %q, which the template does not have", pins[i].Package, pins[i].Version, clip(name))
			}
		}
	}
	return nil
}

// checkVersion checks that p is a package that the version need of a
// package.json accepts.
func checkVersion(p officialtemplates.Pin, need string) error {
	name, need := splitAlias(need)
	if name != "" && name != p.Package {
		return fmt.Errorf("the template has the package %s", p.Package)
	}
	ok, err := officialtemplates.Satisfies(p.Version, need)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the template has the version %s", p.Version)
	}
	return nil
}

// splitAlias splits the alias "npm:@openai/codex@1.2.3-linux-x64" into the
// package and its version. The package is empty for a version with no
// alias.
func splitAlias(need string) (name, version string) {
	a, ok := strings.CutPrefix(need, "npm:")
	if !ok {
		return "", need
	}
	i := strings.LastIndexByte(a, '@')
	if i <= 0 {
		return a, ""
	}
	return a[:i], a[i+1:]
}

// clip shortens a text of a vendor for a message.
func clip(s string) string {
	const limit = 100
	if len(s) > limit {
		return s[:limit] + "..."
	}
	return s
}
