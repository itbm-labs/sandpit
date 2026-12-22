//go:build unix

package vmmconf

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// plantLinks makes a runtime folder whose entries a helper replaced with
// links to the victim folder, and returns the runtime folder and the
// victim folder.
func plantLinks(t *testing.T, names ...string) (run, victim string) {
	t.Helper()
	base := t.TempDir()
	run = filepath.Join(base, "run")
	victim = filepath.Join(base, "victim")
	for _, d := range []string{run, filepath.Join(victim, "keep")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(victim, "file"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.Symlink(victim, filepath.Join(run, n)); err != nil {
			t.Fatal(err)
		}
	}
	return run, victim
}

func checkVictim(t *testing.T, victim string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(victim, "file"))
	if err != nil || string(data) != "original" {
		t.Errorf("the victim file changed: %q, %v", data, err)
	}
	if fi, err := os.Stat(filepath.Join(victim, "keep")); err != nil || !fi.IsDir() {
		t.Errorf("the victim folder lost an entry: %v", err)
	}
}

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestClearDir(t *testing.T) {
	run, victim := plantLinks(t, RunscDir)
	root := openRoot(t, run)
	// A real folder with a link and a nested folder in it.
	g := filepath.Join(run, GuestDir)
	if err := os.MkdirAll(filepath.Join(g, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(g, "link")); err != nil {
		t.Fatal(err)
	}
	if err := ClearDir(root, GuestDir); err != nil {
		t.Fatal(err)
	}
	if ents, err := os.ReadDir(g); err != nil || len(ents) != 0 {
		t.Errorf("ClearDir left %v, %v", ents, err)
	}
	// A link in place of the folder: the link goes, not the target.
	if err := ClearDir(root, RunscDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(run, RunscDir)); !os.IsNotExist(err) {
		t.Errorf("ClearDir kept the link: %v", err)
	}
	if err := ClearDir(root, "none"); err != nil {
		t.Errorf("ClearDir of a missing folder: %v", err)
	}
	checkVictim(t, victim)
}

func TestMakeDir(t *testing.T) {
	run, victim := plantLinks(t, BundleDir)
	root := openRoot(t, run)
	if err := os.WriteFile(filepath.Join(run, RootfsDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{BundleDir, RootfsDir, RunscDir} {
		if err := MakeDir(root, d, 0o700); err != nil {
			t.Fatalf("MakeDir(%s): %v", d, err)
		}
		fi, err := os.Lstat(filepath.Join(run, d))
		if err != nil || !fi.IsDir() {
			t.Fatalf("%s is not a folder after MakeDir: %v", d, err)
		}
	}
	// An existing folder stays as it is.
	if err := os.WriteFile(filepath.Join(run, RunscDir, "state"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MakeDir(root, RunscDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(run, RunscDir, "state")); err != nil {
		t.Errorf("MakeDir changed an existing folder: %v", err)
	}
	checkVictim(t, victim)
}

func TestCreateLog(t *testing.T) {
	base := t.TempDir()
	run := filepath.Join(base, "run")
	if err := os.Mkdir(run, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "bashrc")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := openRoot(t, run)
	for _, plant := range []func(p string) error{
		func(p string) error { return os.Symlink(target, p) },
		func(p string) error { return unix.Mkfifo(p, 0o600) },
		func(p string) error { return os.WriteFile(p, []byte("old log"), 0o600) },
	} {
		p := filepath.Join(run, LogFile)
		if err := plant(p); err != nil {
			t.Fatal(err)
		}
		f, err := CreateLog(root, LogFile)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("guest output\n"); err != nil {
			t.Fatal(err)
		}
		f.Close()
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() != int64(len("guest output\n")) {
			t.Errorf("the new log is %v, %v", fi, err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if data, _ := os.ReadFile(target); string(data) != "original" {
		t.Errorf("CreateLog wrote through a link: %q", data)
	}
}
