package gateway

import (
	"bufio"
	"io"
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
)

// daemonAPIPolicy allows the LAN range 10.9.0.0/16, the names that
// resolve into it, the host services on 7443 and 7444, and the address of
// the TLS listener by its own rule. No rule may open the listener.
const daemonAPIPolicy = `default: deny-all
rules:
  - allow: network
    id: lan
    hosts: ["10.9.0.0/16", "api.example", "mixed-api.example", "host.sandpit.internal:7443", "host.sandpit.internal:7444"]
  - allow: network
    id: listener
    hosts: ["10.9.1.5:7443"]
`

// fakeListener is the ReservedPort function of a daemon whose TLS
// listener is at the addresses.
type fakeListener struct {
	mu    sync.Mutex
	addrs []netip.AddrPort
	calls int
}

func (l *fakeListener) reserved(ip netip.Addr, port uint16) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	for _, a := range l.addrs {
		if a.Addr() == ip && a.Port() == port {
			return true
		}
	}
	return false
}

// TestGatewayBlocksDaemonAPI checks that a guest cannot connect to the TLS
// listener of the daemon, also when a rule allows the address: by
// host.sandpit.internal, by an IP address, and by a host name through the
// forward proxy. The denial has the rule ID builtin:daemon-api, the hint
// of the blocked page and an audit record. Another port of the same host
// still works.
func TestGatewayBlocksDaemonAPI(t *testing.T) {
	ln := &fakeListener{addrs: []netip.AddrPort{
		netip.MustParseAddrPort("127.0.0.1:7443"),
		netip.MustParseAddrPort("10.9.1.5:7443"),
	}}
	h := newHarness(t, daemonAPIPolicy, func(_ *harness, o *Options) { o.ReservedPort = ln.reserved })
	echo := echoServer(t)
	h.hostAddr = echo
	h.route("10.9.1.5:7443", echo)
	h.route("10.9.1.5:7444", echo)
	h.route("10.9.1.6:7443", echo)
	h.res.set("api.example", "10.9.1.5")
	h.res.set("mixed-api.example", "10.9.1.5", "10.9.1.6")

	denied := func(desc string, match func(audit.Record) bool) audit.Record {
		t.Helper()
		return h.waitRecord(desc, func(r audit.Record) bool {
			return r.Decision == "deny" && r.RuleID == policy.RuleDaemonAPI && match(r)
		})
	}

	// host.sandpit.internal:7443 goes to 127.0.0.1:7443.
	if pingPong(h.open(netip.AddrPortFrom(netconf.HostServicesIP, 7443).String())) {
		t.Fatal("host service: the guest reached the TLS listener")
	}
	r := denied("host service", func(r audit.Record) bool { return r.Host == netconf.HostName && r.Port == 7443 })
	if !strings.Contains(r.Reason, "is an address of the Sandpit daemon") {
		t.Errorf("host service: reason %q", r.Reason)
	}
	if !pingPong(h.open(netip.AddrPortFrom(netconf.HostServicesIP, 7444).String())) {
		t.Fatal("host service 7444: no echo")
	}
	h.mu.Lock()
	hostDials := append([]uint16(nil), h.hostDials...)
	h.mu.Unlock()
	if len(hostDials) != 1 || hostDials[0] != 7444 {
		t.Fatalf("host dials %v, want only 7444", hostDials)
	}

	// An IP address that two rules allow.
	if pingPong(h.open("10.9.1.5:7443")) {
		t.Fatal("address: the guest reached the TLS listener")
	}
	r = denied("address", func(r audit.Record) bool { return r.IP == "10.9.1.5" && r.Port == 7443 })
	if !strings.Contains(r.Reason, "10.9.1.5:7443") {
		t.Errorf("address: reason %q", r.Reason)
	}
	if !pingPong(h.open("10.9.1.5:7444")) {
		t.Fatal("address 7444: no echo")
	}

	// A host name through the forward proxy: CONNECT and plain HTTP.
	conn := h.open("192.168.127.1:3128")
	resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT api.example:7443 HTTP/1.1\r\nHost: api.example:7443\r\n\r\n")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleDaemonAPI) ||
		!strings.Contains(body, "No rule can allow the API of the Sandpit daemon") {
		t.Fatalf("CONNECT: %d %q", resp.StatusCode, body)
	}
	r = denied("CONNECT", func(r audit.Record) bool { return r.Host == "api.example" && r.Path == "" })
	if !strings.Contains(r.Reason, "api.example resolves to 10.9.1.5") {
		t.Errorf("CONNECT: reason %q", r.Reason)
	}
	resp, body = get(t, h.proxyClient(), "GET", "http://api.example:7443/v1/system/info", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleDaemonAPI) {
		t.Fatalf("plain: %d %q", resp.StatusCode, body)
	}
	denied("plain", func(r audit.Record) bool { return r.Host == "api.example" && r.Path == "/v1/system/info" })

	// A name with another address goes to the other address.
	conn = h.open("192.168.127.1:3128")
	br := bufio.NewReader(conn)
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "CONNECT mixed-api.example:7443 HTTP/1.1\r\nHost: mixed-api.example:7443\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("mixed CONNECT: %v %v", resp, err)
	}
	if !h.dialed("10.9.1.6:7443") {
		t.Fatal("mixed: the gateway did not dial the other address")
	}
	if h.dialed("10.9.1.5:7443") {
		t.Fatal("the gateway dialled the TLS listener")
	}
}

// TestGatewayBlocksDaemonAPIFirst checks that the daemon API block wins
// over the published port block for the same address.
func TestGatewayBlocksDaemonAPIFirst(t *testing.T) {
	ln := &fakeListener{addrs: []netip.AddrPort{netip.MustParseAddrPort("10.9.1.5:7443")}}
	ports := &fakePorts{addrs: map[netip.AddrPort]string{netip.MustParseAddrPort("10.9.1.5:7443"): "box-a"}}
	h := newHarness(t, daemonAPIPolicy, func(_ *harness, o *Options) {
		o.ReservedPort = ln.reserved
		o.PublishedPorts = ports
	})
	if pingPong(h.open("10.9.1.5:7443")) {
		t.Fatal("the guest reached the TLS listener")
	}
	h.waitRecord("both", func(r audit.Record) bool {
		return r.Decision == "deny" && r.RuleID == policy.RuleDaemonAPI && r.IP == "10.9.1.5"
	})
}

// TestGatewayBlocksDaemonAPIUpstreamProxy checks that the gateway sends no
// connection to the TLS listener through the upstream proxy: the proxy can
// be on the host.
func TestGatewayBlocksDaemonAPIUpstreamProxy(t *testing.T) {
	ln := &fakeListener{addrs: []netip.AddrPort{netip.MustParseAddrPort("10.9.1.5:7443")}}
	h := newHarness(t, daemonAPIPolicy, func(h *harness, o *Options) {
		o.ReservedPort = ln.reserved
		o.UpstreamProxy = func(*url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	h.res.set("api.example", "10.9.1.5")
	p := startTestProxy(t, h)
	for _, target := range []string{"api.example:7443", "10.9.1.5:7443"} {
		conn := h.open("192.168.127.1:3128")
		resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleDaemonAPI) {
			t.Fatalf("%s: %d %q", target, resp.StatusCode, body)
		}
	}
	resp, body := get(t, h.proxyClient(), "GET", "http://api.example:7443/v1/system/info", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleDaemonAPI) {
		t.Fatalf("plain: %d %q", resp.StatusCode, body)
	}
	if saw := p.saw(); len(saw) != 0 {
		t.Fatalf("proxy saw %v", saw)
	}
	ln.mu.Lock()
	calls := ln.calls
	ln.mu.Unlock()
	if calls == 0 {
		t.Fatal("the gateway did not call ReservedPort")
	}
}
