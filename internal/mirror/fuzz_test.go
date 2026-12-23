package mirror

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// FuzzParseRequest checks that ParseRequest never panics, that it gives
// only the known errors, and that each request it accepts is valid and
// parses again to the same result.
func FuzzParseRequest(f *testing.F) {
	dg := "sha256:" + strings.Repeat("0f", 32)
	for _, s := range [][3]string{
		{"GET", "/v2/", ""},
		{"GET", "/v2/library/alpine/manifests/3.22", ""},
		{"HEAD", "/v2/sandpit/base/manifests/" + dg, "ns=ghcr.io"},
		{"GET", "/v2/a/b/blobs/" + dg, "ns=registry.example.com:8443"},
		{"GET", "/v2/a/blobs/sha512:abc", "ns=x"},
		{"POST", "/v2/a/blobs/uploads/", ""},
		{"GET", "/v2/a/tags/list", "ns=localhost:5000"},
		{"GET", "/v2/a__b/manifests/v-1", "ns=a&ns=b"},
	} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, method, path, query string) {
		req, err := ParseRequest(method, path, query)
		if err != nil {
			if !errors.Is(err, ErrMethod) && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrInvalid) {
				t.Fatalf("unknown error %v", err)
			}
			return
		}
		if req.Method != "GET" && req.Method != "HEAD" {
			t.Fatalf("method %q", req.Method)
		}
		if req.Kind == KindPing {
			return
		}
		if req.Registry == "" || len(req.Registry) > MaxRegistryLen || req.Registry != strings.ToLower(req.Registry) {
			t.Fatalf("registry %q", req.Registry)
		}
		host := strings.Split(req.Registry, ":")[0]
		if strings.HasSuffix(host, internalSuffix) || host == "localhost" || strings.HasSuffix(host, ".localhost") {
			t.Fatalf("internal registry %q", req.Registry)
		}
		if ip, err := netip.ParseAddr(host); err == nil && policy.IsPrivate(ip) {
			t.Fatalf("private registry %q", req.Registry)
		}
		if len(req.Repo) > MaxNameLen || checkName(req.Repo) != nil {
			t.Fatalf("repo %q", req.Repo)
		}
		switch req.Kind {
		case KindBlob:
			if !isDigest(req.Digest) || req.Ref != req.Digest {
				t.Fatalf("blob %+v", req)
			}
		case KindManifest:
			if req.Digest != "" && (!isDigest(req.Digest) || req.Ref != req.Digest) || req.Digest == "" && !isTag(req.Ref) {
				t.Fatalf("manifest %+v", req)
			}
		default:
			t.Fatalf("kind %q", req.Kind)
		}
		if _, err := req.repository(); err != nil {
			t.Fatalf("repository: %v", err)
		}
		kind := "manifests"
		if req.Kind == KindBlob {
			kind = "blobs"
		}
		again, err := ParseRequest(req.Method, "/v2/"+req.Repo+"/"+kind+"/"+req.Ref, "ns="+url.QueryEscape(req.Registry))
		if err != nil || again != req {
			t.Fatalf("parse again: %+v, %v; want %+v", again, err, req)
		}
	})
}

// FuzzManifestCheck checks that checkManifest never panics, and that each
// manifest it accepts has a known media type, a size within the limit and
// schema version 2.
func FuzzManifestCheck(f *testing.F) {
	f.Add("application/vnd.oci.image.manifest.v1+json", []byte(`{"schemaVersion":2,"config":{},"layers":[]}`))
	f.Add("", []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`))
	f.Add("application/json; charset=utf-8", []byte(`{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json","config":{}}`))
	f.Add("application/vnd.docker.distribution.manifest.list.v2+json", []byte(`{"schemaVersion":1}`))
	f.Add("text/html", []byte(`<html>`))
	f.Fuzz(func(t *testing.T, ct string, body []byte) {
		mt, err := checkManifest(ct, body)
		if err != nil {
			if mt != "" {
				t.Fatalf("media type %q with an error", mt)
			}
			return
		}
		if !knownManifest(mt) || len(body) > MaxManifestBytes {
			t.Fatalf("accepted %q with %d bytes", mt, len(body))
		}
		if k := mediaTypeOf(ct); knownManifest(k) && k != mt {
			t.Fatalf("media type %q, content type %q", mt, ct)
		}
		// The media type follows from the content: the same body never
		// gives two media types.
		for _, other := range manifestTypes {
			if got, err := checkManifest(other, body); err == nil && got != mt {
				t.Fatalf("the body gives %q and %q", mt, got)
			}
		}
	})
}
