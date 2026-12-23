package mcpserve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// httpToken is the bearer token of the HTTP tests.
const httpToken = "mcpserve_test-token-0123456789"

// httpServer is a server on the HTTP transport against a fake daemon.
type httpServer struct {
	t      *testing.T
	fake   *clienttest.Server
	srv    *Server
	url    string // the URL of the MCP endpoint
	host   string // HOST:PORT of the listener
	cancel context.CancelFunc
	served chan error
}

// newHTTPServer serves opts over HTTP on a loopback port. An empty scope
// is run.
func newHTTPServer(t *testing.T, opts Options) *httpServer {
	t.Helper()
	fake := clienttest.New(t)
	fake.Lock()
	fake.ExecFunc = testExec
	fake.Unlock()
	opts.Client = newClient(t, fake)
	if opts.Scope == "" {
		opts.Scope = ScopeRun
	}
	srv, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.killGrace = 100 * time.Millisecond
	ln, err := ListenLoopback("127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenLoopback: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	hs := &httpServer{t: t, fake: fake, srv: srv, host: ln.Addr().String(), cancel: cancel, served: make(chan error, 1)}
	hs.url = "http://" + hs.host + HTTPPath
	go func() { hs.served <- srv.ServeHTTPListener(ctx, ln, httpToken) }()
	t.Cleanup(func() {
		cancel()
		<-hs.served
	})
	return hs
}

// toolsList is a JSON-RPC request that lists the tools.
const toolsList = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`

// post sends a JSON-RPC request with the headers, and returns the status
// and the body. A header "Host" sets the Host of the request.
func (hs *httpServer) post(path string, headers map[string][]string) (int, string, http.Header) {
	hs.t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://"+hs.host+path, strings.NewReader(toolsList))
	if err != nil {
		hs.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, vs := range headers {
		if k == "Host" {
			req.Host = vs[0]
			continue
		}
		req.Header.Del(k)
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		hs.t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(b), resp.Header
}

// authHeader is the Authorization header with the token of the tests.
var authHeader = map[string][]string{"Authorization": {"Bearer " + httpToken}}

// with returns authHeader and more headers.
func with(more map[string][]string) map[string][]string {
	out := map[string][]string{"Authorization": {"Bearer " + httpToken}}
	for k, v := range more {
		out[k] = v
	}
	return out
}

// TestHTTPAuthentication needs the bearer token of the server.
func TestHTTPAuthentication(t *testing.T) {
	hs := newHTTPServer(t, Options{})
	cases := []struct {
		name    string
		headers map[string][]string
		want    int
	}{
		{"no token", nil, http.StatusUnauthorized},
		{"wrong token", map[string][]string{"Authorization": {"Bearer " + httpToken + "x"}}, http.StatusUnauthorized},
		{"prefix of the token", map[string][]string{"Authorization": {"Bearer " + httpToken[:20]}}, http.StatusUnauthorized},
		{"basic", map[string][]string{"Authorization": {"Basic " + httpToken}}, http.StatusUnauthorized},
		{"two headers", map[string][]string{"Authorization": {"Bearer " + httpToken, "Bearer " + httpToken}}, http.StatusUnauthorized},
		{"empty", map[string][]string{"Authorization": {"Bearer "}}, http.StatusUnauthorized},
		{"good", authHeader, http.StatusOK},
		{"lower case scheme", map[string][]string{"Authorization": {"bearer  " + httpToken}}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body, h := hs.post(HTTPPath, tc.headers)
			if status != tc.want {
				t.Fatalf("status %d (%s), want %d", status, body, tc.want)
			}
			if status == http.StatusUnauthorized {
				if got := h.Get("WWW-Authenticate"); got != `Bearer realm="sandpit-mcp"` {
					t.Errorf("WWW-Authenticate = %q", got)
				}
				if strings.Contains(body, httpToken[:20]) {
					t.Errorf("the answer has the token: %s", body)
				}
			}
			if status == http.StatusOK && !strings.Contains(body, "sandbox_list") {
				t.Errorf("the answer has no tool list: %s", body)
			}
		})
	}
	// A request to another path needs the token too.
	if status, _, _ := hs.post("/other", nil); status != http.StatusUnauthorized {
		t.Errorf("another path with no token: status %d, want 401", status)
	}
	if status, _, _ := hs.post("/other", authHeader); status != http.StatusNotFound {
		t.Errorf("another path: status %d, want 404", status)
	}
}

// TestHTTPOriginAndHost refuses requests from a web page of another
// origin, and requests with a Host that is not a loopback address.
func TestHTTPOriginAndHost(t *testing.T) {
	hs := newHTTPServer(t, Options{})
	_, port, _ := net.SplitHostPort(hs.host)
	cases := []struct {
		name    string
		headers map[string][]string
		want    int
	}{
		{"same origin", with(map[string][]string{"Origin": {"http://" + hs.host}}), http.StatusOK},
		{"localhost", with(map[string][]string{"Host": {"localhost:" + port}, "Origin": {"http://localhost:" + port}}), http.StatusOK},
		{"fetch same origin", with(map[string][]string{"Sec-Fetch-Site": {"same-origin"}}), http.StatusOK},
		{"other origin", with(map[string][]string{"Origin": {"http://evil.example"}}), http.StatusForbidden},
		{"other port", with(map[string][]string{"Origin": {"http://127.0.0.1:1"}}), http.StatusForbidden},
		{"https origin", with(map[string][]string{"Origin": {"https://" + hs.host}}), http.StatusForbidden},
		{"null origin", with(map[string][]string{"Origin": {"null"}}), http.StatusForbidden},
		{"two origins", with(map[string][]string{"Origin": {"http://" + hs.host, "http://" + hs.host}}), http.StatusForbidden},
		{"origin with a path", with(map[string][]string{"Origin": {"http://" + hs.host + "/x"}}), http.StatusForbidden},
		{"origin with a query", with(map[string][]string{"Origin": {"http://" + hs.host + "?"}}), http.StatusForbidden},
		{"origin with a fragment", with(map[string][]string{"Origin": {"http://" + hs.host + "#"}}), http.StatusForbidden},
		{"origin with a user", with(map[string][]string{"Origin": {"http://u@" + hs.host}}), http.StatusForbidden},
		{"cross site", with(map[string][]string{"Sec-Fetch-Site": {"cross-site"}}), http.StatusForbidden},
		{"same site", with(map[string][]string{"Sec-Fetch-Site": {"same-site"}}), http.StatusForbidden},
		{"rebinding", with(map[string][]string{"Host": {"evil.example:" + port}}), http.StatusForbidden},
		{"rebinding with origin", with(map[string][]string{"Host": {"evil.example:" + port}, "Origin": {"http://evil.example:" + port}}), http.StatusForbidden},
		{"other address", with(map[string][]string{"Host": {"192.168.1.1:" + port}}), http.StatusForbidden},
		// The Origin and Host checks come before the token check.
		{"other origin no token", map[string][]string{"Origin": {"http://evil.example"}}, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if status, body, _ := hs.post(HTTPPath, tc.headers); status != tc.want {
				t.Errorf("status %d (%s), want %d", status, body, tc.want)
			}
		})
	}
}

// headerTransport adds the bearer token to each request.
type headerTransport struct{ token string }

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+h.token)
	return http.DefaultTransport.RoundTrip(r)
}

// connectHTTP connects an MCP client to the server over HTTP.
func (hs *httpServer) connect(token string) (*mcp.ClientSession, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   hs.url,
		HTTPClient: &http.Client{Transport: headerTransport{token}},
		MaxRetries: -1,
	}, nil)
}

// TestHTTPClient uses the server with an MCP client: the tools of the
// scope, a tool call, and a background command across requests.
func TestHTTPClient(t *testing.T) {
	hs := newHTTPServer(t, Options{Tools: []string{"sandbox_list", "sandbox_exec", "exec_output", "exec_kill"}})
	hs.fake.AddSandbox(api.Sandbox{Name: "sb", Agent: "shell", Mode: api.Mountless})
	if _, err := hs.connect("wrong-token-0123456789"); err == nil {
		t.Fatal("a client with a wrong token connected")
	}
	cs, err := hs.connect(httpToken)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer cs.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if want := []string{"exec_kill", "exec_output", "sandbox_exec", "sandbox_list"}; !slices.Equal(names, want) {
		t.Errorf("tools = %v, want %v", names, want)
	}
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("call %s: %v", name, err)
		}
		if res.IsError {
			t.Fatalf("call %s: %s", name, resultText(res))
		}
		return res
	}
	if got := resultText(call("sandbox_list", map[string]any{})); !strings.Contains(got, `"sb"`) && !strings.Contains(got, "sb") {
		t.Errorf("sandbox_list = %s", got)
	}
	// A background command stays in the server between requests.
	er := call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"bg"}, "background": true})
	m, _ := er.StructuredContent.(map[string]any)
	id, _ := m["exec_id"].(string)
	if id == "" {
		t.Fatalf("sandbox_exec gave no exec ID: %v", er.StructuredContent)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		out := call("exec_output", map[string]any{"exec_id": id})
		if strings.Contains(resultText(out), "first") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exec_output = %s, want the output of the command", resultText(out))
		}
		time.Sleep(20 * time.Millisecond)
	}
	call("exec_kill", map[string]any{"exec_id": id})
}

// TestHTTPScope serves only the tools of the scope.
func TestHTTPScope(t *testing.T) {
	hs := newHTTPServer(t, Options{Scope: ScopeRead})
	cs, err := hs.connect(httpToken)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, readTools) {
		t.Errorf("tools = %v, want %v", names, readTools)
	}
}

// TestHTTPCancel stops the server and its commands when the context ends.
func TestHTTPCancel(t *testing.T) {
	hs := newHTTPServer(t, Options{})
	hs.fake.AddSandbox(api.Sandbox{Name: "sb", Agent: "shell", Mode: api.Mountless})
	cs, err := hs.connect(httpToken)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "sandbox_exec",
		Arguments: map[string]any{"name": "sb", "argv": []string{"block"}, "background": true}})
	if err != nil || res.IsError {
		t.Fatalf("sandbox_exec: %v %v", err, res)
	}
	hs.cancel()
	select {
	case err := <-hs.served:
		hs.served <- err // for the cleanup
		if !errors.Is(err, context.Canceled) {
			t.Errorf("ServeHTTPListener = %v, want context.Canceled", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("ServeHTTPListener did not return")
	}
	hs.fake.Lock()
	var sigs []string
	for _, x := range hs.fake.Execs {
		sigs = append(sigs, x.Signals...)
	}
	hs.fake.Unlock()
	if !slices.Contains(sigs, "SIGKILL") && !slices.Contains(sigs, "SIGTERM") {
		t.Errorf("the command got the signals %v, want a kill", sigs)
	}
	if _, err := net.DialTimeout("tcp", hs.host, time.Second); err == nil {
		t.Error("the listener is still open")
	}
}

// TestHTTPLoopbackOnly refuses a listener that is not on a loopback
// address, and a short token.
func TestHTTPLoopbackOnly(t *testing.T) {
	srv, err := New(Options{Client: newClient(t, clienttest.New(t)), Scope: ScopeRun})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Skipf("listen on all networks: %v", err)
	}
	defer ln.Close()
	if err := srv.ServeHTTPListener(context.Background(), ln, httpToken); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Errorf("ServeHTTPListener on %s = %v, want an error about loopback", ln.Addr(), err)
	}
	if err := srv.ServeHTTPListener(context.Background(), nil, httpToken); err == nil {
		t.Error("ServeHTTPListener with no listener did not fail")
	}
	lo, err := ListenLoopback("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lo.Close()
	for _, tok := range []string{"", "short", "has space in the token", strings.Repeat("a", maxBearer+1)} {
		if err := srv.ServeHTTPListener(context.Background(), lo, tok); err == nil || strings.Contains(err.Error(), tok) && tok != "" {
			t.Errorf("ServeHTTPListener with the token %q = %v, want a clean error", tok, err)
		}
	}
}

func TestListenLoopback(t *testing.T) {
	bad := []string{
		"", ":8080", ":0", "0.0.0.0:0", "[::]:0", "192.168.1.1:0", "example.com:0",
		"127.0.0.1", "127.0.0.1:65536", "127.0.0.1:-1", "127.0.0.1:08080", "127.0.0.1:http",
		"[fe80::1%lo]:0", "[::ffff:192.168.1.1]:0", "localhost.example.com:0",
	}
	for _, addr := range bad {
		if ln, err := ListenLoopback(addr); err == nil {
			ln.Close()
			t.Errorf("ListenLoopback(%q) did not fail", addr)
		}
	}
	good := []string{"127.0.0.1:0", "localhost:0", "LOCALHOST:0", "[::ffff:127.0.0.1]:0"}
	if runtime.GOOS == "linux" {
		// Only Linux has all of 127.0.0.0/8 on the loopback interface.
		good = append(good, "127.0.0.2:0")
	}
	for _, addr := range good {
		ln, err := ListenLoopback(addr)
		if err != nil {
			t.Errorf("ListenLoopback(%q) = %v", addr, err)
			continue
		}
		if !loopbackAddr(ln.Addr()) {
			t.Errorf("ListenLoopback(%q) listens on %s", addr, ln.Addr())
		}
		ln.Close()
	}
	// The host may have no IPv6: check the address only.
	if got, err := loopbackListenAddr("[::1]:0"); err != nil || got != "[::1]:0" {
		t.Errorf("loopbackListenAddr([::1]:0) = %q, %v", got, err)
	}
}

func TestLoopbackHost(t *testing.T) {
	good := []string{"127.0.0.1", "127.0.0.1:80", "localhost", "LocalHost:8765", "[::1]", "[::1]:8765", "127.1.2.3:1"}
	bad := []string{"", "::1", "evil.example", "evil.example:80", "127.0.0.1:", "127.0.0.1:99999",
		"[fe80::1%25lo]:80", "localhost.evil.example", "0.0.0.0:80", "[::]:80", "127.0.0.1:80:80", "127.0.0.1:+80"}
	for _, h := range good {
		if !loopbackHost(h) {
			t.Errorf("loopbackHost(%q) = false", h)
		}
	}
	for _, h := range bad {
		if loopbackHost(h) {
			t.Errorf("loopbackHost(%q) = true", h)
		}
	}
}

// FuzzHTTPGuard checks that the guard accepts a request only with a
// loopback Host and with the exact token, and never panics.
func FuzzHTTPGuard(f *testing.F) {
	f.Add("127.0.0.1:8765", "", "", "Bearer "+httpToken)
	f.Add("localhost:1", "http://localhost:1", "same-origin", "bearer "+httpToken)
	f.Add("evil.example", "http://evil.example", "cross-site", "Bearer "+httpToken)
	f.Add("[::1]:80", "null", "none", "Bearer x")
	f.Add("127.0.0.1", "http://127.0.0.1", "", "Bearer  "+httpToken+" ")
	f.Add("127.0.0.1", "http://127.0.0.1?", "", "Bearer "+httpToken)
	f.Add("127.0.0.1:80", "http://127.0.0.1:80#", "none", "Bearer "+httpToken)
	g := newHTTPGuard(httpToken)
	f.Fuzz(func(t *testing.T, host, origin, site, auth string) {
		r := &http.Request{Host: host, Header: http.Header{}}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		status, msg := g.check(r)
		if status == 0 {
			if msg != "" {
				t.Fatalf("an accepted request has the message %q", msg)
			}
			if tok, ok := bearerValue(auth); !ok || tok != httpToken {
				t.Fatalf("the guard accepted the Authorization header %q", auth)
			}
			if !loopbackHost(host) {
				t.Fatalf("the guard accepted the Host %q", host)
			}
			h := host
			if hh, _, err := net.SplitHostPort(host); err == nil {
				h = hh
			}
			h = strings.Trim(h, "[]")
			if !strings.EqualFold(h, "localhost") {
				if ip, err := netip.ParseAddr(h); err != nil || !ip.Unmap().IsLoopback() {
					t.Fatalf("the guard accepted the Host %q", host)
				}
			}
			if origin != "" && !strings.EqualFold(origin, "http://"+host) {
				t.Fatalf("the guard accepted the Origin %q for the Host %q", origin, host)
			}
			return
		}
		if status != http.StatusForbidden && status != http.StatusUnauthorized {
			t.Fatalf("status %d", status)
		}
		for _, part := range []string{host, origin, auth} {
			if len(part) >= 8 && strings.Contains(msg, part) {
				t.Fatalf("the message %q has a header value", msg)
			}
		}
	})
}

// FuzzLoopbackListenAddr checks that ListenLoopback listens only on a
// loopback address.
func FuzzLoopbackListenAddr(f *testing.F) {
	for _, s := range []string{"127.0.0.1:0", "localhost:8765", "[::1]:0", ":0", "0.0.0.0:1", "[::ffff:127.0.0.1]:1", "[fe80::1%eth0]:1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, addr string) {
		got, err := loopbackListenAddr(addr)
		if err != nil {
			if len(addr) > 300 && strings.Contains(err.Error(), addr) {
				t.Fatalf("the error has all of a long address")
			}
			return
		}
		host, port, err := net.SplitHostPort(got)
		if err != nil {
			t.Fatalf("loopbackListenAddr(%q) = %q: %v", addr, got, err)
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
			t.Fatalf("loopbackListenAddr(%q) = %q, not a loopback address", addr, got)
		}
		if n, err := fmt.Sscanf(port, "%d", new(int)); err != nil || n != 1 {
			t.Fatalf("loopbackListenAddr(%q) = %q, bad port", addr, got)
		}
	})
}
