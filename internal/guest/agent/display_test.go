//go:build linux

package agent

import (
	"fmt"
	"image/color"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/display/displaytest"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The fake Xvnc of the display tests is the test binary with the name
// Xvnc. It gets no environment from the test, so it finds its record by
// its port: fakeXvncFile(port, "args") gets one line with the arguments
// for each start, and fakeXvncFile(port, "mode") holds "exit-once" for a
// server that exits at its first start, or "silent" for a server that
// runs but does not listen.
func init() {
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == "Xvnc" && slices.Contains(os.Args, "-rfbport") {
		os.Exit(fakeXvnc(os.Args[1:]))
	}
}

func fakeXvncFile(port, name string) string {
	// Not os.TempDir: the server does not get the TMPDIR of the test.
	return filepath.Join("/tmp", "sandpit-fake-xvnc-"+port+"."+name)
}

func fakeXvnc(args []string) int {
	port, geometry := "", ""
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-rfbport":
			port = args[i+1]
		case "-geometry":
			geometry = args[i+1]
		}
	}
	f, err := os.OpenFile(fakeXvncFile(port, "args"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
	if err != nil {
		return 1
	}
	_, _ = fmt.Fprintln(f, strings.Join(args, " "))
	_ = f.Close()
	mode, _ := os.ReadFile(fakeXvncFile(port, "mode"))
	switch string(mode) {
	case "exit-once":
		if b, _ := os.ReadFile(fakeXvncFile(port, "args")); strings.Count(string(b), "\n") == 1 {
			return 3
		}
	case "silent":
		time.Sleep(time.Hour)
		return 1
	}
	size, err := display.ParseSize(geometry)
	if err != nil {
		return 2
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		return 1
	}
	srv := &displaytest.Server{Width: size.Width, Height: size.Height, Colour: color.RGBA{R: 255, A: 255}}
	srv.Listen(l)
	return 1
}

// displayImage, when it is set, adds files to the image of displayGuest.
var displayImage func(root string)

// displayGuest starts a guest with a display of 800x600. With xvnc set,
// the image has the fake Xvnc. It returns the guest and the port of the
// VNC server.
func displayGuest(t *testing.T, xvnc bool, mode string) (*testGuest, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()
	oldAddr, oldPort := displayAddr, displayPortArg
	displayAddr, displayPortArg = "127.0.0.1:"+port, port
	t.Cleanup(func() {
		displayAddr, displayPortArg = oldAddr, oldPort
		_ = os.Remove(fakeXvncFile(port, "args"))
		_ = os.Remove(fakeXvncFile(port, "mode"))
	})
	if mode != "" {
		writeTestFile(t, fakeXvncFile(port, "mode"), mode, 0o644)
	}
	cfg := guestproto.Config{Display: &guestproto.DisplayConfig{Width: 800, Height: 600}}
	if os.Geteuid() == 0 {
		// The agent user cannot run the test binary in the build folder.
		cfg.AgentUser, cfg.AgentUID, cfg.AgentGID, cfg.AgentHome = "root", 0, 0, "/root"
	}
	g := startGuest(t, cfg, func(o *options) {
		if !xvnc {
			return
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(o.root.path("/usr/bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(exe, o.root.path("/usr/bin/Xvnc")); err != nil {
			t.Fatal(err)
		}
		if displayImage != nil {
			displayImage(o.root.path("/"))
		}
	})
	return g, port
}

// displayStatus calls OpDisplayStatus.
func (g *testGuest) displayStatus() guestproto.DisplayStatus {
	g.t.Helper()
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpDisplayStatus})
	if err != nil || !resp.OK || resp.Display == nil {
		g.t.Fatalf("display.status = %+v, %v", resp, err)
	}
	return *resp.Display
}

// waitDisplay waits until the display has the state.
func (g *testGuest) waitDisplay(state string) guestproto.DisplayStatus {
	g.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		s := g.displayStatus()
		if s.State == state {
			return s
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("the display state is %+v, want %q\n%s", s, state, g.log.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestDisplayXvnc checks that the guest agent starts Xvnc with the safe
// arguments, and that OpDisplayConnect carries an RFB connection to it.
func TestDisplayXvnc(t *testing.T) {
	g, port := displayGuest(t, true, "")
	if !slices.Contains(features(), guestproto.FeatureDisplay) {
		t.Fatalf("features %q", features())
	}
	s := g.waitDisplay(guestproto.DisplayReady)
	if s.Server != "Xvnc" || s.Restarts != 0 || s.Error != "" {
		t.Fatalf("status %+v", s)
	}
	args := readTestFile(t, fakeXvncFile(port, "args"))
	want := ":99 -geometry 800x600 -depth 24 -SecurityTypes None -rfbport " + port +
		" -localhost -interface 127.0.0.1 -nolisten tcp -AlwaysShared -DisconnectClients=0" +
		" -AcceptSetDesktopSize=0 -AcceptCutText=0 -SendCutText=0 -desktop sandpit\n"
	if args != want {
		t.Fatalf("the arguments are\n%q\nwant\n%q", args, want)
	}
	if log := readTestFile(t, g.agent.sys.path(displayLogPath)); !strings.Contains(log, "sandpit-init: starting /usr/bin/Xvnc") {
		t.Fatalf("display log %q", log)
	}

	st, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpDisplayConnect})
	if err != nil || !resp.OK {
		t.Fatalf("display.connect = %+v, %v", resp, err)
	}
	defer st.Close()
	_ = st.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := display.ClientHandshake(st, ""); err != nil {
		t.Fatal(err)
	}
	si, err := display.ClientInit(st, true)
	if err != nil {
		t.Fatal(err)
	}
	if si.Width != 800 || si.Height != 600 {
		t.Fatalf("server init %+v", si)
	}
	img, err := display.Snapshot(st, si)
	if err != nil {
		t.Fatal(err)
	}
	if got := img.RGBAAt(400, 300); got != (color.RGBA{R: 255, A: 255}) {
		t.Fatalf("pixel %v", got)
	}
}

// TestDisplayRestart checks that the guest agent starts the server again
// after an exit, and counts the restart.
func TestDisplayRestart(t *testing.T) {
	g, port := displayGuest(t, true, "exit-once")
	s := g.waitDisplay(guestproto.DisplayReady)
	if s.Restarts != 1 {
		t.Fatalf("status %+v, want 1 restart", s)
	}
	if n := strings.Count(readTestFile(t, fakeXvncFile(port, "args")), "\n"); n != 2 {
		t.Fatalf("%d starts, want 2", n)
	}
	if !strings.Contains(g.log.String(), "display: the server stopped; restart 1 in 1s") {
		t.Fatalf("no restart line in the log:\n%s", g.log.String())
	}
}

// TestDisplayNoAnswer checks that the guest agent stops a server that does
// not answer in time, and starts it again.
func TestDisplayNoAnswer(t *testing.T) {
	old := displayReadyTimeout
	displayReadyTimeout = 500 * time.Millisecond
	t.Cleanup(func() { displayReadyTimeout = old })
	g, port := displayGuest(t, true, "silent")
	deadline := time.Now().Add(20 * time.Second)
	for {
		b, _ := os.ReadFile(fakeXvncFile(port, "args"))
		if strings.Count(string(b), "\n") >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server did not start again; starts:\n%s\nlog:\n%s", b, g.log.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if s := g.displayStatus(); s.State == guestproto.DisplayReady || s.Restarts < 1 || !strings.Contains(s.Error, "did not answer in time") {
		t.Fatalf("status %+v", s)
	}
	if !strings.Contains(g.log.String(), "display: the VNC server did not answer in 500ms; stop it") {
		t.Fatalf("no timeout line in the log:\n%s", g.log.String())
	}
}

// TestDisplayNoServer checks the state of a display with no server in the
// image, and that a connect fails at once with the reason.
func TestDisplayNoServer(t *testing.T) {
	g, _ := displayGuest(t, false, "")
	s := g.waitDisplay(guestproto.DisplayFailed)
	if !strings.Contains(s.Error, "no X server with VNC") || s.Server != "" {
		t.Fatalf("status %+v", s)
	}
	start := time.Now()
	_, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpDisplayConnect})
	if err == nil && resp.OK {
		t.Fatal("display.connect worked with no server")
	}
	if !strings.Contains(resp.Error+fmt.Sprint(err), "not ready (failed)") {
		t.Fatalf("display.connect = %+v, %v", resp, err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("display.connect took %v", time.Since(start))
	}
	if n := strings.Count(g.log.String(), "no X server with VNC"); n != 1 {
		t.Fatalf("the missing server is in the log %d times, want 1", n)
	}
}

// TestDisplayOff checks a sandbox with no display.
func TestDisplayOff(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	if s := g.displayStatus(); s.State != guestproto.DisplayOff {
		t.Fatalf("status %+v", s)
	}
	_, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpDisplayConnect})
	if err == nil && resp.OK {
		t.Fatal("display.connect worked with no display")
	}
	if !strings.Contains(resp.Error+fmt.Sprint(err), "no display") {
		t.Fatalf("display.connect = %+v, %v", resp, err)
	}
}

// TestDisplayHookEnv checks that a kit hook gets DISPLAY only in a
// sandbox with a display.
func TestDisplayHookEnv(t *testing.T) {
	a := newTestAgent(t.TempDir())
	h := guestproto.KitHook{Env: []string{"DISPLAY=:1"}}
	if env := a.kitHookEnv(h, userInfo{Home: "/root"}); !slices.Contains(env, "DISPLAY=:1") {
		t.Fatalf("no display: env %q", env)
	}
	a.cfg.Display = &guestproto.DisplayConfig{Width: 800, Height: 600}
	env := a.kitHookEnv(h, userInfo{Home: "/root"})
	if !slices.Contains(env, "DISPLAY=:99") || slices.Contains(env, "DISPLAY=:1") {
		t.Fatalf("display: env %q", env)
	}
}

// TestDisplayArgs checks the arguments of the Xvfb and x11vnc fallback.
func TestDisplayArgs(t *testing.T) {
	d := newDisplaySup(newTestAgent(t.TempDir()), guestproto.DisplayConfig{Width: 1024, Height: 768})
	if got := strings.Join(d.xvfbArgs("/usr/bin/Xvfb"), " "); got != "/usr/bin/Xvfb :99 -screen 0 1024x768x24 -nolisten tcp" {
		t.Fatalf("Xvfb %q", got)
	}
	if got := strings.Join(d.x11vncArgs("/usr/bin/x11vnc"), " "); got != "/usr/bin/x11vnc -display :99 -rfbport 5999 -localhost -listen 127.0.0.1 -shared -forever -nopw -nosel -quiet" {
		t.Fatalf("x11vnc %q", got)
	}
}

// TestDisplayFindProgram checks the fixed lists: a program in a PATH
// folder that is not in the list is not used, and a file that is not
// executable is skipped.
func TestDisplayFindProgram(t *testing.T) {
	root := t.TempDir()
	a := newTestAgent(root)
	d := newDisplaySup(a, guestproto.DisplayConfig{Width: 800, Height: 600})
	writeTestFile(t, a.sys.path("/opt/bin/Xvnc"), "#!/bin/sh\n", 0o755)
	writeTestFile(t, a.sys.path("/usr/bin/Xvnc"), "not executable", 0o644)
	if p := d.findProgram(displayXvncPaths); p != "" {
		t.Fatalf("found %q", p)
	}
	writeTestFile(t, a.sys.path("/usr/bin/Xtigervnc"), "#!/bin/sh\n", 0o755)
	if p := d.findProgram(displayXvncPaths); p != "/usr/bin/Xtigervnc" {
		t.Fatalf("found %q", p)
	}
}
