//go:build !unix

package daemon

import (
	"syscall"
	"testing"
)

// raise skips the test: this system cannot send a signal to a process.
func raise(t *testing.T, sig syscall.Signal) {
	t.Helper()
	t.Skipf("this system cannot send %v to a process", sig)
}
