package tray

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func withAgent(name string, state api.SandboxState, agent api.AgentState, since time.Time) api.Sandbox {
	sb := api.Sandbox{Id: "id-" + name, Name: name, State: state}
	if agent != "" {
		sb.AgentStatus = &api.AgentStatus{State: agent, Since: since}
	}
	return sb
}

// TestMenuWhoWaits checks that the menu shows first the agents that wait
// for the user, and what each agent does.
func TestMenuWhoWaits(t *testing.T) {
	t0 := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	guess := withAgent("e", api.SandboxStateRunning, api.AgentStateIdle, t0)
	guess.AgentStatus.Guess = true
	list := []api.Sandbox{
		withAgent("a", api.SandboxStateStopped, "", t0),
		withAgent("b", api.SandboxStateRunning, api.AgentStateWorking, t0),
		withAgent("c", api.SandboxStateRunning, api.AgentStateWaitingInput, t0.Add(time.Hour)),
		withAgent("d", api.SandboxStateRunning, api.AgentStateWaitingInput, t0),
		guess,
		withAgent("f", api.SandboxStateRunning, api.AgentStateWaitingPermission, t0.Add(2*time.Hour)),
		withAgent("g", api.SandboxStateRunning, "", t0),
		withAgent("h", api.SandboxStateRunning, "a new state\x1b", t0),
		// A state that stayed after the stop does not count.
		withAgent("i", api.SandboxStateStopped, api.AgentStateWaitingInput, t0),
	}
	var got []string
	for _, it := range buildMenu(menuState{connected: true, sandboxes: list}, Actions{}, "linux") {
		if len(it.Submenu) > 0 {
			got = append(got, it.Label)
		}
	}
	want := []string{
		"f (waits for permission)", "d (waits for input)", "c (waits for input)", "b (working)", "e (idle?)",
		"g (running)", "h (running)", "a (stopped)", "i (stopped)",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("menu:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if n := countWaiting(list); n != 3 {
		t.Errorf("countWaiting = %d, want 3", n)
	}
	if list[0].Name != "a" {
		t.Error("menuSandboxes changed the list")
	}
}

// TestAgentStateEvent: an agent.state event updates the menu, the tooltip
// and the icon.
func TestAgentStateEvent(t *testing.T) {
	var mu sync.Mutex
	sb := withAgent("box", api.SandboxStateRunning, api.AgentStateWorking, time.Now())
	ui := &agentUI{}
	c := New(Options{UI: ui, Interval: time.Millisecond, Refresh: time.Hour, GOOS: "linux",
		List: func(context.Context) ([]api.Sandbox, error) {
			mu.Lock()
			defer mu.Unlock()
			return []api.Sandbox{sb}, nil
		}})
	c.SetConnected(true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	defer func() { cancel(); <-done }()
	ui.wait(t, "box (working)", "Sandpit: 1 running", 1)
	mu.Lock()
	sb.AgentStatus = &api.AgentStatus{State: api.AgentStateWaitingPermission}
	mu.Unlock()
	c.HandleEvent(api.Event{Type: "agent.state"})
	ui.wait(t, "box (waits for permission)", "Sandpit: 1 running, 1 agent waits for you", 2)
}

// agentUI records what the tray shows.
type agentUI struct {
	mu    sync.Mutex
	menu  string
	tip   string
	icons int
}

func (u *agentUI) SetIcon([]byte, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.icons++
}

func (u *agentUI) SetTooltip(s string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.tip = s
}

func (u *agentUI) SetLabel(string) {}

func (u *agentUI) SetMenu(items []MenuItem) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.menu = ""
	for _, it := range items {
		if len(it.Submenu) > 0 {
			u.menu += it.Label
		}
	}
}

func (u *agentUI) wait(t *testing.T, menu, tip string, icons int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		u.mu.Lock()
		m, p, n := u.menu, u.tip, u.icons
		u.mu.Unlock()
		if m == menu && p == tip && n == icons {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the tray shows %q, %q and %d icons; want %q, %q and %d", m, p, n, menu, tip, icons)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
