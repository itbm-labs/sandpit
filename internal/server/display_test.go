package server

import (
	"context"
	"image/color"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/display/displaytest"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeDisplayManager adds the display methods to the fake manager.
type fakeDisplayManager struct {
	*fakeManager

	srv *displaytest.Server

	dmu     sync.Mutex
	clients []string
	status  sandbox.DisplayStatus
	// ended gets one value when the guest side of a connection ends.
	ended chan struct{}
}

// withDisplayManager gives the server a fake manager with the display
// methods. It has the running sandbox "box" with a display, the running
// sandbox "plain" with no display and the stopped sandbox "off" with a
// display.
func (h *harness) withDisplayManager() *fakeDisplayManager {
	m := &fakeDisplayManager{
		fakeManager: newFakeManager(),
		srv:         &displaytest.Server{Width: 640, Height: 480, Colour: color.RGBA{R: 255, A: 255}},
		ended:       make(chan struct{}, 64),
	}
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning, Display: display.Size{Width: 640, Height: 480}})
	m.add(&sandbox.Sandbox{ID: "ab0123456789", Name: "plain", State: sandbox.StateRunning})
	m.add(&sandbox.Sandbox{ID: "ba9876543210", Name: "off", State: sandbox.StateStopped, Display: display.Default()})
	h.mgr = m.fakeManager
	h.srv.mgr = m
	return m
}

func (m *fakeDisplayManager) find(key string) (*sandbox.Sandbox, error) {
	m.mu.Lock()
	sb := m.findLocked(key)
	m.mu.Unlock()
	if sb == nil {
		return nil, notFoundErr("sandbox", key)
	}
	return sb, nil
}

func (m *fakeDisplayManager) DisplayStatus(_ context.Context, key string) (sandbox.DisplayStatus, error) {
	if err := m.check("DisplayStatus"); err != nil {
		return sandbox.DisplayStatus{}, err
	}
	sb, err := m.find(key)
	if err != nil {
		return sandbox.DisplayStatus{}, err
	}
	m.dmu.Lock()
	st := m.status
	m.dmu.Unlock()
	st.Sandbox, st.Size = sb.Name, sb.Display
	if sb.Display.IsZero() || sb.State != sandbox.StateRunning {
		st.State, st.Viewers, st.Server, st.Error = guestproto.DisplayOff, 0, "", ""
	}
	return st, nil
}

func (m *fakeDisplayManager) DialDisplay(_ context.Context, key, client string) (net.Conn, error) {
	if err := m.check("DialDisplay"); err != nil {
		return nil, err
	}
	sb, err := m.find(key)
	if err != nil {
		return nil, err
	}
	if sb.Display.IsZero() {
		return nil, &sandbox.Error{Code: sandbox.CodeConflict, Reason: sandbox.ReasonDisplayOff, Message: "sandbox " + sb.Name + " has no display", Hint: "sandpit run --display"}
	}
	if sb.State != sandbox.StateRunning {
		return nil, &sandbox.Error{Code: sandbox.CodeConflict, Message: "sandbox " + sb.Name + " is not running", Hint: "sandpit start " + sb.Name}
	}
	m.dmu.Lock()
	m.clients = append(m.clients, client)
	m.dmu.Unlock()
	daemon, guest := net.Pipe()
	go func() {
		_ = m.srv.Serve(guest)
		m.ended <- struct{}{}
	}()
	return daemon, nil
}

func (m *fakeDisplayManager) dialClients() []string {
	m.dmu.Lock()
	defer m.dmu.Unlock()
	return append([]string(nil), m.clients...)
}

func dialDisplayWS(t *testing.T, h *harness, key string, hdr http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/v1/sandboxes/" + key + "/display/connect"
	return websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: h.ts.Client(), HTTPHeader: hdr})
}

func TestDisplayGet(t *testing.T) {
	h := newHarness(t)
	m := h.withDisplayManager()
	m.status = sandbox.DisplayStatus{State: guestproto.DisplayReady, Viewers: 2, Server: "Xvnc", Restarts: 1}

	var d api.SandboxDisplay
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/display", nil, &d)
	if d.Sandbox != "box" || !d.Enabled || d.State != api.SandboxDisplayStateReady || d.Viewers != 2 ||
		deref(d.Width) != 640 || deref(d.Height) != 480 || deref(d.Server) != "Xvnc" || deref(d.Restarts) != 1 || d.Error != nil {
		t.Errorf("display %+v", d)
	}
	var off api.SandboxDisplay
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/off/display", nil, &off)
	if !off.Enabled || off.State != api.SandboxDisplayStateOff || deref(off.Width) != display.DefaultWidth || off.Viewers != 0 || off.Server != nil {
		t.Errorf("stopped: %+v", off)
	}
	var plain api.SandboxDisplay
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/plain/display", nil, &plain)
	if plain.Enabled || plain.Width != nil || plain.Height != nil || plain.State != api.SandboxDisplayStateOff {
		t.Errorf("no display: %+v", plain)
	}
	h.expectError(http.StatusNotFound, sandbox.CodeNotFound, "GET", "/v1/sandboxes/nope/display", nil)

	// A state that the API does not know is failed.
	m.dmu.Lock()
	m.status = sandbox.DisplayStatus{State: "odd", Error: "the server stopped"}
	m.dmu.Unlock()
	var odd api.SandboxDisplay
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/display", nil, &odd)
	if odd.State != api.SandboxDisplayStateFailed || deref(odd.Error) != "the server stopped" || odd.Restarts != nil {
		t.Errorf("odd state: %+v", odd)
	}

	m.mu.Lock()
	m.errs["DisplayStatus"] = &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "the daemon stops"}
	m.mu.Unlock()
	h.expectError(http.StatusServiceUnavailable, sandbox.CodeUnavailable, "GET", "/v1/sandboxes/box/display", nil)
}

func TestDisplayNoManager(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})
	h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "GET", "/v1/sandboxes/box/display", nil)
	h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "GET", "/v1/sandboxes/box/display/connect", nil, upgradeHdr...)
}

func TestDisplayConnectErrors(t *testing.T) {
	h := newHarness(t)
	m := h.withDisplayManager()

	e := h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, "GET", "/v1/sandboxes/box/display/connect", nil)
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit display box") {
		t.Errorf("no upgrade: %+v", e)
	}
	h.expectError(http.StatusNotFound, sandbox.CodeNotFound, "GET", "/v1/sandboxes/nope/display/connect", nil, upgradeHdr...)
	e = h.expectError(http.StatusConflict, sandbox.CodeConflict, "GET", "/v1/sandboxes/plain/display/connect", nil, upgradeHdr...)
	if deref(e.Reason) != string(sandbox.ReasonDisplayOff) {
		t.Errorf("no display: %+v", e)
	}
	e = h.expectError(http.StatusConflict, sandbox.CodeConflict, "GET", "/v1/sandboxes/off/display/connect", nil, upgradeHdr...)
	if e.Reason != nil || e.Hint == nil || *e.Hint != "sandpit start off" {
		t.Errorf("stopped: %+v", e)
	}
	for code, status := range map[string]int{
		sandbox.CodeTooManyRequests: http.StatusTooManyRequests,
		sandbox.CodeUnavailable:     http.StatusServiceUnavailable,
	} {
		m.mu.Lock()
		m.errs["DialDisplay"] = &sandbox.Error{Code: code, Message: "sandbox box has 4 open display viewers, the limit"}
		m.mu.Unlock()
		h.expectError(status, code, "GET", "/v1/sandboxes/box/display/connect", nil, upgradeHdr...)
	}
	m.mu.Lock()
	m.errs["DialDisplay"] = &sandbox.Error{Code: sandbox.CodeForbidden, Reason: sandbox.ReasonOrgLocked, Message: "the organisation policy does not allow a display"}
	m.mu.Unlock()
	e = h.expectError(http.StatusForbidden, sandbox.CodeForbidden, "GET", "/v1/sandboxes/box/display/connect", nil, upgradeHdr...)
	if deref(e.Reason) != string(sandbox.ReasonOrgLocked) {
		t.Errorf("org: %+v", e)
	}
	m.mu.Lock()
	delete(m.errs, "DialDisplay")
	m.mu.Unlock()

	// A browser is refused before the manager sees the request.
	_, resp, err := dialDisplayWS(t, h, "box", http.Header{"Origin": {"https://evil.example"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("Origin: err %v, resp %v", err, resp)
	}
	if c := m.dialClients(); len(c) != 0 {
		t.Errorf("the manager opened %d guest streams for refused requests", len(c))
	}
}

func TestDisplayConnect(t *testing.T) {
	h := newHarness(t)
	m := h.withDisplayManager()
	ws, _, err := dialDisplayWS(t, h, "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	if _, err := display.ClientHandshake(conn, ""); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	si, err := display.ClientInit(conn, true)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if si.Width != 640 || si.Height != 480 {
		t.Errorf("server init %dx%d", si.Width, si.Height)
	}
	img, err := display.Snapshot(conn, si)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if got := img.RGBAAt(10, 10); got != m.srv.Colour {
		t.Errorf("pixel %v", got)
	}
	if err := ws.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Errorf("close: %v", err)
	}
	select {
	case <-m.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the guest side did not end")
	}
	if c := m.dialClients(); len(c) != 1 || c[0] != TransportLocal {
		t.Errorf("clients %q", c)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(h.logs.String(), `"msg":"display bridge ended"`) {
		if time.Now().After(deadline) {
			t.Fatal("no debug line for the end of the bridge")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if strings.Contains(h.logs.String(), "RFB 003") {
		t.Error("the log has RFB data")
	}
}

func TestDisplayClient(t *testing.T) {
	for want, p := range map[string]principal{
		"token ci":                 {scope: "run", transport: TransportTLS, token: true, tokenID: "abc", tokenName: "ci"},
		"certificate CN=build-box": {scope: "run", transport: TransportTLS, certSubject: "CN=build-box"},
		TransportSSH:               {scope: "admin", transport: TransportSSH},
		"tls":                      {scope: "run", transport: TransportTLS, token: true},
	} {
		r := httptest.NewRequest("GET", "/v1/sandboxes/box/display/connect", nil)
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
		if got := displayClient(r); got != want {
			t.Errorf("principal %+v: client %q, want %q", p, got, want)
		}
	}
	if got := displayClient(httptest.NewRequest("GET", "/", nil)); got == "" {
		t.Error("no client for a request with no principal")
	}
}
