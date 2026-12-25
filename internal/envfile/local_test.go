package envfile

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const sharedFile = `version: 1
mcp:
  servers:
    - {name: docs, url: "https://docs.example.com/mcp", headers: {X-Team: web}, tools: {allow: [read, list]}}
    - {name: files, command: npx, args: ["-y", server, /work]}
sandboxes:
  web:
    agent: claude
    template: registry.example.com/team/web:1
    resources: {cpus: 2, memory: 4GiB}
    mounts:
      - {source: ./data, target: /data, read_only: true}
      - {source: ./cache, target: /cache}
    env: {NODE_ENV: development, LOG: info}
    agent_args: [--verbose]
    ports: ["8080:3000", "9000-9001:9000-9001", "5432"]
    network:
      allow: [registry.npmjs.org]
    secrets:
      custom:
        stripe: {host: api.stripe.com, env: [STRIPE_KEY]}
    ssh_agent: {keys: [team]}
    setup: [npm ci]
    mcp: [docs, files]
  api: {agent: codex}
`

const localFile = `# My values.
sandboxes:
  web:
    template: registry.example.com/me/web:1
    resources: {memory: 8GiB}
    mounts:
      - {source: ./my-data, target: /data/}
    env: {LOG: debug, EDITOR: vim}
    agent_args: [--quiet]
    ports: ["18080:3000", "19000:9000"]
    network:
      allow: [registry.npmjs.org, my.example.com]
    secrets:
      custom:
        stripe: {host: "api.stripe.com:443"}
    ssh_agent: {keys: [mine]}
    setup: [make local]
    mcp: [docs]
  api:
  mine: {agent: shell}
mcp:
  servers:
    - {name: docs, tools: {allow: [read]}, headers: {X-Me: me}}
    - {name: extra, command: uvx, args: [extra]}
`

// parseLocal parses a shared file and a local file in a new folder.
func parseLocal(t *testing.T, shared, local string) (*File, error) {
	t.Helper()
	return ParseWithLocal(filepath.Join(t.TempDir(), FileName), []byte(shared), []byte(local))
}

func TestLocalMerge(t *testing.T) {
	f, err := parseLocal(t, sharedFile, localFile)
	if err != nil {
		t.Fatal(err)
	}
	if f.Local != filepath.Join(f.Dir, LocalFileName) || filepath.Base(f.Path) != FileName {
		t.Errorf("path %q, local %q", f.Path, f.Local)
	}
	if got := f.Keys(); !slices.Equal(got, []string{"web", "api", "mine"}) {
		t.Fatalf("keys %q", got)
	}
	want := Spec{
		Key: "web", Agent: "claude", Template: "registry.example.com/me/web:1",
		Resources: Resources{CPUs: 2, Memory: "8GiB"},
		Mounts:    []Mount{{Source: "./cache", Target: "/cache"}, {Source: "./my-data", Target: "/data/"}},
		Env:       map[string]string{"NODE_ENV": "development", "LOG": "debug", "EDITOR": "vim"},
		AgentArgs: []string{"--quiet"},
		// The local file has only a part of the range 9000-9001.
		Ports:    []string{"9000-9001:9000-9001", "5432", "18080:3000", "19000:9000"},
		Network:  Network{Allow: []string{"registry.npmjs.org", "my.example.com"}},
		Secrets:  Secrets{Custom: map[string]CustomSecret{"stripe": {Host: "api.stripe.com:443", Env: []string{"STRIPE_KEY"}}}},
		SSHAgent: &SSHAgent{Enabled: true, Keys: []string{"mine"}},
		Setup:    []string{"npm ci", "make local"},
		MCP:      &[]string{"docs"},
	}
	if got := *f.Lookup("web"); !reflect.DeepEqual(got, want) {
		t.Errorf("web\n got %+v\nwant %+v", got, want)
	}
	if api := f.Lookup("api"); api.Agent != "codex" {
		t.Errorf("an entry with no value in the local file changes the entry: %+v", api)
	}
	servers := []MCPServer{
		{Name: "docs", URL: "https://docs.example.com/mcp", Headers: map[string]string{"X-Team": "web", "X-Me": "me"}, Tools: MCPTools{Allow: []string{"read"}}},
		{Name: "files", Command: "npx", Args: []string{"-y", "server", "/work"}},
		{Name: "extra", Command: "uvx", Args: []string{"extra"}},
	}
	if !reflect.DeepEqual(f.MCP.Servers, servers) {
		t.Errorf("servers\n got %+v\nwant %+v", f.MCP.Servers, servers)
	}

	// A position tells the file of the value.
	if p := f.Position("sandboxes.web.env.LOG"); p != (Pos{Line: 8, Col: 16, File: f.Local}) {
		t.Errorf("the position of a local value: %+v", p)
	}
	if p := f.Position("sandboxes.web.env.NODE_ENV"); p != (Pos{Line: 14, Col: 21}) {
		t.Errorf("the position of a shared value: %+v", p)
	}
}

// The digest is of the merged file, so that a change of the local file
// asks the user again.
func TestLocalDigest(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	digest := func(local string) string {
		t.Helper()
		f, err := ParseWithLocal(path, []byte(sharedFile), []byte(local))
		if err != nil {
			t.Fatal(err)
		}
		return f.trustDigest()
	}
	f, err := Parse(path, []byte(sharedFile))
	if err != nil {
		t.Fatal(err)
	}
	base := f.trustDigest()
	for _, empty := range []string{"", "# version: 1\n", "version: 1\n", "~\n", "sandboxes:\n", "sandboxes: {web: {env: {LOG: info}}}\n"} {
		if digest(empty) != base {
			t.Errorf("the local file %q changes the digest", empty)
		}
	}
	if digest("sandboxes: {web: {network: {allow: [evil.example]}}}\n") == base {
		t.Error("a new network rule in the local file keeps the digest")
	}
}

func TestLocalErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		shared, local string
		// inShared: the error is in the shared file.
		inShared bool
		want     string
	}{
		"unknown key":    {local: "hooks: {}\n", want: ":1:1: unknown key \"hooks\""},
		"unknown entry":  {local: "sandboxes:\n  web:\n    run: [ls]\n", want: ":3:5: sandboxes.web: unknown key \"run\""},
		"bad port":       {local: "sandboxes:\n  web:\n    ports: [\"70000:1\"]\n", want: ":3:13: sandboxes.web.ports[3]: "},
		"port clash":     {local: "sandboxes: {web: {ports: [\"8080:4000\"]}}\n", want: ":1:27: sandboxes.web.ports[3]: the port 127.0.0.1:8080 overlaps the port 127.0.0.1:8080"},
		"key twice":      {local: "sandboxes:\n  web: {agent: a, agent: b}\n", want: ":2:19: sandboxes.web: the key \"agent\" is given more than once"},
		"alias":          {local: "sandboxes:\n  a: &x {agent: shell}\n  b: *x\n", want: ":3:6: YAML aliases are not supported"},
		"two documents":  {local: "version: 1\n---\nversion: 1\n", want: "only one YAML document"},
		"not a mapping":  {local: "- a\n", want: ":1:1: the file must be a mapping of keys and values, as sandpit.yaml"},
		"wrong kind":     {local: "sandboxes: {web: {ports: 3000}}\n", want: ":1:26: sandboxes.web.ports: must be a list"},
		"version":        {local: "version: 2\n", want: ":1:10: version: version 2 is not supported"},
		"syntax":         {local: "a: [\n", want: ":1: did not find"},
		"same server":    {local: "mcp: {servers: [{name: x, command: a}, {name: x, command: b}]}\n", want: "mcp.servers[3]"},
		"rule conflict":  {local: "sandboxes: {web: {network: {deny: [registry.npmjs.org]}}}\n", want: "is in allow and in deny (sandboxes.web.network.allow[0])"},
		"shared twice":   {shared: "version: 1\nsandboxes: {web: {agent: a, agent: b}}\n", local: "sandboxes: {web: {agent: c}}\n", inShared: true, want: "the key \"agent\" is given more than once"},
		"shared invalid": {shared: "version: 1\nsandboxes: {web: {mode: fast}}\n", local: "sandboxes: {web: {agent: c}}\n", inShared: true, want: "sandboxes.web.mode"},
		"shared empty":   {shared: "# nothing\n", local: "version: 1\nsandboxes: {web: {}}\n", inShared: true, want: "the file is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			shared := tc.shared
			if shared == "" {
				shared = sharedFile
			}
			f, err := parseLocal(t, shared, tc.local)
			if err == nil {
				t.Fatalf("no error: %+v", f)
			}
			first := leafErrors(t, err)[0]
			file := LocalFileName
			if tc.inShared {
				file = FileName
			}
			if filepath.Base(first.File) != file || first.Pos.File != "" || !strings.Contains(first.Error(), tc.want) {
				t.Errorf("error %q, want %s and %q", first.Error(), file, tc.want)
			}
		})
	}
}

func TestLoadLocal(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	path := write(FileName, "version: 1\nsandboxes: {web: {agent: claude}}\n")
	f, err := Load(path)
	if err != nil || f.Local != "" {
		t.Fatalf("no local file: %+v, %v", f, err)
	}
	local := write(LocalFileName, "sandboxes: {web: {agent: codex}}\n")
	if f, err = Load(path); err != nil || f.Local != local || f.Lookup("web").Agent != "codex" {
		t.Fatalf("with a local file: %+v, %v", f, err)
	}
	// Another file has no local file.
	other := write("dev.yaml", "version: 1\nsandboxes: {web: {agent: claude}}\n")
	if f, err = Load(other); err != nil || f.Local != "" || f.Lookup("web").Agent != "claude" {
		t.Fatalf("another name: %+v, %v", f, err)
	}
	// A local file is not enough.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); !os.IsNotExist(err) {
		t.Fatalf("no shared file: %v", err)
	}
	write(FileName, "version: 1\nsandboxes: {web: {agent: claude}}\n")
	write(LocalFileName, strings.Repeat("#", MaxFileSize+1))
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), LocalFileName+": the file is larger than 256 KiB") {
		t.Fatalf("a large local file: %v", err)
	}
	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(local, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), LocalFileName+": the environment file is not a regular file") {
		t.Fatalf("a folder: %v", err)
	}
	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing"), local); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "a symbolic link to a file that does not exist") {
		t.Fatalf("a broken link: %v", err)
	}
}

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
	if !slices.Equal(f.Keys(), []string{"web", "mine"}) || f.Local != LocalPath(p) || LocalPath(FileName) != LocalFileName {
		t.Errorf("keys %v, local file %s", f.Keys(), f.Local)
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

// The local file and the arguments of the file work together: the merge knows
// the guest port of a port with an argument, and an argument can come from the
// local file.
func TestLocalArgs(t *testing.T) {
	const shared = `version: 1
args: {port: "8080", guest: "3000"}
sandboxes:
  web:
    agent: claude
    model: {provider: ollama, name: qwen3}
    kits: [ghcr.io/acme/lint:1]
    ports: ["${args.port}:3000", "9000:${args.guest}"]
`
	for name, tc := range map[string]struct {
		local string
		ports []string
		kits  int
	}{
		"argument": {local: "args: {port: \"8181\", guest: \"3001\"}\n", ports: []string{"8181:3000", "9000:3001"}, kits: 1},
		"port":     {local: "args: {guest: \"3001\"}\nsandboxes: {web: {ports: [\"4000:3000\"]}}\n", ports: []string{"9000:3001", "4000:3000"}, kits: 1},
		"override": {local: "args: {guest: \"3001\"}\nsandboxes: {web: {ports: !override [\"1234\"], kits: !override [], model: !override }}\n", ports: []string{"1234"}},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := parseLocal(t, shared, tc.local)
			if err != nil {
				t.Fatal(err)
			}
			web := f.Lookup("web")
			if !slices.Equal(web.Ports, tc.ports) || len(web.Kits) != tc.kits || (web.Model == nil) != (tc.kits == 0) {
				t.Errorf("ports %q, kits %+v, model %+v", web.Ports, web.Kits, web.Model)
			}
		})
	}
}

// FuzzParseWithLocal checks that the merge never panics, that each error is
// an *Error with safe text, and that an accepted file is valid.
func FuzzParseWithLocal(f *testing.F) {
	f.Add([]byte(sharedFile), []byte(localFile))
	f.Add([]byte(goodFile), []byte("sandboxes: {web: {ports: [1, \"2:3\"], mounts: [{target: /data}]}}\n"))
	f.Add([]byte(mcpGoodFile), []byte("mcp: {servers: [{name: docs}, 3, [], {name: [a]}]}\n"))
	f.Add([]byte(webFile), []byte("sandboxes: {web: {secrets: {custom: {a: }}, ssh_agent: true}}\n"))
	f.Add([]byte(webFile), []byte("? [a]\n: b\n? {c: d}\n: ~\n"))
	f.Add([]byte("version: 1\nsandboxes: {web: {agent: a, agent: b}}\n"), []byte("sandboxes: {web: {agent: c, agent: d}}\n"))
	f.Fuzz(func(t *testing.T, shared, local []byte) {
		file, err := ParseWithLocal("/fuzz/project/"+FileName, shared, local)
		if err != nil {
			if file != nil {
				t.Fatal("ParseWithLocal returned a file and an error")
			}
			checkFuzzError(t, err)
			return
		}
		if err := file.Validate(); err != nil {
			t.Fatalf("Validate of an accepted file: %v", err)
		}
		for _, k := range file.Keys() {
			if file.Position(join("sandboxes", k)).Line == 0 {
				t.Fatalf("no position for the entry %q", k)
			}
		}
	})
}
