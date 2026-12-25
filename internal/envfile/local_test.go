package envfile

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeFiles writes sandpit.yaml and, when local is not empty,
// sandpit.local.yaml, and returns the path of sandpit.yaml.
func writeFiles(t *testing.T, main, local string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, FileName)
	if err := os.WriteFile(p, []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	if local != "" {
		if err := os.WriteFile(LocalPath(p), []byte(local), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

const teamFile = `version: 1
args:
  node: "22"
  region: {description: The test region}
sandboxes:
  web:
    agent: claude
    ports: ["8080:3000"]
    env: {NODE_ENV: development, REGION: "${args.region}"}
    network: {allow: [registry.npmjs.org]}
    resources: {cpus: 2}
    setup: ["nvm install ${args.node}", "echo $${args.node} ${HOME}"]
`

func TestLocalFile(t *testing.T) {
	p := writeFiles(t, teamFile, `
args: {region: eu}
sandboxes:
  web:
    agent: codex
    ports: !override ["9090:3000"]
    env: {EDITOR: vim, NODE_ENV: test}
    network: {allow: [example.com, registry.npmjs.org]}
  mine: {agent: shell, mode: mountless}
`)
	f, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	web := f.Lookup("web")
	if web.Agent != "codex" || !slices.Equal(web.Ports, []string{"9090:3000"}) || web.Resources.CPUs != 2 ||
		!maps.Equal(web.Env, map[string]string{"EDITOR": "vim", "NODE_ENV": "test", "REGION": "eu"}) ||
		!slices.Equal(web.Network.Allow, []string{"registry.npmjs.org", "example.com"}) {
		t.Errorf("entry %+v", web)
	}
	if !slices.Equal(f.Keys(), []string{"web", "mine"}) || f.Local != LocalPath(p) || len(f.Files()) != 2 {
		t.Errorf("keys %v, files %v", f.Keys(), f.Files())
	}
	if pos := f.Position("sandboxes.web.agent"); pos.File != f.Local || pos.Line != 5 {
		t.Errorf("position of the agent %+v", pos)
	}
	// The local file is part of what the user trusts.
	alone, err := LoadWith(p, LoadOptions{NoLocal: true, Args: map[string]string{"region": "eu"}})
	if err != nil {
		t.Fatal(err)
	}
	if alone.Local != "" || alone.Lookup("web").Agent != "claude" {
		t.Errorf("with no local file: %+v", alone)
	}
	// An error in the local file names that file.
	p = writeFiles(t, teamFile, "args: {region: eu}\nsandboxes:\n  web: {agnet: claude}\n")
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "sandpit.local.yaml:3:") || !strings.Contains(err.Error(), "agnet") {
		t.Errorf("error %v", err)
	}
	if got := LocalPath("/a/dev.yml"); got != "/a/dev.local.yml" {
		t.Errorf("local path %s", got)
	}
}

func TestArgs(t *testing.T) {
	p := writeFiles(t, teamFile, "")
	f, err := LoadWith(p, LoadOptions{Args: map[string]string{"region": "eu: [x] #", "node": "24"}})
	if err != nil {
		t.Fatal(err)
	}
	web := f.Lookup("web")
	// A value never becomes YAML, "$$" turns a reference off, and a variable
	// of the shell stays.
	if web.Env["REGION"] != "eu: [x] #" || !slices.Equal(web.Setup, []string{"nvm install 24", "echo ${args.node} ${HOME}"}) {
		t.Errorf("entry %+v", web)
	}
	if a := f.Args(); len(a) != 2 || a[0].Name != "node" || a[0].Value != "24" || a[1].Description != "The test region" {
		t.Errorf("arguments %+v", a)
	}
	for _, tt := range []struct {
		main string
		args map[string]string
		want string
	}{
		{teamFile, nil, "the argument region has no value (The test region); give it with --arg region=VALUE"},
		{teamFile, map[string]string{"nope": "1"}, "the arguments are node, region"},
		{"version: 1\nsandboxes: {web: {template: \"${args.x}\"}}", nil, "the file has no argument"},
		{"version: 1\nargs: {Bad: 1}\nsandboxes: {web: {}}", nil, "is not valid"},
	} {
		if _, err := LoadWith(writeFiles(t, tt.main, ""), LoadOptions{Args: tt.args}); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("error %v, want %q", err, tt.want)
		}
	}
	// A value with no quotes keeps the type of its text.
	f, err = LoadWith(writeFiles(t, "version: 1\nargs: {n: 4}\nsandboxes:\n  web:\n    resources:\n      cpus: ${args.n}\n", ""), LoadOptions{})
	if err != nil || f.Lookup("web").Resources.CPUs != 4 {
		t.Errorf("cpus from an argument: %v", err)
	}
	// A lookup needs no values.
	f, err = LoadWith(p, LoadOptions{Lookup: true})
	if err != nil {
		t.Fatal(err)
	}
	if web := f.Lookup("web"); web == nil || web.Agent != "claude" || web.Env["REGION"] != "" {
		t.Errorf("entry of a lookup %+v", web)
	}
}

func TestLoadTab(t *testing.T) {
	_, err := Parse("/x/sandpit.yaml", []byte("version: 1\nsandboxes:\n  web:\n\t\tagent: claude\n"))
	if err == nil || !strings.Contains(err.Error(), "the line starts with a tab; use spaces, not tabs") {
		t.Errorf("error %v", err)
	}
}
