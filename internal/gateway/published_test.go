package gateway

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// The registry of the daemon is the PortLookup of the gateway.
var _ PortLookup = (*portfwd.Registry)(nil)

// fakePorts is a PortLookup with a fixed set of host addresses.
type fakePorts struct {
	mu    sync.Mutex
	addrs map[netip.AddrPort]string
	calls int
}

func (p *fakePorts) Lookup(ip netip.Addr, port uint16) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	name, ok := p.addrs[netip.AddrPortFrom(ip, port)]
	return name, ok
}

// publishedPolicy allows the host services on 8080 and 8081, the LAN range
// 10.9.0.0/16 and the names that resolve into it.
const publishedPolicy = `default: deny-all
rules:
  - allow: network
    id: lan
    hosts: ["10.9.0.0/16", "lan.example", "mixed-lan.example", "host.sandpit.internal:8080", "host.sandpit.internal:8081"]
`

// echoServer starts a TCP server that echoes its input, and returns its
// address.
func echoServer(t *testing.T) string {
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
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

// probe is the data of pingPong. It is not TLS and not HTTP, so the
// gateway handles the stream as raw TCP at once.
const probe = "\x00\x01ping"

// pingPong writes probe on conn and reports whether the same bytes come
// back.
func pingPong(conn net.Conn) bool {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, probe); err != nil {
		return false
	}
	buf := make([]byte, len(probe))
	_, err := io.ReadFull(conn, buf)
	return err == nil && string(buf) == probe
}

// TestPublishedPortDenied checks that a guest cannot connect to the host
// address of a published port, also when a rule allows the address: by
// host.sandpit.internal, by an IP address, and by a host name. The denial
// has the rule ID builtin:published-port and an audit record. An address
// that is not published still works.
func TestPublishedPortDenied(t *testing.T) {
	ports := &fakePorts{addrs: map[netip.AddrPort]string{
		netip.MustParseAddrPort("127.0.0.1:8080"): "box-a",
		netip.MustParseAddrPort("10.9.1.5:8080"):  "box-a",
	}}
	h := newHarness(t, publishedPolicy, func(_ *harness, o *Options) { o.PublishedPorts = ports })
	echo := echoServer(t)
	h.hostAddr = echo
	h.route("10.9.1.5:8081", echo)
	h.route("10.9.1.6:8080", echo)
	h.res.set("lan.example", "10.9.1.5")
	h.res.set("mixed-lan.example", "10.9.1.5", "10.9.1.6")

	denied := func(desc string, match func(audit.Record) bool) audit.Record {
		t.Helper()
		r := h.waitRecord(desc, func(r audit.Record) bool {
			return r.Decision == "deny" && r.RuleID == policy.RulePublishedPort && match(r)
		})
		if strings.Contains(r.Reason, "box-a") {
			t.Errorf("%s: the reason %q names the sandbox of the port", desc, r.Reason)
		}
		return r
	}

	// host.sandpit.internal:8080 goes to 127.0.0.1:8080, a published port.
	conn := h.open(netip.AddrPortFrom(netconf.HostServicesIP, 8080).String())
	if pingPong(conn) {
		t.Fatal("host service: the guest reached a published port")
	}
	denied("host service", func(r audit.Record) bool { return r.Host == netconf.HostName && r.Port == 8080 })
	// Port 8081 is not published.
	conn = h.open(netip.AddrPortFrom(netconf.HostServicesIP, 8081).String())
	if !pingPong(conn) {
		t.Fatal("host service 8081: no echo")
	}
	h.mu.Lock()
	hostDials := append([]uint16(nil), h.hostDials...)
	h.mu.Unlock()
	if len(hostDials) != 1 || hostDials[0] != 8081 {
		t.Fatalf("host dials %v, want only 8081", hostDials)
	}

	// An IP address that a CIDR rule allows.
	conn = h.open("10.9.1.5:8080")
	if pingPong(conn) {
		t.Fatal("address: the guest reached a published port")
	}
	r := denied("address", func(r audit.Record) bool { return r.IP == "10.9.1.5" && r.Port == 8080 })
	if !strings.Contains(r.Reason, "10.9.1.5:8080") {
		t.Errorf("address: reason %q", r.Reason)
	}
	conn = h.open("10.9.1.5:8081")
	if !pingPong(conn) {
		t.Fatal("address 8081: no echo")
	}

	// A host name through the forward proxy: CONNECT and plain HTTP.
	conn = h.open("192.168.127.1:3128")
	resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT lan.example:8080 HTTP/1.1\r\nHost: lan.example:8080\r\n\r\n")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RulePublishedPort) {
		t.Fatalf("CONNECT: %d %q", resp.StatusCode, body)
	}
	r = denied("CONNECT", func(r audit.Record) bool { return r.Host == "lan.example" && r.Path == "" })
	if !strings.Contains(r.Reason, "lan.example resolves to 10.9.1.5") {
		t.Errorf("CONNECT: reason %q", r.Reason)
	}
	resp, body = get(t, h.proxyClient(), "GET", "http://lan.example:8080/p", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RulePublishedPort) {
		t.Fatalf("plain: %d %q", resp.StatusCode, body)
	}
	denied("plain", func(r audit.Record) bool { return r.Host == "lan.example" && r.Path == "/p" })

	// A name with another address goes to the other address.
	conn = h.open("192.168.127.1:3128")
	br := bufio.NewReader(conn)
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "CONNECT mixed-lan.example:8080 HTTP/1.1\r\nHost: mixed-lan.example:8080\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("mixed CONNECT: %v %v", resp, err)
	}
	if !h.dialed("10.9.1.6:8080") {
		t.Fatal("mixed: the gateway did not dial the address that is not published")
	}
	if h.dialed("10.9.1.5:8080") {
		t.Fatal("the gateway dialled the host address of a published port")
	}
}

// TestPublishedPortDeniedUpstreamProxy checks that the gateway sends no
// connection to a published port through the upstream proxy: the proxy
// can be on the host.
func TestPublishedPortDeniedUpstreamProxy(t *testing.T) {
	ports := &fakePorts{addrs: map[netip.AddrPort]string{netip.MustParseAddrPort("10.9.1.5:8080"): "box-a"}}
	h := newHarness(t, publishedPolicy, func(h *harness, o *Options) {
		o.PublishedPorts = ports
		o.UpstreamProxy = func(*url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	h.res.set("lan.example", "10.9.1.5")
	p := startTestProxy(t, h)
	for _, target := range []string{"lan.example:8080", "10.9.1.5:8080"} {
		conn := h.open("192.168.127.1:3128")
		resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RulePublishedPort) {
			t.Fatalf("%s: %d %q", target, resp.StatusCode, body)
		}
	}
	resp, body := get(t, h.proxyClient(), "GET", "http://lan.example:8080/p", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RulePublishedPort) {
		t.Fatalf("plain: %d %q", resp.StatusCode, body)
	}
	h.waitRecord("plain", func(r audit.Record) bool {
		return r.Host == "lan.example" && r.Path == "/p" && r.RuleID == policy.RulePublishedPort
	})
	if saw := p.saw(); len(saw) != 0 {
		t.Fatalf("proxy saw %v", saw)
	}
}

// TestPublishedPortRegistry checks the check with the registry of the
// daemon: a port on 0.0.0.0 also covers host.sandpit.internal, and the
// check ends when the port is released.
func TestPublishedPortRegistry(t *testing.T) {
	reg := portfwd.NewRegistry()
	m, _, err := reg.Reserve(portfwd.Owner{ID: "0123456789ab", Name: "box-a"},
		portfwd.Mapping{HostIP: netip.IPv4Unspecified(), HostPort: 8080, GuestPort: 3000})
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, publishedPolicy, func(_ *harness, o *Options) { o.PublishedPorts = reg })
	h.hostAddr = echoServer(t)
	dst := netip.AddrPortFrom(netconf.HostServicesIP, 8080).String()
	if pingPong(h.open(dst)) {
		t.Fatal("the guest reached a port published on 0.0.0.0")
	}
	h.waitRecord("registry", func(r audit.Record) bool {
		return r.Host == netconf.HostName && r.Port == 8080 && r.RuleID == policy.RulePublishedPort
	})
	if !reg.Release("0123456789ab", m.HostIP, m.HostPort) {
		t.Fatal("release failed")
	}
	if !pingPong(h.open(dst)) {
		t.Fatal("no echo after the release")
	}
}

// TestUnspecifiedAddress checks that a guest cannot use 0.0.0.0 or :: to
// connect to a loopback service of the host. A connection to them goes to a
// loopback address, so without the check a rule for 0.0.0.0/0 passes a deny
// rule for the loopback addresses.
func TestUnspecifiedAddress(t *testing.T) {
	h := newHarness(t, `default: deny-all
rules:
  - allow: network
    id: wide
    hosts: ["0.0.0.0/0", "[::/0]", "zero.example", "mixed-zero.example"]
  - deny: network
    id: no-loopback
    hosts: ["127.0.0.0/8", "[::1]"]
`)
	echo := echoServer(t)
	for _, a := range []string{"0.0.0.0:8080", "[::]:8080", "10.9.1.6:8080"} {
		h.route(a, echo)
	}
	h.res.set("zero.example", "0.0.0.0")
	h.res.set("mixed-zero.example", "0.0.0.0", "10.9.1.6")

	for _, target := range []string{"0.0.0.0:8080", "[::]:8080", "[::ffff:0.0.0.0]:8080", "zero.example:8080"} {
		conn := h.open("192.168.127.1:3128")
		resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RulePrivateAddress) {
			t.Errorf("CONNECT %s: %d %q", target, resp.StatusCode, body)
			continue
		}
		// For a name, the DNS server of the host gives the address, and a
		// rule for a port of the host does not help.
		hostRule := strings.Contains(body, "policy allow network "+netconf.HostName+":8080")
		name := target == "zero.example:8080"
		if !strings.Contains(body, "No rule can allow it.") || hostRule == name || strings.Contains(body, "A block list") != name {
			t.Errorf("CONNECT %s: %q", target, body)
		}
	}
	if pingPong(h.open("0.0.0.0:8080")) {
		t.Error("0.0.0.0 with no proxy: the guest reached the host")
	}
	// The gateway uses the other address of a name.
	conn := h.open("192.168.127.1:3128")
	br := bufio.NewReader(conn)
	if _, err := io.WriteString(conn, "CONNECT mixed-zero.example:8080 HTTP/1.1\r\nHost: mixed-zero.example:8080\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT mixed-zero.example: %v %v", resp, err)
	}
}
