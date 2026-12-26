package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// addThree adds three sandboxes to the fake daemon: one running with a use
// of CPU and memory, one stopped and one with an error.
func (h *harness) addThree() {
	run := sandbox("claude-app", "claude", api.SandboxStateRunning, "/home/me/src/app")
	run.MemoryUsageBytes = ptr(int64(512 << 20))
	h.srv.AddSandbox(run)
	h.srv.AddSandbox(sandbox("codex-tools", "codex", api.SandboxStateStopped, "/home/me/src/tools"))
	bad := sandbox("gemini-docs", "gemini", api.SandboxStateError, "/home/me/a/very/long/path/to/the/folder/of/the/docs/project")
	bad.Error = ptr("the guest agent did not answer in 30s")
	h.srv.AddSandbox(bad)
	h.srv.Lock()
	h.srv.CPUUsage = map[string]int64{"claude-app": 10e9}
	h.srv.Unlock()
}

// setCPU sets the CPU time of a sandbox in the fake daemon.
func (h *harness) setCPU(name string, ns int64) {
	h.srv.Lock()
	h.srv.CPUUsage[name] = ns
	h.srv.Unlock()
}

// lists counts the list calls.
func (h *harness) lists() int { return len(h.srv.RequestsTo("GET", "/v1/sandboxes")) }

// TestSandboxes checks the Sandboxes tab: the list with the use of CPU and
// memory, the selection, the filter and the full help.
func TestSandboxes(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	if got := h.srv.RequestsTo("GET", "/v1/sandboxes")[0].Query; got != "usage=true" {
		t.Errorf("list query = %q, want usage=true", got)
	}
	// A second list 2 s later gives the use of CPU: 1 s of CPU time in
	// 2 s on 2 CPUs is 25 %.
	h.clock.add(2 * time.Second)
	h.setCPU("claude-app", 11e9)
	h.press("r")
	h.waitText("25.0%")
	h.waitIdle()
	h.goldenSub("list")

	h.press("down", "down")
	h.waitText("guest agent did not answer")
	h.goldenSub("error")

	h.press("/", "c", "o")
	h.waitText("Filter: co_")
	h.press("enter")
	h.waitFor("the filter", func(m *model) bool { return !m.filtering })
	h.goldenSub("filter")
	h.press("esc")
	h.waitText("3 sandboxes, 1 running")

	h.press("?")
	h.waitText("Keys")
	h.goldenSub("help")
	h.press("esc")
	h.waitText("3 sandboxes, 1 running")
}

// TestEmpty checks the screens with no sandboxes.
func TestEmpty(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	h.waitText("No sandboxes. Start one with: sandpit run AGENT")
	h.golden()
}

// TestLiveEvents checks that the first connection of the event stream makes
// a new list, and that the events change the rows with no new list. An
// event of an unknown sandbox and a batch with dropped events make a new
// list.
func TestLiveEvents(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	before := h.lists()
	// The first list can come before the event stream connects, so the
	// first connection makes a second list.
	if before != 2 {
		t.Errorf("lists after the first connection = %d, want 2", before)
	}

	h.srv.Publish("sandbox.state", "codex-tools", map[string]any{"id": "id-codex-tools", "name": "codex-tools", "state": "starting", "error": ""})
	h.srv.Publish("sandbox.state", "gemini-docs", map[string]any{"id": "id-gemini-docs", "name": "gemini-docs", "state": "removed", "error": ""})
	h.waitFor("the events", func(m *model) bool {
		return len(m.e.rows) == 2 && m.e.rows[1].sb.State == api.SandboxStateStarting
	})
	if got := h.lists(); got != before {
		t.Errorf("the events made %d lists, want none", got-before)
	}
	h.golden()

	// An event of a sandbox that the dashboard does not know makes a new
	// list.
	h.srv.AddSandbox(sandbox("new-one", "claude", api.SandboxStateRunning, ""))
	h.srv.Publish("sandbox.state", "new-one", map[string]any{"id": "id-new-one", "name": "new-one", "state": "running", "error": ""})
	h.waitText("new-one")

	// An error event shows the error of the sandbox.
	h.srv.Publish("sandbox.state", "codex-tools", map[string]any{"id": "id-codex-tools", "name": "codex-tools", "state": "error", "error": "no space left"})
	h.waitFor("the error", func(m *model) bool {
		i := m.e.find("id-codex-tools", "")
		return i >= 0 && m.e.rows[i].sb.Error != nil && *m.e.rows[i].sb.Error == "no space left"
	})

	// A batch from which the feed dropped events makes a new list.
	h.waitIdle()
	before = h.lists()
	h.inspect(func(m *model) {
		f := m.e.feed
		f.mu.Lock()
		f.pending = append(f.pending, api.Event{Type: "test"})
		f.over = true
		f.mu.Unlock()
		f.signal()
	})
	h.waitFor("a list after dropped events", func(*model) bool { return h.lists() > before })
}

// TestEventBatches checks that the feed gives events at most 10 times a
// second, and that it drops the oldest events when too many wait.
func TestEventBatches(t *testing.T) {
	f := newFeed()
	ctx := context.Background()
	f.push(api.Event{Seq: 1})
	first := f.next(ctx)().(feedMsg)
	if len(first.events) != 1 || first.over {
		t.Fatalf("first batch = %+v", first)
	}
	startNext := time.Now()
	for i := range maxPending + 5 {
		f.push(api.Event{Seq: int64(i + 2)})
	}
	second := f.next(ctx)().(feedMsg)
	if d := time.Since(startNext); d < batchEvery-10*time.Millisecond {
		t.Errorf("the second batch came after %s, want %s or more", d, batchEvery)
	}
	if len(second.events) != maxPending || !second.over || second.events[0].Seq != 7 {
		t.Errorf("second batch has %d events from %d, over %v; want %d events from 7, over", len(second.events), second.events[0].Seq, second.over, maxPending)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if msg := f.next(cctx)(); msg != nil {
		t.Errorf("next after the end of the context = %v", msg)
	}
}

// TestActions checks start, stop and remove with its question.
func TestActions(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()

	// Start on a running sandbox sends nothing.
	h.press("s")
	h.waitText("claude-app is already running.")
	h.press("S")
	h.waitText("Stopped claude-app.")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/stop")); n != 1 {
		t.Errorf("stop requests = %d, want 1", n)
	}
	h.waitFor("the stopped state", func(m *model) bool { return m.e.rows[0].sb.State == api.SandboxStateStopped })
	h.press("s")
	h.waitText("Started claude-app.")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/start")); n != 1 {
		t.Errorf("start requests = %d, want 1", n)
	}
	h.waitFor("the running state", func(m *model) bool { return m.e.rows[0].sb.State == api.SandboxStateRunning })

	// Remove asks first. n cancels.
	h.press("x")
	h.waitText("Remove the sandbox claude-app?")
	h.golden()
	h.press("n")
	h.waitFor("no question", func(m *model) bool { return m.e.prompt == nil })
	if n := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/claude-app")); n != 0 {
		t.Errorf("remove requests after no = %d", n)
	}
	// Other keys do not answer the question. The question takes the key
	// that comes just after x.
	h.press("x", "q", "enter", "S")
	h.waitText("Remove the sandbox claude-app?")
	h.press("y")
	h.waitText("Removed claude-app.")
	reqs := h.srv.RequestsTo("DELETE", "/v1/sandboxes/claude-app")
	if len(reqs) != 1 || reqs[0].Query != "force=true" {
		t.Fatalf("remove requests = %+v, want one with force=true", reqs)
	}
	h.waitFor("the removed row", func(m *model) bool { return m.e.find("", "claude-app") < 0 })
}

// TestActionError checks that a failed action shows its error, and that a
// key hides it.
func TestActionError(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	h.press("down")
	h.waitFor("the second row", func(m *model) bool { return m.tabs[0].(*sandboxesTab).cursor == "codex-tools" })
	h.srv.Lock()
	delete(h.srv.Sandboxes, "id-codex-tools")
	h.srv.Unlock()
	h.press("s")
	h.waitText(`Cannot start codex-tools: sandbox "codex-tools" not found`)
	// The list after the error can come after the banner.
	h.waitFor("the list without codex-tools", func(m *model) bool { return m.e.find("", "codex-tools") < 0 })
	h.golden()
	h.press("up")
	h.waitFor("no banner", func(m *model) bool { return m.e.banner == "" })
}

// TestUnreachable checks the banner when the daemon stops, and that a list
// that works hides it.
func TestUnreachable(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	// The banner shows the last error only: no list of the approvals fails
	// after the list of the sandboxes.
	h.waitFor("the end of the list of the approvals", func(m *model) bool { return !approvalsTabOf(m).listing })
	h.srv.Close()
	h.waitText("reconnecting")
	h.tm.Send(tickMsg{})
	h.waitText("Cannot list the sandboxes: cannot connect to the Sandpit daemon")
	// The rows of the last list stay.
	if !strings.Contains(h.frame(), "codex-tools") {
		t.Errorf("the rows went away:\n%s", h.frame())
	}
}

// TestReconnect checks that the event stream connects again with
// Last-Event-ID, and lists the sandboxes again.
func TestReconnect(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.srv.Lock()
	h.srv.DropEventsAfter = 1
	h.srv.Unlock()
	h.start()
	h.waitReady()
	before := h.lists()
	h.srv.Publish("sandbox.state", "codex-tools", map[string]any{"id": "id-codex-tools", "name": "codex-tools", "state": "running", "error": ""})
	h.waitText("reconnecting")
	h.waitFor("a new connection and a new list", func(m *model) bool {
		return m.e.stream.up && h.lists() > before
	})
	h.srv.Lock()
	ids := append([]string(nil), h.srv.LastEventIDs...)
	h.srv.Unlock()
	if len(ids) < 2 || ids[0] != "" || ids[1] != "1" {
		t.Errorf("Last-Event-ID of the connections = %q, want \"\" then \"1\"", ids)
	}
}

// TestHostileText checks that control characters and bidi controls from
// the daemon show as escapes.
func TestHostileText(t *testing.T) {
	h := newHarness(t)
	sb := sandbox("evil\x1b[2J\x1b]52;c;AAAA\x07name", "agent\u202eexe", api.SandboxStateError, "/ws/\x1b[31mred\u2066")
	sb.Error = ptr("bad\u009b31m\nsecond line \xff")
	sb.Backend = "gvisor\x07"
	h.srv.AddSandbox(sb)
	h.start()
	h.waitReady()
	frame := h.frame()
	for _, bad := range []string{"\x1b", "\x07", "\x9b", "\u202e", "\u2066"} {
		if strings.Contains(frame, bad) {
			t.Errorf("the screen has the raw character %q:\n%s", bad, frame)
		}
	}
	for _, want := range []string{`evil\x1b[2J\x1b]52;c;AAAA\aname`, `agent\u202e…`, "bad\\u009b31m\\nsecond line \ufffd", `gvisor\a`} {
		if !strings.Contains(frame, want) {
			t.Errorf("the screen does not have %q:\n%s", want, frame)
		}
	}
	h.golden()
}

// TestResize checks a narrow terminal: the backend and memory columns go
// away first.
func TestResize(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	h.tm.Send(tea.WindowSizeMsg{Width: 64, Height: 12})
	h.waitFor("the new size", func(m *model) bool { return m.width == 64 })
	h.golden()
	h.tm.Send(tea.WindowSizeMsg{Width: testWidth, Height: testHeight})
	h.waitFor("the size", func(m *model) bool { return m.width == testWidth })
}

// TestScroll checks that the selection stays on the screen.
func TestScroll(t *testing.T) {
	h := newHarness(t)
	for i := range 40 {
		h.srv.AddSandbox(sandbox(fmt.Sprintf("box-%02d", i), "claude", api.SandboxStateStopped, ""))
	}
	h.start()
	h.waitReady()
	h.press("G")
	h.waitText("> box-39")
	h.press("up", "up")
	h.waitText("> box-37")
	h.golden()
	h.press("g")
	h.waitText("> box-00")
}

// TestSelectFirst checks Options.Sandbox.
func TestSelectFirst(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start(func(o *Options) { o.Sandbox = "gemini-docs" })
	h.waitReady()
	h.waitText("> gemini-docs")

	// Options.Sandbox can be an ID.
	h1 := newHarness(t)
	h1.addThree()
	h1.start(func(o *Options) { o.Sandbox = "id-codex-tools" })
	h1.waitReady()
	h1.waitText("> codex-tools")

	h2 := newHarness(t)
	h2.start(func(o *Options) { o.Sandbox = "nosuch" })
	h2.waitText(`Cannot show the sandbox: sandbox "nosuch" not found`)
}

// TestQuit checks that q and Ctrl-C end the program.
func TestQuit(t *testing.T) {
	for _, k := range []string{"q", "ctrl+c"} {
		t.Run(k, func(t *testing.T) {
			h := newHarness(t)
			h.start()
			h.waitReady()
			h.press(k)
			m := h.tm.FinalModel(t, teatest.WithFinalTimeout(5*time.Second)).(*model)
			if m.e.ctx.Err() == nil {
				t.Error("the event stream did not stop")
			}
		})
	}
	// Ctrl-C quits also when a question is open.
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	h.press("x")
	h.waitText("Remove the sandbox")
	h.press("ctrl+c")
	h.tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
	if n := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/claude-app")); n != 0 {
		t.Errorf("Ctrl-C removed the sandbox")
	}
}

// TestNoColor checks that NO_COLOR and TERM=dumb give no SGR sequence at
// all, even when the terminal can show colours, and that the dashboard
// has colours otherwise.
func TestNoColor(t *testing.T) {
	tests := []struct {
		name   string
		env    map[string]string
		colour bool
	}{
		{"no-color", map[string]string{"NO_COLOR": "1", "TERM": "xterm-256color"}, false},
		{"no-color-any-value", map[string]string{"NO_COLOR": "false", "TERM": "xterm-256color"}, false},
		{"dumb", map[string]string{"TERM": "dumb"}, false},
		{"colour", map[string]string{"TERM": "xterm-256color"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.env = tt.env
			h.addThree()
			c, err := client.New(h.srv.Host())
			if err != nil {
				t.Fatal(err)
			}
			m := NewModel(Options{Client: c, Getenv: func(k string) string { return h.env[k] }, Refresh: time.Hour, Now: h.clock.now})
			h.startModel(m, teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.TrueColor)))
			h.waitReady()
			h.press("x")
			h.waitText("Remove the sandbox")
			h.press("n", "?")
			h.waitText("Keys")
			h.press("q")
			out, err := io.ReadAll(h.tm.FinalOutput(t, teatest.WithFinalTimeout(5*time.Second)))
			if err != nil {
				t.Fatal(err)
			}
			if got := sgr.Match(out); got != tt.colour {
				t.Errorf("the output has SGR sequences: %v, want %v", got, tt.colour)
			}
		})
	}
}

// TestDumbBorders checks that TERM=dumb gives ASCII borders and rules.
func TestDumbBorders(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"TERM": "dumb"}
	h.addThree()
	h.start()
	h.waitReady()
	h.press("x")
	h.waitText("Remove the sandbox")
	frame := h.frame()
	for _, r := range frame {
		if r > 0x7e && r != '…' && r != '·' && r != '•' && r != '↑' && r != '↓' {
			t.Fatalf("the screen has the character %q with TERM=dumb:\n%s", r, frame)
		}
	}
}

// TestRun checks Run with a reader as the terminal: q quits, and NO_COLOR
// gives no SGR sequence.
func TestRun(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	c, err := client.New(h.srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	in, inW := io.Pipe()
	var out lockedWriter
	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), Options{Client: c, Stdin: in, Stdout: &out, Getenv: func(k string) string {
			return map[string]string{"NO_COLOR": "1", "TERM": "xterm-256color"}[k]
		}})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "codex-tools") {
		if time.Now().After(deadline) {
			t.Fatalf("no sandboxes on the screen:\n%q", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := inW.Write([]byte("q")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end after q")
	}
	if sgr.MatchString(out.String()) {
		t.Errorf("the output with NO_COLOR has SGR sequences")
	}

	// The end of the context ends Run.
	ctx, cancel := context.WithCancel(context.Background())
	in2, _ := io.Pipe()
	done2 := make(chan error, 1)
	go func() { done2 <- Run(ctx, Options{Client: c, Stdin: in2, Stdout: io.Discard}) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done2:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run after cancel = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end with its context")
	}

	if err := Run(context.Background(), Options{}); err == nil {
		t.Error("Run with no client did not fail")
	}
}

// lockedWriter is a strings.Builder that is safe for concurrent use.
type lockedWriter struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// TestCPUSamples checks the use of CPU from two lists.
func TestCPUSamples(t *testing.T) {
	c := newCPUSamples(4)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sb := api.Sandbox{Id: "a", State: api.SandboxStateRunning, CpuUsageNs: ptr(int64(1e9))}
	two := sb
	two.Resources.Cpus = ptr(2)
	if rows := c.rows([]api.Sandbox{sb}, t0); rows[0].cpu != nil {
		t.Fatalf("first sample has a CPU use")
	}
	// The same time gives no value and keeps the first sample.
	sb.CpuUsageNs = ptr(int64(2e9))
	if rows := c.rows([]api.Sandbox{sb}, t0); rows[0].cpu != nil {
		t.Fatalf("a sample at the same time has a CPU use")
	}
	// 2 s of CPU time in 1 s on 4 CPUs is 50 %.
	sb.CpuUsageNs = ptr(int64(3e9))
	if rows := c.rows([]api.Sandbox{sb}, t0.Add(time.Second)); rows[0].cpu == nil || *rows[0].cpu != 50 {
		t.Fatalf("cpu = %v, want 50", rows[0].cpu)
	}
	// The CPUs of the sandbox count, and the value is at most 100.
	two.CpuUsageNs = ptr(int64(13e9))
	if rows := c.rows([]api.Sandbox{two}, t0.Add(2*time.Second)); rows[0].cpu == nil || *rows[0].cpu != 100 {
		t.Fatalf("cpu = %v, want 100", rows[0].cpu)
	}
	// A counter that goes back (a new start) gives no value.
	two.CpuUsageNs = ptr(int64(1e9))
	if rows := c.rows([]api.Sandbox{two}, t0.Add(3*time.Second)); rows[0].cpu != nil {
		t.Fatalf("a counter that went back has a CPU use")
	}
	// A stopped sandbox has no value and loses its sample.
	stopped := two
	stopped.State = api.SandboxStateStopped
	c.rows([]api.Sandbox{stopped}, t0.Add(4*time.Second))
	if _, ok := c.last["a"]; ok {
		t.Error("a stopped sandbox keeps its sample")
	}
	// A sandbox that is gone loses its sample.
	c.rows([]api.Sandbox{sb}, t0.Add(5*time.Second))
	c.rows(nil, t0.Add(6*time.Second))
	if len(c.last) != 0 {
		t.Errorf("samples of gone sandboxes = %v", c.last)
	}
}

// TestTextHelpers checks the cut and pad helpers.
func TestTextHelpers(t *testing.T) {
	tests := []struct{ got, want string }{
		{truncate("hello", 10), "hello"},
		{truncate("hello world", 8), "hello w…"},
		{truncate("日本語テキスト", 7), "日本語…"},
		{truncate("x", 0), ""},
		{truncateLeft("/home/me/project", 10), "…e/project"},
		{truncateLeft("short", 10), "short"},
		{truncateLeft("abc", 0), ""},
		{pad("ab", 4), "ab  "},
		{pad("abcdef", 4), "abc…"},
		{padLeft("ab", 4), "  ab"},
		{humanSize(512), "512 B"},
		{humanSize(1536), "1.5 KiB"},
		{humanSize(512 << 20), "512.0 MiB"},
		{humanSize(3 << 30), "3.0 GiB"},
	}
	for i, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%d: got %q, want %q", i, tt.got, tt.want)
		}
	}
	if got := wrap("one two three four", 9); strings.Join(got, "|") != "one two|three|four" {
		t.Errorf("wrap = %q", got)
	}
	if got := wrap("", 9); len(got) != 1 || got[0] != "" {
		t.Errorf("wrap of empty text = %q", got)
	}
	// A long word breaks into parts, so that the full text shows (for
	// example the host of a rule).
	if got := wrap("averyveryverylongword x", 6); strings.Join(got, "|") != "averyv|eryver|ylongw|ord x" {
		t.Errorf("wrap of a long word = %q", got)
	}
	if got := wrap("ab 界界界 c", 3); strings.Join(got, "|") != "ab|界|界|界|c" {
		t.Errorf("wrap of wide characters = %q", got)
	}
}

// TestWithDefaults checks the defaults of the options.
func TestWithDefaults(t *testing.T) {
	o := withDefaults(Options{})
	if o.Refresh != DefaultRefresh || o.Now == nil || o.Getenv == nil || o.Stdin == nil || o.Stdout == nil {
		t.Errorf("defaults = %+v", o)
	}
	if o := withDefaults(Options{Refresh: time.Millisecond}); o.Refresh != MinRefresh {
		t.Errorf("refresh = %s, want %s", o.Refresh, MinRefresh)
	}
}

// TestRemovePrompt checks the lines of the remove question: a running
// sandbox stops first, and changes that are not applied and the commits of
// a clone are lost.
func TestRemovePrompt(t *testing.T) {
	e := newEnv(context.Background(), withDefaults(Options{}))
	defer e.cancel()
	tab := newSandboxesTab(e).(*sandboxesTab)
	sb := sandbox("evil\x1bname", "claude", api.SandboxStateRunning, "")
	sb.Mode = api.Clone
	sb.Clone = &api.CloneInfo{Ready: true}
	sb.Review = &api.ReviewInfo{Pending: 1}
	p := tab.removePrompt(sb)
	if p.question != `Remove the sandbox evil\x1bname?` {
		t.Errorf("question = %q", p.question)
	}
	got := strings.Join(p.lines, "\n")
	for _, want := range []string{
		"Sandpit stops it first.",
		"The changes that you did not apply are lost (1 change).",
		"Commits that are not on the host are lost.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lines %q do not have %q", got, want)
		}
	}
	for _, tc := range []struct {
		clone api.CloneInfo
		want  string
	}{
		{api.CloneInfo{Ready: false}, ""},
		{api.CloneInfo{Ready: true, Unchecked: new(bool), UnfetchedCommits: new(int)}, ""},
		{api.CloneInfo{Ready: true, Unchecked: new(bool), UnfetchedCommits: ptr(1), UncommittedFiles: ptr(2)},
			"The clone has 1 commit that is not on the host and 2 files that are not committed. This work is lost."},
		{api.CloneInfo{Ready: true, UncommittedFiles: ptr(2)},
			"At the last check, the clone had 2 files that are not committed. This work is lost.\nCommits that are not on the host are lost."},
	} {
		sb.Clone = &tc.clone
		if got := strings.Join(cloneRemoveLines(sb), "\n"); got != tc.want {
			t.Errorf("clone %+v: lines %q, want %q", tc.clone, got, tc.want)
		}
	}
	for r, want := range map[api.ReviewInfo]string{
		{Unchecked: ptr(true)}:             "Changes that you did not apply are lost.",
		{Pending: 2, Unchecked: ptr(true)}: "The changes that you did not apply are lost (2 changes, or more).",
	} {
		sb.Review = &r
		if got := strings.Join(tab.removePrompt(sb).lines, "\n"); !strings.Contains(got, want) {
			t.Errorf("review %+v: lines %q, want %q", r, got, want)
		}
	}
	sb.State = api.SandboxStateStopped
	sb.Mode = api.Direct
	sb.Review = &api.ReviewInfo{Pending: 3}
	got = strings.Join(tab.removePrompt(sb).lines, "\n")
	if strings.Contains(got, "stops it first") || strings.Contains(got, "clone") || !strings.Contains(got, "(3 changes)") || strings.Contains(got, "conversations") {
		t.Errorf("lines of a stopped sandbox = %q", got)
	}
	sb.Worktree = &api.WorktreeInfo{Repository: "/src", Branch: "x"}
	got = strings.Join(tab.removePrompt(sb).lines, "\n")
	if want := `The Git worktree and its branch stay on the host. To remove them too, use sandpit rm --worktree evil\x1bname.`; !strings.Contains(got, want) {
		t.Errorf("lines of a sandbox with a worktree = %q, want %q", got, want)
	}
	gap := "The history can miss conversations of the agent."
	sb.HistoryGap = &gap
	if got = strings.Join(tab.removePrompt(sb).lines, "\n"); !strings.Contains(got, gap+"\nTo copy the conversations first,") {
		t.Errorf("lines of a sandbox with lost conversations = %q", got)
	}
}

// TestProgramEnv checks that the values of getenv replace NO_COLOR and TERM
// of the process, and that the other variables stay.
func TestProgramEnv(t *testing.T) {
	process := []string{"TERM=dumb", "A=1", "NO_COLOR=1", "TERMINFO=/x"}
	for _, c := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"colours", map[string]string{"TERM": "xterm-256color"}, []string{"A=1", "TERMINFO=/x", "TERM=xterm-256color"}},
		{"no colours", map[string]string{"TERM": "xterm", "NO_COLOR": "yes"}, []string{"A=1", "TERMINFO=/x", "NO_COLOR=yes", "TERM=xterm"}},
		{"not set", nil, []string{"A=1", "TERMINFO=/x"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := programEnv(process, func(k string) string { return c.env[k] })
			if !slices.Equal(got, c.want) {
				t.Errorf("programEnv = %q, want %q", got, c.want)
			}
		})
	}
	if process[0] != "TERM=dumb" {
		t.Error("programEnv changed its argument")
	}
}
