package mcpgw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAggregateToolsAndCollisions(t *testing.T) {
	alpha := &fakeUpstream{tools: []*mcp.Tool{tool("search"), tool("read"), tool("only_alpha")}}
	beta := &fakeUpstream{tools: []*mcp.Tool{tool("search"), tool("write")}}
	gamma := &fakeUpstream{tools: []*mcp.Tool{tool("read")}}
	g := def("gamma")
	g.ToolPrefix = "g_"
	h := newHarness(t, map[string]*fakeUpstream{"alpha": alpha, "beta": beta, "gamma": gamma}, def("alpha"), def("beta"), g)
	cs := h.connect("/mcp", "")

	got := toolNames(t, cs)
	want := []string{"alpha__search", "read", "only_alpha", "beta__search", "write", "g_read"}
	if !slices.Equal(got, want) {
		t.Fatalf("tools = %v, want %v", got, want)
	}

	ctx := context.Background()
	for _, c := range []struct{ name, server, upstream string }{
		{"alpha__search", "alpha", "search"},
		{"beta__search", "beta", "search"},
		{"read", "alpha", "read"},
		{"g_read", "gamma", "read"},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: c.name, Arguments: map[string]any{"x": "1"}})
		if err != nil {
			t.Fatalf("call %s: %v", c.name, err)
		}
		if text := res.Content[0].(*mcp.TextContent).Text; text != "called "+c.upstream {
			t.Errorf("call %s: result %q", c.name, text)
		}
	}
	if got := alpha.callNames(); !slices.Equal(got, []string{"search", "read"}) {
		t.Errorf("alpha calls = %v", got)
	}
	if got := beta.callNames(); !slices.Equal(got, []string{"search"}) {
		t.Errorf("beta calls = %v", got)
	}
	if got := gamma.callNames(); !slices.Equal(got, []string{"read"}) {
		t.Errorf("gamma calls = %v", got)
	}

	// The plain name of a colliding tool is unknown.
	_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "search"})
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "Unknown tool")

	calls := h.recorded()
	if len(calls) != 4 {
		t.Fatalf("records = %d, want 4", len(calls))
	}
	c := calls[0]
	if c.Method != "tools/call" || c.Name != "search" || !c.Allowed || c.Rule != "mcp:global/alpha" ||
		c.Status != 0 || c.Bytes == 0 || c.Sandbox != "box" || c.SandboxID != "id1" || c.Server.Name != "alpha" {
		t.Errorf("record = %+v", c)
	}
}

func TestServerRoute(t *testing.T) {
	alpha := &fakeUpstream{tools: []*mcp.Tool{tool("search")}}
	beta := &fakeUpstream{tools: []*mcp.Tool{tool("search"), tool("write")}}
	b := def("beta")
	b.ToolPrefix = "b."
	h := newHarness(t, map[string]*fakeUpstream{"alpha": alpha, "beta": beta}, def("alpha"), b)
	cs := h.connect("/mcp/beta", "")
	if got := toolNames(t, cs); !slices.Equal(got, []string{"b.search", "b.write"}) {
		t.Fatalf("tools = %v", got)
	}
	if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "b.search"}); err != nil {
		t.Fatal(err)
	}
	if len(alpha.callNames()) != 0 || !slices.Equal(beta.callNames(), []string{"search"}) {
		t.Errorf("calls alpha %v beta %v", alpha.callNames(), beta.callNames())
	}
	if h.connects("alpha") != 0 {
		t.Errorf("the route of beta connected to alpha")
	}
}

func TestToolFilter(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("read_file"), tool("delete_file"), tool("list")}}
	d := def("files")
	d.ToolPrefix = "f_"
	d.Tools = mcpdef.ToolFilter{Allow: []string{"read_*", "delete_*"}, Deny: []string{"delete_*"}}
	h := newHarness(t, map[string]*fakeUpstream{"files": up}, d)
	cs := h.connect("/mcp", "")
	if got := toolNames(t, cs); !slices.Equal(got, []string{"f_read_file"}) {
		t.Fatalf("tools = %v", got)
	}
	ctx := context.Background()
	_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "f_delete_file"})
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "blocked by the tool filter")
	_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "f_list"})
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "blocked by the tool filter")
	if got := up.callNames(); len(got) != 0 {
		t.Errorf("the upstream got calls %v", got)
	}
	calls := h.recorded()
	if len(calls) != 2 {
		t.Fatalf("records = %+v", calls)
	}
	for _, c := range calls {
		if c.Allowed || c.Rule != policy.RuleMCPToolDenied || c.Status != jsonrpc.CodeInvalidParams || c.Method != "tools/call" {
			t.Errorf("record = %+v", c)
		}
	}
	if calls[0].Name != "delete_file" || calls[1].Name != "list" {
		t.Errorf("record names = %q, %q", calls[0].Name, calls[1].Name)
	}

	st := h.broker.Status(ctx, h.sb, true)
	var allowed, blocked []string
	for _, ti := range st.Tools {
		if ti.Allowed {
			allowed = append(allowed, ti.Name)
		} else {
			blocked = append(blocked, ti.Name)
		}
		if ti.Server != "global/files" {
			t.Errorf("tool server = %q", ti.Server)
		}
	}
	slices.Sort(blocked)
	if !slices.Equal(allowed, []string{"f_read_file"}) || !slices.Equal(blocked, []string{"f_delete_file", "f_list"}) {
		t.Errorf("status tools allowed %v blocked %v", allowed, blocked)
	}
	if len(st.Servers) != 1 || st.Servers[0].Tools != 1 || st.Servers[0].State != StateReady {
		t.Errorf("status servers = %+v", st.Servers)
	}
}

func TestApprovalEnabledAndAgents(t *testing.T) {
	ups := map[string]*fakeUpstream{
		"ok":      {tools: []*mcp.Tool{tool("a")}},
		"waiting": {tools: []*mcp.Tool{tool("b")}},
		"off":     {tools: []*mcp.Tool{tool("c")}},
		"codex":   {tools: []*mcp.Tool{tool("d")}},
	}
	waiting := def("waiting")
	waiting.Approved = false
	off := def("off")
	off.Enabled = false
	codex := def("codex")
	codex.Agents = []string{"codex"}
	h := newHarness(t, ups, def("ok"), waiting, off, codex)
	cs := h.connect("/mcp", "")
	if got := toolNames(t, cs); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("tools = %v", got)
	}
	for _, name := range []string{"waiting", "off", "codex"} {
		if h.connects(name) != 0 {
			t.Errorf("the broker connected to %s", name)
		}
	}

	client := h.httpClient(h.sb.Token)
	for path, status := range map[string]int{"/mcp/waiting": 403, "/mcp/off": 404, "/mcp/codex": 404, "/mcp/none": 404, "/mcp/ok": 405} {
		resp, err := client.Get("http://mcp.sandpit.internal:8811" + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, status)
		}
	}
	calls := h.recorded()
	if len(calls) != 1 || calls[0].Rule != policy.RuleMCPNotApproved || calls[0].Allowed || calls[0].Server.Name != "waiting" {
		t.Errorf("records = %+v", calls)
	}

	st := h.broker.Status(context.Background(), h.sb, false)
	states := map[string]State{}
	for _, s := range st.Servers {
		states[s.Name] = s.State
	}
	want := map[string]State{"ok": StateReady, "waiting": StateNeedsApproval, "off": StateDisabled}
	if fmt.Sprint(states) != fmt.Sprint(want) {
		t.Errorf("states = %v, want %v", states, want)
	}
}

func TestDefinitionChange(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("a"), tool("b")}}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	cs := h.connect("/mcp", "")
	if got := toolNames(t, cs); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("tools = %v", got)
	}

	// A change of the tool filter closes the old upstream and connects
	// again.
	d := def("srv")
	d.Tools.Deny = []string{"b"}
	h.defs.set(d)
	if got := toolNames(t, cs); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("tools after the change = %v", got)
	}
	if h.connects("srv") != 2 {
		t.Errorf("connects = %d, want 2", h.connects("srv"))
	}

	// A new definition that waits for approval keeps the names of the old
	// tools, so that a call gets the approval error and a record.
	d.Approved = false
	d.Forward = []string{mcpdef.ForwardSampling}
	h.defs.set(d)
	if got := toolNames(t, cs); len(got) != 0 {
		t.Fatalf("tools of a server that waits = %v", got)
	}
	if !up.isClosed() {
		t.Errorf("the upstream of a definition that waits for approval is open")
	}
	_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "a"})
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "waits for approval")
	calls := h.recorded()
	if len(calls) != 1 || calls[0].Rule != policy.RuleMCPNotApproved || calls[0].Name != "a" || calls[0].Method != "tools/call" {
		t.Errorf("records = %+v", calls)
	}
	if h.connects("srv") != 2 {
		t.Errorf("the broker connected to a server that waits for approval")
	}

	// Removing the definition closes the upstream.
	d.Approved = true
	h.defs.set(d)
	toolNames(t, cs)
	h.defs.set()
	if got := toolNames(t, cs); len(got) != 0 {
		t.Fatalf("tools after the removal = %v", got)
	}
	if !up.isClosed() {
		t.Errorf("the upstream of a removed definition is open")
	}
}

func TestForgetAndClose(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("a")}}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	cs := h.connect("/mcp", "")
	toolNames(t, cs)
	h.broker.Forget("box")
	if !up.isClosed() {
		t.Fatal("Forget did not close the upstream")
	}
	// Forget ends the guest sessions, so the client starts a new one.
	cs = h.connect("/mcp", "")
	toolNames(t, cs)
	if h.connects("srv") != 2 {
		t.Errorf("connects = %d, want 2", h.connects("srv"))
	}
	// A new ID for the same name makes a new state, with no sessions.
	h.mu.Lock() // A request of an earlier client can still run.
	h.sb.ID = "id2"
	h.mu.Unlock()
	cs = h.connect("/mcp", "")
	toolNames(t, cs)
	if h.connects("srv") != 3 {
		t.Errorf("connects after a new ID = %d, want 3", h.connects("srv"))
	}
	_ = h.broker.Close()
	if !up.isClosed() {
		t.Fatal("Close did not close the upstream")
	}
	resp, err := h.httpClient(h.sb.Token).Get("http://mcp.sandpit.internal:8811/mcp")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Errorf("status after Close = %d", resp.StatusCode)
	}
}

func TestListLimits(t *testing.T) {
	var many []*mcp.Tool
	for i := range MaxToolsPerServer + 10 {
		many = append(many, tool(fmt.Sprintf("t%04d", i)))
	}
	bigSchema := map[string]any{"type": "object", "description": strings.Repeat("x", MaxSchemaSize)}
	bad := []*mcp.Tool{
		tool("ok"),
		{Name: "bad name", InputSchema: map[string]any{"type": "object"}},
		{Name: strings.Repeat("n", MaxNameLength+1), InputSchema: map[string]any{"type": "object"}},
		{Name: "big_schema", InputSchema: bigSchema},
		{Name: "array_schema", InputSchema: []any{1}},
		{Name: "big_description", Description: strings.Repeat("d", MaxDescriptionSize+1)},
		{Name: "big_title", Title: strings.Repeat("t", MaxTitleSize+1)},
		tool("ok"),
		{Name: "no_schema"},
		{Name: "big_output", InputSchema: map[string]any{"type": "object"}, OutputSchema: bigSchema},
	}
	ups := map[string]*fakeUpstream{
		"many": {tools: many, pageSize: 100},
		"bad":  {tools: bad},
	}
	long := def("long")
	long.ToolPrefix = strings.Repeat("p", 30)
	ups["long"] = &fakeUpstream{tools: []*mcp.Tool{tool(strings.Repeat("x", 100)), tool("short")}}
	h := newHarness(t, ups, def("bad"), long, def("many"))
	cs := h.connect("/mcp", "")
	names := toolNames(t, cs)
	if len(names) != MaxToolsPerServer+3 {
		t.Fatalf("tools = %d, want %d", len(names), MaxToolsPerServer+3)
	}
	if !slices.Contains(names, "ok") || !slices.Contains(names, "no_schema") || !slices.Contains(names, long.ToolPrefix+"short") {
		t.Errorf("valid tools are missing: %v", names[:4])
	}
	for _, n := range names {
		if !validName(n) {
			t.Errorf("invalid name %q", n)
		}
	}
	if names[len(names)-1] != fmt.Sprintf("t%04d", MaxToolsPerServer-1) {
		t.Errorf("last tool = %q", names[len(names)-1])
	}

	st := h.broker.Status(context.Background(), h.sb, false)
	warnings := map[string]string{}
	for _, s := range st.Servers {
		warnings[s.Name] = strings.Join(s.Warnings, " ")
	}
	for _, w := range []string{dropName, dropSchema, dropDescription, dropTitle, dropDuplicate} {
		if !strings.Contains(warnings["bad"], w) {
			t.Errorf("warnings of bad = %q, want %q", warnings["bad"], w)
		}
	}
	if !strings.Contains(warnings["long"], dropPrefix) {
		t.Errorf("warnings of long = %q", warnings["long"])
	}
	if !strings.Contains(warnings["many"], dropCount) {
		t.Errorf("warnings of many = %q", warnings["many"])
	}
	// The broker read only the pages it needed.
	if n := ups["many"].lists; n != 6 {
		t.Errorf("pages read = %d, want 6", n)
	}
}

func TestSandboxLimit(t *testing.T) {
	ups := map[string]*fakeUpstream{}
	var defs []mcpdef.Server
	for s := range 5 {
		name := fmt.Sprintf("s%d", s)
		var tools []*mcp.Tool
		for i := range MaxToolsPerServer {
			tools = append(tools, tool(fmt.Sprintf("%s_t%d", name, i)))
		}
		ups[name] = &fakeUpstream{tools: tools}
		defs = append(defs, def(name))
	}
	h := newHarness(t, ups, defs...)
	cs := h.connect("/mcp", "")
	names := toolNames(t, cs)
	if len(names) != MaxToolsPerSandbox {
		t.Fatalf("tools = %d, want %d", len(names), MaxToolsPerSandbox)
	}
	if slices.Contains(names, "s4_t0") {
		t.Errorf("the tools of the last server are in the list")
	}
	st := h.broker.Status(context.Background(), h.sb, true)
	if len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], "at most 2048") {
		t.Errorf("warnings = %q", st.Warnings)
	}
}

func TestPagination(t *testing.T) {
	var tools []*mcp.Tool
	for i := range 300 {
		tools = append(tools, tool(fmt.Sprintf("t%03d", i)))
	}
	h := newHarness(t, map[string]*fakeUpstream{"srv": {tools: tools}}, def("srv"))
	cs := h.connect("/mcp", "")
	ctx := context.Background()
	r, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != pageSize || r.NextCursor == "" {
		t.Fatalf("first page = %d tools, cursor %q", len(r.Tools), r.NextCursor)
	}
	if got := toolNames(t, cs); len(got) != 300 || got[299] != "t299" {
		t.Fatalf("all pages = %d tools", len(got))
	}
	for _, cursor := range []string{"x", cursorPrefix + "999", cursorPrefix + "01", cursorPrefix + "-1"} {
		_, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		assertRPCError(t, err, jsonrpc.CodeInvalidParams, "cursor")
	}
}

func TestResultLimitAndInputRequired(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("big"), tool("ask"), tool("rich")}}
	up.call = func(_ context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error) {
		switch p.Name {
		case "big":
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("a", 4000)}}}, nil
		case "ask":
			return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"q": &mcp.ElicitParams{Message: "?"}}, RequestState: "s"}, nil
		}
		r := &mcp.CallToolResult{
			Meta: mcp.Meta{"secret": "x"},
			Content: []mcp.Content{
				&mcp.TextContent{Text: "t", Meta: mcp.Meta{"m": 1}},
				&mcp.ImageContent{Data: []byte{1}, MIMEType: "image/png"},
				&mcp.ImageContent{Data: []byte{1}, MIMEType: "bad type"},
				&mcp.ResourceLink{URI: "file:///x", Name: "x", Icons: []mcp.Icon{{Source: "https://example.test/i.png"}}},
				&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "file:///y", Text: "y", Meta: mcp.Meta{"m": 1}}},
			},
			StructuredContent: map[string]any{"ok": true},
		}
		return r, nil
	}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	h.setSettings(config.Settings{MCP: config.MCP{MaxResult: 2048}})
	cs := h.connect("/mcp", "")
	ctx := context.Background()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "big"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "2048 bytes") {
		t.Errorf("big result = %+v", res)
	}

	_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "ask"})
	assertRPCError(t, err, CodeInputRequired, "asked the client for input")

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "rich"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(res)
	for _, bad := range []string{"secret", `"m"`, "icons", "bad type"} {
		if strings.Contains(string(data), bad) {
			t.Errorf("result has %s: %s", bad, data)
		}
	}
	if len(res.Content) != 4 || res.StructuredContent == nil {
		t.Errorf("result = %s", data)
	}
	calls := h.recorded()
	if len(calls) != 3 || calls[1].Status != CodeInputRequired || calls[0].Status != 0 || calls[0].Bytes > 2048 {
		t.Errorf("records = %+v", calls)
	}
}

func TestUpstreamErrors(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("rpc"), tool("down"), tool("login"), tool("slow"), tool("header"), tool("input")}}
	up.call = func(ctx context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error) {
		switch p.Name {
		case "rpc":
			return nil, &jsonrpc.Error{Code: 1234, Message: "bad\x1b[31m input\nline", Data: json.RawMessage(`{"secret":1}`)}
		case "input":
			// An error answer with the code of the broker is cleaned
			// like any other error answer.
			return nil, &jsonrpc.Error{Code: CodeInputRequired, Message: "ask\x1b[0m me", Data: json.RawMessage(`{"secret":2}`)}
		case "down":
			return nil, errors.New("dial tcp: connection refused")
		case "login":
			return nil, stateErr{StateNeedsLogin}
		case "slow":
			<-ctx.Done()
			return nil, ctx.Err()
		case "header":
			return nil, &jsonrpc.Error{Code: mcp.CodeHeaderMismatch, Message: "mismatch"}
		}
		return nil, nil
	}
	d := def("srv")
	d.Timeout = time.Second
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, d)
	cs := h.connect("/mcp", "")
	ctx := context.Background()

	_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "rpc"})
	assertRPCError(t, err, 1234, "bad [31m input line")
	var werr *jsonrpc.Error
	if errors.As(err, &werr) && len(werr.Data) != 0 {
		t.Errorf("error data = %s", werr.Data)
	}
	_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "header"})
	assertRPCError(t, err, jsonrpc.CodeInternalError, "mismatch")

	_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "input"})
	assertRPCError(t, err, CodeInputRequired, "ask [0m me")
	if errors.As(err, &werr) && (len(werr.Data) != 0 || strings.Contains(werr.Message, "\x1b")) {
		t.Errorf("error = %q with data %s", werr.Message, werr.Data)
	}

	_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "down"})
	assertRPCError(t, err, CodeUnavailable, "not available (failed)")
	st := h.broker.Status(ctx, h.sb, false)
	if st.Servers[0].State != StateFailed || !strings.Contains(st.Servers[0].Error, "connection refused") {
		t.Errorf("status = %+v", st.Servers[0])
	}

	_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "login"})
	assertRPCError(t, err, CodeUnavailable, "needs_login")
	if st := h.broker.Status(ctx, h.sb, false); st.Servers[0].State != StateNeedsLogin {
		t.Errorf("state = %s", st.Servers[0].State)
	}

	start := time.Now()
	_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "slow"})
	assertRPCError(t, err, CodeUnavailable, "did not answer in 1s")
	if time.Since(start) > 10*time.Second {
		t.Errorf("the timeout took %s", time.Since(start))
	}

	var states []State
	for _, c := range h.stateChanges() {
		states = append(states, c.State)
	}
	want := []State{StateReady, StateFailed, StateNeedsLogin, StateFailed}
	if !slices.Equal(states, want) {
		t.Errorf("state changes = %v, want %v", states, want)
	}
	calls := h.recorded()
	codes := []int{}
	for _, c := range calls {
		codes = append(codes, c.Status)
	}
	if !slices.Equal(codes, []int{1234, jsonrpc.CodeInternalError, CodeInputRequired, CodeUnavailable, CodeUnavailable, CodeUnavailable}) {
		t.Errorf("record codes = %v", codes)
	}
}

type stateErr struct{ s State }

func (e stateErr) Error() string { return "the server needs a login" }
func (e stateErr) State() State  { return e.s }

func TestListErrors(t *testing.T) {
	ups := map[string]*fakeUpstream{
		"good": {tools: []*mcp.Tool{tool("a")}, noPrompts: true, prompts: []*mcp.Prompt{{Name: "p"}}},
		"bad":  {listErr: errors.New("boom")},
	}
	h := newHarness(t, ups, def("good"), def("bad"))
	all := h.connect("/mcp", "")
	if got := toolNames(t, all); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("tools = %v", got)
	}
	// A server with no prompts gives an empty list, not an error.
	r, err := all.ListPrompts(context.Background(), nil)
	if err != nil || len(r.Prompts) != 0 {
		t.Fatalf("prompts = %v, %v", r, err)
	}
	one := h.connect("/mcp/bad", "")
	_, err = one.ListTools(context.Background(), nil)
	assertRPCError(t, err, CodeUnavailable, "server bad is not available")
	st := h.broker.Status(context.Background(), h.sb, false)
	for _, s := range st.Servers {
		if s.Name == "bad" && (s.State != StateFailed || s.Error != "boom") {
			t.Errorf("status of bad = %+v", s)
		}
		if s.Name == "good" && s.State != StateReady {
			t.Errorf("status of good = %+v", s)
		}
	}
}

func TestBusy(t *testing.T) {
	release := make(chan struct{})
	var started sync.WaitGroup
	started.Add(MaxConcurrentCalls)
	up := &fakeUpstream{tools: []*mcp.Tool{tool("wait")}}
	up.call = func(ctx context.Context, _ *mcp.CallToolParams) (*mcp.CallToolResult, error) {
		started.Done()
		select {
		case <-release:
		case <-ctx.Done():
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil
	}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	cs := h.connect("/mcp", "")
	toolNames(t, cs)
	var wg sync.WaitGroup
	errs := make(chan error, MaxConcurrentCalls)
	for range MaxConcurrentCalls {
		wg.Go(func() {
			_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "wait"})
			errs <- err
		})
	}
	started.Wait()
	_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "wait"})
	assertRPCError(t, err, CodeBusy, "busy")
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("call: %v", err)
		}
	}
}

func TestPromptsAndResources(t *testing.T) {
	alpha := &fakeUpstream{
		prompts:   []*mcp.Prompt{{Name: "review", Arguments: []*mcp.PromptArgument{{Name: "x", Required: true}}}, {Name: "bad name"}},
		resources: []*mcp.Resource{{URI: "file:///a.txt", Name: "a"}, {URI: "not a uri", Name: "b"}},
		templates: []*mcp.ResourceTemplate{{URITemplate: "repo://alpha/{path}", Name: "repo"}},
	}
	beta := &fakeUpstream{
		prompts:   []*mcp.Prompt{{Name: "review"}, {Name: "plan"}},
		resources: []*mcp.Resource{{URI: "file:///a.txt", Name: "dup"}, {URI: "file:///b.txt", Name: "b"}},
		templates: []*mcp.ResourceTemplate{{URITemplate: "repo://{owner}/{path}", Name: "any"}},
	}
	h := newHarness(t, map[string]*fakeUpstream{"alpha": alpha, "beta": beta}, def("alpha"), def("beta"))
	cs := h.connect("/mcp", "")
	ctx := context.Background()

	var prompts []string
	for p, err := range cs.Prompts(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		prompts = append(prompts, p.Name)
	}
	if !slices.Equal(prompts, []string{"alpha__review", "beta__review", "plan"}) {
		t.Fatalf("prompts = %v", prompts)
	}
	pr, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "alpha__review", Arguments: map[string]string{"x": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(pr.Messages) != 1 || pr.Messages[0].Content.(*mcp.TextContent).Text != "prompt review 1" {
		t.Errorf("prompt result = %+v", pr.Messages)
	}
	if beta.prompt != nil {
		t.Errorf("beta got the prompt request")
	}

	var uris []string
	for r, err := range cs.Resources(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		uris = append(uris, r.URI+"="+r.Name)
	}
	if !slices.Equal(uris, []string{"file:///a.txt=a", "file:///b.txt=b"}) {
		t.Fatalf("resources = %v", uris)
	}
	var templates []string
	for r, err := range cs.ResourceTemplates(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		templates = append(templates, r.URITemplate)
	}
	if len(templates) != 2 {
		t.Fatalf("templates = %v", templates)
	}

	for uri, server := range map[string]*fakeUpstream{
		"file:///a.txt":       alpha,
		"file:///b.txt":       beta,
		"repo://alpha/readme": alpha,
		"repo://other/readme": beta,
	} {
		alpha.read, beta.read = nil, nil
		r, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		if err != nil {
			t.Fatalf("read %s: %v", uri, err)
		}
		if r.Contents[0].Text != "content of "+uri {
			t.Errorf("read %s = %q", uri, r.Contents[0].Text)
		}
		if server.read == nil || server.read.URI != uri {
			t.Errorf("read %s went to the wrong server", uri)
		}
	}
	_, err = cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "file:///missing"})
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "not found")

	calls := h.recorded()
	var methods []string
	for _, c := range calls {
		methods = append(methods, c.Method)
	}
	if len(methods) != 5 || methods[0] != "prompts/get" || methods[1] != "resources/read" {
		t.Errorf("record methods = %v", methods)
	}
}

func TestProgress(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("long")}}
	up.call = func(ctx context.Context, _ *mcp.CallToolParams) (*mcp.CallToolResult, error) {
		f := ProgressFunc(ctx)
		if f == nil {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "no progress"}}}, nil
		}
		f(1, 2, "half\x07way")
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil
	}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	got := make(chan *mcp.ProgressNotificationParams, 4)
	c := mcp.NewClient(&mcp.Implementation{Name: "guest", Version: "1"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, r *mcp.ProgressNotificationClientRequest) { got <- r.Params },
	})
	ctx := context.Background()
	cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: "http://mcp.sandpit.internal:8811/mcp", HTTPClient: h.httpClient(h.sb.Token), MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	p := &mcp.CallToolParams{Name: "long"}
	p.SetProgressToken("tok")
	res, err := cs.CallTool(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if text := res.Content[0].(*mcp.TextContent).Text; text != "done" {
		t.Fatalf("result = %q", text)
	}
	select {
	case n := <-got:
		if n.ProgressToken != "tok" || n.Progress != 1 || n.Total != 2 || n.Message != "half way" {
			t.Errorf("progress = %+v", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no progress notification")
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "long"})
	if err != nil || res.Content[0].(*mcp.TextContent).Text != "no progress" {
		t.Errorf("call with no token = %v, %v", res, err)
	}
}

// assertRPCError checks that err is a JSON-RPC error with code and text
// in its message.
func assertRPCError(t *testing.T, err error, code int64, text string) {
	t.Helper()
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) {
		t.Fatalf("error = %v (%T), want a JSON-RPC error %d", err, err, code)
	}
	if werr.Code != code || !strings.Contains(werr.Message, text) {
		t.Fatalf("error = %d %q, want %d with %q", werr.Code, werr.Message, code, text)
	}
}

// TestStatusWithNoState checks that a status request for a sandbox with no
// state in the broker does not keep the state or its upstreams.
func TestStatusWithNoState(t *testing.T) {
	up := &fakeUpstream{tools: []*mcp.Tool{tool("a")}}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	ctx := context.Background()
	st := h.broker.Status(ctx, h.sb, true)
	if len(st.Tools) != 1 || st.Tools[0].Name != "a" || len(st.Servers) != 1 || st.Servers[0].State != StateReady {
		t.Fatalf("status = %+v", st)
	}
	if !up.isClosed() {
		t.Error("the status request kept the upstream open")
	}
	h.broker.mu.Lock()
	n := len(h.broker.sandboxes)
	h.broker.mu.Unlock()
	if n != 0 {
		t.Errorf("the broker keeps %d sandbox states", n)
	}
	if changes := h.stateChanges(); len(changes) != 0 {
		t.Errorf("state changes of a status request = %+v", changes)
	}

	// With a state from a guest request, Status uses that state.
	toolNames(t, h.connect("/mcp", ""))
	if up.isClosed() {
		t.Fatal("the upstream is closed after a guest request")
	}
	h.broker.Status(ctx, h.sb, true)
	if up.isClosed() {
		t.Error("Status closed the upstream of a running sandbox")
	}
	if h.connects("srv") != 2 {
		t.Errorf("connects = %d, want 2", h.connects("srv"))
	}
}

// TestStatusHiddenGlobal checks the warning for a definition of the
// sandbox scope that hides a global definition.
func TestStatusHiddenGlobal(t *testing.T) {
	global := def("srv")
	waiting := def("srv")
	waiting.Scope = "box"
	waiting.Approved = false
	off := def("off")
	off.Scope = "box"
	off.Enabled = false
	h := newHarness(t, map[string]*fakeUpstream{"srv": {tools: []*mcp.Tool{tool("a")}}}, global, waiting, def("off"), off)
	if got := toolNames(t, h.connect("/mcp", "")); len(got) != 0 {
		t.Errorf("tools = %v, want none", got)
	}
	st := h.broker.Status(context.Background(), h.sb, false)
	if len(st.Servers) != 2 {
		t.Fatalf("servers = %+v", st.Servers)
	}
	for _, s := range st.Servers {
		if s.Scope != "box" || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "global definition") {
			t.Errorf("status of %s = %+v", s.Name, s)
		}
	}
	if st.Servers[0].State != StateDisabled || st.Servers[1].State != StateNeedsApproval {
		t.Errorf("states = %s, %s", st.Servers[0].State, st.Servers[1].State)
	}
}

// TestUpstreamConnectWait checks that a request that waits for another
// request to make the upstream stops when its context is done.
func TestUpstreamConnectWait(t *testing.T) {
	defs := &fakeDefs{}
	defs.set(def("srv"))
	entered := make(chan struct{})
	release := make(chan struct{})
	b, err := New(Options{
		Definitions: defs,
		Connect: func(ctx context.Context, _ Sandbox, _ mcpdef.Server) (Upstream, error) {
			close(entered)
			<-release
			return &fakeUpstream{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	s := b.sandbox(Sandbox{ID: "id", Name: "box"})
	s.sync()
	ss := s.server("srv")
	first := make(chan error, 1)
	go func() {
		_, err := s.upstream(context.Background(), ss)
		first <- err
	}()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.upstream(ctx, ss); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("waiting request = %v, want the deadline", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the waiting request took %s", d)
	}
	close(release)
	if err := <-first; err != nil {
		t.Errorf("first request = %v", err)
	}
	if up, err := s.upstream(context.Background(), ss); err != nil || up == nil {
		t.Errorf("upstream = %v, %v", up, err)
	}
}

// TestSessionUpstreamCloseWhileConnecting checks that Close does not wait
// for a connection in progress, and that a waiting request stops with its
// context.
func TestSessionUpstreamCloseWhileConnecting(t *testing.T) {
	entered := make(chan struct{})
	u := NewSessionUpstream(func(ctx context.Context) (mcp.Transport, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	first := make(chan error, 1)
	go func() {
		_, err := u.ListTools(context.Background(), "")
		first <- err
	}()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := u.ListTools(ctx, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("waiting request = %v, want the deadline", err)
	}
	done := make(chan struct{})
	go func() {
		_ = u.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waits for the connection")
	}
	select {
	case err := <-first:
		if !errors.Is(err, errClosed) {
			t.Errorf("connecting request = %v, want errClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the connecting request did not stop")
	}
	if _, err := u.CallTool(context.Background(), &mcp.CallToolParams{Name: "x"}); !errors.Is(err, errClosed) {
		t.Errorf("request after Close = %v", err)
	}
}

// After a logout, a status request must not use the tool list that the
// broker read with the old login.
func TestForgetServer(t *testing.T) {
	a := &fakeUpstream{tools: []*mcp.Tool{{Name: "one", InputSchema: map[string]any{"type": "object"}}}}
	b := &fakeUpstream{tools: []*mcp.Tool{{Name: "two", InputSchema: map[string]any{"type": "object"}}}}
	h := newHarness(t, map[string]*fakeUpstream{"a": a, "b": b}, def("a"), def("b"))
	cs := h.connect("/mcp", "")
	ctx := context.Background()
	if st := h.broker.Status(ctx, h.sb, true); st.Servers[0].State != StateReady || len(st.Tools) != 2 {
		t.Fatalf("status %+v", st)
	}
	a.mu.Lock()
	a.listErr = &gatewayError{state: StateNeedsLogin, msg: "log in"}
	a.mu.Unlock()
	b.mu.Lock()
	lists := b.lists
	b.mu.Unlock()

	// A sandbox server with the same name is another server.
	h.broker.ForgetServer("box", "a")
	if st := h.broker.Status(ctx, h.sb, true); st.Servers[0].State != StateReady {
		t.Errorf("after another server %+v", st.Servers[0])
	}
	h.broker.ForgetServer(mcpdef.ScopeGlobal, "a")
	a.mu.Lock()
	if !a.closed {
		t.Error("the upstream is open")
	}
	a.mu.Unlock()
	st := h.broker.Status(ctx, h.sb, true)
	if st.Servers[0].State != StateNeedsLogin || st.Servers[1].State != StateReady || len(st.Tools) != 1 {
		t.Errorf("status %+v", st)
	}
	b.mu.Lock()
	if b.lists != lists {
		t.Error("the other server was asked again")
	}
	b.mu.Unlock()

	// The agent still knows the tool: tell it the cause, not that the tool
	// is unknown.
	for _, name := range []string{"one", "a__one"} {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name})
		assertRPCError(t, err, CodeUnavailable, "The MCP server a is not available (needs_login)")
	}
	_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "other"})
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "Unknown tool")
}

// The Auditor writes the deny record of a call that the gateway refused.
// The broker must not add an allow record. The same code from a server is
// an answer to a call that the gateway sent.
func TestRefusedCallRecord(t *testing.T) {
	up := &fakeUpstream{
		tools: []*mcp.Tool{{Name: "limited", InputSchema: map[string]any{"type": "object"}}, {Name: "server", InputSchema: map[string]any{"type": "object"}}},
		call: func(_ context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error) {
			werr := &jsonrpc.Error{Code: CodeRateLimited, Message: "over the limit"}
			if p.Name == "limited" {
				return nil, fmt.Errorf("calling: %w", &refusedError{werr})
			}
			return nil, werr
		},
	}
	h := newHarness(t, map[string]*fakeUpstream{"srv": up}, def("srv"))
	cs := h.connect("/mcp", "")
	for _, name := range []string{"limited", "server"} {
		_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name})
		assertRPCError(t, err, CodeRateLimited, "over the limit")
	}
	calls := h.recorded()
	if len(calls) != 1 || calls[0].Name != "server" || calls[0].Status != CodeRateLimited {
		t.Errorf("records %+v", calls)
	}
}
