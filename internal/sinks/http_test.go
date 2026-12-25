package sinks

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/version"
)

// collectorRequest is a request that a fake collector got.
type collectorRequest struct {
	path   string
	query  string
	header http.Header
	body   []byte
}

// fakeCollector is an HTTP server that keeps the requests that it gets.
// Its answer function gives the status and the body of each answer.
type fakeCollector struct {
	srv *httptest.Server

	mu     sync.Mutex
	reqs   []collectorRequest
	answer func(r collectorRequest) (int, []byte)
}

// newFakeCollector starts a fake collector on 127.0.0.1. With cfg, it uses
// TLS with these settings.
func newFakeCollector(t *testing.T, cfg *tls.Config) *fakeCollector {
	t.Helper()
	c := &fakeCollector{}
	c.srv = httptest.NewUnstartedServer(http.HandlerFunc(c.serve))
	if cfg != nil {
		c.srv.TLS = cfg.Clone()
		c.srv.StartTLS()
	} else {
		c.srv.Start()
	}
	t.Cleanup(c.srv.Close)
	return c
}

func (c *fakeCollector) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req := collectorRequest{path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: body}
	c.mu.Lock()
	c.reqs = append(c.reqs, req)
	answer := c.answer
	c.mu.Unlock()
	code, out := http.StatusOK, []byte(nil)
	if answer != nil {
		code, out = answer(req)
	}
	w.WriteHeader(code)
	_, _ = w.Write(out)
}

func (c *fakeCollector) setAnswer(f func(r collectorRequest) (int, []byte)) {
	c.mu.Lock()
	c.answer = f
	c.mu.Unlock()
}

func (c *fakeCollector) requests() []collectorRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]collectorRequest(nil), c.reqs...)
}

// staticCredentials is a CredentialSource with fixed headers for each sink.
// The key of an organisation sink is "org/" and the name.
type staticCredentials struct {
	headers map[string]map[string]string
	err     error
}

func (s staticCredentials) SinkHeaders(_ context.Context, sink string, org bool) (map[string]string, error) {
	if org {
		sink = "org/" + sink
	}
	return s.headers[sink], s.err
}

// logBuffer is a log destination that tests can read.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// testLogger returns a logger that writes JSON lines of all levels to a
// buffer.
func testLogger() (*slog.Logger, *logBuffer) {
	b := &logBuffer{}
	return slog.New(slog.NewJSONHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug})), b
}

func httpSpec(name, endpoint string) Spec {
	return Spec{EventSink: config.EventSink{Name: name, Type: config.SinkHTTP, Endpoint: endpoint}}
}

// newTestSender makes the sender of sp with the senders of Senders.
func newTestSender(t *testing.T, sp Spec, o SenderOptions) Sender {
	t.Helper()
	if err := sp.Validate(); err != nil {
		t.Fatalf("spec %+v: %v", sp, err)
	}
	s, err := Senders(o)[sp.Type](sp)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// lines returns the lines of a JSON lines body.
func lines(b []byte) []string {
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestHTTPSenderSends(t *testing.T) {
	c := newFakeCollector(t, nil)
	creds := staticCredentials{headers: map[string]map[string]string{"hook": {"Authorization": "Bearer abc123", "X-Api-Key": "k-456"}}}
	s := newTestSender(t, httpSpec("hook", c.srv.URL+"/ingest?team=a"), SenderOptions{Credentials: creds})
	n, err := s.Send(context.Background(), []Record{rec(1), rec(2), rec(3)})
	if n != 3 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	reqs := c.requests()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	r := reqs[0]
	if r.path != "/ingest" || r.query != "team=a" {
		t.Errorf("path %q, query %q", r.path, r.query)
	}
	if got := lines(r.body); len(got) != 3 || got[0] != `{"seq":1}` || got[2] != `{"seq":3}` || !bytes.HasSuffix(r.body, []byte("\n")) {
		t.Errorf("body %q", r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("Content-Type %q", ct)
	}
	if ua := r.header.Get("User-Agent"); ua != "sandpitd/"+version.Version {
		t.Errorf("User-Agent %q", ua)
	}
	if r.header.Get("Authorization") != "Bearer abc123" || r.header.Get("X-Api-Key") != "k-456" {
		t.Errorf("credential headers %v", r.header)
	}
	// An empty batch sends nothing.
	if n, err := s.Send(context.Background(), nil); n != 0 || err != nil {
		t.Errorf("Send(nil) = %d, %v", n, err)
	}
	if len(c.requests()) != 1 {
		t.Error("an empty batch sent a request")
	}
}

func TestHTTPSenderNewCredential(t *testing.T) {
	c := newFakeCollector(t, nil)
	creds := staticCredentials{headers: map[string]map[string]string{"hook": {"Authorization": "old-value"}}}
	s := newTestSender(t, httpSpec("hook", c.srv.URL), SenderOptions{Credentials: &creds})
	if _, err := s.Send(context.Background(), []Record{rec(1)}); err != nil {
		t.Fatal(err)
	}
	creds.headers["hook"] = map[string]string{"Authorization": "new-value"}
	if _, err := s.Send(context.Background(), []Record{rec(2)}); err != nil {
		t.Fatal(err)
	}
	reqs := c.requests()
	if reqs[0].header.Get("Authorization") != "old-value" || reqs[1].header.Get("Authorization") != "new-value" {
		t.Errorf("the sender did not read the credential for each send: %q, %q",
			reqs[0].header.Get("Authorization"), reqs[1].header.Get("Authorization"))
	}
}

func TestHTTPSenderCredentialErrors(t *testing.T) {
	c := newFakeCollector(t, nil)
	for name, creds := range map[string]staticCredentials{
		"source fails": {err: errors.New("the keychain is locked")},
		"bad header":   {headers: map[string]map[string]string{"hook": {"Content-Type": "text/plain"}}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestSender(t, httpSpec("hook", c.srv.URL), SenderOptions{Credentials: creds})
			if n, err := s.Send(context.Background(), []Record{rec(1)}); n != 0 || err == nil || !strings.Contains(err.Error(), "credential") {
				t.Errorf("Send() = %d, %v", n, err)
			}
		})
	}
	if n := len(c.requests()); n != 0 {
		t.Errorf("the sender sent %d requests with no valid credential", n)
	}
}

func TestHTTPSenderTLS(t *testing.T) {
	cfg, caFile := testCA(t)
	c := newFakeCollector(t, cfg)

	untrusted := newTestSender(t, httpSpec("hook", c.srv.URL), SenderOptions{})
	if _, err := untrusted.Send(context.Background(), []Record{rec(1)}); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("Send() to an untrusted server: %v", err)
	}
	if len(c.requests()) != 0 {
		t.Fatal("the untrusted server got a request")
	}

	sp := httpSpec("hook", c.srv.URL)
	sp.TLSCAFile = caFile
	s := newTestSender(t, sp, SenderOptions{})
	if n, err := s.Send(context.Background(), []Record{rec(1)}); n != 1 || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	if len(c.requests()) != 1 {
		t.Error("no request")
	}

	// A CA file that cannot be read fails the send, and a later send
	// reads it again.
	bad := httpSpec("hook", c.srv.URL)
	bad.TLSCAFile = caFile + ".missing"
	b := newTestSender(t, bad, SenderOptions{})
	if _, err := b.Send(context.Background(), []Record{rec(1)}); err == nil || !strings.Contains(err.Error(), "tls_ca_file") {
		t.Errorf("Send() with a missing CA file: %v", err)
	}
}

func TestHTTPSenderStatus(t *testing.T) {
	c := newFakeCollector(t, nil)
	s := newTestSender(t, httpSpec("hook", c.srv.URL), SenderOptions{})
	for _, tc := range []struct {
		code int
		want string
	}{
		{http.StatusServiceUnavailable, "HTTP status 503 Service Unavailable"},
		{http.StatusTooManyRequests, "HTTP status 429"},
		{http.StatusInternalServerError, "HTTP status 500"},
		{http.StatusBadRequest, "HTTP status 400"},
		{http.StatusUnauthorized, "credential"},
		{http.StatusForbidden, "credential"},
		{http.StatusNotFound, "check the endpoint"},
		{http.StatusNotModified, "redirect"},
		{599, "HTTP status 599"},
	} {
		t.Run(strconv.Itoa(tc.code), func(t *testing.T) {
			c.setAnswer(func(collectorRequest) (int, []byte) {
				return tc.code, []byte("text-of-the-collector")
			})
			n, err := s.Send(context.Background(), []Record{rec(1), rec(2)})
			if n != 0 || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Send() = %d, %v; want an error with %q", n, err, tc.want)
			}
			if strings.Contains(err.Error(), "text-of-the-collector") {
				t.Errorf("the error has the text of the collector: %v", err)
			}
		})
	}
}

func TestHTTPSenderNoRedirect(t *testing.T) {
	target := newFakeCollector(t, nil)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.srv.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	creds := staticCredentials{headers: map[string]map[string]string{"hook": {"X-Api-Key": "k-456"}}}
	s := newTestSender(t, httpSpec("hook", redirect.URL), SenderOptions{Credentials: creds})
	n, err := s.Send(context.Background(), []Record{rec(1)})
	if n != 0 || err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Errorf("Send() = %d, %v", n, err)
	}
	if got := len(target.requests()); got != 0 {
		t.Errorf("the sender followed the redirect: %d requests", got)
	}
}

func TestHTTPSenderSplitsTooLarge(t *testing.T) {
	c := newFakeCollector(t, nil)
	log, logs := testLogger()
	s := newTestSender(t, httpSpec("hook", c.srv.URL), SenderOptions{Log: log})
	// The collector takes at most 2 records in a request, and never the
	// record with seq 5.
	c.setAnswer(func(r collectorRequest) (int, []byte) {
		if len(lines(r.body)) > 2 || bytes.Contains(r.body, []byte(`"seq":5}`)) {
			return http.StatusRequestEntityTooLarge, nil
		}
		return http.StatusOK, nil
	})
	var batch []Record
	for i := int64(1); i <= 7; i++ {
		batch = append(batch, rec(i))
	}
	n, err := s.Send(context.Background(), batch)
	if n != 7 || err == nil || !strings.Contains(err.Error(), "dropped") {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	var got []string
	for _, r := range c.requests() {
		if len(lines(r.body)) <= 2 && !bytes.Contains(r.body, []byte(`"seq":5}`)) {
			got = append(got, lines(r.body)...)
		}
	}
	want := []string{`{"seq":1}`, `{"seq":2}`, `{"seq":3}`, `{"seq":4}`, `{"seq":6}`, `{"seq":7}`}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the collector took %v, want %v", got, want)
	}
	if !strings.Contains(logs.String(), `"records":1`) || !strings.Contains(logs.String(), "dropped") {
		t.Errorf("log %s", logs.String())
	}

	// A failure after a split stops the send: n counts the records
	// before the failure.
	c.setAnswer(func(r collectorRequest) (int, []byte) {
		switch {
		case len(lines(r.body)) > 2:
			return http.StatusRequestEntityTooLarge, nil
		case bytes.Contains(r.body, []byte(`"seq":3}`)):
			return http.StatusServiceUnavailable, nil
		}
		return http.StatusOK, nil
	})
	if n, err := s.Send(context.Background(), batch[:4]); n != 2 || err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("Send() = %d, %v; want 2 and the 503 error", n, err)
	}
}

func TestHTTPSenderLargeBatch(t *testing.T) {
	c := newFakeCollector(t, nil)
	s := newTestSender(t, httpSpec("hook", c.srv.URL), SenderOptions{})
	pad := strings.Repeat("x", 60<<10)
	batch := make([]Record, MaxBatch)
	for i := range batch {
		batch[i] = Record{Seq: int64(i), JSON: []byte(fmt.Sprintf(`{"seq":%d,"pad":"%s"}`, i, pad))}
	}
	if n, err := s.Send(context.Background(), batch); n != len(batch) || err != nil {
		t.Fatalf("Send() = %d, %v", n, err)
	}
	reqs := c.requests()
	if len(reqs) < 2 {
		t.Fatalf("%d requests for %d MiB, want more than 1", len(reqs), MaxBatch*60>>10)
	}
	next := 0
	for _, r := range reqs {
		if len(r.body) > maxRequest {
			t.Errorf("request of %d bytes", len(r.body))
		}
		for _, l := range lines(r.body) {
			if !strings.HasPrefix(l, fmt.Sprintf(`{"seq":%d,`, next)) {
				t.Fatalf("line %.20q, want seq %d", l, next)
			}
			next++
		}
	}
	if next != len(batch) {
		t.Errorf("the collector got %d records, want %d", next, len(batch))
	}
}

func TestHTTPSenderErrorHasNoEndpoint(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	s := newTestSender(t, httpSpec("hook", "http://"+addr+"/path?token=s3cr3t-t0ken"), SenderOptions{})
	_, err = s.Send(context.Background(), []Record{rec(1)})
	if err == nil {
		t.Fatal("Send() to a closed port did not fail")
	}
	if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "/path") {
		t.Errorf("the error has the endpoint: %v", err)
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Errorf("the error does not tell the cause: %v", err)
	}
}

func TestHTTPSenderStops(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	s := newTestSender(t, httpSpec("hook", srv.URL), SenderOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	if n, err := s.Send(ctx, []Record{rec(1)}); n != 0 || err == nil {
		t.Errorf("Send() = %d, %v", n, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Send() took %s after the context ended", d)
	}
}

func TestNewHTTPErrors(t *testing.T) {
	for _, endpoint := range []string{"", "http://10.0.0.1/x", "ftp://example.com", "https://user:pw@example.com"} {
		if _, err := Senders(SenderOptions{})[config.SinkHTTP](httpSpec("hook", endpoint)); err == nil {
			t.Errorf("endpoint %q: no error", endpoint)
		}
	}
}

func TestParseEndpoint(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		kind   endpointKind
		url    string
		target string
		secure bool
		err    string
	}{
		{raw: "https://collector.example.com:4318/v1/logs", kind: endpointOTLPHTTP, url: "https://collector.example.com:4318/v1/logs", target: "collector.example.com:4318", secure: true},
		{raw: "https://collector.example.com", kind: endpointOTLPHTTP, url: "https://collector.example.com/v1/logs", target: "collector.example.com:443", secure: true},
		{raw: "http://127.0.0.1:4318/", kind: endpointOTLPHTTP, url: "http://127.0.0.1:4318/v1/logs", target: "127.0.0.1:4318"},
		{raw: "https://otel.example.com/custom?k=v", kind: endpointOTLPHTTP, url: "https://otel.example.com/custom?k=v", target: "otel.example.com:443", secure: true},
		{raw: "https://hook.example.com", kind: endpointHTTP, url: "https://hook.example.com", target: "hook.example.com:443", secure: true},
		{raw: "http://localhost", kind: endpointHTTP, url: "http://localhost", target: "localhost:80"},
		{raw: "https://[2001:db8::1]:4317", kind: endpointGRPC, target: "[2001:db8::1]:4317", secure: true},
		{raw: "http://[::1]:4317/", kind: endpointGRPC, target: "[::1]:4317"},
		{raw: "https://unix:4317", kind: endpointGRPC, target: "unix:4317", secure: true},
		{raw: "https://[fe80::1%25lo]:4318/v1/logs", kind: endpointOTLPHTTP, url: "https://[fe80::1%25lo]:4318/v1/logs", target: "[fe80::1%lo]:4318", secure: true},
		{raw: "https://[fe80::1%25lo]:4317", kind: endpointGRPC, err: "IPv6 zone"},
		{raw: "", err: "no endpoint"},
		{raw: "http://10.1.2.3:4318", err: "loopback"},
		{raw: "http://localhost.example.com", err: "loopback"},
		{raw: "ftp://example.com", err: "https://"},
		{raw: "https://user:pw@example.com", err: "user name"},
		{raw: "https://example.com/#x", err: "fragment"},
		{raw: "https://example.com:0", err: "port"},
		{raw: "https://example.com:99999", err: "port"},
		{raw: "https:///v1/logs", err: "not a valid URL"},
		{raw: "example.com:4317", err: "not a valid URL"},
		{raw: "https://example.com:4317/v1", kind: endpointGRPC, err: "no path"},
		{raw: "https://example.com:4317?x=y", kind: endpointGRPC, err: "no path"},
		{raw: "https://example.com/" + strings.Repeat("a", 2048), err: "2048"},
		{raw: "https://]", err: "DNS name"},
		{raw: "https://a%20b", err: "not a valid URL"},
		{raw: "https://a!b", err: "DNS name"},
		{raw: "https://exa;mple.com", err: "DNS name"},
	} {
		ep, err := parseEndpoint(tc.raw, tc.kind)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("parseEndpoint(%q) = %+v, %v; want an error with %q", tc.raw, ep, err, tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseEndpoint(%q): %v", tc.raw, err)
			continue
		}
		if ep.url != tc.url || ep.target != tc.target || ep.secure != tc.secure {
			t.Errorf("parseEndpoint(%q) = %+v", tc.raw, ep)
		}
	}
}

func TestSendParts(t *testing.T) {
	type call struct{ lo, hi int }
	var calls []call
	post := func(_ context.Context, lo, hi int) (result, error) {
		calls = append(calls, call{lo, hi})
		// The collector takes at most 2 records, never record 4 and
		// never record 7.
		switch {
		case hi-lo > 2, lo <= 4 && 4 < hi:
			return resultTooLarge, nil
		case lo <= 7 && 7 < hi:
			return resultFailed, errors.New("down")
		}
		return resultSent, nil
	}
	// Sizes of 10, with a limit of 40: parts of 4 records.
	sizes := []int{10, 10, 10, 10, 10, 10, 10, 10, 10}
	done, dropped, err := sendParts(context.Background(), sizes, 40, post)
	if done != 6 || dropped != 1 || err == nil || err.Error() != "down" {
		t.Errorf("sendParts() = %d, %d, %v", done, dropped, err)
	}
	want := []call{{0, 4}, {0, 2}, {2, 4}, {4, 8}, {4, 6}, {4, 5}, {5, 6}, {6, 8}}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("calls %v, want %v", calls, want)
	}
	// A record larger than the limit goes alone.
	calls = nil
	done, dropped, err = sendParts(context.Background(), []int{50, 5, 5}, 40, func(_ context.Context, lo, hi int) (result, error) {
		calls = append(calls, call{lo, hi})
		return resultSent, nil
	})
	if done != 3 || dropped != 0 || err != nil || fmt.Sprint(calls) != fmt.Sprint([]call{{0, 1}, {1, 3}}) {
		t.Errorf("sendParts() = %d, %d, %v, calls %v", done, dropped, err, calls)
	}
}

// FuzzSinkEndpoint checks that the senders accept each endpoint that the
// settings accept, that an accepted endpoint is safe (TLS, or plain HTTP
// only to a loopback address, and no user name or password), and that an
// error never holds the endpoint, which can hold a token.
func FuzzSinkEndpoint(f *testing.F) {
	for _, s := range []string{
		"https://collector.example.com:4318/v1/logs", "http://127.0.0.1:4317", "http://localhost", "http://[::1]:80/",
		"https://[::1]:443/x?token=abc", "http://10.0.0.1/", "https://user:pw@host/", "https://host/#frag", "https://host:0",
		"https://host:65536", "ftp://host", "https://host:4317/path", "https://host?x", "https://unix:4317", "https://%zz",
		"https:///path", "", "http://[fe80::1%25lo]:80", "HTTPS://Example.COM:443", "http://127.0.0.1:4318/v1/logs?a=b",
		"https://host:", "http://LOCALHOST:1/", "https://h/%2Fv1", "https://host?", "https://]", "https://a!b",
		"http://[::1%25\x97]", "http://[::1%25a%20b]", "http://[::1%25eth0.100]:80",
	} {
		for k := uint8(0); k < 3; k++ {
			f.Add(s, k)
		}
	}
	f.Fuzz(func(t *testing.T, raw string, k uint8) {
		kind := endpointKind(k % 3)
		ep, err := parseEndpoint(raw, kind)
		sp := config.EventSink{Name: "s", Type: config.SinkHTTP, Endpoint: raw}
		if kind != endpointHTTP {
			sp.Type = config.SinkOTLP
			if kind == endpointGRPC {
				sp.Protocol = config.OTLPGRPC
			}
		}
		// The senders also check the host name, and refuse an IPv6 zone
		// for gRPC. The settings do not check these.
		if cfgErr := sp.Validate(); cfgErr == nil && err != nil && err != errHost && err != errZone {
			t.Fatalf("the settings accept the endpoint %q, but the sender does not: %v", raw, err)
		}
		if err != nil {
			if len(raw) >= 8 && strings.Contains(err.Error(), raw) {
				t.Fatalf("the error %q holds the endpoint", err)
			}
			return
		}
		u, perr := url.Parse(raw)
		if perr != nil || u.User != nil || u.Fragment != "" {
			t.Fatalf("accepted %q: %v", raw, perr)
		}
		if ep.secure != (u.Scheme == "https") {
			t.Fatalf("accepted %q with secure %v", raw, ep.secure)
		}
		if !ep.secure && !isLoopback(ep.host) {
			t.Fatalf("accepted plain HTTP to %q", ep.host)
		}
		host, port, serr := net.SplitHostPort(ep.target)
		if serr != nil || host != ep.host {
			t.Fatalf("target %q of %q: %v", ep.target, raw, serr)
		}
		if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
			t.Fatalf("target %q of %q has a bad port", ep.target, raw)
		}
		if kind == endpointGRPC {
			if ep.url != "" {
				t.Fatalf("gRPC endpoint %q has the URL %q", raw, ep.url)
			}
			return
		}
		pu, err := url.Parse(ep.url)
		if err != nil || pu.Scheme != u.Scheme || pu.Host != u.Host || pu.User != nil || pu.Fragment != "" {
			t.Fatalf("URL %q of %q: %v", ep.url, raw, err)
		}
		if kind == endpointOTLPHTTP && (u.Path == "" || u.Path == "/") && pu.Path != otlpLogsPath {
			t.Fatalf("URL %q of %q has no OTLP path", ep.url, raw)
		}
	})
}
