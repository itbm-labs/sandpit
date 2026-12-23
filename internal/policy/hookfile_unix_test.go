//go:build unix

package policy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckHookFile checks the owner and mode checks of a hook program.
func TestCheckHookFile(t *testing.T) {
	// checkHookFile gives the real path. On macOS, /tmp is a link to
	// /private/tmp.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	mk := func(t *testing.T, dirMode, fileMode os.FileMode) (dir, file string) {
		t.Helper()
		dir = filepath.Join(root, strings.ReplaceAll(t.Name(), "/", "_"))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		file = filepath.Join(dir, "hook")
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		// Chmod, so that the umask does not change the modes.
		if err := os.Chmod(file, fileMode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, dirMode); err != nil {
			t.Fatal(err)
		}
		return dir, file
	}
	own := defaultHookOwner()
	tests := []struct {
		name     string
		dirMode  os.FileMode
		fileMode os.FileMode
		path     func(dir, file string) string
		want     string // "" means safe
	}{
		{name: "safe", dirMode: 0o755, fileMode: 0o755},
		{name: "owner only", dirMode: 0o700, fileMode: 0o700},
		{name: "other users can write", dirMode: 0o755, fileMode: 0o757, want: "can write to the hook program"},
		{name: "group can write", dirMode: 0o755, fileMode: 0o775, want: "can write to the hook program"},
		{name: "folder open to all", dirMode: 0o777, fileMode: 0o755, want: "can write to the folder"},
		{name: "folder open to all with sticky bit", dirMode: 0o1777, fileMode: 0o755, want: "can write to the folder"},
		{name: "not executable", dirMode: 0o755, fileMode: 0o644, want: "is not executable"},
		{name: "relative", dirMode: 0o755, fileMode: 0o755, path: func(_, _ string) string { return "hook" }, want: "is not an absolute path"},
		{name: "missing", dirMode: 0o755, fileMode: 0o755, path: func(dir, _ string) string { return filepath.Join(dir, "none") }, want: "cannot follow the links"},
		{name: "folder as program", dirMode: 0o755, fileMode: 0o755, path: func(dir, _ string) string { return dir }, want: "is not a regular file"},
		{name: "missing folder", dirMode: 0o755, fileMode: 0o755, path: func(dir, _ string) string { return filepath.Join(dir, "none", "hook") }, want: "cannot examine"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, file := mk(t, tt.dirMode, tt.fileMode)
			p := file
			if tt.path != nil {
				p = tt.path(dir, file)
			}
			real, err := checkHookFile(own, p)
			if tt.want == "" {
				if err != nil || real != file {
					t.Fatalf("checkHookFile = %q, %v; want %q", real, err, file)
				}
				return
			}
			if err == nil || !errors.Is(err, errUnsafeHook) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("checkHookFile = %q, %v; want an error with %q", real, err, tt.want)
			}
		})
	}

	t.Run("links", func(t *testing.T) {
		safeDir, safe := mk(t, 0o755, 0o755)
		// A link in a safe folder to a safe program gives the program.
		link := filepath.Join(safeDir, "link")
		if err := os.Symlink(safe, link); err != nil {
			t.Fatal(err)
		}
		if real, err := CheckHookFile(link); err != nil || real != safe {
			t.Errorf("link to a safe program: %q, %v", real, err)
		}
		// A link to a program in a folder that all users can write to.
		openDir := filepath.Join(root, "open")
		if err := os.Mkdir(openDir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(openDir, "hook")
		if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(openDir, 0o777); err != nil {
			t.Fatal(err)
		}
		bad := filepath.Join(safeDir, "bad")
		if err := os.Symlink(target, bad); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckHookFile(bad); err == nil || !strings.Contains(err.Error(), openDir) {
			t.Errorf("link to a program in an open folder: %v", err)
		}
		// A link in an open folder to a safe program.
		inOpen := filepath.Join(openDir, "link")
		if err := os.Symlink(safe, inOpen); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckHookFile(inOpen); err == nil || !strings.Contains(err.Error(), "can write to the folder") {
			t.Errorf("link in an open folder: %v", err)
		}
	})

	t.Run("owner", func(t *testing.T) {
		_, file := mk(t, 0o755, 0o755)
		o := hookOwner{uid: os.Getuid() + 1}
		if os.Getuid() == 0 {
			// Root always passes, so give the file to another user.
			if err := os.Chown(file, 4242, -1); err != nil {
				t.Skipf("chown: %v", err)
			}
			o = hookOwner{uid: 0}
		}
		if _, err := checkHookFile(o, file); err == nil || !strings.Contains(err.Error(), "belongs to user") {
			t.Errorf("a program of another user: %v", err)
		}
	})
}
