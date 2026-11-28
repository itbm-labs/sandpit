package policy

import (
	"context"
	"net/netip"
	"reflect"
	"testing"
)

func FuzzParsePattern(f *testing.F) {
	for _, s := range []string{
		"example.com", "example.com:443", "*.example.com", "**.example.com", "**", "1.2.3.4:22",
		"[2001:db8::1]:22", "10.0.0.0/8", "192.168.50.0/24:5432", "[2001:db8::/32]:443",
		"host.sandpit.internal:8080", "bücher.de", "*.*", "a.*.com", "0x7f000001", "::ffff:10.0.0.1",
		"[fe80::1%eth0]:1", "xn--bcher-kva.de", "example.com.:80",
	} {
		f.Add(s, "a.example.com", uint16(443))
	}
	f.Fuzz(func(t *testing.T, s, host string, port uint16) {
		p, err := ParsePattern(s)
		if err != nil {
			return
		}
		// The canonical form is a fixed point.
		q, err := ParsePattern(p.String())
		if err != nil {
			t.Fatalf("canonical form %q of %q does not parse: %v", p.String(), s, err)
		}
		if q.String() != p.String() || q.Host != p.Host || q.Port != p.Port || q.Prefix != p.Prefix || q.Wildcard != p.Wildcard {
			t.Fatalf("canonical form changed: %+v and %+v", p, q)
		}
		matched := p.MatchHost(host, port)
		p.CouldMatchName(host)
		if a, err := netip.ParseAddr(host); err == nil {
			ipMatch := p.MatchIP(a, port)
			if ipMatch && (IsPrivate(a) && !p.IsIP()) {
				t.Fatalf("%q opens private address %s", s, a)
			}
		}
		if matched && p.Wildcard != "" && host == "host.sandpit.internal" {
			t.Fatalf("wildcard %q matches host services", s)
		}
	})
}

func FuzzParseFile(f *testing.F) {
	f.Add([]byte(specExample))
	f.Add([]byte(decidePolicy))
	f.Add([]byte("default: deny-all\nrules: []\n"))
	f.Add([]byte("rules:\n  - &a {allow: network, hosts: [a.example]}\n  - *a\n"))
	f.Add([]byte("rules:\n  - {allow: http, hosts: [a.example], methods: [GET], paths: [\"/a/**\"], sandbox: box, source: approval, id: x}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		file, err := ParseFile(data)
		if err != nil {
			return
		}
		out, err := file.Marshal()
		if err != nil {
			t.Fatalf("Marshal of a parsed file: %v", err)
		}
		again, err := ParseFile(out)
		if err != nil {
			t.Fatalf("ParseFile(Marshal()): %v\n%s", err, out)
		}
		if !reflect.DeepEqual(file, again) {
			t.Fatalf("round trip changed the file:\n%+v\n%+v", file, again)
		}
	})
}

// FuzzDecide checks that untrusted hosts, methods and paths from a guest
// never make the engine panic, and never open a private address with a host
// rule.
func FuzzDecide(f *testing.F) {
	f.Add("api.github.com", "140.82.112.5", uint16(443), "GET", "/repos/myorg/x", true)
	f.Add("api.example.com", "127.0.0.1", uint16(443), "POST", "/a/../b?x", false)
	f.Add("[::1]", "", uint16(80), "", "", false)
	f.Add("host.sandpit.internal", "192.168.127.254", uint16(8080), "GET", "/", true)
	f.Add("0x7f000001", "", uint16(80), "GET", "%2e%2e/", true)
	path := f.TempDir() + "/policy.yaml"
	if err := writeFileAtomic(path, []byte(decidePolicy)); err != nil {
		f.Fatal(err)
	}
	e, err := NewEngine(Options{Path: path})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, host, addr string, port uint16, method, p string, phaseHTTP bool) {
		req := Request{Sandbox: "my-sandbox", Host: host, Port: port, Method: method, Path: p}
		if a, err := netip.ParseAddr(addr); err == nil {
			req.IP = a
		}
		if phaseHTTP {
			req.Phase = PhaseHTTP
		}
		d := e.Decide(context.Background(), req)
		if d.Action == Allow && req.IP.IsValid() && IsPrivate(req.IP) && req.IP.Unmap() != ip("192.168.127.254") {
			if !d.ByAddress {
				t.Fatalf("private %s allowed with ByAddress false: %+v", req.IP, d)
			}
			if d.Rule == nil {
				t.Fatalf("private %s allowed by %s", req.IP, d.RuleID)
			}
			isIPRule := false
			for _, h := range d.Rule.Hosts {
				if pt, err := ParsePattern(h); err == nil && pt.IsIP() && pt.MatchIP(req.IP, port) {
					isIPRule = true
				}
			}
			if !isIPRule && d.Rule.Kind == KindNetwork {
				t.Fatalf("private %s allowed by non-IP rule %+v", req.IP, d.Rule)
			}
		}
		e.DNSAllowed("my-sandbox", host)
		e.Intercept("my-sandbox", host, port)
	})
}
