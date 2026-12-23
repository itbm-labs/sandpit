package peercred

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// TestClosedPeer checks a peer that closed its connection before the
// check. macOS keeps the user of the peer, so the peer rule still applies,
// but it no longer gives the process ID.
func TestClosedPeer(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	// The end of the stream shows that the peer is disconnected.
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("read from a closed peer: %v", err)
	}
	cr, err := Get(c)
	if err != nil {
		t.Fatal(err)
	}
	if cr.UID != os.Getuid() || cr.PID != 0 {
		t.Errorf("bad cred %+v", cr)
	}
	if err := cr.CheckSameUser(); err != nil {
		t.Errorf("CheckSameUser: %v", err)
	}
}
