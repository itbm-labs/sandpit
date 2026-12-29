package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/netip"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/usage"
)

// maxHeaderBytes limits the request head from the guest: the request line
// and the headers.
const maxHeaderBytes = 64 << 10

// plainTarget tells how a plain HTTP connection finds the destination of
// each request.
type plainTarget struct {
	pathType audit.PathType
	// proxy is the forward proxy: CONNECT and absolute URLs only.
	proxy bool
	// fixed tells that all requests go to host, ip and port (a CONNECT
	// tunnel or a host service). Else the host comes from the Host header
	// of each request, and ip and port are the destination of the guest.
	fixed bool
	// tunnel tells that the connection is a CONNECT tunnel: each request
	// must name the CONNECT host, as in an intercepted connection.
	tunnel bool
	host   string
	ip     netip.Addr
	// mapIP is the address for the DNS map, when ip is not valid because
	// the guest connected to a placeholder address.
	mapIP netip.Addr
	port  uint16
	// early is the dial that the gateway made before the guest spoke, or
	// nil. Only a failed dial counts (see earlyDial.failed).
	early *earlyDial
}

// httpProxy serves HTTP requests of one guest connection and sends them
// upstream: plain HTTP, or the requests in an intercepted TLS connection.
type httpProxy struct {
	f *flow
	// pt is set for plain HTTP, ic for an intercepted connection.
	pt *plainTarget
	ic *upstream
	tr *http.Transport
	// h2c is the transport for HTTP/2 requests with prior knowledge on a
	// plain connection. It speaks HTTP/2 to the upstream with no TLS.
	h2c    *http.Transport
	rp     *httputil.ReverseProxy
	active activeCount
	// pins are the addresses of the hosts that the gateway dials by name.
	pins pins
	// earlyUsed tells that a request got the error of plainTarget.early.
	// The next request dials.
	earlyUsed atomic.Bool
	// connected tells that a request got a connection to a server.
	connected atomic.Bool
}

// reqInfo is the state of one proxied request. The request context
// carries it to the reverse proxy and the transport.
type reqInfo struct {
	u        *upstream
	scheme   string
	urlHost  string // "host:port" for the URL and the dial
	hostHdr  string
	credHost string
	tls      bool
	// bound tells that the gateway writes credentials into the requests to
	// the host. It then asks for a body with no content coding, so that the
	// scrub of the response sees plain bytes. It does the same when model
	// is set, so that it can count the tokens.
	bound  bool
	method string
	path   string
	// h2c tells that the guest sent the request with HTTP/2 on a plain
	// connection.
	h2c bool
	// proxy is the upstream proxy for a plain HTTP request that goes to
	// the proxy in absolute form, and proxyAddr is its "host:port".
	proxy     *url.URL
	proxyAddr string

	// preq and dec are the policy request and the decision for the
	// name. pin is the address set of the host when the gateway dials by
	// name, and addrDec is the decision with its addresses when an HTTP
	// rule of an address allows the request (see checkAddrs).
	preq    policy.Request
	dec     policy.Decision
	pin     *addrPin
	addrDec *policy.Decision

	mu       sync.Mutex
	misuseE  *credentials.Misuse
	placeE   *credentials.PlaceError
	denied   *dialDenied
	scrubE   *credentials.ScrubError
	remote   netip.Addr
	upSent   atomic.Int64
	upRecv   atomic.Int64
	upgraded atomic.Bool
	// connected tells that the request got a connection to a server.
	connected atomic.Bool
	// oauth tells that the OAuth endpoints handled the request.
	oauth atomic.Bool
	// model is the model API of the request when the gateway counts its
	// tokens, or nil.
	model *usage.Endpoint
	// note tells what a server or a credential helper did with a
	// credential of the request, and why the request failed, for the record.
	note string
}

func (ri *reqInfo) setMisuse(m *credentials.Misuse) {
	ri.mu.Lock()
	if ri.misuseE == nil {
		ri.misuseE = m
	}
	ri.mu.Unlock()
}

// setPlace keeps the first request place error, and makes the record a
// deny.
func (ri *reqInfo) setPlace(e *credentials.PlaceError) {
	ri.mu.Lock()
	defer ri.mu.Unlock()
	if ri.placeE == nil {
		ri.placeE = e
		ri.denied = &dialDenied{ruleID: policy.RuleCredentialPlace, reason: placeReason(e)}
	}
}

func (ri *reqInfo) getPlace() *credentials.PlaceError {
	ri.mu.Lock()
	defer ri.mu.Unlock()
	return ri.placeE
}

// placeReason is the reason of a block for e.
func placeReason(e *credentials.PlaceError) string { return sentence(e.Error()) }

// sentence makes a sentence for a record of the text of an error. With no
// text, there is no sentence.
func sentence(t string) string {
	if t == "" {
		return ""
	}
	return cleanText(strings.ToUpper(t[:1])+t[1:]+".", 600)
}

// addNote adds a sentence about a credential or a failure to the record.
func (ri *reqInfo) addNote(s string) {
	if s == "" {
		return
	}
	ri.mu.Lock()
	ri.note += " " + s
	ri.mu.Unlock()
}

// setScrubError keeps err when it is the error of a response that the
// gateway cannot check for secret values.
func (ri *reqInfo) setScrubError(err error) {
	var se *credentials.ScrubError
	if errors.As(err, &se) {
		ri.mu.Lock()
		ri.scrubE = se
		ri.mu.Unlock()
	}
}

func (ri *reqInfo) getMisuse() *credentials.Misuse {
	ri.mu.Lock()
	defer ri.mu.Unlock()
	return ri.misuseE
}

type reqInfoKey struct{}

func infoFrom(ctx context.Context) *reqInfo {
	ri, _ := ctx.Value(reqInfoKey{}).(*reqInfo)
	return ri
}

// activeCount counts the handlers that run, so that the connection waits
// for all of them before it ends.
type activeCount struct {
	mu   sync.Mutex
	cond *sync.Cond
	n    int
}

func (a *activeCount) add() {
	a.mu.Lock()
	a.n++
	a.mu.Unlock()
}

func (a *activeCount) done() {
	a.mu.Lock()
	a.n--
	if a.n == 0 && a.cond != nil {
		a.cond.Broadcast()
	}
	a.mu.Unlock()
}

func (a *activeCount) wait() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cond == nil {
		a.cond = sync.NewCond(&a.mu)
	}
	for a.n > 0 {
		a.cond.Wait()
	}
}

// Limits of the transport of one guest connection. With the upstream
// connection limit of the sandbox, they stop one guest connection from
// holding many upstream connections, for example with a new Host header in
// each request.
const (
	maxIdleConns        = 8
	maxIdleConnsPerHost = 4
	maxConnsPerHost     = 16
	idleConnTimeout     = 60 * time.Second
	// maxGuestStreams limits the HTTP/2 streams of one guest connection.
	maxGuestStreams = 64
	// upstreamStreamBuffer and upstreamConnBuffer limit the data that an
	// upstream HTTP/2 connection receives before the guest reads it: the
	// receive window of each stream and of the connection. The upstream
	// cannot send more, so a guest that does not read cannot make the
	// daemon hold more. The stream window is the window of a yamux stream.
	upstreamStreamBuffer = 1 << 20
	upstreamConnBuffer   = 2 << 20
)

func newHTTPProxy(f *flow, pt *plainTarget, ic *upstream) *httpProxy {
	p := &httpProxy{f: f, pt: pt, ic: ic}
	p.tr = p.transport()
	p.tr.ForceAttemptHTTP2 = true
	p.tr.Proxy = p.proxy
	if pt != nil {
		p.h2c = p.transport()
		var protos http.Protocols
		protos.SetUnencryptedHTTP2(true)
		p.h2c.Protocols = &protos
	}
	p.rp = &httputil.ReverseProxy{
		Rewrite:      p.rewrite,
		Transport:    roundTripper{p},
		ErrorHandler: p.proxyError,
		ErrorLog:     f.g.errLog(),
	}
	return p
}

func (p *httpProxy) transport() *http.Transport {
	return &http.Transport{
		DialContext:           p.dial,
		TLSClientConfig:       &tls.Config{RootCAs: p.f.g.opts.UpstreamRootCAs, MinVersion: tls.VersionTLS12},
		MaxIdleConns:          maxIdleConns,
		MaxIdleConnsPerHost:   maxIdleConnsPerHost,
		MaxConnsPerHost:       maxConnsPerHost,
		IdleConnTimeout:       idleConnTimeout,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: time.Second,
		// The gateway sends the body of the server with no change. With
		// compression on, the transport asks for gzip when the guest did
		// not, and decodes the answer: a downloaded file then gets other
		// bytes and no length.
		DisableCompression: true,
		// Responses of model APIs can take minutes, so there is no
		// response header timeout.
		MaxResponseHeaderBytes: 1 << 20,
		// The defaults of the HTTP/2 client are a window of 4 MiB for
		// each stream and 1 GiB for the connection.
		HTTP2: &http.HTTP2Config{
			MaxReceiveBufferPerStream:     upstreamStreamBuffer,
			MaxReceiveBufferPerConnection: upstreamConnBuffer,
		},
	}
}

func (p *httpProxy) close() {
	p.tr.CloseIdleConnections()
	if p.h2c != nil {
		p.h2c.CloseIdleConnections()
	}
}

// proxy is the Proxy function of the transport. A plain HTTP request for a
// name goes to the upstream proxy in absolute form (see plainProxy). The
// gateway sends all other requests itself, through dialUpstream.
func (p *httpProxy) proxy(req *http.Request) (*url.URL, error) {
	ri := infoFrom(req.Context())
	if ri == nil || ri.tls || ri.h2c {
		return nil, nil
	}
	u := *ri.u
	ri.mu.Lock()
	if ri.pin != nil {
		u.addrs, u.proxyCheck = ri.pin.addrs, ri.pin.proxyCheck
	}
	ri.mu.Unlock()
	proxy, err := p.f.g.plainProxy(req.Context(), p.f.sb, &u)
	if err != nil || proxy == nil {
		return nil, err
	}
	ri.mu.Lock()
	ri.proxy, ri.proxyAddr = proxy, proxyAddr(proxy)
	ri.mu.Unlock()
	return proxy, nil
}

// dial is the dial function of the transport. The request context names
// the upstream that the decision allowed, or the upstream proxy that the
// Proxy function chose.
func (p *httpProxy) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	ri := infoFrom(ctx)
	if ri == nil {
		return nil, &dialDenied{ruleID: policy.RuleInvalidRequest, reason: "The gateway has no decision for this destination."}
	}
	ri.mu.Lock()
	viaProxy := ri.proxy != nil && addr == ri.proxyAddr
	ri.mu.Unlock()
	if viaProxy {
		return p.f.g.dialProxyServer(ctx, p.f.sb, addr)
	}
	if ri.urlHost != addr {
		return nil, &dialDenied{ruleID: policy.RuleInvalidRequest, reason: "The gateway has no decision for this destination."}
	}
	u := *ri.u
	if p.pt != nil {
		if err := p.pt.early.failed(&u); err != nil && p.earlyUsed.CompareAndSwap(false, true) {
			return nil, err
		}
	}
	if !u.byName() {
		return p.f.g.dialUpstream(ctx, p.f.sb, &u)
	}
	// The connection goes to an address of the set of the host, which
	// the decisions of all requests that can use it checked (see pins).
	pin := p.pins.use(u.hostPort())
	if pin == nil {
		return nil, errors.New("the request ended before the gateway connected")
	}
	u.addrs, u.proxyCheck = pin.addrs, pin.proxyCheck
	c, err := p.f.g.dialUpstream(ctx, p.f.sb, &u)
	if err != nil {
		p.pins.release(pin)
		return nil, err
	}
	return &budgetConn{Conn: c, release: func() { p.pins.release(pin) }}, nil
}

func (p *httpProxy) rewrite(pr *httputil.ProxyRequest) {
	ri := infoFrom(pr.In.Context())
	pr.Out.URL.Scheme = ri.scheme
	pr.Out.URL.Host = ri.urlHost
	pr.Out.Host = ri.hostHdr
	// The reverse proxy removes the X-Forwarded headers of the guest. The
	// gateway is transparent, so it keeps them as they are, and adds none.
	for _, k := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
		if v, ok := pr.In.Header[k]; ok {
			pr.Out.Header[k] = v
		}
	}
	if ri.bound || ri.model != nil {
		pr.Out.Header.Set("Accept-Encoding", "identity")
	}
	if ri.model != nil {
		// With no compression, the gateway can read the messages.
		pr.Out.Header.Del("Sec-Websocket-Extensions")
	}
	// A protocol upgrade turns the connection into a stream with no
	// checks of each request. The gateway allows only WebSocket when HTTP
	// rules apply, and never h2c: after "Upgrade: h2c", the guest could
	// send HTTP/2 requests for other hosts. With no Upgrade request, an
	// upstream 101 answer fails.
	if up := pr.Out.Header.Get("Upgrade"); up != "" {
		ws := strings.EqualFold(strings.TrimSpace(up), "websocket")
		if !ws && (ri.u.dec.HTTPRules || upgradeHasToken(up, "h2c")) {
			pr.Out.Header.Del("Upgrade")
			pr.Out.Header.Del("Connection")
			p.f.log.Debug("gateway: protocol upgrade removed", "host", ri.u.label())
		}
	}
}

// upgradeHasToken tells if an Upgrade header value names the protocol.
func upgradeHasToken(v, proto string) bool {
	for _, t := range strings.Split(v, ",") {
		t = strings.TrimSpace(t)
		if i := strings.IndexByte(t, '/'); i >= 0 {
			t = t[:i]
		}
		if strings.EqualFold(t, proto) {
			return true
		}
	}
	return false
}

// roundTripper injects credentials, blocks misuse, gives the OAuth
// endpoints to Options.OAuth and scrubs responses. The order is: load the
// values (with a refresh of an OAuth record that expires soon), the
// credential check and injection, the OAuth endpoints, the upstream
// request, the check for a refused credential (sendWithCreds), the count of
// the tokens (countUsage), the scrub of the response.
type roundTripper struct{ p *httpProxy }

func (rt roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	p := rt.p
	ri := infoFrom(req.Context())
	if ri == nil {
		return nil, errors.New("gateway: request with no state")
	}
	inj, creds := p.f.g.opts.Injector, p.f.creds
	// vals are the values that the request gets. The response is scrubbed
	// of the same values, so that a store failure or a new value in
	// between cannot let an injected value through.
	var vals *credentials.Values
	if inj != nil && (creds != nil || inj.HostKeys(ri.credHost) != credentials.KeysAny) {
		var err error
		if vals, err = inj.LoadContext(req.Context(), creds); err != nil {
			return nil, fmt.Errorf("credentials: %w", err)
		}
		before := req.Header.Clone()
		m, err := vals.PrepareGuest(req, ri.credHost, ri.tls)
		if err != nil {
			return nil, fmt.Errorf("credentials: %w", err)
		}
		if m != nil {
			return nil, m
		}
		if names := changedHeaders(before, req.Header); len(names) > 0 {
			p.f.log.Debug("gateway: credentials written", "host", ri.u.label(), "headers", names)
		}
		if vals.OwnKeyRemoved() {
			ri.addNote(ownKeyNote)
		}
		if req.Body != nil && req.Body != http.NoBody {
			req.Body = &misuseBody{ReadCloser: req.Body, ri: ri}
		}
	}
	// The registry logins of docker-auth@1 (credentials/dockerauth.go).
	var dx *credentials.DockerExchange
	if da := credentials.DockerAuthFor(p.f.sb.ID); da != nil {
		var err error
		if dx, err = da.Prepare(req, ri.credHost, ri.tls); err != nil {
			return nil, err
		}
	}
	send := func(req *http.Request) (*http.Response, error) { return p.sendWithCreds(req, ri, vals) }
	// read is send for an answer that the gateway itself reads. The OAuth
	// endpoints and docker-auth@1 remove the Accept-Encoding of the guest.
	read := func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Accept-Encoding") != "" {
			return send(req)
		}
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := send(req)
		if err == nil {
			credentials.DecodeResponse(resp)
		}
		return resp, err
	}
	var resp *http.Response
	var err error
	if kp := p.kitOAuthEndpoint(ri, req); kp != nil {
		ri.oauth.Store(true)
		resp, err = p.kitOAuthRoundTrip(req, ri, kp, read)
	} else if osb := p.oauthSandbox(ri); osb != nil && p.f.g.opts.OAuth.Match(osb, ri.credHost, req) {
		ri.oauth.Store(true)
		resp, err = p.f.g.opts.OAuth.RoundTrip(req, osb, ri.credHost, read)
	} else if dx.ReadsAnswer() {
		resp, err = read(req)
	} else {
		resp, err = send(req)
	}
	if err != nil {
		if m := ri.getMisuse(); m != nil {
			return nil, m
		}
		if e := ri.getPlace(); e != nil {
			return nil, e
		}
		return nil, err
	}
	// Before the scrub, which can compress the body again.
	p.countUsage(ri, req.Header, resp)
	if vals != nil {
		if err := vals.ScrubHost(resp, ri.bound); err != nil {
			return nil, err
		}
		if ri.bound && resp.Body != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			resp.Body = &scrubbedBody{ReadCloser: resp.Body, ri: ri}
		}
	}
	if err := dx.Response(resp); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		if rwc, ok := resp.Body.(io.ReadWriteCloser); ok {
			// The reverse proxy writes the 101 answer to the hijacked
			// connection, not through the response writer.
			ri.upgraded.Store(true)
			resp.Body = &countRWC{ReadWriteCloser: rwc, ri: ri}
		}
	}
	return resp, nil
}

// Notes of a Git read that goes with no credential (credentials.Values).
const (
	gitRetryNote = "The gateway sent the Git request again with no secret, because the server refused the secret and the repository can be public."
	gitDropNote  = "The gateway sent the Git request with no secret, because the server refused the github secret before."
)

// ownKeyNote is the note of a request that lost a credential that is not from
// the gateway (credentials.Values.OwnKeyRemoved).
const ownKeyNote = "The request also had a credential that is not from the gateway. The gateway removed it, because the setting credentials.only_injected is on."

// sendWithCreds is send. It also looks for an answer that refuses a
// credential of the request (credentials.Values.Answered). A Git read whose
// credential GitHub refuses gets a second try with no credential. When the
// second try fails too, the guest gets the first answer.
func (p *httpProxy) sendWithCreds(req *http.Request, ri *reqInfo, vals *credentials.Values) (*http.Response, error) {
	if vals == nil || ri.oauth.Load() {
		return p.send(req, ri, vals)
	}
	if vals.DropForGitRead(req) {
		ri.addNote(gitDropNote)
	}
	resp, err := p.send(req, ri, vals)
	if err != nil {
		return nil, err
	}
	// The note of the answer ends with a command, so it is the last note.
	note := vals.Answered(resp, ri.credHost)
	defer func() { ri.addNote(note) }()
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	again, ok := vals.GitReadRetry(req)
	if !ok {
		return resp, nil
	}
	second, err := p.send(again, ri, vals)
	if err != nil {
		return resp, nil
	}
	if second.StatusCode >= 400 {
		_ = second.Body.Close()
		return resp, nil
	}
	_ = resp.Body.Close()
	ri.addNote(gitRetryNote)
	return second, nil
}

// send sends a request upstream: the address check of the host, then the
// transport. vals scrub the headers of 1xx answers; the caller scrubs the
// final answer.
func (p *httpProxy) send(req *http.Request, ri *reqInfo, vals *credentials.Values) (*http.Response, error) {
	// After the credential check: the name can hold a value, and the
	// lookup sends it to the DNS servers of the host.
	if err := p.checkAddrs(req.Context(), ri); err != nil {
		return nil, err
	}
	// The trace keeps the address of the connection that the request
	// uses. A connection to the upstream proxy has no IP address (see
	// proxyConn). It also scrubs the headers of 1xx answers, which the
	// reverse proxy copies to the guest before the final answer comes.
	trace := &httptrace.ClientTrace{GotConn: func(ci httptrace.GotConnInfo) {
		ri.connected.Store(true)
		p.connected.Store(true)
		if ip, ok := remoteIP(ci.Conn); ok && !ri.u.isHostService() {
			ri.mu.Lock()
			ri.remote = ip
			ri.mu.Unlock()
		}
	}}
	if vals != nil {
		trace.Got1xxResponse = func(code int, h textproto.MIMEHeader) error {
			vals.ScrubResponse(&http.Response{StatusCode: code, Header: http.Header(h)})
			return nil
		}
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	tr := p.tr
	if ri.h2c {
		tr = p.h2c
	}
	return tr.RoundTrip(req)
}

// oauthSandbox returns the sandbox for the OAuth endpoints, or nil when
// the request does not go to them: the gateway has no OAuth endpoints, the
// request is not TLS, or the sandbox binds no service with an OAuth
// provider.
func (p *httpProxy) oauthSandbox(ri *reqInfo) *oauth.Sandbox {
	if !ri.tls {
		return nil
	}
	return p.f.oauthSandbox()
}

// checkAddrs is for a request that the gateway dials by name. It takes the
// address set of the host (see pins), and the policy decides with these
// addresses: their deny rules and HTTP rules apply, and not those of the
// address that the guest chose. A deny is a dialDenied error, which gives
// the blocked page and the record.
func (p *httpProxy) checkAddrs(ctx context.Context, ri *reqInfo) error {
	if !ri.u.byName() {
		return nil
	}
	ri.mu.Lock()
	pin := ri.pin
	ri.mu.Unlock()
	if pin == nil {
		var err error
		if pin, err = p.takePin(ctx, ri.u); err != nil {
			return err
		}
		ri.mu.Lock()
		ri.pin = pin
		ri.mu.Unlock()
	}
	if len(pin.addrs) == 0 {
		// Only the upstream proxy resolves the name (see proxyresolve.go).
		d := ri.dec
		d.Reason += proxyResolvesNote
		ri.mu.Lock()
		ri.addrDec = &d
		ri.mu.Unlock()
		return nil
	}
	d := p.f.decideAddrs(ri.preq, pin.addrs, ri.dec)
	if d.Action != policy.Allow {
		return &dialDenied{ruleID: d.RuleID, reason: d.Reason}
	}
	if d.RuleID != ri.dec.RuleID {
		ri.mu.Lock()
		ri.addrDec = &d
		ri.mu.Unlock()
	}
	return nil
}

// changedHeaders returns the names of the headers that differ. The values
// are never logged.
func changedHeaders(a, b http.Header) []string {
	var names []string
	for k, v := range b {
		if !slices.Equal(a[k], v) {
			names = append(names, k)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return names
}

// misuseBody keeps the misuse, or the placeholder in the wrong place, that
// the credential check finds in a request body.
type misuseBody struct {
	io.ReadCloser
	ri *reqInfo
}

func (b *misuseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		var m *credentials.Misuse
		var pe *credentials.PlaceError
		if errors.As(err, &m) {
			b.ri.setMisuse(m)
		} else if errors.As(err, &pe) {
			b.ri.setPlace(pe)
		}
	}
	return n, err
}

// scrubbedBody keeps the error of a response body that the gateway cannot
// check for secret values, for the record of the request.
type scrubbedBody struct {
	io.ReadCloser
	ri *reqInfo
}

func (b *scrubbedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.ri.setScrubError(err)
	}
	return n, err
}

// countRWC counts the bytes of an upgraded connection (WebSocket).
type countRWC struct {
	io.ReadWriteCloser
	ri *reqInfo
}

func (c *countRWC) Read(p []byte) (int, error) {
	n, err := c.ReadWriteCloser.Read(p)
	c.ri.upRecv.Add(int64(n))
	return n, err
}

func (c *countRWC) Write(p []byte) (int, error) {
	n, err := c.ReadWriteCloser.Write(p)
	c.ri.upSent.Add(int64(n))
	return n, err
}

// proxyError answers a request that the gateway could not send.
func (p *httpProxy) proxyError(w http.ResponseWriter, r *http.Request, err error) {
	ri := infoFrom(r.Context())
	var m *credentials.Misuse
	if errors.As(err, &m) || ri != nil && ri.getMisuse() != nil {
		if m == nil {
			m = ri.getMisuse()
		}
		if ri != nil {
			ri.setMisuse(m)
		}
		writeBlocked(w, p.blockOf(ri, misuseRule(m), m.Error()), true)
		return
	}
	var pe *credentials.PlaceError
	if errors.As(err, &pe) {
		if ri != nil {
			ri.setPlace(pe)
		}
		b := p.blockOf(ri, policy.RuleCredentialPlace, placeReason(pe))
		b.place = pe
		writeBlocked(w, b, false)
		return
	}
	var ok *credentials.OwnKeyError
	if errors.As(err, &ok) {
		reason := sentence(ok.Error())
		if ri != nil {
			ri.mu.Lock()
			ri.denied = &dialDenied{ruleID: policy.RuleOnlyInjected, reason: reason}
			ri.mu.Unlock()
		}
		b := p.blockOf(ri, policy.RuleOnlyInjected, reason)
		b.ownKey = ok
		writeBlocked(w, b, false)
		if ok.Own {
			p.f.ownKeyAlert(ok.Host, reason)
		}
		return
	}
	if dd := asDialDenied(err); dd != nil {
		if ri != nil {
			ri.mu.Lock()
			ri.denied = dd
			ri.mu.Unlock()
		}
		writeBlocked(w, p.blockOf(ri, dd.ruleID, dd.reason), false)
		return
	}
	// The OAuth endpoints refuse a request that would give a real
	// credential to the guest. The answer is a JSON error, which the
	// agent can read, and the record has the rule of the block.
	var be *oauth.BlockedError
	if errors.As(err, &be) {
		if ri != nil {
			ri.mu.Lock()
			ri.denied = &dialDenied{ruleID: policy.RuleOAuthBlocked, reason: be.Reason}
			ri.mu.Unlock()
		}
		status := be.Status
		if status < 400 || status > 599 {
			status = http.StatusForbidden
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Length", strconv.Itoa(len(be.Body)))
		w.WriteHeader(status)
		_, _ = w.Write(be.Body)
		return
	}
	// A credential binding of the request is over its rate limit
	// (credentials.rate_limits). The gateway did not send the request.
	// The record is a deny with the rule of the limit; the limiter sends
	// the alert.
	var rl *credentials.RateLimitError
	if errors.As(err, &rl) {
		reason := cleanText(rl.Error(), 300)
		if ri != nil {
			ri.mu.Lock()
			ri.denied = &dialDenied{ruleID: policy.RuleCredentialRateLimit, reason: reason}
			ri.mu.Unlock()
		}
		writeRateLimited(w, hostLabel(ri), reason, rl.RetryAfterSeconds())
		return
	}
	// The credential injector refuses some requests with a status, for
	// example 413 for a body that is too large to sign. Its text has no
	// request data and no secret.
	var re *credentials.RequestError
	if errors.As(err, &re) && re.StatusCode >= 400 && re.StatusCode <= 599 {
		p.f.log.Debug("gateway: credentials refused the request", "host", hostLabel(ri), "status", re.StatusCode, "err", re)
		msg := "Sandpit gateway: " + cleanText(re.Error(), 300) + "\n"
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(msg)))
		w.WriteHeader(re.StatusCode)
		_, _ = io.WriteString(w, msg)
		return
	}
	// The credential helper of the secret of this host failed. The error
	// of the helper stays on the host: the guest gets the name only.
	var he *credentials.SecretError
	if errors.As(err, &he) {
		text := cleanText(he.Error(), 300)
		if ri != nil {
			ri.addNote(sentence(text))
		}
		// The helper store logs the error and sends the alert.
		p.f.log.Debug("gateway: a credential helper failed, so the request fails", "host", hostLabel(ri), "scope", he.Scope, "name", he.Name, "helper", he.Helper)
		msg := "Sandpit gateway: " + text + ".\n" + he.Hint() + "\n"
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(msg)))
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, msg)
		return
	}
	// The gateway did not send the answer, because it cannot check it.
	var se *credentials.ScrubError
	if errors.As(err, &se) {
		if ri != nil {
			ri.setScrubError(err)
		}
		msg := "Sandpit gateway: " + cleanText(se.Error(), 600) + "\n"
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(msg)))
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, msg)
		return
	}
	p.f.log.Debug("gateway: upstream request failed", "host", hostLabel(ri), "err", err)
	if errors.Is(err, context.Canceled) {
		// The guest went away.
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	text := cleanText(err.Error(), 300)
	if ri != nil {
		// The record of the request then tells the cause of the status 502.
		ri.addNote("The request to the upstream server failed: " + text)
	}
	msg := "Sandpit gateway: the request to the upstream server failed: " + text + "\n"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(msg)))
	w.WriteHeader(http.StatusBadGateway)
	_, _ = io.WriteString(w, msg)
}

// writeRateLimited answers a request over the rate limit of a credential
// binding: HTTP 429 with Retry-After, and a text page with the host, the
// rule and the reason.
func writeRateLimited(w http.ResponseWriter, host, reason string, retryAfter int) {
	host = cleanText(host, 260)
	if host == "" {
		host = "(unknown host)"
	}
	var b strings.Builder
	b.WriteString("Rate limit of a Sandpit credential\n\n")
	b.WriteString("Host:   " + host + "\n")
	b.WriteString("Rule:   " + policy.RuleCredentialRateLimit + "\n")
	b.WriteString("Reason: " + cleanText(reason, 1000) + "\n\n")
	b.WriteString("The gateway did not send the request. Try again after the time in the\n" +
		"Retry-After header. See the records in \"sandpit policy log\".\n\n" +
		"To change the limit, run on the host, with the name of the credential:\n\n" +
		"  sandpit settings set credentials.rate_limits.NAME 60/m\n")
	body := b.String()
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Retry-After", strconv.Itoa(max(retryAfter, 1)))
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = io.WriteString(w, body)
}

// blockOf returns the block of a request that the gateway did not send.
func (p *httpProxy) blockOf(ri *reqInfo, ruleID, reason string) block {
	b := block{sandbox: p.f.sb.Name, ruleID: ruleID, reason: reason}
	if ri != nil && ri.u != nil {
		b.host, b.port = ri.u.label(), ri.u.port
		b.method, b.path = ri.method, ri.path
	}
	return b
}

func hostLabel(ri *reqInfo) string {
	if ri == nil || ri.u == nil {
		return ""
	}
	return ri.u.label()
}

// countWriter counts the bytes to the guest and keeps the status. It also
// tells the stall watch (see watch) when a write to the guest waits.
type countWriter struct {
	http.ResponseWriter
	status int
	n      atomic.Int64
	// busy is the time when the write or the flush that runs began, or nil.
	// It is no Unix time: the wall clock also goes on while the computer
	// sleeps, and a sleep is not a guest that takes no data.
	busy atomic.Pointer[time.Time]
	// stalled tells that the watch ended the response.
	stalled atomic.Bool
	// conn is the guest connection of an HTTP/2 response, or nil.
	conn *trackedConn
}

// newCountWriter returns the countWriter for the response w to r.
func newCountWriter(w http.ResponseWriter, r *http.Request) *countWriter {
	cw := &countWriter{ResponseWriter: w}
	if r.ProtoMajor == 2 {
		cw.conn, _ = r.Context().Value(writeConnKey{}).(*trackedConn)
	}
	return cw
}

// stallText is the text for the record when the response ended because the
// guest took no data: the watch ended it, or the HTTP/2 server closed the
// connection of this and other responses. Else it is empty.
func (w *countWriter) stallText() string {
	if !w.stalled.Load() && (w.conn == nil || !w.conn.stalled.Load()) {
		return ""
	}
	return fmt.Sprintf(" The guest took no data for %s, so the gateway ended the response.", guestWriteStall)
}

func (w *countWriter) begin() { now := time.Now(); w.busy.Store(&now) }
func (w *countWriter) end()   { w.busy.Store(nil) }

func (w *countWriter) WriteHeader(code int) {
	if w.status == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		w.status = code
	}
	w.begin()
	defer w.end()
	w.ResponseWriter.WriteHeader(code)
}

func (w *countWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.begin()
	n, err := w.ResponseWriter.Write(b)
	w.end()
	w.n.Add(int64(n))
	return n, err
}

// FlushError is the flush of http.ResponseController, which the reverse
// proxy uses.
func (w *countWriter) FlushError() error {
	w.begin()
	defer w.end()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *countWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// watch ends the response when one write or flush to the guest waits for
// stall: the guest takes no data. abort then cancels the upstream request,
// which frees its buffers, and a write deadline in the past ends the
// write. A guest that reads slowly is not stopped: each write that ends
// starts the time again. stop ends the watch.
func (w *countWriter) watch(stall time.Duration, abort func()) (stop func()) {
	var mu sync.Mutex
	var t *time.Timer
	stopped := false
	check := func() {
		next := stall
		if b := w.busy.Load(); b != nil {
			waited := time.Since(*b)
			if waited >= stall {
				w.stalled.Store(true)
				abort()
				_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now())
				return
			}
			next = stall - waited
		}
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			t.Reset(next)
		}
	}
	mu.Lock()
	t = time.AfterFunc(stall, check)
	mu.Unlock()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		t.Stop()
	}
}

// countBody counts the bytes of a request body.
type countBody struct {
	io.ReadCloser
	n atomic.Int64
}

func (b *countBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

// requestPath returns the path of a request for the policy, with no query.
func requestPath(r *http.Request) string {
	if r.URL == nil {
		return "/"
	}
	if r.URL.Opaque != "" || r.URL.Path == "*" {
		if r.URL.Path == "*" {
			return "*"
		}
		return r.URL.Opaque
	}
	p := r.URL.EscapedPath()
	if p == "" {
		p = "/"
	}
	return p
}

// splitHost reads a Host value: "host", "host:port", "[v6]" or
// "[v6]:port". The host is in lower case with no trailing dot, and an IPv6
// literal has no brackets. An alias of host.sandpit.internal gives that
// name. port is 0 when there is none.
func splitHost(s string) (string, uint16, bool) {
	if s == "" {
		return "", 0, true
	}
	h, p, err := net.SplitHostPort(s)
	if err != nil {
		h, p = s, ""
		if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
			h = h[1 : len(h)-1]
		}
	}
	var port uint16
	if p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return "", 0, false
		}
		port = uint16(n)
	}
	if a := literal(h); a.IsValid() {
		return a.String(), port, true
	}
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "" || strings.ContainsAny(h, "[]:@/ ") {
		return "", 0, false
	}
	return netconf.Canonical(h), port, true
}

// target finds the destination of one request. It returns an HTTP status
// and a message for a request that the gateway refuses at once.
func (p *httpProxy) target(r *http.Request) (*upstream, int, string) {
	if p.ic != nil {
		u := *p.ic
		host, port, ok := splitHost(r.Host)
		want := u.host
		if want == "" {
			want = addrString(u.ip)
		}
		if !ok || host != want || port != 0 && port != u.port {
			return &u, http.StatusMisdirectedRequest, fmt.Sprintf("Sandpit gateway: this connection is for %s; the request names %s.", want, cleanText(r.Host, 260))
		}
		return &u, 0, ""
	}
	pt := p.pt
	u := &upstream{ip: pt.ip, port: pt.port, path: requestPath(r)}
	switch {
	case pt.fixed:
		u.host = pt.host
		if pt.tunnel && r.Host != "" {
			host, port, ok := splitHost(r.Host)
			want := u.label()
			if !ok || host != want || port != 0 && port != pt.port {
				return u, http.StatusMisdirectedRequest, fmt.Sprintf("Sandpit gateway: this tunnel is for %s; the request names %s.\n", want, cleanText(r.Host, 260))
			}
		}
	case pt.proxy:
		if !r.URL.IsAbs() || r.URL.Host == "" {
			return u, http.StatusBadRequest, "Sandpit gateway: this is an HTTP proxy. Send CONNECT or an absolute URL, or use the proxy settings (HTTP_PROXY and HTTPS_PROXY).\n"
		}
		// Some clients (for example BusyBox wget) send an absolute https
		// URL to the proxy and no CONNECT. The gateway then makes the TLS
		// connection to the server itself, as common proxies do. Only the
		// sandbox network carries the plain request, and it holds only
		// placeholders.
		scheme := strings.ToLower(r.URL.Scheme)
		if scheme != "http" && scheme != "https" {
			return u, http.StatusBadRequest, "Sandpit gateway: the proxy accepts absolute URLs only with http or https.\n"
		}
		host, port, ok := splitHost(r.URL.Host)
		if !ok || host == "" {
			return u, http.StatusBadRequest, "Sandpit gateway: the URL has no valid host.\n"
		}
		if port == 0 {
			port = 80
			if scheme == "https" {
				port = 443
			}
		}
		u.host, u.ip, u.port = host, literal(host), port
		u.tls = scheme == "https"
		if u.ip.IsValid() {
			u.host = ""
		}
	default:
		host, _, ok := splitHost(r.Host)
		if !ok {
			return u, http.StatusBadRequest, "Sandpit gateway: the Host header is not valid.\n"
		}
		u.host = transparentHost(host)
		if u.host == "" {
			mapIP := pt.mapIP
			if !mapIP.IsValid() {
				mapIP = pt.ip
			}
			u.host = p.f.st.dns.lookup(mapIP, time.Now())
		}
	}
	return u, 0, ""
}

func (p *httpProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.active.add()
	defer p.active.done()
	f := p.f
	if p.pt != nil && p.pt.proxy && r.Method == http.MethodConnect {
		f.handleConnect(w, r)
		return
	}
	if p.pt != nil && p.pt.proxy && r.URL.IsAbs() && isMirrorHost(r.URL.Host) {
		f.serveMirrorForward(w, r)
		return
	}
	if p.pt != nil && p.pt.proxy && r.URL.IsAbs() && isMCPHost(r.URL.Host) {
		f.serveMCPForward(w, r)
		return
	}
	start := time.Now()
	pt := audit.PathIntercepted
	if p.pt != nil {
		pt = p.pt.pathType
	}
	u, status, msg := p.target(r)
	path := requestPath(r)
	rec := f.record(pt, u.label(), u.ip, u.port, policy.Decision{Action: policy.Deny, RuleID: policy.RuleInvalidRequest, Reason: strings.TrimSpace(msg)})
	rec.Method = cleanText(r.Method, 32)
	rec.Path = cleanText(path, 2048)
	if status == 0 && r.Method == http.MethodConnect {
		status, msg = http.StatusMethodNotAllowed, "Sandpit gateway: CONNECT is not allowed here.\n"
		rec.Reason = strings.TrimSpace(msg)
	}
	if status != 0 {
		rec.Status = status
		rec.DurationMS = time.Since(start).Milliseconds()
		f.audit(rec)
		w.Header().Set("Connection", "close")
		http.Error(w, msg, status)
		return
	}
	req := policy.Request{Host: u.host, IP: u.ip, Port: u.port, Method: r.Method, Path: path, Phase: policy.PhaseHTTP}
	if p.pt != nil && p.pt.proxy {
		req.IP = netip.Addr{} // The forward proxy has no destination address.
		if u.host == "" {
			req.Host = addrString(u.ip)
		}
	}
	d := f.decide(req, pt)
	rec = f.record(pt, u.label(), u.ip, u.port, d)
	rec.Method = cleanText(r.Method, 32)
	rec.Path = cleanText(path, 2048)
	if d.Action != policy.Allow {
		writeBlocked(w, f.blocked(u, d).request(r.Method, path), false)
		rec.Status = http.StatusForbidden
		rec.DurationMS = time.Since(start).Milliseconds()
		f.audit(rec)
		return
	}
	if p.pt != nil {
		u.dec = d
	}
	model := f.modelAPI(u, r, path)
	if err := f.checkBudget(model); err != nil {
		writeOverBudget(w, model.Format, err)
		rec.Decision, rec.RuleID, rec.Reason = string(policy.Deny), policy.RuleUsageBudget, cleanText(err.Error(), 1000)
		rec.Status = overBudgetStatus
		rec.DurationMS = time.Since(start).Milliseconds()
		f.audit(rec)
		return
	}
	ri := &reqInfo{
		model:   model,
		u:       u,
		scheme:  "http",
		urlHost: u.hostPort(),
		hostHdr: r.Host,
		method:  r.Method,
		path:    path,
		h2c:     p.pt != nil && r.ProtoMajor == 2,
		preq:    req,
		dec:     d,
	}
	if ri.hostHdr == "" {
		ri.hostHdr = ri.urlHost
	}
	ri.credHost = net.JoinHostPort(u.label(), strconv.Itoa(int(u.port)))
	if p.ic != nil || u.tls {
		ri.scheme, ri.tls = "https", true
		inj := f.g.opts.Injector
		ri.bound = inj != nil && f.creds != nil && inj.Bound(f.creds, ri.credHost)
	}
	cw := newCountWriter(w, r)
	var body *countBody
	if r.Body != nil && r.Body != http.NoBody {
		body = &countBody{ReadCloser: r.Body}
		r.Body = body
	}
	// live writes the state of the request into its record.
	live := func(rec *audit.Record) {
		ri.mu.Lock()
		defer ri.mu.Unlock()
		if ri.addrDec != nil {
			rec.RuleID = ri.addrDec.RuleID
			rec.Reason = ri.addrDec.Reason
		}
		if ri.remote.IsValid() {
			rec.IP = ri.remote.String()
		}
		if body != nil {
			rec.BytesSent = body.n.Load()
		}
		rec.BytesSent += ri.upSent.Load()
		rec.BytesReceived = cw.n.Load() + ri.upRecv.Load()
	}
	// The record is written also when the reverse proxy aborts the
	// handler with a panic.
	defer func() {
		live(&rec)
		ri.mu.Lock()
		p.pins.release(ri.pin)
		denied := ri.denied != nil
		if denied {
			rec.Decision = string(policy.Deny)
			rec.RuleID = ri.denied.ruleID
			rec.Reason = ri.denied.reason
		}
		if ri.scrubE != nil {
			rec.Reason = cleanText(rec.Reason+" "+ri.scrubE.Error(), 1000)
		}
		if ri.note != "" {
			rec.Reason = cleanText(rec.Reason+ri.note, 1000)
		}
		ri.mu.Unlock()
		rec.Status = cw.status
		if rec.Status == 0 && ri.upgraded.Load() {
			rec.Status = http.StatusSwitchingProtocols
		}
		rec.DurationMS = time.Since(start).Milliseconds()
		if ri.oauth.Load() && !denied {
			rec.Reason = cleanText(rec.Reason+" The gateway handled the OAuth endpoint, so the guest got no real token.", 1000)
		}
		if s := cw.stallText(); s != "" {
			rec.Reason = cleanText(rec.Reason+s, 1000)
		}
		if m := ri.getMisuse(); m != nil {
			f.misuse(rec, m)
			return
		}
		if !denied && !ri.connected.Load() {
			f.auditFailed(rec)
			return
		}
		f.audit(rec)
	}()
	defer f.opened(rec, start, live)()
	ctx, cancel := f.requestContext(r)
	defer cancel()
	stopWatch := cw.watch(guestWriteStall, cancel)
	defer stopWatch()
	p.rp.ServeHTTP(cw, r.WithContext(context.WithValue(ctx, reqInfoKey{}, ri)))
}

// guestConnKey is the context key of the plain guest connection of a
// request.
type guestConnKey struct{}

// writeConnKey is the context key of the guest connection of a request, also
// when it has TLS.
type writeConnKey struct{}

// requestContext returns the context of the upstream request. The HTTP
// server cancels the context of a request when the guest ends its stream.
// A guest that closes only its write side still waits for the response, so
// for HTTP/1 on a plain connection the upstream request continues. It
// stops when the sandbox stops, or when the gateway cannot write the
// response to the guest. The returned function ends the upstream request
// of each guest connection.
func (f *flow) requestContext(r *http.Request) (context.Context, context.CancelFunc) {
	tc, _ := r.Context().Value(guestConnKey{}).(*trackedConn)
	if tc == nil || r.ProtoMajor != 1 {
		return context.WithCancel(r.Context())
	}
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(r.Context()))
	stopReq := context.AfterFunc(r.Context(), func() {
		if !tc.halfClosed() {
			cancel(context.Cause(r.Context()))
		}
	})
	stopFlow := context.AfterFunc(f.ctx, func() { cancel(context.Cause(f.ctx)) })
	return ctx, func() {
		stopReq()
		stopFlow()
		cancel(context.Canceled)
	}
}

// servePlain serves plain HTTP requests on a guest connection.
func (f *flow) servePlain(conn net.Conn, pt *plainTarget) {
	tracked := newTrackedConn(conn)
	p := newHTTPProxy(f, pt, nil)
	defer p.close()
	// HTTP/2 with prior knowledge (h2c) is served too, so that each of its
	// requests gets a decision.
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetUnencryptedHTTP2(true)
	f.serveHTTP(tracked, tracked.done, p, protos)
}

// kitHTTPOnly tells if the kits of the sandbox allow only some HTTP
// requests to the host on the port (see policy.Engine.KitHTTPOnly).
func (f *flow) kitHTTPOnly(host string, port uint16) bool {
	return host != "" && f.g.opts.Policy != nil && f.g.opts.Policy.KitHTTPOnly(f.sb.Name, host, port)
}

// kitHTTPOnlyText is the start of the reason of a refusal for a host that
// the kits allow only for some HTTP requests.
func kitHTTPOnlyText(label string, port uint16) string {
	return fmt.Sprintf("The kits of the sandbox allow only some HTTP requests to %s:%d.", cleanText(label, 260), port)
}

// notHTTP is the decision for a connection to a host with HTTP rules that
// does not carry TLS or HTTP. The gateway cannot check the rules, so it
// denies the connection. For a host that the kits of the sandbox allow
// only for some HTTP requests, the rule is policy.RuleKitHTTPOnly.
func (f *flow) notHTTP(u *upstream) policy.Decision {
	if f.kitHTTPOnly(u.host, u.port) {
		return policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleKitHTTPOnly,
			Reason: kitHTTPOnlyText(u.label(), u.port) + " The connection does not carry TLS or HTTP, so the gateway refused it.",
		}
	}
	return noInterception(u.label(), u.port)
}

// noCA is the decision for a connection that needs TLS decryption when the
// gateway cannot decrypt it. why tells the cause.
func (f *flow) noCA(u *upstream, why string) policy.Decision {
	d := policy.Decision{Action: policy.Deny, RuleID: ruleNoInterception, Reason: why}
	if f.kitHTTPOnly(u.host, u.port) {
		d.RuleID = policy.RuleKitHTTPOnly
		d.Reason = kitHTTPOnlyText(u.label(), u.port) + " The gateway must decrypt TLS to check each request. " + why
	}
	return d
}

// intercept decrypts TLS from the guest with a leaf of the Sandpit CA, and
// serves HTTP/1.1 and HTTP/2. Each request gets its own decision. When the
// gateway cannot decrypt TLS, it closes the connection: it never sends
// data that it did not check.
func (f *flow) intercept(guest net.Conn, u *upstream, outer audit.PathType) {
	if f.g.opts.CA == nil {
		f.denyTLS(guest, outer, u.label(), u.ip, u.port, f.noCA(u, "The host needs TLS decryption, but the gateway has no CA."))
		return
	}
	cfg, err := f.g.opts.CA.ServerConfig(u.label(), true)
	if err != nil {
		f.denyTLS(guest, outer, u.label(), u.ip, u.port, f.noCA(u, cleanText("The gateway cannot make a certificate for the host: "+err.Error(), 500)))
		return
	}
	if u.host == netconf.HostName {
		// The guest can use an alias of the name. The certificate then
		// needs the alias.
		cfg = cfg.Clone()
		cfg.GetConfigForClient = func(hi *tls.ClientHelloInfo) (*tls.Config, error) {
			if name := strings.TrimSuffix(strings.ToLower(hi.ServerName), "."); netconf.IsHostAlias(name) {
				return f.g.opts.CA.ServerConfig(name, true)
			}
			return nil, nil
		}
	}
	cc := &countConn{Conn: guest}
	tracked := newTrackedConn(cc)
	tc := tls.Server(tracked, cfg)
	hctx, cancel := context.WithTimeout(f.ctx, handshakeTimeout)
	err = tc.HandshakeContext(hctx)
	cancel()
	rec := f.record(outer, u.label(), u.ip, u.port, u.dec)
	if err == nil {
		if sni := tc.ConnectionState().ServerName; sni != "" && u.host != "" && netconf.Canonical(strings.TrimSuffix(strings.ToLower(sni), ".")) != strings.ToLower(u.host) {
			err = errors.New("the server name of the handshake is not the host of the decision")
		}
	}
	if err != nil {
		_ = tc.Close()
		rec.Reason = cleanText("The gateway allowed the connection, but the TLS handshake with the guest failed: "+err.Error()+". The guest must trust the Sandpit CA.", 500)
		if f.kitHTTPOnly(u.host, u.port) {
			// The kits allow only the requests that the gateway checks,
			// so the connection is a refusal. A client that pins its
			// certificates cannot connect.
			rec.Decision, rec.RuleID = string(policy.Deny), policy.RuleKitHTTPOnly
			rec.Reason = cleanText(kitHTTPOnlyText(u.label(), u.port)+" The gateway must decrypt TLS to check each request, but the TLS handshake with the guest failed: "+err.Error()+". The guest must trust the Sandpit CA, and it must not pin the certificate of the server.", 500)
		}
		rec.DurationMS = time.Since(f.start).Milliseconds()
		rec = f.auditFailed(rec)
		f.log.Debug("gateway: TLS handshake with the guest failed", "host", rec.Host, "err", rec.Reason)
		return
	}
	p := newHTTPProxy(f, nil, u)
	defer p.close()
	if u.byName() {
		p.pins.seed(u)
	}
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetHTTP2(true)
	live := func(r *audit.Record) { r.BytesSent, r.BytesReceived = cc.read.Load(), cc.written.Load() }
	remove := f.opened(rec, f.start, live)
	f.serveHTTP(tc, tracked.done, p, protos)
	remove()
	live(&rec)
	rec.DurationMS = time.Since(f.start).Milliseconds()
	if !p.connected.Load() {
		// The connection had no request, or no request got to a server.
		f.auditFailed(rec)
		return
	}
	f.audit(rec)
}

// serveHTTP runs an HTTP server on one guest connection until the
// connection ends, and waits for all handlers.
func (f *flow) serveHTTP(c net.Conn, done <-chan struct{}, h *httpProxy, protos http.Protocols) {
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r)
			if r.ProtoMajor == 2 {
				// The server writes the end of the response after the handler
				// ends. A guest that gives no window for it holds the stream.
				_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(guestWriteStall))
			}
		}),
		ReadHeaderTimeout: headTimeout,
		IdleTimeout:       keepAliveIdle,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          f.g.errLog(),
		BaseContext:       func(net.Listener) context.Context { return f.ctx },
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			switch c := c.(type) {
			case *trackedConn:
				ctx = context.WithValue(ctx, guestConnKey{}, c)
				ctx = context.WithValue(ctx, writeConnKey{}, c)
			case *tls.Conn:
				ctx = context.WithValue(ctx, writeConnKey{}, c.NetConn())
			}
			return ctx
		},
	}
	if protos.HTTP2() || protos.UnencryptedHTTP2() {
		srv.HTTP2 = &http.HTTP2Config{
			MaxConcurrentStreams: maxGuestStreams,
			// A guest with a large window that reads nothing holds the server
			// in the write of a frame, which the deadline of one stream
			// (countWriter.watch) does not end.
			WriteByteTimeout: guestWriteStall,
		}
	}
	srv.Protocols = &protos
	stop := context.AfterFunc(f.ctx, func() { _ = c.Close() })
	defer stop()
	_ = srv.Serve(newOneConnListener(c, done))
	h.active.wait()
}
