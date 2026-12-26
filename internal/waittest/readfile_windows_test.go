package waittest

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The test holds the file with no share mode, as Windows does during a
// rename. ReadFile waits until the file is free.
func TestReadFileInUse(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(p); !inUse("windows", err) {
		t.Errorf("a read of a locked file gives the error %v", err)
	}
	time.AfterFunc(50*time.Millisecond, func() { _ = windows.CloseHandle(h) })
	if got := ReadFile(t, p); got != "text" {
		t.Errorf("content %q", got)
	}
}
