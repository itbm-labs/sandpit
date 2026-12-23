package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/internal/mcpserve"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// mcpServeRun is a "sandpit mcp serve" that runs in the background.
type mcpServeRun struct {
	t    *testing.T
	h    *harness
	done chan int
	// stdin and stdout are the pipes of the stdio transport.
	stdin  *io.PipeWriter
	stdout *io.PipeReader
}

// startMCPServe starts "sandpit mcp serve ARGS" with pipes for stdin and
// stdout. The test must end the command: with wait, or with a signal.
func (h *harness) startMCPServe(args ...string) *mcpServeRun {
	h.t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	d := h.deps()
	d.Stdin, d.Stdout = inR, outW
	a := newApp(d)
	root := a.rootCmd()
	root.SetArgs(append([]string{"mcp", "serve"}, args...))
	r := &mcpServeRun{t: h.t, h: h, done: make(chan int, 1), stdin: inW, stdout: outR}
	go func() {
		code := a.report(root.Execute())
		_ = outW.Close()
		_ = inR.Close()
		r.done <- code
	}()
	return r
}

// wait waits for the end of the command and returns its exit code.
func (r *mcpServeRun) wait() int {
	r.t.Helper()
	select {
	case code := <-r.done:
		return code
	case <-time.After(30 * time.Second):
		r.t.Fatalf("sandpit mcp serve did not stop\nstderr: %s", r.h.errs())
	}
	return -1
}

// connect connects an MCP client to the stdio transport of the command.
func (r *mcpServeRun) connect() *mcp.ClientSession {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: r.stdout, Writer: r.stdin}, nil)
	if err != nil {
		r.t.Fatalf("connect: %v\nstderr: %s", err, r.h.errs())
	}
	return cs
}

// toolNames lists the tools of an MCP session, sorted.
func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// tokenCreates decodes the createToken requests that the fake got.
func tokenCreates(t *testing.T, srv *clienttest.Server) []api.TokenCreate {
	t.Helper()
	var out []api.TokenCreate
	for _, r := range srv.RequestsTo(http.MethodPost, "/v1/tokens") {
		var body api.TokenCreate
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatalf("decode a createToken body: %v", err)
		}
		out = append(out, body)
	}
	return out
}

// tokenDeletes returns the number of revoke requests that the fake got.
func tokenDeletes(srv *clienttest.Server) int {
	srv.Lock()
	defer srv.Unlock()
	n := 0
	for _, r := range srv.Requests {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.Path, "/v1/tokens/") {
			n++
		}
	}
	return n
}

// liveTokens returns the tokens of the fake.
func liveTokens(t *testing.T, h *harness) []api.Token {
	t.Helper()
	c, err := h.deps().NewClient(h.srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	toks, err := c.ListTokens(context.Background())
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	return toks
}

// TestMCPServeStdio makes a temporary run token with the roots, serves all
// tools of the run scope with it, and revokes it when the client closes
// stdin.
func TestMCPServeStdio(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("proj")
	h.srv.AddSandbox(api.Sandbox{Name: "sb", Agent: "shell", Mode: api.Mountless})
	r := h.startMCPServe("--root", "proj")
	cs := r.connect()
	if got, want := toolNames(t, cs), mcpserve.ToolNames(mcpserve.ScopeRun); !slices.Equal(got, want) {
		t.Errorf("tools = %v, want %v", got, want)
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "sandbox_list", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("sandbox_list: %v %+v", err, res)
	}
	creates := tokenCreates(t, h.srv)
	if len(creates) != 1 {
		t.Fatalf("%d createToken requests, want 1", len(creates))
	}
	body := creates[0]
	if body.Scope != api.TokenScope(mcpserve.ScopeRun) || body.Ephemeral == nil || !*body.Ephemeral ||
		body.ExpiresIn == nil || *body.ExpiresIn != 24*3600 || body.Roots == nil || !slices.Equal(*body.Roots, []string{filepath.Join(h.wd, "proj")}) {
		t.Errorf("createToken body = %+v, want a run token of 24 hours with the root %s", body, ws)
	}
	// The tool calls use the temporary token.
	var sawToken bool
	for _, req := range h.srv.RequestsTo(http.MethodGet, "/v1/sandboxes") {
		if strings.HasPrefix(req.Header.Get("Authorization"), "Bearer sandpit_") {
			sawToken = true
		}
	}
	if !sawToken {
		t.Error("sandbox_list did not use the temporary token")
	}
	if toks := liveTokens(t, h); len(toks) != 1 {
		t.Errorf("the daemon has %d tokens while the server runs, want 1", len(toks))
	}
	if !strings.Contains(h.errs(), "with the run scope of a temporary token") {
		t.Errorf("stderr = %q", h.errs())
	}
	_ = cs.Close()
	if code := r.wait(); code != 0 {
		t.Fatalf("exit %d, want 0\nstderr: %s", code, h.errs())
	}
	if n := tokenDeletes(h.srv); n != 1 {
		t.Errorf("%d revoke requests, want 1", n)
	}
	if toks := liveTokens(t, h); len(toks) != 0 {
		t.Errorf("the daemon has the tokens %+v after the end", toks)
	}
}

// TestMCPServeSignal stops the server at SIGTERM and revokes its token.
func TestMCPServeSignal(t *testing.T) {
	h := newHarness(t)
	r := h.startMCPServe()
	cs := r.connect()
	defer cs.Close()
	waitUntil(t, "the server listens for signals", func() bool { return h.signal(sigTerm) })
	if code := r.wait(); code != 0 {
		t.Fatalf("exit %d, want 0\nstderr: %s", code, h.errs())
	}
	if n := tokenDeletes(h.srv); n != 1 {
		t.Errorf("%d revoke requests, want 1", n)
	}
}

// TestMCPServeReadOnly makes a temporary read token with no roots, and
// serves only the tools that read.
func TestMCPServeReadOnly(t *testing.T) {
	h := newHarness(t)
	h.workspace("proj")
	r := h.startMCPServe("--read-only", "--root", "proj")
	cs := r.connect()
	if got, want := toolNames(t, cs), mcpserve.ToolNames(mcpserve.ScopeRead); !slices.Equal(got, want) {
		t.Errorf("tools = %v, want %v", got, want)
	}
	_ = cs.Close()
	if code := r.wait(); code != 0 {
		t.Fatalf("exit %d\nstderr: %s", code, h.errs())
	}
	creates := tokenCreates(t, h.srv)
	if len(creates) != 1 || creates[0].Scope != api.TokenScope(mcpserve.ScopeRead) || creates[0].Roots != nil {
		t.Errorf("createToken bodies = %+v, want one read token with no roots", creates)
	}
}

// TestMCPServeGivenToken uses a token from SANDPIT_TOKEN or --token-file
// as it is: no createToken call, the tools of the scope of the token, and
// no revoke at the end.
func TestMCPServeGivenToken(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scope api.TokenScope
		file  bool
		args  []string
		want  []string
	}{
		{"env run", api.TokenScope(mcpserve.ScopeRun), false, nil, mcpserve.ToolNames(mcpserve.ScopeRun)},
		{"env read", api.TokenScope(mcpserve.ScopeRead), false, nil, mcpserve.ToolNames(mcpserve.ScopeRead)},
		{"file run", api.TokenScope(mcpserve.ScopeRun), true, nil, mcpserve.ToolNames(mcpserve.ScopeRun)},
		{"file admin read-only", api.TokenScope(mcpserve.ScopeAdmin), true, []string{"--read-only"}, mcpserve.ToolNames(mcpserve.ScopeRead)},
		{"env run tools", api.TokenScope(mcpserve.ScopeRun), false, []string{"--tools", "sandbox_list,agent_run", "--tools", "exec_output"}, []string{"agent_run", "exec_output", "sandbox_list"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.srv.SetRequireToken(true)
			tok, value, err := h.srv.AddToken("orchestrator", tc.scope)
			if err != nil {
				t.Fatal(err)
			}
			args := tc.args
			if tc.file {
				p := filepath.Join(t.TempDir(), "token")
				if err := os.WriteFile(p, []byte(value+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--token-file", p)
				// The token file comes before the variable.
				h.env["SANDPIT_TOKEN"] = "sandpit_aaaaaaaaaaaaaaaa_" + strings.Repeat("b", 43)
			} else {
				h.env["SANDPIT_TOKEN"] = value
			}
			r := h.startMCPServe(args...)
			cs := r.connect()
			if got := toolNames(t, cs); !slices.Equal(got, tc.want) {
				t.Errorf("tools = %v, want %v", got, tc.want)
			}
			_ = cs.Close()
			if code := r.wait(); code != 0 {
				t.Fatalf("exit %d\nstderr: %s", code, h.errs())
			}
			if n := len(h.srv.RequestsTo(http.MethodPost, "/v1/tokens")); n != 0 {
				t.Errorf("the server sent %d createToken requests with a given token", n)
			}
			if n := tokenDeletes(h.srv); n != 0 {
				t.Errorf("the server revoked the given token (%d requests)", n)
			}
			if !strings.Contains(h.errs(), "the token orchestrator") {
				t.Errorf("stderr = %q, want the name of the token", h.errs())
			}
			if strings.Contains(h.errs(), value) {
				t.Error("stderr has the token value")
			}
			_ = tok
		})
	}
}

// TestMCPServeErrors checks the errors that stop the server before it
// serves. A bad argument stops it before it makes a token. An error after
// the token revokes the token.
func TestMCPServeErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		want    string
		creates int
	}{
		{"unknown tool", []string{"--tools", "sandbox_list,rm_rf"}, `unknown tool "rm_rf"`, 0},
		{"empty tools", []string{"--tools", ""}, "--tools needs one or more tool names", 0},
		{"all networks", []string{"--http", "0.0.0.0:0"}, "is not a loopback address", 0},
		{"empty host", []string{"--http", ":8765"}, "give a loopback address", 0},
		{"name", []string{"--http", "example.com:80"}, "is not a loopback address", 0},
		{"no port", []string{"--http", "127.0.0.1"}, "is not HOST:PORT", 0},
		{"arguments", []string{"extra"}, "takes no arguments", 0},
		{"empty root", []string{"--root", ""}, "--root needs a folder", 0},
		{"missing token file", []string{"--token-file", "missing"}, "read the token file", 0},
		{"tool above the scope", []string{"--read-only", "--tools", "sandbox_exec"}, "needs the run scope", 1},
		{"missing root", []string{"--root", "missing"}, "cannot use the workspace root", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			code := h.run(append([]string{"mcp", "serve"}, tc.args...)...)
			if code != 125 || !strings.Contains(h.errs(), tc.want) {
				t.Errorf("exit %d, stderr %q; want exit 125 and %q", code, h.errs(), tc.want)
			}
			if n := len(h.srv.RequestsTo(http.MethodPost, "/v1/tokens")); n != tc.creates {
				t.Errorf("%d createToken requests, want %d", n, tc.creates)
			}
			if n := tokenDeletes(h.srv); n != tc.creates {
				t.Errorf("%d revoke requests, want %d", n, tc.creates)
			}
			if toks := liveTokens(t, h); len(toks) != 0 {
				t.Errorf("the daemon keeps the tokens %+v", toks)
			}
		})
	}
}

// TestMCPServeNoToken stops with an authentication error when the daemon
// needs a token and the client has none.
func TestMCPServeNoToken(t *testing.T) {
	h := newHarness(t)
	h.srv.SetRequireToken(true)
	if code := h.run("mcp", "serve"); code != 125 || !strings.Contains(strings.ToLower(h.errs()), "token") {
		t.Errorf("exit %d, stderr %q; want exit 125 and an error about the token", code, h.errs())
	}
	if n := len(h.srv.RequestsTo(http.MethodPost, "/v1/tokens")); n != 0 {
		t.Errorf("%d createToken requests", n)
	}
}

// TestMCPServeBadTokenFile never shows the content of a bad token file.
func TestMCPServeBadTokenFile(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte("sandpit_SECRETSECRET with space\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("mcp", "serve", "--token-file", p); code != 125 {
		t.Errorf("exit %d, want 125\nstderr: %s", code, h.errs())
	}
	if strings.Contains(h.errs(), "SECRET") {
		t.Errorf("stderr has the content of the token file: %s", h.errs())
	}
}

var (
	mcpURLRe    = regexp.MustCompile(`http://(127\.0\.0\.1:[0-9]+)/mcp`)
	mcpBearerRe = regexp.MustCompile(`Bearer token \(send [^)]*\): (\S+)`)
)

// bearerTransport adds an Authorization header to each request.
type bearerRoundTripper struct{ token string }

func (b bearerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// connectHTTP connects an MCP client to the HTTP transport.
func connectHTTP(endpoint, token string) (*mcp.ClientSession, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: bearerRoundTripper{token}},
		MaxRetries: -1,
	}, nil)
}

// httpStatus sends a tools/list request with the headers and returns the
// status.
func httpStatus(t *testing.T, endpoint string, header http.Header) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestMCPServeHTTP serves Streamable HTTP on a loopback port with a new
// random bearer token, and stops at SIGTERM.
func TestMCPServeHTTP(t *testing.T) {
	h := newHarness(t)
	r := h.startMCPServe("--http", "127.0.0.1:0", "--tools", "sandbox_list,sandbox_get", "-q")
	var addr, bearer string
	waitUntil(t, "the server writes its address and token", func() bool {
		m, b := mcpURLRe.FindStringSubmatch(h.errs()), mcpBearerRe.FindStringSubmatch(h.errs())
		if m == nil || b == nil {
			return false
		}
		addr, bearer = m[1], b[1]
		return true
	})
	endpoint := "http://" + addr + mcpserve.HTTPPath
	if !strings.HasPrefix(bearer, "mcpserve_") {
		t.Errorf("bearer token %q", bearer)
	}
	if strings.Count(h.errs(), bearer) != 1 {
		t.Errorf("stderr has the bearer token %d times, want 1", strings.Count(h.errs(), bearer))
	}
	if got := httpStatus(t, endpoint, nil); got != http.StatusUnauthorized {
		t.Errorf("no token: status %d, want 401", got)
	}
	if got := httpStatus(t, endpoint, http.Header{"Authorization": {"Bearer wrong"}}); got != http.StatusUnauthorized {
		t.Errorf("wrong token: status %d, want 401", got)
	}
	if got := httpStatus(t, endpoint, http.Header{"Authorization": {"Bearer " + bearer}, "Origin": {"http://evil.example"}}); got != http.StatusForbidden {
		t.Errorf("other origin: status %d, want 403", got)
	}
	cs, err := connectHTTP(endpoint, bearer)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if got := toolNames(t, cs); !slices.Equal(got, []string{"sandbox_get", "sandbox_list"}) {
		t.Errorf("tools = %v", got)
	}
	_ = cs.Close()
	waitUntil(t, "the server listens for signals", func() bool { return h.signal(sigTerm) })
	if code := r.wait(); code != 0 {
		t.Fatalf("exit %d, want 0\nstderr: %s", code, h.errs())
	}
	if n := tokenDeletes(h.srv); n != 1 {
		t.Errorf("%d revoke requests, want 1", n)
	}
	if _, err := connectHTTP(endpoint, bearer); err == nil {
		t.Error("the server still serves after the signal")
	}
}

// TestMCPServeHTTPTokenFile uses the token of --token-file as the bearer
// token of the HTTP transport, and does not write a token.
func TestMCPServeHTTPTokenFile(t *testing.T) {
	h := newHarness(t)
	_, value, err := h.srv.AddToken("orchestrator", api.TokenScope(mcpserve.ScopeRun))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	r := h.startMCPServe("--http", "localhost:0", "--token-file", p)
	var addr string
	waitUntil(t, "the server writes its address", func() bool {
		m := mcpURLRe.FindStringSubmatch(h.errs())
		if m != nil {
			addr = m[1]
		}
		return m != nil
	})
	if strings.Contains(h.errs(), value) || mcpBearerRe.MatchString(h.errs()) {
		t.Errorf("stderr has a token: %s", h.errs())
	}
	endpoint := "http://" + addr + mcpserve.HTTPPath
	if got := httpStatus(t, endpoint, http.Header{"Authorization": {"Bearer mcpserve_" + strings.Repeat("x", 43)}}); got != http.StatusUnauthorized {
		t.Errorf("another token: status %d, want 401", got)
	}
	cs, err := connectHTTP(endpoint, value)
	if err != nil {
		t.Fatalf("connect with the token of the file: %v", err)
	}
	if got, want := toolNames(t, cs), mcpserve.ToolNames(mcpserve.ScopeRun); !slices.Equal(got, want) {
		t.Errorf("tools = %v, want %v", got, want)
	}
	_ = cs.Close()
	waitUntil(t, "the server listens for signals", func() bool { return h.signal(sigTerm) })
	if code := r.wait(); code != 0 {
		t.Fatalf("exit %d\nstderr: %s", code, h.errs())
	}
	if n := len(h.srv.RequestsTo(http.MethodPost, "/v1/tokens")) + tokenDeletes(h.srv); n != 0 {
		t.Errorf("the server made or revoked tokens (%d requests)", n)
	}
}

// TestMCPHelpListsTools lists the tools of each scope in the help.
func TestMCPHelpListsTools(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "mcp", "serve", "--help")
	for _, name := range mcpserve.ToolNames(mcpserve.ScopeRun) {
		if !strings.Contains(h.out(), name) {
			t.Errorf("the help does not name the tool %s", name)
		}
	}
	if strings.Contains(strings.ToLower(h.out()), "phase") {
		t.Errorf("the help names a phase:\n%s", h.out())
	}
}
