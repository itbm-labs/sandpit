package mcpgw

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeDefs is an in-memory Definitions.
type fakeDefs struct {
	mu      sync.Mutex
	servers []mcpdef.Server
	version uint64
}

func (d *fakeDefs) Merged(sandbox string) []mcpdef.Server {
	d.mu.Lock()
	defer d.mu.Unlock()
	byName := map[string]mcpdef.Server{}
	for _, s := range d.servers {
		if s.Scope != mcpdef.ScopeGlobal && s.Scope != sandbox {
			continue
		}
		if old, ok := byName[s.Name]; ok && old.Scope != mcpdef.ScopeGlobal {
			continue
		}
		byName[s.Name] = s.Clone()
	}
	var out []mcpdef.Server
	for _, s := range byName {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b mcpdef.Server) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (d *fakeDefs) Version() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.version
}

// set replaces the definitions.
func (d *fakeDefs) set(servers ...mcpdef.Server) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.servers = servers
	d.version++
}

// def returns an approved and enabled global definition of a remote
// server.
func def(name string) mcpdef.Server {
	return mcpdef.Server{
		Name:      name,
		Scope:     mcpdef.ScopeGlobal,
		Source:    mcpdef.SourceUser,
		Approved:  true,
		Enabled:   true,
		Transport: mcpdef.TransportHTTP,
		URL:       "https://" + name + ".example.test/mcp",
	}
}

// fakeUpstream is an Upstream with fixed lists. Its methods count the
// requests.
type fakeUpstream struct {
	mu        sync.Mutex
	tools     []*mcp.Tool
	prompts   []*mcp.Prompt
	resources []*mcp.Resource
	templates []*mcp.ResourceTemplate
	// pageSize splits the lists into pages when it is not 0.
	pageSize int
	// call answers a tool call. Nil echoes the tool name.
	call func(ctx context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error)
	// listErr fails each list.
	listErr error
	// noPrompts answers prompts/list with method not found.
	noPrompts bool

	calls   []string
	lists   int
	closed  bool
	prompt  *mcp.GetPromptParams
	read    *mcp.ReadResourceParams
	readErr error
}

func page[T any](items []T, cursor string, size int) ([]T, string) {
	if size == 0 {
		return items, ""
	}
	start := 0
	if cursor != "" {
		for i := 0; i < len(cursor); i++ {
			start = start*10 + int(cursor[i]-'0')
		}
	}
	end := min(start+size, len(items))
	next := ""
	if end < len(items) {
		next = itoa(end)
	}
	return items[start:end], next
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func (f *fakeUpstream) ListTools(_ context.Context, cursor string) (*mcp.ListToolsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	if f.listErr != nil {
		return nil, f.listErr
	}
	items, next := page(f.tools, cursor, f.pageSize)
	return &mcp.ListToolsResult{Tools: items, NextCursor: next}, nil
}

func (f *fakeUpstream) CallTool(ctx context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, p.Name)
	call := f.call
	f.mu.Unlock()
	if call != nil {
		return call(ctx, p)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "called " + p.Name}}}, nil
}

func (f *fakeUpstream) ListPrompts(_ context.Context, cursor string) (*mcp.ListPromptsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noPrompts {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not found"}
	}
	items, next := page(f.prompts, cursor, f.pageSize)
	return &mcp.ListPromptsResult{Prompts: items, NextCursor: next}, nil
}

func (f *fakeUpstream) GetPrompt(_ context.Context, p *mcp.GetPromptParams) (*mcp.GetPromptResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompt = p
	return &mcp.GetPromptResult{Description: "d", Messages: []*mcp.PromptMessage{
		{Role: "user", Content: &mcp.TextContent{Text: "prompt " + p.Name + " " + p.Arguments["x"]}},
		{Role: "system", Content: &mcp.TextContent{Text: "dropped"}},
	}}, nil
}

func (f *fakeUpstream) ListResources(_ context.Context, cursor string) (*mcp.ListResourcesResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items, next := page(f.resources, cursor, f.pageSize)
	return &mcp.ListResourcesResult{Resources: items, NextCursor: next}, nil
}

func (f *fakeUpstream) ListResourceTemplates(_ context.Context, cursor string) (*mcp.ListResourceTemplatesResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items, next := page(f.templates, cursor, f.pageSize)
	return &mcp.ListResourceTemplatesResult{ResourceTemplates: items, NextCursor: next}, nil
}

func (f *fakeUpstream) ReadResource(_ context.Context, p *mcp.ReadResourceParams) (*mcp.ReadResourceResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.read = p
	if f.readErr != nil {
		return nil, f.readErr
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: p.URI, Text: "content of " + p.URI}}}, nil
}

func (f *fakeUpstream) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeUpstream) callNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeUpstream) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// tool returns a tool with a small schema.
func tool(name string) *mcp.Tool {
	return &mcp.Tool{Name: name, Description: "the tool " + name,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"type": "string"}}}}
}

// harness is a broker with fake upstreams behind an HTTP server.
type harness struct {
	t      *testing.T
	defs   *fakeDefs
	broker *Broker
	srv    *httptest.Server
	sb     Sandbox

	mu        sync.Mutex
	upstreams map[string]*fakeUpstream
	made      map[string]int
	calls     []Call
	states    []StateChange
	settings  config.Settings
}

// newHarness returns a harness. ups gives the fake upstream of each
// server name.
func newHarness(t *testing.T, ups map[string]*fakeUpstream, defs ...mcpdef.Server) *harness {
	t.Helper()
	h := &harness{t: t, defs: &fakeDefs{}, upstreams: ups, made: map[string]int{},
		sb: Sandbox{ID: "id1", Name: "box", Agent: "claude", Token: "sandpit-mcp-0123456789abcdef0123456789abcdef"}}
	h.defs.set(defs...)
	b, err := New(Options{
		Definitions: h.defs,
		Connect: func(_ context.Context, sb Sandbox, srv mcpdef.Server) (Upstream, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if sb.Name != h.sb.Name {
				t.Errorf("Connect for sandbox %q", sb.Name)
			}
			up := h.upstreams[srv.Name]
			if up == nil {
				return nil, errTest("no upstream")
			}
			h.made[srv.Name]++
			// A closed fake comes back open, as a new connection.
			up.mu.Lock()
			up.closed = false
			up.mu.Unlock()
			return up, nil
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
		OnState: func(c StateChange) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.states = append(h.states, c)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.broker = b
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		sb := h.sb
		h.mu.Unlock()
		b.Handler(sb).ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		h.srv.Close()
		_ = b.Close()
	})
	return h
}

type errTest string

func (e errTest) Error() string { return string(e) }

// httpClient returns an HTTP client that sends each request to the test
// server, with the token of the sandbox when token is set.
func (h *harness) httpClient(token string) *http.Client {
	addr := h.srv.Listener.Addr().String()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
	h.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: &authTransport{token: token, base: tr}, Timeout: 30 * time.Second}
}

// authTransport adds a bearer token to each request.
type authTransport struct {
	token string
	base  http.RoundTripper
}

func (a *authTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if a.token != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+a.token)
	}
	return a.base.RoundTrip(r)
}

// connect connects a go-sdk client to a route of the gateway. version
// is the protocol version, or "" for the newest.
func (h *harness) connect(path, version string) *mcp.ClientSession {
	h.t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "guest", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var opts *mcp.ClientSessionOptions
	if version != "" {
		opts = &mcp.ClientSessionOptions{ProtocolVersion: version}
	}
	cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   "http://mcp.sandpit.internal:8811" + path,
		HTTPClient: h.httpClient(h.sb.Token),
		MaxRetries: -1,
	}, opts)
	if err != nil {
		h.t.Fatalf("connect %s: %v", path, err)
	}
	h.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// recorded returns the Call records.
func (h *harness) recorded() []Call {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

// stateChanges returns the state changes.
func (h *harness) stateChanges() []StateChange {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.states)
}

// connects returns the number of Connect calls for a server.
func (h *harness) connects(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.made[name]
}

// setSettings replaces the settings.
func (h *harness) setSettings(s config.Settings) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.settings = s
}

// toolNames returns the names of all tools of a session, page by page.
func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	var names []string
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		names = append(names, tool.Name)
	}
	return names
}
