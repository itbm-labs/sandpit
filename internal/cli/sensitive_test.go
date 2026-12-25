package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// sensitiveHarness is a harness whose home folder has an SSH key, with a
// project folder in the home folder.
func sensitiveHarness(t *testing.T) (h *harness, home, project string) {
	t.Helper()
	h = newHarness(t)
	home = h.workspace("users/sam")
	project = h.workspace("users/sam/code/app")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.homeFolders = func(string) []string { return []string{home} }
	h.setSecret("anthropic", nil)
	return h, home, project
}

func TestSensitiveFolderAsks(t *testing.T) {
	h, home, project := sensitiveHarness(t)
	h.term.isTerm = true

	// The default answer is no, and nothing changes.
	for _, answer := range []string{"\n", "n\n", ""} {
		h.stdin = strings.NewReader(answer)
		if code := h.run("create", "claude", home); code == 0 {
			t.Fatalf("answer %q: exit 0", answer)
		}
		if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
			t.Fatalf("answer %q: %d create requests", answer, n)
		}
	}
	for _, want := range []string{"the workspace " + home + " is your home folder", "~/.ssh (SSH keys)", "[y/N]"} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr = %q, want %q", h.errs(), want)
		}
	}

	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "create", "claude", home)
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.AllowSensitiveFolders == nil || !*req.AllowSensitiveFolders {
		t.Errorf("request = %+v", req)
	}

	// A project folder needs no question, and no field.
	h.stdin = strings.NewReader("")
	h.mustRun(0, "create", "claude", project)
	req = api.SandboxCreate{}
	h.body("POST", "/v1/sandboxes", &req)
	if req.AllowSensitiveFolders != nil {
		t.Errorf("request = %+v", req)
	}
}

func TestSensitiveFolderNoInput(t *testing.T) {
	h, home, project := sensitiveHarness(t)
	keys := filepath.Join(home, ".ssh")
	h.mustRun(125, "create", "claude", project, "--mount", keys+":/keys:ro")
	if !strings.Contains(h.errs(), "the mount "+keys) || !strings.Contains(h.errs(), "--allow-sensitive-folders") || !strings.Contains(h.errs(), "--mode mountless") {
		t.Errorf("stderr = %q", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Fatalf("%d create requests", n)
	}
	h.mustRun(0, "create", "claude", project, "--mount", keys+":/keys:ro", "--allow-sensitive-folders")

	// An old daemon has no check, and it refuses the field.
	h.srv.Info.Features = nil
	h.mustRun(0, "create", "claude", home, "--allow-sensitive-folders")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.AllowSensitiveFolders != nil {
		t.Errorf("request to an old daemon = %+v", req)
	}
}

// The daemon finds a folder that the CLI does not know, for example on a
// remote host. The CLI asks, and sends the request again.
func TestSensitiveFolderOfDaemon(t *testing.T) {
	h := newHarness(t)
	h.setSecret("anthropic", nil)
	ws := h.workspace("srv")
	h.srv.SensitiveFolders = map[string]string{ws: "the workspace /srv has private data"}
	h.mustRun(125, "create", "claude", ws)
	if !strings.Contains(h.errs(), "the workspace /srv has private data") || !strings.Contains(h.errs(), "--allow-sensitive-folders") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("yes\n")
	h.mustRun(0, "create", "claude", ws)
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.AllowSensitiveFolders == nil || !*req.AllowSensitiveFolders {
		t.Errorf("request = %+v", req)
	}
}

// No answer can accept a folder that holds the folders of Sandpit.
func TestHomeHoldsSandpitFolders(t *testing.T) {
	h, home, _ := sensitiveHarness(t)
	h.term.isTerm = true
	h.paths.DataDir = filepath.Join(home, ".local", "share", "sandpit")
	h.stdin = strings.NewReader("y\n")
	for _, args := range [][]string{{"--allow-sensitive-folders=false"}, {"--allow-sensitive-folders"}, nil} {
		h.mustRun(125, append([]string{"create", "claude", home}, args...)...)
		if !strings.Contains(h.errs(), "It also holds the Sandpit folder") || strings.Contains(h.errs(), "[y/N]") {
			t.Errorf("%q: stderr = %q", args, h.errs())
		}
	}
	// The error comes before the question for a login. ~/.config holds the
	// folder with the settings.
	h.paths.ConfigDir = filepath.Join(home, ".config", "sandpit")
	if err := os.MkdirAll(h.paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{home, filepath.Join(home, ".config")} {
		h.mustRun(125, "run", "codex", dir, "--allow-sensitive-folders")
		if !strings.Contains(h.errs(), "holds the Sandpit folder") || strings.Contains(h.errs(), "OpenAI") || strings.Contains(h.errs(), "openai") {
			t.Errorf("%s: stderr = %q", dir, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d create requests", n)
	}
}

func TestEnvUpSensitiveFolder(t *testing.T) {
	h, home, project := sensitiveHarness(t)
	file := filepath.Join(project, "sandpit.yaml")
	text := "version: 1\nsandboxes:\n  web:\n    agent: claude\n    mounts:\n      - source: " + filepath.Join(home, ".ssh") + "\n        target: /keys\n        read_only: true\n"
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	h.wd = project
	h.mustRun(125, "env", "up", "--yes")
	if !strings.Contains(h.errs(), "~/.ssh (SSH keys)") || len(h.srv.RequestsTo("POST", "/v1/sandboxes")) != 0 {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "env", "up", "--yes", "--allow-sensitive-folders")
}

// update asks for a sensitive folder too.
func TestUpdateSensitiveFolder(t *testing.T) {
	h, home, project := sensitiveHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workspace: &project, Mounts: []api.Mount{{Source: project, Destination: project}}})
	mount := filepath.Join(home, ".ssh") + ":~/.ssh:ro"
	h.mustRun(125, "update", "box", "--mount", mount)
	if !strings.Contains(h.errs(), "~/.ssh (SSH keys)") || !strings.Contains(h.errs(), "--allow-sensitive-folders") {
		t.Errorf("stderr = %q", h.errs())
	}
	if n := len(h.srv.RequestsTo("PATCH", "/v1/sandboxes/box")); n != 0 {
		t.Fatalf("%d update requests", n)
	}
	h.mustRun(0, "update", "box", "--mount", mount, "--allow-sensitive-folders")
	var req api.SandboxUpdate
	h.body("PATCH", "/v1/sandboxes/box", &req)
	if req.AllowSensitiveFolders == nil || !*req.AllowSensitiveFolders {
		t.Errorf("request = %+v", req)
	}
}
