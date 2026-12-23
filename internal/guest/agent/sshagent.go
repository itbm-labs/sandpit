//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The SSH agent socket of the guest.
//
// When Config.SSHAgent is set, the boot step makes the folder
// guestproto.SSHAgentSocketDir with mode 0700, and listens on
// guestproto.SSHAgentSocket with mode 0600. The agent user owns both, so
// only the agent user and root can connect. The daemon puts SSH_AUTH_SOCK
// in Config.Env. This file does not set it.
//
// A guest program that connects waits in a queue. Each
// guestproto.OpSSHAgentAccept call of the daemon takes the first
// connection in the queue. The guest agent writes one
// guestproto.SSHAgentConn frame. Then it carries the raw bytes of the SSH
// agent protocol in both directions. The guest agent does not read the SSH
// agent protocol: the filter agent on the host does that.

const (
	// sshAgentQueue is the largest number of guest connections that wait
	// for an accept call. The guest agent closes a connection that comes
	// when the queue is full.
	sshAgentQueue = 8
	// maxSSHUserLen is the longest user name in an SSHAgentConn, in bytes.
	maxSSHUserLen = 64
	// sshAgentLogInterval limits the log lines about closed connections,
	// so that a loop of connections in the guest cannot fill the log.
	sshAgentLogInterval = 10 * time.Second
)

// sshAgentMaxWait is the longest time that a guest connection waits in the
// queue. Then the guest agent closes it, so that a guest program does not
// wait without a limit when the daemon makes no accept call. The time is
// longer than the default approval timeout of the daemon. Tests change it
// before the guest starts.
var sshAgentMaxWait = time.Minute

func init() {
	registerFeature(guestproto.FeatureSSHAgent)
	registerFeature(guestproto.FeatureKitSSHAgent)
}

// sshAgents holds the SSH agent listener of each running agent. The agent
// struct is in main.go, and each optional feature keeps its state in its
// own file. Tests run more than one agent in a process. ended holds the
// agents whose socket closed at the end of the install hooks
// (endKitSSHInstall).
var sshAgents = struct {
	mu    sync.Mutex
	m     map[*agent]*sshListener
	ended map[*agent]bool
}{m: make(map[*agent]*sshListener), ended: make(map[*agent]bool)}

// sshAgentListener returns the SSH agent listener of the agent, or nil
// when the agent has none.
func (a *agent) sshAgentListener() *sshListener {
	sshAgents.mu.Lock()
	defer sshAgents.mu.Unlock()
	return sshAgents.m[a]
}

// bootSSHAgent is the boot step of the SSH agent socket. It runs after the
// agent user is ready and before the agent session starts. It does nothing
// when Config.SSHAgent is not set. When the step fails, each accept call
// gets an error. The other boot steps still run.
func (a *agent) bootSSHAgent() {
	if !a.cfg.SSHAgent {
		return
	}
	uid, gid := a.cfg.AgentUID, a.cfg.AgentGID
	if u, err := a.sys.lookupUser(a.cfg.AgentUser); err == nil {
		uid, gid = u.UID, u.GID
	}
	ln, err := listenSSHAgent(a.sys.path(guestproto.SSHAgentSocketDir), uid, gid)
	if err != nil {
		a.log.printf("make the SSH agent socket %s: %v", guestproto.SSHAgentSocket, err)
		return
	}
	l := newSSHListener(ln, a.log, sshAgentMaxWait, func(c *net.UnixConn) guestproto.SSHAgentConn {
		return sshConnInfo(a.opts.procRoot, a.sys, c)
	})
	sshAgents.mu.Lock()
	sshAgents.m[a] = l
	sshAgents.mu.Unlock()
	go l.acceptLoop()
	go func() {
		<-a.quit
		sshAgents.mu.Lock()
		delete(sshAgents.m, a)
		delete(sshAgents.ended, a)
		sshAgents.mu.Unlock()
		l.close()
	}()
	a.log.printf("the SSH agent socket is at %s", guestproto.SSHAgentSocket)
}

// sshAgentEnded tells if the socket closed at the end of the install
// hooks (endKitSSHInstall).
func (a *agent) sshAgentEnded() bool {
	sshAgents.mu.Lock()
	defer sshAgents.mu.Unlock()
	return sshAgents.ended[a]
}

// endKitSSHInstall closes the SSH agent socket when the SSH agent of the
// kits is for the install hooks only (KitConfig.SSHAgentInstallOnly). It
// runs at the end of OpKitInstall, so that the socket is gone before the
// workload starts. The close removes the socket file and the guest
// connections in the queue. The daemon ends the connections that it
// serves when the runtime phase starts. The socket stays closed until the
// guest stops.
func (a *agent) endKitSSHInstall(kc *guestproto.KitConfig) {
	if kc == nil || !kc.SSHAgentInstallOnly {
		return
	}
	sshAgents.mu.Lock()
	l := sshAgents.m[a]
	if l != nil {
		// The goroutine of bootSSHAgent removes the mark at shutdown.
		delete(sshAgents.m, a)
		sshAgents.ended[a] = true
	}
	sshAgents.mu.Unlock()
	if l != nil {
		l.close()
		a.log.printf("ssh-agent@1: the install hooks ended; closed the SSH agent socket %s", guestproto.SSHAgentSocket)
	}
}

// listenSSHAgent makes the socket folder dir with mode 0700, and listens
// on the socket in it with mode 0600. The folder can exist, for example as
// a tmpfs mount, but it must not be a symbolic link. The socket and the
// folder go to uid and gid after the listen. Thus no other user can get to
// the socket while it has the default mode.
func listenSSHAgent(dir string, uid, gid int) (*net.UnixListener, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return nil, fmt.Errorf("%s is not a folder", dir)
		}
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	defer unix.Close(fd)
	if err := unix.Fchmod(fd, 0o700); err != nil {
		return nil, fmt.Errorf("set the mode of %s: %w", dir, err)
	}
	name := filepath.Base(guestproto.SSHAgentSocket)
	sock := filepath.Join(dir, name)
	// An earlier boot can leave a socket. Remove only a socket.
	var st unix.Stat_t
	switch err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
			return nil, fmt.Errorf("%s is not a socket", sock)
		}
		if err := unix.Unlinkat(fd, name, 0); err != nil {
			return nil, fmt.Errorf("remove the old socket %s: %w", sock, err)
		}
	case !errors.Is(err, unix.ENOENT):
		return nil, fmt.Errorf("examine %s: %w", sock, err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		return nil, err
	}
	fail := func(what string, err error) (*net.UnixListener, error) {
		ln.Close()
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if err := unix.Fchmodat(fd, name, 0o600, 0); err != nil {
		return fail("set the mode of "+sock, err)
	}
	if err := unix.Fchownat(fd, name, uid, gid, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fail("set the owner of "+sock, err)
	}
	if err := unix.Fchown(fd, uid, gid); err != nil {
		return fail("set the owner of "+dir, err)
	}
	return ln, nil
}

// sshConnInfo returns the SSHAgentConn of the guest connection c. The PID
// and the UID come from the peer credentials of c. With no peer
// credentials, all fields are empty.
func sshConnInfo(procRoot string, sys sysRoot, c *net.UnixConn) guestproto.SSHAgentConn {
	raw, err := c.SyscallConn()
	if err != nil {
		return guestproto.SSHAgentConn{}
	}
	var cred *unix.Ucred
	cerr := raw.Control(func(fd uintptr) {
		cred, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if cerr != nil || err != nil || cred == nil {
		return guestproto.SSHAgentConn{}
	}
	return sshPeerInfo(procRoot, sys, cred.Pid, cred.Uid)
}

// sshPeerInfo returns the SSHAgentConn of the guest process pid with the
// UID uid. The command and the user name come from the guest, so they are
// cleaned and cut. A PID of 0 or less gives no PID and no command, for
// example for a peer in another PID namespace.
func sshPeerInfo(procRoot string, sys sysRoot, pid int32, uid uint32) guestproto.SSHAgentConn {
	info := guestproto.SSHAgentConn{User: cleanSSHUser(sys.userName(int(uid)))}
	if pid > 0 {
		info.PID = int(pid)
		info.Command = processCommand(procRoot, info.PID)
	}
	return info
}

// cleanSSHUser changes the control characters in a user name of the guest
// to "?", and cuts the name to maxSSHUserLen bytes.
func cleanSSHUser(s string) string {
	s = cleanCommand(s)
	for len(s) > maxSSHUserLen {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// sshAgentAccept handles guestproto.OpSSHAgentAccept. It answers OK at
// once. Then it waits until a guest program connects to the socket, or
// until the daemon ends the call. The daemon writes nothing before the
// SSHAgentConn frame, so data or EOF from the daemon before that frame
// ends the call.
func (a *agent) sshAgentAccept(req guestproto.Request, st net.Conn) {
	if !a.cfg.SSHAgent {
		_ = guestproto.WriteJSON(st, errResp("SSH agent forwarding is off in this sandbox"))
		return
	}
	l := a.sshAgentListener()
	if l == nil && a.sshAgentEnded() {
		// The socket closed at the end of the install hooks. Keep the
		// call open with no connection until the daemon ends it, so that
		// the daemon does not try again and again.
		if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err == nil {
			_, _ = io.Copy(io.Discard, st)
		}
		return
	}
	if l == nil {
		// At shutdown the listener stops. That is not a boot error.
		select {
		case <-a.quit:
			_ = guestproto.WriteJSON(st, errResp("the guest is shutting down"))
		default:
			_ = guestproto.WriteJSON(st, errResp("the guest agent could not make the SSH agent socket %s", guestproto.SSHAgentSocket))
		}
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	first := make(chan streamRead, 1)
	go func() {
		buf := make([]byte, 32<<10)
		n, err := st.Read(buf)
		first <- streamRead{buf: buf[:n], err: err}
	}()
	w := l.take(first, a.quit)
	if w == nil {
		return
	}
	select {
	case <-first:
		// The daemon ended the call at the same time. Another call can
		// take the connection.
		l.requeue(w)
		return
	default:
	}
	if err := guestproto.WriteJSON(st, w.info); err != nil {
		l.requeue(w)
		return
	}
	relaySSHAgent(st, w.conn, first)
}

// streamRead is the result of the first read of an accept stream.
type streamRead struct {
	buf []byte
	err error
}

// relaySSHAgent carries bytes between the daemon stream st and the guest
// connection c until both directions end. first gives the first read of
// st. The end of the data in one direction closes only that direction. An
// error closes both directions.
func relaySSHAgent(st net.Conn, c *net.UnixConn, first <-chan streamRead) {
	abort := sync.OnceFunc(func() {
		_ = c.Close()
		_ = st.SetDeadline(time.Now())
	})
	toGuest := make(chan struct{})
	go func() {
		defer close(toGuest)
		r := <-first
		if len(r.buf) > 0 {
			if _, err := c.Write(r.buf); err != nil {
				abort()
				return
			}
		}
		err := r.err
		if err == nil {
			_, err = io.Copy(c, st)
		} else if errors.Is(err, io.EOF) {
			err = nil
		}
		if err != nil {
			abort()
			return
		}
		_ = c.CloseWrite()
	}()
	if _, err := io.Copy(st, c); err != nil {
		abort()
	} else {
		// Close of a guest protocol stream closes only the write side.
		// The guest agent can still read the data of the daemon.
		_ = st.Close()
	}
	<-toGuest
	_ = c.Close()
}

// sshWaiting is a guest connection in the queue.
type sshWaiting struct {
	conn  *net.UnixConn
	info  guestproto.SSHAgentConn
	timer *time.Timer
}

// sshListener accepts the guest connections to the SSH agent socket. It
// keeps at most sshAgentQueue of them until accept calls take them.
type sshListener struct {
	ln      *net.UnixListener
	log     *logger
	maxWait time.Duration
	info    func(*net.UnixConn) guestproto.SSHAgentConn
	// The rate limits of the log lines.
	refused, expired, acceptErr rateLog

	mu      sync.Mutex
	waiting []*sshWaiting
	// wake is closed and replaced when a connection goes into the queue.
	// It is also closed when the listener closes.
	wake   chan struct{}
	closed bool
}

func newSSHListener(ln *net.UnixListener, lg *logger, maxWait time.Duration, info func(*net.UnixConn) guestproto.SSHAgentConn) *sshListener {
	return &sshListener{ln: ln, log: lg, maxWait: maxWait, info: info, wake: make(chan struct{})}
}

// acceptLoop accepts guest connections until the listener closes.
func (l *sshListener) acceptLoop() {
	defer recoverLog(l.log, "SSH agent socket")
	for {
		c, err := l.ln.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			l.acceptErr.printf(l.log, "SSH agent socket: accept: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		// Do not read the process data of a connection that cannot wait.
		if l.full() {
			l.refuse(c)
			continue
		}
		l.push(&sshWaiting{conn: c, info: l.info(c)}, false)
	}
}

// full tells if the queue is full.
func (l *sshListener) full() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.waiting) >= sshAgentQueue
}

// refuse closes a connection that cannot wait, because the queue is full.
func (l *sshListener) refuse(c *net.UnixConn) {
	c.Close()
	l.refused.printf(l.log, "SSH agent socket: %d connections wait for the daemon; closed a new connection", sshAgentQueue)
}

// push adds w to the queue: at the start when front is set, otherwise at
// the end. It closes the connection when the queue is full or when the
// listener is closed.
func (l *sshListener) push(w *sshWaiting, front bool) {
	l.mu.Lock()
	if l.closed || len(l.waiting) >= sshAgentQueue {
		closed := l.closed
		l.mu.Unlock()
		if closed {
			w.conn.Close()
		} else {
			l.refuse(w.conn)
		}
		return
	}
	w.timer = time.AfterFunc(l.maxWait, func() { l.expire(w) })
	if front {
		l.waiting = slices.Insert(l.waiting, 0, w)
	} else {
		l.waiting = append(l.waiting, w)
	}
	close(l.wake)
	l.wake = make(chan struct{})
	l.mu.Unlock()
}

// requeue puts a connection that an accept call took back at the start of
// the queue.
func (l *sshListener) requeue(w *sshWaiting) {
	// Use a new item, so that the timer of the old item cannot remove it.
	l.push(&sshWaiting{conn: w.conn, info: w.info}, true)
}

// take removes the first connection from the queue and returns it. It
// waits until a connection comes. It returns nil when cancel gives a
// value, when quit is closed, or when the listener closes.
func (l *sshListener) take(cancel <-chan streamRead, quit <-chan struct{}) *sshWaiting {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return nil
		}
		if len(l.waiting) > 0 {
			w := l.waiting[0]
			l.waiting[0] = nil
			l.waiting = l.waiting[1:]
			l.mu.Unlock()
			w.timer.Stop()
			return w
		}
		wake := l.wake
		l.mu.Unlock()
		select {
		case <-wake:
		case <-cancel:
			return nil
		case <-quit:
			return nil
		}
	}
}

// expire closes w when it is still in the queue after maxWait.
func (l *sshListener) expire(w *sshWaiting) {
	l.mu.Lock()
	i := slices.Index(l.waiting, w)
	if i < 0 {
		l.mu.Unlock()
		return
	}
	l.waiting = slices.Delete(l.waiting, i, i+1)
	l.mu.Unlock()
	w.conn.Close()
	l.expired.printf(l.log, "SSH agent socket: a connection waited %v for the daemon; closed it", l.maxWait)
}

// close stops the listener and closes the connections in the queue.
func (l *sshListener) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	waiting := l.waiting
	l.waiting = nil
	close(l.wake)
	l.mu.Unlock()
	_ = l.ln.Close()
	for _, w := range waiting {
		w.timer.Stop()
		w.conn.Close()
	}
}

// rateLog writes at most one log line in each sshAgentLogInterval. The
// next line that it writes tells how many lines it left out.
type rateLog struct {
	mu      sync.Mutex
	last    time.Time
	skipped int
}

func (r *rateLog) printf(lg *logger, format string, args ...any) {
	r.mu.Lock()
	now := time.Now()
	if !r.last.IsZero() && now.Sub(r.last) < sshAgentLogInterval {
		r.skipped++
		r.mu.Unlock()
		return
	}
	skipped := r.skipped
	r.last, r.skipped = now, 0
	r.mu.Unlock()
	msg := fmt.Sprintf(format, args...)
	if skipped > 0 {
		msg += fmt.Sprintf(" (%d similar lines left out)", skipped)
	}
	lg.printf("%s", msg)
}
