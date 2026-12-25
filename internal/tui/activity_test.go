package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// names returns the names of the rows in their order.
func (h *harness) names() string {
	var out []string
	h.inspect(func(m *model) {
		for _, r := range m.e.rows {
			out = append(out, r.sb.Name)
		}
	})
	return strings.Join(out, " ")
}

// TestActivity checks the state of each agent in the list and in the
// details, and that the agents that wait for the user come first.
func TestActivity(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.srv.AddSandbox(sandbox("api", "codex", api.SandboxStateRunning, "/home/me/src/api"))
	h.srv.AddSandbox(sandbox("web", "claude", api.SandboxStateRunning, "/home/me/src/web"))
	ago := func(d time.Duration) time.Time { return h.clock.now().Add(-d) }
	h.srv.SetAgentState("claude-app", api.AgentStatus{State: api.AgentStateWorking, Since: ago(10 * time.Second)})
	h.srv.SetAgentState("api", api.AgentStatus{State: api.AgentStateIdle, Guess: true, Source: api.AgentStatusSourceOutput, Since: ago(2 * time.Hour)})
	h.srv.SetAgentState("web", api.AgentStatus{State: api.AgentStateWaitingInput, Message: ptr("Which colour?\x1b[2J"), Since: ago(3 * time.Minute)})
	h.start()
	h.waitReady()
	h.waitText("waits for input (3m)")
	h.waitIdle()
	if got := h.names(); got != "web api claude-app codex-tools gemini-docs" {
		t.Errorf("order %q", got)
	}
	h.goldenSub("list")

	// An event changes the order with no new list. The selection stays on
	// its sandbox.
	lists := h.lists()
	h.press("down", "down")
	h.srv.SetAgentState("claude-app", api.AgentStatus{State: api.AgentStateWaitingPermission, Message: ptr("Permission to use Bash"), Since: ago(0)})
	h.waitText("2 agents wait for you")
	if got := h.names(); got != "claude-app web api codex-tools gemini-docs" {
		t.Errorf("order after the event %q", got)
	}
	if f := h.frame(); !strings.Contains(f, "> claude-app") {
		t.Errorf("the selection moved:\n%s", f)
	}
	h.srv.SetAgentState("web", api.AgentStatus{State: api.AgentStateFailed, Since: ago(0)})
	h.waitText("1 agent waits for you")
	if got := h.names(); got != "claude-app api codex-tools gemini-docs web" {
		t.Errorf("order after the answer %q", got)
	}
	// An event that is older than the state changes nothing.
	h.srv.Publish("agent.state", "web", map[string]any{"sandbox": "web", "state": "working", "since": ago(time.Hour)})
	h.srv.Publish("agent.state", "api", map[string]any{"sandbox": "api", "state": "finished", "since": ago(0)})
	h.waitText("finished (0s)")
	if f := h.frame(); !strings.Contains(f, "failed (0s)") {
		t.Errorf("an old event changed the state:\n%s", f)
	}
	if n := h.lists(); n != lists {
		t.Errorf("the events made %d lists", n-lists)
	}

	// The filter knows the text of the state.
	h.press("/", "w", "a", "i", "t", "s", "enter")
	h.waitText("1 shown")
	h.press("enter")
	h.waitText("Permission to use Bash")
	if f := h.frame(); !strings.Contains(f, "waits for permission (0s)") {
		t.Errorf("details:\n%s", f)
	}

	// A sandbox that stops has no agent state.
	h.srv.Publish("sandbox.state", "claude-app", map[string]any{"id": "id-claude-app", "name": "claude-app", "state": "stopped", "error": ""})
	h.waitFor("the stop", func(m *model) bool { return m.e.waiting() == 0 })
	if f := h.frame(); strings.Contains(f, "Permission to use Bash") {
		t.Errorf("details of a stopped sandbox:\n%s", f)
	}
}

// TestActivityNarrow: the column goes away when the terminal has no place.
func TestActivityNarrow(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.srv.SetAgentState("claude-app", api.AgentStatus{State: api.AgentStateWaitingPermission, Since: h.clock.now()})
	h.start()
	h.waitReady()
	h.tm.Send(tea.WindowSizeMsg{Width: 80, Height: 12})
	h.waitFor("the new size", func(m *model) bool { return m.width == 80 })
	h.golden()
	h.tm.Send(tea.WindowSizeMsg{Width: 60, Height: 12})
	h.waitFor("the new size", func(m *model) bool { return m.width == 60 })
	if f := h.frame(); strings.Contains(f, "ACTIVITY") || !strings.Contains(f, "CPU") || !strings.Contains(f, "1 agent waits for you") {
		t.Errorf("narrow screen:\n%s", f)
	}
	h.tm.Send(tea.WindowSizeMsg{Width: testWidth, Height: testHeight})
	h.waitFor("the size", func(m *model) bool { return m.width == testWidth })
}
