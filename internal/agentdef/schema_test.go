package agentdef

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v3"
)

const schemaFile = "../../docs/schemas/agent.schema.json"

func loadSchema(t *testing.T) (*jsonschema.Schema, *jsonschema.Resolved) {
	t.Helper()
	b, err := os.ReadFile(schemaFile)
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("%s: %v", schemaFile, err)
	}
	r, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("%s: %v", schemaFile, err)
	}
	return &s, r
}

// schemaCheck validates a YAML text with the schema.
func schemaCheck(t *testing.T, r *jsonschema.Resolved, text string) error {
	t.Helper()
	var v any
	if err := yaml.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err)
	}
	// The schema package takes the values of encoding/json.
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	v = nil
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return r.Validate(v)
}

// The schema has the same keys as the decoder, and each key has a
// description for the user.
func TestSchemaKeys(t *testing.T) {
	s, _ := loadSchema(t)
	p := s.Properties
	file := s.Defs["file"]
	for name, sub := range map[string]*jsonschema.Schema{
		"":                s,
		"build":           p["build"],
		"build.install":   p["build"].Properties["install"].Items.AnyOf[1],
		"kits":            p["kits"].Items.AnyOf[1],
		"files":           file,
		"workspace_trust": file,
		"mcp":             p["mcp"],
	} {
		got := slices.Sorted(maps.Keys(sub.Properties))
		if want := slices.Sorted(slices.Values(keys[name])); !slices.Equal(got, want) {
			t.Errorf("%q: the schema has the keys %q, the decoder %q", name, got, want)
		}
		if sub.AdditionalProperties == nil || sub.AdditionalProperties.Not == nil {
			t.Errorf("%q: the schema accepts unknown keys", name)
		}
		for k, v := range sub.Properties {
			if v.Description == "" {
				t.Errorf("%q: the key %s has no description", name, k)
			}
		}
	}
}

// Each file that the decoder takes is valid for the schema, and the schema
// refuses the mistakes that an editor can show.
func TestSchemaValues(t *testing.T) {
	_, r := loadSchema(t)
	for name, text := range map[string]string{
		"full":     full,
		"image":    head,
		"override": "version: 1\nname: claude\npermission_flags: []\n",
		"kits":     "version: 1\nname: mine\nkits: [ghcr.io/acme/kit:1, {ref: ghcr.io/acme/tools:1, args: {region: eu}}]\n",
		"mode":     head + "files: [{path: ~/x, mode: \"0644\"}]\n",
	} {
		mustParse(t, text)
		if err := schemaCheck(t, r, text); err != nil {
			t.Errorf("%s: the schema refuses a valid file: %v", name, err)
		}
	}
	for name, text := range map[string]string{
		"no version":   "name: mine\n",
		"unknown key":  head + "hots: []\n",
		"name":         "version: 1\nname: My Agent\n",
		"two bases":    head + "build: {install: [a]}\n",
		"no install":   "version: 1\nname: mine\nbuild: {base: alpine}\n",
		"install user": "version: 1\nname: mine\nbuild: {install: [{run: a, user: bob}]}\n",
		"command":      "version: 1\nname: mine\nimage: a\ncommand: mine\n",
		"prompt":       head + "prompt: [mine]\n",
		"file path":    head + "files: [{path: /etc/x}]\n",
		"mcp":          head + "mcp: {path: ~/x}\n",
	} {
		if _, err := Parse("a.yaml", []byte(text)); err == nil {
			t.Errorf("%s: Parse takes the file", name)
		}
		if err := schemaCheck(t, r, text); err == nil {
			t.Errorf("%s: the schema takes the file", name)
		}
	}
}

// The examples of the repository are correct.
func TestExamples(t *testing.T) {
	_, r := loadSchema(t)
	files, err := filepath.Glob("../../examples/agents/*.yaml")
	if err != nil || len(files) < 2 {
		t.Fatalf("examples: %q, %v", files, err)
	}
	for _, f := range files {
		b, err := ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		d, err := Parse(f, b)
		if err != nil {
			t.Error(err)
			continue
		}
		if err := schemaCheck(t, r, string(b)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
		if want := strings.TrimSuffix(filepath.Base(f), Extension); d.Name != want {
			t.Errorf("%s: the agent has the name %s", f, d.Name)
		}
		if d.Description == "" {
			t.Errorf("%s: no description", f)
		}
	}
}

// The agent files in docs/agents.md are correct. A block with no version is a
// part of a file, so the test adds the first keys.
func TestDocExamples(t *testing.T) {
	_, r := loadSchema(t)
	b, err := os.ReadFile("../../docs/agents.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(b), "\n## Your own agents\n")
	section, _, _ = strings.Cut(section, "\n## ")
	n := 0
	for i, part := range strings.Split(section, "```yaml\n")[1:] {
		text, _, _ := strings.Cut(part, "```")
		if !strings.HasPrefix(text, "version:") {
			text = head + text
		}
		if _, err := Parse("agents.md", []byte(text)); err != nil {
			t.Errorf("block %d: %v", i+1, err)
			continue
		}
		if err := schemaCheck(t, r, text); err != nil {
			t.Errorf("block %d: %v", i+1, err)
		}
		n++
	}
	if n < 3 {
		t.Errorf("the page has %d correct agent files, want 3 or more", n)
	}
}
