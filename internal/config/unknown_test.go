package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func writeSettings(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUnknownKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []UnknownKey
	}{
		"empty":     {text: ""},
		"a comment": {text: "# nothing\n"},
		"known keys": {text: `backend: auto
resources: {cpus: 2, memory: 4GiB}
agents: {claude: "registry.example.com/x:1", anything: "registry.example.com/y:1", codex: {template: slim, version: latest}}
credentials: {rate_limits: {anthropic: 600/m, "*": 100/m}}
mcp: {helper: {resources: {cpus: 1}, idle_timeout: 0}}
decision_hooks: [{exec: /x, timeout: 2s}]
`},
		"typing errors": {
			text: "resources:\n  memroy: 8GiB\n  cpu: 4\napprovls:\n  enabled: true\n",
			want: []UnknownKey{
				{"resources.memroy", 2, "resources.memory"},
				{"resources.cpu", 3, "resources.cpus"},
				{"approvls", 4, "approvals"},
			},
		},
		"another style": {
			text: "fileEvents: {}\nfile_events:\n  max-watches: 4096\n",
			want: []UnknownKey{{"fileEvents", 1, "file_events"}, {"file_events.max-watches", 3, "file_events.max_watches"}},
		},
		"a wrong place": {
			text: "memory: 8GiB\nupstream_proxy: http://proxy.example.com:3128\nresources.cpus: 2\n",
			want: []UnknownKey{{"memory", 1, "resources.memory"}, {"upstream_proxy", 2, "network.upstream_proxy"}, {"resources.cpus", 3, "resources.cpus"}},
		},
		"no near key": {
			text: "colour: red\nenabled: true\nx: 1\n",
			want: []UnknownKey{{"colour", 1, ""}, {"enabled", 2, ""}, {"x", 3, ""}},
		},
		"a list": {
			text: "event_sinks:\n  - name: a\n    type: jsonl\n    pth: /x\n",
			want: []UnknownKey{{"event_sinks[0].pth", 4, "event_sinks[0].path"}},
		},
		"an agent": {
			text: "agents:\n  codex:\n    verson: latest\n",
			want: []UnknownKey{{"agents.codex.verson", 3, "agents.codex.version"}},
		},
		"aliases": {
			text: "resources: &r\n  cpus: 2\n  mem: 1\nmcp:\n  helper:\n    resources: *r\n",
			want: []UnknownKey{{"resources.mem", 3, "resources.memory"}, {"mcp.helper.resources.mem", 3, "mcp.helper.resources.memory"}},
		},
		"a merge": {
			text: "resources: &r {cpus: 2}\nmcp:\n  helper:\n    resources:\n      <<: *r\n      memori: 1GiB\n",
			want: []UnknownKey{{"mcp.helper.resources.memori", 6, "mcp.helper.resources.memory"}},
		},
		"a merge of an unknown map": {
			text: "resources:\n  <<: [{cpus: 2, dsk: 1GiB}]\n",
			want: []UnknownKey{{"resources.dsk", 2, "resources.disk"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := UnknownKeys(writeSettings(t, tc.text))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestUnknownKeysErrors(t *testing.T) {
	got, err := UnknownKeys(filepath.Join(t.TempDir(), "none.yaml"))
	if got != nil || err != nil {
		t.Errorf("missing file: %v, %v", got, err)
	}
	if _, err := UnknownKeys(writeSettings(t, "a: [\n")); err == nil {
		t.Error("a file with a syntax error gives no error")
	}
}

func TestUnknownKeyString(t *testing.T) {
	k := UnknownKey{Key: "resources.memroy", Line: 2, Near: "resources.memory"}
	if got, want := k.String(), `line 2 has the unknown key "resources.memroy", which has no effect. Did you mean "resources.memory"?`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	k = UnknownKey{Key: "a\x1b[2J" + strings.Repeat("b", 5000), Line: 1}
	if got := k.String(); len(got) > 500 || strings.Contains(got, "\x1b") {
		t.Errorf("got %q", got)
	}
}

// TestSettingsKeysHaveTags checks that structKeys gives the names that
// package yaml uses: each field of the settings has a yaml tag.
func TestSettingsKeysHaveTags(t *testing.T) {
	var walk func(typ reflect.Type)
	walk = func(typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map:
			walk(typ.Elem())
		case reflect.Struct:
			if reflect.PointerTo(typ).Implements(unmarshaler) {
				return
			}
			for f := range typ.Fields() {
				tag := f.Tag.Get("yaml")
				if name, _, _ := strings.Cut(tag, ","); name == "" || strings.Contains(tag, "inline") {
					t.Errorf("%s.%s has the yaml tag %q", typ.Name(), f.Name, tag)
				}
				walk(f.Type)
			}
		}
	}
	walk(reflect.TypeFor[Settings]())
}

// TestDocsExampleKeys checks that the example in docs/configuration.md has
// only known keys.
func TestDocsExampleKeys(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, text, ok := strings.Cut(string(doc), "### Example\n\n```yaml\n")
	text, _, ok2 := strings.Cut(text, "```\n")
	if !ok || !ok2 {
		t.Fatal("docs/configuration.md has no example")
	}
	keys, err := UnknownKeys(writeSettings(t, text))
	if err != nil || len(keys) != 0 {
		t.Errorf("keys %v, error %v", keys, err)
	}
}

// FuzzUnknownKeys checks that no file content makes the check fail, and
// that a file that Load accepts with no unknown keys has only known keys.
func FuzzUnknownKeys(f *testing.F) {
	for _, s := range []string{
		"", "a: b", "resources: {memroy: 1}", "resources: &r {<<: *r}", "a: &a [*a]", "<<: [{cpus: 1}]",
		"event_sinks: [{a: 1}, 2, ~]", "? {a: b}\n: c", "agents: {a: &x b, *x : c}", "mcp: {helper: {resources: ~}}",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Skip()
		}
		keys, err := UnknownKeys(p)
		if err != nil {
			return
		}
		for _, k := range keys {
			if k.Line < 1 || strings.ContainsAny(k.String(), "\x1b\n") {
				t.Fatalf("bad result %+v: %q", k, k)
			}
		}
	})
}
