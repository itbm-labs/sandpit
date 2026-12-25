package sandbox

import (
	"context"
	"fmt"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// setHostMemory sets the memory of the host for a test, because Sandpit
// does not read it on each system.
func setHostMemory(t *testing.T, n int64) {
	t.Helper()
	old := hostMemory
	hostMemory = func() int64 { return n }
	t.Cleanup(func() { hostMemory = old })
}

// resourcesCap returns a resources@1 request with the config r.
func resourcesCap(t *testing.T, r spec.Resources, optional bool) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(kitCap(t, "resources@1", optional), r)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// grantKit gives a grant to the kit ref.
func grantKit(te *testEnv, ref string) {
	te.t.Helper()
	if _, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
		te.t.Fatal(err)
	}
}

// TestKitConfineTypesClaimed checks that the daemon claims the
// confinement types.
func TestKitConfineTypesClaimed(t *testing.T) {
	for _, typ := range []string{"resources@1", "privileged@1", "guest-pid@1", "fuse@1"} {
		full, err := kits.FullType(typ)
		if err != nil {
			t.Fatal(err)
		}
		if hs := kitHandlersFor(map[string]bool{full: true}); len(hs) != 1 {
			t.Errorf("%d handlers claim %s, want 1", len(hs), typ)
		}
	}
}

// TestKitConfinePlan checks the confinement that a start sends to the
// guest for each confinement type.
func TestKitConfinePlan(t *testing.T) {
	tests := []struct {
		name    string
		types   []string
		seccomp string
		pidns   string
		sysAdm  bool
		devices []string
	}{
		{"default", nil, guestproto.KitSeccompDefault, guestproto.KitPIDNSChild, false, nil},
		{"privileged", []string{"privileged@1"}, guestproto.KitSeccompOff, guestproto.KitPIDNSChild, true, nil},
		{"guest PID", []string{"guest-pid@1"}, guestproto.KitSeccompDefault, guestproto.KitPIDNSInitial, false, nil},
		{"fuse", []string{"fuse@1"}, guestproto.KitSeccompDefault, guestproto.KitPIDNSChild, true, []string{"/dev/fuse"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			te := newTestEnv(t, withKitGrants)
			caps := []spec.Capability{kitCap(t, "long-running@1", false)}
			for _, typ := range tt.types {
				caps = append(caps, kitCap(t, typ, false))
			}
			ref := writeRuntimeKitLayout(t, nil, caps...)
			grantKit(te, ref)
			_, _, kc := startKitBox(te, "confine", ref)
			c := kc.Confine
			if c.Seccomp != tt.seccomp || c.PIDNS != tt.pidns || !slices.Equal(c.Devices, tt.devices) {
				t.Errorf("confinement %+v", c)
			}
			if got := slices.Contains(c.Caps, "CAP_SYS_ADMIN"); got != tt.sysAdm {
				t.Errorf("CAP_SYS_ADMIN %v in %q, want %v", got, c.Caps, tt.sysAdm)
			}
			if len(c.Caps) == 0 || kitConfineZero(c) {
				t.Errorf("the confinement changes nothing: %+v", c)
			}
		})
	}
}

// TestKitConfineBackend checks that privileged@1 and fuse@1 are claimed
// only when the check of the backend allows them.
func TestKitConfineBackend(t *testing.T) {
	for _, tt := range []struct{ typ, limited string }{
		{"privileged@1", LimitedKitPrivileged},
		{"fuse@1", LimitedKitFuse},
	} {
		t.Run(tt.typ, func(t *testing.T) {
			te := newTestEnv(t, withKitGrants)
			te.drv.mu.Lock()
			te.drv.check.Limited = append(te.drv.check.Limited, tt.limited)
			te.drv.mu.Unlock()
			// The manager can keep a check from before the change (the
			// warm-up at its start).
			te.mi.checkMu.Lock()
			clear(te.mi.checks)
			te.mi.checkMu.Unlock()

			// A required request is refused by name.
			required := writeRuntimeKitLayout(t, nil, kitCap(t, tt.typ, false))
			grantKit(te, required)
			e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "required", Kits: []kits.RefArgs{{Ref: required}}})), CodeInvalid, ReasonKitCapabilityUnsupported)
			if !strings.Contains(e.Message, tt.typ) {
				t.Errorf("message %q does not name %s", e.Message, tt.typ)
			}

			// An optional request is skipped, and the workload keeps the
			// default confinement.
			optional := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false), kitCap(t, tt.typ, true))
			_, _, kc := startKitBox(te, "optional", optional)
			if kc.Confine.Seccomp != guestproto.KitSeccompDefault || len(kc.Confine.Devices) != 0 || slices.Contains(kc.Confine.Caps, "CAP_SYS_ADMIN") {
				t.Errorf("confinement %+v", kc.Confine)
			}
			st, err := te.m.KitState("optional")
			if err != nil {
				t.Fatal(err)
			}
			skipped := len(st.Selections) == 1 && slices.ContainsFunc(st.Selections[0].Skipped, func(r spec.SelectionRecord) bool {
				return slices.ContainsFunc(r.Decisions, func(d spec.CapabilityDecision) bool { return strings.Contains(d.Message, tt.typ) })
			})
			if !skipped {
				t.Errorf("selections %+v", st.Selections)
			}
		})
	}

	// An unknown backend claims neither type.
	te := newTestEnv(t)
	sel, err := kits.NewSelector(nil)
	if err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Backend: "nosuch"}
	te.m.impl.backendKitClaims(context.Background(), sb, sel)
	for _, typ := range []string{spec.CapabilityPrivileged, kits.Namespace + "/fuse@1"} {
		if sel.Claimed[typ] {
			t.Errorf("%s is claimed for a backend that is not there", typ)
		}
	}
	// The backend of the test claims both.
	if sel, err = kits.NewSelector(nil); err != nil {
		t.Fatal(err)
	}
	sb.Backend = te.drv.Name()
	te.m.impl.backendKitClaims(context.Background(), sb, sel)
	for _, typ := range []string{spec.CapabilityPrivileged, kits.Namespace + "/fuse@1"} {
		if !sel.Claimed[typ] {
			t.Errorf("%s is not claimed for an available backend", typ)
		}
	}
}

// TestKitConfineNeedsGuest checks that a start stops before kit.start when
// the guest agent cannot confine the workload.
func TestKitConfineNeedsGuest(t *testing.T) {
	te := newTestEnv(t)
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false))
	sb := te.create(CreateRequest{Agent: "shell", Name: "old", Kits: []kits.RefArgs{{Ref: ref}}})
	var (
		mu  sync.Mutex
		ops []string
	)
	g := te.setKitGuest(sb.ID, func(op string) guestproto.Response {
		mu.Lock()
		ops = append(ops, op)
		mu.Unlock()
		return guestproto.Response{OK: true}
	})
	g.mu.Lock()
	g.features = slices.DeleteFunc(g.features, func(f string) bool { return f == guestproto.FeatureKitConfine })
	g.mu.Unlock()
	e := te.wantOpFailed(opOf(te.m.Start(bg, "old")).op, nil, CodeUnavailable, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "confine") {
		t.Errorf("message %q", e.Message)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(ops, guestproto.OpKitInstall) || slices.Contains(ops, guestproto.OpKitStart) {
		t.Errorf("the guest got %q; want kit.install and no kit.start", ops)
	}

	if err := checkKitConfine(context.Background(), nil, sb, &guestproto.KitConfig{}); err != nil {
		t.Errorf("a zero confinement: %v", err)
	}
}

// TestKitConfineZero checks the zero rule of a confinement.
func TestKitConfineZero(t *testing.T) {
	for _, tt := range []struct {
		c    guestproto.KitConfine
		zero bool
	}{
		{guestproto.KitConfine{}, true},
		{guestproto.KitConfine{Seccomp: guestproto.KitSeccompDefault, PIDNS: guestproto.KitPIDNSInitial}, true},
		{guestproto.KitConfine{Caps: []string{"CAP_CHOWN"}}, false},
		{guestproto.KitConfine{Seccomp: guestproto.KitSeccompOff}, false},
		{guestproto.KitConfine{PIDNS: guestproto.KitPIDNSChild}, false},
		{guestproto.KitConfine{Devices: []string{"/dev/fuse"}}, false},
	} {
		if got := kitConfineZero(tt.c); got != tt.zero {
			t.Errorf("kitConfineZero(%+v) = %v, want %v", tt.c, got, tt.zero)
		}
	}
}

// TestKitResources checks that resources@1 sets the resources of the
// sandbox at a create and a recreate, and that a value of the create
// request stays.
func TestKitResources(t *testing.T) {
	if goruntime.NumCPU() < 2 {
		t.Skip("the test needs a host with 2 CPUs")
	}
	te := newTestEnv(t)
	def, xerr := resolveResources(backend.Resources{}, te.m.impl.settings())
	if xerr != nil {
		t.Fatal(xerr)
	}
	ref := writeRuntimeKitLayout(t, nil, resourcesCap(t, spec.Resources{CPU: 1.5, Memory: "1g"}, false))
	sb := te.create(CreateRequest{Agent: "shell", Name: "res", Kits: []kits.RefArgs{{Ref: ref}}})
	if sb.Resources.CPUs != 2 || sb.Resources.MemoryBytes != 1<<30 || sb.Resources.DiskBytes != def.DiskBytes {
		t.Fatalf("resources %+v; want 2 CPUs, 1 GiB and the default disk", sb.Resources)
	}
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "res"))
	if got := te.drv.spec(sb.ID).Resources; got.CPUs != 2 || got.MemoryBytes != 1<<30 {
		t.Errorf("the backend got the resources %+v", got)
	}
	te.mustOp(te.m.Stop(bg, "res", time.Second))

	// A recreate with kits that ask for no resources gives back the
	// defaults.
	plain := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false))
	te.mustOp(te.m.Recreate(bg, "res", RecreateRequest{Kits: []kits.RefArgs{{Ref: plain}}}))
	if got := te.get("res").Resources; got.CPUs != def.CPUs || got.MemoryBytes != def.MemoryBytes {
		t.Errorf("resources after the recreate %+v, want the defaults %+v", got, def)
	}
	// A recreate with the resources again sets them again.
	te.mustOp(te.m.Recreate(bg, "res", RecreateRequest{Kits: []kits.RefArgs{{Ref: ref}}}))
	if got := te.get("res").Resources; got.CPUs != 2 || got.MemoryBytes != 1<<30 {
		t.Errorf("resources after the second recreate %+v", got)
	}

	// The values of the create request stay, with a warning.
	user := te.create(CreateRequest{Agent: "shell", Name: "user", Kits: []kits.RefArgs{{Ref: ref}},
		Resources: backend.Resources{CPUs: 1, MemoryBytes: 256 << 20}})
	if def.CPUs == 1 {
		// The request gives the default CPU count, so the kits set it.
		if user.Resources.CPUs != 2 {
			t.Errorf("CPUs %d, want 2", user.Resources.CPUs)
		}
	}
	if user.Resources.MemoryBytes != 256<<20 {
		t.Errorf("memory %d, want the memory of the create request", user.Resources.MemoryBytes)
	}
	if !slices.ContainsFunc(user.Warnings, func(w string) bool { return strings.Contains(w, "keeps the memory of its create request") }) {
		t.Errorf("warnings %q", user.Warnings)
	}
	// A small request gives at least the minimum memory.
	small := writeRuntimeKitLayout(t, nil, resourcesCap(t, spec.Resources{Memory: "1k"}, false))
	if got := te.create(CreateRequest{Agent: "shell", Name: "small", Kits: []kits.RefArgs{{Ref: small}}}).Resources; got.MemoryBytes != minMemory || got.CPUs != def.CPUs {
		t.Errorf("resources %+v, want %d bytes and the default CPUs", got, int64(minMemory))
	}
}

// TestKitResourcesUnmet checks a resources@1 request that the host
// cannot meet.
func TestKitResourcesUnmet(t *testing.T) {
	te := newTestEnv(t)
	def, xerr := resolveResources(backend.Resources{}, te.m.impl.settings())
	if xerr != nil {
		t.Fatal(xerr)
	}
	// The host has 1 GiB of memory in this test.
	setHostMemory(t, 1<<30)
	tooMany := spec.Resources{CPU: float64(goruntime.NumCPU() + 1)}
	gpu := spec.Resources{GPU: "nvidia"}
	tooMuchMemory := spec.Resources{Memory: "2g"}
	for i, r := range []spec.Resources{tooMany, gpu, tooMuchMemory} {
		// A required request stops the create.
		ref := writeRuntimeKitLayout(t, nil, resourcesCap(t, r, false))
		name := fmt.Sprintf("required%d", i)
		te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}})), CodeUnavailable, ReasonKitCapabilityUnsupported)
		if _, err := te.m.Get(bg, name); err == nil {
			t.Errorf("the sandbox %s is there after a failed create", name)
		}

		// An optional request gives a warning, and the sandbox keeps its
		// resources.
		ref = writeRuntimeKitLayout(t, nil, resourcesCap(t, r, true))
		sb := te.create(CreateRequest{Agent: "shell", Name: fmt.Sprintf("optional%d", i), Kits: []kits.RefArgs{{Ref: ref}}})
		if sb.Resources.CPUs != def.CPUs || sb.Resources.MemoryBytes != def.MemoryBytes {
			t.Errorf("resources %+v, want the defaults", sb.Resources)
		}
		if !slices.ContainsFunc(sb.Warnings, func(w string) bool { return strings.Contains(w, "cannot give") }) {
			t.Errorf("warnings %q", sb.Warnings)
		}
	}
	// A request for the memory of the host, or less, is met.
	ref := writeRuntimeKitLayout(t, nil, resourcesCap(t, spec.Resources{Memory: "1g"}, false))
	if got := te.create(CreateRequest{Agent: "shell", Name: "fits", Kits: []kits.RefArgs{{Ref: ref}}}).Resources; got.MemoryBytes != 1<<30 {
		t.Errorf("memory %d, want 1 GiB", got.MemoryBytes)
	}
	// When the memory of the host is not known, the daemon does not check
	// the memory.
	hostMemory = func() int64 { return 0 }
	ref = writeRuntimeKitLayout(t, nil, resourcesCap(t, tooMuchMemory, false))
	if got := te.create(CreateRequest{Agent: "shell", Name: "unknown", Kits: []kits.RefArgs{{Ref: ref}}}).Resources; got.MemoryBytes != 2<<30 {
		t.Errorf("memory %d, want 2 GiB", got.MemoryBytes)
	}
}

// TestKitResourcesRecreateFails checks that a recreate that fails before
// it records the new kits keeps the resources of the sandbox.
func TestKitResourcesRecreateFails(t *testing.T) {
	if goruntime.NumCPU() < 2 {
		t.Skip("the test needs a host with 2 CPUs")
	}
	te := newTestEnv(t)
	def, xerr := resolveResources(backend.Resources{}, te.m.impl.settings())
	if xerr != nil {
		t.Fatal(xerr)
	}
	plain := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false))
	sb := te.create(CreateRequest{Agent: "shell", Name: "res", Kits: []kits.RefArgs{{Ref: plain}}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "res"))

	// The stop of the running sandbox fails, so the recreate fails.
	ref := writeRuntimeKitLayout(t, nil, resourcesCap(t, spec.Resources{CPU: 1.5, Memory: "1g"}, false))
	te.drv.mu.Lock()
	te.drv.stopErrs = 1
	te.drv.mu.Unlock()
	te.wantFailed(opOf(te.m.Recreate(bg, "res", RecreateRequest{Kits: []kits.RefArgs{{Ref: ref}}})), CodeInternal, "")
	got := te.get("res")
	if got.State != StateRunning || got.Resources != sb.Resources || got.Resources.CPUs != def.CPUs || got.Resources.MemoryBytes != def.MemoryBytes {
		t.Fatalf("after the failed recreate: state %s, resources %+v, want %+v", got.State, got.Resources, sb.Resources)
	}
	saved, _, err := readState(te.paths.SandboxDataDir(sb.ID), sb.ID)
	if err != nil || saved.Resources != sb.Resources {
		t.Fatalf("state file: %+v, %v", saved, err)
	}

	// The same recreate works when the stop works.
	te.mustOp(te.m.Recreate(bg, "res", RecreateRequest{Kits: []kits.RefArgs{{Ref: ref}}}))
	if got := te.get("res").Resources; got.CPUs != 2 || got.MemoryBytes != 1<<30 {
		t.Errorf("resources after the recreate %+v", got)
	}
	if got := te.drv.spec(sb.ID).Resources; got.CPUs != 2 || got.MemoryBytes != 1<<30 {
		t.Errorf("the backend got the resources %+v", got)
	}
}

// TestKitResourceValues checks the rounding of a resources@1 request.
func TestKitResourceValues(t *testing.T) {
	for _, tt := range []struct {
		r    *kits.ResourceRequest
		cpus int
		mem  int64
	}{
		{nil, 0, 0},
		{&kits.ResourceRequest{}, 0, 0},
		{&kits.ResourceRequest{CPU: 0.1, MemoryBytes: 1}, 1, minMemory},
		{&kits.ResourceRequest{CPU: 2, MemoryBytes: 1 << 30}, 2, 1 << 30},
		{&kits.ResourceRequest{CPU: 2.01}, 3, 0},
		{&kits.ResourceRequest{CPU: -1, MemoryBytes: -1}, 0, 0},
		{&kits.ResourceRequest{CPU: 1e300}, 1<<31 - 1, 0},
	} {
		if got := kitCPUs(tt.r); got != tt.cpus {
			t.Errorf("kitCPUs(%+v) = %d, want %d", tt.r, got, tt.cpus)
		}
		if got := kitMemory(tt.r); got != tt.mem {
			t.Errorf("kitMemory(%+v) = %d, want %d", tt.r, got, tt.mem)
		}
	}
	plan := &kits.Plan{Capabilities: []kits.PlanCapability{
		{Type: "resources@1", Selected: true, Optional: true},
		{Type: "resources@1", Selected: false, Optional: false},
	}}
	if !kitTypeOptional(plan, "resources@1") {
		t.Error("a request that is optional is not optional")
	}
	plan.Capabilities = append(plan.Capabilities, kits.PlanCapability{Type: "resources@1", Selected: true})
	if kitTypeOptional(plan, "resources@1") || kitTypeOptional(nil, "resources@1") || kitTypeOptional(&kits.Plan{}, "resources@1") {
		t.Error("a request that is required is optional")
	}
}
