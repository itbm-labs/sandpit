package client

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client/clienttest"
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
		{host: "ssh://me@server", wantErr: ErrRemoteHost},
		{host: "tcp://server:2376", wantErr: ErrRemoteHost},
		{host: "unix://relative", wantErr: errors.New("bad")},
		{host: "server:22", wantErr: errors.New("bad")},
	}
	for _, tt := range tests {
		got, err := SocketPath(tt.host)
		if tt.wantErr != nil {
			if err == nil {
				t.Errorf("SocketPath(%q) = %q, want an error", tt.host, got)
			} else if errors.Is(tt.wantErr, ErrRemoteHost) && !errors.Is(err, ErrRemoteHost) {
				t.Errorf("SocketPath(%q) error = %v, want ErrRemoteHost", tt.host, err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("SocketPath(%q) = %q, %v; want %q", tt.host, got, err, tt.want)
		}
	}
	t.Setenv("SANDPIT_RUNTIME_DIR", "/tmp/rt")
	if got, _ := SocketPath(""); got != "/tmp/rt/sandpitd.sock" {
		t.Errorf("default socket = %q", got)
	}
	if _, err := New("ssh://x"); !errors.Is(err, ErrRemoteHost) {
		t.Errorf("New(ssh) error = %v", err)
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
	srv.FailPublish = &api.Error{Code: CodeNotImplemented, Message: "Port publishing comes in phase 9 of the Sandpit roadmap."}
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
	if err := c.UnpublishPortAddr(ctx, "box", "localhost", 8080); !hasCode(err, CodeInvalid) {
		t.Errorf("unpublish localhost: %v", err)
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
		{HostPort: 0, GuestPort: 3000},
		{HostPort: 8081, GuestPort: 70000},
		{HostIp: ptrTo("localhost"), HostPort: 8081, GuestPort: 3000},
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
}

// TestPutCustomSecret checks the custom body and the answer: a custom
// secret with its host and guest variables, and no value.
func TestPutCustomSecret(t *testing.T) {
	c, srv := newTestClient(t)
	ctx := context.Background()
	const value = "sk_test_custom-secret-value-456"
	spec := api.CustomSecretSpec{
		Host:   "api.stripe.com",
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
	if got.Custom.Host != spec.Host || got.Custom.Env == nil || strings.Join(*got.Custom.Env, ",") != "STRIPE_API_KEY,STRIPE_KEY" ||
		got.Custom.Prefix == nil || *got.Custom.Prefix != "sk_test_" {
		t.Errorf("custom = %+v", *got.Custom)
	}

	// Only host is required, so a minimal definition sends no env or prefix.
	if _, err := c.PutCustomSecret(ctx, "global", "internal", value, api.CustomSecretSpec{Host: "api.example.com"}); err != nil {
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
	if _, err := c.PutCustomSecret(ctx, "global", "anthropic", value, api.CustomSecretSpec{Host: "api.example.com"}); !hasCode(err, CodeInvalid) {
		t.Errorf("custom anthropic: err = %v", err)
	}
	if _, err := c.PutCustomSecret(ctx, "global", "short", "1234567", api.CustomSecretSpec{Host: "api.example.com"}); !hasCode(err, CodeInvalid) {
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
	deadline := time.Now().Add(5 * time.Second)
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
