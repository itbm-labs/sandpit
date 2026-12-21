package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// fakeEditor records the calls of Options.OpenEditor, and returns err.
type fakeEditor struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakeEditor) open(_ context.Context, sandbox string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sandbox)
	return f.err
}

func (f *fakeEditor) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *fakeEditor) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// TestOpenEditor checks the key e: the dashboard gives the terminal to
// Options.OpenEditor, and comes back with the result.
func TestOpenEditor(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	fe := &fakeEditor{}
	h.start(func(o *Options) { o.OpenEditor = fe.open })
	h.waitReady()
	h.waitText("e editor")
	h.press("?")
	h.waitText("Keys")
	if !strings.Contains(h.frame(), "e      editor") {
		t.Errorf("the full help does not show the key e:\n%s", h.frame())
	}
	h.press("esc")

	h.press("e")
	h.waitText("Opened claude-app in the editor.")

	// The banner shows an error with no escape character.
	h.press("down", "down")
	fe.setErr(errors.New("no \x1b[2Jeditor"))
	h.press("e")
	h.waitText("Cannot open gemini-docs in an editor: no")
	if strings.Contains(h.frame(), "\x1b") {
		t.Errorf("the banner has an escape character: %q", h.frame())
	}

	// The filter selects the row that opens.
	fe.setErr(nil)
	h.press("/", "t", "o", "o", "l", "enter")
	h.waitText("1 shown")
	h.press("e")
	h.waitText("Opened codex-tools in the editor.")

	want := []string{"claude-app", "gemini-docs", "codex-tools"}
	if got := fe.list(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("calls = %v, want %v", got, want)
	}

	// An error that wraps ErrQuit stops the dashboard.
	fe.setErr(fmt.Errorf("SIGTERM: %w", ErrQuit))
	h.press("e")
	h.tm.WaitFinished(t)
}

// TestOpenEditorOff checks that the key e does nothing when
// Options.OpenEditor is nil.
func TestOpenEditorOff(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	h.press("e")
	h.press("?")
	h.waitText("Keys")
	if f := h.frame(); strings.Contains(f, "editor") {
		t.Errorf("the screen shows the key e with no OpenEditor:\n%s", f)
	}
}

// TestEditorDone checks the message after OpenEditor.
func TestEditorDone(t *testing.T) {
	tests := []struct {
		err  error
		want tea.Msg
	}{
		{nil, statusMsg{text: "Opened box in the editor."}},
		{fmt.Errorf("signal: %w", ErrInterrupted), tea.InterruptMsg{}},
		{fmt.Errorf("signal: %w", ErrQuit), tea.QuitMsg{}},
	}
	for _, tt := range tests {
		if got := editorDone("box", tt.err); got != tt.want {
			t.Errorf("editorDone(%v) = %#v, want %#v", tt.err, got, tt.want)
		}
	}
	boom := errors.New("boom")
	got, ok := editorDone("b\x1bx", boom).(errorMsg)
	if !ok || got.err != boom || strings.Contains(got.what, "\x1b") || !strings.Contains(got.what, "in an editor") {
		t.Errorf("editorDone with an error = %#v", got)
	}
	if ok := editorDone("b\x1bx", nil).(statusMsg); strings.Contains(ok.text, "\x1b") {
		t.Errorf("editorDone with no error = %#v", ok)
	}
}
