package gateway

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// socksProxy is a SOCKS5 server with the user "user" and the password
// "pass". routes has the address of a test server for each target. Each
// other target gets the answer "connection not allowed".
type socksProxy struct {
	mu      sync.Mutex
	routes  map[string]string
	targets []string
}

func (p *socksProxy) serve(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = p.handle(c)
			}()
		}
	}()
	return ln.Addr().String()
}

func (p *socksProxy) handle(c net.Conn) error {
	r := bufio.NewReader(c)
	head := make([]byte, 2)
	if _, err := io.ReadFull(r, head); err != nil {
		return err
	}
	if _, err := io.ReadFull(r, make([]byte, head[1])); err != nil {
		return err
	}
	_, _ = c.Write([]byte{5, 2}) // User name and password.
	part := func() string {
		n, _ := r.ReadByte()
		b := make([]byte, n)
		_, _ = io.ReadFull(r, b)
		return string(b)
	}
	_, _ = r.ReadByte()
	if user, pass := part(), part(); user != "user" || pass != "pass" {
		_, err := c.Write([]byte{1, 1})
		return err
	}
	_, _ = c.Write([]byte{1, 0})
	req := make([]byte, 4)
	if _, err := io.ReadFull(r, req); err != nil {
		return err
	}
	host := ""
	switch req[3] {
	case 1:
		b := make([]byte, 4)
		_, _ = io.ReadFull(r, b)
		host = net.IP(b).String()
	case 3:
		host = part()
	default:
		return fmt.Errorf("address type %d", req[3])
	}
	port := make([]byte, 2)
	if _, err := io.ReadFull(r, port); err != nil {
		return err
	}
	target := net.JoinHostPort(host, fmt.Sprint(binary.BigEndian.Uint16(port)))
	p.mu.Lock()
	p.targets = append(p.targets, target)
	to := p.routes[target]
	p.mu.Unlock()
	if to == "" {
		_, err := c.Write([]byte{5, 2, 0, 1, 0, 0, 0, 0, 0, 0})
		return err
	}
	up, err := net.Dial("tcp", to)
	if err != nil {
		return err
	}
	defer up.Close()
	_, _ = c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 1})
	go func() { _, _ = io.Copy(up, r); _ = up.(*net.TCPConn).CloseWrite() }()
	_, err = io.Copy(c, up)
	return err
}

func (p *socksProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.targets...)
}

// The gateway sends TLS and plain HTTP connections through a SOCKS proxy
// with the name of the host, after the same checks as with an HTTP proxy.
func TestUpstreamSOCKS(t *testing.T) {
	h := newHarness(t, proxyResolvePolicy, func(h *harness, o *Options) {
		o.UpstreamProxy = func(*url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	up := h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "named.example")
	plain := h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	h.res.set("local.example", "10.1.2.3")
	p := &socksProxy{routes: map[string]string{
		"named.example:443": up.Listener.Addr().String(),
		"plain.example:80":  plain.Listener.Addr().String(),
	}}
	addr := p.serve(t)
	use := func(user, pass string) {
		h.mu.Lock()
		h.proxy = &url.URL{Scheme: "socks5h", User: url.UserPassword(user, pass), Host: addr}
		h.mu.Unlock()
	}
	use("user", "pass")
	for _, u := range []string{"https://named.example/tls", "http://plain.example/plain"} {
		resp, body := get(t, h.client(false), "GET", u, nil, nil)
		if resp.StatusCode != 200 || !strings.Contains(body, "path=/") {
			t.Errorf("%s: %d %s", u, resp.StatusCode, body)
		}
	}
	if got := strings.Join(p.seen(), " "); got != "named.example:443 plain.example:80" {
		t.Errorf("the proxy saw %s", got)
	}
	if h.dialed(ipAllowed+":443") || h.dialed(ipPlain+":80") {
		t.Error("the gateway dialled a server directly")
	}

	// A name with a private address does not go to the proxy.
	if status, _ := connectStatus(t, h, "local.example:443"); status == 200 {
		t.Error("a private address went through the proxy")
	}
	if n := len(p.seen()); n != 2 {
		t.Errorf("the proxy saw %d targets, want 2", n)
	}
	// The proxy refuses the target, then the password. No text has the
	// password.
	h.res.set("port.example", ipAllowed)
	if status, body := connectStatus(t, h, "port.example:8443"); status == 200 || !strings.Contains(body, "SOCKS") {
		t.Errorf("refused target: %d %s", status, body)
	}
	use("user", "hunter2")
	if status, body := connectStatus(t, h, "port.example:8443"); status == 200 || strings.Contains(body, "hunter2") {
		t.Errorf("bad password: %d %s", status, body)
	}
}
