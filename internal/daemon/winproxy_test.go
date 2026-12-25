package daemon

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseWinProxy(t *testing.T) {
	tests := []struct {
		name, proxy, bypass string
		target              string
		want                string
	}{
		{"one proxy for all, https", "proxy.corp:8080", "", "https://api.example.com/", "http://proxy.corp:8080"},
		{"one proxy for all, http", "proxy.corp:8080", "", "http://api.example.com/x", "http://proxy.corp:8080"},
		{"no port gives 80", "proxy.corp", "", "https://api.example.com/", "http://proxy.corp:80"},
		{"https proxy scheme", "https://proxy.corp", "", "https://api.example.com/", "https://proxy.corp:443"},
		{"scheme entries, https", "http=p1.corp:3128;https=p2.corp:3129", "", "https://a.example/", "http://p2.corp:3129"},
		{"scheme entries, http", "http=p1.corp:3128;https=p2.corp:3129", "", "http://a.example/", "http://p1.corp:3128"},
		{"scheme entry with a URL", "https=http://p2.corp:3129", "", "https://a.example/", "http://p2.corp:3129"},
		{"only http entry: https goes direct", "http=p1.corp:3128", "", "https://a.example/", ""},
		{"scheme entry wins over all", "p0.corp:1;https=p2.corp:2", "", "https://a.example/", "http://p2.corp:2"},
		{"all entry for http", "p0.corp:1;https=p2.corp:2", "", "http://a.example/", "http://p0.corp:1"},
		{"spaces separate", "http=p1.corp:1 https=p2.corp:2", "", "https://a.example/", "http://p2.corp:2"},
		{"socks is ignored", "socks=s.corp:1080", "", "https://a.example/", ""},
		{"socks URL is ignored", "socks://s.corp:1080", "", "https://a.example/", ""},
		{"ftp is ignored", "ftp=f.corp:21", "", "http://a.example/", ""},
		{"bad port is ignored", "proxy.corp:99999", "", "https://a.example/", ""},
		{"path is ignored", "http://proxy.corp:1/x", "", "https://a.example/", ""},
		{"empty port is ignored", "proxy.corp:", "", "https://a.example/", ""},
		{"IPv6 proxy", "[fd00::1]:3128", "", "https://a.example/", "http://[fd00::1]:3128"},
		{"user info stays", "http://u:p@proxy.corp:3128", "", "https://a.example/", "http://u:p@proxy.corp:3128"},
		{"no proxy", "", "", "https://a.example/", ""},
		{"other target scheme", "proxy.corp:1", "", "ftp://a.example/", ""},

		{"bypass exact", "proxy.corp:1", "api.example.com", "https://api.example.com/", ""},
		{"bypass case", "proxy.corp:1", "API.Example.COM", "https://api.example.com/", ""},
		{"bypass wildcard", "proxy.corp:1", "*.example.com", "https://api.example.com/", ""},
		{"bypass wildcard does not match the bare name", "proxy.corp:1", "*.example.com", "https://example.com/", "http://proxy.corp:1"},
		{"bypass IP prefix", "proxy.corp:1", "10.*;192.168.*", "https://10.1.2.3/", ""},
		{"bypass no match", "proxy.corp:1", "10.*", "https://11.1.2.3/", "http://proxy.corp:1"},
		{"bypass with port", "proxy.corp:1", "api.example.com:8443", "https://api.example.com:8443/", ""},
		{"bypass with other port", "proxy.corp:1", "api.example.com:8443", "https://api.example.com/", "http://proxy.corp:1"},
		{"bypass with default port", "proxy.corp:1", "api.example.com:443", "https://api.example.com/", ""},
		{"bypass with scheme", "proxy.corp:1", "http://api.example.com", "https://api.example.com/", "http://proxy.corp:1"},
		{"bypass with the same scheme", "proxy.corp:1", "https://api.example.com", "https://api.example.com/", ""},
		{"local bypass", "proxy.corp:1", "<local>", "https://intranet/", ""},
		{"local bypass and a dotted name", "proxy.corp:1", "<local>", "https://a.example/", "http://proxy.corp:1"},
		{"loopback bypass by default", "proxy.corp:1", "", "https://127.0.0.1/", ""},
		{"localhost bypass by default", "proxy.corp:1", "", "https://localhost:8443/", ""},
		{"IPv6 loopback bypass by default", "proxy.corp:1", "", "https://[::1]/", ""},
		{"no loopback bypass", "proxy.corp:1", "<-loopback>", "https://127.0.0.1/", "http://proxy.corp:1"},
		{"IPv6 bypass", "proxy.corp:1", "[fd00::5]", "https://[fd00::5]:443/", ""},
		{"commas separate bypass", "proxy.corp:1", "a.example,b.example", "https://b.example/", ""},
		{"star only", "proxy.corp:1", "*", "https://b.example/", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := parseWinProxy(tc.proxy, tc.bypass)
			u, err := url.Parse(tc.target)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if p := w.proxyFor(u); p != nil {
				got = p.String()
			}
			if got != tc.want {
				t.Errorf("proxy %q, bypass %q, target %s: got %q, want %q", tc.proxy, tc.bypass, tc.target, got, tc.want)
			}
		})
	}
}

// A proxy text over the limit gives no proxy.
func TestParseWinProxyLimit(t *testing.T) {
	long := strings.Repeat("a", maxWinProxyText+1)
	u, _ := url.Parse("https://a.example/")
	if p := parseWinProxy("proxy.corp:1;"+long, "").proxyFor(u); p != nil {
		t.Errorf("long proxy text: got %s, want no proxy", p)
	}
	if p := parseWinProxy("proxy.corp:1", long).proxyFor(u); p != nil {
		t.Errorf("long bypass text: got %s, want no proxy", p)
	}
	many := strings.Repeat("x.example;", maxWinProxyEntries+10)
	if n := len(parseWinProxy("proxy.corp:1", many).bypass); n != maxWinProxyEntries {
		t.Errorf("bypass entries: %d, want %d", n, maxWinProxyEntries)
	}
}

// proxyFor returns a copy, so a caller cannot change the parsed proxy.
func TestWinProxyCopy(t *testing.T) {
	w := parseWinProxy("proxy.corp:1", "")
	u, _ := url.Parse("https://a.example/")
	w.proxyFor(u).Host = "changed:1"
	if got := w.proxyFor(u).Host; got != "proxy.corp:1" {
		t.Errorf("host after a change of the copy: %s", got)
	}
}

func TestGlobMatch(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{"", "", true},
		{"*", "", true},
		{"*", "abc", true},
		{"a*c", "abc", true},
		{"a*c", "ac", true},
		{"a*c", "abd", false},
		{"*.corp", "x.corp", true},
		{"*.corp", "corp", false},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXbY", false},
		{"abc", "abcd", false},
		{"**", "x", true},
	}
	for _, tc := range tests {
		if got := globMatch(tc.pattern, tc.name); got != tc.want {
			t.Errorf("globMatch(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

// The cache reads the settings again after sysProxyTTL, and when the clock
// goes back.
func TestSysProxyCache(t *testing.T) {
	now := time.Unix(1000, 0)
	reads := 0
	proxy := "p1.corp:1"
	c := &sysProxyCache{
		read: func() sysProxy { reads++; return sysProxy{proxy: parseWinProxy(proxy, "")} },
		now:  func() time.Time { return now },
	}
	u, _ := url.Parse("https://a.example/")
	get := func() string {
		t.Helper()
		p, err := c.proxyFor(u)
		if err != nil {
			t.Fatal(err)
		}
		if p == nil {
			return ""
		}
		return p.Host
	}
	if got := get(); got != "p1.corp:1" || reads != 1 {
		t.Fatalf("first call: %q after %d reads", got, reads)
	}
	proxy = "p2.corp:2"
	now = now.Add(sysProxyTTL / 2)
	if got := get(); got != "p1.corp:1" || reads != 1 {
		t.Errorf("in the TTL: %q after %d reads", got, reads)
	}
	now = now.Add(sysProxyTTL)
	if got := get(); got != "p2.corp:2" || reads != 2 {
		t.Errorf("after the TTL: %q after %d reads", got, reads)
	}
	proxy = ""
	now = now.Add(-time.Hour)
	if got := get(); got != "" || reads != 3 {
		t.Errorf("clock went back: %q after %d reads", got, reads)
	}
}

// FuzzParseWinProxy checks that no proxy and bypass text makes the parser
// panic, and that each proxy it gives is an http or https URL with a host
// and a port.
func FuzzParseWinProxy(f *testing.F) {
	f.Add("proxy.corp:8080", "*.corp;<local>", "https://a.corp/")
	f.Add("http=p1:1;https=https://p2:2;socks=s:3", "10.*;<-loopback>", "http://10.0.0.1:80/x")
	f.Add("[::1]:3128", "[fd00::1]:443", "https://[fd00::1]/")
	f.Add("http://u:p@p:1/", "https://*", "https://x/")
	f.Fuzz(func(t *testing.T, proxy, bypass, target string) {
		w := parseWinProxy(proxy, bypass)
		u, err := url.Parse(target)
		if err != nil {
			return
		}
		p := w.proxyFor(u)
		if p == nil {
			return
		}
		if p.Scheme != "http" && p.Scheme != "https" {
			t.Fatalf("proxy scheme %q", p.Scheme)
		}
		if p.Hostname() == "" || p.Port() == "" {
			t.Fatalf("proxy %q has no host or port", p.Host)
		}
	})
}
