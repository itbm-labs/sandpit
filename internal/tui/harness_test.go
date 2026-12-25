package tui

import (
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// The size of the test terminal.
const (
	testWidth  = 100
	testHeight = 30
)

// testClock is a clock that a test moves.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock() *testClock {
	return &testClock{t: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// harness runs the dashboard in a Bubble Tea test program against the
// fake daemon of clienttest.
type harness struct {
	t     *testing.T
	srv   *clienttest.Server
	clock *testClock
	env   map[string]string
	tm    *teatest.TestModel
}

// newHarness makes a fake daemon with no sandboxes.
func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{t: t, srv: clienttest.New(t), clock: newTestClock(), env: map[string]string{"NO_COLOR": "1"}}
}

// start starts the dashboard. opts can change the options.
func (h *harness) start(opts ...func(*Options)) {
	h.t.Helper()
	c, err := client.New(h.srv.Host(), client.WithPollInterval(2*time.Millisecond, 10*time.Millisecond))
	if err != nil {
		h.t.Fatal(err)
	}
	o := Options{
		Client:  c,
		Getenv:  func(k string) string { return h.env[k] },
		Refresh: time.Hour,
		Now:     h.clock.now,
	}
	for _, f := range opts {
		f(&o)
	}
	h.startModel(NewModel(o))
}

func (h *harness) startModel(m tea.Model, opts ...teatest.TestOption) {
	h.t.Helper()
	opts = append([]teatest.TestOption{teatest.WithInitialTermSize(testWidth, testHeight)}, opts...)
	h.tm = teatest.NewTestModel(h.t, m, opts...)
	h.t.Cleanup(func() {
		_ = h.tm.Quit()
		h.tm.WaitFinished(h.t, teatest.WithFinalTimeout(5*time.Second))
	})
}

// inspect runs f on the model in the event loop of the program.
func (h *harness) inspect(f func(*model)) {
	h.t.Helper()
	done := make(chan struct{})
	h.tm.Send(inspectMsg(func(m *model) {
		f(m)
		close(done)
	}))
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		h.t.Fatal("the model did not answer")
	}
}

// frame returns the screen.
func (h *harness) frame() string {
	h.t.Helper()
	var s string
	h.inspect(func(m *model) { s = m.render() })
	return s
}

// waitFor waits until cond is true.
func (h *harness) waitFor(what string, cond func(*model) bool) {
	h.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		ok := false
		h.inspect(func(m *model) { ok = cond(m) })
		if ok {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timeout: %s. The screen:\n%s", what, h.frame())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitText waits until the screen has text.
func (h *harness) waitText(text string) {
	h.t.Helper()
	h.waitFor("the screen shows "+text, func(m *model) bool { return strings.Contains(m.render(), text) })
}

// waitReady waits for the first list and a live event stream.
func (h *harness) waitReady() {
	h.t.Helper()
	h.waitFor("the first list and the event stream", func(m *model) bool {
		return m.e.loaded && m.e.stream != nil && m.e.stream.up && !m.e.listing
	})
}

// waitIdle waits until no list runs.
func (h *harness) waitIdle() {
	h.t.Helper()
	h.waitFor("the end of the list", func(m *model) bool { return !m.e.listing })
}

// press sends keys. Each argument is one key, as KeyPressMsg.String gives
// it.
func (h *harness) press(keys ...string) {
	h.t.Helper()
	for _, k := range keys {
		h.tm.Send(keyMsg(k))
	}
}

// keyMsg returns the key message of a key name.
func keyMsg(k string) tea.KeyPressMsg {
	switch k {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "shift+tab":
		return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	r := []rune(k)
	return tea.KeyPressMsg{Code: r[0], Text: k}
}

// golden compares the screen with testdata/<test name>.golden. Run the
// tests with -update to write the files again.
func (h *harness) golden() {
	h.t.Helper()
	teatest.RequireEqualOutput(h.t, []byte(h.frame()+"\n"))
}

// goldenSub compares the screen with testdata/<test name>/<name>.golden in
// a subtest.
func (h *harness) goldenSub(name string) {
	h.t.Helper()
	frame := h.frame()
	h.t.Run(name, func(t *testing.T) { teatest.RequireEqualOutput(t, []byte(frame+"\n")) })
}

// sgr matches an SGR escape sequence (colours and text attributes).
var sgr = regexp.MustCompile(`\x1b\[[0-9;:]*m`)

// sandbox returns a sandbox for the fake daemon.
func sandbox(name, agent string, state api.SandboxState, ws string) api.Sandbox {
	sb := api.Sandbox{
		Id:        "id-" + name,
		Name:      name,
		Agent:     agent,
		State:     state,
		CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
	}
	if ws != "" {
		sb.Workspace = &ws
	}
	cpus := 2
	sb.Resources.Cpus = &cpus
	return sb
}

func ptr[T any](v T) *T { return &v }
