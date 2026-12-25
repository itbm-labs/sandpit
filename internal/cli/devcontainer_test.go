package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// devHarness is envHarness with a devcontainer.json file and other files, by
// path in the project folder.
func devHarness(t *testing.T, files map[string]string) (*harness, *setupRecorder) {
	t.Helper()
	h, rec := envHarness(t, envFile)
	for name, text := range files {
		p := filepath.Join(h.wd, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return h, rec
}

const devImageFile = `{
  // The image of the project.
  "image": "mcr.microsoft.com/devcontainers/go:1.27",
  "remoteUser": "vscode",
  "containerEnv": {"GOFLAGS": "-mod=mod", "EDITOR": "vim"},
  "forwardPorts": [8080],
  "initializeCommand": "touch /tmp/never-on-the-host",
  "postCreateCommand": {"a": "go mod download", "b": "make tools"},
  "postStartCommand": "make services",
}`

// setupCommands returns the shell lines that ran in the sandboxes.
func (r *setupRecorder) lines() []string {
	var out []string
	for _, c := range r.list() {
		if line, ok := strings.CutPrefix(c, "sh -c "); ok && !strings.HasPrefix(line, "set -") && !strings.HasPrefix(line, "id -un") {
			out = append(out, line)
		}
	}
	return out
}

func TestRunDevcontainer(t *testing.T) {
	h, rec := devHarness(t, map[string]string{".devcontainer/devcontainer.json": devImageFile})
	rec.fail["sh -c make tools"] = 2
	const askUser = `sh -c id -un && printf '%s\n' "$HOME"`
	rec.out = map[string]string{askUser: "root\n/root\n"}
	h.mustRun(1, "run", "claude", "--devcontainer", "--env", "EDITOR=nano", "--detach")
	if e := h.errs(); !strings.Contains(e, "Ignored: initializeCommand") || !strings.Contains(e, "the command 2 of the dev container (postCreateCommand) exited with code 2") ||
		!strings.Contains(e, "Published the port 127.0.0.1:8080.") {
		t.Errorf("stderr:\n%s", e)
	}
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if str(req.BaseImage) != "mcr.microsoft.com/devcontainers/go:1.27" || req.Template != nil || (*req.Env)["EDITOR"] != "nano" || (*req.Env)["GOFLAGS"] != "-mod=mod" ||
		(*req.Labels)[envfile.LabelDevcontainer] == "" {
		t.Errorf("request %+v", req)
	}
	// The files of the user of the image come first. They go to the user
	// that runs the agent.
	if got := rec.list(); len(got) < 2 || got[0] != askUser || !strings.HasSuffix(got[1], " sh vscode root /root") {
		t.Errorf("commands %q", got)
	}

	// The next run continues with the command that failed, and then runs the
	// commands of the start only when it starts the sandbox.
	rec.fail = map[string]int{}
	h.mustRun(0, "run", "claude", "--devcontainer", "--detach")
	h.mustRun(0, "run", "claude", "--devcontainer", "--detach")
	if got, want := rec.lines(), []string{"go mod download", "make tools", "make tools", "make services"}; !slices.Equal(got, want) {
		t.Errorf("lines %q, want %q", got, want)
	}
	h.mustRun(0, "stop", h.envSandboxes()[0])
	h.mustRun(0, "run", "claude", "--devcontainer", "--detach")
	if got := rec.lines(); len(got) != 5 || got[4] != "make services" {
		t.Errorf("lines %q", got)
	}

	// A change of the file needs a new sandbox.
	if err := os.WriteFile(filepath.Join(h.wd, ".devcontainer", "devcontainer.json"), []byte(`{"image": "other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "run", "claude", "--devcontainer", "--detach")
	if !strings.Contains(h.errs(), "configuration changed after the create") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	if _, err := os.Stat("/tmp/never-on-the-host"); err == nil {
		t.Error("the initializeCommand ran on the host")
	}
}

func TestRunDevcontainerErrors(t *testing.T) {
	h, _ := devHarness(t, nil)
	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, "no devcontainer.json found"},
		{[]string{"--template", "slim"}, "do not work together"},
		{[]string{"--mode", "mountless"}, "needs a workspace"},
	} {
		h.mustRun(exitSandpit, append([]string{"run", "claude", "--devcontainer"}, tt.args...)...)
		if !strings.Contains(h.errs(), tt.want) {
			t.Errorf("%v: stderr:\n%s", tt.args, h.errs())
		}
	}
}

// A Dockerfile is built in a builder sandbox one time.
func TestRunDevcontainerBuild(t *testing.T) {
	h, rec := devHarness(t, map[string]string{
		".devcontainer.json": `{"build": {"dockerfile": "Dockerfile", "target": "dev", "args": {"V": "1"}}}`,
		"Dockerfile":         "FROM debian AS dev\n",
	})
	h.srv.Lock()
	h.srv.Templates = nil
	h.srv.Unlock()
	// The name of the image comes from the Dockerfile, so the first build
	// tells it.
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["x:1"],"Layers":[]}]`)
	h.run("run", "claude", "--devcontainer", "--detach")
	var ref string
	for _, c := range rec.list() {
		if i := strings.Index(c, devImagePrefix); i >= 0 {
			ref = strings.Fields(c[i:])[0]
			if !strings.HasSuffix(c, ref+" --target dev --build-arg V=1") {
				t.Errorf("build command %q", c)
			}
		}
	}
	if !strings.HasPrefix(ref, devImagePrefix+"proj:") {
		t.Fatalf("no build in %q\n%s", rec.list(), h.errs())
	}
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["`+ref+`"],"Layers":[]}]`)
	h.mustRun(0, "run", "claude", "--devcontainer", "--detach")
	names := h.envSandboxes()
	h.mustRun(0, "rm", "-f", names[0])
	h.mustRun(0, "run", "claude", "--devcontainer", "--detach")
	if !strings.Contains(h.errs(), "Using the image "+ref+" of an earlier build") {
		t.Errorf("stderr:\n%s", h.errs())
	}
}

// An agent in the workspace changes the build context while the build starts.
func TestRunDevcontainerSwappedContext(t *testing.T) {
	h, rec := devHarness(t, map[string]string{
		".devcontainer.json": `{"build": {"dockerfile": "Dockerfile", "context": "ctx"}}`,
		"Dockerfile":         "FROM debian\nCOPY . /src\n",
		"ctx/a":              "",
	})
	ctx, outside := filepath.Join(h.wd, "ctx"), t.TempDir()
	if err := os.Symlink(outside, ctx+".link"); err != nil {
		t.Skip(err)
	}
	h.srv.Lock()
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		if len(x.Cmd) > 0 && x.Cmd[0] == "mkdir" {
			if err := errors.Join(os.RemoveAll(ctx), os.Rename(ctx+".link", ctx)); err != nil {
				t.Error(err)
			}
		}
		return rec.run(x)
	}
	h.srv.Unlock()
	h.mustRun(exitSandpit, "run", "claude", "--devcontainer", "--detach")
	if !strings.Contains(h.errs(), "changed while the command ran") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	// The builder with the build cache can stay for the next build.
	others := slices.DeleteFunc(h.envSandboxes(), func(n string) bool { return strings.HasPrefix(n, "sandpit-build-") })
	if slices.ContainsFunc(rec.list(), func(c string) bool { return strings.Contains(c, "docker build") }) || len(others) != 0 {
		t.Errorf("commands %q, sandboxes %q", rec.list(), others)
	}
}

func TestEnvUpDevcontainer(t *testing.T) {
	h, rec := devHarness(t, map[string]string{
		".devcontainer/devcontainer.json": devImageFile,
		"sandpit.yaml":                    "version: 1\nsandboxes:\n  web:\n    agent: claude\n    devcontainer: true\n    env: {EDITOR: nano}\n    setup: [\"npm ci\"]\n",
	})
	h.mustRun(0, "env", "up", "--dry-run")
	for _, want := range []string{`! uses the image "mcr.microsoft.com/devcontainers/go:1.27"`, "ignores initializeCommand of the dev container",
		"publish the port 127.0.0.1:8080", `sets the variable GOFLAGS to "-mod=mod"`, `run once in the guest: "go mod download"`} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("the plan has no %q:\n%s", want, h.out())
		}
	}
	h.mustRun(0, "env", "up", "--yes")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if str(req.BaseImage) == "" || (*req.Env)["EDITOR"] != "nano" {
		t.Errorf("request %+v", req)
	}
	if got, want := rec.lines(), []string{"go mod download", "make tools", "make services", "npm ci"}; !slices.Equal(got, want) {
		t.Errorf("lines %q, want %q", got, want)
	}
	// A change of devcontainer.json asks again and is drift.
	p := filepath.Join(h.wd, ".devcontainer", "devcontainer.json")
	if err := os.WriteFile(p, []byte(strings.Replace(devImageFile, "go:1.27", "go:1.28", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(exitSandpit, "env", "up", "--no-input")
	if !strings.Contains(h.errs(), "the file changed after you accepted it") || !strings.Contains(h.errs(), "drift: devcontainer is version") {
		t.Errorf("stderr:\n%s", h.errs())
	}
}

// A message about a setup line has its number in the list of the entry, and a
// message about a command of the dev container tells the file.
func TestEnvUpDevcontainerSetupFails(t *testing.T) {
	h, rec := devHarness(t, map[string]string{
		".devcontainer/devcontainer.json": devImageFile,
		"sandpit.yaml":                    "version: 1\nsandboxes:\n  web:\n    agent: claude\n    devcontainer: true\n    setup: [\"npm ci\", \"npm test\"]\n",
	})
	rec.fail["sh -c make tools"] = 2
	h.mustRun(exitFailed, "env", "up", "--yes")
	if e := h.errs(); !strings.Contains(e, "Error: web: the devcontainer.json command 2 (postCreateCommand) exited with code 2. The sandbox stays. Correct the command,") {
		t.Errorf("stderr:\n%s", e)
	}
	rec.fail = map[string]int{"sh -c npm test": 3}
	h.mustRun(exitFailed, "env", "up", "--yes")
	for _, want := range []string{"web: Running devcontainer.json command 3 of 3 (postStartCommand)\n", "web: Running setup line 1 of 2\n",
		"Error: web: setup line 2 exited with code 3 (npm test). The sandbox stays. Correct the line,"} {
		if e := h.errs(); !strings.Contains(e, want) {
			t.Errorf("stderr has no %q:\n%s", want, e)
		}
	}
}

// In review mode, a sandbox gets no bind mount of the file, and the next run
// knows the sandbox again.
func TestRunDevcontainerReview(t *testing.T) {
	h, _ := devHarness(t, map[string]string{
		".devcontainer.json": `{"image": "example.com/x:1", "mounts": ["source=${localWorkspaceFolder}/cache,target=/cache,type=bind"]}`,
		"cache/x":            "",
	})
	h.mustRun(0, "run", "claude", "--devcontainer", "--mode", "review", "--detach")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.Mounts != nil || !strings.Contains(h.errs(), "Ignored: mounts") {
		t.Errorf("mounts %+v, stderr:\n%s", req.Mounts, h.errs())
	}
	h.mustRun(0, "run", "claude", "--devcontainer", "--mode", "review", "--detach")
	if strings.Contains(h.errs(), "configuration changed") {
		t.Errorf("stderr:\n%s", h.errs())
	}
}
