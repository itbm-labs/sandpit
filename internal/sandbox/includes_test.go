package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
)

// put writes a file with a content of its own, and makes its folder.
func put(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func content(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		return "-"
	}
	return string(b)
}

// dirtyRepo gives the repository a changed file, a deleted file, an untracked
// file and two ignored files.
func dirtyRepo(t *testing.T, repo string) {
	t.Helper()
	put(t, repo, ".gitignore", ".env*\n*.key\n")
	put(t, repo, "a.txt", "committed")
	put(t, repo, "gone.txt", "committed")
	runGitT(t, repo, "add", ".")
	runGitT(t, repo, "commit", "-q", "-m", "files")
	put(t, repo, "a.txt", "changed")
	put(t, repo, "new/u.txt", "untracked")
	put(t, repo, ".env", "secret")
	put(t, repo, "keys/x.key", "key")
	if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
		t.Fatal(err)
	}
}

func sbWarns(sb *Sandbox, text string) bool {
	return slices.ContainsFunc(sb.Warnings, func(w string) bool { return strings.Contains(w, text) })
}

func TestCheckInclude(t *testing.T) {
	for _, tc := range []struct {
		req  CreateRequest
		mode Mode
		want string
	}{
		{CreateRequest{}, ModeDirect, ""},
		{CreateRequest{Include: []string{".env"}}, ModeClone, ""},
		{CreateRequest{Include: []string{".env"}, Worktree: "x"}, ModeDirect, ""},
		{CreateRequest{IncludeUncommitted: true, Worktree: "x"}, ModeReview, ""},
		{CreateRequest{Include: []string{".env"}}, ModeDirect, "has all files of its workspace"},
		{CreateRequest{IncludeUncommitted: true}, ModeReview, "has all files of its workspace"},
		{CreateRequest{IncludeUncommitted: true}, ModeMountless, "has no Git repository"},
		{CreateRequest{Include: []string{" "}}, ModeClone, "bad include pattern"},
		{CreateRequest{Include: []string{"a\nb"}}, ModeClone, "bad include pattern"},
		{CreateRequest{Include: make([]string, maxIncludes+1)}, ModeClone, "too many include patterns"},
	} {
		xerr := checkInclude(tc.req, tc.mode)
		if (xerr == nil) != (tc.want == "") || xerr != nil && !strings.Contains(xerr.Message, tc.want) {
			t.Errorf("%+v in %s: %v, want %q", tc.req, tc.mode, xerr, tc.want)
		}
	}
}

// The clone has only the commits, so the first start names the other files.
func TestCloneWarnsUncommitted(t *testing.T) {
	te, gd := newGitEnv(t)
	dirtyRepo(t, gd.repo)
	clone := startClone(te, gd, "cl")
	sb := te.get("cl")
	want := "3 files of " + gd.repo + " have changes that are not committed, so the clone does not have them: a.txt, gone.txt, new/u.txt."
	if !sbWarns(sb, want) {
		t.Errorf("warnings %q, want %q", sb.Warnings, want)
	}
	if sb.CopiedFiles != nil || content(clone, "a.txt") != "committed" || content(clone, ".env") != "-" {
		t.Errorf("the clone has files that nobody asked for: %+v", sb.CopiedFiles)
	}
	// The next start does not look again.
	te.mustOp(te.m.Stop(context.Background(), "cl", 10*time.Second))
	put(t, gd.repo, "later.txt", "x")
	te.mustOp(te.m.Start(context.Background(), "cl"))
	if sb := te.get("cl"); sbWarns(sb, "later.txt") {
		t.Errorf("warnings after the second start %q", sb.Warnings)
	}
}

func TestCloneInclude(t *testing.T) {
	te, gd := newGitEnv(t)
	dirtyRepo(t, gd.repo)
	put(t, gd.repo, ".worktreeinclude", "*.key\na.txt\nnew/\n")
	runGitT(t, gd.repo, "add", ".worktreeinclude")
	runGitT(t, gd.repo, "commit", "-q", "-m", "include")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: gd.repo, Mode: ModeClone, Name: "cl", Include: []string{".env"}, Start: true})
	clone := gd.clone(sb.ID)
	for name, want := range map[string]string{".env": "secret", "keys/x.key": "key", "a.txt": "committed", "new/u.txt": "-", "gone.txt": "committed"} {
		if got := content(clone, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	got := te.get("cl")
	if c := got.CopiedFiles; c == nil || c.Count != 2 || !slices.Equal(c.Names, []string{".env", "keys/x.key"}) {
		t.Errorf("copied files %+v", c)
	}
	// The copied files do not count as changes of the clone.
	te.mustOp(te.m.Stop(context.Background(), "cl", 10*time.Second))
	if got := te.get("cl").Clone; got.UncommittedFiles != 0 || got.Unknown() {
		t.Errorf("clone %+v", got)
	}
	// A pattern that matches nothing.
	te.create(CreateRequest{Agent: "claude", Workspace: gd.repo, Mode: ModeClone, Name: "none", Include: []string{"nothing", "a.txt"}, Start: true})
	if sb := te.get("none"); !sbWarns(sb, "No file of "+gd.repo+" matches the include patterns, so Sandpit copied none: nothing, a.txt.") {
		t.Errorf("warnings %q", sb.Warnings)
	}
}

func TestCloneIncludeUncommitted(t *testing.T) {
	te, gd := newGitEnv(t)
	dirtyRepo(t, gd.repo)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: gd.repo, Mode: ModeClone, Name: "cl", IncludeUncommitted: true, Start: true})
	clone := gd.clone(sb.ID)
	for name, want := range map[string]string{".env": "-", "a.txt": "changed", "new/u.txt": "untracked", "gone.txt": "-"} {
		if got := content(clone, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if got := te.get("cl"); len(got.Warnings) != 0 || got.CopiedFiles == nil || got.CopiedFiles.Count != 2 {
		t.Errorf("warnings %q, copied %+v", got.Warnings, got.CopiedFiles)
	}
	if got, want := runGitT(t, clone, "status", "--porcelain"), runGitT(t, gd.repo, "status", "--porcelain"); got != want {
		t.Errorf("status of the clone %q, want %q", got, want)
	}
}

// A copy that the guest refuses gives a warning, and the sandbox runs.
func TestCloneCopyFails(t *testing.T) {
	te, gd := newGitEnv(t)
	dirtyRepo(t, gd.repo)
	gd.gmu.Lock()
	gd.refusePut = "no space\x1b[31m left"
	gd.gmu.Unlock()
	te.create(CreateRequest{Agent: "claude", Workspace: gd.repo, Mode: ModeClone, Name: "cl", IncludeUncommitted: true, Start: true})
	sb := te.get("cl")
	if sb.State != StateRunning || !sb.Clone.Ready || sb.CopiedFiles != nil || !sbWarns(sb, "Sandpit did not copy all files into the clone: sandbox cl: no space") {
		t.Errorf("state %s, copied %+v, warnings %q", sb.State, sb.CopiedFiles, sb.Warnings)
	}
	if strings.Contains(strings.Join(sb.Warnings, ""), "\x1b") {
		t.Error("a warning has a control character of the guest")
	}
}

func TestCloneEmptyRepository(t *testing.T) {
	te, gd := newGitEnv(t)
	for _, args := range [][]string{{"update-ref", "-d", "HEAD"}} {
		runGitT(t, gd.repo, args...)
	}
	startClone(te, gd, "cl")
	if sb := te.get("cl"); !sbWarns(sb, "The repository "+gd.repo+" has no commits, so the clone has no files.") {
		t.Errorf("warnings %q", sb.Warnings)
	}
}

func TestCloneOrigin(t *testing.T) {
	bg := context.Background()
	te, gd := newGitEnv(t)
	repo := gd.repo
	branch := strings.TrimSpace(runGitT(t, repo, "symbolic-ref", "--short", "HEAD"))
	head := strings.TrimSpace(runGitT(t, repo, "rev-parse", "HEAD"))
	runGitT(t, repo, "remote", "add", "origin", "https://user:secret@example.com/o/r.git")
	runGitT(t, repo, "update-ref", "refs/remotes/origin/trunk", head)
	runGitT(t, repo, "update-ref", "refs/remotes/origin/dev", head)
	runGitT(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	runGitT(t, repo, "branch", "-q", "--set-upstream-to=origin/trunk")
	clone := startClone(te, gd, "cl")
	if got := te.get("cl"); got.Clone.Origin != "https://example.com/o/r.git" || len(got.Warnings) != 0 {
		t.Errorf("origin %q, warnings %q", got.Clone.Origin, got.Warnings)
	}
	conf := content(filepath.Join(clone, ".git"), "config")
	if strings.Contains(conf, "secret") || strings.Contains(conf, "user") {
		t.Errorf("the clone has the credentials of the host:\n%s", conf)
	}
	line := func(args ...string) string { return strings.TrimSpace(runGitT(t, clone, args...)) }
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"remote"}, "origin\nsource"},
		{[]string{"config", "remote.origin.url"}, "https://example.com/o/r.git"},
		{[]string{"config", "remote.pushDefault"}, "origin"},
		{[]string{"rev-parse", "origin/dev"}, head},
		{[]string{"symbolic-ref", "refs/remotes/origin/HEAD"}, "refs/remotes/origin/trunk"},
		{[]string{"rev-parse", "--abbrev-ref", branch + "@{upstream}"}, "origin/trunk"},
		{[]string{"config", "remote.source.url"}, filepath.ToSlash(repo)},
	} {
		if got := line(tc.args...); got != tc.want {
			t.Errorf("git %q: %q, want %q", tc.args, got, tc.want)
		}
	}
	// The commits of the agent still come to the host.
	commit(t, clone, "agent.txt")
	te.mustOp(te.m.Stop(bg, "cl", 10*time.Second))
	if got := te.get("cl").Clone; got.UnmergedCommits != 1 || got.UnfetchedCommits != 0 {
		t.Errorf("clone %+v", got)
	}

	// The option and the setting turn it off.
	off, on := false, true
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "off", CloneOrigin: &off, Start: true})
	if got := strings.TrimSpace(runGitT(t, gd.clone(sb.ID), "remote")); got != "source" {
		t.Errorf("remotes with no origin: %q", got)
	}
	te.setSettings(func(s *config.Settings) { s.Clone.Origin = &off })
	sb = te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "off2", Start: true})
	if got := strings.TrimSpace(runGitT(t, gd.clone(sb.ID), "remote")); got != "source" {
		t.Errorf("remotes with clone.origin off: %q", got)
	}
	sb = te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "on", CloneOrigin: &on, Start: true})
	if got := strings.TrimSpace(runGitT(t, gd.clone(sb.ID), "remote")); got != "origin\nsource" {
		t.Errorf("remotes with the option: %q", got)
	}
	_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: repo, Name: "direct", CloneOrigin: &on})
	wantCode(t, err, CodeInvalid)
}

// An origin that is a path of the host has no use in the sandbox. A guest that
// cannot set origin gives a warning.
func TestCloneOriginFails(t *testing.T) {
	te, gd := newGitEnv(t)
	runGitT(t, gd.repo, "remote", "add", "origin", "/srv/git/r.git")
	clone := startClone(te, gd, "cl")
	if sb := te.get("cl"); len(sb.Warnings) != 0 || sb.Clone.Origin != "" || strings.TrimSpace(runGitT(t, clone, "remote")) != "source" {
		t.Errorf("a path of the host: origin %q, warnings %q", sb.Clone.Origin, sb.Warnings)
	}
	runGitT(t, gd.repo, "remote", "set-url", "origin", "git@example.com:o/r.git")
	gd.set(func(_ string, argv []string) ([]byte, int) {
		if len(argv) > 2 && argv[2] == cloneOriginScript {
			return nil, 3
		}
		return nil, 0
	})
	startClone(te, gd, "bad")
	if sb := te.get("bad"); !sbWarns(sb, "Sandpit cannot add the remote origin to the clone: git failed with exit code 3") || sb.Clone.Origin != "" {
		t.Errorf("origin %q, warnings %q", sb.Clone.Origin, sb.Warnings)
	}
}
