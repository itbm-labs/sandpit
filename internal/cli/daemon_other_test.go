//go:build unix

package cli

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// otherDaemonHarness is a CLI whose runtime folder has no daemon, and the
// runtime folder of a daemon that uses the same data folder.
func otherDaemonHarness(t *testing.T) (h *harness, p *probes, run string) {
	t.Helper()
	h = newHarness(t)
	noSocket(t, h)
	p = newFakeHost(t).probes(t)
	h.probes = p
	run, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	if err := os.MkdirAll(h.paths.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return h, p, run
}

// writeLock writes the lock file of the data folder, as the daemon pid with
// the runtime folder run does. An older daemon writes no runtime folder.
func writeLock(t *testing.T, h *harness, pid int, run string, older bool) {
	t.Helper()
	s := fmt.Sprintf(`{"pid":%d,"socket":%q`, pid, paths.Paths{RuntimeDir: run}.Socket())
	if !older {
		s += fmt.Sprintf(`,"runtime_dir":%q`, run)
	}
	if err := os.WriteFile(h.paths.LockFiles()[0], []byte(s+"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wantEnd(t *testing.T, waited <-chan error) {
	t.Helper()
	select {
	case err := <-waited:
		if err == nil || !strings.Contains(err.Error(), "terminated") {
			t.Errorf("the process ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the process did not stop")
	}
}

// TestEarlierDaemon checks the commands after an update that changed the
// default runtime folder: start names the daemon of the earlier version,
// and stop stops it.
func TestEarlierDaemon(t *testing.T) {
	cases := []struct {
		name string
		make func(t *testing.T, h *harness, pid int, run string)
	}{
		{"lock file", func(t *testing.T, h *harness, pid int, run string) { writeLock(t, h, pid, run, true) }},
		{"PID file", func(t *testing.T, h *harness, pid int, run string) {
			if err := os.WriteFile(paths.Paths{RuntimeDir: run}.PIDFile(), []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"no runtime folder", func(t *testing.T, h *harness, pid int, run string) {
			writeLock(t, h, pid, run, true)
			if err := os.RemoveAll(run); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, p, run := otherDaemonHarness(t)
			h.paths.Earlier = []string{filepath.Join(t.TempDir(), "none"), run}
			pid, waited := startFakeDaemon(t, p)
			tc.make(t, h, pid, run)

			code := h.run("daemon", "start")
			if code != 125 || !strings.Contains(h.errs(), fmt.Sprintf("the sandpitd of an earlier version (PID %d) still runs, with the runtime folder %s", pid, run)) ||
				!strings.Contains(h.errs(), "Restart the daemon with: sandpit daemon restart") {
				t.Errorf("start: exit %d, %q", code, h.errs())
			}
			h.mustRun(0, "daemon", "stop")
			if !strings.Contains(h.errs(), "Stopping the sandpitd of an earlier version") || !strings.Contains(h.errs(), "The daemon is stopped.") {
				t.Errorf("stop: %q", h.errs())
			}
			wantEnd(t, waited)
			h.mustRun(0, "daemon", "stop")
			if !strings.Contains(h.errs(), "The daemon does not run.") {
				t.Errorf("second stop: %q", h.errs())
			}
		})
	}
}

// TestEarlierDaemonShutdownAPI checks that stop uses the API at the socket
// of the daemon of an earlier version, and then waits for its process.
func TestEarlierDaemonShutdownAPI(t *testing.T) {
	h, p, run := otherDaemonHarness(t)
	h.paths.Earlier = []string{run}
	pid, waited := startFakeDaemon(t, p)
	writeLock(t, h, pid, run, true)
	calls := shutdownServer(t, paths.Paths{RuntimeDir: run}.Socket(), http.StatusAccepted)
	go func() {
		for calls.Load() == 0 {
			time.Sleep(10 * time.Millisecond)
		}
		// The daemon removes its files and ends some time after the call.
		time.Sleep(300 * time.Millisecond)
		_ = terminate(pid)
	}()
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon is stopped.") || calls.Load() != 1 {
		t.Errorf("stop: %q, %d shutdown calls", h.errs(), calls.Load())
	}
	if processAlive(pid) {
		t.Error("stop ended before the process of the daemon ended")
	}
	wantEnd(t, waited)
}

// TestDaemonOfOtherRuntimeDir checks a daemon with a runtime folder that
// was never the default: the user chose it, so stop does not stop it.
func TestDaemonOfOtherRuntimeDir(t *testing.T) {
	h, p, run := otherDaemonHarness(t)
	pid, waited := startFakeDaemon(t, p)
	writeLock(t, h, pid, run, false)

	code := h.run("daemon", "start")
	if code != 125 || !strings.Contains(h.errs(), fmt.Sprintf("another sandpitd (PID %d) uses the data folder %s, with the runtime folder %s", pid, h.paths.DataDir, run)) ||
		!strings.Contains(h.errs(), "SANDPIT_RUNTIME_DIR="+run+" sandpit daemon stop") {
		t.Errorf("start: exit %d, %q", code, h.errs())
	}
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon does not run.") || !strings.Contains(h.errs(), "To stop it: SANDPIT_RUNTIME_DIR="+run+" sandpit daemon stop") {
		t.Errorf("stop: %q", h.errs())
	}
	select {
	case err := <-waited:
		t.Fatalf("stop ended a daemon with another runtime folder: %v", err)
	default:
	}

	// A lock file with a PID that is another program now.
	writeLock(t, h, os.Getpid(), run, false)
	if _, err := os.Stat("/proc/self/comm"); err == nil {
		h.mustRun(0, "daemon", "stop")
		if strings.Contains(h.errs(), "another sandpitd") {
			t.Errorf("stop with an old lock file: %q", h.errs())
		}
	}
}
