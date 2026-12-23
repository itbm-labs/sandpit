package mcpserve

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file has the Streamable HTTP transport of the server.
//
// The server listens on a loopback address only. Each request must have
// the header "Authorization: Bearer TOKEN" with the token of the server
// (401 otherwise). A request with a Host header that is not a loopback
// address, or with an Origin header of another origin, gets 403: this
// stops a web page in a browser on the same computer, also through DNS
// rebinding. The checks come before the token check. The server is
// stateless: each request is complete, and the server keeps no MCP
// session. The background commands stay in the server, so exec_output
// works across requests.

// HTTPPath is the URL path of the MCP endpoint of the HTTP transport.
const HTTPPath = "/mcp"

// Limits of the HTTP transport.
const (
	maxHeaderBytes    = 64 << 10
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
	// maxBearer is the longest bearer token that the server reads.
	maxBearer = 1024
)

// ListenLoopback listens for TCP connections on a loopback address. addr
// is HOST:PORT. HOST is localhost, an IPv4 loopback address such as
// 127.0.0.1, or the IPv6 loopback address [::1]. localhost listens on
// 127.0.0.1. Port 0 selects a free port. Any other host, also an empty
// host, gives an error.
func ListenLoopback(addr string) (net.Listener, error) {
	hostport, err := loopbackListenAddr(addr)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", hostport)
	if err != nil {
		return nil, err
	}
	if !loopbackAddr(ln.Addr()) {
		_ = ln.Close()
		return nil, fmt.Errorf("mcpserve: %s is not a loopback address", ln.Addr())
	}
	return ln, nil
}

// loopbackListenAddr checks addr and returns the address to listen on.
func loopbackListenAddr(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("mcpserve: the address %q is not HOST:PORT, for example 127.0.0.1:8765", cleanText(addr, 256))
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || port != strconv.FormatUint(n, 10) {
		return "", fmt.Errorf("mcpserve: the port %q is not a number from 0 to 65535", cleanText(port, 64))
	}
	switch {
	case host == "":
		return "", errors.New("mcpserve: give a loopback address, for example 127.0.0.1:8765: an empty host listens on all networks")
	case strings.EqualFold(host, "localhost"):
		host = "127.0.0.1"
	default:
		ip, err := netip.ParseAddr(host)
		if err != nil || ip.Zone() != "" || !ip.Unmap().IsLoopback() {
			return "", fmt.Errorf("mcpserve: the host %q is not a loopback address: use 127.0.0.1, [::1] or localhost", cleanText(host, 256))
		}
		host = ip.Unmap().String()
	}
	return net.JoinHostPort(host, port), nil
}

// loopbackAddr tells if a listener address is a TCP loopback address.
func loopbackAddr(a net.Addr) bool {
	ta, ok := a.(*net.TCPAddr)
	if !ok {
		return false
	}
	ip, ok := netip.AddrFromSlice(ta.IP)
	return ok && ta.Zone == "" && ip.Unmap().IsLoopback()
}

// ServeHTTPListener serves MCP over Streamable HTTP on ln, at the path
// HTTPPath, until ctx ends. ln must listen on a loopback address (see
// ListenLoopback). Each request needs the header "Authorization: Bearer
// token". When ctx ends, the server calls Close, waits a short time for
// the requests that run, closes ln and returns the error of ctx. When the
// listener fails, it returns that error.
func (s *Server) ServeHTTPListener(ctx context.Context, ln net.Listener, token string) error {
	if ln == nil || !loopbackAddr(ln.Addr()) {
		addr := "no listener"
		if ln != nil {
			addr = ln.Addr().String()
		}
		return fmt.Errorf("mcpserve: the HTTP transport listens only on a loopback address, not on %s", addr)
	}
	if _, ok := bearerValue("Bearer " + token); !ok || len(token) < 16 {
		return errors.New("mcpserve: the bearer token of the HTTP transport must have 16 to 1024 visible ASCII characters")
	}
	hs := &http.Server{
		Handler:           s.httpHandler(token),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		// The errors of net/http can have text from the client.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	served := make(chan error, 1)
	go func() { served <- hs.Serve(ln) }()
	select {
	case err := <-served:
		_ = s.Close()
		return err
	case <-ctx.Done():
	}
	// Stop the commands first, so that the calls that wait for a command
	// end and send their result.
	_ = s.Close()
	sctx, cancel := context.WithTimeout(context.Background(), s.killGrace)
	_ = hs.Shutdown(sctx)
	cancel()
	_ = hs.Close()
	<-served
	return ctx.Err()
}

// httpHandler returns the HTTP handler of the server: the checks of
// httpGuard, then the MCP handler at HTTPPath.
func (s *Server) httpHandler(token string) http.Handler {
	g := newHTTPGuard(token)
	mh := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.mcp }, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		Logger:                       s.log,
		MaxRequestBodyBytes:          maxLine,
		PropagateRequestCancellation: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status, msg := g.check(r); status != 0 {
			// The log has the reason only: never a header value.
			s.log.Debug("mcp http request refused", "status", status, "reason", msg)
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", `Bearer realm="sandpit-mcp"`)
			}
			http.Error(w, msg, status)
			return
		}
		if r.URL.Path != HTTPPath {
			http.Error(w, "not found: the MCP endpoint is "+HTTPPath, http.StatusNotFound)
			return
		}
		mh.ServeHTTP(w, r)
	})
}

// httpGuard checks the Host, Origin and Authorization headers of a
// request.
type httpGuard struct {
	// want is the SHA-256 hash of the bearer token. The check compares
	// hashes in constant time, so that the time does not tell the length
	// or a part of the token.
	want [sha256.Size]byte
}

func newHTTPGuard(token string) *httpGuard {
	return &httpGuard{want: sha256.Sum256([]byte(token))}
}

// check returns 0 for a request that can go on, or the HTTP status and
// the message of a refusal.
func (g *httpGuard) check(r *http.Request) (int, string) {
	if !loopbackHost(r.Host) {
		return http.StatusForbidden, "forbidden: the Host header must be a loopback address"
	}
	if !sameOrigin(r) {
		return http.StatusForbidden, "forbidden: the server refuses requests from another origin"
	}
	if !g.authorized(r.Header.Values("Authorization")) {
		return http.StatusUnauthorized, "unauthorized: send the header Authorization: Bearer TOKEN with the token of the server"
	}
	return 0, ""
}

// authorized tells if the Authorization headers have the token.
func (g *httpGuard) authorized(values []string) bool {
	if len(values) != 1 {
		return false
	}
	tok, ok := bearerValue(values[0])
	if !ok {
		return false
	}
	got := sha256.Sum256([]byte(tok))
	return subtle.ConstantTimeCompare(got[:], g.want[:]) == 1
}

// bearerValue returns the token of an Authorization header
// "Bearer TOKEN". The scheme is not case sensitive. The token has 1 to
// maxBearer visible ASCII characters.
func bearerValue(h string) (string, bool) {
	scheme, tok, found := strings.Cut(h, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	tok = strings.TrimLeft(tok, " ")
	if tok == "" || len(tok) > maxBearer {
		return "", false
	}
	for i := 0; i < len(tok); i++ {
		if c := tok[i]; c <= ' ' || c >= 0x7f {
			return "", false
		}
	}
	return tok, true
}

// loopbackHost tells if a Host header, HOST or HOST:PORT, names a
// loopback address: localhost, an IPv4 loopback address or [::1].
func loopbackHost(hostport string) bool {
	if hostport == "" || len(hostport) > 512 {
		return false
	}
	host := hostport
	if h, port, err := net.SplitHostPort(hostport); err == nil {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || port != strconv.FormatUint(n, 10) {
			return false
		}
		host = h
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	} else if strings.Contains(host, ":") {
		// An IPv6 address must have brackets in a Host header.
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == "" && ip.Unmap().IsLoopback()
}

// sameOrigin tells if a request does not come from a web page of another
// origin. A browser sends Sec-Fetch-Site and Origin; other clients
// usually send neither. Sec-Fetch-Site must be same-origin or none. An
// Origin header must be exactly http://HOST with the loopback Host of the
// request: no path, no query, no fragment and no user.
func sameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}
	origins := r.Header.Values("Origin")
	switch len(origins) {
	case 0:
		return true
	case 1:
	default:
		return false
	}
	return loopbackHost(r.Host) && strings.EqualFold(origins[0], "http://"+r.Host)
}
