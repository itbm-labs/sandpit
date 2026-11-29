package agent

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// listenVsock listens on a vsock stream port for connections from any
// context ID. In a microVM, the VMM sends each connection of the daemon to
// the agent socket on the host to this port (guestproto.VsockPort).
func listenVsock(port uint32) (net.Listener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		_ = unix.Close(fd)
		return nil, os.NewSyscallError("bind", err)
	}
	if err := unix.Listen(fd, 128); err != nil {
		_ = unix.Close(fd)
		return nil, os.NewSyscallError("listen", err)
	}
	return newFDListener(fd, "vsock")
}

// fdListener is a net.Listener on a listening stream socket of any address
// family. The net package supports only some families, and vsock is not
// one of them. The socket is non-blocking, so that Accept uses the poller
// of the Go runtime and Close stops a waiting Accept.
type fdListener struct {
	f      *os.File
	rc     syscall.RawConn
	netw   string
	local  net.Addr
	closed atomic.Bool
}

// newFDListener takes a non-blocking listening socket. On an error, it
// closes the socket.
func newFDListener(fd int, netw string) (*fdListener, error) {
	local := sockAddr(netw, fd, unix.Getsockname)
	f := os.NewFile(uintptr(fd), netw+" listener")
	rc, err := f.SyscallConn()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &fdListener{f: f, rc: rc, netw: netw, local: local}, nil
}

// Accept waits for the next connection.
func (l *fdListener) Accept() (net.Conn, error) {
	var nfd int
	var aerr error
	err := l.rc.Read(func(fd uintptr) bool {
		for {
			nfd, _, aerr = unix.Accept4(int(fd), unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK)
			if aerr != unix.EINTR {
				break
			}
		}
		return aerr != unix.EAGAIN
	})
	if err == nil {
		err = aerr
	}
	if err != nil {
		// The raw connection of a closed os.File gives an error that the
		// os package does not export.
		if l.closed.Load() {
			err = net.ErrClosed
		}
		return nil, &net.OpError{Op: "accept", Net: l.netw, Addr: l.local, Err: err}
	}
	return newFDConn(nfd, l.netw)
}

// Close closes the listener. A waiting Accept returns net.ErrClosed.
func (l *fdListener) Close() error {
	l.closed.Store(true)
	return l.f.Close()
}

// Addr returns the local address.
func (l *fdListener) Addr() net.Addr { return l.local }

// fdConn is a net.Conn on a connected, non-blocking stream socket. The
// os.File gives it reads and writes through the poller, with deadlines.
type fdConn struct {
	f             *os.File
	local, remote net.Addr
}

func newFDConn(fd int, netw string) (*fdConn, error) {
	c := &fdConn{
		local:  sockAddr(netw, fd, unix.Getsockname),
		remote: sockAddr(netw, fd, unix.Getpeername),
	}
	c.f = os.NewFile(uintptr(fd), netw+" connection")
	if c.f == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("bad file descriptor %d", fd)
	}
	return c, nil
}

func (c *fdConn) Read(b []byte) (int, error)         { return c.f.Read(b) }
func (c *fdConn) Write(b []byte) (int, error)        { return c.f.Write(b) }
func (c *fdConn) Close() error                       { return c.f.Close() }
func (c *fdConn) LocalAddr() net.Addr                { return c.local }
func (c *fdConn) RemoteAddr() net.Addr               { return c.remote }
func (c *fdConn) SetDeadline(t time.Time) error      { return c.f.SetDeadline(t) }
func (c *fdConn) SetReadDeadline(t time.Time) error  { return c.f.SetReadDeadline(t) }
func (c *fdConn) SetWriteDeadline(t time.Time) error { return c.f.SetWriteDeadline(t) }

// vsockAddr is a vsock address: a context ID and a port.
type vsockAddr struct {
	cid, port uint32
}

func (a vsockAddr) Network() string { return "vsock" }
func (a vsockAddr) String() string {
	return strconv.FormatUint(uint64(a.cid), 10) + ":" + strconv.FormatUint(uint64(a.port), 10)
}

// otherAddr is an address of another family, for example a Unix socket in
// the tests.
type otherAddr struct{ netw, s string }

func (a otherAddr) Network() string { return a.netw }
func (a otherAddr) String() string  { return a.s }

// sockAddr returns the address that get gives for the socket, as a
// net.Addr. It never fails: an unknown address has an empty text.
func sockAddr(netw string, fd int, get func(int) (unix.Sockaddr, error)) net.Addr {
	sa, err := get(fd)
	if err != nil {
		return otherAddr{netw: netw}
	}
	switch sa := sa.(type) {
	case *unix.SockaddrVM:
		return vsockAddr{cid: sa.CID, port: sa.Port}
	case *unix.SockaddrUnix:
		return otherAddr{netw: netw, s: sa.Name}
	}
	return otherAddr{netw: netw}
}
