package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestRunKeepsLinkedPaths checks that run sends the workspace, the extra
// folders and the mount sources as given, with their links. The daemon
// mounts the real folders at these paths, so that the sandbox sees the
// paths that the user gave.
func TestRunKeepsLinkedPaths(t *testing.T) {
	h := newHarness(t)
	real := h.workspace("real")
	for _, d := range []string{"app", "lib", "ref"} {
		if err := os.MkdirAll(filepath.Join(real, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(h.wd, "work")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	ws, lib, ref := filepath.Join(link, "app"), filepath.Join(link, "lib"), filepath.Join(link, "ref")
	h.mustRun(0, "run", "claude", ws, lib, "--mount", ref, "--name", "box", "-d")
	var got api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &got)
	if got.Workspace == nil || *got.Workspace != ws {
		t.Errorf("workspace %v, want %s", got.Workspace, ws)
	}
	want := []api.Mount{{Source: lib, Destination: inGuest(t, lib)}, {Source: ref, Destination: inGuest(t, ref)}}
	if got.Mounts == nil || len(*got.Mounts) != 2 || (*got.Mounts)[0] != want[0] || (*got.Mounts)[1] != want[1] {
		t.Errorf("mounts %+v, want %+v", got.Mounts, want)
	}

	// The current folder keeps its links too.
	h2 := newHarness(t)
	h2.wd = ws
	h2.mustRun(0, "run", "codex", "-d")
	got = api.SandboxCreate{}
	h2.body("POST", "/v1/sandboxes", &got)
	if got.Workspace == nil || *got.Workspace != ws {
		t.Errorf("workspace of the current folder %v, want %s", got.Workspace, ws)
	}
}

// TestRunReusesSandboxOfLinkTarget checks that run finds the sandbox of a
// workspace when the user gives a link to it.
func TestRunReusesSandboxOfLinkTarget(t *testing.T) {
	h := newHarness(t)
	real := h.workspace("app")
	link := filepath.Join(h.wd, "app-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &real, State: api.SandboxStateStopped})
	h.mustRun(0, "run", "claude", link, "-d")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Fatalf("run made a new sandbox (%d creates)", n)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/start")); n != 1 {
		t.Fatalf("start requests = %d", n)
	}
}
