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
	l := &Listener{Listener: ln}
	defer l.Close()
	go func() {
		c, err := net.Dial("unix", p)
		if err == nil {
			defer c.Close()
			c.Write([]byte("x"))
		}
	}()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cr, err := Get(c)
	if err != nil {
		t.Fatal(err)
	}
	if cr.UID != os.Getuid() || cr.PID == 0 {
		t.Fatalf("bad cred %+v", cr)
	}
}
