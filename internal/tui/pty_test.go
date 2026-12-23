//go:build linux || darwin

package tui

import (
	"context"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"

	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestRunPTY runs the dashboard on a pseudo-terminal, as sandpit tui does:
// the dashboard reads the size of the terminal, has colours, quits at q and
// gives the terminal back in the mode that it had.
func TestRunPTY(t *testing.T) {
	// The dashboard uses the environment of Getenv. The environment of the
	// process must not change the result: a CI runner has no TERM.
	t.Setenv("TERM", "dumb")
	t.Setenv("NO_COLOR", "1")
	h := newHarness(t)
	h.addThree()
	c, err := client.New(h.srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer ptmx.Close()
	defer tty.Close()
	if err := pty.Setsize(ptmx, &pty.Winsize{Rows: 30, Cols: 120}); err != nil {
		t.Fatal(err)
	}
	before, err := term.GetState(int(tty.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	var out lockedWriter
	go func() { _, _ = io.Copy(&out, ptmx) }()

	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), Options{Client: c, Stdin: tty, Stdout: tty, Getenv: func(k string) string {
			return map[string]string{"TERM": "xterm-256color"}[k]
		}})
	}()
	deadline := time.Now().Add(10 * time.Second)
	// The rule under the tab bar has the width of the terminal.
	for !strings.Contains(out.String(), "gemini-docs") || !strings.Contains(out.String(), strings.Repeat("─", 120)) {
		if time.Now().After(deadline) {
			t.Fatalf("no sandboxes on a screen of 120 columns:\n%q", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !sgr.MatchString(out.String()) {
		t.Error("the dashboard has no colours on a terminal")
	}
	if _, err := ptmx.Write([]byte("q")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end after q")
	}
	after, err := term.GetState(int(tty.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Error("the terminal mode changed after the dashboard")
	}
}
