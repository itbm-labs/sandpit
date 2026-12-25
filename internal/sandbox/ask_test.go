package sandbox

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
)

func ptrTo[T any](v T) *T { return &v }

// asks tells if the agent session of the last start keeps the permission
// prompts of Claude Code.
func (te *testEnv) asks(id string) bool {
	te.t.Helper()
	cmd := te.drv.spec(id).Guest.AgentCommand
	if len(cmd) == 0 || cmd[0] != "claude" {
		te.t.Fatalf("command %q", cmd)
	}
	return !slices.Contains(cmd, "--dangerously-skip-permissions")
}

func TestAsk(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "proj")
	req := CreateRequest{Agent: "claude", Workspace: ws, Start: true, AgentArgs: []string{"--verbose"}}
	sb := te.create(req)
	if sb.Ask || te.asks(sb.ID) {
		t.Fatalf("the agent asks by default: %v", sb.Ask)
	}

	// The running agent has its command: the change needs a new start.
	req.Ask = ptrTo(true)
	xerr := te.failOp(te.m.Create(bg, req))
	if xerr.Code != CodeConflict || !strings.Contains(xerr.Hint, "sandpit stop "+sb.Name) || !strings.Contains(xerr.Message, "asks for no permission") {
		t.Errorf("error %+v", xerr)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	if again := te.create(req); again.ID != sb.ID || !again.Ask || !te.asks(sb.ID) {
		t.Errorf("no prompts after a new start: %+v", again.Ask)
	}
	if cmd := te.drv.spec(sb.ID).Guest.AgentCommand; cmd[len(cmd)-1] != "--verbose" {
		t.Errorf("command %q", cmd)
	}
	// A request with no value and a restart of the daemon keep the value.
	req.Ask = nil
	te.reopen()
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	if again := te.create(req); !again.Ask || !te.asks(sb.ID) {
		t.Error("the prompts are off again")
	}
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	req.Ask = ptrTo(false)
	if again := te.create(req); again.Ask || te.asks(sb.ID) {
		t.Error("the prompts stay on")
	}
}

func TestAskSettings(t *testing.T) {
	te := newTestEnv(t)
	te.setSettings(func(s *config.Settings) { s.AgentAsk = map[string]bool{"*": true, "codex": false} })
	for _, c := range []struct {
		agent string
		ask   *bool
		want  bool
	}{
		{"claude", nil, true},
		{"claude", ptrTo(false), false},
		{"codex", nil, false},
		{"codex", ptrTo(true), true},
		// The shell has no prompts, so the entry for all agents has no
		// effect.
		{"shell", nil, false},
	} {
		sb := te.create(CreateRequest{Agent: c.agent, Name: "box", Ask: c.ask})
		if sb.Ask != c.want {
			t.Errorf("%s: ask %v, want %v", c.agent, sb.Ask, c.want)
		}
		te.mustOp(te.m.Remove(bg, sb.ID, true))
	}
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "box", Ask: ptrTo(true)})
	if xerr := wantCode(t, err, CodeInvalid); !strings.Contains(xerr.Message, "the agent shell has no permission prompts") {
		t.Errorf("error %+v", xerr)
	}
}
