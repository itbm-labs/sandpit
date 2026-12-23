//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/internal/mcpserve"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of "sandpit mcp serve": an MCP client on the host (the go-sdk)
// gives work to sandboxes through the tools of the server.

// serveTokenRE is the name of a temporary token of mcp serve.
var serveTokenRE = regexp.MustCompile(`^mcp-serve-[0-9a-f]{8}$`)

// serveProc is a running "sandpit mcp serve".
type serveProc struct {
	mu     sync.Mutex
	stderr strings.Builder
}

func (p *serveProc) errText() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stderr.String()
}

// serveStdio starts "sandpit mcp serve ARGS..." with the stdio transport of
// the go-sdk, and returns the client session. The cleanup closes the
// session, which stops the server.
func (d *Daemon) serveStdio(t *testing.T, args ...string) (*mcp.ClientSession, *serveProc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := d.Command(ctx, append([]string{"mcp", "serve"}, args...)...)
	p := &serveProc{}
	cmd.Stderr = lockedWriter{mu: &p.mu, b: &p.stderr}
	cmd.WaitDelay = 10 * time.Second
	c := mcp.NewClient(&mcp.Implementation{Name: "e2e-orchestrator", Version: "1"}, nil)
	cctx, ccancel := context.WithTimeout(ctx, time.Minute)
	defer ccancel()
	cs, err := c.Connect(cctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: 10 * time.Second}, nil)
	if err != nil {
		t.Fatalf("start mcp serve %v: %v\n%s", args, err, p.errText())
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, p
}

// serveTools returns the tool names of the server, in order.
func serveTools(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var names []string
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("list the tools: %v", err)
		}
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// callServe calls a tool of the server and decodes its structured result
// into out (when out is not nil). A tool error fails the test.
func callServe(t *testing.T, cs *mcp.ClientSession, name string, args any, out any) {
	t.Helper()
	res, err := callServeErr(cs, name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if out != nil {
		raw, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("read the result of %s: %v\n%s", name, err, raw)
		}
	}
}

// callServeErr calls a tool of the server. A result with isError gives an
// error with the text of the result.
func callServeErr(cs *mcp.ClientSession, name string, args any) (*mcp.CallToolResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, err
	}
	if res.IsError {
		var parts []string
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				parts = append(parts, tc.Text)
			}
		}
		return res, fmt.Errorf("tool error: %s", strings.Join(parts, " "))
	}
	return res, nil
}

// serveTokens returns the temporary tokens of mcp serve.
func (d *Daemon) serveTokens(t testing.TB) []api.Token {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	list, err := d.Client().ListTokens(ctx)
	if err != nil {
		t.Fatalf("list the tokens: %v", err)
	}
	var out []api.Token
	for _, tk := range list {
		if strings.HasPrefix(tk.Name, "mcp-serve-") {
			out = append(out, tk)
		}
	}
	return out
}

// TestMCPServe checks "sandpit mcp serve" on stdin and stdout with a go-sdk
// client: the tools of the run scope, a sandbox that the client makes,
// uses and removes, a restart of the daemon while the server runs, the
// temporary token, and --read-only.
func TestMCPServe(t *testing.T) {
	if strings.HasPrefix(Template(), "oci-layout:") || strings.HasPrefix(Template(), "docker-archive:") {
		t.Skipf("sandbox_create takes only a registry reference, and the test template is %s", Template())
	}
	d := NewDaemon(t)
	d.PullTemplate(t)
	cs, proc := d.serveStdio(t)

	if got, want := serveTools(t, cs), mcpserve.ToolNames(mcpserve.ScopeRun); !slices.Equal(got, want) {
		t.Errorf("the tools of mcp serve are %v, want %v", got, want)
	}
	if !strings.Contains(proc.errText(), "MCP tools on stdin and stdout, with the run scope of a temporary token.") {
		t.Errorf("mcp serve does not tell how it serves:\n%s", proc.errText())
	}
	toks := d.serveTokens(t)
	if len(toks) != 1 || !serveTokenRE.MatchString(toks[0].Name) || toks[0].Scope != api.TokenScopeRun ||
		toks[0].Ephemeral == nil || !*toks[0].Ephemeral {
		t.Fatalf("the temporary tokens of mcp serve: %+v", toks)
	}
	first := toks[0].Id

	name := UniqueName("orch")
	d.CleanupSandbox(t, name)
	t.Run("create", func(t *testing.T) {
		var out struct {
			Name  string `json:"name"`
			State string `json:"state"`
			Mode  string `json:"mode"`
		}
		callServe(t, cs, "sandbox_create", map[string]any{
			"agent": "shell", "name": name, "template": Template(),
		}, &out)
		if out.Name != name || out.State != "running" || out.Mode != "mountless" {
			t.Errorf("sandbox_create = %+v", out)
		}
		sb := d.Inspect(t, name)
		if sb.Labels == nil || (*sb.Labels)[mcpserve.CreatedLabel] != "1" {
			t.Errorf("the labels of the new sandbox: %v", sb.Labels)
		}
	})

	t.Run("exec", func(t *testing.T) {
		var out struct {
			ExitCode *int   `json:"exit_code"`
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
		}
		callServe(t, cs, "sandbox_exec", map[string]any{
			"name": name, "argv": []string{"sh", "-c", "echo hello; echo oops >&2; exit 3"},
		}, &out)
		if out.ExitCode == nil || *out.ExitCode != 3 || out.Stdout != "hello\n" || out.Stderr != "oops\n" {
			t.Errorf("sandbox_exec = %+v", out)
		}
	})

	t.Run("files", func(t *testing.T) {
		var w struct {
			Bytes int `json:"bytes"`
		}
		callServe(t, cs, "file_write", map[string]any{
			"name": name, "path": "/tmp/mcp-e2e/note.txt", "content": "from the orchestrator\n", "parents": true,
		}, &w)
		if w.Bytes != len("from the orchestrator\n") {
			t.Errorf("file_write wrote %d bytes", w.Bytes)
		}
		var r struct {
			Content string `json:"content"`
			Size    int64  `json:"size"`
		}
		callServe(t, cs, "file_read", map[string]any{"name": name, "path": "/tmp/mcp-e2e/note.txt"}, &r)
		if r.Content != "from the orchestrator\n" {
			t.Errorf("file_read = %+v", r)
		}
		if got := d.Sh(t, name, "cat /tmp/mcp-e2e/note.txt"); got != "from the orchestrator\n" {
			t.Errorf("the file in the sandbox has %q", got)
		}
	})

	t.Run("daemon restart", func(t *testing.T) {
		// The daemon keeps the temporary token in memory only. After a
		// restart it refuses the token, and the server makes a new token
		// at once and sends the request again.
		d.Restart(t)
		var out struct {
			Sandboxes []struct {
				Name string `json:"name"`
			} `json:"sandboxes"`
		}
		callServe(t, cs, "sandbox_list", map[string]any{}, &out)
		if !slices.ContainsFunc(out.Sandboxes, func(s struct {
			Name string `json:"name"`
		}) bool {
			return s.Name == name
		}) {
			t.Errorf("sandbox_list after the restart = %+v", out)
		}
		toks := d.serveTokens(t)
		if len(toks) != 1 || toks[0].Id == first || !serveTokenRE.MatchString(toks[0].Name) {
			t.Errorf("the temporary tokens after the restart: %+v", toks)
		}
		if strings.Contains(proc.errText(), "Bearer") {
			t.Errorf("the stderr of mcp serve shows a token:\n%s", proc.errText())
		}
	})

	t.Run("remove", func(t *testing.T) {
		callServe(t, cs, "sandbox_remove", map[string]any{"name": name, "force": true}, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := d.Client().GetSandbox(ctx, name); err == nil {
			t.Errorf("the sandbox %s is still there after sandbox_remove", name)
		}
	})

	t.Run("stop revokes the token", func(t *testing.T) {
		if err := cs.Close(); err != nil {
			t.Logf("close the session: %v", err)
		}
		Poll(t, time.Minute, "mcp serve revokes its temporary token", func() error {
			if toks := d.serveTokens(t); len(toks) > 0 {
				return fmt.Errorf("%d temporary tokens", len(toks))
			}
			return nil
		})
	})

	t.Run("read-only", func(t *testing.T) {
		ro, _ := d.serveStdio(t, "--read-only")
		if got, want := serveTools(t, ro), mcpserve.ToolNames(mcpserve.ScopeRead); !slices.Equal(got, want) {
			t.Errorf("the tools of mcp serve --read-only are %v, want %v", got, want)
		}
		if toks := d.serveTokens(t); len(toks) != 1 || toks[0].Scope != api.TokenScopeRead {
			t.Errorf("the temporary token of --read-only: %+v", toks)
		}
		callServe(t, ro, "sandbox_list", map[string]any{}, nil)
		if _, err := callServeErr(ro, "sandbox_create", map[string]any{"agent": "shell"}); err == nil {
			t.Errorf("sandbox_create works with --read-only")
		}
	})
}

// serveHTTP starts "sandpit mcp serve --http 127.0.0.1:0 ARGS..." and
// returns the URL of the server and the bearer token from stderr.
func (d *Daemon) serveHTTP(t *testing.T, args ...string) (url, token string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := d.Command(ctx, append([]string{"mcp", "serve", "--http", "127.0.0.1:0"}, args...)...)
	cmd.WaitDelay = 10 * time.Second
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	addrRE := regexp.MustCompile(`at (http://127\.0\.0\.1:\d+/mcp),`)
	tokenRE := regexp.MustCompile(`Bearer token \(send "Authorization: Bearer TOKEN" with each request\): (\S+)$`)
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	timeout := time.After(time.Minute)
	for url == "" || token == "" {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("mcp serve --http stopped before it gave the address and the token")
			}
			if m := addrRE.FindStringSubmatch(line); m != nil {
				url = m[1]
			}
			if m := tokenRE.FindStringSubmatch(line); m != nil {
				token = m[1]
			}
		case <-timeout:
			t.Fatalf("mcp serve --http gave no address and token in a minute")
		}
	}
	// Read the rest of stderr, so that the server never blocks on it.
	go func() {
		for range lines {
		}
	}()
	return url, token
}

// bearerTransport adds a bearer token to each request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// rawServe sends one initialize request to the HTTP server and returns the
// status.
func rawServe(t *testing.T, url string, header map[string]string) int {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"e2e","version":"1"}}}`
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("send a request to mcp serve: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode
}

// TestMCPServeHTTP checks "sandpit mcp serve --http": the bearer token, the
// Origin check, the tools for a client with the token, a restart of the
// daemon while a client is connected, and --read-only.
func TestMCPServeHTTP(t *testing.T) {
	d := NewDaemon(t)
	url, token := d.serveHTTP(t)
	if len(token) < 32 {
		t.Fatalf("the bearer token has %d characters", len(token))
	}

	t.Run("token", func(t *testing.T) {
		if got := rawServe(t, url, nil); got != http.StatusUnauthorized {
			t.Errorf("a request with no token: HTTP %d, want 401", got)
		}
		if got := rawServe(t, url, map[string]string{"Authorization": "Bearer " + strings.Repeat("x", len(token))}); got != http.StatusUnauthorized {
			t.Errorf("a request with a bad token: HTTP %d, want 401", got)
		}
		if got := rawServe(t, url, map[string]string{"Authorization": "Bearer " + token, "Origin": "https://example.com"}); got != http.StatusForbidden {
			t.Errorf("a request from another origin: HTTP %d, want 403", got)
		}
		if got := rawServe(t, url, map[string]string{"Authorization": "Bearer " + token}); got != http.StatusOK {
			t.Errorf("a request with the token: HTTP %d, want 200", got)
		}
	})

	t.Run("client", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		c := mcp.NewClient(&mcp.Implementation{Name: "e2e-orchestrator", Version: "1"}, nil)
		cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   url,
			HTTPClient: &http.Client{Transport: bearerTransport{token: token}},
			MaxRetries: -1,
		}, nil)
		if err != nil {
			t.Fatalf("connect to mcp serve --http: %v", err)
		}
		defer cs.Close()
		if got, want := serveTools(t, cs), mcpserve.ToolNames(mcpserve.ScopeRun); !slices.Equal(got, want) {
			t.Errorf("the tools of mcp serve --http are %v, want %v", got, want)
		}
		var out struct {
			Decision string `json:"decision"`
		}
		callServe(t, cs, "policy_check", map[string]any{"host": "example.com", "port": 443}, &out)
		if out.Decision == "" {
			t.Errorf("policy_check gave no decision")
		}

		// After a restart the daemon refuses the old temporary token. The
		// server makes a new token, and the session of the client stays.
		before := d.serveTokens(t)
		d.Restart(t)
		callServe(t, cs, "sandbox_list", map[string]any{}, nil)
		after := d.serveTokens(t)
		if len(before) != 1 || len(after) != 1 || after[0].Id == before[0].Id {
			t.Errorf("the temporary tokens before the restart %+v, after the restart %+v", before, after)
		}
	})

	t.Run("read-only", func(t *testing.T) {
		roURL, roToken := d.serveHTTP(t, "--read-only")
		if roToken == token {
			t.Fatalf("two servers have the same bearer token")
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		c := mcp.NewClient(&mcp.Implementation{Name: "e2e-orchestrator", Version: "1"}, nil)
		cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   roURL,
			HTTPClient: &http.Client{Transport: bearerTransport{token: roToken}},
			MaxRetries: -1,
		}, nil)
		if err != nil {
			t.Fatalf("connect to mcp serve --http --read-only: %v", err)
		}
		defer cs.Close()
		if got, want := serveTools(t, cs), mcpserve.ToolNames(mcpserve.ScopeRead); !slices.Equal(got, want) {
			t.Errorf("the tools of mcp serve --http --read-only are %v, want %v", got, want)
		}
		// The token of one server does not work on another server.
		if got := rawServe(t, roURL, map[string]string{"Authorization": "Bearer " + token}); got != http.StatusUnauthorized {
			t.Errorf("the token of another server: HTTP %d, want 401", got)
		}
	})
}
