package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/textproto"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the transport of an https:// or an http:// host: the HTTP
// listener of the daemon, through a tunnel or a reverse proxy, or on this
// computer. It also has the extra headers that such a server can need.

// Limits of the extra headers. The daemon and most reverse proxies refuse
// a request with much larger headers.
const (
	maxHeaders     = 16
	maxHeaderName  = 128
	maxHeaderValue = 8 << 10
	maxHeaderTotal = 32 << 10
)

// maxGatewayBody is the part of an error answer that the client reads to
// find out if it comes from the daemon.
const maxGatewayBody = 64 << 10

// WithHeaders adds extra headers to each request to an https:// or an
// http:// host, for the server in front of the daemon. For example,
// Cloudflare Access reads the headers CF-Access-Client-Id and
// CF-Access-Client-Secret of a service token. The client sends the headers
// only to the host, also on the event stream and the WebSocket upgrades.
//
// Each header has one value. New refuses a header that the client or HTTP
// uses, for example Authorization, which has the token of the daemon (see
// CheckHeaderName). The errors never have a value. The last WithHeaders
// wins, and replaces all the headers of the one before. The variable
// SANDPIT_HEADERS does the same in NewFromEnv. Other hosts ignore the
// headers.
func WithHeaders(h http.Header) Option {
	h = h.Clone()
	return func(c *Client) { c.headers, c.headersFrom, c.headersErr = h, "", nil }
}

// ErrHeaders matches, with errors.Is, each error of New for extra headers
// that are not valid (WithHeaders, SANDPIT_HEADERS).
var ErrHeaders = errors.New("the extra headers are not valid")

// headersError is an error of the extra headers. It has the text of err,
// with the name of the variable of the headers in front.
type headersError struct {
	from string
	err  error
}

func (e *headersError) Error() string {
	if e.from != "" {
		return e.from + ": " + e.err.Error()
	}
	return e.err.Error()
}

func (e *headersError) Unwrap() error { return e.err }

// Is matches ErrHeaders.
func (e *headersError) Is(target error) bool { return target == ErrHeaders }

// extraHeaders returns the checked extra headers of the client.
func (c *Client) extraHeaders() (http.Header, error) {
	h, err := c.headers, c.headersErr
	if err == nil {
		h, err = checkHeaders(h)
	}
	if err != nil {
		return nil, &headersError{from: c.headersFrom, err: err}
	}
	return h, nil
}

// withEnvHeaders is WithHeaders for the text of SANDPIT_HEADERS.
func withEnvHeaders(text string) Option {
	h, err := parseHeaderLines(text)
	return func(c *Client) { c.headers, c.headersFrom, c.headersErr = h, EnvHeaders, err }
}

// parseHeaderLines reads one "Name: value" on each line. It ignores empty
// lines. The errors never have a part of the text, because it can have a
// secret.
func parseHeaderLines(text string) (http.Header, error) {
	h := http.Header{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("line %d has no colon; use one \"Name: value\" on each line", i+1)
		}
		h.Add(strings.TrimSpace(name), strings.TrimSpace(value))
	}
	return h, nil
}

// reservedHeaders are the headers that an extra header cannot have: the
// client, HTTP or the daemon uses them.
var reservedHeaders = []string{
	"Accept", "Accept-Encoding", "Authorization", "Connection", "Expect", "Host", "Idempotency-Key",
	"Keep-Alive", "Last-Event-Id", "Origin", "Range", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

// reservedPrefixes start the names of more headers that an extra header
// cannot have.
var reservedPrefixes = []string{"Content-", "If-", "Proxy-", "Sandpit-", "Sec-"}

// CheckHeaderName checks the name of an extra header (WithHeaders): 1 to
// 128 characters of an HTTP header name, and not a header that the client,
// HTTP or the daemon uses, for example Authorization or Host.
func CheckHeaderName(name string) error {
	if name == "" || len(name) > maxHeaderName {
		return fmt.Errorf("the name of a header must have 1 to %d characters", maxHeaderName)
	}
	for i := 0; i < len(name); i++ {
		if b := name[i]; !isAlnum(b) && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(b)) {
			return errors.New("the name of a header must have only letters, digits, - and _")
		}
	}
	canon := textproto.CanonicalMIMEHeaderKey(name)
	if canon == "Authorization" {
		return errors.New("the header Authorization has the token of the daemon; the server in front of the daemon must use another header")
	}
	if slices.Contains(reservedHeaders, canon) || slices.ContainsFunc(reservedPrefixes, func(p string) bool { return strings.HasPrefix(canon, p) }) {
		return fmt.Errorf("the client cannot set the header %s: HTTP or the daemon uses it", canon)
	}
	return nil
}

// checkHeaders checks the extra headers, and returns them with the names in
// their normal form. The errors never have a value.
func checkHeaders(h http.Header) (http.Header, error) {
	if len(h) > maxHeaders {
		return nil, fmt.Errorf("there are %d extra headers; the limit is %d", len(h), maxHeaders)
	}
	out, total := http.Header{}, 0
	for name, values := range h {
		if err := CheckHeaderName(name); err != nil {
			return nil, err
		}
		canon := textproto.CanonicalMIMEHeaderKey(name)
		if len(values) != 1 || out[canon] != nil {
			return nil, fmt.Errorf("the extra header %s must have one value", canon)
		}
		v := values[0]
		if v == "" || v != strings.TrimSpace(v) {
			return nil, fmt.Errorf("the value of the header %s is empty, or it has a space at its start or its end", canon)
		}
		if len(v) > maxHeaderValue {
			return nil, fmt.Errorf("the value of the header %s is longer than %d bytes", canon, maxHeaderValue)
		}
		for i := 0; i < len(v); i++ {
			if v[i] < ' ' || v[i] >= 0x7f {
				return nil, fmt.Errorf("the value of the header %s has a character that is not allowed: use only visible ASCII characters and spaces", canon)
			}
		}
		if total += len(canon) + len(v); total > maxHeaderTotal {
			return nil, fmt.Errorf("the extra headers are longer than %d bytes", maxHeaderTotal)
		}
		out[canon] = []string{v}
	}
	return out, nil
}

// parseHTTPHost reads https://host[:port] or http://host:port. Plain HTTP
// is only for this computer: the token and the data have no encryption.
func parseHTTPHost(h string) (daemonHost, error) {
	scheme, form := "https://", "https://host[:port]"
	if strings.HasPrefix(h, "http://") {
		scheme, form = "http://", "http://127.0.0.1:port"
	}
	u, err := parseRemoteURL(h, scheme, form)
	if err != nil {
		return daemonHost{}, err
	}
	if u.User != nil {
		return daemonHost{}, hostError(scheme, "the value must not have a user or a password; the token identifies you, and extra headers can log in to the server in front of the daemon")
	}
	if u.Path != "" && u.Path != "/" {
		return daemonHost{}, hostError(scheme, "the value must not have a path; use %s", form)
	}
	out := daemonHost{kind: hostHTTP, plain: scheme == "http://"}
	if out.hostname, err = checkHostname(u, scheme); err != nil {
		return daemonHost{}, err
	}
	if out.port = u.Port(); out.port != "" && !validPort(out.port) {
		return daemonHost{}, hostError(scheme, "the port must be a number from 1 to 65535")
	}
	if !out.plain {
		if out.port == "443" {
			out.port = ""
		}
		return out, nil
	}
	if !loopbackName(out.hostname) {
		return daemonHost{}, hostError(scheme, "http:// is only for this computer (127.0.0.1, [::1] or localhost), because it has no encryption; use https:// for another computer")
	}
	if out.port == "" {
		return daemonHost{}, hostError(scheme, "the value has no port; use %s", form)
	}
	return out, nil
}

// loopbackName tells if a host name is this computer: localhost, or a
// loopback address.
func loopbackName(name string) bool {
	if strings.EqualFold(name, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(name)
	return err == nil && a.IsLoopback() && !a.Is4In6()
}

// httpTransport is the transport of an https:// or an http:// host. It has
// HTTP/1.1 only, because the WebSockets need it. An http:// host uses no
// proxy, and connects only to a loopback address.
func httpTransport(h daemonHost) *http.Transport {
	d := &net.Dialer{Timeout: dialTimeout}
	t := &http.Transport{
		DialContext:         d.DialContext,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}},
		TLSHandshakeTimeout: tlsDialTimeout,
		DisableCompression:  true,
		MaxIdleConns:        8,
		IdleConnTimeout:     30 * time.Second,
		ForceAttemptHTTP2:   false,
	}
	if h.plain {
		// The name localhost can have another address in the hosts file.
		d.Control = func(_, address string, _ syscall.RawConn) error {
			if a, err := netip.ParseAddrPort(address); err != nil || !a.Addr().IsLoopback() {
				return errors.New("http:// is only for this computer, and the address of the host is not a loopback address")
			}
			return nil
		}
	} else {
		t.Proxy = http.ProxyFromEnvironment
	}
	return t
}

// GatewayError tells that the server in front of the daemon answered a
// request, and not the daemon. Only an https:// or an http:// host can have
// such a server, for example a tunnel, a reverse proxy or a login page. When
// that server has no answer of the daemon (an HTTP status from 500), the
// error is an UnreachableError that wraps the GatewayError. A time-out of
// that server (TimedOut) is not an UnreachableError, because the daemon then
// usually has the request.
type GatewayError struct {
	// Host is the host of the daemon, as Client.Host gives it.
	Host string
	// Status is the HTTP status of the answer.
	Status int
}

// SignIn tells if the server asks for a login, or refuses the login of the
// extra headers.
func (e *GatewayError) SignIn() bool {
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired:
		return true
	}
	return e.Status < 400
}

// TimedOut tells if the server did not wait for the answer of the daemon.
// The daemon can still do the work of the request.
func (e *GatewayError) TimedOut() bool {
	return e.Status == http.StatusGatewayTimeout || e.Status == statusCloudflareTimeout
}

// statusCloudflareTimeout is the status of Cloudflare for an answer that
// takes too long.
const statusCloudflareTimeout = 524

func (e *GatewayError) Error() string {
	const server = "the server in front of the Sandpit daemon at "
	switch {
	case e.SignIn():
		return fmt.Sprintf("%s%s asks for a login (HTTP %d)", server, e.Host, e.Status)
	case e.Status == http.StatusRequestEntityTooLarge:
		return fmt.Sprintf("%s%s does not accept so much data in one request (HTTP %d)", server, e.Host, e.Status)
	case e.TimedOut():
		return fmt.Sprintf("%s%s did not wait for the answer of the daemon (HTTP %d)", server, e.Host, e.Status)
	}
	return fmt.Sprintf("%s%s answered HTTP %d, and not the daemon", server, e.Host, e.Status)
}

// withGatewayClient returns a copy of hc for an https:// or an http:// host:
// it adds the extra headers, and finds the answers that do not come from the
// daemon. It does not change hc.
func withGatewayClient(hc *http.Client, h daemonHost, headers http.Header) *http.Client {
	out := *hc
	base := hc.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	out.Transport = &gatewayTransport{base: base, host: h, headers: headers}
	return &out
}

// gatewayTransport sends the requests of an https:// or an http:// host.
type gatewayTransport struct {
	base    http.RoundTripper
	host    daemonHost
	headers http.Header
}

// RoundTrip implements http.RoundTripper. It does not change req: it adds
// the headers to a copy. A request to another host gets no extra header.
func (t *gatewayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || req.URL.Host != urlHost(t.host.hostname, t.host.port) {
		return t.base.RoundTrip(req)
	}
	if req.URL.Scheme+"://" != t.host.scheme() {
		return nil, fmt.Errorf("the daemon host takes only %s requests; build the URL from Client.BaseURL", t.host.scheme())
	}
	var connected atomic.Bool
	ctx := httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GetConn: func(string) { connected.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	r := req.Clone(ctx)
	for name, values := range t.headers {
		r.Header[name] = values
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		if connected.Load() || req.Context().Err() != nil || errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, &UnreachableError{Socket: t.host.String(), Err: err}
	}
	if err := t.checkAnswer(resp); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

// checkAnswer returns an error for an answer that does not come from the
// daemon. The daemon sends no redirect and no web page, and its errors are
// JSON.
func (t *gatewayTransport) checkAnswer(resp *http.Response) error {
	ge := &GatewayError{Host: t.host.String(), Status: resp.StatusCode}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case resp.StatusCode < 200:
		return nil
	case resp.StatusCode < 300:
		if kind == "text/html" {
			return ge
		}
		return nil
	case resp.StatusCode < 400:
		return ge
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxGatewayBody))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), resp.Body), resp.Body}
	var ae api.Error
	if json.Unmarshal(body, &ae) == nil && ae.Code != "" && ae.Message != "" {
		return nil
	}
	if resp.StatusCode >= 500 && !ge.TimedOut() {
		return &UnreachableError{Socket: ge.Host, Err: ge}
	}
	// The HTTP server of the daemon answers a request that is not valid, for
	// example one with too many headers, with plain text.
	if kind == "text/plain" && !ge.SignIn() && resp.StatusCode != http.StatusNotFound {
		return nil
	}
	return ge
}

// CloseIdleConnections closes the idle connections of the transport below.
func (t *gatewayTransport) CloseIdleConnections() {
	if ci, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		ci.CloseIdleConnections()
	}
}
