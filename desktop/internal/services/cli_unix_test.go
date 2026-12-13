//go:build unix

package services

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

// fakeSandpit writes a shell script that acts as the CLI.
func fakeSandpit(t *testing.T, body string) func(string) (string, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sandpit")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return func(string) (string, error) { return p, nil }
}

func TestExecCLIOutput(t *testing.T) {
	loc := fakeSandpit(t, `for a in "$@"; do echo "arg=$a"; done
echo "color=$NO_COLOR"
echo "error: oops" >&2
exit 3
`)
	c := &ExecCLI{Locate: loc, Host: "unix:///tmp/x.sock"}
	res, err := c.Output(context.Background(), "--no-input", "doctor", "a b; id")
	if err != nil {
		t.Fatal(err)
	}
	want := "arg=--host=unix:///tmp/x.sock\narg=--no-input\narg=doctor\narg=a b; id\ncolor=1\n"
	if string(res.Stdout) != want || res.Stderr != "error: oops\n" || res.Code != 3 {
		t.Fatalf("Output = %q, %q, %d", res.Stdout, res.Stderr, res.Code)
	}
}

func TestExecCLICancel(t *testing.T) {
	loc := fakeSandpit(t, `trap 'echo stopped; exit 130' INT
while :; do sleep 0.05; done
`)
	c := &ExecCLI{Locate: loc}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.Output(ctx, "daemon", "start"); err == nil {
		t.Fatal("Output after the end of ctx worked")
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("Output took %s after the end of ctx", d)
	}
}

func TestExecCLIStart(t *testing.T) {
	loc := fakeSandpit(t, `echo one
echo two >&2
printf 'no newline'
exit 2
`)
	c := &ExecCLI{Locate: loc}
	var mu sync.Mutex
	var lines []string
	p, err := c.Start([]string{"template", "build"}, func(s string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, s)
	})
	if err != nil {
		t.Fatal(err)
	}
	code, err := p.Wait()
	if err != nil || code != 2 {
		t.Fatalf("Wait = %d, %v", code, err)
	}
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(lines)
	if want := []string{"no newline", "one", "two"}; !slices.Equal(lines, want) {
		t.Fatalf("lines = %q, want %q", lines, want)
	}
}

func TestExecCLIInterrupt(t *testing.T) {
	// The CLI gets SIGINT in its process group and can clean up.
	loc := fakeSandpit(t, `trap 'echo cleaned; exit 130' INT
echo ready
while :; do sleep 0.05; done
`)
	c := &ExecCLI{Locate: loc}
	var mu sync.Mutex
	var lines []string
	ready := make(chan struct{})
	var once sync.Once
	p, err := c.Start([]string{"template", "build"}, func(s string) {
		mu.Lock()
		lines = append(lines, s)
		mu.Unlock()
		if s == "ready" {
			once.Do(func() { close(ready) })
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("the script did not start")
	}
	if err := p.Interrupt(); err != nil {
		t.Fatal(err)
	}
	code, _ := p.Wait()
	mu.Lock()
	defer mu.Unlock()
	if code != 130 || !slices.Contains(lines, "cleaned") {
		t.Fatalf("code = %d, lines = %q", code, lines)
	}
}

func TestExecCLIMissing(t *testing.T) {
	c := &ExecCLI{Locate: func(string) (string, error) { return "", os.ErrNotExist }}
	if _, err := c.Output(context.Background(), "doctor"); errCode(err) != CodeUnavailable {
		t.Fatalf("Output = %v", err)
	}
	if _, err := c.Start([]string{"x"}, func(string) {}); errCode(err) != CodeUnavailable {
		t.Fatalf("Start = %v", err)
	}
}

func TestBuffers(t *testing.T) {
	h := headBuffer{max: 4}
	h.Write([]byte("ab"))
	h.Write([]byte("cdef"))
	if h.b.String() != "abcd" {
		t.Errorf("head = %q", h.b.String())
	}
	tb := tailBuffer{max: 4}
	tb.Write([]byte("ab"))
	tb.Write([]byte("cdef"))
	if tb.String() != "cdef" {
		t.Errorf("tail = %q", tb.String())
	}
}
