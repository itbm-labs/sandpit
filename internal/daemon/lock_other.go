//go:build !unix && !windows

package daemon

import "os"

// lockFile does nothing on this system. The health check of the socket
// finds another daemon.
func lockFile(*os.File) error { return nil }

// openPIDFile opens the PID file at path for reading and writing, and
// makes it when it does not exist.
func openPIDFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
}

// processAlive cannot check a process on this system.
func processAlive(int) bool { return true }
