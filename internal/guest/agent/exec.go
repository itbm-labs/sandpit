package agent

import (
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

	"github.com/itbm/sandpit/internal/guestproto"
)

const (
	// maxExecs is the number of sessions that the manager keeps. It removes
	// the oldest sessions that have exited first.
	maxExecs = 128
	// maxPending is the output that can wait for one slow attach client.
	// A client that is slower than that is disconnected.
	maxPending = 8 << 20
	// drainTimeout is how long an exec waits for its output after the
	// process exits. A background process can keep the output open.
	drainTimeout = 2 * time.Second
	// attachWriteTimeout disconnects an attach client that reads nothing.
	attachWriteTimeout = 2 * time.Minute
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
	rows  int
	cols  int
	user  string
}

// execManager runs the exec sessions. It is safe for concurrent use.
type execManager struct {
	a *agent

	mu      sync.Mutex
	execs   map[string]*session
	seq     uint64
	closing bool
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
	if old := m.execs[req.ExecID]; old != nil {
		if pid, running := old.runState(); running {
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
	if err := s.spawn(spec); err != nil {
		return errResp("start %s: %v", spec.argv[0], err)
	}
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
	resp := s.statusResp()
	if err := guestproto.WriteJSON(st, resp); err != nil {
		return
	}
	sub := s.subscribe()
	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		defer recoverLog(m.a.log, "attach input")
		s.readInput(st, sub)
	}()
	err := writeOutput(st, sub)
	s.unsubscribe(sub)
	if sub.wasDropped() {
		m.a.log.printf("exec %s: an attach client was too slow and was disconnected", id)
	} else if err != nil && !errors.Is(err, errDetached) {
		m.a.log.printf("exec %s: attach: %v", id, err)
	}
	// Close the write side: the client reads the exit frame and EOF. Then
	// stop the input reader.
	_ = st.Close()
	_ = st.SetReadDeadline(time.Now())
	<-inDone
}

// terminate sends SIGTERM to each running exec and stops new execs. It
// returns a channel for each exec that is closed when it exits.
func (m *execManager) terminate() []<-chan struct{} {
	m.mu.Lock()
	m.closing = true
	list := make([]*session, 0, len(m.execs))
	for _, s := range m.execs {
		list = append(list, s)
	}
	m.mu.Unlock()
	var out []<-chan struct{}
	for _, s := range list {
		if _, running := s.runState(); running {
			_ = s.signal(syscall.SIGTERM)
			out = append(out, s.exited)
		}
	}
	return out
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
	if agentSession {
		if len(argv) == 0 {
			argv = a.cfg.AgentCommand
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
	for _, arg := range argv {
		if strings.ContainsRune(arg, 0) {
			return execSpec{}, errors.New("a command argument has a NUL byte")
		}
	}
	if err := checkEnv(req.Env); err != nil {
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
		Image:   a.imageEnv,
		User:    u,
		Config:  a.cfg.Env,
		CA:      a.caEnv,
		Request: req.Env,
		TTY:     tty,
	})
	path, err := lookPath(argv[0], envValue(env, "PATH"))
	if err != nil {
		return execSpec{}, err
	}
	dir, err := a.workdir(req.Cwd, u)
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
		rows:  rows,
		cols:  cols,
		user:  u.Name,
	}, nil
}

// workdir returns the working folder: the request folder, else the agent
// workdir, else the home of the user, else "/".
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
	for _, d := range []string{a.cfg.Workdir, u.Home} {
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

	mu       sync.Mutex
	pid      int
	running  bool
	code     int
	hasCode  bool
	finished bool
	ring     *outputRing
	subs     map[*subscriber]struct{}
	exited   chan struct{} // closed when the process exits
	done     chan struct{} // closed when the exit is sent to the clients

	readers sync.WaitGroup

	ptmx        *os.File // TTY: the PTY master
	stdin       *os.File // no TTY: the write end of the stdin pipe, or nil
	inMu        sync.Mutex
	stdinClosed atomic.Bool
}

func newSession(id string, tty bool, seq uint64, lg *logger, r *reaper) *session {
	return &session{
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
		s.ptmx = master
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
	s.readers.Add(len(pumps))
	attr := &syscall.ProcAttr{Dir: spec.dir, Env: spec.env, Files: files, Sys: sys}
	pid, err := s.reaper.forkExec(spec.path, spec.argv, attr, s.onExit)
	if err != nil {
		s.readers.Add(-len(pumps))
		return err
	}
	s.pid, s.running = pid, true
	for _, p := range pumps {
		go s.pump(p.f, p.typ)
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

func (s *session) pump(f *os.File, typ byte) {
	defer s.readers.Done()
	defer recoverLog(s.log, "exec output")
	defer f.Close()
	buf := make([]byte, maxChunk)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			s.emit(typ, buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (s *session) emit(typ byte, p []byte) {
	c := outChunk{typ: typ, data: append([]byte(nil), p...)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ring.write(typ, p)
	for sub := range s.subs {
		sub.push(c)
	}
}

func (s *session) onExit(ws syscall.WaitStatus) {
	code := exitCode(ws)
	s.mu.Lock()
	s.running, s.hasCode, s.code = false, true, code
	pid := s.pid
	close(s.exited)
	s.mu.Unlock()
	s.log.printf("exec %s (pid %d) exited with code %d", s.id, pid, code)

	drained := make(chan struct{})
	go func() {
		s.readers.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(drainTimeout):
	}
	if s.stdin != nil {
		s.stdinClosed.Store(true)
		_ = s.stdin.Close()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished = true
	for sub := range s.subs {
		sub.pushExit(code)
	}
	clear(s.subs)
	close(s.done)
}

func (s *session) subscribe() *subscriber {
	sub := newSubscriber()
	s.mu.Lock()
	defer s.mu.Unlock()
	sub.queue = s.ring.snapshot()
	if s.finished {
		sub.pushExit(s.code)
	} else {
		s.subs[sub] = struct{}{}
	}
	return sub
}

func (s *session) unsubscribe(sub *subscriber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subs, sub)
}

func (s *session) writeStdin(p []byte) {
	if len(p) == 0 {
		return
	}
	var f *os.File
	if s.tty {
		f = s.ptmx
	} else {
		if s.stdin == nil || s.stdinClosed.Load() {
			return
		}
		f = s.stdin
	}
	s.inMu.Lock()
	defer s.inMu.Unlock()
	_, _ = f.Write(p)
}

func (s *session) closeStdin() {
	if s.tty {
		// A PTY has no write side to close: send EOT, as a terminal does
		// for Ctrl-D.
		s.writeStdin([]byte{0x04})
		return
	}
	if s.stdin != nil && !s.stdinClosed.Swap(true) {
		_ = s.stdin.Close()
	}
}

func (s *session) resize(rows, cols int) error {
	if rows <= 0 || cols <= 0 || rows > 0xffff || cols > 0xffff {
		return fmt.Errorf("bad terminal size %dx%d", cols, rows)
	}
	if !s.tty {
		return nil
	}
	return setWinsize(s.ptmx, rows, cols)
}

func (s *session) signal(sig syscall.Signal) error {
	pid, running := s.runState()
	if !running {
		return fmt.Errorf("exec %s does not run", s.id)
	}
	return s.reaper.signalGroup(pid, sig)
}

// readInput reads the attach frames of a client until the client closes
// the stream. Then it disconnects the client.
func (s *session) readInput(st net.Conn, sub *subscriber) {
	defer sub.close()
	for {
		typ, data, err := guestproto.ReadTyped(st)
		if err != nil {
			return
		}
		switch typ {
		case guestproto.FrameStdin:
			s.writeStdin(data)
		case guestproto.FrameCloseStdin:
			s.closeStdin()
		case guestproto.FrameResize:
			var r guestproto.Resize
			if json.Unmarshal(data, &r) == nil {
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
func writeOutput(st net.Conn, sub *subscriber) error {
	for {
		q, exit, ok := sub.next()
		if !ok {
			return errDetached
		}
		for _, c := range q {
			_ = st.SetWriteDeadline(time.Now().Add(attachWriteTimeout))
			if err := guestproto.WriteTyped(st, c.typ, c.data); err != nil {
				return err
			}
		}
		if exit != nil {
			b, _ := json.Marshal(guestproto.Exit{ExitCode: *exit})
			_ = st.SetWriteDeadline(time.Now().Add(attachWriteTimeout))
			return guestproto.WriteTyped(st, guestproto.FrameExit, b)
		}
	}
}

// subscriber is the output queue of one attach client.
type subscriber struct {
	mu      sync.Mutex
	cond    sync.Cond
	queue   []outChunk
	pending int
	exit    *int
	closed  bool
	dropped bool
}

func newSubscriber() *subscriber {
	u := &subscriber{}
	u.cond.L = &u.mu
	return u
}

func (u *subscriber) push(c outChunk) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return
	}
	u.queue = append(u.queue, c)
	u.pending += len(c.data)
	if u.pending > maxPending {
		u.closed, u.dropped = true, true
		u.queue = nil
	}
	u.cond.Signal()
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

func (u *subscriber) wasDropped() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.dropped
}

// next waits for output or the exit. It returns ok false when the client
// is gone.
func (u *subscriber) next() ([]outChunk, *int, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for len(u.queue) == 0 && u.exit == nil && !u.closed {
		u.cond.Wait()
	}
	if u.closed {
		return nil, nil, false
	}
	q := u.queue
	u.queue, u.pending = nil, 0
	return q, u.exit, true
}
