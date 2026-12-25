// Package officialtemplates holds the build files of the official agent
// templates, so that Sandpit can build an agent template on the computer of
// the user. The project publishes only the base image. It does not publish
// the agent templates.
//
// The package embeds the folder of each agent template (its Dockerfile and
// the files that the Dockerfile uses) and docker-bake.hcl. It does not embed
// the base Dockerfile: CI builds and publishes the base image.
//
// Each official agent template has a derived name, for example
// "sandpit.invalid/claude-code:3f9a1c2b7d4e". The tag is a short hash of the
// build inputs: the embedded files of the template, the bake file and the
// base image reference. A Sandpit version that changes an input gives a new
// name, so the next use builds the new template. The host "sandpit.invalid"
// can never resolve (RFC 6761), so no registry can supply an image with an
// official name: the image comes only from a local build.
//
// The base image reference is DefaultBaseImage, unless the settings change
// it (templates.base_image). Packagers can change the default at link time:
//
//	go build -ldflags "-X github.com/itbm-labs/sandpit/templates.defaultBaseImage=registry.example.com/sandpit/base:1"
package officialtemplates

import (
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
)

// The agent template folders and the bake file. A folder name that starts
// with "." or "_" is not embedded, so the folders keep to plain names.
//
//go:embed docker-bake.hcl antigravity claude-code codex copilot cursor docker-agent droid gemini goose grok kiro opencode pi
var files embed.FS

// defaultBaseImage is the default base image reference. Packagers set it
// with -ldflags -X (see the package documentation).
var defaultBaseImage = "ghcr.io/itbm-labs/sandpit/base:1"

const (
	// Registry is the registry host of each official agent template name.
	// It is a reserved name that never resolves.
	Registry = "sandpit.invalid"
	// BakeFile is the path of the bake file in a build context that
	// WriteContext writes.
	BakeFile = "templates/docker-bake.hcl"
	// BaseContext is the name of the build context that holds the base
	// image in the bake file.
	BaseContext = "sandpit-base"

	// hashLen is the number of hex digits of the tag of a derived name.
	hashLen = 12
	// hashVersion changes when the way to compute the hash changes.
	hashVersion = "sandpit official template v1"
	// docFile is the name of the documentation file of a template folder.
	// It is not a build input.
	docFile = "README.md"
)

// Template is an official agent template.
type Template struct {
	// Name is the name of the template and of its folder in templates/,
	// for example "claude-code". It is also the target in the bake file.
	Name string
	// Agent is the agent adapter that uses the template, for example
	// "claude".
	Agent string
	// Hosts are the hosts, as host:port, that the Dockerfile downloads
	// from during the build. The registry of the base image and Docker Hub
	// (for the Dockerfile frontend) are not in the list: see
	// FrontendHosts and BaseHosts.
	Hosts []string
}

// npmHosts are the hosts of an agent that the build gets from the npm
// registry.
var npmHosts = []string{"registry.npmjs.org:443"}

// templates is the table of the official agent templates, sorted by name.
var templates = []Template{
	{Name: "antigravity", Agent: "antigravity", Hosts: []string{"storage.googleapis.com:443"}},
	{Name: "claude-code", Agent: "claude", Hosts: npmHosts},
	{Name: "codex", Agent: "codex", Hosts: npmHosts},
	{Name: "copilot", Agent: "copilot", Hosts: npmHosts},
	{Name: "cursor", Agent: "cursor", Hosts: []string{"downloads.cursor.com:443"}},
	// GitHub sends the release download to its asset host.
	{Name: "docker-agent", Agent: "docker-agent", Hosts: []string{"github.com:443", "release-assets.githubusercontent.com:443"}},
	{Name: "droid", Agent: "droid", Hosts: npmHosts},
	{Name: "gemini", Agent: "gemini", Hosts: npmHosts},
	{Name: "goose", Agent: "goose", Hosts: npmHosts},
	{Name: "grok", Agent: "grok", Hosts: []string{"x.ai:443"}},
	{Name: "kiro", Agent: "kiro", Hosts: []string{"prod.download.cli.kiro.dev:443"}},
	{Name: "opencode", Agent: "opencode", Hosts: npmHosts},
	{Name: "pi", Agent: "pi", Hosts: npmHosts},
}

func init() {
	if _, err := NormaliseBase(defaultBaseImage); err != nil {
		panic(fmt.Sprintf("officialtemplates: the default base image %q is not valid: %v", defaultBaseImage, err))
	}
}

// DefaultBaseImage returns the default base image reference,
// "ghcr.io/itbm-labs/sandpit/base:1" unless the build changed it.
func DefaultBaseImage() string { return defaultBaseImage }

// BaseImage returns setting, or DefaultBaseImage when setting is empty. Use
// it with the value of templates.base_image.
func BaseImage(setting string) string {
	if s := strings.TrimSpace(setting); s != "" {
		return s
	}
	return defaultBaseImage
}

// NormaliseBase checks a base image reference and returns its normalised
// form, for example "docker.io/library/debian:13" for "debian:13". The
// reference must name a registry image: the builder sandbox and the bake
// file use it. An official agent template name is not a valid base.
func NormaliseBase(base string) (string, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return "", errors.New("the base image reference is empty")
	}
	if strings.HasPrefix(base, "oci-layout:") || strings.HasPrefix(base, "docker-archive:") {
		return "", fmt.Errorf("the base image reference %q is a local image; use a registry reference such as %s", base, defaultBaseImage)
	}
	n, err := imageref.Normalise(base)
	if err != nil {
		return "", fmt.Errorf("the base image reference %q is not valid: %w", base, err)
	}
	if _, _, ok := ParseRef(n); ok {
		return "", fmt.Errorf("the base image reference %q is an official agent template", base)
	}
	return n, nil
}

// All returns the official agent templates, sorted by name.
func All() []Template {
	out := make([]Template, len(templates))
	for i, t := range templates {
		out[i] = t.clone()
	}
	return out
}

// Lookup returns the official agent template with the name name.
func Lookup(name string) (Template, bool) {
	for _, t := range templates {
		if t.Name == name {
			return t.clone(), true
		}
	}
	return Template{}, false
}

// ForAgent returns the official agent template of an agent adapter. The
// shell agent has none: it uses the base image.
func ForAgent(agent string) (Template, bool) {
	for _, t := range templates {
		if t.Agent == agent {
			return t.clone(), true
		}
	}
	return Template{}, false
}

func (t Template) clone() Template {
	t.Hosts = slices.Clone(t.Hosts)
	return t
}

// FrontendHosts returns the hosts, as host:port, that each build needs for
// the Dockerfile frontend: each Dockerfile starts with
// "# syntax=docker/dockerfile:1", and BuildKit gets that image from Docker
// Hub. Docker Hub selects one of the two CDN hosts for each download.
func FrontendHosts() []string {
	return []string{
		"registry-1.docker.io:443", "auth.docker.io:443",
		"production.cloudflare.docker.com:443", "production.cloudfront.docker.com:443",
	}
}

// BaseHosts returns the hosts, as host:port, that a build needs to download
// the base image base from its registry. A first-use build gives the copy
// of the template store to the build, and then needs none of these hosts.
func BaseHosts(base string) ([]string, error) {
	n, err := NormaliseBase(base)
	if err != nil {
		return nil, err
	}
	ref, err := name.ParseReference(n)
	if err != nil {
		return nil, err
	}
	reg := ref.Context().RegistryStr()
	switch reg {
	case "docker.io", name.DefaultRegistry:
		return FrontendHosts(), nil
	case "ghcr.io":
		// ghcr.io sends the layers from a second host.
		return []string{"ghcr.io:443", "pkg-containers.githubusercontent.com:443"}, nil
	}
	if strings.Contains(reg, ":") {
		return []string{reg}, nil
	}
	return []string{reg + ":443"}, nil
}

// Files returns the build inputs of the template: the paths in a build
// context that WriteContext writes, sorted, with their content. They are
// the bake file and each file of the template folder, but not README.md.
func (t Template) Files() (map[string][]byte, error) {
	if _, ok := Lookup(t.Name); !ok {
		return nil, fmt.Errorf("%q is not an official agent template", t.Name)
	}
	out := map[string][]byte{}
	bake, err := files.ReadFile("docker-bake.hcl")
	if err != nil {
		return nil, err
	}
	out[BakeFile] = bake
	err = fs.WalkDir(files, t.Name, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() == docFile {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		b, err := files.ReadFile(p)
		if err != nil {
			return err
		}
		out[path.Join("templates", p)] = b
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the files of the %s template: %w", t.Name, err)
	}
	if _, ok := out[t.Dockerfile()]; !ok {
		return nil, fmt.Errorf("the %s template has no Dockerfile", t.Name)
	}
	return out, nil
}

// Dockerfile returns the path of the Dockerfile in a build context that
// WriteContext writes.
func (t Template) Dockerfile() string { return path.Join("templates", t.Name, "Dockerfile") }

// Ref returns the derived name of the template for the base image base,
// for example "sandpit.invalid/claude-code:3f9a1c2b7d4e".
func (t Template) Ref(base string) (string, error) {
	nb, err := NormaliseBase(base)
	if err != nil {
		return "", err
	}
	fl, err := t.Files()
	if err != nil {
		return "", err
	}
	return derive(t.Name, nb, fl), nil
}

// derive returns the derived name of the template tmpl from the
// normalised base image reference and the build inputs.
func derive(tmpl, base string, fl map[string][]byte) string {
	h := sha256.New()
	writeField(h, hashVersion)
	writeField(h, tmpl)
	writeField(h, base)
	paths := make([]string, 0, len(fl))
	for p := range fl {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		writeField(h, p)
		writeField(h, string(fl[p]))
	}
	return Registry + "/" + tmpl + ":" + hex.EncodeToString(h.Sum(nil))[:hashLen]
}

// writeField writes the length of s and then s, so that no two lists of
// fields give the same bytes.
func writeField(h hash.Hash, s string) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(s)))
	h.Write(n[:])
	h.Write([]byte(s))
}

// RefFor returns the derived name of the template name for the base image
// base.
func RefFor(name, base string) (string, error) {
	t, ok := Lookup(name)
	if !ok {
		return "", fmt.Errorf("%q is not an official agent template", name)
	}
	return t.Ref(base)
}

// ParseRef tells if ref is the name of an official agent template, of this
// or of another Sandpit version. It returns the template name and the tag.
// ok is false for a reference with another registry, an unknown template
// name or a digest.
func ParseRef(ref string) (tmpl, tag string, ok bool) {
	n, err := imageref.Normalise(strings.TrimSpace(ref))
	if err != nil {
		return "", "", false
	}
	rest, found := strings.CutPrefix(n, Registry+"/")
	if !found {
		return "", "", false
	}
	tmpl, tag, found = strings.Cut(rest, ":")
	if !found || strings.Contains(tmpl, "@") {
		return "", "", false
	}
	if _, known := Lookup(tmpl); !known {
		return "", "", false
	}
	return tmpl, tag, true
}

// IsCurrent tells if ref is the derived name of an official agent template
// for this Sandpit version and the base image base.
func IsCurrent(ref, base string) bool {
	tmpl, _, ok := ParseRef(ref)
	if !ok {
		return false
	}
	want, err := RefFor(tmpl, base)
	if err != nil {
		return false
	}
	n, err := imageref.Normalise(strings.TrimSpace(ref))
	return err == nil && n == want
}

// Choose returns the template reference of a new sandbox of agent, by the
// rules of the daemon: the template of the request, then the template of
// the agent in the settings, then the default template of the agent for the
// base image of the settings (see BaseImage). request and setting can be
// empty.
//
// build is the official agent template that makes ref on this computer, or
// nil when no build can make ref: ref is another image, or the official
// name of another Sandpit version or base image.
func Choose(agent, request, setting, base string) (ref string, build *Template) {
	ref = strings.TrimSpace(request)
	if ref == "" {
		ref = strings.TrimSpace(setting)
	}
	if ref == "" {
		t, ok := ForAgent(agent)
		if !ok {
			return base, nil
		}
		r, err := t.Ref(base)
		if err != nil {
			return "", nil
		}
		return r, &t
	}
	name, _, ok := ParseRef(ref)
	if !ok || !IsCurrent(ref, base) {
		return ref, nil
	}
	t, ok := Lookup(name)
	if !ok {
		return ref, nil
	}
	return ref, &t
}

// WriteContext writes the build context of the template into the folder
// dir, in the layout of the repository: dir/templates/docker-bake.hcl and
// dir/templates/<name>/. Run the bake file from dir. dir must exist and
// must not have the files yet.
func (t Template) WriteContext(dir string) error {
	fl, err := t.Files()
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(fl))
	for p := range fl {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		dst := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, err = f.Write(fl[p])
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	return nil
}
