//go:build desktope2e && linux

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// stopMethod is the full name of the bound method that stops a sandbox.
const stopMethod = "github.com/itbm-labs/sandpit/desktop/internal/services.SandboxService.Stop"

// frameResult is the result of the script of TestDesktopNoFrames.
type frameResult struct {
	Violations []struct {
		Directive string `json:"directive"`
		URI       string `json:"uri"`
	} `json:"violations"`
	Messages []string `json:"messages"`
	Frames   map[string]struct {
		URL    string `json:"url"`
		HasApp bool   `json:"hasApp"`
	} `json:"frames"`
}

// TestDesktopNoFrames checks that no page of the app shows in a frame,
// and that a frame cannot call a bound method:
//
//   - The test adds frames to the main window: frames with the page of the
//     app and with a remote page, frames with an inline script that makes
//     a bound call, an embed and an object. The Content-Security-Policy
//     blocks each of them, so no frame loads a page or runs a script, and
//     no bound call from a frame gets to Go.
//   - The asset server of the app answers 403 Forbidden to a request for a
//     frame (the Sec-Fetch-Dest header), also to a bound call. WebKitGTK
//     sends no Sec-Fetch-Dest header for the URL scheme of the app, so the
//     test sends these requests through the test hook to the asset server
//     in the app (with the real middleware).
//
// Then the app still works.
func TestDesktopNoFrames(t *testing.T) {
	f := newFake(t)
	a := StartApp(t, AppOptions{Host: f.Host()})
	a.Go(t, "/sandboxes", "screen-sandboxes")

	before, err := a.hook.Requests()
	if err != nil {
		t.Fatal(err)
	}
	var res frameResult
	a.EvalInto(t, "main", framesJS, &res)
	t.Logf("violations: %+v", res.Violations)
	t.Logf("frames: %+v", res.Frames)

	// The CSP blocks each frame, the embed and the object.
	blocked := func(directive, uri string) bool {
		for _, v := range res.Violations {
			if v.Directive == directive && strings.TrimSuffix(v.URI, "/") == strings.TrimSuffix(uri, "/") {
				return true
			}
		}
		return false
	}
	for _, c := range []struct{ directive, uri string }{
		{"frame-src", "wails://localhost/"},
		{"frame-src", "wails://localhost/index.html"},
		{"frame-src", "https://example.com/"},
		{"object-src", "wails://localhost/"},
	} {
		if !blocked(c.directive, c.uri) {
			t.Errorf("the CSP did not block %s with %s: %+v", c.uri, c.directive, res.Violations)
		}
	}
	for _, name := range []string{"app", "index", "remote", "inline", "sandboxed"} {
		fr, ok := res.Frames[name]
		if !ok {
			t.Errorf("no state of the %s frame", name)
			continue
		}
		if fr.HasApp {
			t.Errorf("the %s frame shows the app (%s)", name, fr.URL)
		}
	}
	for _, name := range []string{"app", "index", "remote"} {
		if u := res.Frames[name].URL; u != "about:blank" && u != "" && u != "no access" {
			t.Errorf("the %s frame has the document %q, want about:blank", name, u)
		}
	}
	// The inline scripts did not run, so no frame sent a message.
	if len(res.Messages) > 0 {
		t.Errorf("a frame ran a script and sent messages: %q", res.Messages)
	}

	// No request of a frame got to the asset server, and no bound call
	// came from a frame.
	time.Sleep(500 * time.Millisecond)
	after, err := a.hook.Requests()
	if err != nil {
		t.Fatal(err)
	}
	if len(after) < len(before) {
		t.Fatalf("the hook lost records: %d, then %d", len(before), len(after))
	}
	for _, r := range after[len(before):] {
		if r.Method == "GET" && (r.Path == "/" || r.Path == "/index.html") {
			t.Errorf("the asset server got a request for the app page while the frames were open: %+v", r)
		}
		if strings.Contains(r.Bound, "FrameProbe") {
			t.Errorf("a bound call from a frame got to the asset server: %+v", r)
		}
		if security.IsFrameRequest(fakeRequest(r.Dest)) && r.Status != 403 {
			t.Errorf("the asset server did not refuse a request for a frame: %+v", r)
		}
	}

	// The asset server refuses each request for a frame. The answer has
	// the security headers.
	for _, dest := range []string{"iframe", "frame", "embed", "object", "fencedframe"} {
		for _, path := range []string{"/", "/index.html"} {
			ans, err := a.hook.Asset(path, map[string]string{"Sec-Fetch-Dest": dest})
			if err != nil {
				t.Fatal(err)
			}
			if ans.Status != 403 {
				t.Errorf("GET %s for a frame (Sec-Fetch-Dest %s): status %d, want 403", path, dest, ans.Status)
			}
			if ans.CSP != security.CSP || ans.XFrameOptions != security.FrameOptions {
				t.Errorf("GET %s for a frame (Sec-Fetch-Dest %s): CSP %q and X-Frame-Options %q, want the headers of the app", path, dest, ans.CSP, ans.XFrameOptions)
			}
		}
	}
	page, err := a.hook.Asset("/", map[string]string{"Sec-Fetch-Dest": "document"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Status != 200 || !strings.HasPrefix(page.ContentType, "text/html") {
		t.Errorf("GET / for the window: status %d and type %q, want 200 and text/html", page.Status, page.ContentType)
	}
	if page.CSP != security.CSP {
		t.Errorf("GET /: CSP %q, want %q", page.CSP, security.CSP)
	}
	if page.XFrameOptions != security.FrameOptions {
		t.Errorf("GET /: X-Frame-Options %q, want %q", page.XFrameOptions, security.FrameOptions)
	}

	// A bound call from a frame fails: the asset server refuses it, and
	// the sandbox does not stop. The same call from the window stops the
	// sandbox.
	stopPath := "/v1/sandboxes/" + idCodex + "/stop"
	header := map[string]string{
		"Content-Type":        "application/json",
		"x-wails-window-name": "main",
		"Sec-Fetch-Dest":      "iframe",
	}
	ans, err := a.hook.AssetPost(security.RuntimePath, header, boundCall("e2e-frame-1", stopMethod, idCodex))
	if err != nil {
		t.Fatal(err)
	}
	if ans.Status != 403 {
		t.Errorf("bound call from a frame: status %d, want 403", ans.Status)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(f.RequestsTo("POST", stopPath)); n != 0 {
		t.Errorf("the bound call from a frame got to the daemon (%d requests)", n)
	}
	if st := sandboxState(f, idCodex); st != api.SandboxStateRunning {
		t.Errorf("after the bound call from a frame, the sandbox is %s, want running", st)
	}
	delete(header, "Sec-Fetch-Dest")
	ans, err = a.hook.AssetPost(security.RuntimePath, header, boundCall("e2e-frame-2", stopMethod, idCodex))
	if err != nil {
		t.Fatal(err)
	}
	if ans.Status != 200 {
		t.Errorf("bound call from the window: status %d, want 200", ans.Status)
	}
	poll(t, 10*time.Second, "the bound call from the window stops the sandbox", func() error {
		if len(f.RequestsTo("POST", stopPath)) == 0 {
			return fmt.Errorf("no POST %s", stopPath)
		}
		return nil
	})

	// The app still works.
	if !a.Running() {
		t.Fatalf("the app stopped:\n%s", a.Log())
	}
	a.Go(t, "/approvals", "screen-approvals")
	a.Go(t, "/sandboxes", "screen-sandboxes")
	var rows int
	a.EvalInto(t, "main", `return await waitFor(() => $$("tbody tr").length, 10000, "the sandbox rows");`, &rows)
	if rows < 4 {
		t.Errorf("the sandbox list has %d rows, want 4", rows)
	}
}

// boundCall returns the body of a Wails runtime call of a bound method.
func boundCall(callID, method string, args ...any) string {
	b, err := json.Marshal(map[string]any{
		"object": 0,
		"method": 0,
		"args": map[string]any{
			"call-id":    callID,
			"methodName": method,
			"args":       args,
		},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// fakeRequest returns a request with the Sec-Fetch-Dest header dest.
func fakeRequest(dest string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, "wails://localhost/", nil)
	if dest != "" {
		r.Header.Set("Sec-Fetch-Dest", dest)
	}
	return r
}

// framesJS adds the frames of TestDesktopNoFrames, waits, and returns the
// CSP violations, the messages from the frames and the state of each
// frame.
const framesJS = `
const violations = [];
const onViolation = (e) => violations.push({ directive: e.effectiveDirective || e.violatedDirective, uri: String(e.blockedURI || "") });
document.addEventListener("securitypolicyviolation", onViolation);
const messages = [];
const onMessage = (e) => messages.push(String(e.data).slice(0, 200));
window.addEventListener("message", onMessage);
// The inline script makes a bound call and tells the window that it ran.
const probe = (name) => "<script>" +
  "parent.postMessage('" + name + " ran', '*');" +
  "fetch('/wails/runtime', { method: 'POST', headers: { 'Content-Type': 'application/json', 'x-wails-window-name': 'main' }," +
  " body: JSON.stringify({ object: 0, method: 0, args: { 'call-id': 'e2e-" + name + "', methodName: 'e2e.FrameProbe." + name + "', args: [] } }) })" +
  ".then((r) => parent.postMessage('" + name + " call ' + r.status, '*'), (e) => parent.postMessage('" + name + " call failed', '*'));" +
  "</scr" + "ipt>";
const box = document.createElement("div");
document.body.appendChild(box);
const add = (tag, attrs) => {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  box.appendChild(el);
  return el;
};
const frames = {
  app: add("iframe", { src: "/" }),
  index: add("iframe", { src: "/index.html" }),
  remote: add("iframe", { src: "https://example.com/" }),
  inline: add("iframe", { srcdoc: probe("Inline") }),
  sandboxed: add("iframe", { srcdoc: probe("Sandboxed"), sandbox: "allow-scripts" }),
};
add("embed", { src: "/" });
add("object", { data: "/" });
await sleep(2500);
const state = {};
for (const [name, fr] of Object.entries(frames)) {
  let url = "", hasApp = false;
  try {
    const d = fr.contentDocument;
    if (d) {
      url = d.URL;
      hasApp = !!d.querySelector("main, #root > *, script[src]");
    }
  } catch (e) {
    url = "no access";
  }
  state[name] = { url, hasApp };
}
document.removeEventListener("securitypolicyviolation", onViolation);
window.removeEventListener("message", onMessage);
box.remove();
return { violations, messages, frames: state };
`
