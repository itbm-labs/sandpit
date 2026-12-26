package mcpgw

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/waittest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//lint:file-ignore SA1019 The tests cover the roots and the sampling of MCP while the go-sdk has them.

// validSessionID tells if s is a session ID of the broker.
func validSessionID(s string) bool {
	_, ok := parseSessionID(s)
	return ok
}

// initBody is the body of an initialize request of the protocol version
// 2025-11-25.
const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`

// withSession returns a request change that adds a session ID.
func withSession(id string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(sessionHeader, id) }
}

// newSessionHarness returns a harness whose Connect is connect, with the
// options that tweak changes.
func newSessionHarness(t *testing.T, connect ConnectFunc, tweak func(*Options), defs ...mcpdef.Server) *harness {
	t.Helper()
	h := &harness{t: t, defs: &fakeDefs{}, made: map[string]int{},
		sb: Sandbox{ID: "id1", Name: "box", Token: "sandpit-mcp-0123456789abcdef0123456789abcdef"}}
	h.defs.set(defs...)
	opts := Options{
		Definitions: h.defs,
		Connect: func(ctx context.Context, sb Sandbox, srv mcpdef.Server) (Upstream, error) {
			h.mu.Lock()
			h.made[srv.Name]++
			h.mu.Unlock()
			return connect(ctx, sb, srv)
		},
		Settings: func() config.Settings {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.settings
		},
		Record: func(c Call) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.calls = append(h.calls, c)
		},
	}
	if tweak != nil {
		tweak(&opts)
	}
	b, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	h.broker = b
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.Handler(h.sb).ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		h.srv.Close()
		_ = b.Close()
	})
	return h
}

// connectWith connects a go-sdk client with options to a route of the
// gateway, with the newest protocol version.
func (h *harness) connectWith(path string, opts *mcp.ClientOptions, roots ...*mcp.Root) *mcp.ClientSession {
	h.t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "guest", Version: "1"}, opts)
	c.AddRoots(roots...)
	return h.connectClient(path, c)
}

// connectClient connects a go-sdk client to a route of the gateway, with
// the newest protocol version.
func (h *harness) connectClient(path string, c *mcp.Client) *mcp.ClientSession {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   "http://mcp.sandpit.internal:8811" + path,
		HTTPClient: h.httpClient(h.sb.Token),
		MaxRetries: -1,
	}, nil)
	if err != nil {
		h.t.Fatalf("connect %s: %v", path, err)
	}
	h.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// guests returns the number of guest sessions of the sandbox.
func (h *harness) guests() int {
	h.broker.mu.Lock()
	s := h.broker.sandboxes[h.sb.Name]
	h.broker.mu.Unlock()
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.guests)
}

// upstreamList is a list of fake upstreams, one for each Connect.
type upstreamList struct {
	mu   sync.Mutex
	ups  []*fakeUpstream
	make func() *fakeUpstream
}

func (l *upstreamList) connect(context.Context, Sandbox, mcpdef.Server) (Upstream, error) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("a")}}
	if l.make != nil {
		up = l.make()
	}
	l.mu.Lock()
	l.ups = append(l.ups, up)
	l.mu.Unlock()
	return up, nil
}

func (l *upstreamList) get(i int) *fakeUpstream {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ups[i]
}

func (l *upstreamList) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.ups)
}

func (l *upstreamList) open() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, up := range l.ups {
		if !up.isClosed() {
			n++
		}
	}
	return n
}

func TestSessionIDs(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		id, err := newSessionID()
		if err != nil {
			t.Fatal(err)
		}
		if !validSessionID(id) || seen[id] {
			t.Fatalf("session ID %q is not valid or not new", id)
		}
		seen[id] = true
	}
	for _, bad := range []string{"", "abc", strings.Repeat("A", sessionIDLen), strings.Repeat("g", sessionIDLen),
		strings.Repeat("a", sessionIDLen+1), strings.Repeat("a", sessionIDLen-1) + " ", strings.Repeat("a", sessionIDLen-1) + "\n"} {
		if validSessionID(bad) {
			t.Errorf("parseSessionID(%q) accepts it", bad)
		}
	}
}

func TestClassifyRequest(t *testing.T) {
	id := strings.Repeat("0a", sessionIDLen/2)
	tests := []struct {
		name   string
		method string
		ids    []string
		body   string
		want   sessionKind
	}{
		{"initialize", http.MethodPost, nil, initBody, startSession},
		{"discover", http.MethodPost, nil, `{"jsonrpc":"2.0","id":"x","method":"server/discover"}`, startSession},
		{"initialize as a notification", http.MethodPost, nil, `{"jsonrpc":"2.0","method":"initialize"}`, noSession},
		{"initialize with a null ID", http.MethodPost, nil, `{"jsonrpc":"2.0","id":null,"method":"initialize"}`, noSession},
		{"initialize of JSON-RPC 1", http.MethodPost, nil, `{"id":1,"method":"initialize"}`, noSession},
		{"batch", http.MethodPost, nil, `[` + initBody + `]`, noSession},
		{"tools/list", http.MethodPost, nil, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, noSession},
		{"not JSON", http.MethodPost, nil, `initialize`, noSession},
		{"GET with no ID", http.MethodGet, nil, "", noSession},
		{"DELETE with no ID", http.MethodDelete, nil, "", noSession},
		{"known ID", http.MethodPost, []string{id}, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, knownID},
		{"initialize with an ID", http.MethodPost, []string{id}, initBody, knownID},
		{"GET with an ID", http.MethodGet, []string{id}, "", knownID},
		{"bad ID", http.MethodPost, []string{"not-an-id"}, initBody, badID},
		{"upper-case ID", http.MethodPost, []string{strings.ToUpper(id)}, "", badID},
		{"empty ID", http.MethodPost, []string{""}, initBody, badID},
		{"two IDs", http.MethodPost, []string{id, id}, "", manyIDs},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var body []byte
			if tc.body != "" {
				body = []byte(tc.body)
			}
			got, gotID := classifyRequest(tc.method, tc.ids, body)
			if got != tc.want {
				t.Errorf("kind = %d, want %d", got, tc.want)
			}
			if (got == knownID) != (gotID != "") || (got == knownID && gotID != id) {
				t.Errorf("ID = %q", gotID)
			}
		})
	}
}

// FuzzSessionID checks the parsers of the session header and of the
// request that starts a session.
func FuzzSessionID(f *testing.F) {
	f.Add(strings.Repeat("ab", sessionIDLen/2), initBody)
	f.Add("", `{"jsonrpc":"2.0","id":1,"method":"server/discover"}`)
	f.Add("ABCDEF", `[{"jsonrpc":"2.0","id":1,"method":"initialize"}]`)
	f.Add(strings.Repeat("0", sessionIDLen), `{"jsonrpc":"2.0","id":null}`)
	f.Fuzz(func(t *testing.T, header, body string) {
		id, ok := parseSessionID(header)
		if ok {
			if id != header || len(id) != sessionIDLen || strings.ToLower(id) != id {
				t.Fatalf("parseSessionID(%q) = %q", header, id)
			}
			if again, ok2 := parseSessionID(id); !ok2 || again != id {
				t.Fatalf("parseSessionID is not stable for %q", id)
			}
		} else if id != "" {
			t.Fatalf("parseSessionID(%q) = %q with no success", header, id)
		}
		starts := startsSession([]byte(body))
		if starts && !json.Valid([]byte(body)) {
			t.Fatalf("startsSession accepts the body %q that is not JSON", body)
		}
		for _, ids := range [][]string{nil, {header}, {header, header}} {
			kind, got := classifyRequest(http.MethodPost, ids, []byte(body))
			switch {
			case len(ids) == 2 && kind != manyIDs:
				t.Fatalf("two IDs give the kind %d", kind)
			case len(ids) == 1 && ok && (kind != knownID || got != id):
				t.Fatalf("the ID %q gives the kind %d", header, kind)
			case len(ids) == 1 && !ok && kind != badID:
				t.Fatalf("the bad ID %q gives the kind %d", header, kind)
			case len(ids) == 0 && starts != (kind == startSession):
				t.Fatalf("the body %q gives the kind %d", body, kind)
			}
			if kind != knownID && got != "" {
				t.Fatalf("the kind %d has the ID %q", kind, got)
			}
		}
	})
}

// TestGuestSession connects a go-sdk client, which gets a session with an
// upstream of its own. DELETE ends the session and closes the upstream.
// A request with no session ID still works.
func TestGuestSession(t *testing.T) {
	ups := &upstreamList{}
	h := newSessionHarness(t, ups.connect, nil, def("srv"))
	cs := h.connectWith("/mcp", nil)
	if !validSessionID(cs.ID()) {
		t.Fatalf("session ID = %q", cs.ID())
	}
	if names := toolNames(t, cs); !slices.Equal(names, []string{"a"}) {
		t.Fatalf("tools = %v", names)
	}
	// The go-sdk sends server/discover first. The gateway frees the place of
	// that request after the client has the answer.
	waitUntil(t, "one session with one upstream", func() bool { return ups.count() == 1 && h.guests() == 1 })
	// A second session gets an upstream of its own.
	cs2 := h.connectWith("/mcp/srv", nil)
	if cs2.ID() == cs.ID() {
		t.Fatal("two sessions have the same ID")
	}
	if _, err := cs2.CallTool(context.Background(), &mcp.CallToolParams{Name: "a"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "two sessions with two upstreams", func() bool { return ups.count() == 2 && h.guests() == 2 })

	// A request with no session ID uses the upstream of the sandbox.
	c := h.httpClient(h.sb.Token)
	resp, msgs := h.rawPost(c, "/mcp", "2025-11-25", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	if resp.StatusCode != http.StatusOK || len(msgs) != 1 || msgs[0].Error != nil {
		t.Fatalf("tools/list with no session: %d %+v", resp.StatusCode, msgs)
	}
	if ups.count() != 3 {
		t.Errorf("upstreams = %d, want 3", ups.count())
	}

	// A session ID of one route does not work on another route.
	resp, _ = h.rawPost(c, "/mcp/srv", "2025-11-25", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, withSession(cs.ID()))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("session of /mcp on /mcp/srv: status %d, want 404", resp.StatusCode)
	}
	// An unknown or bad ID gets 404, two IDs get 400.
	for _, id := range []string{strings.Repeat("0", sessionIDLen), "../../x"} {
		resp, _ = h.rawPost(c, "/mcp", "2025-11-25", pingBody, withSession(id))
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("ID %q: status %d, want 404", id, resp.StatusCode)
		}
	}
	resp, _ = h.rawPost(c, "/mcp", "2025-11-25", pingBody, func(r *http.Request) {
		r.Header.Add(sessionHeader, cs.ID())
		r.Header.Add(sessionHeader, cs.ID())
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("two IDs: status %d, want 400", resp.StatusCode)
	}

	// Close sends DELETE: the session ends and its upstream closes.
	first := ups.get(0)
	if err := cs.Close(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the end of the session", func() bool { return h.guests() == 1 && first.isClosed() })
	if ups.get(1).isClosed() || ups.get(2).isClosed() {
		t.Error("the end of one session closed the upstream of another")
	}
	resp, _ = h.rawPost(c, "/mcp", "2025-11-25", pingBody, withSession(cs.ID()))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("ended session: status %d, want 404", resp.StatusCode)
	}
	if names := toolNames(t, cs2); !slices.Equal(names, []string{"a"}) {
		t.Errorf("tools of the second session = %v", names)
	}
}

// TestSessionLimit checks MaxGuestSessions and the eviction of sessions
// whose client never used the ID.
func TestSessionLimit(t *testing.T) {
	ups := &upstreamList{}
	h := newSessionHarness(t, ups.connect, func(o *Options) { o.sessionGrace = time.Hour }, def("srv"))
	c := h.httpClient(h.sb.Token)
	var ids []string
	for i := range MaxGuestSessions {
		resp, msgs := h.rawPost(c, "/mcp", "", initBody, nil)
		id := resp.Header.Get(sessionHeader)
		if resp.StatusCode != http.StatusOK || len(msgs) != 1 || msgs[0].Error != nil || !validSessionID(id) {
			t.Fatalf("session %d: status %d, ID %q, %+v", i, resp.StatusCode, id, msgs)
		}
		ids = append(ids, id)
	}
	// At the limit, a new client gets no session: the stateless server
	// answers it, so it still works.
	resp, msgs := h.rawPost(c, "/mcp", "", initBody, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get(sessionHeader) != "" || len(msgs) != 1 || msgs[0].Error != nil {
		t.Fatalf("session %d: status %d, ID %q, %+v, want 200 with no session", MaxGuestSessions+1,
			resp.StatusCode, resp.Header.Get(sessionHeader), msgs)
	}
	// A request with no session still works.
	resp, msgs = h.rawPost(c, "/mcp", "2025-11-25", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	if resp.StatusCode != http.StatusOK || len(msgs) != 1 || msgs[0].Error != nil {
		t.Fatalf("tools/list with no session: %d %+v", resp.StatusCode, msgs)
	}
	// server/discover at the limit also gets the stateless answer.
	resp, msgs = h.rawPost(c, "/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"server/discover"}`, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get(sessionHeader) != "" || len(msgs) != 1 {
		t.Errorf("discover at the limit: status %d, %+v", resp.StatusCode, msgs)
	}
	if h.guests() != MaxGuestSessions {
		t.Errorf("sessions = %d", h.guests())
	}
	// A go-sdk client at the limit connects and works without a session.
	extra := h.connectWith("/mcp", nil)
	if extra.ID() != "" {
		t.Errorf("client at the limit has the session ID %q", extra.ID())
	}
	if names := toolNames(t, extra); !slices.Equal(names, []string{"a"}) {
		t.Errorf("tools of the client at the limit = %v", names)
	}

	// After the grace time, a new session takes the place of the oldest
	// session that the client never used.
	for _, id := range ids[:MaxGuestSessions-1] {
		resp, _ := h.rawPost(c, "/mcp", "2025-11-25", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, withSession(id))
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("initialized: status %d", resp.StatusCode)
		}
	}
	s := h.broker.sandbox(h.sb)
	s.b.opts.sessionGrace = time.Millisecond
	time.Sleep(5*time.Millisecond + waittest.ClockStep)
	resp, _ = h.rawPost(c, "/mcp", "", initBody, nil)
	if resp.StatusCode != http.StatusOK || !validSessionID(resp.Header.Get(sessionHeader)) {
		t.Fatalf("session after the grace time: status %d", resp.StatusCode)
	}
	unused := ids[MaxGuestSessions-1]
	resp, _ = h.rawPost(c, "/mcp", "2025-11-25", pingBody, withSession(unused))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("evicted session: status %d, want 404", resp.StatusCode)
	}
	resp, _ = h.rawPost(c, "/mcp", "2025-11-25", pingBody, withSession(ids[0]))
	if resp.StatusCode != http.StatusOK {
		t.Errorf("used session: status %d, want 200", resp.StatusCode)
	}
	// The new session was used by no request yet, but it is younger than
	// the grace time when the grace time is long again.
	s.b.opts.sessionGrace = time.Hour
	resp, _ = h.rawPost(c, "/mcp", "", initBody, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get(sessionHeader) != "" {
		t.Errorf("session at the limit with no unused session: status %d, ID %q, want 200 with no session",
			resp.StatusCode, resp.Header.Get(sessionHeader))
	}
	if h.guests() != MaxGuestSessions {
		t.Errorf("sessions = %d", h.guests())
	}
}

// TestSessionExpiry checks that a session ends after the idle time, and
// that its upstream closes.
func TestSessionExpiry(t *testing.T) {
	const idle = 300 * time.Millisecond
	ups := &upstreamList{}
	h := newSessionHarness(t, ups.connect, func(o *Options) { o.sessionIdle = idle }, def("srv"))
	// use makes a session and sends requests for longer than the idle time.
	// inTime is false when the host was too slow to send them in time. Then
	// the session can end, which tells nothing.
	use := func() (cs *mcp.ClientSession, inTime bool) {
		last := time.Now() // before the last request
		cs = h.connectWith("/mcp", nil)
		_, err := cs.ListTools(context.Background(), nil)
		for start := time.Now(); err == nil && time.Since(start) < idle+idle/3; {
			if time.Since(last) >= idle {
				return cs, false
			}
			last = time.Now()
			time.Sleep(idle / 10)
			err = cs.Ping(context.Background(), nil)
		}
		guests, open := h.guests(), ups.open()
		if time.Since(last) >= idle {
			return cs, false
		}
		// Requests keep the session open.
		if err != nil || guests != 1 || open != 1 {
			t.Fatalf("the session ended while the client used it: error %v, %d sessions, %d upstreams", err, guests, open)
		}
		return cs, true
	}
	ended := func() bool { return h.guests() == 0 && ups.open() == 0 }
	cs, inTime := use()
	for start := time.Now(); !inTime; cs, inTime = use() {
		if time.Since(start) > waittest.Limit {
			t.Fatal("the host is too slow for this test")
		}
		waitUntil(t, "the end of the last session", ended)
	}
	waitUntil(t, "the end of the idle session", ended)
	resp, _ := h.rawPost(h.httpClient(h.sb.Token), "/mcp", "2025-11-25", pingBody, withSession(cs.ID()))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expired session: status %d, want 404", resp.StatusCode)
	}
}

// TestSessionEndsWithSandbox checks that Forget ends the sessions and
// closes their upstreams.
func TestSessionEndsWithSandbox(t *testing.T) {
	ups := &upstreamList{}
	h := newSessionHarness(t, ups.connect, nil, def("srv"))
	cs := h.connectWith("/mcp", nil)
	toolNames(t, cs)
	h.broker.Forget("box")
	if ups.open() != 0 {
		t.Fatal("Forget did not close the upstream of the session")
	}
	resp, _ := h.rawPost(h.httpClient(h.sb.Token), "/mcp", "2025-11-25", pingBody, withSession(cs.ID()))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("session after Forget: status %d, want 404", resp.StatusCode)
	}
}

// TestSessionDefinitionChange checks that the upstream of a session
// closes when the definition changes, and that the next request makes a
// new one.
func TestSessionDefinitionChange(t *testing.T) {
	ups := &upstreamList{}
	d := def("srv")
	h := newSessionHarness(t, ups.connect, nil, d)
	cs := h.connectWith("/mcp", nil)
	toolNames(t, cs)
	d.URL = "https://other.example.test/mcp"
	h.defs.set(d)
	toolNames(t, cs)
	if ups.count() != 2 || !ups.get(0).isClosed() || ups.get(1).isClosed() {
		t.Errorf("upstreams = %d, first closed %v", ups.count(), ups.get(0).isClosed())
	}
	h.defs.set()
	if names := toolNames(t, cs); len(names) != 0 {
		t.Errorf("tools after the removal = %v", names)
	}
	if ups.open() != 0 {
		t.Error("the upstream of a removed definition is open")
	}
}

// TestStdioSessions starts the processes of a stdio server for four
// sessions. A fifth session cannot use the server.
func TestStdioSessions(t *testing.T) {
	sh := newStdioHarness(t)
	d := stdioDef()
	d.Approved, d.Enabled = true, true
	connect := func(_ context.Context, sb Sandbox, srv mcpdef.Server) (Upstream, error) {
		return NewStdioUpstream(sb, srv, StdioOptions{Start: sh.start, Redact: stdioRedact})
	}
	h := newSessionHarness(t, connect, nil, d)
	echo := func(cs *mcp.ClientSession, text string) error {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": text}})
		if err != nil {
			return err
		}
		if got := res.Content[0].(*mcp.TextContent).Text; got != "echo:"+text {
			t.Errorf("echo = %q", got)
		}
		return nil
	}
	var sessions []*mcp.ClientSession
	for i := range MaxStdioSessions {
		path := "/mcp/files"
		if i == 0 {
			path = "/mcp"
		}
		cs := h.connectWith(path, nil)
		if err := echo(cs, "s"+itoa(i)); err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
		sessions = append(sessions, cs)
	}
	if sh.starts() != MaxStdioSessions {
		t.Fatalf("processes = %d, want %d", sh.starts(), MaxStdioSessions)
	}
	// Each session keeps its process.
	for i, cs := range sessions {
		if err := echo(cs, "again"+itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if sh.starts() != MaxStdioSessions {
		t.Fatalf("processes = %d, want %d", sh.starts(), MaxStdioSessions)
	}

	// A fifth session on the route of the server gets 503.
	c := h.httpClient(h.sb.Token)
	resp, _ := h.rawPost(c, "/mcp/files", "", initBody, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("fifth session: status %d, want 503", resp.StatusCode)
	}
	// On /mcp, the fifth session uses the process of the requests with no
	// session. The state of the server does not change.
	fifth := h.connectWith("/mcp", nil)
	if names := toolNames(t, fifth); !slices.Contains(names, "echo") {
		t.Errorf("tools of the fifth session = %v", names)
	}
	if err := echo(fifth, "five"); err != nil {
		t.Fatalf("fifth session: %v", err)
	}
	if sh.starts() != MaxStdioSessions+1 {
		t.Fatalf("processes = %d, want %d", sh.starts(), MaxStdioSessions+1)
	}
	st := h.broker.Status(context.Background(), h.sb, false)
	if len(st.Servers) != 1 || st.Servers[0].State != StateReady {
		t.Errorf("status = %+v", st.Servers)
	}
	// A request with no session uses the same process.
	resp, msgs := h.rawPost(c, "/mcp/files", "2025-11-25",
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"echo","arguments":{"text":"x"}}}`, nil)
	if resp.StatusCode != http.StatusOK || len(msgs) != 1 || msgs[0].Error != nil {
		t.Errorf("call with no session: %d %+v", resp.StatusCode, msgs)
	}
	if sh.starts() != MaxStdioSessions+1 {
		t.Errorf("processes = %d, want %d", sh.starts(), MaxStdioSessions+1)
	}

	// When a session ends, its process stops, and a new session can use
	// the server.
	if err := sessions[1].Close(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the end of a process", func() bool {
		sh.mu.Lock()
		defer sh.mu.Unlock()
		return sh.procs[1].ended()
	})
	sixth := h.connectWith("/mcp/files", nil)
	if err := echo(sixth, "six"); err != nil {
		t.Fatal(err)
	}
	if sh.starts() != MaxStdioSessions+2 {
		t.Errorf("processes = %d, want %d", sh.starts(), MaxStdioSessions+2)
	}
}

// TestStdioSessionShared checks that a session on /mcp uses the upstream
// of the requests with no session when a stdio server has the most
// sessions, and that its other servers keep an upstream of the session.
func TestStdioSessionShared(t *testing.T) {
	d := stdioDef()
	d.Approved, d.Enabled = true, true
	other := def("web")
	ups := &upstreamList{}
	h := newSessionHarness(t, ups.connect, nil, d, other)
	var sessions []*mcp.ClientSession
	for range MaxStdioSessions + 1 {
		sessions = append(sessions, h.connectWith("/mcp", nil))
	}
	for i, cs := range sessions[:MaxStdioSessions] {
		if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "files__a"}); err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
	}
	if n := h.connects("files"); n != MaxStdioSessions {
		t.Fatalf("connects of files = %d, want %d", n, MaxStdioSessions)
	}
	fifth := sessions[MaxStdioSessions]
	names := toolNames(t, fifth)
	if !slices.Equal(names, []string{"files__a", "web__a"}) {
		t.Errorf("tools of the fifth session = %v", names)
	}
	if _, err := fifth.CallTool(context.Background(), &mcp.CallToolParams{Name: "files__a"}); err != nil {
		t.Fatalf("call of the fifth session: %v", err)
	}
	if n := h.connects("files"); n != MaxStdioSessions+1 {
		t.Errorf("connects of files = %d, want %d", n, MaxStdioSessions+1)
	}
	s := h.broker.sandbox(h.sb)
	gs := s.lookupGuest(fifth.ID(), route{})
	if gs == nil {
		t.Fatal("no guest session")
	}
	ss := s.server("files")
	up, err := s.upstream(context.WithValue(context.Background(), guestKey{}, gs), ss)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	shared := ss.up
	s.mu.Unlock()
	if up != shared || shared == nil {
		t.Error("the fifth session does not use the upstream of the requests with no session")
	}
	// The end of the fifth session does not close the shared upstream.
	if err := fifth.Close(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the end of the session", func() bool { return h.guests() == MaxStdioSessions })
	if shared.(*fakeUpstream).isClosed() {
		t.Error("the end of a session closed the upstream of the requests with no session")
	}
}

// TestSessionDroppedDuringStart checks that the go-sdk session closes
// when the broker drops the guest session before the request that starts
// it ends, for example when the sandbox stops.
func TestSessionDroppedDuringStart(t *testing.T) {
	h := newSessionHarness(t, (&upstreamList{}).connect, nil, def("srv"))
	s := h.broker.sandbox(h.sb)
	gs, status, msg := s.newGuestSession(route{})
	if gs == nil {
		t.Fatalf("no session: %d %s", status, msg)
	}
	s.endSession(gs)
	post := func(body string, id string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://mcp.sandpit.internal:8811/mcp", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if id != "" {
			r.Header.Set(sessionHeader, id)
			r.Header.Set("Mcp-Protocol-Version", "2025-11-25")
		}
		ctx := context.WithValue(r.Context(), routeKey{}, route{})
		if id == "" {
			ctx = context.WithValue(ctx, guestKey{}, gs)
		}
		w := httptest.NewRecorder()
		s.sessions.ServeHTTP(w, r.WithContext(ctx))
		return w
	}
	if w := post(initBody, ""); w.Code != http.StatusOK || w.Header().Get(sessionHeader) != gs.id {
		t.Fatalf("initialize: status %d, ID %q", w.Code, w.Header().Get(sessionHeader))
	}
	s.startedSession(gs)
	waitUntil(t, "the end of the go-sdk session", func() bool {
		return post(pingBody, gs.id).Code == http.StatusNotFound
	})
}

func TestForwardTimeout(t *testing.T) {
	h := newSessionHarness(t, (&upstreamList{}).connect, nil, def("srv"))
	s := h.broker.sandbox(h.sb)
	d := def("srv")
	if got := s.forwardTimeout(d); got != s.callTimeout() {
		t.Errorf("forwardTimeout with no server timeout = %v, want %v", got, s.callTimeout())
	}
	d.Timeout = 10 * time.Minute
	if got := s.forwardTimeout(d); got != 10*time.Minute {
		t.Errorf("forwardTimeout = %v, want 10m", got)
	}
}
