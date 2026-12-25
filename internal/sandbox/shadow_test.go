package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// shadowWorkspace returns a workspace with files, folders and links.
func shadowWorkspace(t *testing.T) string {
	t.Helper()
	ws := workspaceDir(t, "web")
	for _, d := range []string{"node_modules", "config"} {
		if err := os.Mkdir(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{".env", "config/key.pem"} {
		if err := os.WriteFile(filepath.Join(ws, f), []byte("SECRET"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"link.env": ".env", "linkdir": "config"} {
		if err := os.Symlink(target, filepath.Join(ws, link)); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

func TestResolveShadows(t *testing.T) {
	ws := shadowWorkspace(t)
	info := workspace.Info{Path: ws, RealPath: ws}
	for _, c := range []struct {
		in, paths, files, typed []string
		err                     string
	}{
		{in: []string{".env", "node_modules"}, paths: []string{".env", "node_modules"}, files: []string{".env"}, typed: []string{".env:file", "node_modules"}},
		{in: []string{ws + "/config/key.pem"}, paths: []string{"config/key.pem"}, files: []string{"config/key.pem"}, typed: []string{ws + "/config/key.pem:file"}},
		// The host does not have the path.
		{in: []string{"dist", ".env.local:file"}, paths: []string{".env.local", "dist"}, files: []string{".env.local"}, typed: []string{"dist", ".env.local:file"}},
		{in: []string{".env:file"}, paths: []string{".env"}, files: []string{".env"}, typed: []string{".env:file"}},
		{in: []string{"new/dir/.env:file"}, paths: []string{"new/dir/.env"}, files: []string{"new/dir/.env"}, typed: []string{"new/dir/.env:file"}},
		{in: []string{"node_modules:file"}, err: "is a folder, not a file"},
		{in: []string{"link.env"}, err: "is a symbolic link"},
		{in: []string{"linkdir"}, err: "is a symbolic link"},
		{in: []string{":file"}, err: "bad shadow path"},
		{in: []string{"../.env:file"}, err: "is not in the workspace"},
		{in: []string{".env", ".env:file"}, err: "in the list twice"},
		{in: []string{"config", "config/key.pem"}, err: "which hides it"},
		{in: []string{".env", ".env/x"}, err: "which is a file"},
	} {
		got, xerr := resolveShadows(c.in, info)
		if c.err != "" {
			if xerr == nil || xerr.Code != CodeInvalid || !strings.Contains(xerr.Message, c.err) {
				t.Errorf("%q: %+v, want an error with %q", c.in, xerr, c.err)
			}
			continue
		}
		if xerr != nil {
			t.Errorf("%q: %v", c.in, xerr)
			continue
		}
		abs := func(in []string) (out []string) {
			for _, p := range in {
				out = append(out, ws+"/"+p)
			}
			return out
		}
		if !slices.Equal(got.paths, abs(c.paths)) || !slices.Equal(got.files, abs(c.files)) || !slices.Equal(got.typed, c.typed) {
			t.Errorf("%q: %+v", c.in, got)
		}
	}
}

// TestShadowFile checks that the driver gets the type of a shadow, also
// after a restart of the daemon, when the host no longer has the file.
func TestShadowFile(t *testing.T) {
	te := newTestEnv(t)
	ws := shadowWorkspace(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Shadows: []string{"node_modules", ".env"}, Start: true})
	if !slices.Equal(sb.Shadows, []string{ws + "/.env", ws + "/node_modules"}) || !slices.Equal(sb.ShadowFiles, []string{ws + "/.env"}) {
		t.Fatalf("shadows %v, files %v", sb.Shadows, sb.ShadowFiles)
	}
	check := func(spec backend.Spec) {
		t.Helper()
		if len(spec.Shadows) != 2 || !spec.Shadows[0].File || spec.Shadows[1].File {
			t.Errorf("shadows of the spec: %+v", spec.Shadows)
		}
	}
	check(te.drv.spec(sb.ID))
	if err := os.Remove(filepath.Join(ws, ".env")); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	te.reopen()
	te.mustOp(te.m.Start(bg, sb.Name))
	check(te.drv.spec(sb.ID))
}

// TestShadowFileWorktree checks that a shadow is a file in a new worktree,
// which does not have the untracked file of the repository.
func TestShadowFileWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	te := newTestEnv(t)
	repo := shadowWorkspace(t)
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Worktree: "feature-x", Shadows: []string{".env", "dist"}})
	wt := repo + ".worktrees/feature-x"
	if !slices.Equal(sb.Shadows, []string{wt + "/.env", wt + "/dist"}) || !slices.Equal(sb.ShadowFiles, []string{wt + "/.env"}) {
		t.Fatalf("shadows %v, files %v", sb.Shadows, sb.ShadowFiles)
	}
}

// TestMoveShadowFile checks that a shadow file stays a file on another host,
// which does not have the file.
func TestMoveShadowFile(t *testing.T) {
	src, _ := newMoveSource(t)
	dst := newMoveTarget(t)
	src.create(CreateRequest{Agent: "claude", Name: "mover", Workspace: shadowWorkspace(t), Shadows: []string{".env", "node_modules"}})
	ws := workspaceDir(t, "other")
	plan, _, op := moveSandbox(t, src, dst, "mover", ImportOptions{Workspace: ws})
	if !hasWarning(plan, "The shadow folders and files start empty.") {
		t.Errorf("warnings %q", plan.Warnings)
	}
	if op.Sandbox == nil {
		t.Fatalf("operation %+v", op)
	}
	got := dst.get("mover")
	if !slices.Equal(got.Shadows, []string{ws + "/.env", ws + "/node_modules"}) || !slices.Equal(got.ShadowFiles, []string{ws + "/.env"}) {
		t.Errorf("shadows %v, files %v", got.Shadows, got.ShadowFiles)
	}
}
