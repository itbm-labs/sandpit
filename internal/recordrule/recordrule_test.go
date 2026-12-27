package recordrule

import (
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestRule(t *testing.T) {
	good := []struct {
		in   Record
		host string
	}{
		{Record{Host: "API.Example.com.", Port: 443, Decision: Allow, Scope: ScopeGlobal}, "api.example.com:443"},
		{Record{Host: "example.com", IP: "1.2.3.4", Port: 22, Decision: Deny, Scope: ScopeGlobal}, "example.com:22"},
		{Record{IP: "1.2.3.4", Port: 22, Decision: Allow, Scope: ScopeGlobal}, "1.2.3.4:22"},
		{Record{IP: "::ffff:1.2.3.4", Port: 80, Decision: Allow, Scope: ScopeGlobal}, "1.2.3.4:80"},
		{Record{IP: "2001:db8::1", Port: 22, Decision: Allow, Scope: ScopeGlobal}, "[2001:db8::1]:22"},
		{Record{Host: "[2001:db8::1]", Port: 22, Decision: Allow, Scope: ScopeGlobal}, "[2001:db8::1]:22"},
		{Record{Host: "10.0.0.1", Port: 5432, Decision: Allow, Scope: ScopeGlobal}, "10.0.0.1:5432"},
		{Record{IP: "0.0.0.0", Port: 3000, Decision: Deny, Scope: ScopeGlobal}, "0.0.0.0:3000"},
		{Record{Host: "my_host.internal", Port: 8080, Decision: Allow, Scope: ScopeGlobal}, "my_host.internal:8080"},
		// A connection of an MCP upstream is a network connection, so a
		// rule changes it.
		{Record{Host: "mcp.example.com", Port: 443, PathType: "mcp", Kind: "network", Decision: Allow, Scope: ScopeGlobal}, "mcp.example.com:443"},
	}
	for _, c := range good {
		r, err := Rule(c.in)
		if err != nil {
			t.Errorf("Rule(%+v): %v", c.in, err)
			continue
		}
		if len(r.Hosts) != 1 || r.Hosts[0] != c.host || r.Kind != api.Network || r.Sandbox != nil {
			t.Errorf("Rule(%+v) = %+v, want host %s", c.in, r, c.host)
		}
		if string(r.Decision) != c.in.Decision {
			t.Errorf("Rule(%+v) has the decision %s", c.in, r.Decision)
		}
		if r.Methods != nil || r.Paths != nil || r.Source != nil {
			t.Errorf("Rule(%+v) = %+v, want a network rule with no methods, paths or source", c.in, r)
		}
	}

	r, err := Rule(Record{Sandbox: "demo", Host: "example.com", Port: 443, Decision: Allow, Scope: ScopeSandbox})
	if err != nil || r.Sandbox == nil || *r.Sandbox != "demo" || r.Decision != api.RuleDecisionAllow {
		t.Fatalf("sandbox rule = %+v, %v", r, err)
	}

	bad := []Record{
		{Host: "*.example.com", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: "**", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: "*", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: "example.com:443", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: "example.com/path", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: "exa mple.com", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: "-bad.com", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: "a..b", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: "evil\x1b[2J.com", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: strings.Repeat("a", 64) + ".com", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: strings.Repeat("abcdefgh.", 29) + "com", Port: 443, Decision: Allow, Scope: ScopeGlobal},
		{Host: "example.com", Port: 0, Decision: Allow, Scope: ScopeGlobal},
		{Host: "example.com", Port: 65536, Decision: Allow, Scope: ScopeGlobal},
		{Host: "example.com", Port: 443, Decision: "ask", Scope: ScopeGlobal},
		{Host: "example.com", Port: 443, Decision: Allow, Scope: "always"},
		{Host: "example.com", Port: 443, Decision: Allow, Scope: ScopeSandbox},
		{Sandbox: "a\u202eb", Host: "example.com", Port: 443, Decision: Allow, Scope: ScopeSandbox},
		{Sandbox: "a\x00b", Host: "example.com", Port: 443, Decision: Allow, Scope: ScopeSandbox},
		{Sandbox: "a\xffb", Host: "example.com", Port: 443, Decision: Allow, Scope: ScopeSandbox},
		{Sandbox: strings.Repeat("s", MaxSandbox+1), Host: "example.com", Port: 443, Decision: Allow, Scope: ScopeSandbox},
		{IP: "fe80::1%eth0", Port: 22, Decision: Allow, Scope: ScopeGlobal},
		{IP: "1.2.3.0/24", Port: 22, Decision: Allow, Scope: ScopeGlobal},
		{Port: 22, Decision: Allow, Scope: ScopeGlobal},
		// No rule can allow an unspecified address.
		{Host: "0.0.0.0", Port: 3000, Decision: Allow, Scope: ScopeGlobal},
		{Host: "[::ffff:0.0.0.0]", Port: 3000, Decision: Allow, Scope: ScopeGlobal},
		{IP: "::", Port: 3000, Decision: Allow, Scope: ScopeGlobal},
		// The policy refuses these names: some resolvers read them as an
		// IPv4 address, and the gateway is never a destination.
		{Host: "1.2.3", Port: 22, Decision: Allow, Scope: ScopeGlobal},
		{Host: "0x7f000001", Port: 22, Decision: Allow, Scope: ScopeGlobal},
		{Host: "0x7f.1", Port: 22, Decision: Allow, Scope: ScopeGlobal},
		{Host: "example.123", Port: 22, Decision: Allow, Scope: ScopeGlobal},
		{Host: "Gateway.Sandpit.Internal.", Port: 53, Decision: Allow, Scope: ScopeGlobal},
		// A network rule does not change these records.
		{Host: "example.com", Port: 53, PathType: "dns", Decision: Allow, Scope: ScopeGlobal},
		{Host: "example.com", Port: 443, PathType: "udp", Decision: Allow, Scope: ScopeGlobal},
		{Host: "example.com", Port: 443, PathType: "icmp", Decision: Allow, Scope: ScopeGlobal},
		{Host: "127.0.0.1", Port: 8080, PathType: "host-port", Decision: Allow, Scope: ScopeGlobal},
		{Host: "mcp.example.com", Port: 443, PathType: "mcp", Kind: "mcp-call", Decision: Allow, Scope: ScopeGlobal},
		{Host: "api.example.com", Port: 443, Kind: "credential-misuse", Decision: Allow, Scope: ScopeGlobal},
		{Host: "api.example.com", Port: 443, Kind: "network", RuleID: "builtin:credential-host", Decision: Allow, Scope: ScopeGlobal},
	}
	for _, in := range bad {
		r, err := Rule(in)
		if err == nil || !IsInvalid(err) {
			t.Errorf("Rule(%+v) = %+v, %v; want an *Error", in, r, err)
			continue
		}
		// The error never shows the host name from the guest.
		if in.Host != "" && len(in.Host) > 3 && strings.Contains(err.Error(), strings.Trim(in.Host, "[]*.-")) {
			t.Errorf("the error of Rule(%+v) has the host: %v", in, err)
		}
	}
	// A summary record is for more than one host.
	if _, err := Rule(Record{Host: "*", Decision: Allow, Scope: ScopeGlobal}); err == nil || !IsInvalid(err) || !strings.Contains(err.Error(), "summary") {
		t.Errorf("the error of a summary record: %v", err)
	}
	if IsInvalid(nil) {
		t.Error("IsInvalid(nil) is true")
	}
}

func TestFromNetworkRecord(t *testing.T) {
	ip, kind := "203.0.113.7", "network"
	rec := api.NetworkRecord{Sandbox: "claude-app", Host: "", Ip: &ip, Port: 8443, PathType: api.PathTypeTcp, Kind: &kind, RuleId: "preset:default-deny", Decision: api.NetworkRecordDecisionDeny}
	got := FromNetworkRecord(rec, Allow, ScopeSandbox)
	want := Record{Sandbox: "claude-app", IP: ip, Port: 8443, PathType: "tcp", Kind: "network", RuleID: "preset:default-deny", Decision: Allow, Scope: ScopeSandbox}
	if got != want {
		t.Fatalf("FromNetworkRecord = %+v, want %+v", got, want)
	}
	r, err := Rule(got)
	if err != nil || r.Hosts[0] != "203.0.113.7:8443" || *r.Sandbox != "claude-app" {
		t.Fatalf("Rule = %+v, %v", r, err)
	}
	if got := FromNetworkRecord(api.NetworkRecord{Host: "a.example", Port: 1}, Deny, ScopeGlobal); got.IP != "" || got.Kind != "" || got.Host != "a.example" {
		t.Errorf("FromNetworkRecord with no IP and no kind = %+v", got)
	}
}

// FuzzRule checks that Rule never panics, and that each rule that it makes
// is a valid policy pattern for exactly one host or address and the port
// of the record, with no wildcard and no range.
func FuzzRule(f *testing.F) {
	f.Add("demo", "api.example.com", "", 443, "", "", "allow", "sandbox")
	f.Add("", "", "2001:db8::1", 22, "tcp", "network", "deny", "global")
	f.Add("", "[::ffff:1.2.3.4]", "", 80, "transparent", "", "allow", "global")
	f.Add("", "*.example.com", "", 443, "", "", "allow", "global")
	f.Add("x", "a..b", "1.2.3.4", 0, "dns", "", "deny", "sandbox")
	f.Add("x", "127.0.0.1", "", 8080, "host-port", "", "allow", "sandbox")
	f.Add("x\u202e", "host.sandpit.internal", "", 8080, "forward", "", "allow", "sandbox")
	f.Add("", "1.2.3", "", 65535, "", "", "deny", "global")
	f.Fuzz(func(t *testing.T, sandbox, host, ip string, port int, pathType, kind, decision, scope string) {
		in := Record{Sandbox: sandbox, Host: host, IP: ip, Port: port, PathType: pathType, Kind: kind, Decision: decision, Scope: scope}
		r, err := Rule(in)
		if err != nil {
			if !IsInvalid(err) {
				t.Fatalf("Rule(%+v): an error that is not an *Error: %v", in, err)
			}
			// The messages are fixed texts: no text of the record
			// gets into them.
			for _, c := range err.Error() {
				if c < 0x20 || c > 0x7e {
					t.Fatalf("the error has the character %q: %q", c, err)
				}
			}
			return
		}
		if len(r.Hosts) != 1 || r.Kind != api.Network || r.Methods != nil || r.Paths != nil || r.Source != nil {
			t.Fatalf("Rule(%+v) = %+v", in, r)
		}
		if string(r.Decision) != decision || (decision != Allow && decision != Deny) {
			t.Fatalf("Rule(%+v) has the decision %q", in, r.Decision)
		}
		switch scope {
		case ScopeSandbox:
			if r.Sandbox == nil || *r.Sandbox != sandbox {
				t.Fatalf("Rule(%+v) has the sandbox %v", in, r.Sandbox)
			}
		case ScopeGlobal:
			if r.Sandbox != nil {
				t.Fatalf("a global rule has the sandbox %q", *r.Sandbox)
			}
		default:
			t.Fatalf("Rule(%+v) took the scope %q", in, scope)
		}
		if pathType == "dns" || pathType == "host-port" || kind == "mcp-call" || kind == "credential-misuse" {
			t.Fatalf("Rule(%+v) made a rule for a record that a network rule does not change", in)
		}
		h := r.Hosts[0]
		if strings.ContainsAny(h, "*?/ \t\r\n") {
			t.Fatalf("the rule host %q has a wildcard, a path or a space", h)
		}
		p, err := policy.ParsePattern(h)
		if err != nil {
			t.Fatalf("the rule host %q of Rule(%+v) is not a valid pattern: %v", h, in, err)
		}
		if p.Wildcard != "" || int(p.Port) != port {
			t.Fatalf("the pattern of %q has the wildcard %q and the port %d, want none and %d", h, p.Wildcard, p.Port, port)
		}
		if p.IsIP() && p.Prefix.Bits() != p.Prefix.Addr().BitLen() {
			t.Fatalf("the pattern of %q is a range", h)
		}
	})
}

func TestAllowGroup(t *testing.T) {
	text := func(s string) *string { return &s }
	for _, c := range []struct {
		name string
		f    func(*api.NetworkRecord)
		want string
	}{
		{"default", func(*api.NetworkRecord) {}, "playwright"},
		{"network kind", func(r *api.NetworkRecord) { r.Kind = text("network") }, "playwright"},
		{"approval", func(r *api.NetworkRecord) { r.RuleId = policy.RuleApprovalTimeout }, "playwright"},
		{"hook", func(r *api.NetworkRecord) { r.RuleId = policy.RuleHookPrefix + "x" }, "playwright"},
		{"DNS", func(r *api.NetworkRecord) { r.PathType, r.Port = api.PathTypeDns, 53 }, "playwright"},
		{"allowed", func(r *api.NetworkRecord) { r.Decision = api.NetworkRecordDecisionAllow }, ""},
		{"deny rule", func(r *api.NetworkRecord) { r.RuleId = "r-1a2b3c4d" }, ""},
		{"organisation", func(r *api.NetworkRecord) { r.RuleId = policy.RuleOrgNotAllowed }, ""},
		{"misuse", func(r *api.NetworkRecord) { r.Kind = text("credential-misuse") }, ""},
		{"UDP", func(r *api.NetworkRecord) { r.PathType = api.PathTypeUdp }, ""},
		{"ping", func(r *api.NetworkRecord) { r.PathType = api.PathTypeIcmp }, ""},
		{"bad port", func(r *api.NetworkRecord) { r.Port = 65536 + 443 }, ""},
		{"no group", func(r *api.NetworkRecord) { r.Host = "a.example" }, ""},
		{"address", func(r *api.NetworkRecord) { r.Host, r.Ip = "", text("203.0.113.9") }, ""},
	} {
		r := api.NetworkRecord{Decision: api.NetworkRecordDecisionDeny, Host: "cdn.playwright.dev", Port: 443, PathType: api.PathTypeTransparent, RuleId: policy.RulePresetDefault}
		c.f(&r)
		if got := AllowGroup(r); got != c.want {
			t.Errorf("%s: group %q, want %q", c.name, got, c.want)
		}
	}
}
