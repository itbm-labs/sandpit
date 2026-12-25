package envfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestDraft(t *testing.T) {
	for _, tt := range []struct {
		name  string
		files map[string]string
		// want are texts of the file, and tools are the tools that it found.
		want  []string
		tools []string
	}{
		{"empty", nil, []string{"# setup:", "#     - api.example.com"}, nil},
		{"node", map[string]string{"package.json": `{"packageManager": "pnpm@9.1.0"}`, "yarn.lock": ""},
			[]string{"shadows: [node_modules]", "- pnpm install --frozen-lockfile", "#     - registry.npmjs.org"}, []string{"Node.js (pnpm)"}},
		{"npm with no lock", map[string]string{"package.json": `{}`}, []string{"- npm install"}, []string{"Node.js (npm)"}},
		{"compose", map[string]string{
			"go.mod":       "module x\n",
			"compose.yaml": "services:\n  web:\n    ports: [\"127.0.0.1:8080:80\", 5432]\n  db:\n    ports: [{published: \"5432\", target: 5432}]\n",
		}, []string{"template: docker", "# compose.yaml (db, web).", `- "8080:8080"`, `- "5432:5432"`, "- go mod download"}, []string{"Go"}},
		{"line break", map[string]string{".devcontainer/a\nagent: x/devcontainer.json": `{"image": "x"}`},
			[]string{"has .devcontainer/a agent: x/devcontainer.json."}, nil},
		{"dev container", map[string]string{".devcontainer/devcontainer.json": `{"image": "x"}`, "uv.lock": ""},
			[]string{"devcontainer: true", ".devcontainer/devcontainer.json", "#     - pypi.org"}, []string{"Python (uv)"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range tt.files {
				if runtime.GOOS == "windows" && strings.Contains(name, "\n") {
					t.Skip("no line break in a file name")
				}
				p := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			found := Look(dir)
			text := string(found.Draft("claude"))
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("no %q in:\n%s", w, text)
				}
			}
			if !slices.Equal(found.Tools, tt.tools) {
				t.Errorf("tools %q, want %q", found.Tools, tt.tools)
			}
			p := filepath.Join(dir, FileName)
			if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := Load(p)
			if err != nil {
				t.Fatalf("the file is not valid: %v\n%s", err, text)
			}
			// The file never opens the network without the user.
			s := f.Lookup("dev")
			if len(s.Network.Allow)+len(s.Network.HTTP) != 0 {
				t.Errorf("the file opens the network: %+v", s.Network)
			}
			for _, sp := range desiredPorts(s) {
				if !sp.Mapping().HostIP.IsLoopback() {
					t.Errorf("a port for other computers: %v", sp)
				}
			}
		})
	}
}

// The schema has exactly the keys of the loader.
func TestSchema(t *testing.T) {
	noTwiceKeys(t, json.NewDecoder(bytes.NewReader(Schema)), "")
	type node struct {
		Properties  map[string]json.RawMessage `json:"properties"`
		Definitions map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"definitions"`
		ID string `json:"$id"`
	}
	var s node
	if err := json.Unmarshal(Schema, &s); err != nil {
		t.Fatal(err)
	}
	if s.ID != SchemaURL {
		t.Errorf("$id %s", s.ID)
	}
	var network node
	if err := json.Unmarshal(s.Definitions["sandbox"].Properties["network"], &network); err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		have map[string]json.RawMessage
		want []string
	}{
		"top":        {s.Properties, topKeys},
		"network":    {network.Properties, networkKeys},
		"sandbox":    {s.Definitions["sandbox"].Properties, specKeys},
		"mcp server": {s.Definitions["mcpServer"].Properties, mcpServerKeys},
	} {
		have := slices.Sorted(maps.Keys(tt.have))
		if want := slices.Sorted(slices.Values(tt.want)); !slices.Equal(have, want) {
			t.Errorf("%s: the schema has the keys %q, the loader has %q", name, have, want)
		}
	}
}

// noTwiceKeys reads one JSON value, and reports each object that has a key
// two times. json.Unmarshal takes the last one with no error.
func noTwiceKeys(t *testing.T, d *json.Decoder, at string) {
	t.Helper()
	tok, err := d.Token()
	if err != nil {
		t.Fatal(err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return
	}
	seen := map[string]bool{}
	for i := 0; d.More(); i++ {
		sub := fmt.Sprintf("%s/%d", at, i)
		if delim == '{' {
			key, err := d.Token()
			if err != nil {
				t.Fatal(err)
			}
			sub = fmt.Sprintf("%s/%v", at, key)
			if seen[sub] {
				t.Errorf("the schema has the key %s two times", sub)
			}
			seen[sub] = true
		}
		noTwiceKeys(t, d, sub)
	}
	if _, err := d.Token(); err != nil {
		t.Fatal(err)
	}
}
