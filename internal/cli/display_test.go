package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// startDisplay runs "sandpit display" with args in the background. It
// waits for the address line and returns it with the channel of the exit
// code.
func startDisplay(t *testing.T, h *harness, args ...string) (displayAddress, <-chan int) {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- h.run(append([]string{"--format", "json", "display"}, args...)...) }()
	var out displayAddress
	waitUntil(t, "the address line", func() bool {
		select {
		case code := <-done:
			t.Fatalf("display ended with exit %d: stdout %q, stderr %q", code, h.out(), h.errs())
		default:
		}
		line, _, ok := strings.Cut(h.out(), "\n")
		return ok && json.Unmarshal([]byte(line), &out) == nil
	})
	return out, done
}

// stopDisplay sends SIGINT and checks the exit code 0.
func stopDisplay(t *testing.T, h *harness, done <-chan int) {
	t.Helper()
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d, stderr %q", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("display did not stop at SIGINT")
	}
}

// dialViewer connects to the viewer port like a VNC viewer.
func dialViewer(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestDisplayCommand(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "screen", Agent: "claude", Display: &api.DisplaySize{Width: 800, Height: 600}})
	out, done := startDisplay(t, h, "screen")

	if out.Sandbox != "screen" || out.Width != 800 || out.Height != 600 || len(out.Password) != display.PasswordLen {
		t.Errorf("address line %+v", out)
	}
	u, err := url.Parse(out.URL)
	if err != nil || u.Scheme != "vnc" || u.Host != out.Address {
		t.Fatalf("url %q (%v)", out.URL, err)
	}
	if host, _, _ := net.SplitHostPort(out.Address); host != "127.0.0.1" {
		t.Errorf("address %q is not on 127.0.0.1", out.Address)
	}

	// A wrong password fails and opens no guest connection.
	conn := dialViewer(t, out.Address)
	if _, err := display.ClientHandshake(conn, "wrongpw1"); !errors.Is(err, display.ErrAuth) {
		t.Errorf("wrong password: %v", err)
	}
	waitUntil(t, "the warning", func() bool { return strings.Contains(h.errs(), "gave a wrong password") })
	if n := len(h.srv.DisplayDials()); n != 0 {
		t.Errorf("a wrong password opened %d guest connections", n)
	}

	// The right password gives the screen of the sandbox.
	conn = dialViewer(t, out.Address)
	if _, err := display.ClientHandshake(conn, out.Password); err != nil {
		t.Fatal(err)
	}
	si, err := display.ClientInit(conn, true)
	if err != nil {
		t.Fatal(err)
	}
	if si.Width != 800 || si.Height != 600 {
		t.Errorf("server init %dx%d", si.Width, si.Height)
	}
	img, err := display.Snapshot(conn, si)
	if err != nil {
		t.Fatal(err)
	}
	if got := img.RGBAAt(400, 300); got != clienttest.DisplayColour {
		t.Errorf("pixel %v, want %v", got, clienttest.DisplayColour)
	}
	if dials := h.srv.DisplayDials(); len(dials) != 1 || dials[0] != "screen" {
		t.Errorf("guest connections %v", dials)
	}
	waitUntil(t, "the connect line", func() bool { return strings.Contains(h.errs(), "A viewer from 127.0.0.1:") })

	stopDisplay(t, h, done)
	if strings.Contains(h.errs(), out.Password) {
		t.Errorf("stderr has the password: %q", h.errs())
	}
}

func TestDisplayCommandText(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "screen", Agent: "claude", Display: &api.DisplaySize{Width: 800, Height: 600}})
	done := make(chan int, 1)
	go func() { done <- h.run("display", "screen", "--listen", "localhost:0") }()
	var addr, password string
	waitUntil(t, "the password line", func() bool {
		sc := bufio.NewScanner(strings.NewReader(h.out()))
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "VNC address: "); ok {
				addr = strings.TrimPrefix(v, "vnc://")
			}
			if v, ok := strings.CutPrefix(sc.Text(), "Password:    "); ok {
				password = v
			}
		}
		return addr != "" && password != ""
	})
	if !strings.HasPrefix(addr, "127.0.0.1:") || len(password) != display.PasswordLen {
		t.Errorf("address %q, password %q", addr, password)
	}
	if !strings.Contains(h.errs(), "Open the address in a VNC viewer and give the password to see the screen of sandbox screen (800x600).") {
		t.Errorf("stderr %q", h.errs())
	}
	conn := dialViewer(t, addr)
	if _, err := display.ClientHandshake(conn, password); err != nil {
		t.Fatal(err)
	}
	stopDisplay(t, h, done)
}

func TestDisplayCommandOpen(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "screen", Agent: "claude", Display: &api.DisplaySize{Width: 800, Height: 600}})
	opened := make(chan string, 1)
	old := openVNC
	openVNC = func(_ context.Context, _ func(string) string, u *url.URL) error {
		opened <- u.String()
		return errors.New("no viewer")
	}
	t.Cleanup(func() { openVNC = old })

	out, done := startDisplay(t, h, "screen", "--open")
	select {
	case got := <-opened:
		if got != out.URL {
			t.Errorf("opened %q, want %q", got, out.URL)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("--open opened nothing")
	}
	waitUntil(t, "the warning", func() bool {
		return strings.Contains(h.errs(), "Warning: cannot open a VNC viewer: no viewer. Open the address in a VNC viewer.")
	})
	stopDisplay(t, h, done)
}

func TestDisplayCommandGuestErrors(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "screen", Agent: "claude", Display: &api.DisplaySize{Width: 800, Height: 600}})
	h.srv.SetFailDisplay(&api.Error{Code: "unavailable", Message: "the VNC server of sandbox screen is not ready"})
	out, done := startDisplay(t, h, "screen")

	// The viewer gets the reason of the daemon after the right password.
	conn := dialViewer(t, out.Address)
	_, err := display.ClientHandshake(conn, out.Password)
	if err == nil || !strings.Contains(err.Error(), "the VNC server of sandbox screen is not ready") {
		t.Errorf("handshake error %v", err)
	}
	waitUntil(t, "the warning", func() bool {
		return strings.Contains(h.errs(), "Warning: the viewer from 127.0.0.1:") &&
			strings.Contains(h.errs(), "cannot connect: the VNC server of sandbox screen is not ready")
	})
	stopDisplay(t, h, done)
}

func TestDisplayCommandHandshakeSlots(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "screen", Agent: "claude", Display: &api.DisplaySize{Width: 800, Height: 600}})
	out, done := startDisplay(t, h, "screen")

	// Two viewers that do not answer hold the handshake slots. The CLI
	// closes a third connection at once.
	for range displayHandshakes {
		c := dialViewer(t, out.Address)
		var b [12]byte
		if _, err := c.Read(b[:]); err != nil {
			t.Fatal(err)
		}
	}
	c := dialViewer(t, out.Address)
	var b [1]byte
	if _, err := c.Read(b[:]); err == nil {
		t.Error("the third viewer got bytes")
	}
	waitUntil(t, "the warning", func() bool { return strings.Contains(h.errs(), "other viewers are in the handshake") })
	stopDisplay(t, h, done)
}

func TestDisplayCommandErrors(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "asleep", Agent: "claude", State: api.SandboxStateStopped,
		Display: &api.DisplaySize{Width: 1280, Height: 800}})

	for _, c := range []struct {
		args       []string
		code       int
		msg, hint  string
		noRequests bool
	}{
		{[]string{"plain"}, 125, "Error: sandbox plain has no display", "Hint: The display is fixed at create. Make a new sandbox with a display: sandpit run --display", false},
		{[]string{"asleep"}, 125, "Error: sandbox asleep is not running", "Hint: Start it with: sandpit start asleep", false},
		{[]string{"nope"}, 125, "Error: ", "", false},
		{[]string{"plain", "--listen", "0.0.0.0:0"}, 125, "is not a loopback address", "", true},
		{[]string{"plain", "--listen", ":5901"}, 125, "an empty host listens on all networks", "", true},
		{[]string{"plain", "--listen", "nonsense"}, 125, "is not HOST:PORT", "", true},
		{[]string{}, 125, "takes one sandbox NAME", "", true},
	} {
		before := len(h.srv.RequestsTo("GET", "/v1/sandboxes/plain/display"))
		code := h.run(append([]string{"display"}, c.args...)...)
		if code != c.code || !strings.Contains(h.errs(), c.msg) || !strings.Contains(h.errs(), c.hint) {
			t.Errorf("%v: exit %d, stderr %q", c.args, code, h.errs())
		}
		if h.out() != "" {
			t.Errorf("%v: stdout %q", c.args, h.out())
		}
		if after := len(h.srv.RequestsTo("GET", "/v1/sandboxes/plain/display")); c.noRequests && after != before {
			t.Errorf("%v: sent a request", c.args)
		}
	}
}

func TestCreateDisplayFlag(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	displayBody := func() *api.DisplaySize {
		t.Helper()
		var req api.SandboxCreate
		h.body("POST", "/v1/sandboxes", &req)
		return req.Display
	}

	h.mustRun(0, "create", "claude", ws, "--name", "plain")
	if d := displayBody(); d != nil {
		t.Errorf("no --display sent %+v", d)
	}
	h.mustRun(0, "create", "claude", ws, "--name", "dflt", "--display")
	if d := displayBody(); d == nil || d.Width != display.DefaultWidth || d.Height != display.DefaultHeight {
		t.Errorf("--display sent %+v", d)
	}
	h.mustRun(0, "create", "claude", ws, "--name", "sized", "--display=1024x768")
	if d := displayBody(); d == nil || d.Width != 1024 || d.Height != 768 {
		t.Errorf("--display=1024x768 sent %+v", d)
	}
	h.mustRun(0, "run", "claude", h.workspace("other"), "--detach", "--display=800X600")
	if d := displayBody(); d == nil || d.Width != 800 || d.Height != 600 {
		t.Errorf("run --display=800X600 sent %+v", d)
	}

	h.mustRun(0, "inspect", "sized")
	if !strings.Contains(h.out(), "Display:") || !strings.Contains(h.out(), "1024x768 (connect with: sandpit display sized)") {
		t.Errorf("inspect:\n%s", h.out())
	}
	h.mustRun(0, "inspect", "plain")
	if strings.Contains(h.out(), "Display:") {
		t.Errorf("inspect of a sandbox with no display:\n%s", h.out())
	}

	before := len(h.srv.RequestsTo("POST", "/v1/sandboxes"))
	for _, arg := range []string{"--display=100x100", "--display=big", "--display=4000x3000", "--display="} {
		if code := h.run("create", "claude", ws, arg); code != 125 || !strings.Contains(h.errs(), "bad --display") {
			t.Errorf("%s: exit %d, stderr %q", arg, code, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != before {
		t.Errorf("usage errors sent %d create requests", n-before)
	}
}
