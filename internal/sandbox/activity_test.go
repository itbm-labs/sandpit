package sandbox

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

func TestWorked(t *testing.T) {
	t0 := time.Now()
	const sec = int64(time.Second)
	at := func(s, cpu, net, output int64, hasOutput bool) useSample {
		return useSample{at: t0.Add(time.Duration(s) * time.Second), cpu: cpu, net: net, output: output, hasOutput: hasOutput}
	}
	guest := func(s useSample) useSample {
		s.guestCPU = true
		return s
	}
	for _, tc := range []struct {
		name string
		a, b useSample
		want bool
	}{
		{"no sample before", useSample{}, at(10, sec, 0, 0, true), false},
		{"nothing to measure", at(0, 0, 0, 0, false), at(10, 0, 0, 0, false), true},
		{"waits", at(0, sec, 100, 50, true), at(10, sec+sec/2, 5000, 600, true), false},
		{"cpu", at(0, sec, 0, 0, true), at(10, 2*sec, 0, 0, true), true},
		{"network", at(0, sec, 0, 0, true), at(10, sec, 5120, 0, true), true},
		{"output", at(0, sec, 0, 0, true), at(10, sec, 0, 640, true), true},
		{"output with an old guest", at(0, sec, 0, 0, false), at(10, sec, 0, 640, false), false},
		{"no CPU time", at(0, 0, 0, 0, true), at(10, 0, 0, 10, true), true},
		{"no CPU time now", at(0, sec, 0, 0, true), at(10, 0, 0, 0, true), true},
		{"CPU time of the guest after that of the helper", at(0, sec, 0, 0, true), guest(at(10, sec, 0, 0, true)), true},
		{"waits, CPU time of the guest", guest(at(0, sec, 0, 0, true)), guest(at(10, sec, 0, 0, true)), false},
		{"works, CPU time of the guest", guest(at(0, sec, 0, 0, true)), guest(at(10, 2*sec, 0, 0, true)), true},
		{"the same time", at(0, sec, 0, 0, true), at(0, 9*sec, 9e6, 0, true), false},
	} {
		if got := worked(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestShortDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Minute: "30m", time.Hour: "1h", 90 * time.Minute: "1h30m", 10 * time.Minute: "10m", 2*time.Minute + 30*time.Second: "2m30s",
		time.Hour + 10*time.Second: "1h0m10s", 40 * time.Second: "40s", 0: "0s", 50 * time.Millisecond: "50ms",
	} {
		if got := shortDuration(d); got != want {
			t.Errorf("%d: %q, want %q", d, got, want)
		}
	}
}

// fakeWork is the work in the sandboxes of the fake driver, which its helper
// measures.
type fakeWork struct {
	cpu atomic.Int64
	do  atomic.Pointer[func()]
}

// set gives the work that is done before each measurement. nil ends the work.
// So each measurement finds work, also when a busy computer stops the test
// for a long time.
func (w *fakeWork) set(do func()) {
	if do == nil {
		w.do.Store(nil)
		return
	}
	w.do.Store(&do)
}

// useCPU uses much more CPU time than the smallest use (minUseCPU).
func (w *fakeWork) useCPU() { w.cpu.Add(int64(time.Minute)) }

// fakeStats gives the helper of the fake driver a CPU counter.
func fakeStats(te *testEnv) *fakeWork {
	w := &fakeWork{}
	w.cpu.Store(1)
	te.drv.mu.Lock()
	te.drv.control = func(_ string, req helperproto.ControlRequest) helperproto.ControlResponse {
		if do := w.do.Load(); do != nil {
			(*do)()
		}
		return helperproto.ControlResponse{OK: req.Op == helperproto.OpStats, CPUNanos: w.cpu.Load(), CPUSource: helperproto.CPUSourceCgroup}
	}
	te.drv.mu.Unlock()
	return w
}

// withUseInterval makes a manager that measures the use each 20 ms.
func withUseInterval(te *testEnv, _ *Options) { te.useInterval = 20 * time.Millisecond }

// setIdle sets an idle timeout that is too short for a user.
func (te *testEnv) setIdle(key string, d time.Duration) {
	te.t.Helper()
	e, xerr := te.mi.lookup(key)
	if xerr != nil {
		te.t.Fatal(xerr)
	}
	te.mi.update(e, func(s *Sandbox) { s.IdleTimeout = d })
}

// TestIdleTimeout checks that the daemon stops a sandbox that nobody uses,
// and that each kind of use keeps it running.
func TestIdleTimeout(t *testing.T) {
	const idle = 150 * time.Millisecond
	te := newTestEnv(t, withUseInterval)
	work := fakeStats(te)
	start := func(name string) *Sandbox {
		sb := te.create(CreateRequest{Name: name, Agent: "shell", Workspace: workspaceDir(t, name), Start: true})
		eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
		if sb.LastUsedAt.IsZero() || sb.StopReason != "" {
			t.Fatalf("last use %v, stop reason %q after the start", sb.LastUsedAt, sb.StopReason)
		}
		return sb
	}
	stopped := func(sb *Sandbox) {
		t.Helper()
		eventually(t, "the idle stop", func() bool { return te.get(sb.ID).State == StateStopped })
		got := te.get(sb.ID)
		if got.StopReason != StopReasonIdleTimeout || !strings.Contains(got.Error, "nobody used it for 150ms") || !strings.Contains(got.Error, "sandpit start "+sb.Name) {
			t.Errorf("stop reason %q, %q", got.StopReason, got.Error)
		}
		if got.KeepRunning {
			t.Error("the restart policy would start an idle sandbox again")
		}
	}
	runs := func(what string, sb *Sandbox) {
		t.Helper()
		time.Sleep(3 * idle)
		if got := te.get(sb.ID); got.State != StateRunning {
			t.Fatalf("%s: the sandbox is %s: %s", what, got.State, got.Error)
		}
	}

	// Off by default.
	sb := start("plain")
	runs("no idle timeout", sb)
	te.setIdle(sb.ID, idle)
	stopped(sb)

	// The CPU time.
	sb = start("cpu")
	work.set(work.useCPU)
	te.setIdle(sb.ID, idle)
	runs("an agent that works", sb)
	work.set(nil)
	stopped(sb)

	// The network.
	sb = start("net")
	e, _ := te.mi.lookup(sb.ID)
	te.mi.mu.Lock()
	traffic := e.rt.gsb.Traffic
	te.mi.mu.Unlock()
	work.set(func() { traffic.Add(100_000, 20_000) })
	te.setIdle(sb.ID, idle)
	runs("a download", sb)
	if got := te.get(sb.ID); got.NetReceived <= 0 || got.NetSent*5 != got.NetReceived {
		t.Errorf("network: %d received, %d sent", got.NetReceived, got.NetSent)
	}
	work.set(nil)
	stopped(sb)

	// An attached client.
	sb = start("attach")
	x, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"sleep", "100"}, Detach: true})
	if err != nil {
		t.Fatal(err)
	}
	c, err := te.m.Attach(bg, x.ID)
	if err != nil {
		t.Fatal(err)
	}
	te.setIdle(sb.ID, idle)
	runs("an attached client", sb)
	c.Close()
	c.Close()
	stopped(sb)

	// A connection to a published port.
	sb = start("port")
	te.drv.guest(sb.ID).setForward([]string{guestproto.FeaturePortForward}, nil)
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	st := te.publishFree(sb.ID, 8080)
	pc := dialHost(t, st.HostAddr())
	defer pc.Close()
	e, _ = te.mi.lookup(sb.ID)
	eventually(t, "the connection of the port", func() bool {
		rt, xerr := te.mi.guestRuntime(e)
		return xerr == nil && rt.portsInUse()
	})
	te.setIdle(sb.ID, idle)
	runs("an open connection to a port", sb)
	pc.Close()
	stopped(sb)
}

// The helpers of some backends cannot measure the CPU time. Then the CPU time
// of the guest counts, and a sandbox whose guest does not tell it stays.
func TestIdleTimeoutGuestCPU(t *testing.T) {
	const idle = 150 * time.Millisecond
	te := newTestEnv(t, withUseInterval)
	te.drv.mu.Lock()
	var g atomic.Pointer[fakeGuest] // the guest, while it works
	var slow atomic.Int64           // the helper does not answer before this time
	te.drv.control = func(string, helperproto.ControlRequest) helperproto.ControlResponse {
		time.Sleep(time.Until(time.Unix(0, slow.Load())))
		// The daemon asks the guest after the helper.
		if g := g.Load(); g != nil {
			g.cpu.Add(int64(time.Minute))
		}
		return helperproto.ControlResponse{OK: true}
	}
	te.drv.mu.Unlock()
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Start: true})
	guest := te.drv.guest(sb.ID)
	guest.cpu.Store(1)
	g.Store(guest)
	te.setIdle(sb.ID, idle)
	runs := func(what string) {
		t.Helper()
		time.Sleep(3 * idle)
		if got := te.get(sb.ID); got.State != StateRunning {
			t.Fatalf("%s: the sandbox is %s: %s", what, got.State, got.Error)
		}
	}
	runs("a quiet task that works")
	g.Store(nil)
	eventually(t, "the idle stop", func() bool { return te.get(sb.ID).State == StateStopped })
	if got := te.get(sb.ID); got.StopReason != StopReasonIdleTimeout {
		t.Errorf("stop reason %q, %q", got.StopReason, got.Error)
	}

	// An older guest, and a value that cannot be real. The first measurement of
	// the run ends after the idle timeout, as on a busy computer: it alone
	// cannot stop the sandbox.
	for _, cpu := range []int64{0, -1, maxCPUUsage + 1} {
		guest.cpu.Store(cpu)
		slow.Store(time.Now().Add(2 * idle).UnixNano())
		te.mustOp(te.m.Start(bg, sb.ID))
		runs("a sandbox with no CPU time")
		te.mustOp(te.m.Stop(bg, sb.ID, 0))
	}
}

// TestUseIntervalAfterLate checks that the measurement after a late one does
// not come at once. Two measurements at the same time cannot tell that the
// sandbox works, and the idle timeout would stop it.
func TestUseIntervalAfterLate(t *testing.T) {
	const interval = 100 * time.Millisecond
	te := newTestEnv(t, func(te *testEnv, _ *Options) { te.useInterval = interval })
	te.mi.diskInterval = time.Hour // the scan of the disk asks the helper too
	var n atomic.Int64
	var end time.Time // of the late measurement
	next := make(chan time.Duration, 1)
	te.drv.mu.Lock()
	te.drv.control = func(_ string, req helperproto.ControlRequest) helperproto.ControlResponse {
		if req.Op == helperproto.OpStats {
			switch n.Add(1) {
			case 1:
				time.Sleep(3 * interval)
				end = time.Now()
			case 2:
				next <- time.Since(end)
			}
		}
		return helperproto.ControlResponse{OK: true}
	}
	te.drv.mu.Unlock()
	// create would ask the helper too.
	te.mustOp(te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Start: true}))
	if d := <-next; d < interval/2 {
		t.Errorf("the next measurement came %v after a late one, want about %v", d, interval)
	}
}

// TestLastUsed checks that the last use survives the daemon, and that a
// restart of the daemon starts the idle time again.
func TestLastUsed(t *testing.T) {
	te := newTestEnv(t, withUseInterval)
	var samples atomic.Int64
	te.drv.mu.Lock()
	te.drv.control = func(_ string, req helperproto.ControlRequest) helperproto.ControlResponse {
		if req.Op == helperproto.OpStats {
			samples.Add(1)
		}
		return helperproto.ControlResponse{OK: req.Op == helperproto.OpStats, CPUNanos: 1, CPUSource: helperproto.CPUSourceCgroup}
	}
	te.drv.mu.Unlock()
	measure := func(n int64) {
		t.Helper()
		want := samples.Load() + n
		eventually(t, "the measurements", func() bool { return samples.Load() >= want })
	}
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app")})
	if !sb.LastUsedAt.IsZero() {
		t.Fatalf("a sandbox that never ran has the last use %v", sb.LastUsedAt)
	}
	te.mustOp(te.m.Start(bg, sb.ID))
	// Before the session of the helper, nobody can tell the CPU time, so the
	// sandbox counts as used until the second measurement with a CPU time.
	measure(3)
	used := te.get(sb.ID).LastUsedAt
	measure(5)
	if got := te.get(sb.ID).LastUsedAt; !got.Equal(used) {
		t.Errorf("the last use changed from %v to %v with no use", used, got)
	}
	te.useInterval = time.Hour // no measurement by the new daemon
	te.reopen()
	if got := te.get(sb.ID).LastUsedAt; !got.Equal(used) {
		t.Errorf("the last use is %v after a restart of the daemon, want %v", got, used)
	}
	e, _ := te.mi.lookup(sb.ID)
	eventually(t, "the runtime", func() bool { _, xerr := te.mi.guestRuntime(e); return xerr == nil })
	rt, _ := te.mi.guestRuntime(e)
	if idle := rt.idleTime(); idle > time.Since(rt.started) {
		t.Errorf("the idle time is %v, and the daemon connected %v ago", idle, time.Since(rt.started))
	}
}

// TestCloseSavesUse checks that a normal stop of the daemon writes the last use
// of a running sandbox to the state file. The next save of useLoop can be
// minutes away.
func TestCloseSavesUse(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Start: true})
	old := time.Now().Add(-72 * time.Hour)

	// The client went away before the stop of the daemon.
	e, _ := te.mi.lookup(sb.ID)
	te.mi.update(e, func(s *Sandbox) { s.LastUsedAt = old })
	te.mi.use(e)()
	used := te.get(sb.ID).LastUsedAt
	te.reopen()
	if got := te.get(sb.ID).LastUsedAt; !got.Equal(used) {
		t.Errorf("the last use is %v after a restart of the daemon, want %v", got, used)
	}

	// The client is connected until the daemon stops.
	e, _ = te.mi.lookup(sb.ID)
	done := te.mi.use(e)
	te.mi.update(e, func(s *Sandbox) { s.LastUsedAt = old })
	te.reopen()
	done()
	if got := te.get(sb.ID); got.State != StateRunning || time.Since(got.LastUsedAt) > time.Hour {
		t.Errorf("the sandbox is %s with the last use %v after a restart of the daemon with a connected client", got.State, got.LastUsedAt)
	}
}

// TestStopIsUse checks that the time of a stop survives the daemon, and that
// a stop of a stopped sandbox is not a use.
func TestStopIsUse(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Start: true})
	e, _ := te.mi.lookup(sb.ID)
	old := time.Now().Add(-72 * time.Hour)
	te.mi.update(e, func(s *Sandbox) { s.LastUsedAt = old })
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	used := te.get(sb.ID).LastUsedAt
	if time.Since(used) > time.Minute {
		t.Fatalf("last use %v after a stop", used)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.reopen()
	if got := te.get(sb.ID).LastUsedAt; !got.Equal(used) {
		t.Errorf("last use %v after a restart of the daemon, want %v", got, used)
	}
}

// gone tells if the daemon removed the sandbox.
func (te *testEnv) gone(sb *Sandbox) bool {
	_, err := te.m.Get(bg, sb.ID)
	var xerr *Error
	return errors.As(err, &xerr) && xerr.Code == CodeNotFound
}

func (te *testEnv) createAutoRemove(name string) *Sandbox {
	return te.create(CreateRequest{Name: name, Agent: "shell", Workspace: workspaceDir(te.t, name), Start: true, AutoRemove: true})
}

// endAgent ends the agent session of the sandbox with the exit code 0.
func (te *testEnv) endAgent(sb *Sandbox) {
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	g.execs[guestproto.AgentExecID] = &guestproto.Request{ExecID: guestproto.AgentExecID}
	g.exited[guestproto.AgentExecID] = 0
	g.mu.Unlock()
}

// TestAutoRemove checks when the daemon removes a sandbox with AutoRemove,
// and when it keeps it.
func TestAutoRemove(t *testing.T) {
	te := newTestEnv(t, withUseInterval)
	fakeStats(te)
	gone, create, endAgent := te.gone, te.createAutoRemove, te.endAgent

	// A stop of the user.
	sb := create("stop")
	op := te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	if op.Sandbox != nil || !gone(sb) {
		t.Errorf("the sandbox stays after a stop: %+v", op.Sandbox)
	}
	if _, err := os.Stat(te.paths.SandboxDataDir(sb.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the data folder stays: %v", err)
	}

	// An idle stop.
	sb = create("idle")
	te.setIdle(sb.ID, 50*time.Millisecond)
	eventually(t, "the remove of an idle sandbox", func() bool { return gone(sb) })

	// The end of the agent, but not while a client is connected.
	sb = create("agent")
	x, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"sleep", "100"}, Detach: true})
	if err != nil {
		t.Fatal(err)
	}
	c, err := te.m.Attach(bg, x.ID)
	if err != nil {
		t.Fatal(err)
	}
	endAgent(sb)
	time.Sleep(150 * time.Millisecond)
	if gone(sb) {
		t.Fatal("the daemon removed a sandbox with an attached client")
	}
	c.Close()
	eventually(t, "the remove after the end of the agent", func() bool { return gone(sb) })

	// A restart of the sandbox and a crash keep it.
	sb = create("stays")
	te.mustOp(te.m.Restart(bg, sb.ID, time.Second))
	te.drv.crash(sb.ID)
	eventually(t, "the end of the sandbox", func() bool { return te.get(sb.ID).State == StateStopped })
	time.Sleep(100 * time.Millisecond)
	if gone(sb) {
		t.Fatal("the daemon removed a sandbox that crashed")
	}
	te.reopen()
	if gone(sb) {
		t.Fatal("the daemon removed a sandbox that crashed, after a restart of the daemon")
	}
	// The user needs its files, so a stop does not remove it. After the next
	// run, it goes.
	op = te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	if gone(sb) || op.Sandbox == nil || !slices.ContainsFunc(op.Sandbox.Warnings, func(w string) bool { return strings.Contains(w, "sandpit rm stays") }) {
		t.Fatalf("a stop of a stopped sandbox: %+v", op.Sandbox)
	}
	te.mustOp(te.m.Start(bg, sb.ID))
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	if !gone(sb) {
		t.Error("the sandbox stays after a stop")
	}
}

// Work that goes on after the end of the agent, for example a build that
// "sandpit exec -d" started, and short commands keep the sandbox.
func TestAutoRemoveWork(t *testing.T) {
	// The interval is longer than the time between a short command and the
	// check of the daemon, also on a busy computer.
	const interval = 200 * time.Millisecond
	te := newTestEnv(t, func(te *testEnv, _ *Options) { te.useInterval = interval })
	work := fakeStats(te)
	for _, tc := range []struct {
		name string
		work func(sb *Sandbox)
	}{
		{"works", func(*Sandbox) { work.useCPU() }},
		{"commands", func(sb *Sandbox) {
			if e, xerr := te.mi.lookup(sb.ID); xerr == nil {
				te.mi.use(e)()
			}
		}},
	} {
		sb := te.createAutoRemove(tc.name)
		work.set(func() { tc.work(sb) })
		te.endAgent(sb)
		time.Sleep(5 * interval)
		if te.gone(sb) || te.get(sb.ID).State != StateRunning {
			t.Fatalf("%s: the daemon stopped a sandbox in use", tc.name)
		}
		work.set(nil)
		eventually(t, "the remove after the end of the work", func() bool { return te.gone(sb) })
	}
}

// A stop of a sandbox that does not run never removes it: the daemon kept
// the sandbox because the user can need its files.
func TestAutoRemoveStopped(t *testing.T) {
	te := newTestEnv(t, withUseInterval)
	fakeStats(te)
	for _, tc := range []struct {
		name  string
		end   func(sb *Sandbox)
		state State
	}{
		{"limit", func(sb *Sandbox) { te.drv.crashFor(sb.ID, StopReasonMemoryLimit) }, StateStopped},
		{"crash", func(sb *Sandbox) { te.drv.crashFor(sb.ID, "") }, StateStopped},
		{"disk", func(sb *Sandbox) { te.drv.setUsage(sb.ID, 2<<30) }, StateStopped},
		{"error", func(sb *Sandbox) {
			te.drv.mu.Lock()
			te.drv.startErr = errors.New("no")
			te.drv.mu.Unlock()
			op, err := te.m.Restart(bg, sb.ID, 0)
			if err != nil {
				t.Fatal(err)
			}
			te.wait(op)
			te.drv.mu.Lock()
			te.drv.startErr = nil
			te.drv.mu.Unlock()
		}, StateError},
		{"never", nil, StateStopped},
	} {
		sb := te.create(CreateRequest{Name: tc.name, Agent: "shell", Workspace: workspaceDir(t, tc.name), Start: tc.end != nil, AutoRemove: true})
		if tc.end != nil {
			tc.end(sb)
		}
		eventually(t, tc.name+": the end of the sandbox", func() bool { return te.get(sb.ID).State == tc.state })
		for _, timeout := range []time.Duration{time.Second, 0} {
			op := te.mustOp(te.m.Stop(bg, sb.ID, timeout))
			if op.Sandbox == nil || op.Sandbox.State != StateStopped || !slices.ContainsFunc(op.Sandbox.Warnings, func(w string) bool { return strings.Contains(w, "it did not run") }) {
				t.Fatalf("%s: after a stop: %+v", tc.name, op.Sandbox)
			}
		}
		if _, err := os.Stat(te.paths.SandboxDataDir(sb.ID)); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// TestAutoRemoveReview checks that the daemon never removes changes of
// review mode that the user did not apply.
func TestAutoRemoveReview(t *testing.T) {
	te := newTestEnv(t, withUseInterval, withReviewReader)
	fakeStats(te)
	yes := true
	box := func(name string) (*Sandbox, *fakeUpper) {
		sb, _, u := reviewBox(te, name)
		if _, err := te.m.Update(bg, sb.ID, UpdateRequest{AutoRemove: &yes}); err != nil {
			t.Fatal(err)
		}
		return sb, u
	}
	// Also with a timeout of 0, the daemon counts the changes first.
	for _, timeout := range []time.Duration{time.Second, 0} {
		sb, u := box("changes" + timeout.String())
		u.file("new.txt", "new\n")
		op := te.mustOp(te.m.Stop(bg, sb.ID, timeout))
		if op.Sandbox == nil || op.Sandbox.State != StateStopped || len(op.Sandbox.Warnings) != 1 ||
			!strings.Contains(op.Sandbox.Warnings[0], "you did not apply 1 change of review mode") || !strings.Contains(op.Sandbox.Warnings[0], "sandpit diff "+sb.Name) {
			t.Fatalf("timeout %s: %+v", timeout, op.Sandbox)
		}
	}
	// No changes.
	sb, _ := box("clean")
	if op := te.mustOp(te.m.Stop(bg, sb.ID, time.Second)); op.Sandbox != nil {
		t.Errorf("a sandbox with no changes stays: %v", op.Sandbox.Warnings)
	}
	// An idle stop sends an alert.
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	sb, u := box("idle")
	u.file("new.txt", "new\n")
	te.setIdle(sb.ID, 50*time.Millisecond)
	a := nextAlert(t, ch, events.AlertAutoRemove)
	if !strings.Contains(a.Message, sb.Name) || !strings.Contains(a.Message, "you did not apply 1 change") {
		t.Errorf("alert %q", a.Message)
	}
	if got := te.get(sb.ID); got.State != StateStopped {
		t.Errorf("the sandbox is %s", got.State)
	}
}

// TestOldLastUse checks the last use of a sandbox of an older daemon: the
// last change of its state.
func TestOldLastUse(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell"})
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	p := filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName)
	edit := func(created, changed time.Time) {
		t.Helper()
		if err := te.m.Close(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var f map[string]any
		if err := json.Unmarshal(data, &f); err != nil {
			t.Fatal(err)
		}
		m := f["sandbox"].(map[string]any)
		delete(m, "last_used_at")
		m["created_at"] = created
		if data, err = json.Marshal(f); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, changed, changed); err != nil {
			t.Fatal(err)
		}
		te.open(te.options())
	}
	at := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	edit(at.Add(-time.Hour), at)
	if got := te.get(sb.ID).LastUsedAt; !got.Equal(at) {
		t.Errorf("last use %v, want %v", got, at)
	}
	// The state has the time now.
	te.reopen()
	if got := te.get(sb.ID).LastUsedAt; !got.Equal(at) {
		t.Errorf("last use after a restart %v, want %v", got, at)
	}
	edit(at, at.Add(time.Second))
	if got := te.get(sb.ID).LastUsedAt; !got.IsZero() {
		t.Errorf("last use %v of a sandbox that never ran", got)
	}
}
