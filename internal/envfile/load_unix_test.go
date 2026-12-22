//go:build linux || darwin

package envfile

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestLoadNamedPipe checks that Load refuses a named pipe and does not
// wait for a program that writes to it.
func TestLoadNamedPipe(t *testing.T) {
	p := filepath.Join(t.TempDir(), FileName)
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Load(p)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("Load: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Load waits on a named pipe")
	}
}
