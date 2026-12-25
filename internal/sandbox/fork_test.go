package sandbox

import (
	"context"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// fork forks a sandbox and waits for it.
func (te *testEnv) fork(req ForkRequest) *Sandbox {
	te.t.Helper()
	o := te.mustOp(te.m.Fork(bg, req))
	if o.Kind != OpFork || o.Sandbox == nil || o.Target != o.Sandbox.Name {
		te.t.Fatalf("operation = %+v", o)
	}
	return te.get(o.Sandbox.Name)
}

func anyHas(l []string, want string) bool {
	return slices.ContainsFunc(l, func(s string) bool { return strings.Contains(s, want) })
}

// noStage checks that no fork left a staging folder.
func (te *testEnv) noStage() {
	te.t.Helper()
	eventually(te.t, "no staging folder", func() bool {
		ents, err := os.ReadDir(te.paths.CheckpointsDir())
		return os.IsNotExist(err) || err == nil && !slices.ContainsFunc(ents, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), ".") })
	})
}

// TestForkWarningsEnd checks that a warning about a port, a secret or an MCP
// server goes away when the fork gets it.
func TestForkWarningsEnd(t *testing.T) {
	te := newSnapEnv(t)
	te.create(CreateRequest{Agent: "claude", Name: "box"})
	for _, n := range []string{"github", "npm"} {
		if err := te.sec.Set("box", n, []byte("token")); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(name string, host, guest uint16) {
		t.Helper()
		if _, err := te.m.PublishPort(bg, name, portfwd.Mapping{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: host, GuestPort: guest}); err != nil {
			t.Fatal(err)
		}
	}
	publish("box", 18080, 80)
	publish("box", 18081, 81)
	te.fork(ForkRequest{Sandbox: "box", Name: "copy", MCPServers: []string{"docs"}})
	want := func(warnings ...string) {
		t.Helper()
		var got []string
		for _, w := range te.get("copy").Warnings {
			if strings.HasPrefix(w, "The fork") {
				got = append(got, w)
			}
		}
		if len(got) != len(warnings) {
			t.Fatalf("warnings %q, want %q", got, warnings)
		}
		for i, w := range warnings {
			if !strings.Contains(got[i], w) {
				t.Errorf("warning %q, want %q", got[i], w)
			}
		}
	}
	want("127.0.0.1:18080, 127.0.0.1:18081", "box has: github, npm.", "box has: docs.")
	publish("copy", 28080, 80)
	want("of sandbox box: 127.0.0.1:18081.", "github, npm", "docs")
	publish("copy", 28081, 81)
	want("github, npm", "docs")
	// Another sandbox gets the secret.
	te.m.PushCredential(bg, CredentialChange{Scope: "box", Name: "github"})
	want("github, npm", "docs")
	if err := te.sec.Set("copy", "github", []byte("token")); err != nil {
		t.Fatal(err)
	}
	te.m.PushCredential(bg, CredentialChange{Scope: "copy", Name: "github"})
	want("box has: npm.", "docs")
	if err := te.sec.Set(secrets.ScopeGlobal, "npm", []byte("token")); err != nil {
		t.Fatal(err)
	}
	te.m.PushCredential(bg, CredentialChange{Scope: secrets.ScopeGlobal, Name: "npm"})
	want("docs")
	te.m.impl.mcpServerNames = func(scope string) []string { return map[string][]string{"copy": {"docs"}}[scope] }
	te.m.MCPServersChanged("box")
	want("docs")
	te.m.MCPServersChanged("copy")
	want()
	if te.get("copy").ForkMissing != nil {
		t.Errorf("missing %+v", te.get("copy").ForkMissing)
	}
}

// TestForkWarningsHave checks that no warning names a port that the kits of
// the fork publish, or a secret and an MCP server that its scope had before.
func TestForkWarningsHave(t *testing.T) {
	te := newSnapEnv(t, withKitGrants)
	te.m.impl.mcpServerNames = func(scope string) []string { return map[string][]string{"copy": {"docs"}}[scope] }
	ref := writeRuntimeKitLayout(t, nil, portCap(t, spec.Port{Container: 8080}, false))
	grantKit(te, ref)
	te.create(CreateRequest{Agent: "shell", Name: "web", Kits: []kits.RefArgs{{Ref: ref}}})
	for _, scope := range []string{"web", "copy"} {
		if err := te.sec.Set(scope, "github", []byte("token")); err != nil {
			t.Fatal(err)
		}
	}
	f := te.fork(ForkRequest{Sandbox: "web", Name: "copy", MCPServers: []string{"docs"}})
	if len(f.Ports) != 1 || f.Ports[0].GuestPort != 8080 {
		t.Fatalf("ports %+v", f.Ports)
	}
	if anyHas(f.Warnings, "The fork does not") || f.ForkMissing != nil {
		t.Errorf("warnings %q, missing %+v", f.Warnings, f.ForkMissing)
	}
}

// TestFork checks that a fork has the disk and the settings of its source,
// and nothing that belongs only to the source.
func TestFork(t *testing.T) {
	te := newSnapEnv(t)
	other := workspaceDir(t, "data")
	src := te.create(CreateRequest{
		Agent: "claude", Name: "box", AgentArgs: []string{"--verbose"}, Env: map[string]string{"A": "b"},
		Resources: backend.Resources{CPUs: 1, MemoryBytes: 256 << 20, DiskBytes: 256 << 20},
		Mounts:    []backend.Mount{{Source: other, Destination: "/data", ReadOnly: true}},
		Labels:    map[string]string{"team": "x", envLabelPrefix + "key": "web", taskLabelPrefix: "x"}, NoMCP: true, Display: display.Size{Width: 1280, Height: 800},
	})
	te.writeDisk(src.ID, "home/agent/notes", "mine")
	if _, err := te.pol.AddRule(policy.Rule{Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{"bad.example.com:443"}, Sandbox: "box", Source: policy.SourceUser}); err != nil {
		t.Fatal(err)
	}
	if err := te.sec.Set("box", "github", []byte("token")); err != nil {
		t.Fatal(err)
	}
	if _, err := te.m.PublishPort(bg, "box", portfwd.Mapping{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 18080, GuestPort: 80}); err != nil {
		t.Fatal(err)
	}
	src = te.get("box")

	f := te.fork(ForkRequest{Sandbox: "box", MCPServers: []string{"docs", "tickets"}})
	if f.Name != "box-fork" || f.ID == src.ID || f.State != StateStopped {
		t.Fatalf("fork = %+v", f)
	}
	if f.ForkedFrom == nil || *f.ForkedFrom != (ForkSource{ID: src.ID, Name: "box"}) {
		t.Errorf("forked from %+v", f.ForkedFrom)
	}
	if te.readDisk(f.ID, "home/agent/notes") != "mine" {
		t.Error("the fork does not have the disk of its source")
	}
	if f.Agent != src.Agent || f.Mode != src.Mode || f.Backend != src.Backend || f.Template != src.Template || f.Resources != src.Resources ||
		!slices.Equal(f.Mounts, src.Mounts) || !maps.Equal(f.Env, src.Env) || !slices.Equal(f.AgentArgs, src.AgentArgs) ||
		f.Workdir != src.Workdir || *f.Docker != *src.Docker || f.Display != src.Display || !f.NoMCP {
		t.Errorf("the settings differ:\n%+v\n%+v", f, src)
	}
	if !maps.Equal(f.Labels, map[string]string{"team": "x"}) {
		t.Errorf("labels = %v", f.Labels)
	}
	if len(f.Ports) != 0 || !anyHas(f.Warnings, "127.0.0.1:18080") || !anyHas(f.Warnings, "secrets that only sandbox box has: github") ||
		!anyHas(f.Warnings, "MCP servers that only sandbox box has: docs, tickets. Add a server with: sandpit mcp add NAME --sandbox box-fork") {
		t.Errorf("ports %v, warnings %q", f.Ports, f.Warnings)
	}
	rules := te.pol.Rules("box-fork", false)
	if !slices.ContainsFunc(rules, func(r policy.Rule) bool {
		return r.Sandbox == "box-fork" && slices.Equal(r.Hosts, []string{"bad.example.com:443"})
	}) {
		t.Errorf("rules = %+v", rules)
	}
	if src.Creds != nil && f.Creds != nil && len(src.Creds.Bindings) > 0 && src.Creds.Bindings[0].Placeholder == f.Creds.Bindings[0].Placeholder {
		t.Error("the fork has the credential placeholders of its source")
	}

	// The two sandboxes are independent.
	te.writeDisk(f.ID, "home/agent/notes", "fork")
	if te.readDisk(src.ID, "home/agent/notes") != "mine" {
		t.Error("the fork changed the disk of its source")
	}
	te.mustOp(te.m.Remove(bg, "box", true))
	te.mustOp(te.m.Start(bg, f.Name))
	te.reopen()
	if got := te.get(f.Name); got.ForkedFrom == nil || got.State != StateRunning {
		t.Errorf("the fork after the removal of its source = %+v", got)
	}
	te.noStage()
}

func TestForkNames(t *testing.T) {
	te := newSnapEnv(t)
	te.create(CreateRequest{Agent: "shell", Name: "box"})
	long := strings.Repeat("n", maxNameLen)
	te.create(CreateRequest{Agent: "shell", Name: long})

	// Forks at the same time get different default names.
	const n = 4
	var wg sync.WaitGroup
	ops := make([]*Operation, n)
	for i := range n {
		wg.Go(func() {
			op, err := te.m.Fork(bg, ForkRequest{Sandbox: "box"})
			if err != nil {
				t.Error(err)
				return
			}
			ops[i] = op
		})
	}
	wg.Wait()
	names := map[string]bool{}
	for _, op := range ops {
		if op != nil {
			names[te.mustOp(op, nil).Sandbox.Name] = true
		}
	}
	if len(names) != n || !names["box-fork"] {
		t.Errorf("names = %v", names)
	}
	// The name of a fork of a fork does not grow.
	if f := te.fork(ForkRequest{Sandbox: "box-fork"}); !strings.HasPrefix(f.Name, "box-fork-") || strings.Contains(f.Name, "fork-fork") {
		t.Errorf("a fork of a fork has the name %s", f.Name)
	}
	if f := te.fork(ForkRequest{Sandbox: long}); validateName(f.Name) != nil || !strings.HasSuffix(f.Name, "n-fork") {
		t.Errorf("the fork of a long name has the name %s", f.Name)
	}
	te.mi.mu.Lock()
	if len(te.mi.reserved) != 0 {
		t.Errorf("reserved names = %v", te.mi.reserved)
	}
	te.mi.mu.Unlock()
	for name, code := range map[string]string{"box": CodeConflict, "a b": CodeInvalid, "x": CodeInvalid} {
		_, err := te.m.Fork(bg, ForkRequest{Sandbox: "box", Name: name})
		wantCode(t, err, code)
	}
	_, err := te.m.Fork(bg, ForkRequest{Sandbox: "nobody"})
	wantCode(t, err, CodeNotFound)
}

func TestForkCheckpoint(t *testing.T) {
	te := newSnapEnv(t)
	ws := gitRepo(t, "proj")
	writeText(t, filepath.Join(ws, "code.txt"), "old")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Name: "box"})
	te.snapGuest(sb.ID)
	te.writeDisk(sb.ID, "notes", "old")
	cp := te.checkpoint(CheckpointRequest{Sandbox: "box", Name: "good"})
	te.checkpoint(CheckpointRequest{Sandbox: "box", Name: "files", Parts: []CheckpointPart{CheckpointWorkspace}})
	te.writeDisk(sb.ID, "notes", "new")
	writeText(t, filepath.Join(ws, "code.txt"), "new")
	te.mustOp(te.m.Start(bg, "box"))

	_, err := te.m.Fork(bg, ForkRequest{Sandbox: "box", Checkpoint: "files"})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "no disk") {
		t.Errorf("message = %q", e.Message)
	}
	_, err = te.m.Fork(bg, ForkRequest{Sandbox: "box", Checkpoint: "gone"})
	wantCode(t, err, CodeNotFound)

	// The same folder: the user gets a warning.
	f := te.fork(ForkRequest{Sandbox: "box", Checkpoint: "good", Name: "same"})
	if te.readDisk(f.ID, "notes") != "old" || f.Workspace != ws || f.ForkedFrom.Checkpoint != cp.ID {
		t.Errorf("fork = %+v", f)
	}
	if !anyHas(f.Warnings, "work on the same folder") || !anyHas(f.Warnings, "not the files of the checkpoint") {
		t.Errorf("warnings = %q", f.Warnings)
	}

	// A worktree with the files of the checkpoint.
	f = te.fork(ForkRequest{Sandbox: "box", Checkpoint: "good", Name: "try", Worktree: "try/one"})
	if f.Workspace != filepath.Join(ws+".worktrees", "try", "one") || f.State != StateStopped {
		t.Fatalf("fork = %+v", f)
	}
	if s := readOr(filepath.Join(f.Workspace, "code.txt")); s != "old" {
		t.Errorf("code.txt in the worktree = %q", s)
	}
	if readOr(filepath.Join(ws, "code.txt")) != "new" || anyHas(f.Warnings, "same folder") || anyHas(f.Warnings, "commit") {
		t.Errorf("warnings = %q", f.Warnings)
	}
	if out := runGitT(t, f.Workspace, "status", "--porcelain", "--branch"); !strings.HasPrefix(out, "## try/one\n") || !strings.Contains(out, "?? code.txt") {
		t.Errorf("git status = %q", out)
	}
	// The running source did not stop, and it has no pause: the checkpoint
	// has all that the fork needs.
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpDiskFreeze)); n != 0 || te.get("box").State != StateRunning {
		t.Errorf("%d pauses", n)
	}

	// The state of now of a running sandbox.
	folder := filepath.Join(realTempDir(t), "copy")
	f = te.fork(ForkRequest{Sandbox: "box", Name: "now", Workspace: folder, Start: true})
	if te.readDisk(f.ID, "notes") != "new" || readOr(filepath.Join(folder, "code.txt")) != "new" || f.Workspace != folder || f.State != StateRunning {
		t.Errorf("fork = %+v", f)
	}
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpDiskFreeze)); n != 1 {
		t.Errorf("%d pauses", n)
	}
	// The repository of the source keeps only its own copies.
	eventually(t, "two copies of the workspace", func() bool {
		ctx := context.Background()
		te.mi.mu.Lock()
		e := te.mi.byID[sb.ID]
		te.mi.mu.Unlock()
		if err := lockCheckpoints(ctx, e); err != nil {
			t.Fatal(err)
		}
		defer unlockCheckpoints(e)
		store, err := te.mi.workspaceStore(ctx, sb)
		if err != nil {
			t.Fatal(err)
		}
		names, err := store.Names(ctx)
		return err == nil && len(names) == 2
	})
	te.noStage()
}

func TestForkWorkspaceRequests(t *testing.T) {
	te := newSnapEnv(t)
	repo := gitRepo(t, "proj")
	runGitT(t, repo, "branch", "taken")
	runGitT(t, repo, "branch", "packed")
	runGitT(t, repo, "pack-refs", "--all")
	runGitT(t, repo, "branch", "loose")
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	full := workspaceDir(t, "full")
	writeText(t, filepath.Join(full, "x"), "x")
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Name: "box"})
	te.create(CreateRequest{Agent: "claude", Workspace: filepath.Join(repo, "sub"), Name: "sub"})
	te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "plain"), Name: "plain"})
	te.create(CreateRequest{Agent: "claude", Name: "none"})
	base := realTempDir(t)
	sep := string(filepath.Separator)
	for _, tc := range []struct {
		req  ForkRequest
		code string
		text string
	}{
		{ForkRequest{Sandbox: "box", Workspace: "rel"}, CodeInvalid, "absolute"},
		{ForkRequest{Sandbox: "box", Workspace: base + sep + "a" + sep + ".." + sep + "b"}, CodeInvalid, "absolute"},
		{ForkRequest{Sandbox: "box", Workspace: filepath.VolumeName(base) + sep}, CodeInvalid, "absolute"},
		{ForkRequest{Sandbox: "box", Workspace: filepath.Join(base, "a", "b")}, CodeInvalid, "does not exist"},
		{ForkRequest{Sandbox: "box", Workspace: full}, CodeConflict, "not empty"},
		{ForkRequest{Sandbox: "box", Workspace: filepath.Join(full, "x")}, CodeConflict, "not empty"},
		{ForkRequest{Sandbox: "box", Workspace: filepath.Join(repo, "copy")}, CodeInvalid, "in the workspace"},
		{ForkRequest{Sandbox: "box", Workspace: filepath.Join(te.paths.DataDir, "copy")}, CodeForbidden, "Sandpit folder"},
		{ForkRequest{Sandbox: "box", Workspace: filepath.Join(base, "a"), Worktree: "b"}, CodeInvalid, "cannot have a new folder and a new worktree"},
		{ForkRequest{Sandbox: "box", Worktree: "../b"}, CodeInvalid, "branch"},
		{ForkRequest{Sandbox: "box", Worktree: "main"}, CodeConflict, "exists already"},
		{ForkRequest{Sandbox: "box", Worktree: "packed"}, CodeConflict, "exists already"},
		{ForkRequest{Sandbox: "box", Worktree: "loose"}, CodeConflict, "exists already"},
		{ForkRequest{Sandbox: "sub", Worktree: "b"}, CodeInvalid, "a part of the Git work tree"},
		{ForkRequest{Sandbox: "plain", Worktree: "b"}, CodeInvalid, "not in a Git work tree"},
		{ForkRequest{Sandbox: "none", Workspace: filepath.Join(base, "a")}, CodeInvalid, "mountless"},
		{ForkRequest{Sandbox: "none", Worktree: "b"}, CodeInvalid, "mountless"},
	} {
		_, err := te.m.Fork(bg, tc.req)
		if e := wantCode(t, err, tc.code); !strings.Contains(e.Message, tc.text) {
			t.Errorf("%+v: message %q, want %q in it", tc.req, e.Message, tc.text)
		}
	}
	// A token that cannot use the folder of the worktree.
	op, err := te.m.Fork(bg, ForkRequest{Sandbox: "box", Worktree: "b", WorktreeAllowed: func(workspace.Info) bool { return false }})
	te.failedOp(op, err, CodeForbidden)
	if total, _ := te.m.Counts(); total != 4 {
		t.Errorf("%d sandboxes", total)
	}
	te.noStage()
}

func TestForkFails(t *testing.T) {
	te := newSnapEnv(t)
	ws := workspaceDir(t, "proj")
	writeText(t, filepath.Join(ws, "code.txt"), "one")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Name: "box"})
	te.writeDisk(sb.ID, "notes", "one")
	base := realTempDir(t)
	fork := func(dir, code string) *Error {
		t.Helper()
		op, err := te.m.Fork(bg, ForkRequest{Sandbox: "box", Name: "new", Workspace: dir})
		e := te.failedOp(op, err, code)
		te.noStage()
		te.noLeftovers(sb.ID)
		if total, _ := te.m.Counts(); total != 1 {
			t.Errorf("%d sandboxes after a failure", total)
		}
		return e
	}

	te.mi.diskFree = func(string) (int64, error) { return 5, nil }
	fork(filepath.Join(base, "a"), CodeUnavailable)
	te.snapSpace()

	// The disk cannot get to its place: the sandbox and the folder that the
	// fork made go away, and a folder of the user stays.
	te.snap.set(func() { te.snap.placeErrs = 1 })
	if e := fork(filepath.Join(base, "a"), CodeInternal); strings.Contains(e.Message, "\x1b") {
		t.Errorf("message = %q", e.Message)
	}
	if _, err := os.Lstat(filepath.Join(base, "a")); !os.IsNotExist(err) {
		t.Errorf("the folder of the fork is still there: %v", err)
	}
	mine := workspaceDir(t, "mine")
	te.snap.set(func() { te.snap.placeErrs = 1 })
	fork(mine, CodeInternal)
	if _, err := os.Lstat(mine); err != nil {
		t.Errorf("the folder of the user is gone: %v", err)
	}

	// A remove of the source stops the copy.
	started := make(chan struct{})
	te.snap.set(func() {
		te.snap.copyHook = func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}
	})
	op, err := te.m.Fork(bg, ForkRequest{Sandbox: "box", Name: "new"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	te.mustOp(te.m.Remove(bg, "box", true))
	if e := te.failedOp(op, nil, CodeConflict); !strings.Contains(e.Message, "being removed") {
		t.Errorf("message = %q", e.Message)
	}
	te.noStage()
}

// TestForkCheckpointRemove removes the source during the copy of a
// checkpoint. The fork does not hold the operation lock of the source.
func TestForkCheckpointRemove(t *testing.T) {
	te := newSnapEnv(t)
	te.create(CreateRequest{Agent: "claude", Name: "box"})
	te.checkpoint(CheckpointRequest{Sandbox: "box", Name: "good"})
	started := make(chan struct{})
	te.snap.set(func() {
		te.snap.copyHook = func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}
	})
	op, err := te.m.Fork(bg, ForkRequest{Sandbox: "box", Checkpoint: "good"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	te.mustOp(te.m.Remove(bg, "box", false))
	if e := te.failedOp(op, nil, CodeConflict); !strings.Contains(e.Message, "being removed") {
		t.Errorf("message = %q", e.Message)
	}
	te.noStage()
}

func TestForkCrash(t *testing.T) {
	for _, step := range []string{"fork-staged", "fork-created", "fork-workspace", "fork-placed"} {
		t.Run(step, func(t *testing.T) {
			te := newSnapEnv(t)
			ws := workspaceDir(t, "proj")
			writeText(t, filepath.Join(ws, "code.txt"), "one")
			sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Name: "box"})
			te.writeDisk(sb.ID, "notes", "one")
			cp := te.checkpoint(CheckpointRequest{Sandbox: "box"})
			dir := realTempDir(t)
			te.crashAt(step, nil, func() { te.fork(ForkRequest{Sandbox: "box", Name: "new", Workspace: filepath.Join(dir, "a")}) })
			te.noStage()
			te.noLeftovers(sb.ID)
			if te.readDisk(sb.ID, "notes") != "one" || te.get("box").State != StateStopped || len(te.checkpoints("box")) != 1 || te.checkpoints("box")[0].ID != cp.ID {
				t.Error("the source changed")
			}
			// Never a sandbox with an empty disk: the daemon removes the new
			// sandbox, as after an import that did not finish.
			eventually(t, "no new sandbox", func() bool {
				_, err := te.m.Get(bg, "new")
				return err != nil && asError(err, CodeInternal).Code == CodeNotFound
			})
			f := te.fork(ForkRequest{Sandbox: "box", Name: "new", Workspace: filepath.Join(dir, "b")})
			if te.readDisk(f.ID, "notes") != "one" {
				t.Error("the second fork does not have the disk")
			}
		})
	}
}

func TestForkReview(t *testing.T) {
	te := newSnapEnv(t)
	sb, ws, u := reviewBox(te, "proj", guestproto.FeaturePortForward, guestproto.FeatureDiskFreeze, guestproto.FeatureReview)
	u.file("a.txt", "hello\nworld\n")
	u.file("c.txt", "new\n")
	if _, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"c.txt"}, Discard: true}); err != nil {
		t.Fatal(err)
	}
	// Two sandboxes in review mode can work on the same folder: the changes
	// stay in each one.
	f := te.fork(ForkRequest{Sandbox: sb.Name})
	if f.Workspace != ws || anyHas(f.Warnings, "same folder") {
		t.Errorf("fork = %+v", f)
	}
	if st := te.reviewRecords(f.ID); st == nil || len(st.Discarded) != 1 {
		t.Errorf("records = %+v", st)
	}
	te.reopen()
	if st := te.reviewRecords(f.ID); st == nil || len(st.Discarded) != 1 {
		t.Errorf("records after a restart = %+v", st)
	}
}

func TestForkClone(t *testing.T) {
	allowTempClones(t)
	te := newSnapEnv(t)
	repo := gitRepo(t, "proj")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "box"})
	f := te.fork(ForkRequest{Sandbox: "box", Name: "early"})
	if f.Clone == nil || f.Clone.Ready {
		t.Errorf("the fork of a sandbox with no clone = %+v", f.Clone)
	}
	te.mi.mu.Lock()
	te.mi.byID[sb.ID].sb.Clone.Ready = true
	te.mi.mu.Unlock()
	f = te.fork(ForkRequest{Sandbox: "box", Name: "later"})
	want := &CloneState{Source: repo, Remote: "sandpit-later", Path: guestPath(repo), Ready: true, Unchecked: true}
	if !reflect.DeepEqual(f.Clone, want) {
		t.Errorf("clone = %+v, want %+v", f.Clone, want)
	}
	if got := remoteURL(t, repo, "sandpit-later"); got != "sandpit::later" {
		t.Errorf("remote = %q", got)
	}
	_, err := te.m.Fork(bg, ForkRequest{Sandbox: "box", Worktree: "x"})
	wantCode(t, err, CodeInvalid)
}

// TestForkMoved checks that a fork of a moved sandbox keeps the template of
// the move, and that the last sandbox with the template removes it.
func TestForkMoved(t *testing.T) {
	src, _ := newMoveSource(t)
	src.create(CreateRequest{Agent: "claude", Name: "mover"})
	dst := newSnapEnv(t)
	dst.snapSpace()
	_, _, op := moveSandbox(t, src, dst, "mover", ImportOptions{})
	sb := dst.get(op.Sandbox.Name)
	f := dst.fork(ForkRequest{Sandbox: sb.Name})
	if f.Template != sb.Template {
		t.Errorf("template %+v, want %+v", f.Template, sb.Template)
	}
	has := func() bool {
		_, err := dst.mi.tpl.Get(sb.Template.Digest)
		return err == nil
	}
	dst.mustOp(dst.m.Remove(bg, sb.Name, false))
	if !has() {
		t.Fatal("the remove of the source removed the template of its fork")
	}
	dst.mustOp(dst.m.Start(bg, f.Name))
	dst.mustOp(dst.m.Remove(bg, f.Name, true))
	if has() {
		t.Error("the template of the move stays after its last sandbox")
	}
}

func TestForkKits(t *testing.T) {
	te := newSnapEnv(t, withKitGrants)
	ref := volumeKit(te, kitCap(t, probeKitType, true), volumeCap(t, spec.Volume{Path: "/data"}))
	sb := startVolumeBox(te, "kbox", ref)
	te.stopped("kbox")
	te.writeDisk(sb.ID, "notes", "one")
	// The permissions of the source need no new approval.
	f := te.fork(ForkRequest{Sandbox: "kbox"})
	if f.Kit == nil || !slices.Equal(f.Kit.Refs, []string{ref}) || f.Kit.Phase != kits.PhaseRuntime || f.Template != sb.Template {
		t.Fatalf("fork = %+v, kit %+v", f, f.Kit)
	}
	if !anyHas(f.Warnings, "no copy of the kit volumes: /data") {
		t.Errorf("warnings = %q", f.Warnings)
	}
	st, err := te.m.KitState(f.Name)
	if err != nil || st.SandboxID != f.ID {
		t.Errorf("kit state = %+v, %v", st, err)
	}
	g := te.setKitGuest(f.ID, nil)
	te.mustOp(te.m.Start(bg, f.Name))
	if n := len(g.ops(guestproto.OpKitInstall)); n != 0 {
		t.Errorf("the start of the fork ran the install phase %d times", n)
	}
	te.mustOp(te.m.Stop(bg, f.Name, time.Second))
}
