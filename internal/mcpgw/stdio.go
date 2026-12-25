package mcpgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MaxStdioLine is the longest line that the broker reads from a stdio
// server: 8 MiB. A longer line stops the process.
const MaxStdioLine = 8 << 20

// Restart limits of a stdio server.
const (
	// stdioBackoffMin and stdioBackoffMax are the limits of the wait
	// before the start that follows a failure. The wait doubles after each
	// failure.
	stdioBackoffMin = time.Second
	stdioBackoffMax = 60 * time.Second
	// stdioStableRun is the run time after which a failure starts the
	// wait again at stdioBackoffMin.
	stdioStableRun = time.Minute
	// stdioMaxExits failures in stdioExitWindow give the state failed,
	// with no new start until the oldest failure is older than the
	// window.
	stdioMaxExits   = 5
	stdioExitWindow = 10 * time.Minute
	// maxStderrText is the end of the error output in a status error.
	maxStderrText = 700
	// maxStartText limits the text of a start error.
	maxStartText = 300
	// stdioEndWait limits the wait for the record of the end of a
	// process.
	stdioEndWait = time.Second
	// stdioReadSize is the size of one read of the standard output.
	stdioReadSize = 32 << 10
)

// StdioProcess is the process of a stdio server. *sandbox.HelperProcess
// implements it. Its methods must be safe for concurrent use.
type StdioProcess interface {
	// Stdin returns the standard input of the process.
	Stdin() io.WriteCloser
	// Stdout returns the standard output of the process. It ends with
	// io.EOF when the process ends.
	Stdout() io.ReadCloser
	// Stderr returns the end of the error output of the process. It is
	// untrusted text.
	Stderr() string
	// Done is closed when the process ended.
	Done() <-chan struct{}
	// ExitCode returns the exit code after Done, or -1 when it is not
	// known.
	ExitCode() int
	// StoppedByHost tells that the host stopped the process, for example
	// with its helper sandbox. Such an end is not a failure of the
	// server.
	StoppedByHost() bool
	// Kill stops the process and closes Stdout. It does not wait.
	Kill()
}

// StdioStartFunc starts the process of a stdio server for a sandbox. The
// daemon makes sure that the helper sandbox runs
// (sandbox.Manager.EnsureHelper), and starts the command of the server in
// it (sandbox.Manager.StartHelperProcess). ctx ends when the upstream
// closes. The text of an error must hold no secret. An error that has a
// State method (StateError) other than StateFailed gives that state and
// is not a failure of the server. Another error is a failure.
type StdioStartFunc func(ctx context.Context, sb Sandbox, srv mcpdef.Server) (StdioProcess, error)

// StdioOptions are the options of NewStdioUpstream.
type StdioOptions struct {
	// Start starts the process of the server. Nil fails the server.
	Start StdioStartFunc
	// Redact removes the secret values from a text of the server: the end
	// of its error output, the message of an error answer and a progress
	// message. The daemon gives the redaction of the credential bindings
	// of the helper sandbox. Nil keeps the text.
	Redact func(text string) string
	// Logger gets a line for each failure of the server. The line holds
	// no output of the server. Nil means no log.
	Logger *slog.Logger
	// OnEnd gets the end of each process of the server that did not end
	// with Close of the upstream: StateStopped for a stop by the host or
	// the end of the session, else StateFailed, and a text that holds no
	// output of the server. The broker sees such an end only at the next
	// request, so the daemon can send an mcp.server event from it. It must
	// return soon. Nil drops the ends.
	OnEnd func(state State, text string)
	// NewSession makes the session of an upstream from the connect
	// function of the transport. Nil means NewSessionUpstream.
	NewSession func(connect func(ctx context.Context) (mcp.Transport, error)) Upstream

	// handshakes remembers how the sessions with the servers start. Nil
	// gives the upstream a memory of its own.
	handshakes *handshakes

	// Values that tests change. Zero means the default.
	backoffMin, backoffMax time.Duration
	discoverWait           time.Duration
	now                    func() time.Time
}

// NewStdioUpstream returns the Upstream of a stdio server for a sandbox.
// It starts the process at the first request, and speaks MCP with it over
// its standard input and output (mcp.IOTransport, at most MaxStdioLine
// bytes for each line). It passes only the lines of the standard output
// that are JSON objects or arrays, so a log line of the server does not
// break the session.
//
// A process that ends is a failure, unless the host stopped it or the
// session closed after the process answered. The next request starts the
// process again, after a wait of 1 second that doubles after each failure
// up to 60 seconds. After 5 failures in 10 minutes, the state is failed
// until the oldest failure is older than 10 minutes. The error of the
// state names the failure and has the end of the error output, cleaned.
// The error output goes nowhere else.
func NewStdioUpstream(sb Sandbox, srv mcpdef.Server, opts StdioOptions) (Upstream, error) {
	if srv.Transport != mcpdef.TransportStdio {
		return nil, errors.New("the MCP server is not a stdio server")
	}
	if opts.Start == nil {
		return nil, &gatewayError{state: StateFailed, msg: "The MCP gateway cannot start stdio MCP servers."}
	}
	r := newStdioRunner(sb, srv, opts)
	var inner Upstream
	if opts.NewSession != nil {
		inner = opts.NewSession(r.connect)
	}
	if inner == nil {
		inner = NewSessionUpstream(r.connect)
	}
	return &stdioUpstream{inner: inner, r: r}, nil
}

// stdioRunner starts the processes of a stdio server, and records their
// failures.
type stdioRunner struct {
	sb   Sandbox
	srv  mcpdef.Server
	opts StdioOptions
	log  *slog.Logger
	now  func() time.Time
	// ctx ends at close. The starts use it.
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	closed bool
	// exits are the times of the failures in the window.
	exits []time.Time
	// lastErr is the text of the last failure.
	lastErr string
	// backoff is the wait after the last failure; nextStart is the
	// earliest time of the next start.
	backoff   time.Duration
	nextStart time.Time
	// pending is the start that runs or that no connect took, or nil.
	pending *stdioStart
	// procs are the processes that did not end.
	procs map[*stdioProc]struct{}
	// last is the process of the last connection. gen counts the
	// connections. stale tells that the process of the last connection
	// ended, so the session of that connection is dead.
	last  *stdioProc
	gen   uint64
	stale bool
}

// stdioStart is a start of a process.
type stdioStart struct {
	done chan struct{}
	// info or err is the result. They are set before done closes.
	info *stdioProc
	err  error
}

// stdioProc is a process and its state. killed, bad, endMsg and endState
// are guarded by stdioRunner.mu.
type stdioProc struct {
	proc    StdioProcess
	started time.Time
	// answered tells that the process wrote a JSON line.
	answered atomic.Bool
	// killed tells that the upstream stopped the process.
	killed bool
	// bad is the text of a protocol error of the process, or "".
	bad string
	// endMsg and endState describe the end. watch sets them before ended
	// closes.
	endMsg   string
	endState State
	ended    chan struct{}
}

func newStdioRunner(sb Sandbox, srv mcpdef.Server, opts StdioOptions) *stdioRunner {
	r := &stdioRunner{
		sb:    Sandbox{ID: sb.ID, Name: sb.Name, Agent: sb.Agent},
		srv:   srv.Clone(),
		opts:  opts,
		log:   opts.Logger,
		now:   opts.now,
		procs: map[*stdioProc]struct{}{},
	}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.opts.backoffMin <= 0 {
		r.opts.backoffMin = stdioBackoffMin
	}
	if r.opts.backoffMax <= 0 {
		r.opts.backoffMax = stdioBackoffMax
	}
	if r.opts.discoverWait <= 0 {
		r.opts.discoverWait = discoverWait
	}
	if r.opts.handshakes == nil {
		r.opts.handshakes = &handshakes{}
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	return r
}

// errStdioStarting is the error of a request that stops while the process
// starts.
var errStdioStarting = &gatewayError{state: StateStarting, msg: "The MCP server is starting. Try again."}

// connect is the connect function of the session: it starts a process, or
// takes the process of a start that an earlier request did not wait for,
// and returns its transport.
func (r *stdioRunner) connect(ctx context.Context) (mcp.Transport, error) {
	for try := 0; ; try++ {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return nil, errClosed
		}
		now := r.now()
		if err := r.failedLocked(now); err != nil {
			r.mu.Unlock()
			return nil, err
		}
		st := r.pending
		if st == nil {
			st = &stdioStart{done: make(chan struct{})}
			r.pending = st
			go r.start(st, r.nextStart.Sub(now))
		}
		r.mu.Unlock()
		select {
		case <-st.done:
		case <-ctx.Done():
			return nil, errStdioStarting
		}
		r.mu.Lock()
		if r.pending == st {
			r.pending = nil
		}
		if r.closed {
			r.mu.Unlock()
			if st.info != nil {
				st.info.proc.Kill()
			}
			return nil, errClosed
		}
		if st.err != nil {
			r.mu.Unlock()
			return nil, st.err
		}
		info := st.info
		select {
		case <-info.proc.Done():
			// The process ended before a request used it.
			r.mu.Unlock()
			msg, state := r.endOf(info)
			if state == StateStopped && try == 0 {
				// The host stopped it, for example at the idle stop of
				// its helper sandbox: start a new one.
				continue
			}
			return nil, &gatewayError{state: state, msg: msg}
		default:
		}
		r.gen++
		r.last = info
		r.stale = false
		r.mu.Unlock()
		src := info.proc.Stdout()
		return &discoverTransport{
			Transport: &mcp.IOTransport{
				Reader:        &stdioReader{r: r, info: info, src: src, f: newLineFilter(src, MaxStdioLine)},
				Writer:        info.proc.Stdin(),
				MaxLineLength: MaxStdioLine,
			},
			known: r.opts.handshakes.get(r.srv),
			wait:  r.opts.discoverWait,
			learn: func(h handshake) { r.opts.handshakes.set(r.srv, h) },
		}, nil
	}
}

// start waits, then starts a process. It records a start that fails.
func (r *stdioRunner) start(st *stdioStart, wait time.Duration) {
	defer close(st.done)
	if wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-r.ctx.Done():
			t.Stop()
			st.err = errClosed
			return
		}
	}
	started := r.now()
	proc, err := r.opts.Start(r.ctx, r.sb, r.srv.Clone())
	if err != nil {
		if r.ctx.Err() != nil {
			st.err = errClosed
			return
		}
		var serr StateError
		if errors.As(err, &serr) && serr.State() != "" && serr.State() != StateFailed {
			st.err = &gatewayError{state: serr.State(), msg: r.text(serr.Error(), maxStartText)}
			return
		}
		msg := "The MCP server did not start: " + r.text(err.Error(), maxStartText)
		r.mu.Lock()
		r.recordLocked(r.now(), msg, 0)
		exits := len(r.exits)
		r.mu.Unlock()
		r.log.Info("an MCP stdio server did not start", "sandbox", r.sb.Name, "server", r.srv.Key(), "failures", exits)
		st.err = &gatewayError{state: StateFailed, msg: msg}
		return
	}
	if proc == nil {
		st.err = &gatewayError{state: StateFailed, msg: "The MCP server did not start: the daemon gave no process."}
		return
	}
	info := &stdioProc{proc: proc, started: started, ended: make(chan struct{})}
	r.mu.Lock()
	closed := r.closed
	if !closed {
		r.procs[info] = struct{}{}
	}
	r.mu.Unlock()
	if closed {
		proc.Kill()
		st.err = errClosed
		return
	}
	go r.watch(info)
	st.info = info
}

// watch waits for the end of a process, and records it.
func (r *stdioRunner) watch(info *stdioProc) {
	<-info.proc.Done()
	now := r.now()
	code := info.proc.ExitCode()
	tail := r.stderrText(info.proc.Stderr())
	r.mu.Lock()
	delete(r.procs, info)
	if r.last == info {
		r.stale = true
	}
	// base is the text with no output of the server.
	var base string
	state, counted, withErr := StateFailed, false, false
	switch {
	case r.closed:
		base, state = "The connection to the MCP server is closed.", StateStopped
	case info.proc.StoppedByHost():
		base, state = "The helper sandbox of the MCP server stopped.", StateStopped
		r.nextStart = now
	case info.bad != "":
		base, counted = info.bad, true
	case info.killed && info.answered.Load():
		// The session closed after the process answered.
		base, state = "The connection to the MCP server is closed.", StateStopped
	case info.killed:
		base, counted, withErr = "The MCP server did not answer.", true, true
	case code >= 0:
		base, counted, withErr = fmt.Sprintf("The MCP server stopped with exit code %d.", code), true, true
	default:
		base, counted, withErr = "The connection to the MCP server process ended.", true, true
	}
	msg := base
	if withErr {
		msg = withTail(base, tail)
	}
	if counted {
		r.recordLocked(now, msg, now.Sub(info.started))
	}
	info.endMsg, info.endState = msg, state
	exits := len(r.exits)
	closed := r.closed
	r.mu.Unlock()
	close(info.ended)
	if counted {
		r.log.Info("an MCP stdio server stopped", "sandbox", r.sb.Name, "server", r.srv.Key(), "exit_code", code, "failures", exits)
	}
	if !closed && r.opts.OnEnd != nil {
		r.opts.OnEnd(state, base)
	}
}

// endOf waits a short time for the record of the end of a process, and
// returns its text and state.
func (r *stdioRunner) endOf(info *stdioProc) (string, State) {
	t := time.NewTimer(stdioEndWait)
	defer t.Stop()
	select {
	case <-info.ended:
	case <-t.C:
		return "The MCP server process ended.", StateFailed
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return info.endMsg, info.endState
}

// recordLocked records a failure at now of a process that ran for ran.
// The caller holds r.mu.
func (r *stdioRunner) recordLocked(now time.Time, msg string, ran time.Duration) {
	r.exits = append(pruneExits(r.exits, now), now)
	r.lastErr = msg
	if ran >= stdioStableRun {
		r.backoff = 0
	}
	if r.backoff == 0 {
		r.backoff = r.opts.backoffMin
	} else {
		r.backoff = min(2*r.backoff, r.opts.backoffMax)
	}
	r.nextStart = now.Add(r.backoff)
}

// pruneExits removes the failures that are older than the window.
func pruneExits(exits []time.Time, now time.Time) []time.Time {
	i := 0
	for i < len(exits) && now.Sub(exits[i]) >= stdioExitWindow {
		i++
	}
	return exits[i:]
}

// failedLocked returns the error of the state failed, or nil when the
// server can start. The caller holds r.mu.
func (r *stdioRunner) failedLocked(now time.Time) error {
	r.exits = pruneExits(r.exits, now)
	if len(r.exits) < stdioMaxExits {
		return nil
	}
	return &gatewayError{state: StateFailed,
		msg: fmt.Sprintf("The MCP server failed %d times in %s, so the MCP gateway does not start it now. %s",
			len(r.exits), stdioExitWindow, r.lastErr)}
}

// markKilled records that the upstream stopped a process.
func (r *stdioRunner) markKilled(info *stdioProc) {
	r.mu.Lock()
	info.killed = true
	r.mu.Unlock()
}

// markBad records a protocol error of a process.
func (r *stdioRunner) markBad(info *stdioProc, msg string) {
	r.mu.Lock()
	if info.bad == "" {
		info.bad = msg
	}
	r.mu.Unlock()
}

// session returns the number of the last connection, and tells if its
// process ended.
func (r *stdioRunner) session() (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen, r.stale
}

// close stops the starts and the processes.
func (r *stdioRunner) close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	procs := make([]*stdioProc, 0, len(r.procs))
	for info := range r.procs {
		procs = append(procs, info)
	}
	r.mu.Unlock()
	r.cancel()
	for _, info := range procs {
		info.proc.Kill()
	}
}

// text returns a text of the server for an error: with no secret values,
// cleaned, and cut to max bytes.
func (r *stdioRunner) text(s string, max int) string {
	if r.opts.Redact != nil {
		s = r.opts.Redact(s)
	}
	return cleanText(s, max)
}

// stderrText returns the end of the error output for an error: with no
// secret values, cleaned, and cut at its start to maxStderrText bytes.
func (r *stdioRunner) stderrText(s string) string {
	if r.opts.Redact != nil {
		s = r.opts.Redact(s)
	}
	return tailText(cleanText(s, len(s)), maxStderrText)
}

// tailText returns the end of s: at most max bytes, from the first space
// after the cut, so that the start of a cut word (for example a part of a
// value) is not in the result.
func tailText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	rest := s[len(s)-max:]
	if i := strings.IndexByte(rest, ' '); i >= 0 {
		rest = rest[i+1:]
	} else {
		return ""
	}
	for len(rest) > 0 && !utf8.RuneStart(rest[0]) {
		rest = rest[1:]
	}
	if rest = strings.TrimSpace(rest); rest == "" {
		return ""
	}
	return "..." + rest
}

// withTail adds the end of the error output to a text.
func withTail(msg, tail string) string {
	if tail == "" {
		return msg
	}
	return msg + " Error output: " + tail
}

// stdioReader is the standard output of a process for the transport: only
// its JSON lines. Close stops the process.
type stdioReader struct {
	r    *stdioRunner
	info *stdioProc
	src  io.ReadCloser
	f    *lineFilter
	once sync.Once
	// srcEnded tells that the standard output ended before Close, for
	// example because the process ended. Close then does not count as a
	// stop by the upstream.
	srcEnded atomic.Bool
}

func (s *stdioReader) Read(p []byte) (int, error) {
	n, err := s.f.Read(p)
	if n > 0 {
		s.info.answered.Store(true)
	}
	switch {
	case errors.Is(err, errLineTooLong):
		s.r.markBad(s.info, fmt.Sprintf("The MCP server wrote a line of more than %d MiB on its standard output.", MaxStdioLine>>20))
		_ = s.Close()
	case err != nil:
		s.srcEnded.Store(true)
	}
	return n, err
}

// Close stops the process. The session calls it when it closes, also
// after the standard output ended.
func (s *stdioReader) Close() error {
	s.once.Do(func() {
		if !s.srcEnded.Load() {
			s.r.markKilled(s.info)
		}
		_ = s.src.Close()
		s.info.proc.Kill()
		if d := s.f.droppedLines(); d > 0 {
			s.r.log.Debug("the MCP stdio server wrote lines that are not JSON", "sandbox", s.r.sb.Name, "server", s.r.srv.Key(), "lines", d)
		}
	})
	return nil
}

// errLineTooLong is the error of a line of more than the limit.
var errLineTooLong = errors.New("the MCP server wrote a line that is too long")

// lineFilter reads the standard output of a stdio server, and passes only
// the lines that are JSON objects or arrays, each with one "\n". It
// removes the spaces, tabs and carriage returns around a line. It drops
// the other lines, for example the log lines of a server that logs to its
// standard output. A line of more than max bytes stops it with
// errLineTooLong. It holds at most one line and one read in memory.
type lineFilter struct {
	src     io.Reader
	max     int
	rbuf    []byte
	line    []byte
	out     []byte
	err     error
	dropped atomic.Int64
}

func newLineFilter(src io.Reader, max int) *lineFilter {
	return &lineFilter{src: src, max: max, rbuf: make([]byte, stdioReadSize)}
}

// droppedLines returns the number of lines that the filter dropped.
func (f *lineFilter) droppedLines() int64 { return f.dropped.Load() }

func (f *lineFilter) Read(p []byte) (int, error) {
	for len(f.out) == 0 {
		if f.err != nil {
			return 0, f.err
		}
		n, err := f.src.Read(f.rbuf)
		f.feed(f.rbuf[:n])
		if err != nil && f.err == nil {
			if errors.Is(err, io.EOF) {
				// A last line with no "\n".
				f.emit(f.line)
				f.line = nil
			}
			f.err = err
		}
	}
	n := copy(p, f.out)
	f.out = f.out[n:]
	return n, nil
}

// feed adds data to the current line, and passes each complete line.
func (f *lineFilter) feed(b []byte) {
	for len(b) > 0 && f.err == nil {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if len(f.line)+len(b) > f.max {
				f.line, f.err = nil, errLineTooLong
				return
			}
			f.line = append(f.line, b...)
			return
		}
		if len(f.line)+i > f.max {
			f.line, f.err = nil, errLineTooLong
			return
		}
		f.line = append(f.line, b[:i]...)
		f.emit(f.line)
		f.line = f.line[:0]
		b = b[i+1:]
	}
}

// emit passes a line that is a JSON object or array, and counts the other
// lines that are not empty.
func (f *lineFilter) emit(line []byte) {
	line = bytes.Trim(line, " \t\r")
	if len(line) == 0 {
		return
	}
	if !jsonLine(line) {
		f.dropped.Add(1)
		return
	}
	f.out = append(f.out, line...)
	f.out = append(f.out, '\n')
}

// jsonLine tells if a trimmed line is one JSON object or array.
func jsonLine(line []byte) bool {
	return len(line) > 0 && (line[0] == '{' || line[0] == '[') && json.Valid(line)
}

// stdioUpstream is the Upstream of a stdio server.
type stdioUpstream struct {
	inner Upstream
	r     *stdioRunner
}

// Unwrap returns the session of the upstream.
func (u *stdioUpstream) Unwrap() Upstream { return u.inner }

// Close stops the starts and the processes, then closes the session.
func (u *stdioUpstream) Close() error {
	u.r.close()
	return u.inner.Close()
}

// stdioCall runs a request on the session. When the process of the last
// connection ended before the request, the session is dead: a request
// that fails on it with no new connection runs once more, so that it
// starts a new process. Such a request never reached a process, so the
// second run is safe.
//
// In a guest session, the requests of the server to the guest also lose
// the secret values of the helper sandbox (redactHooks).
func stdioCall[T any](ctx context.Context, u *stdioUpstream, f func(context.Context) (*T, error)) (*T, error) {
	if redact := u.r.opts.Redact; redact != nil {
		ctx = redactHooks(ctx, func() func(string) string { return redact })
	}
	gen, stale := u.r.session()
	res, err := f(ctx)
	if err != nil && stale && retryable(err) && ctx.Err() == nil {
		if now, _ := u.r.session(); now == gen {
			res, err = f(ctx)
		}
	}
	if err != nil {
		return nil, u.r.mapError(err)
	}
	return res, nil
}

// retryable tells if an error is an error of the connection, not an
// answer of the server, a state of the server or the end of the request.
func retryable(err error) bool {
	var werr *jsonrpc.Error
	var serr StateError
	return !errors.As(err, &werr) && !errors.As(err, &serr) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// mapError removes the secret values from an error answer of the server,
// and gives an error of the connection the text of the end of the
// process.
func (r *stdioRunner) mapError(err error) error {
	var werr *jsonrpc.Error
	if errors.As(err, &werr) {
		if r.opts.Redact == nil {
			return err
		}
		return &jsonrpc.Error{Code: werr.Code, Message: r.opts.Redact(werr.Message)}
	}
	var serr StateError
	if errors.As(err, &serr) || errors.Is(err, errClosed) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	r.mu.Lock()
	info := r.last
	// The upstream stops a process after a protocol error. Its end then
	// comes soon.
	stopping := info != nil && (info.killed || info.bad != "")
	r.mu.Unlock()
	msg, state := "The connection to the MCP server process ended.", StateFailed
	if info != nil {
		select {
		case <-info.proc.Done():
			msg, state = r.endOf(info)
		default:
			if stopping {
				msg, state = r.endOf(info)
			}
		}
	}
	return &gatewayError{state: state, msg: msg, base: err}
}

// progress returns ctx with a progress function that removes the secret
// values from the messages of the server.
func (u *stdioUpstream) progress(ctx context.Context) context.Context {
	f := ProgressFunc(ctx)
	if f == nil || u.r.opts.Redact == nil {
		return ctx
	}
	redact := u.r.opts.Redact
	return context.WithValue(ctx, progressKey{}, func(progress, total float64, message string) {
		f(progress, total, redact(message))
	})
}

// ListTools implements Upstream.
func (u *stdioUpstream) ListTools(ctx context.Context, cursor string) (*mcp.ListToolsResult, error) {
	return stdioCall(ctx, u, func(ctx context.Context) (*mcp.ListToolsResult, error) { return u.inner.ListTools(ctx, cursor) })
}

// CallTool implements Upstream.
func (u *stdioUpstream) CallTool(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	return stdioCall(u.progress(ctx), u, func(ctx context.Context) (*mcp.CallToolResult, error) { return u.inner.CallTool(ctx, params) })
}

// ListPrompts implements Upstream.
func (u *stdioUpstream) ListPrompts(ctx context.Context, cursor string) (*mcp.ListPromptsResult, error) {
	return stdioCall(ctx, u, func(ctx context.Context) (*mcp.ListPromptsResult, error) { return u.inner.ListPrompts(ctx, cursor) })
}

// GetPrompt implements Upstream.
func (u *stdioUpstream) GetPrompt(ctx context.Context, params *mcp.GetPromptParams) (*mcp.GetPromptResult, error) {
	return stdioCall(u.progress(ctx), u, func(ctx context.Context) (*mcp.GetPromptResult, error) { return u.inner.GetPrompt(ctx, params) })
}

// ListResources implements Upstream.
func (u *stdioUpstream) ListResources(ctx context.Context, cursor string) (*mcp.ListResourcesResult, error) {
	return stdioCall(ctx, u, func(ctx context.Context) (*mcp.ListResourcesResult, error) { return u.inner.ListResources(ctx, cursor) })
}

// ListResourceTemplates implements Upstream.
func (u *stdioUpstream) ListResourceTemplates(ctx context.Context, cursor string) (*mcp.ListResourceTemplatesResult, error) {
	return stdioCall(ctx, u, func(ctx context.Context) (*mcp.ListResourceTemplatesResult, error) {
		return u.inner.ListResourceTemplates(ctx, cursor)
	})
}

// ReadResource implements Upstream.
func (u *stdioUpstream) ReadResource(ctx context.Context, params *mcp.ReadResourceParams) (*mcp.ReadResourceResult, error) {
	return stdioCall(u.progress(ctx), u, func(ctx context.Context) (*mcp.ReadResourceResult, error) { return u.inner.ReadResource(ctx, params) })
}
