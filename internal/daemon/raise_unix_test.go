//go:build unix

package daemon

import (
	"os"
	"syscall"
	"testing"
)

// raise sends the signal sig to this process.
func raise(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		t.Fatal(err)
	}
}
