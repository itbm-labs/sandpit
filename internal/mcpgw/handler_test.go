package mcpgw

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// rpcMessage is a JSON-RPC message in an answer of the gateway.
type rpcMessage struct {
	ID     any             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int64  `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// rawPost sends one POST request with body to the gateway and returns
// the response and the JSON-RPC messages in it. The answer can be JSON
// or an event stream. mod can change the request before it goes.
func (h *harness) rawPost(c *http.Client, path, version, body string, mod func(*http.Request)) (*http.Response, []rpcMessage) {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://mcp.sandpit.internal:8811"+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if version != "" {
		req.Header.Set("MCP-Protocol-Version", version)
	}
	if mod != nil {
		mod(req)
	}
	resp, err := c.Do(req)
	if err != nil {
		h.t.Fatalf("POST %s: %v", path, err)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if err != nil {
		h.t.Fatalf("read the answer of %s: %v", path, err)
	}
	var msgs []rpcMessage
	switch ct := resp.Header.Get("Content-Type"); {
	case strings.HasPrefix(ct, "text/event-stream"):
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			line, ok := strings.CutPrefix(sc.Text(), "data:")
			if !ok || strings.TrimSpace(line) == "" {
				continue
			}
			var m rpcMessage
			if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &m); err != nil {
				h.t.Fatalf("event of %s: %v", path, err)
			}
			msgs = append(msgs, m)
		}
	case strings.HasPrefix(ct, "application/json"):
		var m rpcMessage
		if err := json.Unmarshal(data, &m); err != nil {
			h.t.Fatalf("answer of %s: %v", path, err)
		}
		msgs = append(msgs, m)
	}
	return resp, msgs
}

const pingBody = `{"jsonrpc":"2.0","id":1,"method":"ping"}`

func TestHandlerChecks(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("a")}}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	token := h.sb.Token
	auth := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
	cases := []struct {
		name   string
		method string
		path   string
		mod    func(*http.Request)
		status int
	}{
		{"valid", "", "/mcp", auth, http.StatusOK},
		{"trailing slash", "", "/mcp/", auth, http.StatusOK},
		{"server route", "", "/mcp/srv", auth, http.StatusOK},
		{"gateway address", "", "/mcp", func(r *http.Request) { auth(r); r.Host = "192.168.127.1:8811" }, http.StatusOK},
		{"host in upper case", "", "/mcp", func(r *http.Request) { auth(r); r.Host = "MCP.Sandpit.Internal:8811" }, http.StatusOK},
		{"scheme in lower case", "", "/mcp", func(r *http.Request) { r.Header.Set("Authorization", "bearer "+token) }, http.StatusOK},
		{"other host", "", "/mcp", func(r *http.Request) { auth(r); r.Host = "example.test:8811" }, http.StatusForbidden},
		{"host with no port", "", "/mcp", func(r *http.Request) { auth(r); r.Host = "mcp.sandpit.internal" }, http.StatusForbidden},
		{"other port", "", "/mcp", func(r *http.Request) { auth(r); r.Host = "mcp.sandpit.internal:80" }, http.StatusForbidden},
		{"host before token", "", "/mcp", func(r *http.Request) { r.Host = "localhost:8811" }, http.StatusForbidden},
		{"origin", "", "/mcp", func(r *http.Request) { auth(r); r.Header.Set("Origin", "http://example.test") }, http.StatusForbidden},
		{"null origin", "", "/mcp", func(r *http.Request) { auth(r); r.Header.Set("Origin", "null") }, http.StatusForbidden},
		{"empty origin", "", "/mcp", func(r *http.Request) { auth(r); r.Header["Origin"] = []string{""} }, http.StatusForbidden},
		{"no token", "", "/mcp", nil, http.StatusUnauthorized},
		{"wrong token", "", "/mcp", func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") }, http.StatusUnauthorized},
		{"token prefix", "", "/mcp", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token[:len(token)-1]) }, http.StatusUnauthorized},
		{"token with no scheme", "", "/mcp", func(r *http.Request) { r.Header.Set("Authorization", token) }, http.StatusUnauthorized},
		{"basic scheme", "", "/mcp", func(r *http.Request) { r.Header.Set("Authorization", "Basic "+token) }, http.StatusUnauthorized},
		{"two headers", "", "/mcp", func(r *http.Request) {
			r.Header.Add("Authorization", "Bearer "+token)
			r.Header.Add("Authorization", "Bearer "+token)
		}, http.StatusUnauthorized},
		{"token before path", "", "/other", nil, http.StatusUnauthorized},
		{"other path", "", "/other", auth, http.StatusNotFound},
		{"root", "", "/", auth, http.StatusNotFound},
		{"longer prefix", "", "/mcpx", auth, http.StatusNotFound},
		{"escaped slash", "", "/mcp/%2Fsrv", auth, http.StatusNotFound},
		{"escaped letter", "", "/mcp/sr%76", auth, http.StatusNotFound},
		{"upper case server", "", "/mcp/Srv", auth, http.StatusNotFound},
		{"server with slash", "", "/mcp/srv/", auth, http.StatusNotFound},
		{"sub path", "", "/mcp/srv/x", auth, http.StatusNotFound},
		{"dot segment", "", "/mcp/../mcp", auth, http.StatusNotFound},
		{"unknown server", "", "/mcp/nope", auth, http.StatusNotFound},
		{"get", http.MethodGet, "/mcp", auth, http.StatusMethodNotAllowed},
		{"delete", http.MethodDelete, "/mcp", auth, http.StatusMethodNotAllowed},
	}
	c := h.httpClient("")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, msgs := h.rawPost(c, tc.path, "", pingBody, func(r *http.Request) {
				if tc.method != "" {
					r.Method = tc.method
				}
				if tc.mod != nil {
					tc.mod(r)
				}
			})
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.status)
			}
			// The go-sdk sets "no-cache, no-transform" on an event stream.
			if got := resp.Header.Get("Cache-Control"); got != "no-store" && !strings.HasPrefix(got, "no-cache") {
				t.Errorf("Cache-Control = %q", got)
			}
			if tc.status == http.StatusUnauthorized {
				if got := resp.Header.Get("WWW-Authenticate"); got != `Bearer realm="sandpit"` {
					t.Errorf("WWW-Authenticate = %q", got)
				}
			}
			if tc.status == http.StatusOK {
				if len(msgs) != 1 || msgs[0].Error != nil || string(msgs[0].Result) != "{}" {
					t.Errorf("ping answer = %+v", msgs)
				}
				if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
					t.Errorf("Mcp-Session-Id = %q, want none", id)
				}
			}
		})
	}
	if n := len(up.callNames()); n != 0 {
		t.Errorf("the upstream got %d calls", n)
	}
}

func TestHandlerEmptyToken(t *testing.T) {
	h := newHarness(t, map[string]*fakeUpstream{"srv": {}}, def("srv"))
	handler := h.broker.Handler(Sandbox{ID: "id2", Name: "other", Agent: "claude"})
	for _, value := range []string{"Bearer ", "Bearer", ""} {
		req := httptest.NewRequest(http.MethodPost, "http://mcp.sandpit.internal:8811/mcp", strings.NewReader(pingBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if value != "" {
			req.Header.Set("Authorization", value)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Authorization %q: status = %d, want 401", value, rec.Code)
		}
	}
}

func TestHandlerBodyLimit(t *testing.T) {
	h := newHarness(t, map[string]*fakeUpstream{"srv": {tools: []*mcp.Tool{tool("a")}}}, def("srv"))
	big := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a","arguments":{"x":"` +
		strings.Repeat("x", MaxRequestBody) + `"}}}`
	resp, _ := h.rawPost(h.httpClient(h.sb.Token), "/mcp", "", big, nil)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp.StatusCode)
	}
}

func TestHandlerWaitsForApproval(t *testing.T) {
	d := def("srv")
	d.Approved = false
	h := newHarness(t, map[string]*fakeUpstream{"srv": {tools: []*mcp.Tool{tool("a")}}}, d)
	resp, _ := h.rawPost(h.httpClient(h.sb.Token), "/mcp/srv", "", pingBody, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if h.connects("srv") != 0 {
		t.Error("the broker connected to a server that waits for approval")
	}
}

// TestOldProtocolClient sends the requests of a client of an older
// protocol version, with the initialize handshake, as raw HTTP.
func TestOldProtocolClient(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("a"), tool("b")}}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	c := h.httpClient(h.sb.Token)
	for _, version := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			// The MCP-Protocol-Version header came with 2025-06-18.
			header := ""
			if version >= "2025-06-18" {
				header = version
			}
			resp, msgs := h.rawPost(c, "/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"`+
				version+`","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`, nil)
			if resp.StatusCode != http.StatusOK || len(msgs) != 1 || msgs[0].Error != nil {
				t.Fatalf("initialize: status %d, %+v", resp.StatusCode, msgs)
			}
			var init struct {
				ProtocolVersion string         `json:"protocolVersion"`
				Capabilities    map[string]any `json:"capabilities"`
				ServerInfo      struct {
					Name string `json:"name"`
				} `json:"serverInfo"`
			}
			if err := json.Unmarshal(msgs[0].Result, &init); err != nil {
				t.Fatal(err)
			}
			if init.ProtocolVersion != version {
				t.Errorf("protocol version = %q, want %q", init.ProtocolVersion, version)
			}
			if init.ServerInfo.Name != "sandpit-mcp-gateway" {
				t.Errorf("server name = %q", init.ServerInfo.Name)
			}
			for _, cap := range []string{"tools", "prompts", "resources"} {
				if _, ok := init.Capabilities[cap]; !ok {
					t.Errorf("capabilities = %v, want %s", init.Capabilities, cap)
				}
			}
			// The client gets a session ID. The later requests have no
			// session ID, so the stateless server answers them: a client
			// that does not keep the ID still works.
			if id := resp.Header.Get("Mcp-Session-Id"); !validSessionID(id) {
				t.Errorf("Mcp-Session-Id = %q, want a session ID", id)
			}

			resp, _ = h.rawPost(c, "/mcp", header, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil)
			if resp.StatusCode != http.StatusAccepted {
				t.Errorf("initialized: status %d, want 202", resp.StatusCode)
			}

			resp, msgs = h.rawPost(c, "/mcp", header, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
			if resp.StatusCode != http.StatusOK || len(msgs) != 1 || msgs[0].Error != nil {
				t.Fatalf("tools/list: status %d, %+v", resp.StatusCode, msgs)
			}
			var list mcp.ListToolsResult
			if err := json.Unmarshal(msgs[0].Result, &list); err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, tl := range list.Tools {
				names = append(names, tl.Name)
			}
			if !slices.Equal(names, []string{"a", "b"}) || list.NextCursor != "" {
				t.Errorf("tools = %v, next %q", names, list.NextCursor)
			}

			resp, msgs = h.rawPost(c, "/mcp", header, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"b","arguments":{"x":"1"}}}`, nil)
			if resp.StatusCode != http.StatusOK || len(msgs) != 1 || msgs[0].Error != nil {
				t.Fatalf("tools/call: status %d, %+v", resp.StatusCode, msgs)
			}
			var res struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if err := json.Unmarshal(msgs[0].Result, &res); err != nil {
				t.Fatal(err)
			}
			if len(res.Content) != 1 || res.Content[0].Type != "text" || res.Content[0].Text != "called b" {
				t.Errorf("call result = %s", msgs[0].Result)
			}

			_, msgs = h.rawPost(c, "/mcp", header, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"missing"}}`, nil)
			if len(msgs) != 1 || msgs[0].Error == nil || msgs[0].Error.Code != jsonrpc.CodeInvalidParams {
				t.Errorf("call of a missing tool = %+v", msgs)
			}
		})
	}
}

// TestOldProtocolSDKClient connects go-sdk clients that ask for older
// protocol versions.
func TestOldProtocolSDKClient(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("a")}}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	for _, version := range []string{"2025-03-26", "2025-06-18", "2025-11-25", ""} {
		cs := h.connect("/mcp/srv", version)
		if version != "" {
			if got := cs.InitializeResult().ProtocolVersion; got != version {
				t.Errorf("protocol version = %q, want %q", got, version)
			}
		}
		if names := toolNames(t, cs); !slices.Equal(names, []string{"a"}) {
			t.Errorf("%s: tools = %v", version, names)
		}
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "a"})
		if err != nil || res.IsError || res.Content[0].(*mcp.TextContent).Text != "called a" {
			t.Errorf("%s: call = %+v, %v", version, res, err)
		}
	}
}

// upstreamServer is a go-sdk MCP server for the tests of
// SessionUpstream. Each connection gets a session of its own.
type upstreamServer struct {
	t      *testing.T
	server *mcp.Server

	mu       sync.Mutex
	sessions []*mcp.ServerSession
	methods  []string
	tokens   []any
	metaKeys [][]string
	failNext error
	// progressSeen is closed by the test when the guest got the
	// progress notification.
	progressSeen chan struct{}
}

func newUpstreamServer(t *testing.T) *upstreamServer {
	u := &upstreamServer{t: t}
	u.server = mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, nil)
	u.server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			u.mu.Lock()
			u.methods = append(u.methods, method)
			u.mu.Unlock()
			return next(ctx, method, req)
		}
	})
	u.server.AddTool(&mcp.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			token := req.Params.GetProgressToken()
			var keys []string
			for k := range req.Params.Meta {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			u.mu.Lock()
			u.tokens = append(u.tokens, token)
			u.metaKeys = append(u.metaKeys, keys)
			seen := u.progressSeen
			u.mu.Unlock()
			if token != nil {
				if err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
					ProgressToken: token, Progress: 1, Total: 2, Message: "half",
				}); err != nil {
					return nil, err
				}
				if seen != nil {
					select {
					case <-seen:
					case <-time.After(10 * time.Second):
						return nil, errors.New("the progress notification did not arrive")
					}
				}
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo"}}}, nil
		})
	return u
}

// connect is the connect function of a SessionUpstream.
func (u *upstreamServer) connect(ctx context.Context) (mcp.Transport, error) {
	u.mu.Lock()
	err := u.failNext
	u.failNext = nil
	u.mu.Unlock()
	if err != nil {
		return nil, err
	}
	ct, st := mcp.NewInMemoryTransports()
	ss, err := u.server.Connect(ctx, st, nil)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	u.sessions = append(u.sessions, ss)
	u.mu.Unlock()
	return ct, nil
}

func (u *upstreamServer) sessionCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.sessions)
}

func (u *upstreamServer) session(i int) *mcp.ServerSession {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.sessions[i]
}

func (u *upstreamServer) gotMethod(m string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Contains(u.methods, m)
}

func TestSessionUpstream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv := newUpstreamServer(t)
	srv.failNext = errTest("no route to the server")
	u := NewSessionUpstream(srv.connect)

	// A failed connection is tried again at the next request.
	if _, err := u.ListTools(ctx, ""); err == nil || err.Error() != "no route to the server" {
		t.Fatalf("first list = %v, want the connect error", err)
	}
	r, err := u.ListTools(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 1 || r.Tools[0].Name != "echo" {
		t.Fatalf("tools = %+v", r.Tools)
	}
	if n := srv.sessionCount(); n != 1 {
		t.Fatalf("sessions = %d, want 1", n)
	}

	// The server has no prompts and no resources, so the upstream sends
	// no request for them.
	if p, err := u.ListPrompts(ctx, ""); err != nil || len(p.Prompts) != 0 {
		t.Errorf("prompts = %+v, %v", p, err)
	}
	if rs, err := u.ListResources(ctx, ""); err != nil || len(rs.Resources) != 0 {
		t.Errorf("resources = %+v, %v", rs, err)
	}
	if ts, err := u.ListResourceTemplates(ctx, ""); err != nil || len(ts.ResourceTemplates) != 0 {
		t.Errorf("templates = %+v, %v", ts, err)
	}
	for _, m := range []string{"prompts/list", "resources/list", "resources/templates/list"} {
		if srv.gotMethod(m) {
			t.Errorf("the server got %s", m)
		}
	}

	// The guest's _meta does not go to the server.
	p := &mcp.CallToolParams{Name: "echo", Meta: mcp.Meta{"secret": "guest value"}}
	res, err := u.CallTool(ctx, p)
	if err != nil || res.Content[0].(*mcp.TextContent).Text != "echo" {
		t.Fatalf("call = %+v, %v", res, err)
	}
	srv.mu.Lock()
	keys := srv.metaKeys[len(srv.metaKeys)-1]
	srv.mu.Unlock()
	if slices.Contains(keys, "secret") || slices.Contains(keys, "progressToken") {
		t.Errorf("the server got _meta keys %v", keys)
	}

	// An error answer of the server keeps the session.
	_, err = u.CallTool(ctx, &mcp.CallToolParams{Name: "missing"})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) {
		t.Fatalf("call of a missing tool = %v, want a JSON-RPC error", err)
	}
	if n := srv.sessionCount(); n != 1 {
		t.Fatalf("sessions = %d after an error answer, want 1", n)
	}

	// A closed connection gives an error, and the next request connects
	// again.
	_ = srv.session(0).Close()
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err = u.ListTools(ctx, "")
		if err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the upstream did not see the closed connection")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := u.ListTools(ctx, ""); err != nil {
		t.Fatalf("list after the reconnection: %v", err)
	}
	if n := srv.sessionCount(); n != 2 {
		t.Fatalf("sessions = %d, want 2", n)
	}

	// After Close, the session ends and each request fails.
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = srv.session(1).Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the server session did not end after Close")
	}
	if _, err := u.ListTools(ctx, ""); !errors.Is(err, errClosed) {
		t.Errorf("list after Close = %v", err)
	}
	if n := srv.sessionCount(); n != 2 {
		t.Errorf("sessions = %d after Close, want 2", n)
	}
}

func TestSessionUpstreamProgress(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv := newUpstreamServer(t)
	srv.progressSeen = make(chan struct{})
	u := NewSessionUpstream(srv.connect)
	defer u.Close()

	type progress struct {
		progress, total float64
		message         string
	}
	got := make(chan progress, 1)
	pctx := context.WithValue(ctx, progressKey{}, func(p, total float64, message string) {
		got <- progress{p, total, message}
		close(srv.progressSeen)
	})
	p := &mcp.CallToolParams{Name: "echo"}
	p.SetProgressToken("guest-token")
	if _, err := u.CallTool(pctx, p); err != nil {
		t.Fatal(err)
	}
	select {
	case g := <-got:
		if g.progress != 1 || g.total != 2 || g.message != "half" {
			t.Errorf("progress = %+v", g)
		}
	default:
		t.Fatal("no progress")
	}
	srv.mu.Lock()
	token := srv.tokens[0]
	srv.mu.Unlock()
	if s, ok := token.(string); !ok || !strings.HasPrefix(s, "sandpit-") {
		t.Errorf("the server got the progress token %v", token)
	}
	// The token is gone after the call, so a late notification goes
	// nowhere.
	n := 0
	u.progress.Range(func(any, any) bool { n++; return true })
	if n != 0 {
		t.Errorf("%d progress tokens are left", n)
	}
}

// TestSessionUpstreamThroughBroker connects a guest through the broker
// to a go-sdk server.
func TestSessionUpstreamThroughBroker(t *testing.T) {
	srv := newUpstreamServer(t)
	srv.progressSeen = make(chan struct{})
	defs := &fakeDefs{}
	defs.set(def("real"))
	b, err := New(Options{
		Definitions: defs,
		Connect: func(_ context.Context, _ Sandbox, d mcpdef.Server) (Upstream, error) {
			if d.Name != "real" {
				return nil, errTest("unknown server")
			}
			return NewSessionUpstream(srv.connect), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sb := Sandbox{ID: "id1", Name: "box", Agent: "claude", Token: "sandpit-mcp-token"}
	hs := httptest.NewServer(b.Handler(sb))
	h := &harness{t: t, srv: hs, sb: sb}
	t.Cleanup(func() {
		hs.Close()
		_ = b.Close()
	})

	var once sync.Once
	c := mcp.NewClient(&mcp.Implementation{Name: "guest", Version: "1"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, r *mcp.ProgressNotificationClientRequest) {
			if r.Params.ProgressToken == "tok" && r.Params.Message == "half" {
				once.Do(func() { close(srv.progressSeen) })
			}
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: "http://mcp.sandpit.internal:8811/mcp", HTTPClient: h.httpClient(sb.Token), MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if names := toolNames(t, cs); !slices.Equal(names, []string{"echo"}) {
		t.Fatalf("tools = %v", names)
	}
	p := &mcp.CallToolParams{Name: "echo"}
	p.SetProgressToken("tok")
	res, err := cs.CallTool(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || res.Content[0].(*mcp.TextContent).Text != "echo" {
		t.Fatalf("call = %+v", res)
	}
	st := b.Status(ctx, sb, true)
	if len(st.Servers) != 1 || st.Servers[0].State != StateReady || len(st.Tools) != 1 || st.Tools[0].Name != "echo" {
		t.Errorf("status = %+v", st)
	}
}
