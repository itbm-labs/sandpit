package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

var errConnClosed = errors.New("fake stream closed")

// fakeConn is a Conn for tests. The test sends page frames with send and
// reads app frames with next.
type fakeConn struct {
	ctx    context.Context
	cancel context.CancelFunc
	in     chan []byte
	out    chan []byte
	// release, when not nil, holds each Send until it is closed.
	release chan struct{}
}

func newConn() *fakeConn {
	ctx, cancel := context.WithCancel(context.Background())
	return &fakeConn{ctx: ctx, cancel: cancel, in: make(chan []byte, 16), out: make(chan []byte, 4096)}
}

func (c *fakeConn) Receive() ([]byte, error) {
	select {
	case b := <-c.in:
		return b, nil
	case <-c.ctx.Done():
		return nil, errConnClosed
	}
}

func (c *fakeConn) Send(b []byte) error {
	if c.release != nil {
		select {
		case <-c.release:
		case <-c.ctx.Done():
			return errConnClosed
		}
	}
	select {
	case <-c.ctx.Done():
		return errConnClosed
	default:
	}
	select {
	case c.out <- b:
		return nil
	case <-c.ctx.Done():
		return errConnClosed
	}
}

func (c *fakeConn) Close() error { c.cancel(); return nil }

func (c *fakeConn) Context() context.Context { return c.ctx }

func (c *fakeConn) send(b []byte) { c.in <- b }

func (c *fakeConn) sendJSON(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	c.send(b)
}

// next returns the next frame from the app, or fails after 5 seconds.
func (c *fakeConn) next(t *testing.T) []byte {
	t.Helper()
	select {
	case b := <-c.out:
		return b
	case <-time.After(5 * time.Second):
		t.Fatal("no frame from the app")
		return nil
	}
}

// until reads frames until one of type typ, and returns the output of
// the FrameStdout frames before it and the payload of the last frame.
func (c *fakeConn) until(t *testing.T, typ byte) (string, []byte) {
	t.Helper()
	var out strings.Builder
	for {
		b := c.next(t)
		if len(b) == 0 {
			t.Fatal("empty frame from the app")
		}
		if b[0] == typ {
			return out.String(), b[1:]
		}
		switch b[0] {
		case FrameStdout, FrameStderr:
			out.Write(b[1:])
		default:
			t.Fatalf("unexpected frame %d: %q", b[0], b[1:])
		}
	}
}

type env struct {
	fake *clienttest.Server
	set  *services.Set
	h    *AttachHandler
}

func newEnv(t *testing.T, exec func(*clienttest.ExecIO) int) *env {
	t.Helper()
	fake := clienttest.New(t)
	fake.AddSandbox(api.Sandbox{Name: "demo", Agent: "claude"})
	if exec != nil {
		fake.Lock()
		fake.ExecFunc = exec
		fake.Unlock()
	}
	c, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	set, err := services.New(services.Deps{Client: c, Paths: paths.Paths{ConfigDir: dir, DataDir: dir, StateDir: dir, RuntimeDir: dir}})
	if err != nil {
		t.Fatal(err)
	}
	h := NewAttachHandler(c, set.Execs, nil)
	h.OpenTimeout = 5 * time.Second
	return &env{fake: fake, set: set, h: h}
}

func (e *env) open(t *testing.T) string {
	t.Helper()
	info, err := e.set.Terminal.Open(t.Context(), "demo", services.TerminalShell, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if info.Stream != services.StreamAttach {
		t.Errorf("stream = %q", info.Stream)
	}
	return info.ExecID
}

// serve runs Serve in a goroutine. The returned channel closes when
// Serve returns.
func (e *env) serve(conn Conn) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.h.Serve(conn)
	}()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Serve did not return")
	}
}

func (e *env) exec(t *testing.T, id string) clienttest.Exec {
	t.Helper()
	x, ok := e.fake.Exec(id)
	if !ok {
		t.Fatalf("the fake has no exec %s", id)
	}
	return x
}

func TestAttachEcho(t *testing.T) {
	e := newEnv(t, nil) // DefaultExec copies stdin to stdout.
	id := e.open(t)
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, OpenRequest{ExecID: id, Cols: 100, Rows: 30})
	conn.send(append([]byte{FrameStdin}, "hello from the page\n"...))
	var got string
	for !strings.Contains(got, "hello from the page\n") {
		b := conn.next(t)
		if b[0] != FrameStdout {
			t.Fatalf("frame %d: %q", b[0], b[1:])
		}
		got += string(b[1:])
	}
	// The page closes the stream: the app detaches, and the session
	// keeps running.
	conn.Close()
	waitDone(t, done)
	x := e.exec(t, id)
	if !x.Running || x.ExitCode != nil {
		t.Errorf("the session ended after a detach: %+v", x.Exec)
	}
	if len(x.Resizes) == 0 || x.Resizes[0] != `{"cols":100,"rows":30}` {
		t.Errorf("resizes = %q", x.Resizes)
	}
	if e.h.Open() != 0 {
		t.Errorf("%d streams are open", e.h.Open())
	}
}

func TestAttachExit(t *testing.T) {
	e := newEnv(t, func(x *clienttest.ExecIO) int {
		fmt.Fprint(x.Stdout, "hi\r\n")
		fmt.Fprint(x.Stderr, "oops\r\n")
		return 3
	})
	id := e.open(t)
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, OpenRequest{ExecID: id})
	out, payload := conn.until(t, FrameExit)
	if out != "hi\r\noops\r\n" {
		t.Errorf("output = %q", out)
	}
	var ex struct {
		ExitCode int `json:"exit_code"`
	}
	if err := json.Unmarshal(payload, &ex); err != nil || ex.ExitCode != 3 {
		t.Errorf("exit frame = %q", payload)
	}
	waitDone(t, done)
	if conn.ctx.Err() == nil {
		t.Errorf("the stream is still open")
	}
}

func TestAttachResizeAndSignal(t *testing.T) {
	e := newEnv(t, func(x *clienttest.ExecIO) int {
		fmt.Fprint(x.Stdout, "ready\n")
		select {
		case sig := <-x.Signals:
			fmt.Fprintln(x.Stdout, "got", sig)
			return 130
		case <-x.Ctx.Done():
			return 0
		}
	})
	id := e.open(t)
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, OpenRequest{ExecID: id})
	if out, _ := conn.until(t, FrameStdout); out != "" {
		t.Fatalf("output before ready: %q", out)
	}
	conn.send(append([]byte{FrameResize}, `{"cols":132,"rows":43}`...))
	conn.send(append([]byte{FrameSignal}, `{"signal":"SIGINT"}`...))
	out, payload := conn.until(t, FrameExit)
	if out != "got SIGINT\n" || string(payload) != `{"exit_code":130}` {
		t.Errorf("output %q, exit %q", out, payload)
	}
	waitDone(t, done)
	x := e.exec(t, id)
	if len(x.Resizes) != 1 || x.Resizes[0] != `{"cols":132,"rows":43}` || len(x.Signals) != 1 || x.Signals[0] != "SIGINT" {
		t.Errorf("resizes %q, signals %q", x.Resizes, x.Signals)
	}
}

func TestAttachRefusesUnknownExec(t *testing.T) {
	e := newEnv(t, nil)
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, OpenRequest{ExecID: "0123456789ab.1"})
	b := conn.next(t)
	if b[0] != FrameError || !strings.Contains(string(b[1:]), "not known") {
		t.Errorf("frame = %q", b)
	}
	waitDone(t, done)
	if len(e.fake.RequestsTo("GET", "/v1/execs/0123456789ab.1/attach")) != 0 {
		t.Errorf("the app attached to a session that it did not open")
	}
}

func TestAttachRefusesBadOpen(t *testing.T) {
	e := newEnv(t, nil)
	id := e.open(t)
	for _, first := range []string{`{"exec_id":"` + id + `","cmd":["sh"]}`, `not json`, `{"exec_id":"` + id + `","cols":5000,"rows":1}`} {
		conn := newConn()
		done := e.serve(conn)
		conn.send([]byte(first))
		if b := conn.next(t); b[0] != FrameError {
			t.Errorf("%s: frame = %q", first, b)
		}
		waitDone(t, done)
	}
	if x := e.exec(t, id); x.Attaches != 0 {
		t.Errorf("the app attached %d times", x.Attaches)
	}
}

func TestAttachDaemonError(t *testing.T) {
	e := newEnv(t, nil)
	id := e.open(t)
	e.fake.Lock()
	delete(e.fake.Execs, id)
	e.fake.Unlock()
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, OpenRequest{ExecID: id})
	b := conn.next(t)
	if b[0] != FrameError || !strings.Contains(string(b[1:]), "not found") {
		t.Errorf("frame = %q", b)
	}
	waitDone(t, done)
}

func TestAttachOpenTimeout(t *testing.T) {
	e := newEnv(t, nil)
	e.h.OpenTimeout = 50 * time.Millisecond
	conn := newConn()
	start := time.Now()
	done := e.serve(conn)
	waitDone(t, done)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Serve waited %v", d)
	}
	if conn.ctx.Err() == nil || e.h.Open() != 0 {
		t.Errorf("the stream is still open")
	}
}

func TestAttachBadFrameDetaches(t *testing.T) {
	cases := [][]byte{
		{5},
		{FrameStdout, 'x'},
		append([]byte{FrameStdin}, bytes.Repeat([]byte("a"), MaxStdin+1)...),
		append([]byte{FrameResize}, `{"cols":0,"rows":0}`...),
		append([]byte{FrameSignal}, `{"signal":"SIGKILL"}`...),
	}
	for _, frame := range cases {
		e := newEnv(t, nil)
		id := e.open(t)
		conn := newConn()
		done := e.serve(conn)
		conn.sendJSON(t, OpenRequest{ExecID: id})
		conn.send(frame)
		_, msg := conn.until(t, FrameError)
		waitDone(t, done)
		x := e.exec(t, id)
		if !x.Running || len(x.Signals) != 0 {
			t.Errorf("frame %.20q: the session got the frame or ended (%s)", frame, msg)
		}
	}
}

func TestAttachTerminalCloseClosesStream(t *testing.T) {
	e := newEnv(t, nil)
	id := e.open(t)
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, OpenRequest{ExecID: id})
	conn.send(append([]byte{FrameStdin}, "x"...))
	conn.next(t)
	if err := e.set.Terminal.Close(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	if conn.ctx.Err() == nil {
		t.Errorf("the stream is still open")
	}
	if x := e.exec(t, id); !x.Running {
		t.Errorf("the session ended")
	}
}

func TestAttachStreamLimit(t *testing.T) {
	e := newEnv(t, nil)
	var conns []*fakeConn
	var dones []<-chan struct{}
	for range MaxStreams {
		c := newConn()
		conns = append(conns, c)
		dones = append(dones, e.serve(c))
	}
	deadline := time.Now().Add(5 * time.Second)
	for e.h.Open() < MaxStreams && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	extra := newConn()
	done := e.serve(extra)
	b := extra.next(t)
	if b[0] != FrameError || !strings.Contains(string(b[1:]), "16 open terminal streams") {
		t.Errorf("frame = %q", b)
	}
	waitDone(t, done)
	for i, c := range conns {
		c.Close()
		waitDone(t, dones[i])
	}
	if e.h.Open() != 0 {
		t.Errorf("%d streams are open", e.h.Open())
	}
}

func TestAttachOutputChunks(t *testing.T) {
	big := bytes.Repeat([]byte("0123456789abcdef"), 200<<10/16)
	e := newEnv(t, func(x *clienttest.ExecIO) int {
		_, _ = x.Stdout.Write(big)
		return 0
	})
	id := e.open(t)
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, OpenRequest{ExecID: id})
	var got []byte
	for {
		b := conn.next(t)
		if b[0] == FrameExit {
			break
		}
		if b[0] != FrameStdout || len(b)-1 > MaxOutputChunk {
			t.Fatalf("frame %d of %d bytes", b[0], len(b)-1)
		}
		got = append(got, b[1:]...)
	}
	if !bytes.Equal(got, big) {
		t.Errorf("got %d bytes, want %d", len(got), len(big))
	}
	waitDone(t, done)
}

func TestAttachBackPressure(t *testing.T) {
	const total = 16 << 20
	var written atomic.Int64
	e := newEnv(t, func(x *clienttest.ExecIO) int {
		chunk := bytes.Repeat([]byte("x"), 64<<10)
		for written.Load() < total {
			if _, err := x.Stdout.Write(chunk); err != nil {
				return 1
			}
			written.Add(int64(len(chunk)))
		}
		return 0
	})
	id := e.open(t)
	conn := newConn()
	conn.release = make(chan struct{})
	done := e.serve(conn)
	conn.sendJSON(t, OpenRequest{ExecID: id})
	time.Sleep(500 * time.Millisecond)
	if n := written.Load(); n >= total/2 {
		t.Fatalf("the command wrote %d bytes while the page took nothing", n)
	}
	close(conn.release)
	var got int
	for {
		b := conn.next(t)
		if b[0] == FrameExit {
			break
		}
		got += len(b) - 1
	}
	if got != total {
		t.Errorf("the page got %d bytes, want %d", got, total)
	}
	waitDone(t, done)
}

// TestAttachSessionEndsDuringInput checks that the exit frame comes also
// when the page sends input while the command ends.
func TestAttachSessionEndsDuringInput(t *testing.T) {
	e := newEnv(t, func(x *clienttest.ExecIO) int {
		buf := make([]byte, 1)
		_, _ = io.ReadFull(x.Stdin, buf)
		return 7
	})
	id := e.open(t)
	conn := newConn()
	done := e.serve(conn)
	conn.sendJSON(t, OpenRequest{ExecID: id})
	for range 8 {
		conn.send(append([]byte{FrameStdin}, 'q'))
	}
	_, payload := conn.until(t, FrameExit)
	if string(payload) != `{"exit_code":7}` {
		t.Errorf("exit frame = %q", payload)
	}
	waitDone(t, done)
}
