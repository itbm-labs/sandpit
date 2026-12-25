package officialtemplates

import (
	"crypto/sha512"
	"encoding/base64"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// testRelease returns the pinned release of tp with the version v and new
// checksums, as the npm registry gives them for a new version.
func testRelease(t *testing.T, tp Template, v string) Release {
	t.Helper()
	r, err := tp.Release()
	if err != nil {
		t.Fatal(err)
	}
	for k, old := range r.Args {
		sum := sha512.Sum512([]byte(k + v))
		switch {
		case old == r.Version:
			r.Args[k] = v
		case strings.HasPrefix(old, "sha512-"):
			r.Args[k] = "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
		case strings.Contains(k, "_SHA512"):
			r.Args[k] = strings.Repeat("0a", 64)
		case strings.Contains(k, "_SHA256"):
			r.Args[k] = strings.Repeat("0a", 32)
		}
	}
	r.Version = v
	return r
}

// The pinned release has the values of the Dockerfile, and it gives the
// same template.
func TestReleasePinned(t *testing.T) {
	const base = "example.com/base:1"
	for _, tp := range All() {
		fl, err := tp.Files()
		if err != nil {
			t.Fatal(err)
		}
		d, err := parseDockerfile(string(fl[tp.Dockerfile()]), nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := tp.Release()
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(r.Args, d.args) || r.Version == "" {
			t.Errorf("%s: version %q, arguments %v, want %v", tp.Name, r.Version, r.Args, d.args)
		}
		if arg, err := tp.VersionArg(); err != nil || r.Args[arg] != r.Version {
			t.Errorf("%s: VersionArg() = %q, %v", tp.Name, arg, err)
		}
		same, err := tp.With(r)
		if err != nil {
			t.Fatal(err)
		}
		a, err := tp.Ref(base)
		if err != nil {
			t.Fatal(err)
		}
		if b, err := same.Ref(base); err != nil || a != b {
			t.Errorf("%s: the pinned release gives the name %s, want %s (%v)", tp.Name, b, a, err)
		}
	}
}

// Another release changes the downloads, the version label and the name of
// the template, and nothing else.
func TestReleaseWith(t *testing.T) {
	const base = "example.com/base:1"
	for _, tp := range All() {
		v := "9.8.7"
		if tp.Name == "docker-agent" {
			v = "v9.8.7"
		}
		r := testRelease(t, tp, v)
		other, err := tp.With(r)
		if tp.Fixed {
			if err == nil {
				t.Errorf("%s: no error for the version %s of an agent with one version", tp.Name, v)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if got, err := other.Release(); err != nil || !reflect.DeepEqual(got, r) {
			t.Errorf("%s: release %+v (%v), want %+v", tp.Name, got, err, r)
		}
		a, _ := tp.Ref(base)
		b, err := other.Ref(base)
		if err != nil || a == b {
			t.Errorf("%s: names %s and %s (%v)", tp.Name, a, b, err)
		}
		if p, err := other.Pinned().Ref(base); err != nil || p != a {
			t.Errorf("%s: Pinned gives %s (%v), want %s", tp.Name, p, err, a)
		}
		for _, p := range Platforms() {
			old, err := tp.Layer(p)
			if err != nil {
				t.Fatal(err)
			}
			l, err := other.Layer(p)
			if err != nil {
				t.Fatal(err)
			}
			if got := l.Config.Labels["io.sandpit.agent.version"]; got != v {
				t.Errorf("%s: version label %q", tp.Name, got)
			}
			if !strings.Contains(l.Downloads[0].URL, v) || l.Downloads[0].Digest == old.Downloads[0].Digest {
				t.Errorf("%s: download %+v", tp.Name, l.Downloads[0])
			}
			if !reflect.DeepEqual(l.Files, old.Files) || !reflect.DeepEqual(l.Links, old.Links) || len(l.Downloads) != len(old.Downloads) {
				t.Errorf("%s: the files, the links or the number of downloads changed", tp.Name)
			}
		}
	}
}

func TestReleaseErrors(t *testing.T) {
	tp, _ := Lookup("copilot")
	for name, change := range map[string]func(r *Release){
		"no version":          func(r *Release) { r.Version = "" },
		"path in the version": func(r *Release) { r.Version = "1.0.0/../x"; r.Args["COPILOT_VERSION"] = r.Version },
		"other version":       func(r *Release) { r.Version = "9.9.9" },
		"wrong prefix":        func(r *Release) { r.Version = "v9.8.7"; r.Args["COPILOT_VERSION"] = r.Version },
		"no checksum":         func(r *Release) { delete(r.Args, "COPILOT_INTEGRITY_ARM64") },
		"bad checksum":        func(r *Release) { r.Args["COPILOT_INTEGRITY_ARM64"] = "sha512-x" },
		"unknown argument":    func(r *Release) { r.Args["BASE_IMAGE"] = "example.com/x:1" },
		"dependency version":  func(r *Release) { r.Args["COPILOT_DETECT_LIBC"] = "../../evil" },
		"dependency space":    func(r *Release) { r.Args["COPILOT_DETECT_LIBC"] = "1.0.0 x" },
	} {
		r := testRelease(t, tp, "9.8.7")
		change(&r)
		if out, err := tp.With(r); err == nil {
			t.Errorf("%s: %+v, no error", name, out)
		}
	}
	if _, err := tp.With(testRelease(t, tp, "9.8.7")); err != nil {
		t.Error(err)
	}
}

func TestReleaseNumber(t *testing.T) {
	tp, _ := Lookup("antigravity")
	for v, ok := range map[string]bool{"1234": true, "": false, "12a": false, "../1": false} {
		r := testRelease(t, tp, "9.8.7")
		r.Args["ANTIGRAVITY_CLI_BUILD"] = v
		if _, err := tp.With(r); (err == nil) != ok {
			t.Errorf("build %q: %v", v, err)
		}
	}
}

// An agent with one version accepts only this version.
func TestParseVersionFixed(t *testing.T) {
	n := 0
	for _, tp := range All() {
		if !tp.Fixed {
			continue
		}
		n++
		r, err := tp.Release()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := tp.ParseVersion(r.Version); err != nil || got != r.Version {
			t.Errorf("%s: ParseVersion(%q) = %q, %v", tp.Name, r.Version, got, err)
		}
		if got, err := tp.ParseVersion("9.8.7"); err == nil || !strings.Contains(err.Error(), "only the version "+r.Version) {
			t.Errorf("%s: ParseVersion gives %q, %v", tp.Name, got, err)
		}
	}
	if n == 0 {
		t.Error("no agent with one version")
	}
}

func TestParseVersion(t *testing.T) {
	claude, _ := Lookup("claude-code")
	docker, _ := Lookup("docker-agent")
	for in, want := range map[string][2]string{
		"1.2.3":                  {"1.2.3", "v1.2.3"},
		"v1.2.3":                 {"1.2.3", "v1.2.3"},
		"1.2.3-beta.1":           {"1.2.3-beta.1", "v1.2.3-beta.1"},
		"":                       {},
		"latest":                 {},
		"1.2":                    {},
		"01.2.3":                 {},
		"1.2.3 ":                 {},
		"1.2.3-":                 {},
		"1.2.3-a..b":             {},
		"1.2.3+build":            {},
		"1.2.3-a/b":              {},
		"1.2.3\n":                {},
		"1.2.99999999999999":     {},
		"1.2.3-" + longText(100): {},
	} {
		for i, tp := range []Template{claude, docker} {
			got, err := tp.ParseVersion(in)
			if got != want[i] || (err == nil) != (want[i] != "") {
				t.Errorf("%s: ParseVersion(%q) = %q, %v; want %q", tp.Name, in, got, err, want[i])
			}
		}
	}
}

func longText(n int) string { return strings.Repeat("a", n) }

func TestCompareVersions(t *testing.T) {
	order := []string{"no version", "0.0.1", "0.9.10", "1.0.0-1", "1.0.0-2", "1.0.0-10", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-beta", "1.0.0", "1.0.1", "1.2.0", "1.10.0", "2.0.0"}
	shuffled := slices.Clone(order)
	slices.Reverse(shuffled)
	slices.SortFunc(shuffled, CompareVersions)
	if !slices.Equal(shuffled, order) {
		t.Errorf("order %q", shuffled)
	}
	if c := CompareVersions("v1.2.3", "1.2.3"); c != 0 {
		t.Errorf("v1.2.3 and 1.2.3: %d", c)
	}
}

func TestSatisfies(t *testing.T) {
	for _, tc := range []struct {
		version, need string
		want, bad     bool
	}{
		{"1.2.3", "1.2.3", true, false},
		{"1.2.4", "1.2.3", false, false},
		{"0.172.0-linux-x64", "0.172.0-linux-x64", true, false},
		{"0.172.0-linux-x64", "0.172.0-linux-arm64", false, false},
		{"1.2.3", "^1.2.3", true, false},
		{"1.9.0", "^1.2.3", true, false},
		{"1.2.2", "^1.2.3", false, false},
		{"1.1.9", "^1.2.3", false, false},
		{"2.0.0", "^1.2.3", false, false},
		{"0.2.9", "^0.2.3", true, false},
		{"0.3.0", "^0.2.3", false, false},
		{"0.0.4", "^0.0.3", false, false},
		{"0.0.3", "^0.0.3", true, false},
		{"1.2.9", "~1.2.3", true, false},
		{"1.3.0", "~1.2.3", false, false},
		{"1.2.4-rc.1", "^1.2.3", false, false},
		{"1.2.3", "*", false, true},
		{"1.2.3", "^1.2", false, true},
		{"1.2.3", ">=1.0.0", false, true},
		{"1.2.3", "v1.2.3", false, true},
	} {
		got, err := Satisfies(tc.version, tc.need)
		if got != tc.want || (err != nil) != tc.bad {
			t.Errorf("Satisfies(%q, %q) = %v, %v", tc.version, tc.need, got, err)
		}
	}
	for need, want := range map[string]string{"1.2.3": "1.2.3", "^2.1.2": "2.1.2", "~0.1.0": "0.1.0", "^~1.2.3": "", "*": "", ">=1.2.3": "", "^1": "", "v1.2.3": ""} {
		if got, err := LowestVersion(need); got != want || (err == nil) != (want != "") {
			t.Errorf("LowestVersion(%q) = %q, %v; want %q", need, got, err, want)
		}
	}
}
