package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// editState changes the state file of a sandbox while no manager runs.
func (te *testEnv) editState(id string, f func(sb *Sandbox, ag *agentState)) {
	te.t.Helper()
	dir := te.paths.SandboxDataDir(id)
	sb, ag, err := readState(dir, id)
	if err != nil {
		te.t.Fatal(err)
	}
	f(sb, &ag)
	data, err := encodeState(sb, ag)
	if err != nil {
		te.t.Fatal(err)
	}
	if err := writeFileAtomic(filepath.Join(dir, stateFileName), data); err != nil {
		te.t.Fatal(err)
	}
}

// halfCreate makes a sandbox, and gives it the state of a create that
// stopped before the template was there. It opens a new manager.
func (te *testEnv) halfCreate(req CreateRequest) *Sandbox {
	te.t.Helper()
	req.Start = false
	sb := te.create(req)
	if err := te.m.Close(); err != nil {
		te.t.Fatal(err)
	}
	te.editState(sb.ID, func(sb *Sandbox, ag *agentState) {
		sb.State, sb.Repair, sb.Template.Digest, sb.Creds, *ag = StateCreating, RepairCreate, "", nil, agentState{}
	})
	te.open(te.options())
	return te.get(sb.ID)
}

// wantRefused checks that an operation fails with the code conflict and
// with a hint that has the text hint.
func (te *testEnv) wantRefused(what, hint string, op *Operation, err error) {
	te.t.Helper()
	if err == nil {
		o := te.wait(op)
		if o.State != OpFailed {
			te.t.Errorf("%s: the operation succeeded", what)
			return
		}
		err = o.Err
	}
	var xerr *Error
	if !errors.As(err, &xerr) || xerr.Code != CodeConflict || !strings.Contains(xerr.Hint, hint) {
		te.t.Errorf("%s: error %+v, want a conflict with the hint %q", what, err, hint)
	}
}

// A sandbox whose create did not end does not start, and the next create
// makes it complete.
func TestCreateRepair(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  CreateRequest
		mode Mode
	}{
		{"default name", CreateRequest{Agent: "claude"}, ModeDirect},
		{"name", CreateRequest{Agent: "claude", Name: "web"}, ModeDirect},
		{"mountless", CreateRequest{Agent: "claude", Name: "web"}, ModeMountless},
		{"review", CreateRequest{Agent: "claude"}, ModeReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t)
			req := tc.req
			req.Mode = tc.mode
			if tc.mode != ModeMountless {
				req.Workspace = workspaceDir(t, "app")
			}
			sb := te.halfCreate(req)
			if sb.State != StateError || sb.Repair != RepairCreate || !strings.Contains(sb.Error, "create the sandbox again") {
				t.Fatalf("after the restart: %s %q %q", sb.State, sb.Repair, sb.Error)
			}

			op, err := te.m.Start(bg, sb.ID)
			te.wantRefused("start", "Run the command that made the sandbox again", op, err)
			op, err = te.m.SaveTemplate(bg, SaveRequest{Sandbox: sb.ID, Ref: "saved:1"})
			te.wantRefused("save", "", op, err)
			if _, err := te.m.ExportManifest(bg, sb.ID); err == nil {
				t.Error("export: no error")
			}
			te.mustOp(te.m.Stop(bg, sb.ID, 0))
			if got := te.get(sb.ID); got.State != StateError || got.Error == "" {
				t.Errorf("after a stop: %s %q", got.State, got.Error)
			}
			if n := te.drv.startCount(sb.ID); n != 0 {
				t.Errorf("%d starts of a sandbox with no agent", n)
			}
			// The marker stays over a restart.
			te.reopen()

			// The ports of the user stay, and the settings of the new
			// request count.
			req.Start, req.Env = true, map[string]string{"NEW": "1"}
			got := te.create(req)
			if got.ID != sb.ID || got.Name != sb.Name || got.State != StateRunning || got.Repair != "" || got.Error != "" {
				t.Fatalf("after the create: %+v, want sandbox %s (%s) running", got, sb.Name, sb.ID)
			}
			if got.Template.Digest == "" || got.Env["NEW"] != "1" {
				t.Errorf("template %+v, env %v", got.Template, got.Env)
			}
			if cmd := te.drv.spec(sb.ID).Guest.AgentCommand; len(cmd) == 0 {
				t.Error("the sandbox has no agent command")
			}
			if n := len(te.m.List(bg, ListFilter{})); n != 1 {
				t.Errorf("%d sandboxes, want 1", n)
			}
			// A second create uses the complete sandbox.
			if again := te.create(tc.req.with(req.Mode, req.Workspace)); again.ID != sb.ID {
				t.Errorf("the next create made the sandbox %s", again.ID)
			}
		})
	}
}

func (r CreateRequest) with(mode Mode, workspace string) CreateRequest {
	r.Mode, r.Workspace = mode, workspace
	return r
}

// A create that completes a sandbox can use other kits, or none: the first
// create perhaps stopped before the kits were in the state file.
func TestCreateRepairKits(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := restartKit(te, false)
	ws := workspaceDir(t, "app")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws})
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.editState(sb.ID, func(sb *Sandbox, ag *agentState) {
		sb.State, sb.Repair, sb.Template.Digest, *ag = StateCreating, RepairCreate, "", agentState{}
	})
	o := te.options()
	withKitGrants(te, &o)
	te.open(o)

	got := te.create(CreateRequest{Agent: "shell", Workspace: ws, Kits: []kits.RefArgs{{Ref: ref}}})
	if got.ID != sb.ID || got.Kit == nil || got.State != StateStopped {
		t.Fatalf("sandbox %s %s with the kits %+v, want %s with kits", got.ID, got.State, got.Kit, sb.ID)
	}

	// The other way: the kit state of the first create goes.
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.editState(sb.ID, func(sb *Sandbox, ag *agentState) {
		sb.State, sb.Repair, sb.Template.Digest, *ag = StateCreating, RepairCreate, "", agentState{}
	})
	te.open(o)
	got = te.create(CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	if got.ID != sb.ID || got.Kit != nil || got.State != StateRunning {
		t.Fatalf("sandbox %s %s with the kits %+v, want %s with no kits", got.ID, got.State, got.Kit, sb.ID)
	}
	if _, err := os.Stat(filepath.Join(te.paths.SandboxDataDir(sb.ID), kitStateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old kit state stays: %v", err)
	}
}

// A complete sandbox for the workspace comes before one whose create did
// not end.
func TestCreateRepairPrefersComplete(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "app")
	good := te.create(CreateRequest{Agent: "claude", Workspace: ws, Name: "zz"})
	te.halfCreate(CreateRequest{Agent: "claude", Workspace: ws, Name: "aa"})
	if got := te.create(CreateRequest{Agent: "claude", Workspace: ws}); got.ID != good.ID {
		t.Errorf("the create used %s, want %s", got.Name, good.Name)
	}
}

// When the second create fails too, the sandbox goes, as after each create
// that fails.
func TestCreateRepairFails(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "app")
	sb := te.halfCreate(CreateRequest{Agent: "claude", Workspace: ws})
	op, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Template: "oci-layout:" + te.layout + ":nosuch"})
	if err != nil {
		t.Fatal(err)
	}
	if o := te.wait(op); o.State != OpFailed {
		t.Fatal("the create with a missing template succeeded")
	}
	if _, err := te.m.Get(bg, sb.ID); err == nil {
		t.Error("the sandbox stays")
	}
	if _, err := os.Stat(te.paths.SandboxDataDir(sb.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the data folder stays: %v", err)
	}
	if got := te.create(CreateRequest{Agent: "claude", Workspace: ws}); got.State != StateStopped {
		t.Errorf("the next create: %s", got.State)
	}
}

// A create that stopped at the disk is finished in the background.
func TestCreateFinished(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app")})
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "hook")
	te.setSettings(func(s *config.Settings) { s.Hooks = config.Hooks{Create: []string{touchHook(t, marker)}} })
	te.editState(sb.ID, func(sb *Sandbox, _ *agentState) { sb.State, sb.Repair = StateCreating, RepairCreate })
	n := te.drv.prepares[sb.ID]
	te.open(te.options())
	// A start waits for the end of the create.
	te.mustOp(te.m.Start(bg, sb.ID))
	if got := te.get(sb.ID); got.State != StateRunning || got.Repair != "" || got.Error != "" {
		t.Errorf("sandbox %s %q %q", got.State, got.Repair, got.Error)
	}
	te.drv.mu.Lock()
	if got := te.drv.prepares[sb.ID]; got != n+2 {
		t.Errorf("%d prepares, want one for the create and one for the start", got-n)
	}
	te.drv.mu.Unlock()
	eventually(t, "the create hook", func() bool { return fileExists(marker) })
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// touchHook writes a hook that makes the file marker.
func touchHook(t *testing.T, marker string) string {
	t.Helper()
	p, text := filepath.Join(t.TempDir(), "hook"), "#!/bin/sh\n: > "+marker+"\n"
	if goruntime.GOOS == "windows" {
		p, text = p+".cmd", "@type nul > \""+marker+"\"\r\n"
	}
	if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// A sandbox whose root disk is not complete does not start, and a recreate
// repairs it and starts it when it ran before.
func TestRecreateRepair(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := restartKit(te, false)
	other := restartKit(te, false)
	sb, _, _ := startKitBox(te, "kitty", ref)
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	// The state file still has the old kits: the daemon stopped after the
	// write of the new kit state.
	te.editState(sb.ID, func(sb *Sandbox, _ *agentState) {
		sb.Repair, sb.StartAgain, sb.Kit.Refs = RepairRecreate, true, []string{other}
	})
	te.reopenWithGrants()
	got := te.get(sb.ID)
	if got.State != StateError || got.Repair != RepairRecreate || !strings.Contains(got.Error, "recreate the sandbox again") {
		t.Fatalf("after the restart: %s %q %q", got.State, got.Repair, got.Error)
	}
	op, err := te.m.Start(bg, sb.ID)
	te.wantRefused("start", "sandpit recreate kitty", op, err)
	op, err = te.m.Create(bg, CreateRequest{Agent: "shell", Name: "kitty"})
	te.wantRefused("create", "sandpit recreate kitty", op, err)

	te.mustOp(te.m.Recreate(bg, sb.ID, RecreateRequest{}))
	got = te.get(sb.ID)
	if got.State != StateRunning || got.Repair != "" || got.StartAgain || !slices.Equal(got.Kit.Refs, []string{ref}) {
		t.Errorf("after the recreate: %s %q again %v, kits %v", got.State, got.Repair, got.StartAgain, got.Kit.Refs)
	}
}

// When the marker cannot go to the disk, the recreate does not touch the
// root disk.
func TestRecreateMarkerFails(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	sb, _, _ := startKitBox(te, "kitty", restartKit(te, false))
	upper := filepath.Join(te.paths.SandboxDataDir(sb.ID), "upper")
	if err := os.MkdirAll(upper, 0o700); err != nil {
		t.Fatal(err)
	}
	// The state file becomes a folder with a file when the sandbox stops,
	// so the rename of the next write fails.
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	file := filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName)
	if err := os.Rename(file, file+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(file, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	op, err := te.m.Recreate(bg, sb.ID, RecreateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if o := te.wait(op); o.State != OpFailed || !strings.Contains(o.Err.Message, "root disk did not change") {
		t.Errorf("operation %s %+v", o.State, o.Err)
	}
	if _, err := os.Stat(upper); err != nil {
		t.Errorf("the root disk changed: %v", err)
	}
	if got := te.get(sb.ID); got.Repair != "" {
		t.Errorf("repair %q", got.Repair)
	}
}

// failingSecrets is a secret store whose Delete fails.
type failingSecrets struct {
	secrets.Store
	err error
}

func (s *failingSecrets) Delete(scope, name string) error {
	if s.err != nil {
		return s.err
	}
	return s.Store.Delete(scope, name)
}

// A remove that fails after the policy rules went leaves a sandbox that
// can only be removed: it must not run with no rules.
func TestRemoveRepair(t *testing.T) {
	fs := &failingSecrets{err: errors.New("keychain locked")}
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		fs.Store = te.sec
		o.Secrets = fs
	})
	sb := te.create(CreateRequest{Agent: "shell", Name: "web"})
	if err := fs.Set("web", "openai", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := te.pol.AddRule(policy.Rule{Sandbox: "web", Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{"evil.example"}}); err != nil {
		t.Fatal(err)
	}
	op, err := te.m.Remove(bg, sb.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if o := te.wait(op); o.State != OpFailed {
		t.Fatal("the remove succeeded")
	}
	if got := te.get(sb.ID); got.State != StateError || got.Repair != RepairRemove {
		t.Fatalf("after the remove: %s %q", got.State, got.Repair)
	}
	op, err = te.m.Start(bg, sb.ID)
	te.wantRefused("start", "sandpit rm -f web", op, err)
	fs.err = nil
	te.mustOp(te.m.Remove(bg, sb.ID, false))
}

// An import that did not end cannot be finished: the bundle is gone. The
// sandbox and its template go, so that the next import works.
func TestImportNotEnded(t *testing.T) {
	src, _ := newMoveSource(t)
	dst := newMoveTarget(t)
	src.create(CreateRequest{Agent: "shell", Name: "web"})
	_, _, op := moveSandbox(t, src, dst, "web", ImportOptions{})
	if op.State != OpSucceeded {
		t.Fatalf("import: %+v", op.Err)
	}
	sb := dst.get("web")
	moved := func() (n int) {
		for _, tp := range dst.tpl.List() {
			if strings.Contains(tp.Ref, "moved-web") {
				n++
			}
		}
		return n
	}
	if moved() != 1 {
		t.Fatalf("%d templates of the move", moved())
	}
	for _, digest := range []string{sb.Template.Digest, ""} {
		if err := dst.m.Close(); err != nil {
			t.Fatal(err)
		}
		dst.editState(sb.ID, func(sb *Sandbox, ag *agentState) {
			sb.State, sb.Repair, sb.Template.Digest = StateCreating, RepairRemove, digest
		})
		dst.open(dst.options())
		eventually(t, "the sandbox of the import goes", func() bool {
			_, err := dst.m.Get(bg, sb.ID)
			_, serr := os.Stat(dst.paths.SandboxDataDir(sb.ID))
			return err != nil && errors.Is(serr, os.ErrNotExist)
		})
		eventually(t, "the template of the import goes", func() bool { return moved() == 0 })
		_, _, op = moveSandbox(t, src, dst, "web", ImportOptions{})
		if op.State != OpSucceeded {
			t.Fatalf("the next import: %+v", op.Err)
		}
		sb = dst.get("web")
	}
	// A complete moved sandbox keeps its template.
	dst.reopen()
	time.Sleep(50 * time.Millisecond)
	if moved() != 1 {
		t.Errorf("%d templates of a moved sandbox after a restart, want 1", moved())
	}
}

func TestMovedTemplateID(t *testing.T) {
	const id = "0123456789abcdef"
	tpl := func(label string, refs ...string) *templates.Template {
		tp := &templates.Template{Refs: refs}
		if label != "" {
			tp.Config.Labels = map[string]string{LabelMovedSandbox: label}
		}
		return tp
	}
	for _, tc := range []struct {
		t    *templates.Template
		want string
	}{
		{tpl(id, movedRef("web", "", id)), id[:8]},
		{tpl("", movedRef("web", "-base", id)), id[:8]},
		{tpl(id), id[:8]},
		{tpl(id, movedRef("web", "", id), "mine:1"), ""},
		{tpl(id, "mine:1"), ""},
		{tpl("", "docker.io/library/alpine:3.22"), ""},
		{tpl("fedcba9876543210", movedRef("web", "", id)), ""},
		{tpl(""), ""},
	} {
		if got := movedTemplateID(tc.t); got != tc.want {
			t.Errorf("movedTemplateID(%q, %v) = %q, want %q", tc.t.Config.Labels[LabelMovedSandbox], tc.t.Refs, got, tc.want)
		}
	}
}

// The next daemon starts a sandbox that the last one stopped for a save.
func TestStartAgain(t *testing.T) {
	te := newTestEnv(t)
	run := te.create(CreateRequest{Agent: "shell", Name: "run", Start: true})
	bad := te.create(CreateRequest{Agent: "shell", Name: "bad", Workspace: workspaceDir(t, "bad"), Start: true})
	off := te.create(CreateRequest{Agent: "shell", Name: "off", Start: true})
	for _, sb := range []*Sandbox{run, bad, off} {
		te.mustOp(te.m.Stop(bg, sb.ID, 0))
	}
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	mark := func(sb *Sandbox, _ *agentState) { sb.StartAgain = true }
	te.editState(run.ID, mark)
	te.editState(bad.ID, mark)
	if err := os.RemoveAll(bad.Workspace); err != nil {
		t.Fatal(err)
	}
	te.open(te.options())
	eventually(t, "the sandbox starts", func() bool { return te.get(run.ID).State == StateRunning })
	eventually(t, "the start that fails", func() bool { sb := te.get(bad.ID); return sb.State == StateError && sb.Error != "" })
	for _, sb := range []*Sandbox{run, bad} {
		if te.get(sb.ID).StartAgain {
			t.Errorf("sandbox %s keeps the mark", sb.Name)
		}
	}
	if got := te.get(off.ID); got.State != StateStopped {
		t.Errorf("a sandbox that the user stopped is %s", got.State)
	}
	// One try only.
	te.reopen()
	time.Sleep(50 * time.Millisecond)
	if got := te.get(bad.ID); got.State != StateError || te.drv.startCount(bad.ID) != 1 {
		t.Errorf("after the next restart: %s, %d starts", got.State, te.drv.startCount(bad.ID))
	}
}

// A sandbox whose state file the daemon cannot read is in the list, keeps
// its file, and goes with a forced remove.
func TestUnreadableState(t *testing.T) {
	newer := `{"version": 2, "sandbox": {"id": 7, "name": "newer", "agent": "claude", "mode": "direct", "workspace": "/w", "backend": "gvisor",
		"template": {"ref": "x:1"}, "created_at": "2026-11-28T10:00:00Z"}}`
	for _, tc := range []struct {
		name, data string
		wantName   string // empty: the ID
		reason     string
	}{
		{"garbage", "{\"version\": 1, \"sandb\x1b[31m", "", "bad state file"},
		{"empty", "", "", "bad state file"},
		{"newer", newer, "newer", "a newer version of Sandpit"},
		{"bad name", `{"version": 1, "sandbox": {"name": "../x"}}`, "", "ID"},
		{"taken name", `{"version": 3, "sandbox": {"name": "good"}}`, "", "a newer version"},
	} {
		for _, runs := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				te := newTestEnv(t)
				good := te.create(CreateRequest{Agent: "shell", Name: "good", Workspace: workspaceDir(t, "good")})
				sb := te.create(CreateRequest{Agent: "shell", Name: "sick", Start: runs})
				if err := te.m.Close(); err != nil {
					t.Fatal(err)
				}
				file := filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName)
				if err := os.WriteFile(file, []byte(tc.data), 0o600); err != nil {
					t.Fatal(err)
				}
				te.open(te.options())

				got := te.get(sb.ID)
				want := tc.wantName
				if want == "" {
					want = sb.ID
				}
				if got.State != StateError || got.Repair != RepairStateFile || got.Name != want || !strings.Contains(got.Error, tc.reason) {
					t.Fatalf("sandbox %q %s %q %q", got.Name, got.State, got.Repair, got.Error)
				}
				if strings.Contains(got.Error, "\x1b") {
					t.Errorf("the error has a control character: %q", got.Error)
				}
				if n := len(te.m.List(bg, ListFilter{})); n != 2 {
					t.Errorf("%d sandboxes in the list, want 2", n)
				}
				if got := te.get("good"); got.ID != good.ID {
					t.Errorf("the name good belongs to %s", got.ID)
				}
				op, err := te.m.Start(bg, sb.ID)
				te.wantRefused("start", "sandpit rm -f "+sb.ID, op, err)
				op, err = te.m.Stop(bg, sb.ID, 0)
				te.wantRefused("stop", "sandpit rm -f "+sb.ID, op, err)
				op, err = te.m.Remove(bg, sb.ID, false)
				te.wantRefused("remove", "sandpit rm -f "+sb.ID, op, err)
				if data, err := os.ReadFile(file); err != nil || string(data) != tc.data {
					t.Errorf("the state file changed: %q, %v", data, err)
				}
				if st, _ := te.drv.Status(bg, sb.ID); (st.State == backend.StateRunning) != runs {
					t.Errorf("the helper is %s", st.State)
				}

				te.mustOp(te.m.Remove(bg, sb.ID, true))
				if st, _ := te.drv.Status(bg, sb.ID); st.State == backend.StateRunning || !te.drv.removed(sb.ID) {
					t.Errorf("the helper is %s after the remove", st.State)
				}
				if _, err := os.Stat(te.paths.SandboxDataDir(sb.ID)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the data folder stays: %v", err)
				}
				te.mustOp(te.m.Start(bg, "good"))
			})
		}
	}
}

// The daemon keeps the templates while it does not know which one a sandbox
// uses.
func TestUnreadableKeepsTemplates(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "sick"})
	// The tag of the template moves, so only the sandbox needs it.
	moveShellTag(t, te)
	te.mustOp(te.m.PullTemplate(bg, sb.Template.Ref))
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName)
	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, good[:20], 0o600); err != nil {
		t.Fatal(err)
	}
	te.open(te.options())
	te.mi.pruneTemplates()
	if _, err := te.tpl.Get(sb.Template.Digest); err != nil {
		t.Fatalf("the template is gone: %v", err)
	}
	// A person repairs the file.
	if err := os.WriteFile(file, good, 0o600); err != nil {
		t.Fatal(err)
	}
	te.reopen()
	te.mustOp(te.m.Start(bg, "sick"))
}

// Two state files with one name: the second sandbox gets its ID as name,
// and its remove does not touch the rules of the first.
func TestUnreadableSameName(t *testing.T) {
	te := newTestEnv(t)
	a := te.create(CreateRequest{Agent: "shell", Name: "aa"})
	b := te.create(CreateRequest{Agent: "shell", Name: "bb", Start: true})
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.editState(b.ID, func(sb *Sandbox, _ *agentState) { sb.Name, sb.Creds = "aa", nil })
	te.open(te.options())
	named, other := te.get("aa").ID, a.ID
	if named == a.ID {
		other = b.ID
	}
	got := te.get(other)
	if got.State != StateError || got.Name != other || !strings.Contains(got.Error, "has the same name") {
		t.Fatalf("the second sandbox: %q %s %q", got.Name, got.State, got.Error)
	}
	if _, err := te.pol.AddRule(policy.Rule{Sandbox: "aa", Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{"evil.example"}}); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Remove(bg, other, true))
	if !slices.ContainsFunc(te.pol.Rules("aa", false), func(r policy.Rule) bool { return slices.Contains(r.Hosts, "evil.example") }) {
		t.Error("the remove deleted the rules of the other sandbox")
	}
	if st, _ := te.drv.Status(bg, other); st.State == backend.StateRunning {
		t.Error("the helper runs after the remove")
	}
}

// A folder with no state file whose helper runs is in the list too.
func TestRunningOrphan(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "lost", Start: true})
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName)); err != nil {
		t.Fatal(err)
	}
	te.open(te.options())
	eventually(t, "the sandbox is in the list", func() bool {
		got, err := te.m.Get(bg, sb.ID)
		return err == nil && got.State == StateError && got.Repair == RepairStateFile
	})
	te.mustOp(te.m.Remove(bg, sb.ID, true))
	if st, _ := te.drv.Status(bg, sb.ID); st.State == backend.StateRunning {
		t.Error("the helper runs after the remove")
	}
}

// hungDriver connects to guests that answer nothing.
type hungDriver struct{ *fakeDriver }

func (d hungDriver) DialGuest(context.Context, string) (net.Conn, error) {
	c, _ := net.Pipe()
	return c, nil
}

// The daemon starts at once when it finds running sandboxes whose guest
// does not answer, or whose kits it cannot restore.
func TestLoadDoesNotWait(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	const n = 8
	for i := range n {
		te.create(CreateRequest{Name: fmt.Sprintf("box%d", i), Agent: "shell", Start: true})
	}
	ref := writeProbeKitLayout(t, false)
	grantKit(te, ref)
	kit := te.create(CreateRequest{Agent: "shell", Name: "kitty", Kits: []kits.RefArgs{{Ref: ref}}, Start: true})
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	probe.failOn(t, "recovered", errors.New("probe recovered failed"))
	te.drv.mu.Lock()
	te.drv.stopDelay = 2 * time.Second
	te.drv.mu.Unlock()
	o := te.options()
	withKitGrants(te, &o)
	o.Drivers = map[string]backend.Driver{"gvisor": hungDriver{te.drv}}
	start := time.Now()
	te.open(o)
	if d := time.Since(start); d > guestLimitedWait {
		t.Errorf("the manager opened after %s with %d guests that do not answer", d.Round(time.Millisecond), n)
	}
	// The sandbox with no kits does not say running before its stop. Get
	// asks the guest for the agent session, so this uses List.
	for _, sb := range te.m.List(bg, ListFilter{}) {
		want := StateRunning
		if sb.ID == kit.ID {
			want = StateStopping
		}
		if sb.State != want {
			t.Errorf("sandbox %s is %s, want %s", sb.Name, sb.State, want)
		}
	}
	eventually(t, "the sandbox with no kits stops", func() bool { return te.get(kit.ID).State == StateError })
	if st, _ := te.drv.Status(bg, kit.ID); st.State == backend.StateRunning || !strings.Contains(te.get(kit.ID).Error, "probe recovered failed") {
		t.Errorf("helper %s, error %q", st.State, te.get(kit.ID).Error)
	}
}
