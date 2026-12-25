package tasks

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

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
	// removeWait is the longest wait for the end of a stop of a sandbox that
	// the user can be removing.
	removeWait = time.Minute
	// opPoll is the time between two looks at an operation.
	opPoll = 200 * time.Millisecond
	// attachRetry is the time before a new attach after a lost connection,
	// and maxAttach the largest number of attaches with no output.
	attachRetry = time.Second
	maxAttach   = 30
	// drainTime is the time for the output of a command that has ended.
	drainTime = time.Minute
	// maxReplay is the largest output that the guest gives again after a new
	// attach (ringSize in package agent). replayQuiet is a time with no output
	// that tells that all of it came.
	maxReplay   = 256 << 10
	replayQuiet = time.Second
	// minOverlap is the shortest end of a log that settle trusts, when the
	// guest does not have the start of the output any more.
	minOverlap = 64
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
	// The task, when this attempt was the last one to end, and an attempt
	// ended by itself after the last stop by the user.
	var last *Task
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
		t.news = t.news || !stopped
		if t.news && !t.Active() {
			last = t.clone()
		}
	})
	s.log.Info("an attempt of a task ended", "task", t.ID, "attempt", a.Number, "state", a.State)
	if last != nil && s.o.Ended != nil {
		s.o.Ended(last)
	}
}

// steps does the steps of an attempt. The fields of the attempt that it reads
// change only in this goroutine.
func (s *Service) steps(ctx context.Context, t *Task, a *Attempt) error {
	resumed := a.Exec != ""
	if !resumed {
		if err := s.start(ctx, t, a); err != nil {
			return err
		}
	}
	if a.EndedAt.IsZero() {
		code, err := s.follow(ctx, a.Exec, s.file(t, a, "log"), a.StartedAt.Add(t.Timeout), resumed)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.update(t, a, func(a *Attempt) {
			a.EndedAt, a.ExitCode = time.Now().UTC(), code
			switch {
			case errors.Is(err, errTimeLimit):
				a.Error = fmt.Sprintf("the agent did not end in the time limit of %s, and Sandpit stopped it", limit(t.Timeout))
			case err != nil:
				a.Error = shorten(err.Error(), 1000)
			}
		})
	}
	// The work of an agent that failed can be of use too.
	fail := a.Error
	if fail == "" && a.ExitCode != nil && *a.ExitCode != 0 {
		fail = fmt.Sprintf("the agent ended with the exit code %d", *a.ExitCode)
	}
	if fail != "" && killed(a.ExitCode) && s.removed(ctx, a) {
		return &sandbox.Error{Code: sandbox.CodeNotFound, Message: "the sandbox was removed before the agent ended",
			Hint: "To try again, run the task again. To stop an attempt and keep its sandbox, use: sandpit task stop TASK ATTEMPT"}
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
	// The manager knows the prompt command of the agent, also of an agent file
	// and with the model server of the sandbox.
	args := slices.Clone(t.Sandbox.AgentArgs)
	x, err := s.o.Sandboxes.Exec(ctx, a.SandboxID, sandbox.ExecRequest{Agent: true, Prompt: t.Prompt, AgentArgs: &args, Workdir: workdir(t, sb), Detach: true})
	if err != nil {
		return err
	}
	s.update(t, a, func(a *Attempt) { a.State, a.Exec, a.StartedAt = StateRunning, x.ID, time.Now().UTC() })
	return nil
}

// workdir returns the guest folder where the agent and the check run. Empty
// means the workspace of the sandbox.
func workdir(t *Task, sb *sandbox.Sandbox) string {
	if t.Sandbox.Mode != sandbox.ModeClone || t.Folder == "" || sb.Clone == nil {
		return ""
	}
	return path.Join(sb.Clone.Path, t.Folder)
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
	code, err := s.follow(ctx, x.ID, name, time.Now().Add(5*time.Minute), false)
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

// limit writes a time limit with no zero units, such as 2h or 1m30s.
func limit(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// follow writes the output of an exec to the log file name until the exec
// ends, and returns its exit code. At the end of the time it stops the exec.
// It attaches again after a lost connection. resumed tells that an earlier
// daemon started the exec, so that the log can have a part of its output.
func (s *Service) follow(ctx context.Context, execID, name string, deadline time.Time, resumed bool) (*int, error) {
	l, err := openLog(name)
	if err != nil {
		return nil, fmt.Errorf("open the log: %w", err)
	}
	defer l.close()
	if resumed {
		l.resume()
		// The command can have ended while no daemon ran. The time limit is
		// not for this time.
		if x, err := s.o.Sandboxes.GetExec(ctx, execID); err == nil && !x.Running && x.ExitCode != nil {
			_, _, _ = s.attach(ctx, execID, l, time.Time{})
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return x.ExitCode, nil
		}
	}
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
		l.resume()
	}
}

// attach copies the output of an exec to l until the exec ends or the
// connection is lost. got tells that it copied some output. At the deadline it
// stops the exec. The zero deadline is for an exec that has ended.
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
	left := drainTime
	if !deadline.IsZero() {
		left = time.Until(deadline)
	}
	limit := time.NewTimer(left)
	defer limit.Stop()
	select {
	case r := <-done:
		return r.got, r.code, r.err
	case <-limit.C:
	}
	if deadline.IsZero() {
		conn.Close()
		r := <-done
		return r.got, r.code, r.err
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
	resumed := a.CheckExec != ""
	if !resumed {
		sb, err := s.o.Sandboxes.Lookup(a.SandboxID)
		if err != nil {
			return fmt.Errorf("start the check command: %w", err)
		}
		x, err := s.o.Sandboxes.Exec(ctx, a.SandboxID, sandbox.ExecRequest{Cmd: []string{"sh", "-c", t.Check}, Workdir: workdir(t, sb), Detach: true})
		if err != nil {
			return fmt.Errorf("start the check command: %w", err)
		}
		s.update(t, a, func(a *Attempt) { a.State, a.CheckExec = StateChecking, x.ID })
	}
	began := time.Now()
	code, err := s.follow(ctx, a.CheckExec, s.file(t, a, "check.log"), began.Add(t.Timeout), resumed)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c := &Check{ExitCode: code, Duration: time.Since(began).Round(time.Millisecond)}
	switch {
	case killed(code) && s.removed(ctx, a):
		c.ExitCode, c.Error = nil, "the sandbox was removed before the check ended"
	case errors.Is(err, errTimeLimit):
		c.ExitCode, c.Error = nil, fmt.Sprintf("the check did not end in the time limit of %s, and Sandpit stopped it", limit(t.Timeout))
	case err != nil:
		c.ExitCode, c.Error = nil, shorten(err.Error(), 1000)
	}
	s.update(t, a, func(a *Attempt) { a.Check = c })
	return nil
}

// killed tells that a command ended with a signal, or that its exit code is not
// known. The remove of a sandbox ends its commands in this way.
func killed(code *int) bool { return code == nil || *code > 128 }

// removed tells that the sandbox of an attempt is gone, or that a remove of it
// runs. A remove first stops the sandbox, so it waits for the end of a stop.
func (s *Service) removed(ctx context.Context, a *Attempt) bool {
	ctx, cancel := context.WithTimeout(ctx, removeWait)
	defer cancel()
	for {
		sb, err := s.o.Sandboxes.Lookup(a.SandboxID)
		switch {
		case err != nil:
			return hasCode(err, sandbox.CodeNotFound)
		case sb.State == sandbox.StateRemoving:
			return true
		case sb.State != sandbox.StateStopping:
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(opPoll):
		}
	}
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
//
// After a new attach, the guest gives the last part of the output again. The
// log has the start of this part already (resume).
type logFile struct {
	mu   sync.Mutex
	f    *os.File
	n    int64
	tail []byte
	lost bool
	// replay is the output after a new attach, while waits is set. quiet
	// ends the wait.
	replay []byte
	waits  bool
	quiet  *time.Timer
}

func openLog(name string) (*logFile, error) {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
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

// resume prepares the log for the output after a new attach.
func (l *logFile) resume() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.settle()
	l.waits = l.n > 0
}

// settle writes the part of the output after a new attach that the log does
// not have. The caller holds l.mu.
func (l *logFile) settle() {
	if !l.waits {
		return
	}
	l.waits = false
	if l.quiet != nil {
		l.quiet.Stop()
		l.quiet = nil
	}
	p, part := l.replay, l.partial()
	l.replay = nil
	if len(p) == 0 || part {
		return
	}
	n := overlap(l.end(maxReplay), p)
	if n < minOverlap && len(p) >= maxReplay/2 {
		n = 0
		l.put([]byte("\n[sandpit: the daemon connected to the command again, so some lines can be missing or can be here two times]\n"))
	}
	l.put(p[n:])
}

// partial tells that the log has all of the replay, but not at its end. So the
// guest did not send all of the replay yet, and nothing in it is new. The caller
// holds l.mu.
func (l *logFile) partial() bool {
	end := l.end(maxReplay)
	return !bytes.HasSuffix(end, l.replay) && bytes.Contains(end, l.replay)
}

// end returns the last bytes of the log, at most max.
func (l *logFile) end(max int) []byte {
	if len(l.tail) >= max {
		return l.tail[len(l.tail)-max:]
	}
	n := min(l.n, int64(max-len(l.tail)))
	b := make([]byte, n, n+int64(len(l.tail)))
	if _, err := l.f.ReadAt(b, l.n-n); err != nil {
		return l.tail
	}
	return append(b, l.tail...)
}

// overlap returns the length of the longest end of a that b starts with.
func overlap(a, b []byte) int {
	if len(b) == 0 {
		return 0
	}
	// next is the failure function of Knuth, Morris and Pratt for b.
	next := make([]int32, len(b))
	step := func(k int, c byte) int {
		for k > 0 && (k == len(b) || b[k] != c) {
			k = int(next[k-1])
		}
		if b[k] == c {
			k++
		}
		return k
	}
	for i := 1; i < len(b); i++ {
		next[i] = int32(step(int(next[i-1]), b[i]))
	}
	k := 0
	for _, c := range a {
		k = step(k, c)
	}
	return k
}

func (l *logFile) write(p []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.waits {
		l.put(p)
		return
	}
	l.replay = append(l.replay, p...)
	if len(l.replay) >= maxReplay {
		l.settle()
		return
	}
	if l.quiet != nil {
		l.quiet.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(replayQuiet, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.quiet == t && !l.partial() {
			l.settle()
		}
	})
	l.quiet = t
}

// put adds p to the log. The caller holds l.mu.
func (l *logFile) put(p []byte) {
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

func (l *logFile) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.settle()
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
