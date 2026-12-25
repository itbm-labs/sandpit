package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/ca"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// Test secrets. They are long enough for the injector.
const (
	realAnthropic = "sk-ant-api03-REALREALREALREALREALREAL"
	realGitHub    = "ghp_REALGITHUBREALGITHUBREAL"
	sandboxName   = "test-box"
)

// fakeResolver maps names to addresses.
type fakeResolver struct {
	mu    sync.Mutex
	m     map[string][]netip.Addr
	calls []string
	// The records other than addresses, by the name with a dot at the end.
	srv   map[string][]*net.SRV
	txt   map[string][]string
	mx    map[string][]*net.MX
	cname map[string]string
}

// record looks up a record other than an address.
func record[T any](r *fakeResolver, m map[string]T, name string) (T, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, name)
	v, ok := m[name]
	if !ok {
		return v, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
	return v, nil
}

func (r *fakeResolver) LookupSRV(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
	if service != "" || proto != "" {
		return "", nil, errors.New("the complete name must be in name")
	}
	v, err := record(r, r.srv, name)
	return name, v, err
}

func (r *fakeResolver) LookupTXT(_ context.Context, name string) ([]string, error) {
	return record(r, r.txt, name)
}

func (r *fakeResolver) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	return record(r, r.mx, name)
}

func (r *fakeResolver) LookupCNAME(_ context.Context, name string) (string, error) {
	return record(r, r.cname, name)
}

func (r *fakeResolver) set(name string, addrs ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var list []netip.Addr
	for _, a := range addrs {
		list = append(list, netip.MustParseAddr(a))
	}
	r.m[name] = list
}

func (r *fakeResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, host)
	list, ok := r.m[strings.TrimSuffix(host, ".")]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	var out []netip.Addr
	for _, a := range list {
		if network == "ip4" && !a.Is4() {
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

func (r *fakeResolver) looked(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if c == name {
			return true
		}
	}
	return false
}

type harness struct {
	t          *testing.T
	dir        string
	gw         *Gateway
	engine     *policy.Engine
	approvalOn atomic.Bool
	// approvalTimeout is the approval timeout in nanoseconds; 0 is 5 seconds.
	approvalTimeout atomic.Int64
	appr            *approvals.Manager
	bus             *events.Bus
	log             *audit.Log
	store           secrets.Store
	gwCA            *ca.CA
	upCA            *ca.CA
	roots           *x509.CertPool // the guest trusts both CAs
	gwRoots         *x509.CertPool
	upRoots         *x509.CertPool
	res             *fakeResolver
	sb              *Sandbox
	helper          *helperproto.Session
	// inMemory gives the streams to the gateway with no helper session. A
	// test with synctest needs it: yamux keeps timers for all sessions of
	// the process.
	inMemory bool

	mu        sync.Mutex
	routes    map[string]string // "ip:port" to a local test server
	dials     []string
	hostDials []uint16
	hostAddr  string // address for host service dials
	proxy     *url.URL
}

type harnessOpt func(*harness, *Options)

// newHarness makes a gateway with the policy file, and connects a helper
// session to it.
func newHarness(t *testing.T, policyYAML string, opts ...harnessOpt) *harness {
	t.Helper()
	dir := t.TempDir()
	h := &harness{
		t:      t,
		dir:    dir,
		res:    &fakeResolver{m: map[string][]netip.Addr{}},
		routes: map[string]string{},
	}
	path := filepath.Join(dir, "policy.yaml")
	if err := os.WriteFile(path, []byte(policyYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	h.engine, err = policy.NewEngine(policy.Options{Path: path, Approvals: h.approvalOn.Load})
	if err != nil {
		t.Fatal(err)
	}
	h.bus = events.NewBus(4096)
	h.log, err = audit.Open(audit.Options{Path: filepath.Join(dir, "audit.jsonl"), Bus: h.bus})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.log.Close() })
	h.appr = approvals.NewManager(approvals.Options{Rules: h.engine, Bus: h.bus, Timeout: func() time.Duration {
		if d := h.approvalTimeout.Load(); d > 0 {
			return time.Duration(d)
		}
		return 5 * time.Second
	}})
	h.store = secrets.NewMemory()
	for name, v := range map[string]string{"anthropic": realAnthropic, "github": realGitHub} {
		if err := h.store.Set(secrets.ScopeGlobal, name, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	h.gwCA, err = ca.LoadOrCreate(secrets.NewMemory(), filepath.Join(dir, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	h.upCA, err = ca.LoadOrCreate(secrets.NewMemory(), filepath.Join(dir, "up.pem"))
	if err != nil {
		t.Fatal(err)
	}
	h.roots = x509.NewCertPool()
	h.roots.AppendCertsFromPEM(h.gwCA.CertPEM())
	h.roots.AppendCertsFromPEM(h.upCA.CertPEM())
	h.gwRoots = x509.NewCertPool()
	h.gwRoots.AppendCertsFromPEM(h.gwCA.CertPEM())
	h.upRoots = x509.NewCertPool()
	h.upRoots.AppendCertsFromPEM(h.upCA.CertPEM())
	creds, err := credentials.NewSandbox(sandboxName, []string{"anthropic", "github"})
	if err != nil {
		t.Fatal(err)
	}
	h.sb = &Sandbox{ID: "abcdef012345", Name: sandboxName, Creds: creds, Traffic: &Traffic{}}
	o := Options{
		Policy:          h.engine,
		Approvals:       h.appr,
		Audit:           h.log,
		Bus:             h.bus,
		Injector:        credentials.NewInjector(h.store),
		CA:              h.gwCA,
		Resolver:        h.res,
		Dial:            h.dial,
		UpstreamRootCAs: h.upRoots,
		HostServiceDial: h.hostDial,
	}
	for _, fn := range opts {
		fn(h, &o)
	}
	h.gw, err = New(o)
	if err != nil {
		t.Fatal(err)
	}
	if !h.inMemory {
		h.startSession()
	}
	return h
}

// stream opens a stream of the guest.
func (h *harness) stream(hdr helperproto.StreamHeader) (net.Conn, error) {
	if !h.inMemory {
		return h.helper.Open(hdr)
	}
	guest, conn := newHalfPipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer conn.Close()
		h.gw.HandleStream(ctx, h.sb, hdr, conn)
	}()
	h.t.Cleanup(func() {
		cancel()
		guest.Close()
		<-done
	})
	return guest, nil
}

// startSession connects a helper session to the gateway.
func (h *harness) startSession() {
	t := h.t
	c1, c2 := net.Pipe()
	type res struct {
		s   *helperproto.Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := helperproto.Server(c2, helperproto.Hello{SandboxID: h.sb.ID})
		ch <- res{s, err}
	}()
	daemon, _, err := helperproto.Client(c1)
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	h.helper = r.s
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.gw.Serve(ctx, h.sb, daemon) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("Serve did not return")
		}
		h.helper.Close()
	})
}

func (h *harness) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	h.mu.Lock()
	h.dials = append(h.dials, addr)
	target, ok := h.routes[addr]
	proxy := h.proxy
	h.mu.Unlock()
	if !ok {
		if proxy != nil && addr == proxy.Host {
			target = addr
		} else {
			return nil, fmt.Errorf("test: no route to %s", addr)
		}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, target)
}

func (h *harness) hostDial(ctx context.Context, port uint16) (net.Conn, error) {
	h.mu.Lock()
	h.hostDials = append(h.hostDials, port)
	addr := h.hostAddr
	h.mu.Unlock()
	if addr == "" {
		return nil, errors.New("test: no host service")
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

func (h *harness) dialed(addr string) bool { return h.dialCount(addr) > 0 }

// route sends dials to ip:port to a local address.
func (h *harness) route(ipPort, local string) {
	h.mu.Lock()
	h.routes[ipPort] = local
	h.mu.Unlock()
}

// upstreamTLS starts a TLS server for the names, at the public address ip.
func (h *harness) upstreamTLS(ip string, handler http.Handler, names ...string) *httptest.Server {
	h.t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	cfg, err := h.upCA.ServerConfig("", true)
	if err != nil {
		h.t.Fatal(err)
	}
	srv.TLS = cfg
	srv.EnableHTTP2 = true
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	h.t.Cleanup(srv.Close)
	h.route(ip+":443", srv.Listener.Addr().String())
	for _, n := range names {
		h.res.set(n, ip)
	}
	return srv
}

// upstreamHTTP starts a plain HTTP server at ip:80.
func (h *harness) upstreamHTTP(ip string, handler http.Handler, names ...string) *httptest.Server {
	srv := httptest.NewServer(handler)
	h.t.Cleanup(srv.Close)
	h.route(ip+":80", srv.Listener.Addr().String())
	for _, n := range names {
		h.res.set(n, ip)
	}
	return srv
}

var srcPort atomic.Uint32

// open opens a guest TCP connection to dst.
func (h *harness) open(dst string) net.Conn {
	h.t.Helper()
	port := uint16(40000 + srcPort.Add(1)%20000)
	c, err := h.stream(helperproto.StreamHeader{
		Type: helperproto.TypeTCP,
		Src:  netip.AddrPortFrom(netconf.GuestIP, port),
		Dst:  netip.MustParseAddrPort(dst),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { c.Close() })
	return c
}

// guestLookup resolves a name as the guest does: with a DNS query to the
// gateway.
func (h *harness) guestLookup(name string) (string, bool) {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), dns.TypeA)
	ans := h.query(m, "udp")
	if ans == nil {
		return "", false
	}
	for _, rr := range ans.Answer {
		if a, ok := rr.(*dns.A); ok {
			return a.A.String(), true
		}
	}
	return "", false
}

// query sends one DNS message on a dns stream.
func (h *harness) query(m *dns.Msg, transport string) *dns.Msg {
	h.t.Helper()
	b, err := m.Pack()
	if err != nil {
		h.t.Fatal(err)
	}
	raw := h.queryRaw(b, transport)
	if len(raw) == 0 {
		return nil
	}
	out := new(dns.Msg)
	if err := out.Unpack(raw); err != nil {
		h.t.Fatalf("answer: %v", err)
	}
	return out
}

func (h *harness) queryRaw(b []byte, transport string) []byte {
	h.t.Helper()
	c, err := h.stream(helperproto.StreamHeader{
		Type:      helperproto.TypeDNS,
		Src:       netip.AddrPortFrom(netconf.GuestIP, 5353),
		Dst:       netip.AddrPortFrom(netconf.GatewayIP, 53),
		Transport: transport,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := helperproto.WriteFrame(c, b); err != nil {
		h.t.Fatal(err)
	}
	raw, err := helperproto.ReadFrame(c)
	if err != nil {
		h.t.Fatal(err)
	}
	return raw
}

// client returns an HTTP client of the guest with no proxy settings: it
// resolves names with the gateway and connects to the address.
func (h *harness) client(h2 bool) *http.Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ip := host
			if _, err := netip.ParseAddr(host); err != nil {
				var ok bool
				if ip, ok = h.guestLookup(host); !ok {
					return nil, fmt.Errorf("guest: cannot resolve %s", host)
				}
			}
			return h.open(net.JoinHostPort(ip, port)), nil
		},
		TLSClientConfig:   &tls.Config{RootCAs: h.roots},
		ForceAttemptHTTP2: h2,
		DisableKeepAlives: false,
	}
	h.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 20 * time.Second}
}

// proxyClient returns an HTTP client of the guest that uses the proxy
// settings.
func (h *harness) proxyClient() *http.Client {
	proxy, _ := url.Parse(netconf.ProxyURL)
	tr := &http.Transport{
		Proxy: http.ProxyURL(proxy),
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != "gateway.sandpit.internal:3128" {
				return nil, fmt.Errorf("guest: unexpected dial to %s", addr)
			}
			return h.open(netip.AddrPortFrom(netconf.GatewayIP, netconf.ProxyPort).String()), nil
		},
		TLSClientConfig:   &tls.Config{RootCAs: h.roots},
		ForceAttemptHTTP2: true,
	}
	h.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 20 * time.Second}
}

// records returns the audit records that match.
func (h *harness) records(match func(audit.Record) bool) []audit.Record {
	h.t.Helper()
	all, err := h.log.Query(audit.Query{Limit: 10000})
	if err != nil {
		h.t.Fatal(err)
	}
	var out []audit.Record
	for _, r := range all {
		if match(r) {
			out = append(out, r)
		}
	}
	return out
}

// waitStreams waits until n streams of the sandbox have a place.
func (h *harness) waitStreams(n int64) {
	h.t.Helper()
	waittest.Until(h.t, fmt.Sprintf("%d streams have a place", n), func() bool {
		return h.gw.impl.state(h.sb.ID).streams.Load() == n
	})
}

// waitRecord waits for an audit record that matches.
func (h *harness) waitRecord(desc string, match func(audit.Record) bool) audit.Record {
	h.t.Helper()
	deadline := time.Now().Add(waittest.Limit)
	for {
		if rs := h.records(match); len(rs) > 0 {
			return rs[0]
		}
		if time.Now().After(deadline) {
			all := h.records(func(audit.Record) bool { return true })
			h.t.Fatalf("no audit record: %s; records: %+v", desc, all)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func get(t *testing.T, c *http.Client, method, rawURL string, body io.Reader, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, string(b)
}

// rawRequest writes one HTTP/1.1 request on a connection and reads the
// answer.
func rawRequest(t *testing.T, c net.Conn, br *bufio.Reader, req string) (*http.Response, string) {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func placeholder(sb *Sandbox, service string) string {
	for _, b := range sb.Creds.Bindings {
		if b.Service == service {
			return b.Placeholder
		}
	}
	return ""
}

// signedBy tells if the server certificate of a response comes from the
// CA of the pool.
func signedBy(resp *http.Response, pool *x509.CertPool) bool {
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return false
	}
	_, err := resp.TLS.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: pool})
	return err == nil
}
