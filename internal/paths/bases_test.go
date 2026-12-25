package paths

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// basesByName returns the base folders of p by their names.
func basesByName(p Paths) map[string]Base {
	out := map[string]Base{}
	for _, b := range p.Bases() {
		out[b.Name] = b
	}
	return out
}

// TestBasesDocs checks that Bases knows each file of the table in
// docs/configuration.md, so that "sandpit uninstall" removes it.
func TestBasesDocs(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	bases := basesByName(Paths{ConfigDir: "/c", DataDir: "/d", StateDir: "/s", RuntimeDir: "/r"})
	entry := regexp.MustCompile("`<(config|data|state|runtime)>/([^`/]+)[^`]*`")
	n := 0
	for line := range strings.Lines(string(doc)) {
		if !strings.HasPrefix(line, "| `<") {
			continue
		}
		cell, _, _ := strings.Cut(line[1:], " | ")
		for _, m := range entry.FindAllStringSubmatch(cell, -1) {
			n++
			if !bases[m[1]].Owns(m[2]) {
				t.Errorf("the %s folder does not know %s", m[1], m[2])
			}
		}
	}
	if n < 40 {
		t.Errorf("found only %d files in the table", n)
	}
}

// TestBasesMethods checks the files of the methods of Paths.
func TestBasesMethods(t *testing.T) {
	dir := t.TempDir()
	p := Paths{ConfigDir: filepath.Join(dir, "c"), DataDir: filepath.Join(dir, "d"), StateDir: filepath.Join(dir, "s"), RuntimeDir: filepath.Join(dir, "r")}
	files := p.LockFiles()
	v := reflect.ValueOf(p)
	for i := range v.NumMethod() {
		if f, ok := v.Method(i).Interface().(func() string); ok {
			files = append(files, f())
		}
	}
	files = append(files, p.SandboxRuntimeDir("x"))
	n := 0
	for _, f := range files {
		for _, b := range p.Bases() {
			rel, err := filepath.Rel(b.Dir, f)
			if err != nil || strings.HasPrefix(rel, "..") {
				continue
			}
			n++
			if name, _, _ := strings.Cut(filepath.ToSlash(rel), "/"); !b.Owns(name) {
				t.Errorf("the %s folder does not know %s", b.Name, name)
			}
		}
	}
	if n < 25 {
		t.Errorf("checked only %d files", n)
	}
}

func TestBaseOwns(t *testing.T) {
	b := basesByName(Paths{ConfigDir: "/c", DataDir: "/d", StateDir: "/s", RuntimeDir: "/r"})
	for _, tt := range []struct {
		base, name string
		want       bool
	}{
		{"config", "settings.yaml", true},
		{"config", ".settings.yaml.tmp-1234", true},
		{"config", ".settings.yaml.lock", true},
		{"config", "settings.yaml.1234.tmp", true},
		{"config", "sandpitd.lock", true},
		{"config", ".gitignore", false},
		{"config", ".tmp-1", false},
		{"config", "settings.yaml.bak", false},
		{"config", "templates", false},
		{"data", "templates", true},
		{"data", "photos", false},
		{"state", "sandpitd.log.2", true},
		{"state", "audit.jsonl.1", true},
		{"runtime", "template-build-0011223344556677.lock", true},
		{"runtime", "sandpit", false},
		{"runtime", "", false},
	} {
		if got := b[tt.base].Owns(tt.name); got != tt.want {
			t.Errorf("%s: Owns(%q) = %v", tt.base, tt.name, got)
		}
	}
}

func TestBaseWhole(t *testing.T) {
	none := func(string) string { return "" }
	if runtime.GOOS == "windows" {
		p := Paths{ConfigDir: `C:\u\sandpit\config`, DataDir: `C:\u\sandpit\data`, StateDir: `C:\u\other\state`, RuntimeDir: `C:\u\sp`}
		b := basesByName(p)
		if !b["config"].Whole(none) || !b["data"].Whole(none) || b["state"].Whole(none) || !b["runtime"].Whole(none) {
			t.Error("Whole is wrong for a folder")
		}
		return
	}
	b := basesByName(Paths{ConfigDir: "/home/u/.config/sandpit", DataDir: "/home/u", StateDir: "/home/u/sandpit-notes", RuntimeDir: "/tmp/sandpit-1000"})
	if !b["config"].Whole(none) || b["data"].Whole(none) || b["state"].Whole(none) || !b["runtime"].Whole(none) {
		t.Error("Whole is wrong for a folder")
	}
	env := func(name string) string {
		if name == "SANDPIT_CONFIG_DIR" {
			return "/home/u/.config/sandpit"
		}
		return ""
	}
	if b["config"].Whole(env) {
		t.Error("Whole is true for a folder that a variable names")
	}
	if (Base{Name: "config", Dir: "sandpit"}).Whole(none) {
		t.Error("Whole is true for a relative path")
	}
}

func TestStandard(t *testing.T) {
	want, err := Standard()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, b := range want.Bases() {
		t.Setenv(b.Env, filepath.Join(dir, b.Name))
	}
	p, err := Default()
	if err != nil || p.ConfigDir != filepath.Join(dir, "config") || p.RuntimeDir != filepath.Join(dir, "runtime") {
		t.Fatalf("Default = %+v, %v", p, err)
	}
	if got, err := Standard(); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Standard = %+v, %v, want %+v", got, err, want)
	}
}
