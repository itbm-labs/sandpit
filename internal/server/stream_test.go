package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/sandbox"
)

// sseMsg is one server-sent event or comment.
type sseMsg struct {
	id, event, data string
	comment         bool
}

// readSSE reads SSE messages from r and sends them on a channel.
func readSSE(r io.Reader) <-chan sseMsg {
	ch := make(chan sseMsg, 64)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(r)
		var m sseMsg
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if m != (sseMsg{}) {
					ch <- m
				}
				m = sseMsg{}
			case strings.HasPrefix(line, ":"):
				m.comment = true
				m.data = strings.TrimSpace(line[1:])
			case strings.HasPrefix(line, "id: "):
				m.id = line[4:]
			case strings.HasPrefix(line, "event: "):
				m.event = line[7:]
			case strings.HasPrefix(line, "data: "):
				m.data = line[6:]
			}
		}
	}()
	return ch
}

func nextEvent(t *testing.T, ch <-chan sseMsg) sseMsg {
	t.Helper()
	timeout := time.After(30 * time.Second)
	for {
		select {
		case m, ok := <-ch:
			if !ok {
				t.Fatal("the event stream ended")
			}
			if !m.comment {
				return m
			}
		case <-timeout:
			t.Fatal("no event")
		}
	}
}

// openEvents opens the event stream. The server subscribes to the bus before
// it sends the headers, so the stream has each event that comes after
// openEvents returned.
func openEvents(t *testing.T, h *harness, query string, hdr ...string) (*http.Response, <-chan sseMsg, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", h.ts.URL+"/v1/events"+query, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); resp.Body.Close() })
	return resp, readSSE(resp.Body), cancel
}

func TestEventsReplayAndFilters(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	// The bus replays only after a sequence number of 1 or more.
	h.bus.Publish(events.Event{Type: events.TypeOperation})
	e1 := h.bus.Publish(events.Event{Type: events.TypeSandboxState, Sandbox: "box", Data: map[string]string{"state": "running"}})
	h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "other", Data: events.Alert{Kind: "disk-limit", Message: "full"}})
	e3 := h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "box", Data: events.Alert{Kind: "git-config", Message: "hook"}})

	resp, ch, _ := openEvents(t, h, "", "Last-Event-ID", strconv.FormatInt(e1.Seq-1, 10))
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d, Content-Type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for want := e1.Seq; want <= e3.Seq; want++ {
		m := nextEvent(t, ch)
		if m.id != strconv.FormatInt(want, 10) {
			t.Fatalf("event id %s, want %d", m.id, want)
		}
	}

	// Filters: type and sandbox (an ID is the sandbox name).
	_, ch2, _ := openEvents(t, h, "?types=alert,operation&sandbox=0123456789ab", "Last-Event-ID", "0")
	h.bus.Publish(events.Event{Type: events.TypeSandboxState, Sandbox: "box", Data: map[string]string{"state": "stopped"}})
	h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "other", Data: events.Alert{Kind: "x"}})
	e6 := h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "box", Data: events.Alert{Kind: "hard-link", Message: "two links"}})
	m := nextEvent(t, ch2)
	if m.id != strconv.FormatInt(e6.Seq, 10) || m.event != "alert" {
		t.Fatalf("filtered event %+v", m)
	}
	var ev struct {
		Seq     int64          `json:"seq"`
		Type    string         `json:"type"`
		Sandbox string         `json:"sandbox"`
		Time    time.Time      `json:"time"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(m.data), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Seq != e6.Seq || ev.Type != "alert" || ev.Sandbox != "box" || ev.Data["kind"] != "hard-link" || ev.Time.IsZero() {
		t.Errorf("event data %+v", ev)
	}

	// Replay with a filter after a sequence number.
	_, ch3, _ := openEvents(t, h, "?sandbox=box&types=alert", "Last-Event-ID", strconv.FormatInt(e3.Seq, 10))
	if m := nextEvent(t, ch3); m.id != strconv.FormatInt(e6.Seq, 10) {
		t.Errorf("replay after %d gave %+v", e3.Seq, m)
	}

	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/events", nil, "Last-Event-ID", "abc")
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/events", nil, "Last-Event-ID", "-5")
}

func TestEventsNullData(t *testing.T) {
	h := newHarness(t)
	_, ch, _ := openEvents(t, h, "")
	h.bus.Publish(events.Event{Type: "operation"})
	m := nextEvent(t, ch)
	if !strings.Contains(m.data, `"data":{}`) {
		t.Errorf("data %s", m.data)
	}
}

func TestEventsKeepAliveAndClientGone(t *testing.T) {
	h := newHarness(t)
	h.srv.keepAlive = 20 * time.Millisecond
	_, ch, cancel := openEvents(t, h, "")
	comments := 0
	timeout := time.After(5 * time.Second)
	for comments < 3 {
		select {
		case m := <-ch:
			if m.comment {
				comments++
			}
		case <-timeout:
			t.Fatalf("%d comment lines", comments)
		}
	}
	cancel()
	// The handler ends and unsubscribes when the client goes.
	deadline := time.Now().Add(5 * time.Second)
	for {
		n := h.srv.streams.Load()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d subscriptions after the client went", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fakeGuest serves one attach stream with guestproto typed frames. It
// echoes stdin to stdout and writes "err:" lines to stderr. It records
// resize and signal frames. At close-stdin it writes the exit frame with
// code 3. A SIGTERM signal makes it exit with code 143.
type fakeGuest struct {
	mu       sync.Mutex
	resizes  []string
	signals  []string
	detached chan struct{}
	exited   chan struct{}
}

func newFakeGuest() *fakeGuest {
	return &fakeGuest{detached: make(chan struct{}), exited: make(chan struct{})}
}

func (g *fakeGuest) serve(c net.Conn) {
	defer c.Close()
	exit := func(code int) {
		b, _ := json.Marshal(guestproto.Exit{ExitCode: code})
		_ = guestproto.WriteTyped(c, guestproto.FrameExit, b)
		close(g.exited)
	}
	for {
		typ, data, err := guestproto.ReadTyped(c)
		if err != nil {
			close(g.detached)
			return
		}
		switch typ {
		case guestproto.FrameStdin:
			out := guestproto.FrameStdout
			if strings.HasPrefix(string(data), "err:") {
				out = guestproto.FrameStderr
			}
			if err := guestproto.WriteTyped(c, out, data); err != nil {
				return
			}
		case guestproto.FrameResize:
			g.mu.Lock()
			g.resizes = append(g.resizes, string(data))
			g.mu.Unlock()
		case guestproto.FrameSignal:
			g.mu.Lock()
			g.signals = append(g.signals, string(data))
			g.mu.Unlock()
			if strings.Contains(string(data), "SIGTERM") {
				exit(143)
				return
			}
		case guestproto.FrameCloseStdin:
			exit(3)
			return
		}
	}
}

// attachHarness gives the fake manager a guest that serves each attach.
func attachHarness(t *testing.T) (*harness, *fakeGuest, string) {
	h := newHarness(t)
	g := newFakeGuest()
	return h, g, addAttachExec(h.withFakeManager(), g)
}

// addAttachExec adds a sandbox with one command session to mgr. The guest g
// serves each attach. It returns the ID of the session.
func addAttachExec(mgr *fakeManager, g *fakeGuest) string {
	const id = "0123456789ab.000000000001"
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	mgr.execs[id] = &sandbox.Exec{ID: id, SandboxID: "0123456789ab", Cmd: []string{"cat"}}
	mgr.attach = func(string) (net.Conn, error) {
		a, b := net.Pipe()
		go g.serve(b)
		return a, nil
	}
	return id
}

func dialAttach(t *testing.T, h *harness, id string, hdr http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/v1/execs/" + id + "/attach"
	return websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: h.ts.Client(), HTTPHeader: hdr})
}

func wsSend(t *testing.T, c *websocket.Conn, typ byte, payload string) {
	t.Helper()
	if err := c.Write(context.Background(), websocket.MessageBinary, append([]byte{typ}, payload...)); err != nil {
		t.Fatal(err)
	}
}

func wsRecv(t *testing.T, c *websocket.Conn) (byte, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mt, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if mt != websocket.MessageBinary || len(msg) == 0 {
		t.Fatalf("message type %v, %d bytes", mt, len(msg))
	}
	return msg[0], string(msg[1:])
}

func TestAttachBridge(t *testing.T) {
	h, g, id := attachHarness(t)
	c, resp, err := dialAttach(t, h, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d", resp.StatusCode)
	}
	wsSend(t, c, guestproto.FrameResize, `{"cols":120,"rows":40}`)
	wsSend(t, c, guestproto.FrameResize, `{"cols":"wide"}`) // dropped
	wsSend(t, c, guestproto.FrameStdin, "hello")
	if typ, data := wsRecv(t, c); typ != guestproto.FrameStdout || data != "hello" {
		t.Fatalf("got %d %q", typ, data)
	}
	wsSend(t, c, guestproto.FrameStdin, "err:oops")
	if typ, data := wsRecv(t, c); typ != guestproto.FrameStderr || data != "err:oops" {
		t.Fatalf("got %d %q", typ, data)
	}
	wsSend(t, c, guestproto.FrameSignal, `{"signal":"sigint"}`)
	wsSend(t, c, guestproto.FrameSignal, `{"signal":"rm -rf /"}`) // dropped
	wsSend(t, c, guestproto.FrameStdout, "client cannot send output")
	wsSend(t, c, 42, "unknown type")
	wsSend(t, c, guestproto.FrameCloseStdin, "")
	typ, data := wsRecv(t, c)
	if typ != guestproto.FrameExit || data != `{"exit_code":3}` {
		t.Fatalf("got %d %q, want the exit frame", typ, data)
	}
	// Then the daemon closes the WebSocket normally.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err = c.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Errorf("close: %v", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.resizes) != 1 || g.resizes[0] != `{"cols":120,"rows":40}` {
		t.Errorf("resizes %q", g.resizes)
	}
	if len(g.signals) != 1 || g.signals[0] != `{"signal":"SIGINT"}` {
		t.Errorf("signals %q", g.signals)
	}
}

func TestAttachSignalExit(t *testing.T) {
	h, _, id := attachHarness(t)
	c, _, err := dialAttach(t, h, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	wsSend(t, c, guestproto.FrameSignal, `{"signal":"SIGTERM"}`)
	if typ, data := wsRecv(t, c); typ != guestproto.FrameExit || data != `{"exit_code":143}` {
		t.Fatalf("got %d %q", typ, data)
	}
}

func TestAttachDetach(t *testing.T) {
	h, g, id := attachHarness(t)
	c, _, err := dialAttach(t, h, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	wsSend(t, c, guestproto.FrameStdin, "x")
	wsRecv(t, c)
	if err := c.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Logf("close: %v", err)
	}
	select {
	case <-g.detached:
	case <-time.After(5 * time.Second):
		t.Fatal("the guest stream is not closed after the client went")
	}
	select {
	case <-g.exited:
		t.Error("the command exited at a detach")
	default:
	}
}

func TestAttachGuestLost(t *testing.T) {
	h, _, id := attachHarness(t)
	h.mgr.attach = func(string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			_ = guestproto.WriteTyped(b, guestproto.FrameStdout, []byte("bye"))
			b.Close()
		}()
		return a, nil
	}
	c, _, err := dialAttach(t, h, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if typ, data := wsRecv(t, c); typ != guestproto.FrameStdout || data != "bye" {
		t.Fatalf("got %d %q", typ, data)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err = c.Read(ctx)
	if s := websocket.CloseStatus(err); s != websocket.StatusInternalError {
		t.Errorf("close status %v (%v)", s, err)
	}
}

func TestAttachErrors(t *testing.T) {
	h, _, id := attachHarness(t)
	// A browser origin is refused before the upgrade.
	_, resp, err := dialAttach(t, h, id, http.Header{"Origin": {"https://evil.example"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("Origin: err %v, resp %v", err, resp)
	}
	// An unknown session is a JSON 404 before the upgrade.
	_, resp, err = dialAttach(t, h, "0123456789ab.ffffffffffff", nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown exec: err %v, resp %v", err, resp)
	}
	// A plain GET is not an upgrade.
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/execs/"+id+"/attach", nil)
	// An attach error of the manager.
	h.mgr.errs["Attach"] = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the sandbox does not run"}
	_, resp, err = dialAttach(t, h, id, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Errorf("attach error: err %v, resp %v", err, resp)
	}
}

func TestAttachStopsWithContext(t *testing.T) {
	g := newFakeGuest()
	a, b := net.Pipe()
	go g.serve(b)
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan string, 1)
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		res <- bridgeAttach(ctx, ws, a, discardLogger())
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Close()
	dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer dcancel()
	c, _, err := websocket.Dial(dctx, "ws://"+ln.Addr().String()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	readErr := make(chan error, 1)
	go func() {
		_, _, err := c.Read(dctx)
		readErr <- err
	}()
	cancel()
	select {
	case r := <-res:
		if r != attachStopped {
			t.Errorf("result %q", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the bridge does not stop when ctx ends")
	}
	if err := <-readErr; websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Errorf("close: %v", err)
	}
	select {
	case <-g.detached:
	case <-time.After(5 * time.Second):
		t.Error("the guest stream is not closed")
	}
}

func TestCheckClientFrame(t *testing.T) {
	tests := []struct {
		typ     byte
		payload string
		ok      bool
		want    string
	}{
		{guestproto.FrameStdin, "abc", true, "abc"},
		{guestproto.FrameStdin, "", false, ""},
		{guestproto.FrameCloseStdin, "ignored", true, ""},
		{guestproto.FrameResize, `{"cols":80,"rows":24}`, true, `{"cols":80,"rows":24}`},
		{guestproto.FrameResize, `{"cols":80,"rows":24,"x":1}`, true, `{"cols":80,"rows":24}`},
		{guestproto.FrameResize, `{"cols":80}`, false, ""},
		{guestproto.FrameResize, `{"cols":0,"rows":24}`, false, ""},
		{guestproto.FrameResize, `{"cols":70000,"rows":24}`, false, ""},
		{guestproto.FrameResize, `nope`, false, ""},
		{guestproto.FrameSignal, `{"signal":"SIGWINCH"}`, true, `{"signal":"SIGWINCH"}`},
		{guestproto.FrameSignal, `{"signal":"9"}`, true, `{"signal":"9"}`},
		{guestproto.FrameSignal, `{"signal":"SIGRTMIN+3"}`, true, `{"signal":"SIGRTMIN+3"}`},
		{guestproto.FrameSignal, `{"signal":""}`, false, ""},
		{guestproto.FrameSignal, `{"signal":"SIG INT"}`, false, ""},
		{guestproto.FrameSignal, `{"signal":"` + strings.Repeat("A", 40) + `"}`, false, ""},
		{guestproto.FrameStdout, "x", false, ""},
		{guestproto.FrameStderr, "x", false, ""},
		{guestproto.FrameExit, `{"exit_code":0}`, false, ""},
		{9, "x", false, ""},
	}
	for _, tt := range tests {
		typ, out, ok := checkClientFrame(tt.typ, []byte(tt.payload))
		if ok != tt.ok || (ok && (typ != tt.typ || string(out) != tt.want)) {
			t.Errorf("frame %d %q: got %d %q %v, want %q %v", tt.typ, tt.payload, typ, out, ok, tt.want, tt.ok)
		}
	}
}

func TestIsWebSocketUpgrade(t *testing.T) {
	r, _ := http.NewRequest("GET", "/", nil)
	if isWebSocketUpgrade(r) {
		t.Error("plain GET is an upgrade")
	}
	r.Header.Set("Upgrade", "WebSocket")
	r.Header.Set("Connection", "keep-alive, Upgrade")
	if !isWebSocketUpgrade(r) {
		t.Error("upgrade not found")
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }
