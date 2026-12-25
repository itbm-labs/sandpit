package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

const proxyResolvePolicy = `default: deny-all
rules:
  - allow: network
    hosts: ["named.example", "*.wild.example", "plain.example", "rules.example", "local.example", "port.example:8443"]
  - allow: http
    hosts: ["rules.example"]
    methods: [GET]
`

// proxyResolveHarness makes a gateway in a network where only the upstream
// proxy resolves the names of the test servers.
func proxyResolveHarness(t *testing.T, policyYAML string, on bool) (*harness, *testProxy) {
	t.Helper()
	h := newHarness(t, policyYAML, func(h *harness, o *Options) {
		o.UpstreamProxy = func(*url.URL) (*url.URL, error) { return h.proxy, nil }
		o.UpstreamProxyResolves = func() bool { return on }
	})
	tlsNames := []string{"named.example", "a.wild.example", "rules.example", "other.example"}
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), tlsNames...)
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	only := map[string]string{"plain.example": ipPlain}
	for _, n := range tlsNames {
		only[n] = ipAllowed
	}
	h.res.mu.Lock()
	for n := range only {
		delete(h.res.m, n)
	}
	h.res.mu.Unlock()
	p := startTestProxy(t, h)
	p.resolve = func(host string) string { return only[host] }
	return h, p
}

// connectStatus sends a CONNECT request for a host to the gateway.
func connectStatus(t *testing.T, h *harness, target string) (int, string) {
	t.Helper()
	conn := h.open("192.168.127.1:3128")
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %[1]s\r\n\r\n", target); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return resp.StatusCode, ""
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// TestProxyResolvesOff checks the default: a name that the host cannot
// resolve does not go to the upstream proxy, and the error tells the user
// about the setting.
func TestProxyResolvesOff(t *testing.T) {
	h, p := proxyResolveHarness(t, proxyResolvePolicy, false)
	status, body := connectStatus(t, h, "named.example:443")
	if status == 200 || !strings.Contains(body, "sandpit settings set network.upstream_proxy_resolves true") {
		t.Fatalf("CONNECT: %d %q", status, body)
	}
	if ip, ok := h.guestLookup("named.example"); ok {
		t.Fatalf("the lookup gave %s", ip)
	}
	if saw := p.saw(); len(saw) != 0 {
		t.Fatalf("the proxy saw %v", saw)
	}
}

// TestProxyResolves checks each path to a name that only the upstream proxy
// resolves, with network.upstream_proxy_resolves.
func TestProxyResolves(t *testing.T) {
	h, p := proxyResolveHarness(t, proxyResolvePolicy, true)
	noted := func(host string, path audit.PathType) {
		t.Helper()
		r := h.waitRecord("record of "+host, func(r audit.Record) bool { return r.Host == host && r.PathType == path })
		if r.Decision != "allow" || !strings.Contains(r.Reason, "network.upstream_proxy_resolves") {
			t.Fatalf("record %+v", r)
		}
	}

	// The forward proxy of the gateway, with TLS end to end.
	for _, host := range []string{"named.example", "a.wild.example"} {
		conn, br := connectTunnel(t, h, host+":443")
		tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: host, RootCAs: h.roots})
		if err := tc.Handshake(); err != nil {
			t.Fatalf("%s: handshake: %v", host, err)
		}
		tc.Close()
		noted(host, audit.PathForward)
	}
	// An intercepted connection.
	resp, body := get(t, h.proxyClient(), "GET", "https://rules.example/i", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/i") || !signedBy(resp, h.gwRoots) {
		t.Fatalf("intercepted: %d %q", resp.StatusCode, body)
	}
	noted("rules.example", audit.PathIntercepted)
	// Plain HTTP.
	resp, body = get(t, h.proxyClient(), "GET", "http://plain.example/p", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/p") {
		t.Fatalf("plain: %d %q", resp.StatusCode, body)
	}
	noted("plain.example", audit.PathForward)
	want := []string{"CONNECT named.example:443", "CONNECT a.wild.example:443", "CONNECT rules.example:443", "GET http://plain.example/p"}
	if saw := p.saw(); fmt.Sprint(saw) != fmt.Sprint(want) {
		t.Fatalf("the proxy saw %v, want %v", saw, want)
	}

	// A program that does not use the proxy of the gateway gets a
	// placeholder address.
	for _, host := range []string{"named.example", "plain.example"} {
		ip, ok := h.guestLookup(host)
		if !ok || !strings.HasPrefix(ip, "198.1") {
			t.Fatalf("lookup of %s: %q", host, ip)
		}
	}
	c := h.client(false)
	resp, body = get(t, c, "GET", "https://named.example/t", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/t") || !signedBy(resp, h.upRoots) {
		t.Fatalf("transparent TLS: %d %q", resp.StatusCode, body)
	}
	c.CloseIdleConnections()
	noted("named.example", audit.PathTransparent)
	resp, body = get(t, h.client(false), "GET", "http://plain.example/q", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/q") {
		t.Fatalf("transparent plain HTTP: %d %q", resp.StatusCode, body)
	}
}

// TestProxyResolvesRefused checks the names that the gateway does not send
// to the upstream proxy with network.upstream_proxy_resolves.
func TestProxyResolvesRefused(t *testing.T) {
	refused := func(t *testing.T, h *harness, p *testProxy, target, text string) {
		t.Helper()
		before := len(p.saw())
		if status, body := connectStatus(t, h, target); status == 200 || !strings.Contains(body, text) {
			t.Fatalf("%s: %d %q", target, status, body)
		}
		if saw := p.saw(); len(saw) != before {
			t.Fatalf("the proxy saw %v", saw)
		}
	}
	const addRule = "Add a rule for the host"
	t.Run("private address", func(t *testing.T) {
		// The checks hold for each name that the host can resolve.
		h, p := proxyResolveHarness(t, proxyResolvePolicy, true)
		h.res.set("local.example", "10.0.0.7")
		refused(t, h, p, "local.example:443", policy.RulePrivateAddress)
		refused(t, h, p, "other.example:443", "Blocked by Sandpit policy")
	})
	t.Run("allow-all", func(t *testing.T) {
		h, p := proxyResolveHarness(t, "default: allow-all\nrules:\n  - allow: network\n    hosts: [\"**\"]\n", true)
		refused(t, h, p, "named.example:443", addRule)
		if ip, ok := h.guestLookup("named.example"); ok {
			t.Fatalf("the lookup gave %s", ip)
		}
	})
	t.Run("other port", func(t *testing.T) {
		h, p := proxyResolveHarness(t, "default: allow-all\nrules:\n  - allow: network\n    hosts: [\"named.example:8443\"]\n", true)
		refused(t, h, p, "named.example:443", addRule)
	})
	t.Run("kit", func(t *testing.T) {
		h, p := proxyResolveHarness(t, "default: allow-all\n", true)
		rule := policy.Rule{Kind: policy.KindNetwork, Action: policy.Allow, Hosts: []string{"named.example"}, Sandbox: sandboxName, Source: policy.SourceKit}
		in, rt := rule, rule
		in.KitPhase, rt.KitPhase = policy.KitPhaseInstall, policy.KitPhaseRuntime
		if err := h.engine.SetKitRules(sandboxName, []policy.Rule{in}, []policy.Rule{rt}); err != nil {
			t.Fatal(err)
		}
		refused(t, h, p, "named.example:443", addRule)
	})
	t.Run("organisation", func(t *testing.T) {
		h, p := proxyResolveHarness(t, proxyResolvePolicy, true)
		if err := h.engine.SetOrg(&policy.Org{State: policy.OrgActive, Mode: policy.OrgModeOpen, Rules: []policy.Rule{{Kind: policy.KindNetwork, Action: policy.Deny, Hosts: []string{"203.0.113.0/24"}}}}); err != nil {
			t.Fatal(err)
		}
		refused(t, h, p, "named.example:443", "your organisation blocks IP addresses")
	})
}

// TestProxyResolvesNoProxy checks that the setting changes nothing for a
// host that does not go to the upstream proxy.
func TestProxyResolvesNoProxy(t *testing.T) {
	h := newHarness(t, proxyResolvePolicy, func(_ *harness, o *Options) {
		o.UpstreamProxy = func(*url.URL) (*url.URL, error) { return nil, nil }
		o.UpstreamProxyResolves = func() bool { return true }
	})
	if status, body := connectStatus(t, h, "named.example:443"); status == 200 || strings.Contains(body, "upstream_proxy_resolves") {
		t.Fatalf("CONNECT: %d %q", status, body)
	}
	if ip, ok := h.guestLookup("named.example"); ok {
		t.Fatalf("the lookup gave %s", ip)
	}
}

// TestProxyResolvesApproval checks a host that the user allows one time.
func TestProxyResolvesApproval(t *testing.T) {
	h, p := proxyResolveHarness(t, "default: deny-all\n", true)
	h.approvalOn.Store(true)
	answerer(t, h, func(approvals.Pending) approvals.Answer {
		return approvals.Answer{Decision: policy.Allow, Scope: approvals.ScopeOnce}
	})
	if status, body := connectStatus(t, h, "named.example:443"); status != 200 {
		t.Fatalf("CONNECT: %d %q", status, body)
	}
	if saw := p.saw(); len(saw) != 1 {
		t.Fatalf("the proxy saw %v", saw)
	}
}

// silentResolver is a resolver that gives no answer before the time ends,
// until ok is true.
type silentResolver struct {
	*fakeResolver
	n  atomic.Int32
	ok atomic.Bool
}

func (r *silentResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	r.n.Add(1)
	if r.ok.Load() {
		return r.fakeResolver.LookupNetIP(ctx, network, host)
	}
	<-ctx.Done()
	return nil, &net.DNSError{Err: ctx.Err().Error(), Name: host, IsTimeout: true}
}

// TestProxyResolvesSlowDNS checks that a DNS server that does not answer
// costs time one time only, and that the gateway asks the host again later.
func TestProxyResolvesSlowDNS(t *testing.T) {
	old := proxyLookupTimeout
	proxyLookupTimeout = 50 * time.Millisecond
	defer func() { proxyLookupTimeout = old }()
	h, _ := proxyResolveHarness(t, proxyResolvePolicy, true)
	res := &silentResolver{fakeResolver: h.res}
	h.gw.impl.res = res
	start := time.Now()
	if status, body := connectStatus(t, h, "named.example:443"); status != 200 {
		t.Fatalf("CONNECT: %d %q", status, body)
	}
	if d := time.Since(start); d > lookupTimeout {
		t.Fatalf("the lookup took %s", d)
	}
	n := res.n.Load()
	if n == 0 {
		t.Fatal("no lookup on the host")
	}
	if status, _ := connectStatus(t, h, "named.example:443"); status != 200 || res.n.Load() != n {
		t.Fatalf("second CONNECT: %d, %d lookups, want %d", status, res.n.Load(), n)
	}
	// The entry of the name ends. The name now resolves on the host, to a
	// private address.
	c := &h.gw.impl.unresolved
	c.mu.Lock()
	for name := range c.m {
		c.m[name] = time.Now()
	}
	c.mu.Unlock()
	h.res.set("named.example", "10.0.0.7")
	res.ok.Store(true)
	if status, body := connectStatus(t, h, "named.example:443"); status != 403 || !strings.Contains(body, policy.RulePrivateAddress) {
		t.Fatalf("CONNECT after the change: %d %q", status, body)
	}
}

// TestLookupUnlessProxyCancelled checks that the end of the connection does
// not count as a name that the host cannot resolve.
func TestLookupUnlessProxyCancelled(t *testing.T) {
	h, _ := proxyResolveHarness(t, proxyResolvePolicy, true)
	h.gw.impl.res = &silentResolver{fakeResolver: h.res}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := h.gw.impl.lookupUnlessProxy(ctx, h.sb, "ip", "named.example", 443, false)
	if err == nil || errors.Is(err, errProxyResolves) {
		t.Fatalf("error %v", err)
	}
	if h.gw.impl.unresolved.has("ip named.example", time.Now()) {
		t.Fatal("the gateway keeps the name as unresolved")
	}
}

func TestNameCache(t *testing.T) {
	var c nameCache
	now := time.Now()
	for i := range maxUnresolved + 10 {
		c.add(fmt.Sprint(i), now)
	}
	if len(c.m) != maxUnresolved || !c.has(fmt.Sprint(maxUnresolved+9), now) {
		t.Fatalf("%d names", len(c.m))
	}
	later := now.Add(unresolvedTTL)
	if c.has(fmt.Sprint(maxUnresolved+9), later) {
		t.Fatal("the entry did not end")
	}
	c.add("new", later)
	c.add("last", later)
	if len(c.m) != 2 {
		t.Fatalf("%d names after the end of the old ones", len(c.m))
	}
}
