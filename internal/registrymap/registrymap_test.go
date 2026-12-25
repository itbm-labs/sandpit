package registrymap

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
)

func TestReference(t *testing.T) {
	m, err := Parse(map[string]string{
		"docker.io": "https://mirror.example.com/hub/",
		"ghcr.io":   "https://Registry.corp.local:8443",
	})
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	for in, want := range map[string]string{
		"alpine":                    "mirror.example.com/hub/library/alpine:latest",
		"docker.io/acme/x:1":        "mirror.example.com/hub/acme/x:1",
		"alpine@" + digest:          "mirror.example.com/hub/library/alpine@" + digest,
		"ghcr.io/acme/base:2":       "registry.corp.local:8443/acme/base:2",
		"quay.io/acme/base:2":       "quay.io/acme/base:2",
		"mirror.example.com/hub/x:": "",
	} {
		ref, err := name.ParseReference(in)
		if err != nil {
			if want != "" {
				t.Errorf("%s: %v", in, err)
			}
			continue
		}
		got, ok, err := m.Reference(ref)
		if err != nil || got.Name() != want || ok != (got.Name() != ref.Name()) {
			t.Errorf("%s: %v, %v, %v, want %s", in, got, ok, err, want)
		}
	}
	var none Map
	ref, _ := name.ParseReference("alpine")
	if got, ok, err := none.Reference(ref); ok || err != nil || got != ref {
		t.Errorf("no map: %v, %v, %v", got, ok, err)
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct{ reg, url, want string }{
		{"docker.io", "http://mirror.example.com", "https://"},
		{"docker.io", "mirror.example.com/hub", "https://"},
		{"docker.io", "https://zoe:hunter2@mirror.example.com", "docker login"},
		{"docker.io", "https://mirror.example.com?x=hunter2", "query"},
		{"docker.io", "https://mirror.example.com/Hub", "path"},
		{"docker.io", "https://mirror.example.com/a//b", "path"},
		{"docker.io", "https://mirror.example.com/v2/hub", "/v2"},
		{"docker.io", "https://", "host name"},
		{"docker.io", "https://mirror.example.com:", "host name"},
		{"docker.io", "https://registry-1.docker.io/", ""},
		{"ghcr.io", "https://ghcr.io/", "same registry"},
		{"https://docker.io", "https://mirror.example.com", "name of a registry"},
		{"docker.io/library", "https://mirror.example.com", "name of a registry"},
		{"", "https://mirror.example.com", "name of a registry"},
	} {
		_, err := Parse(map[string]string{tc.reg: tc.url})
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s %s: %v", tc.reg, tc.url, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s %s: error %v, want %q", tc.reg, tc.url, err, tc.want)
		case err != nil && strings.Contains(err.Error(), "hunter2"):
			t.Errorf("%s: the error shows the password: %v", tc.reg, err)
		}
	}
	if _, err := Parse(map[string]string{"docker.io": "https://a.example.com", "index.docker.io": "https://b.example.com"}); err == nil {
		t.Error("two names of Docker Hub: no error")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPS(t *testing.T) {
	var got string
	rt := HTTPS("registry.corp.local", roundTrip(func(r *http.Request) (*http.Response, error) {
		got = r.URL.String()
		return &http.Response{}, nil
	}))
	for in, want := range map[string]string{
		"http://registry.corp.local/v2/": "https://registry.corp.local/v2/",
		"https://blobs.example.com/x":    "https://blobs.example.com/x",
		"http://blobs.example.com/x":     "",
	} {
		got = ""
		r, err := http.NewRequest(http.MethodGet, in, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.RoundTrip(r); (err != nil) != (want == "") || got != want {
			t.Errorf("%s: went to %q, %v, want %q", in, got, err, want)
		}
	}
}

// FuzzParse checks that each target that Parse takes gives valid names.
func FuzzParse(f *testing.F) {
	f.Add("docker.io", "https://mirror.example.com/hub")
	f.Add("ghcr.io:443", "https://[::1]:5000/a/b")
	f.Add("docker.io", "https://a.example.com/a..b/_c")
	f.Fuzz(func(t *testing.T, reg, target string) {
		m, err := Parse(map[string]string{reg: target})
		if err != nil {
			return
		}
		for from := range m {
			r, err := name.NewRegistry(from, name.StrictValidation)
			if err != nil {
				t.Fatalf("the registry %q: %v", from, err)
			}
			got, ok, err := m.Reference(r.Repo("library/alpine").Tag("3"))
			if err != nil || !ok {
				t.Fatalf("%q to %q: %v, %v", reg, target, ok, err)
			}
			// The host "a" has no dot, so a user cannot write it in the name
			// of an image, but a pull can go to it.
			to := got.Context()
			if _, err := name.ParseReference("x.example.com/"+to.RepositoryStr()+":3", name.StrictValidation); err != nil {
				t.Fatalf("%q to %q: %v", reg, target, err)
			}
			if !strings.EqualFold("https://"+to.RegistryStr(), target[:min(len(target), len("https://"+to.RegistryStr()))]) {
				t.Fatalf("%q to %q: the registry is %q", reg, target, to.RegistryStr())
			}
		}
	})
}
