//go:build linux || darwin

package update

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTarget(t *testing.T) {
	cases := []struct{ goos, exe, want string }{
		{"darwin", "/Applications/Sandpit.app/Contents/MacOS/sandpit-desktop", "/Applications/Sandpit.app"},
		{"darwin", "/Users/me/bin/sandpit-desktop", "/Users/me/bin/sandpit-desktop"},
		{"linux", "/opt/Sandpit.app/sandpit-desktop", "/opt/Sandpit.app/sandpit-desktop"},
		{"linux", "/home/me/.local/sandpit-desktop/sandpit-desktop", "/home/me/.local/sandpit-desktop/sandpit-desktop"},
	}
	for _, c := range cases {
		if got := target(c.goos, c.exe); got != c.want {
			t.Errorf("target(%s, %s) = %s, want %s", c.goos, c.exe, got, c.want)
		}
	}
}

func TestInstallable(t *testing.T) {
	if ok, note := Installable("windows", `C:\Program Files\Sandpit\sandpit-desktop.exe`); ok || note != noteWindows {
		t.Errorf("Windows: %v, %q", ok, note)
	}
	if ok, note := Installable("linux", ""); ok || note != noteMissing {
		t.Errorf("no program: %v, %q", ok, note)
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "sandpit-desktop")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	old := euid
	t.Cleanup(func() { euid = old })
	euid = func() int { return 0 }
	if ok, note := Installable("linux", exe); ok || note != noteRoot {
		t.Errorf("root: %v, %q", ok, note)
	}

	// The program of a user, in a folder that the user can write.
	user := os.Geteuid()
	if user == 0 {
		user = 1000
		if err := os.Chown(exe, user, user); err != nil {
			t.Fatal(err)
		}
	}
	euid = func() int { return user }
	if ok, note := Installable("linux", filepath.Join(dir, "missing")); ok || note != noteMissing {
		t.Errorf("missing program: %v, %q", ok, note)
	}
	if ok, note := Installable("linux", exe); !ok || note != "" {
		t.Errorf("program of the user: %v, %q", ok, note)
	}
	// Installable follows a link to the program.
	if ok, _ := Installable("linux", link); !ok {
		t.Errorf("link to the program of the user: not installable")
	}
	// The program of another user, as a package manager installs it.
	euid = func() int { return user + 1 }
	if ok, note := Installable("linux", exe); ok || note != noteManaged {
		t.Errorf("program of another user: %v, %q", ok, note)
	}
	// A folder that the user cannot write. Root can write each folder,
	// so this part runs only for other users.
	if os.Geteuid() != 0 {
		euid = os.Geteuid
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		if ok, note := Installable("linux", exe); ok || note != noteManaged {
			t.Errorf("folder that the user cannot write: %v, %q", ok, note)
		}
	}
}
