package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// detailOf returns the detail view on top, or nil.
func detailOf(m *model) *detailView {
	d, _ := m.top().(*detailView)
	return d
}

// TestDetail checks the detail view: Enter opens it, the parts Info,
// Network and Ports, the live update of the ports, and Esc.
func TestDetail(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.addLog()
	h.srv.Lock()
	sb := h.srv.Sandboxes["id-claude-app"]
	proto, listening, failed := api.PortProtocol("tcp"), api.PortStateListening, api.PortStateFailed
	sb.Ports = &[]api.Port{
		{HostIp: ptr("127.0.0.1"), HostPort: 8080, GuestPort: 3000, Protocol: &proto, State: &listening, Connections: ptr(2)},
		{HostIp: ptr("::1"), HostPort: 9090, GuestPort: 9090, State: &failed, Error: ptr("address in use\x1b[2J")},
	}
	sb.StartedAt = ptr(h.clock.now().Add(-90 * 60e9))
	sb.Labels = &map[string]string{"team": "web", "env": "dev"}
	h.srv.Unlock()
	h.start()
	h.waitReady()
	h.press("enter")
	h.waitText("> claude-app")
	h.waitText("claude-app is running.")
	h.goldenSub("info")

	// Network: the log of this sandbox only.
	h.press("right")
	h.waitText("203.0.113.7:8443")
	h.waitFor("the history", func(m *model) bool { l := topLog(m); return l != nil && l.loaded && !l.loading })
	h.goldenSub("network")
	// The Network tab of the app also reads the history, with no sandbox,
	// at a time that the test does not control.
	var queries []string
	for _, r := range h.srv.RequestsTo("GET", "/v1/policy/log") {
		queries = append(queries, r.Query)
	}
	if !slices.Contains(queries, "sandbox=claude-app&limit=1000") {
		t.Errorf("queries of the history = %q, want one for claude-app", queries)
	}
	if strings.Contains(h.frame(), "example.com") {
		t.Error("the log of claude-app shows a record of codex-tools")
	}
	// A live record of another sandbox does not show.
	h.logEvent(netRecord("codex-tools", "other.example", 443, api.NetworkRecordDecisionAllow, 20))
	h.logEvent(netRecord("claude-app", "mine.example", 443, api.NetworkRecordDecisionAllow, 21))
	h.waitText("mine.example:443")
	if strings.Contains(h.frame(), "other.example") {
		t.Error("the log of claude-app shows a live record of codex-tools")
	}
	// The filter works on the log.
	h.press("/", "m", "i", "n", "e", "enter")
	h.waitText(`4 records. Following the log. Filter "mine": 1 shown.`)
	h.press("/", "esc")
	h.waitText("4 records. Following the log.")

	// Ports, with a new list after a port.state event of the sandbox.
	h.press("l")
	h.waitText("127.0.0.1:8080")
	h.goldenSub("ports")
	before := len(h.srv.RequestsTo("GET", "/v1/sandboxes/claude-app/ports"))
	h.srv.Publish("port.state", "codex-tools", map[string]any{"sandbox": "codex-tools", "state": "listening"})
	h.srv.Publish("port.state", "claude-app", map[string]any{"sandbox": "claude-app", "state": "stopped"})
	h.waitFor("a new list of the ports", func(m *model) bool {
		return len(h.srv.RequestsTo("GET", "/v1/sandboxes/claude-app/ports")) > before && !detailOf(m).portsLoading
	})
	if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/codex-tools/ports")); n != 0 {
		t.Errorf("the detail of claude-app listed the ports of codex-tools %d times", n)
	}

	// Left goes back. Esc closes the view.
	h.press("h", "h")
	h.waitText("[Info]")
	h.press("esc")
	h.waitFor("the view closes", func(m *model) bool { return len(m.views) == 0 })
	h.waitText("3 sandboxes, 1 running")
}

// TestDetailHostFolder checks the rows of a sandbox with a worktree that
// another sandbox also uses.
func TestDetailHostFolder(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.srv.Lock()
	sb := h.srv.Sandboxes["id-claude-app"]
	sb.Worktree = &api.WorktreeInfo{Repository: "/src/app", Branch: "feat/x\x1b[2J"}
	sb.SharedWith = &[]string{"one", "two"}
	h.srv.Unlock()
	h.start()
	h.waitReady()
	h.press("enter")
	h.waitText("> claude-app")
	h.waitText(`branch feat/x\x1b[2J of /src/app`)
	h.waitText("with one, two (the same folder)")
}

// TestDetailAlerts checks the alerts of the workspace guards in the list and in
// the Info part. The names come from the sandbox.
func TestDetailAlerts(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	path, key := "/src/app/.vscode/ta\x1b[2Jsks.json", "core.fsmonitor"
	config := "/src/app/.git/config"
	h.srv.Lock()
	h.srv.Sandboxes["id-claude-app"].Guard = &api.GuardInfo{Open: 5, Alerts: []api.GuardAlert{
		{Id: "g-00000001", Kind: "host-file", Action: "found", Path: &path},
		{Id: "g-00000002", Kind: "git-config", Action: "removed", Path: &config, Key: &key},
		{Id: "g-00000003", Kind: "git-config", Action: "failed", Path: &config},
		{Id: "g-00000004", Kind: "git-config", Action: "failed", Path: &config},
	}}
	h.srv.Unlock()
	h.start()
	h.waitReady()
	h.waitText("claude-app: 5 open alerts of the workspace guards. Press Enter to see them.")
	h.press("enter")
	h.waitText("> claude-app")
	h.waitText(`sandpit guard show g-00000001: changed /src/app/.vscode/ta\x1b[2Jsks.json`)
	h.waitText("sandpit guard show g-00000002: removed core.fsmonitor in /src/app/.git/config")
	h.waitText("sandpit guard show g-00000003: not checked /src/app/.git/config")
	h.waitText("2 more alerts, see: sandpit guard ls claude-app")
}

// TestDetailActions checks the keys of the Info part, and a sandbox that
// goes away.
func TestDetailActions(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start(func(o *Options) { o.Sandbox = "claude-app" })
	h.waitReady()
	h.waitText("claude-app is running.")
	h.press("s")
	h.waitText("claude-app is already running.")
	h.press("S")
	h.waitText("Stopped claude-app.")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/stop")); n != 1 {
		t.Fatalf("%d stop requests, want 1", n)
	}
	h.waitFor("the sandbox is stopped", func(m *model) bool {
		r := detailOf(m).row()
		return r != nil && r.sb.State == api.SandboxStateStopped
	})
	h.press("s")
	h.waitText("Started claude-app.")

	// With no Options.Attach, a and t do nothing.
	h.press("a", "t")
	h.inspect(func(m *model) {
		if d := detailOf(m); d == nil || d.keyMap.attach.Enabled() {
			t.Error("the attach key is on with no Options.Attach")
		}
	})

	// The daemon removes the sandbox before the event, so that a list
	// that runs now does not show it again.
	h.srv.Lock()
	delete(h.srv.Sandboxes, "id-claude-app")
	h.srv.Unlock()
	h.srv.Publish("sandbox.state", "claude-app", map[string]any{"id": "id-claude-app", "name": "claude-app", "state": "removed", "error": ""})
	h.waitText("The sandbox claude-app is not there any more. Press Esc to go back.")
}

// attachCall is one call of Options.Attach.
type attachCall struct {
	sandbox string
	session Session
}

// fakeAttach records the calls of Options.Attach, and returns err.
type fakeAttach struct {
	mu    sync.Mutex
	calls []attachCall
	err   error
}

func (f *fakeAttach) attach(_ context.Context, sandbox string, s Session) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, attachCall{sandbox, s})
	return f.err
}

func (f *fakeAttach) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *fakeAttach) list() []attachCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]attachCall(nil), f.calls...)
}

// TestAttach checks the keys a, c and t: the dashboard gives the terminal to
// Options.Attach, and comes back with the result.
func TestAttach(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	fa := &fakeAttach{}
	h.start(func(o *Options) { o.Attach = fa.attach })
	h.waitReady()
	h.press("a")
	h.waitText("Back from the agent session of claude-app.")
	h.press("down", "t")
	h.waitText("Back from the shell in codex-tools.")
	h.press("c")
	h.waitText("Back from the agent session of codex-tools.")

	// The detail view attaches too.
	h.press("up", "enter")
	h.waitText("claude-app is running.")
	fa.setErr(errors.New("the session \x1b[2Jended"))
	h.press("a")
	h.waitText("Cannot attach to claude-app: the session")
	if strings.Contains(h.frame(), "\x1b") {
		t.Errorf("the banner has an escape character: %q", h.frame())
	}
	h.press("t")
	h.waitText("Cannot open a shell in claude-app:")
	h.press("c")
	h.waitText("Cannot attach to claude-app: the session")

	want := []attachCall{
		{"claude-app", SessionAgent}, {"codex-tools", SessionShell}, {"codex-tools", SessionContinue},
		{"claude-app", SessionAgent}, {"claude-app", SessionShell}, {"claude-app", SessionContinue},
	}
	if got := fa.list(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("calls = %v, want %v", got, want)
	}

	// An error that wraps ErrQuit stops the dashboard.
	fa.setErr(fmt.Errorf("SIGTERM: %w", ErrQuit))
	h.press("a")
	h.tm.WaitFinished(t)
}

// TestAttachDone checks the message after an attach.
func TestAttachDone(t *testing.T) {
	tests := []struct {
		s    Session
		err  error
		want tea.Msg
	}{
		{SessionAgent, nil, statusMsg{text: "Back from the agent session of box."}},
		{SessionContinue, nil, statusMsg{text: "Back from the agent session of box."}},
		{SessionShell, nil, statusMsg{text: "Back from the shell in box."}},
		{SessionAgent, fmt.Errorf("signal: %w", ErrInterrupted), tea.InterruptMsg{}},
		{SessionShell, fmt.Errorf("signal: %w", ErrQuit), tea.QuitMsg{}},
	}
	for _, tt := range tests {
		if got := attachDone("box", tt.s, tt.err); got != tt.want {
			t.Errorf("attachDone(%v, %v) = %#v, want %#v", tt.s, tt.err, got, tt.want)
		}
	}
	boom := errors.New("boom")
	if got, ok := attachDone("b\x1bx", SessionAgent, boom).(errorMsg); !ok || got.err != boom || strings.Contains(got.what, "\x1b") {
		t.Errorf("attachDone with an error = %#v", got)
	}
}

// TestDetailDisplay checks the Display line of the detail view: the
// screen size, the state of the VNC server and the command.
func TestDetailDisplay(t *testing.T) {
	h := newHarness(t)
	run := sandbox("claude-app", "claude", api.SandboxStateRunning, "/home/me/src/app")
	run.Display = &api.DisplaySize{Width: 1280, Height: 800}
	h.srv.AddSandbox(run)
	stopped := sandbox("codex-tools", "codex", api.SandboxStateStopped, "/home/me/src/tools")
	stopped.Display = &api.DisplaySize{Width: 800, Height: 600}
	h.srv.AddSandbox(stopped)
	h.start()
	h.waitReady()
	h.press("enter")
	h.waitText("> claude-app")
	h.waitText("1280x800, ready: sandpit display claude-app")
	if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/claude-app/display")); n == 0 {
		t.Error("the detail view did not read the display")
	}
	h.press("esc", "down", "enter")
	h.waitText("> codex-tools")
	h.waitText("800x600, off until the sandbox starts")
	if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/codex-tools/display")); n != 0 {
		t.Errorf("the detail view read the display of a stopped sandbox %d times", n)
	}
}
