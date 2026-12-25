package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"

	"golang.org/x/net/proxy"
)

// isSOCKS tells if p is a SOCKS5 proxy. The gateway sends the name of the
// host to the proxy with both schemes, as it does with an HTTP proxy. The
// checks of the name on the host come first (see checkNameForProxy).
func isSOCKS(p *url.URL) bool { return p.Scheme == "socks5" || p.Scheme == "socks5h" }

// dialSOCKS opens a tunnel to t ("host:port") through a SOCKS5 proxy (RFC
// 1928), with the user name and the password of its URL (RFC 1929). The
// parameters are those of dialProxy.
func (g *gw) dialSOCKS(ctx context.Context, p *url.URL, t string, target netip.AddrPort) (net.Conn, error) {
	var auth *proxy.Auth
	if p.User != nil {
		pw, _ := p.User.Password()
		auth = &proxy.Auth{User: p.User.Username(), Password: pw}
	}
	server := &socksServer{g: g}
	d, err := proxy.SOCKS5("tcp", proxyAddr(p), auth, server)
	if err != nil {
		return nil, errors.New("upstream proxy: the SOCKS proxy setting is not valid")
	}
	cd, ok := d.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("upstream proxy: the SOCKS client has no context")
	}
	if _, err := cd.DialContext(ctx, "tcp", t); err != nil {
		// DialContext closed the connection to the proxy.
		if server.err != nil {
			return nil, fmt.Errorf("dial the upstream proxy: %w", server.err)
		}
		// The text of a net.OpError has the addresses two times.
		var oe *net.OpError
		if errors.As(err, &oe) && oe.Err != nil {
			err = oe.Err
		}
		return nil, fmt.Errorf("the upstream SOCKS proxy did not connect to %s: %w", t, err)
	}
	// The connection to the proxy is the tunnel now. Use it and not the
	// connection of the package, which cannot close only one direction.
	return &proxyConn{Conn: server.conn, target: target}, nil
}

// socksServer connects to the SOCKS proxy with the dial function of the
// gateway, and keeps the connection.
type socksServer struct {
	g    *gw
	conn net.Conn
	err  error
}

func (s *socksServer) Dial(network, addr string) (net.Conn, error) {
	return s.DialContext(context.Background(), network, addr)
}

func (s *socksServer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	s.conn, s.err = s.g.dialFn(ctx, network, addr)
	return s.conn, s.err
}
