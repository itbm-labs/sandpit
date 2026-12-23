package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/peercred"
	"github.com/itbm-labs/sandpit/internal/winjail"
	"github.com/itbm-labs/sandpit/internal/winsec"
)

// envPipeChild makes the test binary act as a jailed client of a pipe in
// TestPipeJailChild. The value is the pipe name.
const envPipeChild = "SANDPIT_TEST_PIPE_CHILD"

// The exit codes of the jailed child.
const (
	childRefused    = 0 // it connected, and the server closed the connection at once
	childDialDenied = 3 // the access list of the pipe refused it
	childAccepted   = 4 // the server answered: the peer check let it in
	childOtherError = 5 // another error
)

// childReadTimeout limits the wait of the jailed child for the server.
const childReadTimeout = 10 * time.Second

// testPipeName returns a pipe name for one test.
func testPipeName() string {
	return fmt.Sprintf(`\\.\pipe\sandpitd-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
}

// serveRefusals accepts connections on ln with the peer check of the
// daemon. It sends each refusal to rejected, and closes each accepted
// connection after it writes "ok".
func serveRefusals(ln net.Listener, rejected chan<- error) {
	pl := &peercred.Listener{Listener: ln, OnReject: func(err error) {
		select {
		case rejected <- err:
		default:
		}
	}}
	for {
		c, err := pl.Accept()
		if err != nil {
			return
		}
		_, _ = c.Write([]byte("ok"))
		c.Close()
	}
}

// TestPipeSecondDaemonFails checks the first-instance flag: a second
// listen on the pipe of a daemon fails, and the error names the process
// that owns the pipe.
func TestPipeSecondDaemonFails(t *testing.T) {
	name := testPipeName()
	ln, err := listen(name)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveRefusals(ln, make(chan error, 8))

	ln2, err := listen(name)
	if err == nil {
		ln2.Close()
		t.Fatal("a second listener on the pipe of a daemon works")
	}
	sid, _ := winsec.CurrentUserSID()
	if want := fmt.Sprintf("another process (PID %d, SID %s) owns the named pipe", os.Getpid(), sid); !strings.Contains(err.Error(), want) {
		t.Errorf("second listen: %v; want %q", err, want)
	}
	// The pipe of the first daemon still works.
	if !healthyPipe(t, name) {
		t.Error("the first listener does not answer")
	}
}

// healthyPipe tells if the test server on the pipe answers "ok".
func healthyPipe(t *testing.T, name string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dialAPI(ctx, name)
	if err != nil {
		return false
	}
	defer c.Close()
	b, _ := io.ReadAll(io.LimitReader(c, 16))
	return string(b) == "ok"
}

// TestPipeAccessList checks that only this user and LocalSystem can open
// the pipe, so a process of another SID cannot connect. The access list is
// protected: it takes no entries from elsewhere.
func TestPipeAccessList(t *testing.T) {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	name := testPipeName()
	ln, err := listen(name)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveRefusals(ln, make(chan error, 8))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := winio.DialPipeAccess(ctx, name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := windows.Handle(c.(interface{ Fd() uintptr }).Fd())
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Error("the access list of the pipe is not protected")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("the pipe has no access list: %v", err)
	}
	user := false
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Errorf("entry %d has the type %d", i, ace.Header.AceType)
			continue
		}
		s := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		switch s {
		case sid:
			user = true
		case winsec.SIDLocalSystem:
		default:
			t.Errorf("the access list gives access to the SID %s", s)
		}
	}
	if !user {
		t.Error("the access list gives no access to the user")
	}
}

// TestPipeRefusesRestrictedToken starts a client with the token and the job
// of the helper jail (package winjail). The peer check must refuse it.
func TestPipeRefusesRestrictedToken(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := testPipeName()
	ln, err := listen(name)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	rejected := make(chan error, 8)
	go serveRefusals(ln, rejected)

	out, err := os.Create(filepath.Join(t.TempDir(), "child.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	p, err := winjail.Start(winjail.Config{
		Exe:         exe,
		Args:        []string{"-test.run=^TestPipeJailChild$"},
		Env:         []string{envPipeChild + "=" + name},
		Stdout:      out,
		Stderr:      out,
		MemoryLimit: winjail.JobMemory(0),
		KillOnClose: true,
	})
	if err != nil {
		t.Fatalf("start the jailed child: %v", err)
	}
	code := uint32(0)
	if err := p.Wait(); err != nil {
		var ee *winjail.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("wait for the jailed child: %v", err)
		}
		code = ee.Code
	}
	log, _ := os.ReadFile(out.Name())
	switch code {
	case childRefused:
		select {
		case err := <-rejected:
			var pe *winsec.PeerError
			if !errors.Is(err, peercred.ErrLimitedPeer) || !errors.As(err, &pe) || !strings.Contains(pe.Reason, "restricted") {
				t.Errorf("refusal %v, want a restricted token", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the server closed the connection, but the peer check reported no refusal")
		}
	case childDialDenied:
		t.Logf("the access list of the pipe refused the jailed child: %s", log)
	case childAccepted:
		t.Fatalf("the daemon accepted a client with a restricted token; child output: %s", log)
	default:
		t.Fatalf("jailed child: exit code %d; output: %s", code, log)
	}
}

// TestPipeJailChild is the jailed client of TestPipeRefusesRestrictedToken.
// It runs only in the child process.
func TestPipeJailChild(t *testing.T) {
	name := os.Getenv(envPipeChild)
	if name == "" {
		t.Skip("only for TestPipeRefusesRestrictedToken")
	}
	os.Exit(pipeChild(name))
}

// pipeChild connects to the pipe name and tells by its exit code what the
// server did.
func pipeChild(name string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := winio.DialPipeContext(ctx, name)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		fmt.Println("dial:", err)
		return childDialDenied
	}
	if err != nil {
		fmt.Println("dial:", err)
		return childOtherError
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(childReadTimeout))
	b, err := io.ReadAll(io.LimitReader(c, 16))
	if len(b) > 0 {
		fmt.Printf("the server answered %q\n", b)
		return childAccepted
	}
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, windows.ERROR_BROKEN_PIPE) && !errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
		fmt.Println("read:", err)
		return childOtherError
	}
	return childRefused
}
