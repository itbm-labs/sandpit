package helperkit

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/hosttest"
)

const testID = "0123456789ab"

func TestOptionsCheck(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "helper.sock")
	good := Options{Socket: sock, SandboxID: testID, Backend: "fakevm", Link: LinkStream}
	if err := good.check(); err != nil {
		t.Fatalf("good options: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(o *Options)
	}{
		{"no socket", func(o *Options) { o.Socket = "" }},
		{"relative socket", func(o *Options) { o.Socket = "helper.sock" }},
		{"bad ID", func(o *Options) { o.SandboxID = "0123456789AB" }},
		{"short ID", func(o *Options) { o.SandboxID = "abc" }},
		{"no backend", func(o *Options) { o.Backend = "" }},
		{"bad backend", func(o *Options) { o.Backend = "Fake VM" }},
		{"backend starts with digit", func(o *Options) { o.Backend = "1vm" }},
		{"long backend", func(o *Options) { o.Backend = "a234567890123456789012345678901234" }},
		{"no link", func(o *Options) { o.Link = 0 }},
		{"unknown link", func(o *Options) { o.Link = 99 }},
		{"negative MTU", func(o *Options) { o.MTU = -1 }},
		{"dgram without FD", func(o *Options) { o.Link, o.FD = LinkDgram, -1 }},
		{"tap with Conn", func(o *Options) { o.Link, o.FD, o.Conn = LinkTAP, 3, &net.TCPConn{} }},
	} {
		o := good
		tc.edit(&o)
		if err := o.check(); err == nil {
			t.Errorf("%s: check takes %+v", tc.name, o)
		}
	}
}

// closeConn records Close.
type closeConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *closeConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func TestNewClosesConnOnError(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	c := &closeConn{Conn: a}
	if _, err := New(Options{Socket: "relative", SandboxID: testID, Backend: "x", Link: LinkStream, Conn: c}); err == nil {
		t.Fatal("New takes a relative socket path")
	}
	if !c.closed.Load() {
		t.Error("New did not close Conn after an error")
	}
	c = &closeConn{Conn: a}
	if _, err := New(Options{Socket: "/x/helper.sock", SandboxID: testID, Backend: "x", Link: LinkStream, Conn: c, MTU: 9000}); err == nil {
		t.Fatal("New takes an MTU above the limit of the stream link")
	}
	if !c.closed.Load() {
		t.Error("New did not close Conn after an error of the stack")
	}
}

func TestStopTimeout(t *testing.T) {
	for _, tc := range []struct {
		ms   int
		want time.Duration
	}{
		{0, DefaultStopTimeout},
		{-5, DefaultStopTimeout},
		{1500, 1500 * time.Millisecond},
		{int(MaxStopTimeout/time.Millisecond) + 1, MaxStopTimeout},
		{1 << 62, MaxStopTimeout},
	} {
		if got := StopTimeout(tc.ms); got != tc.want {
			t.Errorf("StopTimeout(%d) = %v, want %v", tc.ms, got, tc.want)
		}
	}
}

func TestGuestNetwork(t *testing.T) {
	n := GuestNetwork()
	if n.Guest.String() != "192.168.127.2/30" || n.Gateway.String() != "192.168.127.1" || n.MTU != 1500 || n.GatewayMAC == "" {
		t.Errorf("GuestNetwork = %+v", n)
	}
	if !n.Guest.Contains(n.Gateway) {
		t.Error("the gateway is not on the guest network")
	}
}

// runHelper starts a helper on a socket in a temporary folder and returns
// it with the socket path and the result channel of Run.
func runHelper(t *testing.T, o Options) (*Helper, string, <-chan error, context.CancelFunc) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the test uses Unix socket paths")
	}
	// A short folder: the limit of a socket path is about 100 bytes.
	dir, err := os.MkdirTemp("", "hk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	o.Socket = filepath.Join(dir, "helper.sock")
	if o.SandboxID == "" {
		o.SandboxID = testID
	}
	if o.Backend == "" {
		o.Backend = "fakevm"
	}
	if o.Link == 0 {
		o.Link = LinkStream
	}
	h, err := New(o)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		done <- h.Run(ctx)
		close(finished)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(30 * time.Second):
			t.Error("Run did not return")
		}
	})
	waitSocket(t, o.Socket)
	return h, o.Socket, done, cancel
}

func waitSocket(t *testing.T, p string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().Type() == os.ModeSocket {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the helper does not listen on %s", p)
}

// connect connects to the helper as the daemon does. The socket file comes
// with bind, before listen, so the first dials can be refused.
func connect(t *testing.T, sock string) (*helperproto.Session, helperproto.Hello) {
	t.Helper()
	conn := dialRetry(t, sock)
	sess, hello, err := helperproto.Client(conn)
	if err != nil {
		conn.Close()
		t.Fatalf("handshake: %v", err)
	}
	t.Cleanup(func() { sess.Close() })
	return sess, hello
}

func TestHelperProtocol(t *testing.T) {
	started := time.Unix(1700000000, 0)
	var shutdownDeadline atomic.Int64
	o := Options{
		VM: true,
		Status: func() Guest {
			return Guest{State: StateRunning, PID: 4242, StartedAt: started}
		},
		Usage: func() Usage {
			return Usage{MemoryBytes: 1 << 20, MemorySource: MemorySourceRSS, CPUNanos: 99, CPUSource: "made-up"}
		},
		Shutdown: func(ctx context.Context) error {
			if d, ok := ctx.Deadline(); ok {
				shutdownDeadline.Store(int64(time.Until(d)))
			}
			return nil
		},
	}
	_, sock, done, _ := runHelper(t, o)

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(sock)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("the socket has mode %v; only the user may use it", perm)
		}
	}

	sess, hello := connect(t, sock)
	if hello.Version != helperproto.Version || hello.SandboxID != testID || hello.Backend != "fakevm" || hello.HelperPID != os.Getpid() || hello.GuestPID != 4242 {
		t.Errorf("hello = %+v", hello)
	}
	if !slices.Contains(hello.Features, helperproto.FeatureVM) || !slices.Contains(hello.Features, helperproto.FeatureHalfClose) {
		t.Errorf("hello features = %v", hello.Features)
	}

	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpStatus})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !resp.OK || resp.State != "running" || resp.GuestPID != 4242 || resp.StartedAt != started.Unix() {
		t.Errorf("status = %+v", resp)
	}
	resp, err = sess.Control(helperproto.ControlRequest{Op: helperproto.OpStats})
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if !resp.OK || resp.MemoryBytes != 1<<20 || resp.MemorySource != MemorySourceRSS || resp.CPUNanos != 0 || resp.CPUSource != "" {
		t.Errorf("stats = %+v; a value with an unknown source must not go to the daemon", resp)
	}
	// Session.Control turns an answer that is not OK into an error.
	if resp, err = sess.Control(helperproto.ControlRequest{Op: "reboot"}); err == nil || resp.OK {
		t.Errorf("unknown operation = %+v, %v", resp, err)
	}

	// A new session replaces the old one.
	sess2, _ := connect(t, sock)
	select {
	case <-sess.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the old session did not end")
	}

	resp, err = sess2.Control(helperproto.ControlRequest{Op: helperproto.OpShutdown, TimeoutMS: 2000})
	if err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if !resp.OK || resp.State != "stopped" {
		t.Errorf("shutdown = %+v", resp)
	}
	if d := time.Duration(shutdownDeadline.Load()); d <= 0 || d > 2*time.Second {
		t.Errorf("Shutdown got a context with %v left, want at most 2s", d)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run after shutdown = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after shutdown")
	}
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket is still there after Run: %v", err)
	}
}

func TestHelperDefaults(t *testing.T) {
	h, sock, done, cancel := runHelper(t, Options{})
	sess, hello := connect(t, sock)
	if hello.GuestPID != 0 || slices.Contains(hello.Features, helperproto.FeatureVM) {
		t.Errorf("hello = %+v", hello)
	}
	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpStatus})
	if err != nil || !resp.OK || resp.State != "running" || resp.StartedAt == 0 {
		t.Errorf("status = %+v, %v", resp, err)
	}
	resp, err = sess.Control(helperproto.ControlRequest{Op: helperproto.OpStats})
	if err != nil || !resp.OK || resp.MemoryBytes != 0 || resp.CPUNanos != 0 {
		t.Errorf("stats = %+v, %v", resp, err)
	}
	if s := h.Stats(); s != (Stats{}) {
		t.Errorf("Stats of an idle stack = %+v", s)
	}
	if err := h.Run(context.Background()); err == nil {
		t.Error("a second Run works")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run after cancel = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	select {
	case <-sess.Done():
	case <-time.After(10 * time.Second):
		t.Error("the session did not end with Run")
	}
	a, b := net.Pipe()
	defer b.Close()
	if err := h.AttachConn(a); err == nil {
		t.Error("AttachConn works after Run returned")
	}
}

func TestHelperShutdownFails(t *testing.T) {
	_, sock, done, cancel := runHelper(t, Options{
		Status: func() Guest { return Guest{State: "weird", PID: -3} },
		Shutdown: func(ctx context.Context) error {
			<-ctx.Done()
			return errors.New("still running")
		},
	})
	sess, hello := connect(t, sock)
	if hello.GuestPID != 0 {
		t.Errorf("hello has the bad guest PID %d", hello.GuestPID)
	}
	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpStatus})
	if err != nil || resp.State != "running" || resp.GuestPID != 0 {
		t.Errorf("status with a bad state = %+v, %v", resp, err)
	}
	resp, err = sess.Control(helperproto.ControlRequest{Op: helperproto.OpShutdown, TimeoutMS: 50})
	if err == nil || resp.OK || resp.Error != "the guest did not stop" {
		t.Errorf("shutdown that fails = %+v, %v", resp, err)
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned after a failed shutdown: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

func TestHelperSocketFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test uses Unix socket paths")
	}
	dir, err := os.MkdirTemp("", "hk")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "helper.sock")

	// A regular file at the socket path stays.
	if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := New(Options{Socket: p, SandboxID: testID, Backend: "x", Link: LinkStream})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Run(context.Background()); err == nil {
		t.Fatal("Run replaced a regular file")
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "data" {
		t.Errorf("the file changed: %q, %v", b, err)
	}
	os.Remove(p)

	// An old socket goes away.
	old, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	old.(*net.UnixListener).SetUnlinkOnClose(false)
	old.Close()
	h, err = New(Options{Socket: p, SandboxID: testID, Backend: "x", Link: LinkStream})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	conn := dialRetry(t, p)
	conn.Close()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

func dialRetry(t *testing.T, p string) net.Conn {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := net.Dial("unix", p)
		if err == nil {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("dial %s: %v", p, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAttachConn(t *testing.T) {
	h, err := New(Options{Socket: hosttest.Path("/x/helper.sock"), SandboxID: testID, Backend: "x", Link: LinkStream})
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer b.Close()
	if err := h.AttachConn(a); err != nil {
		t.Errorf("AttachConn on the stream link: %v", err)
	}
	if LinkStream.String() != "stream" || LinkDgram.String() != "dgram" || LinkTAP.String() != "tap" || Link(0).String() != "unknown" {
		t.Error("bad link names")
	}
}
