//go:build linux && (amd64 || arm64)

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// quietStart starts an exec with argv after a quiesce, and returns the error
// text of the guest agent.
func quietStart(g *testGuest, id string, argv ...string) string {
	g.t.Helper()
	_, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: id, Argv: argv, User: execUser()})
	if err != nil {
		return err.Error()
	}
	return ""
}

// checkQuiet checks a guest after a quiesce: only an exec of the daemon starts,
// and a shutdown works.
func checkQuiet(t *testing.T, g *testGuest) {
	t.Helper()
	for _, id := range []string{"x", guestproto.AgentExecID, "sandpit-other"} {
		if msg := quietStart(g, id, "/bin/true"); !strings.Contains(msg, "ended for a stop") {
			t.Errorf("the start of the exec %s after the quiesce: %q", id, msg)
		}
	}
	err := g.agent.gate.run(func() error {
		t.Error("the guest agent starts an SSH session or a hook after the quiesce")
		return nil
	})
	if err == nil {
		t.Error("the gate is open after the quiesce")
	}
	id := guestproto.QuietExecPrefix + "probe-1"
	if msg := quietStart(g, id, "/bin/sh", "-c", "echo quiet"); msg != "" {
		t.Fatalf("the start of the exec of the daemon: %s", msg)
	}
	a := g.attach(id)
	if code := a.wait(); code != 0 || a.out.String() != "quiet\n" {
		t.Errorf("the exec of the daemon: exit code %d, output %q", code, a.out.String())
	}
	if h := g.call(guestproto.Request{Op: guestproto.OpHealth}); !h.OK {
		t.Errorf("health %+v", h)
	}
	if resp := g.call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 1000}); !resp.OK {
		t.Errorf("shutdown %+v", resp)
	}
	select {
	case code := <-g.done:
		if code != 0 {
			t.Errorf("exit code %d", code)
		}
		g.done <- code
	case <-time.After(10 * time.Second):
		t.Error("the guest agent did not stop")
	}
}

func TestQuiesce(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "term", Argv: []string{"sleep", "60"}, User: execUser()})
	// This one ignores SIGTERM and gets SIGKILL.
	g.start(guestproto.Request{ExecID: "stubborn", User: execUser(),
		Argv: []string{"/bin/sh", "-c", "trap '' TERM; echo ok; while :; do sleep 0.05; done"}})
	a, s := g.attach("term"), g.attach("stubborn")
	s.waitFor("ok")
	if resp := g.call(guestproto.Request{Op: guestproto.OpQuiesce, TimeoutMS: 300}); !resp.OK || resp.Running {
		t.Fatalf("quiesce %+v", resp)
	}
	if code := a.wait(); code != 143 {
		t.Errorf("exit code %d", code)
	}
	if code := s.wait(); code != 137 {
		t.Errorf("stubborn exit code %d", code)
	}
	// A second quiesce changes nothing.
	if resp := g.call(guestproto.Request{Op: guestproto.OpQuiesce, TimeoutMS: 300}); !resp.OK || resp.Running {
		t.Fatalf("the second quiesce %+v", resp)
	}
	checkQuiet(t, g)
}

// As PID 1, a quiesce ends also the processes that are no exec, and one that
// starts others again and again. The holder of the confinement stays, so that
// the exec of the daemon starts.
func TestQuiesceAsPID1(t *testing.T) {
	if os.Getpid() != 1 {
		runAsPID1(t, "TestQuiesceAsPID1")
		return
	}
	for name, c := range map[string]*guestproto.KitConfine{
		"no kit":      nil,
		"confined":    {Caps: dockerCaps, PIDNS: guestproto.KitPIDNSInitial},
		"confined ns": {Caps: dockerCaps, PIDNS: guestproto.KitPIDNSChild},
	} {
		cfg := guestproto.Config{Hostname: "quiet-test"}
		if c != nil {
			cfg.Kit = &guestproto.KitConfig{Confine: *c}
		}
		g := startGuest(t, cfg, func(o *options) { o.pid1 = true })
		if c != nil {
			if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
				t.Fatalf("%s: kit.start = %+v", name, resp)
			}
		}
		// The background process writes a file until its end, as an agent does
		// that makes commits. It ignores SIGTERM.
		dir := t.TempDir()
		file := filepath.Join(dir, "work")
		loop := fmt.Sprintf("trap '' TERM; while :; do (echo x >> %s) & wait; done", file)
		g.start(guestproto.Request{ExecID: "bg", User: execUser(), Cwd: "/",
			Argv: []string{"/bin/sh", "-c", `setsid /bin/sh -c "$1" >/dev/null 2>&1 &`, "sh", loop}})
		g.attach("bg").wait()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if fi, err := os.Stat(file); err == nil && fi.Size() > 4 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the background process does not run", name)
			}
		}
		if resp := g.call(guestproto.Request{Op: guestproto.OpQuiesce, TimeoutMS: 200}); !resp.OK || resp.Running {
			t.Errorf("%s: quiesce %+v", name, resp)
		}
		before, _ := os.Stat(file)
		time.Sleep(200 * time.Millisecond)
		if after, _ := os.Stat(file); before.Size() != after.Size() {
			t.Errorf("%s: a process writes after the quiesce", name)
		}
		if keep := g.agent.reaper.confineHolder(); (keep != 0) != (c != nil) || keep != 0 && syscall.Kill(keep, 0) != nil {
			t.Errorf("%s: the holder of the confinement is %d", name, keep)
		}
		checkQuiet(t, g)
		g.stop()
		if st := confineCur.Swap(nil); st != nil {
			st.stop()
		}
	}
}
