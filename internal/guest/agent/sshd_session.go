//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The session channels of the SSH server.
//
// A session runs one process: the login shell of the user ("shell"), the
// command of an "exec" request with "shell -c", or the SFTP child of the
// "sftp" subsystem (sftp.go). The process starts as the exec sessions of
// the daemon start (agent.resolveExec): with the same user, environment,
// CA variables, credential placeholders and working folder. The shell is
// the shell of the kits (guestproto.KitConfig.Shell), else the login
// shell of the user, else /bin/sh.
//
// Before the start, the client can send "env" requests (only LANG, LC_*,
// TERM, COLORTERM and TZ, at most maxSSHEnvVars variables) and one
// "pty-req" request. The environment also gets SSH_CONNECTION, SSH_CLIENT
// and, with a PTY, SSH_TTY. After the start, the client can send
// "window-change" and "signal" requests. The session refuses "x11-req",
// "auth-agent-req@openssh.com", other subsystems and all other requests.
//
// When the process exits, the session sends its output, then
// "exit-status" (or "exit-signal" for a signal of RFC 4254), and closes
// the channel. When the client closes the channel first, the session
// closes the PTY and sends SIGHUP to the process group, as a terminal
// hang-up does. Without a PTY, it closes the pipes of the process, as
// OpenSSH does.

const (
	// maxSSHEnvVars is the largest number of variables of the env
	// requests of one session.
	maxSSHEnvVars = 64
	// sshConnectionEnv and sshClientEnv are the values of SSH_CONNECTION
	// and SSH_CLIENT. The connection comes through the daemon, so it has
	// no real addresses.
	sshConnectionEnv = "127.0.0.1 0 127.0.0.1 22"
	sshClientEnv     = "127.0.0.1 0 22"
	// sshErrText limits the length of an error text on the stderr of the
	// client.
	sshErrText = 256
)

// sshKind is the kind of process of a session.
type sshKind string

const (
	sshShell   sshKind = "shell"
	sshCommand sshKind = "command"
	sshSFTP    sshKind = "SFTP server"
)

// sshSignals are the signals of RFC 4254, section 6.10, by their names
// with no "SIG" prefix. The signal request and the exit-signal request use
// only these names.
var sshSignals = map[string]syscall.Signal{
	"ABRT": syscall.SIGABRT, "ALRM": syscall.SIGALRM, "FPE": syscall.SIGFPE,
	"HUP": syscall.SIGHUP, "ILL": syscall.SIGILL, "INT": syscall.SIGINT,
	"KILL": syscall.SIGKILL, "PIPE": syscall.SIGPIPE, "QUIT": syscall.SIGQUIT,
	"SEGV": syscall.SIGSEGV, "TERM": syscall.SIGTERM, "USR1": syscall.SIGUSR1,
	"USR2": syscall.SIGUSR2,
}

// sshSignalName returns the RFC 4254 name of sig.
func sshSignalName(sig syscall.Signal) (string, bool) {
	for name, s := range sshSignals {
		if s == sig {
			return name, true
		}
	}
	return "", false
}

// sshSession is one session channel.
type sshSession struct {
	c  *sshServerConn
	ch ssh.Channel

	// The requests before the start. Only the request loop uses them.
	env     map[string]string
	pty     *ptyRequest
	started bool
	kind    sshKind

	// The files of the agent: the PTY master, or the pipes of the
	// process. closeFiles closes them once.
	ptmx      *os.File
	stdin     *os.File
	stdout    *os.File
	stderr    *os.File
	closeOnce sync.Once

	mu      sync.Mutex
	pid     int
	running bool
	status  syscall.WaitStatus
	exited  chan struct{}
}

// session serves a session channel until the channel closes.
func (c *sshServerConn) session(nc ssh.NewChannel) {
	ch, reqs, err := nc.Accept()
	if err != nil {
		return
	}
	s := &sshSession{c: c, ch: ch, env: map[string]string{}, exited: make(chan struct{})}
	for r := range reqs {
		ok, after := s.request(r)
		if r.WantReply {
			_ = r.Reply(ok, nil)
		}
		if after != nil {
			after()
		}
	}
	// The channel is closed: by the client, by the end of the process,
	// or by the end of the connection.
	s.hangUp()
}

// request handles one channel request. It returns the answer, and a
// function to run after the answer.
func (s *sshSession) request(r *ssh.Request) (bool, func()) {
	switch r.Type {
	case "env":
		return s.setEnv(r.Payload), nil
	case "pty-req":
		return s.setPTY(r.Payload), nil
	case "window-change":
		return s.windowChange(r.Payload), nil
	case "shell":
		if len(r.Payload) != 0 {
			return false, nil
		}
		return s.start(sshShell, "")
	case "exec":
		cmd, err := parseExec(r.Payload)
		if err != nil {
			return false, nil
		}
		return s.start(sshCommand, cmd)
	case "subsystem":
		name, err := parseSubsystem(r.Payload)
		if err != nil || name != "sftp" {
			return false, nil
		}
		return s.start(sshSFTP, "")
	case "signal":
		return s.signal(r.Payload), nil
	}
	// x11-req, auth-agent-req@openssh.com, break and all other requests.
	return false, nil
}

// setEnv handles an env request.
func (s *sshSession) setEnv(payload []byte) bool {
	e, err := parseEnv(payload)
	if err != nil || s.started || !sshEnvAllowed(e.Name) {
		return false
	}
	if _, ok := s.env[e.Name]; !ok && len(s.env) >= maxSSHEnvVars {
		return false
	}
	s.env[e.Name] = e.Value
	return true
}

// setPTY handles a pty-req request. A session has at most one PTY.
func (s *sshSession) setPTY(payload []byte) bool {
	p, err := parsePTYReq(payload)
	if err != nil || s.started || s.pty != nil {
		return false
	}
	s.pty = &p
	return true
}

// windowChange handles a window-change request. Sizes of 0 or more than
// 65535 are ignored.
func (s *sshSession) windowChange(payload []byte) bool {
	w, err := parseWindowChange(payload)
	if err != nil || s.pty == nil || !validTermSize(w.Rows, w.Cols) {
		return false
	}
	s.pty.Rows, s.pty.Cols = w.Rows, w.Cols
	if s.ptmx != nil {
		_ = setWinsize(s.ptmx, int(w.Rows), int(w.Cols))
	}
	return true
}

// validTermSize tells if rows and cols are a terminal size: 1 to 65535.
func validTermSize(rows, cols uint32) bool {
	return rows > 0 && cols > 0 && rows <= 0xffff && cols <= 0xffff
}

// signal handles a signal request: the signal goes to the process group
// of the process.
func (s *sshSession) signal(payload []byte) bool {
	name, err := parseSignalReq(payload)
	if err != nil {
		return false
	}
	sig, ok := sshSignals[name]
	if !ok {
		return false
	}
	s.mu.Lock()
	pid, running := s.pid, s.running
	s.mu.Unlock()
	if !running {
		return false
	}
	return s.c.a.reaper.signalGroup(pid, sig) == nil
}

// start starts the process of the session. On an error, it writes the
// error to the stderr of the client and answers false.
func (s *sshSession) start(kind sshKind, cmd string) (bool, func()) {
	if s.started {
		return false, nil
	}
	// A session has one start request, also when the start fails.
	s.started, s.kind = true, kind
	var err error
	if kind == sshSFTP {
		err = s.startSFTP()
	} else {
		err = s.startCommand(kind, cmd)
	}
	if err != nil {
		s.c.a.log.printf("ssh: connection %d: cannot start the %s: %v", s.c.id, kind, err)
		_, _ = fmt.Fprintf(s.ch.Stderr(), "sandpit: cannot start the %s: %s\r\n", kind, clipText(err.Error(), sshErrText))
		return false, nil
	}
	return true, s.run
}

// startCommand starts the login shell (sshShell) or the command of an
// exec request (sshCommand) as the user of the connection.
func (s *sshSession) startCommand(kind sshKind, cmd string) error {
	a := s.c.a
	u, err := a.sys.lookupUser(s.c.spec)
	if err != nil {
		return err
	}
	shell := a.sshShell(u)
	argv := []string{shell}
	if kind == sshCommand {
		argv = append(argv, "-c", cmd)
	}
	env := maps.Clone(s.env)
	env["SSH_CONNECTION"] = sshConnectionEnv
	env["SSH_CLIENT"] = sshClientEnv
	req := guestproto.Request{Argv: argv, User: s.c.spec, Env: env, Stdin: true}

	var slave *os.File
	if s.pty != nil {
		master, sl, err := openPTY()
		if err != nil {
			return fmt.Errorf("open a PTY: %w", err)
		}
		s.ptmx, slave = master, sl
		defer slave.Close()
		env["SSH_TTY"] = slave.Name()
		if s.pty.Term != "" {
			env["TERM"] = s.pty.Term
		}
		req.TTY = true
		if validTermSize(s.pty.Rows, s.pty.Cols) {
			req.Rows, req.Cols = int(s.pty.Rows), int(s.pty.Cols)
		}
	}
	spec, err := a.resolveExec(req, false)
	if err != nil {
		s.closeFiles()
		return err
	}
	if kind == sshShell {
		// A login shell: the program name starts with "-".
		spec.argv[0] = "-" + filepath.Base(shell)
	}

	sys := &syscall.SysProcAttr{Setsid: true, Credential: spec.cred}
	var files []uintptr
	if slave != nil {
		_ = setWinsize(s.ptmx, spec.rows, spec.cols)
		if err := applyTermModes(slave, s.pty.modes); err != nil {
			a.log.printf("ssh: connection %d: set the terminal modes: %v", s.c.id, err)
		}
		fd := slave.Fd()
		files = []uintptr{fd, fd, fd}
		sys.Setctty, sys.Ctty = true, 0
	} else {
		child, err := s.openPipes()
		if err != nil {
			return err
		}
		defer closeAll(child)
		files = []uintptr{child[0].Fd(), child[1].Fd(), child[2].Fd()}
	}
	attr := &syscall.ProcAttr{Dir: spec.dir, Env: spec.env, Files: files, Sys: sys}
	if err := s.spawn(spec.path, spec.argv, attr); err != nil {
		return err
	}
	a.log.printf("ssh: connection %d: started a %s as %s, pid %d, tty %v", s.c.id, kind, spec.user, s.pid, spec.tty)
	return nil
}

// openPipes makes the stdin, stdout and stderr pipes of a process with no
// PTY. It keeps the ends of the agent in the session, and returns the ends
// of the process, which the caller closes after the start.
func (s *sshSession) openPipes() ([]*os.File, error) {
	var child []*os.File
	for i := 0; i < 3; i++ {
		r, w, err := os.Pipe()
		if err != nil {
			closeAll(child)
			s.closeFiles()
			return nil, err
		}
		if i == 0 {
			child = append(child, r)
			s.stdin = w
		} else {
			child = append(child, w)
			if i == 1 {
				s.stdout = r
			} else {
				s.stderr = r
			}
		}
	}
	return child, nil
}

// spawn starts the process as a process of the workload. On an error, it
// closes the files of the agent.
func (s *sshSession) spawn(path string, argv []string, attr *syscall.ProcAttr) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var pid int
	err := s.c.a.gate.run(func() (err error) {
		pid, err = s.c.a.reaper.forkExecWorkload(path, argv, attr, s.onExit)
		return err
	})
	if err != nil {
		s.closeFiles()
		return err
	}
	s.pid, s.running = pid, true
	return nil
}

// onExit is the exit callback of the reaper.
func (s *sshSession) onExit(ws syscall.WaitStatus) {
	s.mu.Lock()
	s.running, s.status = false, ws
	pid := s.pid
	s.mu.Unlock()
	s.c.a.log.printf("ssh: connection %d: the %s (pid %d) ended with code %d", s.c.id, s.kind, pid, exitCode(ws))
	close(s.exited)
}

// run copies the data between the channel and the process, and ends the
// channel when the process exits. The request loop calls it after the
// answer to the start request.
func (s *sshSession) run() {
	var pumps sync.WaitGroup
	pump := func(dst io.Writer, src *os.File) {
		pumps.Add(1)
		go func() {
			defer pumps.Done()
			defer recoverLog(s.c.a.log, "ssh output")
			if _, err := io.Copy(dst, src); err != nil && isChannelWriteErr(err) {
				// The client is gone: the process gets EPIPE, or a
				// hang-up from the PTY.
				_ = src.Close()
			}
		}()
	}
	if s.ptmx != nil {
		pump(s.ch, s.ptmx)
		go s.copyInput(s.ptmx, false)
	} else {
		pump(s.ch, s.stdout)
		pump(s.ch.Stderr(), s.stderr)
		go s.copyInput(s.stdin, true)
	}
	go func() {
		defer recoverLog(s.c.a.log, "ssh exit")
		<-s.exited
		drained := make(chan struct{})
		go func() {
			pumps.Wait()
			close(drained)
		}()
		select {
		case <-drained:
		case <-time.After(drainTimeout):
			// A background process keeps the output open.
		}
		s.sendExit()
		_ = s.ch.CloseWrite()
		_ = s.ch.Close()
		s.closeFiles()
	}()
}

// copyInput copies the data of the client to the process. With closeAtEOF,
// the end of the input closes dst, so that the process reads EOF. A PTY
// has no such end, so the PTY master stays open.
func (s *sshSession) copyInput(dst *os.File, closeAtEOF bool) {
	defer recoverLog(s.c.a.log, "ssh input")
	_, err := io.Copy(dst, s.ch)
	if err == nil && closeAtEOF {
		_ = dst.Close()
	}
}

// isChannelWriteErr tells if err comes from a write to the channel, not
// from a read of the process output. A read of a PTY master gives EIO
// when the last process closes the terminal: that is the end of the
// output.
func isChannelWriteErr(err error) bool {
	var pe *os.PathError
	return !errors.As(err, &pe) && !errors.Is(err, os.ErrClosed)
}

// sendExit sends the exit-status or exit-signal request of the process.
func (s *sshSession) sendExit() {
	s.mu.Lock()
	ws := s.status
	s.mu.Unlock()
	if ws.Signaled() {
		if name, ok := sshSignalName(ws.Signal()); ok {
			_, _ = s.ch.SendRequest("exit-signal", false, exitSignalPayload(name, ws.CoreDump()))
			return
		}
	}
	_, _ = s.ch.SendRequest("exit-status", false, exitStatusPayload(uint32(exitCode(ws))))
}

// hangUp ends the session after the close of the channel. When the
// process still runs, a PTY gets a hang-up: the master closes and the
// process group gets SIGHUP. Without a PTY, the pipes close.
func (s *sshSession) hangUp() {
	s.mu.Lock()
	pid, running := s.pid, s.running
	s.mu.Unlock()
	hasPTY := s.ptmx != nil
	s.closeFiles()
	if running && hasPTY {
		_ = s.c.a.reaper.signalGroup(pid, syscall.SIGHUP)
	}
}

// closeFiles closes the files of the agent once.
func (s *sshSession) closeFiles() {
	s.closeOnce.Do(func() {
		closeAll([]*os.File{s.ptmx, s.stdin, s.stdout, s.stderr})
	})
}

// closeAll closes each file that is not nil.
func closeAll(files []*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// sshShell returns the shell of an SSH session for the user u: the shell
// of the kits, else the login shell of u, else /bin/sh. A shell must be an
// absolute path to an executable file, and not nologin or false.
func (a *agent) sshShell(u userInfo) string {
	if kc := a.cfg.Kit; kc != nil && usableShell(kc.Shell) {
		return kc.Shell
	}
	if usableShell(u.Shell) {
		return u.Shell
	}
	return "/bin/sh"
}

// usableShell tells if p can be the shell of a session.
func usableShell(p string) bool {
	if p == "" || !filepath.IsAbs(p) {
		return false
	}
	switch filepath.Base(p) {
	case "nologin", "false":
		return false
	}
	return isExecutable(p) == nil
}

// termCC are the control characters of the terminal modes (RFC 4254,
// section 8) by opcode, as indexes of unix.Termios.Cc.
var termCC = map[byte]int{
	ssh.VINTR: unix.VINTR, ssh.VQUIT: unix.VQUIT, ssh.VERASE: unix.VERASE,
	ssh.VKILL: unix.VKILL, ssh.VEOF: unix.VEOF, ssh.VEOL: unix.VEOL,
	ssh.VEOL2: unix.VEOL2, ssh.VSTART: unix.VSTART, ssh.VSTOP: unix.VSTOP,
	ssh.VSUSP: unix.VSUSP, ssh.VREPRINT: unix.VREPRINT, ssh.VWERASE: unix.VWERASE,
	ssh.VLNEXT: unix.VLNEXT, ssh.VDISCARD: unix.VDISCARD, ssh.VSWTCH: unix.VSWTC,
}

// termFlag is a flag of the terminal modes: a bit of one flag field.
type termFlag struct {
	field byte // 'i', 'o', 'c' or 'l': Iflag, Oflag, Cflag or Lflag
	bit   uint32
}

// termFlags are the flags of the terminal modes by opcode.
var termFlags = map[byte]termFlag{
	// Input flags (Iflag).
	ssh.IGNPAR:  {'i', unix.IGNPAR},
	ssh.PARMRK:  {'i', unix.PARMRK},
	ssh.INPCK:   {'i', unix.INPCK},
	ssh.ISTRIP:  {'i', unix.ISTRIP},
	ssh.INLCR:   {'i', unix.INLCR},
	ssh.IGNCR:   {'i', unix.IGNCR},
	ssh.ICRNL:   {'i', unix.ICRNL},
	ssh.IUCLC:   {'i', unix.IUCLC},
	ssh.IXON:    {'i', unix.IXON},
	ssh.IXANY:   {'i', unix.IXANY},
	ssh.IXOFF:   {'i', unix.IXOFF},
	ssh.IMAXBEL: {'i', unix.IMAXBEL},
	ssh.IUTF8:   {'i', unix.IUTF8},

	// Local flags (Lflag).
	ssh.ISIG:    {'l', unix.ISIG},
	ssh.ICANON:  {'l', unix.ICANON},
	ssh.XCASE:   {'l', unix.XCASE},
	ssh.ECHO:    {'l', unix.ECHO},
	ssh.ECHOE:   {'l', unix.ECHOE},
	ssh.ECHOK:   {'l', unix.ECHOK},
	ssh.ECHONL:  {'l', unix.ECHONL},
	ssh.NOFLSH:  {'l', unix.NOFLSH},
	ssh.TOSTOP:  {'l', unix.TOSTOP},
	ssh.IEXTEN:  {'l', unix.IEXTEN},
	ssh.ECHOCTL: {'l', unix.ECHOCTL},
	ssh.ECHOKE:  {'l', unix.ECHOKE},
	ssh.PENDIN:  {'l', unix.PENDIN},

	// Output flags (Oflag).
	ssh.OPOST:  {'o', unix.OPOST},
	ssh.OLCUC:  {'o', unix.OLCUC},
	ssh.ONLCR:  {'o', unix.ONLCR},
	ssh.OCRNL:  {'o', unix.OCRNL},
	ssh.ONOCR:  {'o', unix.ONOCR},
	ssh.ONLRET: {'o', unix.ONLRET},

	// Control flags (Cflag).
	ssh.CS7:    {'c', unix.CS7},
	ssh.CS8:    {'c', unix.CS8},
	ssh.PARENB: {'c', unix.PARENB},
	ssh.PARODD: {'c', unix.PARODD},
}

// setTermModes applies the terminal modes to t. It ignores the speeds and
// the opcodes that Linux does not have. A control character of 255 turns
// the character off.
func setTermModes(t *unix.Termios, modes []termMode) {
	for _, m := range modes {
		if i, ok := termCC[m.Op]; ok {
			c := byte(m.Arg)
			if m.Arg > 0xff || m.Arg == 0xff {
				c = 0 // _POSIX_VDISABLE of Linux
			}
			t.Cc[i] = c
			continue
		}
		f, ok := termFlags[m.Op]
		if !ok {
			continue
		}
		var field *uint32
		switch f.field {
		case 'i':
			field = &t.Iflag
		case 'o':
			field = &t.Oflag
		case 'c':
			field = &t.Cflag
		default:
			field = &t.Lflag
		}
		if m.Arg != 0 {
			*field |= f.bit
		} else {
			*field &^= f.bit
		}
	}
}

// applyTermModes applies the terminal modes to the terminal f.
func applyTermModes(f *os.File, modes []termMode) error {
	if len(modes) == 0 {
		return nil
	}
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	err = rc.Control(func(fd uintptr) {
		t, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
		if err != nil {
			ierr = err
			return
		}
		setTermModes(t, modes)
		ierr = unix.IoctlSetTermios(int(fd), unix.TCSETS, t)
	})
	if err != nil {
		return err
	}
	return ierr
}
