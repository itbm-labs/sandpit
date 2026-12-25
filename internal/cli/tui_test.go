package cli

import (
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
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
		return h.shows("box is running.")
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

// ansiCSI matches a control sequence of the terminal, for example a colour
// or a cursor move.
var ansiCSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

// shows tells if the dashboard wrote text. It ignores the control sequences:
// the renderer can put one in the middle of a text, for example to insert
// characters before the rest of the line comes.
func (h *harness) shows(text string) bool {
	return strings.Contains(ansiCSI.ReplaceAllString(h.out(), ""), text)
}

// tuiAttachHarness starts sandpit tui --sandbox box with a pipe as stdin.
// The input is a pipe file, as a terminal is, so that the attach can stop
// its read. On Windows, only the read of a console can stop, so the input is
// a pipe in memory there: see typeNext. It returns the write end of the pipe
// and the channel of the exit code.
func tuiAttachHarness(t *testing.T, state api.SandboxState) (*harness, io.Writer, <-chan int) {
	t.Helper()
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Id: "0123456789ab", Name: "box", Agent: "claude", State: state})
	h.term.isTerm = true
	h.term.cols, h.term.rows = 100, 30
	h.env["NO_COLOR"] = "1"
	var r io.ReadCloser
	var w io.WriteCloser
	if stopsPipeRead {
		var err error
		if r, w, err = os.Pipe(); err != nil {
			t.Fatal(err)
		}
	} else {
		r, w = io.Pipe()
	}
	t.Cleanup(func() {
		w.Close()
		r.Close()
	})
	h.stdin = r
	done := make(chan int, 1)
	go func() { done <- h.run("tui", "--sandbox", "box", "--refresh", "1s") }()
	waitUntil(t, "the dashboard shows the sandbox", func() bool {
		return h.shows("box is " + string(state) + ".")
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

func typeKeys(t *testing.T, w io.Writer, keys string) {
	t.Helper()
	if _, err := io.WriteString(w, keys); err != nil {
		t.Fatal(err)
	}
}

// stopsPipeRead tells if this system can stop a read of a pipe that waits.
// Windows can stop only the read of a console.
var stopsPipeRead = runtime.GOOS != "windows"

// typeNext types the first keys after the terminal went from the dashboard
// to a session, or back. Where the read of a pipe cannot stop, the reader
// before still waits for one input. A NUL character ends that read, and the
// write returns only when a reader has it. The dashboard and the sessions of
// the tests ignore the character.
func typeNext(t *testing.T, w io.Writer, keys string) {
	t.Helper()
	if !stopsPipeRead {
		typeKeys(t, w, "\x00")
	}
	typeKeys(t, w, keys)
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
	typeNext(t, w, "hello-agent")
	waitUntil(t, "the agent session gets the input", func() bool {
		return strings.Contains(h.out(), "hello-agent")
	})
	typeKeys(t, w, "\x10\x11")
	waitUntil(t, "the dashboard comes back", func() bool {
		return h.shows("Back from the agent session of box.")
	})
	// q goes to the dashboard, not to a read of the attach that waits.
	typeNext(t, w, "q")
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

// TestTUIContinue checks the c key: a stopped sandbox starts with no agent
// session, and then the agent goes on with its last conversation. An agent
// that runs keeps its conversation, and the CLI says so.
func TestTUIContinue(t *testing.T) {
	h, w, done := tuiAttachHarness(t, api.SandboxStateStopped)
	h.srv.Lock()
	h.srv.Conversation = true
	h.srv.Unlock()
	back := func(n int) {
		t.Helper()
		waitUntil(t, "the attach starts", func() bool {
			return strings.Count(h.errs(), "Attached to box.") == n
		})
		typeNext(t, w, "\x10\x11")
		waitUntil(t, "the dashboard comes back", func() bool {
			h.term.mu.Lock()
			defer h.term.mu.Unlock()
			return h.term.restored == n
		})
	}
	typeKeys(t, w, "c")
	back(1)
	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes/box/start")
	if len(reqs) != 1 || !strings.Contains(reqs[0].Query, "start_agent=false") {
		t.Errorf("start requests %+v, want one with no agent session", reqs)
	}
	if strings.Contains(h.errs(), "runs already") {
		t.Errorf("stderr = %q", h.errs())
	}
	typeNext(t, w, "c")
	back(2)
	if !strings.Contains(h.errs(), "The agent of sandbox box runs already, so it goes on with its current conversation.") {
		t.Errorf("stderr = %q, want that the agent runs", h.errs())
	}
	typeNext(t, w, "q")
	waitExit(t, h, done, 0)

	h.srv.Lock()
	defer h.srv.Unlock()
	resumed := 0
	for _, x := range h.srv.Execs {
		if x.Request.Agent == nil || !*x.Request.Agent || x.Request.Cmd != nil {
			t.Errorf("exec request = %+v, want the agent session", x.Request)
		}
		if x.Request.Resume != nil && *x.Request.Resume {
			resumed++
		}
	}
	if resumed != 1 {
		t.Errorf("%d execs continued the conversation, want 1", resumed)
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
	typeNext(t, w, "exit")
	// The exit code 3 of the shell is not an error of the dashboard.
	waitUntil(t, "the dashboard comes back", func() bool {
		return h.shows("Back from the shell in box.")
	})
	typeNext(t, w, "q")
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

// tuiEditorHarness starts sandpit tui with the editor harness and a pipe
// as stdin. The fake daemon has the running sandbox box and the sandbox
// nowork, which has no working folder.
func tuiEditorHarness(t *testing.T, args ...string) (*editorEnv, *os.File, <-chan int) {
	t.Helper()
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateRunning, Workdir: ptr("/home/agent/workspace")})
	e.srv.AddSandbox(api.Sandbox{Name: "nowork", Agent: "claude", State: api.SandboxStateRunning})
	e.term.isTerm = true
	e.term.cols, e.term.rows = 100, 30
	e.env["NO_COLOR"] = "1"
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		w.Close()
		r.Close()
	})
	e.stdin = r
	done := make(chan int, 1)
	go func() { done <- e.run(append([]string{"tui", "--refresh", "1s"}, args...)...) }()
	waitUntil(t, "the dashboard shows the sandboxes", func() bool {
		return strings.Contains(e.out(), "2 sandboxes, 2 running")
	})
	return e, w, done
}

// TestTUIEditor checks the key e: the dashboard gives the terminal to
// sandpit editor open, which asks for the Include line, and comes back
// with the result. After a warning or an error, Enter goes back to the
// dashboard.
func TestTUIEditor(t *testing.T) {
	e, w, done := tuiEditorHarness(t)
	question := "so that ssh and the editor find the sandboxes?"

	typeKeys(t, w, "e")
	waitUntil(t, "the Include question", func() bool { return strings.Contains(e.errs(), question) })
	typeKeys(t, w, "y\n")
	waitUntil(t, "the dashboard comes back", func() bool {
		return strings.Contains(e.out(), "Opened box in the editor.")
	})
	for _, s := range []string{"Added the Include line of sandpit editor to ", "Opened box in VS Code. The SSH host is box.sandpit."} {
		if !strings.Contains(e.errs(), s) {
			t.Errorf("stderr = %q, want %q", e.errs(), s)
		}
	}
	if strings.Contains(e.errs(), "Press Enter") {
		t.Errorf("the dashboard waited for Enter with no warning: %q", e.errs())
	}
	if ok, err := editor.Included(e.userConfig, e.files); err != nil || !ok {
		t.Errorf("%s = %q, want the Include line", e.userConfig, e.read(e.userConfig))
	}
	uri := "vscode-remote://ssh-remote+box.sandpit/home/agent/workspace"
	if got := e.runner.starts(); len(got) != 1 || !slices.Equal(got[0], []string{e.code, "--folder-uri", uri}) {
		t.Fatalf("started %q, want the editor with %s", got, uri)
	}

	// The policy blocks the server hosts: the warning stays on the
	// terminal until Enter. The Include line is there, so no question.
	e.srv.Lock()
	e.srv.CheckResult = &api.PolicyCheckResult{Decision: api.PolicyCheckResultDecisionDeny, RuleId: "preset:default-deny"}
	e.srv.Unlock()
	typeKeys(t, w, "e")
	waitUntil(t, "the dashboard waits for Enter", func() bool {
		return strings.Contains(e.errs(), "Press Enter to go back to the dashboard.")
	})
	if !strings.Contains(e.errs(), "Warning: the network policy of sandbox box does not allow") {
		t.Errorf("stderr = %q, want the warning of the server hosts", e.errs())
	}
	if n := strings.Count(e.errs(), question); n != 1 {
		t.Errorf("the Include question shows %d times, want 1", n)
	}
	typeKeys(t, w, "\n")
	waitUntil(t, "the editor opens", func() bool { return len(e.runner.starts()) == 2 })

	// An error stays on the terminal with its hint until Enter, and then
	// shows in the banner.
	// The dashboard reads the keys in order: j selects nowork before e.
	typeKeys(t, w, "je")
	waitUntil(t, "the error", func() bool { return strings.Contains(e.errs(), "Error: sandbox nowork has no working folder") })
	waitUntil(t, "the dashboard waits for Enter", func() bool {
		return strings.Count(e.errs(), "Press Enter to go back to the dashboard.") == 2
	})
	typeKeys(t, w, "\n")
	waitUntil(t, "the banner shows the error", func() bool {
		return strings.Contains(e.out(), "Cannot open nowork in an editor")
	})
	// q goes to the dashboard, not to a read of the editor that waits.
	typeKeys(t, w, "q")
	waitExit(t, e.harness, done, 0)
	if n := len(e.runner.starts()); n != 2 {
		t.Errorf("the editor started %d times, want 2", n)
	}
}

// TestTUIEditorDeclined checks the answer no to the Include question: the
// editor opens, and the line to add stays on the terminal until Enter.
func TestTUIEditorDeclined(t *testing.T) {
	e, w, done := tuiEditorHarness(t)
	typeKeys(t, w, "e")
	waitUntil(t, "the Include question", func() bool {
		return strings.Contains(e.errs(), "so that ssh and the editor find the sandboxes?")
	})
	typeKeys(t, w, "n\n")
	waitUntil(t, "the dashboard waits for Enter", func() bool {
		return strings.Contains(e.errs(), "Press Enter to go back to the dashboard.")
	})
	if !strings.Contains(e.errs(), "did not change. To connect to the sandboxes, add this line at the top of it:") {
		t.Errorf("stderr = %q, want the line to add", e.errs())
	}
	if e.read(e.userConfig) != "" {
		t.Errorf("%s changed after the answer no: %q", e.userConfig, e.read(e.userConfig))
	}
	typeKeys(t, w, "\n")
	waitUntil(t, "the dashboard comes back", func() bool {
		return strings.Contains(e.out(), "Opened box in the editor.")
	})
	typeKeys(t, w, "q")
	waitExit(t, e.harness, done, 0)
	if n := len(e.runner.starts()); n != 1 {
		t.Errorf("the editor started %d times, want 1", n)
	}
}

// TestTUIEditorSignal checks that an end signal during the question of the
// key e ends the question and then the dashboard, with the exit code of
// the signal.
func TestTUIEditorSignal(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			e, w, done := tuiEditorHarness(t, "--editor", "code")
			typeKeys(t, w, "e")
			waitUntil(t, "the Include question", func() bool {
				return strings.Contains(e.errs(), "so that ssh and the editor find the sandboxes?")
			})
			waitUntil(t, "the question waits for signals", func() bool { return e.signal(sig) })
			waitExit(t, e.harness, done, signalExit(sig))
			if n := len(e.runner.starts()); n != 0 {
				t.Errorf("the editor started %d times, want 0", n)
			}
			if e.read(e.userConfig) != "" {
				t.Errorf("%s changed after the signal: %q", e.userConfig, e.read(e.userConfig))
			}
		})
	}
}

// TestTUIEditorFlag checks that sandpit tui refuses an unknown --editor
// before it connects to the daemon.
func TestTUIEditorFlag(t *testing.T) {
	h := newHarness(t)
	h.term.isTerm = true
	h.mustRun(exitSandpit, "tui", "--editor", "vim")
	if !strings.Contains(h.errs(), `unknown editor "vim": use code, cursor, code-insiders, codium, windsurf or zed`) {
		t.Errorf("stderr = %q", h.errs())
	}
	h.srv.Lock()
	n := len(h.srv.Requests)
	h.srv.Unlock()
	if n != 0 {
		t.Errorf("sandpit tui sent %d requests", n)
	}
}
