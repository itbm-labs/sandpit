package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// This file has the transport of an ssh:// host. For each HTTP connection,
// the client runs the ssh program of the system with the command "sandpit
// system dial-stdio" on the server. dial-stdio joins its stdin and stdout
// to the remote socket of the daemon. The client sends HTTP over the stdin
// and the stdout of ssh.

// defaultSSHCommand is the ssh program when WithSSHCommand is not set.
const defaultSSHCommand = "ssh"

// Limits of the SSH transport.
const (
	// maxSSHConns is the largest number of ssh processes of one client
	// without WithSSHConnections.
	maxSSHConns = 4
	// maxSSHIdle is the largest number of idle ssh connections.
	maxSSHIdle = 2
	// sshStderrTail is the size of the end of the stderr of ssh that the
	// client keeps for an error.
	sshStderrTail = 64 << 10
	// sshExitWait is how long the client waits for ssh to exit after the
	// end of its output, or after Close before it stops ssh.
	sshExitWait = 2 * time.Second
	// sshSlotWait limits the wait for a free ssh process.
	sshSlotWait = 30 * time.Second
	// maxSSHCommand limits the path of the ssh program.
	maxSSHCommand = 4096
	// maxSSHErrorLine limits the line of stderr in SSHError.Error.
	maxSSHErrorLine = 300
)

// WithSSHCommand sets the path of the ssh program for an ssh:// host, for
// example a wrapper or a test program. The value is one program, with no
// arguments: the client never splits it and never runs a shell. A name
// with no path separator is looked up in PATH. The default is "ssh". The
// variable SANDPIT_SSH_COMMAND does the same in NewFromEnv.
func WithSSHCommand(path string) Option { return func(c *Client) { c.sshCommand = path } }

// WithSSHConnections sets the largest number of ssh processes of the client
// that run at the same time for an ssh:// host. The default is 4. Each open
// connection to a port of a sandbox (DialPort), attach session and event stream
// uses one, so a program that forwards ports needs more. A value below 1 is the
// default.
func WithSSHConnections(n int) Option { return func(c *Client) { c.sshConns = n } }

// checkSSHCommand checks the path of the ssh program.
func checkSSHCommand(path string) error {
	if len(path) > maxSSHCommand {
		return errors.New("the path of the ssh program is too long")
	}
	for _, r := range path {
		if r < ' ' || r == 0x7f {
			return errors.New("the path of the ssh program has a control character")
		}
	}
	return nil
}

// SSHError tells that ssh stopped before the daemon answered: ssh cannot
// connect or log in to the server, or "sandpit system dial-stdio" failed on
// the server. An *UnreachableError wraps it.
type SSHError struct {
	// ExitCode is the exit code of ssh, or -1 when ssh did not exit with a
	// code. ssh exits with 255 when it cannot connect or log in.
	ExitCode int
	// Stderr is the end of the stderr of ssh (at most 64 KiB), with each
	// control character other than newline and tab changed to a space.
	Stderr string
}

func (e *SSHError) Error() string {
	msg := "ssh closed the connection"
	if e.ExitCode >= 0 {
		msg = fmt.Sprintf("ssh exited with code %d", e.ExitCode)
	}
	if line := lastLine(e.Stderr); line != "" {
		msg += ": " + cleanText(line, maxSSHErrorLine)
	}
	return msg
}

// Hint tells what to do for a known problem, or returns "".
func (e *SSHError) Hint() string {
	switch {
	case strings.Contains(e.Stderr, "Host key verification failed"):
		return "Connect to the server once with ssh, and check and accept its host key. Sandpit runs ssh with BatchMode=yes, so ssh cannot ask."
	case strings.Contains(e.Stderr, "Permission denied"):
		return "Add your SSH key to the SSH agent with ssh-add, or set the key for the server in ~/.ssh/config. Sandpit runs ssh with BatchMode=yes, so ssh cannot ask for a password."
	case strings.Contains(e.Stderr, "command not found"), strings.Contains(e.Stderr, "sandpit: not found"), e.ExitCode == 127:
		return "Install Sandpit on the server. Make sure that sandpit is in the PATH of a non-interactive SSH session."
	case strings.Contains(e.Stderr, "Could not resolve hostname"):
		return "Check the host name, or add the host to ~/.ssh/config."
	}
	return ""
}

// sshStartError tells that the client cannot start the ssh program.
type sshStartError struct{ err error }

func (e *sshStartError) Error() string { return "cannot start the ssh program: " + e.err.Error() }

func (e *sshStartError) Unwrap() error { return e.err }

// lastLine returns the last line of s that is not empty.
func lastLine(s string) string {
	s = strings.TrimRight(s, " \t\r\n")
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

// sshTransport is the transport of an ssh:// host. The address of each
// request does not matter: each connection is a new ssh process. At most conns
// run at a time, or maxSSHConns when conns is below 1.
func sshTransport(h daemonHost, command string, conns int) *http.Transport {
	if conns < 1 {
		conns = maxSSHConns
	}
	d := &sshDialer{
		command: command,
		args:    h.dialStdioArgs(),
		display: h.String(),
		slots:   make(chan struct{}, conns),
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.dial(ctx)
		},
		DisableCompression:  true,
		MaxIdleConns:        maxSSHIdle,
		MaxIdleConnsPerHost: maxSSHIdle,
		MaxConnsPerHost:     conns,
		IdleConnTimeout:     30 * time.Second,
		ForceAttemptHTTP2:   false,
	}
	d.closeIdle = tr.CloseIdleConnections
	return tr
}

// sshDialer starts the ssh processes of one client. slots holds one value
// for each ssh process that runs, so that at most cap(slots) run. The HTTP
// transport alone cannot count them: it stops to count a connection that a
// WebSocket takes over, and it keeps the connections for WebSockets apart
// from the other connections.
type sshDialer struct {
	command string
	args    []string
	display string
	slots   chan struct{}
	// closeIdle closes the idle connections of the transport.
	closeIdle func()
}

func (d *sshDialer) dial(ctx context.Context) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case d.slots <- struct{}{}:
	default:
		// Idle connections can hold the slots: close them, so that their
		// ssh processes stop, and wait for a free slot.
		if d.closeIdle != nil {
			d.closeIdle()
		}
		t := time.NewTimer(sshSlotWait)
		defer t.Stop()
		select {
		case d.slots <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.C:
			return nil, &UnreachableError{Socket: d.display, Err: fmt.Errorf("all %d ssh connections of the client are in use", cap(d.slots))}
		}
	}
	conn, err := startSSH(d.command, d.args, d.display, func() { <-d.slots })
	if err != nil {
		<-d.slots
		return nil, &UnreachableError{Socket: d.display, Err: err}
	}
	return conn, nil
}

// startSSH starts ssh with args, and returns a connection over its stdin
// and stdout. The pipes are *os.File values, so that deadlines work where
// the OS supports them. done runs once when ssh has exited.
func startSSH(command string, args []string, display string, done func()) (*cmdConn, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	stderr := &tailBuffer{max: sshStderrTail}
	cmd := exec.Command(command, args...)
	cmd.Stdin = inR
	cmd.Stdout = outW
	cmd.Stderr = stderr
	cmd.SysProcAttr = sshSysProcAttr()
	cmd.WaitDelay = sshExitWait
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{inR, inW, outR, outW} {
			f.Close()
		}
		return nil, &sshStartError{err: err}
	}
	// ssh has its own copies of these ends.
	inR.Close()
	outW.Close()
	c := &cmdConn{
		cmd:     cmd,
		stdin:   inW,
		stdout:  outR,
		stderr:  stderr,
		display: display,
		exited:  make(chan struct{}),
	}
	go func() {
		_ = cmd.Wait()
		close(c.exited)
		if done != nil {
			done()
		}
	}()
	return c, nil
}

// cmdConn is a net.Conn over the stdin and the stdout of an ssh process.
type cmdConn struct {
	cmd     *exec.Cmd
	stdin   *os.File
	stdout  *os.File
	stderr  *tailBuffer
	display string
	// exited is closed when cmd.Wait has returned. Then cmd.ProcessState
	// and stderr are complete.
	exited chan struct{}

	readAny   atomic.Bool
	closed    atomic.Bool
	closeOnce sync.Once
}

// Read reads the output of ssh. When the output ends before the daemon
// sent a byte, or when ssh exits with 255, Read returns an
// *UnreachableError that wraps an *SSHError.
func (c *cmdConn) Read(p []byte) (int, error) {
	n, err := c.stdout.Read(p)
	if n > 0 {
		c.readAny.Store(true)
	}
	if err == io.EOF && !c.closed.Load() {
		if e := c.exitError(!c.readAny.Load()); e != nil {
			return n, e
		}
	}
	return n, err
}

// Write writes to the stdin of ssh. When ssh has closed its stdin, Write
// returns an *UnreachableError that wraps an *SSHError.
func (c *cmdConn) Write(p []byte) (int, error) {
	n, err := c.stdin.Write(p)
	if err != nil && !c.closed.Load() && !errors.Is(err, os.ErrDeadlineExceeded) {
		if e := c.exitError(true); e != nil {
			return n, e
		}
	}
	return n, err
}

// exitError waits a short time for ssh to exit. It returns the error of ssh
// when early is true (the connection broke before the daemon answered) or
// when ssh exited with 255, and nil for a normal end.
func (c *cmdConn) exitError(early bool) error {
	t := time.NewTimer(sshExitWait)
	defer t.Stop()
	select {
	case <-c.exited:
	case <-t.C:
		if !early {
			return nil
		}
		return &UnreachableError{Socket: c.display, Err: &SSHError{ExitCode: -1, Stderr: cleanLines(c.stderr.String(), sshStderrTail)}}
	}
	code := c.cmd.ProcessState.ExitCode()
	if !early && code != 255 {
		return nil
	}
	return &UnreachableError{Socket: c.display, Err: &SSHError{ExitCode: code, Stderr: cleanLines(c.stderr.String(), sshStderrTail)}}
}

// Close closes the pipes. ssh then gets the end of its input and exits; if
// it does not exit within 2 seconds, Close stops it, and on Unix also the
// other processes of its process group. Close does not wait.
func (c *cmdConn) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		c.stdin.Close()
		c.stdout.Close()
		go func() {
			t := time.NewTimer(sshExitWait)
			defer t.Stop()
			select {
			case <-c.exited:
			case <-t.C:
				killSSH(c.cmd.Process)
			}
		}()
	})
	return nil
}

// LocalAddr implements net.Conn.
func (c *cmdConn) LocalAddr() net.Addr { return sshAddr("ssh") }

// RemoteAddr implements net.Conn. It is the host of the daemon.
func (c *cmdConn) RemoteAddr() net.Addr { return sshAddr(c.display) }

// SetDeadline implements net.Conn.
func (c *cmdConn) SetDeadline(t time.Time) error {
	return errors.Join(c.SetReadDeadline(t), c.SetWriteDeadline(t))
}

// SetReadDeadline implements net.Conn.
func (c *cmdConn) SetReadDeadline(t time.Time) error { return c.stdout.SetReadDeadline(t) }

// SetWriteDeadline implements net.Conn.
func (c *cmdConn) SetWriteDeadline(t time.Time) error { return c.stdin.SetWriteDeadline(t) }

// sshAddr is the address of a connection over ssh.
type sshAddr string

func (a sshAddr) Network() string { return "ssh" }
func (a sshAddr) String() string  { return string(a) }

// tailBuffer keeps the last max bytes that are written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(p)
	if n >= t.max {
		t.buf = append(t.buf[:0], p[n-t.max:]...)
		return n, nil
	}
	if over := len(t.buf) + n - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	t.buf = append(t.buf, p...)
	return n, nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
