//go:build desktope2e

package app

// This file is the test hook of the end-to-end tests of the desktop app
// (desktop/test/e2e). Only a build with the tag desktope2e has it, and
// make desktop-check-release refuses such a build.
//
// The hook listens on the Unix socket that the environment variable
// SANDPIT_DESKTOP_E2E_SOCKET names. A test sends one JSON request (e2eRequest)
// on each connection and reads one JSON answer (e2eAnswer). The hook opens
// no network port, so the test of the sockets of the app also passes with
// this build.
//
// The requests (field op):
//
//   - eval: run the JavaScript of js in the window of window (main or
//     approval) as the body of an async function, and answer its return
//     value. The page sends the value to E2EResultPath on the asset server
//     of the app, so the Content-Security-Policy (connect-src 'self') allows
//     it.
//   - requests: answer the requests that the asset server got: the method,
//     the path, the Sec-Fetch-Dest header, the status, and for a runtime
//     call its object, its method and the bound method.
//   - asset: send a request for path, with the method of method (GET or
//     POST), the headers of header and the body of body, to the asset
//     server in the app (through the security middleware), and answer the
//     status, the security headers and the length of the body. The answer
//     does not hold the body.
//   - window: answer the state of a window: visible, position and size.
//   - show and hide: show or hide a window.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/itbm-labs/sandpit/desktop/internal/security"
)

// Names and limits of the test hook.
const (
	// E2ESocketEnv is the environment variable with the path of the socket
	// of the test hook.
	E2ESocketEnv = "SANDPIT_DESKTOP_E2E_SOCKET"
	// E2EResultPath is the path on the asset server that gets the results
	// of the eval requests.
	E2EResultPath = "/__sandpit_e2e/result"
	// e2eMaxRequest is the largest request on the socket.
	e2eMaxRequest = 1 << 20
	// e2eMaxResult is the largest result of an eval.
	e2eMaxResult = 4 << 20
	// e2eMaxRecords is the most asset requests that the hook keeps.
	e2eMaxRecords = 20000
	// e2eMaxRuntimeBody is the largest runtime call body that the hook
	// reads to record the bound method.
	e2eMaxRuntimeBody = 1 << 20
	// e2eEvalWait is the default time that an eval waits for the page.
	e2eEvalWait = 20 * time.Second
	// e2eMaxEvalWait is the longest time that an eval can wait.
	e2eMaxEvalWait = 2 * time.Minute
)

func init() { testHook = startE2EHook }

// e2eRequest is a request on the socket of the test hook.
type e2eRequest struct {
	Op     string            `json:"op"`
	Window string            `json:"window,omitempty"`
	JS     string            `json:"js,omitempty"`
	Path   string            `json:"path,omitempty"`
	Header map[string]string `json:"header,omitempty"`
	// Method is the method of an asset request: GET (the default) or
	// POST.
	Method string `json:"method,omitempty"`
	// Body is the body of an asset request.
	Body string `json:"body,omitempty"`
	// TimeoutMS is the time in milliseconds that an eval waits for the
	// page. Zero: e2eEvalWait.
	TimeoutMS int `json:"timeout_ms,omitempty"`
}

// e2eAnswer is the answer to an e2eRequest.
type e2eAnswer struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Value json.RawMessage `json:"value,omitempty"`
}

// e2eRecord is a request that the asset server got.
type e2eRecord struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	// Dest is the Sec-Fetch-Dest header.
	Dest   string `json:"dest,omitempty"`
	Status int    `json:"status"`
	// Object and Call are the object and the method of a runtime call.
	Object *int `json:"object,omitempty"`
	Call   *int `json:"call,omitempty"`
	// Bound is the name or the ID of the bound method of a runtime call
	// of object 0.
	Bound string `json:"bound,omitempty"`
	// Window is the window name that the web view sent with a runtime
	// call.
	Window string `json:"window,omitempty"`
}

// e2eResult is the body of a request to E2EResultPath.
type e2eResult struct {
	ID    string          `json:"id"`
	OK    bool            `json:"ok"`
	Value json.RawMessage `json:"value"`
	Error string          `json:"error"`
}

// e2eHook is the state of the test hook.
type e2eHook struct {
	logger *slog.Logger

	mu      sync.Mutex
	app     *application.App
	asset   http.Handler
	records []e2eRecord
	pending map[string]chan e2eResult
}

// startE2EHook installs the hook: it wraps the asset middleware of opts
// and starts the socket. It returns the function that gets the app.
func startE2EHook(opts *application.Options, logger *slog.Logger) func(*application.App) {
	h := &e2eHook{logger: logger, pending: map[string]chan e2eResult{}}
	inner := opts.Assets.Middleware
	opts.Assets.Middleware = func(next http.Handler) http.Handler {
		handler := h.endpoints(next)
		if inner != nil {
			handler = inner(handler)
		}
		h.mu.Lock()
		h.asset = handler
		h.mu.Unlock()
		return h.record(handler)
	}
	path := os.Getenv(E2ESocketEnv)
	if path == "" {
		logger.Warn("This is a test build, but " + E2ESocketEnv + " is not set, so the test hook does not listen.")
		return func(a *application.App) { h.setApp(a) }
	}
	if !filepath.IsAbs(path) {
		logger.Error(E2ESocketEnv + " must be an absolute path.")
		os.Exit(2)
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		logger.Error("The test hook cannot listen.", "error", err)
		os.Exit(2)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		logger.Error("The test hook cannot set the mode of its socket.", "error", err)
		os.Exit(2)
	}
	logger.Warn("This is a test build: the test hook listens.", "socket", path)
	go h.serve(ln)
	return func(a *application.App) { h.setApp(a) }
}

func (h *e2eHook) setApp(a *application.App) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.app = a
}

// serve accepts the connections of the tests.
func (h *e2eHook) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go h.handle(c)
	}
}

// handle reads one request from c and writes one answer.
func (h *e2eHook) handle(c net.Conn) {
	defer c.Close()
	line, err := bufio.NewReader(io.LimitReader(c, e2eMaxRequest)).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	var req e2eRequest
	var ans e2eAnswer
	if err := json.Unmarshal(line, &req); err != nil {
		ans.Error = "bad request: " + err.Error()
	} else {
		v, err := h.do(req)
		if err != nil {
			ans.Error = err.Error()
		} else {
			ans.OK = true
			ans.Value = v
		}
	}
	b, err := json.Marshal(ans)
	if err != nil {
		b = []byte(`{"ok":false,"error":"cannot encode the answer"}`)
	}
	_, _ = c.Write(append(b, '\n'))
}

// do runs one request.
func (h *e2eHook) do(req e2eRequest) (json.RawMessage, error) {
	switch req.Op {
	case "eval":
		wait := e2eEvalWait
		if req.TimeoutMS > 0 {
			wait = min(time.Duration(req.TimeoutMS)*time.Millisecond, e2eMaxEvalWait)
		}
		return h.eval(req.Window, req.JS, wait)
	case "requests":
		h.mu.Lock()
		recs := append([]e2eRecord(nil), h.records...)
		h.mu.Unlock()
		return json.Marshal(recs)
	case "asset":
		return h.assetRequest(req)
	case "window":
		win, err := h.window(req.Window)
		if err != nil {
			return nil, err
		}
		x, y := win.Position()
		w, ht := win.Size()
		return json.Marshal(map[string]any{
			"name": win.Name(), "visible": win.IsVisible(),
			"x": x, "y": y, "width": w, "height": ht,
		})
	case "show", "hide":
		win, err := h.window(req.Window)
		if err != nil {
			return nil, err
		}
		if req.Op == "show" {
			win.Show()
		} else {
			win.Hide()
		}
		return json.RawMessage("true"), nil
	}
	return nil, fmt.Errorf("unknown op %q", req.Op)
}

// window returns the window with a name. Empty is the main window.
func (h *e2eHook) window(name string) (application.Window, error) {
	h.mu.Lock()
	a := h.app
	h.mu.Unlock()
	if a == nil {
		return nil, errors.New("the app has not started")
	}
	if name == "" {
		name = MainWindow
	}
	win, ok := a.Window.GetByName(name)
	if !ok {
		return nil, fmt.Errorf("no window %q", name)
	}
	return win, nil
}

// eval runs js in a window and waits for its result.
func (h *e2eHook) eval(window, js string, wait time.Duration) (json.RawMessage, error) {
	win, err := h.window(window)
	if err != nil {
		return nil, err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(b)
	ch := make(chan e2eResult, 1)
	h.mu.Lock()
	h.pending[id] = ch
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pending, id)
		h.mu.Unlock()
	}()
	idJS, _ := json.Marshal(id)
	pathJS, _ := json.Marshal(E2EResultPath)
	win.ExecJS(fmt.Sprintf(`(() => {
const id = %s;
const send = (r) => {
  let body;
  try { body = JSON.stringify(r); } catch (e) { body = JSON.stringify({ id, ok: false, error: "cannot encode the result: " + e }); }
  fetch(%s, { method: "POST", headers: { "Content-Type": "application/json" }, body }).catch(() => {});
};
(async () => {
%s
})().then(
  (v) => send({ id, ok: true, value: v === undefined ? null : v }),
  (e) => send({ id, ok: false, error: String(e) + (e && e.stack ? "\n" + e.stack : "") }),
);
})();`, idJS, pathJS, js))
	select {
	case r := <-ch:
		if !r.OK {
			return nil, fmt.Errorf("javascript error: %s", r.Error)
		}
		if len(r.Value) == 0 {
			return json.RawMessage("null"), nil
		}
		return r.Value, nil
	case <-time.After(wait):
		return nil, fmt.Errorf("the page sent no result in %s", wait)
	}
}

// endpoints serves E2EResultPath, and gives the other requests to next.
func (h *e2eHook) endpoints(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != E2EResultPath {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var res e2eResult
		if err := json.NewDecoder(io.LimitReader(r.Body, e2eMaxResult)).Decode(&res); err != nil {
			http.Error(w, "bad result", http.StatusBadRequest)
			return
		}
		h.mu.Lock()
		ch := h.pending[res.ID]
		delete(h.pending, res.ID)
		h.mu.Unlock()
		if ch != nil {
			ch <- res
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// record records each request and its status, and gives it to next. It
// does not record the requests to E2EResultPath.
func (h *e2eHook) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == E2EResultPath {
			next.ServeHTTP(w, r)
			return
		}
		rec := e2eRecord{Method: r.Method, Path: r.URL.Path, Dest: r.Header.Get("Sec-Fetch-Dest")}
		if r.URL.Path == security.RuntimePath {
			rec.Window = r.Header.Get("x-wails-window-name")
			readRuntimeCall(r, &rec)
		}
		sw := &e2eStatusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		rec.Status = sw.status
		if rec.Status == 0 {
			rec.Status = http.StatusOK
		}
		h.mu.Lock()
		if len(h.records) < e2eMaxRecords {
			h.records = append(h.records, rec)
		}
		h.mu.Unlock()
	})
}

// readRuntimeCall reads the object, the method and the bound method of a
// runtime call into rec. It puts the body back into r.
func readRuntimeCall(r *http.Request, rec *e2eRecord) {
	var body []byte
	if r.Body != nil {
		b, err := io.ReadAll(io.LimitReader(r.Body, e2eMaxRuntimeBody+1))
		if err != nil {
			b = nil
		}
		body = b
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(b), r.Body), r.Body}
	}
	if len(body) > e2eMaxRuntimeBody {
		return
	}
	obj, method, ok := security.ParseRuntimeCall(r.URL.Query(), body)
	if !ok {
		return
	}
	rec.Object, rec.Call = &obj, &method
	if obj != 0 {
		return
	}
	var call struct {
		Args struct {
			MethodName string `json:"methodName"`
			MethodID   uint32 `json:"methodID"`
		} `json:"args"`
	}
	if len(body) > 0 && json.Unmarshal(body, &call) == nil {
		rec.Bound = call.Args.MethodName
		if rec.Bound == "" && call.Args.MethodID != 0 {
			rec.Bound = fmt.Sprint(call.Args.MethodID)
		}
	}
}

// assetRequest sends a request to the asset server in the app.
func (h *e2eHook) assetRequest(r e2eRequest) (json.RawMessage, error) {
	if !strings.HasPrefix(r.Path, "/") {
		return nil, errors.New("the path must start with /")
	}
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		return nil, errors.New("the method must be GET or POST")
	}
	h.mu.Lock()
	asset := h.asset
	h.mu.Unlock()
	if asset == nil {
		return nil, errors.New("the asset server has not started")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var body io.Reader
	if r.Body != "" {
		body = strings.NewReader(r.Body)
	}
	req := httptest.NewRequestWithContext(ctx, method, "wails://localhost"+r.Path, body)
	for k, v := range r.Header {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	asset.ServeHTTP(rr, req)
	res := rr.Result()
	defer res.Body.Close()
	return json.Marshal(map[string]any{
		"status":          res.StatusCode,
		"csp":             res.Header.Get("Content-Security-Policy"),
		"x_frame_options": res.Header.Get("X-Frame-Options"),
		"content_type":    res.Header.Get("Content-Type"),
		"length":          rr.Body.Len(),
	})
}

// e2eStatusWriter records the status of a response.
type e2eStatusWriter struct {
	http.ResponseWriter
	status int
}

func (s *e2eStatusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *e2eStatusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Flush flushes the response, when the writer below can.
func (s *e2eStatusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap returns the writer below, for http.ResponseController.
func (s *e2eStatusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
