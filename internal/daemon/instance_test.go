package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// otherRuntime returns p with a new runtime folder: the paths of a daemon
// that a shell with another XDG_RUNTIME_DIR starts.
func otherRuntime(t *testing.T, p paths.Paths) paths.Paths {
	t.Helper()
	run, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	p.RuntimeDir = run
	return p
}

// A second daemon with another runtime folder, but the same config, data
// and state folders, refuses to start. Its error names the socket of the
// first daemon.
func TestSecondDaemonSameFolders(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	stop := startDaemon(t, p)

	p2 := otherRuntime(t, p)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := Run(ctx, Options{Paths: p2})
	if err == nil {
		t.Fatal("a second daemon on the same data folder started")
	}
	if !strings.Contains(err.Error(), "uses the data folder "+p.DataDir) || !strings.Contains(err.Error(), p.Socket()) {
		t.Errorf("error %q, want the data folder and the socket of the first daemon", err)
	}
	// The hint names the runtime folder of the first daemon, also on
	// Windows, where the socket is a named pipe outside that folder.
	if !strings.Contains(err.Error(), "SANDPIT_RUNTIME_DIR="+p.RuntimeDir+",") {
		t.Errorf("error %q, want the runtime folder %s of the first daemon", err, p.RuntimeDir)
	}
	if _, err := os.Stat(p2.Socket()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the second daemon made a socket: %v", err)
	}
	if _, err := os.Stat(p2.PIDFile()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the second daemon left a PID file: %v", err)
	}
	if !healthy(p.Socket()) {
		t.Error("the first daemon stopped answering")
	}

	// Each shared folder is enough. The config and the state folders have
	// their own locks.
	for _, tc := range []struct {
		name string
		edit func(*paths.Paths)
	}{
		{"config", func(q *paths.Paths) { q.DataDir, q.StateDir = t.TempDir(), t.TempDir() }},
		{"state", func(q *paths.Paths) { q.DataDir, q.ConfigDir = t.TempDir(), t.TempDir() }},
	} {
		q := otherRuntime(t, p)
		tc.edit(&q)
		err := Run(ctx, Options{Paths: q})
		if err == nil || !strings.Contains(err.Error(), "uses the "+tc.name+" folder") {
			t.Errorf("%s folder: error %v", tc.name, err)
		}
	}

	// After the stop of the first daemon, the second one starts.
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	stop2 := startDaemon(t, p2)
	if err := stop2(); err != nil {
		t.Fatal(err)
	}
}

// The lock of the folders is held once, also when two folders are the same
// folder.
func TestLockFoldersSameFolder(t *testing.T) {
	dir := t.TempDir()
	p := paths.Paths{ConfigDir: dir, DataDir: dir + "/", StateDir: dir, RuntimeDir: t.TempDir()}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	held, err := lockFolders(p, log)
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 {
		t.Fatalf("%d locks, want 1", len(held))
	}
	// A link to the folder is the same folder too.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, f := range held {
		f.Close()
	}
	p.StateDir = link
	held, err = lockFolders(p, log)
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 {
		t.Fatalf("%d locks with a link, want 1", len(held))
	}
	for _, f := range held {
		f.Close()
	}
}

// A daemon that opened the PID file just before the stopping daemon
// removed it must not keep a lock on the removed file: then a third daemon
// could lock the new file at the path, and two daemons would run.
func TestPIDLockAfterRemoval(t *testing.T) {
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := acquireInstance(p, log)
	if err != nil {
		t.Fatal(err)
	}
	// B opens the file, then A stops (removes the file and drops the lock),
	// then B locks.
	released := false
	testAfterPIDOpen = func() {
		if !released {
			released = true
			a.release()
		}
	}
	defer func() { testAfterPIDOpen = nil }()
	b, err := acquireInstance(p, log)
	testAfterPIDOpen = nil
	if err != nil {
		t.Fatalf("B: %v", err)
	}
	defer b.release()
	if !isFileAt(b.pid, p.PIDFile()) {
		t.Fatal("B holds the lock of a removed PID file")
	}
	// C must see the lock of B.
	if c, err := acquireInstance(p, log); err == nil {
		c.release()
		t.Fatal("C got the lock while B holds it")
	} else if !strings.Contains(err.Error(), "another sandpitd") {
		t.Fatalf("C: %v", err)
	}
	if data, err := os.ReadFile(p.PIDFile()); err != nil || strings.TrimSpace(string(data)) == "" {
		t.Errorf("PID file of B: %q, %v", data, err)
	}
}
