package sinks

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/version"
)

// The http sink (type http) sends the records in HTTP POST requests to
// the endpoint of the sink. The body of a request is JSON lines
// (Content-Type application/x-ndjson): each record and a line break.
//
// The otlp sink (otlp.go and otlp_grpc.go) uses the same HTTP rules for
// the protocols http/protobuf and http/json:
//
//   - The endpoint starts with https://, or with http:// for a loopback
//     address. The sender always checks the certificate of the server,
//     with the system certificates and the certificates of tls_ca_file.
//   - A request has at most maxRequest bytes. The sender sends a larger
//     batch in more than one request.
//   - The credential headers of the sink (credential.go) go with each
//     request. They never go to another host: the sender does not follow
//     redirects.
//   - The sender uses the proxy of the environment (HTTPS_PROXY and
//     NO_PROXY), but never for a loopback address.
//   - A status from 200 to 299 is a success. With 413 (too large), the
//     sender sends the records again in two smaller requests. When the
//     collector refuses one record as too large, the sender drops it and
//     logs this. Each other status is a failure, and the manager sends
//     the batch again later.
//   - The sender trusts only the status code of the answer. It reads at
//     most maxResponse bytes of the answer, and no text of the answer goes
//     into an error or a log message.

// Limits and times of the otlp and http senders.
const (
	// maxRequest is the largest body of one request, and the largest
	// OTLP request over gRPC.
	maxRequest = 4 << 20
	// maxResponse is the most data that a sender reads from an answer:
	// the body, the headers, or a gRPC message.
	maxResponse = 64 << 10
	// sendTimeout is the longest time of one request.
	sendTimeout = 30 * time.Second
	// otlpLogsPath is the path of the OTLP logs service over HTTP.
	otlpLogsPath = "/v1/logs"
	// ndjsonType is the content type of the body of an http sink.
	ndjsonType = "application/x-ndjson"
)

// SenderOptions configure the senders of the sink types otlp and http.
type SenderOptions struct {
	// Credentials gives the credential headers of each sink, for example
	// StoreCredentials of the secret store of the daemon. Nil means no
	// credential headers.
	Credentials CredentialSource
	// Log gets the messages of the senders. Nil discards them. No message
	// holds a header value.
	Log *slog.Logger
	// Hostname is the host.name of the OTLP resource. Empty means the
	// name of the host (os.Hostname).
	Hostname string
}

// Senders returns the senders of the sink types otlp and http, for
// Options.Senders.
func Senders(o SenderOptions) map[string]NewSender {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return map[string]NewSender{
		config.SinkOTLP: func(s Spec) (Sender, error) { return newOTLP(s, o) },
		config.SinkHTTP: func(s Spec) (Sender, error) { return newHTTP(s, o) },
	}
}

// userAgent is the User-Agent of the requests of the senders.
func userAgent() string { return "sandpitd/" + version.Version }

// endpointKind tells how parseEndpoint reads an endpoint.
type endpointKind int

const (
	// endpointHTTP: a URL for HTTP POST requests, used as it is.
	endpointHTTP endpointKind = iota
	// endpointOTLPHTTP: like endpointHTTP, but an empty path becomes
	// otlpLogsPath.
	endpointOTLPHTTP
	// endpointGRPC: a gRPC server, with no path and no query.
	endpointGRPC
)

// endpoint is the parsed endpoint of an otlp or http sink.
type endpoint struct {
	// url is the URL of the HTTP requests. A gRPC endpoint does not have
	// it.
	url string
	// host is the host name or the IP address of the server, with no
	// brackets. TLS checks the certificate of the server against it.
	host string
	// target is host:port, for gRPC.
	target string
	// secure is true for https: the connection uses TLS.
	secure bool
}

// parseEndpoint checks and reads the endpoint of an otlp or http sink.
// The rules are the rules of the endpoint key (config.EventSink): https://,
// or http:// for a loopback address; no user name, password or fragment;
// for gRPC, no path and no query. The error never holds the endpoint,
// because an endpoint can hold a token.
func parseEndpoint(raw string, kind endpointKind) (endpoint, error) {
	if raw == "" {
		return endpoint{}, errors.New("the sink has no endpoint")
	}
	if len(raw) > 2048 {
		return endpoint{}, errors.New("the endpoint has more than 2048 bytes")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return endpoint{}, errors.New("the endpoint is not a valid URL")
	}
	if u.User != nil {
		return endpoint{}, errors.New("the endpoint must not have a user name or a password")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return endpoint{}, errors.New("the endpoint must not have a fragment (#)")
	}
	host := u.Hostname()
	if !validHost(host) {
		return endpoint{}, errHost
	}
	port := u.Port()
	ep := endpoint{host: host}
	switch u.Scheme {
	case "https":
		ep.secure = true
		if port == "" {
			port = "443"
		}
	case "http":
		if !isLoopback(host) {
			return endpoint{}, errors.New("the endpoint must start with https://; http:// is valid only for a loopback address")
		}
		if port == "" {
			port = "80"
		}
	default:
		return endpoint{}, errors.New("the endpoint must start with https://, or with http:// for a loopback address")
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return endpoint{}, errors.New("the port of the endpoint must be a number from 1 to 65535")
	}
	ep.target = net.JoinHostPort(host, port)
	switch kind {
	case endpointGRPC:
		if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery {
			return endpoint{}, errors.New("an endpoint for gRPC has no path and no query")
		}
		if strings.Contains(host, "%") {
			return endpoint{}, errZone
		}
	case endpointOTLPHTTP:
		if u.Path == "" || u.Path == "/" {
			u.Path, u.RawPath = otlpLogsPath, ""
		}
		ep.url = u.String()
	default:
		ep.url = u.String()
	}
	return ep, nil
}

// errHost is the error of an endpoint whose host is not an IP address or
// a DNS name.
var errHost = errors.New("the host of the endpoint must be an IP address or a DNS name")

// errZone is the error of a gRPC endpoint with an IPv6 zone, for example
// [fe80::1%25eth0]. The gRPC resolver cannot read such an address.
var errZone = errors.New("an endpoint for gRPC cannot have an IPv6 zone (%25); use an address with no zone or a DNS name")

// validHost tells if host is an IP address, or a DNS name of at most 253
// letters, digits, "-", "_" and ".".
func validHost(host string) bool {
	if a, err := netip.ParseAddr(host); err == nil {
		// An IPv6 zone can have each byte. Go writes some of them in a form
		// that it cannot read again, so only the characters of the names of
		// network interfaces are valid.
		return plainName(a.Zone(), "-_.~:")
	}
	return host != "" && len(host) <= 253 && plainName(host, "-_.")
}

// plainName tells if s has only letters, digits and the characters of more.
func plainName(s, more string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(more, c) >= 0) {
			return false
		}
	}
	return true
}

// isLoopback tells if host is "localhost" or a loopback IP address.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.IsLoopback()
}

// clientTLS returns the TLS settings of a connection to host: TLS 1.2 or
// later, and the certificates of the system and of caFile. It reads
// caFile each time, so a new file applies at the next connection.
func clientTLS(host, caFile string) (*tls.Config, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if caFile != "" {
		pem, err := readFileLimit(caFile, maxCAFile)
		if err != nil {
			return nil, fmt.Errorf("read tls_ca_file: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("tls_ca_file has no PEM certificate")
		}
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: pool}, nil
}

// result is the result of one request.
type result int

const (
	// resultSent: the collector took the records.
	resultSent result = iota
	// resultTooLarge: the request is too large. Send the records in
	// smaller requests.
	resultTooLarge
	// resultFailed: the request failed. Send the records again later.
	resultFailed
)

// postFunc sends the records lo to hi-1 of a batch in one request.
type postFunc func(ctx context.Context, lo, hi int) (result, error)

// sendParts sends a batch in requests whose records have at most limit
// bytes together. sizes are the sizes of the records. It stops at the
// first request that fails. It returns the number of records from the
// start of the batch that it sent or dropped, and the number of records
// that it dropped: a record that the collector refused as too large
// alone.
func sendParts(ctx context.Context, sizes []int, limit int, post postFunc) (done, dropped int, err error) {
	for lo := 0; lo < len(sizes); {
		hi, total := lo, 0
		for hi < len(sizes) && (hi == lo || total+sizes[hi] <= limit) {
			total += sizes[hi]
			hi++
		}
		n, d, err := sendPart(ctx, lo, hi, post)
		done += n
		dropped += d
		if err != nil {
			return done, dropped, err
		}
		lo = hi
	}
	return done, dropped, nil
}

// sendPart sends the records lo to hi-1, and splits the request in two
// when it is too large.
func sendPart(ctx context.Context, lo, hi int, post postFunc) (done, dropped int, err error) {
	res, err := post(ctx, lo, hi)
	switch res {
	case resultSent:
		return hi - lo, 0, nil
	case resultTooLarge:
		if hi-lo == 1 {
			return 1, 1, nil
		}
		mid := lo + (hi-lo)/2
		n, d, err := sendPart(ctx, lo, mid, post)
		if err != nil {
			return n, d, err
		}
		n2, d2, err := sendPart(ctx, mid, hi, post)
		return n + n2, d + d2, err
	}
	if err == nil {
		err = errors.New("the request failed")
	}
	return 0, 0, err
}

// sizeOf returns the sum of sizes.
func sizeOf(sizes []int) int {
	n := 0
	for _, s := range sizes {
		n += s
	}
	return n
}

// finish returns the result of Send after sendParts. When the sender
// dropped records, it logs this, and the error tells it, so that the
// status of the sink shows it.
func finish(log *slog.Logger, sink string, done, dropped int, err error) (int, error) {
	if dropped > 0 {
		log.Warn("event sinks: the collector refused records as too large; the sink dropped them", "sink", sink, "records", dropped)
		if err == nil {
			what, them := fmt.Sprintf("%d records", dropped), "them"
			if dropped == 1 {
				what, them = "1 record", "it"
			}
			err = fmt.Errorf("the collector refused %s as too large (HTTP status 413); the sink dropped %s", what, them)
		}
	}
	return done, err
}

// poster sends HTTP POST requests to the endpoint of one sink.
type poster struct {
	sink string
	// org tells that the sink is a sink of the organisation policy. It
	// selects the credential of the sink.
	org    bool
	ep     endpoint
	caFile string
	creds  CredentialSource
	client *http.Client
}

// newClient returns the HTTP client of the sender.
func (p *poster) newClient() (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if p.ep.secure {
		cfg, err := clientTLS(p.ep.host, p.caFile)
		if err != nil {
			return nil, err
		}
		tr.TLSClientConfig = cfg
	}
	tr.MaxResponseHeaderBytes = maxResponse
	tr.ResponseHeaderTimeout = sendTimeout
	return &http.Client{
		Transport: tr,
		Timeout:   sendTimeout,
		// A redirect could take the credential headers to another
		// host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// post sends one request with the credential headers h. For a status
// from 200 to 299, it returns the body of the answer when the body has at
// most maxResponse bytes.
func (p *poster) post(ctx context.Context, h map[string]string, contentType string, body []byte) (result, []byte, error) {
	if p.client == nil {
		c, err := p.newClient()
		if err != nil {
			return resultFailed, nil, err
		}
		p.client = c
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.ep.url, bytes.NewReader(body))
	if err != nil {
		// The error of NewRequest holds the URL.
		return resultFailed, nil, errors.New("cannot make a request to the endpoint")
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", userAgent())
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		// Connect again at the next send, and read tls_ca_file again.
		p.reset()
		return resultFailed, nil, fmt.Errorf("send to the collector: %s", scrub(requestError(err), h))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		data = nil
		// Do not keep a connection with data that was not read.
		p.reset()
	}
	switch code := resp.StatusCode; {
	case code >= 200 && code <= 299:
		return resultSent, data, nil
	case code == http.StatusRequestEntityTooLarge:
		return resultTooLarge, nil, statusError(code)
	default:
		return resultFailed, nil, statusError(code)
	}
}

// reset closes the connections. The next request makes a new client.
func (p *poster) reset() {
	if p.client != nil {
		p.client.CloseIdleConnections()
		p.client = nil
	}
}

// requestError returns the text of an error of http.Client.Do, with no
// URL: the URL can hold a token.
func requestError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("the collector did not answer in %s", sendTimeout)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return err.Error()
}

// statusError returns the error of a status of the collector. It uses
// only the code, not the text that the collector sent.
func statusError(code int) error {
	text := "HTTP status " + strconv.Itoa(code)
	if t := http.StatusText(code); t != "" {
		text += " " + t
	}
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fmt.Errorf("the collector refused the credential (%s); check the sink credential", text)
	case code >= 300 && code <= 399:
		return fmt.Errorf("the collector answered with a redirect (%s); the sink does not follow redirects, so check the endpoint", text)
	case code == http.StatusNotFound:
		return fmt.Errorf("the collector has no such path (%s); check the endpoint", text)
	case code == http.StatusRequestEntityTooLarge:
		return fmt.Errorf("the collector refused the request as too large (%s)", text)
	}
	return fmt.Errorf("the collector answered with %s", text)
}

// httpSender is the Sender of a sink of type http.
type httpSender struct {
	p   poster
	log *slog.Logger
}

// newHTTP makes the sender of a sink of type http.
func newHTTP(s Spec, o SenderOptions) (Sender, error) {
	ep, err := parseEndpoint(s.Endpoint, endpointHTTP)
	if err != nil {
		return nil, err
	}
	return &httpSender{p: poster{sink: s.Name, org: s.Locked, ep: ep, caFile: s.TLSCAFile, creds: o.Credentials}, log: o.Log}, nil
}

// Send sends the records as JSON lines, in requests of at most
// maxRequest bytes.
func (s *httpSender) Send(ctx context.Context, batch []Record) (int, error) {
	h, err := headers(ctx, s.p.creds, s.p.sink, s.p.org)
	if err != nil {
		return 0, err
	}
	sizes := make([]int, len(batch))
	for i, r := range batch {
		sizes[i] = len(r.JSON) + 1
	}
	done, dropped, err := sendParts(ctx, sizes, maxRequest, func(ctx context.Context, lo, hi int) (result, error) {
		// A new buffer for each request: the transport can read the
		// body of a request after it answers.
		body := make([]byte, 0, sizeOf(sizes[lo:hi]))
		for _, r := range batch[lo:hi] {
			body = append(body, oneLine(r.JSON)...)
			body = append(body, '\n')
		}
		res, _, err := s.p.post(ctx, h, ndjsonType, body)
		return res, err
	})
	return finish(s.log, s.p.sink, done, dropped, err)
}

// Close closes the connections.
func (s *httpSender) Close() error {
	s.p.reset()
	return nil
}
