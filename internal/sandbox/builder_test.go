package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// testLease returns the lease ID number n.
func testLease(n int) string { return strings.Repeat("0", 31) + string(rune('0'+n)) }

// builderReq returns the request of a build with the lease number n.
func (te *testEnv) builderReq(n int) CreateRequest {
	return CreateRequest{Template: "oci-layout:" + te.layout + ":shell",
		Builder: &BuilderRequest{Cache: "docker", Lease: testLease(n), LeaseTime: 30 * time.Second}}
}

// builder starts a build with the lease number n.
func (te *testEnv) builder(n int) *Sandbox {
	te.t.Helper()
	return te.create(te.builderReq(n))
}

// endBuild releases a builder and waits for the end of the operation.
func (te *testEnv) endBuild(sb *Sandbox, n int) {
	te.t.Helper()
	te.mustOp(te.m.ReleaseBuilder(sb.ID, testLease(n), false))
}

// has tells if the manager has the sandbox.
func (te *testEnv) has(id string) bool {
	_, err := te.m.Get(context.Background(), id)
	return err == nil
}

// TestBuilderKeepsCache checks the life of a builder with a cache: the next
// build gets the same sandbox with its disk.
func TestBuilderKeepsCache(t *testing.T) {
	te := newTestEnv(t)
	sb := te.builder(1)
	if !strings.HasPrefix(sb.Name, BuilderNamePrefix) || sb.State != StateRunning || sb.Mode != ModeMountless {
		t.Fatalf("builder %+v", sb)
	}
	if b := sb.Builder; b == nil || !b.InUse || b.Cache != "docker" || b.UsedAt.IsZero() {
		t.Fatalf("builder info %+v", sb.Builder)
	}
	if !sb.NoCredentials || !sb.NoMCP || len(sb.Services) != 0 {
		t.Errorf("a builder has credentials: %+v", sb)
	}
	if want := int64(1<<30) + config.DefaultBuildCacheSize; sb.Resources.DiskBytes != want {
		t.Errorf("disk limit %d, want %d", sb.Resources.DiskBytes, want)
	}
	if g := te.drv.spec(sb.ID).Guest; g.AgentAutostart || g.Env["BROWSER"] != "" {
		t.Errorf("the guest config of a builder: autostart %v, BROWSER %q", g.AgentAutostart, g.Env["BROWSER"])
	}
	if err := te.m.RenewLease(sb.ID, testLease(1)); err != nil {
		t.Fatal(err)
	}
	wantCode(t, te.m.RenewLease(sb.ID, testLease(2)), CodeConflict)

	te.endBuild(sb, 1)
	idle := te.get(sb.ID)
	if idle.State != StateStopped || idle.Builder == nil || idle.Builder.InUse || idle.Builder.Lease != "" {
		t.Fatalf("after the build: %s %+v", idle.State, idle.Builder)
	}
	te.drv.mu.Lock()
	last := te.drv.stopTimeouts[len(te.drv.stopTimeouts)-1]
	te.drv.mu.Unlock()
	if last != builderStopTimeout {
		t.Errorf("stop timeout %s: the Docker Engine cannot write its data", last)
	}
	wantCode(t, te.m.RenewLease(sb.ID, testLease(1)), CodeConflict)
	if _, err := te.m.ReleaseBuilder(sb.ID, testLease(1), false); err == nil {
		t.Error("a second release worked")
	}
	if _, err := te.m.Start(context.Background(), sb.ID); err == nil {
		t.Error("a user can start an idle builder")
	}

	again := te.builder(2)
	if again.ID != sb.ID || again.State != StateRunning || !again.Builder.InUse {
		t.Fatalf("the second build got %s (%s), want %s", again.ID, again.State, sb.ID)
	}
	if n := te.drv.startCount(sb.ID); n != 2 {
		t.Errorf("%d starts, want 2", n)
	}
	te.endBuild(again, 2)
}

// TestBuilderAtTheSameTime checks that a build never shares its builder: the
// second one gets a temporary builder, which goes at its end.
func TestBuilderAtTheSameTime(t *testing.T) {
	te := newTestEnv(t)
	a := te.builder(1)
	b := te.builder(2)
	if a.ID == b.ID {
		t.Fatal("two builds share a builder")
	}
	if b.Builder.Cache != "" || !b.Builder.InUse {
		t.Errorf("the second builder %+v, want a temporary builder", b.Builder)
	}
	te.endBuild(b, 2)
	if te.has(b.ID) {
		t.Error("the temporary builder stays")
	}
	te.endBuild(a, 1)
	if !te.has(a.ID) {
		t.Error("the builder with the cache is gone")
	}
}

// TestBuilderTakenBeforeStop checks a build that starts just after the end
// of another build: it takes the builder, and the stop of the first build
// does not end it.
func TestBuilderTakenBeforeStop(t *testing.T) {
	te := newTestEnv(t)
	hold := make(chan struct{})
	te.mi.opHook = func(kind, _, _ string) {
		if kind == OpBuilderRelease {
			<-hold
		}
	}
	a := te.builder(1)
	op, err := te.m.ReleaseBuilder(a.ID, testLease(1), false)
	if err != nil {
		t.Fatal(err)
	}
	b := te.builder(2)
	close(hold)
	if o := te.wait(op); o.State != OpSucceeded {
		t.Errorf("the release: %+v", o.Err)
	}
	if got := te.get(b.ID); b.ID != a.ID || got.State != StateRunning || !got.Builder.InUse {
		t.Errorf("the builder of the second build: %s %s %+v, want %s to run", b.ID, got.State, got.Builder, a.ID)
	}
}

// TestBuilderNoCache checks a build with no cache, by the request and by the
// setting.
func TestBuilderNoCache(t *testing.T) {
	te := newTestEnv(t)
	req := te.builderReq(1)
	req.Builder.Cache = ""
	sb := te.create(req)
	if sb.Resources.DiskBytes != 1<<30 {
		t.Errorf("disk limit %d", sb.Resources.DiskBytes)
	}
	te.endBuild(sb, 1)
	if te.has(sb.ID) {
		t.Error("a builder with no cache stays")
	}
	te.setSettings(func(s *config.Settings) { s.Templates.BuildCacheSize = 0 })
	sb = te.builder(2)
	if sb.Builder.Cache != "" {
		t.Errorf("cache %q with templates.build_cache_size 0", sb.Builder.Cache)
	}
	te.endBuild(sb, 2)
	if te.has(sb.ID) {
		t.Error("a builder stays with templates.build_cache_size 0")
	}
}

// TestBuilderLeaseEnds checks that the manager ends the build of a client
// that stopped with no release (a closed terminal, SIGKILL).
func TestBuilderLeaseEnds(t *testing.T) {
	// A busy computer can stop the test for longer than the lease, so that
	// the client of the test renews it too late. The test then tries again
	// with a longer lease.
	for lease := 600 * time.Millisecond; !checkLeaseEnds(t, lease); lease *= 4 {
		if lease > 5*time.Second {
			t.Fatalf("the test cannot renew a lease of %v in time", lease)
		}
	}
}

// checkLeaseEnds is TestBuilderLeaseEnds with one lease time. It returns
// false when it renewed the lease too late.
func checkLeaseEnds(t *testing.T, lease time.Duration) bool {
	te := newTestEnv(t)
	kept := te.builder(1)
	temp := te.builder(2)
	// The short lease starts at the next renewal: a create can take longer.
	te.mi.mu.Lock()
	te.mi.leaseSecond = lease / 30
	te.mi.mu.Unlock()
	if err := te.m.RenewLease(temp.ID, testLease(2)); err != nil {
		t.Fatalf("renew: %v", err)
	}
	// The renewals of the first client keep its builder. renewed is a time
	// before the last one.
	renewed := time.Now()
	late := func() bool { return time.Since(renewed) >= lease }
	for start := time.Now(); te.has(temp.ID) || time.Since(start) < 2*lease; time.Sleep(50 * time.Millisecond) {
		now := time.Now()
		if err := te.m.RenewLease(kept.ID, testLease(1)); err != nil {
			if late() {
				return false
			}
			t.Fatalf("renew: %v", err)
		}
		renewed = now
		if time.Since(start) > 30*time.Second {
			t.Fatal("the builder of a client that stopped stays")
		}
	}
	if sb := te.get(kept.ID); sb.State != StateRunning {
		if late() {
			return false
		}
		t.Errorf("the builder of a client that renews its lease is %s", sb.State)
	}
	eventually(t, "the stop of the builder with a cache", func() bool {
		sb := te.get(kept.ID)
		return sb.State == StateStopped && !sb.Builder.InUse
	})
	return true
}

// TestBuilderLeaseEndsInCreate checks that the end of the lease also stops a
// create that runs.
func TestBuilderLeaseEndsInCreate(t *testing.T) {
	te := newTestEnv(t)
	te.mi.mu.Lock()
	te.mi.leaseSecond = time.Millisecond
	te.mi.mu.Unlock()
	te.drv.mu.Lock()
	te.drv.startDelay = 300 * time.Millisecond
	te.drv.mu.Unlock()
	req := te.builderReq(1)
	req.Builder.Cache = ""
	op, err := te.m.Create(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	te.wait(op)
	eventually(t, "the remove of the builder", func() bool { return !te.has(op.Target) })
}

// TestBuilderAfterRestart checks the builders after a restart of the daemon:
// a lease goes on, and an idle builder that ran stops.
func TestBuilderAfterRestart(t *testing.T) {
	te := newTestEnv(t)
	used := te.builder(1)
	te.reopen()
	if sb := te.get(used.ID); !sb.Builder.InUse || sb.State != StateRunning {
		t.Fatalf("after a restart: %s %+v", sb.State, sb.Builder)
	}
	if err := te.m.RenewLease(used.ID, testLease(1)); err != nil {
		t.Fatalf("renew after a restart: %v", err)
	}
	te.mi.mu.Lock()
	timer := te.mi.byID[used.ID].leaseTimer
	te.mi.mu.Unlock()
	if timer == nil {
		t.Error("no lease timer after a restart")
	}
	// The daemon stops between the release and the stop of the builder.
	te.mi.opHook = func(kind, _, _ string) {
		if kind == OpBuilderRelease {
			<-te.mi.ctx.Done()
		}
	}
	if _, err := te.m.ReleaseBuilder(used.ID, testLease(1), false); err != nil {
		t.Fatal(err)
	}
	te.reopen()
	eventually(t, "the stop of the idle builder", func() bool { return te.get(used.ID).State == StateStopped })
}

// TestBuilderKeep checks a release that keeps the builder as a sandbox.
func TestBuilderKeep(t *testing.T) {
	te := newTestEnv(t)
	req := te.builderReq(1)
	req.Builder.LocalImages = true
	sb := te.create(req)
	var gsb *gateway.Sandbox
	eventually(t, "the gateway sandbox", func() bool { gsb = te.gw.sandbox(sb.ID); return gsb != nil })
	if !gsb.LocalImages() {
		t.Error("the builder does not get the images of the host")
	}
	o := te.mustOp(te.m.ReleaseBuilder(sb.ID, testLease(1), true))
	if gsb.LocalImages() {
		t.Error("the kept sandbox still gets the images of the host")
	}
	if o.Sandbox == nil || o.Sandbox.Builder != nil {
		t.Errorf("the operation shows %+v", o.Sandbox)
	}
	if got := te.get(sb.ID); got.Builder != nil || got.State != StateRunning {
		t.Errorf("the kept sandbox: %s %+v", got.State, got.Builder)
	}
	if next := te.builder(2); next.ID == sb.ID {
		t.Error("a build uses a sandbox that the user kept")
	}
}

// TestBuilderReleaseRace checks the end of the lease time at the same time
// as a release with keep: one of them ends the lease, and a sandbox that the
// user kept stays.
func TestBuilderReleaseRace(t *testing.T) {
	te := newTestEnv(t)
	for i := range 30 {
		sb := te.builder(1)
		e, xerr := te.mi.lookup(sb.ID)
		if xerr != nil {
			t.Fatal(xerr)
		}
		var wg sync.WaitGroup
		var op *Operation
		wg.Go(func() { op, _ = te.m.ReleaseBuilder(sb.ID, testLease(1), true) })
		wg.Go(func() {
			for range i {
				goruntime.Gosched()
			}
			_, _ = te.mi.releaseEntry(e, testLease(1), false)
		})
		wg.Wait()
		if op == nil {
			continue
		}
		if o := te.wait(op); o.State == OpSucceeded {
			if got := te.get(sb.ID); got.Builder != nil || got.State != StateRunning {
				t.Fatalf("the kept sandbox: %s %+v", got.State, got.Builder)
			}
		}
	}
}

// TestBuilderTemplateChange checks that a build does not use a builder of an
// old version of the template.
func TestBuilderTemplateChange(t *testing.T) {
	te := newTestEnv(t)
	old := te.builder(1)
	te.endBuild(old, 1)
	moveShellTag(t, te)
	if _, err := te.tpl.Pull(context.Background(), "oci-layout:"+te.layout+":shell", nil); err != nil {
		t.Fatal(err)
	}
	sb := te.builder(2)
	if sb.ID == old.ID || sb.Template.Digest == old.Template.Digest {
		t.Error("the build uses the builder of the old template")
	}
	if sb.Builder.Cache != "docker" {
		t.Errorf("the new builder %+v", sb.Builder)
	}
	eventually(t, "the remove of the old builder", func() bool { return !te.has(old.ID) })
}

// TestBuilderLost checks a kept builder that does not start: it goes, and
// the error tells the client to try again.
func TestBuilderLost(t *testing.T) {
	te := newTestEnv(t)
	sb := te.builder(1)
	te.endBuild(sb, 1)
	te.drv.mu.Lock()
	te.drv.startErr = errors.New("the disk image is damaged")
	te.drv.mu.Unlock()
	op, err := te.m.Create(context.Background(), te.builderReq(2))
	if err != nil {
		t.Fatal(err)
	}
	o := te.wait(op)
	if o.State != OpFailed || o.Err.Reason != ReasonBuilderLost {
		t.Fatalf("operation %s %+v, want the reason %s", o.State, o.Err, ReasonBuilderLost)
	}
	if te.has(sb.ID) {
		t.Error("the damaged builder stays")
	}
	te.drv.mu.Lock()
	te.drv.startErr = nil
	te.drv.mu.Unlock()
	if next := te.builder(3); next.ID == sb.ID || next.State != StateRunning {
		t.Errorf("the next build got %+v", next)
	}
}

// TestBuildCacheLimit checks that the builders with the oldest use go when
// the cache is larger than its limit.
func TestBuildCacheLimit(t *testing.T) {
	te := newTestEnv(t)
	var ids []string
	for i, key := range []string{"a", "b", "c"} {
		req := te.builderReq(i + 1)
		req.Builder.Cache = key
		sb := te.create(req)
		if sb.Builder.CacheLimit != te.mi.settings().BuildCacheMaxBytes() || sb.Builder.CacheLimit <= 0 {
			t.Errorf("cache limit %d", sb.Builder.CacheLimit)
		}
		te.drv.setUsage(sb.ID, 400<<20)
		te.endBuild(sb, i+1)
		ids = append(ids, sb.ID)
		time.Sleep(5 * time.Millisecond) // another UsedAt
	}
	if n := te.m.BuildCacheUsage(context.Background()); n != 1200<<20 {
		t.Errorf("build cache usage %d", n)
	}
	if _, list := te.m.DiskUsage(context.Background()); len(list) != 0 {
		t.Errorf("DiskUsage counts the builders: %+v", list)
	}
	te.mi.trimBuildCache()
	for _, id := range ids {
		if !te.has(id) {
			t.Fatal("a builder is gone below the limit")
		}
	}
	te.setSettings(func(s *config.Settings) { s.Templates.BuildCacheSize = 1 << 30 })
	te.mi.trimBuildCache()
	eventually(t, "the remove of the oldest builder", func() bool { return !te.has(ids[0]) })
	if !te.has(ids[1]) || !te.has(ids[2]) {
		t.Error("the trim removed too much")
	}
}

// TestBuildCacheCount checks that the builders of old projects go also when
// the cache is not large.
func TestBuildCacheCount(t *testing.T) {
	te := newTestEnv(t)
	var ids []string
	for i := range maxKeptBuilders + 1 {
		req := te.builderReq(1)
		req.Builder.Cache = fmt.Sprintf("docker-%d", i)
		sb := te.create(req)
		te.endBuild(sb, 1)
		ids = append(ids, sb.ID)
		time.Sleep(2 * time.Millisecond) // another UsedAt
	}
	eventually(t, "the remove of the oldest builder", func() bool { return !te.has(ids[0]) })
	te.mi.trimBuildCache()
	for _, id := range ids[1:] {
		if !te.has(id) {
			t.Error("the trim removed too much")
		}
	}
}

// TestPruneBuildCache checks PruneBuildCache and the remove of a template
// that only the build cache uses.
func TestPruneBuildCache(t *testing.T) {
	te := newTestEnv(t)
	idle := te.builder(1)
	te.drv.setUsage(idle.ID, 300<<20)
	te.endBuild(idle, 1)
	req := te.builderReq(2)
	req.Builder.Cache = "other"
	used := te.create(req)
	p, err := te.m.PruneBuildCache(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.Removed != 1 || p.FreedBytes != 300<<20 || p.InUse != 1 {
		t.Errorf("prune: %+v", p)
	}
	if te.has(idle.ID) || !te.has(used.ID) {
		t.Errorf("after the prune: idle %v, used %v", te.has(idle.ID), te.has(used.ID))
	}
	ref := "oci-layout:" + te.layout + ":shell"
	wantCode(t, te.m.RemoveTemplate(ref), CodeConflict)
	te.endBuild(used, 2)
	if err := te.m.RemoveTemplate(ref); err != nil {
		t.Errorf("the build cache holds the template: %v", err)
	}
	if te.has(used.ID) {
		t.Error("the builder of a removed template stays")
	}
}

// TestBuilderPrivate checks that the lease ID is not in an answer that a
// client can read.
func TestBuilderPrivate(t *testing.T) {
	te := newTestEnv(t)
	op := te.mustOp(te.m.Create(context.Background(), te.builderReq(1)))
	b, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), testLease(1)) {
		t.Errorf("the operation shows the lease: %s", b)
	}
	if op.Sandbox.Builder == nil || !op.Sandbox.Builder.InUse {
		t.Errorf("the operation shows no builder: %+v", op.Sandbox.Builder)
	}
}

// TestBuilderRefusals checks the create requests that a builder does not
// accept.
func TestBuilderRefusals(t *testing.T) {
	te := newTestEnv(t)
	for name, f := range map[string]func(*CreateRequest){
		"name":        func(r *CreateRequest) { r.Name = "mine" },
		"agent":       func(r *CreateRequest) { r.Agent = "claude" },
		"workspace":   func(r *CreateRequest) { r.Workspace = workspaceDir(t, "ws") },
		"mount":       func(r *CreateRequest) { r.Mounts = []backend.Mount{{Source: "/etc", Destination: "/etc"}} },
		"port":        func(r *CreateRequest) { r.Ports = []portfwd.Mapping{{GuestPort: 80}} },
		"env":         func(r *CreateRequest) { r.Env = map[string]string{"A": "b"} },
		"label":       func(r *CreateRequest) { r.Labels = map[string]string{"a": "b"} },
		"allow":       func(r *CreateRequest) { r.AllowNetwork = []string{"example.com"} },
		"restart":     func(r *CreateRequest) { r.RestartPolicy = RestartUnlessStopped },
		"idle":        func(r *CreateRequest) { r.IdleTimeout = time.Hour },
		"auto remove": func(r *CreateRequest) { r.AutoRemove = true },
		"bad cache":   func(r *CreateRequest) { r.Builder.Cache = "../x" },
		"no lease":    func(r *CreateRequest) { r.Builder.Lease = "" },
		"bad lease":   func(r *CreateRequest) { r.Builder.Lease = strings.Repeat("Z", 32) },
		"short lease": func(r *CreateRequest) { r.Builder.LeaseTime = time.Second },
		"long lease":  func(r *CreateRequest) { r.Builder.LeaseTime = 2 * time.Hour },
	} {
		req := te.builderReq(1)
		f(&req)
		_, err := te.m.Create(context.Background(), req)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		wantCode(t, err, CodeInvalid)
	}
	// An ordinary create does not get a builder by its name.
	sb := te.builder(1)
	_, err := te.m.Create(context.Background(), CreateRequest{Agent: "shell", Name: sb.Name})
	wantCode(t, err, CodeConflict)
	remove := true
	_, err = te.m.Update(context.Background(), sb.ID, UpdateRequest{AutoRemove: &remove})
	wantCode(t, err, CodeConflict)
}

// TestCheckBuilderState checks the builder fields of a state file.
func TestCheckBuilderState(t *testing.T) {
	good := BuilderInfo{Cache: "docker", InUse: true, Lease: testLease(1), LeaseSeconds: 60}
	if err := checkBuilderState(&Sandbox{Mode: ModeMountless, Builder: &good}); err != nil {
		t.Errorf("a good builder: %v", err)
	}
	for name, f := range map[string]func(*Sandbox){
		"mode":            func(s *Sandbox) { s.Mode = ModeDirect },
		"helper":          func(s *Sandbox) { s.Helper = &HelperInfo{} },
		"cache":           func(s *Sandbox) { s.Builder.Cache = "A b" },
		"lease":           func(s *Sandbox) { s.Builder.Lease = "x" },
		"use with none":   func(s *Sandbox) { s.Builder.Lease = "" },
		"lease and idle":  func(s *Sandbox) { s.Builder.InUse = false },
		"lease time":      func(s *Sandbox) { s.Builder.LeaseSeconds = 0 },
		"long lease time": func(s *Sandbox) { s.Builder.LeaseSeconds = 1 << 40 },
	} {
		b := good
		sb := &Sandbox{Mode: ModeMountless, Builder: &b}
		f(sb)
		if checkBuilderState(sb) == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
