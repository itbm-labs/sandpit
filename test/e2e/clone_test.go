//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// hostGit runs git on the host in the repository repo, with the
// environment of the daemon, no user or system config, and a PATH that
// starts with a folder that has git-remote-sandpit, a link to the sandpit
// of the tests.
type hostGit struct {
	t    testing.TB
	repo string
	env  []string
}

func newHostGit(t testing.TB, d *Daemon, repo string) *hostGit {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("clone mode needs git on the host")
	}
	bin := t.TempDir()
	if err := os.Symlink(filepath.Join(suite.binDir, "sandpit"), filepath.Join(bin, "git-remote-sandpit")); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range d.Env() {
		if strings.HasPrefix(kv, "PATH=") {
			kv = "PATH=" + bin + string(os.PathListSeparator) + strings.TrimPrefix(kv, "PATH=")
		}
		env = append(env, kv)
	}
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return &hostGit{t: t, repo: repo, env: env}
}

// newCloneWorkspace makes an empty folder for a repository in /var/tmp,
// and returns its real path. Clone mode refuses a workspace in /tmp: the
// guest has a tmpfs there.
func newCloneWorkspace(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "sandpit-e2e-clone-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := removeTree(dir); err != nil {
			t.Logf("cannot remove the workspace %s: %v", dir, err)
		}
	})
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func (g *hostGit) run(args ...string) (string, string, error) {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", g.repo}, args...)...)
	cmd.Env = g.env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	return strings.TrimSpace(out.String()), errb.String(), err
}

func (g *hostGit) must(args ...string) string {
	g.t.Helper()
	out, errOut, err := g.run(args...)
	if err != nil {
		g.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, errOut)
	}
	return out
}

// TestClone checks clone mode with a template that has git: the create
// adds the remote sandpit-NAME to the host repository, the first start
// clones the read-only source into the guest, git fetch gets the commits
// of the sandbox and no tags, a push is refused, a stop gets the commits
// into the host repository, a fetch from the stopped sandbox works, and rm
// keeps the commits that no other branch has. rm removes the remote only
// when its URL did not change.
func TestClone(t *testing.T) {
	d := Shared(t)
	tpl := GitTemplate()
	d.PullTemplateRef(t, tpl)
	ws := newCloneWorkspace(t)
	git := newHostGit(t, d, ws)
	git.must("init", "-q", "-b", "main")
	writeFile(t, filepath.Join(ws, "a.txt"), "hello\n")
	git.must("add", "a.txt")
	git.must("-c", "user.name=Host", "-c", "user.email=host@example.com", "commit", "-q", "-m", "first")
	first := git.must("rev-parse", "HEAD")

	name := UniqueName("cl")
	sb := d.Create(t, "shell", ws, "--name", name, "--mode", "clone", "--template", tpl)
	remote := "sandpit-" + name
	if sb.Mode != api.Clone || sb.State != api.SandboxStateRunning || sb.Clone == nil || !sb.Clone.Ready ||
		sb.Clone.Remote != remote || sb.Clone.Source != ws || sb.Clone.Path != ws {
		t.Fatalf("sandbox after the create: %+v, clone %+v", sb, sb.Clone)
	}
	if got := git.must("config", "--get", "remote."+remote+".url"); got != "sandpit::"+name {
		t.Errorf("remote URL %q", got)
	}
	if got := git.must("config", "--get", "remote."+remote+".tagopt"); got != "--no-tags" {
		t.Errorf("remote tagopt %q", got)
	}

	// The guest has the clone at the workspace path, and the source
	// read-only.
	if got := strings.TrimSpace(d.Sh(t, name, "cd "+ws+" && git rev-parse HEAD && git remote get-url source && cat a.txt")); got != first+"\n/run/sandbox/source\nhello" {
		t.Errorf("the clone in the guest:\n%s", got)
	}
	if r := d.Exec(t, name, "sh", "-c", "touch /run/sandbox/source/new"); r.Code == 0 {
		t.Error("the guest can write the source")
	}
	// Root in the guest cannot write the source, and cannot mount it
	// read-write again.
	if r := d.Run(t, "exec", "-u", "root", name, "--", "sh", "-c", "touch /run/sandbox/source/new-root"); r.Code == 0 {
		t.Error("root in the guest can write the source")
	}
	if r := d.Run(t, "exec", "-u", "root", name, "--", "sh", "-c",
		"mount -o remount,rw /run/sandbox/source 2>/dev/null; touch /run/sandbox/source/new-remount"); r.Code == 0 {
		t.Error("root in the guest can write the source after a remount")
	}
	for _, f := range []string{"new", "new-root", "new-remount"} {
		if _, err := os.Stat(filepath.Join(ws, f)); err == nil {
			t.Errorf("the file %s of the guest is in the host repository", f)
		}
	}

	// A commit and a tag in the sandbox. The fetch gets the commit and
	// no tag.
	guestHead := strings.TrimSpace(d.Sh(t, name, "cd "+ws+" && echo more >> a.txt && git -c user.name=Agent -c user.email=agent@example.com commit -q -am second && git tag sandbox-tag && git rev-parse HEAD"))
	git.must("fetch", "-q", remote)
	if got := git.must("rev-parse", "refs/remotes/"+remote+"/main"); got != guestHead {
		t.Errorf("fetched %s, want %s", got, guestHead)
	}
	if got := git.must("tag", "-l"); got != "" {
		t.Errorf("the fetch got tags: %q", got)
	}
	if got := git.must("rev-parse", "HEAD"); got != first {
		t.Errorf("the fetch changed HEAD of the host: %s", got)
	}

	// A push is refused.
	if _, errOut, err := git.run("push", remote, "main:refs/heads/other"); err == nil || !strings.Contains(errOut, "pushing to a sandbox is not supported") {
		t.Errorf("push: %v\n%s", err, errOut)
	}

	// The diff has the commits and the files that are not committed.
	guestHead = strings.TrimSpace(d.Sh(t, name, "cd "+ws+" && echo third >> a.txt && git -c user.name=Agent -c user.email=agent@example.com commit -q -am third && echo new > new.txt && git rev-parse HEAD"))
	if r := d.MustRun(t, "diff", name); !strings.Contains(r.Stdout, "+more\n+third\n") || !strings.Contains(r.Stdout, "+++ b/new.txt") ||
		!strings.Contains(r.Stderr, "The clone has 2 commits of the branch main") {
		t.Errorf("diff of the clone: %s", r)
	}

	// A stop gets the commit into the host repository with no git fetch, and
	// counts the file that is not committed. A fetch from the stopped
	// sandbox works.
	git.must("update-ref", "-d", "refs/remotes/"+remote+"/main")
	d.MustRun(t, "stop", "-t", "1", name)
	if got := git.must("rev-parse", "refs/remotes/"+remote+"/main"); got != guestHead {
		t.Errorf("after the stop, the host has %s, want %s", got, guestHead)
	}
	if r := d.MustRun(t, "ls", "-a"); !strings.Contains(r.Stdout, "2 commits, 1 file") {
		t.Errorf("ls after the stop:\n%s", r.Stdout)
	}
	git.must("update-ref", "refs/heads/keep", guestHead)
	git.must("update-ref", "-d", "refs/remotes/"+remote+"/main")
	if _, errOut, err := git.run("fetch", remote); err != nil {
		t.Errorf("fetch from a stopped sandbox: %v\n%s", err, errOut)
	} else if got := git.must("rev-parse", "refs/remotes/"+remote+"/main"); got != guestHead {
		t.Errorf("fetched %s from the stopped sandbox, want %s", got, guestHead)
	}
	git.must("branch", "-q", "-D", "keep")

	// rm does not delete the file that is not committed with no question.
	if r := d.Run(t, "rm", name); r.Code == 0 || !strings.Contains(r.Stderr, "1 file that is not committed") || !strings.Contains(r.Stderr, "sandpit rm -f "+name) {
		t.Errorf("rm of a clone with a file that is not committed: %s", r)
	}

	// The next start keeps the clone.
	d.MustRun(t, "start", name)
	if got := strings.TrimSpace(d.Sh(t, name, "cd "+ws+" && git rev-parse HEAD")); got != guestHead {
		t.Errorf("after a restart, the clone has HEAD %s, want %s", got, guestHead)
	}

	// Inspect shows the clone.
	if r := d.MustRun(t, "inspect", name); !strings.Contains(r.Stdout, "Git remote:") || !strings.Contains(r.Stdout, remote) {
		t.Errorf("inspect:\n%s", r.Stdout)
	}

	// rm removes the remote. The host did not merge the branch, so its ref
	// stays, and rm tells it.
	r := d.MustRun(t, "rm", "-f", name)
	if !strings.Contains(r.Stderr, remote+"/main") || !strings.Contains(r.Stderr, "1 file that") {
		t.Errorf("rm -f of a clone with work: %s", r)
	}
	if out, _, err := git.run("config", "--get", "remote."+remote+".url"); err == nil {
		t.Errorf("the remote stays after rm: %q", out)
	}
	if got := git.must("for-each-ref", "--format=%(refname) %(objectname)", "refs/remotes/"+remote+"/"); got != "refs/remotes/"+remote+"/main "+guestHead {
		t.Errorf("refs of the remote after rm: %q", got)
	}

	// A remote whose URL the user changed stays, with a warning.
	name2 := UniqueName("cl")
	d.Create(t, "shell", ws, "--name", name2, "--mode", "clone", "--template", tpl, "--no-start")
	remote2 := "sandpit-" + name2
	git.must("remote", "set-url", remote2, "https://example.invalid/mine.git")
	r = d.MustRun(t, "rm", "-f", name2)
	if !strings.Contains(r.Stderr, "The Git remote "+remote2) || strings.Contains(r.Stderr, "example.invalid") {
		t.Errorf("rm with a changed remote: %s", r)
	}
	if got := git.must("config", "--get", "remote."+remote2+".url"); got != "https://example.invalid/mine.git" {
		t.Errorf("remote URL after rm %q", got)
	}

	// A linked worktree: the guest also gets the main Git directory, and
	// the remote goes to the config of the main repository.
	wt := newCloneWorkspace(t)
	git.must("worktree", "add", "-q", "-b", "feature", wt)
	name3 := UniqueName("cl")
	sb3 := d.Create(t, "shell", wt, "--name", name3, "--mode", "clone", "--template", tpl)
	if sb3.Clone == nil || !sb3.Clone.Ready || len(sb3.Mounts) != 2 {
		t.Fatalf("sandbox of the worktree: %+v", sb3)
	}
	if got := strings.TrimSpace(d.Sh(t, name3, "cd "+wt+" && git rev-parse --abbrev-ref HEAD && git rev-parse HEAD")); got != "feature\n"+first {
		t.Errorf("the clone of the worktree:\n%s", got)
	}
	if r := d.Exec(t, name3, "sh", "-c", "touch "+filepath.Join(ws, ".git", "new")); r.Code == 0 {
		t.Error("the guest can write the main Git directory")
	}
	git.must("fetch", "-q", "sandpit-"+name3)
	if got := git.must("rev-parse", "refs/remotes/sandpit-"+name3+"/feature"); got != first {
		t.Errorf("fetched %s from the worktree sandbox, want %s", got, first)
	}
	d.MustRun(t, "rm", "-f", name3)
	if out, _, err := git.run("config", "--get", "remote.sandpit-"+name3+".url"); err == nil {
		t.Errorf("the remote of the worktree sandbox stays after rm: %q", out)
	}
	if got := git.must("for-each-ref", "refs/remotes/sandpit-"+name3+"/"); got != "" {
		t.Errorf("refs with no commit of their own stay: %q", got)
	}

	// Clone mode refuses a folder that is not the top of a repository,
	// and a repository in /tmp.
	sub := filepath.Join(ws, "sub")
	mkdir(t, sub)
	if r := d.Run(t, "create", "shell", sub, "--mode", "clone", "--template", tpl, "--no-start"); r.Code == 0 || !strings.Contains(r.Stderr, "subfolder") {
		t.Errorf("create in a subfolder: %s", r)
	}
	tmp := NewWorkspace(t)
	if strings.HasPrefix(tmp, "/tmp/") {
		tg := newHostGit(t, d, tmp)
		tg.must("init", "-q", "-b", "main")
		if r := d.Run(t, "create", "shell", tmp, "--mode", "clone", "--template", tpl, "--no-start"); r.Code == 0 || !strings.Contains(r.Stderr, "tmpfs") {
			t.Errorf("create in /tmp: %s", r)
		}
	}
}

// TestCloneHostFiles checks the files and the remote that a clone gets from
// the host: a warning for the files that Git does not have, the files of
// --include and .worktreeinclude, --include-uncommitted, and the remote
// origin with no credentials.
func TestCloneHostFiles(t *testing.T) {
	d := Shared(t)
	tpl := GitTemplate()
	d.PullTemplateRef(t, tpl)
	ws := newCloneWorkspace(t)
	git := newHostGit(t, d, ws)
	git.must("init", "-q", "-b", "main")
	writeFile(t, filepath.Join(ws, "a.txt"), "hello\n")
	writeFile(t, filepath.Join(ws, ".gitignore"), "*.env\n*.key\n*.log\n")
	writeFile(t, filepath.Join(ws, ".worktreeinclude"), "*.env\n")
	git.must("add", ".")
	git.must("-c", "user.name=Host", "-c", "user.email=host@example.com", "commit", "-q", "-m", "first")
	git.must("remote", "add", "origin", "https://user:not-a-secret@example.invalid/team/app.git")
	writeFile(t, filepath.Join(ws, "a.txt"), "changed\n")
	for _, f := range []string{"new.txt", "dev.env", "tls.key", "build.log"} {
		writeFile(t, filepath.Join(ws, f), f+"\n")
	}
	list := "cd " + ws + " && cat a.txt && ls"

	name := UniqueName("cl")
	r := d.MustRun(t, "create", "shell", ws, "--name", name, "--mode", "clone", "--template", tpl, "--include", "*.key")
	d.CleanupSandbox(t, name)
	if !strings.Contains(r.Stderr, "a.txt") || !strings.Contains(r.Stderr, "new.txt") || !strings.Contains(r.Stderr, "--include-uncommitted") ||
		!strings.Contains(r.Stderr, "Sandpit copied 2 host files into the clone: dev.env and tls.key.") {
		t.Errorf("create with files that are not committed: %s", r)
	}
	if got := strings.TrimSpace(d.Sh(t, name, list)); got != "hello\na.txt\ndev.env\ntls.key" {
		t.Errorf("the files of the clone:\n%s", got)
	}
	if got := strings.TrimSpace(d.Sh(t, name, "cd "+ws+" && git remote get-url origin")); got != "https://example.invalid/team/app.git" {
		t.Errorf("the remote origin of the clone: %q", got)
	}

	name2 := UniqueName("cl")
	r = d.MustRun(t, "create", "shell", ws, "--name", name2, "--mode", "clone", "--template", tpl, "--include-uncommitted", "--no-origin")
	d.CleanupSandbox(t, name2)
	if strings.Contains(r.Stderr, "--include-uncommitted") {
		t.Errorf("create with --include-uncommitted: %s", r)
	}
	if got := strings.TrimSpace(d.Sh(t, name2, list)); got != "changed\na.txt\ndev.env\nnew.txt" {
		t.Errorf("the files of the clone with --include-uncommitted:\n%s", got)
	}
	if got := strings.TrimSpace(d.Sh(t, name2, "cd "+ws+" && git remote")); got != "source" {
		t.Errorf("the remotes of the clone with --no-origin: %q", got)
	}
}

// TestWorktree checks the worktree flow: the name from the whole branch
// name, --from, the note about a shared folder, rm with the command that
// removes the worktree, and rm --worktree, which refuses to delete work.
func TestWorktree(t *testing.T) {
	d := Shared(t)
	ws := filepath.Join(NewWorkspace(t), "app")
	mkdir(t, ws)
	git := newHostGit(t, d, ws)
	git.must("init", "-q", "-b", "main")
	create := func(args ...string) Result {
		t.Helper()
		return d.Run(t, append([]string{"create", "shell", ws, "--no-start", "--template", Template()}, args...)...)
	}
	if r := create("--worktree", "x"); r.Code == 0 || !strings.Contains(r.Stderr, "has no commits") {
		t.Errorf("a worktree of a repository with no commits: %s", r)
	}
	commit := func(text string) string {
		t.Helper()
		git.must("-c", "user.name=Host", "-c", "user.email=host@example.com", "commit", "-q", "--allow-empty", "-m", text)
		return git.must("rev-parse", "HEAD")
	}
	first := commit("first")
	commit("second")

	branch := "feat/" + UniqueName("wt")
	name := "shell-" + strings.ReplaceAll(branch, "/", "-")
	wt := filepath.Join(filepath.Dir(ws), "app.worktrees", filepath.FromSlash(branch))
	if r := create("--worktree", branch, "--from", first); r.Code != 0 {
		t.Fatalf("create with --worktree: %s", r)
	}
	d.CleanupSandbox(t, name)
	if got := git.must("rev-parse", "refs/heads/"+branch); got != first {
		t.Errorf("the branch starts at %s, want %s", got, first)
	}

	// The worktree has a new file, so rm --worktree removes nothing.
	writeFile(t, filepath.Join(wt, "new.txt"), "x\n")
	if r := d.Run(t, "rm", "-f", "--worktree", name); r.Code == 0 || !strings.Contains(r.Stderr, "new.txt") {
		t.Errorf("rm --worktree with a file that is not committed: %s", r)
	}
	d.MustRun(t, "inspect", name)
	if err := os.Remove(filepath.Join(wt, "new.txt")); err != nil {
		t.Fatal(err)
	}
	r := d.MustRun(t, "rm", "-f", "--worktree", name)
	if _, err := os.Lstat(wt); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(r.Stderr, "Removed the worktree") {
		t.Errorf("rm --worktree: %v, %s", err, r)
	}
	if got := git.must("branch", "--list", branch); got != "" {
		t.Errorf("the branch stays after rm --worktree: %q", got)
	}

	// With no --worktree, rm keeps the worktree and shows the command.
	if r := create("--worktree", branch); r.Code != 0 {
		t.Fatalf("create with --worktree again: %s", r)
	}
	if r := d.MustRun(t, "rm", "-f", name); !strings.Contains(r.Stderr, "worktree remove "+wt) || !strings.Contains(r.Stderr, "branch -d "+branch) {
		t.Errorf("rm of a sandbox in a worktree: %s", r)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("rm removed the worktree: %v", err)
	}
}
