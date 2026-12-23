package locate

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeExe(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), mode); err != nil {
		t.Fatal(err)
	}
}

func noPath(string) (string, error) { return "", errors.New("not in PATH") }

func TestBinaryNextToApp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test uses Unix file modes")
	}
	// Binary gives the path after links. On macOS, /tmp is itself a link.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(root, "app", "sandpit-desktop")
	writeExe(t, app, 0o755)
	writeExe(t, filepath.Join(root, "app", "sandpit"), 0o755)
	// A link to the app: the folder of the real file counts.
	link := filepath.Join(root, "links", "sandpit-desktop")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(app, link); err != nil {
		t.Fatal(err)
	}
	o := Options{Executable: func() (string, error) { return link, nil }, LookPath: noPath, GOOS: "linux"}
	got, err := o.Binary("sandpit")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "app", "sandpit"); got != want {
		t.Fatalf("Binary = %q, want %q", got, want)
	}
}

func TestBinaryPathAndInstallDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test uses Unix file modes")
	}
	root := t.TempDir()
	app := filepath.Join(root, "app", "sandpit-desktop")
	writeExe(t, app, 0o755)
	// Not executable next to the app: Binary skips it.
	writeExe(t, filepath.Join(root, "app", "sandpitd"), 0o644)
	inPath := filepath.Join(root, "path", "sandpitd")
	writeExe(t, inPath, 0o755)
	o := Options{
		Executable: func() (string, error) { return app, nil },
		LookPath: func(n string) (string, error) {
			if n == "sandpitd" {
				return inPath, nil
			}
			return "", errors.New("not in PATH")
		},
		GOOS: "linux",
	}
	got, err := o.Binary("sandpitd")
	if err != nil {
		t.Fatal(err)
	}
	if got != inPath {
		t.Fatalf("Binary = %q, want %q", got, inPath)
	}

	// A relative result of LookPath does not count.
	o.LookPath = func(string) (string, error) { return "sandpitd", nil }
	o.Stat = func(p string) (os.FileInfo, error) {
		if !filepath.IsAbs(p) {
			t.Errorf("Binary read the relative path %q", p)
		}
		return os.Stat(p)
	}
	if _, err := o.Binary("sandpitd"); err == nil {
		// /usr/bin/sandpitd can exist on a host with Sandpit. Then the
		// result must be absolute.
		if got, _ := o.Binary("sandpitd"); !filepath.IsAbs(got) {
			t.Fatalf("Binary = %q, want an absolute path", got)
		}
	}
}

func TestBinaryNotFound(t *testing.T) {
	nowhere := filepath.Join(t.TempDir(), "nowhere")
	o := Options{
		Executable: func() (string, error) { return filepath.Join(nowhere, "app"), nil },
		LookPath:   noPath,
		Stat:       func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
		GOOS:       "linux",
	}
	_, err := o.Binary("sandpit")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Binary = %v, want ErrNotFound", err)
	}
	for _, s := range []string{nowhere, "PATH", "/usr/local/bin"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not name %s", err, s)
		}
	}
}

func TestBinaryBadName(t *testing.T) {
	for _, n := range []string{"", "../sandpit", "sandpit d", "/usr/bin/sandpit", "-sandpit", "Sandpit"} {
		if _, err := (Options{LookPath: noPath}).Binary(n); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("Binary(%q) = %v, want a name error", n, err)
		}
	}
}

func TestBinaryWindows(t *testing.T) {
	var seen []string
	app := filepath.Join(t.TempDir(), "sandpit-desktop.exe")
	o := Options{
		Executable:   func() (string, error) { return app, nil },
		EvalSymlinks: func(p string) (string, error) { return p, nil },
		LookPath:     noPath,
		Stat: func(p string) (os.FileInfo, error) {
			seen = append(seen, p)
			return nil, os.ErrNotExist
		},
		GOOS:   "windows",
		Getenv: func(string) string { return "" },
	}
	if _, err := o.Binary("sandpit"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Binary = %v, want ErrNotFound", err)
	}
	if len(seen) == 0 || !strings.HasSuffix(seen[0], "sandpit.exe") {
		t.Fatalf("Binary read %q, want sandpit.exe next to the app first", seen)
	}
}

func TestBinaryWindowsOnlyExe(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "sandpit.exe")
	cmd := filepath.Join(dir, "sandpit.cmd")
	writeExe(t, exe, 0o644)
	writeExe(t, cmd, 0o644)
	var asked []string
	o := Options{
		Executable: func() (string, error) { return filepath.Join(dir, "app", "sandpit-desktop.exe"), nil },
		LookPath: func(n string) (string, error) {
			asked = append(asked, n)
			if n == "sandpit.exe" {
				return exe, nil
			}
			return cmd, nil
		},
		GOOS:   "windows",
		Getenv: func(string) string { return "" },
	}
	got, err := o.Binary("sandpit")
	if err != nil || got != exe {
		t.Fatalf("Binary = %q, %v; want %q", got, err, exe)
	}
	if len(asked) != 1 || asked[0] != "sandpit.exe" {
		t.Errorf("Binary searched the PATH for %q, want [sandpit.exe]", asked)
	}
	// A batch file from the PATH is never used, because cmd.exe would
	// run it and read the arguments as commands.
	o.LookPath = func(string) (string, error) { return cmd, nil }
	if got, err := o.Binary("sandpit"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Binary with only a batch file = %q, %v; want ErrNotFound", got, err)
	}
}
