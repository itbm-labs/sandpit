package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// workDriver is a cloneDriver whose guest runs the scripts of CollectWork
// with the shell of the host, on the clone in dir.
type workDriver struct {
	*cloneDriver
	dir string
	// pack, when it is not nil, changes the pack that the guest gives.
	pack func([]byte) []byte
}

func newWorkEnv(t *testing.T) (*testEnv, *workDriver) {
	allowTempClones(t)
	wd := &workDriver{cloneDriver: newCloneDriver(nil)}
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		wd.fakeDriver = te.drv
		o.Drivers = map[string]backend.Driver{"gvisor": wd}
	})
	return te, wd
}

func (d *workDriver) DialGuest(ctx context.Context, id string) (net.Conn, error) {
	c, err := d.cloneDriver.DialGuest(ctx, id)
	if err != nil {
		return nil, err
	}
	c.Close()
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	g := &workGuest{cloneGuest: &cloneGuest{fakeGuest: b.guest, d: d.cloneDriver}, d: d}
	go func() {
		_ = guestproto.Serve(c2, g)
		c2.Close()
	}()
	return c1, nil
}

type workGuest struct {
	*cloneGuest
	d *workDriver
}

// packLine is the line of workScript with the path of the pack.
var packLine = regexp.MustCompile(`(?m)^pack .*$`)

// linuxAnswer gives the output of workScript as Git in a sandbox, which is
// always Linux, writes it. Git for Windows prints C:/x for /c/x.
func linuxAnswer(out []byte) []byte {
	if goruntime.GOOS != "windows" {
		return out
	}
	return packLine.ReplaceAllFunc(out, func(line []byte) []byte {
		return []byte("pack " + guestPath(strings.TrimPrefix(string(line), "pack ")))
	})
}

// packFile returns the path on this computer of a path of linuxAnswer.
func packFile(p string) string {
	if goruntime.GOOS != "windows" || len(p) < 3 || p[0] != '/' || p[2] != '/' {
		return p
	}
	return p[1:2] + ":" + p[2:]
}

func (g *workGuest) Serve(req guestproto.Request, st net.Conn) {
	switch {
	case req.Op == guestproto.OpExecAttach && strings.HasPrefix(req.ExecID, workExecID):
		defer st.Close()
		g.mu.Lock()
		r := g.execs[req.ExecID]
		g.mu.Unlock()
		argv := slices.Clone(r.Argv)
		if argv[0] == "sh" {
			argv[4] = g.d.dir
		} else {
			// Windows has the program rm only in the shell of Git.
			last := len(argv) - 1
			argv[last] = packFile(argv[last])
			argv = append([]string{"sh", "-c", `exec "$@"`, "sh"}, argv...)
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		for k, v := range r.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		out, _ := cmd.CombinedOutput()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true})
		_ = guestproto.WriteTyped(st, guestproto.FrameStdout, linuxAnswer(out))
		code := cmd.ProcessState.ExitCode()
		g.mu.Lock()
		g.exited[req.ExecID] = code
		g.mu.Unlock()
		b, _ := json.Marshal(guestproto.Exit{ExitCode: code})
		_ = guestproto.WriteTyped(st, guestproto.FrameExit, b)
	case req.Op == guestproto.OpFilesGet:
		defer st.Close()
		data, err := os.ReadFile(packFile(req.Path))
		if err != nil {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "no such file"})
			return
		}
		if g.d.pack != nil {
			data = g.d.pack(data)
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		tw := tar.NewWriter(st)
		_ = tw.WriteHeader(&tar.Header{Name: filepath.Base(req.Path), Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(data)
		_ = tw.Close()
	default:
		g.cloneGuest.Serve(req, st)
	}
}

// workBox makes a started sandbox in clone mode with a real clone of repo.
func workBox(te *testEnv, d *workDriver, repo string) *Sandbox {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl"})
	te.mustOp(te.m.Start(bg, sb.Name))
	d.dir = filepath.Join(te.t.TempDir(), "clone")
	runGitT(te.t, repo, "clone", "-q", "-o", cloneOrigin, repo, d.dir)
	return te.get(sb.Name)
}

func agentCommit(t *testing.T, dir, file, body, message string) string {
	t.Helper()
	writeText(t, filepath.Join(dir, file), body)
	runGitT(t, dir, "add", "-A")
	runGitT(t, dir, "-c", "user.name=Agent", "-c", "user.email=agent@example.com", "commit", "-q", "-m", message)
	return strings.TrimSpace(runGitT(t, dir, "rev-parse", "HEAD"))
}

// failBranch makes a branch, and returns the error of the operation.
func failBranch(te *testEnv, req BranchRequest) *Error {
	te.t.Helper()
	op, err := te.m.MakeBranch(bg, req)
	if err != nil {
		te.t.Fatal(err)
	}
	if op = te.wait(op); op.State != OpFailed || op.Err == nil {
		te.t.Fatalf("the operation did not fail: %+v", op)
	}
	return op.Err
}

func rev(t *testing.T, repo, name string) string {
	t.Helper()
	return strings.TrimSpace(runGitT(t, repo, "rev-parse", name))
}

func TestBranchOfClone(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	base := rev(t, repo, "HEAD")
	workBox(te, d, repo)

	// No work: there is no branch.
	o := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"}))
	if o.Branch == nil || o.Branch.Branch != "" || !o.Branch.Empty() || branchExists(t, repo, "sandpit/cl") {
		t.Fatalf("branch with no work: %+v", o.Branch)
	}

	c1 := agentCommit(t, d.dir, "b.txt", "new\n", "add b")
	writeText(t, filepath.Join(d.dir, "c.txt"), "not in a commit\n")
	status := runGitT(t, d.dir, "status", "--porcelain")
	o = te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"}))
	res := o.Branch
	if o.Kind != OpBranch || res.Branch != "sandpit/cl" || !res.Created || res.Base != base || res.CommitCount != 2 || res.Uncommitted != 1 || len(res.Commits) != 2 {
		t.Fatalf("result %+v", res)
	}
	if rev(t, repo, "sandpit/cl") != res.Commit || rev(t, repo, "sandpit/cl~1") != c1 {
		t.Fatalf("branch %s, want %s after %s", rev(t, repo, "sandpit/cl"), res.Commit, c1)
	}
	if got := runGitT(t, repo, "show", "sandpit/cl:c.txt"); got != "not in a commit\n" {
		t.Errorf("c.txt = %q", got)
	}
	// The agent sees no change, and no file stays.
	if rev(t, d.dir, "HEAD") != c1 || runGitT(t, d.dir, "status", "--porcelain") != status {
		t.Error("the clone changed")
	}
	if left, _ := filepath.Glob(filepath.Join(d.dir, ".git", "sandpit-*")); len(left) != 0 {
		t.Errorf("files in the clone: %v", left)
	}
	if rev(t, repo, "HEAD") != base || runGitT(t, repo, "status", "--porcelain") != "" {
		t.Error("the work tree of the host changed")
	}

	// The agent commits the file itself: the branch moves forward with no
	// force, and its files are the files of the clone.
	agentCommit(t, d.dir, "c.txt", "now in a commit\n", "add c")
	old := res.Commit
	res = te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
	if !res.Moved || runGitT(t, repo, "merge-base", old, res.Commit) != old+"\n" {
		t.Fatalf("the branch did not move forward: %+v", res)
	}
	if got := runGitT(t, repo, "show", "sandpit/cl:c.txt"); got != "now in a commit\n" {
		t.Errorf("c.txt = %q", got)
	}
	// Again with no new work.
	again := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
	if again.Moved || again.Created || again.Commit != res.Commit || again.Base != base || again.Branch != "sandpit/cl" {
		t.Errorf("second branch %+v", again)
	}
}

func TestBranchCommitted(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	workBox(te, d, repo)
	c1 := agentCommit(t, d.dir, ".github/workflows/ci.yml", "on: push\n", "add ci")
	writeText(t, filepath.Join(d.dir, "c.txt"), "x\n")
	res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl", Branch: "fix/ci", WorkRequest: WorkRequest{Committed: true}})).Branch
	if res.Commit != c1 || res.Uncommitted != 1 || rev(t, repo, "fix/ci") != c1 {
		t.Fatalf("result %+v", res)
	}
	all := strings.Join(res.Warnings, "\n")
	if !strings.Contains(all, "1 file that is not in a commit") || !strings.Contains(all, ".github/workflows/ci.yml") {
		t.Errorf("warnings %q", all)
	}
}

// subjects returns the subjects of the commits, the newest one first.
func subjects(res *BranchResult) string {
	var s []string
	for _, c := range res.Commits {
		s = append(s, c.Subject)
	}
	return strings.Join(s, ", ")
}

// A branch of the user that has the work, or a part of it, does not change
// where the work starts.
func TestBranchBaseOfClone(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	// The local main branch has a commit that the remote does not have.
	runGitT(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	start := agentCommit(t, repo, "mine.txt", "m\n", "a commit of the user")
	workBox(te, d, repo)
	if got := te.get("cl").Clone.Start; got != start {
		t.Fatalf("the clone starts from %q, want %s", got, start)
	}
	one := agentCommit(t, d.dir, "b.txt", "b\n", "one")
	two := agentCommit(t, d.dir, "c.txt", "c\n", "two")
	runGitT(t, repo, "fetch", "-q", d.dir, "main:refs/remotes/sandpit-cl/main")

	for _, at := range []string{two, one} {
		runGitT(t, repo, "branch", "-f", "mine", at)
		runGitT(t, repo, "update-ref", "refs/remotes/origin/mine", at)
		res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
		if res.Branch == "" || res.Base != start || res.CommitCount != 2 || subjects(res) != "two, one" {
			t.Errorf("branch of the user at %s: %+v", at, res)
		}
	}
	// The remote has the work now.
	runGitT(t, repo, "update-ref", "refs/remotes/origin/main", two)
	if res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch; !res.Empty() {
		t.Errorf("merged work: %+v", res)
	}
}

// The clone of an older daemon has no start commit.
func TestBranchBaseOfOldClone(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	base := rev(t, repo, "HEAD")
	runGitT(t, repo, "branch", "-m", "trunk")
	sb := workBox(te, d, repo)
	te.mi.mu.Lock()
	te.mi.byID[sb.ID].sb.Clone.Start = ""
	te.mi.mu.Unlock()
	agentCommit(t, d.dir, "b.txt", "b\n", "one")
	res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
	if res.Base != base || subjects(res) != "one" {
		t.Errorf("result %+v", res)
	}
}

func TestBranchBaseOfDirect(t *testing.T) {
	te := newTestEnv(t)
	repo := gitRepo(t, "proj")
	base := rev(t, repo, "HEAD")
	runGitT(t, repo, "checkout", "-q", "-b", "fix")
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Name: "dir"})
	agentCommit(t, repo, "b.txt", "b\n", "one")
	runGitT(t, repo, "branch", "mine")
	agentCommit(t, repo, "c.txt", "c\n", "two")
	res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "dir"})).Branch
	if res.Base != base || subjects(res) != "two, one" {
		t.Errorf("result %+v", res)
	}
}

// A branch that cannot move to the work gets one more commit. The result has
// the commits of the branch, not the ones of the sandbox.
func TestBranchListsJoinedCommits(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	workBox(te, d, repo)
	writeText(t, filepath.Join(d.dir, "b.txt"), "b\n")
	make := func(message string) *BranchResult {
		return te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl", WorkRequest: WorkRequest{Message: message}})).Branch
	}
	first := make("first")
	writeText(t, filepath.Join(d.dir, "b.txt"), "bb\n")
	res := make("second")
	if !res.Moved || res.CommitCount != 2 || subjects(res) != "second, first" || res.Commits[0].ID != res.Commit || res.Commits[1].ID != first.Commit {
		t.Errorf("moved branch %+v", res)
	}
	// The same files with another message: the branch stays.
	if again := make("third"); again.Moved || again.Commit != res.Commit || subjects(again) != "second, first" {
		t.Errorf("same files %+v", again)
	}
}

func TestBranchConflicts(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	workBox(te, d, repo)
	agentCommit(t, d.dir, "b.txt", "new\n", "add b")

	_, err := te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl", Branch: "-bad"})
	wantCode(t, err, CodeInvalid)

	// A pack that is not valid adds nothing to the repository.
	d.pack = func(b []byte) []byte { return b[:len(b)/2] }
	before := runGitT(t, repo, "count-objects", "-v")
	o := failBranch(te, BranchRequest{Sandbox: "cl"})
	if branchExists(t, repo, "sandpit/cl") || runGitT(t, repo, "count-objects", "-v") != before {
		t.Errorf("bad pack: %v", o)
	}
	d.pack = nil

	// A branch with commits of the user, and the branch of the work tree.
	runGitT(t, repo, "checkout", "-q", "-b", "mine")
	agentCommit(t, repo, "mine.txt", "mine\n", "mine")
	tip := rev(t, repo, "mine")
	o = failBranch(te, BranchRequest{Sandbox: "cl", Branch: "mine"})
	if o.Code != CodeConflict || !strings.Contains(o.Message, "checked out") {
		t.Errorf("checked out branch: %v", o)
	}
	runGitT(t, repo, "checkout", "-q", "main")
	o = failBranch(te, BranchRequest{Sandbox: "cl", Branch: "mine"})
	if o.Code != CodeConflict || !strings.Contains(o.Hint, "--branch") || rev(t, repo, "mine") != tip {
		t.Errorf("other branch: %v", o)
	}
}

func TestBranchStartsStopped(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	sb := workBox(te, d, repo)
	agentCommit(t, d.dir, "b.txt", "new\n", "add b")
	te.mustOp(te.m.Stop(bg, "cl", 0))
	starts := len(execStarts(te.drv.guest(sb.ID)))
	te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"}))
	if !branchExists(t, repo, "sandpit/cl") {
		t.Error("no branch")
	}
	if s := te.get("cl").State; s != StateStopped {
		t.Errorf("state %s after the branch", s)
	}
	if ids := execStarts(te.drv.guest(sb.ID)); len(ids) >= starts && slices.Contains(ids[starts:], guestproto.AgentExecID) {
		t.Errorf("the agent started: %v", ids[starts:])
	}
	if te.drv.spec(sb.ID).Guest.AgentAutostart {
		t.Error("the guest starts the agent")
	}
}

func TestCollectAndImportWork(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	sb := workBox(te, d, repo)
	c1 := agentCommit(t, d.dir, "b.txt", "new\n", "add b")
	var pack, patch bytes.Buffer
	var w Work
	err := te.m.CollectWork(bg, "cl", WorkRequest{}, func(got *Work, p, diff func(context.Context, io.Writer) error) error {
		w = *got
		return errors.Join(p(bg, &pack), diff(bg, &patch))
	})
	if err != nil || w.Commit != c1 || !strings.Contains(patch.String(), "+new") {
		t.Fatalf("work %+v, patch %q: %v", w, patch.String(), err)
	}
	// The sandbox is gone, and the pack has the work.
	te.mustOp(te.m.Remove(bg, "cl", true))
	res, err := te.m.ImportWork(bg, sb.ID, w, &pack, "pick/one")
	if err != nil || !res.Created || rev(t, repo, "pick/one") != c1 {
		t.Fatalf("import %+v: %v", res, err)
	}
	if _, err := te.m.ImportWork(bg, sb.ID, Work{Repository: repo, Base: w.Base, Commit: strings.Repeat("a", 40)}, nil, "pick/two"); err == nil {
		t.Error("an import with no pack passed")
	}
}

// A saved work never undoes the newer work of its sandbox on the same branch.
func TestImportWorkAfterNewerWork(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	sb := workBox(te, d, repo)
	c1 := agentCommit(t, d.dir, "b.txt", "new\n", "add b")
	var pack bytes.Buffer
	var w Work
	if err := te.m.CollectWork(bg, "cl", WorkRequest{}, func(got *Work, p, _ func(context.Context, io.Writer) error) error {
		w = *got
		return p(bg, &pack)
	}); err != nil {
		t.Fatal(err)
	}
	data := pack.Bytes()
	if _, err := te.m.ImportWork(bg, sb.ID, w, bytes.NewReader(data), "pick/one"); err != nil {
		t.Fatal(err)
	}
	c2 := agentCommit(t, d.dir, "b.txt", "newer\n", "change b")
	te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl", Branch: "pick/one"}))
	res, err := te.m.ImportWork(bg, sb.ID, w, bytes.NewReader(data), "pick/one")
	if err != nil || res.Created || res.Moved || res.Commit != c2 || subjects(res) != "change b, add b" || rev(t, repo, "pick/one") != c2 {
		t.Errorf("import of the older work %+v: %v", res, err)
	}
	onlyWarning(t, res, "pick/one has newer work", "--branch")

	// The sandbox went back to an older commit: the branch gets its files.
	runGitT(t, d.dir, "reset", "-q", "--hard", c1)
	back := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl", Branch: "pick/one"})).Branch
	if !back.Moved || back.CommitCount != 3 || back.Commits[1].ID != c2 {
		t.Errorf("branch of the older commit %+v", back)
	}
}

// The same for an agent that makes no commit: no commit has the other one.
func TestImportWorkAfterNewerFiles(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "repo")
	sb := workBox(te, d, repo)
	save := func(body, date string) (w Work, pack []byte) {
		t.Helper()
		writeText(t, filepath.Join(d.dir, "b.txt"), body)
		t.Setenv("GIT_COMMITTER_DATE", date) // the guest makes the commit
		defer os.Unsetenv("GIT_COMMITTER_DATE")
		var b bytes.Buffer
		if err := te.m.CollectWork(bg, "cl", WorkRequest{}, func(got *Work, p, _ func(context.Context, io.Writer) error) error {
			w = *got
			return p(bg, &b)
		}); err != nil {
			t.Fatal(err)
		}
		return w, b.Bytes()
	}
	older, pack := save("old\n", "2020-01-01T00:00:00Z")
	later, laterPack := save("later\n", "2090-01-01T00:00:00Z")
	writeText(t, filepath.Join(d.dir, "b.txt"), "new\n")
	made := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl", Branch: "pick/one"})).Branch
	res, err := te.m.ImportWork(bg, sb.ID, older, bytes.NewReader(pack), "pick/one")
	if err != nil {
		t.Fatal(err)
	}
	if res.Moved || res.Commit != made.Commit || rev(t, repo, "pick/one") != made.Commit {
		t.Errorf("import of the older work %+v", res)
	}
	onlyWarning(t, res, "pick/one has newer work", "--branch")

	// The user made the branch while the agent worked: it gets the result.
	res, err = te.m.ImportWork(bg, sb.ID, later, bytes.NewReader(laterPack), "pick/one")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Moved || len(res.Warnings) != 0 || runGitT(t, repo, "show", "pick/one:b.txt") != "later\n" {
		t.Errorf("import of the later work %+v", res)
	}
}

func TestBranchOfReview(t *testing.T) {
	te := newTestEnv(t)
	repo := gitRepo(t, "proj")
	writeText(t, filepath.Join(repo, "gone.txt"), "x\n")
	agentCommit(t, repo, ".gitignore", "*.log\n", "ignore")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeReview, Name: "rev"})
	g := te.drv.guest(sb.ID)
	g.setForward(reviewFeatures, nil)
	te.mustOp(te.m.Start(bg, "rev"))
	g.upper.file("a.txt", "changed\n")
	g.upper.file("out.log", "log\n")
	g.upper.whiteout("gone.txt")
	base := rev(t, repo, "HEAD")
	res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "rev", WorkRequest: WorkRequest{Message: "The fix"}})).Branch
	if res.Branch != "sandpit/rev" || res.Base != base || res.CommitCount != 1 {
		t.Fatalf("result %+v", res)
	}
	if got := runGitT(t, repo, "diff", "--name-status", base, "sandpit/rev"); got != "M\ta.txt\nD\tgone.txt\n" {
		t.Errorf("changes %q", got)
	}
	if got := runGitT(t, repo, "log", "-1", "--format=%s", "sandpit/rev"); got != "The fix\n" {
		t.Errorf("message %q", got)
	}
	if runGitT(t, repo, "status", "--porcelain") != "" {
		t.Error("the workspace changed")
	}
	_, err := te.m.MakeBranch(bg, BranchRequest{Sandbox: "rev", WorkRequest: WorkRequest{Committed: true}})
	wantCode(t, err, CodeInvalid)
}

func TestBranchOfDirect(t *testing.T) {
	te := newTestEnv(t)
	repo := gitRepo(t, "proj")
	base := rev(t, repo, "HEAD")
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Name: "dir"})
	writeText(t, filepath.Join(repo, "b.txt"), "new\n")
	res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "dir"})).Branch
	if res.Branch != "sandpit/dir" || res.Base != base || res.CommitCount != 1 || res.Uncommitted != 1 {
		t.Fatalf("result %+v", res)
	}
	if rev(t, repo, "HEAD") != base || runGitT(t, repo, "status", "--porcelain") != "?? b.txt\n" {
		t.Error("the work tree changed")
	}
	// A second run after another change makes one more commit.
	writeText(t, filepath.Join(repo, "b.txt"), "newer\n")
	next := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "dir"})).Branch
	if !next.Moved || rev(t, repo, "sandpit/dir~1") != res.Commit {
		t.Errorf("second branch %+v", next)
	}

	te.create(CreateRequest{Agent: "claude", Mode: ModeMountless, Name: "none"})
	_, err := te.m.MakeBranch(bg, BranchRequest{Sandbox: "none"})
	wantCode(t, err, CodeInvalid)
	te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "plain"), Name: "plain"})
	if o := failBranch(te, BranchRequest{Sandbox: "plain"}); o.Code != CodeInvalid {
		t.Errorf("no repository: %v", o)
	}
}

// withSubmodule adds a submodule in the folder "sub" to repo, in a commit.
func withSubmodule(t *testing.T, repo string) {
	t.Helper()
	lib := gitRepo(t, "lib")
	runGitT(t, repo, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", lib, "sub")
	runGitT(t, repo, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "submodule")
}

// onlyWarning checks that the result has one warning, with all the texts.
func onlyWarning(t *testing.T, res *BranchResult, texts ...string) {
	t.Helper()
	if len(res.Warnings) != 1 {
		t.Errorf("warnings %q, want one with %q", res.Warnings, texts)
		return
	}
	for _, s := range texts {
		if !strings.Contains(res.Warnings[0], s) {
			t.Errorf("warning %q does not have %q", res.Warnings[0], s)
		}
	}
}

// The files of a submodule are not in a branch. The user must know, also when
// there is no other work.
func TestBranchSubmoduleDirect(t *testing.T) {
	te := newTestEnv(t)
	repo := gitRepo(t, "proj")
	withSubmodule(t, repo)
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Name: "dir"})
	if res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "dir"})).Branch; res.Branch != "" || len(res.Warnings) != 0 {
		t.Fatalf("no work: %+v", res)
	}
	writeText(t, filepath.Join(repo, "sub/a.txt"), "changed\n")
	for _, committed := range []bool{false, true} {
		res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "dir", WorkRequest: WorkRequest{Committed: committed}})).Branch
		if res.Branch != "" {
			t.Errorf("result %+v", res)
		}
		onlyWarning(t, res, "does not have the changes", `"sub"`, "Commit and push")
	}
	writeText(t, filepath.Join(repo, "b.txt"), "new\n")
	res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "dir"})).Branch
	if res.Branch == "" || res.Uncommitted != 1 {
		t.Errorf("result %+v", res)
	}
	onlyWarning(t, res, `"sub"`)
}

func TestBranchSubmoduleClone(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "proj")
	withSubmodule(t, repo)
	workBox(te, d, repo)
	runGitT(t, d.dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "update", "--init")
	if res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch; res.Branch != "" || len(res.Warnings) != 0 {
		t.Fatalf("no work: %+v", res)
	}
	sub := filepath.Join(d.dir, "sub")
	writeText(t, filepath.Join(sub, "new.c"), "n\n")
	res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
	if res.Branch != "" || res.Uncommitted != 0 {
		t.Errorf("result %+v", res)
	}
	onlyWarning(t, res, "does not have the files", `"sub"`, "sandpit cp cl:PATH DIR")

	// The branch gets the ID of a new commit, but not its files.
	agentCommit(t, sub, "a.txt", "changed\n", "fix the library")
	res = te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
	if res.Branch == "" || res.CommitCount != 1 {
		t.Errorf("result %+v", res)
	}
	onlyWarning(t, res, "only the commit IDs", `"sub"`)
}

func TestBranchNestedRepo(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "proj")
	workBox(te, d, repo)
	// Git writes both names in quotes.
	tool := "tool \"x\""
	if goruntime.GOOS == "windows" {
		// Windows permits no quote in a name.
		tool = "tool é"
	}
	runGitT(t, d.dir, "init", "-q", tool)
	agentCommit(t, filepath.Join(d.dir, tool), "main.c", "int x;\n", "a tool")
	res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
	if res.Branch == "" {
		t.Fatalf("result %+v", res)
	}
	onlyWarning(t, res, "only the commit IDs", strconv.Quote(tool))
	// The files in it that are not in a commit.
	writeText(t, filepath.Join(d.dir, tool, "main.c"), "int y;\n")
	runGitT(t, d.dir, "add", "-A")
	res = te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
	if len(res.Warnings) != 2 || !strings.Contains(res.Warnings[0], "the files of "+strconv.Quote(tool)) {
		t.Errorf("warnings %q", res.Warnings)
	}
}

func TestBranchLFS(t *testing.T) {
	te, d := newWorkEnv(t)
	repo := gitRepo(t, "proj")
	workBox(te, d, repo)
	// The clean filter of Git LFS makes this file from the content.
	oid := strings.Repeat("ab", 32)
	agentCommit(t, d.dir, "big.bin", "version https://git-lfs.github.com/spec/v1\noid sha256:"+oid+"\nsize 12345\n", "add a file of Git LFS")
	res := te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
	if res.Branch == "" {
		t.Fatalf("result %+v", res)
	}
	onlyWarning(t, res, "only the Git LFS pointers", `"big.bin"`)
	writeText(t, filepath.Join(repo, ".git/lfs/objects/ab/ab", oid), "content")
	res = te.mustOp(te.m.MakeBranch(bg, BranchRequest{Sandbox: "cl"})).Branch
	onlyWarning(t, res, "git lfs push", `"big.bin"`)
}

func TestWorkAnswerRepos(t *testing.T) {
	id := strings.Repeat("a", 40)
	out := "repo plain\nrepo \"tab\\there \\303\\251\"\nrepo \"bad\n" + strings.Repeat("repo x\n", 50) + "work " + id + "\nfiles 0\npack /w/.git/p.pack\n"
	a, err := parseWorkAnswer([]byte(out), "p.pack")
	if err != nil || len(a.repos) != maxWorkRepos || !slices.Equal(a.repos[:4], []string{"plain", "tab\there é", `"bad`, "x"}) {
		t.Errorf("answer %q, %v", a.repos, err)
	}
	if !strings.Contains(workScript, fmt.Sprintf("head -n %d\n", maxWorkRepos)) {
		t.Error("the script and the reader have different limits")
	}
}

func FuzzWorkAnswer(f *testing.F) {
	id := strings.Repeat("a", 40)
	f.Add([]byte("warning: x\nwork " + id + "\nfiles 3\npack /w/.git/p.pack\nbranch main\n"))
	f.Add([]byte("repo \"a\\tb\"\nrepo c\nwork " + id + "\nfiles 0\npack /w/.git/p.pack\n"))
	f.Add([]byte("work " + id + "\nfiles -1\npack ../p.pack\n"))
	f.Fuzz(func(t *testing.T, out []byte) {
		a, err := parseWorkAnswer(out, "p.pack")
		if err != nil {
			return
		}
		if !workspace.ValidObjectID(a.commit) || a.files < 0 || len(a.repos) > maxWorkRepos || path.Base(a.pack) != "p.pack" || !path.IsAbs(a.pack) || path.Clean(a.pack) != a.pack {
			t.Errorf("answer %+v", a)
		}
	})
}
