package mcpgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRedactResult(t *testing.T) {
	sc := credentials.NewScrubber([]byte(testAuthValue))
	clean := textResult("clean")
	out, changed, err := redactResult(clean, sc)
	if err != nil || changed || out != clean {
		t.Errorf("clean result: %v %v %v", out, changed, err)
	}
	if out, changed, err := redactResult(clean, nil); err != nil || changed || out != clean {
		t.Errorf("nil scrubber: %v %v %v", out, changed, err)
	}
	if out, changed, err := redactResult[mcp.CallToolResult](nil, sc); err != nil || changed || out != nil {
		t.Errorf("nil result: %v %v %v", out, changed, err)
	}

	r := textResult("a " + testAuthValue)
	r.StructuredContent = map[string]any{
		testAuthValue:        "one",
		credentials.Redacted: "two",
		"list":               []any{testAuthValue, json.Number("12345678901234567890"), true, nil},
	}
	r.IsError = true
	out, changed, err = redactResult(r, sc)
	if err != nil || !changed {
		t.Fatalf("redactResult: %v %v", changed, err)
	}
	if contentText(r.Content) != "a "+testAuthValue {
		t.Error("redactResult changed its input")
	}
	enc, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(enc), testAuthValue) || !out.IsError || contentText(out.Content) != "a "+credentials.Redacted {
		t.Errorf("result = %s", enc)
	}
	m := out.StructuredContent.(map[string]any)
	// Two keys became the same key: the first in sorted order stays.
	if m[credentials.Redacted] != "two" || len(m) != 2 {
		t.Errorf("structured content = %v", m)
	}
	// A large number keeps all its digits.
	if !strings.Contains(string(enc), "12345678901234567890") {
		t.Errorf("number lost: %s", enc)
	}

	// The other result types.
	pr := &mcp.GetPromptResult{Description: testAuthValue}
	if out, changed, err := redactResult(pr, sc); err != nil || !changed || out.Description != credentials.Redacted {
		t.Errorf("prompt: %v %v %v", out, changed, err)
	}
	lr := &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "t", Description: "uses " + testAuthValue, InputSchema: map[string]any{"type": "object"}}}}
	if out, changed, err := redactResult(lr, sc); err != nil || !changed || out.Tools[0].Description != "uses "+credentials.Redacted {
		t.Errorf("tools: %v %v %v", out, changed, err)
	}
}

func TestRPCError(t *testing.T) {
	rejected := &jsonrpc.Error{Code: codeRejected, Message: "rejected by transport"}
	misuse := &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "blocked"}
	err := fmt.Errorf("sending %q: %w: %w", "tools/call", rejected, &url.Error{Op: "Post", URL: testMCPURL, Err: misuse})
	if got := rpcError(err); got != misuse {
		t.Errorf("rpcError = %v", got)
	}
	if got := rpcError(fmt.Errorf("x: %w", rejected)); got != nil {
		t.Errorf("rpcError of the mark = %v", got)
	}
	if got := rpcError(errors.New("plain")); got != nil {
		t.Errorf("rpcError of a plain error = %v", got)
	}
	if got := rpcError(nil); got != nil {
		t.Errorf("rpcError(nil) = %v", got)
	}
}

func TestRedactError(t *testing.T) {
	e := newEchoServer(t)
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), e.options(memStore(t, map[string]string{"mcpkey": testAuthValue})))
	tr := u.(*httpUpstream).tr
	tr.remember([]byte(testAuthValue))

	if tr.redactError(nil) != nil {
		t.Error("redactError(nil) is not nil")
	}
	// An error of the gateway comes back as it is.
	if got := tr.redactError(fmt.Errorf("x: %w", errRedirect)); got != errRedirect {
		t.Errorf("gateway error = %v", got)
	}
	// A JSON-RPC error of the server keeps its code and loses its data.
	werr := &jsonrpc.Error{Code: 42, Message: "bad " + testAuthValue, Data: json.RawMessage(`"` + testAuthValue + `"`)}
	got := tr.redactError(werr)
	var out *jsonrpc.Error
	if !errors.As(got, &out) || out.Code != 42 || out.Message != "bad "+credentials.Redacted || out.Data != nil {
		t.Errorf("JSON-RPC error = %#v", got)
	}
	// Another error keeps its state and its sentinel, not its chain.
	inner := errTest("inner " + testAuthValue)
	got = tr.redactError(fmt.Errorf("wrap %w: %w: %w", stateErr{StateNeedsLogin}, context.Canceled, inner))
	assertState(t, got, StateNeedsLogin)
	if !errors.Is(got, context.Canceled) || errors.Is(got, inner) || strings.Contains(got.Error(), testAuthValue) {
		t.Errorf("error = %v", got)
	}
	got = tr.redactError(fmt.Errorf("closed with %s: %w", strings.ToUpper(testAuthValue), mcp.ErrConnectionClosed))
	if !errors.Is(got, mcp.ErrConnectionClosed) || got.Error() != credentials.Redacted {
		t.Errorf("error = %q", got)
	}
	got = tr.redactError(fmt.Errorf("slow: %w", context.DeadlineExceeded))
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("error = %v", got)
	}
}

func TestRequestMethod(t *testing.T) {
	cases := []struct {
		body, method, tool string
	}{
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{"q":"x"}}}`, "tools/call", "search"},
		{`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"p"}}`, "prompts/get", ""},
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, "notifications/initialized", ""},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"bad name\n"}}`, "tools/call", ""},
		{`{"jsonrpc":"2.0","id":1,"method":"bad method"}`, "", ""},
		{`{"jsonrpc":"2.0","id":1,"method":"` + strings.Repeat("m", maxMethodName+1) + `"}`, "", ""},
		{`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, "", ""},
		{`not json`, "", ""},
		{``, "", ""},
	}
	for _, tc := range cases {
		method, tool := requestMethod([]byte(tc.body))
		if method != tc.method || tool != tc.tool {
			t.Errorf("requestMethod(%.40q) = %q, %q; want %q, %q", tc.body, method, tool, tc.method, tc.tool)
		}
	}
}

func TestEndpointOf(t *testing.T) {
	cases := []struct {
		raw  string
		want endpoint
		ok   bool
	}{
		{"https://MCP.Example.com/mcp", endpoint{"https", "mcp.example.com", 443}, true},
		{"http://10.0.0.1:8080/mcp", endpoint{"http", "10.0.0.1", 8080}, true},
		{"https://[::1]/mcp", endpoint{"https", "::1", 443}, true},
		{"ftp://mcp.example.com/", endpoint{}, false},
		{"https:///mcp", endpoint{}, false},
		{"https://mcp.example.com:0/", endpoint{}, false},
		{"https://mcp.example.com:99999/", endpoint{}, false},
	}
	for _, tc := range cases {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := endpointOf(u)
		if got != tc.want || ok != tc.ok {
			t.Errorf("endpointOf(%s) = %+v, %v", tc.raw, got, ok)
		}
	}
	if _, ok := endpointOf(nil); ok {
		t.Error("endpointOf(nil) is ok")
	}
	if got := (endpoint{"https", "::1", 443}).hostPort(); got != "[::1]:443" {
		t.Errorf("hostPort = %q", got)
	}
}

func TestLimitBody(t *testing.T) {
	b := &limitBody{rc: io.NopCloser(strings.NewReader("12345")), left: 5}
	got, err := io.ReadAll(b)
	if err != nil || string(got) != "12345" {
		t.Errorf("body at the limit: %q, %v", got, err)
	}
	b = &limitBody{rc: io.NopCloser(strings.NewReader("123456")), left: 5}
	if _, err := io.ReadAll(b); !errors.Is(err, errAnswerTooLarge) {
		t.Errorf("body over the limit: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Error(err)
	}
}

func TestIdentityEncoding(t *testing.T) {
	for v, want := range map[string]bool{"": true, "identity": true, "Identity, identity": true, "gzip": false, "identity, br": false} {
		h := map[string][]string{}
		if v != "" {
			h["Content-Encoding"] = []string{v}
		}
		if got := identityEncoding(h); got != want {
			t.Errorf("identityEncoding(%q) = %v", v, got)
		}
	}
}

func TestReadBody(t *testing.T) {
	body, has, err := readBody(io.NopCloser(strings.NewReader(`{"a":1}`)))
	if err != nil || !has || string(body) != `{"a":1}` {
		t.Errorf("readBody = %q, %v, %v", body, has, err)
	}
	if _, has, err := readBody(nil); has || err != nil {
		t.Errorf("readBody(nil) = %v, %v", has, err)
	}
	big := io.NopCloser(io.LimitReader(zeroReader{}, maxUpstreamRequest+1))
	if _, _, err := readBody(big); !errors.Is(err, errRequestTooLarge) {
		t.Errorf("large body: %v", err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// walkJSON calls f for each string and each object key of a decoded JSON
// value.
func walkJSON(v any, f func(string)) {
	switch x := v.(type) {
	case string:
		f(x)
	case []any:
		for _, e := range x {
			walkJSON(e, f)
		}
	case map[string]any:
		for k, e := range x {
			f(k)
			walkJSON(e, f)
		}
	}
}

// jsonStrings returns the strings and keys of a JSON document.
func jsonStrings(t *testing.T, data []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	var out []string
	walkJSON(v, func(s string) { out = append(out, s) })
	return out
}

func FuzzRedactResult(f *testing.F) {
	f.Add(testAuthValue, []byte(`{"content":[{"type":"text","text":"a `+testAuthValue+` b"}]}`))
	f.Add(`se/cr"et<v>`, []byte(`{"content":[{"type":"text","text":"se\/cr\"et<v>"}],"structuredContent":{"se/cr\"et<v>":1}}`))
	f.Add("abcdefgh", []byte(`{"content":[],"_meta":{"abcdefgh":"abcdefgh"},"isError":true}`))
	f.Add("x[redacted]y", []byte(`{"content":[{"type":"text","text":"xxx[redacted]yyy"}]}`))
	f.Add("redacted", []byte(`{"content":[{"type":"text","text":"redacted"}]}`))
	f.Add(" secret ", []byte(`{"content":[{"type":"text","text":" secret "}]}`))
	f.Add("short", []byte(`plain text`))
	f.Fuzz(func(t *testing.T, secret string, data []byte) {
		if len(data) > 1<<16 || len(secret) > 1<<10 {
			return
		}
		var r mcp.CallToolResult
		if err := json.Unmarshal(data, &r); err != nil {
			r = mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}
		}
		sc := credentials.NewScrubber([]byte(secret))
		before, err := json.Marshal(&r)
		if err != nil {
			return
		}
		out, changed, err := redactResult(&r, sc)
		if err != nil {
			t.Fatalf("redactResult: %v", err)
		}
		if !changed && out != &r {
			t.Fatal("an unchanged result is a new value")
		}
		if sc == nil {
			if changed {
				t.Fatal("a nil scrubber changed the result")
			}
			return
		}
		after, err := json.Marshal(out)
		if err != nil {
			t.Fatalf("marshal the result: %v", err)
		}
		// The JSON encoder writes no bytes that are not UTF-8, so only a
		// valid secret can be in the result.
		if !utf8.ValidString(secret) {
			return
		}
		for _, s := range jsonStrings(t, after) {
			if strings.Contains(s, secret) {
				t.Fatalf("a string of the result holds the secret: %q", s)
			}
		}
		if !changed {
			// The fast path found no value: the input has none either.
			for _, s := range jsonStrings(t, before) {
				if strings.Contains(s, secret) {
					t.Fatalf("the fast path missed the secret in %q", s)
				}
			}
		}
	})
}
