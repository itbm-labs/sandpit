//go:build desktope2e && linux

package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify/dbustest"
)

// hookSocketEnv is the variable of the socket of the test hook (see
// internal/app/e2ehook.go).
const hookSocketEnv = "SANDPIT_DESKTOP_E2E_SOCKET"

// appStartWait is the longest time that the app needs to show its page.
const appStartWait = 60 * time.Second

// AppOptions are the options of StartApp.
type AppOptions struct {
	// Program is releaseApp or testApp (the default).
	Program string
	// Host is the daemon host (--host).
	Host string
	// Bus is the address of the session bus. Empty: a new private bus
	// with no services.
	Bus string
	// Hidden starts the app with no visible window (--hidden).
	Hidden bool
	// Env holds more variables for the app.
	Env []string
	// CLI is a shell script that the app runs as "sandpit". Empty: the
	// sandpit program that the app finds.
	CLI string
}

// App is a run of the desktop app.
type App struct {
	t      testing.TB
	cmd    *exec.Cmd
	exited chan struct{}
	// PID is the process ID of the app.
	PID int
	// Dir is the folder of the run: the home folder, the runtime folder,
	// the socket of the hook and the log.
	Dir  string
	log  string
	hook *Hook
}

// StartApp starts the app under the Xvfb server of the run, and waits
// until its main page shows (for the test build) or until the app runs
// (for the release build). The app stops at the end of the test.
func StartApp(t testing.TB, o AppOptions) *App {
	t.Helper()
	disp := needDisplay(t)
	if o.Program == "" {
		o.Program = testApp
	}
	if o.Bus == "" {
		o.Bus = dbustest.StartBus(t)
	}
	bin := program(t, o.Program)
	// A short folder: the bus proxy of WebKitGTK fails with a long
	// XDG_RUNTIME_DIR, and a socket path has at most 107 bytes.
	dir, err := os.MkdirTemp("", "spd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	home := filepath.Join(dir, "home")
	rt := filepath.Join(dir, "rt")
	for _, d := range []string{home, rt} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if o.CLI != "" {
		bin = withCLI(t, bin, filepath.Join(dir, "bin"), o.CLI)
	}
	a := &App{t: t, Dir: dir, log: filepath.Join(dir, "app.log"), exited: make(chan struct{})}
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_RUNTIME_DIR=" + rt,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"DISPLAY=" + disp,
		"DBUS_SESSION_BUS_ADDRESS=" + o.Bus,
		"GDK_BACKEND=x11",
		"GTK_A11Y=none",
		"NO_AT_BRIDGE=1",
		"LANG=C.UTF-8",
		// The DMA-BUF renderer of WebKitGTK needs a GPU.
		"WEBKIT_DISABLE_DMABUF_RENDERER=1",
	}
	if o.Program == testApp {
		a.hook = &Hook{path: filepath.Join(dir, "hook.sock")}
		env = append(env, hookSocketEnv+"="+a.hook.path)
	}
	env = append(env, o.Env...)
	args := []string{"--host", o.Host}
	if o.Hidden {
		args = append(args, "--hidden")
	}
	logf, err := os.Create(a.log)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Dir = home
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		logf.Close()
		t.Fatalf("start the app: %v", err)
	}
	logf.Close()
	a.cmd, a.PID = cmd, cmd.Process.Pid
	go func() {
		_ = cmd.Wait()
		close(a.exited)
	}()
	t.Cleanup(func() {
		a.Stop()
		if t.Failed() {
			t.Logf("log of the app:\n%s", a.Log())
		}
	})
	if a.hook != nil {
		a.waitHook(t)
		if !o.Hidden {
			a.WaitPage(t, "main")
		}
	}
	return a
}

// withCLI makes a folder with a copy of the app and the script cli as the
// program sandpit, and returns the path of the copy. The app looks for the
// CLI first in its own folder, with links resolved, so a link to the app is
// not enough.
func withCLI(t testing.TB, bin, dir, cli string) string {
	t.Helper()
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(dir, filepath.Base(bin))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app, b, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sandpit"), []byte(cli), 0o700); err != nil {
		t.Fatal(err)
	}
	return app
}

// waitHook waits until the test hook answers.
func (a *App) waitHook(t testing.TB) {
	t.Helper()
	deadline := time.Now().Add(appStartWait)
	for {
		select {
		case <-a.exited:
			t.Fatalf("the app stopped at its start:\n%s", a.Log())
		default:
		}
		if _, err := a.hook.Window("main"); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the test hook of the app did not answer in %s:\n%s", appStartWait, a.Log())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// WaitPage waits until a window of the app shows the page of the app,
// with its script loaded.
func (a *App) WaitPage(t testing.TB, window string) {
	t.Helper()
	deadline := time.Now().Add(appStartWait)
	var last error
	for time.Now().Before(deadline) {
		select {
		case <-a.exited:
			t.Fatalf("the app stopped:\n%s", a.Log())
		default:
		}
		v, err := a.hook.Eval(window, jsPrelude+`return document.readyState === "complete" && !!document.querySelector("main") && !document.getElementById("placeholder");`, 5*time.Second)
		if err == nil && string(v) == "true" {
			return
		}
		last = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("the %s window did not show the page of the app in %s (%v). Is the front end built (make desktop-frontend)?", window, appStartWait, last)
}

// Eval runs js in a window of the app, as the body of an async function
// that can use the helpers of jsPrelude, and returns its result as JSON.
func (a *App) Eval(t testing.TB, window, js string) json.RawMessage {
	t.Helper()
	return a.EvalWait(t, window, js, 30*time.Second)
}

// EvalWait is Eval with a time limit.
func (a *App) EvalWait(t testing.TB, window, js string, wait time.Duration) json.RawMessage {
	t.Helper()
	if a.hook == nil {
		t.Fatal("the release build of the app has no test hook")
	}
	v, err := a.hook.Eval(window, jsPrelude+js, wait)
	if err != nil {
		t.Fatalf("eval in the %s window: %v", window, err)
	}
	return v
}

// EvalInto runs js as Eval does and decodes the result into out.
func (a *App) EvalInto(t testing.TB, window, js string, out any) {
	t.Helper()
	v := a.Eval(t, window, js)
	if err := json.Unmarshal(v, out); err != nil {
		t.Fatalf("decode the result %s: %v", v, err)
	}
}

// Go shows a route of the front end in the main window, and waits until
// the screen with the test ID screen shows.
func (a *App) Go(t testing.TB, route, screen string) {
	t.Helper()
	r, _ := json.Marshal(route)
	s, _ := json.Marshal(`[data-testid="` + screen + `"]`)
	a.Eval(t, "main", fmt.Sprintf(`location.hash = "#" + %s; await waitFor(() => $(%s), 15000, "the screen %s"); await sleep(300); return true;`, r, s, screen))
}

// Log returns the log of the app.
func (a *App) Log() string {
	b, err := os.ReadFile(a.log)
	if err != nil {
		return err.Error()
	}
	if len(b) > 64<<10 {
		b = append([]byte("[…]\n"), b[len(b)-64<<10:]...)
	}
	return string(b)
}

// Running tells if the app runs.
func (a *App) Running() bool {
	select {
	case <-a.exited:
		return false
	default:
		return true
	}
}

// Stop stops the app and all its processes: SIGTERM, then SIGKILL after
// 5 s.
func (a *App) Stop() {
	if a.cmd == nil {
		return
	}
	// Keep the start time of each process, so that a process ID that
	// the system gives again to another program is not killed.
	tree := map[int]string{}
	for _, p := range processTree(a.PID) {
		if st, ok := procStart(p); ok {
			tree[p] = st
		}
	}
	_ = syscall.Kill(-a.PID, syscall.SIGTERM)
	select {
	case <-a.exited:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-a.PID, syscall.SIGKILL)
		<-a.exited
	}
	for p, st := range tree {
		if now, ok := procStart(p); ok && now == st {
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
	}
}

// processTree returns pid and the IDs of all its descendant processes.
func processTree(pid int) []int {
	children := map[int][]int{}
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if pp, ok := parentPID(p); ok {
			children[pp] = append(children[pp], p)
		}
	}
	out := []int{pid}
	for i := 0; i < len(out); i++ {
		out = append(out, children[out[i]]...)
	}
	return out
}

// parentPID reads the parent process ID of a process from /proc.
func parentPID(pid int) (int, bool) {
	f, ok := statFields(pid)
	if !ok || len(f) < 2 {
		return 0, false
	}
	pp, err := strconv.Atoi(f[1])
	return pp, err == nil
}

// procStart reads the start time of a process from /proc.
func procStart(pid int) (string, bool) {
	f, ok := statFields(pid)
	// The start time is field 22 of the file, the 20th after the command
	// name.
	if !ok || len(f) < 20 {
		return "", false
	}
	return f[19], true
}

// statFields returns the fields of /proc/PID/stat after the command name.
func statFields(pid int) ([]string, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, false
	}
	// The command name is in parentheses and can hold spaces.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return nil, false
	}
	return strings.Fields(string(b[i+1:])), true
}

// Hook is a client of the test hook of the app.
type Hook struct {
	path string
}

// hookRequest and hookAnswer have the JSON form of the requests and the
// answers of the hook (e2eRequest and e2eAnswer in internal/app).
type hookRequest struct {
	Op        string            `json:"op"`
	Window    string            `json:"window,omitempty"`
	JS        string            `json:"js,omitempty"`
	Path      string            `json:"path,omitempty"`
	Header    map[string]string `json:"header,omitempty"`
	Method    string            `json:"method,omitempty"`
	Body      string            `json:"body,omitempty"`
	TimeoutMS int               `json:"timeout_ms,omitempty"`
}

type hookAnswer struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error"`
	Value json.RawMessage `json:"value"`
}

// assetRecord is a request that the asset server of the app got.
type assetRecord struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Dest   string `json:"dest"`
	Status int    `json:"status"`
	Object *int   `json:"object"`
	Call   *int   `json:"call"`
	Bound  string `json:"bound"`
	Window string `json:"window"`
}

// assetAnswer is the answer of an asset request of the hook.
type assetAnswer struct {
	Status        int    `json:"status"`
	CSP           string `json:"csp"`
	XFrameOptions string `json:"x_frame_options"`
	ContentType   string `json:"content_type"`
	Length        int    `json:"length"`
}

// windowState is the state of a window.
type windowState struct {
	Name    string `json:"name"`
	Visible bool   `json:"visible"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
}

// do sends one request to the hook.
func (h *Hook) do(req hookRequest, wait time.Duration) (json.RawMessage, error) {
	c, err := net.DialTimeout("unix", h.path, 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(wait + 10*time.Second))
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if _, err := c.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("read the answer of the hook: %w", err)
	}
	var ans hookAnswer
	if err := json.Unmarshal(line, &ans); err != nil {
		return nil, err
	}
	if !ans.OK {
		return nil, errors.New(ans.Error)
	}
	return ans.Value, nil
}

// Eval runs js in a window as the body of an async function.
func (h *Hook) Eval(window, js string, wait time.Duration) (json.RawMessage, error) {
	return h.do(hookRequest{Op: "eval", Window: window, JS: js, TimeoutMS: int(wait / time.Millisecond)}, wait)
}

// Requests returns the requests that the asset server got.
func (h *Hook) Requests() ([]assetRecord, error) {
	v, err := h.do(hookRequest{Op: "requests"}, 5*time.Second)
	if err != nil {
		return nil, err
	}
	var out []assetRecord
	return out, json.Unmarshal(v, &out)
}

// Asset sends a GET request to the asset server in the app.
func (h *Hook) Asset(path string, header map[string]string) (assetAnswer, error) {
	return h.AssetPost(path, header, "")
}

// AssetPost sends a request to the asset server in the app: a POST
// request with body, or a GET request when body is empty.
func (h *Hook) AssetPost(path string, header map[string]string, body string) (assetAnswer, error) {
	var out assetAnswer
	req := hookRequest{Op: "asset", Path: path, Header: header}
	if body != "" {
		req.Method, req.Body = "POST", body
	}
	v, err := h.do(req, 10*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(v, &out)
}

// Window returns the state of a window.
func (h *Hook) Window(name string) (windowState, error) {
	var out windowState
	v, err := h.do(hookRequest{Op: "window", Window: name}, 5*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(v, &out)
}

// Show shows a window.
func (h *Hook) Show(name string) error {
	_, err := h.do(hookRequest{Op: "show", Window: name}, 5*time.Second)
	return err
}

// Hide hides a window.
func (h *Hook) Hide(name string) error {
	_, err := h.do(hookRequest{Op: "hide", Window: name}, 5*time.Second)
	return err
}

// WaitWindow waits until a window is visible (or hidden).
func (a *App) WaitWindow(t testing.TB, name string, visible bool, wait time.Duration) windowState {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		st, err := a.hook.Window(name)
		if err == nil && st.Visible == visible {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("the %s window: visible is not %v after %s (%+v, %v)", name, visible, wait, st, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// jsPrelude holds the helpers of the scripts of the tests:
//
//   - $(sel, root) and $$(sel, root) find elements;
//   - sleep(ms) waits;
//   - waitFor(fn, ms, what) waits until fn returns a true value, and
//     returns that value. It stops at an error of fail(msg);
//   - byText(sel, text, root) finds the element of sel with that text;
//   - click(el) clicks an element;
//   - setValue(el, v) sets the value of an input, a select or a text area
//     as a user does, so that React sees the change;
//   - rowsText() returns the lines of the terminal on the screen.
const jsPrelude = `
const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => Array.from(r.querySelectorAll(s));
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const waitFor = async (fn, ms = 10000, what = "the condition") => {
  const end = Date.now() + ms;
  for (;;) {
    let v;
    try { v = await fn(); } catch (e) { if (e && e.fatal) throw e; v = undefined; }
    if (v) return v;
    if (Date.now() > end) throw new Error("timed out waiting for " + what);
    await sleep(50);
  }
};
const fail = (msg) => { const e = new Error(msg); e.fatal = true; throw e; };
const norm = (s) => (s || "").replace(/\u00a0/g, " ").trim();
const byText = (sel, t, r = document) => $$(sel, r).find((e) => norm(e.textContent) === t);
const click = (el) => {
  if (!el) throw new Error("no element to click");
  el.scrollIntoView({ block: "center" });
  el.click();
  return true;
};
const setValue = (el, v) => {
  if (!el) throw new Error("no element for the value");
  const proto = el instanceof HTMLSelectElement ? HTMLSelectElement.prototype
    : el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(proto, "value").set.call(el, v);
  el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? "change" : "input", { bubbles: true }));
};
const rowsText = () => $$(".xterm-rows > div").map((d) => norm(d.textContent));
`
