//go:build unix

package helperkit

import (
	"context"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// socketPair returns the two ends of a Unix datagram socket pair.
func socketPair(t *testing.T) (int, int) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatalf("socketpair: %v", err)
	}
	t.Cleanup(func() {
		syscall.Close(fds[0])
		syscall.Close(fds[1])
	})
	return fds[0], fds[1]
}

func TestDgramLink(t *testing.T) {
	fd, _ := socketPair(t)
	h, sock, _, cancel := runHelper(t, Options{Link: LinkDgram, FD: fd})
	sess, _ := connect(t, sock)
	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpStats})
	if err != nil || !resp.OK {
		t.Errorf("stats on the datagram link = %+v, %v", resp, err)
	}
	a, b := net.Pipe()
	defer b.Close()
	if err := h.AttachConn(a); err == nil {
		t.Error("AttachConn works on the datagram link")
	}
	if err := h.AttachConn(nil); err == nil {
		t.Error("AttachConn takes no connection")
	}
	cancel()
	// The helper does not close the file descriptor.
	if _, err := syscall.Getsockname(fd); err != nil {
		t.Errorf("the link file descriptor is closed: %v", err)
	}
}

func TestTAPLink(t *testing.T) {
	fd, _ := socketPair(t)
	opts := Options{Socket: "/x/helper.sock", SandboxID: testID, Backend: "x", Link: LinkTAP, FD: fd}
	h, err := New(opts)
	if runtime.GOOS != "linux" {
		if err == nil {
			t.Fatal("the TAP link works on a system that is not Linux")
		}
		return
	}
	if err != nil {
		t.Fatalf("New with a datagram socket on the TAP link: %v", err)
	}
	// The fdbased link of the stack takes a datagram socket too, so the
	// stack starts without a TAP device.
	ctx, cancel := context.WithCancel(context.Background())
	dir, err := os.MkdirTemp("", "hk")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	h.opts.Socket = dir + "/helper.sock"
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	waitSocket(t, h.opts.Socket)
	cancel()
	if err := <-done; err != context.Canceled {
		t.Errorf("Run = %v", err)
	}
}
