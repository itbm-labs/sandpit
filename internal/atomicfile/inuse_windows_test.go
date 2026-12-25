package atomicfile

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestWriteWhileOpen checks that a write waits for a program that has the
// file open for a short time.
func TestWriteWhileOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	closed := time.AfterFunc(20*time.Millisecond, func() { _ = f.Close() })
	defer closed.Stop()
	if err := Write(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != "new" {
		t.Errorf("the content is %q, want new", got)
	}
}
