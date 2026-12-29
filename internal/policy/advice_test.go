package policy

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func adviceEngine(t *testing.T, o Options) *Engine {
	t.Helper()
	o.Path = filepath.Join(t.TempDir(), "policy.yaml")
	e, err := NewEngine(o)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func mustAdd(t *testing.T, e *Engine, r Rule) Rule {
	t.Helper()
	r, err := e.AddRule(r)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAddRuleRefusesLocalhost(t *testing.T) {
	e := adviceEngine(t, Options{})
	for host, want := range map[string]string{
		"localhost":             "host.sandpit.internal:PORT",
		"localhost:8080":        "host.sandpit.internal:8080",
		"*.localhost":           "host.sandpit.internal:PORT",
		"api.localhost:3000":    "host.sandpit.internal:3000",
		"LocalHost.:5432":       "host.sandpit.internal:5432",
		"localhost.localdomain": "",
	} {
		_, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{host}})
		if want == "" {
			continue
		}
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("allow %s: error %v, want %q", host, err, want)
		}
		if err := CheckLoopbackHost(host); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckLoopbackHost(%s): %v", host, err)
		}
	}
	// A deny rule does no harm, and other hosts are good.
	mustAdd(t, e, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"localhost"}})
	for _, host := range []string{"example.com", "**", "host.sandpit.internal:80", "not a host"} {
		if err := CheckLoopbackHost(host); err != nil {
			t.Errorf("CheckLoopbackHost(%s): %v", host, err)
		}
	}
	// A policy file of an earlier version with such a rule still loads.
	if _, err := ParseFile([]byte("rules:\n  - allow: network\n    hosts: [localhost]\n")); err != nil {
		t.Errorf("parse: %v", err)
	}
}

func TestPutRuleExisted(t *testing.T) {
	e := adviceEngine(t, Options{})
	r := Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}}
	first, existed, err := e.PutRule(r)
	if err != nil || existed {
		t.Fatalf("first: existed %v, %v", existed, err)
	}
	r.Hosts = []string{"A.example."}
	second, existed, err := e.PutRule(r)
	if err != nil || !existed || second.ID != first.ID {
		t.Fatalf("second: %+v, existed %v, %v", second, existed, err)
	}
	r.Sandbox = "sb"
	if _, existed, err := e.PutRule(r); err != nil || existed {
		t.Fatalf("other scope: existed %v, %v", existed, err)
	}
}

func TestRuleWarnings(t *testing.T) {
	on := false
	e := adviceEngine(t, Options{Approvals: func() bool { return on }})
	deny := mustAdd(t, e, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"*.blocked.example", "blocked.example"}})
	mustAdd(t, e, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"part.example:22", "part.example:23"}})
	mustAdd(t, e, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"other.example"}, Sandbox: "other"})
	if err := e.SetTemplateRules("sb", []Rule{{Action: Deny, Kind: KindNetwork, Hosts: []string{"tpl.example"}}}); err != nil {
		t.Fatal(err)
	}
	network := func(sandbox string, hosts ...string) Rule {
		return Rule{Action: Allow, Kind: KindNetwork, Hosts: hosts, Sandbox: sandbox}
	}
	http := func(sandbox string, hosts ...string) Rule {
		return Rule{Action: Allow, Kind: KindHTTP, Hosts: hosts, Methods: []string{"GET"}, Sandbox: sandbox}
	}
	for _, c := range []struct {
		name string
		rule Rule
		want []string
	}{
		{"no problem", network("", "good.example"), nil},
		{"a deny rule covers it", network("", "a.blocked.example"),
			[]string{"Rule " + deny.ID + " denies a.blocked.example, and a deny rule always wins.", "sandpit policy rm " + deny.ID}},
		{"a deny rule covers one port", network("", "part.example"), nil},
		{"the same port", network("", "part.example:22"), []string{"always wins"}},
		{"a deny rule of another sandbox", network("sb", "other.example"), nil},
		{"a deny rule of the template", network("sb", "tpl.example"), []string{"comes from the template"}},
		{"a wildcard", network("", "*.blocked.example"), []string{"denies *.blocked.example, and"}},
		{"a wildcard that is only denied in part", network("", "**.blocked.example"), nil},
		{"an unspecified address", network("", "0.0.0.0:8080"), []string{"The rule for 0.0.0.0:8080 has no effect", "no rule can allow it", "allow host.sandpit.internal:8080", "For an MCP server on the host, use 127.0.0.1"}},
		{"an unspecified IPv6 address", network("", "[::]"), []string{"has no effect", "allow host.sandpit.internal:PORT"}},
		{"all IPv4 addresses", network("", "0.0.0.0/0"), nil},
		{"a loopback address", network("", "127.0.0.1:8080"), []string{"opens 127.0.0.1:8080 on the host, for example for an MCP server", "reaches the sandbox itself", "allow host.sandpit.internal:8080"}},
		{"http with no connection", http("", "api.unknown.example"),
			[]string{"No rule allows connections to api.unknown.example", "sandpit policy allow network api.unknown.example"}},
		{"http in a sandbox", http("sb", "api.unknown.example:8443"),
			[]string{"sandpit policy allow network api.unknown.example:8443 --sandbox sb"}},
		{"http with a preset host", http("", "registry.npmjs.org"), nil},
		{"a deny rule", Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"127.0.0.1"}}, nil},
		{"a group", Rule{Action: Allow, Kind: KindGroup, Groups: []string{"playwright"}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := mustAdd(t, e, c.rule)
			defer func() { _ = e.RemoveRule(r.ID) }()
			got := strings.Join(e.RuleWarnings(r), "\n")
			if len(c.want) == 0 && got != "" {
				t.Errorf("warnings %q, want none", got)
			}
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("warnings %q do not have %q", got, w)
				}
			}
		})
	}

	// With approvals, the user can allow the connection later.
	on = true
	r := mustAdd(t, e, http("", "api.unknown.example"))
	if got := e.RuleWarnings(r); len(got) != 0 {
		t.Errorf("warnings with approvals: %q", got)
	}
	// A rule with many bad hosts gives a limited list.
	on = false
	var many []string
	for _, c := range "abcdefghijklmnop" {
		many = append(many, string(c)+".unknown.example")
	}
	r = mustAdd(t, e, http("", many...))
	if n := len(e.RuleWarnings(r)); n != maxRuleWarnings {
		t.Errorf("%d warnings, want %d", n, maxRuleWarnings)
	}
}

// An http rule of a global scope works when a rule of one sandbox allows the
// connection.
func TestRuleWarningsOtherScope(t *testing.T) {
	e := adviceEngine(t, Options{})
	mustAdd(t, e, Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.scoped.example"}, Sandbox: "sb"})
	r := mustAdd(t, e, Rule{Action: Allow, Kind: KindHTTP, Hosts: []string{"api.scoped.example"}, Methods: []string{"GET"}})
	if got := e.RuleWarnings(r); len(got) != 0 {
		t.Errorf("warnings %q", got)
	}
	r = mustAdd(t, e, Rule{Action: Allow, Kind: KindHTTP, Hosts: []string{"api.scoped.example"}, Methods: []string{"GET"}, Sandbox: "sb2"})
	if got := e.RuleWarnings(r); len(got) != 1 {
		t.Errorf("warnings %q, want one", got)
	}
}

// A rule for an address can open a host name with this address. It does not
// hide that no rule names the host of an http rule.
func TestRuleWarningsAddressRule(t *testing.T) {
	e := adviceEngine(t, Options{})
	http := func(host string) string {
		r := mustAdd(t, e, Rule{Action: Allow, Kind: KindHTTP, Hosts: []string{host}, Methods: []string{"GET"}, Sandbox: "sb"})
		return strings.Join(e.RuleWarnings(r), "\n")
	}
	mustAdd(t, e, Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"127.0.0.1:9123"}})
	if got := http("a.unknown.example"); !strings.Contains(got, "No rule names a.unknown.example,") || !strings.Contains(got, "sandpit policy allow network a.unknown.example --sandbox sb") {
		t.Errorf("a name with an address rule: %q", got)
	}
	if got := http("b.unknown.example:443"); !strings.HasPrefix(got, "No rule allows connections to b.unknown.example:443,") {
		t.Errorf("an address rule for another port: %q", got)
	}
	if got := http("127.0.0.1"); got != "" {
		t.Errorf("the address of the rule: %q", got)
	}
	mustAdd(t, e, Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"c.unknown.example"}})
	if got := http("c.unknown.example"); got != "" {
		t.Errorf("a name with its own rule: %q", got)
	}
}

// A group rule has a warning for each deny rule that blocks hosts of it. The
// hosts are also the ones of which a group allows only downloads.
func TestRuleWarningsGroup(t *testing.T) {
	e := adviceEngine(t, Options{})
	pw := mustAdd(t, e, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"cdn.playwright.dev"}})
	google := mustAdd(t, e, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"**.googleapis.com"}, Sandbox: "sb"})
	mustAdd(t, e, Rule{Action: Deny, Kind: KindHTTP, Hosts: []string{"playwright.download.prss.microsoft.com"}, Methods: []string{"POST"}})
	mustAdd(t, e, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"cdn.playwright.dev:22"}})
	warnings := func(sandbox string, groups ...string) []string {
		r := mustAdd(t, e, Rule{Action: Allow, Kind: KindGroup, Groups: groups, Sandbox: sandbox})
		defer func() { _ = e.RemoveRule(r.ID) }()
		return e.RuleWarnings(r)
	}
	got := warnings("", "playwright")
	want := "Rule " + pw.ID + " denies these hosts of the group playwright, and a deny rule always wins: cdn.playwright.dev:443. To remove that rule, run: sandpit policy rm " + pw.ID
	if len(got) != 1 || got[0] != want {
		t.Errorf("warnings %q, want %q", got, want)
	}
	if got := warnings("", "go"); len(got) != 0 {
		t.Errorf("a deny rule of another scope: %q", got)
	}
	got = warnings("sb", "go", "playwright")
	if all := strings.Join(got, "\n"); len(got) != 2 || !strings.Contains(all, "storage.googleapis.com:443") || !strings.Contains(all, "hosts of the groups,") || !strings.Contains(all, google.ID) {
		t.Errorf("warnings of two groups: %q", got)
	}
	// A long list of hosts is cut.
	all := mustAdd(t, e, Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"**"}, Sandbox: "all"})
	got = warnings("all", "docs")
	if len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), all.ID) || !strings.Contains(got[0], " more. ") || strings.Count(got[0], ":443") > maxWarningHosts {
		t.Errorf("warnings with many hosts: %q", got)
	}
}

func TestCoversAll(t *testing.T) {
	for _, c := range []struct {
		q, p string
		want bool
	}{
		{"**", "**", true},
		{"**", "*.a.example", true},
		{"**:443", "*.a.example", false},
		{"**.example.com", "**", false},
		{"**.example.com", "**.example.com", true},
		{"**.example.com", "*.example.com:443", true},
		{"**.example.com", "**.a.example.com", true},
		{"**.example.com", "**.badexample.com", false},
		{"**.a.example.com", "**.example.com", false},
		{"*.example.com", "*.example.com", true},
		{"*.example.com", "**.example.com", false},
		{"*.example.com", "*.a.example.com", false},
		{"a.example.com", "*.example.com", false},
		{"a.example.com", "a.example.com:443", true},
		{"10.0.0.0/8", "**.example.com", false},
	} {
		q, err := ParsePattern(c.q)
		if err != nil {
			t.Fatal(err)
		}
		p, err := ParsePattern(c.p)
		if err != nil {
			t.Fatal(err)
		}
		if got := coversAll(&q, &p); got != c.want {
			t.Errorf("coversAll(%s, %s) = %v", c.q, c.p, got)
		}
	}
}

func TestDestMatcher(t *testing.T) {
	type dest struct {
		host, ip string
		port     uint16
	}
	for _, c := range []struct {
		filter string
		yes    []dest
		no     []dest
	}{
		{"example.com", []dest{{"example.com", "", 443}, {"Example.com", "203.0.113.1", 80}}, []dest{{"a.example.com", "", 443}, {"", "203.0.113.1", 443}}},
		{" example.com:443 ", []dest{{"example.com", "", 443}}, []dest{{"example.com", "", 80}}},
		{"*.example.com", []dest{{"a.example.com", "", 443}}, []dest{{"example.com", "", 443}, {"a.b.example.com", "", 443}}},
		{"**.example.com", []dest{{"a.b.example.com", "", 443}}, []dest{{"example.org", "", 443}}},
		{"203.0.113.0/24", []dest{{"", "203.0.113.9", 22}, {"203.0.113.9", "", 22}, {"example.com", "203.0.113.9", 443}}, []dest{{"", "198.51.100.1", 22}, {"example.com", "", 443}}},
		{"[2001:db8::1]:443", []dest{{"2001:db8::1", "", 443}}, []dest{{"2001:db8::1", "", 80}, {"2001:db8::2", "", 443}}},
		{"host.sandpit.internal", []dest{{"host.sandpit.internal", "", 8080}}, []dest{{"example.com", "", 8080}}},
		{"host.sandpit.internal:8080", []dest{{"host.sandpit.internal", "", 8080}}, []dest{{"host.sandpit.internal", "", 80}}},
		{"localhost", []dest{{"localhost", "", 80}}, []dest{{"example.com", "", 80}}},
		{"**", []dest{{"example.com", "", 80}, {"", "203.0.113.9", 22}, {"*", "", 0}}, nil},
		{"*", []dest{{"*", "", 0}}, []dest{{"example.com", "", 80}, {"localhost", "", 80}, {"", "203.0.113.9", 22}}},
	} {
		m, err := DestMatcher(c.filter)
		if err != nil {
			t.Errorf("%s: %v", c.filter, err)
			continue
		}
		for _, d := range c.yes {
			if !m(d.host, d.ip, d.port) {
				t.Errorf("%s does not match %+v", c.filter, d)
			}
		}
		for _, d := range c.no {
			if m(d.host, d.ip, d.port) {
				t.Errorf("%s matches %+v", c.filter, d)
			}
		}
	}
	for _, bad := range []string{"", "a b", "https://example.com/x", "example.com:99999", "a.*.com"} {
		if _, err := DestMatcher(bad); err == nil {
			t.Errorf("DestMatcher(%q) gave no error", bad)
		}
	}
}

// The error for a URL names the host, and does not repeat a password.
func TestPatternURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.example.com/v1/x": "api.example.com",
		"http://localhost:8080/":       "localhost:8080",
		"https://user:hunter2@a.b/x":   "",
	} {
		_, err := ParsePattern(in)
		if err == nil || !strings.Contains(err.Error(), "URL") || !strings.Contains(err.Error(), want) {
			t.Errorf("ParsePattern(%q): %v", in, err)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the error has the password: %v", err)
		}
	}
}

func FuzzDestMatcher(f *testing.F) {
	f.Add("example.com", "example.com", "203.0.113.1", uint16(443))
	f.Add("*.example.com:443", "a.example.com", "", uint16(443))
	f.Add("203.0.113.0/24", "", "203.0.113.7", uint16(22))
	f.Add("[2001:db8::1]:443", "2001:db8::1%eth0", "::1%x", uint16(0))
	f.Add("**", "\x00", "x", uint16(1))
	f.Fuzz(func(t *testing.T, filter, host, ip string, port uint16) {
		m, err := DestMatcher(filter)
		if err != nil {
			return
		}
		if got := m(host, ip, port); got != m(host, ip, port) {
			t.Fatal("the result changes")
		}
	})
}
