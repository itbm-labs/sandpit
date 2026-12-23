package peercred

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestSameUser(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	// Accept skips a refused connection and waits for the next one. Close
	// the listener then, so that the test fails at once and does not hang.
	l := &Listener{Listener: ln, OnReject: func(err error) {
		t.Errorf("the listener refused this process: %v", err)
		ln.Close()
	}}
	defer l.Close()
	// The client stays open until the end of the test: macOS gives the
	// process ID of a peer only while the peer is connected.
	client, err := net.Dial("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cr, err := Get(c)
	if err != nil {
		t.Fatal(err)
	}
	if cr.UID != os.Getuid() || cr.PID != os.Getpid() {
		t.Fatalf("bad cred %+v", cr)
	}
}
