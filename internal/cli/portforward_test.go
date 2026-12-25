package cli

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// freeLocalPort returns a TCP port of 127.0.0.1 that no program uses now.
func freeLocalPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

func TestPortForward(t *testing.T) {
	// The server in the sandbox answers after the end of the request.
	server, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go func() {
		for {
			c, err := server.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				b, _ := io.ReadAll(c)
				_, _ = c.Write([]byte("got " + string(b)))
			}()
		}
	}()

	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "web", Agent: "claude", State: api.SandboxStateRunning})
	h.srv.Lock()
	h.srv.PortDial = func(name string, port int) (clienttest.PortStream, error) {
		if name != "web" || port != 3000 {
			return nil, errors.New("closed")
		}
		c, err := net.Dial("tcp4", server.Addr().String())
		if err != nil {
			return nil, err
		}
		return c.(*net.TCPConn), nil
	}
	h.srv.Unlock()

	one, two := freeLocalPort(t), freeLocalPort(t)
	done := make(chan int, 1)
	go func() {
		done <- h.run("--format", "json", "port", "forward", "web", one+":3000", "127.0.0.1:"+two+":4000")
	}()
	var list []map[string]any
	waitUntil(t, "the list of the ports", func() bool {
		select {
		case code := <-done:
			t.Fatalf("exit %d, stderr %q", code, h.errs())
		default:
		}
		line, _, ok := strings.Cut(h.out(), "\n")
		return ok && json.Unmarshal([]byte(line), &list) == nil
	})
	if len(list) != 2 || list[0]["local"] != "127.0.0.1:"+one || list[1]["port"] != 4000.0 {
		t.Errorf("ports %v", list)
	}

	dial := func(port string) *net.TCPConn {
		c, err := net.DialTimeout("tcp4", "127.0.0.1:"+port, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(15 * time.Second))
		t.Cleanup(func() { _ = c.Close() })
		return c.(*net.TCPConn)
	}
	c := dial(one)
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(c); err != nil || string(b) != "got hello" {
		t.Errorf("answer %q, %v", b, err)
	}

	// A port with no server: the connection ends, and the user learns why,
	// one time.
	for range 3 {
		// The command resets the connection. On a loaded computer, the reset
		// can come before the dial returns, and the dial fails. The warning
		// below shows that the command got a connection.
		c, err := net.DialTimeout("tcp4", "127.0.0.1:"+two, 5*time.Second)
		if err != nil {
			continue
		}
		_ = c.SetDeadline(time.Now().Add(15 * time.Second))
		b, err := io.ReadAll(c)
		_ = c.Close()
		if err == nil && len(b) > 0 {
			t.Errorf("answer %q", b)
		}
	}
	waitUntil(t, "the warning", func() bool {
		return strings.Contains(h.errs(), "no server listens on port 4000 in sandbox web. Start the server")
	})
	if n := strings.Count(h.errs(), "port 4000"); n != 1 {
		t.Errorf("%d warnings: %q", n, h.errs())
	}

	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d, stderr %q", code, h.errs())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("port forward did not stop at SIGINT")
	}
	if c, err := net.Dial("tcp4", "127.0.0.1:"+one); err == nil {
		_ = c.Close()
		t.Error("the local port is open after the end")
	}
}

func TestPortForwardErrors(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "web", Agent: "claude", State: api.SandboxStateRunning})
	h.srv.AddSandbox(api.Sandbox{Name: "off", Agent: "claude", State: api.SandboxStateStopped})
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	used := strconv.Itoa(busy.Addr().(*net.TCPAddr).Port)
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"web"}, "one or more ports"},
		{[]string{"web", "0"}, "bad port"},
		{[]string{"web", "0.0.0.0:8080:3000"}, "loopback address"},
		{[]string{"web", "3000", "3000:80"}, "two ports use the local address 127.0.0.1:3000"},
		{[]string{"web", "3000/udp"}, "bad port"},
		{[]string{"off", "3000"}, "sandbox off is not running"},
		{[]string{"nope", "3000"}, "nope"},
		{[]string{"web", used + ":3000"}, "in use by another program"},
	} {
		if code := h.run(append([]string{"port", "forward"}, tt.args...)...); code != 125 || !strings.Contains(h.errs(), tt.want) {
			t.Errorf("%v: exit %d, stderr %q", tt.args, code, h.errs())
		}
	}
	h.srv.Lock()
	h.srv.NoPortConnect = true
	h.srv.Unlock()
	if code := h.run("port", "forward", "web", "3000"); code != 125 || !strings.Contains(h.errs(), "older than this CLI") {
		t.Errorf("old daemon: exit %d, stderr %q", code, h.errs())
	}
}
