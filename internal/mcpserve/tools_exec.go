package mcpserve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The exec tools: sandbox_exec, exec_output and exec_kill.

// Limits of the commands.
const (
	defaultTimeout   = 120 * time.Second
	maxTimeout       = 3600 * time.Second
	defaultMaxOutput = 64 << 10
	maxMaxOutput     = 1 << 20
	maxStdin         = 1 << 20
	maxArgv          = 4096
	maxArgvBytes     = 1 << 20
	maxEnv           = 256
	maxBackground    = 16
	maxWait          = 60 * time.Second
)

func init() {
	register("sandbox_exec", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "sandbox_exec",
			Description: "Run a command in a running sandbox, with no shell, and return its exit code and output. " +
				"Give the command as argv, for example [\"sh\", \"-c\", \"make test\"]. " +
				"At the time limit, the server sends SIGTERM, and SIGKILL 5 seconds later. " +
				"Each output stream keeps its first 32 KiB and its last bytes, up to max_output. " +
				"With background, the call returns an exec_id at once: use exec_output to read the output and exec_kill to stop the command.",
			Annotations: changes("Run a command", true, false),
		}, s.sandboxExec)
	})
	register("exec_output", ScopeRead, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "exec_output",
			Description: "Read the new output of a background command of sandbox_exec, and tell if it ended. " +
				"Give the offsets of the last result to get only the output after them. " +
				"With wait_s, the call waits up to that number of seconds for new output or for the end.",
			Annotations: readOnly("Read command output"),
		}, s.execOutput)
	})
	register("exec_kill", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name:        "exec_kill",
			Description: "Send a signal to a background command of sandbox_exec. The default signal is TERM.",
			Annotations: changes("Stop a command", true, false),
		}, s.execKill)
	})
}

type execIn struct {
	Name       string            `json:"name" jsonschema:"The name or the ID of a running sandbox."`
	Argv       []string          `json:"argv" jsonschema:"The command and its arguments. The sandbox runs it with no shell."`
	Stdin      string            `json:"stdin,omitempty" jsonschema:"Text for the standard input of the command, at most 1 MiB."`
	Workdir    string            `json:"workdir,omitempty" jsonschema:"The absolute folder in the sandbox where the command starts. The default is the workspace or the home folder of the agent user."`
	Env        map[string]string `json:"env,omitempty" jsonschema:"More environment variables of the command."`
	User       string            `json:"user,omitempty" jsonschema:"The user name or UID in the sandbox. The default is the agent user."`
	TimeoutS   int               `json:"timeout_s,omitempty" jsonschema:"The time limit in seconds, from 1 to 3600. The default is 120."`
	MaxOutput  int               `json:"max_output,omitempty" jsonschema:"The largest number of bytes kept of each output stream, from 1024 to 1048576. The default is 65536."`
	Background bool              `json:"background,omitempty" jsonschema:"Return an exec_id at once and run the command in the background. At most 16 background commands are kept."`
}

type execOut struct {
	ExecID          string `json:"exec_id,omitempty" jsonschema:"The ID of a background command, for exec_output and exec_kill."`
	ExitCode        *int   `json:"exit_code,omitempty" jsonschema:"The exit code of the command. It is not set when the command did not end, or when the server lost the connection to it."`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	TruncatedStdout bool   `json:"truncated_stdout,omitempty" jsonschema:"True when stdout lost bytes between its first and its last part."`
	TruncatedStderr bool   `json:"truncated_stderr,omitempty" jsonschema:"True when stderr lost bytes between its first and its last part."`
	OmittedStdout   int64  `json:"omitted_stdout,omitempty" jsonschema:"The number of bytes of stdout that the result does not have."`
	OmittedStderr   int64  `json:"omitted_stderr,omitempty" jsonschema:"The number of bytes of stderr that the result does not have."`
	TimedOut        bool   `json:"timed_out,omitempty" jsonschema:"True when the command reached its time limit."`
	DurationMs      int64  `json:"duration_ms"`
	Error           string `json:"error,omitempty" jsonschema:"Why the result has no exit code."`
}

// execSpec is a command to run. agent_run uses it too.
type execSpec struct {
	sandbox    string
	argv       []string
	stdin      string
	workdir    string
	env        map[string]string
	user       string
	timeout    time.Duration
	maxOutput  int
	background bool
}

func (s *Server) sandboxExec(ctx context.Context, in execIn) (execOut, error) {
	spec, err := execSpecOf(in)
	if err != nil {
		return execOut{}, err
	}
	return s.runExec(ctx, spec)
}

// execSpecOf checks the arguments of sandbox_exec.
func execSpecOf(in execIn) (execSpec, error) {
	spec := execSpec{
		sandbox:    in.Name,
		argv:       in.Argv,
		stdin:      in.Stdin,
		workdir:    in.Workdir,
		env:        in.Env,
		user:       in.User,
		timeout:    defaultTimeout,
		maxOutput:  defaultMaxOutput,
		background: in.Background,
	}
	if err := checkName(in.Name); err != nil {
		return spec, err
	}
	if len(in.Argv) == 0 || in.Argv[0] == "" {
		return spec, toolError("argv is required: give the command and its arguments, for example [\"ls\", \"-l\"]")
	}
	if len(in.Argv) > maxArgv {
		return spec, toolError("argv has more than %d items", maxArgv)
	}
	n := 0
	for _, a := range in.Argv {
		n += len(a)
	}
	if n > maxArgvBytes {
		return spec, toolError("argv has more than %d bytes", maxArgvBytes)
	}
	if len(in.Stdin) > maxStdin {
		return spec, toolError("stdin has more than %d bytes", maxStdin)
	}
	if in.Workdir != "" && !strings.HasPrefix(in.Workdir, "/") {
		return spec, toolError("workdir must be an absolute path in the sandbox")
	}
	if len(in.Env) > maxEnv {
		return spec, toolError("env has more than %d variables", maxEnv)
	}
	switch {
	case in.TimeoutS < 0 || in.TimeoutS > int(maxTimeout/time.Second):
		return spec, toolError("timeout_s must be from 1 to %d", int(maxTimeout/time.Second))
	case in.TimeoutS > 0:
		spec.timeout = time.Duration(in.TimeoutS) * time.Second
	}
	switch {
	case in.MaxOutput == 0:
	case in.MaxOutput < 1024 || in.MaxOutput > maxMaxOutput:
		return spec, toolError("max_output must be from 1024 to %d", maxMaxOutput)
	default:
		spec.maxOutput = in.MaxOutput
	}
	return spec, nil
}

// errStopping is the error of a command that the server does not start,
// because Close was called.
var errStopping = errors.New("the MCP server is stopping, so it starts no new commands")

// execRun is one command that the server runs.
type execRun struct {
	id         string
	sandbox    string
	background bool
	started    time.Time
	sess       *client.Session
	doneCh     chan struct{}
	stopCh     chan struct{}
	stopOnce   sync.Once

	mu       sync.Mutex
	stdout   *ring
	stderr   *ring
	changed  chan struct{} // closed and replaced at each change
	done     bool
	ended    time.Time
	exitCode *int
	timedOut bool
	errText  string
}

// streamWriter writes the output of one stream into the ring of a run.
type streamWriter struct {
	r      *execRun
	stderr bool
}

func (w streamWriter) Write(p []byte) (int, error) {
	w.r.mu.Lock()
	defer w.r.mu.Unlock()
	if w.stderr {
		_, _ = w.r.stderr.Write(p)
	} else {
		_, _ = w.r.stdout.Write(p)
	}
	w.r.changedLocked()
	return len(p), nil
}

// changedLocked wakes the callers that wait for a change. The caller
// holds r.mu.
func (r *execRun) changedLocked() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// signal sends a signal to the command. An error means that the command
// or its connection ended, so it is ignored.
func (r *execRun) signal(name string) {
	_ = r.sess.Signal(name)
}

// stop starts the stop of the command: SIGTERM, then SIGKILL.
func (r *execRun) stop() {
	r.stopOnce.Do(func() { close(r.stopCh) })
}

// runExec starts a command. For a foreground command, it waits for the
// end and returns the result. For a background command, it returns the
// exec ID at once.
func (s *Server) runExec(ctx context.Context, spec execSpec) (execOut, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return execOut{}, errStopping
	}
	if spec.background {
		if err := s.roomForBackground(); err != nil {
			return execOut{}, err
		}
	}
	req := api.ExecCreate{Cmd: ptr(slices.Clone(spec.argv))}
	if spec.stdin != "" {
		req.Stdin = ptr(true)
	}
	if spec.workdir != "" {
		req.Workdir = ptr(spec.workdir)
	}
	if len(spec.env) > 0 {
		env := make(map[string]string, len(spec.env))
		for k, v := range spec.env {
			env[k] = v
		}
		req.Env = &env
	}
	if spec.user != "" {
		req.User = ptr(spec.user)
	}
	x, err := s.c.CreateExec(ctx, spec.sandbox, req)
	if err != nil {
		return execOut{}, err
	}
	r := &execRun{
		id:         x.Id,
		sandbox:    spec.sandbox,
		background: spec.background,
		started:    time.Now(),
		doneCh:     make(chan struct{}),
		stopCh:     make(chan struct{}),
		stdout:     outputRing(spec.maxOutput),
		stderr:     outputRing(spec.maxOutput),
		changed:    make(chan struct{}),
	}
	opts := client.AttachOptions{Stdout: streamWriter{r: r}, Stderr: streamWriter{r: r, stderr: true}}
	if spec.stdin != "" {
		opts.Stdin = strings.NewReader(spec.stdin)
		opts.CloseStdin = true
	}
	// The attach uses the context of the server, not the context of the
	// call: the end of a call must not leave the command without its
	// connection. A cancelled call stops the command instead.
	sess, err := s.c.Attach(s.base, x.Id, opts)
	if err != nil {
		return execOut{}, err
	}
	r.sess = sess
	if err := s.track(r); err != nil {
		r.signal("SIGKILL")
		_ = sess.Close()
		return execOut{}, err
	}
	go s.watch(r, spec.timeout)
	if spec.background {
		return execOut{ExecID: r.id, Stdout: "", Stderr: ""}, nil
	}
	select {
	case <-r.doneCh:
	case <-ctx.Done():
		r.stop()
		return execOut{}, ctx.Err()
	}
	return r.result(), nil
}

// roomForBackground makes room for one more background command. It drops
// the oldest command that ended, or gives an error when 16 commands run.
// track checks the limit again, because two calls can run at the same
// time.
func (s *Server) roomForBackground() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.roomLocked()
}

// roomLocked does the work of roomForBackground. The caller holds s.mu.
func (s *Server) roomLocked() error {
	s.sweepLocked()
	if len(s.execs) < maxBackground {
		return nil
	}
	var oldest *execRun
	for _, r := range s.execs {
		r.mu.Lock()
		ended, done := r.ended, r.done
		r.mu.Unlock()
		if done && (oldest == nil || ended.Before(oldest.ended)) {
			oldest = r
		}
	}
	if oldest == nil {
		return toolError("%d background commands run: wait for one to end, or stop one with exec_kill", maxBackground)
	}
	delete(s.execs, oldest.id)
	return nil
}

// sweepLocked drops the background commands that ended more than
// keepDone ago. The caller holds s.mu.
func (s *Server) sweepLocked() {
	now := time.Now()
	for id, r := range s.execs {
		r.mu.Lock()
		old := r.done && now.Sub(r.ended) > s.keepDone
		r.mu.Unlock()
		if old {
			delete(s.execs, id)
		}
	}
}

// track adds a run to the tables of the server. For a background command,
// it checks the limit of background commands again under the same lock.
func (s *Server) track(r *execRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errStopping
	}
	if r.background {
		if err := s.roomLocked(); err != nil {
			return err
		}
	}
	s.live[r] = struct{}{}
	if r.background {
		s.execs[r.id] = r
	}
	return nil
}

// watch waits for the end of a command and enforces its time limit. At
// the limit, or when stop is called, it sends SIGTERM, then SIGKILL after
// killGrace. When the command still did not end after another killGrace,
// it closes the connection.
func (s *Server) watch(r *execRun, timeout time.Duration) {
	limit := time.NewTimer(timeout)
	defer limit.Stop()
	var term, kill <-chan time.Time
	stopCh := r.stopCh
	stopping := false
	beginStop := func() {
		if stopping {
			return
		}
		stopping, stopCh = true, nil
		r.signal("SIGTERM")
		term = time.After(s.killGrace)
	}
	for {
		select {
		case <-r.sess.Done():
			s.finish(r)
			return
		case <-limit.C:
			r.mu.Lock()
			r.timedOut = true
			r.mu.Unlock()
			beginStop()
		case <-stopCh:
			beginStop()
		case <-term:
			term = nil
			r.signal("SIGKILL")
			kill = time.After(s.killGrace)
		case <-kill:
			kill = nil
			_ = r.sess.Close()
		}
	}
}

// finish records the end of a command.
func (s *Server) finish(r *execRun) {
	code, err := r.sess.Wait()
	r.mu.Lock()
	r.done = true
	r.ended = time.Now()
	switch {
	case err == nil:
		r.exitCode = ptr(code)
	case errors.Is(err, client.ErrDetached):
		r.errText = "the command did not stop after SIGKILL, so the server closed the connection to it"
	case errors.Is(err, context.Canceled):
		r.errText = "the MCP server stopped before the command ended"
	case errors.Is(err, client.ErrNoExitCode):
		r.errText = "the connection to the command closed before the command ended"
	default:
		r.errText = "the connection to the command closed before the command ended: " + cleanErr(err)
	}
	r.changedLocked()
	r.mu.Unlock()
	s.mu.Lock()
	delete(s.live, r)
	if !r.background {
		delete(s.execs, r.id)
	}
	s.mu.Unlock()
	close(r.doneCh)
}

// result returns the result of a command that ended.
func (r *execRun) result() execOut {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := execOut{
		ExitCode:   r.exitCode,
		TimedOut:   r.timedOut,
		DurationMs: r.ended.Sub(r.started).Milliseconds(),
		Error:      r.errText,
	}
	out.Stdout, out.OmittedStdout = joinParts(r.stdout)
	out.Stderr, out.OmittedStderr = joinParts(r.stderr)
	out.TruncatedStdout = out.OmittedStdout > 0
	out.TruncatedStderr = out.OmittedStderr > 0
	return out
}

// joinParts returns the kept output of a stream as text: the head, a
// line that tells the number of lost bytes, and the tail.
func joinParts(rg *ring) (string, int64) {
	head, tail, omitted := rg.Parts()
	if omitted == 0 {
		return cleanOutput(append(head, tail...)), 0
	}
	var b bytes.Buffer
	b.WriteString(cleanOutput(trimPartialRune(head)))
	fmt.Fprintf(&b, "\n[sandpit: %d bytes of output are not shown]\n", omitted)
	b.WriteString(cleanOutput(trimLeadingPartial(tail)))
	return b.String(), omitted
}

// trimLeadingPartial removes the continuation bytes of a UTF-8 character
// at the start of b, which the ring cut.
func trimLeadingPartial(b []byte) []byte {
	for i := 0; i < len(b) && i < utf8.UTFMax; i++ {
		if utf8.RuneStart(b[i]) {
			return b[i:]
		}
	}
	// More continuation bytes than a character has: bad UTF-8, which
	// cleanOutput replaces.
	return b
}

type execOutputIn struct {
	ExecID       string `json:"exec_id" jsonschema:"The exec_id of a background command."`
	StdoutOffset int64  `json:"stdout_offset,omitempty" jsonschema:"Return stdout from this byte offset: the stdout_offset of the last result. The default is 0."`
	StderrOffset int64  `json:"stderr_offset,omitempty" jsonschema:"Return stderr from this byte offset: the stderr_offset of the last result. The default is 0."`
	WaitS        int    `json:"wait_s,omitempty" jsonschema:"Wait up to this number of seconds, at most 60, for new output or for the end of the command. The default is 0."`
	MaxBytes     int    `json:"max_bytes,omitempty" jsonschema:"The largest number of bytes of each stream in the result, from 1024 to 1048576. The default is 65536."`
}

type execOutputOut struct {
	ExecID        string `json:"exec_id"`
	Done          bool   `json:"done" jsonschema:"True when the command ended."`
	ExitCode      *int   `json:"exit_code,omitempty"`
	TimedOut      bool   `json:"timed_out,omitempty"`
	Error         string `json:"error,omitempty"`
	Stdout        string `json:"stdout"`
	Stderr        string `json:"stderr"`
	StdoutOffset  int64  `json:"stdout_offset" jsonschema:"The offset for the next call."`
	StderrOffset  int64  `json:"stderr_offset" jsonschema:"The offset for the next call."`
	SkippedStdout int64  `json:"skipped_stdout,omitempty" jsonschema:"The number of bytes of stdout after the offset that the server did not keep."`
	SkippedStderr int64  `json:"skipped_stderr,omitempty" jsonschema:"The number of bytes of stderr after the offset that the server did not keep."`
	DurationMs    int64  `json:"duration_ms"`
}

func (s *Server) execOutput(ctx context.Context, in execOutputIn) (execOutputOut, error) {
	r, err := s.background(in.ExecID)
	if err != nil {
		return execOutputOut{}, err
	}
	limit := defaultMaxOutput
	switch {
	case in.MaxBytes == 0:
	case in.MaxBytes < 1024 || in.MaxBytes > maxMaxOutput:
		return execOutputOut{}, toolError("max_bytes must be from 1024 to %d", maxMaxOutput)
	default:
		limit = in.MaxBytes
	}
	if in.WaitS < 0 || in.WaitS > int(maxWait/time.Second) {
		return execOutputOut{}, toolError("wait_s must be from 0 to %d", int(maxWait/time.Second))
	}
	if in.StdoutOffset < 0 || in.StderrOffset < 0 {
		return execOutputOut{}, toolError("an offset must not be negative")
	}
	if in.WaitS > 0 {
		wait := time.NewTimer(time.Duration(in.WaitS) * time.Second)
		defer wait.Stop()
		for {
			r.mu.Lock()
			ready := r.done || r.stdout.Total() > in.StdoutOffset || r.stderr.Total() > in.StderrOffset
			changed := r.changed
			r.mu.Unlock()
			if ready {
				break
			}
			select {
			case <-changed:
				continue
			case <-wait.C:
			case <-ctx.Done():
				return execOutputOut{}, ctx.Err()
			}
			break
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := execOutputOut{ExecID: r.id, Done: r.done, ExitCode: r.exitCode, TimedOut: r.timedOut, Error: r.errText}
	end := time.Now()
	if r.done {
		end = r.ended
	}
	out.DurationMs = end.Sub(r.started).Milliseconds()
	out.Stdout, out.StdoutOffset, out.SkippedStdout = readStream(r.stdout, in.StdoutOffset, limit, r.done)
	out.Stderr, out.StderrOffset, out.SkippedStderr = readStream(r.stderr, in.StderrOffset, limit, r.done)
	return out, nil
}

// readStream reads the output of a stream from an offset as text. While
// the command runs, an incomplete UTF-8 character at the end stays for
// the next call.
func readStream(rg *ring, off int64, limit int, done bool) (string, int64, int64) {
	data, next, skipped := rg.Since(off, limit)
	if skipped > 0 {
		// The ring can cut a character at the start of the tail. Its
		// bytes count as skipped.
		kept := trimLeadingPartial(data)
		skipped += int64(len(data) - len(kept))
		data = kept
	}
	// A result with only the incomplete character keeps it, so that a
	// cut at the end of the head cannot stop the reader at one offset.
	if kept := trimPartialRune(data); (!done || next < rg.Total()) && len(kept) > 0 {
		next -= int64(len(data) - len(kept))
		data = kept
	}
	return cleanOutput(data), next, skipped
}

type execKillIn struct {
	ExecID string `json:"exec_id" jsonschema:"The exec_id of a background command."`
	Signal string `json:"signal,omitempty" jsonschema:"The signal: TERM, KILL, INT, HUP, QUIT, USR1 or USR2. The default is TERM."`
}

type execKillOut struct {
	ExecID string `json:"exec_id"`
	Signal string `json:"signal"`
	Done   bool   `json:"done" jsonschema:"True when the command ended before the signal."`
}

// killSignals are the signals that exec_kill sends.
var killSignals = []string{"TERM", "KILL", "INT", "HUP", "QUIT", "USR1", "USR2"}

func (s *Server) execKill(_ context.Context, in execKillIn) (execKillOut, error) {
	r, err := s.background(in.ExecID)
	if err != nil {
		return execKillOut{}, err
	}
	sig := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(in.Signal)), "SIG")
	if sig == "" {
		sig = "TERM"
	}
	if !slices.Contains(killSignals, sig) {
		return execKillOut{}, toolError("signal must be one of %s", strings.Join(killSignals, ", "))
	}
	r.mu.Lock()
	done := r.done
	r.mu.Unlock()
	out := execKillOut{ExecID: r.id, Signal: "SIG" + sig, Done: done}
	if !done {
		r.signal("SIG" + sig)
	}
	return out, nil
}

// background returns a background command by exec ID.
func (s *Server) background(id string) (*execRun, error) {
	if id == "" {
		return nil, toolError("exec_id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	r, ok := s.execs[id]
	if !ok {
		return nil, toolError("no background command has the exec_id %q: it is unknown, or it ended more than 30 minutes ago", cleanText(id, 128))
	}
	return r, nil
}
