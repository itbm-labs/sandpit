package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/display/displaytest"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
)

// dispGuestState is the display of the fake guests of a dispDriver.
type dispGuestState struct {
	// feature adds guestproto.FeatureDisplay to the hello answers.
	feature atomic.Bool
	// status is the answer of each OpDisplayStatus call.
	status atomic.Pointer[guestproto.DisplayStatus]
	// fail, when it is not empty, is the error answer of each
	// OpDisplayConnect call.
	fail atomic.Pointer[string]
	// srv serves the stream of each OpDisplayConnect call.
	srv *displaytest.Server
	// open counts the display streams that the guest serves.
	open atomic.Int32
}

// dispDriver is a fakeDriver whose guests also have a display.
type dispDriver struct {
	*fakeDriver
	disp *dispGuestState
}

// DialGuest serves the guest of the box with the display of d.
func (d *dispDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.guestDials.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	g := &dispGuest{fakeGuest: b.guest, disp: d.disp}
	go func() {
		_ = guestproto.Serve(c2, g)
		c2.Close()
	}()
	return c1, nil
}

// dispGuest is a fake guest with a display.
type dispGuest struct {
	*fakeGuest
	disp *dispGuestState
}

func (g *dispGuest) Serve(req guestproto.Request, st net.Conn) {
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		if !g.disp.feature.Load() {
			g.fakeGuest.Serve(req, st)
			return
		}
		defer st.Close()
		g.mu.Lock()
		features := append(slices.Clone(g.features), guestproto.FeatureDisplay)
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake", Features: features})
	case guestproto.OpDisplayStatus:
		defer st.Close()
		if !g.disp.feature.Load() {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "unknown operation \"display.status\""})
			return
		}
		s := g.disp.status.Load()
		if s == nil {
			s = &guestproto.DisplayStatus{State: guestproto.DisplayReady, Server: "Xvnc"}
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Display: s})
	case guestproto.OpDisplayConnect:
		defer st.Close()
		if f := g.disp.fail.Load(); f != nil {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: *f})
			return
		}
		if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
			return
		}
		g.disp.open.Add(1)
		defer g.disp.open.Add(-1)
		_ = g.disp.srv.Serve(st)
	default:
		g.fakeGuest.Serve(req, st)
	}
}

// withDisplayDriver gives the manager a dispDriver over the fake driver of
// the environment. The display feature is on.
func withDisplayDriver(st *dispGuestState) envOpt {
	return func(te *testEnv, o *Options) {
		st.feature.Store(true)
		o.Drivers = map[string]backend.Driver{"gvisor": &dispDriver{fakeDriver: te.drv, disp: st}}
	}
}

func newDispState() *dispGuestState {
	return &dispGuestState{srv: &displaytest.Server{Width: 800, Height: 600, Colour: color.RGBA{R: 255, A: 255}}}
}

// viewDisplay reads one screen of the display over conn and returns the
// colour of its first pixel.
func viewDisplay(t *testing.T, conn net.Conn) color.RGBA {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := display.ClientHandshake(conn, ""); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	si, err := display.ClientInit(conn, true)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	img, err := display.Snapshot(conn, si)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return img.RGBAAt(0, 0)
}

func TestDisplayCreate(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "web")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Display: display.Size{Width: 1024, Height: 768}, Start: true})
	if sb.Display != (display.Size{Width: 1024, Height: 768}) {
		t.Fatalf("display %v", sb.Display)
	}
	sp := te.drv.spec(sb.ID)
	if sp.Guest.Display == nil || sp.Guest.Display.Width != 1024 || sp.Guest.Display.Height != 768 {
		t.Fatalf("guest display %+v", sp.Guest.Display)
	}
	if sp.Guest.Env["DISPLAY"] != guestproto.DisplayName {
		t.Errorf("DISPLAY=%q", sp.Guest.Env["DISPLAY"])
	}

	// The display stays after a stop and a start.
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	te.mustOp(te.m.Start(bg, sb.ID))
	if got := te.get(sb.ID); got.Display != sb.Display {
		t.Errorf("after the start: display %v", got.Display)
	}
	if sp := te.drv.spec(sb.ID); sp.Guest.Display == nil || sp.Guest.Display.Width != 1024 {
		t.Errorf("after the start: guest display %+v", sp.Guest.Display)
	}

	// The same request finds the sandbox. Another display does not.
	again := te.create(CreateRequest{Agent: "claude", Workspace: ws, Display: display.Size{Width: 1024, Height: 768}})
	if again.ID != sb.ID {
		t.Errorf("a new sandbox %s, want %s", again.ID, sb.ID)
	}
	if again := te.create(CreateRequest{Agent: "claude", Workspace: ws}); again.ID != sb.ID {
		t.Errorf("a request with no display: a new sandbox %s, want %s", again.ID, sb.ID)
	}
	_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Display: display.Default()})
	if e := wantCode(t, err, CodeConflict); !strings.Contains(e.Message, "another display (1024x768)") || !strings.Contains(e.Hint, "fixed at create") {
		t.Errorf("error %+v", e)
	}

	// A sandbox with no display has no DISPLAY.
	plain := te.create(CreateRequest{Agent: "shell", Name: "plain", Start: true})
	if sp := te.drv.spec(plain.ID); sp.Guest.Display != nil || sp.Guest.Env["DISPLAY"] != "" {
		t.Errorf("no display: guest display %+v, DISPLAY=%q", sp.Guest.Display, sp.Guest.Env["DISPLAY"])
	}

	// A size out of the limits is not valid.
	for _, s := range []display.Size{{Width: 100, Height: 100}, {Width: 640, Height: 0}, {Width: 3841, Height: 2160}, {Width: -1, Height: 600}} {
		_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "bad", Display: s})
		if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "display size") || !strings.Contains(e.Hint, "640x480") {
			t.Errorf("size %v: error %+v", s, e)
		}
	}
}

func TestDisplayStatus(t *testing.T) {
	ds := newDispState()
	te := newTestEnv(t, withDisplayDriver(ds))
	sb := te.create(CreateRequest{Agent: "shell", Name: "screen", Display: display.Size{Width: 800, Height: 600}})
	plain := te.create(CreateRequest{Agent: "shell", Name: "plain", Start: true})

	st, err := te.m.DisplayStatus(bg, plain.Name)
	if err != nil || st.Enabled() || st.State != guestproto.DisplayOff || st.Sandbox != "plain" {
		t.Fatalf("no display: %+v, %v", st, err)
	}
	st, err = te.m.DisplayStatus(bg, sb.Name)
	if err != nil || !st.Enabled() || st.State != guestproto.DisplayOff || st.Size.Width != 800 {
		t.Fatalf("stopped: %+v, %v", st, err)
	}
	_, err = te.m.DisplayStatus(bg, "nothing")
	wantCode(t, err, CodeNotFound)

	te.mustOp(te.m.Start(bg, sb.Name))
	st, err = te.m.DisplayStatus(bg, sb.ID)
	if err != nil || st.State != guestproto.DisplayReady || st.Server != "Xvnc" || st.Viewers != 0 || st.Error != "" {
		t.Fatalf("running: %+v, %v", st, err)
	}

	// The answer of the guest is untrusted.
	ds.status.Store(&guestproto.DisplayStatus{State: guestproto.DisplayFailed, Server: "Xvnc\x1b[31m", Error: "no X server\nfound", Restarts: -3})
	st, _ = te.m.DisplayStatus(bg, sb.Name)
	if st.State != guestproto.DisplayFailed || strings.ContainsAny(st.Server+st.Error, "\x1b\n") || st.Restarts != 0 || !strings.Contains(st.Error, "no X server") {
		t.Errorf("failed: %+v", st)
	}
	for _, bad := range []string{guestproto.DisplayOff, "running", ""} {
		ds.status.Store(&guestproto.DisplayStatus{State: bad})
		if st, _ := te.m.DisplayStatus(bg, sb.Name); st.State != guestproto.DisplayFailed {
			t.Errorf("guest state %q: state %s, want failed", bad, st.State)
		}
	}
	ds.status.Store(&guestproto.DisplayStatus{State: guestproto.DisplayStarting, Restarts: 2})
	if st, _ := te.m.DisplayStatus(bg, sb.Name); st.State != guestproto.DisplayStarting || st.Restarts != 2 {
		t.Errorf("starting: %+v", st)
	}

	// An old guest agent has no display.
	ds.feature.Store(false)
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	te.mustOp(te.m.Start(bg, sb.Name))
	st, err = te.m.DisplayStatus(bg, sb.Name)
	if err != nil || st.State != guestproto.DisplayFailed || !strings.Contains(st.Error, "Stop and start") {
		t.Errorf("old guest: %+v, %v", st, err)
	}
	_, err = te.m.DialDisplay(bg, sb.Name, "local")
	if e := wantCode(t, err, CodeUnavailable); !strings.Contains(e.Message, "has no display") {
		t.Errorf("old guest dial: %+v", e)
	}
}

func TestDialDisplay(t *testing.T) {
	ds := newDispState()
	var logs syncBuf
	te := newTestEnv(t, withDisplayDriver(ds), withLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	evs, unsub := te.bus.Subscribe(events.Filter{Types: []string{events.TypeDisplayConnected, events.TypeDisplayDisconnected}})
	defer unsub()
	sb := te.create(CreateRequest{Agent: "shell", Name: "screen", Display: display.Size{Width: 800, Height: 600}})
	plain := te.create(CreateRequest{Agent: "shell", Name: "plain", Start: true})

	_, err := te.m.DialDisplay(bg, plain.Name, "local")
	if e := wantCode(t, err, CodeConflict); e.Reason != ReasonDisplayOff || !strings.Contains(e.Hint, "--display") {
		t.Errorf("no display: %+v", e)
	}
	_, err = te.m.DialDisplay(bg, sb.Name, "local")
	if e := wantCode(t, err, CodeConflict); e.Reason != "" || !strings.Contains(e.Message, "not running") {
		t.Errorf("stopped: %+v", e)
	}

	te.mustOp(te.m.Start(bg, sb.Name))
	conn, err := te.m.DialDisplay(bg, sb.Name, "token ci\x1b")
	if err != nil {
		t.Fatal(err)
	}
	if got := viewDisplay(t, conn); got != ds.srv.Colour {
		t.Errorf("pixel %v, want %v", got, ds.srv.Colour)
	}
	if st, _ := te.m.DisplayStatus(bg, sb.Name); st.Viewers != 1 {
		t.Errorf("viewers %d, want 1", st.Viewers)
	}
	conn.Close()
	conn.Close() // a second close changes nothing

	got := readDisplayEvents(t, evs, 2)
	opened, okO := got[0].Data.(events.DisplayEvent)
	closed, okC := got[1].Data.(events.DisplayEvent)
	if !okO || !okC || got[0].Type != events.TypeDisplayConnected || got[0].Sandbox != sb.Name || opened.Sandbox != sb.ID ||
		opened.Viewer == "" || opened.Client != "token ci" || opened.Viewers != 1 {
		t.Fatalf("connected event %+v", got[0])
	}
	if got[1].Type != events.TypeDisplayDisconnected || closed.Viewer != opened.Viewer || closed.Viewers != 0 ||
		closed.BytesIn <= 0 || closed.BytesOut <= 0 || closed.Error != "" {
		t.Errorf("disconnected event %+v", got[1])
	}
	js, _ := json.Marshal(got)
	if strings.Contains(string(js), "sandpit") || strings.Contains(logs.String(), "RFB 003") {
		t.Errorf("the events or the log have RFB data:\n%s\n%s", js, logs.String())
	}
	for _, line := range []string{"display viewer connected", "display viewer disconnected"} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("the log has no line %q:\n%s", line, logs.String())
		}
	}

	// At most display.MaxViewers viewers.
	var conns []net.Conn
	for range display.MaxViewers {
		c, err := te.m.DialDisplay(bg, sb.Name, "local")
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	_, err = te.m.DialDisplay(bg, sb.Name, "local")
	if e := wantCode(t, err, CodeTooManyRequests); !strings.Contains(e.Message, "4 open display viewers") {
		t.Errorf("limit: %+v", e)
	}
	conns[0].Close()
	readDisplayEvents(t, evs, display.MaxViewers+1)
	c, err := te.m.DialDisplay(bg, sb.Name, "local")
	if err != nil {
		t.Fatalf("after a close: %v", err)
	}
	conns[0] = c

	// A stop closes the viewers. The events tell why.
	readDisplayEvents(t, evs, 1)
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	for _, ev := range readDisplayEvents(t, evs, display.MaxViewers) {
		d := ev.Data.(events.DisplayEvent)
		if ev.Type != events.TypeDisplayDisconnected || d.Error != "the sandbox stopped" {
			t.Errorf("event at the stop %s %+v", ev.Type, d)
		}
	}
	for _, c := range conns {
		// The stream can hold the version of the server. The end of the
		// stream comes after it.
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.Copy(io.Discard, c); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Error("a viewer stays open after the stop")
		}
		c.Close()
	}

	// The guest error tells why.
	te.mustOp(te.m.Start(bg, sb.Name))
	fail := "cannot connect to the VNC server: connection refused\x1b[2J"
	ds.fail.Store(&fail)
	_, err = te.m.DialDisplay(bg, sb.Name, "local")
	if e := wantCode(t, err, CodeUnavailable); !strings.Contains(e.Message, "connection refused") || strings.Contains(e.Message, "\x1b") {
		t.Errorf("guest error: %+v", e)
	}
	ds.fail.Store(nil)
	// A failed dial gives back its slot.
	for range display.MaxViewers {
		c, err := te.m.DialDisplay(bg, sb.Name, "local")
		if err != nil {
			t.Fatalf("after the failure: %v", err)
		}
		defer c.Close()
	}
}

// readDisplayEvents reads n display events.
func readDisplayEvents(t *testing.T, evs <-chan events.Event, n int) []events.Event {
	t.Helper()
	var got []events.Event
	timeout := time.After(10 * time.Second)
	for len(got) < n {
		select {
		case ev := <-evs:
			got = append(got, ev)
		case <-timeout:
			t.Fatalf("got %d display events, want %d", len(got), n)
		}
	}
	return got
}

// TestDialDisplayRace dials, closes and stops at the same time.
func TestDialDisplayRace(t *testing.T) {
	ds := newDispState()
	te := newTestEnv(t, withDisplayDriver(ds))
	sb := te.create(CreateRequest{Agent: "shell", Name: "screen", Display: display.Default(), Start: true})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			c, err := te.m.DialDisplay(bg, sb.Name, "local")
			if err != nil {
				return
			}
			_, _ = display.ClientHandshake(c, "")
			c.Close()
		})
	}
	wg.Wait()
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	te.mustOp(te.m.Start(bg, sb.Name))
	if st, _ := te.m.DisplayStatus(bg, sb.Name); st.Viewers != 0 {
		t.Errorf("viewers %d after the restart", st.Viewers)
	}
	deadline := time.Now().Add(10 * time.Second)
	for ds.open.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := ds.open.Load(); n != 0 {
		t.Errorf("the guest serves %d streams", n)
	}
}

func TestOrgDisplay(t *testing.T) {
	var org orgLimits
	ds := newDispState()
	te := newTestEnv(t, withDisplayDriver(ds), withOrg(&org))
	running := te.create(CreateRequest{Agent: "shell", Name: "running", Display: display.Default(), Start: true})
	stopped := te.create(CreateRequest{Agent: "shell", Name: "stopped", Display: display.Default()})

	org.set(&orgpolicy.Constraints{Display: orgpolicy.SwitchOff})
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "refused", Display: display.Default()})
	if e := wantOrg(t, err, ReasonOrgLocked); !strings.Contains(e.Message, "display") || !strings.Contains(e.Hint, "without a display") {
		t.Errorf("create: %+v", e)
	}
	e := te.wantStartOrg(stopped.Name, ReasonOrgLocked)
	if !strings.Contains(e.Hint, "sandpit rm stopped") || !strings.Contains(e.Hint, "without a display") {
		t.Errorf("start: %+v", e)
	}
	_, err = te.m.DialDisplay(bg, running.Name, "local")
	wantOrg(t, err, ReasonOrgLocked)
	// A sandbox with no display is not affected.
	te.create(CreateRequest{Agent: "shell", Name: "plain", Start: true})

	// A policy that is not valid refuses the display too.
	org.set(orgpolicy.ConstraintsFor(nil, orgpolicy.Status{State: orgpolicy.StateExpired, Error: "expired"}))
	_, err = te.m.DialDisplay(bg, running.Name, "local")
	wantOrg(t, err, ReasonOrgPolicyInvalid)

	org.set(nil)
	c, err := te.m.DialDisplay(bg, running.Name, "local")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestMoveDisplay(t *testing.T) {
	src, _ := newMoveSource(t)
	var org orgLimits
	dst := newMoveTarget(t, withOrg(&org))
	ctx := context.Background()
	src.create(CreateRequest{Agent: "shell", Name: "screen", Display: display.Size{Width: 1920, Height: 1080}})
	man, err := src.m.ExportManifest(ctx, "screen")
	if err != nil {
		t.Fatal(err)
	}
	if man.Sandbox.Display == nil || man.Sandbox.Display.Width != 1920 || man.Sandbox.Display.Height != 1080 {
		t.Fatalf("manifest display %+v", man.Sandbox.Display)
	}

	// A target host whose policy refuses the display refuses the move.
	org.set(&orgpolicy.Constraints{Display: orgpolicy.SwitchOff})
	_, err = dst.m.CheckImport(ctx, man, ImportOptions{})
	if e := wantOrg(t, err, ReasonOrgLocked); !strings.Contains(e.Hint, "cannot move without it") {
		t.Errorf("import: %+v", e)
	}

	// A size that is not valid is refused.
	bad := *man
	sbx := bad.Sandbox
	disp := *sbx.Display
	disp.Width = 99999
	sbx.Display = &disp
	bad.Sandbox = sbx
	org.set(nil)
	_, err = dst.m.CheckImport(ctx, &bad, ImportOptions{})
	wantCode(t, err, CodeInvalid)

	moveSandbox(t, src, dst, "screen", ImportOptions{})
	if got := dst.get("screen"); got.Display != (display.Size{Width: 1920, Height: 1080}) {
		t.Errorf("display on the target %v", got.Display)
	}
}
