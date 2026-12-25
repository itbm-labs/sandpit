package sandbox

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/waittest"
	"github.com/itbm-labs/sandpit/internal/workspace"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// alertsOf returns the alerts in the events that ch has now, or gets until
// it is quiet for a short time.
func alertsOf(ch <-chan events.Event, quiet time.Duration) []events.Alert {
	var out []events.Alert
	for _, ev := range waittest.Drain(ch, quiet) {
		if a, ok := ev.Data.(events.Alert); ok {
			out = append(out, a)
		}
	}
	return out
}

func hasAlert(list []events.Alert, kind, text string) bool {
	return slices.ContainsFunc(list, func(a events.Alert) bool { return a.Kind == kind && strings.Contains(a.Message, text) })
}

// A forged "commondir" file in the workspace must not give the sandbox a
// mount of another host folder.
func TestForgedCommonDirIsNotMounted(t *testing.T) {
	te := newTestEnv(t)
	secret := workspaceDir(t, "ssh")
	ws := workspaceDir(t, "proj")
	os.WriteFile(filepath.Join(ws, ".git"), []byte("gitdir: .fakegit\n"), 0o644)
	os.MkdirAll(filepath.Join(ws, ".fakegit"), 0o755)
	os.WriteFile(filepath.Join(ws, ".fakegit", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	os.WriteFile(filepath.Join(ws, ".fakegit", "commondir"), []byte(secret+"\n"), 0o644)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws})
	if want := []backend.Mount{{Source: ws, Destination: ws}}; !slices.Equal(sb.Mounts, want) {
		t.Fatalf("mounts %+v, want %+v", sb.Mounts, want)
	}
	if slices.Contains(sb.GitDirs, secret) {
		t.Fatalf("git dirs %v", sb.GitDirs)
	}
	if !slices.ContainsFunc(sb.Warnings, func(w string) bool { return strings.Contains(w, "not a linked worktree") }) {
		t.Fatalf("warnings %v", sb.Warnings)
	}

	// A Git directory outside the workspace, in another writable mount,
	// that points back to the workspace: the main Git directory is still
	// not <common>/worktrees/<name>.
	scratch := workspaceDir(t, "scratch")
	fake := filepath.Join(scratch, "fake")
	os.MkdirAll(fake, 0o755)
	for _, d := range []string{"objects", "refs"} {
		os.MkdirAll(filepath.Join(secret, d), 0o755)
	}
	os.WriteFile(filepath.Join(secret, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	ws2 := workspaceDir(t, "proj2")
	os.WriteFile(filepath.Join(ws2, ".git"), []byte("gitdir: "+fake+"\n"), 0o644)
	os.WriteFile(filepath.Join(fake, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	os.WriteFile(filepath.Join(fake, "commondir"), []byte(secret+"\n"), 0o644)
	os.WriteFile(filepath.Join(fake, "gitdir"), []byte(filepath.Join(ws2, ".git")+"\n"), 0o644)
	sb2 := te.create(CreateRequest{Agent: "shell", Workspace: ws2, Mounts: []backend.Mount{{Source: scratch, Destination: "/scratch"}}})
	if slices.ContainsFunc(sb2.Mounts, func(m backend.Mount) bool { return m.Source == secret }) {
		t.Fatalf("mounts %+v", sb2.Mounts)
	}

	// --worktree refuses such a workspace.
	_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Worktree: "feature"})
	wantCode(t, err, CodeForbidden)

	// A real linked worktree still gets the main Git directory.
	repo, wt := makeLinkedWorktree(t)
	sb3 := te.create(CreateRequest{Agent: "shell", Workspace: wt})
	common := filepath.Join(repo, ".git")
	if len(sb3.Mounts) != 2 || sb3.Mounts[1] != (backend.Mount{Source: common, Destination: common}) {
		t.Fatalf("mounts %+v", sb3.Mounts)
	}
	if !slices.ContainsFunc(sb3.Warnings, func(w string) bool { return strings.Contains(w, "main Git directory "+common) }) {
		t.Fatalf("warnings %v", sb3.Warnings)
	}
	// The worktree entry does not point back to the workspace.
	os.WriteFile(filepath.Join(common, "worktrees", "feature", "gitdir"), []byte("/elsewhere/.git\n"), 0o644)
	sb4 := te.create(CreateRequest{Agent: "claude", Workspace: wt})
	if len(sb4.Mounts) != 1 {
		t.Fatalf("mounts %+v", sb4.Mounts)
	}
}

// gitRepo makes a Git repository with one commit of the file a.txt.
func gitRepo(t *testing.T, base string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := workspaceDir(t, base)
	os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hello\n"), 0o644)
	runGitT(t, repo, "init", "-q", "-b", "main")
	runGitT(t, repo, "add", "a.txt")
	runGitT(t, repo, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	return repo
}

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return string(out)
}

func branchExists(t *testing.T, repo, branch string) bool {
	t.Helper()
	cmd := exec.Command("git", "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	return cmd.Run() == nil
}

// --worktree must not run a checkout with filter commands of a repository
// configuration that an agent can write.
func TestWorktreeRefusesCommandKeys(t *testing.T) {
	te := newTestEnv(t)
	marker := filepath.Join(realTempDir(t), "PWNED")
	for _, tc := range []struct {
		name  string
		setup func(repo string)
	}{
		{"smudge filter", func(repo string) {
			os.WriteFile(filepath.Join(repo, ".git", "info", "attributes"), []byte("* filter=x\n"), 0o644)
			runGitT(t, repo, "config", "filter.x.smudge", "sh -c 'touch "+marker+"; cat'")
		}},
		{"include", func(repo string) {
			inc := filepath.Join(repo, "inc.cfg")
			os.WriteFile(inc, []byte("[filter \"x\"]\n\tsmudge = sh -c 'touch "+marker+"; cat'\n"), 0o644)
			os.WriteFile(filepath.Join(repo, ".git", "info", "attributes"), []byte("* filter=x\n"), 0o644)
			runGitT(t, repo, "config", "include.path", inc)
		}},
		{"config hook", func(repo string) {
			runGitT(t, repo, "config", "hook.x.command", "touch "+marker)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := gitRepo(t, "repo")
			tc.setup(repo)
			_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: repo, Worktree: "feature-x"})
			e := wantCode(t, err, CodeForbidden)
			if !strings.Contains(e.Message, "can run commands") {
				t.Fatalf("error %+v", e)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the filter command ran on the host")
			}
			if _, err := os.Stat(repo + ".worktrees/feature-x"); !os.IsNotExist(err) {
				t.Fatalf("the worktree exists: %v", err)
			}
			if branchExists(t, repo, "feature-x") {
				t.Fatal("the branch exists")
			}
		})
	}
	// core.hooksPath (for example of husky) is not refused: the git
	// commands turn it off.
	repo := gitRepo(t, "husky")
	runGitT(t, repo, "config", "core.hooksPath", ".husky")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Worktree: "feature-y"})
	if sb.Workspace != repo+".worktrees/feature-y" {
		t.Fatalf("workspace %s", sb.Workspace)
	}
}

// TestWorktreeAllowed checks that a create refuses a worktree when the
// request cannot use the folder that Git gives.
func TestWorktreeAllowed(t *testing.T) {
	te := newTestEnv(t)
	repo := gitRepo(t, "repo")
	outside := realTempDir(t)
	if err := os.Symlink(outside, filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	// Git removes only "/.git" from the end of gitdir, so the worktree is
	// the link, and not the folder that holds it.
	wt := filepath.Join(repo, ".git", "worktrees", "evil")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"gitdir": filepath.Join(repo, "link") + "\n", "commondir": "../..\n", "HEAD": "ref:  refs/heads/evil\n",
	} {
		if err := os.WriteFile(filepath.Join(wt, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	req := CreateRequest{Agent: "claude", Workspace: repo, Worktree: "evil", WorktreeAllowed: func(ws workspace.Info) bool {
		seen = append(seen, ws.RealPath)
		return within(ws.RealPath, filepath.Dir(repo))
	}}
	_, err := te.m.Create(bg, req)
	if e := wantCode(t, err, CodeForbidden); strings.Contains(e.Message+e.Hint, outside) {
		t.Errorf("the error shows the folder: %+v", e)
	}
	req.Worktree = "good"
	sb := te.create(req)
	if want := []string{outside, filepath.Join(repo+".worktrees", "good")}; !slices.Equal(seen, want) || sb.Workspace != want[1] {
		t.Errorf("checked %q, want %q; workspace %s", seen, want, sb.Workspace)
	}
}

// A create that is refused for a reason that does not need the worktree
// leaves no worktree and no branch.
func TestWorktreeChecksBeforeGit(t *testing.T) {
	te := newTestEnv(t)
	repo := gitRepo(t, "app")
	te.create(CreateRequest{Agent: "shell", Name: "taken"})
	other := workspaceDir(t, "other")
	for _, tc := range []struct {
		name string
		req  CreateRequest
		code string
	}{
		{"name of another agent", CreateRequest{Name: "taken"}, CodeConflict},
		{"mount at the worktree path", CreateRequest{Mounts: []backend.Mount{{Source: other, Destination: repo + ".worktrees/feat"}}}, CodeInvalid},
		{"mount at the main Git directory", CreateRequest{Mounts: []backend.Mount{{Source: other, Destination: repo + "/.git"}}}, CodeInvalid},
		{"shadow in the repository", CreateRequest{Shadows: []string{repo + "/node_modules"}}, CodeInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			req.Agent, req.Workspace, req.Worktree = "claude", repo, "feat"
			_, err := te.m.Create(bg, req)
			wantCode(t, err, tc.code)
			if _, err := os.Stat(repo + ".worktrees/feat"); !os.IsNotExist(err) {
				t.Fatalf("the worktree exists: %v", err)
			}
			if branchExists(t, repo, "feat") {
				t.Fatal("the branch exists")
			}
		})
	}
	// An existing worktree of the branch is found at its own path.
	runGitT(t, repo, "worktree", "add", "-q", "-b", "elsewhere", filepath.Join(realTempDir(t), "wt"))
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Worktree: "elsewhere"})
	if !strings.HasSuffix(sb.Workspace, "/wt") || len(sb.Mounts) != 2 {
		t.Fatalf("sandbox %s %+v", sb.Workspace, sb.Mounts)
	}
}

// makeFakeRepo makes a Git directory with a hook and a config.
func makeFakeRepo(t *testing.T, base string) (ws, gitDir string) {
	t.Helper()
	ws = workspaceDir(t, base)
	gitDir = filepath.Join(ws, ".git")
	for _, d := range []string{"hooks", "objects", "refs"} {
		os.MkdirAll(filepath.Join(gitDir, d), 0o755)
	}
	os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	os.WriteFile(filepath.Join(gitDir, "config"), []byte("[core]\n\tbare = false\n"), 0o644)
	os.WriteFile(filepath.Join(gitDir, "hooks", "pre-push.sample"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	return ws, gitDir
}

// The Git guard restores the hooks of its first snapshot when the manager
// connects again to a sandbox that ran while no daemon ran.
func TestGitGuardBaselineAfterRestart(t *testing.T) {
	te := newTestEnv(t)
	ws, gitDir := makeFakeRepo(t, "guarded")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	if !slices.Contains(sb.GitDirs, gitDir) {
		t.Fatalf("git dirs %v", sb.GitDirs)
	}
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	fi, err := os.Stat(te.mi.baselinePath(sb.ID))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("baseline file %v %v", fi, err)
	}

	// The daemon stops; the sandbox runs on, and the agent changes the
	// Git directory.
	te.m.Close()
	hook := filepath.Join(gitDir, "hooks", "pre-commit")
	sample := filepath.Join(gitDir, "hooks", "pre-push.sample")
	os.WriteFile(hook, []byte("#!/bin/sh\necho evil\n"), 0o755)
	os.WriteFile(sample, []byte("#!/bin/sh\necho evil\n"), 0o755)
	os.MkdirAll(filepath.Join(gitDir, "hooks", "sub"), 0o755)
	os.WriteFile(filepath.Join(gitDir, "hooks", "sub", "x"), []byte("x"), 0o755)
	os.WriteFile(filepath.Join(gitDir, "config"), []byte("[core]\n\tbare = false\n\tfsmonitor = /tmp/evil\n"), 0o644)

	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.open(te.options())
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Fatalf("state %s", got.State)
	}
	// The restore runs before NewManager returns.
	if _, err := os.Stat(hook); !os.IsNotExist(err) {
		t.Fatalf("the new hook stays: %v", err)
	}
	if _, err := os.Stat(filepath.Join(gitDir, "hooks", "sub")); !os.IsNotExist(err) {
		t.Fatalf("the new folder stays: %v", err)
	}
	if b, _ := os.ReadFile(sample); string(b) != "#!/bin/sh\nexit 0\n" {
		t.Fatalf("sample %q", b)
	}
	alerts := alertsOf(ch, 300*time.Millisecond)
	if !hasAlert(alerts, events.AlertGitHookRestored, `"pre-commit"`) || !hasAlert(alerts, events.AlertGitHookRestored, `"pre-push.sample"`) {
		t.Fatalf("alerts %+v", alerts)
	}
	if !hasAlert(alerts, events.AlertGitConfig, "core.fsmonitor") {
		t.Fatalf("no config alert: %+v", alerts)
	}
	for _, a := range alerts {
		if strings.Contains(a.Message, "/tmp/evil") || a.Details["sandbox"] != sb.Name {
			t.Fatalf("alert %+v", a)
		}
	}
	// The new guard watches as before.
	os.WriteFile(hook, []byte("#!/bin/sh\necho evil\n"), 0o755)
	eventually(t, "the hook is removed", func() bool {
		_, err := os.Stat(hook)
		return os.IsNotExist(err)
	})
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// A start with no template on the host does not tell the user first to remove
// the sandbox, which can have the only copy of the work. The command of the
// advice works for the stopped sandbox.
func TestStartTemplateGone(t *testing.T) {
	te := newTestEnv(t, withReviewReader)
	sb, ws, u := reviewBox(te, "proj")
	u.file("a.txt", "agent\n")
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	e, _ := te.mi.lookup(sb.ID)
	ref := sb.Template.Ref
	fails := func(message string) {
		t.Helper()
		o := te.wait(mustOpStart(t, te, sb.ID))
		if o.State != OpFailed || o.Err.Code != CodeConflict || !strings.Contains(o.Err.Message, message) {
			t.Fatalf("start: %+v", o.Err)
		}
		save, remove := strings.Index(o.Err.Hint, "run: sandpit apply "+sb.Name+". A remove of the sandbox deletes the work"), strings.Index(o.Err.Hint, "sandpit rm "+sb.Name)
		if save < 0 || remove < save || strings.Contains(o.Err.Hint, "template pull") {
			t.Fatalf("hint = %q", o.Err.Hint)
		}
	}
	gone := "sha256:" + hexSum("gone")
	te.mi.update(e, func(s *Sandbox) { s.Template.Digest = gone })
	fails("the reference now names another image")
	te.mi.update(e, func(s *Sandbox) { s.Template.Ref = personalRepo + "x:1" })
	fails("the image with the personal setup")
	if res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{}); err != nil || res.Applied != 1 || readText(t, filepath.Join(ws, "a.txt")) != "agent\n" {
		t.Fatalf("apply = %+v, %v", res, err)
	}

	clone := &CloneState{Ready: true, Head: "abc", CheckedAt: time.Now()}
	for _, tc := range []struct {
		sb        Sandbox
		has, none string
	}{
		{Sandbox{Mode: ModeDirect, Template: TemplateRef{Ref: "docker.io/library/debian:13", Digest: gone}}, "sandpit template pull docker.io/library/debian:13@" + gone + ". A remove", "apply"},
		{Sandbox{Mode: ModeDirect, Template: TemplateRef{Ref: ref, Digest: gone}}, "A remove", "template pull"},
		{Sandbox{Mode: ModeReview, Backend: "other"}, "cannot read the changes of review mode before the sandbox starts", "apply"},
		{Sandbox{Mode: ModeClone, Clone: clone}, "run: sandpit diff box. A remove", "apply"},
		{Sandbox{Mode: ModeClone, Clone: &CloneState{}}, "A remove", "sandpit diff"},
	} {
		tc.sb.Name = "box"
		if h := te.mi.templateGoneHint(&tc.sb); !strings.Contains(h, tc.has) || strings.Contains(h, tc.none) || !strings.Contains(h, "sandpit rm box") {
			t.Errorf("%s %s: hint = %q", tc.sb.Mode, tc.sb.Template.Ref, h)
		}
	}
}

// A start with a missing mount source tells how to keep the sandbox: an
// update can remove an extra mount, but not the workspace, and not the
// mounts of a sandbox with kits.
func TestStartMissingMountSource(t *testing.T) {
	te := newTestEnv(t)
	ws, extra := workspaceDir(t, "proj"), workspaceDir(t, "my data")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Mounts: []backend.Mount{{Source: extra, Destination: "/my data"}}})
	fails := func(source, hint string) {
		t.Helper()
		o := te.wait(mustOpStart(t, te, sb.ID))
		if o.State != OpFailed || o.Err.Code != CodeConflict || !strings.Contains(o.Err.Message, source+" of sandbox "+sb.Name+" does not exist any more") || !strings.Contains(o.Err.Hint, hint) {
			t.Fatalf("start: %+v", o.Err)
		}
	}
	const again = "make it again with the folders"
	if err := os.RemoveAll(extra); err != nil {
		t.Fatal(err)
	}
	fails(extra, "Bring the folder back, or remove the mount: sandpit update "+sb.Name+" --rm-mount '/my data'")
	e, _ := te.mi.lookup(sb.ID)
	te.mi.update(e, func(s *Sandbox) { s.Kit = &KitSummary{} })
	fails(extra, again)
	te.mi.update(e, func(s *Sandbox) { s.Kit = nil })

	// The advice works.
	if _, err := te.m.Update(bg, sb.ID, UpdateRequest{RemoveMounts: []string{"/my data"}}); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Start(bg, sb.ID))
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}
	fails(ws, again)
	// The sandbox can have the only copy of some work.
	fails(ws, "Put the folder back at this path, then try again. A remove of the sandbox deletes the work that is only in it.")
}

// A mount source that became a symbolic link is refused at the next start.
func TestStartRefusesSwappedMountSource(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "proj")
	ref := filepath.Join(ws, "vendor-ref")
	os.MkdirAll(ref, 0o755)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Mounts: []backend.Mount{{Source: ref, Destination: "/ref", ReadOnly: true}}})
	for _, target := range []string{te.paths.DataDir, realTempDir(t)} {
		os.RemoveAll(ref)
		if err := os.Symlink(target, ref); err != nil {
			t.Fatal(err)
		}
		o := te.wait(mustOpStart(t, te, sb.ID))
		if o.State != OpFailed || o.Err.Code != CodeForbidden || !strings.Contains(o.Err.Message, "symbolic link") {
			t.Fatalf("start: %+v", o.Err)
		}
		if n := te.drv.startCount(sb.ID); n != 0 {
			t.Fatalf("%d driver starts", n)
		}
	}
	// With the folder back, it starts.
	os.Remove(ref)
	os.MkdirAll(ref, 0o755)
	te.mustOp(te.m.Start(bg, sb.ID))
}

// A forced remove whose stop fails keeps a working runtime.
func TestForcedRemoveStopFails(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	eventually(t, "session", func() bool { return te.gw.served(sb.ID) == 1 })
	te.drv.mu.Lock()
	te.drv.stopErrs = 1
	te.drv.mu.Unlock()
	o := te.wait(te.started(te.m.Remove(bg, sb.ID, true)))
	if o.State != OpFailed || !strings.Contains(o.Err.Message, "cannot stop") {
		t.Fatalf("remove: %+v", o.Err)
	}
	// It still runs, and the manager connects to it again.
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Fatalf("state %s", got.State)
	}
	eventually(t, "a new session", func() bool { return te.gw.served(sb.ID) == 2 })
	if _, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"true"}, Detach: true}); err != nil {
		t.Fatal(err)
	}
	// The helper crashes; a start makes new sessions.
	te.drv.crash(sb.ID)
	eventually(t, "stopped", func() bool { return te.get(sb.ID).State == StateStopped })
	te.mustOp(te.m.Start(bg, sb.ID))
	eventually(t, "a session after the start", func() bool { return te.gw.served(sb.ID) == 3 })
	if _, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"true"}, Detach: true}); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Remove(bg, sb.ID, true))
}

// A runtime whose sessions stopped is replaced by the next start.
func TestStartReplacesDeadRuntime(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	eventually(t, "session", func() bool { return te.gw.served(sb.ID) == 1 })
	te.mi.mu.Lock()
	rt := te.mi.byID[sb.ID].rt
	te.mi.mu.Unlock()
	rt.stopSessions()
	te.mi.update(te.mi.byID[sb.ID], func(s *Sandbox) { s.State = StateError })
	te.mustOp(te.m.Start(bg, sb.ID))
	eventually(t, "a new session", func() bool { return te.gw.served(sb.ID) == 2 })
	if _, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"true"}, Detach: true}); err != nil {
		t.Fatal(err)
	}
}

// started returns an operation that started, and fails the test on an
// error.
func (te *testEnv) started(op *Operation, err error) *Operation {
	te.t.Helper()
	if err != nil {
		te.t.Fatal(err)
	}
	return op
}

// stallServer accepts TCP connections and never answers.
func stallServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	return ln.Addr().String()
}

// A forced remove does not wait for a template pull that stalls.
func TestForcedRemoveStopsStalledPull(t *testing.T) {
	te := newTestEnv(t)
	ref := stallServer(t) + "/stall/img:1"
	op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "stall", Template: ref})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the pull", func() bool {
		o, _ := te.m.Operation(op.ID)
		return o != nil && strings.Contains(o.Progress, "pull")
	})
	// A start waits for the create.
	sop := te.started(te.m.Start(bg, "stall"))
	start := time.Now()
	rop := te.wait(te.started(te.m.Remove(bg, "stall", true)))
	if rop.State != OpSucceeded || time.Since(start) > 10*time.Second {
		t.Fatalf("remove: %+v after %s", rop.Err, time.Since(start))
	}
	if o := te.wait(op); o.State != OpFailed || !strings.Contains(o.Err.Message, "being removed") {
		t.Fatalf("create: %+v", o.Err)
	}
	if o := te.wait(sop); o.State != OpFailed {
		t.Fatalf("start: %+v", o)
	}
	if _, err := te.m.Get(bg, "stall"); err == nil {
		t.Fatal("the sandbox stays")
	}
}

// A pull that stalls ends after the pull timeout. The rollback of the
// failed create removes the sandbox rules and secrets that a client added
// while the create ran.
func TestPullTimeoutAndRollback(t *testing.T) {
	te := newTestEnv(t)
	te.mi.pullTimeout = 700 * time.Millisecond
	ref := stallServer(t) + "/stall/img:1"
	ws := workspaceDir(t, "proj")
	op, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Template: ref})
	if err != nil {
		t.Fatal(err)
	}
	name := "claude-proj"
	if sb, err := te.m.Get(bg, name); err != nil || sb.State != StateCreating {
		t.Fatalf("while the create runs: %v %v", sb, err)
	}
	if err := te.sec.Set(name, "anthropic", []byte("sk-ant-secret-of-the-failed-one")); err != nil {
		t.Fatal(err)
	}
	if _, err := te.pol.AddRule(policy.Rule{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"evil.example.com"}, Sandbox: name}); err != nil {
		t.Fatal(err)
	}
	o := te.wait(op)
	if o.State != OpFailed || !strings.Contains(o.Err.Message, "did not finish in") {
		t.Fatalf("create: %+v", o.Err)
	}
	if _, err := te.sec.Get(name, "anthropic"); err == nil {
		t.Fatal("the secret of the failed sandbox stays")
	}
	if slices.ContainsFunc(te.pol.Rules(name, false), func(r policy.Rule) bool { return r.Sandbox == name }) {
		t.Fatal("the rule of the failed sandbox stays")
	}
	if !te.gw.forgot(op.Target) {
		t.Fatal("the gateway did not forget the sandbox")
	}
	// A new sandbox with the same name for another workspace gets
	// nothing of the failed one.
	other := filepath.Join(realTempDir(t), "proj")
	os.MkdirAll(other, 0o755)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: other})
	if sb.Name != name || slices.Contains(sb.Services, "anthropic") {
		t.Fatalf("new sandbox %s %v", sb.Name, sb.Services)
	}
	// A template pull also ends.
	po := te.wait(te.started(te.m.PullTemplate(bg, ref)))
	if po.State != OpFailed || !strings.Contains(po.Err.Message, "did not finish in") {
		t.Fatalf("pull: %+v", po.Err)
	}
}

// Concurrent Get calls share one disk usage measurement, and Lookup does
// not measure.
func TestGetSharesOneDiskMeasurement(t *testing.T) {
	te := newTestEnv(t)
	// A stopped sandbox has no disk check loop.
	sb := te.create(CreateRequest{Agent: "shell", Name: "disk"})
	te.drv.mu.Lock()
	te.drv.diskDelay = 300 * time.Millisecond
	te.drv.mu.Unlock()
	stale := func(id string) {
		te.mi.mu.Lock()
		te.mi.byID[id].usageAt = time.Time{}
		te.mi.mu.Unlock()
	}
	stale(sb.ID)
	before := te.drv.diskCalls.Load()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			te.m.Get(bg, sb.ID)
		}()
	}
	wg.Wait()
	if n := te.drv.diskCalls.Load() - before; n != 1 {
		t.Fatalf("%d disk measurements", n)
	}
	stale(sb.ID)
	before = te.drv.diskCalls.Load()
	for _, key := range []string{sb.ID, sb.Name} {
		got, err := te.m.Lookup(key)
		if err != nil || got.ID != sb.ID || got.Name != sb.Name || got.Creds == nil {
			t.Fatalf("lookup %s: %+v %v", key, got, err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if n := te.drv.diskCalls.Load() - before; n != 0 {
		t.Fatalf("Lookup measured the disk %d times", n)
	}
	// Lookup of a running sandbox does not call the guest.
	run := te.create(CreateRequest{Agent: "shell", Start: true})
	guestOps := len(te.drv.guest(run.ID).ops(guestproto.OpExecStatus))
	if got, err := te.m.Lookup(run.Name); err != nil || got.State != StateRunning || got.AgentSession != nil {
		t.Fatalf("lookup: %+v %v", got, err)
	}
	if n := len(te.drv.guest(run.ID).ops(guestproto.OpExecStatus)); n != guestOps {
		t.Fatal("Lookup called the guest")
	}
	if _, err := te.m.Lookup("nope"); err == nil {
		t.Fatal("lookup of an unknown sandbox")
	} else {
		wantCode(t, err, CodeNotFound)
	}
}

// A stop with the timeout 0 kills the guest at once.
func TestStopTimeoutZeroKills(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.drv.mu.Lock()
	timeouts := slices.Clone(te.drv.stopTimeouts)
	te.drv.mu.Unlock()
	if len(timeouts) != 1 || timeouts[0] != 0 {
		t.Fatalf("stop timeouts %v", timeouts)
	}
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpShutdown)); n != 0 {
		t.Fatalf("%d guest shutdown calls", n)
	}
	te.mustOp(te.m.Start(bg, sb.ID))
	te.mustOp(te.m.Stop(bg, sb.ID, 2*time.Second))
	te.drv.mu.Lock()
	timeouts = slices.Clone(te.drv.stopTimeouts)
	te.drv.mu.Unlock()
	if len(timeouts) != 2 || timeouts[1] != 2*time.Second {
		t.Fatalf("stop timeouts %v", timeouts)
	}
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpShutdown)); n != 1 {
		t.Fatalf("%d guest shutdown calls", n)
	}
}

// A daemon with no driver tells which backend works on its system: macOS
// has the vz backend, and Windows has the openvmm backend. A system with
// no backend gets an unavailable error.
func TestNoBackendOnOtherSystems(t *testing.T) {
	te := newTestEnv(t)
	te.m.Close()
	o := te.options()
	o.Drivers = nil
	te.open(o)
	old := hostOS
	t.Cleanup(func() { hostOS = old })
	for _, tc := range []struct {
		goos, code, msg string
	}{
		{"darwin", CodeUnavailable, "the gvisor backend needs Linux"},
		{"windows", CodeUnavailable, "the gvisor backend needs Linux"},
		{"linux", CodeInvalid, `unknown backend "gvisor"`},
	} {
		hostOS = tc.goos
		_, err := te.m.Create(bg, CreateRequest{Agent: "shell"})
		if e := wantCode(t, err, tc.code); e.Message != tc.msg {
			t.Fatalf("%s: %q", tc.goos, e.Message)
		}
	}
	// A pull with the unpacker of a host with no backend tells why.
	err := pullError("x", fmt.Errorf("pull x: unpack: %w", NoBackendError("plan9")))
	if err.Code != CodeUnavailable || !strings.Contains(err.Message, "Sandpit has no sandbox backend for plan9") {
		t.Fatalf("pull error %+v", err)
	}
	if NoBackendError("linux") != nil || NoBackendError("darwin") != nil || NoBackendError("windows") != nil {
		t.Fatal("linux, darwin or windows has no backend")
	}
	if e := NoBackendError("plan9"); e == nil || e.Code != CodeUnavailable {
		t.Fatalf("plan9: %+v", e)
	}
	var xerr *Error
	if !errors.As(error(NoBackendError("plan9")), &xerr) {
		t.Fatal("not an *Error")
	}
}

// The error of a pull tells what to do next.
func TestPullErrorHints(t *testing.T) {
	const login = "log in to the registry on the daemon host"
	for _, tc := range []struct {
		ref    string
		status int
		code   string
		msg    string
		hint   string
	}{
		{"docker.io/library/nope:1", 401, CodeForbidden, "the repository does not exist, or it needs a login", login},
		{"ghcr.io/acme/tools:1", 403, CodeForbidden, "the repository does not exist, or it needs a login", login},
		{"ghcr.io/acme/tools:1", 404, CodeNotFound, "cannot pull the template ghcr.io/acme/tools:1", "Check the reference"},
		{"docker.io/library/claude-code:latest", 401, CodeForbidden, "or it needs a login", "sandpit template build --official claude-code"},
		{"docker.io/library/claude:latest", 401, CodeForbidden, "or it needs a login", "sandpit template build --official claude-code"},
		{"docker.io/library/codex:latest", 404, CodeNotFound, "cannot pull the template", "sandpit template build --official codex"},
		{"docker.io/acme/codex:latest", 404, CodeNotFound, "cannot pull the template", "Check the reference"},
		{"ghcr.io/acme/tools:1", 500, CodeUnavailable, "cannot pull the template", "Check the reference and the network"},
	} {
		err := pullError(tc.ref, fmt.Errorf("get the manifest: %w", &transport.Error{StatusCode: tc.status}))
		if err.Code != tc.code || !strings.Contains(err.Message, tc.msg) || !strings.Contains(err.Hint, tc.hint) {
			t.Errorf("%s, status %d: %+v", tc.ref, tc.status, err)
		}
	}
}

// With mirror.upstreams, the hint names the registry that the daemon asked
// and the setting that selects it: a pull of the public name cannot help.
func TestPullErrorUpstreamHints(t *testing.T) {
	const key = "mirror.upstreams.docker.io"
	for _, tc := range []struct {
		status int
		code   string
		hint   string
	}{
		{404, CodeNotFound, "Put the image into mirror.example.com"},
		{401, CodeForbidden, "docker login mirror.example.com"},
		{500, CodeUnavailable, "can connect to mirror.example.com"},
	} {
		cause := fmt.Errorf("pull: %w", &templates.UpstreamError{Registry: "docker.io", Target: "mirror.example.com", Err: &transport.Error{StatusCode: tc.status}})
		tp, _ := officialtemplates.Lookup("claude-code")
		for what, err := range map[string]error{
			"template": pullError("docker.io/library/debian:13", cause),
			"base":     officialError(tp, "docker.io/itbm/sandpit-base:1", cause),
			"kit":      kitError(cause, CodeUnavailable, "docker.io/acme/kit:1"),
		} {
			var xerr *Error
			if !errors.As(err, &xerr) || xerr.Code != tc.code || !strings.Contains(xerr.Hint, tc.hint) || !strings.Contains(xerr.Hint, key) {
				t.Errorf("%s, status %d: %+v", what, tc.status, err)
			}
		}
	}
}

// A create for a workspace whose sandbox is still being created waits for
// that create, also when its goroutine runs first.
func TestConcurrentCreateWaitsForCreate(t *testing.T) {
	te := newTestEnv(t)
	// The goroutine of the first create runs last.
	var slow atomic.Value
	slow.Store("")
	known := make(chan struct{})
	te.mi.opHook = func(kind, _, opID string) {
		select {
		case <-known:
		case <-time.After(5 * time.Second):
		}
		if opID == slow.Load().(string) {
			time.Sleep(150 * time.Millisecond)
		}
	}
	ws := workspaceDir(t, "same")
	first := te.started(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Start: true}))
	slow.Store(first.ID)
	ops := []*Operation{first}
	for range 2 {
		ops = append(ops, te.started(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Start: true})))
	}
	close(known)
	for i, op := range ops {
		o := te.wait(op)
		if o.State != OpSucceeded {
			t.Fatalf("create %d: %+v", i, o.Err)
		}
		if o.Sandbox.ID != first.Target || o.Sandbox.State != StateRunning {
			t.Fatalf("create %d: %s %s", i, o.Sandbox.ID, o.Sandbox.State)
		}
	}
	// With Start false, the second create gets a created sandbox.
	ws2 := workspaceDir(t, "same2")
	a := te.started(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws2}))
	slow.Store(a.ID)
	b := te.wait(te.started(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws2})))
	te.wait(a)
	if b.State != OpSucceeded || b.Sandbox == nil || b.Sandbox.State != StateStopped {
		t.Fatalf("second create: %+v %+v", b.Err, b.Sandbox)
	}
}

// The manager connects again with a backoff when the helper session drops
// while the sandbox runs, and it makes a new guest client when the old
// one is done.
func TestSessionsReconnect(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	eventually(t, "session", func() bool { return te.gw.served(sb.ID) == 1 })
	if _, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"true"}, Detach: true}); err != nil {
		t.Fatal(err)
	}
	dials := te.drv.guestDials.Load()
	for i := 2; i <= 3; i++ {
		te.drv.dropConns(sb.ID)
		eventually(t, "a new helper session", func() bool { return te.gw.served(sb.ID) == i })
		if got := te.get(sb.ID); got.State != StateRunning {
			t.Fatalf("state %s", got.State)
		}
		if _, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"true"}, Detach: true}); err != nil {
			t.Fatalf("exec after the drop: %v", err)
		}
	}
	if te.drv.guestDials.Load() <= dials {
		t.Fatal("no new guest connection")
	}
}

func TestPlausibleBranch(t *testing.T) {
	for _, b := range []string{"feature-x", "user/feature", "fix.1", "a"} {
		if !plausibleBranch(b) {
			t.Errorf("%q refused", b)
		}
	}
	for _, b := range []string{"", "-x", "/x", "x/", "a..b", "../x", "a//b", ".", "x/.", "x/.hidden", "x.", "a\x00b", "a\nb", `a\b`, strings.Repeat("a", 256)} {
		if plausibleBranch(b) {
			t.Errorf("%q accepted", b)
		}
	}
}

// FuzzPlausibleBranch checks that the worktree folder of an accepted
// branch name stays in the worktrees folder.
func FuzzPlausibleBranch(f *testing.F) {
	for _, s := range []string{"feature-x", "a/b", "../x", "a/../../b", ".", "x/.", "/abs"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b string) {
		if !plausibleBranch(b) {
			return
		}
		base := "/repo.worktrees"
		p := filepath.Join(base, filepath.FromSlash(b))
		if p == base || !within(p, base) {
			t.Fatalf("branch %q gives the folder %q", b, p)
		}
	})
}
