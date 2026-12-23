//go:build !windows

package sshagent

import (
	"net"
	"path/filepath"
	"testing"
)

// listenEndpoint listens at a new path that the checks of this system
// accept: a Unix socket in a private folder.
func listenEndpoint(t testing.TB) (net.Listener, string) {
	t.Helper()
	p := filepath.Join(sockTempDir(t), "agent.sock")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	return ln, p
}

// needSocketAgent does nothing: this system accepts agent sockets.
func needSocketAgent(testing.TB) {}
