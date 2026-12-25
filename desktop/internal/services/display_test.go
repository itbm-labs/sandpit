package services

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// addDisplaySandbox adds a running sandbox with a display of 800x600 to
// the fake daemon.
func addDisplaySandbox(e *env, name string) *api.Sandbox {
	return e.srv.AddSandbox(api.Sandbox{Name: name, Agent: "claude", Display: &api.DisplaySize{Width: 800, Height: 600}})
}

func TestDisplayStatus(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	addDisplaySandbox(e, "screen")
	e.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude"})
	e.srv.AddSandbox(api.Sandbox{Name: "stopped", Agent: "claude", State: api.SandboxStateStopped, Display: &api.DisplaySize{Width: 1024, Height: 768}})

	st, err := e.set.Display.Status(ctx, "screen")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.State != api.SandboxDisplayStateReady || st.Width == nil || *st.Width != 800 || st.Height == nil || *st.Height != 600 {
		t.Errorf("status of screen = %+v", st)
	}
	if st.Server == nil || *st.Server != "Xvnc" || st.Viewers != 0 {
		t.Errorf("server or viewers of screen = %v, %d", st.Server, st.Viewers)
	}

	st, err = e.set.Display.Status(ctx, "plain")
	if err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.State != api.SandboxDisplayStateOff {
		t.Errorf("status of plain = %+v", st)
	}

	st, err = e.set.Display.Status(ctx, "stopped")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.State != api.SandboxDisplayStateOff || st.Width == nil || *st.Width != 1024 {
		t.Errorf("status of stopped = %+v", st)
	}

	if _, err := e.set.Display.Status(ctx, "nope"); errCode(err) != CodeNotFound {
		t.Errorf("unknown sandbox: %v", err)
	}
	for _, bad := range []string{"", "a\x00b", "a\nb", strings.Repeat("a", 257)} {
		if _, err := e.set.Display.Status(ctx, bad); errCode(err) != CodeInvalid {
			t.Errorf("Status(%q) = %v, want invalid", bad, err)
		}
	}
}

func TestDisplayStatusCleansText(t *testing.T) {
	e := newEnv(t)
	sb := e.srv.AddSandbox(api.Sandbox{Name: "evil\x1b]0;title\x07\u202ename", Agent: "claude", Display: &api.DisplaySize{Width: 800, Height: 600}})
	st, err := e.set.Display.Status(context.Background(), sb.Id)
	if err != nil {
		t.Fatal(err)
	}
	if hasControl(st.Sandbox) || strings.Contains(st.Sandbox, "\x1b") {
		t.Errorf("sandbox name was not cleaned: %q", st.Sandbox)
	}
	if !strings.Contains(st.Sandbox, "evil") {
		t.Errorf("sandbox name = %q", st.Sandbox)
	}
}

func TestCleanOptional(t *testing.T) {
	if got := cleanOptional(nil, 10); got != nil {
		t.Errorf("nil gave %q", *got)
	}
	empty := "\x1b\x00"
	if got := cleanOptional(&empty, 10); got != nil {
		t.Errorf("control text gave %q", *got)
	}
	long := "Xvnc \x1b[31mfailed\u202e" + strings.Repeat("x", 100)
	got := cleanOptional(&long, 20)
	if got == nil || hasControl(*got) || len(*got) > 20+len("...") {
		t.Errorf("clean of a long text = %v", got)
	}
}

// readScreen does the RFB handshake on c and returns the screen size and
// the colour of the first pixel.
func readScreen(t *testing.T, c net.Conn) (int, int, [3]uint8) {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := display.ClientHandshake(c, ""); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	si, err := display.ClientInit(c, true)
	if err != nil {
		t.Fatalf("client init: %v", err)
	}
	img, err := display.Snapshot(c, si)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	p := img.RGBAAt(0, 0)
	return si.Width, si.Height, [3]uint8{p.R, p.G, p.B}
}

func TestDisplayOpenClaimClose(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	addDisplaySandbox(e, "screen")

	info, err := e.set.Display.Open(ctx, "screen")
	if err != nil {
		t.Fatal(err)
	}
	if info.Stream != StreamDisplay || info.Sandbox != "screen" || !strings.HasPrefix(info.SessionID, "display-") || len(info.SessionID) != len("display-")+32 {
		t.Errorf("info = %+v", info)
	}
	if !e.set.Displays.Has(info.SessionID) || e.set.Displays.Len() != 1 {
		t.Fatal("the session is not in the registry")
	}
	if got := e.srv.DisplayDials(); len(got) != 1 || got[0] != "screen" {
		t.Errorf("dials = %v", got)
	}

	dc, ok := e.set.Displays.Claim(info.SessionID)
	if !ok || dc.ID != info.SessionID || dc.Sandbox != "screen" || dc.Conn == nil {
		t.Fatalf("claim = %+v, %v", dc, ok)
	}
	if _, ok := e.set.Displays.Claim(info.SessionID); ok {
		t.Error("a second claim of the same session worked")
	}
	w, h, rgb := readScreen(t, dc.Conn)
	if w != 800 || h != 600 {
		t.Errorf("screen size = %dx%d", w, h)
	}
	if want := [3]uint8{clienttest.DisplayColour.R, clienttest.DisplayColour.G, clienttest.DisplayColour.B}; rgb != want {
		t.Errorf("screen colour = %v, want %v", rgb, want)
	}
	waitFor(t, "one viewer", func() bool {
		st, err := e.set.Display.Status(ctx, "screen")
		return err == nil && st.Viewers == 1
	})

	if err := e.set.Display.Close(ctx, info.SessionID); err != nil {
		t.Fatal(err)
	}
	if e.set.Displays.Has(info.SessionID) {
		t.Error("the session is in the registry after Close")
	}
	_ = dc.Conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := dc.Conn.Read(make([]byte, 1)); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("read after Close = %v, want a closed connection", err)
	}
	waitFor(t, "no viewers", func() bool {
		st, err := e.set.Display.Status(ctx, "screen")
		return err == nil && st.Viewers == 0
	})
	// Close of an unknown session does nothing.
	if err := e.set.Display.Close(ctx, info.SessionID); err != nil {
		t.Errorf("second Close = %v", err)
	}
	for _, bad := range []string{"", "x\x00", "x\u202e", strings.Repeat("d", 257)} {
		if err := e.set.Display.Close(ctx, bad); errCode(err) != CodeInvalid {
			t.Errorf("Close(%q) = %v, want invalid", bad, err)
		}
	}
}

func TestDisplayOpenErrors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	addDisplaySandbox(e, "screen")
	e.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude"})
	e.srv.AddSandbox(api.Sandbox{Name: "stopped", Agent: "claude", State: api.SandboxStateStopped, Display: &api.DisplaySize{Width: 800, Height: 600}})

	cases := []struct {
		sandbox string
		code    string
		text    string
	}{
		{"plain", CodeConflict, "has no display"},
		{"stopped", CodeConflict, "is not running"},
		{"nope", CodeNotFound, ""},
		{"", CodeInvalid, ""},
		{"bad\nname", CodeInvalid, ""},
	}
	for _, c := range cases {
		_, err := e.set.Display.Open(ctx, c.sandbox)
		if errCode(err) != c.code {
			t.Errorf("Open(%q) = %v, want %s", c.sandbox, err, c.code)
			continue
		}
		if c.text != "" && !strings.Contains(AsError(err).Message, c.text) {
			t.Errorf("Open(%q) message = %q", c.sandbox, AsError(err).Message)
		}
	}

	e.srv.SetFailDisplay(&api.Error{Code: "unavailable", Message: "the VNC server of sandbox screen is not ready"})
	if _, err := e.set.Display.Open(ctx, "screen"); errCode(err) != CodeUnavailable {
		t.Errorf("Open with a VNC server that is not ready = %v", err)
	}
	e.srv.SetFailDisplay(nil)

	// The daemon allows 4 viewers of a sandbox.
	var ids []string
	for range display.MaxViewers {
		info, err := e.set.Display.Open(ctx, "screen")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, info.SessionID)
	}
	if _, err := e.set.Display.Open(ctx, "screen"); errCode(err) != "too_many_requests" {
		t.Errorf("fifth viewer = %v, want too_many_requests", err)
	}
	if n := e.set.Displays.Len(); n != display.MaxViewers {
		t.Errorf("open sessions = %d after the errors", n)
	}
	e.set.Displays.CloseAll()
	if n := e.set.Displays.Len(); n != 0 {
		t.Errorf("open sessions = %d after CloseAll", n)
	}
	for _, id := range ids {
		if _, ok := e.set.Displays.Claim(id); ok {
			t.Errorf("claim of %s worked after CloseAll", id)
		}
	}
}

func TestDisplayLimit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	names := []string{"one", "two", "three"}
	for _, n := range names {
		addDisplaySandbox(e, n)
	}
	var ids []string
	for i := range MaxDisplays {
		info, err := e.set.Display.Open(ctx, names[i%len(names)])
		if err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
		ids = append(ids, info.SessionID)
	}
	_, err := e.set.Display.Open(ctx, "three")
	if errCode(err) != CodeConflict || !strings.Contains(AsError(err).Message, "close a display first") {
		t.Fatalf("session over the limit = %v", err)
	}
	if err := e.set.Display.Close(ctx, ids[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Display.Open(ctx, "three"); err != nil {
		t.Errorf("Open after Close = %v", err)
	}
	e.set.Displays.CloseAll()
}

func TestDisplayClaimTimeout(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Displays = NewDisplays(100 * time.Millisecond) })
	ctx := context.Background()
	addDisplaySandbox(e, "screen")
	closed := make(chan error, 1)
	e.srv.SetDisplayHandler(func(_ string, c net.Conn) {
		_, err := io.Copy(io.Discard, c)
		closed <- err
	})
	info, err := e.set.Display.Open(ctx, "screen")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the session to go away", func() bool { return !e.set.Displays.Has(info.SessionID) })
	if _, ok := e.set.Displays.Claim(info.SessionID); ok {
		t.Error("claim worked after the claim timeout")
	}
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the app did not close the connection of the session")
	}

}

// TestDisplayClaimStopsTimeout checks that a claimed session stays after the
// claim timeout. The clock is a fake one, so a slow host cannot claim too
// late.
func TestDisplayClaimStopsTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := NewDisplays(0)
		app, server := net.Pipe()
		defer server.Close()
		if err := d.reserve(); err != nil {
			t.Fatal(err)
		}
		id := newDisplayID()
		d.commit(id, "screen", app)
		time.Sleep(DefaultDisplayClaimTimeout - time.Second)
		if _, ok := d.Claim(id); !ok {
			t.Fatal("claim failed")
		}
		time.Sleep(3 * DefaultDisplayClaimTimeout)
		synctest.Wait()
		if !d.Has(id) {
			t.Error("the claim timeout removed a claimed session")
		}
		if !d.Remove(id) {
			t.Error("Remove of a claimed session = false")
		}
		if d.Remove(id) {
			t.Error("second Remove = true")
		}
	})
}

func TestNewDisplayID(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		id := newDisplayID()
		if seen[id] || checkID("display session", id) != nil {
			t.Fatalf("bad or repeated ID %q", id)
		}
		seen[id] = true
	}
}
