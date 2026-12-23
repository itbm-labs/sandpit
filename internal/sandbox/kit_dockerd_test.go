package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
)

// dockerdCap returns a dockerd@1 request. A nil autoStart keeps the
// default (true).
func dockerdCap(t *testing.T, autoStart *bool) spec.Capability {
	t.Helper()
	c := kitCap(t, "dockerd@1", false)
	if autoStart == nil {
		return c
	}
	cp, err := spec.CapabilityWithConfig(c, spec.Dockerd{AutoStart: autoStart})
	if err != nil {
		t.Fatal(err)
	}
	return *cp
}

// setDockerdGuest is setKitGuest for a guest agent that also applies the
// engine setting of dockerd@1.
func (te *testEnv) setDockerdGuest(id string, f func(op string) guestproto.Response) *fakeGuest {
	g := te.setKitGuest(id, f)
	g.mu.Lock()
	if !slices.Contains(g.features, guestproto.FeatureKitDockerd) {
		g.features = append(g.features, guestproto.FeatureKitDockerd)
	}
	g.mu.Unlock()
	return g
}

// startDockerdBox makes and starts a kit sandbox whose guest serves the
// kit operations and applies dockerd@1. It returns the sandbox and the
// guest part of its kit plan.
func startDockerdBox(te *testEnv, name, ref string) (*Sandbox, *guestproto.KitConfig) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}})
	te.setDockerdGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, name))
	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil {
		te.t.Fatal("the guest config has no kit part")
	}
	return te.get(name), kc
}

// TestKitDockerdClaimed checks that one handler claims dockerd@1.
func TestKitDockerdClaimed(t *testing.T) {
	if hs := kitHandlersFor(map[string]bool{spec.CapabilityDockerd: true}); len(hs) != 1 {
		t.Errorf("%d handlers claim dockerd@1, want 1", len(hs))
	}
}

// TestKitDockerdPlan checks what a start sends to the backend and to the
// guest with and without dockerd@1: the Docker support, the engine
// setting, the limited feature and the elevation of privileged@1.
func TestKitDockerdPlan(t *testing.T) {
	off := false
	on := true
	for _, tt := range []struct {
		name   string
		caps   []spec.Capability
		docker bool
		want   *guestproto.KitDockerd
	}{
		{"default", []spec.Capability{dockerdCap(t, nil)}, true, &guestproto.KitDockerd{AutoStart: true, WaitSec: 120}},
		{"autoStart true", []spec.Capability{dockerdCap(t, &on)}, true, &guestproto.KitDockerd{AutoStart: true, WaitSec: 120}},
		{"autoStart false", []spec.Capability{dockerdCap(t, &off)}, true, &guestproto.KitDockerd{}},
		{"no dockerd@1", []spec.Capability{kitCap(t, "long-running@1", false)}, false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			te := newTestEnv(t, withKitGrants)
			// The docker setting is on (the default), but only dockerd@1
			// gives a kit sandbox the Docker Engine.
			setDocker(te, true)
			ref := writeRuntimeKitLayout(t, nil, tt.caps...)
			grantKit(te, ref)
			sb, kc := startDockerdBox(te, "dk", ref)
			if got := dockerOf(te, sb.ID); got != tt.docker {
				t.Errorf("Docker support %v, want %v", got, tt.docker)
			}
			if sb.Docker == nil || *sb.Docker != tt.docker {
				t.Errorf("Sandbox.Docker %v, want %v", sb.Docker, tt.docker)
			}
			if got := slices.Contains(sb.Limited, featureDocker); got != tt.docker {
				t.Errorf("limited %v; docker limited %v, want %v", sb.Limited, got, tt.docker)
			}
			switch {
			case tt.want == nil && kc.Dockerd != nil:
				t.Errorf("the guest got the engine setting %+v", *kc.Dockerd)
			case tt.want != nil && (kc.Dockerd == nil || *kc.Dockerd != *tt.want):
				t.Errorf("the guest got the engine setting %+v, want %+v", kc.Dockerd, *tt.want)
			}
			privileged := kc.Confine.Seccomp == guestproto.KitSeccompOff && slices.Contains(kc.Confine.Caps, "CAP_SYS_ADMIN")
			if privileged != tt.docker {
				t.Errorf("confinement %+v; privileged %v, want %v", kc.Confine, privileged, tt.docker)
			}
			if err := kc.Validate(); err != nil {
				t.Errorf("the kit config is not valid: %v", err)
			}
		})
	}
}

// TestKitDockerdBackend checks that a backend that cannot apply
// privileged@1 cannot apply dockerd@1 either, and that an optional request
// is skipped there.
func TestKitDockerdBackend(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	te.drv.mu.Lock()
	te.drv.check.Limited = append(te.drv.check.Limited, LimitedKitPrivileged)
	te.drv.mu.Unlock()
	// The manager can keep a check from before the change (the warm-up at
	// its start).
	te.mi.checkMu.Lock()
	clear(te.mi.checks)
	te.mi.checkMu.Unlock()
	ref := writeRuntimeKitLayout(t, nil, dockerdCap(t, nil))
	grantKit(te, ref)
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "dk", Kits: []kits.RefArgs{{Ref: ref}}})), CodeInvalid, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "dockerd@1") {
		t.Errorf("message %q does not name dockerd@1", e.Message)
	}
}

// TestKitDockerdRecreate checks that a recreate turns the Docker support
// on and off with dockerd@1.
func TestKitDockerdRecreate(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	plain := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false))
	docker := writeRuntimeKitLayout(t, nil, dockerdCap(t, nil))
	grantKit(te, plain)
	grantKit(te, docker)
	sb, kc := startDockerdBox(te, "re", plain)
	if dockerOf(te, sb.ID) || kc.Dockerd != nil {
		t.Fatalf("no dockerd@1: Docker %v, engine %+v", dockerOf(te, sb.ID), kc.Dockerd)
	}
	te.mustOp(te.m.Stop(bg, "re", time.Second))

	te.mustOp(te.m.Recreate(bg, "re", RecreateRequest{Kits: []kits.RefArgs{{Ref: docker}}}))
	if got := te.get("re"); got.Docker == nil || !*got.Docker || !slices.Contains(got.Limited, featureDocker) {
		t.Errorf("after a recreate with dockerd@1: Docker %v, limited %v", got.Docker, got.Limited)
	}
	if te.get("re").State != StateRunning {
		te.mustOp(te.m.Start(bg, "re"))
	}
	if sp := te.drv.spec(sb.ID); !sp.Docker || sp.Guest.Kit == nil || sp.Guest.Kit.Dockerd == nil {
		t.Errorf("the start after the recreate: Docker %v, kit %+v", sp.Docker, sp.Guest.Kit)
	}
	if te.get("re").State == StateRunning {
		te.mustOp(te.m.Stop(bg, "re", time.Second))
	}

	te.mustOp(te.m.Recreate(bg, "re", RecreateRequest{Kits: []kits.RefArgs{{Ref: plain}}}))
	if got := te.get("re"); got.Docker == nil || *got.Docker || slices.Contains(got.Limited, featureDocker) {
		t.Errorf("after a recreate without dockerd@1: Docker %v, limited %v", got.Docker, got.Limited)
	}
}

// TestKitDockerdOrg checks that the organisation policy refuses dockerd@1
// at a create and at a start.
func TestKitDockerdOrg(t *testing.T) {
	var org orgLimits
	te := newTestEnv(t, withKitGrants, withOrg(&org))
	ref := writeRuntimeKitLayout(t, nil, dockerdCap(t, nil))
	grantKit(te, ref)
	before := te.create(CreateRequest{Agent: "shell", Name: "before", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setDockerdGuest(before.ID, nil)

	org.set(&orgpolicy.Constraints{Docker: orgpolicy.SwitchOff})
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "after", Kits: []kits.RefArgs{{Ref: ref}}})), CodeForbidden, ReasonOrgLocked)
	if !strings.Contains(e.Message, "dockerd@1") || e.Hint == "" {
		t.Errorf("create error %q, hint %q", e.Message, e.Hint)
	}
	se := te.wantStartOrg("before", ReasonOrgLocked)
	if !strings.Contains(se.Message, "dockerd@1") || !strings.Contains(se.Hint, "--reject-capability dockerd@1") {
		t.Errorf("start error %q, hint %q", se.Message, se.Hint)
	}
	if te.drv.startCount(before.ID) != 0 {
		t.Error("the backend started a sandbox that the policy refuses")
	}
}

// TestKitDockerdNeedsGuest checks that a start stops before kit.start when
// the guest agent cannot apply the engine setting.
func TestKitDockerdNeedsGuest(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, dockerdCap(t, nil))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "old", Kits: []kits.RefArgs{{Ref: ref}}})
	var (
		mu  sync.Mutex
		ops []string
	)
	te.setKitGuest(sb.ID, func(op string) guestproto.Response {
		mu.Lock()
		ops = append(ops, op)
		mu.Unlock()
		return guestproto.Response{OK: true}
	})
	e := te.wantOpFailed(opOf(te.m.Start(bg, "old")).op, nil, CodeUnavailable, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "dockerd@1") {
		t.Errorf("message %q", e.Message)
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(ops, guestproto.OpKitStart) {
		t.Errorf("the guest got %q; want no kit.start", ops)
	}

	if err := checkKitDockerd(context.Background(), nil, sb, &guestproto.KitConfig{}); err != nil {
		t.Errorf("no engine setting: %v", err)
	}
}

// TestKitDockerdNoAnswer checks that a start fails with the time limit
// when the guest tells that the engine did not answer, and that the error
// never quotes the text of the guest.
func TestKitDockerdNoAnswer(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, dockerdCap(t, nil))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "silent", Kits: []kits.RefArgs{{Ref: ref}}})
	const guestText = "guest-text-must-not-show: the kit step dockerd failed: " + guestproto.KitDockerdNoAnswer
	te.setDockerdGuest(sb.ID, func(op string) guestproto.Response {
		if op == guestproto.OpKitStart {
			return guestproto.Response{Error: guestText}
		}
		return guestproto.Response{OK: true}
	})
	e := te.wantOpFailed(opOf(te.m.Start(bg, "silent")).op, nil, CodeUnavailable, "")
	if !strings.Contains(e.Message, "did not answer GET /_ping") || !strings.Contains(e.Message, "time limit of 2m0s") {
		t.Errorf("message %q does not name the time limit", e.Message)
	}
	if strings.Contains(e.Message+e.Hint, "guest-text-must-not-show") {
		t.Errorf("the error quotes the guest: %q, %q", e.Message, e.Hint)
	}
	if !strings.Contains(e.Hint, "daemon.json") {
		t.Errorf("hint %q", e.Hint)
	}
	if got := te.get("silent").State; got == StateRunning {
		t.Errorf("state %s after the engine did not answer", got)
	}

	// An image with no dockerd gets its own error.
	noProgram := kitDockerdFailure(sb, guestproto.OpKitStart, "guest-text-must-not-show: the kit step dockerd failed: dockerd@1: "+guestproto.KitDockerdNoProgram)
	if noProgram == nil || !strings.Contains(noProgram.Message, "has no dockerd") || !strings.Contains(noProgram.Hint, "--reject-capability dockerd@1") {
		t.Errorf("no dockerd in the image: %+v", noProgram)
	} else if strings.Contains(noProgram.Message+noProgram.Hint, "guest-text-must-not-show") {
		t.Errorf("the error quotes the guest: %q, %q", noProgram.Message, noProgram.Hint)
	}

	// Another kit.start error, or the text for another operation, keeps
	// the generic error.
	for _, tt := range []struct{ op, text string }{
		{guestproto.OpKitStart, "the kit step dockerd failed: dockerd@1: the sandbox has no Docker support"},
		{guestproto.OpKitInstall, guestproto.KitDockerdNoAnswer},
		{guestproto.OpKitInstall, guestproto.KitDockerdNoProgram},
	} {
		if xerr := kitDockerdFailure(sb, tt.op, tt.text); xerr != nil {
			t.Errorf("%s %q: %v", tt.op, tt.text, xerr)
		}
	}
}

// TestKitDockerdWaitSec checks that the time limit goes to the guest in
// whole seconds, within the limits of the protocol.
func TestKitDockerdWaitSec(t *testing.T) {
	old := kitDockerdWait
	t.Cleanup(func() { kitDockerdWait = old })
	for _, tt := range []struct {
		wait time.Duration
		want int
	}{
		{2 * time.Minute, 120},
		{1500 * time.Millisecond, 2},
		{time.Millisecond, 1},
		{0, 1},
		{24 * time.Hour, guestproto.MaxKitDockerdWait},
	} {
		kitDockerdWait = tt.wait
		if got := kitDockerdWaitSec(); got != tt.want {
			t.Errorf("kitDockerdWaitSec() for %s = %d, want %d", tt.wait, got, tt.want)
		}
	}
}
