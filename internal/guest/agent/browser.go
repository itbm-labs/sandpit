//go:build linux

package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The BROWSER shim of the guest.
//
// When Config.Browser is set, the boot step startBrowser makes the folder
// guestproto.BrowserSocketDir with mode 0755 and listens on
// guestproto.BrowserSocket with mode 0666, so that each guest user can
// connect. It also makes the shim guestproto.BrowserShim. The shim is a
// symbolic link to the file of sandpit-init. In a microVM, the guest
// cannot get to that file after stage 0, because the boot share is gone.
// The shim is then a copy of sandpit-init. The daemon puts BROWSER in
// Config.Env. This file does not set it.
//
// The shim is sandpit-init with the program name "sandpit-browser" (see
// BrowserShim). It connects to the socket, writes the URL as one line,
// and reads one JSON line: a guestproto.BrowserResult. It exits with 0
// when the host opened the URL. Otherwise it writes the message and the
// URL to stderr and exits with 1.
//
// The guest agent reads the line of the shim with a time limit and checks
// the URL with guestproto.CheckBrowserURL. The URL then waits in a queue.
// Each guestproto.OpBrowserAccept call of the daemon takes the first URL
// in the queue. The guest agent writes one guestproto.BrowserOpen frame
// with the URL and the program that ran the shim, reads one
// guestproto.BrowserResult frame, and gives the result to the shim. The
// guest agent never opens the URL itself.
//
// An agent with a full-screen display often keeps the output of the shim
// and shows nothing. So when the host did not open the URL, the guest agent
// also writes the message to the terminal of the program (notice.go).
//
// The queue holds at most browserQueue connections. A URL waits at most
// browserMaxWait for an accept call, and the shim gets an answer at most
// browserWait after it connects.

const (
	// browserQueue is the largest number of shim connections that send
	// their URL or wait for an accept call. The guest agent answers a new
	// connection at once when the queue is full.
	browserQueue = 8
	// browserLineWait is the time that the shim has to send its URL.
	browserLineWait = 10 * time.Second
	// browserReplyWait limits the write of the answer to the shim.
	browserReplyWait = 5 * time.Second
	// browserFirstRead is the buffer of the first read of an accept
	// stream. The rest of the frame comes in later reads.
	browserFirstRead = 4 << 10
	// maxShimReply is the longest answer line that the shim reads.
	maxShimReply = 16 << 10
	// maxShimCopy is the largest sandpit-init file that startBrowser
	// copies to make the shim.
	maxShimCopy = 256 << 20
	// shimName is the program name of the shim.
	shimName = "sandpit-browser"
)

// The time limits of the BROWSER shim. Tests change them before the guest
// starts. The shim waits longest, so that the guest agent can tell the
// shim why it has no result.
var (
	// browserMaxWait is the longest time that a URL waits in the queue for
	// an accept call. It is longer than the default approval timeout of
	// the daemon.
	browserMaxWait = time.Minute
	// browserWait is the longest time from the connection of the shim to
	// the answer of the guest agent. It includes the time for an approval
	// on the host.
	browserWait = 3*time.Minute - 10*time.Second
	// shimWait is the longest time that the shim waits for its answer.
	shimWait = 3 * time.Minute
)

func init() { registerFeature(guestproto.FeatureBrowser) }

// The answers of the guest agent to the shim when it has no result from
// the daemon.
const (
	msgBrowserQueueFull = "Too many URLs wait for Sandpit. Try again later."
	msgBrowserNotTaken  = "Sandpit did not take the URL in time."
	msgBrowserTimeout   = "Sandpit did not answer in time."
	msgBrowserNoAnswer  = "Sandpit ended the request with no answer."
	msgBrowserShutdown  = "The sandbox is shutting down."
	msgBrowserBadFrame  = "The guest agent could not send the URL to Sandpit."
)

// browsers holds the BROWSER listener of each running agent. Tests run
// more than one agent in a process.
var browsers = struct {
	mu sync.Mutex
	m  map[*agent]*browserListener
}{m: make(map[*agent]*browserListener)}

// browserListener returns the BROWSER listener of the agent, or nil when
// the agent has none.
func (a *agent) browserListener() *browserListener {
	browsers.mu.Lock()
	defer browsers.mu.Unlock()
	return browsers.m[a]
}

// startBrowser is the boot step of the BROWSER shim. It runs after the
// agent user is ready and before the agent session starts. It does nothing
// when Config.Browser is not set. When the socket fails, each accept call
// gets an error. When only the shim fails, the socket still works. The
// other boot steps still run.
func (a *agent) startBrowser() {
	if !a.cfg.Browser {
		return
	}
	dir := a.sys.path(guestproto.BrowserSocketDir)
	ln, err := listenBrowser(dir)
	if err != nil {
		a.log.printf("make the BROWSER socket %s: %v", guestproto.BrowserSocket, err)
		return
	}
	exe, _ := os.Executable()
	if err := makeBrowserShim(dir, exe, "/proc/self/exe"); err != nil {
		a.log.printf("make the BROWSER shim %s: %v", guestproto.BrowserShim, err)
	}
	shim := a.sys.path(guestproto.BrowserShim)
	l := newBrowserListener(ln, a.log, func(c *net.UnixConn) (guestproto.BrowserOpen, processTerminal) {
		return browserConnInfo(a.opts.procRoot, a.sys, shim, c)
	})
	l.notice = a.notices.send
	browsers.mu.Lock()
	browsers.m[a] = l
	browsers.mu.Unlock()
	go l.acceptLoop()
	go func() {
		<-a.quit
		browsers.mu.Lock()
		delete(browsers.m, a)
		browsers.mu.Unlock()
		l.close()
	}()
	a.log.printf("the BROWSER shim is at %s", guestproto.BrowserShim)
}

// openDirNoFollow opens the folder dir. It refuses a symbolic link.
func openDirNoFollow(dir string) (int, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return -1, fmt.Errorf("%s is not a folder", dir)
		}
		return -1, fmt.Errorf("open %s: %w", dir, err)
	}
	return fd, nil
}

// listenBrowser listens on the socket of the BROWSER shim in the folder
// dir.
func listenBrowser(dir string) (*net.UnixListener, error) {
	return listenSocketDir(dir, filepath.Base(guestproto.BrowserSocket))
}

// listenSocketDir makes the socket folder dir with mode 0755, and listens
// on the socket name in it with mode 0666. The folder can exist, for
// example as a tmpfs mount, but it must not be a symbolic link. The folder
// belongs to the user of sandpit-init, so that no other user can change the
// socket or the shim.
func listenSocketDir(dir, name string) (*net.UnixListener, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	fd, err := openDirNoFollow(dir)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, fmt.Errorf("examine %s: %w", dir, err)
	}
	if int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid() {
		if err := unix.Fchown(fd, os.Geteuid(), os.Getegid()); err != nil {
			return nil, fmt.Errorf("set the owner of %s: %w", dir, err)
		}
	}
	if err := unix.Fchmod(fd, 0o755); err != nil {
		return nil, fmt.Errorf("set the mode of %s: %w", dir, err)
	}
	sock := filepath.Join(dir, name)
	// An earlier boot can leave a socket. Remove only a socket.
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
	// Only sandpit-init can write to the folder, so the socket is the
	// socket that ListenUnix made.
	if err := unix.Fchmodat(fd, name, 0o666, 0); err != nil {
		ln.Close()
		return nil, fmt.Errorf("set the mode of %s: %w", sock, err)
	}
	return ln, nil
}

// makeBrowserShim makes the shim in the folder dir. exe is the path of
// sandpit-init in the guest, and self is a path that opens the running
// sandpit-init (/proc/self/exe). When exe is an absolute path outside dir
// and names the same file as self, the shim is a symbolic link to exe.
// Otherwise the shim is a copy of self with mode 0755. An old shim is
// replaced, but only a symbolic link or a regular file.
func makeBrowserShim(dir, exe, self string) error {
	fd, err := openDirNoFollow(dir)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	name := filepath.Base(guestproto.BrowserShim)
	var st unix.Stat_t
	switch err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		if t := st.Mode & unix.S_IFMT; t != unix.S_IFLNK && t != unix.S_IFREG {
			return fmt.Errorf("%s is not a symbolic link or a file", filepath.Join(dir, name))
		}
		if err := unix.Unlinkat(fd, name, 0); err != nil {
			return fmt.Errorf("remove the old shim: %w", err)
		}
	case !errors.Is(err, unix.ENOENT):
		return fmt.Errorf("examine the old shim: %w", err)
	}
	if shimLinkOK(dir, exe, self) {
		return unix.Symlinkat(exe, fd, name)
	}
	return copyShim(fd, name, self)
}

// shimLinkOK tells if the shim can be a symbolic link to exe.
func shimLinkOK(dir, exe, self string) bool {
	if !filepath.IsAbs(exe) || strings.HasPrefix(filepath.Clean(exe)+"/", filepath.Clean(dir)+"/") {
		return false
	}
	a, err := os.Stat(exe)
	if err != nil || !a.Mode().IsRegular() {
		return false
	}
	b, err := os.Stat(self)
	return err == nil && os.SameFile(a, b)
}

// copyShim copies the file src to the name in the folder fd, with mode
// 0755. It writes a temporary file and renames it.
func copyShim(fd int, name, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open sandpit-init: %w", err)
	}
	defer in.Close()
	tmp := "." + name + ".tmp"
	if err := unix.Unlinkat(fd, tmp, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("remove an old temporary file: %w", err)
	}
	ofd, err := unix.Openat(fd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o700)
	if err != nil {
		return fmt.Errorf("make the shim: %w", err)
	}
	out := os.NewFile(uintptr(ofd), tmp)
	n, werr := io.Copy(out, io.LimitReader(in, maxShimCopy+1))
	if werr == nil && n > maxShimCopy {
		werr = fmt.Errorf("sandpit-init has more than %d bytes", maxShimCopy)
	}
	if werr == nil {
		werr = out.Chmod(0o755)
	}
	if cerr := out.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = unix.Renameat(fd, tmp, fd, name)
	}
	if werr != nil {
		_ = unix.Unlinkat(fd, tmp, 0)
		return fmt.Errorf("copy sandpit-init: %w", werr)
	}
	return nil
}

// browserConnInfo returns the BrowserOpen data of the guest connection c,
// with no URL, and the terminal for a notice. The PID and the UID come from
// the peer credentials of c. With no peer credentials, all fields are empty.
func browserConnInfo(procRoot string, sys sysRoot, shim string, c *net.UnixConn) (guestproto.BrowserOpen, processTerminal) {
	raw, err := c.SyscallConn()
	if err != nil {
		return guestproto.BrowserOpen{}, processTerminal{}
	}
	var cred *unix.Ucred
	cerr := raw.Control(func(fd uintptr) {
		cred, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if cerr != nil || err != nil || cred == nil {
		return guestproto.BrowserOpen{}, processTerminal{}
	}
	var term processTerminal
	if !stderrIsTerminal(procRoot, int(cred.Pid)) {
		term = terminalOf(procRoot, int(cred.Pid))
	}
	return browserPeerInfo(procRoot, sys, shim, cred.Pid, cred.Uid), term
}

// browserPeerInfo returns the BrowserOpen data of the guest process pid
// with the UID uid, with no URL. When the process is the shim, the data
// names the parent of the shim: the program that opened the URL. The
// command and the user name come from the guest, so they are cleaned and
// cut. A PID of 0 or less gives no PID and no command.
func browserPeerInfo(procRoot string, sys sysRoot, shim string, pid int32, uid uint32) guestproto.BrowserOpen {
	info := guestproto.BrowserOpen{User: cleanSSHUser(sys.userName(int(uid)))}
	if pid <= 0 {
		return info
	}
	p := int(pid)
	if isShimProcess(procRoot, shim, p) {
		if pp := parentPID(procRoot, p); pp > 1 {
			p = pp
		}
	}
	info.PID = p
	info.Command = processCommand(procRoot, p)
	return info
}

// isShimProcess tells if the program of the process pid is sandpit-init
// or the shim.
func isShimProcess(procRoot, shim string, pid int) bool {
	exe, err := os.Stat(filepath.Join(procRoot, strconv.Itoa(pid), "exe"))
	if err != nil {
		return false
	}
	for _, p := range []string{filepath.Join(procRoot, "self", "exe"), shim} {
		if fi, err := os.Stat(p); err == nil && os.SameFile(exe, fi) {
			return true
		}
	}
	return false
}

// parentPID returns the parent PID of the process pid, or 0.
func parentPID(procRoot string, pid int) int {
	return max(procStat(procRoot, pid).parent, 0)
}

// procStatFields has some fields of /proc/PID/stat.
type procStatFields struct {
	parent  int // the parent PID
	session int // the PID of the session leader
	tty     int // the device number of the controlling terminal
}

// procStat reads the stat file of the process pid. The fields are 0 when
// the file has no such fields.
func procStat(procRoot string, pid int) procStatFields {
	data, err := readLimited(filepath.Join(procRoot, strconv.Itoa(pid), "stat"), 4096)
	if err != nil {
		return procStatFields{}
	}
	// The command name can hold any byte, so the fields start after the
	// last ')': state ppid pgrp session tty_nr ...
	f := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	field := func(i int) int {
		if i >= len(f) {
			return 0
		}
		n, err := strconv.Atoi(f[i])
		if err != nil {
			return 0
		}
		return n
	}
	return procStatFields{parent: field(1), session: field(3), tty: field(4)}
}

// browserAccept handles guestproto.OpBrowserAccept. It answers OK at once.
// Then it waits until a URL is in the queue, or until the daemon ends the
// call. The daemon writes nothing before the BrowserOpen frame, so data or
// EOF from the daemon before that frame ends the call, and the URL goes
// back to the start of the queue.
func (a *agent) browserAccept(_ guestproto.Request, st net.Conn) {
	if !a.cfg.Browser {
		_ = guestproto.WriteJSON(st, errResp("the BROWSER shim is off in this sandbox"))
		return
	}
	l := a.browserListener()
	if l == nil {
		select {
		case <-a.quit:
			_ = guestproto.WriteJSON(st, errResp("the guest is shutting down"))
		default:
			_ = guestproto.WriteJSON(st, errResp("the guest agent could not make the BROWSER socket %s", guestproto.BrowserSocket))
		}
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	first := make(chan streamRead, 1)
	go func() {
		buf := make([]byte, browserFirstRead)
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
		// take the URL.
		l.requeue(w)
		return
	default:
	}
	if !time.Now().Before(w.deadline) {
		l.reply(w, guestproto.BrowserResult{Message: msgBrowserNotTaken})
		return
	}
	// Make the frame first. A frame that is not valid must not go back to
	// the queue, because each accept call would then refuse it again.
	var frame bytes.Buffer
	if err := guestproto.WriteBrowserOpen(&frame, w.open); err != nil {
		l.failed.printf(l.log, "BROWSER socket: %v", err)
		l.reply(w, guestproto.BrowserResult{Message: msgBrowserBadFrame})
		return
	}
	if _, err := st.Write(frame.Bytes()); err != nil {
		l.requeue(w)
		return
	}
	// From here the daemon has the URL, so the URL does not go back to the
	// queue: the host must not open it two times.
	_ = st.SetReadDeadline(w.deadline)
	var r streamRead
	select {
	case r = <-first:
	case <-a.quit:
		l.answer(w.conn, guestproto.BrowserResult{Message: msgBrowserShutdown})
		return
	}
	var rest io.Reader = st
	if r.err != nil {
		rest = errReader{r.err}
	}
	res, err := guestproto.ReadBrowserResult(io.MultiReader(bytes.NewReader(r.buf), rest))
	if err != nil {
		msg := msgBrowserNoAnswer
		if isTimeout(err) {
			msg = msgBrowserTimeout
		}
		l.failed.printf(l.log, "BROWSER socket: the daemon gave no result: %v", err)
		res = guestproto.BrowserResult{Message: msg}
	}
	l.reply(w, res)
}

// isTimeout tells if err is the timeout of a read or a write.
func isTimeout(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// errReader is a reader that gives only an error.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// browserWaiting is a shim connection with its URL in the queue.
type browserWaiting struct {
	conn *net.UnixConn
	open guestproto.BrowserOpen
	// term is the terminal for a notice when the URL does not open.
	term processTerminal
	// deadline is the time of the last answer to the shim.
	deadline time.Time
	timer    *time.Timer
}

// browserListener accepts the shim connections to the BROWSER socket. It
// keeps at most browserQueue of them until accept calls take them.
type browserListener struct {
	ln   *net.UnixListener
	log  *logger
	info func(*net.UnixConn) (guestproto.BrowserOpen, processTerminal)
	// notice writes a message to a terminal of the guest. Nil means no
	// notice.
	notice func(processTerminal, string)
	// The rate limits of the log lines.
	refused, expired, badLine, failed, acceptErr rateLog

	mu sync.Mutex
	// pending is the number of connections that send their URL or wait
	// in the queue.
	pending int
	waiting []*browserWaiting
	// wake is closed and replaced when a URL goes into the queue. It is
	// also closed when the listener closes.
	wake   chan struct{}
	closed bool
}

func newBrowserListener(ln *net.UnixListener, lg *logger, info func(*net.UnixConn) (guestproto.BrowserOpen, processTerminal)) *browserListener {
	return &browserListener{ln: ln, log: lg, info: info, wake: make(chan struct{})}
}

// acceptLoop accepts shim connections until the listener closes.
func (l *browserListener) acceptLoop() {
	defer recoverLog(l.log, "BROWSER socket")
	for {
		c, err := l.ln.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			l.acceptErr.printf(l.log, "BROWSER socket: accept: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if !l.reserve() {
			l.refused.printf(l.log, "BROWSER socket: %d URLs wait for the daemon; refused a new URL", browserQueue)
			l.answer(c, guestproto.BrowserResult{Message: msgBrowserQueueFull})
			continue
		}
		go l.serveShim(c)
	}
}

// reserve counts a new connection. It returns false when the queue is
// full or when the listener is closed.
func (l *browserListener) reserve() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.pending >= browserQueue {
		return false
	}
	l.pending++
	return true
}

// release removes a connection from the count.
func (l *browserListener) release() {
	l.mu.Lock()
	l.pending--
	l.mu.Unlock()
}

// serveShim reads the URL of a new connection and puts it in the queue.
func (l *browserListener) serveShim(c *net.UnixConn) {
	defer recoverLog(l.log, "BROWSER shim connection")
	deadline := time.Now().Add(browserWait)
	_ = c.SetReadDeadline(time.Now().Add(browserLineWait))
	u, err := readShimLine(c)
	_ = c.SetReadDeadline(time.Time{})
	if err != nil {
		l.release()
		l.badLine.printf(l.log, "BROWSER socket: refused a connection: %v", err)
		l.answer(c, guestproto.BrowserResult{Message: sentence(err)})
		return
	}
	open, term := l.info(c)
	open.URL = u
	l.push(&browserWaiting{conn: c, open: open, term: term, deadline: deadline}, false)
}

// push adds w to the queue: at the start when front is set, otherwise at
// the end. w must be in the count. When the listener is closed, push
// answers the shim at once.
func (l *browserListener) push(w *browserWaiting, front bool) {
	l.mu.Lock()
	if l.closed {
		l.pending--
		l.mu.Unlock()
		l.answer(w.conn, guestproto.BrowserResult{Message: msgBrowserShutdown})
		return
	}
	wait := max(min(browserMaxWait, time.Until(w.deadline)), 0)
	w.timer = time.AfterFunc(wait, func() { l.expire(w) })
	if front {
		l.waiting = slices.Insert(l.waiting, 0, w)
	} else {
		l.waiting = append(l.waiting, w)
	}
	close(l.wake)
	l.wake = make(chan struct{})
	l.mu.Unlock()
}

// requeue puts a URL that an accept call took back at the start of the
// queue.
func (l *browserListener) requeue(w *browserWaiting) {
	l.mu.Lock()
	l.pending++
	l.mu.Unlock()
	// Use a new item, so that the timer of the old item cannot remove it.
	l.push(&browserWaiting{conn: w.conn, open: w.open, term: w.term, deadline: w.deadline}, true)
}

// take removes the first URL from the queue and returns it. It waits
// until a URL comes. It returns nil when cancel gives a value, when quit
// is closed, or when the listener closes.
func (l *browserListener) take(cancel <-chan streamRead, quit <-chan struct{}) *browserWaiting {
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
			l.pending--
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

// expire answers the shim of w when w is still in the queue after its
// wait.
func (l *browserListener) expire(w *browserWaiting) {
	l.mu.Lock()
	i := slices.Index(l.waiting, w)
	if i < 0 {
		l.mu.Unlock()
		return
	}
	l.waiting = slices.Delete(l.waiting, i, i+1)
	l.pending--
	l.mu.Unlock()
	l.expired.printf(l.log, "BROWSER socket: no accept call of the daemon took a URL in time")
	l.reply(w, guestproto.BrowserResult{Message: msgBrowserNotTaken})
}

// reply answers the shim of w. When the host did not open the URL, it also
// writes the message to the terminal of the program.
func (l *browserListener) reply(w *browserWaiting, res guestproto.BrowserResult) {
	l.answer(w.conn, res)
	if msg := cleanShimMessage(res.Message); !res.Opened && msg != "" && l.notice != nil {
		l.notice(w.term, msg)
	}
}

// answer writes res to the shim as one JSON line, and closes the
// connection.
func (l *browserListener) answer(c *net.UnixConn, res guestproto.BrowserResult) {
	defer c.Close()
	b, err := json.Marshal(res)
	if err != nil {
		return
	}
	_ = c.SetWriteDeadline(time.Now().Add(browserReplyWait))
	_, _ = c.Write(append(b, '\n'))
}

// close stops the listener and answers the shims in the queue.
func (l *browserListener) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	waiting := l.waiting
	l.waiting = nil
	l.pending -= len(waiting)
	close(l.wake)
	l.mu.Unlock()
	_ = l.ln.Close()
	for _, w := range waiting {
		w.timer.Stop()
		l.answer(w.conn, guestproto.BrowserResult{Message: msgBrowserShutdown})
	}
}

// errLineTooLong is the error of readLine for a line of more than max
// bytes.
var errLineTooLong = errors.New("the line is too long")

// readLine reads one line of at most max bytes, with no end of line, from
// r. It reads in small parts and ignores the data after the end of line.
// The end of the data before a line gives io.EOF, and the end of the data
// in a line gives io.ErrUnexpectedEOF.
func readLine(r io.Reader, max int) ([]byte, error) {
	var buf []byte
	part := make([]byte, 512)
	for {
		n, err := r.Read(part)
		buf = append(buf, part[:n]...)
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			if i > max {
				return nil, errLineTooLong
			}
			return buf[:i], nil
		}
		if len(buf) > max {
			return nil, errLineTooLong
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(buf) == 0 {
					return nil, io.EOF
				}
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}
}

// readShimLine reads the URL line of a shim connection and checks the URL
// with guestproto.CheckBrowserURL. The data comes from a guest program and
// is untrusted. The errors do not quote the data.
func readShimLine(r io.Reader) (string, error) {
	line, err := readLine(r, guestproto.MaxBrowserURL)
	switch {
	case errors.Is(err, errLineTooLong):
		return "", fmt.Errorf("the URL is longer than %d bytes", guestproto.MaxBrowserURL)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "", errors.New("the shim sent no complete URL line")
	case isTimeout(err):
		return "", errors.New("the shim sent no URL in time")
	case err != nil:
		return "", errors.New("the shim connection failed")
	}
	u := string(line)
	if err := guestproto.CheckBrowserURL(u); err != nil {
		return "", err
	}
	return u, nil
}

// sentence returns the text of err as a sentence: with a capital letter at
// the start and a full stop at the end.
func sentence(err error) string {
	s := err.Error()
	if s == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[size:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// shimOptions are the settings of the shim. Tests change them.
type shimOptions struct {
	socket string
	stdout io.Writer
	stderr io.Writer
	wait   time.Duration
}

const shimUsage = `Usage: sandpit-browser URL

sandpit-browser asks Sandpit to open the URL in a browser on the host.
Sandpit opens the URL only when the network policy of the sandbox allows it.
When the host does not open the URL, sandpit-browser writes the URL, and you
can open it yourself.
`

// BrowserShim runs sandpit-init as the BROWSER shim, guestproto.BrowserShim,
// and returns the exit code: 0 when the host opened the URL, 1 when it did
// not, and 2 for a usage error.
func BrowserShim(args []string) int {
	return runShim(shimOptions{
		socket: guestproto.BrowserSocket,
		stdout: os.Stdout,
		stderr: os.Stderr,
		wait:   shimWait,
	}, args)
}

func runShim(o shimOptions, args []string) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, _ = io.WriteString(o.stdout, shimUsage)
		return 0
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) != 1 {
		_, _ = io.WriteString(o.stderr, shimUsage)
		return 2
	}
	u := args[0]
	if err := guestproto.CheckBrowserURL(u); err != nil {
		// The URL can hold terminal control characters, so the shim does
		// not write it.
		fmt.Fprintf(o.stderr, "%s: %s\n", shimName, sentence(err))
		return 1
	}
	res, err := askBrowser(o, u)
	var msg string
	switch {
	case err != nil:
		msg = sentence(err)
	case res.Opened:
		return 0
	default:
		msg = cleanShimMessage(res.Message)
	}
	if msg == "" {
		msg = "Sandpit did not open the URL."
	}
	fmt.Fprintf(o.stderr, "%s: %s\n%s\n", shimName, msg, u)
	return 1
}

// askBrowser sends the URL u to the guest agent and returns its answer.
func askBrowser(o shimOptions, u string) (guestproto.BrowserResult, error) {
	deadline := time.Now().Add(o.wait)
	c, err := net.DialTimeout("unix", o.socket, min(o.wait, 10*time.Second))
	if err != nil {
		return guestproto.BrowserResult{}, fmt.Errorf("cannot connect to Sandpit at %s", o.socket)
	}
	defer c.Close()
	_ = c.SetDeadline(deadline)
	return shimExchange(c, u, o.wait)
}

// shimExchange writes the URL u as one line to the connection c of the
// guest agent, and reads the answer line. wait is the time limit of c, for
// the error text.
func shimExchange(c net.Conn, u string, wait time.Duration) (guestproto.BrowserResult, error) {
	if _, err := io.WriteString(c, u+"\n"); err != nil {
		// The guest agent can answer and close the connection before it
		// reads the URL, for example when its queue is full. The answer
		// is then still in the connection, so read it.
		if line, rerr := readLine(c, maxShimReply); rerr == nil {
			if res, perr := parseShimReply(line); perr == nil {
				return res, nil
			}
		}
		return guestproto.BrowserResult{}, errors.New("cannot send the URL to Sandpit")
	}
	line, err := readLine(c, maxShimReply)
	switch {
	case isTimeout(err):
		return guestproto.BrowserResult{}, fmt.Errorf("Sandpit did not answer in %v", wait)
	case err != nil:
		return guestproto.BrowserResult{}, errors.New("Sandpit ended the connection with no answer")
	}
	return parseShimReply(line)
}

// parseShimReply parses the answer line of the guest agent: a JSON object
// with the fields of guestproto.BrowserResult.
func parseShimReply(line []byte) (guestproto.BrowserResult, error) {
	var raw map[string]json.RawMessage
	var res guestproto.BrowserResult
	if json.Unmarshal(line, &raw) != nil || raw == nil || json.Unmarshal(line, &res) != nil {
		return guestproto.BrowserResult{}, errors.New("Sandpit sent an answer that is not valid")
	}
	return res, nil
}

// cleanShimMessage changes the control characters, the bidi controls and
// the line and paragraph separators in a message to "?", and cuts the
// message to guestproto.MaxBrowserMessage bytes, so that the shim can
// write it to a terminal.
func cleanShimMessage(s string) string {
	s = strings.ToValidUTF8(s, "?")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r) {
			return '?'
		}
		return r
	}, s)
	for len(s) > guestproto.MaxBrowserMessage {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return strings.TrimSpace(s)
}
