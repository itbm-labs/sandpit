//go:build !windows

package server

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// listenLocal listens where the daemon listens on this system, on a Unix
// socket, and returns the address for an SDK client.
func listenLocal(t *testing.T) (net.Listener, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	return ln, "unix://" + sock
}
