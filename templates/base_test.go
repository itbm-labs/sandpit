package officialtemplates

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// testDigests returns a value of defaultBaseDigests. Each digest is
// different.
func testDigests() string {
	var out []string
	i := byte('0')
	for _, n := range baseNames {
		for _, a := range baseArchs {
			out = append(out, n+"/"+a+"=sha256:"+strings.Repeat(string(i), 64))
			i++
		}
	}
	return strings.Join(out, ",")
}

func replaceBases(t *testing.T, image, digests string) {
	t.Helper()
	restore, err := ReplaceBases(image, digests)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
}

func TestBases(t *testing.T) {
	var refs []string
	for _, b := range Bases() {
		refs = append(refs, b.Name+" "+b.Ref)
		if got, ok := LookupBase(" " + b.Name + " "); !ok || got.Ref != b.Ref {
			t.Errorf("LookupBase(%s) = %+v, %v", b.Name, got, ok)
		}
		if got, ok := BaseByRef(b.Ref); !ok || got.Name != b.Name {
			t.Errorf("BaseByRef(%s) = %+v, %v", b.Ref, got, ok)
		}
		if n, err := NormaliseBase(b.Name); err != nil || n != b.Ref || BaseImage(" "+b.Name) != b.Ref {
			t.Errorf("NormaliseBase(%s) = %q, %v; BaseImage gives %q", b.Name, n, err, BaseImage(b.Name))
		}
		if b.Digest("amd64") != "" {
			t.Errorf("a development build has the pin %q", b.Digest("amd64"))
		}
		f, ok := b.Fallback()
		if ok != (b.Name != BaseFull) || ok && f.Name != BaseFull {
			t.Errorf("the fallback of %s is %+v, %v", b.Name, f, ok)
		}
	}
	want := []string{
		"slim ghcr.io/itbm-labs/sandpit/base:1-slim",
		"docker ghcr.io/itbm-labs/sandpit/base:1-docker",
		"full ghcr.io/itbm-labs/sandpit/base:1",
	}
	if !slices.Equal(refs, want) || !slices.Equal(BaseNames(), []string{"slim", "docker", "full"}) {
		t.Errorf("bases %q, names %q", refs, BaseNames())
	}
	// Each sandbox can run a Docker Engine with no option.
	if b, ok := BaseByRef(DefaultBaseImage()); !ok || b.Name != DefaultBase || !BaseCovers(b.Name, BaseDocker) {
		t.Errorf("the default base is %+v, %v", b, ok)
	}
	for _, n := range []string{"", "Docker", "docker:latest", "base", "1-slim"} {
		if b, ok := LookupBase(n); ok {
			t.Errorf("LookupBase(%q) = %+v", n, b)
		}
	}
	for _, r := range []string{"", "docker", "ghcr.io/itbm-labs/sandpit/base:2", "ghcr.io/itbm-labs/sandpit/base", "oci-layout:/x"} {
		if b, ok := BaseByRef(r); ok {
			t.Errorf("BaseByRef(%q) = %+v", r, b)
		}
	}
}

func TestBuilderImage(t *testing.T) {
	const docker, full = "ghcr.io/itbm-labs/sandpit/base:1-docker", "ghcr.io/itbm-labs/sandpit/base:1"
	for setting, want := range map[string]string{
		"": docker, "slim": docker, "docker": docker, "full": full,
		"ghcr.io/itbm-labs/sandpit/base:1-slim": docker,
		"registry.example.com/base:1":           "registry.example.com/base:1",
	} {
		if got := BuilderImage(setting); got != want {
			t.Errorf("BuilderImage(%q) = %q, want %q", setting, got, want)
		}
	}
}

func TestBaseCovers(t *testing.T) {
	for _, c := range []struct {
		have, want string
		ok         bool
	}{
		{"slim", "slim", true}, {"docker", "slim", true}, {"full", "docker", true}, {"full", "full", true},
		{"slim", "docker", false}, {"slim", "full", false}, {"docker", "full", false},
		{"", "full", true}, {"other", "docker", true}, {"slim", "", true},
	} {
		if got := BaseCovers(c.have, c.want); got != c.ok {
			t.Errorf("BaseCovers(%q, %q) = %v", c.have, c.want, got)
		}
	}
}

// A release pins each base template. The pins are a part of the names of
// the agent templates.
func TestBasePins(t *testing.T) {
	const image = "ghcr.io/itbm-labs/sandpit/base:1"
	before, _ := RefFor("codex", "slim")
	other, _ := RefFor("codex", "debian:13")
	replaceBases(t, image, testDigests())
	b, _ := LookupBase("docker")
	if b.Ref != image+"-docker" || b.Digest("amd64") != "sha256:"+strings.Repeat("2", 64) || b.Digest("arm64") != "sha256:"+strings.Repeat("3", 64) || b.Digest("s390x") != "" {
		t.Errorf("base %+v", b)
	}
	for _, b := range Bases() {
		if f, ok := b.Fallback(); ok {
			t.Errorf("the pinned base %s has the fallback %+v", b.Name, f)
		}
	}
	pinned, err := RefFor("codex", "slim")
	if err != nil || pinned == before || !IsCurrent(pinned, "slim") || IsCurrent(before, "slim") {
		t.Errorf("the name with a pin is %q, %v; the one with no pin is %q", pinned, err, before)
	}
	if got, _ := RefFor("codex", "debian:13"); got != other {
		t.Errorf("the pins changed the name on another base: %q, %q", got, other)
	}
}

// A packager can have only one image, with a digest.
func TestBaseOneImage(t *testing.T) {
	image := "registry.example.com/sandpit/base@sha256:" + strings.Repeat("a", 64)
	replaceBases(t, image, "")
	for _, b := range Bases() {
		if _, ok := b.Fallback(); ok || b.Ref != image {
			t.Errorf("base %+v, fallback %v", b, ok)
		}
	}
	if b, ok := BaseByRef(image); !ok || b.Name != BaseFull || DefaultBaseImage() != image || BuilderImage("") != image {
		t.Errorf("BaseByRef = %+v, %v; DefaultBaseImage = %q; BuilderImage = %q", b, ok, DefaultBaseImage(), BuilderImage(""))
	}
}

func TestMakeBasesErrors(t *testing.T) {
	const image = "registry.example.com/base:1"
	good := testDigests()
	first, rest, _ := strings.Cut(good, ",")
	for name, c := range map[string]struct{ image, digests string }{
		"no image":              {"", ""},
		"a bad image":           {"Bad/Name:1", ""},
		"a layout":              {"oci-layout:/x", ""},
		"a tag with no room":    {"registry.example.com/base:" + strings.Repeat("a", 125), ""},
		"a digest and pins":     {"registry.example.com/base@sha256:" + strings.Repeat("a", 64), good},
		"a missing pin":         {image, rest},
		"two pins of one image": {image, first + "," + good},
		"another name":          {image, strings.Replace(good, "slim/", "tiny/", 1)},
		"another architecture":  {image, strings.Replace(good, "amd64", "s390x", 1)},
		"a short digest":        {image, strings.Replace(good, "sha256:0", "sha256:", 1)},
		"a space":               {image, " " + good},
	} {
		if b, err := makeBases(c.image, c.digests); err == nil {
			t.Errorf("%s: %+v", name, b)
		}
	}
	if _, err := makeBases(image, good); err != nil {
		t.Error(err)
	}
}

// The Dockerfile makes the base templates one after the other, and each one
// has its label.
func TestBaseDockerfile(t *testing.T) {
	b, err := os.ReadFile("base/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	df := string(b)
	from := "debian"
	var stages []string
	for _, m := range regexp.MustCompile(`(?ms)^FROM (\S+) AS (\S+)$(.*?)(?:\z|^FROM )`).FindAllStringSubmatch(strings.ReplaceAll(df, "\nFROM ", "\nFROM \nFROM "), -1) {
		if !slices.Contains(baseNames, m[2]) {
			continue
		}
		stages = append(stages, m[2])
		if !strings.HasPrefix(m[1], from) {
			t.Errorf("the stage %s starts from %s, want %s", m[2], m[1], from)
		}
		from = m[2]
		if n := strings.Count(m[3], LabelBase+`="`); n != 1 || !strings.Contains(m[3], LabelBase+`="`+m[2]+`"`) {
			t.Errorf("the stage %s has %d labels %s", m[2], n, LabelBase)
		}
	}
	if !slices.Equal(stages, baseNames) {
		t.Errorf("stages %q, want %q", stages, baseNames)
	}
}

// TestReleasePins checks that each release build sets the pinned digests of
// the base templates. The linker ignores a -X flag with a wrong name, so a
// build with a typing error has no pins and gives no error.
func TestReleasePins(t *testing.T) {
	files := []string{"../Makefile", "../.goreleaser.yaml", "../.github/workflows/release.yml"}
	scripts, err := filepath.Glob("../packaging/*/*.sh")
	if err != nil {
		t.Fatal(err)
	}
	// A line that sets the commit of the build sets all the -X flags, or
	// starts the list of them.
	commit := regexp.MustCompile(`-X \S+/internal/version\.Commit=`)
	pin := regexp.MustCompile(`-X (github\.com/itbm-labs/sandpit|\$\(MODULE\))/templates\.defaultBaseDigests=\S*BASE_DIGESTS`)
	for _, f := range append(files, scripts...) {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		builds, pins := len(commit.FindAll(data, -1)), len(pin.FindAll(data, -1))
		// GoReleaser has spaces in its templates.
		pins += strings.Count(string(data), "-X github.com/itbm-labs/sandpit/templates.defaultBaseDigests={{ .Env.BASE_DIGESTS }}")
		if builds != pins {
			t.Errorf("%s: %d builds set the version and %d builds set templates.defaultBaseDigests to BASE_DIGESTS", f, builds, pins)
		}
		if slices.Contains(files, f) && builds == 0 {
			t.Errorf("%s has no build", f)
		}
	}
}

// TestDryRunPins checks that scripts/release-dry-run.sh finds the pinned
// digests in a program of a published release, to build it again.
func TestDryRunPins(t *testing.T) {
	data, err := os.ReadFile("../scripts/release-dry-run.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^base='(.*)'\npinned_bases="(.*)"$`).FindStringSubmatch(string(data))
	if m == nil {
		t.Fatal("the script has no pattern for the digests")
	}
	re, err := regexp.CompilePOSIX(strings.ReplaceAll(m[2], "$base", m[1]))
	if err != nil {
		t.Fatal(err)
	}
	want := testDigests()
	if got := re.FindString("text of the program" + want + "\x00docker/amd64=sha256:"); got != want {
		t.Errorf("the pattern finds %q, want %q", got, want)
	}
}

// TestBaseWorkflow checks that the workflow tests, publishes and signs all
// the base templates.
func TestBaseWorkflow(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/templates.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Needs    any               `yaml:"needs"`
			RunsOn   string            `yaml:"runs-on"`
			Env      map[string]string `yaml:"env"`
			Outputs  map[string]string `yaml:"outputs"`
			Strategy struct {
				Matrix struct {
					Include []struct{ Arch, Runner string }
				}
			} `yaml:"strategy"`
			Steps []struct {
				Name string `yaml:"name"`
				Uses string `yaml:"uses"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	run := func(job, step string) string {
		for _, s := range wf.Jobs[job].Steps {
			if s.Name == step {
				return s.Run
			}
		}
		t.Errorf("the job %s has no step %q", job, step)
		return ""
	}
	if wf.Jobs["base"].Needs != "base-test" {
		t.Errorf("the job base needs %v, not base-test: it must not publish images that no test has checked", wf.Jobs["base"].Needs)
	}
	// The agents job builds the agent templates on this image.
	if got := wf.Jobs["base-index"].Outputs["digest"]; got != "${{ steps.index.outputs."+DefaultBase+" }}" {
		t.Errorf("the job base-index gives the digest %s, not the one of the default base template %s", got, DefaultBase)
	}
	// Node.js crashes at times in the emulation of QEMU.
	for name, job := range wf.Jobs {
		for _, s := range job.Steps {
			if strings.HasPrefix(s.Uses, "docker/setup-qemu-action@") {
				t.Errorf("the job %s builds in the emulation of QEMU", name)
			}
		}
	}
	for _, name := range []string{"pull-request", "base", "agents"} {
		job := wf.Jobs[name]
		var archs []string
		for _, i := range job.Strategy.Matrix.Include {
			archs = append(archs, i.Arch)
			if strings.HasSuffix(i.Runner, "-arm") != (i.Arch == "arm64") {
				t.Errorf("the job %s builds for %s on the runner %s", name, i.Arch, i.Runner)
			}
		}
		if !slices.Equal(archs, baseArchs) || job.RunsOn != "${{ matrix.runner }}" || job.Env["PLATFORMS"] != "linux/${{ matrix.arch }}" {
			t.Errorf("the job %s builds %q for %s on %s, not each of %q on its own runner", name, archs, job.Env["PLATFORMS"], job.RunsOn, baseArchs)
		}
	}
	if s := run("base-index", "Make the image indexes"); !strings.Contains(s, "for name in "+strings.Join(baseNames, " ")+"; do") ||
		!strings.Contains(s, "for arch in "+strings.Join(baseArchs, " ")+"; do") {
		t.Errorf("the job base-index does not make an index of all the images:\n%s", s)
	}
	for _, s := range []string{run("base-test", "Build"), run("base", "Build, and push if possible")} {
		if !regexp.MustCompile(`(?m)"\$@" base-slim base-docker base$`).MatchString(s) {
			t.Errorf("the build does not make all the base templates:\n%s", s)
		}
	}
	for _, b := range baseNames {
		if !strings.Contains(run("base-test", "Test the base templates"), b+"=${dir}/") {
			t.Errorf("the job base-test does not test %s", b)
		}
		if !strings.Contains(run("base-index", "Sign"), "@${"+strings.ToUpper(b)+"}") {
			t.Errorf("the job base-index does not sign %s", b)
		}
	}
}
