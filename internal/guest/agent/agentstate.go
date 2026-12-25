//go:build linux

package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The state of the agent session.
//
// When Config.AgentState is set, the boot step bootAgentState makes the
// folder guestproto.AgentStateDir in the folder of the BROWSER shim. It
// has the socket guestproto.AgentStateSocket with mode 0666 and the
// command guestproto.AgentStateCommand, which is a link to sandpit-init or
// a copy of it, as the BROWSER shim. Before each start of the agent
// session, writeAgentHooks writes the hook files of the agent programs
// (agenthooks.go).
//
// The agent session gives its output, its input, the size of its terminal
// and its exit code to a sessionWatch. A hook of the agent program runs
// the command. The command reads the JSON of the hook, and sends only a
// small report to the socket. An agentstate.Tracker makes the state from
// these inputs. Each change goes to the OpAgentState call of the daemon.
//
// All the reports come from guest programs, so they are untrusted: the
// guest agent takes a fixed set of events and one short clean line of
// text. The state is only information for the user. No other part of
// Sandpit makes a decision from it.
//
// More than one agent program can run in a sandbox. The guest agent takes
// only the reports of the agent session. When an agent program starts
// another one, for example "claude" runs "codex exec" as a tool, only the
// reports of the first one count.

const (
	// stateMaxConns is the number of reports that the guest agent reads at
	// the same time.
	stateMaxConns = 16
	// stateLineWait is the time that the command has to send its report.
	stateLineWait = 5 * time.Second
	// stateReplyWait limits the write of the answer to the command.
	stateReplyWait = time.Second
	// stateInterval is the shortest time between two AgentState frames.
	stateInterval = 100 * time.Millisecond
	// stateCheckInterval is the time between two looks at the process of
	// the agent session while its terminal is in use.
	stateCheckInterval = 500 * time.Millisecond
	// stateCheckTime is how long the looks go on after the last use of
	// the terminal.
	stateCheckTime = 1200 * time.Millisecond
	// maxParents is the number of parent processes that the guest agent
	// follows from a report.
	maxParents = 64
)

func init() { registerFeature(guestproto.FeatureAgentState) }

// stateLine is the message of the command to the guest agent.
type stateLine struct {
	agentstate.Report
	// Session tells that the command ran in the agent session. A tmux
	// server in the session has no parent in it.
	Session bool `json:"session,omitempty"`
}

// The answers of the guest agent to the command.
const (
	stateAnswerOK      = "ok"
	stateAnswerIgnored = "ignored"
	stateAnswerBad     = "bad"
)

// stateWatch keeps the state of the agent session of an agent.
type stateWatch struct {
	log      *logger
	procRoot string
	// command is the real path of the command, and dir is the folder of
	// it.
	command string
	dir     string
	badLine rateLog

	mu sync.Mutex
	// cur is the session that runs or that ran last. It is nil before the
	// first start.
	cur *sessionWatch
	// base is added to the numbers of the states of cur, so that a number
	// is used only one time in this boot.
	base uint64
	// st is the state that the daemon gets. st.Seq is 0 before the first
	// session.
	st agentstate.Status
	// changed is closed when st changes.
	changed chan struct{}
	waiting bool // the file guestproto.AgentStateWaiting exists
	closed  bool
}

// sessionWatch follows one run of the agent session. A nil sessionWatch
// does nothing.
type sessionWatch struct {
	w    *stateWatch
	kick chan struct{} // wakes run when wakeAt is too late
	done chan struct{} // closed when the run ended

	// The fields below use w.mu.
	tr     *agentstate.Tracker
	filter agentstate.Filter
	input  agentstate.InputScanner
	pid    int
	ended  bool
	// owner is the agent program that sent the last report.
	owner procID
	// wakeAt is when run wakes, or zero.
	wakeAt time.Time
	// checkAt is the next look at the process, or zero. checkEnd is when
	// the looks end.
	checkAt, checkEnd time.Time
}

// procID names a process also when its PID is used again.
type procID struct {
	pid   int
	start uint64
}

// bootAgentState is the boot step of the agent state.
func (a *agent) bootAgentState() {
	if !a.cfg.AgentState {
		return
	}
	dir := a.sys.path(guestproto.BrowserSocketDir)
	exe, _ := os.Executable()
	ln, err := makeStateDir(dir, exe, "/proc/self/exe")
	if err != nil {
		// The terminal output still gives a state.
		a.log.printf("make the socket for the state of the agent: %v", err)
	}
	w := &stateWatch{
		log:      a.log,
		procRoot: a.opts.procRoot,
		command:  a.sys.path(guestproto.AgentStateCommand),
		dir:      a.sys.path(guestproto.AgentStateDir),
		changed:  make(chan struct{}),
	}
	a.state.Store(w)
	if ln != nil {
		go w.acceptLoop(ln)
	}
	go func() {
		<-a.quit
		w.close()
		if ln != nil {
			_ = ln.Close()
		}
	}()
}

// makeStateDir makes the folder of the agent state in the shim folder dir,
// with the command, and listens on the socket in it. exe is the path of
// sandpit-init in the guest, and self is a path that opens the running
// sandpit-init (see makeBrowserShim).
func makeStateDir(dir, exe, self string) (*net.UnixListener, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	fd, err := openDirNoFollow(dir)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	sub := filepath.Join(dir, filepath.Base(guestproto.AgentStateDir))
	ln, err := listenSocketDir(sub, filepath.Base(guestproto.AgentStateSocket))
	if err != nil {
		return nil, err
	}
	sfd, err := openDirNoFollow(sub)
	if err != nil {
		ln.Close()
		return nil, err
	}
	defer unix.Close(sfd)
	name := filepath.Base(guestproto.AgentStateCommand)
	for _, old := range []string{name, filepath.Base(guestproto.AgentStateWaiting)} {
		if err := removeOldEntry(sfd, old); err != nil {
			ln.Close()
			return nil, err
		}
	}
	switch shim := filepath.Base(guestproto.BrowserShim); {
	case shimLinkOK(sub, exe, self):
		err = unix.Symlinkat(exe, sfd, name)
	case isRootFile(fd, shim):
		// In a microVM, the BROWSER shim is a copy of sandpit-init. One
		// copy is enough.
		err = unix.Symlinkat("../"+shim, sfd, name)
	default:
		err = copyShim(sfd, name, self)
	}
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("make the command: %w", err)
	}
	return ln, nil
}

// isRootFile tells if name in the folder fd is a regular file of the user
// of sandpit-init that each user can run.
func isRootFile(fd int, name string) bool {
	var st unix.Stat_t
	err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	return err == nil && st.Mode&unix.S_IFMT == unix.S_IFREG && int(st.Uid) == os.Geteuid() && st.Mode&0o777 == 0o755
}

// beginAgentState prepares a new run of the agent session: it writes the
// hook files and adds guestproto.AgentStateEnv to the environment. Call
// started of the result when the process runs. A run that did not start
// changes nothing. The result is nil when the agent state is off.
func (a *agent) beginAgentState(spec *execSpec) *sessionWatch {
	w := a.state.Load()
	if w == nil {
		return nil
	}
	a.writeAgentHooks(spec)
	spec.env = append(slices.DeleteFunc(spec.env, func(kv string) bool {
		return strings.HasPrefix(kv, guestproto.AgentStateEnv+"=")
	}), guestproto.AgentStateEnv+"="+guestproto.AgentStateCommand)
	tr := agentstate.NewTracker(time.Now())
	if agentstate.RunsOnePrompt(spec.argv) {
		tr.OnePrompt()
	}
	return &sessionWatch{
		w:    w,
		kick: make(chan struct{}, 1),
		done: make(chan struct{}),
		tr:   tr,
	}
}

// started tells that the process pid of the run started.
func (s *sessionWatch) started(pid int) {
	if s == nil {
		return
	}
	w := s.w
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.base = w.st.Seq
	w.cur, s.pid = s, pid
	now := time.Now()
	s.touch(now)
	s.publish()
	go s.run()
}

// current tells if s is the run of the agent session now. w.mu must be
// held.
func (s *sessionWatch) current() bool { return s.w.cur == s && !s.w.closed && !s.ended }

// output tells that the program wrote p to its terminal.
func (s *sessionWatch) output(p []byte) {
	if s == nil {
		return
	}
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	if s.ended {
		return
	}
	now := time.Now()
	_, notes := s.filter.Feed(p)
	s.tr.Output(now)
	for _, n := range notes {
		s.tr.Notify(n, now)
	}
	s.touch(now)
	s.publish()
}

// typed tells that a client sent the input p.
func (s *sessionWatch) typed(p []byte) {
	if s == nil {
		return
	}
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	if s.ended {
		return
	}
	now := time.Now()
	s.tr.Input(s.input.Scan(p), now)
	s.touch(now)
	s.publish()
}

// resized tells that the terminal has a new size, so that the program
// writes its screen again.
func (s *sessionWatch) resized() {
	if s == nil {
		return
	}
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	s.tr.Redraw(time.Now())
}

// exited tells that the process ended with the exit code.
func (s *sessionWatch) exited(code int) {
	if s == nil {
		return
	}
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	if s.ended {
		return
	}
	s.tr.Exit(code, time.Now())
	s.publish()
	s.ended = true
	close(s.done)
}

// touch plans the looks at the process after a use of the terminal. w.mu
// must be held.
func (s *sessionWatch) touch(now time.Time) {
	s.checkEnd = now.Add(stateCheckTime)
	if s.checkAt.IsZero() {
		s.checkAt = now.Add(stateCheckInterval)
	}
}

// next returns when run must wake, or zero. w.mu must be held.
func (s *sessionWatch) next() time.Time {
	at, ok := s.tr.Next()
	if !ok || !s.checkAt.IsZero() && s.checkAt.Before(at) {
		at = s.checkAt
	}
	return at
}

// publish makes the state of the run the state of the agent session, and
// wakes run when it sleeps too long. w.mu must be held.
func (s *sessionWatch) publish() {
	if !s.current() {
		return
	}
	if at := s.next(); !at.IsZero() && (s.wakeAt.IsZero() || at.Before(s.wakeAt)) {
		s.wakeAt = at
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}
	w := s.w
	st := s.tr.Status()
	st.Seq += w.base
	if st == w.st {
		return
	}
	w.st = st
	close(w.changed)
	w.changed = make(chan struct{})
	w.markWaiting(st.State.Waiting())
}

// markWaiting makes or removes the file guestproto.AgentStateWaiting.
// w.mu must be held.
func (w *stateWatch) markWaiting(on bool) {
	if on == w.waiting {
		return
	}
	w.waiting = on
	p := filepath.Join(w.dir, filepath.Base(guestproto.AgentStateWaiting))
	if !on {
		_ = os.Remove(p)
		return
	}
	if f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|unix.O_NOFOLLOW, 0o644); err == nil {
		_ = f.Close()
	}
}

// run does the changes that the time causes.
func (s *sessionWatch) run() {
	defer recoverLog(s.w.log, "agent state")
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-s.kick:
		case <-timer.C:
		}
		s.w.mu.Lock()
		if !s.current() {
			s.w.mu.Unlock()
			return
		}
		now := time.Now()
		if !s.checkAt.IsZero() && !now.Before(s.checkAt) {
			s.checkAt = time.Time{}
			if now.Before(s.checkEnd) {
				s.checkAt = now.Add(stateCheckInterval)
			}
			shell, busy := shellState(s.w.procRoot, s.pid)
			s.tr.Process(shell, busy, now)
		}
		s.tr.Tick(now)
		s.publish()
		s.wakeAt = s.next()
		wait := time.Hour
		if !s.wakeAt.IsZero() {
			wait = max(s.wakeAt.Sub(now), time.Millisecond)
		}
		s.w.mu.Unlock()
		timer.Reset(wait)
	}
}

// close ends the wait of each OpAgentState call.
func (w *stateWatch) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.closed = true
		close(w.changed)
	}
}

// status returns the state now and a channel that closes at the next
// change.
func (w *stateWatch) status() (st agentstate.Status, changed <-chan struct{}, closed bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.st, w.changed, w.closed
}

// agentState handles guestproto.OpAgentState. The daemon writes nothing
// after the request, so data or EOF from the daemon ends the call.
func (a *agent) agentState(st net.Conn) {
	w := a.state.Load()
	if w == nil {
		_ = guestproto.WriteJSON(st, errResp("the state of the agent is off in this sandbox"))
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		var b [1]byte
		_, _ = st.Read(b[:])
	}()
	var last agentstate.Status
	for {
		now, changed, closed := w.status()
		if closed {
			return
		}
		if now != last && now.Seq != 0 {
			last = now
			_ = st.SetWriteDeadline(time.Now().Add(attachWriteTimeout))
			err := guestproto.WriteAgentState(st, guestproto.AgentState{
				State: now.State, Source: now.Source, Guess: now.Guess, Message: now.Message,
				AgeMS: time.Since(now.Since).Milliseconds(), Seq: now.Seq,
			})
			if err != nil {
				a.log.printf("send the state of the agent: %v", err)
				return
			}
			// A program that changes the state in a loop must not fill
			// the connection to the daemon.
			select {
			case <-time.After(stateInterval):
			case <-gone:
				return
			}
			continue
		}
		select {
		case <-changed:
		case <-gone:
			return
		}
	}
}

// acceptLoop reads the reports of the command.
func (w *stateWatch) acceptLoop(ln *net.UnixListener) {
	defer recoverLog(w.log, "agent state socket")
	slots := make(chan struct{}, stateMaxConns)
	for {
		c, err := ln.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			w.badLine.printf(w.log, "agent state socket: accept: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			// The agent program must not wait for a report.
			_ = c.Close()
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer recoverLog(w.log, "agent state report")
			defer c.Close()
			w.serve(c)
		}()
	}
}

// serve reads one report and answers with one line.
func (w *stateWatch) serve(c *net.UnixConn) {
	_ = c.SetReadDeadline(time.Now().Add(stateLineWait))
	line, err := readLine(c, agentstate.MaxReport)
	var l stateLine
	if err == nil {
		err = json.Unmarshal(line, &l)
	}
	if err == nil {
		err = l.Check()
	}
	answer := stateAnswerOK
	if err != nil {
		// The error does not go to the log: it can hold guest data.
		w.badLine.printf(w.log, "agent state socket: refused a report that is not valid")
		answer = stateAnswerBad
	} else if !w.report(l, peerPID(c)) {
		answer = stateAnswerIgnored
	}
	_ = c.SetWriteDeadline(time.Now().Add(stateReplyWait))
	_, _ = io.WriteString(c, answer+"\n")
}

// report gives a checked report of the guest process pid to the tracker.
// It returns false when the report is not from the agent of the session.
func (w *stateWatch) report(l stateLine, pid int) bool {
	owner, parents := w.reporter(pid)
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.cur
	if s == nil || !s.current() || !l.Session && !slices.Contains(parents, s.pid) {
		return false
	}
	if s.owner.pid != owner.pid && slices.Contains(parents, s.owner.pid) && procStart(w.procRoot, s.owner.pid) == s.owner.start {
		return false // an agent that the agent of the session started
	}
	if owner.pid != 0 {
		s.owner = owner
	}
	if l.At > monotonic() {
		l.At = 0
	}
	now := time.Now()
	s.tr.Report(l.Report, now)
	s.publish()
	return true
}

// reporter returns the agent program that caused the report of the process
// pid, and the parents of the process. The command and the shell of the
// hook are not the agent program: the command line of both has the path of
// the command.
func (w *stateWatch) reporter(pid int) (owner procID, parents []int) {
	for p := pid; p > 1 && len(parents) < maxParents; p = parentPID(w.procRoot, p) {
		parents = append(parents, p)
		if owner.pid != 0 || isShimProcess(w.procRoot, w.command, p) {
			continue
		}
		line, err := readLimited(filepath.Join(w.procRoot, strconv.Itoa(p), "cmdline"), 32<<10)
		if err == nil && !bytes.Contains(line, []byte(guestproto.AgentStateCommand)) {
			owner = procID{pid: p, start: procStart(w.procRoot, p)}
		}
	}
	return owner, parents
}

// peerPID returns the PID of the process that made the connection, or 0.
func peerPID(c *net.UnixConn) int {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0
	}
	var cred *unix.Ucred
	cerr := raw.Control(func(fd uintptr) {
		cred, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if cerr != nil || err != nil || cred == nil {
		return 0
	}
	return int(cred.Pid)
}

// monotonic returns the monotonic time of the guest in nanoseconds. It is
// the same clock for each process of the guest.
func monotonic() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return 0
	}
	return ts.Nano()
}

// statFields returns the fields of /proc/PID/stat after the command name:
// state ppid pgrp session tty_nr tpgid ... It returns nil when the process
// does not exist.
func statFields(procRoot string, pid int) []string {
	data, err := readLimited(filepath.Join(procRoot, strconv.Itoa(pid), "stat"), 4096)
	if err != nil {
		return nil
	}
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return nil
	}
	return strings.Fields(string(data[i+1:]))
}

// procStart returns the start time of a process in ticks, or 0.
func procStart(procRoot string, pid int) uint64 {
	f := statFields(procRoot, pid)
	if len(f) < 20 {
		return 0
	}
	n, _ := strconv.ParseUint(f[19], 10, 64)
	return n
}

// shellState tells if the process pid is a shell that waits for commands,
// and if a command of it is in the foreground of its terminal.
func shellState(procRoot string, pid int) (shell, busy bool) {
	line, err := readLimited(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"), 4096)
	if err != nil || !isPromptShell(strings.Split(strings.TrimRight(string(line), "\x00"), "\x00")) {
		return false, false
	}
	f := statFields(procRoot, pid)
	if len(f) < 6 {
		return false, false
	}
	// f[2] is the process group of the shell, and f[5] is the process
	// group in the foreground.
	return true, f[5] != f[2] && f[5] != "0" && f[5] != "-1"
}

// isPromptShell tells if argv is a shell with no script and no command.
func isPromptShell(argv []string) bool {
	switch strings.TrimPrefix(filepath.Base(argv[0]), "-") {
	case "sh", "bash", "zsh", "fish", "ash", "dash", "ksh", "mksh":
	default:
		return false
	}
	for _, a := range argv[1:] {
		if !strings.HasPrefix(a, "-") || a == "--command" {
			return false
		}
		if !strings.HasPrefix(a, "--") && strings.Contains(a, "c") {
			return false
		}
	}
	return true
}
