package vmm

import (
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/connpass"
)

// TestAgentConns checks the agent socket of the helper: only the host user
// can open it, and each connection gets to the other end of the socket
// pair, also one that comes before the guest listens.
func TestAgentConns(t *testing.T) {
	dir, err := os.MkdirTemp("", "agentconns")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "agent.sock")
	// The file of an earlier run goes.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := listenAgent(path, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("the agent socket: %v, %v; want a socket that only its user can open", fi, err)
	}
	served := make(chan struct{})
	go func() { defer close(served); a.serve() }()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "early"); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Dup(int(a.guest.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := connpass.NewListener(fd)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(s, buf); err != nil || string(buf) != "early" {
		t.Errorf("the guest read %q, %v", buf, err)
	}
	a.close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Error("serve did not end at close")
	}
	if _, err := os.Lstat(path); err == nil {
		t.Error("the socket is still there after close")
	}
}
