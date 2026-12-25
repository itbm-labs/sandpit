// Package connpass gives the connections of a listener to another process.
//
// The two processes have a pair of connected Unix sockets. One process
// accepts the connections and sends each one, as a file descriptor, over
// the pair (Relay). The other process gets them from a net.Listener
// (Listener).
//
// On the gVisor backend, sandpit-vmm uses it for the guest agent: the
// helper listens on the agent socket on the host, and sandpit-init in the
// guest gets each connection. Thus the guest makes no socket file on the
// host, and runsc needs no --host-uds flag. With --host-uds=create, each
// Unix socket that a guest program makes is a socket file on the host, with
// these problems:
//
//   - The gofer of runsc binds the socket with its full path in the mount
//     (BindAt in runsc/gofer/fs/lisafs.go, issue 1003 of gVisor). A path of
//     108 bytes or more gives EINVAL, also when the path that the program
//     uses is short. The path of a container file below /var/lib/docker has
//     about 90 bytes more than the path in the container, so PostgreSQL
//     and MariaDB did not start.
//   - Host programs can see and connect to the sockets of the guest, for
//     example in the workspace.
//
// Without the flag, gVisor keeps the sockets of the guest in its memory,
// with no limit on the full path.
package connpass

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// maxFDs is the number of file descriptors that a Listener reads from one
// message. A message has exactly one; the listener closes the others.
const maxFDs = 4

// retryWait is the wait after an error that can go away, for example too
// many open files.
const retryWait = 100 * time.Millisecond

// Pair makes a pair of connected sockets. relay is for Relay in this
// process. The other process gets listener, and gives its descriptor to
// NewListener. The caller closes both.
func Pair() (relay *net.UnixConn, listener *os.File, err error) {
	// A sequenced packet socket keeps the messages apart, and tells the
	// reader when the other end closes.
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("make a socket pair: %w", err)
	}
	relay, err = unixConn(fds[0])
	if err != nil {
		_ = unix.Close(fds[1])
		return nil, nil, err
	}
	return relay, os.NewFile(uintptr(fds[1]), "connections"), nil
}

// Relay accepts the connections of ln and sends each one over to. It
// returns nil when ln is closed or when the other process has closed its
// end. While the other process does not read, Relay stops accepting at a
// limit of the kernel, and new connections wait in the backlog of ln.
// logf gets the errors that do not stop Relay.
func Relay(ln net.Listener, to *net.UnixConn, logf func(error)) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			logf(fmt.Errorf("accept: %w", err))
			time.Sleep(retryWait)
			continue
		}
		err = send(to, c)
		c.Close()
		switch {
		case err == nil:
		case errors.Is(err, net.ErrClosed), errors.Is(err, unix.EPIPE), errors.Is(err, unix.ECONNRESET):
			return nil
		default:
			logf(err)
		}
	}
}

// send sends a copy of the connection c over to.
func send(to *net.UnixConn, c net.Conn) error {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return fmt.Errorf("a connection of type %T has no file descriptor", c)
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return err
	}
	var werr error
	if err := rc.Control(func(fd uintptr) {
		_, _, werr = to.WriteMsgUnix([]byte{0}, unix.UnixRights(int(fd)), nil)
	}); err != nil {
		return err
	}
	if werr != nil {
		return fmt.Errorf("send a connection: %w", werr)
	}
	return nil
}

// Listener is a net.Listener for the connections that Relay sends from
// another process.
type Listener struct {
	from      *net.UnixConn
	closeOnce sync.Once
	closeErr  error
}

// NewListener returns the listener of the socket fd. It closes fd: the
// listener has its own copy, which a new program does not inherit.
func NewListener(fd int) (*Listener, error) {
	unix.CloseOnExec(fd)
	from, err := unixConn(fd)
	if err != nil {
		return nil, err
	}
	return &Listener{from: from}, nil
}

// Accept returns the next connection. When this listener or the other end
// is closed, the error is net.ErrClosed.
func (l *Listener) Accept() (net.Conn, error) {
	buf := make([]byte, 1)
	oob := make([]byte, unix.CmsgSpace(maxFDs*4))
	for {
		// The net package reads with MSG_CMSG_CLOEXEC.
		n, oobn, _, _, err := l.from.ReadMsgUnix(buf, oob)
		if errors.Is(err, io.EOF) || err == nil && n == 0 && oobn == 0 {
			return nil, &net.OpError{Op: "accept", Net: "unix", Err: net.ErrClosed}
		}
		if err != nil {
			return nil, err
		}
		fds := parseRights(oob[:oobn])
		if len(fds) != 1 {
			for _, fd := range fds {
				_ = unix.Close(fd)
			}
			continue
		}
		return unixConn(fds[0])
	}
}

// Close closes the listener. An Accept that waits returns net.ErrClosed.
func (l *Listener) Close() error {
	l.closeOnce.Do(func() { l.closeErr = l.from.Close() })
	return l.closeErr
}

// Addr returns the address of the socket, which has no name.
func (l *Listener) Addr() net.Addr { return l.from.LocalAddr() }

// parseRights returns the file descriptors in the control messages of oob.
func parseRights(oob []byte) []int {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil
	}
	var out []int
	for i := range msgs {
		if fds, err := unix.ParseUnixRights(&msgs[i]); err == nil {
			out = append(out, fds...)
		}
	}
	return out
}

// unixConn returns the Unix connection of fd, and closes fd.
func unixConn(fd int) (*net.UnixConn, error) {
	f := os.NewFile(uintptr(fd), "connection")
	if f == nil {
		return nil, fmt.Errorf("%d is not a file descriptor", fd)
	}
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, fmt.Errorf("use the file descriptor %d as a connection: %w", fd, err)
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, fmt.Errorf("the file descriptor %d is not a Unix socket", fd)
	}
	return uc, nil
}
