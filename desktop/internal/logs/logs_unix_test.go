//go:build unix

package logs

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestNamedPipe(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sandpitd.log")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Tail(p, 10)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Tail of a named pipe worked")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Tail of a named pipe waits")
	}
}
