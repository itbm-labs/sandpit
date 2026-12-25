package credhelper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// commandMain is a command of credential_helpers.commands. It knows nothing
// about the protocol. mode selects what it does.
func commandMain(mode string) int {
	switch mode {
	case "token":
		fmt.Print("made-up-token \r\n")
	case "env":
		wd, _ := os.Getwd()
		fmt.Printf("%s|%s|%s", os.Getenv("HOME"), os.Getenv("NOT_PASSED"), filepath.Base(wd))
	case "empty":
		fmt.Print("\n\n")
	case "fail":
		fmt.Print("made-up-token")
		fmt.Fprintln(os.Stderr, "no login for made-up-token")
		return 2 // Not the meaning of the protocol.
	case "large":
		os.Stdout.Write(bytes.Repeat([]byte("a"), MaxValueSize+1))
	case "huge":
		os.Stdout.Write(bytes.Repeat([]byte("a"), MaxOutput+1))
	case "binary":
		os.Stdout.Write([]byte{0xff, 0xfe, 0xfd})
	case "sleep":
		time.Sleep(time.Minute)
	}
	return 0
}

func execRunner(t *testing.T, c Config) *Runner {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c.Commands = map[string][]string{"missing": {filepath.Join(t.TempDir(), "nothing")}}
	for _, m := range []string{"token", "env", "empty", "fail", "large", "huge", "binary", "sleep"} {
		c.Commands[m] = []string{self, "command", m}
	}
	r := NewRunner(Options{Config: func() Config { return c }})
	r.lookupEnv = func(n string) (string, bool) {
		if n == "HOME" {
			return "/home/zoe", true
		}
		return os.LookupEnv(n)
	}
	return r
}

func TestExecGet(t *testing.T) {
	t.Setenv("NOT_PASSED", "private")
	r := execRunner(t, Config{Timeout: 30 * time.Second})
	ctx := context.Background()
	v, err := r.Get(ctx, ExecName, "token")
	if err != nil || string(v.Data) != "made-up-token " || !v.ExpiresAt.IsZero() {
		t.Errorf("token: %q, %v", v.Data, err)
	}
	if v, err := r.Get(ctx, ExecName, "env"); err != nil || !strings.HasPrefix(string(v.Data), "/home/zoe||") {
		t.Errorf("env: %q, %v", v.Data, err)
	}
	for _, tc := range []struct {
		key   string
		class error
	}{
		{"no-such-key", ErrNotFound},
		{"missing", ErrUnsafe},
		{"empty", ErrBadOutput},
		{"fail", ErrFailed},
		{"large", ErrBadOutput},
		{"huge", ErrBadOutput},
		{"binary", ErrBadOutput},
		{"bad\nkey", ErrInvalid},
	} {
		_, err := r.Get(ctx, ExecName, tc.key)
		var e *Error
		if !errors.Is(err, tc.class) || !errors.As(err, &e) {
			t.Errorf("%s: %v, want %v", tc.key, err, tc.class)
			continue
		}
		if strings.Contains(e.Stderr+e.Detail+e.Hint+e.Error(), "made-up-token") {
			t.Errorf("%s: the error has the value: %+v", tc.key, e)
		}
	}
}

func TestExecTimeout(t *testing.T) {
	r := execRunner(t, Config{Timeout: 300 * time.Millisecond})
	if _, err := r.Get(context.Background(), ExecName, "sleep"); !errors.Is(err, ErrTimeout) {
		t.Errorf("err %v", err)
	}
}

// The daemon refuses a program that another user can change, and it never
// runs a program with the reserved name.
func TestExecUnsafe(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	prog := filepath.Join(dir, ProgramName(ExecName))
	if err := os.WriteFile(prog, []byte("#!/bin/sh\necho made-up-token\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := Config{Dirs: []string{dir}, Commands: map[string][]string{"x": {prog}}}
	r := NewRunner(Options{Config: func() Config { return c }})
	list := r.Helpers(context.Background())
	if len(list) != 1 || list[0].Name != ExecName || list[0].Path != execPath || list[0].Problem != "" {
		t.Errorf("helpers %+v", list)
	}
	if _, err := r.Find(ExecName); !errors.Is(err, ErrInvalid) {
		t.Errorf("find: %v", err)
	}
	if err := r.Check(ExecName, "x"); err != nil {
		t.Errorf("check of a command: %v", err)
	}
	if err := r.Check(ExecName, "y"); !errors.Is(err, ErrNotFound) {
		t.Errorf("check of a key with no command: %v", err)
	}
	if err := r.Check("missing", "x"); !errors.Is(err, ErrNoHelper) {
		t.Errorf("check of a helper with no program: %v", err)
	}
	keys, err := r.List(context.Background(), ExecName)
	if err != nil || !slices.Equal(keys, []Key{{Key: "x", Description: ProgramName(ExecName)}}) {
		t.Errorf("keys %v, %v", keys, err)
	}
	if runtime.GOOS == "windows" {
		return // The test of the access list is in owner_windows.go.
	}
	if err := os.Chmod(prog, 0o722); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Get(context.Background(), ExecName, "x"); !errors.Is(err, ErrUnsafe) {
		t.Errorf("a program that others can write: %v", err)
	}
	if err := r.Check(ExecName, "x"); !errors.Is(err, ErrUnsafe) {
		t.Errorf("check of a program that others can write: %v", err)
	}
	c.Commands = nil
	if list := r.Helpers(context.Background()); len(list) != 0 {
		t.Errorf("helpers with no command: %+v", list)
	}
}
