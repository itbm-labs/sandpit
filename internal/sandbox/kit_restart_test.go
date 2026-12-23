package sandbox

import (
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
)

// withRestartDelay sets kitRestartDelay for the test.
func withRestartDelay(t *testing.T, d time.Duration) {
	t.Helper()
	old := kitRestartDelay
	kitRestartDelay = d
	t.Cleanup(func() { kitRestartDelay = old })
}

// reopenWithGrants is reopen with the kit grants, as the daemon has them.
func (te *testEnv) reopenWithGrants() {
	te.t.Helper()
	if err := te.m.Close(); err != nil {
		te.t.Fatal(err)
	}
	o := te.options()
	withKitGrants(te, &o)
	te.open(o)
}

// restartKit writes and grants a kit with a startup hook, and with
// auto-restart@1 when auto is true.
func restartKit(te *testEnv, auto bool) string {
	te.t.Helper()
	caps := []spec.Capability{lifecycleCap(te.t, spec.Lifecycle{
		Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/true"}}},
	})}
	if auto {
		caps = append(caps, kitCap(te.t, "auto-restart@1", false))
	}
	ref := writeRuntimeKitLayout(te.t, nil, caps...)
	grantKit(te, ref)
	return ref
}

// TestKitAutoRestart checks that a new daemon starts a sandbox with
// auto-restart@1 that ran when the host stopped, and runs its startup
// hooks again. A sandbox that the user stopped, and a sandbox with no
// auto-restart@1, stay stopped.
func TestKitAutoRestart(t *testing.T) {
	withRestartDelay(t, 10*time.Millisecond)
	te := newTestEnv(t, withKitGrants)
	auto := restartKit(te, true)
	plain := restartKit(te, false)

	a, ga, _ := startKitBox(te, "auto", auto)
	p, _, _ := startKitBox(te, "plain", plain)
	s, _, _ := startKitBox(te, "stopped", auto)
	te.mustOp(te.m.Stop(bg, "stopped", time.Second))
	if n := len(ga.ops(guestproto.OpKitStart)); n != 1 {
		t.Fatalf("%d kit starts before the outage", n)
	}
	starts := te.drv.startCount(a.ID)

	// The host stops: the daemon and the helpers end.
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.drv.crash(a.ID)
	te.drv.crash(p.ID)
	te.reopenWithGrants()

	eventually(t, "the sandbox starts again", func() bool { return te.get("auto").State == StateRunning })
	if n := te.drv.startCount(a.ID); n != starts+1 {
		t.Errorf("%d starts after the outage, want %d", n, starts+1)
	}
	// The state is running before the kit steps of the start end.
	eventually(t, "the startup hooks run again", func() bool { return len(ga.ops(guestproto.OpKitStart)) == 2 })
	// Give a wrong start time to happen.
	time.Sleep(100 * time.Millisecond)
	for _, name := range []string{p.Name, s.Name} {
		if st := te.get(name).State; st != StateStopped {
			t.Errorf("sandbox %s is %s, want stopped", name, st)
		}
	}
	if te.drv.startCount(p.ID) != 1 || te.drv.startCount(s.ID) != 1 {
		t.Errorf("starts: plain %d, stopped %d", te.drv.startCount(p.ID), te.drv.startCount(s.ID))
	}

	// A sandbox whose helper still runs keeps running: no new start.
	starts = te.drv.startCount(a.ID)
	te.reopenWithGrants()
	eventually(t, "the sandbox runs", func() bool { return te.get("auto").State == StateRunning })
	time.Sleep(100 * time.Millisecond)
	if n := te.drv.startCount(a.ID); n != starts {
		t.Errorf("%d starts of a sandbox that ran, want %d", n, starts)
	}

	// The user stops the sandbox, then the host stops: it stays stopped.
	te.mustOp(te.m.Stop(bg, "auto", time.Second))
	te.reopenWithGrants()
	time.Sleep(100 * time.Millisecond)
	if st := te.get("auto").State; st != StateStopped {
		t.Errorf("a stopped sandbox is %s after a restart", st)
	}
}

// TestKitAutoRestartClose checks that a daemon that stops before the
// delay starts nothing, and that the next daemon starts the sandbox.
func TestKitAutoRestartClose(t *testing.T) {
	withRestartDelay(t, time.Hour)
	te := newTestEnv(t, withKitGrants)
	ref := restartKit(te, true)
	sb, _, _ := startKitBox(te, "auto", ref)
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.drv.crash(sb.ID)
	te.reopenWithGrants()
	if st := te.get("auto").State; st != StateStarting {
		t.Errorf("the sandbox is %s in the delay, want starting", st)
	}
	done := make(chan struct{})
	go func() {
		_ = te.m.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon waits for the delay of auto-restart@1")
	}
	if n := te.drv.startCount(sb.ID); n != 1 {
		t.Errorf("%d starts, want 1", n)
	}

	// The state file keeps the restart for the next daemon.
	withRestartDelay(t, 10*time.Millisecond)
	te.reopenWithGrants()
	eventually(t, "the next daemon starts the sandbox", func() bool { return te.get("auto").State == StateRunning })
	if n := te.drv.startCount(sb.ID); n != 2 {
		t.Errorf("%d starts, want 2", n)
	}
}

// TestKitAutoRestartStop checks that a stop by the user in the delay
// stops the restart, also for the next daemon.
func TestKitAutoRestartStop(t *testing.T) {
	withRestartDelay(t, time.Hour)
	te := newTestEnv(t, withKitGrants)
	ref := restartKit(te, true)
	sb, _, _ := startKitBox(te, "auto", ref)
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.drv.crash(sb.ID)
	te.reopenWithGrants()
	te.mustOp(te.m.Stop(bg, "auto", time.Second))
	if st := te.get("auto").State; st != StateStopped {
		t.Fatalf("the sandbox is %s after the stop, want stopped", st)
	}
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	withRestartDelay(t, 10*time.Millisecond)
	te.reopenWithGrants()
	time.Sleep(100 * time.Millisecond)
	if st := te.get("auto").State; st != StateStopped {
		t.Errorf("the sandbox is %s, want stopped", st)
	}
	if n := te.drv.startCount(sb.ID); n != 1 {
		t.Errorf("%d starts, want 1", n)
	}
}

// TestKitAutoRestartFailure checks that a start that fails leaves the
// error state, and that the daemon does not try again.
func TestKitAutoRestartFailure(t *testing.T) {
	withRestartDelay(t, 10*time.Millisecond)
	te := newTestEnv(t, withKitGrants)
	ref := restartKit(te, true)
	sb, _, _ := startKitBox(te, "auto", ref)
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.drv.crash(sb.ID)
	// The startup hooks fail at the next boot.
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	g.kit = func(op string) guestproto.Response {
		if op == guestproto.OpKitStart {
			return guestproto.Response{Error: "the startup hook failed"}
		}
		return guestproto.Response{OK: true}
	}
	g.mu.Unlock()
	te.reopenWithGrants()
	eventually(t, "the start fails", func() bool { return te.get("auto").State == StateError })
	time.Sleep(100 * time.Millisecond)
	if n := te.drv.startCount(sb.ID); n != 2 {
		t.Errorf("%d starts, want 2", n)
	}
}

// TestKitAutoRestartOrg checks that a start that the organisation policy
// refuses, before the start changes the state, leaves the error state and
// not the state starting.
func TestKitAutoRestartOrg(t *testing.T) {
	withRestartDelay(t, 10*time.Millisecond)
	var org orgLimits
	te := newTestEnv(t, withKitGrants, withOrg(&org))
	ref := restartKit(te, true)
	sb, _, _ := startKitBox(te, "auto", ref)
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.drv.crash(sb.ID)
	org.set(orgpolicy.ConstraintsFor(nil, orgpolicy.Status{State: orgpolicy.StateExpired, Error: "the bundle expired"}))
	o := te.options()
	withKitGrants(te, &o)
	withOrg(&org)(te, &o)
	te.open(o)
	eventually(t, "the start fails", func() bool { return te.get("auto").State == StateError })
	if got := te.get("auto"); !strings.Contains(got.Error, "expired") {
		t.Errorf("error %q, want the error of the organisation policy", got.Error)
	}
	if n := te.drv.startCount(sb.ID); n != 1 {
		t.Errorf("%d starts, want 1", n)
	}
}
