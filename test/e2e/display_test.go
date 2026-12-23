//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of the display of a sandbox (docs/display.md). The guest agent
// runs a VNC server in the guest. The daemon carries each viewer
// connection over a WebSocket (client.DialDisplay). sandpit display gives
// a viewer port on the host with a one-time password.

const (
	// displayReadyTimeout is the longest wait for the VNC server. The
	// guest agent tries again after at most 30 seconds.
	displayReadyTimeout = 3 * time.Minute
	// displayStepTimeout limits one RFB step: a handshake or a screen.
	displayStepTimeout = time.Minute
	// displayPackages are the Alpine packages of the VNC server and of
	// the colour command.
	displayPackages = "tigervnc xsetroot"
)

// installDisplay installs the VNC server in an Alpine sandbox as root.
// The test template has no X server.
func installDisplay(t *testing.T, d *Daemon, name string) {
	t.Helper()
	r := d.Run(t, "exec", "-u", "root", name, "--", "sh", "-c",
		"apk add --no-cache "+displayPackages+" >/tmp/apk.log 2>&1 || { tail -n 20 /tmp/apk.log; exit 1; }")
	if r.Code != 0 {
		t.Fatalf("install the VNC server in sandbox %s: %s", name, r)
	}
}

// waitDisplayReady waits until the VNC server of the sandbox is ready.
func waitDisplayReady(t *testing.T, c *client.Client, name string) *api.SandboxDisplay {
	t.Helper()
	var st *api.SandboxDisplay
	Poll(t, displayReadyTimeout, "the display of "+name+" is ready", func() error {
		var err error
		st, err = c.SandboxDisplay(context.Background(), name)
		if err != nil {
			return err
		}
		if st.State != api.SandboxDisplayStateReady {
			msg := "the state is " + string(st.State)
			if st.Error != nil {
				msg += ": " + *st.Error
			}
			return errors.New(msg)
		}
		return nil
	})
	return st
}

// viewScreen does the RFB handshake on conn with the password (empty for
// security type None), and returns the screen.
func viewScreen(conn net.Conn, password string) (display.ServerInit, color.RGBA, error) {
	_ = conn.SetDeadline(time.Now().Add(displayStepTimeout))
	defer conn.SetDeadline(time.Time{})
	if _, err := display.ClientHandshake(conn, password); err != nil {
		return display.ServerInit{}, color.RGBA{}, fmt.Errorf("handshake: %w", err)
	}
	si, err := display.ClientInit(conn, true)
	if err != nil {
		return display.ServerInit{}, color.RGBA{}, fmt.Errorf("init: %w", err)
	}
	img, err := display.Snapshot(conn, si)
	if err != nil {
		return si, color.RGBA{}, fmt.Errorf("screen: %w", err)
	}
	return si, img.RGBAAt(si.Width/2, si.Height/2), nil
}

// isRed tells if c is the red of xsetroot -solid '#ff0000'.
func isRed(c color.RGBA) bool { return c.R > 200 && c.G < 50 && c.B < 50 }

// displayEvents returns the display events of the sandbox ID.
func displayEvents(l *eventLog, id string) (connected, disconnected []api.Event) {
	evs, _ := l.events()
	for _, ev := range evs {
		if ev.Data["sandbox"] != id {
			continue
		}
		switch ev.Type {
		case "display.connected":
			connected = append(connected, ev)
		case "display.disconnected":
			disconnected = append(disconnected, ev)
		}
	}
	return connected, disconnected
}

func TestDisplay(t *testing.T) {
	d := Shared(t)
	evlog := collectEvents(t, d, "display.connected", "display.disconnected")
	c := d.Client()
	ctx := Context(t)
	sb := d.CreateShell(t, "", "--display=800x600")
	if sb.Display == nil || sb.Display.Width != 800 || sb.Display.Height != 600 {
		t.Fatalf("display of the new sandbox = %+v, want 800x600", sb.Display)
	}
	if r := d.Run(t, "inspect", sb.Name); r.Code != 0 || !strings.Contains(r.Stdout, "800x600 (connect with: sandpit display "+sb.Name+")") {
		t.Errorf("inspect has no display row: %s", r)
	}
	if env := d.Sh(t, sb.Name, "echo $DISPLAY"); strings.TrimSpace(env) != ":99" {
		t.Errorf("DISPLAY = %q, want :99", env)
	}

	installDisplay(t, d, sb.Name)
	st := waitDisplayReady(t, c, sb.Name)
	if !st.Enabled || st.Width == nil || *st.Width != 800 || st.Height == nil || *st.Height != 600 || st.Server == nil {
		t.Errorf("display = %+v, want 800x600 with a server", st)
	}
	d.Sh(t, sb.Name, "xsetroot -solid '#ff0000'")

	// The screen through the API is red.
	conn, err := c.DialDisplay(ctx, sb.Name)
	if err != nil {
		t.Fatalf("DialDisplay: %v", err)
	}
	si, px, err := viewScreen(conn, "")
	if err != nil {
		t.Fatalf("the screen through the API: %v", err)
	}
	if si.Width != 800 || si.Height != 600 || !isRed(px) {
		t.Errorf("screen %dx%d, pixel %v; want 800x600 and red", si.Width, si.Height, px)
	}
	if st, err := c.SandboxDisplay(ctx, sb.Name); err != nil || st.Viewers != 1 {
		t.Errorf("display with one viewer = %+v, %v", st, err)
	}
	conn.Close()

	// At most 4 viewers.
	var viewers []net.Conn
	for i := range display.MaxViewers {
		v, err := c.DialDisplay(ctx, sb.Name)
		if err != nil {
			t.Fatalf("viewer %d: %v", i+1, err)
		}
		viewers = append(viewers, v)
	}
	var ae *client.Error
	if _, err := c.DialDisplay(ctx, sb.Name); !errors.As(err, &ae) || ae.Status != 429 || ae.Code != client.CodeTooManyRequests {
		t.Errorf("viewer %d: %v, want 429 too_many_requests", display.MaxViewers+1, err)
	}
	for _, v := range viewers {
		v.Close()
	}
	Poll(t, time.Minute, "the viewers are closed", func() error {
		st, err := c.SandboxDisplay(context.Background(), sb.Name)
		if err != nil {
			return err
		}
		if st.Viewers != 0 {
			return fmt.Errorf("%d viewers", st.Viewers)
		}
		return nil
	})

	// The events have the viewers and the byte counts, and no RFB data.
	Poll(t, time.Minute, "the display events", func() error {
		conn, disc := displayEvents(evlog, sb.Id)
		if len(conn) < 1+display.MaxViewers || len(disc) < len(conn) {
			return fmt.Errorf("%d connected and %d disconnected", len(conn), len(disc))
		}
		return nil
	})
	connected, disconnected := displayEvents(evlog, sb.Id)
	if ev := connected[0]; ev.Sandbox == nil || *ev.Sandbox != sb.Name || ev.Data["viewer"] == "" || ev.Data["client"] != "local" {
		t.Errorf("connected event %+v, want the sandbox, a viewer and the client local", ev)
	}
	if in, _ := disconnected[0].Data["bytes_in"].(float64); in <= 0 {
		t.Errorf("disconnected event %+v, want bytes_in", disconnected[0])
	}
	_, raw := evlog.events()
	if s := strings.Join(raw, "\n"); strings.Contains(s, "RFB 003") {
		t.Error("an event has RFB data")
	}

	// A read token can see the display, but not connect.
	readTok, err := c.CreateToken(ctx, api.TokenCreate{Name: UniqueName("disp-read"), Scope: api.TokenScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.DeleteToken(context.Background(), readTok.Token.Id) })
	read, err := client.New(hostURL(d.Paths.Socket()), client.WithToken(readTok.Value), client.WithUserAgent("sandpit-e2e"))
	if err != nil {
		t.Fatal(err)
	}
	if st, err := read.SandboxDisplay(ctx, sb.Name); err != nil || !st.Enabled {
		t.Errorf("display with the read token = %+v, %v", st, err)
	}
	if _, err := read.DialDisplay(ctx, sb.Name); !client.IsForbidden(err) || !errors.As(err, &ae) || ae.Reason != client.ReasonInsufficientScope {
		t.Errorf("connect with the read token: %v, want 403 insufficient_scope", err)
	}

	// sandpit display: the viewer must give the printed password.
	testDisplayCLI(t, d, sb.Name)

	// A stop closes the viewers. The display stays after the start.
	open, err := c.DialDisplay(ctx, sb.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if r := d.Run(t, "stop", sb.Name); r.Code != 0 {
		t.Fatalf("stop: %s", r)
	}
	_ = open.SetReadDeadline(time.Now().Add(displayStepTimeout))
	buf := make([]byte, 4096)
	for {
		if _, err := open.Read(buf); err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				t.Error("the viewer stays open after the stop")
			}
			break
		}
	}
	Poll(t, time.Minute, "a disconnected event for the stop", func() error {
		_, disc := displayEvents(evlog, sb.Id)
		for _, ev := range disc {
			if ev.Data["error"] == "the sandbox stopped" {
				return nil
			}
		}
		return errors.New("no event with the error \"the sandbox stopped\"")
	})
	if st, err := c.SandboxDisplay(ctx, sb.Name); err != nil || st.State != api.SandboxDisplayStateOff || !st.Enabled {
		t.Errorf("display of the stopped sandbox = %+v, %v", st, err)
	}
	if _, err := c.DialDisplay(ctx, sb.Name); !client.IsConflict(err) {
		t.Errorf("connect to the stopped sandbox: %v, want 409", err)
	}
	if r := d.Run(t, "start", sb.Name); r.Code != 0 {
		t.Fatalf("start: %s", r)
	}
	if got := d.Inspect(t, sb.Name); got.Display == nil || got.Display.Width != 800 || got.Display.Height != 600 {
		t.Errorf("display after the start = %+v, want 800x600", got.Display)
	}
	waitDisplayReady(t, c, sb.Name)
	d.Sh(t, sb.Name, "xsetroot -solid '#ff0000'")
	conn, err = c.DialDisplay(ctx, sb.Name)
	if err != nil {
		t.Fatalf("DialDisplay after the start: %v", err)
	}
	if si, px, err := viewScreen(conn, ""); err != nil || si.Width != 800 || !isRed(px) {
		t.Errorf("screen after the start: %dx%d %v, %v", si.Width, si.Height, px, err)
	}
	conn.Close()

	// A sandbox with no display.
	plain := d.CreateShell(t, "")
	if plain.Display != nil {
		t.Errorf("display of a sandbox with no --display = %+v", plain.Display)
	}
	if st, err := c.SandboxDisplay(ctx, plain.Name); err != nil || st.Enabled || st.State != api.SandboxDisplayStateOff {
		t.Errorf("display of a sandbox with no display = %+v, %v", st, err)
	}
	if _, err := c.DialDisplay(ctx, plain.Name); !client.IsConflict(err) || !errors.As(err, &ae) || ae.Reason != client.ReasonDisplayOff {
		t.Errorf("connect to a sandbox with no display: %v, want 409 display_off", err)
	}
	if r := d.Run(t, "display", plain.Name); r.Code != 125 || !strings.Contains(r.Stderr, "has no display") {
		t.Errorf("sandpit display for a sandbox with no display: %s", r)
	}
	if r := d.Run(t, "create", "shell", "--mode", "mountless", "--name", UniqueName("bad"), "--display=100x100"); r.Code != 125 || !strings.Contains(r.Stderr, "bad --display") {
		t.Errorf("create with a bad size: %s", r)
	}
}

// testDisplayCLI runs sandpit display for the sandbox, and connects to its
// viewer port with the printed password and with a wrong password.
func testDisplayCLI(t *testing.T, d *Daemon, name string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := d.Command(ctx, "--format", "json", "display", name)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr syncBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sandpit display: %v", err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	lines := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	var line string
	select {
	case line = <-lines:
	case <-time.After(displayStepTimeout):
		t.Fatalf("sandpit display printed no address; stderr:\n%s", stderr.String())
	}
	var out struct {
		Sandbox  string `json:"sandbox"`
		URL      string `json:"url"`
		Address  string `json:"address"`
		Password string `json:"password"`
		Width    int    `json:"width"`
		Height   int    `json:"height"`
	}
	if err := json.Unmarshal([]byte(line), &out); err != nil {
		t.Fatalf("read the output of sandpit display %q: %v; stderr:\n%s", line, err, stderr.String())
	}
	host, _, err := net.SplitHostPort(out.Address)
	if err != nil || host != "127.0.0.1" || out.URL != "vnc://"+out.Address || len(out.Password) != display.PasswordLen || out.Width != 800 {
		t.Fatalf("output of sandpit display = %+v, want a loopback address and a password of %d characters", out, display.PasswordLen)
	}

	// A wrong password is refused.
	wrong := strings.Repeat("x", display.PasswordLen)
	if wrong == out.Password {
		wrong = strings.Repeat("y", display.PasswordLen)
	}
	v, err := net.DialTimeout("tcp", out.Address, displayStepTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := viewScreen(v, wrong); !errors.Is(err, display.ErrAuth) {
		t.Errorf("a wrong password: %v, want %v", err, display.ErrAuth)
	}
	v.Close()

	// The printed password gives the red screen.
	v, err = net.DialTimeout("tcp", out.Address, displayStepTimeout)
	if err != nil {
		t.Fatal(err)
	}
	si, px, err := viewScreen(v, out.Password)
	if err != nil {
		t.Fatalf("the screen through sandpit display: %v; stderr:\n%s", err, stderr.String())
	}
	if si.Width != 800 || si.Height != 600 || !isRed(px) {
		t.Errorf("screen through sandpit display %dx%d, pixel %v; want 800x600 and red", si.Width, si.Height, px)
	}
	v.Close()

	Poll(t, time.Minute, "the log lines of sandpit display", func() error {
		s := stderr.String()
		if !strings.Contains(s, "wrong password") || !strings.Contains(s, "connected") {
			return fmt.Errorf("stderr:\n%s", s)
		}
		return nil
	})
	if strings.Contains(stderr.String(), out.Password) {
		t.Error("sandpit display wrote the password to stderr")
	}
	logData, err := os.ReadFile(d.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logData), out.Password) {
		t.Error("the daemon log has the password")
	}
}
