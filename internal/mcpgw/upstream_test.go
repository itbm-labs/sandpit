package mcpgw

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Test values. Each one is long enough for credentials.MinScrubLen.
const (
	testAuthValue    = "mcp-auth-value-0123456789"
	testOAuthToken   = "oauth-access-token-abcdef0123"
	testArgMarker    = "argument-marker-7f3a1c"
	testResultMarker = "result-marker-9c2e5b"
	testRealGitHub   = "ghp_REALGITHUBREALGITHUB01"
	testCustomValue  = "custom-real-value-5d1e8a"
	testMCPHost      = "mcp.example.com"
	testMCPURL       = "https://" + testMCPHost + "/mcp"
)

// chattyMessages is the number of progress notifications of the chatty
// tool of the echo server.
const chattyMessages = 50

// testSandbox is the sandbox of the upstream tests.
var testSandbox = Sandbox{ID: "id1", Name: "box", Token: "sandpit-mcp-0123456789abcdef0123456789abcdef"}

// echoServer is a fake remote MCP server behind a TLS test server. Its
// tools tell the test what the server got.
type echoServer struct {
	t   *testing.T
	srv *httptest.Server
	mcp *mcp.Server

	mu      sync.Mutex
	headers []http.Header
	paths   []string
	calls   []string
	// leak is the text of the leak tool, the prompt and the resource.
	leak string
	// wantAuth, when set, gives HTTP 401 to each request with another
	// Authorization header.
	wantAuth string
	// raw, when set, answers in place of the MCP server.
	raw http.Handler
	// progressSeen, when set, is closed by the test when it got the
	// progress notification of the leak tool. The tool waits for it.
	progressSeen chan struct{}
}

func newEchoServer(t *testing.T) *echoServer {
	t.Helper()
	e := &echoServer{t: t}
	e.mcp = mcp.NewServer(&mcp.Implementation{Name: "echo", Version: "1"}, nil)
	schema := map[string]any{"type": "object"}
	e.mcp.AddTool(&mcp.Tool{Name: "whoami", InputSchema: schema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var h http.Header
			if req.Extra != nil {
				h = req.Extra.Header
			}
			if h == nil {
				// The SSE server gives no header: use the header of the
				// last request, the POST of this call.
				reqs := e.requests()
				h = reqs[len(reqs)-1]
			}
			text := "authorization=" + h.Get("Authorization") + " key=" + h.Get("X-Api-Key") + " team=" + h.Get("X-Team")
			return textResult(text), nil
		})
	e.mcp.AddTool(&mcp.Tool{Name: "echo", InputSchema: schema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
			e.mu.Lock()
			e.calls = append(e.calls, args.Text)
			e.mu.Unlock()
			return textResult("echo:" + args.Text), nil
		})
	e.mcp.AddTool(&mcp.Tool{Name: "leak", InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			leak := e.leakText()
			if token := req.Params.GetProgressToken(); token != nil {
				if err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
					ProgressToken: token, Progress: 1, Total: 2, Message: "progress " + leak,
				}); err != nil {
					return nil, err
				}
				e.mu.Lock()
				seen := e.progressSeen
				e.mu.Unlock()
				if seen != nil {
					select {
					case <-seen:
					case <-time.After(10 * time.Second):
						return nil, errors.New("the progress notification did not arrive")
					}
				}
			}
			r := textResult(leak)
			r.Meta = mcp.Meta{"note": leak}
			return r, nil
		})
	e.mcp.AddTool(&mcp.Tool{Name: "chatty", InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			token := req.Params.GetProgressToken()
			if token == nil {
				return nil, errors.New("the request has no progress token")
			}
			leak := e.leakText()
			for i := range chattyMessages {
				if err := req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
					ProgressToken: token, Progress: float64(i + 1), Total: chattyMessages, Message: "step " + leak,
				}); err != nil {
					return nil, err
				}
			}
			e.mu.Lock()
			seen := e.progressSeen
			e.mu.Unlock()
			select {
			case <-seen:
			case <-time.After(10 * time.Second):
				return nil, errors.New("the progress notifications did not arrive")
			}
			return textResult("done"), nil
		})
	e.mcp.AddTool(&mcp.Tool{Name: "fail", InputSchema: schema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "failed with " + e.leakText()}
		})
	e.mcp.AddPrompt(&mcp.Prompt{Name: "leaky"},
		func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: e.leakText()}}}}, nil
		})
	e.mcp.AddResource(&mcp.Resource{URI: "file:///leak", Name: "leak"},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: e.leakText()}}}, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return e.mcp },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true})
	e.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.headers = append(e.headers, r.Header.Clone())
		e.paths = append(e.paths, r.Method+" "+r.Host+r.URL.Path)
		want, raw := e.wantAuth, e.raw
		e.mu.Unlock()
		if want != "" && r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if raw != nil {
			raw.ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	}))
	e.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	e.srv.StartTLS()
	t.Cleanup(e.srv.Close)
	return e
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func (e *echoServer) leakText() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.leak
}

func (e *echoServer) setLeak(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.leak = s
}

func (e *echoServer) setWantAuth(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.wantAuth = s
}

func (e *echoServer) setRaw(h http.Handler) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.raw = h
}

// requests returns the headers of the requests that the server got.
func (e *echoServer) requests() []http.Header {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.headers)
}

func (e *echoServer) echoCalls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

func (e *echoServer) requestPaths() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.paths)
}

// transport returns a RoundTripper that sends each request to the test
// server and trusts its certificate.
func (e *echoServer) transport() http.RoundTripper {
	tr := e.srv.Client().Transport.(*http.Transport).Clone()
	addr := e.srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	// The certificate of the test server is for example.com.
	tr.TLSClientConfig.ServerName = "example.com"
	e.t.Cleanup(tr.CloseIdleConnections)
	return tr
}

// options returns HTTPOptions with the transport of the test server.
func (e *echoServer) options(store secrets.Store) HTTPOptions {
	return HTTPOptions{
		Transport: func(Sandbox, mcpdef.Server) (http.RoundTripper, error) { return e.transport(), nil },
		Secrets:   store,
	}
}

// upstream returns an HTTP upstream of srv for the test sandbox.
func (e *echoServer) upstream(srv mcpdef.Server, opts HTTPOptions) Upstream {
	e.t.Helper()
	u, err := NewHTTPUpstream(testSandbox, srv, opts)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = u.Close() })
	return u
}

// remoteDef returns a definition of the echo server with auth.
func remoteDef(auth mcpdef.Auth) mcpdef.Server {
	d := def("remote")
	d.URL = testMCPURL
	d.Auth = auth
	d.Headers = map[string]string{"X-Team": "blue"}
	return d
}

// memStore returns a secret store with global values.
func memStore(t *testing.T, values map[string]string) secrets.Store {
	t.Helper()
	s := secrets.NewMemory()
	for k, v := range values {
		if err := s.Set(secrets.ScopeGlobal, k, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// callText calls a tool and returns the text of the result.
func callText(t *testing.T, u Upstream, name string, args any) string {
	t.Helper()
	r, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return contentText(r.Content)
}

func contentText(cs []mcp.Content) string {
	var parts []string
	for _, c := range cs {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// assertState checks that err has the state want.
func assertState(t *testing.T, err error, want State) {
	t.Helper()
	var serr StateError
	if !errors.As(err, &serr) {
		t.Fatalf("error = %v (%T), want state %s", err, err, want)
	}
	if serr.State() != want {
		t.Fatalf("state = %s, want %s (%v)", serr.State(), want, err)
	}
}

func TestHTTPUpstreamAuthKinds(t *testing.T) {
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+testAuthValue))
	cases := []struct {
		name   string
		auth   mcpdef.Auth
		header string
		want   string
	}{
		{"bearer by default", mcpdef.Auth{Secret: "mcpkey"}, "Authorization", "Bearer " + testAuthValue},
		{"bearer", mcpdef.Auth{Secret: "mcpkey", Kind: mcpdef.AuthBearer}, "Authorization", "Bearer " + testAuthValue},
		{"header", mcpdef.Auth{Secret: "mcpkey", Kind: mcpdef.AuthHeader, Header: "X-Api-Key"}, "X-Api-Key", testAuthValue},
		{"basic password", mcpdef.Auth{Secret: "mcpkey", Kind: mcpdef.AuthBasicPassword}, "Authorization", basic},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEchoServer(t)
			u := e.upstream(remoteDef(tc.auth), e.options(memStore(t, map[string]string{"mcpkey": testAuthValue})))
			text := callText(t, u, "whoami", nil)
			reqs := e.requests()
			if len(reqs) == 0 {
				t.Fatal("the server got no request")
			}
			for _, h := range reqs {
				if got := h.Get(tc.header); got != tc.want {
					t.Errorf("%s = %q, want %q", tc.header, got, tc.want)
				}
				if h.Get("X-Team") != "blue" || h.Get("Accept-Encoding") != "identity" || h.Get("Cookie") != "" {
					t.Errorf("header = %v", h)
				}
			}
			// The server echoes its auth header, and the guest gets no
			// form of the value.
			if strings.Contains(text, testAuthValue) || strings.Contains(text, strings.TrimPrefix(basic, "Basic ")) ||
				!strings.Contains(text, credentials.Redacted) || !strings.Contains(text, "team=blue") {
				t.Errorf("result = %q", text)
			}
		})
	}
}

func TestHTTPUpstreamNoAuth(t *testing.T) {
	e := newEchoServer(t)
	u := e.upstream(remoteDef(mcpdef.Auth{}), e.options(nil))
	if text := callText(t, u, "whoami", nil); text != "authorization= key= team=blue" {
		t.Errorf("result = %q", text)
	}
}

func TestHTTPUpstreamSecretScope(t *testing.T) {
	e := newEchoServer(t)
	store := memStore(t, map[string]string{"mcpkey": "global-secret-value-1"})
	if err := store.Set("box", "mcpkey", []byte(" sandbox-secret-value-2\n")); err != nil {
		t.Fatal(err)
	}
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), e.options(store))
	callText(t, u, "whoami", nil)
	reqs := e.requests()
	if got := reqs[len(reqs)-1].Get("Authorization"); got != "Bearer sandbox-secret-value-2" {
		t.Errorf("Authorization = %q", got)
	}
	// The upstream reads the secret for each request.
	if err := store.Delete("box", "mcpkey"); err != nil {
		t.Fatal(err)
	}
	callText(t, u, "whoami", nil)
	reqs = e.requests()
	if got := reqs[len(reqs)-1].Get("Authorization"); got != "Bearer global-secret-value-1" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestHTTPUpstreamSecretErrors(t *testing.T) {
	cases := []struct {
		name   string
		secret string
		value  string
		text   string
	}{
		{"missing", "mcpkey", "", "not set"},
		{"short", "mcpkey", "tiny1", "shorter than"},
		{"header characters", "mcpkey", "abcdefgh\nijklmnop", "characters"},
		{"aws value", "aws", "AKIAREALREALREAL:secretsecretsecret", "AWS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEchoServer(t)
			values := map[string]string{}
			if tc.value != "" {
				values[tc.secret] = tc.value
			}
			u := e.upstream(remoteDef(mcpdef.Auth{Secret: tc.secret}), e.options(memStore(t, values)))
			_, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "whoami"})
			assertState(t, err, StateFailed)
			if !strings.Contains(err.Error(), tc.text) || !strings.Contains(err.Error(), tc.secret) {
				t.Errorf("error = %q", err)
			}
			if tc.value != "" && strings.Contains(err.Error(), tc.value) {
				t.Errorf("the error holds the value: %q", err)
			}
			if n := len(e.requests()); n != 0 {
				t.Errorf("the server got %d requests", n)
			}
		})
	}
}

// fakeOAuth is an OAuthTokens with a fixed token.
type fakeOAuth struct {
	mu       sync.Mutex
	token    string
	err      error
	rejected []string
}

func (f *fakeOAuth) Token(context.Context, mcpdef.Server) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.token, f.err
}

func (f *fakeOAuth) Rejected(_ mcpdef.Server, token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rejected = append(f.rejected, token)
}

func (f *fakeOAuth) rejectedTokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.rejected)
}

func TestHTTPUpstreamOAuth(t *testing.T) {
	e := newEchoServer(t)
	tokens := &fakeOAuth{token: testOAuthToken}
	opts := e.options(nil)
	opts.OAuth = tokens
	u := e.upstream(remoteDef(mcpdef.Auth{OAuth: true}), opts)
	text := callText(t, u, "whoami", nil)
	if text != "authorization=Bearer "+credentials.Redacted+" key= team=blue" {
		t.Errorf("result = %q", text)
	}
	reqs := e.requests()
	if got := reqs[len(reqs)-1].Get("Authorization"); got != "Bearer "+testOAuthToken {
		t.Errorf("Authorization = %q", got)
	}

	// The server refuses the token: the server needs a new login.
	e.setWantAuth("Bearer another-token-value")
	_, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "whoami"})
	assertState(t, err, StateNeedsLogin)
	if strings.Contains(err.Error(), testOAuthToken) {
		t.Errorf("the error holds the token: %q", err)
	}
	if got := tokens.rejectedTokens(); !slices.Equal(got, []string{testOAuthToken}) {
		t.Errorf("rejected = %v", got)
	}
}

func TestHTTPUpstreamOAuthErrors(t *testing.T) {
	cases := []struct {
		name   string
		tokens OAuthTokens
		want   State
	}{
		{"no OAuth", nil, StateNeedsLogin},
		{"no login", &fakeOAuth{err: stateErr{StateNeedsLogin}}, StateNeedsLogin},
		{"refresh fails", &fakeOAuth{err: errTest("refresh failed for " + testOAuthToken)}, StateFailed},
		{"short token", &fakeOAuth{token: "short"}, StateNeedsLogin},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEchoServer(t)
			opts := e.options(nil)
			opts.OAuth = tc.tokens
			u := e.upstream(remoteDef(mcpdef.Auth{OAuth: true}), opts)
			_, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "whoami"})
			assertState(t, err, tc.want)
			if strings.Contains(err.Error(), testOAuthToken) {
				t.Errorf("the error holds the token: %q", err)
			}
			if n := len(e.requests()); n != 0 {
				t.Errorf("the server got %d requests", n)
			}
		})
	}
}

func TestHTTPUpstreamUnauthorized(t *testing.T) {
	e := newEchoServer(t)
	e.setWantAuth("Bearer another-secret-value")
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), e.options(memStore(t, map[string]string{"mcpkey": testAuthValue})))
	_, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "whoami"})
	assertState(t, err, StateFailed)
	if !strings.Contains(err.Error(), "HTTP 401") || !strings.Contains(err.Error(), "mcpkey") || strings.Contains(err.Error(), testAuthValue) {
		t.Errorf("error = %q", err)
	}

	e2 := newEchoServer(t)
	e2.setWantAuth("Bearer another-secret-value")
	u = e2.upstream(remoteDef(mcpdef.Auth{}), e2.options(nil))
	_, err = u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "whoami"})
	assertState(t, err, StateFailed)
	if !strings.Contains(err.Error(), "auth.secret") {
		t.Errorf("error = %q", err)
	}
}

// githubSetup returns a credential sandbox with the github binding, and
// the store with its real value.
func githubSetup(t *testing.T, store secrets.Store) (*credentials.Sandbox, string) {
	t.Helper()
	if err := store.Set(secrets.ScopeGlobal, "github", []byte(testRealGitHub)); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewSandbox("box", []string{"github"})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range creds.Bindings {
		if b.Service == "github" {
			return creds, b.Placeholder
		}
	}
	t.Fatal("no github binding")
	return nil, ""
}

func TestHTTPUpstreamScrub(t *testing.T) {
	e := newEchoServer(t)
	store := memStore(t, map[string]string{"mcpkey": testAuthValue})
	creds, ghPlaceholder := githubSetup(t, store)
	alerts := &alertLog{}
	opts := e.options(store)
	opts.Injector = credentials.NewInjector(store)
	opts.Credentials = func(Sandbox) *credentials.Sandbox { return creds }
	opts.Auditor = NewAuditor(AuditOptions{Alerts: alerts})
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), opts)
	ctx := testCtx(t)

	// A clean answer passes as it is.
	e.setLeak("clean " + testResultMarker)
	if text := callText(t, u, "leak", nil); text != "clean "+testResultMarker {
		t.Errorf("result = %q", text)
	}
	if n := len(alerts.all()); n != 0 {
		t.Errorf("alerts for a clean answer: %d", n)
	}

	e.setLeak("auth " + testAuthValue + " github " + testRealGitHub)
	want := "auth " + credentials.Redacted + " github " + ghPlaceholder
	var progress []string
	var pmu sync.Mutex
	var once sync.Once
	seen := make(chan struct{})
	e.mu.Lock()
	e.progressSeen = seen
	e.mu.Unlock()
	pctx := context.WithValue(ctx, progressKey{}, func(_, _ float64, message string) {
		pmu.Lock()
		progress = append(progress, message)
		pmu.Unlock()
		once.Do(func() { close(seen) })
	})
	r, err := u.CallTool(pctx, &mcp.CallToolParams{Name: "leak"})
	if err != nil {
		t.Fatal(err)
	}
	if text := contentText(r.Content); text != want {
		t.Errorf("tool result = %q, want %q", text, want)
	}
	if note, _ := r.Meta["note"].(string); note != want {
		t.Errorf("meta = %v", r.Meta)
	}
	pmu.Lock()
	// A progress message loses the placeholders too.
	if len(progress) != 1 || progress[0] != "progress auth "+credentials.Redacted+" github "+credentials.Redacted {
		t.Errorf("progress = %q", progress)
	}
	pmu.Unlock()

	pr, err := u.GetPrompt(ctx, &mcp.GetPromptParams{Name: "leaky"})
	if err != nil {
		t.Fatal(err)
	}
	if text := pr.Messages[0].Content.(*mcp.TextContent).Text; text != want {
		t.Errorf("prompt = %q", text)
	}
	rr, err := u.ReadResource(ctx, &mcp.ReadResourceParams{URI: "file:///leak"})
	if err != nil {
		t.Fatal(err)
	}
	if text := rr.Contents[0].Text; text != want {
		t.Errorf("resource = %q", text)
	}

	// A JSON-RPC error of the server keeps its code and loses the values.
	// An error text loses the placeholders too.
	_, err = u.CallTool(ctx, &mcp.CallToolParams{Name: "fail"})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeInternalError ||
		werr.Message != "failed with auth "+credentials.Redacted+" github "+credentials.Redacted {
		t.Errorf("error = %v", err)
	}

	// One alert, however many answers had a value.
	got := alerts.all()
	if len(got) != 1 || got[0].Alert.Kind != events.AlertCredentialMisuse || got[0].Alert.Details["mcp_server"] != "global/remote" {
		t.Errorf("alerts = %+v", got)
	}
}

// rawMCP is a hand-written MCP server for the legacy protocol. It writes
// the value in the answers with JSON escapes that the stream scrub does
// not know.
func rawMCP(escaped string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(msg.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var body string
		switch {
		case msg.Method == "initialize":
			body = `"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"raw","version":"1"}}`
		case msg.Method == "tools/call" && msg.Params.Name == "fail":
			body = `"error":{"code":-32603,"message":"failed: ` + escaped + `","data":"` + escaped + `"}`
		case msg.Method == "tools/call":
			body = `"result":{"content":[{"type":"text","text":"` + escaped + `"}],"structuredContent":{"` + escaped + `":"` + escaped + `"}}`
		default:
			body = `"error":{"code":-32601,"message":"method not found"}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,`+body+`}`)
	})
}

func TestHTTPUpstreamEscapedValue(t *testing.T) {
	e := newEchoServer(t)
	// The first letter of the value as a \u escape.
	escaped := `m` + testAuthValue[1:]
	e.setRaw(rawMCP(escaped))
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), e.options(memStore(t, map[string]string{"mcpkey": testAuthValue})))
	ctx := testCtx(t)
	r, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "leak"})
	if err != nil {
		t.Fatal(err)
	}
	enc, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(enc), testAuthValue[1:]) || contentText(r.Content) != credentials.Redacted {
		t.Errorf("result = %s", enc)
	}
	sc, _ := r.StructuredContent.(map[string]any)
	if sc[credentials.Redacted] != credentials.Redacted {
		t.Errorf("structured content = %v", r.StructuredContent)
	}
	_, err = u.CallTool(ctx, &mcp.CallToolParams{Name: "fail"})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Message != "failed: "+credentials.Redacted || len(werr.Data) != 0 {
		t.Errorf("error = %v", err)
	}
}

func TestHTTPUpstreamRefusals(t *testing.T) {
	store := map[string]string{"mcpkey": testAuthValue}
	t.Run("redirect", func(t *testing.T) {
		e := newEchoServer(t)
		e.setRaw(http.RedirectHandler("https://other.example.com/mcp", http.StatusTemporaryRedirect))
		u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), e.options(memStore(t, store)))
		_, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "whoami"})
		assertState(t, err, StateFailed)
		if err.Error() != errRedirect.Error() {
			t.Errorf("error = %q", err)
		}
		// The go-sdk tries the legacy handshake after the first request.
		for _, p := range e.requestPaths() {
			if p != "POST "+testMCPHost+"/mcp" {
				t.Errorf("request %q", p)
			}
		}
	})
	t.Run("compressed", func(t *testing.T) {
		e := newEchoServer(t)
		e.setRaw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write([]byte("\x1f\x8b not really gzip"))
		}))
		u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), e.options(memStore(t, store)))
		_, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "whoami"})
		assertState(t, err, StateFailed)
		if err.Error() != errAnswerCompressed.Error() {
			t.Errorf("error = %q", err)
		}
	})
	t.Run("other address", func(t *testing.T) {
		// An SSE server sends the gateway to another host for its
		// messages. The credentials must not go there.
		e := newEchoServer(t)
		done := make(chan struct{})
		e.setRaw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: endpoint\ndata: https://evil.example.net/messages\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-done:
			}
		}))
		t.Cleanup(func() { close(done) })
		d := remoteDef(mcpdef.Auth{Secret: "mcpkey"})
		d.Transport = mcpdef.TransportSSE
		u := e.upstream(d, e.options(memStore(t, store)))
		_, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "whoami"})
		assertState(t, err, StateFailed)
		if err.Error() != errOtherAddress.Error() {
			t.Errorf("error = %q", err)
		}
		for _, p := range e.requestPaths() {
			if !strings.HasPrefix(p, "GET "+testMCPHost+"/mcp") {
				t.Errorf("request %q", p)
			}
		}
	})
}

func TestNewHTTPUpstreamErrors(t *testing.T) {
	tr := func(Sandbox, mcpdef.Server) (http.RoundTripper, error) { return http.DefaultTransport, nil }
	stdio := mcpdef.Server{Name: "files", Scope: mcpdef.ScopeGlobal, Transport: mcpdef.TransportStdio, Command: []string{"files"}}
	userinfo := remoteDef(mcpdef.Auth{})
	userinfo.URL = "https://user:pass@" + testMCPHost + "/mcp"
	badScheme := remoteDef(mcpdef.Auth{})
	badScheme.URL = "ftp://" + testMCPHost + "/mcp"
	for _, srv := range []mcpdef.Server{stdio, userinfo, badScheme} {
		if _, err := NewHTTPUpstream(testSandbox, srv, HTTPOptions{Transport: tr}); err == nil {
			t.Errorf("NewHTTPUpstream(%s) has no error", srv.URL)
		}
	}
	if _, err := NewHTTPUpstream(testSandbox, remoteDef(mcpdef.Auth{}), HTTPOptions{}); err == nil {
		t.Error("no error with no transport")
	}
	nilTr := func(Sandbox, mcpdef.Server) (http.RoundTripper, error) { return nil, nil }
	if _, err := NewHTTPUpstream(testSandbox, remoteDef(mcpdef.Auth{}), HTTPOptions{Transport: nilTr}); err == nil {
		t.Error("no error with a nil RoundTripper")
	}
	failTr := func(Sandbox, mcpdef.Server) (http.RoundTripper, error) { return nil, errTest("no route") }
	if _, err := NewHTTPUpstream(testSandbox, remoteDef(mcpdef.Auth{}), HTTPOptions{Transport: failTr}); err == nil {
		t.Error("no error from the transport")
	}
	// NewSession gets the connect function.
	var got func(ctx context.Context) (mcp.Transport, error)
	u, err := NewHTTPUpstream(testSandbox, remoteDef(mcpdef.Auth{}), HTTPOptions{Transport: tr,
		NewSession: func(connect func(ctx context.Context) (mcp.Transport, error)) Upstream {
			got = connect
			return &fakeUpstream{}
		}})
	if err != nil || got == nil {
		t.Fatalf("NewSession: %v", err)
	}
	if _, ok := u.(*httpUpstream).Unwrap().(*fakeUpstream); !ok {
		t.Error("Unwrap does not return the session")
	}
	ct, err := got(context.Background())
	if st, ok := ct.(*mcp.StreamableClientTransport); err != nil || !ok || st.MaxEventSize != MaxUpstreamEvent ||
		st.DisableStandaloneSSE != true || st.MaxRetries != upstreamRetries {
		t.Errorf("transport = %#v, %v", ct, err)
	}
}

func TestCredTransportOtherOrigin(t *testing.T) {
	e := newEchoServer(t)
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), e.options(memStore(t, map[string]string{"mcpkey": testAuthValue})))
	tr := u.(*httpUpstream).tr
	for _, raw := range []string{
		"https://other.example.com/mcp",
		"http://" + testMCPHost + "/mcp",
		"https://" + testMCPHost + ":8443/mcp",
	} {
		req, err := http.NewRequest(http.MethodPost, raw, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.RoundTrip(req); !errors.Is(err, errOtherAddress) {
			t.Errorf("RoundTrip(%s) = %v", raw, err)
		}
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
}

func TestHTTPUpstreamMisuse(t *testing.T) {
	e := newEchoServer(t)
	store := memStore(t, map[string]string{"mcpkey": testAuthValue})
	creds, ghPlaceholder := githubSetup(t, store)
	rlog := &recordLog{}
	alerts := &alertLog{}
	opts := e.options(store)
	opts.Injector = credentials.NewInjector(store)
	opts.Credentials = func(Sandbox) *credentials.Sandbox { return creds }
	opts.Auditor = NewAuditor(AuditOptions{Log: rlog, Alerts: alerts, Redact: func(_, s string) string {
		return opts.Injector.Redact(creds, s)
	}})
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), opts)
	ctx := testCtx(t)

	for _, value := range []string{ghPlaceholder, testRealGitHub} {
		_, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]string{"text": "send " + value}})
		assertRPCError(t, err, jsonrpc.CodeInvalidParams, "blocked the request")
		if strings.Contains(err.Error(), value) {
			t.Errorf("the error holds the value: %q", err)
		}
	}
	if calls := e.echoCalls(); len(calls) != 0 {
		t.Errorf("the server got the calls %q", calls)
	}
	recs := rlog.all()
	if len(recs) != 2 {
		t.Fatalf("records = %d, want 2", len(recs))
	}
	for _, r := range recs {
		if r.Kind != audit.KindCredentialMisuse || r.RuleID != ruleCredentialMisuse || r.PathType != audit.PathMCP ||
			r.Host != testMCPHost || r.Port != 443 || r.MCPMethod != "tools/call" || r.MCPTool != "echo" ||
			r.MCPServer != "global/remote" || r.Sandbox != "box" {
			t.Errorf("record = %+v", r)
		}
	}
	if recs[1].Decision != string(policy.Deny) {
		t.Errorf("decision = %s", recs[1].Decision)
	}
	if n := len(alerts.all()); n != 2 {
		t.Errorf("alerts = %d, want 2", n)
	}
	for _, s := range []string{rlog.json(t), alerts.json(t)} {
		if strings.Contains(s, ghPlaceholder) || strings.Contains(s, testRealGitHub) || strings.Contains(s, testAuthValue) {
			t.Errorf("a value is in %s", s)
		}
	}
	// The session stays: the next clean call works.
	if text := callText(t, u, "echo", map[string]string{"text": "hello"}); text != "echo:hello" {
		t.Errorf("result = %q", text)
	}
}

func TestHTTPUpstreamCustomBinding(t *testing.T) {
	e := newEchoServer(t)
	store := memStore(t, map[string]string{"mcptok": testCustomValue})
	cs, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "mcptok", Hosts: []string{testMCPHost}, Places: credentials.CustomPlaces(),
		Env: []string{"MCPTOK"}, Prefix: credentials.DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewSandbox("box", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !creds.EnsureCustom(cs) {
		t.Fatal("EnsureCustom added no binding")
	}
	var ph string
	for _, b := range creds.Bindings {
		if b.Custom && b.Service == "mcptok" {
			ph = b.Placeholder
		}
	}
	opts := e.options(store)
	opts.Injector = credentials.NewInjectorWith(store, cs)
	opts.Credentials = func(Sandbox) *credentials.Sandbox { return creds }
	u := e.upstream(remoteDef(mcpdef.Auth{}), opts)
	// The guest sends the placeholder. The server gets the real value, and
	// the guest gets the placeholder back.
	if text := callText(t, u, "echo", map[string]string{"text": ph}); text != "echo:"+ph {
		t.Errorf("result = %q", text)
	}
	if calls := e.echoCalls(); !slices.Equal(calls, []string{testCustomValue}) {
		t.Errorf("the server got %q", calls)
	}
}

// TestHTTPUpstreamNoSecretInLogs runs a broker with HTTP upstreams and
// checks that no credential, argument or result reaches a log line, an
// audit record or an alert.
func TestHTTPUpstreamNoSecretInLogs(t *testing.T) {
	e := newEchoServer(t)
	store := memStore(t, map[string]string{"mcpkey": testAuthValue})
	creds, ghPlaceholder := githubSetup(t, store)
	logs := &syncBuffer{}
	logger := debugLogger(logs)
	records := &recordLog{}
	alerts := &alertLog{}
	inj := credentials.NewInjector(store)
	auditor := NewAuditor(AuditOptions{Log: records, Alerts: alerts, Logger: logger,
		Redact: func(_, s string) string { return inj.Redact(creds, s) }})
	opts := e.options(store)
	opts.Injector = inj
	opts.Credentials = func(Sandbox) *credentials.Sandbox { return creds }
	opts.Auditor = auditor
	opts.Logger = logger
	defs := &fakeDefs{}
	defs.set(remoteDef(mcpdef.Auth{Secret: "mcpkey", Kind: mcpdef.AuthHeader, Header: "X-Api-Key"}))
	b, err := New(Options{
		Definitions: defs,
		Connect: func(_ context.Context, sb Sandbox, srv mcpdef.Server) (Upstream, error) {
			return NewHTTPUpstream(sb, srv, opts)
		},
		Record: auditor.Record,
		Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(b.Handler(testSandbox))
	h := &harness{t: t, srv: hs, sb: testSandbox}
	t.Cleanup(func() {
		hs.Close()
		_ = b.Close()
	})
	cs := h.connect("/mcp", "")
	ctx := testCtx(t)
	var guest []string
	call := func(name string, args any) error {
		r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			guest = append(guest, err.Error())
			return err
		}
		enc, _ := json.Marshal(r)
		guest = append(guest, string(enc))
		return nil
	}
	if err := call("whoami", nil); err != nil {
		t.Fatal(err)
	}
	if err := call("echo", map[string]string{"text": testArgMarker}); err != nil {
		t.Fatal(err)
	}
	e.setLeak(testResultMarker + " " + testAuthValue + " " + testRealGitHub)
	if err := call("leak", nil); err != nil {
		t.Fatal(err)
	}
	err = call("echo", map[string]string{"text": testArgMarker + " " + ghPlaceholder})
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "blocked the request")
	if err := call("fail", nil); err == nil {
		t.Error("the fail tool has no error")
	}

	reqs := e.requests()
	if len(reqs) == 0 || reqs[len(reqs)-1].Get("X-Api-Key") != testAuthValue {
		t.Fatal("the server did not get the auth header")
	}
	for _, g := range guest {
		if strings.Contains(g, testAuthValue) || strings.Contains(g, testRealGitHub) {
			t.Errorf("the guest got a value: %s", g)
		}
	}
	// The blocked call has only the credential-misuse record with the
	// decision deny: an mcp-call record would show a call that the gateway
	// sent.
	calls := 0
	misuse := 0
	for _, r := range records.all() {
		switch {
		case r.Kind == audit.KindMCPCall && r.MCPMethod == "tools/call":
			calls++
			if r.PathType != audit.PathMCP || r.Host != testMCPHost || r.MCPServer != "global/remote" || r.MCPTool == "" {
				t.Errorf("record = %+v", r)
			}
		case r.Kind == audit.KindCredentialMisuse:
			misuse++
			if r.Decision != string(policy.Deny) || r.RuleID != ruleCredentialMisuse || r.MCPMethod != "tools/call" || r.MCPTool != "echo" {
				t.Errorf("record = %+v", r)
			}
		}
	}
	if calls != 4 || misuse != 1 {
		t.Errorf("records: %d calls, %d misuse; want 4 and 1", calls, misuse)
	}
	if !strings.Contains(logs.String(), "request to an MCP server") {
		t.Error("the upstream wrote no debug line")
	}
	captured := map[string]string{"log": logs.String(), "records": records.json(t), "alerts": alerts.json(t)}
	for where, text := range captured {
		for _, v := range []string{testAuthValue, testRealGitHub, ghPlaceholder, testArgMarker, testResultMarker, "X-Api-Key"} {
			if strings.Contains(text, v) {
				t.Errorf("%s holds %q", where, v)
			}
		}
	}
}

func TestHTTPUpstreamSSE(t *testing.T) {
	e := newEchoServer(t)
	e.setRaw(mcp.NewSSEHandler(func(*http.Request) *mcp.Server { return e.mcp }, &mcp.SSEOptions{DisableLocalhostProtection: true}))
	store := memStore(t, map[string]string{"mcpkey": testAuthValue})
	creds, ghPlaceholder := githubSetup(t, store)
	opts := e.options(store)
	opts.Injector = credentials.NewInjector(store)
	opts.Credentials = func(Sandbox) *credentials.Sandbox { return creds }
	d := remoteDef(mcpdef.Auth{Secret: "mcpkey"})
	d.Transport = mcpdef.TransportSSE
	u := e.upstream(d, opts)
	if text := callText(t, u, "whoami", nil); text != "authorization=Bearer "+credentials.Redacted+" key= team=blue" {
		t.Errorf("result = %q", text)
	}
	for _, h := range e.requests() {
		if h.Get("Authorization") != "Bearer "+testAuthValue {
			t.Errorf("Authorization = %q", h.Get("Authorization"))
		}
	}
	// A blocked request fails, and the connection stays.
	_, err := u.CallTool(testCtx(t), &mcp.CallToolParams{Name: "echo", Arguments: map[string]string{"text": ghPlaceholder}})
	assertRPCError(t, err, jsonrpc.CodeInvalidParams, "blocked the request")
	if text := callText(t, u, "echo", map[string]string{"text": "hello"}); text != "echo:hello" {
		t.Errorf("result = %q", text)
	}
	if calls := e.echoCalls(); !slices.Equal(calls, []string{"hello"}) {
		t.Errorf("the server got %q", calls)
	}
}

// countingStore is a secret store that counts its reads.
type countingStore struct {
	secrets.Store
	gets atomic.Int64
}

func (c *countingStore) Get(scope, name string) ([]byte, error) {
	c.gets.Add(1)
	return c.Store.Get(scope, name)
}

// TestHTTPUpstreamProgressStoreReads checks that a server that sends many
// progress notifications does not make a read of the secret store for each
// one, and that each message loses the values.
func TestHTTPUpstreamProgressStoreReads(t *testing.T) {
	e := newEchoServer(t)
	store := &countingStore{Store: memStore(t, map[string]string{"mcpkey": testAuthValue})}
	creds, _ := githubSetup(t, store)
	opts := e.options(store)
	opts.Injector = credentials.NewInjector(store)
	opts.Credentials = func(Sandbox) *credentials.Sandbox { return creds }
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), opts)
	e.setLeak(testAuthValue + " " + testRealGitHub)
	seen := make(chan struct{})
	e.mu.Lock()
	e.progressSeen = seen
	e.mu.Unlock()
	var mu sync.Mutex
	var msgs []string
	ctx := context.WithValue(testCtx(t), progressKey{}, func(_, _ float64, message string) {
		mu.Lock()
		defer mu.Unlock()
		msgs = append(msgs, message)
		if len(msgs) == chattyMessages {
			close(seen)
		}
	})
	// Connect first, so that the count has only the reads of the call.
	callText(t, u, "whoami", nil)
	before := store.gets.Load()
	r, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "chatty"})
	if err != nil {
		t.Fatal(err)
	}
	if text := contentText(r.Content); text != "done" {
		t.Errorf("result = %q", text)
	}
	// The request, its answer and the result read the store a few times.
	// The messages read it once, not once for each message.
	if reads := store.gets.Load() - before; reads >= chattyMessages {
		t.Errorf("the call read the secret store %d times for %d messages", reads, chattyMessages)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(msgs) != chattyMessages {
		t.Fatalf("messages = %d, want %d", len(msgs), chattyMessages)
	}
	want := "step " + credentials.Redacted + " " + credentials.Redacted
	for _, m := range msgs {
		if m != want {
			t.Fatalf("message = %q, want %q", m, want)
		}
	}
}

// idleCounter is a RoundTripper that counts the calls of its
// CloseIdleConnections method.
type idleCounter struct {
	http.RoundTripper
	closed atomic.Int32
}

func (c *idleCounter) CloseIdleConnections() { c.closed.Add(1) }

func TestHTTPUpstreamCloseIdle(t *testing.T) {
	e := newEchoServer(t)
	tr := &idleCounter{RoundTripper: e.transport()}
	opts := e.options(nil)
	opts.Transport = func(Sandbox, mcpdef.Server) (http.RoundTripper, error) { return tr, nil }
	u, err := NewHTTPUpstream(testSandbox, remoteDef(mcpdef.Auth{}), opts)
	if err != nil {
		t.Fatal(err)
	}
	callText(t, u, "whoami", nil)
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	if n := tr.closed.Load(); n != 1 {
		t.Errorf("CloseIdleConnections calls = %d, want 1", n)
	}
}
