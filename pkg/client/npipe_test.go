package client

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// TestParsePipeHost checks both named pipe host forms. The parser is
// portable, so the test runs on each system.
func TestParsePipeHost(t *testing.T) {
	const name = `\\.\pipe\sandpitd-S-1-5-21-1-2-3-1001-0123abcd`
	for _, h := range []string{
		"npipe:////./pipe/sandpitd-S-1-5-21-1-2-3-1001-0123abcd",
		"npipe://./pipe/sandpitd-S-1-5-21-1-2-3-1001-0123abcd",
	} {
		got, err := parsePipeHost(h)
		if err != nil || got != name {
			t.Errorf("parsePipeHost(%q) = %q, %v; want %q", h, got, err, name)
		}
	}
	for _, h := range []string{
		"npipe://",
		"npipe:////./pipe/",
		"npipe://./pipe/",
		"npipe:////server/pipe/x",
		"npipe://server/pipe/x",
		"npipe:////./notpipe/x",
		"npipe:////./pipe/a/b",
		`npipe:////./pipe/a\b`,
		"npipe:////./pipe/a\nb",
		"npipe:////./pipe/a\x00b",
		"npipe:////./pipe/" + strings.Repeat("x", 300),
		"unix:///x",
	} {
		if got, err := parsePipeHost(h); err == nil {
			t.Errorf("parsePipeHost(%q) = %q, want an error", h, got)
		}
	}
}

// SocketPath accepts a named pipe host only on Windows.
func TestSocketPathPipe(t *testing.T) {
	for _, h := range []string{"npipe:////./pipe/sandpitd-x", " npipe://./pipe/sandpitd-x "} {
		got, err := SocketPath(h)
		if runtime.GOOS == "windows" {
			if err != nil || got != `\\.\pipe\sandpitd-x` {
				t.Errorf("SocketPath(%q) = %q, %v", h, got, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "only on Windows") {
			t.Errorf("SocketPath(%q) = %q, %v; want an error that names Windows", h, got, err)
		}
	}
	if _, err := SocketPath("npipe:////server/pipe/x"); err == nil || !strings.Contains(err.Error(), "this computer") {
		t.Errorf("remote pipe: %v", err)
	}
	if _, err := SocketPath("pipe://x"); err == nil || !strings.Contains(err.Error(), "npipe:////./pipe/NAME") {
		t.Errorf("bad host: %v", err)
	}
}

func TestForeignDaemonErrorText(t *testing.T) {
	e := &ForeignDaemonError{UID: 1001, PID: 7}
	if got := e.Error(); got != "the process on the socket is another user (uid 1001, PID 7), not your daemon" {
		t.Errorf("Unix text %q", got)
	}
	e = &ForeignDaemonError{UID: -1, PID: 7, SID: "S-1-5-21-1-2-3-1001", Reason: "has a restricted token"}
	if got := e.Error(); !strings.Contains(got, "has a restricted token (SID S-1-5-21-1-2-3-1001, PID 7)") || !strings.Contains(got, "not your daemon") {
		t.Errorf("Windows text %q", got)
	}
	e.Reason = ""
	if got := e.Error(); !strings.Contains(got, "belongs to another user") {
		t.Errorf("Windows text with no reason %q", got)
	}
	var u error = &UnreachableError{Socket: `\\.\pipe\x`, Err: e}
	var fd *ForeignDaemonError
	if !errors.As(u, &fd) || !errors.Is(u, ErrUnreachable) {
		t.Errorf("unwrap %v", u)
	}
}

// The text of a missing pipe names the pipe, not a socket. On Windows,
// the dial error of a missing pipe is ERROR_FILE_NOT_FOUND, which is also
// syscall.ENOENT.
func TestCauseTextNoPipe(t *testing.T) {
	err := &UnreachableError{Socket: `\\.\pipe\x`, Err: fmt.Errorf("%w: %w", errNoPipe, syscall.ENOENT)}
	if got := err.Error(); got != `cannot connect to the Sandpit daemon at \\.\pipe\x: the named pipe does not exist` {
		t.Errorf("text %q", got)
	}
}
