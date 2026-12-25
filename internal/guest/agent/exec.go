//go:build linux

package agent

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/termmode"
)

const (
	// maxExecs is the number of sessions that the manager keeps. It removes
	// the oldest sessions that have exited first.
	maxExecs = 128
	// maxPending is the output that can wait for one slow attach client.
	// What occurs with a client that is slower than that depends on the
	// client (see clientMode).
	maxPending = 8 << 20
	// maxHeld is the output that can wait for the client that a
	// foreground exec waits for (clientHolds). When more waits, the
	// command waits too, as with a pipe.
	maxHeld = 1 << 20
	// attachWriteTimeout disconnects a clientDrops that reads nothing.
	attachWriteTimeout = 2 * time.Minute
	// maxStdinPending is the input that can wait for a command that does
	// not read it. When more waits, the attach clients wait too, so that a
	// fast sender slows down to the speed of the command, as with a pipe.
	maxStdinPending = 1 << 20
	// drainTimeout is how long an exec waits for the end of its output
	// after the process exits. A background process can keep the output
	// open.
	drainTimeout = 2 * time.Second
	// attachWait is how long the output of a foreground exec waits for
	// the first client. The daemon attaches at once, so a client that did
	// not come after this time does not come.
	attachWait = 30 * time.Second
)

var execIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// execSpec is a resolved exec request.
type execSpec struct {
	path  string
	argv  []string
	env   []string
	dir   string
	cred  *syscall.Credential
	tty   bool
	stdin bool
	// foreground tells that the output waits for the attach client.
	foreground bool
	rows       int
	cols       int
	user       string
}

// execManager runs the exec sessions. It is safe for concurrent use.
type execManager struct {
	a *agent

	mu    sync.Mutex
	execs map[string]*session
	seq   uint64
	// closing refuses each new exec, and quiet each one but those of
	// guestproto.QuietExecPrefix.
	closing, quiet bool
}

func newExecManager(a *agent) *execManager {
	return &execManager{a: a, execs: make(map[string]*session)}
}

func errResp(format string, args ...any) guestproto.Response {
	return guestproto.Response{OK: false, Error: fmt.Sprintf(format, args...)}
}

func checkExecID(id string) error {
	if id == "" {
		return errors.New("the exec ID is empty")
	}
	if !execIDRE.MatchString(id) {
		return fmt.Errorf("bad exec ID %q: use 1 to 64 letters, digits, '.', '_' or '-'", id)
	}
	return nil
}

func (m *execManager) get(id string) *session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.execs[id]
}

// start starts an exec. The agent session ID returns the running session
// if there is one.
func (m *execManager) start(req guestproto.Request) guestproto.Response {
	if err := checkExecID(req.ExecID); err != nil {
		return errResp("%v", err)
	}
	isAgent := req.ExecID == guestproto.AgentExecID
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing {
		return errResp("the guest is shutting down")
	}
	if m.quiet && !strings.HasPrefix(req.ExecID, guestproto.QuietExecPrefix) {
		return errResp("%v", errQuiet)
	}
	if old := m.execs[req.ExecID]; old != nil {
		if pid, running := old.runState(); running {
			if isAgent && req.New {
				return errResp(guestproto.ErrAgentRunning)
			}
			if isAgent {
				return guestproto.Response{OK: true, PID: pid, Running: true}
			}
			return errResp("exec %s is already running", req.ExecID)
		}
	}
	spec, err := m.a.resolveExec(req, isAgent)
	if err != nil {
		return errResp("%v", err)
	}
	m.seq++
	s := newSession(req.ExecID, spec.tty, m.seq, m.a.log, m.a.reaper)
	s.procRoot = m.a.opts.procRoot
	s.activity = &m.a.activity
	s.foreground = spec.foreground
	s.drainTimeout = m.a.drainTimeout()
	s.attachWait = cmp.Or(m.a.opts.attachWait, attachWait)
	if isAgent {
		s.watch = m.a.beginAgentState(&spec)
	}
	if err := s.spawn(spec); err != nil {
		return errResp("start %s: %v", spec.argv[0], err)
	}
	s.watch.started(s.pid)
	m.execs[req.ExecID] = s
	m.pruneLocked()
	m.a.log.printf("exec %s started: %s as %s, pid %d, tty %v", req.ExecID, filepath.Base(spec.argv[0]), spec.user, s.pid, spec.tty)
	return guestproto.Response{OK: true, PID: s.pid, Running: true}
}

func (m *execManager) pruneLocked() {
	for len(m.execs) > maxExecs {
		var oldest *session
		for id, s := range m.execs {
			if id == guestproto.AgentExecID || !s.isFinished() {
				continue
			}
			if oldest == nil || s.seq < oldest.seq {
				oldest = s
			}
		}
		if oldest == nil {
			return
		}
		delete(m.execs, oldest.id)
	}
}

func (m *execManager) status(id string) guestproto.Response {
	if err := checkExecID(id); err != nil {
		return errResp("%v", err)
	}
	s := m.get(id)
	if s == nil {
		if id == guestproto.AgentExecID {
			// The agent session did not start yet.
			return guestproto.Response{OK: true}
		}
		return errResp("no exec %s", id)
	}
	return s.statusResp()
}

func (m *execManager) signal(id, name string) guestproto.Response {
	s := m.get(id)
	if s == nil {
		return errResp("no exec %s", id)
	}
	sig, err := parseSignal(name)
	if err != nil {
		return errResp("%v", err)
	}
	if err := s.signal(sig); err != nil {
		return errResp("signal exec %s: %v", id, err)
	}
	return guestproto.Response{OK: true}
}

func (m *execManager) resize(id string, rows, cols int) guestproto.Response {
	s := m.get(id)
	if s == nil {
		return errResp("no exec %s", id)
	}
	if err := s.resize(rows, cols); err != nil {
		return errResp("resize exec %s: %v", id, err)
	}
	return guestproto.Response{OK: true}
}

// attach streams the output of an exec to st, and the input of st to the
// exec. It returns when the exec exited and the exit frame is sent, or when
// the client closes the stream.
func (m *execManager) attach(id string, st net.Conn) {
	s := m.get(id)
	if s == nil {
		_ = guestproto.WriteJSON(st, errResp("no exec %s", id))
		return
	}
	// The client is known before it gets the answer. So of two clients, the
	// one that got its answer first is the one that the command waits for.
	resp := s.statusResp()
	sub := s.subscribe()
	if err := guestproto.WriteJSON(st, resp); err != nil {
		s.unsubscribe(sub)
		return
	}
	s.watch.resized() // the program can write its screen for the client
	inDone := make(chan struct{})
	inStop := make(chan struct{})
	go func() {
		defer close(inDone)
		defer recoverLog(m.a.log, "attach input")
		s.readInput(st, sub, inStop)
		// The client is gone: the command does not wait for it any more,
		// and a write that waits for it ends.
		s.unsubscribe(sub)
		_ = st.SetWriteDeadline(time.Now())
	}()
	err := s.writeOutput(st, sub)
	s.unsubscribe(sub)
	dropped, skips := sub.result()
	if skips > 0 {
		m.a.log.printf("exec %s: an attach client was too slow and missed output (%d times)", id, skips)
	}
	if dropped {
		m.a.log.printf("exec %s: an attach client was too slow and was disconnected", id)
	} else if err != nil && !errors.Is(err, errDetached) {
		m.a.log.printf("exec %s: attach: %v", id, err)
	}
	// Close the write side: the client reads the exit frame and EOF. Then
	// stop the input reader, also when it waits for room in the input
	// queue.
	_ = st.Close()
	close(inStop)
	_ = st.SetReadDeadline(time.Now())
	<-inDone
}

// terminate sends SIGTERM to the process group of each running exec and
// stops new execs. A session with a terminal also gets SIGHUP, as when its
// terminal closes: an interactive shell ignores SIGTERM and ends on SIGHUP.
// SIGCONT comes last, so that a stopped process can act on the others.
// terminate returns a channel for each exec that is closed when it exits,
// and the process groups that got the signals.
func (m *execManager) terminate() ([]<-chan struct{}, map[int]bool) {
	return m.end(func() { m.closing = true })
}

// quiesce is terminate, but the execs of guestproto.QuietExecPrefix can start
// after it.
func (m *execManager) quiesce() ([]<-chan struct{}, map[int]bool) {
	return m.end(func() { m.quiet = true })
}

// end calls mark, and then sends SIGTERM to each exec that runs.
func (m *execManager) end(mark func()) ([]<-chan struct{}, map[int]bool) {
	if w := m.a.state.Load(); w != nil {
		// The agent does not fail: the sandbox stops.
		w.close()
	}
	m.mu.Lock()
	mark()
	list := make([]*session, 0, len(m.execs))
	for _, s := range m.execs {
		list = append(list, s)
	}
	m.mu.Unlock()
	var out []<-chan struct{}
	groups := make(map[int]bool)
	for _, s := range list {
		if pid, running := s.runState(); running {
			if s.signal(syscall.SIGTERM) == nil {
				// Each exec leads a new session, so its group ID is its PID.
				groups[pid] = true
			}
			if s.tty {
				_ = s.signal(syscall.SIGHUP)
			}
			_ = s.signal(syscall.SIGCONT)
			out = append(out, s.exited)
		}
	}
	return out, groups
}

// kill sends SIGKILL to each exec that still runs.
func (m *execManager) kill() {
	m.mu.Lock()
	list := make([]*session, 0, len(m.execs))
	for _, s := range m.execs {
		list = append(list, s)
	}
	m.mu.Unlock()
	for _, s := range list {
		if _, running := s.runState(); running {
			_ = s.signal(syscall.SIGKILL)
		}
	}
}

// resolveExec checks an exec request and resolves the user, the
// environment, the working folder and the executable.
func (a *agent) resolveExec(req guestproto.Request, agentSession bool) (execSpec, error) {
	argv := req.Argv
	tty, stdin := req.TTY, req.Stdin
	terminal := req.Terminal
	if agentSession {
		if terminal == nil {
			terminal = a.cfg.Terminal
		}
		if err := a.kitSessionReady(); err != nil {
			return execSpec{}, err
		}
		if len(argv) == 0 {
			argv = a.agentCommand()
		}
		// The agent session is always a TTY session with input.
		tty, stdin = true, true
	}
	if len(argv) == 0 || argv[0] == "" {
		if agentSession {
			return execSpec{}, errors.New("the sandbox has no agent command")
		}
		return execSpec{}, errors.New("the command is empty")
	}
	// A session verb of the kits (kitsessions.go).
	var verbEnv map[string]string
	if argv[0] == guestproto.KitSessionCommand && (!agentSession || len(req.Argv) > 0) {
		if a.cfg.Kit != nil && !a.kit.started.Load() {
			return execSpec{}, errors.New("the kits of the sandbox did not start yet; a session verb runs after them")
		}
		run, err := kitSessionExec(a.cfg.Kit, argv[1:], tty, stdin)
		if err != nil {
			return execSpec{}, err
		}
		argv, verbEnv = run.argv, run.env
	}
	for _, arg := range argv {
		if strings.ContainsRune(arg, 0) {
			return execSpec{}, errors.New("a command argument has a NUL byte")
		}
	}
	if err := errors.Join(checkEnv(req.Env), checkEnv(terminal)); err != nil {
		return execSpec{}, err
	}
	userSpec := req.User
	if userSpec == "" {
		userSpec = a.cfg.AgentUser
	}
	u, err := a.sys.lookupUser(userSpec)
	if err != nil {
		return execSpec{}, err
	}
	env := buildEnv(envSpec{
		Image:    a.imageEnv,
		User:     u,
		Terminal: terminal,
		Config:   a.sessionEnv(),
		CA:       a.caEnv,
		Request:  req.Env,
		TTY:      tty,
	})
	env = overlayEnv(kitExecEnv(a.cfg.Kit, env), verbEnv)
	// The working folder comes first: a relative command, such as
	// ./gradlew, starts there, not in the folder of sandpit-init.
	dir, err := a.workdir(req.Cwd, u)
	if err != nil {
		return execSpec{}, err
	}
	path, err := lookPath(argv[0], envValue(env, "PATH"), dir)
	if err != nil {
		return execSpec{}, err
	}
	rows, cols := req.Rows, req.Cols
	if rows <= 0 || rows > 0xffff {
		rows = 24
	}
	if cols <= 0 || cols > 0xffff {
		cols = 80
	}
	return execSpec{
		path:  path,
		argv:  append([]string(nil), argv...),
		env:   env,
		dir:   dir,
		cred:  credential(u),
		tty:   tty,
		stdin: stdin,
		// A person reads a terminal, and the agent session runs on with
		// no client: both do not wait for a client.
		foreground: req.Foreground && !tty && !agentSession,

		rows: rows,
		cols: cols,
		user: u.Name,
	}, nil
}

// workdir returns the working folder: the request folder, else the start
// folder, else the agent workdir, else the home of the user, else "/".
func (a *agent) workdir(cwd string, u userInfo) (string, error) {
	if cwd != "" {
		if !filepath.IsAbs(cwd) {
			return "", fmt.Errorf("the working folder %q is not an absolute path", cwd)
		}
		if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("the working folder %s does not exist", cwd)
		}
		return cwd, nil
	}
	for _, d := range []string{a.cfg.StartDir, a.cfg.Workdir, u.Home} {
		if d == "" || !filepath.IsAbs(d) {
			continue
		}
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			return d, nil
		}
	}
	return "/", nil
}

// credential returns the process credential for u. With no root (tests),
// a process can only run as the current user.
func credential(u userInfo) *syscall.Credential {
	if os.Geteuid() != 0 && u.UID == os.Getuid() && u.GID == os.Getgid() {
		return nil
	}
	return &syscall.Credential{Uid: uint32(u.UID), Gid: uint32(u.GID), Groups: u.Groups}
}

// parseSignal accepts "SIGTERM", "TERM", "term" or a number.
func parseSignal(name string) (syscall.Signal, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, errors.New("the signal is empty")
	}
	if n, err := strconv.Atoi(name); err == nil {
		if n <= 0 || n > 64 {
			return 0, fmt.Errorf("bad signal number %d", n)
		}
		return syscall.Signal(n), nil
	}
	up := strings.ToUpper(name)
	if !strings.HasPrefix(up, "SIG") {
		up = "SIG" + up
	}
	if sig := unix.SignalNum(up); sig != 0 {
		return sig, nil
	}
	return 0, fmt.Errorf("unknown signal %q", name)
}

// session is one exec: a process, its output ring and its attach clients.
type session struct {
	id     string
	tty    bool
	seq    uint64
	log    *logger
	reaper *reaper
	// watch finds the state of the agent session (agentstate.go). It is
	// nil for another session.
	watch *sessionWatch
	// procRoot is the proc file system.
	procRoot string
	// activity counts the output, or is nil.
	activity *atomic.Uint64
	// foreground tells that the output waits for one client (owner), as
	// with a pipe. It does not change after the start.
	foreground bool
	// drainTimeout and attachWait are the constants with these names, or
	// the values of a test. They do not change after the start.
	drainTimeout time.Duration
	attachWait   time.Duration

	mu sync.Mutex
	// room wakes the output readers that wait for the client (waitRoom).
	// It uses mu.
	room sync.Cond
	// owner is the client that the output of a foreground session waits
	// for: the first client, and after its end the next one. It is nil
	// when there is no such client.
	owner *subscriber
	// awaiting is true until the first client of a foreground session
	// attaches, for at most attachWait. The output that the ring cannot
	// hold then waits, so that the client gets the output from its start.
	awaiting  bool
	awaitStop func() bool // stops the timer of awaiting

	pid      int
	running  bool
	code     int
	hasCode  bool
	finished bool
	ring     *outputRing
	subs     map[*subscriber]struct{}
	exited   chan struct{} // closed when the process exits
	done     chan struct{} // closed when the exit is sent to the clients

	pipes []*outPipe // the output

	// TTY: the terminal modes at the start of the ring (redraw.go).
	modes *termmode.Tracker
	// TTY: the terminal size that the last client gave, and whether a
	// redraw changes it for a short time.
	rows, cols int
	redrawing  bool

	ptmx        *os.File    // TTY: the PTY master
	stdin       *os.File    // no TTY: the write end of the stdin pipe, or nil
	input       *stdinQueue // the input for the PTY or the pipe, or nil
	stdinClosed atomic.Bool
}

func newSession(id string, tty bool, seq uint64, lg *logger, r *reaper) *session {
	s := &session{
		id:     id,
		tty:    tty,
		seq:    seq,
		log:    lg,
		reaper: r,
		ring:   newOutputRing(ringSize),
		subs:   make(map[*subscriber]struct{}),
		exited: make(chan struct{}),
		done:   make(chan struct{}),
	}
	s.room.L = &s.mu
	if tty {
		s.followModes()
	}
	return s
}

func (s *session) runState() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pid, s.running
}

func (s *session) isFinished() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finished
}

func (s *session) statusResp() guestproto.Response {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := guestproto.Response{OK: true, Running: s.running, PID: s.pid}
	if s.hasCode {
		c := s.code
		r.ExitCode = &c
	}
	return r
}

type pumpFile struct {
	f   *os.File
	typ byte
}

// spawn starts the process of the session.
func (s *session) spawn(spec execSpec) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var child []*os.File // the child ends, closed after the start
	var pumps []pumpFile
	defer func() {
		for _, f := range child {
			_ = f.Close()
		}
		if err != nil {
			for _, p := range pumps {
				_ = p.f.Close()
			}
			if s.stdin != nil {
				_ = s.stdin.Close()
			}
		}
	}()
	var files []uintptr
	sys := &syscall.SysProcAttr{Setsid: true, Credential: spec.cred}
	if spec.tty {
		master, slave, err := openPTY()
		if err != nil {
			return fmt.Errorf("open a PTY: %w", err)
		}
		child = append(child, slave)
		pumps = append(pumps, pumpFile{master, guestproto.FrameStdout})
		_ = setWinsize(master, spec.rows, spec.cols)
		s.ptmx, s.rows, s.cols = master, spec.rows, spec.cols
		fd := slave.Fd()
		files = []uintptr{fd, fd, fd}
		sys.Setctty = true
		sys.Ctty = 0
	} else {
		if spec.stdin {
			r, w, err := os.Pipe()
			if err != nil {
				return err
			}
			child = append(child, r)
			s.stdin = w
			files = append(files, r.Fd())
		} else {
			null, err := os.Open(os.DevNull)
			if err != nil {
				return err
			}
			child = append(child, null)
			files = append(files, null.Fd())
		}
		for _, typ := range []byte{guestproto.FrameStdout, guestproto.FrameStderr} {
			r, w, err := os.Pipe()
			if err != nil {
				return err
			}
			child = append(child, w)
			pumps = append(pumps, pumpFile{r, typ})
			files = append(files, w.Fd())
		}
	}
	attr := &syscall.ProcAttr{Dir: spec.dir, Env: spec.env, Files: files, Sys: sys}
	pid, err := s.reaper.forkExecWorkload(spec.path, spec.argv, attr, s.onExit)
	if err != nil {
		return err
	}
	s.pid, s.running = pid, true
	if s.foreground {
		s.awaiting = true
		s.awaitStop = time.AfterFunc(s.attachWait, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.stopAwaitLocked()
		}).Stop
	}
	for _, p := range pumps {
		o := newOutPipe(p.f)
		if s.tty {
			o.r = newJoinReader(p.f)
		}
		s.pipes = append(s.pipes, o)
		go s.pump(o, p.typ)
	}
	in := s.stdin
	if spec.tty {
		in = s.ptmx
	}
	if in != nil {
		s.input = newStdinQueue()
		go s.writeInput(in)
	}
	return nil
}

// openPTY opens a PTY. The master is non-blocking, so that a read can end
// when the file closes.
func openPTY() (*os.File, *os.File, error) {
	m, slave, err := pty.Open()
	if err != nil {
		return nil, nil, err
	}
	fd, err := unix.FcntlInt(m.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	_ = m.Close()
	if err != nil {
		_ = slave.Close()
		return nil, nil, err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		_ = slave.Close()
		return nil, nil, err
	}
	return os.NewFile(uintptr(fd), "/dev/ptmx"), slave, nil
}

func setWinsize(f *os.File, rows, cols int) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	err = rc.Control(func(fd uintptr) {
		ierr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)})
	})
	if err != nil {
		return err
	}
	return ierr
}

func (s *session) pump(p *outPipe, typ byte) {
	defer recoverLog(s.log, "exec output")
	defer p.f.Close()
	_ = p.copyTo(func(b []byte) error {
		if s.activity != nil {
			s.activity.Add(1)
		}
		s.emit(typ, b)
		return nil
	})
}

// emit gives output to the ring and to the clients. In a foreground
// session, it first waits until the client has room for it.
func (s *session) emit(typ byte, p []byte) {
	c := outChunk{typ: typ, data: append([]byte(nil), p...)}
	s.watch.output(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.foreground {
		s.waitRoom(len(p))
	}
	s.ring.write(typ, p)
	for sub := range s.subs {
		sub.push(c, s.ring)
	}
}

// waitRoom waits until the session can take n more bytes of output. s.mu
// must be held; waitRoom releases it while it waits.
func (s *session) waitRoom(n int) {
	for {
		switch {
		case s.finished:
			return
		case s.owner != nil:
			if s.owner.hasRoom() {
				return
			}
		case s.awaiting:
			if s.ring.len()+n <= ringSize {
				return
			}
		default:
			return // no client: the ring keeps the last output
		}
		s.room.Wait()
	}
}

// stopAwaitLocked ends the wait for the first client. s.mu must be held.
func (s *session) stopAwaitLocked() {
	if s.awaitStop != nil {
		s.awaitStop()
	}
	s.awaiting = false
	s.room.Broadcast()
}

func (s *session) onExit(ws syscall.WaitStatus) {
	code := exitCode(ws)
	s.mu.Lock()
	s.running, s.hasCode, s.code = false, true, code
	pid := s.pid
	close(s.exited)
	s.mu.Unlock()
	s.log.printf("exec %s (pid %d) exited with code %d", s.id, pid, code)
	s.watch.exited(code)

	drainOutput(s.pipes, s.drainTimeout)
	s.closeStdinPipe()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished = true
	for sub := range s.subs {
		sub.pushExit(code)
	}
	clear(s.subs)
	s.owner = nil
	// A background process can still write output: it waits for nobody.
	s.stopAwaitLocked()
	close(s.done)
}

func (s *session) subscribe() *subscriber {
	s.mu.Lock()
	defer s.mu.Unlock()
	mode := clientDrops
	switch {
	case s.tty:
		mode = clientSkips
	case s.foreground && s.owner == nil:
		mode = clientHolds
	}
	sub := newSubscriber(mode)
	sub.modes = s.restoreModes
	sub.refill(s.ring)
	if s.finished {
		sub.pushExit(s.code)
		return sub
	}
	s.subs[sub] = struct{}{}
	if mode == clientHolds {
		s.owner = sub
		s.stopAwaitLocked()
	}
	return sub
}

func (s *session) unsubscribe(sub *subscriber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subs, sub)
	if s.owner == sub {
		s.owner = nil
		s.room.Broadcast()
	}
}

// writeStdin queues input for the command. It waits while the input queue
// is full, until stop is closed.
func (s *session) writeStdin(p []byte, stop <-chan struct{}) {
	if len(p) == 0 || s.input == nil {
		return
	}
	s.input.push(p, stop)
}

// closeStdin ends the input after the queued input.
func (s *session) closeStdin(stop <-chan struct{}) {
	if s.tty {
		// A PTY has no write side to close: send EOT, as a terminal does
		// for Ctrl-D.
		s.writeStdin([]byte{0x04}, stop)
		return
	}
	if s.input != nil {
		s.input.end()
	}
}

func (s *session) closeStdinPipe() {
	if s.stdin != nil && !s.stdinClosed.Swap(true) {
		_ = s.stdin.Close()
	}
}

// writeInput writes the queued input to f, the PTY master or the stdin
// pipe. A write waits while the command does not read, but the attach
// clients go on: their signal, resize and close-stdin frames act at once.
// writeInput ends at the end of the input, when a write fails, or when the
// process exits.
func (s *session) writeInput(f *os.File) {
	defer recoverLog(s.log, "exec input")
	defer s.input.stop()
	for {
		p, ok := s.input.next(s.exited)
		if !ok {
			return
		}
		if p == nil {
			s.closeStdinPipe() // the end of the input
			return
		}
		_, err := f.Write(p)
		s.input.release(len(p))
		if err != nil {
			return
		}
	}
}

// stdinQueue is the input of a session that waits for the command.
type stdinQueue struct {
	mu     sync.Mutex
	chunks [][]byte
	size   int
	eof    bool          // end the input after the queued chunks
	closed bool          // the writer stopped: new input is dropped
	wake   chan struct{} // wakes the writer
	space  chan struct{} // closed when the queue gets smaller
}

func newStdinQueue() *stdinQueue {
	return &stdinQueue{wake: make(chan struct{}, 1), space: make(chan struct{})}
}

// push adds p to the queue. While the queue is full, it waits for room or
// for stop. It drops p after the end of the input.
func (q *stdinQueue) push(p []byte, stop <-chan struct{}) {
	for {
		q.mu.Lock()
		if q.closed || q.eof {
			q.mu.Unlock()
			return
		}
		if q.size < maxStdinPending {
			q.chunks = append(q.chunks, p)
			q.size += len(p)
			q.mu.Unlock()
			q.notify()
			return
		}
		space := q.space
		q.mu.Unlock()
		select {
		case <-space:
		case <-stop:
			return
		}
	}
}

// end ends the input after the queued chunks.
func (q *stdinQueue) end() {
	q.mu.Lock()
	q.eof = true
	q.mu.Unlock()
	q.notify()
}

func (q *stdinQueue) notify() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// next waits for the next chunk. It returns nil at the end of the input,
// and ok false when exited is closed.
func (q *stdinQueue) next(exited <-chan struct{}) (p []byte, ok bool) {
	for {
		q.mu.Lock()
		if len(q.chunks) > 0 {
			p = q.chunks[0]
			q.chunks[0] = nil
			q.chunks = q.chunks[1:]
			q.mu.Unlock()
			return p, true
		}
		eof := q.eof
		q.mu.Unlock()
		if eof {
			return nil, true
		}
		select {
		case <-q.wake:
		case <-exited:
			return nil, false
		}
	}
}

// release frees the room of a chunk that the writer took.
func (q *stdinQueue) release(n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.size -= n
	close(q.space)
	q.space = make(chan struct{})
}

// stop drops the queued input and the new input, and wakes the senders.
func (q *stdinQueue) stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.chunks, q.size = nil, 0
	close(q.space)
	q.space = make(chan struct{})
}

func (s *session) resize(rows, cols int) error {
	if rows <= 0 || cols <= 0 || rows > 0xffff || cols > 0xffff {
		return fmt.Errorf("bad terminal size %dx%d", cols, rows)
	}
	if !s.tty {
		return nil
	}
	s.watch.resized()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows, s.cols = rows, cols
	if s.redrawing {
		return nil // the redraw sets the size at its end
	}
	return setWinsize(s.ptmx, rows, cols)
}

// signal sends a signal to the process group of the command. SIGHUP and
// SIGKILL of a command with a terminal mean that the terminal goes away, so
// they go to each process of its session, as when the window of a terminal
// closes. A program that nohup or setsid started keeps running after a
// SIGHUP.
func (s *session) signal(sig syscall.Signal) error {
	pid, running := s.runState()
	if !running {
		return fmt.Errorf("exec %s does not run", s.id)
	}
	if s.tty && (sig == syscall.SIGHUP || sig == syscall.SIGKILL) {
		return s.reaper.signalSession(s.procRoot, pid, sig)
	}
	return s.reaper.signalGroup(pid, sig)
}

// readInput reads the attach frames of a client until the client closes
// the stream or stop is closed. Then it disconnects the client.
func (s *session) readInput(st net.Conn, sub *subscriber, stop <-chan struct{}) {
	defer sub.close()
	first := true // the first size of this client did not come yet
	for {
		typ, data, err := guestproto.ReadTyped(st)
		if err != nil {
			return
		}
		switch typ {
		case guestproto.FrameStdin:
			s.watch.typed(data)
			s.writeStdin(data, stop)
		case guestproto.FrameCloseStdin:
			s.closeStdin(stop)
		case guestproto.FrameResize:
			var r guestproto.Resize
			if json.Unmarshal(data, &r) == nil {
				if first {
					first = false
					s.redraw(r.Rows, r.Cols)
				}
				_ = s.resize(r.Rows, r.Cols)
			}
		case guestproto.FrameSignal:
			var sg guestproto.Signal
			if json.Unmarshal(data, &sg) == nil {
				if sig, err := parseSignal(sg.Signal); err == nil {
					_ = s.signal(sig)
				}
			}
		}
	}
}

var errDetached = errors.New("the client detached")

// writeOutput writes the output frames of sub to st, then the exit frame.
func (s *session) writeOutput(st net.Conn, sub *subscriber) error {
	write := func(typ byte, data []byte) error {
		if sub.mode == clientDrops {
			_ = st.SetWriteDeadline(time.Now().Add(attachWriteTimeout))
		}
		return guestproto.WriteTyped(st, typ, data)
	}
	for {
		c, exit, ok := sub.next()
		if !ok {
			return errDetached
		}
		if exit != nil {
			b, _ := json.Marshal(guestproto.Exit{ExitCode: *exit})
			return write(guestproto.FrameExit, b)
		}
		if sub.mode == clientHolds && sub.waiting() <= maxHeld/2 {
			// Not after each frame: the command then writes more at a time.
			s.mu.Lock()
			s.room.Broadcast()
			s.mu.Unlock()
		}
		if err := write(c.typ, c.data); err != nil {
			return err
		}
	}
}

// clientMode tells what occurs with an attach client that reads the output
// slower than the command writes it.
type clientMode int

const (
	// clientDrops: the guest agent disconnects the client, because it
	// cannot give it all the output. It is the mode of the clients of a
	// detached exec, and of an extra client of a foreground exec.
	clientDrops clientMode = iota
	// clientSkips: the client misses the oldest output that waits for it,
	// and goes on with the last output in the ring, as a new client does.
	// It is the mode of the clients of a TTY session.
	clientSkips
	// clientHolds: the command waits for the client. It is the mode of
	// the first client of a foreground exec.
	clientHolds
)

// subscriber is the output queue of one attach client.
type subscriber struct {
	mode clientMode
	// modes is restoreModes of the session, or nil.
	modes func() []outChunk

	mu      sync.Mutex
	cond    sync.Cond
	queue   []outChunk
	pending int    // the bytes in queue
	joined  []byte // the buffer of next
	exit    *int
	closed  bool
	dropped bool
	skips   int
}

func newSubscriber(mode clientMode) *subscriber {
	u := &subscriber{mode: mode}
	u.cond.L = &u.mu
	return u
}

// refill makes the output of the ring the queue. In a TTY session, the
// terminal modes at the start of the ring come first. The caller holds the
// mutex of the session.
func (u *subscriber) refill(ring *outputRing) {
	u.queue, u.pending = nil, ring.len()
	if u.modes != nil {
		u.queue = u.modes()
	}
	for _, c := range u.queue {
		u.pending += len(c.data)
	}
	u.queue = append(u.queue, ring.snapshot()...)
}

// push adds output to the queue. ring is the output ring of the session,
// which has c already.
func (u *subscriber) push(c outChunk, ring *outputRing) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return
	}
	u.queue = append(u.queue, c)
	u.pending += len(c.data)
	if u.pending > maxPending {
		switch u.mode {
		case clientSkips:
			u.refill(ring)
			u.skips++
		case clientDrops:
			u.closed, u.dropped = true, true
			u.queue, u.pending = nil, 0
		}
	}
	u.cond.Signal()
}

// hasRoom tells if the client of a foreground session can take more
// output. A client that is gone takes all.
func (u *subscriber) hasRoom() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.closed || u.pending < maxHeld
}

func (u *subscriber) pushExit(code int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.exit == nil {
		u.exit = &code
	}
	u.cond.Signal()
}

func (u *subscriber) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.closed = true
	u.cond.Broadcast()
}

// result tells if the guest agent disconnected the client, and how many
// times the client missed output.
func (u *subscriber) result() (dropped bool, skips int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.dropped, u.skips
}

// waiting returns the bytes of output in the queue.
func (u *subscriber) waiting() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.pending
}

// next waits for the next chunk of output, or for the exit after all the
// output. It joins small chunks that wait, so that a command that writes
// a few bytes at a time does not need one frame for each write. The data
// is valid until the next call. It returns ok false when the client is
// gone.
func (u *subscriber) next() (c outChunk, exit *int, ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for len(u.queue) == 0 && u.exit == nil && !u.closed {
		u.cond.Wait()
	}
	if u.closed {
		return outChunk{}, nil, false
	}
	if len(u.queue) == 0 {
		return outChunk{}, u.exit, true
	}
	c = u.queue[0]
	n, size := 1, len(c.data)
	for n < len(u.queue) && u.queue[n].typ == c.typ && size+len(u.queue[n].data) <= maxChunk {
		size += len(u.queue[n].data)
		n++
	}
	if n > 1 {
		u.joined = u.joined[:0]
		for _, q := range u.queue[:n] {
			u.joined = append(u.joined, q.data...)
		}
		c.data = u.joined
	}
	clear(u.queue[:n])
	u.queue = u.queue[n:]
	u.pending -= size
	return c, nil, true
}
