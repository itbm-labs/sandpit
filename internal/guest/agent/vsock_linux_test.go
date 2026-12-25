package agent

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// checkListener accepts one connection from dial, checks an echo with a
// deadline, and checks that Close stops a waiting Accept with
// net.ErrClosed, as acceptLoop needs.
func checkListener(t *testing.T, ln net.Listener, dial func() (net.Conn, error)) {
	t.Helper()
	type result struct {
		c   net.Conn
		err error
	}
	acc := make(chan result, 1)
	go func() {
		c, err := ln.Accept()
		acc <- result{c, err}
	}()
	cli, err := dial()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer cli.Close()
	r := <-acc
	if r.err != nil {
		t.Fatalf("accept: %v", r.err)
	}
	srv := r.c
	if srv.LocalAddr() == nil || srv.RemoteAddr() == nil || srv.LocalAddr().Network() == "" {
		t.Fatalf("addresses %v %v", srv.LocalAddr(), srv.RemoteAddr())
	}
	go func() {
		_, _ = io.Copy(srv, srv)
		srv.Close()
	}()
	if _, err := cli.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	_ = cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(cli, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q, %v", buf, err)
	}
	// A deadline works on an accepted connection.
	_ = srv.SetReadDeadline(time.Now().Add(-time.Second))

	go func() {
		_, err := ln.Accept()
		acc <- result{nil, err}
	}()
	waittest.Blocked(t, 1, "agent.(*fdListener).Accept")
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-acc:
		if !errors.Is(r.err, net.ErrClosed) {
			t.Fatalf("accept after close: %v, want net.ErrClosed", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not stop Accept")
	}
}

// The listener works with a stream socket of another family too.
func TestFDListenerUnix(t *testing.T) {
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "s.sock")
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: p}); err != nil {
		t.Fatal(err)
	}
	if err := unix.Listen(fd, 8); err != nil {
		t.Fatal(err)
	}
	ln, err := newFDListener(fd, "unix")
	if err != nil {
		t.Fatal(err)
	}
	if ln.Addr().String() != p {
		t.Fatalf("address %q", ln.Addr())
	}
	checkListener(t, ln, func() (net.Conn, error) { return net.Dial("unix", p) })
}

// listenVsock listens on a vsock port. The test connects through the vsock
// loopback transport of the host, when the host has it.
func TestListenVsock(t *testing.T) {
	var ln net.Listener
	var port uint32
	for p := uint32(41000); p < 41100; p++ {
		var err error
		ln, err = listenVsock(p)
		if err == nil {
			port = p
			break
		}
		if !errors.Is(err, unix.EADDRINUSE) {
			t.Skipf("no vsock here: %v", err)
		}
	}
	if ln == nil {
		t.Skip("no free vsock port")
	}
	if a, ok := ln.Addr().(vsockAddr); !ok || a.port != port || a.Network() != "vsock" {
		t.Fatalf("address %#v", ln.Addr())
	}
	dial := func() (net.Conn, error) {
		fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		if err := unix.Connect(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_LOCAL, Port: port}); err != nil {
			_ = unix.Close(fd)
			return nil, err
		}
		if err := unix.SetNonblock(fd, true); err != nil {
			_ = unix.Close(fd)
			return nil, err
		}
		return newFDConn(fd, "vsock")
	}
	c, err := dial()
	if err != nil {
		ln.Close()
		t.Skipf("no vsock loopback here: %v", err)
	}
	// Accept the probe connection, then run the real check.
	if pc, err := ln.Accept(); err == nil {
		pc.Close()
	}
	c.Close()
	checkListener(t, ln, dial)
	if guestproto.VsockPort != 1024 {
		t.Fatalf("the agent port is %d", guestproto.VsockPort)
	}
}
