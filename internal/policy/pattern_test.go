package policy

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParsePatternValid(t *testing.T) {
	tests := []struct {
		in       string
		host     string
		prefix   string
		port     uint16
		wildcard string
		canon    string
	}{
		{in: "example.com", host: "example.com", canon: "example.com"},
		{in: "Example.COM.", host: "example.com", canon: "example.com"},
		{in: "  example.com  ", host: "example.com", canon: "example.com"},
		{in: "example.com:443", host: "example.com", port: 443, canon: "example.com:443"},
		{in: "*.example.com", host: "*.example.com", wildcard: "*", canon: "*.example.com"},
		{in: "*.example.com:8080", host: "*.example.com", wildcard: "*", port: 8080, canon: "*.example.com:8080"},
		{in: "**.example.com", host: "**.example.com", wildcard: "**.", canon: "**.example.com"},
		{in: "**", host: "**", wildcard: "**", canon: "**"},
		{in: "**:443", host: "**", wildcard: "**", port: 443, canon: "**:443"},
		{in: "1.2.3.4", host: "1.2.3.4", prefix: "1.2.3.4/32", canon: "1.2.3.4"},
		{in: "1.2.3.4:22", host: "1.2.3.4", prefix: "1.2.3.4/32", port: 22, canon: "1.2.3.4:22"},
		{in: "2001:db8::1", host: "2001:db8::1", prefix: "2001:db8::1/128", canon: "2001:db8::1"},
		{in: "2001:DB8::1", host: "2001:db8::1", prefix: "2001:db8::1/128", canon: "2001:db8::1"},
		{in: "[2001:db8::1]:22", host: "2001:db8::1", prefix: "2001:db8::1/128", port: 22, canon: "[2001:db8::1]:22"},
		{in: "[2001:db8::1]", host: "2001:db8::1", prefix: "2001:db8::1/128", canon: "2001:db8::1"},
		{in: "10.0.0.0/8", host: "10.0.0.0/8", prefix: "10.0.0.0/8", canon: "10.0.0.0/8"},
		{in: "10.1.2.3/8", host: "10.0.0.0/8", prefix: "10.0.0.0/8", canon: "10.0.0.0/8"},
		{in: "192.168.50.0/24:5432", host: "192.168.50.0/24", prefix: "192.168.50.0/24", port: 5432, canon: "192.168.50.0/24:5432"},
		{in: "2001:db8::/32", host: "2001:db8::/32", prefix: "2001:db8::/32", canon: "2001:db8::/32"},
		{in: "[2001:db8::/32]:443", host: "2001:db8::/32", prefix: "2001:db8::/32", port: 443, canon: "[2001:db8::/32]:443"},
		{in: "0.0.0.0/0", host: "0.0.0.0/0", prefix: "0.0.0.0/0", canon: "0.0.0.0/0"},
		{in: "::ffff:10.1.2.3", host: "10.1.2.3", prefix: "10.1.2.3/32", canon: "10.1.2.3"},
		{in: "::ffff:10.0.0.0/104", host: "10.0.0.0/8", prefix: "10.0.0.0/8", canon: "10.0.0.0/8"},
		{in: "host.sandpit.internal:8080", host: "host.sandpit.internal", port: 8080, canon: "host.sandpit.internal:8080"},
		{in: "bücher.de", host: "xn--bcher-kva.de", canon: "xn--bcher-kva.de"},
		{in: "*.BÜCHER.de:443", host: "*.xn--bcher-kva.de", wildcard: "*", port: 443, canon: "*.xn--bcher-kva.de:443"},
		{in: "xn--bcher-kva.de", host: "xn--bcher-kva.de", canon: "xn--bcher-kva.de"},
		{in: "my_host.example.com", host: "my_host.example.com", canon: "my_host.example.com"},
		{in: "localhost", host: "localhost", canon: "localhost"},
		{in: "a.b.c.d.e.f.example.com:65535", host: "a.b.c.d.e.f.example.com", port: 65535, canon: "a.b.c.d.e.f.example.com:65535"},
		{in: "1e100.net", host: "1e100.net", canon: "1e100.net"},
		{in: "*.com", host: "*.com", wildcard: "*", canon: "*.com"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			p, err := ParsePattern(tt.in)
			if err != nil {
				t.Fatalf("ParsePattern(%q): %v", tt.in, err)
			}
			if p.Host != tt.host || p.Port != tt.port || p.Wildcard != tt.wildcard {
				t.Errorf("got host %q port %d wildcard %q, want %q %d %q", p.Host, p.Port, p.Wildcard, tt.host, tt.port, tt.wildcard)
			}
			if tt.prefix == "" {
				if p.IsIP() {
					t.Errorf("IsIP() = true, want false")
				}
			} else if !p.IsIP() || p.Prefix.String() != tt.prefix {
				t.Errorf("prefix %v, want %s", p.Prefix, tt.prefix)
			}
			if got := p.String(); got != tt.canon {
				t.Errorf("String() = %q, want %q", got, tt.canon)
			}
			if p.Raw != strings.TrimSpace(tt.in) {
				t.Errorf("Raw = %q", p.Raw)
			}
			// The canonical form parses to the same pattern.
			q, err := ParsePattern(p.String())
			if err != nil || q.String() != p.String() {
				t.Errorf("canonical form %q does not parse again: %v", p.String(), err)
			}
		})
	}
}

func TestParsePatternInvalid(t *testing.T) {
	tests := []string{
		"",
		"   ",
		"*",
		"*.*",
		"*.*.com",
		"a.*.com",
		"*example.com",
		"***.example.com",
		"**.**.com",
		"example.*",
		"ex ample.com",
		"example..com",
		".example.com",
		"example.com..",
		"-a.example.com",
		"a-.example.com",
		"exa$mple.com",
		"example.com:0",
		"example.com:65536",
		"example.com:99999",
		"example.com:-1",
		"example.com:+1",
		"example.com:",
		"example.com:http",
		"example.com:80:80",
		":80",
		"1.2.3.256",
		"1.2.3",
		"1.2.3.4.5",
		"127.1",
		"0x7f000001",
		"0x7f.0.0.1",
		"2130706433",
		"10.0.0.0/33",
		"10.0.0.0/",
		"10.0.0.0/a",
		"10.0.0.0/8:0",
		"2001:db8::/129",
		"2001:db8::/32:443",
		"[2001:db8::1",
		"[2001:db8::1]x",
		"[2001:db8::1]:",
		"[1.2.3.4]:80",
		"2001:db8::zz",
		"fe80::1%eth0",
		"[fe80::1%eth0]:22",
		"example.com/path",
		"http://example.com",
		"host.sandpit.internal",
		"gateway.sandpit.internal",
		"gateway.sandpit.internal:3128",
		strings.Repeat("a", 64) + ".com",
		strings.Repeat("a.", 130) + "com",
		"a\x00b.com",
		"a\nb.com",
		"xn--zzé.com",
	}
	for _, in := range tests {
		if p, err := ParsePattern(in); err == nil {
			t.Errorf("ParsePattern(%q) = %+v, want an error", in, p)
		}
	}
}

func TestPatternMatchHost(t *testing.T) {
	tests := []struct {
		pattern string
		host    string
		port    uint16
		want    bool
	}{
		{"example.com", "example.com", 443, true},
		{"example.com", "EXAMPLE.com.", 80, true},
		{"example.com", "a.example.com", 443, false},
		{"example.com", "example.org", 443, false},
		{"example.com", "notexample.com", 443, false},
		{"example.com:443", "example.com", 443, true},
		{"example.com:443", "example.com", 80, false},
		{"*.example.com", "a.example.com", 443, true},
		{"*.example.com", "A.Example.Com", 443, true},
		{"*.example.com", "example.com", 443, false},
		{"*.example.com", "a.b.example.com", 443, false},
		{"*.example.com", "aexample.com", 443, false},
		{"*.example.com:443", "a.example.com", 80, false},
		{"**.example.com", "a.example.com", 443, true},
		{"**.example.com", "a.b.c.example.com", 443, true},
		{"**.example.com", "example.com", 443, false},
		{"**.example.com", "badexample.com", 443, false},
		{"**", "anything.example", 1, true},
		{"**", "8.8.8.8", 53, true},
		{"**", "10.0.0.1", 80, false},
		{"**", "127.0.0.1", 80, false},
		{"**", "169.254.169.254", 80, false},
		{"**", "[::1]", 80, false},
		{"**", "host.sandpit.internal", 8080, false},
		{"**", "192.168.127.254", 8080, false},
		{"**", "gateway.sandpit.internal", 3128, false},
		{"**.sandpit.internal", "host.sandpit.internal", 8080, false},
		{"*.sandpit.internal", "host.sandpit.internal", 8080, false},
		{"host.sandpit.internal:8080", "host.sandpit.internal", 8080, true},
		{"host.sandpit.internal:8080", "host.sandpit.internal", 8081, false},
		{"1.2.3.4", "1.2.3.4", 22, true},
		{"1.2.3.4", "example.com", 22, false},
		{"1.2.3.4:22", "1.2.3.4", 23, false},
		{"10.0.0.0/8", "10.200.1.1", 22, true},
		{"10.0.0.0/8", "11.0.0.1", 22, false},
		{"2001:db8::/32", "[2001:db8::5]", 443, true},
		{"2001:db8::/32", "2001:db8::5", 443, true},
		{"[2001:db8::/32]:443", "2001:db8::5", 80, false},
		{"10.1.2.3", "::ffff:10.1.2.3", 22, true},
		{"example.com", "bad host", 443, false},
		{"bücher.de", "xn--bcher-kva.de", 443, true},
		{"xn--bcher-kva.de", "BÜCHER.de", 443, true},
		{"example.com", "", 443, false},
	}
	for _, tt := range tests {
		p, err := ParsePattern(tt.pattern)
		if err != nil {
			t.Fatalf("ParsePattern(%q): %v", tt.pattern, err)
		}
		if got := p.MatchHost(tt.host, tt.port); got != tt.want {
			t.Errorf("%q.MatchHost(%q, %d) = %v, want %v", tt.pattern, tt.host, tt.port, got, tt.want)
		}
	}
}

func TestPatternMatchIP(t *testing.T) {
	tests := []struct {
		pattern string
		ip      string
		port    uint16
		want    bool
	}{
		{"1.2.3.4", "1.2.3.4", 1, true},
		{"1.2.3.4", "1.2.3.5", 1, false},
		{"1.2.3.4:22", "1.2.3.4", 22, true},
		{"1.2.3.4:22", "1.2.3.4", 2222, false},
		{"10.0.0.0/8", "10.9.9.9", 5432, true},
		{"10.0.0.0/8", "::ffff:10.9.9.9", 5432, true},
		{"192.168.50.0/24:5432", "192.168.50.7", 5432, true},
		{"192.168.50.0/24:5432", "192.168.51.7", 5432, false},
		{"2001:db8::/32", "2001:db8:1::1", 80, true},
		{"2001:db8::/32", "1.2.3.4", 80, false},
		{"fe80::/10", "fe80::1%eth0", 80, true},
		{"example.com", "1.2.3.4", 80, false},
		{"*.example.com", "1.2.3.4", 80, false},
		{"**", "1.2.3.4", 80, true},
		{"**", "10.0.0.1", 80, false},
		{"**", "192.168.127.254", 80, false},
		{"**:443", "1.2.3.4", 80, false},
	}
	for _, tt := range tests {
		p, err := ParsePattern(tt.pattern)
		if err != nil {
			t.Fatalf("ParsePattern(%q): %v", tt.pattern, err)
		}
		if got := p.MatchIP(netip.MustParseAddr(tt.ip), tt.port); got != tt.want {
			t.Errorf("%q.MatchIP(%s, %d) = %v, want %v", tt.pattern, tt.ip, tt.port, got, tt.want)
		}
	}
	p, _ := ParsePattern("**")
	if p.MatchIP(netip.Addr{}, 80) {
		t.Error("MatchIP matched an invalid address")
	}
}

// The desktop app has the same matching in TypeScript, to tell what a rule
// does with a row of the log (desktop/frontend/src/lib/hostPattern.ts). Its
// tests read the same file.
func TestPatternSharedCases(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "patterns.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Pattern string `json:"pattern"`
		Host    string `json:"host"`
		IP      string `json:"ip"`
		Port    uint16 `json:"port"`
		Match   bool   `json:"match"`
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("the file has no cases")
	}
	for _, tt := range cases {
		p, err := ParsePattern(tt.Pattern)
		if err != nil {
			t.Fatalf("ParsePattern(%q): %v", tt.Pattern, err)
		}
		got := tt.Host != "" && p.MatchHost(tt.Host, tt.Port)
		if tt.IP != "" {
			got = got || p.MatchIP(netip.MustParseAddr(tt.IP), tt.Port)
		}
		if got != tt.Match {
			t.Errorf("%q with %q, %q and port %d: %v, want %v", tt.Pattern, tt.Host, tt.IP, tt.Port, got, tt.Match)
		}
	}
}

func TestPatternCouldMatchName(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{"example.com:443", "example.com", true},
		{"example.com:443", "example.com.", true},
		{"*.example.com:443", "a.example.com", true},
		{"*.example.com:443", "example.com", false},
		{"**.example.com", "x.y.example.com", true},
		{"**", "anything.test", true},
		{"**", "host.sandpit.internal", false},
		{"1.2.3.4", "example.com", false},
		{"10.0.0.0/8", "example.com", false},
		{"example.com", "bad_name!", false},
	}
	for _, tt := range tests {
		p, err := ParsePattern(tt.pattern)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.CouldMatchName(tt.name); got != tt.want {
			t.Errorf("%q.CouldMatchName(%q) = %v, want %v", tt.pattern, tt.name, got, tt.want)
		}
	}
}

func TestIsPrivate(t *testing.T) {
	private := []string{
		"0.0.0.0", "0.1.2.3", "10.0.0.1", "10.255.255.255", "100.64.0.1", "100.127.255.255",
		"100.100.100.200", "127.0.0.1", "127.255.0.1", "168.63.129.16", "169.254.0.1", "169.254.169.254",
		"172.16.0.1", "172.31.255.255", "192.0.0.1", "192.0.0.192", "192.0.2.1", "192.88.99.1",
		"192.168.0.1", "192.168.127.254", "198.18.0.1", "198.19.255.255", "198.51.100.1",
		"203.0.113.1", "224.0.0.1", "239.255.255.255", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::10.0.0.1", "::ffff:10.0.0.1", "::ffff:127.0.0.1", "::ffff:169.254.169.254",
		"fc00::1", "fd00::1", "fd00:ec2::254", "fe80::1", "fe80::1%eth0", "fec0::1", "ff02::1",
		"2001:db8::1", "64:ff9b::10.0.0.1", "64:ff9b::a9fe:a9fe", "64:ff9b:1::1", "::ffff:0:10.0.0.1",
		"2002:0a00:0001::1", "2002:c0a8:0101::1", "100::1", "2001:2::1", "3fff::1",
	}
	public := []string{
		"1.1.1.1", "8.8.8.8", "100.63.255.255", "100.128.0.1", "172.15.255.255", "172.32.0.1",
		"192.0.1.1", "192.169.0.1", "198.17.255.255", "198.20.0.1", "223.255.255.255", "93.184.216.34",
		"168.63.129.17", "2606:4700:4700::1111", "2001:4860:4860::8888", "64:ff9b::8.8.8.8",
		"::ffff:8.8.8.8", "2002:0808:0808::1", "2a00:1450:4001::1",
	}
	for _, s := range private {
		if !IsPrivate(netip.MustParseAddr(s)) {
			t.Errorf("IsPrivate(%s) = false, want true", s)
		}
	}
	for _, s := range public {
		if IsPrivate(netip.MustParseAddr(s)) {
			t.Errorf("IsPrivate(%s) = true, want false", s)
		}
	}
	if !IsPrivate(netip.Addr{}) {
		t.Error("IsPrivate(invalid) = false, want true (fail closed)")
	}
}

func TestPathGlob(t *testing.T) {
	tests := []struct {
		pattern, path string
		want          bool
	}{
		{"/", "/", true},
		{"/", "/a", false},
		{"/repos", "/repos", true},
		{"/repos", "/repos/", true},
		{"/repos/", "/repos", true},
		{"/repos", "/repos/a", false},
		{"/repos/*", "/repos/a", true},
		{"/repos/*", "/repos/a/b", false},
		{"/repos/*", "/repos", false},
		{"/repos/*/issues", "/repos/x/issues", true},
		{"/repos/*/issues", "/repos/x/pulls", false},
		{"/repos/**", "/repos", true},
		{"/repos/**", "/repos/a/b/c", true},
		{"/repos/**", "/reposx", false},
		{"/**", "/", true},
		{"/**", "/anything/at/all", true},
		{"/**/issues", "/repos/a/b/issues", true},
		{"/**/issues", "/issues", true},
		{"/**/issues", "/repos/a/b/pulls", false},
		{"/a/**/b/**/c", "/a/x/b/y/z/c", true},
		{"/a/**/b/**/c", "/a/x/y/c", false},
		{"/v1/*.json", "/v1/data.json", true},
		{"/v1/*.json", "/v1/data.xml", false},
		{"/v1/a*b*c", "/v1/aXXbYYc", true},
		{"/v1/a*b*c", "/v1/aXXbYY", false},
		{"/repos/myorg/**", "/repos/myorg/../../admin", false},
		{"/repos/myorg/**", "/repos/myorg/x/?q=1", true},
	}
	for _, tt := range tests {
		g, err := compilePath(tt.pattern)
		if err != nil {
			t.Fatalf("compilePath(%q): %v", tt.pattern, err)
		}
		forms := requestPathForms(tt.path)
		got := len(forms) > 0
		for _, f := range forms {
			if !g.match(f, false) {
				got = false
			}
		}
		if got != tt.want {
			t.Errorf("%q matches %q (forms %q) = %v, want %v", tt.pattern, tt.path, forms, got, tt.want)
		}
	}
	for _, bad := range []string{"", "repos", "/a//b", "/a/../b", "/a/./b", "/a?b", "/a#b", "/a b", "/a**", "/**x/b"} {
		if _, err := compilePath(bad); err == nil {
			t.Errorf("compilePath(%q) gave no error", bad)
		}
	}
}

func TestRequestPathForms(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", []string{"/"}},
		{"/a/b?x=1", []string{"/a/b"}},
		{"/a/../b", []string{"/b"}},
		{"/a/%2e%2e/b", []string{"/a/%2e%2e/b", "/b"}},
		{"/a%2Fb", []string{"/a%2Fb", "/a/b"}},
		{"/a\\..\\b", []string{"/a\\..\\b", "/b"}},
		{"*", nil},
		{"http://x/y", nil},
		{"/a/%zz", []string{"/a/%zz"}},
	}
	for _, tt := range tests {
		got := requestPathForms(tt.in)
		if strings.Join(got, "|") != strings.Join(tt.want, "|") {
			t.Errorf("requestPathForms(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
