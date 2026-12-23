package mcpgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// stdioSecret is a secret value that the fake stdio server puts in its
// error output, its error answers and its progress messages.
const stdioSecret = "stdio-secret-value-4b8e2f"

func stdioRedact(s string) string { return strings.ReplaceAll(s, stdioSecret, "[redacted]") }

// stdioDef returns a definition of a stdio server.
func stdioDef() mcpdef.Server {
	return mcpdef.Server{Name: "files", Scope: "box", Transport: mcpdef.TransportStdio, Command: []string{"files"}}
}

// fakeProc is a fake process of a stdio server: two pipes and an end.
type fakeProc struct {
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	done    chan struct{}
	once    sync.Once
	killed  atomic.Bool

	mu     sync.Mutex
	code   int
	stderr string
	byHost bool
}

func newFakeProc() *fakeProc {
	p := &fakeProc{done: make(chan struct{}), code: -1}
	p.stdinR, p.stdinW = io.Pipe()
	p.stdoutR, p.stdoutW = io.Pipe()
	return p
}

func (p *fakeProc) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeProc) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeProc) Done() <-chan struct{} { return p.done }

func (p *fakeProc) Stderr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stderr
}

func (p *fakeProc) ExitCode() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.code
}

func (p *fakeProc) StoppedByHost() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.byHost
}

func (p *fakeProc) Kill() {
	p.killed.Store(true)
	p.end(-1, false)
}

func (p *fakeProc) setStderr(s string) {
	p.mu.Lock()
	p.stderr = s
	p.mu.Unlock()
}

// end ends the process: its standard output ends, then Done closes.
func (p *fakeProc) end(code int, byHost bool) {
	p.once.Do(func() {
		p.mu.Lock()
		p.code, p.byHost = code, byHost
		p.mu.Unlock()
		_ = p.stdoutW.Close()
		_ = p.stdinR.Close()
		close(p.done)
	})
}

func (p *fakeProc) ended() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// stdioNoise are the lines that the fake server writes between its
// messages. The upstream drops all of them.
var stdioNoise = []string{
	"INFO the server is ready\n",
	"\n",
	"  \r\n",
	"\"a JSON string\"\n",
	"{\"broken\n",
	"12345\n",
	"[1,2\n",
}

// noisyWriter writes a line of noise before each line of the server.
type noisyWriter struct {
	w     io.WriteCloser
	mu    sync.Mutex
	inner bool
	n     int
}

func (n *noisyWriter) Write(p []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.inner {
		if _, err := io.WriteString(n.w, stdioNoise[n.n%len(stdioNoise)]); err != nil {
			return 0, err
		}
		n.n++
	}
	k, err := n.w.Write(p)
	if k > 0 {
		n.inner = p[k-1] != '\n'
	}
	return k, err
}

func (n *noisyWriter) Close() error { return n.w.Close() }

// stdioHarness starts fake processes with an MCP server.
type stdioHarness struct {
	t    *testing.T
	srv  *mcp.Server
	logs syncBuffer

	mu    sync.Mutex
	procs []*fakeProc
	// startFn, when set, starts the process in place of the default: a
	// process with the MCP server. n counts the starts from 0.
	startFn func(ctx context.Context, n int) (StdioProcess, error)
	// seen is closed by the test when it got the progress message.
	seen chan struct{}
	// clock is the time of the runner.
	clock time.Time
}

func newStdioHarness(t *testing.T) *stdioHarness {
	h := &stdioHarness{t: t, seen: make(chan struct{}), clock: time.Unix(1_700_000_000, 0)}
	h.srv = mcp.NewServer(&mcp.Implementation{Name: "fake-stdio", Version: "1"}, nil)
	schema := map[string]any{"type": "object"}
	h.srv.AddTool(&mcp.Tool{Name: "echo", InputSchema: schema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
			return textResult("echo:" + args.Text), nil
		})
	h.srv.AddTool(&mcp.Tool{Name: "fail", InputSchema: schema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "failed with " + stdioSecret}
		})
	h.srv.AddTool(&mcp.Tool{Name: "progress", InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			token := req.Params.GetProgressToken()
			if token == nil {
				return nil, errors.New("the request has no progress token")
			}
			if err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token, Progress: 1, Total: 2, Message: "step " + stdioSecret,
			}); err != nil {
				return nil, err
			}
			select {
			case <-h.seen:
			case <-time.After(10 * time.Second):
				return nil, errors.New("the progress message did not arrive")
			}
			return textResult("done"), nil
		})
	h.srv.AddTool(&mcp.Tool{Name: "crash", InputSchema: schema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			p := h.last()
			p.setStderr("panic: the token " + stdioSecret + " is wrong\n\tat main.go:12")
			p.end(3, false)
			return textResult("never"), nil
		})
	return h
}

// serve starts a process with the MCP server.
func (h *stdioHarness) serve() *fakeProc {
	p := newFakeProc()
	go func() {
		t := &mcp.IOTransport{Reader: p.stdinR, Writer: &noisyWriter{w: p.stdoutW}}
		ss, err := h.srv.Connect(context.Background(), t, nil)
		if err != nil {
			p.end(2, false)
			return
		}
		_ = ss.Wait()
		p.end(0, false)
	}()
	return p
}

func (h *stdioHarness) start(ctx context.Context, sb Sandbox, srv mcpdef.Server) (StdioProcess, error) {
	if sb.Name != testSandbox.Name || srv.Key() != stdioDef().Key() {
		h.t.Errorf("start for %s and %s", sb.Name, srv.Key())
	}
	h.mu.Lock()
	n, f := len(h.procs), h.startFn
	h.procs = append(h.procs, nil)
	h.mu.Unlock()
	var proc StdioProcess
	var err error
	if f != nil {
		proc, err = f(ctx, n)
	} else {
		proc = h.serve()
	}
	if p, ok := proc.(*fakeProc); ok {
		h.mu.Lock()
		h.procs[n] = p
		h.mu.Unlock()
	}
	return proc, err
}

func (h *stdioHarness) starts() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.procs)
}

func (h *stdioHarness) last() *fakeProc {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.procs) - 1; i >= 0; i-- {
		if h.procs[i] != nil {
			return h.procs[i]
		}
	}
	return nil
}

func (h *stdioHarness) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clock
}

func (h *stdioHarness) advance(d time.Duration) {
	h.mu.Lock()
	h.clock = h.clock.Add(d)
	h.mu.Unlock()
}

func (h *stdioHarness) setStart(f func(ctx context.Context, n int) (StdioProcess, error)) {
	h.mu.Lock()
	h.startFn = f
	h.mu.Unlock()
}

// upstream returns a stdio upstream with short waits and the clock of the
// harness.
func (h *stdioHarness) upstream() *stdioUpstream {
	h.t.Helper()
	u, err := NewStdioUpstream(testSandbox, stdioDef(), StdioOptions{
		Start:      h.start,
		Redact:     stdioRedact,
		Logger:     debugLogger(&h.logs),
		backoffMin: time.Millisecond,
		backoffMax: 4 * time.Millisecond,
		now:        h.now,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = u.Close() })
	return u.(*stdioUpstream)
}

// checkLogs checks that the log holds no secret and no error output.
func (h *stdioHarness) checkLogs() {
	h.t.Helper()
	logs := h.logs.String()
	for _, bad := range []string{stdioSecret, "panic", "fatal", "[redacted]"} {
		if strings.Contains(logs, bad) {
			h.t.Errorf("the log holds %q: %s", bad, logs)
		}
	}
}

func (r *stdioRunner) failures() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.exits)
}

func waitUntil(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// assertText checks that an error has a text, and has no secret.
func assertText(t *testing.T, err error, want ...string) {
	t.Helper()
	msg := err.Error()
	if strings.Contains(msg, stdioSecret) {
		t.Errorf("the error holds the secret: %s", msg)
	}
	for _, w := range want {
		if !strings.Contains(msg, w) {
			t.Errorf("error %q does not hold %q", msg, w)
		}
	}
}

func TestStdioUpstreamSession(t *testing.T) {
	h := newStdioHarness(t)
	u := h.upstream()
	if u.Unwrap() == nil {
		t.Fatal("Unwrap returned nil")
	}

	tools, err := u.ListTools(testCtx(t), "")
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"crash", "echo", "fail", "progress"}) {
		t.Errorf("tools = %v", names)
	}
	if got := callText(t, u, "echo", map[string]any{"text": "hi"}); got != "echo:hi" {
		t.Errorf("echo = %q", got)
	}

	// An error answer keeps its code, with no secret value.
	_, err = u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "fail", Arguments: map[string]any{}})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeInternalError {
		t.Fatalf("fail: %v", err)
	}
	assertText(t, err, "failed with [redacted]")

	// A progress message has no secret value.
	var mu sync.Mutex
	var messages []string
	ctx := context.WithValue(testCtx(t), progressKey{}, func(_, _ float64, message string) {
		mu.Lock()
		defer mu.Unlock()
		messages = append(messages, message)
		if len(messages) == 1 {
			close(h.seen)
		}
	})
	if _, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "progress", Arguments: map[string]any{}}); err != nil {
		t.Fatalf("progress: %v", err)
	}
	mu.Lock()
	if len(messages) != 1 || messages[0] != "step [redacted]" {
		t.Errorf("progress messages = %q", messages)
	}
	mu.Unlock()

	if n := h.starts(); n != 1 {
		t.Errorf("starts = %d, want 1", n)
	}
	p := h.last()
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	if !p.killed.Load() || !p.ended() {
		t.Error("Close did not stop the process")
	}
	_, err = u.ListTools(testCtx(t), "")
	if err == nil {
		t.Fatal("ListTools works after Close")
	}
	if n, f := h.starts(), u.r.failures(); n != 1 || f != 0 {
		t.Errorf("after Close: starts %d, failures %d", n, f)
	}
	h.checkLogs()
	if !strings.Contains(h.logs.String(), "lines that are not JSON") {
		t.Errorf("no log line for the dropped lines: %s", h.logs.String())
	}
}

// TestStdioUpstreamExit checks that a process that ends is a failure with
// the end of its error output, and that the next request starts a new
// process.
func TestStdioUpstreamExit(t *testing.T) {
	h := newStdioHarness(t)
	u := h.upstream()
	if got := callText(t, u, "echo", map[string]any{"text": "a"}); got != "echo:a" {
		t.Fatalf("echo = %q", got)
	}
	_, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "crash", Arguments: map[string]any{}})
	if err == nil {
		t.Fatal("the crash tool gave no error")
	}
	assertState(t, err, StateFailed)
	assertText(t, err, "exit code 3", "Error output:", "the token [redacted] is wrong", "main.go:12")
	if f := u.r.failures(); f != 1 {
		t.Errorf("failures = %d, want 1", f)
	}

	if got := callText(t, u, "echo", map[string]any{"text": "b"}); got != "echo:b" {
		t.Fatalf("echo after the exit = %q", got)
	}
	if n := h.starts(); n != 2 {
		t.Errorf("starts = %d, want 2", n)
	}
	h.checkLogs()
	if !strings.Contains(h.logs.String(), "an MCP stdio server stopped") {
		t.Errorf("no log line for the exit: %s", h.logs.String())
	}
}

// TestStdioUpstreamOnEnd checks that OnEnd gets each end of a process,
// with no output of the server, and not the end at Close.
func TestStdioUpstreamOnEnd(t *testing.T) {
	h := newStdioHarness(t)
	type end struct {
		state State
		text  string
	}
	ends := make(chan end, 8)
	up, err := NewStdioUpstream(testSandbox, stdioDef(), StdioOptions{
		Start:      h.start,
		Redact:     stdioRedact,
		OnEnd:      func(s State, text string) { ends <- end{s, text} },
		backoffMin: time.Millisecond,
		backoffMax: 4 * time.Millisecond,
		now:        h.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	u := up.(*stdioUpstream)
	next := func() end {
		t.Helper()
		select {
		case e := <-ends:
			return e
		case <-time.After(10 * time.Second):
			t.Fatal("no OnEnd call")
			return end{}
		}
	}

	if _, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "crash", Arguments: map[string]any{}}); err == nil {
		t.Fatal("the crash tool gave no error")
	}
	if e := next(); e.state != StateFailed || !strings.Contains(e.text, "exit code 3") || strings.Contains(e.text, "token") {
		t.Errorf("the end of a crash: %s %q", e.state, e.text)
	}
	if got := callText(t, u, "echo", map[string]any{"text": "a"}); got != "echo:a" {
		t.Fatalf("echo = %q", got)
	}
	h.last().end(-1, true)
	if e := next(); e.state != StateStopped || e.text == "" {
		t.Errorf("the end of a stop by the host: %s %q", e.state, e.text)
	}
	if got := callText(t, u, "echo", map[string]any{"text": "b"}); got != "echo:b" {
		t.Fatalf("echo = %q", got)
	}
	last := h.last()
	_ = u.Close()
	<-last.Done()
	select {
	case e := <-ends:
		t.Errorf("OnEnd after Close: %s %q", e.state, e.text)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestStdioUpstreamFailedState checks the backoff and the state failed
// after 5 failures in 10 minutes.
func TestStdioUpstreamFailedState(t *testing.T) {
	h := newStdioHarness(t)
	h.setStart(func(_ context.Context, _ int) (StdioProcess, error) {
		p := newFakeProc()
		p.setStderr(strings.Repeat("noise ", 500) + "fatal: the key " + stdioSecret + " is bad")
		p.end(1, false)
		return p, nil
	})
	u := h.upstream()
	for i := range stdioMaxExits {
		_, err := u.ListTools(testCtx(t), "")
		if err == nil {
			t.Fatalf("request %d worked", i)
		}
		assertState(t, err, StateFailed)
		assertText(t, err, "exit code 1", "the key [redacted] is bad")
		if len(err.Error()) > maxStderrText+200 {
			t.Errorf("the error has %d bytes", len(err.Error()))
		}
	}
	u.r.mu.Lock()
	backoff := u.r.backoff
	u.r.mu.Unlock()
	if backoff != 4*time.Millisecond {
		t.Errorf("backoff = %s, want the maximum", backoff)
	}

	_, err := u.ListTools(testCtx(t), "")
	assertState(t, err, StateFailed)
	assertText(t, err, "failed 5 times", "exit code 1")
	if n := h.starts(); n != stdioMaxExits {
		t.Errorf("starts = %d, want %d", n, stdioMaxExits)
	}

	// After the window, the server can start again.
	h.advance(stdioExitWindow)
	_, err = u.ListTools(testCtx(t), "")
	assertState(t, err, StateFailed)
	assertText(t, err, "exit code 1")
	if n, f := h.starts(), u.r.failures(); n != stdioMaxExits+1 || f != 1 {
		t.Errorf("after the window: starts %d, failures %d", n, f)
	}
	h.checkLogs()
}

// TestStdioUpstreamBackoffReset checks that a process that ran for a long
// time starts the wait again at the minimum.
func TestStdioUpstreamBackoffReset(t *testing.T) {
	h := newStdioHarness(t)
	r := newStdioRunner(testSandbox, stdioDef(), StdioOptions{now: h.now})
	now := h.now()
	r.recordLocked(now, "a", 0)
	r.recordLocked(now, "b", 0)
	r.recordLocked(now, "c", 0)
	if r.backoff != 4*stdioBackoffMin {
		t.Errorf("backoff = %s", r.backoff)
	}
	for range 10 {
		r.recordLocked(now, "d", 0)
	}
	if r.backoff != stdioBackoffMax {
		t.Errorf("backoff = %s, want the maximum", r.backoff)
	}
	r.recordLocked(now, "e", stdioStableRun)
	if r.backoff != stdioBackoffMin || !r.nextStart.Equal(now.Add(stdioBackoffMin)) || r.lastErr != "e" {
		t.Errorf("after a stable run: backoff %s, next start %s", r.backoff, r.nextStart.Sub(now))
	}
	if got := pruneExits([]time.Time{now.Add(-stdioExitWindow), now.Add(-time.Minute)}, now); len(got) != 1 {
		t.Errorf("pruneExits kept %d", len(got))
	}
}

// TestStdioUpstreamStoppedByHost checks that a stop by the host is not a
// failure, and that the next request starts a new process with no error.
func TestStdioUpstreamStoppedByHost(t *testing.T) {
	h := newStdioHarness(t)
	u := h.upstream()
	if got := callText(t, u, "echo", map[string]any{"text": "a"}); got != "echo:a" {
		t.Fatalf("echo = %q", got)
	}
	h.last().end(-1, true)
	waitUntil(t, "the record of the stop", func() bool {
		_, stale := u.r.session()
		return stale
	})
	if got := callText(t, u, "echo", map[string]any{"text": "b"}); got != "echo:b" {
		t.Fatalf("echo after the stop = %q", got)
	}
	if n, f := h.starts(), u.r.failures(); n != 2 || f != 0 {
		t.Errorf("starts %d, failures %d", n, f)
	}

	// A process that the host stopped before a request used it: the
	// request starts another one.
	h2 := newStdioHarness(t)
	h2.setStart(func(_ context.Context, n int) (StdioProcess, error) {
		if n == 0 {
			p := newFakeProc()
			p.end(-1, true)
			return p, nil
		}
		return h2.serve(), nil
	})
	u2 := h2.upstream()
	if got := callText(t, u2, "echo", map[string]any{"text": "c"}); got != "echo:c" {
		t.Fatalf("echo = %q", got)
	}
	if n, f := h2.starts(), u2.r.failures(); n != 2 || f != 0 {
		t.Errorf("stopped at the start: starts %d, failures %d", n, f)
	}

	// The host stops the second process too: the state is stopped, not
	// failed.
	h3 := newStdioHarness(t)
	h3.setStart(func(context.Context, int) (StdioProcess, error) {
		p := newFakeProc()
		p.end(-1, true)
		return p, nil
	})
	u3 := h3.upstream()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := u3.ListTools(ctx, "")
	var serr StateError
	if !errors.As(err, &serr) || serr.State() != StateStopped {
		t.Errorf("two stops by the host: %v", err)
	}
	if n, f := h3.starts(), u3.r.failures(); n != 2 || f != 0 {
		t.Errorf("two stops by the host: starts %d, failures %d", n, f)
	}
}

// TestStdioUpstreamStartErrors checks the errors of the start function.
func TestStdioUpstreamStartErrors(t *testing.T) {
	h := newStdioHarness(t)
	var mode atomic.Int32
	h.setStart(func(context.Context, int) (StdioProcess, error) {
		switch mode.Load() {
		case 0:
			return nil, errors.New("no runtime for " + stdioSecret + "\x1b[31m")
		case 1:
			return nil, stateErr{StateStarting}
		default:
			return nil, nil
		}
	})
	u := h.upstream()
	_, err := u.ListTools(testCtx(t), "")
	assertState(t, err, StateFailed)
	assertText(t, err, "did not start", "no runtime for [redacted]")
	if strings.Contains(err.Error(), "\x1b") {
		t.Errorf("the error holds a control character: %q", err.Error())
	}
	if f := u.r.failures(); f != 1 {
		t.Errorf("failures = %d, want 1", f)
	}

	mode.Store(1)
	_, err = u.ListTools(testCtx(t), "")
	assertState(t, err, StateStarting)
	if f := u.r.failures(); f != 1 {
		t.Errorf("a state error is a failure: %d", f)
	}

	mode.Store(2)
	_, err = u.ListTools(testCtx(t), "")
	assertState(t, err, StateFailed)
	assertText(t, err, "gave no process")
	h.checkLogs()
}

func TestNewStdioUpstreamErrors(t *testing.T) {
	if _, err := NewStdioUpstream(testSandbox, remoteDef(mcpdef.Auth{}), StdioOptions{Start: newStdioHarness(t).start}); err == nil {
		t.Error("NewStdioUpstream takes a remote server")
	}
	u, err := NewStdioUpstream(testSandbox, stdioDef(), StdioOptions{})
	if u != nil || err == nil {
		t.Fatal("NewStdioUpstream works with no start function")
	}
	assertState(t, err, StateFailed)

	// NewSession makes the session.
	var got func(context.Context) (mcp.Transport, error)
	fake := &fakeUpstream{}
	u, err = NewStdioUpstream(testSandbox, stdioDef(), StdioOptions{
		Start: newStdioHarness(t).start,
		NewSession: func(connect func(context.Context) (mcp.Transport, error)) Upstream {
			got = connect
			return fake
		},
	})
	if err != nil || got == nil || u.(*stdioUpstream).Unwrap() != fake {
		t.Fatalf("NewSession was not used: %v", err)
	}
	_ = u.Close()
	if !fake.isClosed() {
		t.Error("Close did not close the session")
	}
	if _, err := got(testCtx(t)); !errors.Is(err, errClosed) {
		t.Errorf("connect after Close = %v", err)
	}
}

// TestStdioUpstreamRequestEndsWhileStarting checks that a request that
// ends while the process starts gets the state starting, and that the
// next request takes that process.
func TestStdioUpstreamRequestEndsWhileStarting(t *testing.T) {
	h := newStdioHarness(t)
	release := make(chan struct{})
	h.setStart(func(ctx context.Context, _ int) (StdioProcess, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return h.serve(), nil
	})
	u := h.upstream()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := u.ListTools(ctx, "")
	assertState(t, err, StateStarting)
	close(release)
	if got := callText(t, u, "echo", map[string]any{"text": "a"}); got != "echo:a" {
		t.Fatalf("echo = %q", got)
	}
	if n, f := h.starts(), u.r.failures(); n != 1 || f != 0 {
		t.Errorf("starts %d, failures %d", n, f)
	}
}

// TestStdioUpstreamCloseWhileStarting checks that Close stops a start
// that waits.
func TestStdioUpstreamCloseWhileStarting(t *testing.T) {
	h := newStdioHarness(t)
	started := make(chan struct{})
	h.setStart(func(ctx context.Context, _ int) (StdioProcess, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	u := h.upstream()
	errc := make(chan error, 1)
	go func() {
		_, err := u.ListTools(testCtx(t), "")
		errc <- err
	}()
	<-started
	_ = u.Close()
	select {
	case err := <-errc:
		if err == nil {
			t.Error("the request worked after Close")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not stop the start")
	}
	if f := u.r.failures(); f != 0 {
		t.Errorf("failures = %d, want 0", f)
	}
}

// TestStdioUpstreamSilentServer checks that a process that does not
// answer is a failure, and that the request that waits for it stops.
func TestStdioUpstreamSilentServer(t *testing.T) {
	h := newStdioHarness(t)
	h.setStart(func(context.Context, int) (StdioProcess, error) {
		p := newFakeProc()
		go func() { _, _ = io.Copy(io.Discard, p.stdinR) }()
		return p, nil
	})
	u := h.upstream()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := u.ListTools(ctx, ""); err == nil {
		t.Fatal("a silent server answered")
	}
	waitUntil(t, "the failure", func() bool { return u.r.failures() == 1 })
	if p := h.last(); !p.killed.Load() {
		t.Error("the silent process was not stopped")
	}
	u.r.mu.Lock()
	last := u.r.lastErr
	u.r.mu.Unlock()
	if !strings.Contains(last, "did not answer") {
		t.Errorf("last error = %q", last)
	}
}

// TestStdioUpstreamLongLine checks that a line of more than MaxStdioLine
// bytes stops the process.
func TestStdioUpstreamLongLine(t *testing.T) {
	h := newStdioHarness(t)
	h.setStart(func(context.Context, int) (StdioProcess, error) {
		p := newFakeProc()
		go func() { _, _ = io.Copy(io.Discard, p.stdinR) }()
		go func() {
			chunk := bytes.Repeat([]byte("x"), 1<<20)
			_, _ = io.WriteString(p.stdoutW, `{"jsonrpc":"2.0","result":"`)
			for range MaxStdioLine>>20 + 1 {
				if _, err := p.stdoutW.Write(chunk); err != nil {
					return
				}
			}
		}()
		return p, nil
	})
	u := h.upstream()
	_, err := u.ListTools(testCtx(t), "")
	if err == nil {
		t.Fatal("a long line worked")
	}
	assertState(t, err, StateFailed)
	assertText(t, err, "more than 8 MiB")
	if p := h.last(); !p.killed.Load() {
		t.Error("the process was not stopped")
	}
	if f := u.r.failures(); f != 1 {
		t.Errorf("failures = %d, want 1", f)
	}
}

func TestTailText(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"short", 10, "short"},
		{"one two three four", 10, "...four"},
		{"one two three four", 11, "...three four"},
		{"averyveryverylongwordwithnospace", 10, ""},
		{"abc é" + strings.Repeat("x", 3) + " end", 8, "...end"},
		{"a        ", 4, ""},
	}
	for _, c := range cases {
		if got := tailText(c.in, c.max); got != c.want {
			t.Errorf("tailText(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
	if got := withTail("msg", ""); got != "msg" {
		t.Errorf("withTail with no tail = %q", got)
	}
}

// chunkReader returns its data in reads of at most n bytes.
type chunkReader struct {
	data []byte
	n    int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	k := min(len(p), c.n, len(c.data))
	copy(p, c.data[:k])
	c.data = c.data[k:]
	return k, nil
}

// readFilter reads all of a line filter in small reads.
func readFilter(f *lineFilter) ([]byte, error) {
	var out []byte
	buf := make([]byte, 7)
	for {
		n, err := f.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			return out, err
		}
	}
}

// refFilter is the reference of the line filter: the JSON lines of data
// up to the first line of more than max bytes.
func refFilter(data []byte, max int) ([]byte, bool) {
	var out []byte
	lines := bytes.Split(data, []byte("\n"))
	for _, line := range lines {
		if len(line) > max {
			return out, true
		}
		line = bytes.Trim(line, " \t\r")
		if jsonLine(line) {
			out = append(out, line...)
			out = append(out, '\n')
		}
	}
	return out, false
}

func TestLineFilter(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
		want string
		long bool
	}{
		{"lines", "{\"a\":1}\n[1,2]\n", 100, "{\"a\":1}\n[1,2]\n", false},
		{"logs", "starting\n{\"a\":1}\nINFO x\n\n\"str\"\n42\n{bad\n", 100, "{\"a\":1}\n", false},
		{"spaces", "  {\"a\":1} \r\n\t[]\t\r\n", 100, "{\"a\":1}\n[]\n", false},
		{"last line", "{\"a\":1}\n{\"b\":2}", 100, "{\"a\":1}\n{\"b\":2}\n", false},
		{"two values", "{\"a\":1}{\"b\":2}\n", 100, "", false},
		{"long", "{\"a\":1}\n{\"b\":\"0123456789\"}\n{\"c\":3}\n", 10, "{\"a\":1}\n", true},
		{"long last", "{\"a\":1}\n01234567890", 10, "{\"a\":1}\n", true},
		{"exact", "{\"a\":123}\n", 9, "{\"a\":123}\n", false},
	}
	for _, c := range cases {
		for _, chunk := range []int{1, 3, 1000} {
			f := newLineFilter(&chunkReader{data: []byte(c.in), n: chunk}, c.max)
			out, err := readFilter(f)
			if string(out) != c.want {
				t.Errorf("%s/%d: out = %q, want %q", c.name, chunk, out, c.want)
			}
			if c.long != errors.Is(err, errLineTooLong) || (!c.long && err != io.EOF) {
				t.Errorf("%s/%d: err = %v", c.name, chunk, err)
			}
		}
	}
	f := newLineFilter(strings.NewReader("a\n{}\nb\n\n"), 100)
	if _, err := readFilter(f); err != io.EOF || f.droppedLines() != 2 {
		t.Errorf("dropped lines = %d (%v)", f.droppedLines(), err)
	}
}

// FuzzStdioFrames checks the line filter of the standard output of a
// stdio server against a reference, for any data, read size and limit.
// Each line that it passes is one JSON object or array of at most the
// limit.
func FuzzStdioFrames(f *testing.F) {
	f.Add([]byte("{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n"), uint8(5), uint16(100))
	f.Add([]byte("log line\n  {\"a\":[1,2]}\r\n[1]\n\"x\"\n{bad\n{\"b\":1}"), uint8(1), uint16(20))
	f.Add([]byte("{\"a\":\"0123456789012345678901234567890\"}\n{}\n"), uint8(7), uint16(10))
	f.Add([]byte("\n\n\r\n\t\n"), uint8(2), uint16(0))
	f.Fuzz(func(t *testing.T, data []byte, chunk uint8, max uint16) {
		limit := int(max)%512 + 1
		lf := newLineFilter(&chunkReader{data: data, n: int(chunk)%64 + 1}, limit)
		out, err := readFilter(lf)
		want, long := refFilter(data, limit)
		if !bytes.Equal(out, want) {
			t.Fatalf("out = %q, want %q", out, want)
		}
		if long != errors.Is(err, errLineTooLong) || (!long && err != io.EOF) {
			t.Fatalf("err = %v, want long %v", err, long)
		}
		if len(out) > 0 && out[len(out)-1] != '\n' {
			t.Fatalf("the output does not end with a new line: %q", out)
		}
		for line := range bytes.SplitSeq(bytes.TrimSuffix(out, []byte("\n")), []byte("\n")) {
			if len(out) == 0 {
				break
			}
			if !jsonLine(line) || len(line) > limit {
				t.Fatalf("bad line %q", line)
			}
		}
	})
}
