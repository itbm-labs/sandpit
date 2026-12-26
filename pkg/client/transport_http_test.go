package client

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// The values of the extra headers of the tests.
const (
	testGateID     = "laptop.access"
	testGateSecret = "hunter2-not-for-logs"
)

// testHeaders are the extra headers that testGate needs. The names are not
// in their normal form.
func testHeaders() http.Header {
	return http.Header{"CF-Access-Client-Id": {testGateID}, "cf-access-client-secret": {testGateSecret}}
}

// toDaemon is a reverse proxy to the socket of a fake daemon.
func toDaemon(srv *clienttest.Server) http.Handler {
	p := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "sandpitd"})
	p.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialDaemon(ctx, srv.Socket)
	}}
	p.FlushInterval = -1
	return p
}

// testGate is a server in front of a daemon: a request with no extra
// headers gets a redirect to a login page, as with Cloudflare Access.
func testGate(next http.Handler, login string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cf-Access-Client-Id") != testGateID || r.Header.Get("Cf-Access-Client-Secret") != testGateSecret {
			http.Redirect(w, r, login, http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// httpBase returns the transport of an https:// or an http:// client.
func httpBase(t *testing.T, c *Client) *http.Transport {
	t.Helper()
	rt := c.hc.Transport
	if tt, ok := rt.(*tokenTransport); ok {
		rt = tt.base
	}
	return rt.(*gatewayTransport).base.(*http.Transport)
}

// newHTTPSClient returns a client for ts that trusts its certificate.
func newHTTPSClient(t *testing.T, ts *httptest.Server, opts ...Option) *Client {
	t.Helper()
	c, err := New(ts.URL, opts...)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	httpBase(t, c).TLSClientConfig.RootCAs = pool
	t.Cleanup(c.CloseIdleConnections)
	return c
}

// The https:// transport carries the API calls, the event stream and the
// WebSockets through a server that needs extra headers. The token and the
// headers go with each request.
func TestHTTPSTransport(t *testing.T) {
	srv := clienttest.New(t)
	ts := httptest.NewTLSServer(testGate(toDaemon(srv), "/login"))
	defer ts.Close()
	c := newHTTPSClient(t, ts, WithToken(testToken), WithHeaders(testHeaders()))
	addr := strings.TrimPrefix(ts.URL, "https://")
	if !c.Remote() || c.Socket() != "" || c.Host() != ts.URL || c.BaseURL() != ts.URL || c.wsURL("/x") != "wss://"+addr+"/x" {
		t.Errorf("remote %v, socket %q, host %q, base %q", c.Remote(), c.Socket(), c.Host(), c.BaseURL())
	}
	checkTokenOnAllKinds(t, c, srv, testToken)

	// The transport sends nothing over plain HTTP to the same address.
	if _, err := c.HTTPClient().Get("http://" + addr + "/v1/system/health"); err == nil || !strings.Contains(err.Error(), "only https:// requests") {
		t.Errorf("plain HTTP: %v", err)
	}
}

// The http:// transport connects to this computer, with no proxy.
func TestHTTPTransport(t *testing.T) {
	srv := clienttest.New(t)
	ts := httptest.NewServer(toDaemon(srv))
	defer ts.Close()
	for _, host := range []string{ts.URL, strings.Replace(ts.URL, "127.0.0.1", "localhost", 1)} {
		c, err := New(host, WithToken(testToken))
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseIdleConnections()
		if httpBase(t, c).Proxy != nil {
			t.Error("an http:// host uses a proxy")
		}
		if !c.Remote() || c.Host() != host || c.BaseURL() != host {
			t.Errorf("remote %v, host %q, base %q", c.Remote(), c.Host(), c.BaseURL())
		}
		if _, err := c.Health(context.Background()); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
	c, err := New(ts.URL, WithToken(testToken))
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	checkTokenOnAllKinds(t, c, srv, testToken)

	// A name of this computer that has another address gets no request. The
	// address is for documentation, and the check comes before the
	// connection.
	conn, err := httpBase(t, c).DialContext(context.Background(), "tcp", "192.0.2.1:80")
	if err == nil {
		conn.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "not a loopback address") {
		t.Errorf("dial of another computer: %v", err)
	}
}

// The token and the extra headers go only to the daemon host, and the
// client follows no redirect.
func TestHTTPNoRedirect(t *testing.T) {
	var other atomic.Int64
	login := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		other.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Gate") != "" {
			t.Error("another host got the token or an extra header")
		}
	}))
	defer login.Close()
	ts := httptest.NewServer(http.RedirectHandler(login.URL+"/login?secret=1", http.StatusFound))
	defer ts.Close()
	c, err := New(ts.URL, WithToken(testToken), WithHeaders(http.Header{"X-Gate": {testGateSecret}}))
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	calls := map[string]func() error{
		"call":      func() error { _, err := c.Health(context.Background()); return err },
		"events":    func() error { _, err := c.Events(context.Background(), EventFilter{NoReconnect: true}); return err },
		"websocket": func() error { _, err := c.Attach(context.Background(), "x", AttachOptions{}); return err },
	}
	for name, call := range calls {
		err := call()
		var ge *GatewayError
		if !errors.As(err, &ge) || !ge.SignIn() || ge.Status != http.StatusFound || ge.Host != ts.URL || errors.Is(err, ErrUnreachable) {
			t.Errorf("%s: %v, want a GatewayError for the login", name, err)
			continue
		}
		if want := "the server in front of the Sandpit daemon at " + ts.URL + " asks for a login (HTTP 302)"; err.Error() != want {
			t.Errorf("%s: %q, want %q", name, err.Error(), want)
		}
	}
	if other.Load() != 0 {
		t.Error("the client followed a redirect")
	}
	resp, err := c.HTTPClient().Get(login.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if other.Load() != 1 {
		t.Error("no request to the other host")
	}
}

// The client tells an answer of the server in front of the daemon from an
// answer of the daemon.
func TestGatewayAnswers(t *testing.T) {
	const page = "<html><title>Sign in</title>" + testGateSecret + "</html>"
	const (
		fromDaemon = iota
		signIn
		down
		gateway
	)
	tests := []struct {
		name, kind, body string
		status, want     int
		text             string
	}{
		{"daemon error", "application/json", `{"code":"unauthenticated","message":"the request needs a valid API token"}`, 401, fromDaemon, "valid API token"},
		{"daemon forbidden", "application/json", `{"code":"forbidden","message":"no"}`, 403, fromDaemon, "no"},
		{"daemon not found", "application/json", `{"code":"not_found","message":"no sandbox"}`, 404, fromDaemon, "no sandbox"},
		{"daemon unavailable", "application/json", `{"code":"unavailable","message":"busy"}`, 503, fromDaemon, "busy"},
		{"daemon HTTP server", "text/plain; charset=utf-8", "431 Request Header Fields Too Large", 431, fromDaemon, "HTTP 431"},
		{"login page", "text/html; charset=utf-8", page, 200, signIn, "asks for a login (HTTP 200)"},
		{"refused page", "text/html", page, 403, signIn, "asks for a login (HTTP 403)"},
		{"refused JSON", "application/json", `{"message":"Forbidden","status_code":403}`, 403, signIn, "HTTP 403"},
		{"refused text", "text/plain", "Unauthorized", 401, signIn, "HTTP 401"},
		{"bad gateway page", "text/html", page, 502, down, "the server in front of it answered HTTP 502"},
		{"bad gateway empty", "", "", 502, down, "HTTP 502"},
		{"tunnel down", "text/html", page, 530, down, "HTTP 530"},
		{"slow answer", "text/html", page, 504, gateway, "did not wait for the answer of the daemon (HTTP 504)"},
		{"slow answer behind Cloudflare", "", "", 524, gateway, "did not wait for the answer of the daemon (HTTP 524)"},
		{"too large", "text/html", page, 413, gateway, "does not accept so much data in one request (HTTP 413)"},
		{"no route", "text/plain", "404 page not found", 404, gateway, "answered HTTP 404, and not the daemon"},
		{"no route, empty", "", "", 404, gateway, "answered HTTP 404, and not the daemon"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["Content-Type"] = nil
				if tt.kind != "" {
					w.Header().Set("Content-Type", tt.kind)
				}
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer ts.Close()
			c, err := New(ts.URL, WithToken(testToken))
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseIdleConnections()
			_, err = c.GetSandbox(context.Background(), "box")
			if err == nil {
				t.Fatal("no error")
			}
			if !strings.Contains(err.Error(), tt.text) || strings.Contains(err.Error(), "<") || strings.Contains(err.Error(), testGateSecret) {
				t.Errorf("text %q, want %q", err, tt.text)
			}
			var ge *GatewayError
			var ae *Error
			isGateway, isDaemon := errors.As(err, &ge), errors.As(err, &ae)
			if want := tt.want != fromDaemon; isGateway != want || isDaemon == want {
				t.Fatalf("err = %#v", err)
			}
			if isGateway && (ge.SignIn() != (tt.want == signIn) || errors.Is(err, ErrUnreachable) != (tt.want == down) || ge.Status != tt.status) {
				t.Errorf("sign in %v, unreachable %v, status %d", ge.SignIn(), errors.Is(err, ErrUnreachable), ge.Status)
			}
			if IsNotFound(err) != (tt.name == "daemon not found") {
				t.Errorf("not found: %v", IsNotFound(err))
			}
			// The body of an answer of the daemon is complete after the check.
			if tt.name == "daemon error" && !IsUnauthenticated(err) {
				t.Errorf("code %q", ae.Code)
			}
		})
	}
}

// An error of the connection or of the TLS handshake is an UnreachableError.
// An error after the client sent the request is not.
func TestHTTPUnreachable(t *testing.T) {
	health := func(c *Client) error {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := c.Health(ctx)
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + ln.Addr().String()
	ln.Close()
	c, err := New(closed)
	if err != nil {
		t.Fatal(err)
	}
	var u *UnreachableError
	if err := health(c); !errors.As(err, &u) || u.Socket != closed || !u.NotRunning() || !strings.HasSuffix(err.Error(), "connection refused") {
		t.Errorf("closed port: %v", err)
	}

	// A certificate that the system does not trust.
	ts := httptest.NewTLSServer(http.NotFoundHandler())
	defer ts.Close()
	c, err = New(ts.URL, WithToken(testToken))
	if err != nil {
		t.Fatal(err)
	}
	httpBase(t, c).TLSClientConfig.RootCAs = x509.NewCertPool()
	if err := health(c); !errors.As(err, &u) || u.Socket != ts.URL || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("unknown CA: %v", err)
	}

	// The server ends the connection after the request.
	cut := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer cut.Close()
	if c, err = New(cut.URL); err != nil {
		t.Fatal(err)
	}
	var re *RequestError
	if err := health(c); !errors.As(err, &re) || !re.Lost() || re.Host != cut.URL || errors.Is(err, ErrUnreachable) {
		t.Errorf("cut connection: %#v", err)
	}
}

func TestProxyErrorText(t *testing.T) {
	cause := &net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New("no route")}
	if got := (&UnreachableError{Socket: "https://x", Err: cause}).Error(); !strings.HasSuffix(got, "https://x: the HTTP proxy of this computer: no route") {
		t.Errorf("text %q", got)
	}
}

func TestHeaderChecks(t *testing.T) {
	many := http.Header{}
	for i := range maxHeaders + 1 {
		many["X-"+string(rune('A'+i))] = []string{"v"}
	}
	long := strings.Repeat("v", maxHeaderValue)
	bad := map[string]http.Header{
		"Authorization has the token": {"authorization": {testGateSecret}},
		"cannot set the header Host":  {"host": {testGateSecret}},
		"Sec-Fetch-Site":              {"sec-fetch-site": {testGateSecret}},
		"Origin":                      {"Origin": {testGateSecret}},
		"Upgrade":                     {"upgrade": {testGateSecret}},
		"Content-Length":              {"content-length": {testGateSecret}},
		"Sandpit-Terminal":            {"sandpit-terminal": {testGateSecret}},
		"Idempotency-Key":             {"idempotency-key": {testGateSecret}},
		"only letters, digits":        {"X Gate": {testGateSecret}},
		"1 to 128 characters":         {strings.Repeat("x", maxHeaderName+1): {testGateSecret}},
		"X-Two must have one value":   {"X-Two": {testGateSecret, testGateSecret}},
		"X-Case must have one value":  {"X-Case": {testGateSecret}, "x-case": {testGateSecret}},
		"X-None must have one value":  {"X-None": nil},
		"X-Empty is empty":            {"X-Empty": {""}},
		"X-Space is empty, or it has": {"X-Space": {testGateSecret + " "}},
		"X-Line has a character":      {"X-Line": {testGateSecret + "\r\nX-Other: 1"}},
		"X-Text has a character":      {"X-Text": {testGateSecret + "é"}},
		"X-Long is longer than":       {"X-Long": {long + "v"}},
		"the limit is 16":             many,
		"headers are longer than":     {"X-1": {long}, "X-2": {long}, "X-3": {long}, "X-4": {long}},
	}
	for want, h := range bad {
		_, err := New("https://server", WithHeaders(h))
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), testGateSecret) || strings.Contains(err.Error(), "vvvv") {
			t.Errorf("err = %v, want %q and no value", err, want)
		}
	}
	// The other hosts ignore the headers.
	if _, err := New("ssh://server", WithHeaders(bad["Origin"])); err != nil {
		t.Errorf("ssh:// host: %v", err)
	}
	// The last WithHeaders wins, and a later change of the map has no effect.
	h := http.Header{"X-New": {"a b"}}
	opt := WithHeaders(h)
	h["X-New"][0], h["X-More"] = "changed", []string{"x"}
	c, err := New("https://server", WithHeaders(http.Header{"X-Old": {"1"}}), opt)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.hc.Transport.(*gatewayTransport).headers; len(got) != 1 || got.Get("X-New") != "a b" {
		t.Errorf("headers %v", got)
	}
}

// SANDPIT_HEADERS gives the extra headers, one on each line.
func TestHeadersFromEnv(t *testing.T) {
	srv := clienttest.New(t)
	ts := httptest.NewServer(testGate(toDaemon(srv), "/login"))
	defer ts.Close()
	env := map[string]string{
		EnvToken:   testToken,
		EnvHeaders: "\nCF-Access-Client-Id: " + testGateID + "\r\n  cf-access-client-secret:" + testGateSecret + "  \n\n",
	}
	getenv := func(k string) string { return env[k] }
	c, err := New(ts.URL, OptionsFromEnv(getenv)...)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	if _, err := c.Health(context.Background()); err != nil {
		t.Error(err)
	}
	for text, want := range map[string]string{
		"X-A: 1\n" + testGateSecret:           "SANDPIT_HEADERS: line 2 has no colon",
		"X-A: " + testGateSecret + "\nX-A: 2": "X-A must have one value",
	} {
		env[EnvHeaders] = text
		if _, err := New(ts.URL, OptionsFromEnv(getenv)...); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), testGateSecret) {
			t.Errorf("err = %v, want %q", err, want)
		}
		if _, err := New(srv.Host(), OptionsFromEnv(getenv)...); err != nil {
			t.Errorf("local host: %v", err)
		}
	}
}

// A daemon over HTTP waits for an operation, as the local daemon does.
func TestHTTPOperationWait(t *testing.T) {
	c, err := New("https://server")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.operationWait(); got != operationWait {
		t.Errorf("wait %d", got)
	}
}

// stallReader gives data with no end, and counts the reads.
type stallReader struct{ reads atomic.Int64 }

func (r *stallReader) Read(p []byte) (int, error) {
	r.reads.Add(1)
	clear(p)
	return len(p), nil
}

// A ping of the daemon must not end a connection whose upload waits, for
// example for a program in the sandbox that reads its input slowly.
func TestPingDuringStalledUpload(t *testing.T) {
	stalled := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.CloseNow()
		// The server does not read, so the writes of the client block.
		<-stalled
		ctx, cancel := context.WithTimeout(r.Context(), 100*time.Millisecond)
		_ = ws.Ping(ctx) // The client does not answer.
		cancel()
		msg := []byte("output")
		if strings.HasSuffix(r.URL.Path, "/attach") {
			msg = append([]byte{FrameStdout}, msg...)
		}
		if err := ws.Write(r.Context(), websocket.MessageBinary, msg); err != nil {
			t.Error(err)
		}
		<-stalled
	}))
	defer ts.Close()
	c, err := New(ts.URL, WithToken(testToken))
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	ctx := t.Context()
	// stream sends in on a connection.
	stream := func(conn net.Conn, err error, in io.Reader) (io.Reader, io.Closer, error) {
		if err == nil {
			go func() { _, _ = io.Copy(conn, in) }()
		}
		return conn, conn, err
	}
	for _, tc := range []struct {
		name string
		open func(in io.Reader) (io.Reader, io.Closer, error)
	}{
		{"attach", func(in io.Reader) (io.Reader, io.Closer, error) {
			pr, pw := io.Pipe()
			s, err := c.Attach(ctx, "e1", AttachOptions{Stdin: in, Stdout: pw})
			if err == nil {
				go func() {
					_, err := s.Wait()
					pw.CloseWithError(err)
				}()
			}
			return pr, s, err
		}},
		{"port", func(in io.Reader) (io.Reader, io.Closer, error) {
			conn, err := c.DialPort(ctx, "box", 80)
			return stream(conn, err, in)
		}},
		{"ssh", func(in io.Reader) (io.Reader, io.Closer, error) {
			conn, err := c.DialSSH(ctx, "box")
			return stream(conn, err, in)
		}},
		{"display", func(in io.Reader) (io.Reader, io.Closer, error) {
			conn, err := c.DialDisplay(ctx, "box")
			return stream(conn, err, in)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &stallReader{}
			out, conn, err := tc.open(in)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			defer func() { stalled <- struct{}{} }()
			// The upload waits when the client reads no more input.
			for last, same := int64(-1), 0; same < 10; time.Sleep(10 * time.Millisecond) {
				if n := in.reads.Load(); n == last && n > 0 {
					same++
				} else {
					last, same = n, 0
				}
			}
			stalled <- struct{}{}
			buf := make([]byte, len("output"))
			if _, err := io.ReadFull(out, buf); err != nil || string(buf) != "output" {
				t.Errorf("output after the ping: %q, %v", buf, err)
			}
		})
	}
}

// gateAfter answers the first n requests with next, and the others with
// status, as a gateway whose login ended.
func gateAfter(n int64, status int, next http.HandlerFunc) (http.HandlerFunc, *atomic.Int64) {
	count := &atomic.Int64{}
	return func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) <= n {
			next(w, r)
			return
		}
		w.Header().Set("Location", "https://login.example.com/")
		w.WriteHeader(status)
	}, count
}

// An event stream ends when the server in front of the daemon refuses the
// new connection. It goes on after an answer that says that the daemon is
// away.
func TestStreamsEndWhenGatewayRefuses(t *testing.T) {
	event := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "id: 1\nevent: alert\ndata: {\"seq\":1,\"type\":\"alert\"}\n\n")
	}
	record := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", ndjsonType)
		_, _ = io.WriteString(w, ocsfRecord(1, "one"))
	}
	for _, status := range []int{http.StatusFound, http.StatusForbidden, http.StatusBadGateway} {
		for _, kind := range []string{"events", "ocsf"} {
			t.Run(fmt.Sprintf("%s %d", kind, status), func(t *testing.T) {
				first := event
				if kind == "ocsf" {
					first = record
				}
				h, count := gateAfter(1, status, first)
				ts := httptest.NewServer(h)
				defer ts.Close()
				c, err := New(ts.URL, WithToken(testToken))
				if err != nil {
					t.Fatal(err)
				}
				defer c.CloseIdleConnections()
				ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
				defer cancel()
				var next func() error
				if kind == "events" {
					s, err := c.Events(ctx, EventFilter{})
					if err != nil {
						t.Fatal(err)
					}
					defer s.Close()
					next = func() error { _, err := s.Next(); return err }
				} else {
					s, err := c.OCSFEvents(ctx, EventFilter{})
					if err != nil {
						t.Fatal(err)
					}
					defer s.Close()
					next = func() error { _, err := s.Next(); return err }
				}
				if err := next(); err != nil {
					t.Fatal(err)
				}
				err = next()
				if status >= 500 {
					if !errors.Is(err, context.DeadlineExceeded) || count.Load() < 3 {
						t.Errorf("error %v after %d requests, want more tries until the end of the context", err, count.Load())
					}
					return
				}
				var ge *GatewayError
				if !errors.As(err, &ge) || ge.Status != status || count.Load() != 2 {
					t.Errorf("error %v after %d requests, want the answer of the gateway", err, count.Load())
				}
			})
		}
	}
}

// A request with an Idempotency-Key goes again when the connection between
// the daemon and the server in front of it breaks. A request with no key
// does not go again, and neither does a request after a time-out.
func TestGatewayRetry(t *testing.T) {
	var (
		mu     sync.Mutex
		keys   []string
		status int
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		n, status := len(keys), status
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(status)
			return
		}
		writeTestJSON(w, http.StatusAccepted, api.Operation{Id: "op-1", Kind: api.OperationKindKitPull, State: api.OperationStatePending})
	}))
	defer ts.Close()
	c, err := New(ts.URL, WithToken(testToken))
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	for _, tc := range []struct {
		status, want int
	}{{http.StatusBadGateway, 2}, {520, 2}, {http.StatusGatewayTimeout, 1}, {http.StatusForbidden, 1}} {
		mu.Lock()
		keys, status = nil, tc.status
		mu.Unlock()
		_, err := c.PullKit(t.Context(), "docker.io/acme/kit:1")
		mu.Lock()
		if len(keys) != tc.want || keys[0] == "" || keys[len(keys)-1] != keys[0] || (err == nil) != (tc.want == 2) {
			t.Errorf("status %d: %d requests with the keys %q, error %v; want %d requests with one key", tc.status, len(keys), keys, err, tc.want)
		}
		keys, status = nil, tc.status
		mu.Unlock()
		if _, err := c.CreateToken(t.Context(), api.TokenCreate{Name: "ci", Scope: api.TokenScopeRun}); err == nil || len(keys) != 1 {
			t.Errorf("status %d: CreateToken sent %d requests, error %v; want one request", tc.status, len(keys), err)
		}
	}
}
