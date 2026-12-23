package neterr

import (
	"net"
	"os"
	"syscall"
	"testing"
)

func TestIs(t *testing.T) {
	wrap := func(e syscall.Errno) error {
		return &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", e)}
	}
	for _, tt := range []struct {
		name   string
		goos   string
		err    error
		errnos []syscall.Errno
		want   bool
	}{
		{"POSIX error on Linux", "linux", wrap(syscall.EADDRINUSE), []syscall.Errno{syscall.EADDRINUSE}, true},
		{"POSIX error on Windows", "windows", wrap(syscall.EADDRINUSE), []syscall.Errno{syscall.EADDRINUSE}, true},
		{"Winsock error on Windows", "windows", wrap(10048), []syscall.Errno{syscall.EADDRINUSE}, true},
		{"second of two errors", "windows", wrap(10054), []syscall.Errno{syscall.EPIPE, syscall.ECONNRESET}, true},
		{"closed pipe on Windows", "windows", wrap(232), []syscall.Errno{syscall.EPIPE}, true},
		{"Winsock number on Linux", "linux", wrap(10048), []syscall.Errno{syscall.EADDRINUSE}, false},
		{"another Winsock error", "windows", wrap(10061), []syscall.Errno{syscall.EADDRINUSE}, false},
		{"no error number", "windows", net.ErrClosed, []syscall.Errno{syscall.EADDRINUSE, syscall.EPIPE}, false},
		{"no error", "windows", nil, []syscall.Errno{syscall.EADDRINUSE}, false},
	} {
		if got := is(tt.goos, tt.err, tt.errnos); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestRealErrors checks the errors that this system really gives.
func TestRealErrors(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().String()
	if l2, err := net.Listen("tcp4", addr); err == nil {
		l2.Close()
		t.Error("a second listener on the same address")
	} else if !Is(err, syscall.EADDRINUSE) {
		t.Errorf("address in use: %v", err)
	}
	// 192.0.2.0/24 is for documentation: no host has it.
	if l2, err := net.Listen("tcp4", "192.0.2.9:0"); err == nil {
		l2.Close()
		t.Error("a listener on an address that the host does not have")
	} else if !Is(err, syscall.EADDRNOTAVAIL) {
		t.Errorf("address of another host: %v", err)
	}
	ln.Close()
	if c, err := net.Dial("tcp4", addr); err == nil {
		c.Close()
		t.Error("a connection to a closed port")
	} else if !Is(err, syscall.ECONNREFUSED) {
		t.Errorf("closed port: %v", err)
	}
}
