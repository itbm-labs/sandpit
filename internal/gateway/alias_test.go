package gateway

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// TestHostAliases checks that the Docker names of the host reach a host
// service, on each path, only with a rule for its port.
func TestHostAliases(t *testing.T) {
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: network\n    id: dev\n    hosts: [\"host.docker.internal:3000\"]\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, "host=%s", r.Host) }))
	defer srv.Close()
	h.hostAddr = srv.Listener.Addr().String()
	for _, name := range netconf.HostAliases {
		m := new(dns.Msg)
		m.SetQuestion(strings.ToUpper(name[:1])+name[1:]+".", dns.TypeA)
		resp := h.query(m, "udp")
		if len(resp.Answer) != 1 || !strings.HasSuffix(resp.Answer[0].String(), "\t"+netconf.HostServicesIP.String()) {
			t.Errorf("DNS %s: %v", name, resp)
		}
		if h.res.looked(name) {
			t.Errorf("the gateway sent %s to the DNS servers of the host", name)
		}
		// The service sees the name that the guest used.
		resp1, body := get(t, h.proxyClient(), "GET", "http://"+name+":3000/", nil, nil)
		if resp1.StatusCode != 200 || body != "host="+name+":3000" {
			t.Errorf("proxy %s: %d %q", name, resp1.StatusCode, body)
		}
		conn, br := connectTunnel(t, h, name+":3000")
		if r, body := rawRequest(t, conn, br, "GET / HTTP/1.1\r\nHost: "+name+":3000\r\n\r\n"); r.StatusCode != 200 || body != "host="+name+":3000" {
			t.Errorf("tunnel %s: %d %q", name, r.StatusCode, body)
		}
		resp1, body = get(t, h.proxyClient(), "GET", "http://"+name+":3001/", nil, nil)
		if resp1.StatusCode != 403 || !strings.Contains(body, policy.RuleHostServices) ||
			!strings.Contains(body, "sandpit policy allow network host.sandpit.internal:3001 --sandbox ") {
			t.Errorf("no rule %s: %d %q", name, resp1.StatusCode, body)
		}
	}
	h.waitRecord("record", func(r audit.Record) bool {
		return r.Host == netconf.HostName && r.Port == 3000 && r.Decision == "allow" && r.RuleID == "dev"
	})
	// A connection to another address with the name does not reach it.
	conn := h.open(ipPlain + ":3000")
	if r, body := rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: host.docker.internal:3000\r\n\r\n"); r.StatusCode != 403 {
		t.Errorf("another address: %d %q", r.StatusCode, body)
	}
}

// TestHostAliasIntercepted checks that the certificate of an intercepted
// host service has the name that the guest used.
func TestHostAliasIntercepted(t *testing.T) {
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: network\n    hosts: [\"host.docker.internal:3000\"]\n  - allow: http\n    hosts: [\"host.docker.internal:3000\"]\n    methods: [GET]\n")
	for _, name := range []string{"host.docker.internal", netconf.HostName} {
		conn, br := connectTunnel(t, h, name+":3000")
		tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: name, RootCAs: h.gwRoots, NextProtos: []string{"http/1.1"}})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, _ = io.WriteString(tc, "POST / HTTP/1.1\r\nHost: "+name+":3000\r\nContent-Length: 0\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
		if err != nil || resp.StatusCode != 403 || resp.Header.Get("X-Sandpit-Blocked") != policy.RuleHTTPNarrowed {
			t.Fatalf("%s: %v %v", name, resp, err)
		}
		tc.Close()
	}
}
