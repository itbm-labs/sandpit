package agentversions

import (
	"encoding/json"
	"strings"
	"testing"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The metadata of a vendor never gives a release that With does not accept,
// and never an unsafe value.
func FuzzManifest(f *testing.F) {
	const pkg = "@github/copilot"
	valid := `{"name":"@github/copilot","version":"9.9.9","dist":{"integrity":"sha512-` + strings.Repeat("A", 86) + `==","tarball":"x"},"dependencies":{"detect-libc":"^2.1.2"},"optionalDependencies":{"@github/copilot-linux-x64":"9.9.9","@github/copilot-linux-arm64":"npm:x@9.9.9"}}`
	f.Add([]byte(valid))
	f.Add([]byte(`{"name":"@github/copilot","dependencies":null}`))
	f.Add([]byte(`[]`))
	tp := template(f, "copilot")
	pins, err := tp.PinsWith(map[string]string{"COPILOT_VERSION": "9.9.9"})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := parseManifest(b, pkg)
		if err != nil {
			return
		}
		if m.Name != pkg || !integrityValue.MatchString(m.Dist.Integrity) {
			t.Fatalf("manifest %+v", m)
		}
		args := dependencyVersions(pins, m)
		for _, v := range args {
			if _, err := tp.ParseVersion(v); err != nil {
				t.Fatalf("the version %q of a dependency", v)
			}
		}
		manifests := make([]*manifest, len(pins))
		for i, p := range pins {
			if p.Parent == "" {
				manifests[i] = m
			} else {
				manifests[i] = &manifest{}
			}
		}
		if checkDependencies(pins, manifests) != nil {
			return
		}
		for _, p := range pins {
			if need, ok := m.need(p.Dependency); p.Parent != "" && (!ok || checkVersion(p, need) != nil) {
				t.Fatalf("%s %q", p.Dependency, need)
			}
		}
	})
}

func FuzzGitHubRelease(f *testing.F) {
	tp := template(f, "docker-agent")
	pins, err := versionPins(tp, "v9.9.9")
	if err != nil {
		f.Fatal(err)
	}
	var r githubRelease
	for _, p := range pins {
		r.Assets = append(r.Assets, struct {
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
		}{p.URL, "sha256:" + strings.Repeat("0a", 32)})
	}
	valid, err := json.Marshal(r)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid)
	f.Add([]byte(`{"assets":[{"digest":null}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		var r githubRelease
		if json.Unmarshal(b, &r) != nil {
			return
		}
		args, err := r.sums(pins)
		if err != nil {
			return
		}
		args["DOCKER_AGENT_VERSION"] = "v9.9.9"
		if _, err := tp.With(officialtemplates.Release{Version: "v9.9.9", Args: args}); err != nil {
			t.Fatal(err)
		}
	})
}

func FuzzChecksum(f *testing.F) {
	f.Add([]byte(strings.Repeat("0a", 32)))
	f.Add([]byte(strings.Repeat("0a", 32) + "  kirocli-x86_64-linux.tar.gz\n"))
	f.Add([]byte("<html>"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if v, err := parseChecksum(b); err == nil && !sha256Value.MatchString(v) {
			t.Fatalf("checksum %q", v)
		}
	})
}

// A damaged record never gives a template that is not valid.
func FuzzRecord(f *testing.F) {
	tp := template(f, "kiro")
	r, err := tp.Release()
	if err != nil {
		f.Fatal(err)
	}
	valid, err := json.Marshal(recordFile{Version: 1, Agents: map[string]*agentRecord{"kiro": {Latest: "1.2.3", Releases: []recordedRelease{{Release: r}}}}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid)
	f.Add([]byte(`{"version":1,"agents":{"kiro":null}}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		rf, err := parseRecord(b)
		if err != nil {
			return
		}
		v := &Versions{agents: rf.Agents}
		for _, tp := range officialtemplates.All() {
			if latest, _ := v.Known(tp); latest != "" {
				if got, err := tp.ParseVersion(latest); err != nil || got != latest {
					t.Fatalf("newest version %q", latest)
				}
			}
			for _, o := range v.All(tp) {
				if _, err := o.Layer(officialtemplates.Platforms()[0]); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}
