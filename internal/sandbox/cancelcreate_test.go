package sandbox

import (
	"os"
	"strings"
	"testing"
	"time"
)

// cancelAt cancels the create op when ready is true, and returns its end.
func (te *testEnv) cancelAt(op *Operation, what string, ready func(o *Operation) bool) *Operation {
	te.t.Helper()
	eventually(te.t, what, func() bool {
		o, _ := te.m.Operation(op.ID)
		return o != nil && ready(o)
	})
	start := time.Now()
	if _, err := te.m.CancelOperation(op.ID); err != nil {
		te.t.Fatal(err)
	}
	end := te.wait(op)
	if end.State != OpFailed || end.Err == nil || end.Err.Code != CodeConflict || end.Err.Message != "the operation was cancelled" {
		te.t.Fatalf("end %+v, error %+v", end, end.Err)
	}
	if d := time.Since(start); d > 10*time.Second {
		te.t.Errorf("the cancel took %s", d)
	}
	return end
}

// wantNoSandbox checks that nothing of the sandbox name with the ID id is
// left, and that a new sandbox can have the name.
func (te *testEnv) wantNoSandbox(id, name string) {
	te.t.Helper()
	if _, err := te.m.Get(bg, name); err == nil {
		te.t.Fatal("the sandbox stays")
	}
	for _, d := range []string{te.mi.paths.SandboxDataDir(id), te.mi.paths.SandboxRuntimeDir(id)} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			te.t.Errorf("the folder %s stays: %v", d, err)
		}
	}
	if !te.gw.forgot(id) {
		te.t.Error("the gateway did not forget the sandbox")
	}
	if sb := te.create(CreateRequest{Agent: "shell", Name: name}); sb.ID == id {
		te.t.Errorf("a new sandbox has the ID of the cancelled one")
	}
}

// A cancel of a create during the template pull stops the pull and removes
// the new sandbox.
func TestCancelCreatePull(t *testing.T) {
	te := newTestEnv(t)
	op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "box", Template: stallServer(t) + "/stall/img:1", Start: true})
	if err != nil {
		t.Fatal(err)
	}
	te.cancelAt(op, "the pull", func(o *Operation) bool { return strings.Contains(o.Progress, "pull") })
	te.wantNoSandbox(op.Target, "box")
}

// A cancel of a create during the first start removes the new sandbox.
func TestCancelCreateStart(t *testing.T) {
	te := newTestEnv(t)
	te.drv.mu.Lock()
	te.drv.startDelay = time.Minute
	te.drv.mu.Unlock()
	op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "box", Start: true})
	if err != nil {
		t.Fatal(err)
	}
	end := te.cancelAt(op, "the start", func(o *Operation) bool { return o.Progress == "starting the sandbox" })
	if end.Sandbox != nil {
		t.Errorf("the operation shows the sandbox %+v", end.Sandbox)
	}
	te.wantNoSandbox(op.Target, "box")
}

// A cancel of a create that found a sandbox stops only its start.
func TestCancelCreateKeepsOldSandbox(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "app")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws})
	te.drv.mu.Lock()
	te.drv.startDelay = time.Minute
	te.drv.mu.Unlock()
	op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: ws, Start: true})
	if err != nil {
		t.Fatal(err)
	}
	if op.Target != sb.ID {
		t.Fatalf("the create made the new sandbox %s", op.Target)
	}
	te.cancelAt(op, "the start", func(o *Operation) bool { return o.Progress == "starting the sandbox" })
	if got := te.get(sb.ID); got.State != StateStopped || got.Error != "" {
		t.Errorf("state %s, error %q; want stopped", got.State, got.Error)
	}
	te.drv.mu.Lock()
	te.drv.startDelay = 0
	te.drv.mu.Unlock()
	te.mustOp(te.m.Start(bg, sb.ID))
}

// When the remove after a cancel fails, the sandbox stays, and the
// operation shows it with the reason.
func TestCancelCreateRemoveFails(t *testing.T) {
	te := newTestEnv(t)
	te.drv.mu.Lock()
	te.drv.startDelay = time.Minute
	te.drv.mu.Unlock()
	op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "box", Start: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(te.mi.paths.PolicyFile(), []byte("default: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	end := te.cancelAt(op, "the start", func(o *Operation) bool { return o.Progress == "starting the sandbox" })
	if end.Sandbox == nil || end.Sandbox.Name != "box" || end.Sandbox.State != StateError || end.Sandbox.Error == "" {
		t.Errorf("the operation shows the sandbox %+v", end.Sandbox)
	}
}
