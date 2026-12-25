package officialtemplates

import (
	"bytes"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// diskFolders returns the template folders in this folder, except the base
// template, which the binaries do not embed.
func diskFolders(t *testing.T) []string {
	t.Helper()
	ents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() && e.Name() != "base" {
			out = append(out, e.Name())
		}
	}
	return out
}

// The table, the embedded folders and the folders on disk agree, and each
// build input is the file on disk.
func TestEmbeddedFilesMatchFolders(t *testing.T) {
	var names []string
	for _, tp := range All() {
		names = append(names, tp.Name)
	}
	if !slices.IsSorted(names) {
		t.Errorf("the table is not sorted: %q", names)
	}
	if got := diskFolders(t); !slices.Equal(got, names) {
		t.Fatalf("folders on disk %q, table %q: add the folder to the table and to the go:embed line", got, names)
	}
	bake, err := os.ReadFile("docker-bake.hcl")
	if err != nil {
		t.Fatal(err)
	}
	for _, tp := range All() {
		fl, err := tp.Files()
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][]byte{BakeFile: bake}
		err = filepath.WalkDir(tp.Name, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() == docFile {
				return err
			}
			b, err := os.ReadFile(p)
			want[path.Join("templates", filepath.ToSlash(p))] = b
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if !maps.EqualFunc(fl, want, bytes.Equal) {
			t.Errorf("%s: embedded files %q, files on disk %q", tp.Name, slices.Sorted(maps.Keys(fl)), slices.Sorted(maps.Keys(want)))
		}
		if _, ok := fl[tp.Dockerfile()]; !ok {
			t.Errorf("%s: no Dockerfile at %s", tp.Name, tp.Dockerfile())
		}
	}
}

func TestLookup(t *testing.T) {
	tp, ok := Lookup("claude-code")
	if !ok || tp.Agent != "claude" || !slices.Equal(tp.Hosts, []string{"registry.npmjs.org:443"}) {
		t.Errorf("Lookup(claude-code) = %+v, %v", tp, ok)
	}
	tp.Hosts[0] = "changed"
	if again, _ := Lookup("claude-code"); again.Hosts[0] != "registry.npmjs.org:443" {
		t.Errorf("Lookup returns the table entry, not a copy")
	}
	if tp, ok := ForAgent("kiro"); !ok || tp.Name != "kiro" || !slices.Equal(tp.Hosts, []string{"prod.download.cli.kiro.dev:443"}) {
		t.Errorf("ForAgent(kiro) = %+v, %v", tp, ok)
	}
	for _, n := range []string{"shell", "base", "", "claude-code"} {
		if _, ok := ForAgent(n); ok {
			t.Errorf("ForAgent(%q) found a template", n)
		}
	}
	if _, ok := Lookup("base"); ok {
		t.Errorf("Lookup(base) found a template")
	}
	if _, err := (Template{Name: "nope"}).Files(); err == nil {
		t.Errorf("Files of an unknown template: no error")
	}
}

// The template of Codex turns off the refresh of the model list with an API
// key. Codex sends these requests to chatgpt.com, which gets no API key
// from Sandpit, and prints an error for each of them. It also turns off the usage data.
func TestCodexModelRefresh(t *testing.T) {
	tp, _ := Lookup("codex")
	fl, err := tp.Files()
	if err != nil {
		t.Fatal(err)
	}
	if d := fl["templates/codex/config.toml"]; !regexp.MustCompile(`(?m)^\[features\]\napi_key_model_discovery = false$`).Match(d) {
		t.Errorf("config.toml does not have the option api_key_model_discovery:\n%s", d)
	}
	if d := fl["templates/codex/config.toml"]; !regexp.MustCompile(`(?m)^\[analytics\]\nenabled = false$`).Match(d) {
		t.Errorf("config.toml does not turn off the usage data:\n%s", d)
	}
	if d := fl[tp.Dockerfile()]; !regexp.MustCompile(`(?m)^COPY --chmod=0644 config\.toml /etc/codex/config\.toml$`).Match(d) {
		t.Errorf("the Dockerfile does not copy config.toml:\n%s", d)
	}
}

var refPattern = regexp.MustCompile(`^sandpit\.invalid/[a-z-]+:[0-9a-f]{12}$`)

// The derived name is stable, has the documented form, and differs for
// each template.
func TestRefStable(t *testing.T) {
	seen := map[string]string{}
	for _, tp := range All() {
		a, err := tp.Ref(DefaultBaseImage())
		if err != nil {
			t.Fatal(err)
		}
		b, err := RefFor(tp.Name, "  ghcr.io/itbm-labs/sandpit/base:1-docker ")
		if err != nil {
			t.Fatal(err)
		}
		if a != b {
			t.Errorf("%s: %q, then %q", tp.Name, a, b)
		}
		if !refPattern.MatchString(a) || !strings.HasPrefix(a, Registry+"/"+tp.Name+":") {
			t.Errorf("%s: name %q", tp.Name, a)
		}
		if o, dup := seen[a]; dup {
			t.Errorf("%s and %s have the same name %s", tp.Name, o, a)
		}
		seen[a] = tp.Name
		if !IsCurrent(a, DefaultBaseImage()) || !IsCurrent(" "+a+" ", DefaultBase) || IsCurrent(a, BaseSlim) {
			t.Errorf("%s: IsCurrent(%q) = false", tp.Name, a)
		}
	}
	// The same base in another form gives the same name.
	a, _ := RefFor("codex", "debian:13")
	b, _ := RefFor("codex", "docker.io/library/debian:13")
	if a != b {
		t.Errorf("debian:13 gives %q, docker.io/library/debian:13 gives %q", a, b)
	}
}

// A change of any input gives a new name.
func TestRefChanges(t *testing.T) {
	tp, _ := Lookup("claude-code")
	fl, err := tp.Files()
	if err != nil {
		t.Fatal(err)
	}
	base := "ghcr.io/itbm-labs/sandpit/base:1-docker"
	layers, err := layerHash(tp, fl)
	if err != nil {
		t.Fatal(err)
	}
	orig := derive(tp.Name, base, layers, fl)
	if want, _ := tp.Ref(DefaultBaseImage()); orig != want {
		t.Fatalf("derive = %q, Ref = %q", orig, want)
	}
	changes := map[string]func(map[string][]byte) (string, string){
		"base reference": func(m map[string][]byte) (string, string) { return tp.Name, "ghcr.io/itbm-labs/sandpit/base:2" },
		"slim base":      func(m map[string][]byte) (string, string) { return tp.Name, "slim" },
		"full base":      func(m map[string][]byte) (string, string) { return tp.Name, "full" },
		"base digest": func(m map[string][]byte) (string, string) {
			return tp.Name, "ghcr.io/itbm-labs/sandpit/base@sha256:" + strings.Repeat("a", 64)
		},
		"base registry": func(m map[string][]byte) (string, string) { return tp.Name, "registry.example.com/sandpit/base:1" },
		"Dockerfile": func(m map[string][]byte) (string, string) {
			m[tp.Dockerfile()] = append(slices.Clone(m[tp.Dockerfile()]), '\n')
			return tp.Name, base
		},
		"bake file": func(m map[string][]byte) (string, string) {
			m[BakeFile] = append(slices.Clone(m[BakeFile]), ' ')
			return tp.Name, base
		},
		"new file": func(m map[string][]byte) (string, string) {
			m["templates/claude-code/settings.json"] = []byte("{}")
			return tp.Name, base
		},
		"renamed file": func(m map[string][]byte) (string, string) {
			m["templates/claude-code/Dockerfile.x"] = m[tp.Dockerfile()]
			delete(m, tp.Dockerfile())
			return tp.Name, base
		},
		"moved bytes": func(m map[string][]byte) (string, string) {
			// The end of one file moves to the start of the next path.
			d := m[tp.Dockerfile()]
			m[tp.Dockerfile()] = d[:len(d)-1]
			m["templates/claude-code/Dockerfilf"] = d[len(d)-1:]
			return tp.Name, base
		},
		"template name": func(m map[string][]byte) (string, string) { return "codex", base },
	}
	for what, change := range changes {
		m := maps.Clone(fl)
		n, b := change(m)
		nb, err := NormaliseBase(b)
		if err != nil {
			t.Fatal(err)
		}
		if got := derive(n, nb, layers, m); got == orig || !refPattern.MatchString(got) {
			t.Errorf("%s: name %q, before %q", what, got, orig)
		}
	}
	// The layers are Go code, so they are an input of their own.
	if got := derive(tp.Name, base, layers+"x", fl); got == orig {
		t.Errorf("other layers: the name %q did not change", got)
	}
	// The hash itself stays the same for the same input, across versions
	// of the code. A change of the encoding needs a new hashVersion.
	if got := derive("x", "docker.io/library/a:1", "layers", map[string][]byte{"a": []byte("b")}); got != "sandpit.invalid/x:"+goldenHash {
		t.Errorf("derive of the fixed input = %q; change hashVersion when the encoding changes", got)
	}
}

// goldenHash is the hash of the fixed input of TestRefChanges.
const goldenHash = "01f6b1975885"

func TestRefErrors(t *testing.T) {
	for _, base := range []string{"", "  ", "UPPER/base:1", "oci-layout:/tmp/x", "docker-archive:/tmp/x.tar", "a b", "sandpit.invalid/codex:abc"} {
		if n, err := RefFor("codex", base); err == nil {
			t.Errorf("base %q: name %q, no error", base, n)
		}
	}
	if _, err := RefFor("base", DefaultBaseImage()); err == nil {
		t.Errorf("RefFor(base): no error")
	}
}

func TestParseRef(t *testing.T) {
	cur, _ := RefFor("kiro", DefaultBaseImage())
	for _, c := range []struct {
		ref, tmpl, tag string
		ok             bool
	}{
		{cur, "kiro", strings.TrimPrefix(cur, "sandpit.invalid/kiro:"), true},
		{"sandpit.invalid/codex:0123456789ab", "codex", "0123456789ab", true},
		{" sandpit.invalid/claude-code:old ", "claude-code", "old", true},
		{"sandpit.invalid/codex", "codex", "latest", true},
		{"sandpit.invalid/codex@sha256:" + strings.Repeat("b", 64), "", "", false},
		{"sandpit.invalid/base:1", "", "", false},
		{"sandpit.invalid/a/codex:1", "", "", false},
		{"ghcr.io/itbm-labs/sandpit/codex:1", "", "", false},
		{"sandpit/codex:1", "", "", false},
		{"codex", "", "", false},
		{"", "", "", false},
		{"oci-layout:/tmp/x", "", "", false},
	} {
		tmpl, tag, ok := ParseRef(c.ref)
		if tmpl != c.tmpl || tag != c.tag || ok != c.ok {
			t.Errorf("ParseRef(%q) = %q, %q, %v; want %q, %q, %v", c.ref, tmpl, tag, ok, c.tmpl, c.tag, c.ok)
		}
	}
	if IsCurrent("sandpit.invalid/kiro:0123456789ab", DefaultBaseImage()) {
		t.Errorf("an old name is current")
	}
	if IsCurrent(cur, "ghcr.io/itbm-labs/sandpit/base:2") {
		t.Errorf("the name of another base is current")
	}
	if IsCurrent("ghcr.io/itbm-labs/sandpit/base:1", DefaultBaseImage()) {
		t.Errorf("the base is current")
	}
}

func TestBaseImage(t *testing.T) {
	if DefaultBaseImage() != "ghcr.io/itbm-labs/sandpit/base:1-docker" {
		t.Errorf("DefaultBaseImage = %q", DefaultBaseImage())
	}
	if BaseImage("") != DefaultBaseImage() || BaseImage(" ") != DefaultBaseImage() || BaseImage(" x/y:1 ") != "x/y:1" {
		t.Errorf("BaseImage does not use the setting")
	}
	for base, want := range map[string][]string{
		"ghcr.io/itbm-labs/sandpit/base:1":                                   {"ghcr.io:443", "pkg-containers.githubusercontent.com:443"},
		"sandpit/base:1":                                                     FrontendHosts(),
		"index.docker.io/sandpit/base:1":                                     FrontendHosts(),
		"registry.example.com/sandpit/base:1":                                {"registry.example.com:443"},
		"localhost:5000/sandpit/base:1":                                      {"localhost:5000"},
		"registry.example.com:8443/team/b@sha256:" + strings.Repeat("c", 64): {"registry.example.com:8443"},
	} {
		got, err := BaseHosts(base)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("BaseHosts(%q) = %q, %v; want %q", base, got, err, want)
		}
	}
	if _, err := BaseHosts("oci-layout:/x"); err == nil {
		t.Errorf("BaseHosts of a layout: no error")
	}
}

func TestWriteContext(t *testing.T) {
	tp, _ := Lookup("kiro")
	dir := t.TempDir()
	if err := tp.WriteContext(dir); err != nil {
		t.Fatal(err)
	}
	fl, _ := tp.Files()
	var got []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		got = append(got, rel)
		b, err := os.ReadFile(p)
		if err == nil && !bytes.Equal(b, fl[rel]) {
			t.Errorf("%s: content differs", rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := slices.Sorted(maps.Keys(fl)); !slices.Equal(got, want) || !slices.Contains(got, "templates/kiro/Dockerfile") || !slices.Contains(got, BakeFile) {
		t.Errorf("files %q, want %q", got, want)
	}
	if err := tp.WriteContext(dir); err == nil {
		t.Errorf("a second WriteContext into the same folder: no error")
	}
}

// instructions returns the instructions of a Dockerfile, with the
// continuation lines joined and the comments removed.
func instructions(df string) []string {
	var out []string
	cur := ""
	for _, line := range strings.Split(df, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "#") {
			continue
		}
		if c, ok := strings.CutSuffix(trim, "\\"); ok {
			cur += c + " "
			continue
		}
		cur += trim
		if strings.TrimSpace(cur) != "" {
			out = append(out, strings.TrimSpace(cur))
		}
		cur = ""
	}
	return out
}

var (
	httpsHost  = regexp.MustCompile(`https://([a-zA-Z0-9.-]+)`)
	versionArg = regexp.MustCompile(`^ARG ([A-Z0-9_]*VERSION)(=(.*))?$`)
)

// Rule 3 of the template decision, and the hosts of the network check: each
// Dockerfile builds on ARG BASE_IMAGE, pins each version, and downloads
// only from the hosts of its table entry.
func TestDockerfiles(t *testing.T) {
	for _, tp := range All() {
		fl, err := tp.Files()
		if err != nil {
			t.Fatal(err)
		}
		df := string(fl[tp.Dockerfile()])
		if !strings.HasPrefix(df, "# syntax=docker/dockerfile:1\n") {
			t.Errorf("%s: the Dockerfile does not start with the syntax line of FrontendHosts", tp.Name)
		}
		ins := instructions(df)
		if arg := "ARG BASE_IMAGE=" + DefaultBaseImage(); !slices.Contains(ins, arg) || !slices.Contains(ins, "FROM ${BASE_IMAGE}") {
			t.Errorf("%s: no %s and FROM ${BASE_IMAGE}", tp.Name, arg)
		}
		hosts := map[string]bool{}
		folders := map[string]bool{}
		for _, in := range ins {
			// COPY --chmod=0644 also makes a missing folder with the mode
			// 0644, and the agent user cannot open such a folder.
			if d, ok := strings.CutPrefix(in, "RUN install -d -m 0755 "); ok {
				folders[d] = true
			}
			if strings.HasPrefix(in, "COPY ") {
				f := strings.Fields(in)
				if d := path.Dir(f[len(f)-1]); !folders[d] {
					t.Errorf("%s: no \"RUN install -d -m 0755 %s\" before %s", tp.Name, d, in)
				}
			}
			if m := versionArg.FindStringSubmatch(in); m != nil {
				if v := strings.TrimSpace(m[3]); v == "" || v == "latest" || strings.ContainsAny(v, "$*^~ ") {
					t.Errorf("%s: %s is not pinned", tp.Name, in)
				}
			}
			if !strings.HasPrefix(in, "RUN ") {
				continue
			}
			if strings.Contains(in, "npm install") {
				hosts["registry.npmjs.org:443"] = true
			}
			for _, m := range httpsHost.FindAllStringSubmatch(in, -1) {
				hosts[m[1]+":443"] = true
			}
		}
		if got := slices.Sorted(maps.Keys(hosts)); !slices.Equal(got, tp.Hosts) {
			t.Errorf("%s: the Dockerfile downloads from %q, the table has %q", tp.Name, got, tp.Hosts)
		}
		if strings.Contains(df, "@latest") {
			t.Errorf("%s: the Dockerfile has @latest", tp.Name)
		}
	}
}

var (
	bakeTarget = regexp.MustCompile(`(?s)target "([a-z_-]+)" \{(.*?)\n\}`)
	bakeGroup  = regexp.MustCompile(`(?s)group "default" \{\s*targets = \[([^\]]*)\]`)
)

// The first-use build runs the bake target of each template with the
// context "sandpit-base" set to the base image. This test checks that each
// target has the shape that the CLI expects.
func TestBakeFile(t *testing.T) {
	bake, err := files.ReadFile("docker-bake.hcl")
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]string{}
	for _, m := range bakeTarget.FindAllStringSubmatch(string(bake), -1) {
		targets[m[1]] = m[2]
	}
	agent := targets["_agent"]
	if !regexp.MustCompile(`contexts = \{\s*sandpit-base = "target:base-`+DefaultBase+`"\s*\}`).MatchString(agent) ||
		!regexp.MustCompile(`args = \{\s*BASE_IMAGE = "sandpit-base"\s*\}`).MatchString(agent) ||
		!strings.Contains(agent, `platforms = split(",", PLATFORMS)`) {
		t.Errorf("target _agent = %q", agent)
	}
	// Each base template is a stage of one Dockerfile.
	for _, b := range Bases() {
		name := "base"
		if b.Name != BaseFull {
			name += "-" + b.Name
		}
		if want := "\n  inherits = [\"_base\"]\n  target   = \"" + b.Name + "\""; targets[name] != want {
			t.Errorf("target %s = %q, want %q", name, targets[name], want)
		}
	}
	g := bakeGroup.FindStringSubmatch(string(bake))
	if g == nil {
		t.Fatal("no default group")
	}
	for _, tp := range All() {
		body, ok := targets[tp.Name]
		if !ok {
			t.Errorf("no target %q", tp.Name)
			continue
		}
		want := "\n  inherits = [\"_agent\"]\n  context  = \"templates/" + tp.Name + "\""
		if body != want {
			t.Errorf("target %s = %q, want %q", tp.Name, body, want)
		}
		if !strings.Contains(g[1], `"`+tp.Name+`"`) {
			t.Errorf("the default group has no %q", tp.Name)
		}
	}
}

func TestChoose(t *testing.T) {
	base := DefaultBaseImage()
	other := "registry.example.com/sandpit/base:7"
	claude, err := RefFor("claude-code", base)
	if err != nil {
		t.Fatal(err)
	}
	claudeOther, err := RefFor("claude-code", other)
	if err != nil {
		t.Fatal(err)
	}
	codex, err := RefFor("codex", base)
	if err != nil {
		t.Fatal(err)
	}
	slim, _ := LookupBase(BaseSlim)
	claudeSlim, err := RefFor("claude-code", slim.Ref)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, agent, request, setting, base, ref, build string
	}{
		{"the official template", "claude", "", "", base, claude, "claude-code"},
		{"another base image", "claude", "", "", other, claudeOther, "claude-code"},
		{"the shell uses the base image", "shell", "", "", other, other, ""},
		{"the setting", "claude", "", " registry.example.com/me/claude:1 ", base, "registry.example.com/me/claude:1", ""},
		{"the setting for the shell", "shell", "", "debian:13", base, "debian:13", ""},
		{"the request wins", "claude", "alpine:3.22", "debian:13", base, "alpine:3.22", ""},
		{"an official request", "shell", codex, "", base, codex, "codex"},
		{"an official setting", "claude", "", codex, base, codex, "codex"},
		{"the name of another base image", "claude", claudeOther, "", base, claudeOther, ""},
		{"the short name in the request", "claude", " slim ", "debian:13", base, claudeSlim, "claude-code"},
		{"the short name in the setting", "claude", "", "slim", other, claudeSlim, "claude-code"},
		{"the short name for the shell", "shell", "slim", "", other, slim.Ref, ""},
		{"the name of a base template that the settings do not have", "claude", claudeSlim, "", other, claudeSlim, "claude-code"},
		{"a base image that is not valid", "claude", "", "", "Bad Base", "", ""},
	} {
		ref, build := Choose(c.agent, c.request, c.setting, c.base)
		got := ""
		if build != nil {
			got = build.Name
		}
		if ref != c.ref || got != c.build {
			t.Errorf("%s: Choose = %q, %q, want %q, %q", c.name, ref, got, c.ref, c.build)
		}
	}
}
