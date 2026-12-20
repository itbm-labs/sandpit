package cli

import (
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client/clienttest"
)

// TestTUIRefusals checks that sandpit tui does not start with no terminal,
// with --no-input or with a short --refresh, and that it does not connect
// to the daemon then.
func TestTUIRefusals(t *testing.T) {
	tests := []struct {
		name   string
		isTerm bool
		args   []string
		want   string
	}{
		{"no terminal", false, []string{"tui"}, "sandpit tui needs a terminal"},
		{"no input", true, []string{"--no-input", "tui"}, "sandpit tui is interactive, so it does not run with --no-input"},
		{"short refresh", true, []string{"tui", "--refresh", "100ms"}, "--refresh must be 500ms or more"},
		{"argument", true, []string{"tui", "box"}, "sandpit tui takes no arguments"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.term.isTerm = tt.isTerm
			h.mustRun(exitSandpit, tt.args...)
			if !strings.Contains(h.errs(), tt.want) {
				t.Errorf("stderr = %q, want %q", h.errs(), tt.want)
			}
			if h.out() != "" {
				t.Errorf("stdout = %q, want nothing", h.out())
			}
			h.srv.Lock()
			n := len(h.srv.Requests)
			h.srv.Unlock()
			if n != 0 {
				t.Errorf("sandpit tui sent %d requests", n)
			}
		})
	}
}

// TestTUIUnknownSandbox checks that --sandbox with a sandbox that does not
// exist fails before the dashboard takes the screen.
func TestTUIUnknownSandbox(t *testing.T) {
	h := newHarness(t)
	h.term.isTerm = true
	h.mustRun(exitSandpit, "tui", "--sandbox", "nosuch")
	if !strings.Contains(h.errs(), `"nosuch"`) || h.out() != "" {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
}

// TestTUIDaemonDown checks that sandpit tui fails before it takes the
// screen when the daemon does not answer.
func TestTUIDaemonDown(t *testing.T) {
	h := newHarness(t)
	h.term.isTerm = true
	h.srv.Close()
	h.mustRun(exitSandpit, "tui")
	if h.out() != "" || !strings.Contains(h.errs(), "daemon") {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
}

// TestTUIQuit checks that the dashboard shows the sandbox of --sandbox and
// that q ends it with exit code 0. --sandbox takes an ID as well as a name.
func TestTUIQuit(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Id: "0123456789ab", Name: "box", Agent: "claude", State: api.SandboxStateRunning})
	h.term.isTerm = true
	h.env["NO_COLOR"] = "1"
	in, inW := io.Pipe()
	defer inW.Close()
	h.stdin = in
	done := make(chan int, 1)
	go func() { done <- h.run("tui", "--sandbox", "0123456789ab", "--refresh", "1s") }()
	// --sandbox opens the details of the sandbox. With an error (for
	// example "Cannot show the sandbox"), the info line shows the error
	// and not the state.
	waitUntil(t, "the dashboard shows the sandbox", func() bool {
		return strings.Contains(h.out(), "box is running.")
	})
	if _, err := inW.Write([]byte("q")); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d, want 0; stderr %q", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sandpit tui did not end after q")
	}
	if regexp.MustCompile(`\x1b\[[0-9;:]*m`).MatchString(h.out()) {
		t.Errorf("the output with NO_COLOR has colours: %q", h.out())
	}
	if n := len(h.srv.RequestsTo("GET", "/v1/sandboxes/0123456789ab")); n == 0 {
		t.Error("sandpit tui --sandbox ID did not check the sandbox")
	}
}

// tuiAttachHarness starts sandpit tui --sandbox box with a pipe as stdin.
// The input is a pipe file, as a terminal is, so that the attach can stop
// its read. It returns the write end of the pipe and the channel of the
// exit code.
func tuiAttachHarness(t *testing.T, state api.SandboxState) (*harness, *os.File, <-chan int) {
	t.Helper()
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Id: "0123456789ab", Name: "box", Agent: "claude", State: state})
	h.term.isTerm = true
	h.term.cols, h.term.rows = 100, 30
	h.env["NO_COLOR"] = "1"
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		w.Close()
		r.Close()
	})
	h.stdin = r
	done := make(chan int, 1)
	go func() { done <- h.run("tui", "--sandbox", "box", "--refresh", "1s") }()
	waitUntil(t, "the dashboard shows the sandbox", func() bool {
		return strings.Contains(h.out(), "box is "+string(state)+".")
	})
	return h, w, done
}

func waitExit(t *testing.T, h *harness, done <-chan int, want int) {
	t.Helper()
	select {
	case code := <-done:
		if code != want {
			t.Fatalf("exit %d, want %d; stderr %q", code, want, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sandpit tui did not end")
	}
}

func typeKeys(t *testing.T, w *os.File, keys string) {
	t.Helper()
	if _, err := w.WriteString(keys); err != nil {
		t.Fatal(err)
	}
}

// TestTUIAttach checks the a key: the dashboard gives the terminal to the
// agent session, Ctrl-P Ctrl-Q goes back to the dashboard, and the attach
// does not keep a read of stdin. The next key goes to the dashboard.
func TestTUIAttach(t *testing.T) {
	h, w, done := tuiAttachHarness(t, api.SandboxStateRunning)
	typeKeys(t, w, "a")
	waitUntil(t, "the attach starts", func() bool {
		return strings.Contains(h.errs(), "Attached to box. Press Ctrl-P Ctrl-Q to go back to the dashboard.")
	})
	typeKeys(t, w, "hello-agent")
	waitUntil(t, "the agent session gets the input", func() bool {
		return strings.Contains(h.out(), "hello-agent")
	})
	typeKeys(t, w, "\x10\x11")
	waitUntil(t, "the dashboard comes back", func() bool {
		return strings.Contains(h.out(), "Back from the agent session of box.")
	})
	// q goes to the dashboard, not to a read of the attach that waits.
	typeKeys(t, w, "q")
	waitExit(t, h, done, 0)

	h.srv.Lock()
	var execs []*clienttest.Exec
	for _, x := range h.srv.Execs {
		execs = append(execs, x)
	}
	h.srv.Unlock()
	if len(execs) != 1 {
		t.Fatalf("%d execs, want 1", len(execs))
	}
	req := execs[0].Request
	if req.Agent == nil || !*req.Agent || req.Tty == nil || !*req.Tty || req.Stdin == nil || !*req.Stdin || req.Cmd != nil {
		t.Errorf("exec request = %+v, want the agent session with a TTY and stdin", req)
	}
	if req.Cols == nil || *req.Cols != 100 || req.Rows == nil || *req.Rows != 30 {
		t.Errorf("exec size = %v x %v, want 100 x 30", req.Cols, req.Rows)
	}
	h.term.mu.Lock()
	raw, restored := h.term.raw, h.term.restored
	h.term.mu.Unlock()
	if raw != 1 || restored != 1 {
		t.Errorf("raw mode %d times, restored %d times; want 1 and 1", raw, restored)
	}
	if strings.Contains(h.errs(), "Detached from") {
		t.Errorf("the detach message went to the terminal: %q", h.errs())
	}
}

// TestTUIShell checks the t key: it starts a stopped sandbox, opens a login
// shell, and the end of the shell goes back to the dashboard.
func TestTUIShell(t *testing.T) {
	h, w, done := tuiAttachHarness(t, api.SandboxStateStopped)
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		_, _ = io.WriteString(x.Stdout, "shell-ready\n")
		buf := make([]byte, 64)
		for {
			n, err := x.Stdin.Read(buf)
			if err != nil || strings.Contains(string(buf[:n]), "exit") {
				return 3
			}
		}
	}
	typeKeys(t, w, "t")
	waitUntil(t, "the shell starts", func() bool {
		return strings.Contains(h.out(), "shell-ready")
	})
	if !strings.Contains(h.errs(), "Opened a shell in box.") {
		t.Errorf("stderr = %q, want the shell message", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/start")); n != 1 {
		t.Errorf("%d start requests, want 1", n)
	}
	typeKeys(t, w, "exit")
	// The exit code 3 of the shell is not an error of the dashboard.
	waitUntil(t, "the dashboard comes back", func() bool {
		return strings.Contains(h.out(), "Back from the shell in box.")
	})
	typeKeys(t, w, "q")
	waitExit(t, h, done, 0)

	h.srv.Lock()
	defer h.srv.Unlock()
	for _, x := range h.srv.Execs {
		if x.Request.Agent != nil || x.Request.Cmd == nil || !slices.Equal(*x.Request.Cmd, tuiShell) {
			t.Errorf("exec request = %+v, want the login shell", x.Request)
		}
	}
}

// TestTUIAttachSignal checks that an end signal during an attach ends the
// attach and then the dashboard, with the exit code of the signal.
func TestTUIAttachSignal(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			h, w, done := tuiAttachHarness(t, api.SandboxStateRunning)
			typeKeys(t, w, "a")
			waitUntil(t, "the attach starts", func() bool {
				return strings.Contains(h.errs(), "Attached to box.")
			})
			waitUntil(t, "the attach waits for signals", func() bool { return h.signal(sig) })
			waitExit(t, h, done, signalExit(sig))
		})
	}
}

// TestAttachInput checks that stop ends a read of a pipe file that waits,
// and that a read after stop reads nothing. A reader that is not a file
// cannot stop a read: stop then returns false, and the read ends at the
// next input.
func TestAttachInput(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		in, err := newAttachInput(r)
		if err != nil {
			t.Fatal(err)
		}
		read := make(chan error, 1)
		go func() {
			_, err := in.Read(make([]byte, 8))
			read <- err
		}()
		waitUntil(t, "the read starts", func() bool {
			in.mu.Lock()
			defer in.mu.Unlock()
			return in.reads == 1
		})
		if !in.stop(5 * time.Second) {
			t.Fatal("stop did not end the read")
		}
		if err := <-read; err == nil {
			t.Error("the stopped read returned no error")
		}
		if _, err := w.WriteString("key"); err != nil {
			t.Fatal(err)
		}
		if n, err := in.Read(make([]byte, 8)); n != 0 || err == nil {
			t.Errorf("read after stop = %d, %v; want 0 and an error", n, err)
		}
		// The key stays in the pipe for the next reader.
		buf := make([]byte, 8)
		if n, _ := r.Read(buf); string(buf[:n]) != "key" {
			t.Errorf("pipe has %q, want key", buf[:n])
		}
	})
	t.Run("not a file", func(t *testing.T) {
		r, w := io.Pipe()
		defer r.Close()
		in, err := newAttachInput(r)
		if err != nil {
			t.Fatal(err)
		}
		read := make(chan error, 1)
		go func() {
			_, err := in.Read(make([]byte, 8))
			read <- err
		}()
		waitUntil(t, "the read starts", func() bool {
			in.mu.Lock()
			defer in.mu.Unlock()
			return in.reads == 1
		})
		if in.stop(10 * time.Millisecond) {
			t.Fatal("stop returned true with a read that waits")
		}
		if _, err := w.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		if err := <-read; err == nil {
			t.Error("the read after stop returned no error")
		}
		select {
		case <-in.idle:
		case <-time.After(5 * time.Second):
			t.Fatal("the last read did not close the reader")
		}
	})
}
