package devcontainer

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// workspace makes a workspace with the files, by relative path, and returns
// its real path.
func workspace(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := realpath.Eval(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// load loads text as .devcontainer/devcontainer.json of a workspace with the
// files.
func load(t *testing.T, text string, files map[string]string) (*Config, string, error) {
	t.Helper()
	all := map[string]string{".devcontainer/devcontainer.json": text}
	maps.Copy(all, files)
	ws := workspace(t, all)
	p, err := Find(ws)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(p, ws, "/w/app")
	return c, ws, err
}

func (c *Config) ignores(key string) string {
	for _, n := range c.Ignored {
		if n.Key == key {
			return n.Reason
		}
	}
	return ""
}

// A configuration in the style of the Node.js template: an image, a
// forwarded port and a command.
func TestImage(t *testing.T) {
	c, _, err := load(t, `// For format details, see https://aka.ms/devcontainer.json.
{
	"name": "Node.js & TypeScript",
	/* Or use a Dockerfile. */
	"image": "mcr.microsoft.com/devcontainers/typescript-node:1-22-bookworm",
	"forwardPorts": [3000, "5173", "db:5432"],
	"appPort": ["8080:80", 3000],
	"postCreateCommand": "yarn install", // after the create
	"customizations": {"vscode": {"extensions": ["dbaeumer.vscode-eslint",]}},
	"remoteUser": "node",
}
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "Node.js & TypeScript" || c.Image != "mcr.microsoft.com/devcontainers/typescript-node:1-22-bookworm" || c.Build != nil || c.User != "node" {
		t.Errorf("config %+v", c)
	}
	if want := []Port{{3000, 3000}, {5173, 5173}, {8080, 80}}; !slices.Equal(c.Ports, want) {
		t.Errorf("ports %v, want %v", c.Ports, want)
	}
	if want := []Line{{"postCreateCommand", "yarn install"}}; !slices.Equal(c.Create, want) {
		t.Errorf("commands %v", c.Create)
	}
	if !strings.Contains(c.ignores("forwardPorts"), "another container") || c.ignores("customizations") == "" {
		t.Errorf("ignored %+v", c.Ignored)
	}
}

// A configuration in the style of a Go service: a Dockerfile, arguments of
// docker run, mounts and all kinds of commands.
func TestDockerfile(t *testing.T) {
	c, ws, err := load(t, `{
  "build": {
    "dockerfile": "Dockerfile",
    "context": "..",
    "args": {"VARIANT": "1.27-bookworm", "NAME": "${localWorkspaceFolderBasename}"},
    "target": "dev",
    "cacheFrom": "example.com/cache"
  },
  "runArgs": ["--cap-add=SYS_PTRACE", "--network=host"],
  "privileged": true,
  "initializeCommand": "docker pull example.com/x",
  "containerEnv": {"GOFLAGS": "-mod=mod", "WS": "${containerWorkspaceFolder}/cmd"},
  "remoteEnv": {
    "LOCAL": "${localEnv:HOME}",
    "TOKEN": "${localEnv:GH_TOKEN:none}",
    "MORE": "${containerEnv:GOFLAGS} -v",
    "PATH": "${containerEnv:PATH}:/opt/bin"
  },
  "mounts": [
    "source=${localWorkspaceFolder}/cache,target=/cache,type=bind,readonly",
    "source=${localEnv:HOME}/.ssh,target=/home/vscode/.ssh,type=bind",
    {"source": "/", "target": "/host", "type": "bind"},
    "source=/var/run/docker.sock,target=/var/run/docker.sock,type=bind",
    {"source": "modules", "target": "${containerWorkspaceFolder}/node_modules", "type": "volume"},
    "source=go,target=/go/pkg,type=volume"
  ],
  "postStartCommand": ["echo", "it's up"],
  "postCreateCommand": {"tidy": "go mod tidy", "tools": ["go", "install", "example.com/x@v1"]},
  "onCreateCommand": "id",
  "postAttachCommand": "date",
  "notAKey": 1
}`, map[string]string{".devcontainer/Dockerfile": "FROM golang\nRUN id\n", "cache/x": ""})
	if err != nil {
		t.Fatal(err)
	}
	b := c.Build
	if b == nil || b.Context != ws || b.Dockerfile != filepath.Join(ws, ".devcontainer", "Dockerfile") || b.Target != "dev" ||
		b.Args["NAME"] != filepath.Base(ws) || b.NeedsContext || len(b.Digest) != 64 {
		t.Errorf("build %+v", b)
	}
	if want := map[string]string{"GOFLAGS": "-mod=mod", "WS": "/w/app/cmd", "TOKEN": "none", "MORE": "-mod=mod -v"}; !maps.Equal(c.Env, want) {
		t.Errorf("env %v, want %v", c.Env, want)
	}
	if want := []Mount{{Source: filepath.Join(ws, "cache"), Target: "/cache", ReadOnly: true}}; !slices.Equal(c.Mounts, want) {
		t.Errorf("mounts %+v", c.Mounts)
	}
	if !slices.Equal(c.Shadows, []string{"node_modules"}) {
		t.Errorf("shadows %q", c.Shadows)
	}
	if want := []string{"id", "go mod tidy", "go install example.com/x@v1"}; !slices.Equal(Lines(c.Create), want) {
		t.Errorf("create %q, want %q", Lines(c.Create), want)
	}
	if want := []string{`echo 'it'\''s up'`}; !slices.Equal(Lines(c.Start), want) {
		t.Errorf("start %q, want %q", Lines(c.Start), want)
	}
	for key, want := range map[string]string{
		"initializeCommand":           "runs no command of the file on the host",
		"runArgs":                     "docker run",
		"privileged":                  "rights",
		"remoteEnv.LOCAL":             "the variable HOME",
		"remoteEnv.PATH":              "the variable PATH",
		"mounts /home/vscode/.ssh":    "the variable HOME",
		"mounts /host":                "outside the workspace",
		"mounts /var/run/docker.sock": "Docker Engine of the host",
		"mounts /go/pkg":              "needs no volume",
		"postAttachCommand":           "attach",
		"build.cacheFrom":             "keeps the image",
		"notAKey":                     "does not know",
	} {
		if got := c.ignores(key); !strings.Contains(got, want) {
			t.Errorf("reason of %s: %q, want %q", key, got, want)
		}
	}
	// The host variable HOME is nowhere in the result.
	out, err := json.Marshal(c)
	if home := os.Getenv("HOME"); err != nil || len(home) > 1 && strings.Contains(string(out), home+"/.ssh") {
		t.Errorf("the result has the home folder: %s, %v", out, err)
	}
}

// The Dockerfile, the build context and the sources of the mounts can change
// after Load.
func TestChanged(t *testing.T) {
	c, ws, err := load(t, `{"build": {"dockerfile": "Dockerfile"}, "mounts": ["source=${localWorkspaceFolder}/cache,target=/cache,type=bind"]}`,
		map[string]string{".devcontainer/Dockerfile": "FROM golang\n", "cache/x": ""})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := c.Build.ReadDockerfile(); err != nil || string(b) != "FROM golang\n" || c.CheckPaths() != nil {
		t.Fatalf("%q, %v, %v", b, err, c.CheckPaths())
	}
	if err := os.WriteFile(c.Build.Dockerfile, []byte("FROM other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Build.ReadDockerfile(); err == nil {
		t.Error("ReadDockerfile takes another file")
	}
	cache := filepath.Join(ws, "cache")
	if err := os.RemoveAll(cache); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), cache); err != nil {
		t.Skip(err)
	}
	if c.CheckPaths() == nil {
		t.Error("CheckPaths takes a link")
	}
}

func TestErrors(t *testing.T) {
	for _, tt := range []struct{ name, text, want string }{
		{"compose", `{"dockerComposeFile": "docker-compose.yml", "service": "app"}`, "uses Docker Compose"},
		{"no image", `{"name": "x"}`, "no image and no Dockerfile"},
		{"syntax", "{\n  \"image\": \"x\"\n  \"name\": 1\n}", "line 3: invalid character"},
		{"comment", "{\n/* no end", "line 2: the comment has no end"},
		{"after", `{"image": "x"} {}`, "text after the end"},
		{"list", `[1]`, "the file must be an object"},
		{"type", `{"image": 1}`, "image: must be a string"},
		{"host variable", `{"image": "${localEnv:IMG}"}`, "image: the value needs the variable IMG"},
		{"outside", `{"build": {"dockerfile": "../../Dockerfile"}}`, "does not exist"},
		{"context outside", `{"build": {"dockerfile": "Dockerfile", "context": "../.."}}`, "the build context \""},
		{"link outside", `{"build": {"dockerfile": "link"}}`, "is outside the workspace"},
		{"port", `{"image": "x", "forwardPorts": [70000]}`, `"70000" is not a port`},
		{"user", `{"image": "x", "remoteUser": "a b; c"}`, "is not the name of a user"},
		{"env name", `{"image": "x", "containerEnv": {"A=B": "x"}}`, "the name of the variable is not valid"},
		{"command", `{"image": "x", "postCreateCommand": 4}`, "postCreateCommand: must be a string"},
		{"empty", "", "the file is empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ws := workspace(t, map[string]string{".devcontainer.json": tt.text, "Dockerfile": "FROM x"})
			if tt.name == "link outside" {
				other := filepath.Join(workspace(t, map[string]string{"Dockerfile": "FROM y"}), "Dockerfile")
				if err := os.Symlink(other, filepath.Join(ws, "link")); err != nil {
					t.Skip(err)
				}
			}
			p, err := Find(ws)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Load(p, ws, "/w/app"); err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), ".devcontainer.json: ") {
				t.Errorf("error %v, want %q", err, tt.want)
			}
		})
	}
}

func TestFind(t *testing.T) {
	ws := workspace(t, map[string]string{"x": ""})
	if _, err := Find(ws); !errors.Is(err, ErrNotFound) {
		t.Errorf("error %v", err)
	}
	ws = workspace(t, map[string]string{".devcontainer/a/devcontainer.json": "{}"})
	if p, err := Find(ws); err != nil || p != filepath.Join(ws, ".devcontainer", "a", "devcontainer.json") {
		t.Errorf("Find = %s, %v", p, err)
	}
	ws = workspace(t, map[string]string{".devcontainer/a/devcontainer.json": "{}", ".devcontainer/b/devcontainer.json": "{}"})
	if _, err := Find(ws); err == nil || !strings.Contains(err.Error(), "has 2 devcontainer.json files") {
		t.Errorf("error %v", err)
	}
}

// The key of the image changes with the Dockerfile, and the digest with each
// part of the file.
func TestDigests(t *testing.T) {
	const text = `{"build": {"dockerfile": "Dockerfile"}, "postCreateCommand": "a"}`
	one, _, err1 := load(t, text, map[string]string{".devcontainer/Dockerfile": "FROM x\nCOPY . /x\n"})
	two, _, err2 := load(t, text, map[string]string{".devcontainer/Dockerfile": "FROM y\n"})
	three, _, err3 := load(t, strings.Replace(text, `"a"`, `"b"`, 1), map[string]string{".devcontainer/Dockerfile": "FROM y\n"})
	if err := errors.Join(err1, err2, err3); err != nil {
		t.Fatal(err)
	}
	if one.ImageKey() == two.ImageKey() || two.ImageKey() != three.ImageKey() || two.Digest() == three.Digest() || !one.Build.NeedsContext {
		t.Errorf("keys %s %s %s", one.ImageKey(), two.ImageKey(), three.ImageKey())
	}
	before := one.Digest()
	one.Ignored = append(one.Ignored, Note{"mounts", "a reason"})
	if one.Digest() != before {
		t.Error("a note changes the digest")
	}
}

// FuzzRead checks that no file crashes the reader, that no command of the
// host and no path outside the workspace comes out, and that all texts are
// safe for a terminal.
func FuzzRead(f *testing.F) {
	f.Add(`{"image": "x", "mounts": ["source=/etc,target=/e,type=bind"], "postCreateCommand": {"a": ["b"]}} // c`)
	f.Add("{\"image\": \"x\", \"forwardPorts\": [1, \"2:3\"], \"containerEnv\": {\"A\": \"${localEnv:B:c}\"},}")
	f.Add("{\"image\": \"\\\"/*\", \"a\\u001b\": 1}")
	ws, err := realpath.Eval(f.TempDir())
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, text string) {
		r := &reader{c: &Config{Path: filepath.Join(ws, ".devcontainer.json"), Env: map[string]string{}}, workspace: ws, guest: "/w/app"}
		if err := r.read([]byte(text)); err != nil {
			return
		}
		c := r.c
		if len(c.Create)+len(c.Start) > MaxCommands || len(c.Ports) > maxPorts || c.Image == "" && c.Build == nil {
			t.Fatalf("limits: %+v", c)
		}
		for _, m := range c.Mounts {
			if rel, err := filepath.Rel(ws, m.Source); err != nil || !filepath.IsLocal(rel) {
				t.Fatalf("a mount outside the workspace: %+v", m)
			}
		}
		for _, n := range c.Ignored {
			if strings.ContainsFunc(n.Key+n.Reason, func(r rune) bool { return r < ' ' || r == 0x7f }) {
				t.Fatalf("control character in %+q", n)
			}
		}
		if c.Digest() == "" {
			t.Fatal("no digest")
		}
	})
}
