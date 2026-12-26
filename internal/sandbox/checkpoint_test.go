package sandbox

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gitsnap"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// checkpoint makes a checkpoint and waits for it.
func (te *testEnv) checkpoint(req CheckpointRequest) *Checkpoint {
	te.t.Helper()
	o := te.mustOp(te.m.CreateCheckpoint(context.Background(), req))
	if o.Kind != OpCheckpointCreate || o.Checkpoint == nil {
		te.t.Fatalf("operation = %+v", o)
	}
	// The next checkpoint comes after this one in the list.
	waittest.Later(te.t)
	return o.Checkpoint
}

// restore restores a checkpoint and waits for it. It returns the operation.
func (te *testEnv) restore(sandbox, cp string, parts ...CheckpointPart) *Operation {
	te.t.Helper()
	return te.mustOp(te.m.RestoreCheckpoint(context.Background(), RestoreRequest{Sandbox: sandbox, Checkpoint: cp, Parts: parts}))
}

func (te *testEnv) checkpoints(sandbox string) []*Checkpoint {
	te.t.Helper()
	l, err := te.m.Checkpoints(sandbox)
	if err != nil {
		te.t.Fatal(err)
	}
	return l
}

// failedOp waits for an operation that must fail with code.
func (te *testEnv) failedOp(op *Operation, err error, code string) *Error {
	te.t.Helper()
	if err != nil {
		te.t.Fatal(err)
	}
	o := te.wait(op)
	if o.State != OpFailed || o.Err == nil {
		te.t.Fatalf("operation %s = %s, want a failure", o.Kind, o.State)
	}
	return wantCode(te.t, o.Err, code)
}

// checkpointDir returns the names in the checkpoint folder of a sandbox.
func (te *testEnv) checkpointDir(id string) []string {
	te.t.Helper()
	ents, err := os.ReadDir(te.paths.SandboxCheckpointsDir(id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		te.t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// noLeftovers checks that no operation left a folder with a temporary name.
func (te *testEnv) noLeftovers(id string) {
	te.t.Helper()
	eventually(te.t, "no temporary folder", func() bool {
		return !slices.ContainsFunc(te.checkpointDir(id), func(n string) bool { return n[0] == '.' || n == journalName })
	})
}

func TestCheckpointCreate(t *testing.T) {
	te := newSnapEnv(t)
	ctx := context.Background()
	ws := gitRepo(t, "proj")
	writeText(t, filepath.Join(ws, "new.txt"), "not committed")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	te.writeDisk(sb.ID, "home/agent/notes", "one")

	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "first"})
	if !validCheckpointID(cp.ID) || cp.Name != "first" || cp.SandboxID != sb.ID || cp.Sandbox != sb.Name || cp.Reason != CheckpointManual || cp.Auto() {
		t.Fatalf("checkpoint = %+v", cp)
	}
	if cp.Disk == nil || cp.Disk.Bytes != 3 {
		t.Errorf("disk = %+v", cp.Disk)
	}
	if cp.Workspace == nil || cp.Workspace.Path != ws || cp.Workspace.Files != 2 || cp.Workspace.Branch == "" || cp.Workspace.Head == "" {
		t.Errorf("workspace = %+v", cp.Workspace)
	}
	dir := filepath.Join(te.paths.SandboxCheckpointsDir(sb.ID), cp.ID)
	if s := readOr(filepath.Join(dir, checkpointDiskDir, fakeDisk, "home/agent/notes")); s != "one" {
		t.Errorf("the copy of the disk has %q", s)
	}
	te.noLeftovers(sb.ID)

	second := te.checkpoint(CheckpointRequest{Sandbox: sb.ID, Parts: []CheckpointPart{CheckpointDisk}})
	if second.Workspace != nil || second.Disk == nil {
		t.Errorf("a checkpoint of the disk = %+v", second)
	}
	third := te.checkpoint(CheckpointRequest{Sandbox: sb.ID, Name: "files", Parts: []CheckpointPart{CheckpointWorkspace}})
	if third.Workspace == nil || third.Disk != nil {
		t.Errorf("a checkpoint of the workspace = %+v", third)
	}

	ids := func() (out []string) {
		for _, c := range te.checkpoints(sb.Name) {
			out = append(out, c.ID)
		}
		return out
	}
	want := []string{cp.ID, second.ID, third.ID}
	if got := ids(); !slices.Equal(got, want) {
		t.Errorf("checkpoints = %v, want %v", got, want)
	}
	if n := te.get(sb.ID).Checkpoints; n != 3 {
		t.Errorf("the sandbox has %d checkpoints", n)
	}
	// The checkpoints stay after a restart of the daemon.
	te.reopen()
	te.snapSpace()
	if got := ids(); !slices.Equal(got, want) {
		t.Errorf("checkpoints after a restart = %v, want %v", got, want)
	}
	for key, id := range map[string]string{"first": cp.ID, cp.ID: cp.ID, CheckpointLatest: third.ID} {
		if c, err := te.m.Checkpoint(sb.Name, key); err != nil || c.ID != id {
			t.Errorf("Checkpoint(%q) = %+v, %v", key, c, err)
		}
	}
	if _, du := te.m.DiskUsage(ctx); len(du) != 1 || du[0].CheckpointBytes < 6 {
		t.Errorf("disk usage = %+v", du)
	}

	// The workspace of the user did not change.
	if out := runGitT(t, ws, "status", "--porcelain", "--branch"); strings.Count(out, "\n") != 2 || !strings.Contains(out, "?? new.txt") {
		t.Errorf("git status = %q", out)
	}
	if out := runGitT(t, ws, "for-each-ref"); strings.Count(out, "\n") != 1 {
		t.Errorf("the refs of the user = %q", out)
	}

	if _, err := te.m.RemoveCheckpoint(ctx, sb.Name, "first"); err != nil {
		t.Fatal(err)
	}
	if got := ids(); !slices.Equal(got, want[1:]) {
		t.Errorf("checkpoints after the removal = %v", got)
	}
	te.noLeftovers(sb.ID)
	_, err := te.m.RemoveCheckpoint(ctx, sb.Name, "first")
	wantCode(t, err, CodeNotFound)

	// The copy of the workspace goes with its checkpoint, and the
	// repository with the last copy.
	if _, err := te.m.RemoveCheckpoint(ctx, sb.Name, "files"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "no repository", func() bool { return !slices.Contains(te.checkpointDir(sb.ID), checkpointGitDir) })

	// A remove takes the checkpoints with it.
	te.mustOp(te.m.Remove(ctx, sb.Name, false))
	eventually(t, "no checkpoint folder", func() bool {
		ents, err := os.ReadDir(te.paths.CheckpointsDir())
		return err == nil && len(ents) == 0
	})
}

func TestCheckpointRequests(t *testing.T) {
	te := newSnapEnv(t)
	ctx := context.Background()
	direct := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	none := te.create(CreateRequest{Agent: "shell", Name: "none"})
	te.checkpoint(CheckpointRequest{Sandbox: direct.Name, Name: "taken"})
	for _, tc := range []struct {
		req  CheckpointRequest
		code string
		text string
	}{
		{CheckpointRequest{Sandbox: "nobody"}, CodeNotFound, "nobody"},
		{CheckpointRequest{Sandbox: direct.Name, Name: "a b"}, CodeInvalid, "not valid"},
		{CheckpointRequest{Sandbox: direct.Name, Name: "../up"}, CodeInvalid, "not valid"},
		{CheckpointRequest{Sandbox: direct.Name, Name: "x\x1b[2J"}, CodeInvalid, "not valid"},
		{CheckpointRequest{Sandbox: direct.Name, Name: "latest"}, CodeInvalid, "special"},
		{CheckpointRequest{Sandbox: direct.Name, Name: "Current"}, CodeInvalid, "special"},
		{CheckpointRequest{Sandbox: direct.Name, Name: "cp-12345678"}, CodeInvalid, "special"},
		{CheckpointRequest{Sandbox: direct.Name, Name: "taken"}, CodeConflict, "taken"},
		{CheckpointRequest{Sandbox: direct.Name, Parts: []CheckpointPart{"memory"}}, CodeInvalid, "memory"},
		{CheckpointRequest{Sandbox: none.Name, Parts: []CheckpointPart{CheckpointWorkspace}}, CodeInvalid, "mountless"},
	} {
		_, err := te.m.CreateCheckpoint(ctx, tc.req)
		if e := wantCode(t, err, tc.code); !strings.Contains(e.Message, tc.text) || strings.Contains(e.Message, "\x1b") {
			t.Errorf("%+v: message %q, want %q in it", tc.req, e.Message, tc.text)
		}
	}
	if cp := te.checkpoint(CheckpointRequest{Sandbox: none.Name}); cp.Workspace != nil || cp.Disk == nil {
		t.Errorf("the checkpoint of a mountless sandbox = %+v", cp)
	}
	if _, err := te.m.Checkpoint(direct.Name, ""); err == nil {
		t.Error("an empty key finds a checkpoint")
	}

	// The limit of the checkpoints of the user.
	te.mi.mu.Lock()
	e := te.mi.byID[none.ID]
	for len(e.cps) < maxManualCheckpoints {
		e.cps = append(e.cps, &checkpointFile{Checkpoint: &Checkpoint{ID: "cp-" + randHex(4), Reason: CheckpointManual}})
	}
	te.mi.mu.Unlock()
	_, err := te.m.CreateCheckpoint(ctx, CheckpointRequest{Sandbox: none.Name})
	if x := wantCode(t, err, CodeConflict); !strings.Contains(x.Hint, "checkpoint rm") {
		t.Errorf("hint = %q", x.Hint)
	}
}

func TestCheckpointNoSnapshotter(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	_, err := te.m.CreateCheckpoint(ctx, CheckpointRequest{Sandbox: sb.Name})
	if e := wantCode(t, err, CodeNotImplemented); !strings.Contains(e.Hint, "--only workspace") {
		t.Errorf("hint = %q", e.Hint)
	}
	// The workspace alone works on each backend.
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Parts: []CheckpointPart{CheckpointWorkspace}})
	if cp.Disk != nil || cp.Workspace == nil {
		t.Errorf("checkpoint = %+v", cp)
	}
	if _, err := te.m.Fork(ctx, ForkRequest{Sandbox: sb.Name}); err == nil {
		t.Error("the fork needs no snapshotter")
	} else {
		wantCode(t, err, CodeNotImplemented)
	}
}

func TestCheckpointRunning(t *testing.T) {
	te := newSnapEnv(t)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj"), Start: true})
	te.writeDisk(sb.ID, "notes", "one")

	// An old guest agent cannot stop its writes.
	op, err := te.m.CreateCheckpoint(ctx, CheckpointRequest{Sandbox: sb.Name})
	if e := te.failedOp(op, err, CodeUnavailable); !strings.Contains(e.Hint, "sandpit stop "+sb.Name) {
		t.Errorf("hint = %q", e.Hint)
	}
	te.noLeftovers(sb.ID)

	te.stopped(sb.Name)
	g := te.snapGuest(sb.ID)
	te.mustOp(te.m.Start(ctx, sb.Name))
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	reqs := g.ops(guestproto.OpDiskFreeze)
	if len(reqs) != 1 || reqs[0].TimeoutMS != int(pauseLimit.Milliseconds()) {
		t.Errorf("freeze requests = %+v", reqs)
	}
	if g.frozen.Load() {
		t.Error("the guest is still paused")
	}
	if cp.Disk == nil || te.get(sb.ID).State != StateRunning {
		t.Errorf("checkpoint = %+v", cp)
	}

	// The guest cannot pause, or it did not keep the pause.
	for name, freeze := range map[string]func(st net.Conn){
		"refused": func(st net.Conn) {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "no pause\x1b[2J"})
		},
		"timeout": func(st net.Conn) {
			_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
			_, _ = io.ReadFull(st, make([]byte, 1))
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "the pause was too long\x1b[2J"})
		},
		"gone": func(st net.Conn) { _ = guestproto.WriteJSON(st, guestproto.Response{OK: true}) },
	} {
		g.mu.Lock()
		g.freeze = freeze
		g.mu.Unlock()
		op, err := te.m.CreateCheckpoint(ctx, CheckpointRequest{Sandbox: sb.Name})
		if e := te.failedOp(op, err, CodeUnavailable); strings.Contains(e.Message, "\x1b") || !strings.Contains(e.Hint, "sandpit stop") {
			t.Errorf("%s: error %q, hint %q", name, e.Message, e.Hint)
		}
		te.noLeftovers(sb.ID)
	}
	if n := len(te.checkpoints(sb.Name)); n != 1 {
		t.Errorf("%d checkpoints after the failures", n)
	}
}

// TestCheckpointSharesBlocks checks that a copy that shares the blocks of its
// source needs no free disk space.
func TestCheckpointSharesBlocks(t *testing.T) {
	te := newSnapEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	te.writeDisk(sb.ID, "notes", "one")
	te.mi.diskFree = func(string) (int64, error) { return 5, nil }
	te.mi.canClone = func(string) bool { return true }
	te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	if n := len(te.checkpoints(sb.Name)); n != 1 {
		t.Errorf("%d checkpoints", n)
	}
}

func TestCheckpointErrors(t *testing.T) {
	te := newSnapEnv(t)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	te.writeDisk(sb.ID, "notes", "one")
	create := func() (*Operation, error) {
		return te.m.CreateCheckpoint(ctx, CheckpointRequest{Sandbox: sb.Name})
	}

	te.mi.diskFree = func(string) (int64, error) { return 5, nil }
	op, err := create()
	if e := te.failedOp(op, err, CodeUnavailable); !strings.Contains(e.Message, "free disk space") {
		t.Errorf("message = %q", e.Message)
	}
	te.snapSpace()

	te.snap.set(func() { te.snap.copyErr = errors.New("read error\x1b[2J") })
	op, err = create()
	if e := te.failedOp(op, err, CodeInternal); strings.Contains(e.Message, "\x1b") {
		t.Errorf("message = %q", e.Message)
	}
	te.snap.set(func() { te.snap.copyErr = nil })
	te.noLeftovers(sb.ID)
	if n := len(te.checkpoints(sb.Name)); n != 0 {
		t.Errorf("%d checkpoints after the failures", n)
	}

	// A cancel ends the copy and leaves nothing.
	started := make(chan struct{})
	te.snap.set(func() {
		te.snap.copyHook = func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}
	})
	op, err = create()
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := te.m.CancelOperation(op.ID); err != nil {
		t.Fatal(err)
	}
	if o := te.wait(op); o.State != OpFailed {
		t.Errorf("the cancelled operation = %+v", o)
	}
	te.noLeftovers(sb.ID)

	// So does a forced remove.
	started = make(chan struct{})
	op, err = create()
	if err != nil {
		t.Fatal(err)
	}
	<-started
	te.mustOp(te.m.Remove(ctx, sb.Name, true))
	if o := te.wait(op); o.State != OpFailed {
		t.Errorf("the operation of a removed sandbox = %+v", o)
	}
	eventually(t, "no checkpoint folder", func() bool {
		ents, err := os.ReadDir(te.paths.CheckpointsDir())
		return err == nil && len(ents) == 0
	})
}

func TestCheckpointWorkspaceWarning(t *testing.T) {
	te := newSnapEnv(t)
	ws := workspaceDir(t, "proj")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}
	// The disk is worth a checkpoint also when the workspace is gone.
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	if cp.Disk == nil || cp.Workspace != nil || len(cp.Warnings) != 1 || !strings.Contains(cp.Warnings[0], "does not have the workspace") {
		t.Errorf("checkpoint = %+v", cp)
	}
	op, err := te.m.CreateCheckpoint(context.Background(), CheckpointRequest{Sandbox: sb.Name, Parts: []CheckpointPart{CheckpointWorkspace}})
	te.failedOp(op, err, CodeConflict)
}

func TestCheckpointAutomatic(t *testing.T) {
	te := newSnapEnv(t)
	ctx := context.Background()
	te.setSettings(func(s *config.Settings) { s.Checkpoints.Keep = 2 })
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj"), Start: true})
	if n := len(te.checkpoints(sb.Name)); n != 0 {
		t.Fatalf("%d checkpoints with the default settings", n)
	}
	te.setSettings(func(s *config.Settings) { s.Checkpoints.BeforeRun = true })
	manual := te.checkpoint(CheckpointRequest{Sandbox: te.stopped(sb.Name), Name: "mine"})
	var last string
	for range 4 {
		te.mustOp(te.m.Start(ctx, sb.Name))
		l := te.checkpoints(sb.Name)
		c := l[len(l)-1]
		if c.ID == last || c.Reason != CheckpointRun || !c.Auto() || c.Disk == nil || c.Workspace == nil {
			t.Fatalf("the checkpoint before a run = %+v", c)
		}
		last = c.ID
		// A start of a running sandbox is no run.
		te.mustOp(te.m.Start(ctx, sb.Name))
		if n := len(te.checkpoints(sb.Name)); n > 3 {
			t.Fatalf("%d checkpoints, want at most 2 of the daemon and 1 of the user", n)
		}
		te.stopped(sb.Name)
	}
	if l := te.checkpoints(sb.Name); len(l) != 3 || l[0].ID != manual.ID {
		t.Errorf("checkpoints = %+v", l)
	}

	// A copy that fails does not stop the run.
	te.snap.set(func() { te.snap.copyErr = errors.New("read error") })
	o := te.mustOp(te.m.Start(ctx, sb.Name))
	if !slices.ContainsFunc(o.Sandbox.Warnings, func(w string) bool { return strings.Contains(w, "no checkpoint") }) {
		t.Errorf("warnings = %q", o.Sandbox.Warnings)
	}
	te.noLeftovers(sb.ID)
}

// stopped stops a sandbox and returns its name.
func (te *testEnv) stopped(name string) string {
	te.t.Helper()
	te.mustOp(te.m.Stop(context.Background(), name, 0))
	return name
}

func TestCheckpointFirstStart(t *testing.T) {
	te := newSnapEnv(t)
	te.setSettings(func(s *config.Settings) { s.Checkpoints.BeforeRun = true })
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj"), Start: true})
	l := te.checkpoints(sb.Name)
	if len(l) != 1 || l[0].Reason != CheckpointRun || l[0].Workspace == nil {
		t.Errorf("checkpoints after a create with a start = %+v", l)
	}
}

func TestCheckpointStale(t *testing.T) {
	te := newSnapEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	keep := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	dir := te.paths.SandboxCheckpointsDir(sb.ID)
	root := te.paths.CheckpointsDir()
	gone, unread := newID(), newID()
	for _, d := range []string{
		filepath.Join(dir, ".new-cp-00000000", "disk"), filepath.Join(dir, ".del-cp-00000001-abcd"), filepath.Join(dir, restoreDir, "disk"),
		filepath.Join(root, ".fork-"+gone, "disk"), filepath.Join(root, ".del-"+gone+"-abcd"), filepath.Join(root, gone, "cp-00000002"),
		filepath.Join(root, unread, "cp-00000003"), filepath.Join(te.paths.SandboxDataDir(unread)),
		filepath.Join(dir, "cp-0000000x"), filepath.Join(dir, "cp-00000004"),
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeText(t, filepath.Join(te.paths.SandboxDataDir(unread), "sandbox.json"), "{")
	writeText(t, filepath.Join(dir, "cp-00000004", checkpointFileName), `{"version":1}`)
	te.reopen()
	if l := te.checkpoints(sb.Name); len(l) != 1 || l[0].ID != keep.ID {
		t.Fatalf("checkpoints = %+v", l)
	}
	te.noLeftovers(sb.ID)
	eventually(t, "the folders of the sandboxes that are gone", func() bool {
		ents, _ := os.ReadDir(root)
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		want := []string{sb.ID, unread}
		slices.Sort(want)
		return slices.Equal(names, want)
	})
	// A folder that the manager does not know stays.
	if l := te.checkpointDir(sb.ID); !slices.Contains(l, "cp-0000000x") || !slices.Contains(l, "cp-00000004") {
		t.Errorf("the checkpoint folder = %v", l)
	}
	// The repository of the workspace keeps the copy.
	store, err := gitsnap.Open(context.Background(), filepath.Join(dir, checkpointGitDir))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.Names(context.Background()); err != nil || !slices.Equal(n, []string{keep.ID}) {
		t.Errorf("copies = %v, %v", n, err)
	}
}

// TestCheckpointUnreadable checks that the copy of the workspace of a
// checkpoint stays when the daemon cannot read its record, for example after
// a downgrade.
func TestCheckpointUnreadable(t *testing.T) {
	te := newSnapEnv(t)
	ws := workspaceDir(t, "proj")
	code := filepath.Join(ws, "code.txt")
	writeText(t, code, "old")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	files := func() *Checkpoint {
		return te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Parts: []CheckpointPart{CheckpointWorkspace}})
	}
	newer, second, third := files(), files(), files()
	writeText(t, code, "new")
	record := filepath.Join(te.paths.SandboxCheckpointsDir(sb.ID), newer.ID, checkpointFileName)
	good := readOr(record)
	writeText(t, record, strings.Replace(good, `"version": 1`, `"version": 2`, 1))
	te.reopen()
	te.snapSpace()
	copies := func(want ...string) {
		t.Helper()
		slices.Sort(want)
		eventually(t, "the copies of the workspace", func() bool {
			out := runGitT(t, filepath.Join(te.paths.SandboxCheckpointsDir(sb.ID), checkpointGitDir), "for-each-ref", "--format=%(refname:lstrip=2)")
			return slices.Equal(strings.Fields(out), want)
		})
	}
	for _, step := range []struct {
		remove string
		want   []string
	}{{second.ID, []string{newer.ID, third.ID}}, {third.ID, []string{newer.ID}}} {
		if _, err := te.m.RemoveCheckpoint(bg, sb.Name, step.remove); err != nil {
			t.Fatal(err)
		}
		te.noLeftovers(sb.ID)
		copies(step.want...)
	}
	// The daemon can read the record again.
	writeText(t, record, good)
	te.reopen()
	te.snapSpace()
	te.restore(sb.Name, newer.ID)
	if got := readOr(code); got != "old" {
		t.Errorf("the workspace after the restore = %q", got)
	}
}

func TestCheckpointRemoveWaits(t *testing.T) {
	te := newSnapEnv(t)
	ctx := context.Background()
	te.mi.cpLockWait = 50 * time.Millisecond
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	started, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	te.snap.set(func() {
		te.snap.copyHook = func(ctx context.Context) error {
			if once.CompareAndSwap(false, true) {
				close(started)
				<-release
			}
			return nil
		}
	})
	op, err := te.m.CreateCheckpoint(ctx, CheckpointRequest{Sandbox: sb.Name})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	_, err = te.m.RemoveCheckpoint(ctx, sb.Name, cp.ID)
	wantCode(t, err, CodeConflict)
	close(release)
	te.mustOp(op, nil)
	if _, err := te.m.RemoveCheckpoint(ctx, sb.Name, cp.ID); err != nil {
		t.Error(err)
	}
}

func TestCheckpointFileCheck(t *testing.T) {
	good := func() *checkpointFile {
		return &checkpointFile{Version: 1, Checkpoint: &Checkpoint{ID: "cp-0123abcd", Name: "x1", SandboxID: "s", Reason: CheckpointRun}}
	}
	if err := good().check("s"); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(*checkpointFile){
		"version":        func(f *checkpointFile) { f.Version = 2 },
		"no checkpoint":  func(f *checkpointFile) { f.Checkpoint = nil },
		"id":             func(f *checkpointFile) { f.Checkpoint.ID = "../../x" },
		"name":           func(f *checkpointFile) { f.Checkpoint.Name = "../x" },
		"sandbox":        func(f *checkpointFile) { f.Checkpoint.SandboxID = "t" },
		"reason":         func(f *checkpointFile) { f.Checkpoint.Reason = "x" },
		"disk size":      func(f *checkpointFile) { f.Checkpoint.Disk = &DiskCopy{Bytes: -1} },
		"workspace size": func(f *checkpointFile) { f.Checkpoint.Workspace = &WorkspaceCopy{Files: -1} },
	} {
		c := good()
		f(c)
		if err := c.check("s"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func FuzzParseJournal(f *testing.F) {
	f.Add([]byte(`{"version":1,"checkpoint":"cp-00000001","stage":"disk","safety":{"version":1,"checkpoint":{"id":"cp-00000002","sandbox_id":"s","reason":"restore"}}}`))
	f.Add([]byte(`{"version":1,"checkpoint":"cp-00000001","stage":"disk","safety":{}}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		j, err := parseJournal(data, "s")
		if err != nil {
			return
		}
		if !validCheckpointID(j.Checkpoint) || !validCheckpointID(j.Safety.Checkpoint.ID) || j.Safety.Checkpoint.SandboxID != "s" {
			t.Errorf("a bad journal passed: %q", data)
		}
	})
}
