// Package registrymap sends the pulls of one registry to another registry,
// for example to the pull-through cache of a company (the setting
// mirror.upstreams).
//
// A Map changes only the place of a pull: docker.io/library/alpine:3 with
// the target https://mirror.example.com/hub becomes
// mirror.example.com/hub/library/alpine:3. The caller keeps the original
// name of the image, and its checks of the digests. It resolves the login
// for the new repository, so that only the target gets a login, and only
// the login of the target.
package registrymap

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
)

const (
	// MaxEntries is the largest number of registries of a Map.
	MaxEntries = 64
	// maxText is the longest registry name or URL.
	maxText = 512
	// maxPath is the longest path of a target.
	maxPath = 128
)

// Target is the place that the pulls of a registry go to.
type Target struct {
	// Registry is the host, with a port when the URL has one.
	Registry string
	// Path is the start of each repository name, for example "hub", or
	// empty.
	Path string
}

// Map has the target of each registry. The key is the registry in the form
// of name.Registry.RegistryStr: Docker Hub is index.docker.io. A nil Map
// changes nothing.
type Map map[string]Target

// Parse reads the values of mirror.upstreams: a registry, for example
// docker.io, and the URL of its target. An error does not hold the URL,
// because a user can put a password into it.
func Parse(m map[string]string) (Map, error) {
	if len(m) == 0 {
		return nil, nil
	}
	if len(m) > MaxEntries {
		return nil, fmt.Errorf("mirror.upstreams has %d registries; the limit is %d", len(m), MaxEntries)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make(Map, len(m))
	for _, k := range keys {
		reg, err := source(k)
		if err != nil {
			return nil, err
		}
		if _, ok := out[reg]; ok {
			return nil, fmt.Errorf("mirror.upstreams has two entries for the registry %s; keep one", k)
		}
		t, err := parseTarget(m[k])
		if err != nil {
			return nil, fmt.Errorf("mirror.upstreams.%s %w; use for example https://mirror.example.com/docker-hub", k, err)
		}
		if t.Registry == reg && t.Path == "" {
			return nil, fmt.Errorf("mirror.upstreams.%s points to the same registry; remove the entry", k)
		}
		out[reg] = t
	}
	return out, nil
}

// source returns the registry k in the form of a Map.
func source(k string) (string, error) {
	bad := func() (string, error) {
		return "", fmt.Errorf("mirror.upstreams: %q is not the name of a registry; use for example docker.io or ghcr.io", short(k))
	}
	s := strings.ToLower(k)
	host, port, hasPort := strings.Cut(s, ":")
	if len(s) > maxText || !isHost(host) || hasPort && !isPort(port) {
		return bad()
	}
	if s == "registry-1.docker.io" {
		s = "docker.io" // The API host of Docker Hub, which no image name has.
	}
	reg, err := name.NewRegistry(s, name.StrictValidation)
	if err != nil {
		return bad()
	}
	return reg.RegistryStr(), nil
}

// parseTarget reads the URL of a target.
func parseTarget(s string) (Target, error) {
	if len(s) > maxText {
		return Target{}, fmt.Errorf("has more than %d bytes", maxText)
	}
	u, err := url.Parse(s)
	switch {
	case err != nil:
		return Target{}, errors.New("is not a valid URL")
	case u.Scheme != "https":
		return Target{}, errors.New("must be a URL that starts with https://")
	case u.User != nil:
		return Target{}, errors.New("must not have a user name or a password: use docker login for the mirror")
	case u.RawQuery != "" || u.Fragment != "" || u.ForceQuery:
		return Target{}, errors.New("must not have a query or a fragment")
	}
	t := Target{Registry: strings.ToLower(u.Host), Path: strings.Trim(u.Path, "/")}
	host, port := u.Hostname(), u.Port()
	if !isHost(host) || strings.HasSuffix(u.Host, ":") || port != "" && !isPort(port) {
		return Target{}, errors.New("has no valid host name")
	}
	if t.Path == "" {
		return t, nil
	}
	if len(t.Path) > maxPath {
		return Target{}, fmt.Errorf("has a path of more than %d bytes", maxPath)
	}
	if t.Path == "v2" || strings.HasPrefix(t.Path, "v2/") {
		return Target{}, errors.New("must not have the path /v2: give only the start of the repository names")
	}
	// The strict check of name.NewRepository also takes "_a" and "a..b",
	// which the registries refuse with a clear error.
	if _, err := name.NewRepository(t.Registry+"/"+t.Path+"/x", name.StrictValidation); err != nil || strings.Contains(t.Path, "//") {
		return Target{}, errors.New("has a path that cannot start the name of an image: use lower case letters, digits, \".\", \"_\", \"-\" and \"/\"")
	}
	return t, nil
}

// Place returns the registry and the repository that a pull of the
// repository repo of the registry reg goes to. reg has the form of
// name.Registry.RegistryStr. ok is false when the Map has no target for reg.
func (m Map) Place(reg, repo string) (newReg, newRepo string, ok bool) {
	t, ok := m[reg]
	if !ok {
		return reg, repo, false
	}
	if t.Path != "" {
		repo = t.Path + "/" + repo
	}
	return t.Registry, repo, true
}

// Reference returns the reference that a pull of ref goes to. ok is false
// when the Map has no target for the registry of ref.
func (m Map) Reference(ref name.Reference) (_ name.Reference, ok bool, err error) {
	from := ref.Context()
	reg, repo, ok := m.Place(from.RegistryStr(), from.RepositoryStr())
	if !ok {
		return ref, false, nil
	}
	r, err := name.NewRegistry(reg, name.StrictValidation)
	if err != nil {
		return nil, false, err
	}
	to := r.Repo(repo)
	if d, isDigest := ref.(name.Digest); isDigest {
		return to.Digest(d.DigestStr()), true, nil
	}
	return to.Tag(ref.Identifier()), true, nil
}

// HTTPS returns a transport for the pulls from a target. It sends each
// request with TLS: go-containerregistry uses plain HTTP for some names, for
// example for registry.corp.local. It refuses a redirect to plain HTTP.
func HTTPS(registry string, next http.RoundTripper) http.RoundTripper {
	return httpsOnly{registry: registry, next: next}
}

type httpsOnly struct {
	registry string
	next     http.RoundTripper
}

var errPlain = errors.New("the registry of mirror.upstreams sent a URL that is not HTTPS")

func (t httpsOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		if !strings.EqualFold(r.URL.Host, t.registry) {
			if r.Body != nil {
				r.Body.Close()
			}
			return nil, errPlain
		}
		r = r.Clone(r.Context())
		r.URL.Scheme = "https"
	}
	return t.next.RoundTrip(r)
}

func isHost(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for label := range strings.SplitSeq(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func isPort(s string) bool {
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && n > 0 && s[0] != '0'
}

func short(s string) string {
	if len(s) > 64 {
		return s[:61] + "..."
	}
	return s
}
