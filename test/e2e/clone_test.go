//go:build e2e

package e2e

import (
	"bytes"
	"context"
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
// of the sandbox and no tags, a push is refused, a stopped sandbox gives
// the start hint, and rm removes the remote only when its URL did not
// change.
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

	// A stopped sandbox gives the start hint. The next start keeps the
	// clone.
	d.MustRun(t, "stop", "-t", "1", name)
	if _, errOut, err := git.run("fetch", remote); err == nil || !strings.Contains(errOut, "Start it with: sandpit start "+name) {
		t.Errorf("fetch from a stopped sandbox: %v\n%s", err, errOut)
	}
	d.MustRun(t, "start", name)
	if got := strings.TrimSpace(d.Sh(t, name, "cd "+ws+" && git rev-parse HEAD")); got != guestHead {
		t.Errorf("after a restart, the clone has HEAD %s, want %s", got, guestHead)
	}

	// Inspect shows the clone.
	if r := d.MustRun(t, "inspect", name); !strings.Contains(r.Stdout, "Git remote:") || !strings.Contains(r.Stdout, remote) {
		t.Errorf("inspect:\n%s", r.Stdout)
	}

	// rm removes the remote and the refs of the remote.
	d.MustRun(t, "rm", "-f", name)
	if out, _, err := git.run("config", "--get", "remote."+remote+".url"); err == nil {
		t.Errorf("the remote stays after rm: %q", out)
	}
	if got := git.must("for-each-ref", "refs/remotes/"+remote+"/"); got != "" {
		t.Errorf("refs of the remote stay: %q", got)
	}

	// A remote whose URL the user changed stays, with a warning.
	name2 := UniqueName("cl")
	d.Create(t, "shell", ws, "--name", name2, "--mode", "clone", "--template", tpl, "--no-start")
	remote2 := "sandpit-" + name2
	git.must("remote", "set-url", remote2, "https://example.invalid/mine.git")
	r := d.MustRun(t, "rm", "-f", name2)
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
