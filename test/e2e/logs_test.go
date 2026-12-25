//go:build e2e

package e2e

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// logsEnv is the variable with the folder that keeps the logs of the failed
// tests. The CI sets it, and uploads the folder.
const logsEnv = "SANDPIT_E2E_LOGS"

// maxSavedLog is the most bytes that saveLogs keeps of one log: its end.
const maxSavedLog = 16 << 20

// keepLogs saves the logs of the daemon when the test failed and
// SANDPIT_E2E_LOGS is set. Call it before a step that removes logs: a
// removal of a sandbox removes the log of its helper.
func (d *Daemon) keepLogs(t testing.TB) {
	t.Helper()
	root := os.Getenv(logsEnv)
	if root == "" || !t.Failed() {
		return
	}
	dir, err := d.saveLogs(root)
	if err != nil {
		t.Logf("cannot save all logs of daemon %s: %v", d.Name, err)
	}
	t.Logf("the logs of daemon %s are in %s", d.Name, dir)
}

// saveLogs copies the logs of the daemon to a folder of the daemon in root,
// and returns that folder: the output of sandpitd, the audit log, and each
// *.log file in the runtime folder (the logs of the microVM helpers and of
// the plug-ins). A second call replaces the files of the first call, and
// keeps the logs that are gone since then.
func (d *Daemon) saveLogs(root string) (string, error) {
	// Two daemons of a test have the same name, but not the same folder.
	dir := filepath.Join(root, d.Name+strings.TrimPrefix(filepath.Base(d.base), "sandpit-e2e"))
	errs := []error{
		copyLogEnd(d.LogPath, filepath.Join(dir, "sandpitd.log")),
		copyLogEnd(d.Paths.AuditLog(), filepath.Join(dir, "audit.jsonl")),
	}
	rt := d.Paths.RuntimeDir
	_ = filepath.WalkDir(rt, func(p string, e fs.DirEntry, err error) error {
		// A folder can go away during the walk, and the folder of a
		// template can belong to a subordinate ID.
		if err != nil {
			return nil
		}
		if e.Type().IsRegular() && filepath.Ext(p) == ".log" {
			rel, err := filepath.Rel(rt, p)
			if err != nil {
				return nil
			}
			errs = append(errs, copyLogEnd(p, filepath.Join(dir, rel)))
		}
		return nil
	})
	return dir, errors.Join(errs...)
}

// copyLogEnd copies the last maxSavedLog bytes of the file src to dst. A
// file that does not exist is no error.
func copyLogEnd(src, dst string) error {
	in, err := os.Open(src)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if _, err := in.Seek(max(0, fi.Size()-maxSavedLog), io.SeekStart); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(in, maxSavedLog))
	return errors.Join(err, out.Close())
}

// testSaveLogs checks which files saveLogs keeps.
func testSaveLogs(t *testing.T) {
	d, err := newDaemon("save-logs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.removeFolders(t.Logf) })
	helper := filepath.Join(d.Paths.SandboxRuntimeDir("0123abcd"), "vmm.log")
	socket := filepath.Join(filepath.Dir(helper), "vmm.json")
	for _, f := range []string{helper, d.Paths.AuditLog()} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("old line\n", maxSavedLog/9+1) + "last line\n"
	for f, text := range map[string]string{d.LogPath: long, helper: "helper\n", socket: "{}", d.Paths.AuditLog(): "{}\n"} {
		if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	if _, err := d.saveLogs(root); err != nil {
		t.Fatal(err)
	}
	// The removal of the sandbox removes the log of its helper.
	if err := os.RemoveAll(filepath.Dir(helper)); err != nil {
		t.Fatal(err)
	}
	dir, err := d.saveLogs(root)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(d.Paths.RuntimeDir, helper)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	if err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		fi, err := e.Info()
		if err == nil {
			got[p] = fi.Size()
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[filepath.Join(dir, "sandpitd.log")] != maxSavedLog ||
		got[filepath.Join(dir, "audit.jsonl")] != 3 || got[filepath.Join(dir, rel)] != 7 {
		t.Errorf("saveLogs kept %v", got)
	}
	if log := readFile(t, filepath.Join(dir, "sandpitd.log")); !strings.HasSuffix(log, "\nlast line\n") {
		t.Error("saveLogs does not keep the end of the log")
	}
}
