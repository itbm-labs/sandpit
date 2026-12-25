package tasks

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/sandbox"
)

const (
	// maxLog is the largest log of a command. The end of a longer output
	// (logTail) comes after it.
	maxLog  = 32 << 20
	logTail = 1 << 20
	// maxPatch is the largest patch file of a result.
	maxPatch = 256 << 20
	// killGrace is the time between SIGTERM and SIGKILL after a time limit,
	// and killWait the time for the end after SIGKILL.
	killGrace = 10 * time.Second
	killWait  = 10 * time.Second
	// stopTimeout is the time that the processes get at the stop of the
	// sandbox of an attempt.
	stopTimeout = 10 * time.Second
	// opPoll is the time between two looks at an operation.
	opPoll = 200 * time.Millisecond
	// attachRetry is the time before a new attach after a lost connection,
	// and maxAttach the largest number of attaches with no output.
	attachRetry = time.Second
	maxAttach   = 30
)

// baseScript puts the clone $1 on the commit $2. A new clone has the HEAD of
// the host, which can be newer than the base of the task.
const baseScript = `cd "$1" && { test "$(git rev-parse HEAD)" = "$2" || git -c core.hooksPath=/dev/null reset -q --hard "$2"; }`

// run runs an attempt to its end, and writes its state.
func (s *Service) run(ctx context.Context, t *Task, a *Attempt) {
	err := s.steps(ctx, t, a)
	if s.ctx.Err() != nil {
		// The daemon stops. The next one goes on from the saved state.
		return
	}
	stopped := errors.Is(context.Cause(ctx), errStopped)
	if a.SandboxID != "" && (stopped || !t.KeepRunning) {
		sctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
		op, serr := s.o.Sandboxes.Stop(sctx, a.SandboxID, stopTimeout)
		if serr == nil {
			serr = s.wait(sctx, op)
		}
		cancel()
		if serr != nil && !hasCode(serr, sandbox.CodeNotFound) {
			s.log.Warn("cannot stop the sandbox of a task", "task", t.ID, "sandbox", a.Sandbox, "err", serr)
		}
		if s.ctx.Err() != nil {
			return
		}
	}
	s.update(t, a, func(a *Attempt) {
		a.FinishedAt = time.Now().UTC()
		switch {
		case stopped:
			a.State = StateStopped
		case err != nil:
			a.State, a.Error = StateFailed, shorten(err.Error(), 1000)
			var e *sandbox.Error
			if errors.As(err, &e) {
				a.Hint = shorten(e.Hint, 1000)
			}
		default:
			a.State = StateSucceeded
		}
	})
	s.log.Info("an attempt of a task ended", "task", t.ID, "attempt", a.Number, "state", a.State)
}

// steps does the steps of an attempt. The fields of the attempt that it reads
// change only in this goroutine.
func (s *Service) steps(ctx context.Context, t *Task, a *Attempt) error {
	if a.Exec == "" {
		if err := s.start(ctx, t, a); err != nil {
			return err
		}
	}
	if a.EndedAt.IsZero() {
		code, err := s.follow(ctx, a.Exec, s.file(t, a, "log"), a.StartedAt.Add(t.Timeout))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.update(t, a, func(a *Attempt) {
			a.EndedAt, a.ExitCode = time.Now().UTC(), code
			if err != nil {
				a.Error = shorten(err.Error(), 1000)
			}
		})
	}
	// The work of an agent that failed can be of use too.
	fail := a.Error
	if fail == "" && a.ExitCode != nil && *a.ExitCode != 0 {
		fail = fmt.Sprintf("the agent ended with the exit code %d", *a.ExitCode)
	}
	if a.Result == nil {
		s.update(t, a, func(a *Attempt) { a.State = StateSaving })
		if err := s.collect(ctx, t, a); err != nil {
			if fail != "" && ctx.Err() == nil {
				return errors.New(fail)
			}
			return err
		}
	}
	if fail != "" {
		return errors.New(fail)
	}
	if t.Check != "" && a.Check == nil {
		return s.check(ctx, t, a)
	}
	return nil
}

// start makes the sandbox and starts the agent.
func (s *Service) start(ctx context.Context, t *Task, a *Attempt) error {
	s.update(t, a, func(a *Attempt) { a.State = StateStarting })
	argv, err := agentCommand(t, a)
	if err != nil {
		return err
	}
	// The agent session of the sandbox would work in the same files.
	cctx := sandbox.WithoutAgent(ctx)
	op, err := s.o.Sandboxes.Create(cctx, t.Sandbox.request(t, a))
	if err != nil {
		return err
	}
	// Also after a stop: the sandbox that the create makes must have its ID
	// in the task, so that a remove finds it.
	werr := s.wait(s.ctx, op)
	sb, err := s.o.Sandboxes.Lookup(a.Sandbox)
	if err == nil && sb.Labels[LabelTask] == t.ID {
		s.update(t, a, func(a *Attempt) { a.SandboxID = sb.ID })
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case werr != nil:
		return werr
	case err != nil:
		return err
	case a.SandboxID == "":
		return conflict("Remove or rename that sandbox, then run the task again.", "the sandbox %s is not from this task", a.Sandbox)
	}
	if t.Sandbox.Mode == sandbox.ModeClone {
		if err := s.setBase(ctx, t, a, sb); err != nil {
			return err
		}
	}
	x, err := s.o.Sandboxes.Exec(ctx, a.SandboxID, sandbox.ExecRequest{Cmd: argv, Detach: true})
	if err != nil {
		return err
	}
	s.update(t, a, func(a *Attempt) { a.State, a.Exec, a.StartedAt = StateRunning, x.ID, time.Now().UTC() })
	return nil
}

// agentCommand returns the prompt command of the agent. The agent arguments
// of the user come after it.
func agentCommand(t *Task, a *Attempt) ([]string, error) {
	ag, ok := agents.Lookup(a.Agent)
	if ok {
		if argv, ok := ag.PromptArgv(t.Prompt); ok {
			return append(argv, t.Sandbox.AgentArgs...), nil
		}
	}
	return nil, invalid("", "the agent %s has no prompt mode", a.Agent)
}

func (s *Service) setBase(ctx context.Context, t *Task, a *Attempt, sb *sandbox.Sandbox) error {
	dir := sb.Workdir
	if sb.Clone != nil {
		dir = sb.Clone.Path
	}
	x, err := s.o.Sandboxes.Exec(ctx, a.SandboxID, sandbox.ExecRequest{Cmd: []string{"sh", "-c", baseScript, "sh", dir, t.Base}, Detach: true})
	if err != nil {
		return err
	}
	name := s.file(t, a, "log")
	code, err := s.follow(ctx, x.ID, name, time.Now().Add(5*time.Minute))
	if err == nil && (code == nil || *code != 0) {
		err = conflict("Look at the log of the attempt. Then run the task again.", "the clone does not have the commit %.12s of the repository", t.Base)
	}
	return err
}

// wait waits for the end of an operation.
func (s *Service) wait(ctx context.Context, op *sandbox.Operation) error {
	tick := time.NewTicker(opPoll)
	defer tick.Stop()
	for {
		now, err := s.o.Sandboxes.Operation(op.ID)
		if err != nil {
			return err
		}
		switch now.State {
		case sandbox.OpSucceeded:
			return nil
		case sandbox.OpFailed:
			if now.Err != nil {
				return now.Err
			}
			return fmt.Errorf("the operation %s failed", op.ID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// errTimeLimit tells that a command did not end in time.
var errTimeLimit = errors.New("the command did not end in the time limit")

// follow writes the output of an exec to the log file name until the exec
// ends, and returns its exit code. At the end of the time it stops the exec.
// It attaches again after a lost connection.
func (s *Service) follow(ctx context.Context, execID, name string, deadline time.Time) (*int, error) {
	l, err := openLog(name)
	if err != nil {
		return nil, fmt.Errorf("open the log: %w", err)
	}
	defer l.close()
	for try := 0; ; try++ {
		got, code, err := s.attach(ctx, execID, l, deadline)
		if code != nil || errors.Is(err, errTimeLimit) || ctx.Err() != nil {
			return code, err
		}
		if got {
			try = 0
		}
		x, xerr := s.o.Sandboxes.GetExec(ctx, execID)
		switch {
		case xerr == nil && !x.Running && x.ExitCode != nil:
			return x.ExitCode, nil
		case xerr != nil && (hasCode(xerr, sandbox.CodeConflict) || hasCode(xerr, sandbox.CodeNotFound)):
			return nil, errors.New("the sandbox stopped before the command ended")
		case try >= maxAttach:
			if xerr != nil {
				err = xerr
			}
			return nil, fmt.Errorf("the connection to the sandbox is lost: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(attachRetry):
		}
		l.note("the connection to the command started again, so some lines can be here two times")
	}
}

// attach copies the output of an exec to l until the exec ends or the
// connection is lost. got tells that it copied some output.
func (s *Service) attach(ctx context.Context, execID string, l *logFile, deadline time.Time) (got bool, code *int, err error) {
	conn, err := s.o.Sandboxes.Attach(ctx, execID)
	if err != nil {
		return false, nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	type result struct {
		got  bool
		code *int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		var r result
		for {
			typ, data, err := guestproto.ReadTyped(conn)
			if err != nil {
				r.err = err
				break
			}
			switch typ {
			case guestproto.FrameStdout, guestproto.FrameStderr:
				r.got = true
				l.write(data)
				continue
			case guestproto.FrameExit:
				var x guestproto.Exit
				if r.err = json.Unmarshal(data, &x); r.err == nil {
					r.code = &x.ExitCode
				}
			default:
				continue
			}
			break
		}
		done <- r
	}()
	limit := time.NewTimer(time.Until(deadline))
	defer limit.Stop()
	select {
	case r := <-done:
		return r.got, r.code, r.err
	case <-limit.C:
	}
	for _, k := range []struct {
		signal string
		wait   time.Duration
	}{{"SIGTERM", killGrace}, {"SIGKILL", killWait}} {
		b, _ := json.Marshal(guestproto.Signal{Signal: k.signal})
		_ = conn.SetWriteDeadline(time.Now().Add(k.wait))
		_ = guestproto.WriteTyped(conn, guestproto.FrameSignal, b)
		select {
		case r := <-done:
			return r.got, r.code, errTimeLimit
		case <-time.After(k.wait):
		}
	}
	conn.Close()
	<-done
	return true, nil, errTimeLimit
}

// collect saves the work of the sandbox.
func (s *Service) collect(ctx context.Context, t *Task, a *Attempt) error {
	res := &Result{}
	req := sandbox.WorkRequest{Message: subject(t.Prompt)}
	err := s.o.Sandboxes.CollectWork(ctx, a.SandboxID, req, func(w *sandbox.Work, pack, patch func(context.Context, io.Writer) error) error {
		sum := w.Diff.Totals()
		res.Work, res.Files, res.LinesAdded, res.LinesDeleted = *w, sum.Files, sum.LinesAdded, sum.LinesDeleted
		res.Work.Diff = nil
		if !w.Empty() {
			n, err := saveFile(s.file(t, a, "pack"), 0, func(f io.Writer) error { return pack(ctx, f) })
			if err != nil {
				return fmt.Errorf("save the commits: %w", err)
			}
			res.Pack = n > 0
		}
		if _, err := saveFile(s.file(t, a, "patch"), maxPatch, func(f io.Writer) error { return patch(ctx, f) }); err != nil {
			return fmt.Errorf("save the patch: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.update(t, a, func(a *Attempt) { a.Result = res })
	return nil
}

// check runs the check command of the task in the sandbox.
func (s *Service) check(ctx context.Context, t *Task, a *Attempt) error {
	if a.CheckExec == "" {
		x, err := s.o.Sandboxes.Exec(ctx, a.SandboxID, sandbox.ExecRequest{Cmd: []string{"sh", "-c", t.Check}, Detach: true})
		if err != nil {
			return fmt.Errorf("start the check command: %w", err)
		}
		s.update(t, a, func(a *Attempt) { a.State, a.CheckExec = StateChecking, x.ID })
	}
	began := time.Now()
	code, err := s.follow(ctx, a.CheckExec, s.file(t, a, "check.log"), began.Add(t.Timeout))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c := &Check{ExitCode: code, Duration: time.Since(began).Round(time.Millisecond)}
	if err != nil {
		c.ExitCode, c.Error = nil, shorten(err.Error(), 1000)
	}
	s.update(t, a, func(a *Attempt) { a.Check = c })
	return nil
}

// subject is the message for the commit of the files that the agent did not
// commit: the first line of the prompt.
func subject(prompt string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	return shorten(line, 72)
}

// shorten makes one line with at most n bytes from a text, with no control
// characters.
func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.In(r, unicode.Cf, unicode.Co) {
			return -1
		}
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)), " ")
	if len(s) <= n {
		return s
	}
	s = s[:n-3]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return strings.TrimSpace(s) + "..."
}

func randomID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var errTooLarge = errors.New("the text ends here, because it is too large")

// saveFile writes a file with f and returns its size. With max, a longer
// content ends at max.
func saveFile(name string, max int64, f func(io.Writer) error) (int64, error) {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".tmp-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	w := &capWriter{w: tmp, max: max}
	if err := f(w); err != nil && !(w.full && max > 0) {
		return 0, err
	}
	if err := errors.Join(tmp.Chmod(0o600), tmp.Close()); err != nil {
		return 0, err
	}
	return w.n, os.Rename(tmp.Name(), name)
}

type capWriter struct {
	w      io.Writer
	n, max int64
	full   bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	if c.max > 0 && c.n+int64(len(p)) > c.max {
		if !c.full {
			c.full = true
			fmt.Fprintf(c.w, "\n[sandpit: %v]\n", errTooLarge)
		}
		return 0, errTooLarge
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func writeFile(name string, data []byte) error {
	_, err := saveFile(name, 0, func(w io.Writer) error { _, err := w.Write(data); return err })
	return err
}

// logFile is the log of a command. It keeps the first maxLog bytes and the
// last logTail bytes.
type logFile struct {
	f    *os.File
	n    int64
	tail []byte
	lost bool
}

func openLog(name string) (*logFile, error) {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &logFile{f: f, n: fi.Size()}, nil
}

func (l *logFile) write(p []byte) {
	if room := maxLog - l.n; room > 0 {
		n, _ := l.f.Write(p[:min(int64(len(p)), room)])
		l.n += int64(n)
		p = p[n:]
	}
	if len(p) == 0 {
		return
	}
	l.tail = append(l.tail, p...)
	if len(l.tail) > 2*logTail {
		l.tail = append([]byte(nil), l.tail[len(l.tail)-logTail:]...)
		l.lost = true
	}
}

func (l *logFile) note(text string) { l.write([]byte("\n[sandpit: " + text + "]\n")) }

func (l *logFile) close() {
	if len(l.tail) > 0 {
		if over := len(l.tail) - logTail; over > 0 {
			l.tail, l.lost = l.tail[over:], true
		}
		if l.lost {
			_, _ = l.f.WriteString("\n[sandpit: the log is too large, so some lines are not here]\n")
		}
		_, _ = l.f.Write(l.tail)
	}
	_ = l.f.Close()
}
