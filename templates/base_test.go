package officialtemplates

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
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
	if b, ok := BaseByRef(image); !ok || b.Name != BaseFull || BuilderImage("") != image {
		t.Errorf("BaseByRef = %+v, %v; BuilderImage = %q", b, ok, BuilderImage(""))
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
