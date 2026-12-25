//go:build desktope2e && linux

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of the Display tab of a sandbox. The tab shows the screen of
// the sandbox with noVNC. The RFB bytes go through the bound display
// service and a Wails stream. The front end opens no socket.

// pixelJS is a script that returns the colour of a pixel of the noVNC
// canvas as [r, g, b]. The variables x and y give the pixel, in pixels of
// the canvas.
const pixelJS = `
const c = await waitFor(() => $('[data-testid="display-screen"] canvas'), 10000, "the canvas of the screen");
return Array.from(c.getContext("2d").getImageData(x, y, 1, 1).data.slice(0, 3));
`

// canvasPixel returns the colour of a pixel of the noVNC canvas.
func canvasPixel(t testing.TB, a *App, x, y int) [3]int {
	t.Helper()
	var px [3]int
	a.EvalInto(t, "main", fmt.Sprintf("const x = %d, y = %d;\n%s", x, y, pixelJS), &px)
	return px
}

// waitPixel waits until a pixel of the canvas passes the check.
func waitPixel(t testing.TB, a *App, x, y int, what string, ok func([3]int) bool) [3]int {
	t.Helper()
	var px [3]int
	poll(t, 30*time.Second, what, func() error {
		px = canvasPixel(t, a, x, y)
		if !ok(px) {
			return fmt.Errorf("the pixel (%d, %d) is %v", x, y, px)
		}
		return nil
	})
	return px
}

// is returns a check that a pixel has the colour c.
func is(c [3]int) func([3]int) bool {
	return func(px [3]int) bool { return px == c }
}

// waitConnected waits until the Display tab shows the screen.
func waitConnected(t testing.TB, a *App, wait time.Duration) {
	t.Helper()
	a.EvalWait(t, "main", fmt.Sprintf(`await waitFor(() => {
  const err = $('[data-testid="display-tab"] [data-testid="error-note"]');
  if (err) fail("the Display tab shows an error: " + norm(err.textContent));
  return $('[data-testid="display-status"][data-state="connected"]');
}, %d, "the display connects");
await waitFor(() => $('[data-testid="display-screen"] canvas'), 10000, "the canvas of the screen");
return true;`, wait.Milliseconds()), wait+10*time.Second)
}

// typeDisplay types text into the sandbox with the "Copy text to the
// sandbox" box of the Display tab.
func typeDisplay(t testing.TB, a *App, text string) {
	t.Helper()
	b, _ := json.Marshal(text)
	a.Eval(t, "main", "const text = "+string(b)+`;
setValue(await waitFor(() => $('[data-testid="display-text"]'), 5000, "the text box"), text);
await sleep(100);
const btn = $('[data-testid="display-type"]');
if (btn.disabled) fail("the Type button is off");
click(btn);
await waitFor(() => $('[data-testid="display-typed"]'), 10000, "the note of the typed text");
return true;`)
}

// TestDesktopDisplay checks the Display tab against the fake daemon. The
// fake gives the sandbox claude-my-app a demo desktop
// (sandpit-desktop-fake): the test reads the colours of the demo desktop
// on the canvas, types text into it and sends Ctrl+Alt+Del. The app also
// opens no network socket for the display.
func TestDesktopDisplay(t *testing.T) {
	host := startFakeDaemon(t)
	a := StartApp(t, AppOptions{Host: host})
	a.Go(t, "/sandboxes/"+idClaude+"/display", "screen-sandbox")
	waitConnected(t, a, 30*time.Second)

	var info struct {
		Width  int    `json:"width"`
		Height int    `json:"height"`
		Name   string `json:"name"`
		Size   string `json:"size"`
	}
	a.EvalInto(t, "main", `const c = $('[data-testid="display-screen"] canvas');
const name = await waitFor(() => norm($('[data-testid="display-name"]')?.textContent).replace(/^Desktop: /, ""), 10000, "the name of the desktop");
return { width: c.width, height: c.height, name, size: norm($('[data-testid="display-size"]')?.textContent) };`, &info)
	if info.Width != 1280 || info.Height != 800 {
		t.Errorf("the canvas is %dx%d, want 1280x800", info.Width, info.Height)
	}
	if want := nameClaude + ":99 (demo)"; info.Name != want {
		t.Errorf("the tab shows the desktop name %q, want %q", info.Name, want)
	}
	t.Logf("the Display tab shows %q (%s)", info.Name, info.Size)

	// The demo desktop: the background at the top left, and the title bar
	// of the window. The window is at 8 % and 10 % of the screen.
	waitPixel(t, a, 2, 2, "the background of the demo desktop", is([3]int{0x1f, 0x4e, 0x79}))
	waitPixel(t, a, 102+4, 80+4, "the title bar of the demo window", is([3]int{0x33, 0x40, 0x4d}))

	// Each character that the box types adds a block to the window. The
	// first block is at the first text cell of the window.
	typeDisplay(t, a, "Hi")
	waitPixel(t, a, 102+12+4, 80+34+6, "the block of the first typed character", is([3]int{0x1d, 0x23, 0x2b}))
	waitPixel(t, a, 102+22+4, 80+34+6, "the block of the second typed character", is([3]int{0x1d, 0x23, 0x2b}))
	screenshot(t, a, "main", "display")

	// Ctrl+Alt+Del types no character, and the display stays connected.
	a.Eval(t, "main", `const btn = $('[data-testid="display-cad"]');
if (btn.disabled) fail("the Ctrl+Alt+Del button is off");
click(btn);
await sleep(300);
if (!$('[data-testid="display-status"][data-state="connected"]')) fail("the display is not connected after Ctrl+Alt+Del");
return true;`)
	if px := canvasPixel(t, a, 102+32+4, 80+34+6); px != [3]int{0xf3, 0xf4, 0xf6} {
		t.Errorf("Ctrl+Alt+Del typed a character: the third text cell is %v", px)
	}

	// Disconnect and connect again.
	a.Eval(t, "main", `click($('[data-testid="display-disconnect"]'));
await waitFor(() => $('[data-testid="display-status"][data-state="closed"]'), 10000, "the display disconnects");
click($('[data-testid="display-connect"]'));
return true;`)
	waitConnected(t, a, 30*time.Second)
	waitPixel(t, a, 2, 2, "the background after a new connection", is([3]int{0x1f, 0x4e, 0x79}))

	if !a.Running() {
		t.Fatalf("the app stopped:\n%s", a.Log())
	}
	checkNoInetSockets(t, a.PID)
}

// TestDesktopRealDisplay runs the Display tab against a real sandpitd with
// the gVisor backend. The New sandbox dialog makes a sandbox with a
// display. The test installs the VNC server of Alpine in the sandbox,
// paints the screen red with xsetroot, and reads the red on the canvas of
// the app.
//
// As TestDesktopRealDaemon, the test runs as a user that is not root. Set
// SANDPIT_DESKTOP_E2E_ROOT=1 to run it as root.
func TestDesktopRealDisplay(t *testing.T) {
	if os.Geteuid() == 0 && os.Getenv(rootEnv) != "1" {
		t.Skipf("the app never runs as root: run this test as a user that is not root, or set %s=1", rootEnv)
	}
	template := os.Getenv(templateEnv)
	if template == "" {
		template = defaultTemplate
	}
	d := startRealDaemon(t, template)

	ws, err := os.MkdirTemp("", "sandpit-desktop-e2e-ws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(ws) })
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("A workspace of the desktop end-to-end test.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("desktop-display-%d", time.Now().UnixNano()%100000)

	a := StartApp(t, AppOptions{Host: "unix://" + d.paths.Socket()})
	a.Go(t, "/sandboxes", "screen-sandboxes")

	// 1. Make a sandbox with a display of 1024 x 768 in the New sandbox
	// dialog.
	cfg, _ := json.Marshal(map[string]string{"workspace": ws, "name": name})
	a.EvalWait(t, "main", `const cfg = `+string(cfg)+`;
await waitFor(() => { const b = byText("button", "New sandbox"); return b && !b.disabled; }, 15000, "the New sandbox button");
click(byText("button", "New sandbox"));
await waitFor(() => $('[data-testid="new-sandbox"]'), 5000, "the dialog");
click(await waitFor(() => $('[data-testid="new-sandbox"] [data-testid="agent-shell"] input'), 5000, "the agent shell"));
await sleep(100);
setValue($("#ns-workspace"), cfg.workspace);
setValue($("#ns-name"), cfg.name);
setValue($("#ns-display"), "1024x768");
await sleep(200);
click(byText("button", "Create", $('[data-testid="new-sandbox"]')));
await waitFor(() => {
  const err = $('[data-testid="new-sandbox"] [data-testid="error-note"]');
  if (err) fail("the dialog shows an error: " + norm(err.textContent));
  return !$('[data-testid="new-sandbox"]');
}, 120000, "the dialog closes");
return true;`, 3*time.Minute)
	sb := d.waitState(t, name, api.SandboxStateRunning, 5*time.Minute)
	if sb.Display == nil || sb.Display.Width != 1024 || sb.Display.Height != 768 {
		t.Fatalf("the sandbox has the display %+v, want 1024x768", sb.Display)
	}
	t.Logf("the app made the sandbox %s (%s) with a display", name, sb.Id)

	// 2. The app opens the terminal of the new sandbox by itself. Then go
	// to the Display tab. The template has no VNC server, so the tab shows
	// that the display is not ready. Install the VNC server of Alpine.
	a.EvalWait(t, "main", `await waitFor(() => location.hash === "#/sandboxes/`+sb.Id+`/terminal", 30000, "the app opens the terminal of the new sandbox"); return true;`, time.Minute)
	a.Go(t, "/sandboxes/"+sb.Id+"/display", "screen-sandbox")
	var before string
	a.EvalInto(t, "main", `return (await waitFor(() => $('[data-testid="display-tab"] [data-testid="display-status"]'), 15000, "the Display tab")).dataset.state;`, &before)
	if before == "connected" {
		t.Fatal("the Display tab is connected before the sandbox has a VNC server")
	}
	t.Logf("before the VNC server, the Display tab shows the state %q", before)
	if out, err := d.cli(5*time.Minute, "exec", "-u", "root", name, "--", "sh", "-c",
		"apk add --no-cache tigervnc xsetroot >/tmp/apk.log 2>&1 || { tail -n 20 /tmp/apk.log; exit 1; }"); err != nil {
		t.Fatalf("install the VNC server: %v\n%s", err, out)
	}
	poll(t, 3*time.Minute, "the display of "+name+" is ready", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		st, err := d.client.SandboxDisplay(ctx, name)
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
	if out, err := d.cli(time.Minute, "exec", name, "--", "xsetroot", "-solid", "#ff0000"); err != nil {
		t.Fatalf("xsetroot: %v\n%s", err, out)
	}

	// 3. The tab connects when the display is ready. If the tab tried
	// before the VNC server was ready, connect again.
	a.EvalWait(t, "main", `await waitFor(() => {
  const st = $('[data-testid="display-status"]');
  const state = st ? st.dataset.state : "";
  if (state === "failed" || state === "closed") {
    const c = $('[data-testid="display-connect"]');
    if (c && !c.disabled) click(c);
  }
  return state === "connected";
}, 60000, "the display connects");
return true;`, 70*time.Second)
	waitConnected(t, a, time.Minute)
	var size [2]int
	a.EvalInto(t, "main", `const c = $('[data-testid="display-screen"] canvas'); return [c.width, c.height];`, &size)
	if size != [2]int{1024, 768} {
		t.Errorf("the canvas is %dx%d, want 1024x768", size[0], size[1])
	}
	red := func(px [3]int) bool { return px[0] > 200 && px[1] < 50 && px[2] < 50 }
	waitPixel(t, a, 512, 384, "the red screen of the sandbox", red)
	screenshot(t, a, "main", "display-real")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if st, err := d.client.SandboxDisplay(ctx, name); err != nil || st.Viewers != 1 {
		t.Errorf("the display with the app as viewer: %+v, %v", st, err)
	}

	// 4. A change of tab closes the viewer.
	a.Go(t, "/sandboxes/"+sb.Id+"/terminal", "screen-sandbox")
	poll(t, time.Minute, "the app closes its viewer", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		st, err := d.client.SandboxDisplay(ctx, name)
		if err != nil {
			return err
		}
		if st.Viewers != 0 {
			return fmt.Errorf("%d viewers", st.Viewers)
		}
		return nil
	})
	if !a.Running() {
		t.Fatalf("the app stopped:\n%s", a.Log())
	}
	checkNoInetSockets(t, a.PID)
}
