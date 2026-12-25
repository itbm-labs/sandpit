package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// fakeClipboard is a clipboard with a fixed text.
type fakeClipboard struct {
	text  string
	none  bool
	reads int
}

func (c *fakeClipboard) Text() (string, bool) {
	c.reads++
	return c.text, !c.none
}

func (c *fakeClipboard) SetText(text string) bool {
	c.text = text
	return !c.none
}

// The shells of a sandbox have numbers. They stay after the user leaves the
// terminals, and Shells forgets a shell that ended.
func TestTerminalShells(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Id: "t1", Name: "term", Agent: "claude-code"})
	e.srv.AddSandbox(api.Sandbox{Id: "t2", Name: "other", Agent: "claude-code"})
	term := e.set.Terminal
	open := func(sb, kind string) *TerminalInfo {
		t.Helper()
		x, err := term.Open(ctx, sb, kind, 80, 24)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	shells := func(sb string) []TerminalInfo {
		t.Helper()
		l, err := term.Shells(ctx, sb)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if l := shells("t1"); l == nil || len(l) != 0 {
		t.Fatalf("Shells with no shell = %v, want an empty list", l)
	}
	agent := open("t1", TerminalAgent)
	one, two := open("t1", TerminalShell), open("t1", TerminalShell)
	other := open("t2", TerminalShell)
	if agent.Number != 0 || one.Number != 1 || two.Number != 2 || other.Number != 1 {
		t.Fatalf("numbers = %d, %d, %d, %d", agent.Number, one.Number, two.Number, other.Number)
	}
	l := shells("t1")
	if len(l) != 2 || l[0] != *one || l[1] != *two {
		t.Fatalf("Shells = %+v, want %+v and %+v", l, one, two)
	}

	// The first shell ends in the sandbox. Its number is free again.
	code := 0
	e.srv.Lock()
	e.srv.Execs[one.ExecID].ExitCode = &code
	e.srv.Unlock()
	if l := shells("t1"); len(l) != 1 || l[0] != *two {
		t.Fatalf("Shells after an exit = %+v", l)
	}
	if _, ok := e.set.Execs.Lookup(one.ExecID); ok {
		t.Error("the registry keeps a shell that ended")
	}
	if again := open("t1", TerminalShell); again.Number != 1 {
		t.Errorf("the next shell has the number %d, want 1", again.Number)
	}

	// The daemon does not know the shell any more, for example after a
	// restart of the sandbox.
	e.srv.Lock()
	delete(e.srv.Execs, two.ExecID)
	e.srv.Unlock()
	if l := shells("t1"); len(l) != 1 || l[0].Number != 1 {
		t.Fatalf("Shells after a restart = %+v", l)
	}
	if _, err := term.Shells(ctx, ""); errCode(err) != CodeInvalid {
		t.Errorf("Shells with no sandbox = %v", err)
	}
}

// End hangs up a shell and forgets it. It never ends the agent session.
func TestTerminalEnd(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Id: "t1", Name: "term", Agent: "claude-code"})
	stubborn := false
	e.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		for {
			select {
			case s := <-x.Signals:
				if s == "SIGKILL" || !stubborn {
					return 129
				}
			case <-x.Ctx.Done():
				return 0
			}
		}
	}
	term := e.set.Terminal
	agent, err := term.Open(ctx, "t1", TerminalAgent, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if err := term.End(ctx, agent.ExecID); errCode(err) != CodeInvalid {
		t.Errorf("End of the agent session = %v, want invalid_argument", err)
	}
	if x, _ := e.srv.Exec(agent.ExecID); len(x.Signals) != 0 {
		t.Errorf("the agent session got the signals %v", x.Signals)
	}
	for _, c := range []struct {
		stubborn bool
		want     string
	}{{false, "SIGHUP"}, {true, "SIGHUP SIGKILL"}} {
		stubborn = c.stubborn
		sh, err := term.Open(ctx, "t1", TerminalShell, 80, 24)
		if err != nil {
			t.Fatal(err)
		}
		if err := term.End(ctx, sh.ExecID); err != nil {
			t.Fatal(err)
		}
		x, _ := e.srv.Exec(sh.ExecID)
		if got := strings.Join(x.Signals, " "); got != c.want || x.Exec.ExitCode == nil {
			t.Errorf("the shell got %q and has the exit code %v, want %q", got, x.Exec.ExitCode, c.want)
		}
		if _, ok := e.set.Execs.Lookup(sh.ExecID); ok {
			t.Error("the registry keeps the shell")
		}
		// A second End, for example of a double click, does nothing.
		if err := term.End(ctx, sh.ExecID); err != nil {
			t.Errorf("a second End = %v", err)
		}
	}
	// A shell that the daemon does not know any more.
	sh, err := term.Open(ctx, "t1", TerminalShell, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	e.srv.Lock()
	delete(e.srv.Execs, sh.ExecID)
	e.srv.Unlock()
	if err := term.End(ctx, sh.ExecID); err != nil {
		t.Errorf("End of a shell that is gone = %v", err)
	}
	if _, ok := e.set.Execs.Lookup(sh.ExecID); ok {
		t.Error("the registry keeps a shell that is gone")
	}
}

// The page gets the text of the clipboard only for an open terminal, and
// only after the user agrees.
func TestTerminalPaste(t *testing.T) {
	clip := &fakeClipboard{text: "echo one\r\necho \u202etwo\x1b[31m\n"}
	e := newEnv(t, func(d *Deps) { d.Clipboard = clip })
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Id: "t1", Name: "term", Agent: "claude-code"})
	term := e.set.Terminal
	if _, err := term.Paste(ctx, "x-1"); errCode(err) != CodeNotFound {
		t.Errorf("Paste with no terminal = %v, want not_found", err)
	}
	if _, err := term.Paste(ctx, ""); errCode(err) != CodeInvalid {
		t.Errorf("Paste with no ID = %v, want invalid_argument", err)
	}
	if clip.reads != 0 || e.dialogs.confirms() != 0 {
		t.Fatalf("a refused Paste read the clipboard %d times and asked %q", clip.reads, e.dialogs.messages)
	}
	x, err := term.Open(ctx, "t1", TerminalShell, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	e.dialogs.answer, e.dialogs.err = false, nil
	if s, err := term.Paste(ctx, x.ExecID); s != "" || err != nil {
		t.Errorf("Paste after Cancel = %q, %v", s, err)
	}
	e.dialogs.answer, e.dialogs.err = true, nil
	if s, err := term.Paste(ctx, x.ExecID); s != clip.text || err != nil {
		t.Errorf("Paste = %q, %v; want %q", s, err, clip.text)
	}
	q := e.dialogs.messages
	if len(q) != 2 {
		t.Fatalf("questions = %q", q)
	}
	for _, want := range []string{"(2 lines)", "echo one\necho  two [31m"} {
		if !strings.Contains(q[1], want) {
			t.Errorf("the dialog %q does not have %q", q[1], want)
		}
	}
	e.dialogs.answer, e.dialogs.err = false, context.Canceled
	if s, err := term.Paste(ctx, x.ExecID); s != "" || err != nil {
		t.Errorf("Paste with a closed dialog = %q, %v", s, err)
	}
	e.dialogs.answer, e.dialogs.err = false, errors.New("no display")
	if _, err := term.Paste(ctx, x.ExecID); err == nil {
		t.Error("Paste with a dialog that fails gave no error")
	}
	e.dialogs.answer, e.dialogs.err = true, nil
	clip.text = "bad \xff byte"
	if s, err := term.Paste(ctx, x.ExecID); s != "bad \uFFFD byte" || err != nil {
		t.Errorf("Paste of bad UTF-8 = %q, %v", s, err)
	}
	const secret = "clipboard-secret"
	clip.text = strings.Repeat(secret, MaxPaste/len(secret)+1)
	if s, err := term.Paste(ctx, x.ExecID); s != "" || errCode(err) != CodeInvalid || strings.Contains(err.Error(), secret) {
		t.Errorf("Paste of a long text = %d bytes, %v", len(s), err)
	}
	clip.text, clip.none = "", true
	if _, err := term.Paste(ctx, x.ExecID); errCode(err) != CodeNotFound {
		t.Errorf("Paste of an empty clipboard = %v, want not_found", err)
	}
}

func TestPasteQuestion(t *testing.T) {
	if q := pasteQuestion("ls"); q != "Send the text of the clipboard to the sandbox (1 line)?\n\nls" {
		t.Errorf("one line: %q", q)
	}
	q := pasteQuestion(strings.Repeat("a line\n", 20))
	if strings.Count(q, "a line") != maxShownLines || !strings.Contains(q, "(20 lines)") || !strings.Contains(q, "a line...") {
		t.Errorf("many lines: %q", q)
	}
	q = pasteQuestion(strings.Repeat("\u00e9", 5000))
	if len(q) > maxShownPaste+200 || !strings.Contains(q, "...") || strings.Contains(q, "\uFFFD") {
		t.Errorf("a long line: %q", q)
	}
}
