package clienttest

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// newDisplayClient starts a fake daemon with the running sandbox "screen"
// (800x600 display), the running sandbox "plain" (no display) and the
// stopped sandbox "asleep" (with a display).
func newDisplayClient(t *testing.T) (*client.Client, *Server) {
	t.Helper()
	c, srv := newStubClient(t)
	srv.AddSandbox(api.Sandbox{Name: "screen", Agent: "claude", Display: &api.DisplaySize{Width: 800, Height: 600}})
	srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude"})
	srv.AddSandbox(api.Sandbox{Name: "asleep", Agent: "claude", State: api.SandboxStateStopped,
		Display: &api.DisplaySize{Width: 1280, Height: 800}})
	return c, srv
}

// displayEvents returns the data of the display events of the fake.
func displayEvents(srv *Server, typ string) []map[string]any {
	srv.Lock()
	defer srv.Unlock()
	var out []map[string]any
	for _, ev := range srv.events {
		if ev.Type == typ {
			out = append(out, ev.Data)
		}
	}
	return out
}

func TestSandboxDisplay(t *testing.T) {
	c, _ := newDisplayClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	d, err := c.SandboxDisplay(ctx, "screen")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Enabled || d.State != api.SandboxDisplayStateReady || d.Width == nil || *d.Width != 800 ||
		d.Height == nil || *d.Height != 600 || d.Viewers != 0 {
		t.Errorf("display %+v", d)
	}
	if d, err = c.SandboxDisplay(ctx, "plain"); err != nil || d.Enabled || d.State != api.SandboxDisplayStateOff || d.Width != nil {
		t.Errorf("no display: %+v, %v", d, err)
	}
	if d, err = c.SandboxDisplay(ctx, "asleep"); err != nil || !d.Enabled || d.State != api.SandboxDisplayStateOff {
		t.Errorf("stopped sandbox: %+v, %v", d, err)
	}
	if _, err := c.SandboxDisplay(ctx, "nope"); !client.IsNotFound(err) {
		t.Errorf("unknown sandbox: %v", err)
	}
}

func TestDialDisplaySnapshot(t *testing.T) {
	c, srv := newDisplayClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	conn, err := c.DialDisplay(ctx, "screen")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err := display.ClientHandshake(conn, ""); err != nil {
		t.Fatal(err)
	}
	si, err := display.ClientInit(conn, true)
	if err != nil {
		t.Fatal(err)
	}
	if si.Width != 800 || si.Height != 600 {
		t.Errorf("screen %dx%d, want 800x600", si.Width, si.Height)
	}
	img, err := display.Snapshot(conn, si)
	if err != nil {
		t.Fatal(err)
	}
	if got := img.RGBAAt(400, 300); got != DisplayColour {
		t.Errorf("pixel %v, want %v", got, DisplayColour)
	}

	// The status counts the open viewer.
	if d, err := c.SandboxDisplay(ctx, "screen"); err != nil || d.Viewers != 1 {
		t.Errorf("viewers: %+v, %v", d, err)
	}
	if got := srv.DisplayDials(); len(got) != 1 || got[0] != "screen" {
		t.Errorf("dials %q", got)
	}
	ev := displayEvents(srv, "display.connected")
	if len(ev) != 1 || ev[0]["viewers"] != 1 || ev[0]["client"] != "local" {
		t.Errorf("connected events %v", ev)
	}

	conn.Close()
	waitFor(t, "display.disconnected", func() bool { return len(displayEvents(srv, "display.disconnected")) == 1 })
	ev = displayEvents(srv, "display.disconnected")
	if ev[0]["viewers"] != 0 || ev[0]["bytes_out"].(int64) == 0 {
		t.Errorf("disconnected event %v", ev[0])
	}
	if d, err := c.SandboxDisplay(ctx, "screen"); err != nil || d.Viewers != 0 {
		t.Errorf("viewers after close: %+v, %v", d, err)
	}
}

func TestDialDisplayErrors(t *testing.T) {
	c, srv := newDisplayClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, err := c.DialDisplay(ctx, "plain")
	if e := expectAPIError(t, err, http.StatusConflict, client.CodeConflict); e != nil && (e.Reason != client.ReasonDisplayOff || e.Hint == "") {
		t.Errorf("no display: %+v", e)
	}
	_, err = c.DialDisplay(ctx, "asleep")
	if e := expectAPIError(t, err, http.StatusConflict, client.CodeConflict); e != nil && e.Reason != "" {
		t.Errorf("stopped sandbox: %+v", e)
	}
	if _, err := c.DialDisplay(ctx, "nope"); !client.IsNotFound(err) {
		t.Errorf("unknown sandbox: %v", err)
	}

	srv.SetFailDisplay(&api.Error{Code: "unavailable", Message: "the VNC server is not ready"})
	_, err = c.DialDisplay(ctx, "screen")
	expectAPIError(t, err, http.StatusServiceUnavailable, client.CodeUnavailable)
	srv.SetFailDisplay(nil)

	// Hold 4 viewers open: the fifth gets too_many_requests.
	release := make(chan struct{})
	srv.SetDisplayHandler(func(_ string, c net.Conn) { <-release })
	var conns []net.Conn
	for range display.MaxViewers {
		conn, err := c.DialDisplay(ctx, "screen")
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, conn)
	}
	_, err = c.DialDisplay(ctx, "screen")
	expectAPIError(t, err, http.StatusTooManyRequests, client.CodeTooManyRequests)
	close(release)
	for _, conn := range conns {
		_, _ = io.Copy(io.Discard, conn)
		conn.Close()
	}
	waitFor(t, "the viewers close", func() bool {
		d, err := c.SandboxDisplay(ctx, "screen")
		return err == nil && d.Viewers == 0
	})

	// A plain GET gives 400 with a hint.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://sandpit/v1/sandboxes/screen/display/connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := unixClient(srv.Socket).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "sandpit display screen") {
		t.Errorf("plain GET: %d %s", resp.StatusCode, body)
	}
}

func TestCreateDisplay(t *testing.T) {
	c, _ := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	start := false
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Name: ptr("viewer"), Agent: "claude", Start: &start,
		Display: &api.DisplaySize{Width: 1024, Height: 768}})
	if err == nil {
		_, err = c.Wait(ctx, op.Id)
	}
	if err != nil {
		t.Fatal(err)
	}
	sb, err := c.GetSandbox(ctx, "viewer")
	if err != nil {
		t.Fatal(err)
	}
	if sb.Display == nil || sb.Display.Width != 1024 || sb.Display.Height != 768 {
		t.Errorf("display %+v", sb.Display)
	}
	_, err = c.CreateSandbox(ctx, api.SandboxCreate{Name: ptr("tiny"), Agent: "claude", Start: &start,
		Display: &api.DisplaySize{Width: 100, Height: 100}})
	expectAPIError(t, err, http.StatusBadRequest, client.CodeInvalid)
}
