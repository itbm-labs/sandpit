package gateway

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// testMCPToken is the MCP token of the test sandbox.
const testMCPToken = "sandpit-mcp-0123456789abcdef0123456789abcdef"

// fakeMCP is an MCP gateway for tests. Its handler checks the token of
// the sandbox, and answers with what it got.
type fakeMCP struct {
	mu   sync.Mutex
	seen []*Sandbox
	reqs int
	// nilHandler makes Handler return nil.
	nilHandler bool
	// stream, when set, makes the handler send one event, flush, and wait
	// for the channel.
	stream chan struct{}
}

func (m *fakeMCP) Handler(sb *Sandbox) http.Handler {
	m.mu.Lock()
	m.seen = append(m.seen, sb)
	nilHandler := m.nilHandler
	m.mu.Unlock()
	if nilHandler {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.reqs++
		stream := m.stream
		m.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+sb.MCPToken {
			w.Header().Set("WWW-Authenticate", `Bearer realm="sandpit"`)
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		if stream != nil {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: 1\n\n")
			_ = http.NewResponseController(w).Flush()
			select {
			case <-stream:
			case <-r.Context().Done():
			}
			_, _ = io.WriteString(w, "event: message\ndata: 2\n\n")
			return
		}
		body, _ := io.ReadAll(r.Body)
		_, proxyAuth := r.Header["Proxy-Authorization"]
		fmt.Fprintf(w, "sandbox=%s agent=%s host=%s path=%s uri=%s method=%s proxyauth=%v body=%s",
			sb.Name, sb.Agent, r.Host, r.URL.Path, r.RequestURI, r.Method, proxyAuth, body)
	})
}

func (m *fakeMCP) requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reqs
}

// withMCPSandbox sets the MCP fields of the test sandbox.
func withMCPSandbox(noMCP bool) harnessOpt {
	return func(h *harness, _ *Options) {
		h.sb.MCPToken = testMCPToken
		h.sb.Agent = "claude"
		h.sb.NoMCP = noMCP
	}
}

var (
	mcpAddr      = netip.AddrPortFrom(netconf.GatewayIP, netconf.MCPPort).String()
	fwdProxyAddr = netip.AddrPortFrom(netconf.GatewayIP, netconf.ProxyPort).String()
	mcpBase      = "http://" + netconf.MCPName + ":" + strconv.Itoa(netconf.MCPPort)
	authHeader   = map[string]string{"Authorization": "Bearer " + testMCPToken}
)

func TestMCPDNS(t *testing.T) {
	for _, on := range []bool{true, false} {
		h := newHarness(t, "default: deny-all\n", withMCPSandbox(false))
		if on {
			h.gw.SetMCP(&fakeMCP{})
		}
		if ip, ok := h.guestLookup(netconf.MCPName); !ok || ip != netconf.GatewayIP.String() {
			t.Errorf("MCP on=%v: %s resolves to %q, %v", on, netconf.MCPName, ip, ok)
		}
		if h.res.looked(netconf.MCPName) {
			t.Errorf("MCP on=%v: the gateway sent %s to the resolver of the host", on, netconf.MCPName)
		}
	}
	if !strings.Contains(netconf.NoProxy, netconf.MCPName) {
		t.Errorf("NO_PROXY %q does not have %s", netconf.NoProxy, netconf.MCPName)
	}
	if netconf.MCPURL != mcpBase+"/mcp" {
		t.Errorf("MCPURL %q", netconf.MCPURL)
	}
}

// Each way to the MCP gateway reaches the handler of the sandbox: the
// name, the address, the absolute form and a CONNECT tunnel on the
// forward proxy. The policy of the sandbox does not apply to the route.
func TestMCPRoute(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withMCPSandbox(false))
	m := &fakeMCP{}
	h.gw.SetMCP(m)

	t.Run("name", func(t *testing.T) {
		resp, body := get(t, h.client(false), http.MethodPost, mcpBase+"/mcp", strings.NewReader("{}"), authHeader)
		want := "sandbox=" + sandboxName + " agent=claude host=" + netconf.MCPName + ":8811 path=/mcp uri=/mcp method=POST proxyauth=false body={}"
		if resp.StatusCode != http.StatusOK || body != want {
			t.Fatalf("%d %q, want %q", resp.StatusCode, body, want)
		}
		resp, _ = get(t, h.client(false), http.MethodPost, mcpBase+"/mcp", nil, nil)
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
			t.Fatalf("no token: %d", resp.StatusCode)
		}
	})

	t.Run("address", func(t *testing.T) {
		c := h.open(mcpAddr)
		br := bufio.NewReader(c)
		for i := range 2 {
			resp, body := rawRequest(t, c, br, "GET /mcp/fake HTTP/1.1\r\nHost: 192.168.127.1:8811\r\nAuthorization: Bearer "+testMCPToken+"\r\n\r\n")
			if resp.StatusCode != http.StatusOK || !strings.Contains(body, "host=192.168.127.1:8811 path=/mcp/fake ") {
				t.Fatalf("request %d: %d %q", i, resp.StatusCode, body)
			}
		}
	})

	t.Run("absolute form", func(t *testing.T) {
		resp, body := get(t, h.proxyClient(), http.MethodGet, mcpBase+"/mcp/fake?x=1", nil, authHeader)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "host="+netconf.MCPName+":8811 path=/mcp/fake uri=/mcp/fake?x=1 ") {
			t.Fatalf("%d %q", resp.StatusCode, body)
		}
		c := h.open(fwdProxyAddr)
		resp, body = rawRequest(t, c, bufio.NewReader(c), "GET "+mcpBase+"/mcp HTTP/1.1\r\nHost: "+netconf.MCPName+":8811\r\n"+
			"Proxy-Authorization: Basic dXNlcjpwYXNz\r\nAuthorization: Bearer "+testMCPToken+"\r\n\r\n")
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "uri=/mcp ") || !strings.Contains(body, "proxyauth=false") {
			t.Fatalf("raw: %d %q", resp.StatusCode, body)
		}
	})

	t.Run("connect", func(t *testing.T) {
		c := h.open(fwdProxyAddr)
		br := bufio.NewReader(c)
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.WriteString(c, "CONNECT "+netconf.MCPName+":8811 HTTP/1.1\r\nHost: "+netconf.MCPName+":8811\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT: %v %v", resp, err)
		}
		resp, body := rawRequest(t, c, br, "GET /mcp HTTP/1.1\r\nHost: "+netconf.MCPName+":8811\r\nAuthorization: Bearer "+testMCPToken+"\r\n\r\n")
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/mcp ") {
			t.Fatalf("in the tunnel: %d %q", resp.StatusCode, body)
		}
	})

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.seen) == 0 {
		t.Fatal("the handler got no sandbox")
	}
	for _, sb := range m.seen {
		if sb.Name != sandboxName || sb.MCPToken != testMCPToken || sb.Agent != "claude" {
			t.Errorf("sandbox %s with agent %q", sb.Name, sb.Agent)
		}
	}
	// The route writes no record: the broker and the upstream transport
	// do. No record has the token.
	for _, r := range h.records(func(audit.Record) bool { return true }) {
		if r.Host == netconf.MCPName {
			t.Errorf("record of the MCP route: %+v", r)
		}
		if strings.Contains(fmt.Sprintf("%+v", r), testMCPToken) {
			t.Errorf("record with the token: %+v", r)
		}
	}
}

// With no MCP gateway, for a sandbox with NoMCP, after SetMCP(nil), and
// with a handler that gives no handler, each way to the MCP gateway is
// denied with the rule of the sandbox network.
func TestMCPOff(t *testing.T) {
	cases := []struct {
		name  string
		noMCP bool
		set   func(h *harness)
	}{
		{"no handler", false, func(*harness) {}},
		{"sandbox", true, func(h *harness) { h.gw.SetMCP(&fakeMCP{}) }},
		{"set nil", false, func(h *harness) { h.gw.SetMCP(&fakeMCP{}); h.gw.SetMCP(nil) }},
		{"nil handler", false, func(h *harness) { h.gw.SetMCP(&fakeMCP{nilHandler: true}) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, "default: allow-all\n", withMCPSandbox(tc.noMCP))
			tc.set(h)
			c := h.open(mcpAddr)
			_ = c.SetDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.WriteString(c, "GET /mcp HTTP/1.1\r\nHost: mcp.sandpit.internal:8811\r\n\r\n")
			if b, _ := io.ReadAll(c); len(b) != 0 {
				t.Errorf("the gateway answered: %q", b)
			}
			r := h.waitRecord("direct deny", func(r audit.Record) bool {
				return r.Host == netconf.MCPName && r.PathType == audit.PathTCP
			})
			if r.Decision != "deny" || r.RuleID != policy.RuleGateway || r.Port != netconf.MCPPort || r.IP != netconf.GatewayIP.String() ||
				!strings.Contains(r.Reason, "MCP gateway is off") {
				t.Errorf("record %+v", r)
			}

			resp, body := get(t, h.proxyClient(), http.MethodPost, mcpBase+"/mcp", strings.NewReader("{}"), authHeader)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleGateway) {
				t.Errorf("absolute form: %d %q", resp.StatusCode, body)
			}
			r = h.waitRecord("forward deny", func(r audit.Record) bool {
				return r.Host == netconf.MCPName && r.PathType == audit.PathForward && r.Method == http.MethodPost
			})
			if r.Decision != "deny" || r.RuleID != policy.RuleGateway || r.Status != http.StatusForbidden || r.Path != "" {
				t.Errorf("record %+v", r)
			}

			pc := h.open(fwdProxyAddr)
			resp, body = rawRequest(t, pc, bufio.NewReader(pc), "CONNECT "+netconf.MCPName+":8811 HTTP/1.1\r\nHost: "+netconf.MCPName+":8811\r\n\r\n")
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleGateway) {
				t.Errorf("CONNECT: %d %q", resp.StatusCode, body)
			}
			h.waitRecord("CONNECT deny", func(r audit.Record) bool {
				return r.Host == netconf.MCPName && r.PathType == audit.PathForward && r.Method == "" && r.RuleID == policy.RuleGateway
			})
			if h.res.looked(netconf.MCPName) {
				t.Error("the gateway sent the name of the MCP gateway to the resolver of the host")
			}
		})
	}
}

// SetMCP(nil) stops the next request of a guest connection that is open,
// on the address and in a CONNECT tunnel. The deny closes the connection.
func TestMCPOffOpenConnection(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withMCPSandbox(false))
	m := &fakeMCP{}
	h.gw.SetMCP(m)
	req := "GET /mcp HTTP/1.1\r\nHost: " + netconf.MCPName + ":8811\r\nAuthorization: Bearer " + testMCPToken + "\r\n\r\n"

	direct := h.open(mcpAddr)
	defer direct.Close()
	tunnel := h.open(fwdProxyAddr)
	defer tunnel.Close()
	conns := []struct {
		name string
		c    net.Conn
		br   *bufio.Reader
		pt   audit.PathType
	}{
		{"direct", direct, bufio.NewReader(direct), audit.PathTCP},
		{"tunnel", tunnel, bufio.NewReader(tunnel), audit.PathForward},
	}
	_ = tunnel.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(tunnel, "CONNECT "+netconf.MCPName+":8811 HTTP/1.1\r\nHost: "+netconf.MCPName+":8811\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if resp, err := http.ReadResponse(conns[1].br, &http.Request{Method: http.MethodConnect}); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	for _, c := range conns {
		resp, body := rawRequest(t, c.c, c.br, req)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/mcp ") {
			t.Fatalf("%s before: %d %q", c.name, resp.StatusCode, body)
		}
	}

	h.gw.SetMCP(nil)
	for _, c := range conns {
		resp, body := rawRequest(t, c.c, c.br, req)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleGateway) || !resp.Close {
			t.Errorf("%s after: %d close=%v %q", c.name, resp.StatusCode, resp.Close, body)
		}
		r := h.waitRecord(c.name+" deny", func(r audit.Record) bool {
			return r.Host == netconf.MCPName && r.PathType == c.pt && r.Method == http.MethodGet
		})
		if r.Decision != "deny" || r.RuleID != policy.RuleGateway || r.Status != http.StatusForbidden || r.Path != "" || r.Port != netconf.MCPPort {
			t.Errorf("%s record %+v", c.name, r)
		}
	}
	if n := m.requests(); n != 2 {
		t.Errorf("the handler got %d requests, want 2", n)
	}
}

// The MCP gateway serves only plain HTTP on its port. Another port or
// https gets the deny of the sandbox network, and the handler gets no
// request.
func TestMCPWrongPortOrScheme(t *testing.T) {
	h := newHarness(t, "default: allow-all\n", withMCPSandbox(false))
	m := &fakeMCP{}
	h.gw.SetMCP(m)
	for _, req := range []string{
		"GET http://" + netconf.MCPName + "/mcp HTTP/1.1\r\nHost: " + netconf.MCPName + "\r\n\r\n",
		"GET https://" + netconf.MCPName + ":8811/mcp HTTP/1.1\r\nHost: " + netconf.MCPName + ":8811\r\n\r\n",
		"CONNECT " + netconf.MCPName + ":443 HTTP/1.1\r\nHost: " + netconf.MCPName + ":443\r\n\r\n",
	} {
		c := h.open(fwdProxyAddr)
		resp, body := rawRequest(t, c, bufio.NewReader(c), req)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleGateway) || !strings.Contains(body, "only plain HTTP on port 8811") {
			t.Errorf("%q: %d %q", req, resp.StatusCode, body)
		}
	}
	if n := m.requests(); n != 0 {
		t.Errorf("the handler got %d requests", n)
	}
	if rs := h.records(func(r audit.Record) bool { return r.Host == netconf.MCPName && r.RuleID == policy.RuleGateway }); len(rs) != 3 {
		t.Errorf("%d deny records: %+v", len(rs), rs)
	}
}

// An event stream of the handler reaches the guest at once, before the
// handler ends.
func TestMCPStream(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withMCPSandbox(false))
	release := make(chan struct{})
	h.gw.SetMCP(&fakeMCP{stream: release})
	req, err := http.NewRequest(http.MethodGet, mcpBase+"/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testMCPToken)
	resp, err := h.client(false).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	for _, want := range []string{"event: message", "data: 1"} {
		line, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(line) != want {
			t.Fatalf("got %q, %v; want %q", line, err, want)
		}
	}
	close(release)
	rest, _ := io.ReadAll(br)
	if !strings.Contains(string(rest), "data: 2") {
		t.Fatalf("rest %q", rest)
	}
}

// The token of a sandbox never shows in a format verb or a log line.
func TestSandboxHidesToken(t *testing.T) {
	sb := &Sandbox{ID: "id1", Name: "box", MCPToken: testMCPToken, Agent: "claude"}
	text := fmt.Sprintf("%v %+v %s %#v", sb, sb, sb, sb)
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "sandbox", sb)
	text += buf.String()
	if strings.Contains(text, testMCPToken) || !strings.Contains(text, "box") {
		t.Fatalf("text %q", text)
	}
	var nilSB *Sandbox
	if nilSB.String() == "" {
		t.Fatal("nil sandbox has no text")
	}
}
