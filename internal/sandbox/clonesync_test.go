package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// gitDriver is the fake driver with a guest that runs the commands of clone
// mode with the sh and the git of the host. The clone of the workspace repo is
// in the folder base/ID, and its guest path is the guest path of the workspace.
type gitDriver struct {
	*fakeDriver
	t    *testing.T
	repo string
	base string

	gmu sync.Mutex
	// before, when it is not nil, runs before each command of the guest. It
	// can return output, and an exit code that is not 0 replaces the command.
	before func(id string, argv []string) (out []byte, code int)
	cmds   []string
	// refusePut, when it is not empty, is the answer of the guest to a copy.
	refusePut string
}

// untar extracts a tar stream into dir with tar.
func untar(r io.Reader, dir string) ([]byte, error) {
	cmd := exec.Command("tar", "-x", "-f", "-", "-C", dir)
	cmd.Stdin = r
	return cmd.CombinedOutput()
}

// newGitEnv makes a test environment whose gvisor backend is a gitDriver for
// the workspace repo.
func newGitEnv(t *testing.T) (*testEnv, *gitDriver) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	allowTempClones(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "T")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "T")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	gd := &gitDriver{t: t, repo: gitRepo(t, "repo"), base: realTempDir(t)}
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		gd.fakeDriver = te.drv
		o.Drivers = map[string]backend.Driver{"gvisor": gd}
	})
	return te, gd
}

// clone returns the folder of the clone of the sandbox id.
func (d *gitDriver) clone(id string) string { return filepath.Join(d.base, id) }

func (d *gitDriver) set(f func(id string, argv []string) ([]byte, int)) {
	d.gmu.Lock()
	defer d.gmu.Unlock()
	d.before = f
}

func (d *gitDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	g := &gitGuest{fakeGuest: b.guest, d: d, id: id}
	go func() {
		_ = guestproto.Serve(c2, g)
		c2.Close()
	}()
	return c1, nil
}

type gitGuest struct {
	*fakeGuest
	d  *gitDriver
	id string
}

// host returns the host path of a guest path or of an argument. It has
// slashes, also on Windows: a shell reads a backslash as a quote.
func (g *gitGuest) host(s string) string {
	opt := ""
	if i := strings.IndexByte(s, '='); i > 0 && strings.HasPrefix(s, "--") {
		opt, s = s[:i+1], s[i+1:]
	}
	if rest, ok := strings.CutPrefix(s, guestPath(g.d.repo)); ok && (rest == "" || rest[0] == '/') {
		return opt + filepath.ToSlash(g.d.clone(g.id)) + rest
	}
	return opt + strings.ReplaceAll(s, cloneSourceDir, filepath.ToSlash(g.d.repo))
}

func (g *gitGuest) Serve(req guestproto.Request, st net.Conn) {
	switch {
	case req.Op == guestproto.OpFilesGet:
		defer st.Close()
		p := g.host(req.Path)
		b, err := os.ReadFile(p)
		if err != nil {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "no such file or folder"})
			return
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		tw := tar.NewWriter(st)
		_ = tw.WriteHeader(&tar.Header{Name: filepath.Base(p), Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(b))})
		_, _ = tw.Write(b)
		_ = tw.Close()
	case req.Op == guestproto.OpFilesPut:
		defer st.Close()
		g.d.gmu.Lock()
		refuse := g.d.refusePut
		g.d.gmu.Unlock()
		if refuse != "" {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: refuse})
			return
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		resp := guestproto.Response{OK: true}
		if out, err := untar(st, g.host(req.Path)); err != nil {
			resp = guestproto.Response{Error: string(out) + err.Error()}
		}
		_ = guestproto.WriteJSON(st, resp)
	case req.Op == guestproto.OpExecAttach && strings.HasPrefix(req.ExecID, "sandpit-clone"):
		defer st.Close()
		g.attach(req, st)
	default:
		g.fakeGuest.Serve(req, st)
	}
}

func (g *gitGuest) attach(req guestproto.Request, st net.Conn) {
	var start guestproto.Request
	for _, r := range g.ops(guestproto.OpExecStart) {
		if r.ExecID == req.ExecID {
			start = r
		}
	}
	if start.Argv == nil {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "no exec " + req.ExecID})
		return
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true})
	if start.Stdin {
		// The script waits for the line of the manager.
		if typ, data, err := guestproto.ReadTyped(st); err != nil || typ != guestproto.FrameStdin || string(data) != "\n" {
			return
		}
	}
	d := g.d
	d.gmu.Lock()
	before := d.before
	d.cmds = append(d.cmds, req.ExecID)
	d.gmu.Unlock()
	code := 0
	var out []byte
	if before != nil {
		out, code = before(g.id, start.Argv)
	}
	if out != nil {
		_ = guestproto.WriteTyped(st, guestproto.FrameStdout, out)
	}
	if out == nil && code == 0 {
		argv := make([]string, len(start.Argv))
		for i, a := range start.Argv {
			argv[i] = a
			if i != 2 || argv[0] != "sh" {
				argv[i] = g.host(a)
			}
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = "/"
		cmd.Env = os.Environ()
		for k, v := range start.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		cmd.Stdin = strings.NewReader("\n")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()
		code = cmd.ProcessState.ExitCode()
		for b := stdout.Bytes(); len(b) > 0; {
			n := min(len(b), 1000)
			_ = guestproto.WriteTyped(st, guestproto.FrameStdout, b[:n])
			b = b[n:]
		}
		if stderr.Len() > 0 {
			_ = guestproto.WriteTyped(st, guestproto.FrameStderr, stderr.Bytes())
		}
	}
	g.mu.Lock()
	g.exited[req.ExecID] = code
	g.mu.Unlock()
	b, _ := json.Marshal(guestproto.Exit{ExitCode: code})
	_ = guestproto.WriteTyped(st, guestproto.FrameExit, b)
}

// commit commits a file in dir and returns the commit.
func commit(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, dir, "add", "--", name)
	runGitT(t, dir, "commit", "-q", "-m", "add "+name)
	return strings.TrimSpace(runGitT(t, dir, "rev-parse", "HEAD"))
}

func writeFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("changed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// startClone makes and starts a sandbox in clone mode, and returns the folder
// of its clone.
func startClone(te *testEnv, d *gitDriver, name string) string {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: d.repo, Mode: ModeClone, Name: name})
	te.mustOp(te.m.Start(context.Background(), name))
	if got := te.get(name); got.State != StateRunning || !got.Clone.Ready || !got.Clone.Unknown() {
		te.t.Fatalf("after the start: %+v, clone %+v", got, got.Clone)
	}
	return d.clone(sb.ID)
}

func autoFetchOff(te *testEnv) {
	off := false
	te.setSettings(func(s *config.Settings) { s.Clone.AutoFetch = &off })
}

// TestCloneFetchAtStop is the main path: the agent commits, the stop brings
// the commits to the host, and the remove loses nothing.
func TestCloneFetchAtStop(t *testing.T) {
	te, d := newGitEnv(t)
	ctx := context.Background()
	clone := startClone(te, d, "cl")
	start := strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "HEAD"))
	one := commit(t, clone, "one")
	runGitT(t, clone, "switch", "-q", "-c", "fix/x")
	two := commit(t, clone, "two")
	runGitT(t, clone, "stash", "list")
	writeFiles(t, clone, "one", "new file")
	te.mustOp(te.m.Stop(ctx, "cl", 10*time.Second))

	sb := te.get("cl")
	want := &CloneState{Source: d.repo, Remote: "sandpit-cl", Path: guestPath(d.repo), Ready: true, Start: start, CheckedAt: sb.Clone.CheckedAt,
		UnmergedCommits: 2, UncommittedFiles: 2, Branch: "fix/x", Head: two,
		Branches: []CloneBranch{{Name: "fix/x", Commit: two}, {Name: "main", Commit: one}}}
	if sb.State != StateStopped || sb.Clone.CheckedAt.IsZero() || !reflect.DeepEqual(sb.Clone, want) {
		t.Fatalf("state %s, clone %+v, want %+v", sb.State, sb.Clone, want)
	}
	if sb.Clone.Unknown() || sb.Clone.Lost() != "2 files that are not committed" {
		t.Errorf("unknown %v, lost %q", sb.Clone.Unknown(), sb.Clone.Lost())
	}
	if got := strings.Fields(runGitT(t, d.repo, "rev-parse", "sandpit-cl/main", "sandpit-cl/fix/x")); !slices.Equal(got, []string{one, two}) {
		t.Errorf("branches on the host: %v", got)
	}
	if ents, _ := filepath.Glob(filepath.Join(clone, ".git", cloneBundleFile+"*")); len(ents) > 0 {
		t.Errorf("the bundle stays in the clone: %v", ents)
	}

	// The user merges a branch: the number changes with no new check.
	runGitT(t, d.repo, "merge", "-q", "sandpit-cl/main")
	if c := te.get("cl").Clone; c.UnmergedCommits != 1 {
		t.Errorf("after a merge: %+v", c)
	}
	if l := te.m.List(ctx, ListFilter{}); len(l) != 1 || l[0].Clone.UnmergedCommits != 1 {
		t.Errorf("list %+v", l[0].Clone)
	}

	// The state survives a restart of the daemon.
	te.reopen()
	if c := te.get("cl").Clone; c.UnmergedCommits != 1 || c.UncommittedFiles != 2 || c.Unknown() || len(c.Branches) != 2 {
		t.Errorf("after a restart: %+v", c)
	}

	// The remove keeps the branch with the commit that is not merged, and
	// tells what it deleted.
	op := te.mustOp(te.m.Remove(ctx, "cl", false))
	if op.Sandbox == nil || len(op.Sandbox.Warnings) != 2 {
		t.Fatalf("remove %+v", op.Sandbox)
	}
	if w := op.Sandbox.Warnings[0]; w != "Sandbox cl had 2 files that are not committed. The remove deleted this work with the sandbox disk." {
		t.Errorf("warning %q", w)
	}
	if w := op.Sandbox.Warnings[1]; !strings.Contains(w, "stay in "+d.repo+", in sandpit-cl/fix/x (1 commit).") ||
		!strings.Contains(w, "git -C "+d.repo+" merge sandpit-cl/fix/x") {
		t.Errorf("warning %q", w)
	}
	if got := strings.Fields(runGitT(t, d.repo, "for-each-ref", "--format=%(refname)", "refs/remotes")); !slices.Equal(got, []string{"refs/remotes/sandpit-cl/fix/x"}) {
		t.Errorf("refs after the remove: %v", got)
	}

	// A new sandbox with the name does not overwrite the branch.
	te.create(CreateRequest{Agent: "claude", Workspace: d.repo, Mode: ModeClone, Name: "cl"})
	if got := strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "sandpit-cl_1/fix/x")); got != two {
		t.Errorf("the kept branch: %s", got)
	}
	if w := te.get("cl").Warnings; !slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "They are now in sandpit-cl_1/fix/x (1 commit).") }) {
		t.Errorf("warnings %q", w)
	}
}

// TestCloneCheckRunning checks the clone of a running sandbox two times, with
// changes of the history between the checks.
func TestCloneCheckRunning(t *testing.T) {
	te, d := newGitEnv(t)
	ctx := context.Background()
	clone := startClone(te, d, "cl")
	check := func() *CloneState {
		t.Helper()
		sb, err := te.m.CheckClone(ctx, "cl")
		if err != nil {
			t.Fatal(err)
		}
		return sb.Clone
	}
	// Nothing new: no bundle, and the branch of the clone is a ref.
	if c := check(); c.Lost() != "" || c.UnmergedCommits != 0 || !c.Unknown() || c.Note != "" || c.Branch != "main" {
		t.Errorf("a new clone: %+v", c)
	}
	for _, id := range d.cmds {
		if strings.HasPrefix(id, cloneBundleExecID) {
			t.Error("the check made a bundle with no new commit")
		}
	}
	one := commit(t, clone, "one")
	if c := check(); c.UnmergedCommits != 1 || c.UnfetchedCommits != 0 || c.Head != one {
		t.Errorf("one commit: %+v", c)
	}
	// Amend, a detached HEAD and a stash entry.
	runGitT(t, clone, "commit", "-q", "--amend", "-m", "again")
	runGitT(t, clone, "switch", "-q", "--detach")
	head := commit(t, clone, "two")
	writeFiles(t, clone, "one")
	runGitT(t, clone, "stash")
	c := check()
	if c.UnmergedCommits != 2 || c.Stashes != 1 || c.UncommittedFiles != 0 || c.Branch != "" || c.Head != head || c.Lost() != "1 Git stash entry" {
		t.Errorf("a detached HEAD: %+v", c)
	}
	if got := strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "sandpit-cl/"+detachedBranch)); got != head {
		t.Errorf("detached HEAD on the host: %s", got)
	}
	// Back on a branch that has the commit: the extra ref goes.
	runGitT(t, clone, "switch", "-q", "-c", "work")
	if c := check(); c.UnmergedCommits != 2 || c.Branch != "work" {
		t.Errorf("on a branch: %+v", c)
	}
	if got := strings.Fields(runGitT(t, d.repo, "for-each-ref", "--format=%(refname:lstrip=3)", "refs/remotes")); !slices.Equal(got, []string{"main", "work"}) {
		t.Errorf("branches on the host: %v", got)
	}
	// A detached HEAD on a commit of the host makes no ref.
	runGitT(t, clone, "switch", "-q", "--detach", "source/main")
	if check(); strings.Contains(runGitT(t, d.repo, "branch", "-r"), detachedBranch) {
		t.Error("a ref for a detached HEAD on a commit of the host")
	}
	if _, err := te.m.CheckClone(ctx, "none"); err == nil {
		t.Error("no error for a sandbox that does not exist")
	}
}

func TestCloneFetchOff(t *testing.T) {
	te, d := newGitEnv(t)
	autoFetchOff(te)
	ctx := context.Background()
	clone := startClone(te, d, "cl")
	commit(t, clone, "one")
	two := commit(t, clone, "two")
	te.mustOp(te.m.Stop(ctx, "cl", 10*time.Second))
	c := te.get("cl").Clone
	if c.UnfetchedCommits != 2 || c.UnmergedCommits != 0 || c.Unknown() || c.Lost() != "2 commits that are not on the host" {
		t.Fatalf("clone %+v", c)
	}
	if got := runGitT(t, d.repo, "branch", "-r"); got != "" {
		t.Errorf("branches on the host: %s", got)
	}
	// The user gets the commits in another way: the number changes.
	runGitT(t, d.repo, "fetch", "-q", clone, "main:mine")
	if c := te.get("cl").Clone; c.UnfetchedCommits != 0 || c.Lost() != "" {
		t.Errorf("after a fetch of the user: %+v", c)
	}
	runGitT(t, d.repo, "update-ref", "-d", "refs/heads/mine")
	if c := te.get("cl").Clone; c.UnfetchedCommits != 2 {
		t.Errorf("after the user deleted the branch: %+v", c)
	}
	op := te.mustOp(te.m.Remove(ctx, "cl", false))
	if op.Sandbox == nil || len(op.Sandbox.Warnings) != 1 || !strings.Contains(op.Sandbox.Warnings[0], "2 commits that are not on the host") {
		t.Errorf("remove: %+v", op.Sandbox)
	}
	_ = two
}

// TestCloneForcedRemove removes a running sandbox: the remove first gets the
// commits.
func TestCloneForcedRemove(t *testing.T) {
	te, d := newGitEnv(t)
	clone := startClone(te, d, "cl")
	one := commit(t, clone, "one")
	writeFiles(t, clone, "x")
	op := te.mustOp(te.m.Remove(context.Background(), "cl", true))
	if op.Sandbox == nil || len(op.Sandbox.Warnings) != 2 || !strings.Contains(op.Sandbox.Warnings[0], "had 1 file that is not committed") {
		t.Fatalf("remove: %+v", op.Sandbox)
	}
	if got := strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "sandpit-cl/main")); got != one {
		t.Errorf("the commit on the host: %s", got)
	}
}

// TestCloneAutoRemove checks that the automatic removal of a sandbox gets the
// commits first, and that it keeps a sandbox whose clone has other work.
func TestCloneAutoRemove(t *testing.T) {
	te, d := newGitEnv(t)
	auto := func(name string) string {
		clone := startClone(te, d, name)
		yes := true
		if _, err := te.m.Update(bg, name, UpdateRequest{AutoRemove: &yes}); err != nil {
			t.Fatal(err)
		}
		return clone
	}
	stays := func(name string, timeout time.Duration, want string) {
		t.Helper()
		op := te.mustOp(te.m.Stop(bg, name, timeout))
		if op.Sandbox == nil || op.Sandbox.State != StateStopped {
			t.Fatalf("%s: the daemon removed the sandbox", name)
		}
		if w := op.Sandbox.Warnings; len(w) == 0 || !strings.Contains(w[len(w)-1], want) || !strings.Contains(w[len(w)-1], "sandpit rm "+name) {
			t.Errorf("%s: warnings %q", name, w)
		}
	}
	one := commit(t, auto("commits"), "one")
	if op := te.mustOp(te.m.Stop(bg, "commits", time.Second)); op.Sandbox != nil {
		t.Errorf("a sandbox whose commits are on the host stays: %q", op.Sandbox.Warnings)
	}
	if got := strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "sandpit-commits/main")); got != one {
		t.Errorf("the commit on the host: %s", got)
	}
	// Also a stop with a timeout of 0 checks the clone first.
	writeFiles(t, auto("files"), "x")
	stays("files", 0, "because its clone has 1 file that is not committed")
	auto("broken")
	d.set(func(string, []string) ([]byte, int) { return nil, 127 })
	stays("broken", time.Second, "could not check the commits and the files of its clone")
}

// TestCloneUnknown checks a sandbox that stopped with no check: a crash, a
// kill or a guest whose git does not work.
func TestCloneUnknown(t *testing.T) {
	te, d := newGitEnv(t)
	ctx := context.Background()
	clone := startClone(te, d, "cl")
	commit(t, clone, "one")
	te.mustOp(te.m.Stop(ctx, "cl", 0))
	if c := te.get("cl").Clone; !c.Unknown() {
		t.Fatalf("after a kill: %+v", c)
	}
	te.mustOp(te.m.Start(ctx, "cl"))
	d.set(func(string, []string) ([]byte, int) { return nil, 127 })
	te.mustOp(te.m.Stop(ctx, "cl", time.Second))
	c := te.get("cl").Clone
	if !c.Unknown() || !strings.Contains(c.Note, "The last check of the clone did not work: git cannot read the state of the clone in sandbox cl (exit code 127)") {
		t.Fatalf("after a stop with no git: %+v", c)
	}
	op := te.mustOp(te.m.Remove(ctx, "cl", false))
	if op.Sandbox == nil || len(op.Sandbox.Warnings) != 1 || !strings.Contains(op.Sandbox.Warnings[0], "Sandpit could not check the clone of sandbox cl before the remove") {
		t.Errorf("remove: %+v", op.Sandbox)
	}
}

// TestCloneFetchFails checks that a fetch that does not work keeps the
// numbers, so that a remove asks.
func TestCloneFetchFails(t *testing.T) {
	te, d := newGitEnv(t)
	ctx := context.Background()
	clone := startClone(te, d, "cl")
	commit(t, clone, "one")
	d.set(func(_ string, argv []string) ([]byte, int) {
		if argv[2] == cloneBundleScript {
			return nil, 128
		}
		return nil, 0
	})
	te.mustOp(te.m.Stop(ctx, "cl", time.Second))
	c := te.get("cl").Clone
	if c.Unknown() || c.UnfetchedCommits != 1 || !strings.Contains(c.Note, "The automatic fetch did not work") {
		t.Fatalf("clone %+v", c)
	}
	// The next stop works.
	d.set(nil)
	te.mustOp(te.m.Start(ctx, "cl"))
	te.mustOp(te.m.Stop(ctx, "cl", time.Second))
	if c := te.get("cl").Clone; c.UnfetchedCommits != 0 || c.UnmergedCommits != 1 || c.Note != "" {
		t.Errorf("clone %+v", c)
	}
}

// TestCloneFetchMissingBase removes the base commit from the host: the second
// bundle has all commits.
func TestCloneFetchMissingBase(t *testing.T) {
	te, d := newGitEnv(t)
	ctx := context.Background()
	runGitT(t, d.repo, "switch", "-q", "-c", "topic")
	commit(t, d.repo, "topic")
	runGitT(t, d.repo, "switch", "-q", "main")
	clone := startClone(te, d, "cl")
	runGitT(t, clone, "switch", "-q", "topic")
	tip := commit(t, clone, "one")
	runGitT(t, d.repo, "branch", "-q", "-D", "topic")
	runGitT(t, d.repo, "reflog", "expire", "--expire=now", "--all")
	runGitT(t, d.repo, "gc", "-q", "--prune=now")
	te.mustOp(te.m.Stop(ctx, "cl", time.Second))
	if c := te.get("cl").Clone; c.UnfetchedCommits != 0 || c.UnmergedCommits != 2 || c.Note != "" {
		t.Fatalf("clone %+v", c)
	}
	if got := strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "sandpit-cl/topic")); got != tip {
		t.Errorf("topic on the host: %s", got)
	}
	runGitT(t, d.repo, "fsck")
}

func TestProbeParser(t *testing.T) {
	id := strings.Repeat("a", 40)
	other := strings.Repeat("b", 40)
	good := id + "\x00refs/heads/main\x00" + id + " refs/heads/main\n" + id + " refs/heads/a/b\n\x00" +
		id + " refs/tags/host\n" + id + " refs/tags/moved\n" + id + " refs/tags/v/1\n\x003\x00\x00" +
		// The copied files, and the ones of them that changed.
		"M\x00same\x00A\x00new\nfile\x00D\x00gone\x00D\x00again\x00M\x00changed\x00\x00changed\x00\x00" +
		" M same\x00?? new\nfile\x00 D gone\x00 M again\x00 M changed\x00 M a\x00?? b\nc\x00"
	for _, size := range []int{1, 7, len(good)} {
		p := &probeParser{hostTags: map[string]string{"host": id, "moved": other}}
		for b := []byte(good); len(b) > 0; {
			n := min(size, len(b))
			if _, err := p.Write(b[:n]); err != nil {
				t.Fatal(err)
			}
			b = b[n:]
		}
		got, err := p.finish()
		want := &cloneProbe{head: id, branch: "main", commits: 3, files: 4,
			branches: []workspace.Ref{{Name: "main", Object: id}, {Name: "a/b", Object: id}},
			tags:     []workspace.Ref{{Name: "moved", Object: id}, {Name: "v/1", Object: id}}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("size %d: %+v %v", size, got, err)
		}
	}
	for name, s := range map[string]string{
		"empty":        "",
		"cut":          id + "\x00refs/heads/main\x00",
		"no copies":    id + "\x00\x00\x00\x000\x00\x00",
		"cut copies":   id + "\x00\x00\x00\x000\x00\x00A\x00x\x00\x00x\x00",
		"bad head":     "HEAD\x00\x00\x00\x000\x00\x00\x00\x00",
		"bad branch":   id + "\x00\x00" + id + " refs/tags/x\n\x00\x000\x00\x00\x00\x00",
		"bad ID":       id + "\x00\x00abc refs/heads/x\n\x00\x000\x00\x00\x00\x00",
		"bad tag":      id + "\x00\x00\x00" + id + " refs/heads/x\n\x000\x00\x00\x00\x00",
		"bad tag ID":   id + "\x00\x00\x00abc refs/tags/x\n\x000\x00\x00\x00\x00",
		"long tag":     id + "\x00\x00\x00" + id + " refs/tags/" + strings.Repeat("x", maxCloneEntry) + "\n\x000\x00\x00\x00\x00",
		"bad count":    id + "\x00\x00\x00\x00many\x00\x00\x00\x00",
		"negative":     id + "\x00\x00\x00\x00-1\x00\x00\x00\x00",
		"bad stash":    id + "\x00\x00\x00\x001\x00x\x00\x00\x00",
		"long field":   strings.Repeat("a", maxCloneField+1) + "\x00\x00\x00\x000\x00\x00\x00\x00",
		"many entries": id + "\x00\x00" + strings.Repeat(id+" refs/heads/x\n", maxCloneBranches+1) + "\x00\x000\x00\x00\x00\x00",
	} {
		p := &probeParser{}
		_, _ = p.Write([]byte(s))
		if got, err := p.finish(); err == nil {
			t.Errorf("%s: no error, %+v", name, got)
		}
	}
	// A long path is a file of the agent, and the tags have a limit.
	long := strings.Repeat("x", maxCloneEntry+1)
	p := &probeParser{}
	_, _ = p.Write([]byte(id + "\x00\x00\x00" + strings.Repeat(id+" refs/tags/x\n", maxCloneTags+1) + "\x000\x00\x00A\x00" + long + "\x00\x00\x00?? " + long + "\x00"))
	if got, err := p.finish(); err != nil || len(got.tags) != maxCloneTags || !got.moreTags || got.files != 1 {
		t.Errorf("limits: %v, %+v", err, got)
	}
}

func FuzzProbeParser(f *testing.F) {
	id := strings.Repeat("a", 40)
	f.Add([]byte(id+"\x00refs/heads/main\x00"+id+" refs/heads/main\n\x00"+id+" refs/tags/v1\n\x003\x002\x00A\x00a\x00D\x00b\x00\x00a\x00\x00 M a\x00 D b\x00"), uint8(3))
	f.Add([]byte("\x00\x00\x00\x000\x00\x00\x00\x00"), uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, size uint8) {
		p := &probeParser{hostTags: map[string]string{"v1": id}}
		for b := data; len(b) > 0; {
			n := min(int(size)+1, len(b))
			_, _ = p.Write(b[:n])
			b = b[n:]
		}
		got, err := p.finish()
		if err != nil {
			return
		}
		if got.commits < 0 || got.stashes < 0 || got.files < 0 || len(got.branches) > maxCloneBranches || len(got.tags) > maxCloneTags ||
			got.head != "" && !workspace.ValidObjectID(got.head) || got.branch != "" && !workspace.ValidBranch(got.branch) {
			t.Errorf("bad probe %+v", got)
		}
		for _, b := range append(got.branches, got.tags...) {
			if !workspace.ValidObjectID(b.Object) {
				t.Errorf("bad branch %q", b.Name)
			}
		}
	})
}

func TestTagsParser(t *testing.T) {
	a, b, c := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	good := a + "\n" + c + "^{commit} missing\n" + b + "\n\x00" + a + "\n" + c + "\n"
	for _, size := range []int{1, 7, len(good)} {
		p := &tagsParser{want: 3, only: map[string]bool{}}
		for s := []byte(good); len(s) > 0; {
			n := min(size, len(s))
			_, _ = p.Write(s[:n])
			s = s[n:]
		}
		if err := p.finish(); err != nil || !slices.Equal(p.commits, []string{a, "", b}) || !p.only[a] || p.only[b] || p.count != 2 {
			t.Errorf("size %d: %+v %v", size, p, err)
		}
	}
	for name, s := range map[string]string{
		"empty":      "",
		"no list":    a + "\n",
		"one tag":    "\x00",
		"three tags": a + "\n" + a + "\n" + a + "\n\x00",
		"cut":        a + "\n" + b + "\n\x00" + a,
		"bad commit": a + "\n" + b + "\n\x00main\n",
		"bad end":    a + "\n" + b + "\n\x00" + a + "\x00",
		"part":       a + "\n" + b + "\x00",
		"long":       a + "\n" + strings.Repeat("x", maxCloneEntry+1) + "\n\x00",
	} {
		p := &tagsParser{want: 2, only: map[string]bool{}}
		_, _ = p.Write([]byte(s))
		if err := p.finish(); err == nil {
			t.Errorf("%s: no error, %+v", name, p)
		}
	}
}

func FuzzTagsParser(f *testing.F) {
	id := strings.Repeat("a", 40)
	f.Add([]byte(id+"\nx missing\n\x00"+id+"\n"), uint8(2), uint8(9))
	f.Fuzz(func(t *testing.T, data []byte, want, size uint8) {
		p := &tagsParser{want: int(want), only: map[string]bool{}}
		for b := data; len(b) > 0; {
			n := min(int(size)+1, len(b))
			_, _ = p.Write(b[:n])
			b = b[n:]
		}
		if p.finish() != nil {
			return
		}
		if len(p.commits) != int(want) || p.count < 0 {
			t.Errorf("bad result %+v", p)
		}
		for _, c := range p.commits {
			if c != "" && !workspace.ValidObjectID(c) {
				t.Errorf("bad commit %q", c)
			}
		}
	})
}

func FuzzReadScriptOutput(f *testing.F) {
	var buf bytes.Buffer
	_ = guestproto.WriteTyped(&buf, guestproto.FrameStdout, []byte("out"))
	_ = guestproto.WriteTyped(&buf, guestproto.FrameStderr, []byte("err"))
	_ = guestproto.WriteTyped(&buf, guestproto.FrameExit, []byte(`{"exit_code":1}`))
	f.Add(buf.Bytes())
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, tail, _ := readScriptOutput(bytes.NewReader(data), io.Discard); len(tail) > maxCloneOutput {
			t.Errorf("%d bytes of stderr", len(tail))
		}
	})
}

// TestCloneHold checks that the commits stay out of the host repository while
// SetCloneHold gives a reason: no branch and no object, because the other
// sandboxes of the repository can read both.
func TestCloneHold(t *testing.T) {
	te, d := newGitEnv(t)
	clone := startClone(te, d, "cl")
	reason := "the task runs"
	te.m.SetCloneHold(func(sb *Sandbox) string {
		if sb.Name != "cl" {
			t.Errorf("a question about the sandbox %s", sb.Name)
		}
		return reason
	})
	one := commit(t, clone, "one")
	inHost := func() bool {
		cmd := exec.Command("git", "-C", d.repo, "cat-file", "-e", one)
		return cmd.Run() == nil
	}
	te.mustOp(te.m.Stop(bg, "cl", 10*time.Second))
	if c := te.get("cl").Clone; c.UnfetchedCommits != 1 || c.UnmergedCommits != 0 || c.Unknown() || c.Head != one || c.Note != reason {
		t.Errorf("after a stop with a hold: %+v", c)
	}
	if refs := runGitT(t, d.repo, "for-each-ref", "refs/remotes/sandpit-cl"); refs != "" || inHost() {
		t.Errorf("the work is in the host repository: refs %q, commit %v", refs, inHost())
	}

	// With no reason, the next stop gets them.
	te.mustOp(te.m.Start(bg, "cl"))
	reason = ""
	te.mustOp(te.m.Stop(bg, "cl", 10*time.Second))
	if c := te.get("cl").Clone; c.UnfetchedCommits != 0 || c.UnmergedCommits != 1 || c.Note != "" {
		t.Errorf("after a stop with no hold: %+v", c)
	}
	if got := strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "sandpit-cl/main")); got != one {
		t.Errorf("the branch has the commit %s, want %s", got, one)
	}
}
