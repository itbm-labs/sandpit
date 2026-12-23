package peercred

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// testPipe returns a named pipe name for one test.
func testPipe(t *testing.T) string {
	return fmt.Sprintf(`\\.\pipe\sandpit-peercred-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
}

// TestPipePeer checks both ends of a named pipe connection in this
// process: the server end finds the client, and the client end finds the
// server. Both are this process, with the full token of the user.
func TestPipePeer(t *testing.T) {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	name := testPipe(t)
	ln, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: winsec.OwnerOnlySDDL(sid)})
	if err != nil {
		t.Fatal(err)
	}
	// Accept skips a refused connection. Close the listener then, so that
	// the test fails at once and does not hang.
	l := &Listener{Listener: ln, OnReject: func(err error) {
		t.Errorf("the listener refused this process: %v", err)
		ln.Close()
	}}
	defer l.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	client, err := winio.DialPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, ok := <-accepted
	if !ok {
		t.Fatal("the listener refused this process")
	}
	defer server.Close()
	for end, c := range map[string]net.Conn{"server": server, "client": client} {
		cr, err := Get(c)
		if err != nil {
			t.Fatalf("%s end: %v", end, err)
		}
		if cr.PID != os.Getpid() || cr.SID != sid || cr.UID != -1 || cr.Restricted || cr.AppContainer || cr.Integrity < winsec.IntegrityMedium {
			t.Errorf("%s end: credentials %+v", end, cr)
		}
		if err := CheckSameUser(c); err != nil {
			t.Errorf("%s end: CheckSameUser: %v", end, err)
		}
		if err := CheckSameUserJailed(c); err != nil {
			t.Errorf("%s end: CheckSameUserJailed: %v", end, err)
		}
	}
}

// TestUnixPeer checks an AF_UNIX connection on Windows.
func TestUnixPeer(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Skipf("no AF_UNIX sockets: %v", err)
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
	cr, err := Get(c)
	if err != nil {
		t.Fatal(err)
	}
	if cr.PID != os.Getpid() || cr.SID == "" {
		t.Errorf("credentials %+v", cr)
	}
	if err := CheckSameUser(c); err != nil {
		t.Errorf("CheckSameUser: %v", err)
	}
}

// Some versions of Windows give the length 0 for the answer with the
// process ID, though they write it. A process ID of 0 stays an error.
func TestUnixPeerAnswer(t *testing.T) {
	for n, ok := range map[uint32]bool{0: true, 4: true, 2: false, 8: false} {
		if err := checkAnswerLen(nil, n); (err == nil) != ok {
			t.Errorf("checkAnswerLen(nil, %d) = %v, want ok %v", n, err, ok)
		}
	}
	if err := checkAnswerLen(net.ErrClosed, 4); err == nil {
		t.Error("checkAnswerLen drops the error of the call")
	}
	if _, err := checkPID(0); err == nil {
		t.Error("checkPID accepts process ID 0")
	}
}

// A connection that is neither a pipe nor a socket has no peer.
func TestGetOtherConn(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if _, err := Get(a); err == nil {
		t.Error("Get of an in-memory pipe gives no error")
	}
}
