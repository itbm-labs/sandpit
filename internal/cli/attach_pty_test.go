//go:build linux || darwin

package cli

import (
	"io"
	"os"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/creack/pty"
	"golang.org/x/term"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// fullScreen is the output of a full-screen program: it sets each mode that
// an attach must undo.
const fullScreen = "\x1b[22;0;0t\x1b[?1049h\x1b[>1u\x1b[>4;2m\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h" +
	"\x1b[?1004h\x1b[?2004h\x1b[?2031h\x1b[?25l\x1b[?1h\x1b=\x1b[2;20r\x1b[5 q\x1b[?2026h\x1b[1;31mready"

var (
	modeRE  = regexp.MustCompile(`\x1b\[\?([0-9;]+)([hl])`)
	pushRE  = regexp.MustCompile(`\x1b\[>[0-9]*u`)
	popRE   = regexp.MustCompile(`\x1b\[<1?u`)
	titleRE = regexp.MustCompile(`\x1b\[(22|23)[0-9;]*t`)
)

// openModes returns the modes that the output leaves on. It reads the output
// with no code of the package termmode, so that an error there shows.
func openModes(out string) map[string]bool {
	on := map[string]bool{}
	set := func(k string, v bool) {
		if v {
			on[k] = true
		} else {
			delete(on, k)
		}
	}
	for _, m := range modeRE.FindAllStringSubmatch(out, -1) {
		for _, n := range strings.Split(m[1], ";") {
			off := "l"
			if n == "25" || n == "7" {
				off = "h"
			}
			set("?"+n, m[2] != off)
		}
	}
	last := func(k, a, b string) { set(k, strings.LastIndex(out, a) > strings.LastIndex(out, b)) }
	last("modifyOtherKeys", "\x1b[>4;2m", "\x1b[>4m")
	last("keypad", "\x1b=", "\x1b>")
	last("scroll region", "\x1b[2;20r", "\x1b[r")
	last("cursor style", "\x1b[5 q", "\x1b[0 q")
	last("attributes", "\x1b[1;31m", "\x1b[0m")
	set("kitty keyboard", len(pushRE.FindAllString(out, -1)) != len(popRE.FindAllString(out, -1)))
	titles := titleRE.FindAllStringSubmatch(out, -1)
	set("title", len(titles)%2 != 0)
	return on
}

// TestAttachResetsTerminal runs an attach on a pseudo-terminal, with a
// program that sets the modes of the terminal and does not set them back.
// Each end of the attach must give the terminal back in its first state.
func TestAttachResetsTerminal(t *testing.T) {
	for _, tt := range []struct {
		name string
		out  string
		// end ends the attach: the keys, or the signal.
		keys string
		sig  os.Signal
		// drop and exit end the attach from the side of the session.
		drop, exit bool
		code       int
		want       string // the end of the output, or a part of it
	}{
		{name: "detach", out: fullScreen, keys: "\x10\x11", want: "\x1b[?25h\r\nDetached from box."},
		{name: "signal", out: fullScreen, sig: syscall.SIGTERM, code: 143, want: "\x1b[?25h\r\nDetached from box."},
		{name: "lost connection", out: fullScreen, drop: true, code: 125, want: "\x1b[?25hError: the connection to the session closed"},
		{name: "exit", out: fullScreen, exit: true, code: 9, want: "\x1b[?25h"},
		// The text of a program on the main screen stays above the cursor.
		{name: "main screen", out: "\x1b[?25l\x1b[?2004hprompt ready", keys: "\x10\x11",
			want: "prompt ready\x1b[?2004l\x1b[?25h\r\n\x1b[J\x1b[A\r\nDetached from box."},
		{name: "plain shell", out: "$ ready", keys: "\x10\x11", want: "$ ready\r\nDetached from box."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ptmx, tty, err := pty.Open()
			if err != nil {
				t.Skipf("no pseudo-terminal: %v", err)
			}
			defer func() {
				// A read of the attach can still wait: give it a line, so
				// that the two ends of the terminal can close.
				_, _ = ptmx.WriteString("\n")
				tty.Close()
				ptmx.Close()
			}()
			before, err := term.GetState(int(tty.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			out := &lockedBuffer{}
			go func() { _, _ = io.Copy(out, ptmx) }()

			h := newHarness(t)
			h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
			end := make(chan struct{})
			h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
				_, _ = io.WriteString(x.Stdout, tt.out)
				select {
				case <-end:
				case <-x.Ctx.Done():
					return 0
				}
				if tt.drop {
					x.Drop()
					<-x.Ctx.Done()
				}
				return 9
			}
			deps := h.deps()
			deps.Stdin, deps.Stdout, deps.Stderr = tty, tty, tty
			deps.Terminal = newFileTerminal(tty, tty)
			done := make(chan int, 1)
			go func() {
				a := newApp(deps)
				root := a.rootCmd()
				root.SetArgs([]string{"attach", "box"})
				done <- a.report(root.Execute())
			}()
			waitUntil(t, "the output of the program", func() bool { return strings.Contains(out.String(), "ready") })
			if tt.out == fullScreen && len(openModes(out.String())) < 15 {
				t.Fatalf("the program set only the modes %v", openModes(out.String()))
			}
			switch {
			case tt.sig != nil:
				waitUntil(t, "the attach waits for signals", func() bool { return h.signal(tt.sig) })
			case tt.keys != "":
				if _, err := ptmx.WriteString(tt.keys); err != nil {
					t.Fatal(err)
				}
			default:
				close(end)
			}
			if code := <-done; code != tt.code {
				t.Errorf("exit %d, want %d", code, tt.code)
			}
			after, err := term.GetState(int(tty.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Error("the attach did not restore the mode of the input")
			}
			if _, err := tty.WriteString("END"); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "the end of the output", func() bool { return strings.HasSuffix(out.String(), "END") })
			// The terminal can add a carriage return to a new line.
			got := strings.ReplaceAll(out.String(), "\r\r\n", "\r\n")
			if modes := openModes(got); len(modes) != 0 {
				t.Errorf("the terminal keeps the modes %v", modes)
			}
			if !strings.Contains(got, tt.want) {
				t.Errorf("the output %q has no %q", got, tt.want)
			}
		})
	}
}

// entryTerm closes end at the end of the read with no echo.
type entryTerm struct {
	Terminal
	end chan struct{}
}

func (t entryTerm) ReadPassword() ([]byte, error) {
	defer close(t.end)
	return t.Terminal.ReadPassword()
}

// TestKeyEntryInterrupt checks that Ctrl-C at the entry of a key turns the
// echo of the terminal on again: the shell after sandpit does not always do
// it.
func TestKeyEntryInterrupt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		answer string
		prompt string
		sig    os.Signal
		code   int
	}{
		{"secret set", []string{"secret", "set", "openai"}, "", "Value for openai (no echo): ", os.Interrupt, 130},
		{"SIGTERM", []string{"secret", "set", "openai"}, "", "Value for openai (no echo): ", syscall.SIGTERM, 143},
		{"aws", []string{"secret", "set", "aws"}, "", "AWS access key ID (no echo): ", os.Interrupt, 130},
		{"first run", []string{"run", "codex"}, "2\n", "Value for openai (no echo): ", os.Interrupt, 130},
		{"model provider", []string{"run", "opencode"}, "groq\n", "Value for groq (no echo): ", os.Interrupt, 130},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ptmx, tty, err := pty.Open()
			if err != nil {
				t.Skipf("no pseudo-terminal: %v", err)
			}
			tm := entryTerm{newFileTerminal(tty, tty), make(chan struct{})}
			defer func() {
				// The read of the entry still waits for a line.
				_, _ = ptmx.WriteString("\n")
				<-tm.end
				tty.Close()
				ptmx.Close()
			}()
			fd := int(tty.Fd())
			before, err := term.MakeRaw(fd)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := term.GetState(fd)
			if err != nil {
				t.Fatal(err)
			}
			if err := term.Restore(fd, before); err != nil {
				t.Fatal(err)
			}
			out := &lockedBuffer{}
			go func() { _, _ = io.Copy(out, ptmx) }()
			h := newHarness(t)
			h.wd = h.workspace("app")
			h.srv.Services = append(h.srv.Services, api.Service{Name: "aws"})
			deps := h.deps()
			deps.Stdin, deps.Stdout, deps.Stderr = tty, tty, tty
			deps.Terminal = tm
			done := make(chan int, 1)
			go func() {
				a := newApp(deps)
				root := a.rootCmd()
				root.SetArgs(tc.args)
				done <- a.report(root.Execute())
			}()
			if tc.answer != "" {
				waitUntil(t, "the question", func() bool { return strings.Contains(out.String(), ": ") })
				if _, err := ptmx.WriteString(tc.answer); err != nil {
					t.Fatal(err)
				}
			}
			waitUntil(t, "the prompt", func() bool { return strings.Contains(out.String(), tc.prompt) })
			// The entry first uses the raw mode, in which Ctrl-C is no
			// signal, and then the mode of ReadPassword.
			waitUntil(t, "the mode with no echo", func() bool {
				now, err := term.GetState(fd)
				return err == nil && !reflect.DeepEqual(now, before) && !reflect.DeepEqual(now, raw)
			})
			if !h.signal(tc.sig) {
				t.Fatal("the entry does not wait for signals")
			}
			if code := <-done; code != tc.code {
				t.Errorf("exit %d, want %d: %q", code, tc.code, out.String())
			}
			after, err := term.GetState(fd)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Errorf("the terminal has another mode after the end")
			}
			if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
				t.Errorf("%d create requests", n)
			}
		})
	}
}

// TestAttachEncodedKeys runs an attach on a terminal that knows the kitty
// keyboard protocol, with a program that turns another form of the keys on, as
// Claude Code does. The detach keys come in the new form, and the other keys
// get to the program.
func TestAttachEncodedKeys(t *testing.T) {
	for _, tc := range []struct {
		name, on           string
		ctrlC, ctrlP, stop string
	}{
		{"kitty", "\x1b[>1u", "\x1b[99;5u", "\x1b[112;5u", "\x1b[113;5u"},
		{"kitty with event types", "\x1b[>3u", "\x1b[99;5:1u\x1b[99;5:3u", "\x1b[112;5:1u\x1b[112;5:3u", "\x1b[113;5:1u"},
		{"modifyOtherKeys", "\x1b[>4;2m", "\x1b[27;5;99~", "\x1b[27;5;112~", "\x1b[27;5;113~"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ptmx, tty, err := pty.Open()
			if err != nil {
				t.Skipf("no pseudo-terminal: %v", err)
			}
			defer func() {
				_, _ = ptmx.WriteString("\n")
				tty.Close()
				ptmx.Close()
			}()
			out := &lockedBuffer{}
			go func() { _, _ = io.Copy(out, ptmx) }()
			h := newHarness(t)
			h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
			input := &lockedBuffer{}
			h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
				_, _ = io.WriteString(x.Stdout, "\x1b[?u")
				go func() { _, _ = io.Copy(input, x.Stdin) }()
				waitUntil(t, "the answer of the terminal", func() bool { return input.String() == "\x1b[?0u" })
				_, _ = io.WriteString(x.Stdout, tc.on+"ready")
				<-x.Ctx.Done()
				return 0
			}
			deps := h.deps()
			deps.Stdin, deps.Stdout, deps.Stderr = tty, tty, tty
			deps.Terminal = newFileTerminal(tty, tty)
			done := make(chan int, 1)
			go func() {
				a := newApp(deps)
				root := a.rootCmd()
				root.SetArgs([]string{"attach", "box"})
				done <- a.report(root.Execute())
			}()
			press := func(keys string) {
				t.Helper()
				if _, err := ptmx.WriteString(keys); err != nil {
					t.Fatal(err)
				}
			}
			waitUntil(t, "the question of the program", func() bool { return strings.Contains(out.String(), "\x1b[?u") })
			press("\x1b[?0u")
			waitUntil(t, "the output of the program", func() bool { return strings.Contains(out.String(), "ready") })
			press(tc.ctrlC)
			waitUntil(t, "Ctrl-C", func() bool { return strings.HasSuffix(input.String(), tc.ctrlC) })
			press(tc.ctrlP)
			press(tc.stop)
			if code := <-done; code != 0 {
				t.Errorf("exit %d", code)
			}
			if !strings.HasSuffix(input.String(), tc.ctrlC) {
				t.Errorf("the program got the detach keys: %q", input.String())
			}
			waitUntil(t, "the message", func() bool { return strings.Contains(out.String(), "Detached from box.") })
			if modes := openModes(out.String()); len(modes) != 0 {
				t.Errorf("the terminal keeps the modes %v", modes)
			}
		})
	}
}

// TestAttachHangup checks that an attach writes nothing to a terminal that is
// gone.
func TestAttachHangup(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.term.isTerm = true
	pr, pw := io.Pipe()
	defer pw.Close()
	h.stdin = pr
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		_, _ = io.WriteString(x.Stdout, fullScreen)
		<-x.Ctx.Done()
		return 0
	}
	done := make(chan int, 1)
	go func() { done <- h.run("attach", "box") }()
	waitUntil(t, "the output of the program", func() bool { return strings.Contains(h.out(), "ready") })
	waitUntil(t, "the attach waits for signals", func() bool { return h.signal(syscall.SIGHUP) })
	if code := <-done; code != 129 {
		t.Errorf("exit %d, want 129", code)
	}
	if h.out() != fullScreen || strings.Contains(h.errs(), "Detached") {
		t.Errorf("the attach wrote %q and %q after the hangup", strings.TrimPrefix(h.out(), fullScreen), h.errs())
	}
}

// TestTUIAttachResetsTerminal checks that an attach from the dashboard sets
// back the modes of the program before the dashboard takes the terminal.
func TestTUIAttachResetsTerminal(t *testing.T) {
	h, w, done := tuiAttachHarness(t, api.SandboxStateRunning)
	h.srv.Lock()
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		_, _ = io.WriteString(x.Stdout, fullScreen)
		<-x.Ctx.Done()
		return 0
	}
	h.srv.Unlock()
	typeKeys(t, w, "a")
	waitUntil(t, "the output of the program", func() bool { return strings.Contains(h.out(), "ready") })
	typeKeys(t, w, "\x10\x11")
	waitUntil(t, "the dashboard comes back", func() bool {
		return strings.Contains(h.out(), "Back from the agent session of box.")
	})
	typeKeys(t, w, "q")
	waitExit(t, h, done, 0)
	_, after, _ := strings.Cut(h.out(), "ready")
	undo, _, ok := strings.Cut(after, "\x1b[?25h")
	if modes := openModes(fullScreen + undo + "\x1b[?25h"); !ok || len(modes) != 0 {
		t.Errorf("the dashboard got the terminal with the modes %v; the output after the program is %q", modes, after[:min(len(after), 300)])
	}
}

// stuckWriter is a terminal that takes no output.
type stuckWriter struct{ release chan struct{} }

func (w stuckWriter) Write(p []byte) (int, error) {
	<-w.release
	return len(p), nil
}

// TestModeWriter checks the output after the reset, and a terminal that
// takes no output.
func TestModeWriter(t *testing.T) {
	var b strings.Builder
	m := newModeWriter(&b)
	_, _ = m.Write([]byte("\x1b[?25l"))
	m.reset(false)
	_, _ = m.Write([]byte("\x1b[?25l late"))
	m.reset(false)
	if b.String() != "\x1b[?25l\x1b[?25h" {
		t.Errorf("output %q", b.String())
	}

	w := stuckWriter{release: make(chan struct{})}
	m = newModeWriter(w)
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		_, _ = m.Write([]byte("\x1b[?25l"))
	}()
	waitUntil(t, "the write waits", func() bool { return len(m.lock) == 1 })
	m.end()
	m.reset(true) // must return
	close(w.release)
	<-wrote
}
