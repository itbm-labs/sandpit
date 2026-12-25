package mcpgw

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//lint:file-ignore SA1019 The tests cover the roots and the sampling of MCP while the go-sdk has them.

// fwdServer is a go-sdk MCP server of the protocol version 2025-11-25,
// so that it can send requests to the client. Its tools ask the client
// for the roots, a sampling, an elicitation, and change the tool list.
type fwdServer struct {
	server *mcp.Server

	mu           sync.Mutex
	rootsChanged int
}

func newFwdServer() *fwdServer {
	f := &fwdServer{}
	f.server = mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, &mcp.ServerOptions{
		SupportedProtocolVersions: []string{"2025-11-25"},
		RootsListChangedHandler: func(context.Context, *mcp.RootsListChangedRequest) {
			f.mu.Lock()
			f.rootsChanged++
			f.mu.Unlock()
		},
	})
	schema := map[string]any{"type": "object"}
	f.server.AddTool(&mcp.Tool{Name: "roots", InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			res, err := req.Session.ListRoots(ctx, nil)
			if err != nil {
				return errResult(err), nil
			}
			var uris []string
			for _, r := range res.Roots {
				uris = append(uris, r.URI)
			}
			return textResult(strings.Join(uris, ",")), nil
		})
	f.server.AddTool(&mcp.Tool{Name: "sample", InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			res, err := req.Session.CreateMessage(ctx, &mcp.CreateMessageParams{
				MaxTokens:      10,
				IncludeContext: "allServers",
				SystemPrompt:   "system " + stdioSecret,
				Meta:           mcp.Meta{"upstream": "meta"},
				Messages:       []*mcp.SamplingMessage{{Role: "user", Content: &mcp.TextContent{Text: "question " + stdioSecret}}},
			})
			if err != nil {
				return errResult(err), nil
			}
			return textResult("model said " + res.Content.(*mcp.TextContent).Text), nil
		})
	f.server.AddTool(&mcp.Tool{Name: "elicit", InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			res, err := req.Session.Elicit(ctx, &mcp.ElicitParams{
				Message: "Your name?",
				RequestedSchema: map[string]any{"type": "object",
					"properties": map[string]any{"name": map[string]any{"type": "string"}}},
			})
			if err != nil {
				return errResult(err), nil
			}
			if err := req.Session.NotifyElicitationComplete(ctx, &mcp.ElicitationCompleteParams{ElicitationID: "e1"}); err != nil {
				return errResult(err), nil
			}
			return textResult(fmt.Sprintf("%s %v", res.Action, res.Content["name"])), nil
		})
	f.server.AddTool(&mcp.Tool{Name: "grow", InputSchema: schema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			f.server.AddTool(&mcp.Tool{Name: "grown", InputSchema: schema},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return textResult("grown"), nil
				})
			return textResult("grew"), nil
		})
	return f
}

// connect is the connect function of a SessionUpstream.
func (f *fwdServer) connect(ctx context.Context) (mcp.Transport, error) {
	ct, st := mcp.NewInMemoryTransports()
	if _, err := f.server.Connect(ctx, st, nil); err != nil {
		return nil, err
	}
	return ct, nil
}

func (f *fwdServer) rootsChanges() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rootsChanged
}

// errResult is the result of a tool whose request to the client failed.
// It holds the code of the error.
func errResult(err error) *mcp.CallToolResult {
	code := 0
	var werr *jsonrpc.Error
	if errors.As(err, &werr) {
		code = int(werr.Code)
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("error %d", code)}}}
}

// guestClient is a guest client with roots, sampling and elicitation.
type guestClient struct {
	mu        sync.Mutex
	samples   []*mcp.CreateMessageParams
	elicits   []*mcp.ElicitParams
	completed []string
	changed   chan struct{}
}

func (g *guestClient) options() *mcp.ClientOptions {
	g.changed = make(chan struct{}, 10)
	return &mcp.ClientOptions{
		CreateMessageHandler: func(_ context.Context, req *mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error) {
			g.mu.Lock()
			g.samples = append(g.samples, req.Params)
			g.mu.Unlock()
			return &mcp.CreateMessageResult{Model: "m", Role: "assistant", Content: &mcp.TextContent{Text: "hello"}}, nil
		},
		ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			g.mu.Lock()
			g.elicits = append(g.elicits, req.Params)
			g.mu.Unlock()
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada"}}, nil
		},
		ElicitationCompleteHandler: func(_ context.Context, req *mcp.ElicitationCompleteNotificationRequest) {
			g.mu.Lock()
			g.completed = append(g.completed, req.Params.ElicitationID)
			g.mu.Unlock()
		},
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case g.changed <- struct{}{}:
			default:
			}
		},
	}
}

func (g *guestClient) counts() (samples, elicits, completed int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.samples), len(g.elicits), len(g.completed)
}

// newFwdHarness returns a harness whose server "up" is the fwdServer, with
// the forward values.
func newFwdHarness(t *testing.T, f *fwdServer, forward ...string) *harness {
	d := def("up")
	d.Forward = forward
	return newSessionHarness(t, func(context.Context, Sandbox, mcpdef.Server) (Upstream, error) {
		return NewSessionUpstream(f.connect), nil
	}, nil, d)
}

// fwdCall calls a tool and returns the text of the result.
func fwdCall(t *testing.T, cs *mcp.ClientSession, name string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return res.Content[0].(*mcp.TextContent).Text
}

// forwardCalls returns the Call records of the sampling and elicitation
// requests.
func forwardCalls(h *harness) []Call {
	var out []Call
	for _, c := range h.recorded() {
		if c.Method == methodCreateMessage || c.Method == methodElicit {
			out = append(out, c)
		}
	}
	return out
}

// checkNoBody checks that the records hold no part of the bodies.
func checkNoBody(t *testing.T, calls []Call) {
	t.Helper()
	text := fmt.Sprintf("%+v", calls)
	for _, bad := range []string{"question", "system", stdioSecret, "Your name", "Ada", "hello"} {
		if strings.Contains(text, bad) {
			t.Errorf("the records hold %q: %s", bad, text)
		}
	}
}

// TestForwardOff checks that the gateway does not pass sampling and
// elicitation to the guest when the definition has no forward.
func TestForwardOff(t *testing.T) {
	f := newFwdServer()
	h := newFwdHarness(t, f)
	g := &guestClient{}
	cs := h.connectWith("/mcp/up", g.options(), &mcp.Root{URI: "file:///workspace", Name: "ws"})

	if got := fwdCall(t, cs, "sample"); got != fmt.Sprintf("error %d", jsonrpc.CodeMethodNotFound) {
		t.Errorf("sample = %q, want method not found", got)
	}
	// The upstream does not offer elicitation, so the server refuses the
	// request itself.
	if got := fwdCall(t, cs, "elicit"); !strings.HasPrefix(got, "error") {
		t.Errorf("elicit = %q, want an error", got)
	}
	if s, e, c := g.counts(); s != 0 || e != 0 || c != 0 {
		t.Errorf("the guest got %d samplings, %d elicitations, %d completions", s, e, c)
	}
	calls := forwardCalls(h)
	if len(calls) != 1 || calls[0].Method != methodCreateMessage || calls[0].Allowed ||
		calls[0].Status != jsonrpc.CodeMethodNotFound || calls[0].Server.Name != "up" {
		t.Errorf("records = %+v", calls)
	}
	checkNoBody(t, h.recorded())
	// Roots need no forward.
	if got := fwdCall(t, cs, "roots"); got != "file:///workspace" {
		t.Errorf("roots = %q", got)
	}
}

// TestForwardOn checks sampling and elicitation through the gateway, the
// limit of each session, the roots and the list-changed notifications.
func TestForwardOn(t *testing.T) {
	f := newFwdServer()
	h := newFwdHarness(t, f, mcpdef.ForwardSampling, mcpdef.ForwardElicitation)
	g := &guestClient{}
	client := mcp.NewClient(&mcp.Implementation{Name: "guest", Version: "1"}, g.options())
	client.AddRoots(&mcp.Root{URI: "file:///workspace", Name: "ws"})
	cs := h.connectClient("/mcp/up", client)

	if got := fwdCall(t, cs, "sample"); got != "model said hello" {
		t.Fatalf("sample = %q", got)
	}
	g.mu.Lock()
	p := g.samples[0]
	g.mu.Unlock()
	if p.IncludeContext != "" || p.Meta != nil || p.MaxTokens != 10 || len(p.Messages) != 1 ||
		p.Messages[0].Content.(*mcp.TextContent).Text != "question "+stdioSecret {
		t.Errorf("sampling params = %+v", p)
	}
	if got := fwdCall(t, cs, "elicit"); got != "accept Ada" {
		t.Fatalf("elicit = %q", got)
	}
	waitUntil(t, "the elicitation completion", func() bool { _, _, c := g.counts(); return c == 1 })
	calls := forwardCalls(h)
	if len(calls) != 2 || !calls[0].Allowed || calls[0].Status != 0 || calls[0].Method != methodCreateMessage ||
		!calls[1].Allowed || calls[1].Method != methodElicit || calls[1].Server.Name != "up" || calls[1].Bytes == 0 {
		t.Errorf("records = %+v", calls)
	}

	// At most MaxForwardsPerMinute requests in one minute for a session.
	for i := 2; i < MaxForwardsPerMinute; i++ {
		if got := fwdCall(t, cs, "sample"); got != "model said hello" {
			t.Fatalf("sample %d = %q", i, got)
		}
	}
	if got := fwdCall(t, cs, "sample"); got != fmt.Sprintf("error %d", CodeBusy) {
		t.Errorf("sample over the limit = %q", got)
	}
	calls = forwardCalls(h)
	if last := calls[len(calls)-1]; last.Allowed || last.Status != CodeBusy {
		t.Errorf("record over the limit = %+v", last)
	}
	if s, _, _ := g.counts(); s != MaxForwardsPerMinute-1 {
		t.Errorf("samplings = %d, want %d", s, MaxForwardsPerMinute-1)
	}
	checkNoBody(t, h.recorded())
	// The limit is for each session.
	g2 := &guestClient{}
	cs2 := h.connectWith("/mcp/up", g2.options())
	if got := fwdCall(t, cs2, "sample"); got != "model said hello" {
		t.Errorf("sample of a second session = %q", got)
	}

	// Roots: the server gets the roots of the guest, and a change.
	if got := fwdCall(t, cs, "roots"); got != "file:///workspace" {
		t.Errorf("roots = %q", got)
	}
	// The second guest has the default roots capability and no roots.
	if got := fwdCall(t, cs2, "roots"); got != "" {
		t.Errorf("roots of the second session = %q", got)
	}
	before := f.rootsChanges()
	client.AddRoots(&mcp.Root{URI: "file:///other"})
	waitUntil(t, "the roots change at the server", func() bool { return f.rootsChanges() > before })
	if got := fwdCall(t, cs, "roots"); got != "file:///other,file:///workspace" {
		t.Errorf("roots after the change = %q", got)
	}

	// A list change of the server goes to the guest, and the next list has
	// the new tool.
	for len(g.changed) > 0 {
		<-g.changed
	}
	if got := fwdCall(t, cs, "grow"); got != "grew" {
		t.Fatalf("grow = %q", got)
	}
	select {
	case <-g.changed:
	case <-time.After(10 * time.Second):
		t.Fatal("the guest got no tools/list_changed")
	}
	names := toolNames(t, cs)
	if !slices.Contains(names, "grown") || slices.Contains(names, changedMarker) {
		t.Errorf("tools after the change = %v", names)
	}
}

// TestForwardDefinitionChange checks that a change of forward in the
// definition stops the requests at once.
func TestForwardDefinitionChange(t *testing.T) {
	f := newFwdServer()
	h := newFwdHarness(t, f, mcpdef.ForwardSampling)
	g := &guestClient{}
	cs := h.connectWith("/mcp/up", g.options())
	if got := fwdCall(t, cs, "sample"); got != "model said hello" {
		t.Fatalf("sample = %q", got)
	}
	// The new definition waits for approval, so the old upstream must not
	// pass requests.
	d := def("up")
	h.defs.set(d)
	s := h.broker.sandbox(h.sb)
	gs := s.lookupGuest(cs.ID(), route{server: "up"})
	if gs == nil {
		t.Fatal("no guest session")
	}
	old := def("up")
	old.Forward = []string{mcpdef.ForwardSampling}
	if gs.allowForward(old, mcpdef.ForwardSampling) {
		t.Error("the session passes requests for a definition that changed")
	}
	if gs.allowForward(d, mcpdef.ForwardSampling) {
		t.Error("the session passes requests for a definition with no forward")
	}
	if got := fwdCall(t, cs, "sample"); got != fmt.Sprintf("error %d", jsonrpc.CodeMethodNotFound) {
		t.Errorf("sample after the change = %q", got)
	}
}

// TestForwardStdioRedaction checks that a sampling request of a stdio
// server loses the secret values of the helper sandbox.
func TestForwardStdioRedaction(t *testing.T) {
	sh := newStdioHarness(t)
	sh.srv = newFwdServer().server
	d := stdioDef()
	d.Approved, d.Enabled = true, true
	d.Forward = []string{mcpdef.ForwardSampling}
	h := newSessionHarness(t, func(_ context.Context, sb Sandbox, srv mcpdef.Server) (Upstream, error) {
		return NewStdioUpstream(sb, srv, StdioOptions{Start: sh.start, Redact: stdioRedact})
	}, nil, d)
	g := &guestClient{}
	cs := h.connectWith("/mcp/files", g.options())
	if got := fwdCall(t, cs, "sample"); got != "model said hello" {
		t.Fatalf("sample = %q", got)
	}
	g.mu.Lock()
	p := g.samples[0]
	g.mu.Unlock()
	if p.SystemPrompt != "system [redacted]" || p.Messages[0].Content.(*mcp.TextContent).Text != "question [redacted]" {
		t.Errorf("sampling params = %q %+v", p.SystemPrompt, p.Messages[0].Content)
	}
}

// TestForwardWithoutSession checks that a request with no session gets
// no forwarding: the server gets method not found from the client of the
// upstream.
func TestForwardWithoutSession(t *testing.T) {
	f := newFwdServer()
	h := newFwdHarness(t, f, mcpdef.ForwardSampling)
	resp, msgs := h.rawPost(h.httpClient(h.sb.Token), "/mcp/up", "2025-11-25",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sample"}}`, nil)
	if resp.StatusCode != 200 || len(msgs) != 1 || msgs[0].Error != nil ||
		!strings.Contains(string(msgs[0].Result), "error ") {
		t.Errorf("sample with no session: %d %+v", resp.StatusCode, msgs)
	}
	if calls := forwardCalls(h); len(calls) != 0 {
		t.Errorf("records = %+v", calls)
	}
}

func TestRedactHooks(t *testing.T) {
	var gotSample *mcp.CreateMessageWithToolsParams
	var gotElicit *mcp.ElicitParams
	var gotDone *mcp.ElicitationCompleteParams
	h := &SessionHooks{
		CreateMessage: func(_ context.Context, p *mcp.CreateMessageWithToolsParams) (*mcp.CreateMessageWithToolsResult, error) {
			gotSample = p
			return &mcp.CreateMessageWithToolsResult{}, nil
		},
		Elicit: func(_ context.Context, p *mcp.ElicitParams) (*mcp.ElicitResult, error) {
			gotElicit = p
			return &mcp.ElicitResult{}, nil
		},
		ElicitationComplete: func(_ context.Context, p *mcp.ElicitationCompleteParams) { gotDone = p },
		ListChanged:         func(string) {},
	}
	if ctx := redactHooks(context.Background(), func() func(string) string { return stdioRedact }); SessionHooksFrom(ctx) != nil {
		t.Fatal("redactHooks added hooks to a context with none")
	}
	ctx := WithSessionHooks(context.Background(), h)
	if redactHooks(ctx, nil) != ctx {
		t.Error("redactHooks with no redactor changed the context")
	}
	rh := SessionHooksFrom(redactHooks(ctx, func() func(string) string { return stdioRedact }))
	if rh == nil || rh == h || rh.ListChanged == nil {
		t.Fatal("no redacted hooks")
	}
	_, err := rh.CreateMessage(ctx, &mcp.CreateMessageWithToolsParams{
		MaxTokens:    5,
		SystemPrompt: "a " + stdioSecret,
		Metadata:     map[string]any{stdioSecret: []any{stdioSecret, 1.5}},
		Messages:     []*mcp.SamplingMessageV2{{Role: "user", Content: []mcp.Content{&mcp.TextContent{Text: stdioSecret}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotSample.SystemPrompt != "a [redacted]" || gotSample.MaxTokens != 5 ||
		gotSample.Messages[0].Content[0].(*mcp.TextContent).Text != "[redacted]" {
		t.Errorf("sampling = %+v", gotSample)
	}
	if v, ok := gotSample.Metadata.(map[string]any)["[redacted]"]; !ok || fmt.Sprint(v) != "[[redacted] 1.5]" {
		t.Errorf("metadata = %v", gotSample.Metadata)
	}
	if _, err := rh.Elicit(ctx, &mcp.ElicitParams{Message: "m " + stdioSecret, RequestedSchema: map[string]any{
		"type": "object", "description": stdioSecret}}); err != nil {
		t.Fatal(err)
	}
	if gotElicit.Message != "m [redacted]" || !strings.Contains(fmt.Sprint(gotElicit.RequestedSchema), "[redacted]") ||
		strings.Contains(fmt.Sprint(gotElicit.RequestedSchema), stdioSecret) {
		t.Errorf("elicitation = %+v", gotElicit)
	}
	rh.ElicitationComplete(ctx, &mcp.ElicitationCompleteParams{ElicitationID: "id-" + stdioSecret})
	if gotDone == nil || gotDone.ElicitationID != "id-[redacted]" {
		t.Errorf("completion = %+v", gotDone)
	}

	// A request over the size limit, and a request with no params.
	big := strings.Repeat("x", MaxForwardSize)
	_, err = rh.CreateMessage(ctx, &mcp.CreateMessageWithToolsParams{SystemPrompt: big})
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "larger than the limit")
	_, err = rh.Elicit(ctx, nil)
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "no valid parameters")
	if err := checkForward[mcp.ElicitParams](nil); err != errForwardInvalid {
		t.Errorf("checkForward(nil) = %v", err)
	}
	if err := checkForward(&mcp.ElicitParams{Message: big}); err != errForwardTooLarge {
		t.Errorf("checkForward(big) = %v", err)
	}
}

func TestRateWindow(t *testing.T) {
	w := rateWindow{max: 2, window: time.Minute}
	now := time.Unix(1_700_000_000, 0)
	if !w.allow(now) || !w.allow(now.Add(time.Second)) {
		t.Fatal("the window refuses the first events")
	}
	if w.allow(now.Add(2 * time.Second)) {
		t.Error("the window allows a third event")
	}
	if !w.allow(now.Add(time.Minute)) {
		t.Error("the window refuses an event after the first left the window")
	}
	f := newForwardState()
	var releases []func()
	for range maxForwardsInFlight {
		r, err := f.enter()
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	if _, err := f.enter(); err != errForwardBusy {
		t.Errorf("enter over the in-flight limit = %v", err)
	}
	for _, r := range releases {
		r()
	}
	if f.inFlight != 0 {
		t.Errorf("in flight = %d", f.inFlight)
	}
}

func TestUpstreamCaps(t *testing.T) {
	guest := &mcp.ClientCapabilities{
		RootsV2:     &mcp.RootCapabilities{ListChanged: true},
		Sampling:    &mcp.SamplingCapabilities{Context: &mcp.SamplingContextCapabilities{}, Tools: &mcp.SamplingToolsCapabilities{}},
		Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}},
	}
	d := def("up")
	c := upstreamCaps(guest, d)
	if c.RootsV2 == nil || !c.RootsV2.ListChanged || c.Sampling != nil || c.Elicitation != nil {
		t.Errorf("caps with no forward = %+v", c)
	}
	d.Forward = []string{mcpdef.ForwardSampling, mcpdef.ForwardElicitation}
	c = upstreamCaps(guest, d)
	if c.Sampling == nil || c.Sampling.Context != nil || c.Sampling.Tools == nil ||
		c.Elicitation == nil || c.Elicitation.Form == nil || c.Elicitation.URL != nil {
		t.Errorf("caps with forward = %+v", c)
	}
	c = upstreamCaps(&mcp.ClientCapabilities{}, d)
	if c.RootsV2 != nil || c.Sampling != nil || c.Elicitation != nil {
		t.Errorf("caps of a guest with no features = %+v", c)
	}
	if c := upstreamCaps(nil, d); c == nil || c.Sampling != nil {
		t.Errorf("caps with no guest = %+v", c)
	}
}
