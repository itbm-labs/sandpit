package client

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

func newTestClient(t *testing.T) (*Client, *clienttest.Server) {
	t.Helper()
	srv := clienttest.New(t)
	c, err := New(srv.Host(), WithPollInterval(5*time.Millisecond, 20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	return c, srv
}

func TestSocketPath(t *testing.T) {
	tests := []struct {
		host    string
		want    string
		wantErr error
	}{
		{host: "unix:///run/x.sock", want: "/run/x.sock"},
		{host: "/run/y.sock", want: "/run/y.sock"},
		{host: "  /run/z.sock ", want: "/run/z.sock"},
		{host: "ssh://me@server", wantErr: errNoLocalSocket},
		{host: "tcp://server:2376", wantErr: errNoLocalSocket},
		{host: "foo://server", wantErr: ErrRemoteHost},
		{host: "server:22", wantErr: ErrRemoteHost},
		{host: "unix://relative", wantErr: errors.New("bad")},
	}
	for _, tt := range tests {
		got, err := SocketPath(tt.host)
		if tt.wantErr != nil {
			if err == nil {
				t.Errorf("SocketPath(%q) = %q, want an error", tt.host, got)
			} else if (tt.wantErr == ErrRemoteHost || tt.wantErr == errNoLocalSocket) && !errors.Is(err, tt.wantErr) {
				t.Errorf("SocketPath(%q) error = %v, want %v", tt.host, err, tt.wantErr)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("SocketPath(%q) = %q, %v; want %q", tt.host, got, err, tt.want)
		}
	}
	if got, want := localSocket(t, t.TempDir()); got != want {
		t.Errorf("default socket = %q, want %q", got, want)
	}
	if _, err := New("gopher://x"); !errors.Is(err, ErrRemoteHost) || !strings.Contains(err.Error(), "unknown daemon host scheme") {
		t.Errorf("New(gopher) error = %v", err)
	}
	// A value of an unknown form with an "@" can have a password: the
	// error leaves the value out.
	if _, err := New("http://me:hunter2@server"); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("New(http with a password) error = %v", err)
	}
}

// localSocket sets the runtime folder rt. It returns the socket that
// SocketPath gives for the local daemon, and the socket that it must give:
// sandpitd.sock in rt, or on Windows the named pipe of rt.
func localSocket(t *testing.T, rt string) (got, want string) {
	t.Helper()
	t.Setenv("SANDPIT_RUNTIME_DIR", rt)
	got, err := SocketPath("")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		return got, filepath.Join(rt, "sandpitd.sock")
	}
	p, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Socket(), paths.PipePrefix+"sandpitd-") {
		t.Fatalf("the socket %q is not a pipe of the daemon", p.Socket())
	}
	return got, p.Socket()
}

// The path of a socket file can have a drive on Windows. The daemon gives
// its address in the form unix://C:\path, so the client must accept it.
func TestSocketFile(t *testing.T) {
	for _, tt := range []struct {
		in, unix, windows string // "" means that the path is refused
	}{
		{"/run/x.sock", "/run/x.sock", "/run/x.sock"},
		{`C:\Users\me\d.sock`, "", `C:\Users\me\d.sock`},
		{"C:/Users/me/d.sock", "", `C:\Users\me\d.sock`},
		{"/c:/Users/me/d.sock", "/c:/Users/me/d.sock", `c:\Users\me\d.sock`},
		{"", "", ""},
		{"relative", "", ""},
		{`dir\d.sock`, "", ""},
		{"C:", "", ""},
		{"C:d.sock", "", ""},
		{"1:/d.sock", "", ""},
		{"CC:/d.sock", "", ""},
	} {
		if got, ok := socketFile(tt.in, false); ok != (tt.unix != "") || ok && got != tt.unix {
			t.Errorf("Unix: socketFile(%q) = %q, %v; want %q", tt.in, got, ok, tt.unix)
		}
		if got, ok := socketFile(tt.in, true); ok != (tt.windows != "") || ok && got != tt.windows {
			t.Errorf("Windows: socketFile(%q) = %q, %v; want %q", tt.in, got, ok, tt.windows)
		}
	}
	for _, h := range []string{`unix://C:\d.sock`, "unix://C:/d.sock", "unix:///C:/d.sock", `C:\d.sock`} {
		got, err := SocketPath(h)
		if runtime.GOOS == "windows" {
			if err != nil || got != `C:\d.sock` {
				t.Errorf("SocketPath(%q) = %q, %v", h, got, err)
			}
		} else if h != "unix:///C:/d.sock" && err == nil {
			t.Errorf("SocketPath(%q) = %q, want an error", h, got)
		}
	}
}

func TestNewHosts(t *testing.T) {
	tests := []struct {
		host, want string
		remote     bool
		socket     string
		base       string
	}{
		{host: "unix:///run/x.sock", want: "unix:///run/x.sock", socket: "/run/x.sock", base: "http://sandpitd"},
		{host: "ssh://server", want: "ssh://server", remote: true, base: "http://sandpitd"},
		{host: "ssh://me@server:2222/run/user/1000/sandpitd-remote.sock", want: "ssh://me@server:2222/run/user/1000/sandpitd-remote.sock", remote: true, base: "http://sandpitd"},
		{host: "ssh://me@[2001:db8::1]:22/", want: "ssh://me@[2001:db8::1]:22", remote: true, base: "http://sandpitd"},
		{host: "https://Server.example.com:443/", want: "https://Server.example.com", remote: true, base: "https://Server.example.com"},
		{host: "http://[::1]:7780", want: "http://[::1]:7780", remote: true, base: "http://[::1]:7780"},
	}
	for _, tt := range tests {
		c, err := New(tt.host)
		if err != nil {
			t.Errorf("New(%q): %v", tt.host, err)
			continue
		}
		if c.Host() != tt.want || c.Remote() != tt.remote || c.Socket() != tt.socket || c.BaseURL() != tt.base {
			t.Errorf("New(%q): host %q, remote %v, socket %q, base %q", tt.host, c.Host(), c.Remote(), c.Socket(), c.BaseURL())
		}
	}
	if !IsRemoteHost(" ssh://x") || !IsRemoteHost("tcp://x:1") || !IsRemoteHost("https://x") || !IsRemoteHost("http://127.0.0.1:1") || IsRemoteHost("unix:///x") || IsRemoteHost("") {
		t.Error("IsRemoteHost is wrong")
	}
	// A tcp:// host needs a client certificate.
	if _, err := New("tcp://server:7443"); err == nil || !strings.Contains(err.Error(), "client certificate") {
		t.Errorf("tcp:// with no certificate: %v", err)
	}
	if _, err := New("tcp://server:7443", WithHTTPClient(http.DefaultClient)); err != nil {
		t.Errorf("tcp:// with an HTTP client: %v", err)
	}
}

// A message from the daemon must not change the terminal: the client
// changes the control characters, except newline and tab, to spaces.
func TestErrorTextIsCleaned(t *testing.T) {
	body := `{"code":"invalid_argument","message":"bad\u001b[2Jvalue\nline 2","hint":"try\u202eagain"}`
	e := responseError(&http.Response{StatusCode: 400}, []byte(body)).(*Error)
	if e.Message != "bad [2Jvalue\nline 2" || e.Hint != "try again" {
		t.Errorf("message %q, hint %q", e.Message, e.Hint)
	}
	e = responseError(&http.Response{StatusCode: 502}, []byte("\x1b]0;title\x07"+strings.Repeat("x", 300))).(*Error)
	if strings.ContainsAny(e.Message, "\x1b\x07") || len(e.Message) > 300 {
		t.Errorf("plain body message %q", e.Message)
	}
	long := strings.Repeat("y", 10000)
	if e := fromAPIError(&api.Error{Code: CodeInternal, Message: long}); len(e.Message) > maxMessage+3 {
		t.Errorf("message of %d bytes", len(e.Message))
	}
}

func TestUnreachable(t *testing.T) {
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	c, err := New("unix://" + filepath.Join(dir, "none.sock"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Health(context.Background())
	var u *UnreachableError
	if !errors.As(err, &u) || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("err = %#v, want UnreachableError", err)
	}
	if !strings.Contains(err.Error(), "socket does not exist") {
		t.Errorf("message = %q", err.Error())
	}
	if !u.NotRunning() {
		t.Error("a missing socket does not tell that no daemon runs")
	}
	for _, e := range []error{&sshStartError{syscall.ENOENT}, &SSHError{ExitCode: 255}, syscall.EACCES, context.DeadlineExceeded} {
		if (&UnreachableError{Err: e}).NotRunning() {
			t.Errorf("%v tells that no daemon runs", e)
		}
	}

	// A socket file with no process, as after a crash of the daemon.
	stale := filepath.Join(dir, "stale.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	if c, err = New("unix://" + stale); err != nil {
		t.Fatal(err)
	}
	_, err = c.Health(context.Background())
	if !errors.Is(err, ErrUnreachable) || !strings.HasSuffix(err.Error(), "connection refused") {
		t.Errorf("stale socket: %v", err)
	}
}

// TestRequestError checks the error of a daemon that ends during a request:
// it tells that the connection closed, and never shows the internal URL.
func TestRequestError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the client uses a named pipe on Windows")
	}
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// Read the request, and end with no answer.
			_, _ = conn.Read(make([]byte, 4096))
			conn.Close()
		}
	}()
	c, err := New("unix://" + filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Health(context.Background())
	var re *RequestError
	if !errors.As(err, &re) || !re.Lost() || re.Host != "" || errors.Is(err, ErrUnreachable) {
		t.Fatalf("err = %#v, want a lost RequestError", err)
	}
	if want := "request to the Sandpit daemon failed: the connection closed before the end of the answer"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}

	// Another error keeps its text, with no URL.
	cause := &url.Error{Op: "Get", URL: baseURL + "/v1/tasks/x?force=true", Err: errors.New("bad header")}
	for _, e := range []error{cause, fmt.Errorf("dial: %w", cause)} {
		re := &RequestError{Err: e}
		if re.Lost() || strings.Contains(re.Error(), "sandpitd") || !strings.HasSuffix(re.Error(), "bad header") {
			t.Errorf("%q", re.Error())
		}
	}
}

func TestAPIError(t *testing.T) {
	c, srv := newTestClient(t)
	_, err := c.GetSandbox(context.Background(), "nope")
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v, want *Error", err)
	}
	if e.Status != 404 || e.Code != CodeNotFound || !IsNotFound(err) {
		t.Fatalf("error = %+v", e)
	}
	_, err = c.PublishPort(context.Background(), "x", api.Port{HostPort: 1, GuestPort: 1})
	if !IsNotFound(err) {
		t.Fatalf("publish port: %v", err)
	}
	srv.AddSandbox(api.Sandbox{Name: "x", Agent: "shell"})
	srv.Lock()
	srv.FailPublish = &api.Error{Code: CodeNotImplemented, Message: "Port publishing is not available in this version of Sandpit."}
	srv.Unlock()
	_, err = c.PublishPort(context.Background(), "x", api.Port{HostPort: 1, GuestPort: 1})
	if !IsNotImplemented(err) {
		t.Fatalf("publish port: %v", err)
	}
	if e := responseError(nil, []byte("<html>")); !strings.Contains(e.Error(), "HTTP 0") {
		t.Errorf("plain body error = %v", e)
	}
}

func TestCreateAndWait(t *testing.T) {
	c, srv := newTestClient(t)
	srv.Lock()
	srv.OpPolls = 3
	srv.Unlock()
	ctx := context.Background()
	dir := "/home/me/src/app"
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Workspace: &dir})
	if err != nil {
		t.Fatal(err)
	}
	var progress []string
	op, err = c.Wait(ctx, op.Id, OnProgress(func(o api.Operation) {
		progress = append(progress, string(o.State))
	}))
	if err != nil {
		t.Fatal(err)
	}
	if op.State != api.OperationStateSucceeded || op.Sandbox == nil || op.Sandbox.Name != "claude-app" {
		t.Fatalf("op = %+v", op)
	}
	if len(progress) < 3 || progress[len(progress)-1] != "succeeded" {
		t.Errorf("progress = %v", progress)
	}
	reqs := srv.RequestsTo("POST", "/v1/sandboxes")
	if len(reqs) != 1 || len(reqs[0].Header.Get("Idempotency-Key")) != 32 {
		t.Fatalf("idempotency key missing: %+v", reqs)
	}
	key := WithIdempotencyKey(ctx, "my-key")
	if _, err := c.StartSandbox(key, "claude-app"); err != nil {
		t.Fatal(err)
	}
	if got := srv.RequestsTo("POST", "/v1/sandboxes/claude-app/start")[0].Header.Get("Idempotency-Key"); got != "my-key" {
		t.Errorf("key = %q", got)
	}
}

func TestWaitFailed(t *testing.T) {
	c, srv := newTestClient(t)
	hint := "sandpit template pull"
	srv.Lock()
	srv.FailCreate = &api.Error{Code: "unavailable", Message: "pull failed", Hint: &hint}
	srv.Unlock()
	ctx := context.Background()
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Wait(ctx, op.Id)
	var e *Error
	if !errors.As(err, &e) || e.Code != "unavailable" || e.Hint != hint || e.Status != 503 {
		t.Fatalf("err = %#v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Wait(cctx, op.Id); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait: %v", err)
	}
}

func TestAttachExitCode(t *testing.T) {
	c, srv := newTestClient(t)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	ctx := context.Background()
	tests := []struct {
		cmd      []string
		stdin    string
		wantOut  string
		wantErr  string
		wantCode int
	}{
		{cmd: []string{"echo", "hi", "there"}, wantOut: "hi there\n"},
		{cmd: []string{"exit", "7"}, wantCode: 7},
		{cmd: []string{"stderr", "oops"}, wantErr: "oops\n", wantCode: 1},
		{cmd: []string{"cat"}, stdin: "piped input", wantOut: "piped input"},
	}
	for _, tt := range tests {
		x, err := c.CreateExec(ctx, "box", api.ExecCreate{Cmd: &tt.cmd})
		if err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		opts := AttachOptions{Stdout: &out, Stderr: &errOut, Cols: 80, Rows: 24}
		if tt.stdin != "" {
			opts.Stdin = strings.NewReader(tt.stdin)
			opts.CloseStdin = true
		}
		s, err := c.Attach(ctx, x.Id, opts)
		if err != nil {
			t.Fatal(err)
		}
		code, err := s.Wait()
		if err != nil {
			t.Fatalf("%v: %v", tt.cmd, err)
		}
		if code != tt.wantCode || out.String() != tt.wantOut || errOut.String() != tt.wantErr {
			t.Errorf("%v: code %d out %q err %q", tt.cmd, code, out.String(), errOut.String())
		}
		// The fake reads frames in parallel, so only "cat", which waits for
		// stdin, has surely read the resize frame.
		fx, _ := srv.Exec(x.Id)
		if tt.stdin != "" && (len(fx.Resizes) == 0 || fx.Resizes[0] != `{"cols":80,"rows":24}`) {
			t.Errorf("resize frames = %v", fx.Resizes)
		}
	}
	_, err := c.Attach(ctx, "missing", AttachOptions{})
	if !IsNotFound(err) {
		t.Fatalf("attach to missing exec: %v", err)
	}
}

func TestAttachSignalAndDetach(t *testing.T) {
	c, srv := newTestClient(t)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	ctx := context.Background()
	cmd := []string{"wait-signal"}
	x, err := c.CreateExec(ctx, "box", api.ExecCreate{Cmd: &cmd})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	s, err := c.Attach(ctx, x.Id, AttachOptions{Stdout: &out})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Signal("SIGINT"); err != nil {
		t.Fatal(err)
	}
	code, err := s.Wait()
	if err != nil || code != 130 || out.String() != "got SIGINT\n" {
		t.Fatalf("code %d err %v out %q", code, err, out.String())
	}

	// Detach with Ctrl-P Ctrl-Q. The bytes before the keys reach the session.
	x, err = c.CreateExec(ctx, "box", api.ExecCreate{Agent: ptr(true), Tty: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	var echo syncBuffer
	s, err = c.Attach(ctx, x.Id, AttachOptions{Stdin: pr, Stdout: &echo, DetachKeys: DefaultDetachKeys})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pw.Write([]byte("ab\x10c")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return echo.String() == "ab\x10c" })
	if _, err := pw.Write([]byte("\x10\x11ignored")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(); !errors.Is(err, ErrDetached) {
		t.Fatalf("err = %v, want ErrDetached", err)
	}
}

func TestDetacher(t *testing.T) {
	d := detacher{keys: DefaultDetachKeys}
	out, det := d.feed([]byte("x\x10"))
	if string(out) != "x" || det {
		t.Fatalf("feed 1 = %q %v", out, det)
	}
	out, det = d.feed([]byte("y"))
	if string(out) != "\x10y" || det {
		t.Fatalf("feed 2 = %q %v", out, det)
	}
	out, det = d.feed([]byte("\x10\x10\x11"))
	if string(out) != "\x10" || !det {
		t.Fatalf("feed 3 = %q %v", out, det)
	}
	d = detacher{}
	if out, det := d.feed([]byte("\x10\x11")); det || string(out) != "\x10\x11" {
		t.Fatal("detach with no keys")
	}
}

func TestEventsReconnect(t *testing.T) {
	c, srv := newTestClient(t)
	for i := 0; i < 3; i++ {
		srv.Publish("sandbox.state", "box", map[string]any{"state": "running", "n": i})
	}
	srv.Lock()
	srv.DropEventsAfter = 2
	srv.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var reconnects int
	s, err := c.Events(ctx, EventFilter{LastEventID: "0", Sandbox: "box", OnReconnect: func(error) { reconnects++ }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var seqs []int64
	for len(seqs) < 4 {
		if len(seqs) == 3 {
			srv.Publish("alert", "box", map[string]any{"kind": "disk-limit"})
		}
		ev, err := s.Next()
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, ev.Seq)
	}
	if got := fmt.Sprint(seqs); got != "[1 2 3 4]" {
		t.Fatalf("seqs = %v", seqs)
	}
	if reconnects != 1 {
		t.Errorf("reconnects = %d", reconnects)
	}
	srv.Lock()
	ids := append([]string(nil), srv.LastEventIDs...)
	srv.Unlock()
	if len(ids) != 2 || ids[0] != "0" || ids[1] != "2" {
		t.Fatalf("Last-Event-ID headers = %q", ids)
	}
	if s.LastEventID() != "4" {
		t.Errorf("LastEventID = %q", s.LastEventID())
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		s.Close()
	}()
	if _, err := s.Next(); !errors.Is(err, ErrStreamClosed) {
		t.Fatalf("Next after Close: %v", err)
	}
}

func TestEventsNoReconnect(t *testing.T) {
	c, srv := newTestClient(t)
	srv.Publish("alert", "", map[string]any{"kind": "x"})
	srv.Lock()
	srv.DropEventsAfter = 1
	srv.Unlock()
	s, err := c.Events(context.Background(), EventFilter{LastEventID: "0", NoReconnect: true, Types: []string{"alert"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Next(); err == nil {
		t.Fatal("no error after the stream broke")
	}
	if q := srv.RequestsTo("GET", "/v1/events")[0].Query; q != "types=alert" {
		t.Errorf("query = %q", q)
	}
}

func TestSSEReader(t *testing.T) {
	in := ": comment\n\nretry: 1500\nid: 5\nevent: alert\ndata: {\"seq\":5,\r\ndata: \"type\":\"alert\",\"time\":\"2026-01-01T00:00:00Z\",\"data\":{}}\n\nid: 6\n\n"
	r := newSSEReader(strings.NewReader(in))
	m, err := r.next()
	if err != nil {
		t.Fatal(err)
	}
	if m.id != "5" || m.event != "alert" || m.retry != 1500*time.Millisecond || !strings.Contains(m.data, "\n") {
		t.Fatalf("msg = %+v", m)
	}
	ev, ok, err := decodeEvent(m)
	if err != nil || !ok || ev.Seq != 5 || ev.Type != "alert" {
		t.Fatalf("event = %+v %v %v", ev, ok, err)
	}
	m, err = r.next()
	if err != nil || m.id != "6" || m.data != "" {
		t.Fatalf("msg 2 = %+v %v", m, err)
	}
	if _, err := r.next(); !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
	long := "data: " + strings.Repeat("x", maxSSELine+10) + "\n\n"
	if _, err := newSSEReader(strings.NewReader(long)).next(); err == nil {
		t.Fatal("long line accepted")
	}
}

// FuzzSSEReader reads any event stream. The reader must not panic and must
// keep its limits.
func FuzzSSEReader(f *testing.F) {
	f.Add("id: 1\nevent: a\ndata: {}\n\n")
	f.Add("data: x\r\ndata: y\r\n\r\n: c\nretry: 10\n\n")
	f.Fuzz(func(t *testing.T, in string) {
		r := newSSEReader(strings.NewReader(in))
		for i := 0; i < 1000; i++ {
			m, err := r.next()
			if err != nil {
				return
			}
			if len(m.data) > maxSSEData {
				t.Fatal("data limit broken")
			}
			_, _, _ = decodeEvent(m)
		}
	})
}

func TestCopyFiles(t *testing.T) {
	c, srv := newTestClient(t)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	ctx := context.Background()
	data := makeTar(t,
		entry{name: "app/", typ: tar.TypeDir},
		entry{name: "app/main.go", typ: tar.TypeReg, body: "package main"},
	)
	srv.Lock()
	srv.Files["box:/work/app"] = data
	srv.Unlock()
	rc, err := c.CopyFrom(ctx, "box", "/work/app", false)
	if err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := ExtractTar(rc, dst, ExtractOptions{}); err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if b, _ := os.ReadFile(filepath.Join(dst, "app", "main.go")); string(b) != "package main" {
		t.Fatalf("main.go = %q", b)
	}
	hdr, err := c.Stat(ctx, "box", "/work/app", false)
	if err != nil || hdr.Typeflag != tar.TypeDir {
		t.Fatalf("stat = %+v %v", hdr, err)
	}
	if _, err := c.Stat(ctx, "box", "/none", false); !IsNotFound(err) {
		t.Fatalf("stat missing: %v", err)
	}
	var buf bytes.Buffer
	if err := WriteTar(&buf, filepath.Join(dst, "app"), TarOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.CopyTo(ctx, "box", "/tmp", &buf); err != nil {
		t.Fatal(err)
	}
	srv.Lock()
	puts := srv.Puts
	srv.Unlock()
	if len(puts) != 1 || puts[0].Path != "/tmp" || puts[0].Sandbox != "box" {
		t.Fatalf("puts = %+v", puts)
	}
	if err := c.CopyTo(ctx, "nope", "/tmp", strings.NewReader("")); !IsNotFound(err) {
		t.Fatalf("copy to missing sandbox: %v", err)
	}
}

func TestSecretValueNotInErrors(t *testing.T) {
	c, srv := newTestClient(t)
	const value = "sk-ant-secret-value-123"
	if _, err := c.PutSecret(context.Background(), "global", "anthropic", value); err != nil {
		t.Fatal(err)
	}
	_, err := c.PutSecret(context.Background(), "global", "unknown-service", value)
	if err == nil || strings.Contains(err.Error(), value) {
		t.Fatalf("err = %v", err)
	}
	list, err := c.ListSecrets(context.Background())
	if err != nil || len(list) != 1 || list[0].Name != "anthropic" {
		t.Fatalf("list = %+v %v", list, err)
	}
	srv.Lock()
	defer srv.Unlock()
	if srv.SecretValues["global/anthropic"] != value {
		t.Fatal("value not stored")
	}
}

// TestUnpublishPortAddr checks the host_ip query parameter: with it, the
// call removes the port on that host address only.
func TestUnpublishPortAddr(t *testing.T) {
	c, srv := newTestClient(t)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	ctx := context.Background()
	tests := []struct {
		name     string
		call     func() error
		wantIP   string
		wantNoIP bool
		left     []string
	}{
		{name: "IPv6 address", call: func() error { return c.UnpublishPortAddr(ctx, "box", "::1", 8080) }, wantIP: "::1", left: []string{"127.0.0.1"}},
		{name: "IPv4 address", call: func() error { return c.UnpublishPortAddr(ctx, "box", "127.0.0.1", 8080) }, wantIP: "127.0.0.1", left: []string{"::1"}},
		{name: "no address", call: func() error { return c.UnpublishPortAddr(ctx, "box", "", 8080) }, wantNoIP: true},
		{name: "UnpublishPort", call: func() error { return c.UnpublishPort(ctx, "box", 8080) }, wantNoIP: true},
	}
	for _, tt := range tests {
		for _, ip := range []string{"127.0.0.1", "::1"} {
			if _, err := c.PublishPort(ctx, "box", api.Port{HostIp: &ip, HostPort: 8080, GuestPort: 3000}); err != nil {
				t.Fatalf("%s: publish %s: %v", tt.name, ip, err)
			}
		}
		i := len(srv.RequestsTo("DELETE", "/v1/sandboxes/box/ports"))
		if err := tt.call(); err != nil {
			t.Fatalf("%s: err = %v", tt.name, err)
		}
		reqs := srv.RequestsTo("DELETE", "/v1/sandboxes/box/ports")
		if len(reqs) != i+1 {
			t.Fatalf("%s: %d requests, want %d", tt.name, len(reqs), i+1)
		}
		q, err := url.ParseQuery(reqs[i].Query)
		if err != nil {
			t.Fatalf("%s: query %q: %v", tt.name, reqs[i].Query, err)
		}
		if got := q.Get("host_port"); got != "8080" {
			t.Errorf("%s: host_port = %q, want 8080", tt.name, got)
		}
		_, has := q["host_ip"]
		switch {
		case tt.wantNoIP && has:
			t.Errorf("%s: query %q has host_ip", tt.name, reqs[i].Query)
		case !tt.wantNoIP && q.Get("host_ip") != tt.wantIP:
			t.Errorf("%s: host_ip = %q, want %q", tt.name, q.Get("host_ip"), tt.wantIP)
		}
		ports, err := c.ListPorts(ctx, "box")
		if err != nil {
			t.Fatal(err)
		}
		var left []string
		for _, p := range ports {
			left = append(left, *p.HostIp)
		}
		if !slices.Equal(left, tt.left) {
			t.Errorf("%s: ports left on %v, want %v", tt.name, left, tt.left)
		}
		// Remove the rest for the next case.
		if err := c.UnpublishPort(ctx, "box", 8080); err != nil && !IsNotFound(err) {
			t.Fatal(err)
		}
	}
	if err := c.UnpublishPortAddr(ctx, "box", "::1", 8080); !IsNotFound(err) {
		t.Errorf("unpublish with no port: %v", err)
	}
	if err := c.UnpublishPortAddr(ctx, "box", "localhost", 8080); !IsNotFound(err) {
		t.Errorf("unpublish localhost with no port: %v", err)
	}
	if err := c.UnpublishPortAddr(ctx, "box", "host.example", 8080); !hasCode(err, CodeInvalid) {
		t.Errorf("unpublish on a host name: %v", err)
	}
}

// TestPortWireFormat checks that a publish sends no read-only field, and
// that the answer has them.
func TestPortWireFormat(t *testing.T) {
	c, srv := newTestClient(t)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	p, err := c.PublishPort(context.Background(), "box", api.Port{HostPort: 8080, GuestPort: 3000})
	if err != nil {
		t.Fatalf("publish port: %v", err)
	}
	if p.HostIp == nil || *p.HostIp != "127.0.0.1" || p.Sandbox == nil || *p.Sandbox != "box" || p.State == nil ||
		*p.State != api.PortStateListening || p.CreatedAt == nil || p.Connections == nil || p.Protocol == nil {
		t.Errorf("answer %+v", p)
	}
	reqs := srv.RequestsTo("POST", "/v1/sandboxes/box/ports")
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	var body map[string]any
	if err := json.Unmarshal(reqs[0].Body, &body); err != nil {
		t.Fatalf("body %q: %v", reqs[0].Body, err)
	}
	if len(body) != 2 || body["host_port"] != float64(8080) || body["guest_port"] != float64(3000) {
		t.Errorf("body = %s, want only host_port and guest_port", reqs[0].Body)
	}
}

// TestPortsFake checks the port rules of the fake daemon: the same rules
// as the daemon for conflicts, an identical publish, the states and the
// events.
func TestPortsFake(t *testing.T) {
	c, srv := newTestClient(t)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", State: api.SandboxStateStopped})
	srv.AddSandbox(api.Sandbox{Name: "other", Agent: "shell"})
	ctx := context.Background()

	p, err := c.PublishPort(ctx, "box", api.Port{HostPort: 8080, GuestPort: 3000})
	if err != nil || *p.State != api.PortStateStopped {
		t.Fatalf("publish %+v, %v", p, err)
	}
	again, err := c.PublishPort(ctx, "box", api.Port{HostIp: ptrTo("127.0.0.1"), HostPort: 8080, GuestPort: 3000})
	if err != nil || !again.CreatedAt.Equal(*p.CreatedAt) {
		t.Fatalf("publish again %+v, %v", again, err)
	}
	if _, err := c.PublishPort(ctx, "box", api.Port{HostPort: 8080, GuestPort: 4000}); !IsConflict(err) {
		t.Errorf("another guest port: %v", err)
	}
	_, err = c.PublishPort(ctx, "other", api.Port{HostIp: ptrTo("0.0.0.0"), HostPort: 8080, GuestPort: 3000})
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeConflict || !strings.Contains(e.Hint, "sandpit port rm box 8080") {
		t.Errorf("another sandbox: %#v", err)
	}
	for _, bad := range []api.Port{
		{HostPort: 8081, GuestPort: 0},
		{HostPort: 8081, GuestPort: 70000},
		{HostIp: ptrTo("host.example"), HostPort: 8081, GuestPort: 3000},
		{HostPort: 8081, GuestPort: 3000, Protocol: ptrTo(api.PortProtocol("udp"))},
	} {
		if _, err := c.PublishPort(ctx, "box", bad); !hasCode(err, CodeInvalid) {
			t.Errorf("publish %+v: %v", bad, err)
		}
	}

	// The states follow the sandbox, and each change sends an event.
	op, err := c.StartSandbox(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	ports, err := c.ListPorts(ctx, "box")
	if err != nil || len(ports) != 1 || *ports[0].State != api.PortStateListening {
		t.Fatalf("ports after the start %+v, %v", ports, err)
	}
	sb, err := c.GetSandbox(ctx, "box")
	if err != nil || sb.Ports == nil || len(*sb.Ports) != 1 {
		t.Fatalf("sandbox %+v, %v", sb, err)
	}
	if err := c.UnpublishPort(ctx, "box", 8080); err != nil {
		t.Fatal(err)
	}
	ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	es, err := c.Events(ectx, EventFilter{LastEventID: "0", Types: []string{"port.state"}})
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	var states []string
	for len(states) < 3 {
		ev, err := es.Next()
		if err != nil {
			t.Fatal(err)
		}
		if ev.Sandbox == nil || *ev.Sandbox != "box" || ev.Data["host_ip"] != "127.0.0.1" || ev.Data["guest_port"] != float64(3000) {
			t.Errorf("event %+v", ev)
		}
		states = append(states, fmt.Sprint(ev.Data["state"]))
	}
	if want := []string{"stopped", "listening", "removed"}; !slices.Equal(states, want) {
		t.Errorf("port.state events %v, want %v", states, want)
	}
	if _, err := c.PublishPort(ctx, "other", api.Port{HostIp: ptrTo("0.0.0.0"), HostPort: 8080, GuestPort: 3000}); err != nil {
		t.Errorf("publish after the remove: %v", err)
	}

	// With the host port 0, the daemon selects a free host port.
	free, err := c.PublishPort(ctx, "box", api.Port{HostIp: ptrTo("localhost"), GuestPort: 3100})
	if err != nil || free.HostPort != 3100 || *free.HostIp != "127.0.0.1" {
		t.Fatalf("publish on a free host port %+v, %v", free, err)
	}
}

// TestPutCustomSecret checks the custom body and the answer: a custom
// secret with its host and guest variables, and no value.
func TestPutCustomSecret(t *testing.T) {
	c, srv := newTestClient(t)
	ctx := context.Background()
	const value = "sk_test_custom-secret-value-456"
	spec := api.CustomSecretSpec{
		Host:   ptr("api.stripe.com"),
		Env:    &[]string{"STRIPE_API_KEY", "STRIPE_KEY"},
		Prefix: ptr("sk_test_"),
	}
	sec, err := c.PutCustomSecret(ctx, "box", "stripe", value, spec)
	if err != nil {
		t.Fatal(err)
	}
	if sec.Kind != api.SecretKindCustom || sec.Scope != "box" || sec.Name != "stripe" ||
		sec.Hosts == nil || strings.Join(*sec.Hosts, ",") != "api.stripe.com" ||
		sec.Env == nil || strings.Join(*sec.Env, ",") != "STRIPE_API_KEY,STRIPE_KEY" {
		t.Errorf("secret = %+v", sec)
	}
	if b, _ := json.Marshal(sec); bytes.Contains(b, []byte(value)) {
		t.Errorf("the answer has the value")
	}
	reqs := srv.RequestsTo("PUT", "/v1/secrets/box/stripe")
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	if ct := reqs[0].Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	var got api.SecretValue
	if err := json.Unmarshal(reqs[0].Body, &got); err != nil {
		t.Fatalf("body: %v", err)
	}
	if got.Value != value || got.Custom == nil {
		t.Fatalf("body has no value or no custom object")
	}
	if got.Custom.Host == nil || *got.Custom.Host != *spec.Host || got.Custom.Env == nil || strings.Join(*got.Custom.Env, ",") != "STRIPE_API_KEY,STRIPE_KEY" ||
		got.Custom.Prefix == nil || *got.Custom.Prefix != "sk_test_" {
		t.Errorf("custom = %+v", *got.Custom)
	}

	// A minimal definition sends only the host: no env, prefix or places.
	if _, err := c.PutCustomSecret(ctx, "global", "internal", value, api.CustomSecretSpec{Host: ptr("api.example.com")}); err != nil {
		t.Fatalf("minimal definition: err = %v", err)
	}
	reqs = srv.RequestsTo("PUT", "/v1/secrets/global/internal")
	var raw map[string]json.RawMessage
	if len(reqs) != 1 || json.Unmarshal(reqs[0].Body, &raw) != nil {
		t.Fatalf("minimal definition: %d requests", len(reqs))
	}
	var custom map[string]any
	if err := json.Unmarshal(raw["custom"], &custom); err != nil || len(custom) != 1 || custom["host"] != "api.example.com" {
		t.Errorf("minimal custom = %v (%v), want only host", custom, err)
	}

	// PutSecret sends no custom object.
	if _, err := c.PutSecret(ctx, "global", "anthropic", value); err != nil {
		t.Fatal(err)
	}
	reqs = srv.RequestsTo("PUT", "/v1/secrets/global/anthropic")
	if len(reqs) != 1 || bytes.Contains(reqs[0].Body, []byte(`"custom"`)) {
		t.Errorf("PutSecret body has a custom object")
	}

	// PutSecret changes only the value of a custom secret that exists.
	sec, err = c.PutSecret(ctx, "box", "stripe", value+"-new")
	if err != nil {
		t.Fatal(err)
	}
	if sec.Kind != api.SecretKindCustom || sec.Hosts == nil || (*sec.Hosts)[0] != "api.stripe.com" {
		t.Errorf("secret after a new value = %+v", sec)
	}
	// With no definition, the error tells how to make one.
	_, err = c.PutSecret(ctx, "global", "nosuch", value)
	if !hasCode(err, CodeInvalid) || !strings.Contains(err.Error(), "set-custom") || strings.Contains(err.Error(), value) {
		t.Errorf("value for a custom secret with no definition: err = %v", err)
	}
	// A definition for a built-in service and a short value are refused.
	if _, err := c.PutCustomSecret(ctx, "global", "anthropic", value, api.CustomSecretSpec{Hosts: &[]string{"api.example.com"}}); !hasCode(err, CodeInvalid) {
		t.Errorf("custom anthropic: err = %v", err)
	}
	if _, err := c.PutCustomSecret(ctx, "global", "short", "1234567", api.CustomSecretSpec{Hosts: &[]string{"api.example.com"}}); !hasCode(err, CodeInvalid) {
		t.Errorf("short value: err = %v", err)
	}
	// Delete removes the definition too.
	if err := c.DeleteSecret(ctx, "box", "stripe"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutSecret(ctx, "box", "stripe", value); !hasCode(err, CodeInvalid) {
		t.Errorf("value after delete: err = %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestIdempotencyKeyContext checks the documented behaviour of
// WithIdempotencyKey: each POST with the context, or a context made from
// it, sends the key, and a call with no key sends a new random key.
func TestIdempotencyKeyContext(t *testing.T) {
	c, srv := newTestClient(t)
	ctx := WithIdempotencyKey(context.Background(), "job-1")
	dir := "/home/me/src/my-app"
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Workspace: &dir})
	if err != nil {
		t.Fatal(err)
	}
	if op, err = c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	if _, err := c.StartSandbox(child, op.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartSandbox(context.Background(), op.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartSandbox(context.Background(), op.Sandbox.Name); err != nil {
		t.Fatal(err)
	}
	var keys []string
	srv.Lock()
	for _, r := range srv.Requests {
		if r.Method == "POST" {
			keys = append(keys, r.Header.Get("Idempotency-Key"))
		}
	}
	srv.Unlock()
	if len(keys) != 4 || keys[0] != "job-1" || keys[1] != "job-1" {
		t.Fatalf("keys = %q", keys)
	}
	if keys[2] == "" || keys[2] == "job-1" || keys[2] == keys[3] {
		t.Errorf("calls with no key in the context sent %q and %q", keys[2], keys[3])
	}
}

func ptrTo[T any](v T) *T { return &v }

// shapeRequest is a request that the shape server got.
type shapeRequest struct {
	method, path, query, key, contentType string
	body                                  []byte
}

// newShapeClient serves h on a Unix socket, and returns a client for it
// and the requests that h got.
func newShapeClient(t *testing.T, h http.HandlerFunc) (*Client, func() []shapeRequest) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu   sync.Mutex
		reqs []shapeRequest
	)
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		r.Body = io.NopCloser(bytes.NewReader(body))
		mu.Lock()
		reqs = append(reqs, shapeRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
			key: r.Header.Get("Idempotency-Key"), contentType: r.Header.Get("Content-Type"), body: body})
		mu.Unlock()
		h(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	c, err := New("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	return c, func() []shapeRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reqs)
	}
}

func writeTestJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// TestRequestShapes checks the requests of the calls of review mode, OAuth
// logins, template save, the mirror, the daemon settings, the shutdown and
// the list filters, and the parse of their answers.
func TestRequestShapes(t *testing.T) {
	const patchHead = "diff --git a/a.go b/a.go\n"
	const patchTail = "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n"
	release := make(chan struct{})
	var tailSent atomic.Bool
	now := time.Now().UTC().Truncate(time.Second)
	c, requests := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/sandboxes":
			writeTestJSON(w, http.StatusOK, []api.Sandbox{})
		case "GET /v1/sandboxes/box/diff":
			writeTestJSON(w, http.StatusOK, api.ReviewDiff{Sandbox: "box", Workspace: "/src/app",
				Changes: []api.ReviewChange{{Path: "a.go", Kind: api.ReviewChangeKindModified,
					New: &api.ReviewSide{Type: api.ReviewSideTypeFile, Mode: ptr(0o644)}}},
				Totals: api.ReviewTotals{Files: 1, Modified: 1}})
		case "GET /v1/sandboxes/box/diff/patch":
			w.Header().Set("Content-Type", "text/x-diff; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, patchHead)
			w.(http.Flusher).Flush()
			if r.URL.Query().Has("context") {
				// Hold the rest until the client has read the first
				// part. A client that waits for the whole body gets it
				// after the timeout, and the test sees tailSent.
				select {
				case <-release:
				case <-time.After(10 * time.Second):
				}
				tailSent.Store(true)
			}
			_, _ = io.WriteString(w, patchTail)
		case "POST /v1/sandboxes/box/apply":
			writeTestJSON(w, http.StatusOK, api.ReviewApplyResult{DryRun: true, Refused: 1,
				Items: []api.ReviewApplyItem{{Path: "evil", Action: api.ReviewApplyItemActionSymlink, Status: api.ReviewApplyItemStatusRefused}}})
		case "POST /v1/secrets/global/anthropic/login":
			writeTestJSON(w, http.StatusAccepted, api.Operation{Id: "op-1", Kind: api.OperationKindSecretLogin,
				State: api.OperationStateRunning, CreatedAt: now,
				Login: &api.SecretLogin{Method: api.SecretLoginMethodManual, Scope: "global", Service: "anthropic",
					AuthorizeUrl: ptr("https://auth.example.com/oauth/authorize?client_id=x")}})
		case "POST /v1/operations/op-1/code":
			writeTestJSON(w, http.StatusOK, api.Operation{Id: "op-1", Kind: api.OperationKindSecretLogin,
				State: api.OperationStateRunning, CreatedAt: now})
		case "DELETE /v1/operations/op-1":
			writeTestJSON(w, http.StatusAccepted, api.Operation{Id: "op-1", Kind: api.OperationKindSecretLogin,
				State: api.OperationStateFailed, CreatedAt: now,
				Error: &api.Error{Code: CodeConflict, Message: "the operation was cancelled"}})
		case "POST /v1/templates/save":
			writeTestJSON(w, http.StatusAccepted, api.Operation{Id: "op-2", Kind: api.OperationKindTemplateSave,
				State: api.OperationStatePending, Target: ptr("box"), CreatedAt: now})
		case "DELETE /v1/system/mirror":
			writeTestJSON(w, http.StatusOK, api.MirrorClear{FreedBytes: 123})
		case "GET /v1/system/settings":
			writeTestJSON(w, http.StatusOK, api.DaemonSettings{Backend: "auto", File: "/home/me/.config/sandpit/settings.yaml",
				Resources: api.Resources{Cpus: ptr(2)}})
		case "PUT /v1/system/settings":
			var u api.DaemonSettingsUpdate
			_ = json.Unmarshal(mustRead(r), &u)
			writeTestJSON(w, http.StatusOK, api.DaemonSettings{Backend: *u.Backend, File: "/s.yaml"})
		case "POST /v1/system/shutdown":
			writeTestJSON(w, http.StatusAccepted, api.ShutdownResult{Status: api.ShutdownResultStatusStopping})
		default:
			writeTestJSON(w, http.StatusNotFound, api.Error{Code: CodeNotFound, Message: "no route"})
		}
	})
	ctx := context.Background()
	last := func() shapeRequest {
		t.Helper()
		r := requests()
		if len(r) == 0 {
			t.Fatal("no request")
		}
		return r[len(r)-1]
	}
	query := func(r shapeRequest) url.Values {
		t.Helper()
		v, err := url.ParseQuery(r.query)
		if err != nil {
			t.Fatalf("query %q: %v", r.query, err)
		}
		return v
	}

	// The list filters: repeated label, and usage.
	if _, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Label: &[]string{"io.sandpit.env.key=web", "team=a b"}, Usage: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if q := query(last()); !slices.Equal(q["label"], []string{"io.sandpit.env.key=web", "team=a b"}) || q.Get("usage") != "true" {
		t.Errorf("list query %q", last().query)
	}

	// Diff: repeated path and stat; no query with nil options.
	d, err := c.SandboxDiff(ctx, "box", &DiffOptions{Paths: []string{"src/a.go", "docs"}, Stat: true})
	if err != nil {
		t.Fatal(err)
	}
	if r := last(); r.method != "GET" || !slices.Equal(query(r)["path"], []string{"src/a.go", "docs"}) || query(r).Get("stat") != "true" {
		t.Errorf("diff request %+v", r)
	}
	if len(d.Changes) != 1 || d.Changes[0].Kind != api.ReviewChangeKindModified || d.Changes[0].New == nil || *d.Changes[0].New.Mode != 0o644 || d.Totals.Modified != 1 {
		t.Errorf("diff %+v", d)
	}
	if _, err := c.SandboxDiff(ctx, "box", nil); err != nil {
		t.Fatal(err)
	}
	if r := last(); r.query != "" {
		t.Errorf("diff with no options sent the query %q", r.query)
	}

	// Patch: context 0 is sent, the body streams before the daemon ends it.
	rc, err := c.SandboxPatch(ctx, "box", &PatchOptions{Paths: []string{"a.go"}, Context: ptr(0)})
	if err != nil {
		t.Fatal(err)
	}
	if q := query(last()); q.Get("context") != "0" || !slices.Equal(q["path"], []string{"a.go"}) {
		t.Errorf("patch query %q", last().query)
	}
	head := make([]byte, len(patchHead))
	if _, err := io.ReadFull(rc, head); err != nil || string(head) != patchHead {
		t.Fatalf("first part of the patch %q, %v", head, err)
	}
	if tailSent.Load() {
		t.Error("SandboxPatch read the whole body before it returned")
	}
	close(release)
	tail, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || string(tail) != patchTail {
		t.Fatalf("rest of the patch %q, %v", tail, err)
	}
	rc, err = c.SandboxPatch(ctx, "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := io.ReadAll(rc)
	rc.Close()
	if r := last(); r.query != "" || string(all) != patchHead+patchTail {
		t.Errorf("patch with no options: query %q, body %q", r.query, all)
	}

	// POST calls send a JSON body and an Idempotency-Key.
	res, err := c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go"}, DryRun: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if r := last(); r.method != "POST" || len(r.key) != 32 || r.contentType != "application/json" || !jsonEqual(t, r.body, `{"paths":["a.go"],"dry_run":true}`) {
		t.Errorf("apply request %+v, body %s", r, r.body)
	}
	if !res.DryRun || res.Refused != 1 || len(res.Items) != 1 || res.Items[0].Status != api.ReviewApplyItemStatusRefused {
		t.Errorf("apply result %+v", res)
	}

	kctx := WithIdempotencyKey(ctx, "job-7")
	op, err := c.StartSecretLogin(kctx, "global", "anthropic", api.SecretLoginRequest{Method: api.SecretLoginMethodManual})
	if err != nil {
		t.Fatal(err)
	}
	if r := last(); r.key != "job-7" || !jsonEqual(t, r.body, `{"method":"manual"}`) {
		t.Errorf("login request %+v, body %s", r, r.body)
	}
	if op.Kind != api.OperationKindSecretLogin || op.Login == nil || op.Login.Method != api.SecretLoginMethodManual || op.Login.AuthorizeUrl == nil {
		t.Errorf("login operation %+v", op)
	}
	if _, err := c.SubmitOperationCode(kctx, "op-1", "the-code#the-state"); err != nil {
		t.Fatal(err)
	}
	if r := last(); r.key != "job-7" || r.method != "POST" || !jsonEqual(t, r.body, `{"code":"the-code#the-state"}`) {
		t.Errorf("code request %+v, body %s", r, r.body)
	}
	op, err = c.CancelOperation(ctx, "op-1")
	if err != nil {
		t.Fatal(err)
	}
	if r := last(); r.method != "DELETE" || len(r.body) != 0 {
		t.Errorf("cancel request %+v", r)
	}
	if op.State != api.OperationStateFailed || op.Error == nil || op.Error.Code != CodeConflict {
		t.Errorf("cancelled operation %+v", op)
	}
	op, err = c.SaveTemplate(ctx, api.TemplateSave{Sandbox: "box", Ref: "my-template:1", Stop: ptr(true), Exclude: &[]string{"/var/cache"}})
	if err != nil {
		t.Fatal(err)
	}
	if r := last(); len(r.key) != 32 || !jsonEqual(t, r.body, `{"sandbox":"box","ref":"my-template:1","stop":true,"exclude":["/var/cache"]}`) {
		t.Errorf("save request %+v, body %s", r, r.body)
	}
	if op.Kind != api.OperationKindTemplateSave || op.Id != "op-2" {
		t.Errorf("save operation %+v", op)
	}

	// The system calls.
	if n, err := c.ClearMirror(ctx); err != nil || n != 123 {
		t.Errorf("clear mirror %d, %v", n, err)
	}
	if r := last(); r.method != "DELETE" || r.path != "/v1/system/mirror" {
		t.Errorf("clear request %+v", r)
	}
	ds, err := c.DaemonSettings(ctx)
	if err != nil || ds.Backend != "auto" || ds.Resources.Cpus == nil || *ds.Resources.Cpus != 2 {
		t.Errorf("settings %+v, %v", ds, err)
	}
	ds, err = c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Backend: ptr("gvisor")})
	if err != nil || ds.Backend != "gvisor" {
		t.Errorf("updated settings %+v, %v", ds, err)
	}
	if r := last(); r.method != "PUT" || !jsonEqual(t, r.body, `{"backend":"gvisor"}`) {
		t.Errorf("settings request %+v, body %s", r, r.body)
	}
	if err := c.ShutdownDaemon(ctx); err != nil {
		t.Fatal(err)
	}
	if r := last(); r.method != "POST" || r.path != "/v1/system/shutdown" || len(r.key) != 32 {
		t.Errorf("shutdown request %+v", r)
	}
}

// mustRead reads a small request body.
func mustRead(r *http.Request) []byte {
	b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	return b
}

// jsonEqual tells if the JSON document got has the same value as want.
func jsonEqual(t *testing.T, got []byte, want string) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Errorf("bad JSON %q: %v", got, err)
		return false
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	return bytes.Equal(gb, wb)
}

// TestLoginCodeNotInErrors checks that the code of a manual login is not
// in the error of SubmitOperationCode: an error answer, a broken
// connection and no daemon.
func TestLoginCodeNotInErrors(t *testing.T) {
	const code = "auth-code-0123456789#state-abcdef"
	c, _ := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Idempotency-Key") == "drop" {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
		}
		writeTestJSON(w, http.StatusConflict, api.Error{Code: CodeConflict, Message: "the operation does not wait for a code"})
	})
	ctx := context.Background()
	_, err := c.SubmitOperationCode(ctx, "op-1", code)
	if !IsConflict(err) || strings.Contains(fmt.Sprintf("%v %#v", err, err), "auth-code") {
		t.Errorf("error answer: %v", err)
	}
	_, err = c.SubmitOperationCode(WithIdempotencyKey(ctx, "drop"), "op-1", code)
	if err == nil || strings.Contains(fmt.Sprintf("%v %#v", err, err), "auth-code") {
		t.Errorf("broken connection: %v", err)
	}
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	gone, err := New("unix://" + filepath.Join(dir, "none.sock"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = gone.SubmitOperationCode(ctx, "op-1", code)
	if !errors.Is(err, ErrUnreachable) || strings.Contains(err.Error(), "auth-code") {
		t.Errorf("no daemon: %v", err)
	}
}

// shapeCase is one call of a request shape test: the call, the request
// that it must send, and the answer of the server.
type shapeCase struct {
	name string
	call func(ctx context.Context, c *Client) (any, error)
	// method and path are the method and the path of the request.
	method, path string
	// query is the expected query, or "" for no query.
	query string
	// key tells that the request has an Idempotency-Key. A request with
	// no key must not have the header.
	key bool
	// contentType is the expected Content-Type, or "" for no check.
	contentType string
	// body is the expected JSON body, or "" for an empty body.
	body string
	// status and answer are the answer of the server. A nil answer sends
	// no body.
	status int
	answer any
	// check checks the value that call returned.
	check func(t *testing.T, v any)
}

// runShapes runs each case against a shape server.
func runShapes(t *testing.T, cases []shapeCase) {
	t.Helper()
	var (
		mu  sync.Mutex
		cur *shapeCase
	)
	c, requests := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		tc := cur
		mu.Unlock()
		if tc.answer == nil {
			w.WriteHeader(tc.status)
			return
		}
		writeTestJSON(w, tc.status, tc.answer)
	})
	ctx := context.Background()
	for i := range cases {
		tc := &cases[i]
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			cur = tc
			mu.Unlock()
			before := len(requests())
			v, err := tc.call(ctx, c)
			if err != nil {
				t.Fatalf("call: %v", err)
			}
			reqs := requests()[before:]
			if len(reqs) != 1 {
				t.Fatalf("%d requests, want 1", len(reqs))
			}
			r := reqs[0]
			if r.method != tc.method || r.path != tc.path {
				t.Errorf("request %s %s, want %s %s", r.method, r.path, tc.method, tc.path)
			}
			if !sameQuery(t, r.query, tc.query) {
				t.Errorf("query %q, want %q", r.query, tc.query)
			}
			if tc.key && len(r.key) != 32 {
				t.Errorf("Idempotency-Key %q, want a random key", r.key)
			}
			if !tc.key && r.key != "" {
				t.Errorf("Idempotency-Key %q, want none", r.key)
			}
			if tc.contentType != "" && r.contentType != tc.contentType {
				t.Errorf("Content-Type %q, want %q", r.contentType, tc.contentType)
			}
			switch {
			case tc.body == "" && len(r.body) != 0:
				t.Errorf("body %s, want none", r.body)
			case tc.body != "" && !jsonEqual(t, r.body, tc.body):
				t.Errorf("body %s, want %s", r.body, tc.body)
			}
			if tc.check != nil {
				tc.check(t, v)
			}
		})
	}
}

// sameQuery tells if two raw queries have the same values.
func sameQuery(t *testing.T, got, want string) bool {
	t.Helper()
	g, err := url.ParseQuery(got)
	if err != nil {
		t.Errorf("query %q: %v", got, err)
		return false
	}
	w, err := url.ParseQuery(want)
	if err != nil {
		t.Fatal(err)
	}
	if len(g) != len(w) {
		return false
	}
	for k, wv := range w {
		gv := g[k]
		if strings.Join(gv, "\x00") != strings.Join(wv, "\x00") {
			return false
		}
	}
	return true
}

// TestFakeHooks checks the shared routes of the fake daemon that call the
// hooks of the feature files: a create with an empty kit list works, the
// helpers parameter of a list is accepted, an unknown event format answers
// 400 as in the daemon, and the new cancellable kinds can be cancelled.
// The test file of each stub file in package clienttest checks the gate of
// its feature, for example that a create with kits answers 501.
func TestFakeHooks(t *testing.T) {
	c, srv := newTestClient(t)
	ctx := context.Background()

	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "codex", Kits: &[]api.KitRefArgs{}})
	if err != nil {
		t.Fatalf("create with an empty kit list: %v", err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Helpers: ptr(true)}); err != nil || len(list) != 1 {
		t.Errorf("list with helpers: %v, %v", list, err)
	}
	if s, err := c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Backend: ptr("gvisor")}); err != nil || s.Backend != "gvisor" {
		t.Errorf("settings change: %+v, %v", s, err)
	}

	// The event formats, with raw requests: the SDK sends only a valid
	// format.
	get := func(query string) *http.Response {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		t.Cleanup(cancel)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://sandpitd/v1/events?"+query, nil)
		resp, err := c.HTTPClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	if resp := get("format=yaml"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("format=yaml: HTTP %d, want 400", resp.StatusCode)
	}
	if resp := get("format=sandpit"); resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("format=sandpit: HTTP %d, %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	// An operation of a new cancellable kind can be cancelled. A recreate
	// cannot.
	srv.Lock()
	now := time.Now().UTC()
	srv.Operations["op-kit"] = &api.Operation{Id: "op-kit", Kind: api.OperationKindKitPull, State: api.OperationStateRunning, CreatedAt: now}
	srv.Operations["op-re"] = &api.Operation{Id: "op-re", Kind: api.OperationKindSandboxRecreate, State: api.OperationStateRunning, CreatedAt: now}
	srv.Unlock()
	if _, err := c.CancelOperation(ctx, "op-kit"); err != nil {
		t.Errorf("cancel kit.pull: %v", err)
	}
	if op, err := c.GetOperation(ctx, "op-kit"); err != nil || op.State != api.OperationStateFailed || op.Error == nil || op.Error.Code != CodeConflict {
		t.Errorf("cancelled kit.pull %+v, %v", op, err)
	}
	_, err = c.CancelOperation(ctx, "op-re")
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeConflict || !strings.Contains(e.Hint, "kit.pull") {
		t.Errorf("cancel sandbox.recreate: %#v", err)
	}
}

// TestUnauthenticatedAndForbidden checks the 401 and 403 answers: the
// codes, the reason, and the code from the status when the body is not an
// API error.
func TestUnauthenticatedAndForbidden(t *testing.T) {
	now := time.Now().UTC()
	c, _ := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/tokens":
			w.Header().Set("WWW-Authenticate", `Bearer realm="sandpit"`)
			writeTestJSON(w, http.StatusUnauthorized, api.Error{Code: CodeUnauthenticated, Message: "the request needs a valid token"})
		case "/v1/policy/org/reload":
			writeTestJSON(w, http.StatusForbidden, api.Error{Code: CodeForbidden, Reason: ptr(ReasonInsufficientScope),
				Message: "this request needs the admin scope; the token has the run scope"})
		case "/v1/system/remote":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "no token")
		case "/v1/operations/op-1":
			writeTestJSON(w, http.StatusOK, api.Operation{Id: "op-1", Kind: api.OperationKindSandboxRecreate, State: api.OperationStateFailed,
				CreatedAt: now, Error: &api.Error{Code: CodeForbidden, Reason: ptr(ReasonOrgLocked), Message: "locked by the organisation policy"}})
		}
	})
	ctx := context.Background()
	_, err := c.ListTokens(ctx)
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusUnauthorized || !IsUnauthenticated(err) || IsForbidden(err) || e.Reason != "" {
		t.Errorf("401: %#v", err)
	}
	_, err = c.ReloadOrgPolicy(ctx)
	if !errors.As(err, &e) || e.Status != http.StatusForbidden || !IsForbidden(err) || e.Reason != ReasonInsufficientScope || IsUnauthenticated(err) {
		t.Errorf("403: %#v", err)
	}
	_, err = c.RemoteAccess(ctx)
	if !errors.As(err, &e) || e.Code != CodeUnauthenticated || !strings.Contains(e.Message, "HTTP 401") {
		t.Errorf("401 with no API error: %#v", err)
	}
	_, err = c.Wait(ctx, "op-1")
	if !errors.As(err, &e) || e.Status != http.StatusForbidden || e.Reason != ReasonOrgLocked {
		t.Errorf("failed operation: %#v", err)
	}
	if statusForCode(CodeUnauthenticated) != http.StatusUnauthorized || codeForStatus(http.StatusUnauthorized) != CodeUnauthenticated ||
		codeForStatus(http.StatusForbidden) != CodeForbidden {
		t.Error("the code and the status of 401 and 403 do not match")
	}
}

// TestRetryOfNewCalls checks that a new POST goes again with the same
// Idempotency-Key after a broken connection. It also checks that
// CreateToken and CreateTLSClient send no key and do not go again: the
// daemon does not keep their answer.
func TestRetryOfNewCalls(t *testing.T) {
	var (
		mu    sync.Mutex
		drops = map[string]int{}
	)
	now := time.Now().UTC()
	c, requests := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		drop := drops[r.URL.Path] == 0
		drops[r.URL.Path]++
		mu.Unlock()
		if drop {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
		}
		writeTestJSON(w, http.StatusAccepted, api.Operation{Id: "op-1", Kind: api.OperationKindKitPull, State: api.OperationStatePending, CreatedAt: now})
	})
	ctx := context.Background()
	if _, err := c.PullKit(ctx, "docker.io/acme/kit:1"); err != nil {
		t.Fatalf("pull after a broken connection: %v", err)
	}
	reqs := requests()
	if len(reqs) != 2 || reqs[0].key == "" || reqs[0].key != reqs[1].key {
		t.Errorf("pull requests %+v, want two with the same key", reqs)
	}
	if _, err := c.CreateToken(ctx, api.TokenCreate{Name: "ci", Scope: api.TokenScopeRun}); err == nil {
		t.Error("CreateToken after a broken connection: no error")
	}
	if _, err := c.CreateTLSClient(ctx, api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRun}); err == nil {
		t.Error("CreateTLSClient after a broken connection: no error")
	}
	n := 0
	for _, r := range requests() {
		if r.path == "/v1/tokens" || r.path == "/v1/system/remote/tls-clients" {
			n++
			if r.key != "" {
				t.Errorf("%s: key %q, want none", r.path, r.key)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d token and TLS client requests, want 2 (no retry)", n)
	}
}

// decodeAs returns v as a *T, or fails the test.
func decodeAs[T any](t *testing.T, v any) *T {
	t.Helper()
	out, ok := v.(*T)
	if !ok || out == nil {
		t.Fatalf("value %#v, want a %T", v, out)
	}
	return out
}

// mustJSON returns the JSON text of v.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestIsOldDaemon(t *testing.T) {
	for _, tt := range []struct {
		status    int
		code, msg string
		want      bool
	}{
		{404, CodeNotFound, "no API endpoint POST /v1/secrets/global/github/verify", true},
		{405, CodeInvalid, "method POST is not allowed for /v1/policy/groups", true},
		{400, CodeInvalid, `bad JSON body: unknown field "hosts"`, true},
		{404, CodeNotFound, `no sandbox "account_work": the scope must be global or the name of a sandbox`, true},
		{404, CodeNotFound, `no sandbox "account-work": the scope must be global or the name of a sandbox`, false},
		{404, CodeNotFound, `secret "global/github" not found`, false},
		{400, CodeInvalid, "value is required and must not be empty", false},
		{400, CodeInvalid, `kit.yaml has an unknown field "hosts"`, false},
		{500, "internal", `bad JSON body: unknown field "hosts"`, false},
	} {
		err := fmt.Errorf("call: %w", &Error{Status: tt.status, Code: tt.code, Message: tt.msg})
		if got := IsOldDaemon(err); got != tt.want {
			t.Errorf("%d %s %q: %v, want %v", tt.status, tt.code, tt.msg, got, tt.want)
		}
	}
	if IsOldDaemon(nil) || IsOldDaemon(errors.New("no API endpoint GET /x")) {
		t.Error("an error that is not of the daemon")
	}
}

// TestAttachClosedAtOnce checks the attach to a daemon that closes the
// connection at once, for example because it stops: Wait tells it, and not a
// write error of Attach.
func TestAttachClosedAtOnce(t *testing.T) {
	c, srv := newTestClient(t)
	srv.AddSandbox(api.Sandbox{Name: "box"})
	srv.ExecFunc = func(*clienttest.ExecIO) int { return clienttest.DropAttach }
	x, err := c.CreateExec(t.Context(), "box", api.ExecCreate{Agent: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		s, err := c.Attach(t.Context(), x.Id, AttachOptions{Cols: 80, Rows: 24})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Wait(); !errors.Is(err, ErrNoExitCode) {
			t.Fatalf("err = %v, want ErrNoExitCode", err)
		}
	}
}

func TestUnknownField(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&Error{Status: 400, Message: `bad JSON body: unknown field "auto_remove"`}, "auto_remove"},
		{fmt.Errorf("create: %w", &Error{Status: 400, Message: `bad JSON body: unknown field "x"`}), "x"},
		{&Error{Status: 400, Message: `bad JSON body: unknown field "x`}, ""},
		{&Error{Status: 400, Message: "agent is required"}, ""},
		{&Error{Status: 404, Message: `unknown field "x"`}, ""},
		{errors.New(`unknown field "x"`), ""},
		{nil, ""},
	} {
		if got := UnknownField(tc.err); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}
