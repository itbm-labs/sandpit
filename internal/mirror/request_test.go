package mirror

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestParseRequest(t *testing.T) {
	dg := "sha256:" + strings.Repeat("ab", 32)
	ok := []struct {
		method, path, query string
		want                Request
	}{
		{"GET", "/v2/", "", Request{Method: "GET", Kind: KindPing}},
		{"HEAD", "/v2", "ns=bad host", Request{Method: "HEAD", Kind: KindPing}},
		{"GET", "/v2/library/alpine/manifests/3.22", "", Request{Method: "GET", Kind: KindManifest, Registry: "index.docker.io", Repo: "library/alpine", Ref: "3.22"}},
		{"GET", "/v2/alpine/manifests/latest", "ns=docker.io", Request{Method: "GET", Kind: KindManifest, Registry: "index.docker.io", Repo: "library/alpine", Ref: "latest"}},
		{"HEAD", "/v2/sandpit/base/manifests/" + dg, "ns=ghcr.io", Request{Method: "HEAD", Kind: KindManifest, Registry: "ghcr.io", Repo: "sandpit/base", Ref: dg, Digest: dg}},
		{"GET", "/v2/a/b/c/blobs/" + dg, "ns=Registry.Example.COM:8443&other=1", Request{Method: "GET", Kind: KindBlob, Registry: "registry.example.com:8443", Repo: "a/b/c", Ref: dg, Digest: dg}},
		{"GET", "/v2/x/manifests/blobs/manifests/v1", "ns=quay.io", Request{Method: "GET", Kind: KindManifest, Registry: "quay.io", Repo: "x/manifests/blobs", Ref: "v1"}},
		{"GET", "/v2/a.b_c__d---e/manifests/V1.0_rc-1", "ns=example.com", Request{Method: "GET", Kind: KindManifest, Registry: "example.com", Repo: "a.b_c__d---e", Ref: "V1.0_rc-1"}},
		{"GET", "/v2/library/alpine/manifests/latest", "ns=", Request{Method: "GET", Kind: KindManifest, Registry: "index.docker.io", Repo: "library/alpine", Ref: "latest"}},
		{"GET", "/v2/library/alpine/manifests/latest", "ns=registry-1.docker.io", Request{Method: "GET", Kind: KindManifest, Registry: "registry-1.docker.io", Repo: "library/alpine", Ref: "latest"}},
		{"GET", "/v2/library/alpine/manifests/latest", "ns=8.8.8.8", Request{Method: "GET", Kind: KindManifest, Registry: "8.8.8.8", Repo: "library/alpine", Ref: "latest"}},
	}
	for _, c := range ok {
		got, err := ParseRequest(c.method, c.path, c.query)
		if err != nil || got != c.want {
			t.Errorf("ParseRequest(%q, %q, %q) = %+v, %v; want %+v", c.method, c.path, c.query, got, err, c.want)
		}
	}
	bad := []struct {
		method, path, query string
		want                error
	}{
		{"POST", "/v2/", "", ErrMethod},
		{"PUT", "/v2/a/manifests/v1", "", ErrMethod},
		{"PATCH", "/v2/a/blobs/uploads/x", "", ErrMethod},
		{"get", "/v2/a/manifests/v1", "", ErrMethod},
		{"GET", "/", "", ErrNotFound},
		{"GET", "/v1/_ping", "", ErrNotFound},
		{"GET", "/v2/_catalog", "", ErrNotFound},
		{"GET", "/v2/a/tags/list", "", ErrNotFound},
		{"GET", "/v2/a/referrers/" + dg, "", ErrNotFound},
		{"GET", "/v2/a/blobs/uploads/", "", ErrNotFound},
		{"GET", "/v2/a/blobs/uploads/abc", "", ErrNotFound},
		{"GET", "/v2/manifests/v1", "", ErrNotFound},
		{"GET", "/v2//manifests/v1", "", ErrNotFound},
		{"GET", "/v2/a/manifests/", "", ErrInvalid},
		{"GET", "/v2/A/manifests/v1", "", ErrInvalid},
		{"GET", "/v2/a//b/manifests/v1", "", ErrInvalid},
		{"GET", "/v2/-a/manifests/v1", "", ErrInvalid},
		{"GET", "/v2/a-/manifests/v1", "", ErrInvalid},
		{"GET", "/v2/a..b/manifests/v1", "", ErrInvalid},
		{"GET", "/v2/a___b/manifests/v1", "", ErrInvalid},
		{"GET", "/v2/../manifests/v1", "", ErrInvalid},
		{"GET", "/v2/a%2fb/manifests/v1", "", ErrInvalid},
		{"GET", "/v2/" + strings.Repeat("a", 256) + "/manifests/v1", "", ErrInvalid},
		{"GET", "/v2/" + strings.Repeat("a", 250) + "/manifests/v1", "", ErrInvalid}, // library/ makes it too long
		{"GET", "/v2/a/manifests/.v1", "", ErrInvalid},
		{"GET", "/v2/a/manifests/" + strings.Repeat("v", 129), "", ErrInvalid},
		{"GET", "/v2/a/manifests/v1 ", "", ErrInvalid},
		{"GET", "/v2/a/blobs/v1", "", ErrInvalid},
		{"GET", "/v2/a/blobs/sha256:" + strings.Repeat("A", 64), "", ErrInvalid},
		{"GET", "/v2/a/blobs/sha256:" + strings.Repeat("a", 63), "", ErrInvalid},
		{"GET", "/v2/a/blobs/sha256:" + strings.Repeat("a", 65), "", ErrInvalid},
		{"GET", "/v2/a/blobs/sha512:" + strings.Repeat("a", 128), "", ErrNotFound},
		{"GET", "/v2/a/manifests/sha512:" + strings.Repeat("a", 128), "", ErrNotFound},
		{"GET", "/v2/a/manifests/sha256:xyz", "", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=a&ns=b", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=%zz", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=" + strings.Repeat("a", 254), ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "x=" + strings.Repeat("a", maxQueryLen), ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=user@example.com", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=example.com/path", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=example.com:0", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=example.com:65536", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=example.com:08080", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=example.com:", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=-example.com", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=example..com", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=[::1]:5000", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=exam%C3%A9ple.com", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=%E2%84%AA.example.com", ErrInvalid},
		{"GET", "/v2/a/manifests/v1", "ns=localhost:5000", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=127.0.0.1:5000", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=10.0.0.1", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=192.168.1.1:443", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=registry.localhost", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=registry.localhost:5000", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=registry.sandpit.internal:5000", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=sandpit.internal", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=localhost", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=LocalHost:443", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=127.0.0.2", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=127.0.0.1", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=0.0.0.0:443", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=169.254.169.254", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=100.64.0.1", ErrNotFound},
		{"GET", "/v2/a/manifests/v1", "ns=172.16.0.1", ErrNotFound},
	}
	for _, c := range bad {
		got, err := ParseRequest(c.method, c.path, c.query)
		if !errors.Is(err, c.want) {
			t.Errorf("ParseRequest(%q, %q, %q) = %+v, %v; want %v", c.method, c.path, c.query, got, err, c.want)
		}
	}
}

func TestRequestRepository(t *testing.T) {
	req, err := ParseRequest(http.MethodGet, "/v2/alpine/manifests/3", "")
	if err != nil {
		t.Fatal(err)
	}
	repo, err := req.repository()
	if err != nil {
		t.Fatal(err)
	}
	if repo.RegistryStr() != "index.docker.io" || repo.RepositoryStr() != "library/alpine" ||
		repo.Scope("pull") != "repository:library/alpine:pull" || repo.Registry.Scheme() != "https" {
		t.Errorf("repository %v %v %v", repo.RegistryStr(), repo.RepositoryStr(), repo.Scope("pull"))
	}
}

func TestParseRange(t *testing.T) {
	for in, want := range map[string]string{
		"bytes=0-":                    "bytes=0-",
		"bytes=10-20":                 "bytes=10-20",
		"bytes=5-5":                   "bytes=5-5",
		"bytes=9223372036854775807-":  "bytes=9223372036854775807-",
		"":                            "",
		"bytes=20-10":                 "",
		"bytes=-5":                    "",
		"bytes=1-2,3-4":               "",
		"bytes= 1-2":                  "",
		"items=1-2":                   "",
		"bytes=1-2\r\nX-Header: v":    "",
		"bytes=99999999999999999999-": "",
		"bytes=+1-2":                  "",
	} {
		got, ok := parseRange(in)
		if got != want || ok != (want != "") {
			t.Errorf("parseRange(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for in, want := range map[string]bool{
		"bytes 0-9/100": true, "bytes 0-9/*": true, "bytes 0-9": false, "bytes */100": false,
		"bytes 0-9/100\r\n": false, "0-9/100": false, "bytes a-9/100": false,
	} {
		if isContentRange(in) != want {
			t.Errorf("isContentRange(%q) != %v", in, want)
		}
	}
}

func TestAcceptTypes(t *testing.T) {
	all := strings.Join(manifestTypes, ",")
	for _, c := range []struct {
		in   []string
		want string
	}{
		{nil, all},
		{[]string{"text/html"}, all},
		{[]string{"*/*"}, all},
		{[]string{"application/vnd.docker.distribution.manifest.v2+json; q=0.9"}, "application/vnd.docker.distribution.manifest.v2+json"},
		{[]string{"application/vnd.docker.distribution.manifest.v2+json", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.v1+prettyjws"},
			"application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.v2+json"},
		{[]string{"APPLICATION/VND.OCI.IMAGE.MANIFEST.V1+JSON"}, "application/vnd.oci.image.manifest.v1+json"},
	} {
		if got := strings.Join(acceptTypes(c.in), ","); got != c.want {
			t.Errorf("acceptTypes(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
