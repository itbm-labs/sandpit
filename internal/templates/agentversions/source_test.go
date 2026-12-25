package agentversions

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	"github.com/itbm-labs/sandpit/internal/templates/agentversions/versionstest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

func template(t testing.TB, name string) officialtemplates.Template {
	t.Helper()
	tp, ok := officialtemplates.Lookup(name)
	if !ok {
		t.Fatalf("no template %s", name)
	}
	return tp
}

// newVersion returns a version of tp that is newer than the pinned one.
func newVersion(t testing.TB, tp officialtemplates.Template) string {
	t.Helper()
	v, err := tp.ParseVersion("99.1.2")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func wantReason(t *testing.T, err error, r Reason, text string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Reason != r || !strings.Contains(err.Error(), text) {
		t.Fatalf("error %v, want the reason %d and %q", err, r, text)
	}
}

func TestSource(t *testing.T) {
	for _, tp := range officialtemplates.All() {
		t.Run(tp.Name, func(t *testing.T) {
			reg := versionstest.New(t)
			src := NewSource(agentlayer.New(reg))
			if tp.Fixed {
				_, err := src.Latest(t.Context(), tp)
				wantReason(t, err, ReasonUnsupported, "comes with a new version of Sandpit")
				_, err = src.Release(t.Context(), tp, "99.1.2", nil)
				wantReason(t, err, ReasonUnsupported, "comes with a new version of Sandpit")
				if got := reg.Requests(); len(got) != 0 {
					t.Errorf("requests %q", got)
				}
				return
			}
			v := newVersion(t, tp)
			want := reg.Add(tp, v)
			reg.SetLatest(tp, v)
			if got, err := src.Latest(t.Context(), tp); err != nil || got != v {
				t.Fatalf("Latest() = %q, %v, want %q", got, err, v)
			}
			got, err := src.Release(t.Context(), tp, v, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Version != v || !maps.Equal(got.Args, want.Args) {
				t.Errorf("Release() = %v, want %v", got, want)
			}
			// The pinned version has the checksums of the Dockerfile.
			pinned, err := tp.Release()
			if err != nil {
				t.Fatal(err)
			}
			reg.Add(tp, pinned.Version)
			if tp.Name == "antigravity" {
				// The vendor has only the newest version.
				reg.SetLatest(tp, pinned.Version)
			}
			if got, err = src.Release(t.Context(), tp, pinned.Version, nil); err != nil || !maps.Equal(got.Args, pinned.Args) {
				t.Errorf("the pinned version: %v, %v, want %v", got, err, pinned)
			}
			// A version that the vendor does not have.
			missing, _ := tp.ParseVersion("98.0.0")
			_, err = src.Release(t.Context(), tp, missing, nil)
			wantReason(t, err, ReasonNotFound, "the vendor has no version "+missing+" of "+tp.Agent)
			// The vendor cannot change the files of a version that this
			// computer used.
			first := got
			reg.Add(tp, v)
			reg.SetLatest(tp, v)
			pins, _ := tp.PinsWith(want.Args)
			known := officialtemplates.Release{Version: v, Args: maps.Clone(want.Args)}
			for _, p := range pins {
				if p.Parent == "" {
					known.Args[p.Arg] = first.Args[p.Arg]
				}
			}
			_, err = src.Release(t.Context(), tp, v, []officialtemplates.Release{known})
			wantReason(t, err, ReasonChanged, "the vendor changed the files of "+tp.Agent+" "+v)
		})
	}
}

// Kiro answers the status 403 for a version that does not exist.
func TestKiroNoVersion(t *testing.T) {
	tp := template(t, "kiro")
	reg := versionstest.New(t)
	pins, err := tp.PinsWith(map[string]string{"KIRO_CLI_VERSION": "9.9.9"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pins {
		reg.Set(p.URL+".sha256", http.StatusForbidden, "")
	}
	_, err = NewSource(agentlayer.New(reg)).Release(t.Context(), tp, "9.9.9", nil)
	wantReason(t, err, ReasonNotFound, "HTTP status 403")
}

func TestAntigravityErrors(t *testing.T) {
	tp := template(t, "antigravity")
	manifest := versionstest.LatestURL(t, tp)
	const v = "99.1.2"
	for name, tc := range map[string]struct {
		change func(body string) string
		reason Reason
		want   string
	}{
		"no JSON":       {func(string) string { return "x" }, ReasonMetadata, "read the version list"},
		"newer version": {func(b string) string { return strings.Replace(b, `"version":"99.1.2"`, `"version":"99.1.3"`, 1) }, ReasonNotFound, `only the newest version, "99.1.3"`},
		"no checksum":   {func(b string) string { return strings.Replace(b, `"sha512":"`, `"sha512":"x`, 1) }, ReasonMetadata, "no SHA-512 value"},
		"another URL":   {func(b string) string { return strings.Replace(b, "99.1.2-1234/", "99.1.2/", 1) }, ReasonUnsupported, "the archive has the URL"},
		"another host":  {func(b string) string { return strings.Replace(b, "storage.googleapis.com", "example.com", 1) }, ReasonUnsupported, "the manifests do not have the file"},
	} {
		t.Run(name, func(t *testing.T) {
			reg := versionstest.New(t)
			reg.Add(tp, v)
			reg.SetLatest(tp, v)
			body := reg.Body(manifest)
			if tc.change(body) == body {
				t.Fatalf("no change of %s", body)
			}
			reg.Set(manifest, 200, tc.change(body))
			_, err := NewSource(agentlayer.New(reg)).Release(t.Context(), tp, v, nil)
			wantReason(t, err, tc.reason, tc.want)
		})
	}
}

func TestSourceErrors(t *testing.T) {
	const v = "99.1.2"
	for name, tc := range map[string]struct {
		template string
		change   func(reg *versionstest.Registry, tp officialtemplates.Template)
		reason   Reason
		want     string
	}{
		"no JSON": {"claude-code", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Set(versionstest.ManifestURL("@anthropic-ai/claude-code", v), 200, "<html>Sign in</html>")
		}, ReasonMetadata, "read the metadata"},
		"a wrong type": {"claude-code", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Set(versionstest.ManifestURL("@anthropic-ai/claude-code", v), 200, `{"dependencies":["x"]}`)
		}, ReasonMetadata, "read the metadata"},
		"another package": {"claude-code", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Set(versionstest.ManifestURL("@anthropic-ai/claude-code", v), 200, `{"name":"evil"}`)
		}, ReasonMetadata, `is for the package "evil"`},
		"another version": {"claude-code", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			b := reg.Body(versionstest.ManifestURL("@anthropic-ai/claude-code", v))
			reg.Set(versionstest.ManifestURL("@anthropic-ai/claude-code", v), 200, strings.Replace(b, `"version":"99.1.2"`, `"version":"98.0.0"`, 1))
		}, ReasonMetadata, `has the version "98.0.0"`},
		"no SHA-512": {"claude-code", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Change("@anthropic-ai/claude-code-linux-arm64", v, func(m *versionstest.Manifest) { m.Dist.Integrity = "sha1-x" })
		}, ReasonMetadata, "no sha512 value"},
		"two values": {"claude-code", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Change("@anthropic-ai/claude-code", v, func(m *versionstest.Manifest) { m.Dist.Integrity += " " + m.Dist.Integrity })
		}, ReasonMetadata, "no sha512 value"},
		"another host": {"claude-code", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Change("@anthropic-ai/claude-code", v, func(m *versionstest.Manifest) { m.Dist.Tarball = "https://x.example.com/a.tgz" })
		}, ReasonMetadata, "has the archive of @anthropic-ai/claude-code"},
		"no native package any more": {"claude-code", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Change("@anthropic-ai/claude-code", v, func(m *versionstest.Manifest) {
				delete(m.OptionalDependencies, "@anthropic-ai/claude-code-linux-arm64")
			})
		}, ReasonUnsupported, "no package needs @anthropic-ai/claude-code-linux-arm64 any more"},
		"a new dependency": {"claude-code", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Change("@anthropic-ai/claude-code", v, func(m *versionstest.Manifest) { m.Dependencies = map[string]string{"left-pad": "^1.0.0"} })
		}, ReasonUnsupported, `needs the package "left-pad", which the template does not have`},
		"a dependency of a dependency": {"copilot", func(reg *versionstest.Registry, tp officialtemplates.Template) {
			r, _ := tp.Release()
			reg.Change("detect-libc", r.Args["COPILOT_DETECT_LIBC"], func(m *versionstest.Manifest) { m.Dependencies = map[string]string{"x": "1.0.0"} })
		}, ReasonUnsupported, `needs the package "x"`},
		"an unknown range": {"copilot", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Change("@github/copilot", v, func(m *versionstest.Manifest) { m.OptionalDependencies["detect-libc"] = ">=1 <3" })
		}, ReasonUnsupported, "this version range is not known"},
		"another alias": {"codex", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Change("@openai/codex", v, func(m *versionstest.Manifest) {
				m.OptionalDependencies["@openai/codex-linux-x64"] = "npm:@evil/codex@" + v + "-linux-x64"
			})
		}, ReasonUnsupported, "the template has the package @openai/codex"},
		"a dependency with no metadata": {"codex", func(reg *versionstest.Registry, _ officialtemplates.Template) {
			reg.Set(versionstest.ManifestURL("@openai/codex", v+"-linux-x64"), 404, "")
		}, 0, "cannot download the metadata of @openai/codex 99.1.2-linux-x64"},
		"no checksum": {"kiro", func(reg *versionstest.Registry, tp officialtemplates.Template) {
			pins, _ := tp.PinsWith(map[string]string{"KIRO_CLI_VERSION": v})
			reg.Set(pins[0].URL+".sha256", 200, "<html>")
		}, ReasonMetadata, "no SHA-256 value"},
		"a changed file": {"copilot", func(reg *versionstest.Registry, tp officialtemplates.Template) {
			r, _ := tp.Release()
			reg.Change("detect-libc", r.Args["COPILOT_DETECT_LIBC"], func(m *versionstest.Manifest) {
				m.Dist.Integrity = "sha512-" + strings.Repeat("A", 86) + "=="
			})
		}, ReasonChanged, "/detect-libc-"},
	} {
		t.Run(name, func(t *testing.T) {
			tp := template(t, tc.template)
			reg := versionstest.New(t)
			reg.Add(tp, v)
			tc.change(reg, tp)
			_, err := NewSource(agentlayer.New(reg)).Release(t.Context(), tp, v, nil)
			if tc.reason == 0 {
				var e *agentlayer.Error
				if !errors.As(err, &e) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error %v, want %q", err, tc.want)
				}
				return
			}
			wantReason(t, err, tc.reason, tc.want)
			if !strings.Contains(err.Error(), tp.Agent+" "+v) {
				t.Errorf("the error does not name the version: %v", err)
			}
		})
	}
}

func TestDockerAgentErrors(t *testing.T) {
	tp := template(t, "docker-agent")
	const url = "https://api.github.com/repos/docker/docker-agent/releases/tags/v99.1.2"
	for name, tc := range map[string]struct {
		change func(body string) string
		reason Reason
		want   string
	}{
		"no JSON":     {func(string) string { return "x" }, ReasonMetadata, "read the release"},
		"another tag": {func(b string) string { return strings.Replace(b, `"tag_name":"v99.1.2"`, `"tag_name":"v1.0.0"`, 1) }, ReasonMetadata, `the tag "v1.0.0"`},
		"no file":     {func(b string) string { return strings.Replace(b, "docker-agent-linux-arm64", "other", 1) }, ReasonUnsupported, "the release has no file"},
		"no digest":   {func(b string) string { return strings.Replace(b, `"sha256:`, `"md5:`, 1) }, ReasonUnsupported, "GitHub has no SHA-256 value"},
	} {
		t.Run(name, func(t *testing.T) {
			reg := versionstest.New(t)
			reg.Add(tp, "v99.1.2")
			reg.Set(url, 200, tc.change(reg.Body(url)))
			_, err := NewSource(agentlayer.New(reg)).Release(t.Context(), tp, "v99.1.2", nil)
			wantReason(t, err, tc.reason, tc.want)
		})
	}
	// GitHub limits the requests of a computer with no account.
	reg := versionstest.New(t)
	reg.Set("https://api.github.com/repos/docker/docker-agent/releases/latest", http.StatusForbidden, "{}")
	_, err := NewSource(agentlayer.New(reg)).Latest(t.Context(), tp)
	if status(err) != http.StatusForbidden {
		t.Errorf("error %v", err)
	}
}

// The newest version of a vendor goes into URLs and file names.
func TestLatestBadVersion(t *testing.T) {
	for _, v := range []string{"", "latest", "1.2", "1.2.3/../../x", "1.2.3?x", strings.Repeat("1", 300), "1.2.3\n"} {
		for _, tp := range officialtemplates.All() {
			if tp.Fixed {
				continue
			}
			reg := versionstest.New(t)
			m := versionstest.Manifest{Name: "x", Version: v}
			m.Dist.Integrity = "sha512-" + strings.Repeat("A", 86) + "=="
			body := versionstest.JSON(t, m)
			if pins, _ := tp.Pins(); pins[0].Package != "" {
				m.Name = pins[0].Package
				body = versionstest.JSON(t, m)
			}
			if tp.Name == "docker-agent" {
				body = versionstest.JSON(t, map[string]string{"tag_name": v})
			}
			reg.Set(versionstest.LatestURL(t, tp), 200, body)
			got, err := NewSource(agentlayer.New(reg)).Latest(t.Context(), tp)
			if err == nil {
				t.Errorf("%s: the version %q gives %q", tp.Name, v, got)
				continue
			}
			wantReason(t, err, ReasonMetadata, "is not a version")
			if len(err.Error()) > 300 {
				t.Errorf("a long error: %v", err)
			}
		}
	}
}

// A dependency with its own versions keeps the version of the template when
// the new version of the agent accepts it. Otherwise it gets the lowest
// accepted version.
func TestDependencyVersion(t *testing.T) {
	const v = "99.1.2"
	tp := template(t, "copilot")
	pinned, err := tp.Release()
	if err != nil {
		t.Fatal(err)
	}
	old := pinned.Args["COPILOT_DETECT_LIBC"]
	for need, want := range map[string]string{
		"^" + old:                 old,
		old:                       old,
		"~98.7.6":                 "98.7.6",
		"npm:detect-libc@^98.7.6": "98.7.6",
	} {
		reg := versionstest.New(t)
		reg.Add(tp, v)
		reg.Change("@github/copilot", v, func(m *versionstest.Manifest) { m.OptionalDependencies["detect-libc"] = need })
		m := versionstest.Manifest{Name: "detect-libc", Version: "98.7.6"}
		m.Dist.Integrity = "sha512-" + strings.Repeat("A", 86) + "=="
		m.Dist.Tarball = officialtemplates.NPMTarball(m.Name, m.Version)
		reg.SetManifest(m)
		r, err := NewSource(agentlayer.New(reg)).Release(t.Context(), tp, v, nil)
		if err != nil {
			t.Errorf("%s: %v", need, err)
			continue
		}
		if got := r.Args["COPILOT_DETECT_LIBC"]; got != want {
			t.Errorf("%s: version %q, want %q", need, got, want)
		}
		if want == old != (r.Args["COPILOT_DETECT_LIBC_INTEGRITY"] == pinned.Args["COPILOT_DETECT_LIBC_INTEGRITY"]) {
			t.Errorf("%s: the checksum is %q", need, r.Args["COPILOT_DETECT_LIBC_INTEGRITY"])
		}
	}
}

func TestSourceCancel(t *testing.T) {
	tp := template(t, "claude-code")
	reg := versionstest.New(t)
	reg.Add(tp, "99.1.2")
	defer reg.Hold()()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := NewSource(agentlayer.New(reg)).Release(ctx, tp, "99.1.2", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v", err)
	}
}

// The real vendors give the pinned checksums, and a newest version that
// Sandpit can use.
func TestSourceNetwork(t *testing.T) {
	if testing.Short() || os.Getenv("SANDPIT_TEST_NETWORK") != "1" {
		t.Skip("set SANDPIT_TEST_NETWORK=1 to ask the vendors")
	}
	src := NewSource(agentlayer.New(nil))
	for _, tp := range officialtemplates.All() {
		t.Run(tp.Name, func(t *testing.T) {
			pinned, err := tp.Release()
			if err != nil {
				t.Fatal(err)
			}
			latest, err := src.Latest(t.Context(), tp)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range slices.Compact([]string{pinned.Version, latest}) {
				r, err := src.Release(t.Context(), tp, v, nil)
				if err != nil {
					t.Errorf("%s: %v", v, err)
					continue
				}
				t.Logf("%s: %v", v, r.Args)
				if v == pinned.Version && !maps.Equal(r.Args, pinned.Args) {
					t.Errorf("the vendor has %v, and the Dockerfile has %v", r.Args, pinned.Args)
				}
			}
		})
	}
}
