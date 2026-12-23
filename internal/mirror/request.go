package mirror

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// Kinds of requests.
const (
	// KindPing is a request for /v2/.
	KindPing = "ping"
	// KindManifest is a request for a manifest.
	KindManifest = "manifest"
	// KindBlob is a request for a blob.
	KindBlob = "blob"
	// KindOther is a request that the mirror refused.
	KindOther = "other"
)

// Limits of a request.
const (
	// MaxRegistryLen is the longest ns value.
	MaxRegistryLen = 253
	// MaxNameLen is the longest repository name.
	MaxNameLen = 255
	// maxTagLen is the longest tag (Distribution grammar).
	maxTagLen = 128
	// maxQueryLen is the longest query that ParseRequest reads.
	maxQueryLen = 2048
	// dockerHub is the registry of a request with no ns value.
	dockerHub = "docker.io"
	// internalSuffix ends the names that only a guest can resolve.
	internalSuffix = "sandpit.internal"
)

// Errors of ParseRequest. The handler answers ErrMethod with 405,
// ErrNotFound with 404 and ErrInvalid with 400. ParseRequest wraps them
// with a reason.
var (
	// ErrMethod is for a method other than GET and HEAD.
	ErrMethod = errors.New("the mirror allows only GET and HEAD")
	// ErrNotFound is for a path that the mirror does not serve, for
	// example a tag list, and for a registry that the mirror does not use.
	// Docker Engine then pulls from the registry itself.
	ErrNotFound = errors.New("the mirror does not serve this request")
	// ErrInvalid is for a request with a bad name, reference or ns value.
	ErrInvalid = errors.New("invalid request")
)

// Request is a parsed request of a guest.
type Request struct {
	// Method is GET or HEAD.
	Method string
	// Kind is KindPing, KindManifest or KindBlob.
	Kind string
	// Registry is the host (and port) of the registry, in lower case.
	// Docker Hub is "index.docker.io". It is empty for KindPing.
	Registry string
	// Repo is the repository, for example "library/alpine".
	Repo string
	// Ref is the tag or the digest.
	Ref string
	// Digest is the digest ("sha256:" and 64 hex characters) when Ref is a
	// digest. It is always set for KindBlob.
	Digest string
}

// hex returns the hex part of the digest.
func (r Request) hex() string { return strings.TrimPrefix(r.Digest, "sha256:") }

// repository returns the repository of the request for
// go-containerregistry.
func (r Request) repository() (name.Repository, error) {
	reg, err := name.NewRegistry(r.Registry, name.StrictValidation)
	if err != nil {
		return name.Repository{}, err
	}
	return reg.Repo(r.Repo), nil
}

// ParseRequest parses the method, the path and the query of a request of a
// guest. It reads only the ns value of the query. It never makes a request.
func ParseRequest(method, path, rawQuery string) (Request, error) {
	if method != http.MethodGet && method != http.MethodHead {
		return Request{}, ErrMethod
	}
	if path == "/v2/" || path == "/v2" {
		return Request{Method: method, Kind: KindPing}, nil
	}
	rest, ok := strings.CutPrefix(path, "/v2/")
	if !ok {
		return Request{}, ErrNotFound
	}
	j := strings.LastIndexByte(rest, '/')
	if j < 0 {
		return Request{}, ErrNotFound
	}
	head, ref := rest[:j], rest[j+1:]
	req := Request{Method: method}
	var repoName string
	switch {
	case strings.HasSuffix(head, "/manifests"):
		req.Kind = KindManifest
		repoName = strings.TrimSuffix(head, "/manifests")
	case strings.HasSuffix(head, "/blobs"):
		req.Kind = KindBlob
		repoName = strings.TrimSuffix(head, "/blobs")
	default:
		// Tag lists, referrers, uploads, the catalogue and other paths.
		return Request{}, ErrNotFound
	}
	if repoName == "" {
		return Request{}, ErrNotFound
	}
	if err := checkName(repoName); err != nil {
		return Request{}, err
	}
	ns, err := nsValue(rawQuery)
	if err != nil {
		return Request{}, err
	}
	reg, err := parseRegistry(ns)
	if err != nil {
		return Request{}, err
	}
	req.Registry = reg.RegistryStr()
	req.Repo = reg.Repo(repoName).RepositoryStr()
	if len(req.Repo) > MaxNameLen {
		return Request{}, fmt.Errorf("%w: the repository name is longer than %d bytes", ErrInvalid, MaxNameLen)
	}
	switch {
	case isDigest(ref):
		req.Ref, req.Digest = ref, ref
	case strings.Contains(ref, ":"):
		if algo, enc, ok := strings.Cut(ref, ":"); ok && algo != "sha256" && isAlgorithm(algo) && isEncoded(enc) {
			// A digest of another algorithm: let Docker Engine pull it
			// from the registry.
			return Request{}, fmt.Errorf("%w: the mirror supports only sha256 digests", ErrNotFound)
		}
		return Request{}, fmt.Errorf("%w: bad digest", ErrInvalid)
	case req.Kind == KindBlob:
		return Request{}, fmt.Errorf("%w: bad digest", ErrInvalid)
	case isTag(ref):
		req.Ref = ref
	default:
		return Request{}, fmt.Errorf("%w: bad tag", ErrInvalid)
	}
	return req, nil
}

// nsValue returns the ns value of a query, or "docker.io" when the query
// has none.
func nsValue(rawQuery string) (string, error) {
	if rawQuery == "" {
		return dockerHub, nil
	}
	if len(rawQuery) > maxQueryLen {
		return "", fmt.Errorf("%w: the query is too long", ErrInvalid)
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", fmt.Errorf("%w: bad query", ErrInvalid)
	}
	v, ok := q["ns"]
	switch {
	case !ok:
		return dockerHub, nil
	case len(v) != 1:
		return "", fmt.Errorf("%w: more than one ns value", ErrInvalid)
	case v[0] == "":
		return dockerHub, nil
	}
	return v[0], nil
}

// parseRegistry checks an ns value and returns its registry. The value is
// a host name with an optional port, in ASCII. The mirror uses HTTPS only:
// it refuses a registry that go-containerregistry would reach over plain
// HTTP with ErrNotFound, so that Docker Engine pulls from it itself through
// the gateway. It also refuses localhost and each loopback, private,
// link-local or metadata address (with or without a port) in the same way:
// for the guest, these registries are not the ones that the host can reach.
func parseRegistry(ns string) (name.Registry, error) {
	if len(ns) > MaxRegistryLen {
		return name.Registry{}, fmt.Errorf("%w: the ns value is longer than %d bytes", ErrInvalid, MaxRegistryLen)
	}
	host, port, hasPort := strings.Cut(ns, ":")
	if !isHostName(host) || hasPort && !isPort(port) {
		return name.Registry{}, fmt.Errorf("%w: bad ns value", ErrInvalid)
	}
	ns = strings.ToLower(ns)
	host = strings.ToLower(host)
	if host == internalSuffix || strings.HasSuffix(host, "."+internalSuffix) {
		return name.Registry{}, fmt.Errorf("%w: the mirror does not serve the names of the sandbox network", ErrNotFound)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return name.Registry{}, fmt.Errorf("%w: the mirror does not serve localhost", ErrNotFound)
	}
	if ip, err := netip.ParseAddr(host); err == nil && policy.IsPrivate(ip) {
		return name.Registry{}, fmt.Errorf("%w: the mirror does not serve private addresses", ErrNotFound)
	}
	reg, err := name.NewRegistry(ns, name.StrictValidation)
	if err != nil {
		return name.Registry{}, fmt.Errorf("%w: bad ns value", ErrInvalid)
	}
	if reg.Scheme() != "https" {
		return name.Registry{}, fmt.Errorf("%w: the mirror uses HTTPS registries only", ErrNotFound)
	}
	return reg, nil
}

// isHostName tells if s is a host name of ASCII letters, digits, dots and
// hyphens, with labels that do not start or end with a hyphen.
func isHostName(s string) bool {
	if s == "" || len(s) > MaxRegistryLen {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// isPort tells if s is a port number from 1 to 65535 with no sign and no
// leading zero.
func isPort(s string) bool {
	if s == "" || len(s) > 5 || s[0] == '0' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

// checkName checks a repository name against the Distribution grammar:
//
//	name           := component ('/' component)*
//	component      := alnum (separator alnum)*
//	alnum          := [a-z0-9]+
//	separator      := [_.] | '__' | '-'+
func checkName(s string) error {
	if len(s) > MaxNameLen {
		return fmt.Errorf("%w: the repository name is longer than %d bytes", ErrInvalid, MaxNameLen)
	}
	for _, c := range strings.Split(s, "/") {
		if !isComponent(c) {
			return fmt.Errorf("%w: bad repository name", ErrInvalid)
		}
	}
	return nil
}

// isComponent tells if s is one path component of a repository name.
func isComponent(s string) bool {
	if s == "" || !isAlnum(s[0]) || !isAlnum(s[len(s)-1]) {
		return false
	}
	for i := 0; i < len(s); {
		if isAlnum(s[i]) {
			i++
			continue
		}
		// A separator: '.', '_', '__' or one or more '-'.
		j := i
		switch s[i] {
		case '.':
			j++
		case '_':
			j++
			if j < len(s) && s[j] == '_' {
				j++
			}
		case '-':
			for j < len(s) && s[j] == '-' {
				j++
			}
		default:
			return false
		}
		if j >= len(s) || !isAlnum(s[j]) {
			return false
		}
		i = j
	}
	return true
}

func isAlnum(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }

// isTag tells if s is a tag: [A-Za-z0-9_][A-Za-z0-9_.-]{0,127}.
func isTag(s string) bool {
	if s == "" || len(s) > maxTagLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
		if i > 0 {
			ok = ok || c == '.' || c == '-'
		}
		if !ok {
			return false
		}
	}
	return true
}

// isDigest tells if s is "sha256:" and 64 lower-case hex characters.
func isDigest(s string) bool {
	h, ok := strings.CutPrefix(s, "sha256:")
	return ok && isHex64(h)
}

// isHex64 tells if s is 64 lower-case hex characters.
func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// isAlgorithm tells if s is a digest algorithm of the OCI grammar, in a
// short form: [a-z0-9]+ with '+', '.', '_' or '-' between parts.
func isAlgorithm(s string) bool {
	if s == "" || len(s) > 32 || !isAlnum(s[0]) || !isAlnum(s[len(s)-1]) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !isAlnum(c) && c != '+' && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// isEncoded tells if s is the encoded part of a digest: [a-zA-Z0-9=_-]+,
// at most 256 characters.
func isEncoded(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '=' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
