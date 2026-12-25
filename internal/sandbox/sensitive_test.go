package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// testHome makes a home folder with an SSH key and a project, and makes it
// the home folder of the process.
func testHome(t *testing.T) string {
	t.Helper()
	// The messages have real paths.
	home := realTempDir(t)
	for _, d := range []string{".ssh", "code/app"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestCreateSensitiveFolder(t *testing.T) {
	ctx := context.Background()
	home := testHome(t)
	project := filepath.Join(home, "code", "app")
	keys := backend.Mount{Source: filepath.Join(home, ".ssh"), Destination: "/keys", ReadOnly: true}
	for _, tc := range []struct {
		name string
		req  CreateRequest
		want []string
	}{
		{"home", CreateRequest{Workspace: home}, []string{"the workspace " + home + " is your home folder", "~/.ssh (SSH keys)"}},
		{"parent", CreateRequest{Workspace: filepath.Dir(home)}, []string{"holds your home folder " + home}},
		{"review mode", CreateRequest{Workspace: home, Mode: ModeReview}, []string{"is your home folder"}},
		{"keys", CreateRequest{Workspace: filepath.Join(home, ".ssh")}, []string{"has private data", "~/.ssh (SSH keys)"}},
		{"mount", CreateRequest{Workspace: project, Mounts: []backend.Mount{keys}}, []string{"the mount " + keys.Source}},
		{"mountless with a mount", CreateRequest{Mounts: []backend.Mount{keys}}, []string{"the mount " + keys.Source}},
		{"both", CreateRequest{Workspace: home, Mounts: []backend.Mount{keys}}, []string{"the workspace " + home, "the mount " + keys.Source}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t)
			tc.req.Agent = "claude"
			_, err := te.m.Create(ctx, tc.req)
			xerr := wantCode(t, err, CodeForbidden)
			if xerr.Reason != ReasonSensitiveFolder || !strings.Contains(xerr.Hint, "--mode mountless") || !strings.Contains(xerr.Hint, "--allow-sensitive-folders") {
				t.Errorf("error = %+v", xerr)
			}
			for _, w := range tc.want {
				if !strings.Contains(xerr.Message, w) {
					t.Errorf("message = %q, want %q", xerr.Message, w)
				}
			}
			if list := te.m.List(ctx, ListFilter{}); len(list) != 0 {
				t.Errorf("the refused create left %d sandboxes", len(list))
			}
			tc.req.AllowSensitive = true
			if _, err := te.m.Create(ctx, tc.req); err != nil {
				t.Errorf("with AllowSensitive: %v", err)
			}
		})
	}
	te := newTestEnv(t)
	te.create(CreateRequest{Agent: "claude", Workspace: project})
}

// A sandbox that exists keeps its workspace: only a new one needs the
// answer of the user.
func TestReuseSensitiveFolder(t *testing.T) {
	home := testHome(t)
	te := newTestEnv(t)
	first := te.create(CreateRequest{Agent: "claude", Workspace: home, AllowSensitive: true})
	again := te.create(CreateRequest{Agent: "claude", Workspace: home, Start: true})
	if again.ID != first.ID {
		t.Errorf("the second create made sandbox %s, want %s", again.ID, first.ID)
	}
}

// A refused create makes no worktree.
func TestSensitiveMountWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	home := testHome(t)
	te := newTestEnv(t)
	made := false
	te.mi.createWorktree = func(context.Context, string, workspace.WorktreeOptions) (*workspace.Worktree, error) {
		made = true
		return nil, os.ErrInvalid
	}
	repo := filepath.Join(home, "code", "app")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	_, err := te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: repo, Worktree: "new",
		Mounts: []backend.Mount{{Source: filepath.Join(home, ".ssh"), Destination: "/keys"}}})
	if xerr := wantCode(t, err, CodeForbidden); xerr.Reason != ReasonSensitiveFolder || made {
		t.Errorf("error = %+v, worktree made = %v", xerr, made)
	}
}

// The home folder usually holds the folders of Sandpit. Then no flag can
// accept it, and the message says so.
func TestHomeHoldsSandpit(t *testing.T) {
	home := testHome(t)
	link := filepath.Join(realTempDir(t), "home")
	if err := os.Symlink(home, link); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	// The Sandpit folder does not exist yet, and its path can have a link.
	for _, h := range []string{home, link} {
		te := newTestEnv(t)
		te.mi.protected = append(te.mi.protected, filepath.Join(h, ".local", "share", "sandpit"))
		_, err := te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: home, AllowSensitive: true})
		xerr := wantCode(t, err, CodeForbidden)
		if xerr.Reason != "" || !strings.Contains(xerr.Message, "is your home folder") || !strings.Contains(xerr.Message, "It also holds the Sandpit folder") ||
			!strings.Contains(xerr.Hint, "--mode mountless") || strings.Contains(xerr.Hint, "allow") {
			t.Errorf("%s: error = %+v", h, xerr)
		}
	}
}

// An update with a new mount has the same check as a create.
func TestUpdateSensitiveMount(t *testing.T) {
	ctx := context.Background()
	home := testHome(t)
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: filepath.Join(home, "code", "app")})
	req := UpdateRequest{AddMounts: []backend.Mount{{Source: filepath.Join(home, ".ssh"), Destination: "~/keys", ReadOnly: true}}}
	_, err := te.m.Update(ctx, sb.ID, req)
	if xerr := wantCode(t, err, CodeForbidden); xerr.Reason != ReasonSensitiveFolder || !strings.Contains(xerr.Message, "~/.ssh (SSH keys)") {
		t.Errorf("error = %+v", xerr)
	}
	req.AllowSensitive = true
	got, err := te.m.Update(ctx, sb.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	_, guest, _, _ := te.mi.agentIdentity(sb)
	if n := len(got.Mounts); n != 2 || got.Mounts[1].Destination != guest+"/keys" {
		t.Errorf("mounts = %+v", got.Mounts)
	}
	// The same path removes it.
	if got, err = te.m.Update(ctx, sb.ID, UpdateRequest{RemoveMounts: []string{"~/keys"}}); err != nil || len(got.Mounts) != 1 {
		t.Errorf("remove: %+v, %v", got, err)
	}
}
