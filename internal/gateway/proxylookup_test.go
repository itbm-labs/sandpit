package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// lookups returns the number of lookups of name so far.
func (r *fakeResolver) lookups(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if strings.TrimSuffix(c, ".") == name {
			n++
		}
	}
	return n
}

// TestUpstreamProxyLookups checks that a connection through the upstream
// proxy makes one lookup of its host name: the dial uses the addresses that
// the policy decision checked.
func TestUpstreamProxyLookups(t *testing.T) {
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.UpstreamProxy = func(u *url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example", "rules.example", "rebind2.example")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example", "mixed.example")
	p := startTestProxy(t, h)
	// The proxy does not use the resolver of the host.
	p.resolve = func(name string) string {
		if name == "plain.example" || name == "mixed.example" {
			return ipPlain
		}
		return ipAllowed
	}
	once := func(what, name, target string, connect func()) {
		t.Helper()
		before, seen := h.res.lookups(name), len(p.saw())
		connect()
		if n := h.res.lookups(name) - before; n != 1 {
			t.Errorf("%s: %d lookups of %s, want 1", what, n, name)
		}
		if saw := p.saw()[seen:]; len(saw) != 1 || saw[0] != target {
			t.Errorf("%s: the proxy saw %v, want %q", what, saw, target)
		}
	}
	ok := func(resp *http.Response, body string) {
		t.Helper()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%d %q", resp.StatusCode, body)
		}
	}
	once("CONNECT tunnel", "allowed.example", "CONNECT allowed.example:443", func() {
		conn, br := connectTunnel(t, h, "allowed.example:443")
		tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: "allowed.example", RootCAs: h.roots})
		if err := tc.Handshake(); err != nil {
			t.Fatalf("handshake: %v", err)
		}
		tc.Close()
	})
	once("transparent TLS", "rebind2.example", "CONNECT rebind2.example:443", func() {
		tc := tls.Client(h.open(ipAllowed+":443"), &tls.Config{ServerName: "rebind2.example", RootCAs: h.roots})
		if err := tc.Handshake(); err != nil {
			t.Fatalf("handshake: %v", err)
		}
		tc.Close()
	})
	once("intercepted TLS", "rules.example", "CONNECT rules.example:443", func() {
		ok(get(t, h.proxyClient(), "GET", "https://rules.example/r", nil, nil))
	})
	once("transparent HTTP", "plain.example", "GET http://plain.example/x", func() {
		conn := h.open(ipPlain + ":80")
		ok(rawRequest(t, conn, bufio.NewReader(conn), "GET /x HTTP/1.1\r\nHost: plain.example\r\n\r\n"))
	})
	once("forward HTTP", "mixed.example", "GET http://mixed.example/y", func() {
		ok(get(t, h.proxyClient(), "GET", "http://mixed.example/y", nil, nil))
	})
	tr := h.gw.UpstreamTransport(h.sb, "", nil)
	defer tr.CloseIdleConnections()
	once("transport, TLS", "allowed.example", "CONNECT allowed.example:443", func() {
		resp, body, err := upstreamDo(t, upstreamClient(t, tr), http.MethodGet, "https://allowed.example/t", nil)
		if err != nil {
			t.Fatal(err)
		}
		ok(resp, body)
	})
	once("transport, HTTP", "plain.example", "GET http://plain.example/t", func() {
		resp, body, err := upstreamDo(t, upstreamClient(t, tr), http.MethodGet, "http://plain.example/t", nil)
		if err != nil {
			t.Fatal(err)
		}
		ok(resp, body)
	})
}

// TestCheckNameForProxyAddrs checks when the gateway uses the addresses of
// the decision for the upstream proxy: they must be new and all addresses of
// the name, and the policy of now applies to them.
func TestCheckNameForProxyAddrs(t *testing.T) {
	h := newHarness(t, "default: allow-all\n", func(h *harness, o *Options) {
		o.UpstreamProxy = func(u *url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	startTestProxy(t, h)
	const name = "allowed.example"
	h.res.set(name, ipAllowed, ipPlain)
	g := h.gw.impl
	ctx := context.Background()
	u := &upstream{host: name, port: 443, tls: true, dec: policy.Decision{Action: policy.Allow}}
	addrs, err := g.checkedAddrs(ctx, h.sb, u)
	if err != nil || len(addrs) != 2 || u.proxyCheck.IsZero() {
		t.Fatalf("checkedAddrs: %v %v, proxyCheck %v", addrs, err, u.proxyCheck)
	}
	u.addrs = addrs
	// check returns the number of lookups of a check, and its error.
	check := func(u *upstream) (int, error) {
		before := h.res.lookups(name)
		err := g.checkNameForProxy(ctx, h.sb, u, name)
		return h.res.lookups(name) - before, err
	}
	if n, err := check(u); n != 0 || err != nil {
		t.Errorf("new addresses: %d lookups, %v", n, err)
	}

	// The name now has a private address. An old check does not count: the
	// proxy resolves the name again, and can connect to that address.
	h.res.set(name, ipAllowed, "10.0.0.7")
	old := *u
	old.proxyCheck = time.Now().Add(-proxyCheckAge)
	var denied *dialDenied
	if n, err := check(&old); n != 1 || !errors.As(err, &denied) || denied.ruleID != policy.RulePrivateAddress {
		t.Errorf("old addresses: %d lookups, %v", n, err)
	}
	// Addresses for a direct dial can be a part of the addresses of the name.
	direct := *u
	direct.proxyCheck = time.Time{}
	if n, err := check(&direct); n != 1 || err == nil {
		t.Errorf("addresses of a direct dial: %d lookups, %v", n, err)
	}
	none := *u
	none.addrs = nil
	if n, err := check(&none); n != 1 || err == nil {
		t.Errorf("no addresses: %d lookups, %v", n, err)
	}

	// A rule that came after the decision applies.
	if _, err := h.engine.AddRule(policy.Rule{ID: "no-plain", Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{ipPlain}}); err != nil {
		t.Fatal(err)
	}
	if n, err := check(u); n != 0 || !errors.As(err, &denied) || denied.ruleID != "no-plain" {
		t.Errorf("after a deny rule: %d lookups, %v", n, err)
	}

	// Without a proxy, the addresses are not for one.
	h.mu.Lock()
	h.proxy = nil
	h.mu.Unlock()
	h.res.set(name, ipAllowed)
	if addrs, err := g.checkedAddrs(ctx, h.sb, u); err != nil || len(addrs) != 1 || addrs[0] != netip.MustParseAddr(ipAllowed) || !u.proxyCheck.IsZero() {
		t.Errorf("no proxy: %v %v, proxyCheck %v", addrs, err, u.proxyCheck)
	}
}
