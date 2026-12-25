//go:build unix

package helperproc

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

func TestSearchFind(t *testing.T) {
	const id = "0123456789ab"
	base := t.TempDir()
	run := filepath.Join(base, "run", "sb", id)
	other := filepath.Join(base, "other", "sb", id)
	data := filepath.Join(base, "data")
	pidFile, otherPID, lock := filepath.Join(run, vmmconf.PIDFile), filepath.Join(other, vmmconf.PIDFile), filepath.Join(data, vmmconf.LockFile)
	for _, d := range []string{run, other, data} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(files ...string) {
		t.Helper()
		for _, p := range files {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	// find looks for the helpers, a map of the PID to the runtime folder.
	find := func(helpers map[int]string, earlier ...string) (Helper, error) {
		return Search{RuntimeDir: run, DataDir: data, Earlier: earlier, RunOf: func(pid int) string { return helpers[pid] }}.Find()
	}
	check := func(what string, h Helper, err error, pid int, dir string, lost bool) {
		t.Helper()
		if err != nil || h.PID != pid || h.RuntimeDir != dir || h.Lost != lost || (pid != 0) == h.Since.IsZero() {
			t.Errorf("%s: %+v, %v", what, h, err)
		}
	}

	if h, err := find(map[int]string{10: run}); h.PID != 0 || err == nil {
		t.Errorf("no files: %+v, %v", h, err)
	}
	// A helper that ends by itself empties the lock and removes
	// helper.pid. Its process can still run.
	write(lock, "")
	if h, err := find(map[int]string{10: run}); h.PID != 0 || err == nil {
		t.Errorf("an empty lock: %+v, %v", h, err)
	}
	// The system removed the runtime folder.
	write(lock, "10\n")
	h, err := find(map[int]string{10: run})
	check("only the lock", h, err, 10, run, true)
	h, err = find(nil)
	check("a helper that stopped", h, err, 0, "", false)
	write(pidFile, "20\n")
	h, err = find(map[int]string{10: run, 20: run})
	check("the PID file", h, err, 20, run, false)
	h, err = find(map[int]string{10: run})
	check("an old PID file", h, err, 10, run, false)

	// A daemon with another runtime folder started the helper.
	write(otherPID, "10\n")
	h, err = find(map[int]string{10: other})
	check("another runtime folder", h, err, 10, other, false)
	remove(otherPID)
	h, err = find(map[int]string{10: other})
	check("another runtime folder with no PID file", h, err, 10, other, true)
	// A helper of an earlier version has no lock.
	remove(lock, pidFile)
	write(otherPID, "30\n")
	if h, err := find(map[int]string{30: other}); h.PID != 0 || err == nil {
		t.Errorf("no earlier folder: %+v, %v", h, err)
	}
	h, err = find(map[int]string{30: other}, filepath.Join(base, "none"), other)
	check("an earlier folder", h, err, 30, other, false)

	// Another user can change the folder.
	if err := os.Chmod(filepath.Join(base, "other"), 0o777); err != nil {
		t.Fatal(err)
	}
	h, err = find(map[int]string{30: other}, other)
	check("a folder that is not safe", h, err, 30, "", true)
}
