package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// cloneDriver is the fake driver with a guest that runs the git commands
// of clone mode: the check exec gives checkCode, and the clone exec gives
// cloneCode and cloneOut.
type cloneDriver struct {
	*fakeDriver

	cmu       sync.Mutex
	checkCode int
	cloneCode int
	cloneOut  string
	// noGit makes the start of each git command fail as in a guest
	// with no git.
	noGit bool
	// hold, when it is not nil, makes the clone exec wait until it
	// closes. SIGTERM closes it.
	hold    chan struct{}
	held    bool
	signals []string
	// attached gets a value at each attach to the clone exec.
	attached chan struct{}
	// startHold, when it is not nil, makes Start wait until it closes.
	// startEntered gets a value when Start waits.
	startHold    chan struct{}
	startEntered chan struct{}
}

func (d *cloneDriver) Start(ctx context.Context, spec *backend.Spec) error {
	d.cmu.Lock()
	hold, entered := d.startHold, d.startEntered
	d.cmu.Unlock()
	if hold != nil {
		entered <- struct{}{}
		<-hold
	}
	return d.fakeDriver.Start(ctx, spec)
}

func newCloneDriver(fd *fakeDriver) *cloneDriver {
	return &cloneDriver{fakeDriver: fd, checkCode: 1, attached: make(chan struct{}, 16)}
}

// allowTempClones lets clone mode use a workspace in the temporary folder
// of the test, which can be in /tmp.
func allowTempClones(t *testing.T) {
	old := cloneVolatileDirs
	cloneVolatileDirs = nil
	t.Cleanup(func() { cloneVolatileDirs = old })
}

// newCloneEnv makes a test environment whose gvisor backend is a
// cloneDriver on te.drv.
func newCloneEnv(t *testing.T) (*testEnv, *cloneDriver) {
	allowTempClones(t)
	cd := newCloneDriver(nil)
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		cd.fakeDriver = te.drv
		o.Drivers = map[string]backend.Driver{"gvisor": cd}
	})
	return te, cd
}

func (d *cloneDriver) set(f func(d *cloneDriver)) {
	d.cmu.Lock()
	defer d.cmu.Unlock()
	f(d)
}

// release lets a clone exec that waits end with code.
func (d *cloneDriver) release(code int) {
	d.cmu.Lock()
	defer d.cmu.Unlock()
	d.cloneCode = code
	if d.hold != nil && !d.held {
		close(d.hold)
		d.held = true
	}
}

func (d *cloneDriver) gotSignals() []string {
	d.cmu.Lock()
	defer d.cmu.Unlock()
	return slices.Clone(d.signals)
}

func (d *cloneDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.guestDials.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	g := &cloneGuest{fakeGuest: b.guest, d: d}
	go func() {
		_ = guestproto.Serve(c2, g)
		c2.Close()
	}()
	return c1, nil
}

// cloneGuest serves the clone execs, and passes each other request to
// the fake guest.
type cloneGuest struct {
	*fakeGuest
	d *cloneDriver
}

func (g *cloneGuest) Serve(req guestproto.Request, st net.Conn) {
	if req.Op == guestproto.OpExecAttach && strings.HasPrefix(req.ExecID, cloneProbeExecID) {
		// The state of a clone with no commit of its own.
		defer st.Close()
		g.mu.Lock()
		g.reqs = append(g.reqs, req)
		g.exited[req.ExecID] = 0
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true})
		_, _, _ = guestproto.ReadTyped(st)
		_ = guestproto.WriteTyped(st, guestproto.FrameStdout, []byte("\x00refs/heads/main\x00\x00\x000\x00\x00\x00\x00"))
		b, _ := json.Marshal(guestproto.Exit{})
		_ = guestproto.WriteTyped(st, guestproto.FrameExit, b)
		return
	}
	if req.ExecID != cloneExecID && req.ExecID != cloneCheckExecID {
		g.fakeGuest.Serve(req, st)
		return
	}
	d := g.d
	switch req.Op {
	case guestproto.OpExecStart:
		d.cmu.Lock()
		noGit := d.noGit
		d.cmu.Unlock()
		if !noGit {
			g.fakeGuest.Serve(req, st)
			return
		}
		defer st.Close()
		g.mu.Lock()
		g.reqs = append(g.reqs, req)
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: `start git: exec "git": executable file not found in $PATH`})
	case guestproto.OpExecAttach:
		defer st.Close()
		g.mu.Lock()
		g.reqs = append(g.reqs, req)
		_, found := g.execs[req.ExecID]
		g.mu.Unlock()
		if !found {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "no exec " + req.ExecID})
			return
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Running: true})
		d.cmu.Lock()
		code, out, hold := d.checkCode, "", (chan struct{})(nil)
		if req.ExecID == cloneExecID {
			out, hold = d.cloneOut, d.hold
		}
		d.cmu.Unlock()
		if req.ExecID == cloneExecID {
			select {
			case d.attached <- struct{}{}:
			default:
			}
		}
		if out != "" {
			_ = guestproto.WriteTyped(st, guestproto.FrameStderr, []byte(out))
		}
		if hold != nil {
			<-hold
		}
		if req.ExecID == cloneExecID {
			d.cmu.Lock()
			code = d.cloneCode
			d.cmu.Unlock()
		}
		g.mu.Lock()
		g.exited[req.ExecID] = code
		g.mu.Unlock()
		b, _ := json.Marshal(guestproto.Exit{ExitCode: code})
		_ = guestproto.WriteTyped(st, guestproto.FrameExit, b)
	case guestproto.OpExecSignal:
		defer st.Close()
		d.cmu.Lock()
		d.signals = append(d.signals, req.Signal)
		d.cmu.Unlock()
		if req.Signal == "SIGTERM" && req.ExecID == cloneExecID {
			// git removes the clone and exits. A signal to the check
			// does not change the exit code of a later clone.
			d.release(128 + 15)
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
	default:
		g.fakeGuest.Serve(req, st)
	}
}

// execStarts returns the IDs of the exec starts of the guest.
func execStarts(g *fakeGuest) []string {
	if g == nil {
		return nil
	}
	var out []string
	for _, r := range g.ops(guestproto.OpExecStart) {
		out = append(out, r.ExecID)
	}
	return out
}

// remoteURL returns the URL of a remote of repo, or "".
func remoteURL(t *testing.T, repo, name string) string {
	t.Helper()
	out, err := runGitOut(repo, "config", "--get", "remote."+name+".url")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func runGitOut(dir string, args ...string) (string, error) {
	var buf bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Stdout = &buf
	err := cmd.Run()
	return buf.String(), err
}

func TestCloneModeChecks(t *testing.T) {
	allowTempClones(t)
	te := newTestEnv(t)
	repo := gitRepo(t, "repo")
	plain := workspaceDir(t, "plain")
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		req  CreateRequest
		want string
	}{
		{CreateRequest{Agent: "claude", Mode: ModeClone}, "a sandbox in clone mode needs a workspace"},
		{CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Worktree: "feature"}, "cannot use --worktree"},
		{CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Shadows: []string{"node_modules"}}, "cannot have shadow folders"},
		{CreateRequest{Agent: "claude", Workspace: plain, Mode: ModeClone}, "is not in a Git work tree"},
		{CreateRequest{Agent: "claude", Workspace: sub, Mode: ModeClone}, "is a subfolder of the Git work tree"},
		{CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone,
			Mounts: []backend.Mount{{Source: plain, Destination: repo + "/vendor"}}}, "would cover the clone"},
		{CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "x.lock"}, ""},
	}
	for _, c := range cases {
		op, err := te.m.Create(context.Background(), c.req)
		if err == nil {
			op = te.wait(op)
			if op.State == OpFailed {
				err = op.Err
			}
		}
		if err == nil {
			t.Errorf("%+v: no error", c.req)
			continue
		}
		var e *Error
		if !errors.As(err, &e) || e.Code != CodeInvalid || !strings.Contains(e.Message, c.want) {
			t.Errorf("%+v: error %v, want %s with %q", c.req, err, CodeInvalid, c.want)
		}
	}
	// A workspace in a folder that is a tmpfs in the guest.
	cloneVolatileDirs = []string{filepath.Dir(repo)}
	_, err := te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "which is a tmpfs in the sandbox") {
		t.Errorf("workspace in a tmpfs: %v", e)
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}
	if out, _ := runGitOut(repo, "remote"); strings.TrimSpace(out) != "" {
		t.Errorf("remotes after the refused creates: %q", out)
	}
}

// TestCloneStartDir checks a start folder in a clone: the guest must not
// make it, because git clones only into an empty folder.
func TestCloneStartDir(t *testing.T) {
	te, _ := newCloneEnv(t)
	repo := gitRepo(t, "repo")
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	guest := guestPath(repo)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl", Workdir: "sub", Start: true})
	if sb.Workdir != guest || sb.WorkFolder() != guest+"/sub" {
		t.Fatalf("the workdir %q, the start folder %q", sb.Workdir, sb.WorkFolder())
	}
	if g := te.drv.spec(sb.ID).Guest; g.Workdir != guest || g.StartDir != guest+"/sub" || g.MakeStartDir {
		t.Fatalf("the guest gets the workdir %q and the start folder %q (make %v)", g.Workdir, g.StartDir, g.MakeStartDir)
	}
	te.mustOp(te.m.Stop(context.Background(), "cl", 0))
	te.reopen()
	if got := te.get("cl"); got.WorkFolder() != guest+"/sub" {
		t.Fatalf("the start folder after a restart %q", got.WorkFolder())
	}
	_, err := te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "c2", Workdir: "nope"})
	wantCode(t, err, CodeInvalid)
}

func TestCloneCreateStartRemove(t *testing.T) {
	te, _ := newCloneEnv(t)
	repo := gitRepo(t, "repo")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl"})
	if sb.Mode != ModeClone || sb.Workdir != repo || len(sb.GitDirs) != 0 {
		t.Fatalf("sandbox %+v", sb)
	}
	want := &CloneState{Source: repo, Remote: "sandpit-cl", Path: repo}
	if !reflect.DeepEqual(sb.Clone, want) {
		t.Fatalf("clone %+v, want %+v", sb.Clone, want)
	}
	if len(sb.Mounts) != 1 || sb.Mounts[0] != (backend.Mount{Source: repo, Destination: cloneSourceDir, ReadOnly: true}) {
		t.Fatalf("mounts %+v", sb.Mounts)
	}
	if got := remoteURL(t, repo, "sandpit-cl"); got != "sandpit::cl" {
		t.Fatalf("remote URL %q", got)
	}
	if out, _ := runGitOut(repo, "config", "--get", "remote.sandpit-cl.tagopt"); strings.TrimSpace(out) != "--no-tags" {
		t.Errorf("tagopt %q", out)
	}

	// The first start makes the clone before the agent starts.
	te.mustOp(te.m.Start(context.Background(), "cl"))
	spec := te.drv.spec(sb.ID)
	if spec.Guest.AgentAutostart || spec.Guest.Workdir != repo {
		t.Errorf("guest config %+v", spec.Guest)
	}
	g := te.drv.guest(sb.ID)
	if got, want := execStarts(g), []string{cloneCheckExecID, cloneExecID, guestproto.AgentExecID}; !slices.Equal(got, want) {
		t.Fatalf("exec starts %v, want %v", got, want)
	}
	var clone guestproto.Request
	for _, r := range g.ops(guestproto.OpExecStart) {
		if r.ExecID == cloneExecID {
			clone = r
		}
	}
	if !slices.Equal(clone.Argv, cloneCommand(repo)) || clone.TTY || clone.Stdin || clone.User != "" {
		t.Errorf("clone exec %+v", clone)
	}
	if !slices.Contains(clone.Argv, "--no-hardlinks") || !slices.Contains(clone.Argv, "safe.directory="+cloneSourceDir) {
		t.Errorf("clone argv %v", clone.Argv)
	}
	got := te.get("cl")
	if got.State != StateRunning || got.Clone == nil || !got.Clone.Ready {
		t.Fatalf("after the start: %+v", got)
	}

	// The next start uses the clone.
	te.mustOp(te.m.Stop(context.Background(), "cl", 0))
	n := len(execStarts(g))
	te.mustOp(te.m.Start(context.Background(), "cl"))
	if !te.drv.spec(sb.ID).Guest.AgentAutostart {
		t.Error("the agent does not start at the second start")
	}
	if got := execStarts(g)[n:]; len(got) != 0 {
		t.Errorf("the second start ran execs: %v", got)
	}

	// Remove removes the remote.
	op := te.mustOp(te.m.Remove(context.Background(), "cl", true))
	if op.Sandbox != nil {
		t.Errorf("the remove has a sandbox: %+v", op.Sandbox)
	}
	if got := remoteURL(t, repo, "sandpit-cl"); got != "" {
		t.Errorf("the remote stays: %q", got)
	}
}

func TestCloneRemoveKeepsChangedRemote(t *testing.T) {
	allowTempClones(t)
	te := newTestEnv(t)
	repo := gitRepo(t, "repo")
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl"})
	runGitT(t, repo, "remote", "set-url", "sandpit-cl", "https://example.com/mine.git")
	op := te.mustOp(te.m.Remove(context.Background(), "cl", false))
	if op.Sandbox == nil || len(op.Sandbox.Warnings) != 1 || !strings.Contains(op.Sandbox.Warnings[0], "The Git remote sandpit-cl of "+repo+" stays") {
		t.Fatalf("remove operation %+v", op.Sandbox)
	}
	if strings.Contains(op.Sandbox.Warnings[0], "example.com") {
		t.Errorf("the warning has the URL of the user: %q", op.Sandbox.Warnings[0])
	}
	if got := remoteURL(t, repo, "sandpit-cl"); got != "https://example.com/mine.git" {
		t.Errorf("remote URL %q", got)
	}
	if _, err := te.m.Get(context.Background(), "cl"); err == nil {
		t.Error("the sandbox is still there")
	}
	alerts := alertsOf(ch, 300*time.Millisecond)
	if !slices.ContainsFunc(alerts, func(a events.Alert) bool {
		return a.Kind == events.AlertGitConfig && a.Details["change"] == "remote-kept" && a.Details["remote"] == "sandpit-cl"
	}) {
		t.Errorf("alerts %+v", alerts)
	}
}

func TestCloneRemoteConflictAndRollback(t *testing.T) {
	allowTempClones(t)
	te := newTestEnv(t)
	repo := gitRepo(t, "repo")
	runGitT(t, repo, "remote", "add", "sandpit-taken", "https://example.com/other.git")
	op, err := te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "taken"})
	if err != nil {
		t.Fatal(err)
	}
	op = te.wait(op)
	if op.State != OpFailed || op.Err.Code != CodeConflict || !strings.Contains(op.Err.Hint, "git -C "+repo+" remote remove sandpit-taken") {
		t.Fatalf("create: %+v", op.Err)
	}
	if got := remoteURL(t, repo, "sandpit-taken"); got != "https://example.com/other.git" {
		t.Errorf("the remote of the user changed: %q", got)
	}

	// A create that fails after the remote was added removes it.
	op, err = te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "gone",
		Template: "oci-layout:" + filepath.Join(realTempDir(t), "missing") + ":x"})
	if err != nil {
		t.Fatal(err)
	}
	if op = te.wait(op); op.State != OpFailed {
		t.Fatalf("create with a missing template: %+v", op)
	}
	if got := remoteURL(t, repo, "sandpit-gone"); got != "" {
		t.Errorf("the rollback left the remote: %q", got)
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}
}

func TestCloneLinkedWorktree(t *testing.T) {
	allowTempClones(t)
	te := newTestEnv(t)
	repo := gitRepo(t, "repo")
	wt := filepath.Join(realTempDir(t), "wt")
	runGitT(t, repo, "worktree", "add", "-q", "-b", "feature", wt)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: wt, Mode: ModeClone, Name: "wt"})
	common := filepath.Join(repo, ".git")
	want := []backend.Mount{
		{Source: wt, Destination: cloneSourceDir, ReadOnly: true},
		{Source: common, Destination: common, ReadOnly: true},
	}
	if !slices.Equal(sb.Mounts, want) {
		t.Fatalf("mounts %+v, want %+v", sb.Mounts, want)
	}
	// The remote is in the config of the main repository.
	if got := remoteURL(t, repo, "sandpit-wt"); got != "sandpit::wt" {
		t.Errorf("remote URL %q", got)
	}
}

func TestCloneFailures(t *testing.T) {
	te, cd := newCloneEnv(t)
	repo := gitRepo(t, "repo")
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl"})
	start := func() *Operation {
		t.Helper()
		op, err := te.m.Start(context.Background(), "cl")
		if err != nil {
			t.Fatal(err)
		}
		return te.wait(op)
	}

	cd.set(func(d *cloneDriver) {
		d.cloneCode, d.cloneOut = 128, "Cloning into '"+repo+"'...\nfatal: bad object \x1b[2Jx\n"
	})
	op := start()
	if op.State != OpFailed || op.Err.Code != CodeInternal || !strings.Contains(op.Err.Message, "failed with exit code 128: Cloning into") ||
		!strings.Contains(op.Err.Message, "fatal: bad object") || strings.ContainsRune(op.Err.Message, 0x1b) {
		t.Fatalf("start: %+v", op.Err)
	}
	sb := te.get("cl")
	if sb.State != StateError || sb.Clone.Ready {
		t.Errorf("after a failed clone: %+v", sb)
	}
	if st, _ := te.drv.Status(context.Background(), sb.ID); st.State == backend.StateRunning {
		t.Error("the sandbox runs after a failed clone")
	}

	cd.set(func(d *cloneDriver) {
		d.cloneOut = "fatal: destination path '" + repo + "' already exists and is not an empty directory.\n"
	})
	if op = start(); op.State != OpFailed || op.Err.Code != CodeConflict || !strings.Contains(op.Err.Hint, "sandpit rm cl") {
		t.Errorf("partial clone: %+v", op.Err)
	}

	cd.set(func(d *cloneDriver) { d.noGit = true })
	if op = start(); op.State != OpFailed || op.Err.Code != CodeInvalid || !strings.Contains(op.Err.Message, "cannot run git") {
		t.Errorf("no git: %+v", op.Err)
	}

	// A clone of an earlier boot is used as it is.
	cd.set(func(d *cloneDriver) { d.noGit, d.checkCode, d.cloneCode, d.cloneOut = false, 0, 1, "" })
	g := te.drv.guest(te.get("cl").ID)
	n := len(execStarts(g))
	if op = start(); op.State != OpSucceeded {
		t.Fatalf("start with a clone of an earlier boot: %+v", op.Err)
	}
	if got := execStarts(g)[n:]; !slices.Equal(got, []string{cloneCheckExecID, guestproto.AgentExecID}) {
		t.Errorf("exec starts %v", got)
	}
	if sb := te.get("cl"); sb.State != StateRunning || !sb.Clone.Ready {
		t.Errorf("after the start: %+v", sb)
	}
}

func TestCloneStopDuringClone(t *testing.T) {
	te, cd := newCloneEnv(t)
	repo := gitRepo(t, "repo")
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl"})
	cd.set(func(d *cloneDriver) { d.hold = make(chan struct{}) })
	startOp, err := te.m.Start(context.Background(), "cl")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-cd.attached:
	case <-time.After(10 * time.Second):
		t.Fatal("the clone did not start")
	}
	if sb := te.get("cl"); sb.State != StateStarting {
		t.Fatalf("state during the clone: %s", sb.State)
	}
	// The exec API refuses the sandbox until the clone is ready.
	if _, err := te.m.Exec(context.Background(), "cl", ExecRequest{Cmd: []string{"true"}}); err == nil {
		t.Error("an exec during the clone works")
	}
	te.mustOp(te.m.Stop(context.Background(), "cl", 0))
	op := te.wait(startOp)
	if op.State != OpFailed || op.Err.Code != CodeConflict {
		t.Errorf("start: %+v", op.Err)
	}
	if got := cd.gotSignals(); !slices.Equal(got, []string{"SIGTERM"}) {
		t.Errorf("signals %v", got)
	}
	if sb := te.get("cl"); sb.State != StateStopped || sb.Error != "" || sb.Clone.Ready {
		t.Errorf("after the stop: %+v", sb)
	}
}

func TestCloneResumeAfterRestart(t *testing.T) {
	te, cd := newCloneEnv(t)
	repo := gitRepo(t, "repo")
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl"})
	cd.set(func(d *cloneDriver) { d.hold = make(chan struct{}) })
	if _, err := te.m.Start(context.Background(), "cl"); err != nil {
		t.Fatal(err)
	}
	<-cd.attached
	// The daemon stops during the clone. The sandbox keeps running.
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	if len(cd.gotSignals()) != 0 {
		t.Errorf("the close stopped git: %v", cd.gotSignals())
	}
	o := te.options()
	o.Drivers = map[string]backend.Driver{"gvisor": cd}
	te.open(o)
	select {
	case <-cd.attached:
	case <-time.After(10 * time.Second):
		t.Fatal("the new manager does not wait for the clone")
	}
	if sb := te.get("cl"); sb.State != StateStarting {
		t.Fatalf("state after the restart: %s", sb.State)
	}
	cd.release(0)
	// The manager sets the state and Clone.Ready before it starts the
	// agent, so the test also waits for the exec start of the agent.
	eventually(t, "the clone is ready and the agent starts", func() bool {
		sb := te.get("cl")
		return sb.State == StateRunning && sb.Clone.Ready &&
			countOf(execStarts(te.drv.guest(sb.ID)), guestproto.AgentExecID) > 0
	})
	starts := execStarts(te.drv.guest(te.get("cl").ID))
	if countOf(starts, cloneExecID) != 1 || countOf(starts, guestproto.AgentExecID) != 1 {
		t.Errorf("exec starts %v", starts)
	}
}

// TestCloneStopBeforeClone checks that a stop that waits for the
// operation lock of a start stops the start before the clone, and that the
// next start makes the clone.
func TestCloneStopBeforeClone(t *testing.T) {
	te, cd := newCloneEnv(t)
	repo := gitRepo(t, "repo")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl"})
	hold := make(chan struct{})
	cd.set(func(d *cloneDriver) { d.startHold, d.startEntered = hold, make(chan struct{}, 1) })
	startOp, err := te.m.Start(context.Background(), "cl")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-cd.startEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("the start did not start the sandbox")
	}
	stopOp, err := te.m.Stop(context.Background(), "cl", 0)
	if err != nil {
		t.Fatal(err)
	}
	cd.set(func(d *cloneDriver) { d.startHold = nil })
	close(hold)
	if op := te.wait(startOp); op.State != OpFailed || op.Err.Code != CodeConflict {
		t.Errorf("start: %+v", op.Err)
	}
	if op := te.wait(stopOp); op.State != OpSucceeded {
		t.Errorf("stop: %+v", op.Err)
	}
	if got := execStarts(te.drv.guest(sb.ID)); slices.Contains(got, cloneExecID) || slices.Contains(got, guestproto.AgentExecID) {
		t.Errorf("exec starts after the stop: %v", got)
	}
	if got := te.get("cl"); got.State != StateStopped || got.Clone.Ready {
		t.Errorf("after the stop: %+v", got)
	}
	// The stop is done: the next start makes the clone.
	te.mustOp(te.m.Start(context.Background(), "cl"))
	if got := te.get("cl"); got.State != StateRunning || !got.Clone.Ready {
		t.Errorf("after the next start: %+v", got)
	}
}

// TestCloneParallelCreates checks that creates in clone mode for one
// repository at the same time all add their remotes.
func TestCloneParallelCreates(t *testing.T) {
	allowTempClones(t)
	te := newTestEnv(t)
	repo := gitRepo(t, "repo")
	const n = 6
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := "par" + string(rune('a'+i))
			op, err := te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: name})
			if err == nil {
				if op = te.wait(op); op.State != OpSucceeded {
					err = op.Err
				}
			}
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("create: %v", err)
	}
	for i := range n {
		name := "par" + string(rune('a'+i))
		if got := remoteURL(t, repo, "sandpit-"+name); got != "sandpit::"+name {
			t.Errorf("remote of %s: %q", name, got)
		}
	}
}

// TestCloneGuardsExtraMounts checks that the Git guard of a sandbox in
// clone mode watches the Git directories in an extra mount that the
// sandbox can write, and not the read-only source.
func TestCloneGuardsExtraMounts(t *testing.T) {
	allowTempClones(t)
	te := newTestEnv(t)
	repo := gitRepo(t, "repo")
	data := workspaceDir(t, "data")
	nested := filepath.Join(data, "lib")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitT(t, nested, "init", "-q")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl",
		Mounts: []backend.Mount{{Source: data, Destination: "/data"}}})
	gs := te.mi.guardSet(sb)
	if !slices.Equal(gs.roots, []string{data}) {
		t.Errorf("guard roots %v, want %v", gs.roots, []string{data})
	}
	if all := gs.all(); !slices.Contains(all, filepath.Join(nested, ".git")) || slices.Contains(all, filepath.Join(repo, ".git")) {
		t.Errorf("guarded Git directories %v", all)
	}
}

// TestCloneRetakesBaseline checks that the daemon takes the config sums
// of the Git guard of a running sandbox again after it adds a remote, and
// keeps a sum that the agent changed.
func TestCloneRetakesBaseline(t *testing.T) {
	allowTempClones(t)
	te := newTestEnv(t)
	repo := gitRepo(t, "repo")
	direct := te.create(CreateRequest{Agent: "claude", Workspace: repo, Name: "direct"})
	te.mustOp(te.m.Start(context.Background(), "direct"))
	gitDir := filepath.Join(repo, ".git")
	sum := func() string {
		t.Helper()
		b, err := readBaseline(te.mi.baselinePath(direct.ID))
		if err != nil {
			t.Fatal(err)
		}
		for _, db := range b.Dirs {
			if db.Path != gitDir {
				continue
			}
			for _, c := range db.Configs {
				if c.Name == "config" {
					return c.SHA256
				}
			}
		}
		t.Fatalf("no config sum for %s in %+v", gitDir, b)
		return ""
	}
	fileSum := func() string {
		root, err := os.OpenRoot(gitDir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		c, _ := workspace.ReadConfigFile(root, "config")
		return c.SHA256
	}
	if sum() != fileSum() {
		t.Fatal("the baseline does not have the sum of the config")
	}
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "c1"})
	if got, want := sum(), fileSum(); got != want {
		t.Errorf("after the remote add, the baseline sum is %s, want %s", got, want)
	}

	// A change that the guard has not seen stays in the baseline.
	before := sum()
	f, err := os.OpenFile(filepath.Join(gitDir, "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("[user]\n\tname = agent\n")
	f.Close()
	te.mustOp(te.m.Remove(context.Background(), "c1", false))
	if got := sum(); got != before {
		t.Errorf("the baseline took a change of the agent: %s, want %s", got, before)
	}
}

func TestCheckCloneState(t *testing.T) {
	good := &Sandbox{ID: "0123456789ab", Name: "cl", Mode: ModeClone, State: StateStopped, Workspace: "/src/repo", Workdir: "/src/repo",
		Clone: &CloneState{Source: "/src/repo", Remote: "sandpit-cl", Path: "/src/repo"}}
	if err := checkCloneState(good); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(sb *Sandbox){
		"no clone":       func(sb *Sandbox) { sb.Clone = nil },
		"other source":   func(sb *Sandbox) { sb.Clone.Source = "/other" },
		"other path":     func(sb *Sandbox) { sb.Clone.Path = "/other" },
		"relative":       func(sb *Sandbox) { sb.Workspace, sb.Clone.Source = "src", "src" },
		"other remote":   func(sb *Sandbox) { sb.Clone.Remote = "origin" },
		"bad commit":     func(sb *Sandbox) { sb.Clone.Start = "--all" },
		"clone in other": func(sb *Sandbox) { sb.Mode = ModeDirect },
	} {
		sb := cloneSandbox(good)
		f(sb)
		if err := checkCloneState(sb); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// A state file of a sandbox in clone mode.
	data, err := encodeState(good, agentState{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseState(data, good.ID); err != nil {
		t.Errorf("parseState: %v", err)
	}
}

func TestReadExecOutput(t *testing.T) {
	var buf bytes.Buffer
	_ = guestproto.WriteTyped(&buf, guestproto.FrameStdout, []byte("0123456789"))
	_ = guestproto.WriteTyped(&buf, guestproto.FrameStderr, []byte("abcdef"))
	b, _ := json.Marshal(guestproto.Exit{ExitCode: 7})
	_ = guestproto.WriteTyped(&buf, guestproto.FrameExit, b)
	code, out, err := readExecOutput(&buf, 8)
	if err != nil || code != 7 || string(out) != "89abcdef" {
		t.Fatalf("code %d, out %q, err %v", code, out, err)
	}
	// A stream with no exit frame.
	buf.Reset()
	_ = guestproto.WriteTyped(&buf, guestproto.FrameStdout, []byte("x"))
	if _, _, err := readExecOutput(&buf, 8); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("no exit frame: %v", err)
	}
	if got := lastLines([]byte("a\n\nb\r\nc\x1b[2J\nd\n"), 3); got != "b c [2J d" {
		t.Errorf("lastLines = %q", got)
	}
}

func FuzzReadExecOutput(f *testing.F) {
	var buf bytes.Buffer
	_ = guestproto.WriteTyped(&buf, guestproto.FrameStderr, []byte("fatal: x\n"))
	b, _ := json.Marshal(guestproto.Exit{ExitCode: 128})
	_ = guestproto.WriteTyped(&buf, guestproto.FrameExit, b)
	f.Add(buf.Bytes())
	f.Add([]byte{})
	f.Add([]byte{4, 0, 0, 0, 2, '{', '}'})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, out, err := readExecOutput(bytes.NewReader(data), 64)
		if len(out) > 64 {
			t.Fatalf("kept %d bytes", len(out))
		}
		if err == nil {
			_ = lastLines(out, maxCloneLines)
		}
		if msg := lastLines(out, maxCloneLines); strings.ContainsAny(msg, "\x00\x1b\n") || len(msg) > maxErrText+8 {
			t.Fatalf("lastLines = %q", msg)
		}
	})
}

// The messages of the daemon have the names of guest branches and host paths in
// commands. A user who copies a command must run only Git.
func TestCloneCommandsQuoted(t *testing.T) {
	const src = "/my src/repo"
	for _, branch := range []string{"main;touch${IFS}x", "a$(touch${IFS}x)", "a`touch${IFS}x`", "it's&x"} {
		merge := shellquote.Command("git", "-C", src, "merge", "sandpit-cl/"+branch)
		got := keptBranchHelp(src, "sandpit-cl", []workspace.RemoteRef{{Branch: branch, Commits: 1}})
		if want := "To merge a branch, run: " + merge + ". To delete it, run: " + shellquote.Command("git", "-C", src, "branch", "-D", "-r", "sandpit-cl/"+branch); got != want {
			t.Errorf("keptBranchHelp = %s, want %s", got, want)
		}
		sb := &Sandbox{Name: "cl", Mode: ModeClone, Clone: &CloneState{Source: src, Remote: "sandpit-cl", Branch: branch}}
		xerr := changesElsewhere(sb)
		if want := shellquote.Command("git", "-C", src, "fetch", "sandpit-cl") + ", then " + merge + "."; !strings.Contains(xerr.Hint, want) {
			t.Errorf("changesElsewhere = %s, want %s", xerr.Hint, want)
		}
	}
}

// A clone with a hostile branch name and a space in the path: the remove gives
// commands that a shell runs as they are.
func TestCloneKeptBranchCommand(t *testing.T) {
	ctx := context.Background()
	te, d := newGitEnv(t)
	repo := filepath.Join(d.base, "my repo")
	if err := os.Rename(d.repo, repo); err != nil {
		t.Fatal(err)
	}
	d.repo = repo
	clone := d.clone(te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl", Start: true}).ID)
	runGitT(t, clone, "checkout", "-q", "-b", "x;touch${IFS}bad")
	commit(t, clone, "agent.txt")
	te.mustOp(te.m.Stop(ctx, "cl", 10*time.Second))
	op := te.mustOp(te.m.Remove(ctx, "cl", false))
	i := slices.IndexFunc(op.Sandbox.Warnings, func(w string) bool { return strings.Contains(w, "To merge a branch, run: ") })
	if i < 0 {
		t.Fatalf("warnings %q", op.Sandbox.Warnings)
	}
	_, cmd, _ := strings.Cut(op.Sandbox.Warnings[i], "To merge a branch, run: ")
	cmd, _, _ = strings.Cut(cmd, ". To delete it")
	if goruntime.GOOS == "windows" {
		return
	}
	sh := exec.Command("sh", "-c", cmd)
	sh.Dir = t.TempDir()
	if out, err := sh.CombinedOutput(); err != nil {
		t.Errorf("%s: %v\n%s", cmd, err, out)
	}
	if !gone(filepath.Join(sh.Dir, "bad")) {
		t.Errorf("the name of the branch ran a command: %s", cmd)
	}
	if gone(filepath.Join(repo, "agent.txt")) {
		t.Errorf("the merge did not run: %s", cmd)
	}
}
