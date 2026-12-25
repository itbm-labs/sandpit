package connpass

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// startRelay starts a Relay for a new Unix listener and returns the path of
// the listener, the Listener of the other end, and the result of Relay.
func startRelay(t *testing.T) (string, *Listener, *net.UnixConn, net.Listener, <-chan error) {
	t.Helper()
	dir, err := os.MkdirTemp("", "connpass")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	relay, f, err := Pair()
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Dup(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	l, err := NewListener(fd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close(); relay.Close(); l.Close() })
	done := make(chan error, 1)
	go func() { done <- Relay(ln, relay, func(err error) { t.Logf("relay: %v", err) }) }()
	return path, l, relay, ln, done
}

func waitDone(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Relay: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("Relay did not return")
	}
}

func TestRelay(t *testing.T) {
	path, l, _, ln, done := startRelay(t)
	// Connections before the first Accept wait, and keep their order.
	var clients []net.Conn
	for i := range 3 {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err := c.Write([]byte{'a' + byte(i), '\n'}); err != nil {
			t.Fatal(err)
		}
		clients = append(clients, c)
	}
	for i, c := range clients {
		s, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(s).ReadString('\n')
		if err != nil || line != string([]byte{'a' + byte(i), '\n'}) {
			t.Fatalf("connection %d read %q, %v", i, line, err)
		}
		if _, err := io.WriteString(s, "answer"); err != nil {
			t.Fatal(err)
		}
		// The relay keeps no copy: a close of the accepted side ends the
		// connection.
		s.Close()
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		if data, err := io.ReadAll(c); err != nil || string(data) != "answer" {
			t.Fatalf("client %d read %q, %v", i, data, err)
		}
	}
	ln.Close()
	waitDone(t, done)
}

// A closed listener gives net.ErrClosed, which ends an accept loop.
func TestListenerClose(t *testing.T) {
	_, l, _, _, _ := startRelay(t)
	got := make(chan error, 1)
	go func() { _, err := l.Accept(); got <- err }()
	time.Sleep(20 * time.Millisecond)
	l.Close()
	select {
	case err := <-got:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("Accept: %v, want net.ErrClosed", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Accept did not return")
	}
	if err := l.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

// When the relay end closes, Accept gives net.ErrClosed too.
func TestListenerRelayGone(t *testing.T) {
	_, l, relay, _, _ := startRelay(t)
	relay.Close()
	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept: %v, want net.ErrClosed", err)
	}
}

// When the other process is gone, Relay ends at the next connection.
func TestRelayListenerGone(t *testing.T) {
	path, l, _, _, done := startRelay(t)
	l.Close()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	waitDone(t, done)
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Error("the connection is still open")
	}
}

// A message with no descriptor, or with more than one, gives no connection
// and does not stop the listener.
func TestListenerBadMessages(t *testing.T) {
	relay, f, err := Pair()
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	fd, err := unix.Dup(int(f.Fd()))
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	l, err := NewListener(fd)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, rights := range [][]byte{nil, unix.UnixRights(p[0], p[1]), unix.UnixRights(p[0])} {
		if _, _, err := relay.WriteMsgUnix([]byte{0}, rights, nil); err != nil {
			t.Fatal(err)
		}
	}
	unix.Close(p[0])
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	// All copies are closed now, so the other end reads the end of the
	// data.
	if err := unix.SetsockoptTimeval(p[1], unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 10}); err != nil {
		t.Fatal(err)
	}
	if n, err := unix.Read(p[1], make([]byte, 1)); n != 0 || err != nil {
		t.Errorf("read after the close: %d, %v; a copy of the connection is still open", n, err)
	}
	unix.Close(p[1])
}

func TestNewListenerErrors(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	fd, err := unix.Dup(int(r.Fd()))
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewListener(fd); err == nil {
		t.Error("a pipe is a listener")
	}
}
