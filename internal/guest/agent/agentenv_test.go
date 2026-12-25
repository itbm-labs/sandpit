//go:build linux

package agent

import (
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The agent.env call changes the environment of the sessions that start
// later: exec sessions and the agent session. A session that runs keeps its
// environment.
func TestAgentEnv(t *testing.T) {
	const script = `printf 'key=%s old=%s keep=%s.' "$KEY" "$OLD" "$KEEP"; sleep 60`
	g := startGuest(t, guestproto.Config{
		Env:          map[string]string{"OLD": "old-value", "KEEP": "keep-value"},
		AgentCommand: []string{"/bin/sh", "-c", script},
		AgentUser:    execUser(),
	}, nil)
	run := func(id string, req guestproto.Request) string {
		t.Helper()
		req.Op, req.ExecID = guestproto.OpExecStart, id
		if resp := g.call(req); !resp.OK {
			t.Fatalf("start %s: %+v", id, resp)
		}
		return sessionOutput(t, g, id, ".")
	}
	exec := guestproto.Request{TTY: true, Argv: []string{"/bin/sh", "-c", script}, User: execUser()}
	const before = "key= old=old-value keep=keep-value."
	if out := run("00000000000a", exec); out != before {
		t.Errorf("exec before the change: %q, want %q", out, before)
	}
	if out := run(guestproto.AgentExecID, guestproto.Request{TTY: true}); out != before {
		t.Errorf("agent before the change: %q, want %q", out, before)
	}

	change := guestproto.Request{Op: guestproto.OpAgentEnv, Env: map[string]string{"KEY": "placeholder"}, Unset: []string{"OLD", "NONE"}}
	if resp := g.call(change); !resp.OK || !resp.Changed {
		t.Fatalf("agent.env: %+v", resp)
	}
	if resp := g.call(change); !resp.OK || resp.Changed {
		t.Errorf("the same agent.env again: %+v, want no change", resp)
	}
	const after = "key=placeholder old= keep=keep-value."
	if out := run("00000000000b", exec); out != after {
		t.Errorf("exec after the change: %q, want %q", out, after)
	}
	// The agent session runs, so the start gives the same session.
	if out := run(guestproto.AgentExecID, guestproto.Request{TTY: true}); out != before {
		t.Errorf("running agent after the change: %q, want %q", out, before)
	}
	g.call(guestproto.Request{Op: guestproto.OpExecSignal, ExecID: guestproto.AgentExecID, Signal: "KILL"})
	<-g.agent.execs.get(guestproto.AgentExecID).exited
	if out := run(guestproto.AgentExecID, guestproto.Request{TTY: true}); out != after {
		t.Errorf("new agent after the change: %q, want %q", out, after)
	}
	if g.agent.cfg.Env["OLD"] != "old-value" || len(g.agent.cfg.Env) != 2 {
		t.Errorf("the call changed the configuration: %q", g.agent.cfg.Env)
	}
	if log := g.log.String(); strings.Contains(log, "placeholder") || strings.Contains(log, "KEY") {
		t.Errorf("the log has a variable:\n%s", log)
	}
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpAgentEnv, Env: map[string]string{"A=B": "x"}})
	if err == nil || resp.OK || !strings.Contains(resp.Error, "not valid") {
		t.Errorf("bad name: %+v, %v", resp, err)
	}
}
