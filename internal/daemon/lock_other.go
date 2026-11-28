//go:build !unix

package daemon

import "os"

// lockFile does nothing on this system. The health check of the socket
// finds another daemon.
func lockFile(*os.File) error { return nil }

// processAlive cannot check a process on this system.
func processAlive(int) bool { return true }
