package credentials

import "testing"

func TestHostPattern(t *testing.T) {
	tests := []struct {
		pattern string
		host    string
		port    uint16
		want    bool
	}{
		{"api.anthropic.com", "api.anthropic.com", 0, true},
		{"api.anthropic.com", "api.anthropic.com", 443, true},
		{"api.anthropic.com", "API.Anthropic.COM.", 443, true},
		{"api.anthropic.com", "x.api.anthropic.com", 443, false},
		{"api.anthropic.com", "anthropic.com", 443, false},
		{"api.anthropic.com", "api.anthropic.com.evil.com", 443, false},
		{"api.anthropic.com:443", "api.anthropic.com", 443, true},
		{"api.anthropic.com:443", "api.anthropic.com", 8443, false},
		{"api.anthropic.com:443", "api.anthropic.com", 0, false},
		{"*.example.com", "a.example.com", 0, true},
		{"*.example.com", "example.com", 0, false},
		{"*.example.com", "a.b.example.com", 0, false},
		{"*.example.com", ".example.com", 0, false},
		{"**.example.com", "a.example.com", 0, true},
		{"**.example.com", "a.b.c.example.com", 0, true},
		{"**.example.com", "example.com", 0, false},
		{"**.example.com", "badexample.com", 0, false},
		{"**", "anything.at.all", 0, true},
		{"bedrock-runtime.*.amazonaws.com", "bedrock-runtime.us-east-1.amazonaws.com", 443, true},
		{"bedrock-runtime.*.amazonaws.com", "bedrock-runtime.amazonaws.com", 443, false},
		{"bedrock-runtime.*.amazonaws.com", "bedrock-runtime.a.b.amazonaws.com", 443, false},
		{"bedrock.*.amazonaws.com", "bedrock-runtime.us-east-1.amazonaws.com", 443, false},
		{"1.2.3.4", "1.2.3.4", 80, true},
		{"1.2.3.4:22", "1.2.3.4", 22, true},
		{"1.2.3.4:22", "1.2.3.4", 23, false},
		{"[2001:db8::1]:443", "[2001:db8::1]", 443, true},
		{"2001:db8::1", "2001:DB8::1", 443, true},
		{"example.com", "1.2.3.4", 0, false},
		{"*.example.com", "1.2.3.4", 0, false},
		{"example.com", "", 0, false},
	}
	for _, tt := range tests {
		p, err := parseHostPattern(tt.pattern)
		if err != nil {
			t.Fatalf("parseHostPattern(%q): %v", tt.pattern, err)
		}
		if got := p.match(tt.host, tt.port); got != tt.want {
			t.Errorf("%q.match(%q, %d) = %v, want %v", tt.pattern, tt.host, tt.port, got, tt.want)
		}
	}
}

func TestHostPatternErrors(t *testing.T) {
	for _, s := range []string{"", "a..b", "a.**.b", "exa mple.com", "x:0", "x:99999", "x:abc", "[::1", "[::1]x", "ex*ample.com", "."} {
		if _, err := parseHostPattern(s); err == nil {
			t.Errorf("parseHostPattern(%q): no error", s)
		}
	}
}

func TestSplitRequestHost(t *testing.T) {
	tests := []struct {
		in   string
		host string
		port uint16
	}{
		{"api.github.com", "api.github.com", 0},
		{"api.github.com:443", "api.github.com", 443},
		{"[::1]:8080", "::1", 8080},
		{"api.github.com:bad", "api.github.com", 0},
	}
	for _, tt := range tests {
		h, p := splitRequestHost(tt.in)
		if h != tt.host || p != tt.port {
			t.Errorf("splitRequestHost(%q) = %q, %d; want %q, %d", tt.in, h, p, tt.host, tt.port)
		}
	}
}

func FuzzHostPattern(f *testing.F) {
	f.Add("*.example.com", "a.example.com", uint16(443))
	f.Add("**.example.com:443", "a.b.example.com", uint16(443))
	f.Add("[::1]:22", "::1", uint16(22))
	f.Fuzz(func(t *testing.T, pattern, host string, port uint16) {
		p, err := parseHostPattern(pattern)
		if err != nil {
			return
		}
		p.match(host, port)
		splitRequestHost(host)
	})
}
