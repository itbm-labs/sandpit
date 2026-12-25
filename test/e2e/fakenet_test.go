//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http/httpproxy"
)

// fakeNames are the host names that a FakeNet serves itself. A name that a
// guest uses through the gateway must resolve to public addresses on the
// host: the gateway resolves and checks each name before it sends it to the
// upstream proxy. The IANA example domains and the API hosts of the
// credential services always resolve. The names in the reserved top-level
// domain .test do not resolve (see fakeMCPName).
var fakeNames = []string{
	"example.com", "www.example.com", "example.net", "example.org",
	"api.anthropic.com", "api.openai.com", "api.github.com", "github.com",
	// The API hosts of the AWS service and of the Copilot, Kiro, OpenCode,
	// Cursor, Factory Droid and Grok Build agents.
	"bedrock-runtime.us-east-1.amazonaws.com", "api.individual.githubcopilot.com",
	"q.us-east-1.amazonaws.com", "models.opencode.ai", "opencode.ai",
	"api2.cursor.sh", "api.factory.ai", "api.x.ai",
	// The login, token and API hosts of the OAuth providers: Anthropic,
	// OpenAI and Google. A test serves them with Handle.
	"platform.claude.com", "claude.com", "console.anthropic.com", "claude.ai",
	"auth.openai.com", "chatgpt.com",
	"accounts.google.com", "oauth2.googleapis.com", "cloudcode-pa.googleapis.com",
	// The registry hosts of Docker Hub and of the GitHub container
	// registry. A test serves them with Handle. Before that, the proxy
	// connects to the real registries: the daemon pulls its templates
	// through the proxy too.
	"index.docker.io", "registry-1.docker.io", "auth.docker.io", "ghcr.io",
	// The fake MCP server, kit token endpoint, event collectors and Vault
	// server. A test serves them with Handle.
	fakeMCPName, fakeKitOAuthName, fakeOTLPName, fakeSinkName, fakeVaultName,
	untrustedName,
}

// registryNames are the registries of fakeNames (see serves).
var registryNames = []string{"index.docker.io", "registry-1.docker.io", "auth.docker.io", "ghcr.io"}

// untrustedName is a name of fakeNames whose certificate comes from a CA
// that neither the gateway nor the guests trust.
const untrustedName = "www.example.org"

// The host names of the fake MCP server, kit token endpoint, event
// collectors and Vault server. A test serves each one with Handle. The
// names are in the reserved top-level domain .test, so they do not
// resolve on the host. The gateway refuses a name that it cannot resolve,
// so a guest cannot get to these names through the gateway. A client on
// the host gets to them through ProxyURL or Client, because the proxy
// serves each name of fakeNames with no lookup.
const (
	// fakeMCPName is the fake remote MCP server, with OAuth.
	fakeMCPName = "mcp.example.test"
	// fakeKitOAuthName is the fake token endpoint of a kit credential.
	fakeKitOAuthName = "kit-oauth.example.test"
	// fakeOTLPName is the fake OpenTelemetry collector of the event sinks.
	fakeOTLPName = "otlp.example.test"
	// fakeSinkName is the fake HTTP collector of the event sinks.
	fakeSinkName = "sink.example.test"
	// fakeVaultName is the fake Vault server of the vault credential
	// helper.
	fakeVaultName = "vault.example.test"
)

// FakeNet is a small copy of the internet for the network tests, so that
// they do not depend on public servers. It has:
//
//   - a test CA,
//   - a TLS server (HTTP/1.1 and HTTP/2) with a certificate of the test CA
//     for each name of fakeNames, except untrustedName,
//   - a plain HTTP server,
//   - a TCP echo server,
//   - an HTTP proxy for network.upstream_proxy. For a name of fakeNames, it
//     sends CONNECT to port 443 to the TLS server, CONNECT to port 80 to the
//     HTTP server, CONNECT to other ports to the echo server, and serves
//     absolute http URLs itself. It sends all other traffic to the real
//     network: directly, or through the proxy of HTTPS_PROXY and HTTP_PROXY
//     of the test environment.
//
// The HTTP servers answer each request with a JSON EchoResponse, and keep
// a record of the request (see Requests and RequestsTo). Handle sets a
// handler of the test for one host in place of the echo handler.
type FakeNet struct {
	// CAFile is a PEM file with the test CA and the certificates of
	// SANDPIT_E2E_UPSTREAM_CA. Write it to network.upstream_ca_file, so
	// that the gateway and the guests trust the servers.
	CAFile string
	// ProxyURL is the URL of the proxy, for network.upstream_proxy.
	ProxyURL string
	// Token is a random value in each answer of the servers.
	Token string

	names map[string]bool
	// others are more names that Handle accepts: a server that is not of
	// the FakeNet gives their requests to handler (see newOfflineProxy).
	others   []string
	tlsAddr  string
	httpAddr string
	echoAddr string
	handler  http.Handler
	parent   func(*url.URL) (*url.URL, error)
	outbound *http.Transport

	mu       sync.Mutex
	reqs     []SeenRequest
	connects []string
	closers  []io.Closer
	// handlers are the handlers that Handle set, by host name.
	handlers map[string]http.Handler
}

// SeenRequest is the record of a request that a server of a FakeNet got.
// It holds secret values that the gateway injected, so a test must not
// write a record to the test log.
type SeenRequest struct {
	// Host is the Host header, in lower case with no port.
	Host   string
	Method string
	// Path is the path with the query.
	Path string
	// Query is the parsed query of Path.
	Query url.Values
	TLS   bool
	// Proto is the protocol, for example HTTP/1.1 or HTTP/2.0.
	Proto  string
	Header http.Header
	// Body is the start of the body: at most maxSeenBody bytes.
	Body string
	// BodySize is the size of the whole body in bytes.
	BodySize int64
	// BodySHA256 is the SHA-256 of the whole body, in lower-case hex. Use
	// sha256Hex to make the value to compare.
	BodySHA256 string
}

// Sizes of the copies of a request body.
const (
	// maxSeenBody is the most body that a SeenRequest keeps.
	maxSeenBody = 64 << 10
	// maxEchoBody is the most body that an EchoResponse has.
	maxEchoBody = 1 << 20
	// maxHandleBody is the most body that a handler of Handle gets. The
	// FakeNet reads the whole body before it calls the handler.
	maxHandleBody = 16 << 20
)

// EchoResponse is the body of each answer of the HTTP servers.
type EchoResponse struct {
	Server  string              `json:"server"`
	Token   string              `json:"token"`
	Host    string              `json:"host"`
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	TLS     bool                `json:"tls"`
	Proto   string              `json:"proto"`
	Headers map[string][]string `json:"headers"`
	Body    string              `json:"body"`
}

// echoServerName is the value of EchoResponse.Server.
const echoServerName = "sandpit-e2e-fakenet"

// NewFakeNet starts a FakeNet. The cleanup stops it.
func NewFakeNet(t testing.TB) *FakeNet {
	t.Helper()
	var tok [8]byte
	_, _ = rand.Read(tok[:])
	f := &FakeNet{
		Token:    hex.EncodeToString(tok[:]),
		names:    map[string]bool{},
		parent:   httpproxy.FromEnvironment().ProxyFunc(),
		handlers: map[string]http.Handler{},
	}
	for _, n := range fakeNames {
		f.names[n] = true
	}
	t.Cleanup(f.close)
	f.handler = http.HandlerFunc(f.route)
	f.outbound = &http.Transport{
		Proxy:               func(r *http.Request) (*url.URL, error) { return f.parent(r.URL) },
		TLSHandshakeTimeout: 15 * time.Second,
	}

	caCert, caKey := newTestCA(t)
	var trusted []string
	for _, n := range fakeNames {
		if n != untrustedName {
			trusted = append(trusted, n)
		}
	}
	leaf := newLeaf(t, caCert, caKey, trusted)
	otherCA, otherKey := newTestCA(t)
	untrusted := newLeaf(t, otherCA, otherKey, []string{untrustedName})

	// The CA file: the test CA, then the CA of the test host.
	pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caCert.Raw})
	if suite.upstreamCA != "" {
		b, err := os.ReadFile(suite.upstreamCA)
		if err != nil {
			t.Fatalf("read SANDPIT_E2E_UPSTREAM_CA: %v", err)
		}
		pemData = append(append(pemData, '\n'), b...)
	}
	f.CAFile = filepath.Join(t.TempDir(), "upstream-ca.pem")
	if err := os.WriteFile(f.CAFile, pemData, 0o644); err != nil {
		t.Fatal(err)
	}

	f.tlsAddr = f.serve(t, &http.Server{
		Handler: f.handler,
		TLSConfig: &tls.Config{
			GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
				if strings.EqualFold(hello.ServerName, untrustedName) {
					return &untrusted, nil
				}
				return &leaf, nil
			},
			NextProtos: []string{"h2", "http/1.1"},
		},
	}, true)
	f.httpAddr = f.serve(t, &http.Server{Handler: f.handler}, false)
	f.echoAddr = f.serveEchoTCP(t)
	proxyAddr := f.serve(t, &http.Server{Handler: http.HandlerFunc(f.serveProxy)}, false)
	f.ProxyURL = "http://" + proxyAddr
	return f
}

// Client returns an HTTP client for the test process. It sends each
// request through the proxy of the FakeNet, and trusts the certificates of
// CAFile. The cleanup closes its idle connections.
func (f *FakeNet) Client(t testing.TB) *http.Client {
	t.Helper()
	pemData, err := os.ReadFile(f.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemData) {
		t.Fatal("the CA file of the FakeNet has no certificate")
	}
	proxy, err := url.Parse(f.ProxyURL)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{
		Proxy:               http.ProxyURL(proxy),
		TLSClientConfig:     &tls.Config{RootCAs: pool},
		TLSHandshakeTimeout: 15 * time.Second,
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}
}

// Settings returns the daemon settings that send the traffic of the
// gateway through the FakeNet.
func (f *FakeNet) Settings() map[string]any {
	return map[string]any{"network": map[string]any{
		"upstream_proxy":   f.ProxyURL,
		"upstream_ca_file": f.CAFile,
	}}
}

func (f *FakeNet) close() {
	f.mu.Lock()
	cs := f.closers
	f.closers = nil
	f.mu.Unlock()
	for _, c := range cs {
		_ = c.Close()
	}
	f.outbound.CloseIdleConnections()
}

func (f *FakeNet) addCloser(c io.Closer) {
	f.mu.Lock()
	f.closers = append(f.closers, c)
	f.mu.Unlock()
}

// serve starts srv on a new loopback port and returns the address.
func (f *FakeNet) serve(t testing.TB, srv *http.Server, useTLS bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.ReadHeaderTimeout = 30 * time.Second
	// The tests make failed TLS handshakes on purpose.
	srv.ErrorLog = log.New(io.Discard, "", 0)
	f.addCloser(srv)
	go func() {
		if useTLS {
			_ = srv.ServeTLS(ln, "", "")
		} else {
			_ = srv.Serve(ln)
		}
	}()
	return ln.Addr().String()
}

// serveEchoTCP starts the TCP echo server: it reads one line, writes
// "echo TOKEN LINE" and closes the connection.
func (f *FakeNet) serveEchoTCP(t testing.TB) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.addCloser(ln)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(time.Minute))
				line, err := bufio.NewReader(c).ReadString('\n')
				if err != nil && line == "" {
					return
				}
				fmt.Fprintf(c, "echo %s %s\n", f.Token, strings.TrimRight(line, "\r\n"))
			}()
		}
	}()
	return ln.Addr().String()
}

// Handle makes the FakeNet send each request for host to h, in place of
// the echo handler. Use it to serve a fake login or registry host for one
// test. Host must be a name of fakeNames. Case is not important.
//
// The TLS server serves host with the certificate of the test CA, so that
// the gateway and the guests trust it (untrustedName keeps its other CA).
// The plain HTTP server and the absolute URLs of the proxy also go to h.
// The FakeNet keeps a record of each request before it calls h (see
// Requests). It reads the whole body first: h gets a body of at most
// maxHandleBody bytes, and a larger body gets status 413.
//
// A nil h sets the echo handler again. Handle panics when host is not in
// fakeNames, as http.ServeMux.Handle does for a bad pattern.
func (f *FakeNet) Handle(host string, h http.Handler) {
	host = strings.ToLower(host)
	if !f.names[host] && !slices.Contains(f.others, host) {
		panic(fmt.Sprintf("fakenet: Handle: %q is not in fakeNames", host))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if h == nil {
		delete(f.handlers, host)
		return
	}
	f.handlers[host] = h
}

// serves tells if the FakeNet is the server of host: a name of fakeNames,
// and for a registry only when Handle set its handler.
func (f *FakeNet) serves(host string) bool {
	if !slices.Contains(registryNames, host) {
		return f.names[host]
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.handlers[host] != nil
}

// route sends a request to the handler of its host (see Handle), or to the
// echo handler.
func (f *FakeNet) route(w http.ResponseWriter, r *http.Request) {
	host := requestHost(r)
	f.mu.Lock()
	h := f.handlers[host]
	f.mu.Unlock()
	if h == nil {
		f.serveEcho(w, r)
		return
	}
	// Read the whole body for the record, then give the same bytes to h.
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHandleBody+1))
	if err != nil {
		http.Error(w, "fakenet: cannot read the request body", http.StatusBadRequest)
		return
	}
	if len(body) > maxHandleBody {
		http.Error(w, fmt.Sprintf("fakenet: the request body is larger than %d bytes", maxHandleBody), http.StatusRequestEntityTooLarge)
		return
	}
	f.record(r, host, body, int64(len(body)), sha256Hex(body))
	r.Body = io.NopCloser(bytes.NewReader(body))
	h.ServeHTTP(w, r)
}

// requestHost returns the Host header of r, in lower case with no port.
func requestHost(r *http.Request) string {
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return host
}

// record keeps a record of the request r. Body is the start of the body (or
// all of it), and size and sum are the size and the SHA-256 (lower-case
// hex) of the whole body.
func (f *FakeNet) record(r *http.Request, host string, body []byte, size int64, sum string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, SeenRequest{
		Host:       host,
		Method:     r.Method,
		Path:       r.URL.RequestURI(),
		Query:      r.URL.Query(),
		TLS:        r.TLS != nil,
		Proto:      r.Proto,
		Header:     r.Header.Clone(),
		Body:       string(body[:min(len(body), maxSeenBody)]),
		BodySize:   size,
		BodySHA256: sum,
	})
}

// serveEcho answers a request with an EchoResponse. The answer also has
// the auth headers of the request in X-Echo-* headers, so that a test can
// check that the gateway removes secrets from response headers.
func (f *FakeNet) serveEcho(w http.ResponseWriter, r *http.Request) {
	// Read the whole body for its size and hash, and keep its start.
	sum := sha256.New()
	head := &headBuffer{max: maxEchoBody}
	size, _ := io.Copy(io.MultiWriter(sum, head), r.Body)
	body := head.b
	host := requestHost(r)
	f.record(r, host, body, size, hex.EncodeToString(sum.Sum(nil)))
	resp := EchoResponse{
		Server:  echoServerName,
		Token:   f.Token,
		Host:    host,
		Method:  r.Method,
		Path:    r.URL.RequestURI(),
		TLS:     r.TLS != nil,
		Proto:   r.Proto,
		Headers: r.Header,
		Body:    string(body),
	}
	for _, k := range []string{"X-Api-Key", "Authorization"} {
		if v := r.Header.Get(k); v != "" {
			w.Header().Set("X-Echo-"+k, v)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-E2e-Token", f.Token)
	out, _ := json.Marshal(resp)
	out = append(out, '\n')
	q := r.URL.Query()
	// gzip=1 compresses the answer, also when the client did not ask for
	// it.
	if q.Get("gzip") == "1" {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		_, _ = zw.Write(out)
		_ = zw.Close()
		out = b.Bytes()
		w.Header().Set("Content-Encoding", "gzip")
	}
	code := http.StatusOK
	if s := q.Get("status"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 200 && n <= 599 {
			code = n
		}
	}
	w.WriteHeader(code)
	// split=N writes the answer in parts of N bytes, each one sent at
	// once, so that a value in the answer crosses the parts.
	n, _ := strconv.Atoi(q.Get("split"))
	if n <= 0 {
		n = len(out)
	}
	fl, _ := w.(http.Flusher)
	for len(out) > 0 {
		k := min(n, len(out))
		if _, err := w.Write(out[:k]); err != nil {
			return
		}
		out = out[k:]
		if fl != nil {
			fl.Flush()
		}
	}
}

// headBuffer keeps the first max bytes that it gets, and drops the rest.
type headBuffer struct {
	max int
	b   []byte
}

func (h *headBuffer) Write(p []byte) (int, error) {
	if n := h.max - len(h.b); n > 0 {
		h.b = append(h.b, p[:min(n, len(p))]...)
	}
	return len(p), nil
}

// sha256Hex returns the SHA-256 of b in lower-case hex, as in
// SeenRequest.BodySHA256.
func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// serveProxy is the upstream proxy of the gateway.
func (f *FakeNet) serveProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		f.serveConnect(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Host == "" {
		http.Error(w, "fakenet: send CONNECT or an absolute URL", http.StatusBadRequest)
		return
	}
	host := strings.ToLower(r.URL.Hostname())
	f.mu.Lock()
	f.connects = append(f.connects, "GET-ABS "+r.URL.Host)
	f.mu.Unlock()
	if f.serves(host) {
		f.handler.ServeHTTP(w, r)
		return
	}
	// Another host: send the request to the real network.
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Header.Del("Proxy-Connection")
	out.Header.Del("Proxy-Authorization")
	resp, err := f.outbound.RoundTrip(out)
	if err != nil {
		http.Error(w, "fakenet: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (f *FakeNet) serveConnect(w http.ResponseWriter, r *http.Request) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "fakenet: bad CONNECT target", http.StatusBadRequest)
		return
	}
	host = strings.ToLower(host)
	f.mu.Lock()
	f.connects = append(f.connects, "CONNECT "+r.Host)
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var up net.Conn
	if f.serves(host) {
		addr := f.echoAddr
		switch port {
		case "443":
			addr = f.tlsAddr
		case "80":
			addr = f.httpAddr
		}
		var dl net.Dialer
		up, err = dl.DialContext(ctx, "tcp", addr)
	} else {
		up, err = f.dialOut(ctx, r.Host)
	}
	if err != nil {
		http.Error(w, "fakenet: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "fakenet: no hijack", http.StatusInternalServerError)
		return
	}
	c, brw, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		c.Close()
		up.Close()
		return
	}
	go splice(c, brw.Reader, up)
}

// dialOut dials hostPort on the real network, through the proxy of the
// test environment when it has one.
func (f *FakeNet) dialOut(ctx context.Context, hostPort string) (net.Conn, error) {
	p, err := f.parent(&url.URL{Scheme: "https", Host: hostPort})
	if err != nil {
		return nil, err
	}
	var dl net.Dialer
	if p == nil {
		return dl.DialContext(ctx, "tcp", hostPort)
	}
	addr := p.Host
	if p.Port() == "" {
		addr = net.JoinHostPort(p.Hostname(), "80")
	}
	c, err := dl.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: hostPort}, Host: hostPort, Header: http.Header{}}
	if u := p.User; u != nil {
		pw, _ := u.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+pw)))
	}
	if err := req.Write(c); err != nil {
		c.Close()
		return nil, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		c.Close()
		return nil, fmt.Errorf("the proxy of the test host refused CONNECT %s: %s", hostPort, resp.Status)
	}
	_ = c.SetDeadline(time.Time{})
	return &bufConn{Conn: c, r: br}, nil
}

// bufConn is a connection with bytes that a reader already holds.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// splice copies between the client (with its buffered reader) and the
// upstream until both sides end.
func splice(c net.Conn, cr *bufio.Reader, up net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(up, cr)
		if cw, ok := up.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(c, up)
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}()
	<-done
	<-done
	c.Close()
	up.Close()
}

// Requests returns a copy of the records of the requests that the servers
// got, the oldest first.
func (f *FakeNet) Requests() []SeenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

// RequestsTo returns the records of the requests to one host, the oldest
// first. The host has no port. Case is not important.
func (f *FakeNet) RequestsTo(host string) []SeenRequest {
	host = strings.ToLower(host)
	var out []SeenRequest
	for _, r := range f.Requests() {
		if r.Host == host {
			out = append(out, r)
		}
	}
	return out
}

// LastRequestTo returns the record of the last request to host. It fails
// the test when the servers got no request to host. A server records a
// request before it sends the answer, so the record of a request that has
// an answer is always there.
func (f *FakeNet) LastRequestTo(t testing.TB, host string) SeenRequest {
	t.Helper()
	reqs := f.RequestsTo(host)
	if len(reqs) == 0 {
		t.Fatalf("the fake servers got no request to %s", host)
	}
	return reqs[len(reqs)-1]
}

// WaitRequestsTo waits until the servers got at least n requests to host,
// and returns the records of all requests to host. It fails the test at
// the timeout. Use it when the test does not wait for the answer, for
// example for a request of an agent in the background.
func (f *FakeNet) WaitRequestsTo(t testing.TB, host string, n int, timeout time.Duration) []SeenRequest {
	t.Helper()
	var reqs []SeenRequest
	Poll(t, timeout, fmt.Sprintf("the fake servers get %d requests to %s", n, host), func() error {
		if reqs = f.RequestsTo(host); len(reqs) < n {
			return fmt.Errorf("%d requests so far", len(reqs))
		}
		return nil
	})
	return reqs
}

// Connects returns the CONNECT targets and absolute URL hosts that the
// proxy got, for example "CONNECT example.com:443".
func (f *FakeNet) Connects() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.connects)
}

// ParseEcho reads an EchoResponse, and checks that it comes from this
// FakeNet.
func (f *FakeNet) ParseEcho(out string) (EchoResponse, error) {
	var e EchoResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &e); err != nil {
		return e, fmt.Errorf("the answer is not an answer of the fake servers: %v\n%s", err, out)
	}
	if e.Server != echoServerName || e.Token != f.Token {
		return e, fmt.Errorf("the answer does not come from this fake network: %s", out)
	}
	return e, nil
}

// newTestCA makes a CA certificate and key for one test.
func newTestCA(t testing.TB) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          randSerial(t),
		Subject:               pkix.Name{CommonName: "Sandpit e2e test CA", Organization: []string{"Sandpit e2e"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

// newLeaf makes a server certificate for names, signed by the CA.
func newLeaf(t testing.TB, ca *x509.Certificate, caKey *ecdsa.PrivateKey, names []string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: randSerial(t),
		Subject:      pkix.Name{CommonName: names[0]},
		DNSNames:     names,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der, ca.Raw}, PrivateKey: key}
}

func randSerial(t testing.TB) *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestFakeNetHandle checks that Handle sends the requests for one host to
// the handler of the test, and that the FakeNet keeps their records. It
// needs no backend, so it runs also when the other tests skip.
func TestFakeNetHandle(t *testing.T) {
	f := NewFakeNet(t)
	c := f.Client(t)
	do := func(method, target, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, target, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("%s %s: read the answer: %v", method, target, err)
		}
		return resp.StatusCode, string(b)
	}

	const host = "platform.claude.com"
	var calls atomic.Int32
	f.Handle("Platform.Claude.COM", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, "handled %s %s %q tls=%v", r.Method, r.URL.Path, b, r.TLS != nil)
	}))

	// A TLS request goes to the handler with its whole body, and the
	// FakeNet keeps the record.
	body := "grant_type=authorization_code&code=e2e-code"
	code, out := do(http.MethodPost, "https://"+host+"/v1/oauth/token?x=1", body)
	if want := fmt.Sprintf("handled POST /v1/oauth/token %q tls=true", body); code != http.StatusCreated || out != want {
		t.Errorf("handled TLS request: status %d, answer %q; want %d, %q", code, out, http.StatusCreated, want)
	}
	r := f.LastRequestTo(t, host)
	switch {
	case r.Method != http.MethodPost || r.Path != "/v1/oauth/token?x=1" || r.Query.Get("x") != "1" || !r.TLS:
		t.Errorf("record: method %s, path %s, TLS %v", r.Method, r.Path, r.TLS)
	case r.Body != body || r.BodySize != int64(len(body)) || r.BodySHA256 != sha256Hex([]byte(body)):
		t.Errorf("record: body size %d, SHA-256 %s; want %d, %s", r.BodySize, r.BodySHA256, len(body), sha256Hex([]byte(body)))
	}

	// An absolute http URL at the proxy goes to the handler too.
	code, out = do(http.MethodGet, "http://"+host+"/plain", "")
	if want := `handled GET /plain "" tls=false`; code != http.StatusCreated || out != want {
		t.Errorf("handled plain request: status %d, answer %q; want %q", code, out, want)
	}

	// The other names keep the echo handler.
	if _, out := do(http.MethodGet, "https://claude.com/echo", ""); !isEcho(f, out) {
		t.Errorf("https://claude.com: the answer does not come from the echo handler: %q", out)
	}

	// A body larger than maxHandleBody gets status 413, and the handler
	// does not see it.
	before := calls.Load()
	code, _ = do(http.MethodPost, "https://"+host+"/big", strings.Repeat("a", maxHandleBody+1))
	if code != http.StatusRequestEntityTooLarge || calls.Load() != before {
		t.Errorf("large body: status %d, handler calls %d; want %d, 0", code, calls.Load()-before, http.StatusRequestEntityTooLarge)
	}

	// A nil handler sets the echo handler again.
	f.Handle(host, nil)
	if _, out := do(http.MethodGet, "https://"+host+"/again", ""); !isEcho(f, out) {
		t.Errorf("https://%s after Handle with nil: the answer does not come from the echo handler: %q", host, out)
	}

	// A name that is not in fakeNames panics.
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Handle of a name that is not in fakeNames did not panic")
			}
		}()
		f.Handle("sandpit-e2e.invalid", http.NotFoundHandler())
	}()
}

// isEcho tells if out is an EchoResponse of f.
func isEcho(f *FakeNet, out string) bool {
	_, err := f.ParseEcho(out)
	return err == nil
}
