package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
)

// fakeRunner records the commands and answers them with fn. With no fn,
// each command fails.
type fakeRunner struct {
	mu   sync.Mutex
	cmds []string
	fn   func(line string) (string, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.mu.Lock()
	f.cmds = append(f.cmds, line)
	fn := f.fn
	f.mu.Unlock()
	if fn == nil {
		return "", errors.New("exit status 1")
	}
	return fn(line)
}

func (f *fakeRunner) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cmds...)
}

// reset forgets the recorded commands.
func (f *fakeRunner) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = nil
}

// has tells if the runner ran the command line.
func (f *fakeRunner) has(line string) bool {
	for _, c := range f.commands() {
		if c == line {
			return true
		}
	}
	return false
}

// asUser makes the package see the process as user uid, and as no Windows
// service account.
func asUser(t *testing.T, uid int) {
	t.Helper()
	oldUID, oldSys := getuid, systemAccountFn
	getuid = func() int { return uid }
	systemAccountFn = func() bool { return false }
	t.Cleanup(func() { getuid, systemAccountFn = oldUID, oldSys })
}

// testOptions returns filled Options with folders in a temporary folder.
func testOptions(t *testing.T, r Runner) Options {
	t.Helper()
	home := t.TempDir()
	o := Options{
		HomeDir:  home,
		LogDir:   home + "/state/sandpit",
		Run:      r,
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
	}
	if err := o.fill(); err != nil {
		t.Fatal(err)
	}
	return o
}

func exists(name string) bool {
	_, err := os.Lstat(name)
	return err == nil
}

func mode(t *testing.T, name string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}
