package sandbox

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestRestart checks the restart of a sandbox that runs, and of one that
// does not run.
func TestRestart(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Start: true})
	op := te.mustOp(te.m.Restart(bg, sb.Name, 3*time.Second))
	if op.Kind != OpRestart || op.Sandbox == nil || op.Sandbox.State != StateRunning {
		t.Fatalf("operation %+v", op)
	}
	if n := te.drv.startCount(sb.ID); n != 2 {
		t.Errorf("%d starts, want 2", n)
	}
	te.drv.mu.Lock()
	stops, timeouts := len(te.drv.stops), te.drv.stopTimeouts
	te.drv.mu.Unlock()
	if stops != 1 || timeouts[0] != 3*time.Second {
		t.Errorf("stops with the timeouts %v, want one of 3s", timeouts)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	te.mustOp(te.m.Restart(bg, sb.ID, time.Second))
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Errorf("a restart left a stopped sandbox %s", got.State)
	}

	_, err := te.m.Restart(bg, "none", time.Second)
	wantCode(t, err, CodeNotFound)
	_, err = te.m.Restart(bg, sb.ID, -1)
	wantCode(t, err, CodeInvalid)

	// A start that fails.
	te.drv.mu.Lock()
	te.drv.startErr = errors.New("no memory")
	te.drv.mu.Unlock()
	op, err = te.m.Restart(bg, sb.ID, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if op = te.wait(op); op.State != OpFailed || !strings.Contains(op.Err.Message, "no memory") {
		t.Errorf("operation %+v", op)
	}
}

// TestRestartPolicy checks which sandboxes the daemon starts when it starts.
func TestRestartPolicy(t *testing.T) {
	withRestartDelay(t, 10*time.Millisecond)
	te := newTestEnv(t)
	create := func(name string, p RestartPolicy) *Sandbox {
		return te.create(CreateRequest{Name: name, Agent: "shell", Workspace: workspaceDir(t, name), Start: true, RestartPolicy: p})
	}
	kept := create("kept", RestartUnlessStopped)
	plain := create("plain", RestartNo)
	stopped := create("stopped", RestartUnlessStopped)
	te.mustOp(te.m.Stop(bg, stopped.ID, time.Second))
	killed := create("killed", RestartUnlessStopped)
	te.drv.crash(killed.ID)
	eventually(t, "the end of the sandbox", func() bool { return te.get(killed.ID).State == StateStopped })
	// It stays stopped while the daemon runs.
	time.Sleep(50 * time.Millisecond)
	if got := te.get(killed.ID); got.State != StateStopped {
		t.Fatalf("the daemon started the sandbox again at once: %s", got.State)
	}

	outage := func() {
		t.Helper()
		if err := te.m.Close(); err != nil {
			t.Fatal(err)
		}
		for _, sb := range []*Sandbox{kept, plain, stopped, killed} {
			te.drv.crash(sb.ID)
		}
		te.open(te.options())
	}
	outage()
	eventually(t, "the start of the sandboxes", func() bool {
		return te.get(kept.ID).State == StateRunning && te.get(killed.ID).State == StateRunning
	})
	time.Sleep(50 * time.Millisecond)
	for _, sb := range []*Sandbox{plain, stopped} {
		if got := te.get(sb.ID); got.State != StateStopped {
			t.Errorf("sandbox %s is %s, want stopped", sb.Name, got.State)
		}
	}

	// A start that fails is an error, and the next daemon tries again.
	te.drv.mu.Lock()
	te.drv.startErr = errors.New("no disk")
	te.drv.mu.Unlock()
	outage()
	eventually(t, "the failed start", func() bool { return te.get(kept.ID).State == StateError })
	te.drv.mu.Lock()
	te.drv.startErr = nil
	te.drv.mu.Unlock()
	outage()
	eventually(t, "the start after a failed start", func() bool { return te.get(kept.ID).State == StateRunning })

	// The user changes the policy: it applies at once.
	no := RestartNo
	got, err := te.m.Update(bg, kept.ID, UpdateRequest{RestartPolicy: &no})
	if err != nil {
		t.Fatal(err)
	}
	if got.RestartPolicy != "" || got.Pending != nil {
		t.Errorf("policy %q, pending %+v", got.RestartPolicy, got.Pending)
	}
	starts := te.drv.startCount(kept.ID)
	outage()
	time.Sleep(50 * time.Millisecond)
	if n := te.drv.startCount(kept.ID); n != starts {
		t.Errorf("%d starts with the policy no", n-starts)
	}
}

func TestCheckLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy RestartPolicy
		idle   time.Duration
		remove bool
		want   string
	}{
		{"defaults", "", 0, false, ""},
		{"no", RestartNo, time.Minute, true, ""},
		{"unless-stopped", RestartUnlessStopped, time.Hour, false, ""},
		{"unknown policy", "always\x1b[31m", 0, false, "unknown restart policy \"always"},
		{"short timeout", "", 59 * time.Second, false, "the idle timeout 59s is too short"},
		{"negative timeout", "", -time.Hour, false, "too short"},
		{"long timeout", "", 366 * 24 * time.Hour, false, "longer than a year"},
		{"restart and remove", RestartUnlessStopped, 0, true, "cannot have the restart policy unless-stopped"},
	} {
		xerr := checkLifecycle(tc.policy, tc.idle, tc.remove)
		switch {
		case tc.want == "" && xerr != nil:
			t.Errorf("%s: %v", tc.name, xerr)
		case tc.want != "" && (xerr == nil || !strings.Contains(xerr.Message, tc.want) || strings.ContainsRune(xerr.Message, 0x1b) || xerr.Hint == ""):
			t.Errorf("%s: got %+v, want %q", tc.name, xerr, tc.want)
		}
	}
	te := newTestEnv(t)
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), RestartPolicy: "always"})
	wantCode(t, err, CodeInvalid)
}
