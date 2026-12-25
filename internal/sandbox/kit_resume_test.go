package sandbox

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// kitGate is a guest whose kit steps wait for the test.
type kitGate struct {
	mu   sync.Mutex
	ops  []string
	gate map[string]*heldStep
}

// heldStep is a step that waits. Each call that waits gets the answer
// after done closes, as in the guest agent.
type heldStep struct {
	done   chan struct{}
	answer guestproto.Response
}

// hold makes the step op wait, and returns a function that ends it.
func (g *kitGate) hold(op string) func(guestproto.Response) {
	h := &heldStep{done: make(chan struct{})}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gate == nil {
		g.gate = map[string]*heldStep{}
	}
	g.gate[op] = h
	return func(r guestproto.Response) {
		g.mu.Lock()
		delete(g.gate, op)
		g.mu.Unlock()
		h.answer = r
		close(h.done)
	}
}

func (g *kitGate) serve(op string) guestproto.Response {
	g.mu.Lock()
	g.ops = append(g.ops, op)
	h := g.gate[op]
	g.mu.Unlock()
	if h != nil {
		<-h.done
		return h.answer
	}
	return guestproto.Response{OK: true}
}

// calls returns the steps since the last call.
func (g *kitGate) calls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	ops := g.ops
	g.ops = nil
	return ops
}

// hookKit writes and grants a kit with an install hook and a startup hook.
func hookKit(te *testEnv) string {
	te.t.Helper()
	ref := writeRuntimeKitLayout(te.t, nil, lifecycleCap(te.t, spec.Lifecycle{
		Install: []spec.InstallHook{{Command: spec.CommandLine{"/bin/true"}}},
		Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/true"}}},
	}))
	grantKit(te, ref)
	return ref
}

// gatedBox makes a sandbox with a hookKit and a guest that waits in the
// step op, and starts it. It returns when the guest is in the step.
func gatedBox(te *testEnv, op string) (*Sandbox, *kitGate, func(guestproto.Response), *Operation) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: "kitty", Kits: []kits.RefArgs{{Ref: hookKit(te)}}})
	g := &kitGate{}
	te.setKitGuest(sb.ID, g.serve)
	release := g.hold(op)
	start, err := te.m.Start(bg, sb.ID)
	if err != nil {
		te.t.Fatal(err)
	}
	te.waitStep(g, op)
	return sb, g, release, start
}

func (te *testEnv) waitStep(g *kitGate, op string) {
	te.t.Helper()
	eventually(te.t, "the guest step "+op, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.ops) > 0 && g.ops[len(g.ops)-1] == op
	})
}

// The sandbox has the state starting until its kits started, and the user
// can run a command in it.
func TestKitPhaseState(t *testing.T) {
	for _, op := range []string{guestproto.OpKitInstall, guestproto.OpKitStart} {
		t.Run(op, func(t *testing.T) {
			te := newTestEnv(t, withKitGrants)
			sb, _, release, start := gatedBox(te, op)
			if got := te.get(sb.ID).State; got != StateStarting {
				t.Errorf("the sandbox is %s during %s", got, op)
			}
			if _, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"ps"}, Detach: true}); err != nil {
				t.Errorf("exec during %s: %v", op, err)
			}
			release(guestproto.Response{OK: true})
			te.mustOp(start, nil)
			if got := te.get(sb.ID).State; got != StateRunning {
				t.Errorf("the sandbox is %s after the start", got)
			}
		})
	}
}

// A hook of a kit can use a stdio MCP server of the sandbox: the helper
// sandbox of the server starts while the kits start, and stays.
func TestKitPhaseMCPServer(t *testing.T) {
	for _, op := range []string{guestproto.OpKitInstall, guestproto.OpKitStart} {
		t.Run(op, func(t *testing.T) {
			te := newTestEnv(t, withKitGrants)
			sb, _, release, start := gatedBox(te, op)
			h := ensureHelper(te, sb.Name, stdioServer("fs"))
			if h.State != StateRunning {
				t.Errorf("the helper is %s during %s", h.State, op)
			}
			te.mi.checkHelpers()
			release(guestproto.Response{OK: true})
			te.mustOp(start, nil)
			te.mi.checkHelpers()
			if got := ensureHelper(te, sb.Name, stdioServer("fs")); got.ID != h.ID || te.drv.startCount(h.ID) != 1 {
				t.Errorf("after the start: helper %s (first %s), %d starts", got.ID, h.ID, te.drv.startCount(h.ID))
			}
		})
	}
}

// The user can see the changes of a sandbox in review mode, and the state
// of its display, while its kits start.
func TestKitPhaseReviewAndDisplay(t *testing.T) {
	ds := newDispState()
	te := newTestEnv(t, withKitGrants, withDisplayDriver(ds))
	ws := workspaceDir(t, "proj")
	writeText(t, filepath.Join(ws, "a.txt"), "hello\n")
	sb := te.create(CreateRequest{Agent: "shell", Name: "kitty", Workspace: ws, Mode: ModeReview,
		Display: display.Size{Width: 800, Height: 600}, Kits: []kits.RefArgs{{Ref: hookKit(te)}}})
	g := &kitGate{}
	guest := te.setKitGuest(sb.ID, g.serve)
	guest.mu.Lock()
	guest.features = append(guest.features, guestproto.FeatureReview)
	guest.mu.Unlock()
	release := g.hold(guestproto.OpKitStart)
	start, err := te.m.Start(bg, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	te.waitStep(g, guestproto.OpKitStart)
	guest.upper.file("a.txt", "changed by a hook\n")
	if d, err := te.m.Diff(bg, sb.ID, DiffOptions{}); err != nil || !slices.Equal(changePaths(d), []string{"a.txt"}) {
		t.Errorf("the changes while the kits start: %+v, %v", d, err)
	}
	if st, err := te.m.DisplayStatus(bg, sb.ID); err != nil || st.State != guestproto.DisplayReady {
		t.Errorf("the display while the kits start: %+v, %v", st, err)
	}
	release(guestproto.Response{OK: true})
	te.mustOp(start, nil)
}

// A daemon that dies in a kit phase does not leave a sandbox that says
// running with kits that did not start: the next daemon goes on.
func TestKitPhaseResume(t *testing.T) {
	for _, tc := range []struct {
		name, op string
		// old gives the state file of a daemon of an earlier version,
		// which had the state running here.
		old  bool
		want []string
	}{
		{"install", guestproto.OpKitInstall, false, []string{guestproto.OpKitInstall, guestproto.OpKitStart}},
		{"install of an older daemon", guestproto.OpKitInstall, true, []string{guestproto.OpKitInstall, guestproto.OpKitStart}},
		{"start", guestproto.OpKitStart, false, []string{guestproto.OpKitStart}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t, withKitGrants)
			hook := filepath.Join(t.TempDir(), "started")
			te.setSettings(func(s *config.Settings) { s.Hooks = config.Hooks{Start: []string{touchHook(t, hook)}} })
			sb, g, release, _ := gatedBox(te, tc.op)
			if err := te.m.Close(); err != nil {
				t.Fatal(err)
			}
			g.calls()
			if st, _ := te.drv.Status(bg, sb.ID); st.State != backend.StateRunning {
				t.Fatalf("the helper is %s after the daemon stopped", st.State)
			}
			if tc.old {
				te.editState(sb.ID, func(sb *Sandbox, _ *agentState) { sb.State = StateRunning })
			}
			te.reopenWithGrants()
			te.waitStep(g, tc.op)
			if got := te.get(sb.ID).State; got != StateStarting {
				t.Errorf("the sandbox is %s while the next daemon goes on", got)
			}
			release(guestproto.Response{OK: true})
			eventually(t, "the sandbox runs", func() bool { return te.get(sb.ID).State == StateRunning })
			if got := g.calls(); !slices.Equal(got, tc.want) {
				t.Errorf("guest steps %q, want %q", got, tc.want)
			}
			got := te.get(sb.ID)
			if got.Kit.Phase != kits.PhaseRuntime || got.Error != "" {
				t.Errorf("phase %q, error %q", got.Kit.Phase, got.Error)
			}
			eventually(t, "the start hook", func() bool { return fileExists(hook) })
			if n := te.drv.startCount(sb.ID); n != 1 {
				t.Errorf("%d starts of the helper, want 1", n)
			}
			// The next restart finds nothing to do.
			te.reopenWithGrants()
			eventually(t, "the sandbox runs", func() bool { return te.get(sb.ID).State == StateRunning })
			time.Sleep(20 * time.Millisecond)
			if got := g.calls(); len(got) != 0 {
				t.Errorf("guest steps %q after a restart of a complete sandbox", got)
			}
		})
	}
}

// A kit step that fails after the restart stops the sandbox, as in the
// first daemon.
func TestKitPhaseResumeFails(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	sb, g, release, _ := gatedBox(te, guestproto.OpKitInstall)
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	g.calls()
	te.reopenWithGrants()
	te.waitStep(g, guestproto.OpKitInstall)
	release(guestproto.Response{Error: "x", Kit: []guestproto.KitHookResult{{Exit: 3}}})
	eventually(t, "the state error", func() bool { return te.get(sb.ID).State == StateError })
	if got := te.get(sb.ID).Error; !strings.Contains(got, "exit code 3") {
		t.Errorf("error %q", got)
	}
	if st, _ := te.drv.Status(bg, sb.ID); st.State == backend.StateRunning {
		t.Error("the sandbox runs with no kits")
	}
	te.mustOp(te.m.Start(bg, sb.ID))
}

// A stop and a forced remove do not wait for a kit step that hangs, also
// after a restart of the daemon.
func TestKitPhaseStop(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, op := range []string{guestproto.OpKitInstall, guestproto.OpKitStart} {
			te := newTestEnv(t, withKitGrants)
			sb, g, release, start := gatedBox(te, op)
			if restart {
				if err := te.m.Close(); err != nil {
					t.Fatal(err)
				}
				g.calls()
				te.reopenWithGrants()
				te.waitStep(g, op)
			}
			te.mustOp(te.m.Stop(bg, sb.ID, 0))
			if got := te.get(sb.ID); got.State != StateStopped || got.Error != "" {
				t.Errorf("after the stop: %s %q", got.State, got.Error)
			}
			if !restart {
				if o := te.wait(start); o.State != OpFailed || o.Err.Code != CodeConflict || !strings.Contains(o.Err.Message, "being stopped") {
					t.Errorf("the start: %s %+v", o.State, o.Err)
				}
			}
			release(guestproto.Response{OK: true})
			te.mustOp(te.m.Start(bg, sb.ID))

			// A stop of a complete sandbox, then a start, works as before.
			te.mustOp(te.m.Stop(bg, sb.ID, 0))
			release = g.hold(op)
			if op == guestproto.OpKitInstall {
				// The install ran: only the start step comes.
				release(guestproto.Response{OK: true})
				te.mustOp(te.m.Remove(bg, sb.ID, false))
				continue
			}
			g.calls()
			if _, err := te.m.Start(bg, sb.ID); err != nil {
				t.Fatal(err)
			}
			te.waitStep(g, op)
			te.mustOp(te.m.Remove(bg, sb.ID, true))
			release(guestproto.Response{OK: true})
		}
	}
}
