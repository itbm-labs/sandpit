package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

const registry = "https://registry.npmjs.org"

// manifest is the part of the metadata of a package version that the
// command reads.
type manifest struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Dist                 dist              `json:"dist"`
	Dependencies         map[string]string `json:"dependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
}

type dist struct {
	Integrity string `json:"integrity"`
	Tarball   string `json:"tarball"`
}

// fakeVendors answers the requests to the npm registry and to the hosts of
// the other files.
type fakeVendors struct {
	t *testing.T
	// answers is the body of each URL.
	answers map[string][]byte
}

func (f *fakeVendors) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := f.answers[r.URL.String()]
	status := http.StatusOK
	if !ok {
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

// integrity returns a valid integrity value for the text s.
func integrity(s string) string {
	b := sha256.Sum256([]byte(s))
	return "sha512-" + base64.StdEncoding.EncodeToString(append(b[:], b[:]...))
}

// setup copies the Dockerfiles into a new folder, and makes a registry that
// has a new checksum for each pin. want is the new value of each build
// argument.
func setup(t *testing.T) (u *updater, out *bytes.Buffer, want map[string]string) {
	t.Helper()
	root := t.TempDir()
	f := &fakeVendors{t: t, answers: map[string][]byte{}}
	want = map[string]string{}
	for _, tp := range officialtemplates.All() {
		fl, err := tp.Files()
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(root, filepath.FromSlash(tp.Dockerfile()))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, fl[tp.Dockerfile()], 0o644); err != nil {
			t.Fatal(err)
		}
		pins, err := tp.Pins()
		if err != nil {
			t.Fatal(err)
		}
		deps := map[string]string{}
		for _, p := range pins {
			if p.Parent != "" {
				deps[p.Dependency] = "npm:" + p.Package + "@" + p.Version
			}
		}
		for _, p := range pins {
			if p.Package == "" {
				f.answers[p.URL] = []byte("file " + p.Arg)
				sum := sha256.Sum256(f.answers[p.URL])
				want[p.Arg] = hex.EncodeToString(sum[:])
				if p.Algorithm == "sha512" {
					sum := sha512.Sum512(f.answers[p.URL])
					want[p.Arg] = hex.EncodeToString(sum[:])
				}
				continue
			}
			want[p.Arg] = integrity(p.Arg)
			m := manifest{Name: p.Package, Version: p.Version, Dist: dist{want[p.Arg], p.URL}}
			if p.Parent == "" {
				m.OptionalDependencies = deps
			}
			f.set(p, m)
		}
	}
	out = &bytes.Buffer{}
	return newUpdater(f, root, false, out), out, want
}

func (f *fakeVendors) set(p officialtemplates.Pin, m manifest) {
	b, err := json.Marshal(m)
	if err != nil {
		f.t.Fatal(err)
	}
	f.answers[registry+"/"+p.Package+"/"+p.Version] = b
}

func read(t *testing.T, u *updater, tp officialtemplates.Template) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(u.root, filepath.FromSlash(tp.Dockerfile())))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUpdate(t *testing.T) {
	u, out, want := setup(t)
	// With -check, no file changes.
	u.check = true
	if err := u.run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "are not current: run make agent-pins") {
		t.Fatalf("check: %v", err)
	}
	for _, tp := range officialtemplates.All() {
		fl, _ := tp.Files()
		if read(t, u, tp) != string(fl[tp.Dockerfile()]) {
			t.Errorf("-check changed the Dockerfile of %s", tp.Name)
		}
	}
	u.check = false
	if err := u.run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	for _, tp := range officialtemplates.All() {
		fl, _ := tp.Files()
		old := strings.Split(string(fl[tp.Dockerfile()]), "\n")
		now := strings.Split(read(t, u, tp), "\n")
		if len(old) != len(now) {
			t.Fatalf("%s: %d lines, want %d", tp.Name, len(now), len(old))
		}
		pins, _ := tp.Pins()
		changed := 0
		for i := range old {
			if old[i] == now[i] {
				continue
			}
			changed++
			name, v, _ := strings.Cut(strings.TrimPrefix(now[i], "ARG "), "=")
			if v != want[name] || v == "" {
				t.Errorf("%s: line %q", tp.Name, now[i])
			}
		}
		if changed != len(pins) || changed == 0 {
			t.Errorf("%s: %d lines changed, %d pins", tp.Name, changed, len(pins))
		}
	}
	if !strings.Contains(out.String(), "CODEX_INTEGRITY_ARM64 is new: "+want["CODEX_INTEGRITY_ARM64"]+"\n") {
		t.Errorf("output %q", out)
	}
}

// Only the named templates change.
func TestUpdateNamed(t *testing.T) {
	u, _, _ := setup(t)
	if err := u.run(context.Background(), []string{"nope"}); err == nil {
		t.Error("no error for a template that does not exist")
	}
	if err := u.run(context.Background(), []string{"kiro"}); err != nil {
		t.Fatal(err)
	}
	for _, tp := range officialtemplates.All() {
		fl, _ := tp.Files()
		if same := read(t, u, tp) == string(fl[tp.Dockerfile()]); same == (tp.Name == "kiro") {
			t.Errorf("%s: same %v", tp.Name, same)
		}
	}
}

func TestUpdateErrors(t *testing.T) {
	tp, _ := officialtemplates.Lookup("copilot")
	pins, err := tp.Pins()
	if err != nil {
		t.Fatal(err)
	}
	var main, dep officialtemplates.Pin
	for _, p := range pins {
		switch {
		case p.Parent == "":
			main = p
		case p.Package == "detect-libc":
			dep = p
		}
	}
	for name, tc := range map[string]struct {
		change func(f *fakeVendors, m, d manifest)
		want   string
	}{
		"no version": {func(f *fakeVendors, _, _ manifest) { delete(f.answers, registry+"/"+dep.Package+"/"+dep.Version) }, "sent the HTTP status 404"},
		"no JSON":    {func(f *fakeVendors, _, _ manifest) { f.answers[registry+"/"+dep.Package+"/"+dep.Version] = []byte("x") }, "detect-libc " + dep.Version + ": read the metadata"},
		"no SHA-512": {func(f *fakeVendors, _, d manifest) { d.Dist.Integrity = "sha1-x"; f.set(dep, d) }, "no sha512 value"},
		"two values": {func(f *fakeVendors, _, d manifest) { d.Dist.Integrity += "\nRUN x"; f.set(dep, d) }, "no sha512 value"},
		"other host": {func(f *fakeVendors, _, d manifest) { d.Dist.Tarball = "https://x.example.com/a.tgz"; f.set(dep, d) }, "has the archive of detect-libc"},
		"other version": {func(f *fakeVendors, m, _ manifest) { m.OptionalDependencies["detect-libc"] = "^99.0.0"; f.set(main, m) },
			"needs detect-libc ^99.0.0: the template has the version " + dep.Version + ": change the version in the Dockerfile"},
		"other range": {func(f *fakeVendors, m, _ manifest) { m.OptionalDependencies["detect-libc"] = ">=1 <3"; f.set(main, m) }, "this version range is not known"},
		"other package": {func(f *fakeVendors, m, _ manifest) {
			m.OptionalDependencies["detect-libc"] = "npm:other@" + dep.Version
			f.set(main, m)
		}, "change the recipe"},
		"not needed": {func(f *fakeVendors, m, _ manifest) { delete(m.OptionalDependencies, "detect-libc"); f.set(main, m) }, "no package needs detect-libc any more: change"},
	} {
		t.Run(name, func(t *testing.T) {
			u, _, want := setup(t)
			f := u.client.Transport.(*fakeVendors)
			var m, d manifest
			for p, v := range map[*manifest]officialtemplates.Pin{&m: main, &d: dep} {
				if err := json.Unmarshal(f.answers[registry+"/"+v.Package+"/"+v.Version], p); err != nil {
					t.Fatal(err)
				}
			}
			tc.change(f, m, d)
			err := u.run(context.Background(), []string{"copilot"})
			if err == nil || !strings.HasPrefix(err.Error(), "copilot: ") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if strings.Contains(read(t, u, tp), want[dep.Arg]) {
				t.Error("the Dockerfile changed")
			}
		})
	}
}

func TestSetArg(t *testing.T) {
	const df = "ARG A=1\nARG AB=2\nRUN echo ARG A=3\n"
	if got, err := setArg(df, "A", "$1"); err != nil || got != "ARG A=$1\nARG AB=2\nRUN echo ARG A=3\n" {
		t.Errorf("setArg = %q, %v", got, err)
	}
	for _, text := range []string{"ARG B=1\n", "ARG A=1\nARG A=2\n"} {
		if _, err := setArg(text, "A", "x"); err == nil {
			t.Errorf("setArg of %q: no error", text)
		}
	}
}
