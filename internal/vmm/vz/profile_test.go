package vz

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeatbeltProfile(t *testing.T) {
	got, err := seatbeltProfile(profileSpec{
		WriteDirs:    []string{"/private/var/folders/x/T/sandpit-501/sb/0123456789ab"},
		DenyReadDirs: []string{"/Users", "/Volumes"},
		ReadDirs:     []string{"/private/var/folders/x/T/sandpit-501/sb/0123456789ab", `/Users/a "b"\c`},
		ReadFiles:    []string{"/Users/a/sandpit/sandpit-vmm"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `(version 1)
(allow default)
(deny process-exec*)
(deny process-fork)
(deny job-creation)
(deny lsopen)
(deny appleevent-send)
(deny signal)
(allow signal (target self))
(deny network*)
(allow network* (local unix-socket))
(allow network* (remote unix-socket))
(deny file-write*)
(allow file-write* (literal "/dev/null") (subpath "/private/var/folders/x/T/sandpit-501/sb/0123456789ab"))
(deny file-read-data (subpath "/Users") (subpath "/Volumes"))
(allow file-read-data (subpath "/private/var/folders/x/T/sandpit-501/sb/0123456789ab") (subpath "/Users/a \"b\"\\c") (literal "/Users/a/sandpit/sandpit-vmm"))
`
	if got != want {
		t.Errorf("profile\n%s\nwant\n%s", got, want)
	}

	// With no folders to protect, the profile has no read rules.
	got, err = seatbeltProfile(profileSpec{WriteDirs: []string{"/run"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "file-read") || !strings.Contains(got, `(subpath "/run")`) {
		t.Errorf("profile with no read rules:\n%s", got)
	}

	for _, bad := range []string{"", "relative", "/a/../b", "/a/", "/a\nb", "/a\x00b", "/a\x7fb", "/a\xffb", "/a\u0085b", "/" + strings.Repeat("a", maxProfilePath)} {
		if _, err := seatbeltProfile(profileSpec{WriteDirs: []string{bad}}); err == nil {
			t.Errorf("write folder %q: no error", bad)
		}
		if _, err := seatbeltProfile(profileSpec{DenyReadDirs: []string{"/Users"}, ReadFiles: []string{bad}}); err == nil {
			t.Errorf("read file %q: no error", bad)
		}
	}
}

func TestRealPaths(t *testing.T) {
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(real, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(real, "d"), filepath.Join(real, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := realPaths(filepath.Join(dir, "link"), "", filepath.Join(real, "d"), filepath.Join(dir, "link", "new"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(real, "d"), filepath.Join(real, "d", "new")}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("realPaths = %q, want %q", got, want)
	}
	if _, err := realPaths(filepath.Join(dir, "no", "such", "file")); err == nil {
		t.Error("a path in a folder that does not exist: no error")
	}
}
