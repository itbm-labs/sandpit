package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// restartHarness is a harness whose fake daemon closes the connection of
// each session when the session prints the text "one", and then stops.
// start starts a new fake daemon with the same sandboxes and sessions. next
// is the ExecFunc of the new daemon.
func restartHarness(t *testing.T, next func(x *clienttest.ExecIO) int) (h *harness, start func()) {
	t.Helper()
	h = newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.term.isTerm, h.term.cols, h.term.rows = true, 100, 30
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		_, _ = io.WriteString(x.Stdout, "one")
		go h.srv.Close()
		return clienttest.DropAttach
	}
	old := h.srv
	return h, func() {
		if err := os.MkdirAll(filepath.Dir(old.Socket), 0o700); err != nil {
			t.Error(err)
			return
		}
		srv, err := clienttest.StartAt(old.Socket)
		if err != nil {
			t.Error(err)
			return
		}
		t.Cleanup(func() {
			srv.Close()
			_ = os.RemoveAll(filepath.Dir(old.Socket))
		})
		old.Lock()
		defer old.Unlock()
		srv.Lock()
		defer srv.Unlock()
		srv.Sandboxes, srv.Execs, srv.ExecFunc = old.Sandboxes, old.Execs, next
		h.srv = srv
	}
}

func setReattachWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := reattachWait
	reattachWait = d
	t.Cleanup(func() { reattachWait = old })
}

// TestAttachDaemonRestart checks that an attach continues after a restart of
// the daemon, with the input that the user typed in the meantime.
func TestAttachDaemonRestart(t *testing.T) {
	h, start := restartHarness(t, func(x *clienttest.ExecIO) int {
		b := make([]byte, 64)
		n, _ := x.Stdin.Read(b)
		_, _ = io.WriteString(x.Stdout, "two "+string(b[:n]))
		return 7
	})
	pr, pw := io.Pipe()
	defer pw.Close()
	h.stdin = pr
	done := make(chan int, 1)
	go func() { done <- h.run("attach", "box") }()
	waitUntil(t, "the CLI tells that the connection closed", func() bool {
		return strings.Contains(h.errs(), "Lost the connection to the session.")
	})
	_, _ = pw.Write([]byte("typed"))
	h.term.mu.Lock()
	h.term.cols = 90
	h.term.mu.Unlock()
	start()
	if code := <-done; code != 7 {
		t.Fatalf("exit %d, want the exit code of the agent; stderr %q", code, h.errs())
	}
	if want := "one" + clearScreen + "two typed"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	if h.term.raw != 1 || h.term.restored != 1 {
		t.Errorf("raw %d restored %d", h.term.raw, h.term.restored)
	}
	h.srv.Lock()
	defer h.srv.Unlock()
	for _, x := range h.srv.Execs {
		// The first connection can close before the fake reads its size.
		if n := len(x.Resizes); x.Attaches != 2 || n == 0 || x.Resizes[n-1] != `{"cols":90,"rows":30}` {
			t.Errorf("attaches %d, sizes %v", x.Attaches, x.Resizes)
		}
	}
}

// TestAttachDaemonGone checks the end of an attach when no daemon comes
// back.
func TestAttachDaemonGone(t *testing.T) {
	setReattachWait(t, 300*time.Millisecond)
	h, _ := restartHarness(t, nil)
	h.mustRun(125, "attach", "box")
	if !strings.Contains(h.errs(), "Error: the connection to the daemon closed, and the daemon did not answer again within 300ms\n") ||
		!strings.Contains(h.errs(), "Attach again with: sandpit attach box") {
		t.Errorf("stderr = %q", h.errs())
	}
	if h.term.raw != 1 || h.term.restored != 1 {
		t.Errorf("raw %d restored %d", h.term.raw, h.term.restored)
	}
}

// TestAttachStopWait checks that Ctrl-C, the detach keys and a signal end
// the wait for the daemon.
func TestAttachStopWait(t *testing.T) {
	for name, tc := range map[string]struct {
		keys string
		sig  os.Signal
		code int
	}{
		"ctrl-c":       {keys: "x\x03", code: 130},
		"kitty ctrl-c": {keys: "\x1b[99;5u", code: 130},
		"detach keys":  {keys: "\x10\x11", code: 130},
		"signal":       {sig: syscall.SIGTERM, code: 143},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := restartHarness(t, nil)
			pr, pw := io.Pipe()
			defer pw.Close()
			h.stdin = pr
			done := make(chan int, 1)
			go func() { done <- h.run("attach", "box") }()
			waitUntil(t, "the CLI tells that the connection closed", func() bool {
				return strings.Contains(h.errs(), "Lost the connection to the session.")
			})
			if tc.sig != nil {
				h.signal(tc.sig)
			} else {
				_, _ = pw.Write([]byte(tc.keys))
			}
			select {
			case code := <-done:
				if code != tc.code {
					t.Errorf("exit %d, want %d", code, tc.code)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the attach did not end")
			}
			// A closed terminal gets no text. On Windows, its signal is
			// SIGTERM.
			gone := tc.sig != nil && tc.sig == sigHup
			if strings.Contains(h.errs(), "Attach again with: sandpit attach box") == gone {
				t.Errorf("stderr = %q", h.errs())
			}
		})
	}
}

// TestAttachConnectionsClose checks that the attach ends when the daemon
// closes each connection.
func TestAttachConnectionsClose(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	var n atomic.Int32
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		n.Add(1)
		return clienttest.DropAttach
	}
	h.mustRun(125, "attach", "box")
	if !strings.Contains(h.errs(), "the agent still runs in sandbox box") {
		t.Errorf("stderr = %q", h.errs())
	}
	if n.Load() != maxShortSessions+1 {
		t.Errorf("%d connections, want %d", n.Load(), maxShortSessions+1)
	}
}

// TestExecDoesNotAttachAgain checks that a command with no terminal does not
// connect again: its output would come two times.
func TestExecDoesNotAttachAgain(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	var n atomic.Int32
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		n.Add(1)
		_, _ = io.WriteString(x.Stdout, "line\n")
		return clienttest.DropAttach
	}
	h.mustRun(125, "exec", "box", "--", "make")
	if n.Load() != 1 || h.out() != "line\n" || !strings.Contains(h.errs(), "the command still runs in sandbox box") {
		t.Errorf("%d connections, stdout %q, stderr %q", n.Load(), h.out(), h.errs())
	}
}

// TestSessionInput checks the input of two connections: no input goes to
// the old connection after its end, and only one of them gets the end of the
// input.
func TestSessionInput(t *testing.T) {
	pr, pw := io.Pipe()
	in := newSessionInput(pr, nil)
	defer in.close()
	first := in.next()
	b := make([]byte, 16)
	_, _ = pw.Write([]byte("ab"))
	if n, err := first.Read(b[:1]); n != 1 || err != nil || b[0] != 'a' {
		t.Fatalf("read %q, %v", b[:n], err)
	}
	stop := in.suspend()
	if _, err := first.Read(b); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("the old connection still reads: %v", err)
	}
	_, _ = pw.Write([]byte("cd"))
	second := in.next()
	if n, err := io.ReadFull(second, b[:3]); err != nil || string(b[:n]) != "bcd" {
		t.Fatalf("read %q, %v; want the rest and the new input", b[:n], err)
	}
	select {
	case <-stop:
		t.Fatal("the wait stopped with no stop key")
	default:
	}
	pw.Close()
	if _, err := second.Read(b); err != io.EOF {
		t.Fatalf("err = %v, want EOF", err)
	}
	third := in.next()
	got := make(chan error, 1)
	go func() {
		_, err := third.Read(b)
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("the third connection got %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	in.close()
	if err := <-got; !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("err = %v", err)
	}
}

// TestSessionInputLimit checks that input between two connections has a
// limit, and that Ctrl-C works also after it.
func TestSessionInputLimit(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	in := newSessionInput(pr, nil)
	defer in.close()
	stop := in.suspend()
	for range 8 {
		_, _ = pw.Write(make([]byte, 32<<10))
	}
	_, _ = pw.Write([]byte{0x03})
	select {
	case <-stop:
	case <-time.After(5 * time.Second):
		t.Fatal("Ctrl-C did not stop the wait")
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if len(in.buf) > maxTypeAhead {
		t.Errorf("%d bytes of input wait, want at most %d", len(in.buf), maxTypeAhead)
	}
}
