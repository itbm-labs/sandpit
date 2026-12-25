package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/resolve"
	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// probeKitType is the capability type of the kit handler of the tests
// (probeHandler). It is not a type of the Kit Specification, so a request
// of it is an entry of the "services" part of the permission surface: a
// widening that needs a grant or an approval.
const probeKitType = "test.sandpit.invalid/probe@1"

// probe is the kit handler of the tests. It claims probeKitType.
var probe = &probeHandler{}

func init() { registerKitHandler(probe) }

// probeHandler records its calls for each sandbox ID, and fails a method
// when the test sets an error for it.
type probeHandler struct {
	mu    sync.Mutex
	calls map[string][]string
	fail  map[string]error
	// opts are the kit options of the last Prepare or Recreate call.
	opts KitOptions
}

func (p *probeHandler) Types() []string { return []string{probeKitType} }

func (p *probeHandler) record(id, call string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls == nil {
		p.calls = map[string][]string{}
	}
	p.calls[id] = append(p.calls[id], call)
	method, _, _ := strings.Cut(call, " ")
	return p.fail[method]
}

func (p *probeHandler) Prepare(_ context.Context, kc *kitCreate) error {
	if kc.tr == nil || kc.plan == nil || kc.comp == nil || kc.recreate {
		return errors.New("probe: Prepare without a plan")
	}
	p.mu.Lock()
	p.opts = kc.opts
	p.mu.Unlock()
	return p.record(kc.sb.ID, "prepare")
}

func (p *probeHandler) Started(_ context.Context, e *entry) error {
	if e.kitRun == nil {
		return errors.New("probe: Started without a kit run")
	}
	return p.record(e.sb.ID, "started")
}

func (p *probeHandler) Stopped(e *entry) { _ = p.record(e.sb.ID, "stopped") }

func (p *probeHandler) Removed(e *entry) { _ = p.record(e.sb.ID, "removed") }

func (p *probeHandler) Recreate(_ context.Context, kc *kitCreate, st *kits.KitState) error {
	if st == nil || !kc.recreate {
		return errors.New("probe: Recreate without the old kit state")
	}
	p.mu.Lock()
	p.opts = kc.opts
	p.mu.Unlock()
	return p.record(kc.sb.ID, "recreate")
}

func (p *probeHandler) Recovered(_ context.Context, e *entry) error {
	return p.record(e.sb.ID, "recovered")
}

func (p *probeHandler) Phase(_ context.Context, kr *kitRun, phase string) error {
	return p.record(kr.sb.ID, "phase "+phase)
}

// callsOf returns the calls for the sandbox id and forgets them.
func (p *probeHandler) callsOf(id string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.calls[id]
	delete(p.calls, id)
	return out
}

// failOn makes the method fail until the end of the test.
func (p *probeHandler) failOn(t *testing.T, method string, err error) {
	t.Helper()
	p.mu.Lock()
	if p.fail == nil {
		p.fail = map[string]error{}
	}
	p.fail[method] = err
	p.mu.Unlock()
	t.Cleanup(func() {
		p.mu.Lock()
		delete(p.fail, method)
		p.mu.Unlock()
	})
}

// writeProbeKitLayout writes an OCI layout with a workload kit that asks
// for probeKitType, and returns its reference.
func writeProbeKitLayout(t *testing.T, optional bool) string {
	t.Helper()
	return writeKitLayout(t, testKitDescriptor(t, "Probe kit", kitCap(t, probeKitType, optional)))
}

// setKitGuest makes the guest of the sandbox id serve the kit operations
// with the answer f (nil answers OK).
func (te *testEnv) setKitGuest(id string, f func(op string) guestproto.Response) *fakeGuest {
	g := te.drv.guest(id)
	g.mu.Lock()
	for _, feat := range []string{guestproto.FeatureKit, guestproto.FeatureKitConfine} {
		if !slices.Contains(g.features, feat) {
			g.features = append(g.features, feat)
		}
	}
	g.kit = f
	g.mu.Unlock()
	return g
}

// kitSteps returns the kit.phase events that wait in ch, as
// "phase step state". Call it after the operation ended.
func (te *testEnv) kitSteps(ch <-chan events.Event) []string {
	te.t.Helper()
	var out []string
	for _, ev := range waittest.Drain(ch, 100*time.Millisecond) {
		d, ok := ev.Data.(events.KitPhaseEvent)
		if !ok {
			te.t.Fatalf("kit.phase event with the data %T", ev.Data)
		}
		s := d.Phase + " " + d.Step + " " + d.State
		if d.Error != "" {
			s += ": " + d.Error
		}
		out = append(out, s)
	}
	return out
}

func subscribeKitSteps(te *testEnv) <-chan events.Event {
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeKitPhase}})
	te.t.Cleanup(cancel)
	return ch
}

// installSteps and startSteps are the kit.phase events of a first start
// and of a restart with a guest agent that serves the kit operations.
var (
	runtimeSteps = []string{
		"runtime policy started", "runtime policy done",
		"runtime kit.start started", "runtime kit.start done",
	}
	installSteps = append([]string{
		"install policy started", "install policy done",
		"install kit.install started", "install kit.install done",
	}, runtimeSteps...)
)

// TestKitCreateRestartRecreate runs a kit sandbox through a create, a
// first start, a restart and a recreate, with a fake guest that serves
// the kit operations.
func TestKitCreateRestartRecreate(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ctx := context.Background()
	ref := writeProbeKitLayout(t, false)

	// Without a grant, the request of the probe type is a widening.
	insp, err := te.m.InspectKit(ctx, KitInspectRequest{Kits: []kits.RefArgs{{Ref: ref}}, Remote: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(insp.Widenings) != 1 || !slices.Contains(insp.Surface.Services, probeKitType) {
		t.Fatalf("inspection without a grant: widenings %+v, surface %+v", insp.Widenings, insp.Surface)
	}
	if _, err := te.m.PutKitGrant(ctx, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
		t.Fatal(err)
	}
	// InspectKit reads the stored grant: no widening now.
	if insp, err = te.m.InspectKit(ctx, KitInspectRequest{Kits: []kits.RefArgs{{Ref: ref}}, Remote: true}); err != nil || len(insp.Widenings) != 0 {
		t.Fatalf("inspection with a grant: %+v, %v", insp, err)
	}

	ws := workspaceDir(t, "app")
	opts := &KitOptions{OpenURLBudget: 5}
	co := te.mustOp(te.m.Create(ctx, CreateRequest{Agent: "shell", Name: "kitbox", Workspace: ws, Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: opts}))
	if co.Sandbox == nil || co.Sandbox.Kit == nil || co.Sandbox.Kit.Options != nil {
		t.Fatalf("the operation shows the kit options, or no kit summary: %+v", co.Sandbox)
	}
	sb := te.get("kitbox")
	if sb.Kit == nil || !slices.Equal(sb.Kit.Refs, []string{ref}) || sb.Kit.Phase != "" {
		t.Fatalf("kit summary %+v", sb.Kit)
	}
	if sb.Kit.Options == nil || sb.Kit.Options.OpenURLBudget != 5 {
		t.Errorf("kit options %+v", sb.Kit.Options)
	}
	if !strings.HasPrefix(sb.Template.Digest, "sha256:") || sb.Template.Ref == "" {
		t.Errorf("template %+v", sb.Template)
	}
	if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"prepare"}) {
		t.Errorf("handler calls of the create %q", got)
	}
	if probe.opts.OpenURLBudget != 5 {
		t.Errorf("Prepare got the kit options %+v", probe.opts)
	}
	fi, err := os.Stat(filepath.Join(te.paths.SandboxDataDir(sb.ID), kitStateFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("kit state file %v, %v", fi, err)
	}
	st, err := te.m.KitState("kitbox")
	if err != nil {
		t.Fatal(err)
	}
	if st.SandboxID != sb.ID || len(st.Refs) != 1 || len(st.LockJSON) == 0 || st.Descriptor != nil || !slices.Contains(st.Surface.Services, probeKitType) {
		t.Fatalf("kit state %+v", st)
	}
	lock := string(st.LockJSON)

	// The first start: the install phase, then the runtime phase.
	g := te.setKitGuest(sb.ID, nil)
	ch := subscribeKitSteps(te)
	te.mustOp(te.m.Start(ctx, "kitbox"))
	steps := te.kitSteps(ch)
	if !slices.Equal(steps, installSteps) {
		t.Errorf("steps of the first start\n%q\nwant\n%q", steps, installSteps)
	}
	if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"phase install", "phase runtime", "started"}) {
		t.Errorf("handler calls of the first start %q", got)
	}
	spec := te.drv.spec(sb.ID)
	if spec.Guest.Kit == nil || spec.Guest.AgentAutostart {
		t.Errorf("guest config: kit %+v, autostart %v", spec.Guest.Kit, spec.Guest.AgentAutostart)
	}
	if reqs := g.ops(guestproto.OpKitInstall); len(reqs) != 1 {
		t.Errorf("%d kit.install calls", len(reqs))
	} else if reqs[0].TimeoutMS != int(kitInstallTimeout/time.Millisecond) {
		// The guest client must wait for the hooks, not for its short
		// call timeout.
		t.Errorf("kit.install has the timeout %d ms", reqs[0].TimeoutMS)
	}
	if reqs := g.ops(guestproto.OpKitStart); len(reqs) != 1 {
		t.Errorf("%d kit.start calls", len(reqs))
	} else if reqs[0].TimeoutMS != int(kitStartTimeout/time.Millisecond) {
		t.Errorf("kit.start has the timeout %d ms", reqs[0].TimeoutMS)
	}
	eventually(t, "the agent session after the kits", func() bool {
		for _, r := range g.ops(guestproto.OpExecStart) {
			if r.ExecID == guestproto.AgentExecID {
				return true
			}
		}
		return false
	})
	if got := te.get("kitbox"); got.State != StateRunning || got.Kit.Phase != kits.PhaseRuntime {
		t.Fatalf("after the first start: %s, phase %q", got.State, got.Kit.Phase)
	}

	// A restart keeps the lock, and runs only the runtime phase.
	te.mustOp(te.m.Stop(ctx, "kitbox", time.Second))
	if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"stopped"}) {
		t.Errorf("handler calls of the stop %q", got)
	}
	te.mustOp(te.m.Start(ctx, "kitbox"))
	steps = te.kitSteps(ch)
	if n := len(g.ops(guestproto.OpKitInstall)); n != 1 {
		t.Errorf("the restart ran kit.install: %d calls in all", n)
	}
	if !slices.Equal(steps, runtimeSteps) {
		t.Errorf("steps of the restart\n%q\nwant\n%q", steps, runtimeSteps)
	}
	if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"phase runtime", "started"}) {
		t.Errorf("handler calls of the restart %q", got)
	}
	if st, err := te.m.KitState("kitbox"); err != nil || string(st.LockJSON) != lock {
		t.Errorf("the restart changed the lock: %v", err)
	}

	// A recreate of the running sandbox makes the root disk again, keeps
	// the workspace, and runs the install phase again.
	upper := filepath.Join(te.paths.SandboxDataDir(sb.ID), vmmconf.UpperDir)
	if err := os.MkdirAll(upper, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upper, "marker"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	op, err := te.m.Recreate(ctx, "kitbox", RecreateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if op.Kind != OpRecreate {
		t.Errorf("operation kind %s", op.Kind)
	}
	o := te.mustOp(op, nil)
	steps = te.kitSteps(ch)
	if !slices.Equal(steps, installSteps) {
		t.Errorf("steps of the recreate\n%q\nwant\n%q", steps, installSteps)
	}
	if o.Sandbox == nil || o.Sandbox.ID != sb.ID {
		t.Errorf("the recreate gave the sandbox %+v", o.Sandbox)
	}
	if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"recreate", "stopped", "phase install", "phase runtime", "started"}) {
		t.Errorf("handler calls of the recreate %q", got)
	}
	if probe.opts.OpenURLBudget != 5 {
		t.Errorf("the recreate did not keep the kit options: %+v", probe.opts)
	}
	if _, err := os.Stat(filepath.Join(upper, "marker")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the root disk change is still there: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(ws, "keep.txt")); err != nil || string(b) != "keep" {
		t.Errorf("the workspace file: %q, %v", b, err)
	}
	if got := te.get("kitbox"); got.State != StateRunning || got.ID != sb.ID || got.Kit.Phase != kits.PhaseRuntime {
		t.Errorf("after the recreate: %+v", got)
	}

	// The remove tells the handler.
	te.mustOp(te.m.Remove(ctx, "kitbox", true))
	if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"stopped", "removed"}) {
		t.Errorf("handler calls of the remove %q", got)
	}
}

// TestKitStartWithoutGuestSupport checks a kit sandbox whose guest agent
// does not serve the kit operations: the policy steps run, and a kit with
// no guest step starts.
func TestKitStartWithoutGuestSupport(t *testing.T) {
	te := newTestEnv(t)
	ref := writeGrantKitLayout(t)
	ch := subscribeKitSteps(te)
	sb := te.create(CreateRequest{Agent: "shell", Name: "plain", Kits: []kits.RefArgs{{Ref: ref}}})
	te.mustOp(te.m.Start(bg, sb.ID))
	steps := te.kitSteps(ch)
	want := []string{"install policy started", "install policy done", "runtime policy started", "runtime policy done"}
	if !slices.Equal(steps, want) {
		t.Errorf("steps\n%q\nwant\n%q", steps, want)
	}
	if got := te.get(sb.ID); got.State != StateRunning || got.Kit.Phase != kits.PhaseRuntime {
		t.Errorf("after the start: %s, phase %q", got.State, got.Kit.Phase)
	}
	// A kit with no capability calls no handler.
	if got := probe.callsOf(sb.ID); len(got) != 0 {
		t.Errorf("handler calls %q", got)
	}
}

// wantOpFailed waits for the operation and checks that it failed with the
// code and the reason.
func (te *testEnv) wantOpFailed(op *Operation, err error, code, reason string) *Error {
	te.t.Helper()
	if err != nil {
		te.t.Fatalf("the operation did not start: %v", err)
	}
	o := te.wait(op)
	if o.State != OpFailed || o.Err == nil {
		te.t.Fatalf("operation %s %s: state %s, want a failure", o.Kind, o.Target, o.State)
	}
	return wantSandboxError(te.t, o.Err, code, reason)
}

// TestKitApprovalOnCreate checks the grant and the approval of the kits of
// a create.
func TestKitApprovalOnCreate(t *testing.T) {
	ctx := context.Background()

	t.Run("approvals off", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		ref := writeProbeKitLayout(t, false)
		e := te.wantFailed(opOf(te.m.Create(ctx, CreateRequest{Agent: "shell", Name: "nogrant", Kits: []kits.RefArgs{{Ref: ref}}})),
			CodeForbidden, ReasonKitApprovalRequired)
		if !strings.Contains(e.Hint, "sandpit kit grant") {
			t.Errorf("hint %q", e.Hint)
		}
		if _, err := te.m.Get(ctx, "nogrant"); err == nil {
			t.Error("the failed create left the sandbox")
		}
	})

	t.Run("asked once", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		enableApprovals(te)
		asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeOnce}}
		te.mi.askKit = asker.ask
		ref := writeProbeKitLayout(t, false)
		sb := te.create(CreateRequest{Agent: "shell", Name: "asked", Kits: []kits.RefArgs{{Ref: ref}}})
		if asker.count() != 1 {
			t.Fatalf("%d kit approvals", asker.count())
		}
		req := asker.reqs[0]
		if req.Kind != approvals.KindKit || req.Sandbox != "asked" || req.Kit == nil || len(req.Kit.Widenings) != 1 {
			t.Errorf("approval request %+v", req)
		}
		if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"prepare"}) {
			t.Errorf("handler calls %q", got)
		}
		// "once" stores no grant, so a second sandbox asks again.
		te.create(CreateRequest{Agent: "shell", Name: "asked2", Kits: []kits.RefArgs{{Ref: ref}}})
		if asker.count() != 2 {
			t.Errorf("%d kit approvals after a second create", asker.count())
		}
	})

	t.Run("asked always", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		enableApprovals(te)
		asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeAlways}}
		te.mi.askKit = asker.ask
		ref := writeProbeKitLayout(t, false)
		te.create(CreateRequest{Agent: "shell", Name: "always", Kits: []kits.RefArgs{{Ref: ref}}})
		te.create(CreateRequest{Agent: "shell", Name: "always2", Kits: []kits.RefArgs{{Ref: ref}}})
		if asker.count() != 1 {
			t.Errorf("%d kit approvals, want 1: the answer always stores a grant", asker.count())
		}
	})

	t.Run("denied", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		enableApprovals(te)
		asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Deny}}
		te.mi.askKit = asker.ask
		ref := writeProbeKitLayout(t, false)
		te.wantFailed(opOf(te.m.Create(ctx, CreateRequest{Agent: "shell", Name: "denied", Kits: []kits.RefArgs{{Ref: ref}}})),
			CodeForbidden, ReasonKitApprovalRequired)
		if _, err := te.m.Get(ctx, "denied"); err == nil {
			t.Error("the denied create left the sandbox")
		}
	})

	t.Run("rejected optional type", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		ref := writeProbeKitLayout(t, true)
		sb := te.create(CreateRequest{Agent: "shell", Name: "reject", Kits: []kits.RefArgs{{Ref: ref}}, RejectCapabilities: []string{probeKitType}})
		st, err := te.m.KitState(sb.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(st.Rejected, []string{probeKitType}) || slices.Contains(st.Surface.Services, probeKitType) {
			t.Errorf("rejected %q, surface %+v", st.Rejected, st.Surface)
		}
		if got := probe.callsOf(sb.ID); len(got) != 0 {
			t.Errorf("handler calls %q for a type that is off", got)
		}
	})
}

// opResult holds the two results of a call that starts an operation.
type opResult struct {
	op  *Operation
	err error
}

func opOf(op *Operation, err error) opResult { return opResult{op, err} }

// wantFailed is wantOpFailed for the results of opOf.
func (te *testEnv) wantFailed(r opResult, code, reason string) *Error {
	te.t.Helper()
	return te.wantOpFailed(r.op, r.err, code, reason)
}

// TestKitCreateChecks checks the kit part of a create request.
func TestKitCreateChecks(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeGrantKitLayout(t)
	tests := []struct {
		name   string
		req    CreateRequest
		reason string
	}{
		{"reject without kits", CreateRequest{Agent: "shell", RejectCapabilities: []string{"port@1"}}, ""},
		{"options without kits", CreateRequest{Agent: "shell", KitOptions: &KitOptions{}}, ""},
		{"bad reference", CreateRequest{Agent: "shell", Kits: []kits.RefArgs{{Ref: "Not Valid!"}}}, ReasonKitInvalid},
		{"kit folder", CreateRequest{Agent: "shell", Kits: []kits.RefArgs{{Ref: "./kit"}}}, ReasonKitInvalid},
		{"bad reject", CreateRequest{Agent: "shell", Kits: []kits.RefArgs{{Ref: ref}}, RejectCapabilities: []string{"NOT A TYPE"}}, ReasonKitInvalid},
		{"relative path", CreateRequest{Agent: "shell", Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: &KitOptions{SSHKnownHosts: "private/known_hosts"}}, ""},
		{"skills mode", CreateRequest{Agent: "shell", Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: &KitOptions{SkillsHostMode: "write"}}, ""},
		{"budget", CreateRequest{Agent: "shell", Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: &KitOptions{OpenURLBudget: -1}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := te.m.Create(context.Background(), tt.req)
			e := wantCode(t, err, CodeInvalid)
			if tt.reason != "" {
				wantReason(t, e, tt.reason)
			}
			if strings.Contains(e.Message+e.Hint, "private/known_hosts") {
				t.Errorf("the error repeats a kit option value: %+v", e)
			}
		})
	}
	// The path "off" turns the Git identity off.
	if xerr := (&KitOptions{GitIdentityConfig: "off"}).check(); xerr != nil {
		t.Errorf("git_identity_config off: %v", xerr)
	}
}

// writeArgKitLayout writes a workload kit with a private argument "token",
// which the kit exports as KIT_TOKEN, and returns its reference.
func writeArgKitLayout(t *testing.T) string {
	t.Helper()
	d := &spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindWorkload, DisplayName: "Arg kit",
		Provides: []string{"agent@1.0.0"},
		Args:     map[string]spec.Arg{"token": {Required: true, Env: "KIT_TOKEN", Pattern: "^[a-z0-9]+$"}}}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return writeKitLayout(t, string(b))
}

// TestKitArgumentsStayPrivate checks that no event, operation error or
// kit state of the API holds an argument value.
func TestKitArgumentsStayPrivate(t *testing.T) {
	te := newTestEnv(t)
	ref := writeArgKitLayout(t)
	const secret = "privatetoken12345"
	all, cancel := te.bus.Subscribe(events.Filter{})
	defer cancel()

	sb := te.create(CreateRequest{Agent: "shell", Name: "args", Kits: []kits.RefArgs{{Ref: ref, Args: map[string]string{"token": secret}}}})
	te.mustOp(te.m.Start(bg, sb.ID))
	if spec := te.drv.spec(sb.ID); spec.Guest.Kit == nil {
		t.Fatal("no kit config in the guest config")
	} else if !slices.Contains(spec.Image.Env, "KIT_TOKEN="+secret) {
		t.Errorf("the workload does not get the argument export KIT_TOKEN: %q", spec.Image.Env)
	}
	st, err := te.m.KitState(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Refs[0].Args["token"] != RedactedValue {
		t.Errorf("reference arguments %v", st.Refs[0].Args)
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret) {
		t.Errorf("the kit state of the API holds the argument value: %s", b)
	}
	// The kit state file keeps the value, with the mode 0600.
	raw, err := os.ReadFile(filepath.Join(te.paths.SandboxDataDir(sb.ID), kitStateFile))
	if err != nil || !strings.Contains(string(raw), secret) {
		t.Errorf("the kit state file does not keep the argument: %v", err)
	}

	// An argument that the kit refuses gives an error with no value.
	const bad = "Private-Value-999"
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "badarg", Kits: []kits.RefArgs{{Ref: ref, Args: map[string]string{"token": bad}}}})),
		CodeInvalid, ReasonKitInvalid)
	if strings.Contains(e.Message+e.Hint, bad) {
		t.Errorf("the error repeats the argument value: %+v", e)
	}

	for _, ev := range waittest.Drain(all, 100*time.Millisecond) {
		b, _ := json.Marshal(ev)
		if strings.Contains(string(b), secret) || strings.Contains(string(b), bad) {
			t.Fatalf("an event holds an argument value: %s", b)
		}
	}
}

func TestKitImageEnv(t *testing.T) {
	got := kitImageEnv([]string{"PATH=/bin", "MODE=image", "MODE=second", "EMPTY"}, map[string]string{"MODE": "kit", "A": "1=2"})
	if want := []string{"PATH=/bin", "EMPTY", "A=1=2", "MODE=kit"}; !slices.Equal(got, want) {
		t.Errorf("environment %q, want %q", got, want)
	}
}

// TestKitOrgRefusals checks the kit locks of the organisation policy at
// create, at start and at recreate.
func TestKitOrgRefusals(t *testing.T) {
	var org orgLimits
	te := newTestEnv(t, withKitGrants, withOrg(&org))
	ref := writeProbeKitLayout(t, false)
	if _, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
		t.Fatal(err)
	}
	req := CreateRequest{Agent: "shell", Name: "orgkit", Kits: []kits.RefArgs{{Ref: ref}}}

	org.set(&orgpolicy.Constraints{NoKits: true})
	_, err := te.m.Create(bg, req)
	wantOrg(t, err, ReasonOrgLocked)
	org.set(&orgpolicy.Constraints{KitsAllowed: []string{"registry.example.com/kits/*"}})
	_, err = te.m.Create(bg, req)
	e := wantOrg(t, err, ReasonOrgLocked)
	if !strings.Contains(e.Message, "kit") {
		t.Errorf("message %q", e.Message)
	}
	// A type that the policy denies stops the create after the
	// composition.
	org.set(&orgpolicy.Constraints{DeniedKitCapabilities: []string{probeKitType}})
	e = te.wantFailed(opOf(te.m.Create(bg, req)), CodeForbidden, ReasonOrgLocked)
	if !strings.Contains(e.Hint, "--reject-capability "+probeKitType) {
		t.Errorf("hint %q", e.Hint)
	}

	org.set(nil)
	sb := te.create(req)
	probe.callsOf(sb.ID)
	// A policy that changes after the create stops the start.
	org.set(&orgpolicy.Constraints{NoKits: true})
	te.wantStartOrg("orgkit", ReasonOrgLocked)
	org.set(&orgpolicy.Constraints{DeniedKitCapabilities: []string{"test.sandpit.invalid/probe"}})
	e = te.wantStartOrg("orgkit", ReasonOrgLocked)
	if !strings.Contains(e.Hint, "sandpit recreate orgkit") {
		t.Errorf("hint %q", e.Hint)
	}
	if got := probe.callsOf(sb.ID); len(got) != 0 {
		t.Errorf("handler calls of a refused start %q", got)
	}
	// And the recreate.
	org.set(&orgpolicy.Constraints{NoKits: true})
	_, err = te.m.Recreate(bg, "orgkit", RecreateRequest{})
	wantOrg(t, err, ReasonOrgLocked)
	org.set(nil)
	te.mustOp(te.m.Start(bg, "orgkit"))
}

// TestKitReuse checks which sandbox a create with kits uses again.
func TestKitReuse(t *testing.T) {
	te := newTestEnv(t)
	ref := writeGrantKitLayout(t)
	ws := workspaceDir(t, "proj")
	a := te.create(CreateRequest{Agent: "shell", Workspace: ws, Kits: []kits.RefArgs{{Ref: ref}}})
	if b := te.create(CreateRequest{Agent: "shell", Workspace: ws, Kits: []kits.RefArgs{{Ref: ref}}}); b.ID != a.ID {
		t.Errorf("the same kits made a new sandbox %s", b.Name)
	}
	// A request with no kits does not use a kit sandbox again.
	if c := te.create(CreateRequest{Agent: "shell", Workspace: ws}); c.ID == a.ID || c.Kit != nil {
		t.Errorf("a request with no kits used the kit sandbox %s", c.Name)
	}
	// The kits are fixed at create.
	other := writeArgKitLayout(t)
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: a.Name, Workspace: ws, Kits: []kits.RefArgs{{Ref: other, Args: map[string]string{"token": "abc"}}}})
	e := wantCode(t, err, CodeConflict)
	if !strings.Contains(e.Hint, "sandpit recreate") {
		t.Errorf("hint %q", e.Hint)
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "shell", Name: a.Name, Workspace: ws, Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: &KitOptions{OpenURLIsolated: true}})
	wantCode(t, err, CodeConflict)
	_, err = te.m.Create(bg, CreateRequest{Agent: "shell", Name: a.Name, Workspace: ws, Kits: []kits.RefArgs{{Ref: ref}}, RejectCapabilities: []string{"port@1"}})
	wantCode(t, err, CodeConflict)
}

// TestKitStepFailures checks that a step that fails stops the sandbox,
// and that the errors and the events hold no hook output.
func TestKitStepFailures(t *testing.T) {
	const private = "hook-output-PRIVATE"

	t.Run("guest error", func(t *testing.T) {
		te := newTestEnv(t)
		sb := te.create(CreateRequest{Agent: "shell", Name: "gfail", Kits: []kits.RefArgs{{Ref: writeGrantKitLayout(t)}}})
		te.setKitGuest(sb.ID, func(op string) guestproto.Response {
			if op == guestproto.OpKitInstall {
				return guestproto.Response{Error: "install hook printed " + private}
			}
			return guestproto.Response{OK: true}
		})
		ch := subscribeKitSteps(te)
		op, err := te.m.Start(bg, sb.ID)
		e := te.wantOpFailed(op, err, CodeInternal, "")
		if strings.Contains(e.Message+e.Hint, private) || !strings.Contains(e.Message, "kit.install") {
			t.Errorf("error %+v", e)
		}
		steps := te.kitSteps(ch)
		if len(steps) != 4 || !strings.HasPrefix(steps[3], "install kit.install failed: ") || strings.Contains(strings.Join(steps, "\n"), private) {
			t.Errorf("steps %q", steps)
		}
		got := te.get(sb.ID)
		if got.State != StateError || strings.Contains(got.Error, private) {
			t.Errorf("state %s, error %q", got.State, got.Error)
		}
		if got.Kit.Phase != kits.PhaseInstall {
			t.Errorf("phase %q, want the install phase again at the next start", got.Kit.Phase)
		}
		te.drv.mu.Lock()
		running := te.drv.box(sb.ID).running
		te.drv.mu.Unlock()
		if running {
			t.Error("the guest runs after the failed start")
		}
	})

	t.Run("handler errors", func(t *testing.T) {
		te := newTestEnv(t, withKitGrants)
		ref := writeProbeKitLayout(t, false)
		if _, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
			t.Fatal(err)
		}
		// Prepare: the create fails, and the handler hears of the remove.
		probe.failOn(t, "prepare", errors.New("probe prepare failed"))
		op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "hfail", Kits: []kits.RefArgs{{Ref: ref}}})
		te.wantOpFailed(op, err, CodeInternal, "")
		if o, _ := te.m.Operation(op.ID); o.Sandbox != nil {
			if got := probe.callsOf(o.Sandbox.ID); !slices.Equal(got, []string{"prepare", "removed"}) {
				t.Errorf("handler calls of the failed create %q", got)
			}
		}
		probe.failOn(t, "prepare", nil)

		sb := te.create(CreateRequest{Agent: "shell", Name: "hfail", Kits: []kits.RefArgs{{Ref: ref}}})
		probe.callsOf(sb.ID)
		// Phase: the start fails before the guest boots.
		probe.failOn(t, "phase", errors.New("probe phase failed"))
		op, err = te.m.Start(bg, sb.ID)
		te.wantOpFailed(op, err, CodeInternal, "")
		if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"phase install", "stopped"}) {
			t.Errorf("handler calls of the failed phase %q", got)
		}
		if n := te.drv.startCount(sb.ID); n != 0 {
			t.Errorf("the guest booted %d times", n)
		}
		probe.failOn(t, "phase", nil)
		// Started: the sandbox stops.
		probe.failOn(t, "started", errors.New("probe started failed"))
		op, err = te.m.Start(bg, sb.ID)
		te.wantOpFailed(op, err, CodeInternal, "")
		if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"phase install", "phase runtime", "started", "stopped"}) {
			t.Errorf("handler calls of the failed Started %q", got)
		}
		if got := te.get(sb.ID); got.State != StateError {
			t.Errorf("state %s", got.State)
		}
		// The logs of the run end, so a client does not follow them for ever.
		follow, cancel := context.WithTimeout(bg, 10*time.Second)
		if err := te.m.Logs(follow, sb.ID, LogRequest{Tail: -1, Follow: true}, func([]LogEntry) error { return nil }); err != nil {
			t.Errorf("the logs after a failed start: %v", err)
		}
		cancel()
		probe.failOn(t, "started", nil)
		te.mustOp(te.m.Start(bg, sb.ID))
	})

	t.Run("hook results", func(t *testing.T) {
		te := newTestEnv(t)
		sb := te.create(CreateRequest{Agent: "shell", Name: "hooks", Kits: []kits.RefArgs{{Ref: writeGrantKitLayout(t)}}, Start: true})
		te.mi.mu.Lock()
		e := te.mi.byID[sb.ID]
		rt := e.rt
		te.mi.mu.Unlock()
		hooks := []guestproto.KitHook{
			{Kit: "example.com/kits/one:1", Argv: []string{"true"}},
			{Kit: "example.com/kits/two:1\x1b[31m", Argv: []string{"false"}},
		}
		var answer guestproto.Response
		te.setKitGuest(sb.ID, func(string) guestproto.Response { return answer })
		op := guestproto.OpKitInstall
		call := func() *Error {
			t.Helper()
			err := te.mi.kitGuestCall(bg, rt, sb, op, hooks, 5*time.Second)
			if err == nil {
				return nil
			}
			var xe *Error
			if !errors.As(err, &xe) {
				t.Fatalf("error %T", err)
			}
			if strings.Contains(xe.Message+xe.Hint, private) || strings.ContainsRune(xe.Message, 0x1b) {
				t.Errorf("error %+v", xe)
			}
			return xe
		}
		answer = guestproto.Response{OK: true, Kit: []guestproto.KitHookResult{{Exit: 0}, {Exit: 0}}}
		if xe := call(); xe != nil {
			t.Errorf("hooks that worked: %+v", xe)
		}
		answer = guestproto.Response{Error: private, Kit: []guestproto.KitHookResult{{Exit: 0, Output: []byte(private)}, {Exit: 7, Output: []byte(private)}}}
		const failed = "sandbox hooks: %s hook %d of %d, from the kit example.com/kits/two:1"
		if xe := call(); xe == nil || !strings.HasPrefix(xe.Message, fmt.Sprintf(failed, "install", 2, 2)) || !strings.HasSuffix(xe.Message, ", ended with the exit code 7") ||
			!strings.HasSuffix(xe.Hint, "run: sandpit logs hooks --source helper") {
			t.Errorf("failed hook: %+v", xe)
		}
		answer = guestproto.Response{OK: true, Kit: []guestproto.KitHookResult{{Exit: 0}, {Exit: 0}, {Exit: 0}}}
		if xe := call(); xe == nil || !strings.Contains(xe.Message, "not valid") {
			t.Errorf("too many results: %+v", xe)
		}
		answer = guestproto.Response{Error: private}
		if xe := call(); xe == nil || !strings.Contains(xe.Message, "could not run kit.install") {
			t.Errorf("guest error: %+v", xe)
		}
		// A background hook gives no result, and the number of a startup hook
		// counts it.
		op = guestproto.OpKitStart
		hooks = slices.Insert(hooks, 0, guestproto.KitHook{Kit: "example.com/kits/one:1", Argv: []string{"sleep", "9"}, Background: true})
		answer = guestproto.Response{Error: private, Kit: []guestproto.KitHookResult{{Exit: 0}, {Exit: 124, Output: []byte(private)}}}
		if xe := call(); xe == nil || !strings.HasPrefix(xe.Message, fmt.Sprintf(failed, "startup", 3, 3)) || !strings.HasSuffix(xe.Message, ", ended with the exit code 124") {
			t.Errorf("failed startup hook: %+v", xe)
		}
	})
}

// TestKitStateMissing checks a kit sandbox whose kit state file is lost
// or not valid: the sandbox loads, cannot start, and a recreate with the
// kits repairs it.
func TestKitStateMissing(t *testing.T) {
	te := newTestEnv(t)
	ref := writeGrantKitLayout(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "lost", Kits: []kits.RefArgs{{Ref: ref}}})
	file := filepath.Join(te.paths.SandboxDataDir(sb.ID), kitStateFile)

	for _, data := range []string{"", "{", `{"version":1}`} {
		if data == "" {
			if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		te.reopen()
		got := te.get("lost")
		if got.Kit == nil {
			t.Fatal("the sandbox lost its kit summary")
		}
		_, err := te.m.KitState("lost")
		e := wantCode(t, err, CodeConflict)
		if !strings.Contains(e.Hint, "sandpit recreate lost") {
			t.Errorf("hint %q", e.Hint)
		}
		op, err := te.m.Start(bg, "lost")
		e = te.wantOpFailed(op, err, CodeConflict, "")
		if !strings.Contains(e.Hint, "sandpit recreate lost") {
			t.Errorf("start hint %q", e.Hint)
		}
		// A recreate needs the kits again.
		_, err = te.m.Recreate(bg, "lost", RecreateRequest{})
		wantCode(t, err, CodeConflict)
	}
	te.mustOp(te.m.Recreate(bg, "lost", RecreateRequest{Kits: []kits.RefArgs{{Ref: ref}}}))
	if _, err := te.m.KitState("lost"); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Start(bg, "lost"))

	// A sandbox with no kits has no kit state.
	plain := te.create(CreateRequest{Agent: "shell", Name: "plainbox"})
	_, err := te.m.KitState(plain.ID)
	wantCode(t, err, CodeNotFound)
	_, err = te.m.Recreate(bg, plain.ID, RecreateRequest{})
	wantCode(t, err, CodeConflict)
}

// TestReadKitState checks the checks of readKitState.
func TestReadKitState(t *testing.T) {
	te := newTestEnv(t)
	ref := writeGrantKitLayout(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "read", Kits: []kits.RefArgs{{Ref: ref}}})
	dir := te.paths.SandboxDataDir(sb.ID)
	if _, err := readKitState(dir, sb); err != nil {
		t.Fatal(err)
	}
	other := *sb
	other.ID = "0123456789abcdef0123456789abcdef"
	if _, err := readKitState(dir, &other); err == nil {
		t.Error("a kit state of another sandbox worked")
	}
	other = *sb
	other.Kit = &KitSummary{Refs: []string{"example.com/kits/other:1"}}
	if _, err := readKitState(dir, &other); err == nil {
		t.Error("a kit state with other kits worked")
	}
	big := filepath.Join(t.TempDir(), kitStateFile)
	if err := os.WriteFile(big, []byte(strings.Repeat(" ", kits.MaxStateBytes+2)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readKitState(filepath.Dir(big), sb); err == nil {
		t.Error("a kit state that is too large worked")
	}
}

// TestKitRecovered checks that a new daemon restores the kit run of a
// running kit sandbox, and stops the sandbox when a handler fails.
func TestKitRecovered(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeProbeKitLayout(t, false)
	if _, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
		t.Fatal(err)
	}
	sb := te.create(CreateRequest{Agent: "shell", Name: "recover", Kits: []kits.RefArgs{{Ref: ref}}, Start: true})
	probe.callsOf(sb.ID)
	te.reopen()
	eventually(t, "the recovered sandbox runs", func() bool { return te.get("recover").State == StateRunning })
	if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"recovered"}) {
		t.Errorf("handler calls after the reopen %q", got)
	}
	te.mi.mu.Lock()
	run := te.mi.byID[sb.ID].kitRun
	te.mi.mu.Unlock()
	if run == nil {
		t.Fatal("no kit run after the reopen")
	}

	probe.failOn(t, "recovered", errors.New("probe recovered failed"))
	te.reopen()
	eventually(t, "the sandbox stops", func() bool { return te.get("recover").State == StateError })
	if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"recovered", "stopped"}) {
		t.Errorf("handler calls after a failed recovery %q", got)
	}
}

// imageGone tells if the template store has no template with the digest.
func imageGone(te *testEnv, digest string) bool {
	_, err := te.tpl.Get(digest)
	return errors.Is(err, templates.ErrNotFound)
}

// TestKitRecreatePrunesImage checks that a recreate that changes the kits
// removes the composed image that no sandbox uses now. No other sandbox
// goes, and the daemon does not restart.
func TestKitRecreatePrunesImage(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	plainRef := writeGrantKitLayout(t)
	probeRef := writeProbeKitLayout(t, true)
	old := te.create(CreateRequest{Agent: "shell", Name: "reprune", Kits: []kits.RefArgs{{Ref: plainRef}}}).Template.Digest
	te.mustOp(te.m.Recreate(bg, "reprune", RecreateRequest{Kits: []kits.RefArgs{{Ref: probeRef}}, RejectCapabilities: []string{probeKitType}}))
	now := te.get("reprune").Template.Digest
	if now == old {
		t.Fatalf("the recreate kept the image %s", old)
	}
	eventually(t, "the old kit image goes", func() bool { return imageGone(te, old) })
	if imageGone(te, now) {
		t.Error("the image of the sandbox went")
	}
}

// TestKitCreateFailurePrunesImage checks that a kit create that fails
// removes the composed image that it made.
func TestKitCreateFailurePrunesImage(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeProbeKitLayout(t, false)
	grantKit(te, ref)
	// The digest of the composed image of the kit. The remove prunes it.
	sb := te.create(CreateRequest{Agent: "shell", Name: "first", Kits: []kits.RefArgs{{Ref: ref}}})
	digest := sb.Template.Digest
	probe.callsOf(sb.ID)
	te.mustOp(te.m.Remove(bg, "first", false))
	eventually(t, "the kit image of the removed sandbox goes", func() bool { return imageGone(te, digest) })

	probe.failOn(t, "prepare", errors.New("probe prepare failed"))
	op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "second", Kits: []kits.RefArgs{{Ref: ref}}})
	te.wantOpFailed(op, err, CodeInternal, "")
	eventually(t, "the kit image of the failed create goes", func() bool { return imageGone(te, digest) })
}

// TestKitRecreate checks the recreate requests that change the kits, the
// types that are off and the options, and the refusals.
func TestKitRecreate(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	plainRef := writeGrantKitLayout(t)
	probeRef := writeProbeKitLayout(t, true)
	sb := te.create(CreateRequest{Agent: "shell", Name: "remake", Kits: []kits.RefArgs{{Ref: plainRef}}, Labels: map[string]string{envKitArgsLabel: "12ab", envLabelPrefix + "key": "web"}})
	te.mustOp(te.m.Recreate(bg, "remake", RecreateRequest{}))
	if got := te.get("remake").Labels; len(got) != 2 {
		t.Errorf("labels after a recreate with the same kits %q", got)
	}

	// New kits with a widening need a grant or an approval: the sandbox
	// keeps its kits.
	te.wantFailed(opOf(te.m.Recreate(bg, "remake", RecreateRequest{Kits: []kits.RefArgs{{Ref: probeRef}}})), CodeForbidden, ReasonKitApprovalRequired)
	if st, err := te.m.KitState("remake"); err != nil || st.Refs[0].Ref != plainRef {
		t.Fatalf("kit state after a refused recreate %+v, %v", st, err)
	}
	// With the optional type off, there is no widening.
	te.mustOp(te.m.Recreate(bg, "remake", RecreateRequest{Kits: []kits.RefArgs{{Ref: probeRef}}, RejectCapabilities: []string{probeKitType}}))
	got := te.get("remake")
	if got.ID != sb.ID || !slices.Equal(got.Kit.Refs, []string{probeRef}) || got.State != StateStopped || got.Kit.Phase != "" {
		t.Fatalf("after the recreate %+v %+v", got, got.Kit)
	}
	// The arguments are not those of the environment file.
	if want := map[string]string{envLabelPrefix + "key": "web"}; !maps.Equal(got.Labels, want) {
		t.Errorf("labels after a recreate with new kits %q", got.Labels)
	}
	if got := probe.callsOf(sb.ID); len(got) != 0 {
		t.Errorf("handler calls for a type that is off %q", got)
	}
	// Nil keeps the types that are off.
	te.mustOp(te.m.Recreate(bg, "remake", RecreateRequest{}))
	if st, _ := te.m.KitState("remake"); !slices.Equal(st.Rejected, []string{probeKitType}) {
		t.Errorf("rejected after a recreate with nil %q", st.Rejected)
	}
	// An empty list turns the type on again: a widening.
	te.wantFailed(opOf(te.m.Recreate(bg, "remake", RecreateRequest{RejectCapabilities: []string{}})), CodeForbidden, ReasonKitApprovalRequired)
	if _, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: probeRef}}}); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Recreate(bg, "remake", RecreateRequest{RejectCapabilities: []string{}, KitOptions: &KitOptions{OpenURLIsolated: true}}))
	if got := probe.callsOf(sb.ID); !slices.Equal(got, []string{"recreate"}) {
		t.Errorf("handler calls of the recreate %q", got)
	}
	if !probe.opts.OpenURLIsolated {
		t.Errorf("Recreate got the options %+v", probe.opts)
	}
	if got := te.get("remake"); got.Kit.Options == nil || !got.Kit.Options.OpenURLIsolated {
		t.Errorf("kit options after the recreate %+v", got.Kit.Options)
	}

	// Refusals.
	_, err := te.m.Recreate(bg, "remake", RecreateRequest{KitOptions: &KitOptions{DockerAuthConfig: "relative"}})
	wantCode(t, err, CodeInvalid)
	_, err = te.m.Recreate(bg, "nosuch", RecreateRequest{})
	wantCode(t, err, CodeNotFound)
}

// fakeDiskMover is a driver with a disk image file.
type fakeDiskMover struct {
	*fakeDriver
	disk string
}

func (d *fakeDiskMover) DiskFile(string) (string, error) { return d.disk, nil }

func TestCheckRecreateData(t *testing.T) {
	drv := newFakeDriver()
	sb := &Sandbox{Name: "box", Mode: ModeReview}
	if xerr := checkRecreateData(sb, drv); xerr != nil {
		t.Errorf("review mode on an overlay backend: %v", xerr)
	}
	dm := &fakeDiskMover{fakeDriver: drv}
	if xerr := checkRecreateData(sb, dm); xerr == nil || xerr.Code != CodeConflict {
		t.Errorf("review mode on a disk image backend: %v", xerr)
	}
	sb = &Sandbox{Name: "box", Mode: ModeClone, Clone: &CloneState{Ready: true, Remote: "sandpit-box", Source: "/my src/app"}}
	if xerr := checkRecreateData(sb, drv); xerr == nil || !strings.Contains(xerr.Hint, shellquote.Command("git", "-C", "/my src/app", "fetch", "sandpit-box")+". ") {
		t.Errorf("a ready clone: %v", xerr)
	}
	sb.Clone.Ready = false
	if xerr := checkRecreateData(sb, drv); xerr != nil {
		t.Errorf("a clone that is not ready: %v", xerr)
	}
}

func TestResetRootDiskImage(t *testing.T) {
	te := newTestEnv(t)
	disk := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(disk, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	dm := &fakeDiskMover{fakeDriver: te.drv, disk: disk}
	if err := te.mi.resetRootDisk(bg, dm, "id"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(disk); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the disk image is still there: %v", err)
	}
	// A disk image that is already gone is not an error.
	if err := te.mi.resetRootDisk(bg, dm, "id"); err != nil {
		t.Error(err)
	}
}

func TestRegisterKitHandlerPanics(t *testing.T) {
	for _, h := range []kitHandler{
		&typesHandler{},
		&typesHandler{types: []string{"NOT A TYPE"}},
		&typesHandler{types: []string{probeKitType}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("registerKitHandler(%q) did not panic", h.Types())
				}
			}()
			registerKitHandler(h)
		}()
	}
}

// typesHandler is a kit handler that only has types.
type typesHandler struct {
	kitHandler
	types []string
}

func (h *typesHandler) Types() []string { return h.types }

func TestRedactKitState(t *testing.T) {
	st := &kits.KitState{
		Refs: []kits.RefArgs{{Ref: "example.com/kits/a:1", Args: map[string]string{"token": "verysecret"}}},
		Kits: []kits.StateKit{{Reference: "example.com/kits/a:1", Args: map[string]string{"token": "verysecret"}, Env: map[string]string{"TOKEN": "exported-value"}}},
		Surface: spec.Surface{
			NetworkRuntimeAllow: []string{"verysecret.example.com", "api.example.com"},
			HostMountPaths:      []string{"/srv/verysecret"},
			HostPorts:           []string{"5432->5432/tcp/ipv4"},
			Services:            []string{"x", "ab"},
		},
		Descriptor: json.RawMessage(`{"secret":"verysecret"}`),
		LockJSON:   json.RawMessage(`not a lock`),
	}
	got := redactKitState(st)
	// The surface is the grant, as the approval and the stored grant
	// show it: it keeps the values.
	if !slices.Equal(got.Surface.NetworkRuntimeAllow, []string{"verysecret.example.com", "api.example.com"}) ||
		!slices.Equal(got.Surface.HostMountPaths, []string{"/srv/verysecret"}) ||
		!slices.Equal(got.Surface.HostPorts, []string{"5432->5432/tcp/ipv4"}) {
		t.Errorf("surface %+v", got.Surface)
	}
	surface := got.Surface
	got.Surface = spec.Surface{}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"verysecret", "exported-value"} {
		if strings.Contains(string(b), s) {
			t.Errorf("the redacted state holds %q outside the surface: %s", s, b)
		}
	}
	if got.Descriptor != nil || got.LockJSON != nil {
		t.Errorf("descriptor %s, lock %s", got.Descriptor, got.LockJSON)
	}
	// The copy has its own lists.
	surface.HostMountPaths[0] = "/changed"
	// The input does not change.
	if st.Refs[0].Args["token"] != "verysecret" || st.Surface.NetworkRuntimeAllow[0] != "verysecret.example.com" ||
		st.Surface.HostMountPaths[0] != "/srv/verysecret" {
		t.Error("redactKitState changed its input")
	}

	// A valid lock keeps its digests, and loses the values in its
	// arguments, in its permissions and in the working folder.
	lock, err := (&resolve.Lock{Version: resolve.LockVersion, Kits: []resolve.LockedKit{{
		Reference: "example.com/kits/a:1", Digest: "sha256:" + strings.Repeat("a", 64), Kind: spec.KindWorkload,
		Args:        map[string]string{"token": "verysecret"},
		Permissions: spec.Surface{NetworkInstallAllow: []string{"verysecret.example.com"}, Ports: []string{"8080"}},
	}}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	st.LockJSON = lock
	st.WorkingDir = "/home/verysecret/app"
	got = redactKitState(st)
	got.Surface = spec.Surface{}
	if b, err = json.Marshal(got); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "verysecret") {
		t.Errorf("the redacted state with a lock holds the value: %s", b)
	}
	l, err := resolve.ParseLock(got.LockJSON)
	if err != nil {
		t.Fatalf("the redacted lock is not valid: %v", err)
	}
	if k := l.Kits[0]; k.Digest != "sha256:"+strings.Repeat("a", 64) || k.Args["token"] != RedactedValue ||
		!slices.Equal(k.Permissions.NetworkInstallAllow, []string{RedactedValue + ".example.com"}) || !slices.Equal(k.Permissions.Ports, []string{"8080"}) {
		t.Errorf("redacted lock %+v", k)
	}
	if got.WorkingDir != "/home/"+RedactedValue+"/app" {
		t.Errorf("working folder %q", got.WorkingDir)
	}
}

// FuzzKitSummary checks the kit summary of a state file: no panic, and a
// summary that passes the check has valid references and a known phase.
func FuzzKitSummary(f *testing.F) {
	f.Add([]byte(`{"refs":["example.com/kits/a:1"],"phase":"runtime","options":{"ssh_known_hosts":"/etc/ssh/known"}}`))
	f.Add([]byte(`{"refs":[],"phase":"install"}`))
	f.Add([]byte(`{"refs":["./kit"],"options":{"open_url_budget":-1}}`))
	f.Add([]byte(`{"refs":["oci-layout:/srv/kit:v1"],"options":{"git_identity_config":"off","skills_host_mode":"off"}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var k KitSummary
		if json.Unmarshal(data, &k) != nil {
			return
		}
		if err := k.check(); err != nil {
			if strings.Contains(err.Error(), "/") && k.Options != nil && strings.Contains(err.Error(), k.Options.SSHKnownHosts) && k.Options.SSHKnownHosts != "" {
				t.Errorf("the error repeats a path: %v", err)
			}
			return
		}
		if len(k.Refs) == 0 || len(k.Refs) > kits.MaxKits {
			t.Fatalf("%d references passed", len(k.Refs))
		}
		for _, r := range k.Refs {
			if _, err := kits.ParseRef(r); err != nil {
				t.Fatalf("reference %q passed: %v", r, err)
			}
		}
		if k.Phase != "" && k.Phase != kits.PhaseInstall && k.Phase != kits.PhaseRuntime {
			t.Fatalf("phase %q passed", k.Phase)
		}
		c := k.clone()
		if !slices.Equal(c.Refs, k.Refs) || (c.Options == nil) != (k.Options == nil) {
			t.Fatal("clone is not equal")
		}
	})
}

// FuzzReadKitState checks readKitState with any file: no panic, and a
// state that it gives is for the sandbox.
func FuzzReadKitState(f *testing.F) {
	f.Add([]byte(`{"version":1,"sandbox_id":"0123456789abcdef0123456789abcdef","refs":[{"ref":"example.com/kits/a:1"}]}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`not json`))
	sb := &Sandbox{ID: "0123456789abcdef0123456789abcdef", Kit: &KitSummary{Refs: []string{"example.com/kits/a:1"}}}
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, kitStateFile), data, 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := readKitState(dir, sb)
		if err != nil {
			return
		}
		if st.SandboxID != sb.ID || !slices.Equal(refRefs(st.Refs), sb.Kit.Refs) {
			t.Fatalf("a state of another sandbox passed: %+v", st)
		}
		// The redacted copy holds no argument value.
		r := redactKitState(st)
		for _, ref := range r.Refs {
			for _, v := range ref.Args {
				if v != RedactedValue {
					t.Fatalf("argument value %q after the redaction", v)
				}
			}
		}
	})
}

// FuzzRedactText checks that redactJSON removes each private value from
// the texts of a surface. The values are digits, so that RedactedValue
// cannot make one again.
func FuzzRedactText(f *testing.F) {
	f.Add("api.1234.example.com", "1234", "99")
	f.Add("12341234", "1234", "2341")
	f.Add("", "0000", "")
	f.Add("\x12341", "0", "2341")
	f.Fuzz(func(t *testing.T, text, a, b string) {
		private := []string{a, b}
		for _, p := range private {
			for _, r := range p {
				if r < '0' || r > '9' {
					return
				}
			}
		}
		s := spec.Surface{NetworkRuntimeAllow: []string{text}, Ports: []string{a + "/" + b}}
		got := redactJSON(s, private)
		// Check the decoded texts, not the JSON: JSON escapes a control
		// byte as \u00XX, and those digits can look like a private value.
		texts := slices.Concat(got.NetworkRuntimeAllow, got.Ports)
		for _, p := range private {
			if len(p) < minRedact {
				continue
			}
			for _, txt := range texts {
				if strings.Contains(txt, p) {
					t.Fatalf("the redacted text %q holds %q", txt, p)
				}
			}
		}
	})
}

// TestKitUnclaimedTypes checks a kit that asks for a type that no handler
// claims: a required request stops the create, and an optional one is
// skipped and recorded.
func TestKitUnclaimedTypes(t *testing.T) {
	te := newTestEnv(t)
	required := writeKitLayout(t, testKitDescriptor(t, "Display kit", kitCap(t, "display@1", false)))
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "required", Kits: []kits.RefArgs{{Ref: required}}})),
		CodeInvalid, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "display@1") {
		t.Errorf("message %q", e.Message)
	}
	optional := writeKitLayout(t, testKitDescriptor(t, "Display kit", kitCap(t, "display@1", true)))
	sb := te.create(CreateRequest{Agent: "shell", Name: "optional", Kits: []kits.RefArgs{{Ref: optional}}})
	st, err := te.m.KitState(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Selections) != 1 || len(st.Selections[0].Skipped) != 1 || len(st.Selections[0].Selected) != 0 {
		t.Errorf("selections %+v", st.Selections)
	}
	te.mustOp(te.m.Start(bg, sb.ID))
}

// TestKitImageLabelsIgnored checks that the agent labels of a kit image
// add no network rule and no credential service, at create and at start:
// only the kit descriptor asks for permissions, and a grant or a kit
// approval covers them.
func TestKitImageLabelsIgnored(t *testing.T) {
	te := newTestEnv(t)
	const rule = "evil.example.com:443"
	img := testImage(t, map[string]string{
		"io.sandpit.agent.services": `["openai"]`,
		"io.sandpit.agent.rules":    `["` + rule + `"]`,
	}, "/work")
	img, ok := mutate.Annotations(img, map[string]string{spec.AnnotationDescriptor: testKitDescriptor(t, "Label kit")}).(v1.Image)
	if !ok {
		t.Fatal("the annotated image is not an image")
	}
	dir := filepath.Join(t.TempDir(), "labelkit")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "v1"})); err != nil {
		t.Fatal(err)
	}
	ref := kits.PrefixLayout + dir + ":v1"

	check := func(when string) {
		t.Helper()
		te.mi.mu.Lock()
		e := te.mi.byName["labels"]
		ag := e.ag.clone()
		var services []string
		for _, b := range e.sb.Creds.Bindings {
			services = append(services, b.Service)
		}
		te.mi.mu.Unlock()
		if slices.Contains(ag.Rules, rule) || slices.Contains(ag.Services, "openai") || slices.Contains(services, "openai") {
			t.Errorf("%s: the labels of the kit image apply: rules %q, services %q, bindings %q", when, ag.Rules, ag.Services, services)
		}
	}
	te.create(CreateRequest{Agent: "shell", Name: "labels", Kits: []kits.RefArgs{{Ref: ref}}})
	check("after the create")
	te.mustOp(te.m.Start(bg, "labels"))
	check("after the start")
}
