package policy

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const decidePolicy = `default: balanced
rules:
  - allow: network
    hosts: ["api.example.com", "*.cdn.example.com:443", "1.2.3.4:22", "10.1.2.3:22", "192.168.50.0/24:5432", "[fd00::/8]:443"]
    id: main
  - deny: network
    hosts: ["telemetry.example.com", "bad.cdn.example.com"]
    id: deny-telemetry
  - deny: network
    hosts: ["registry.npmjs.org"]
    sandbox: locked-box
    id: deny-npm-locked
  - allow: network
    hosts: ["only-mine.example.com:443"]
    sandbox: my-sandbox
    id: mine
  - allow: http
    hosts: ["api.github.com"]
    methods: [GET, HEAD]
    paths: ["/repos/myorg/**", "/user"]
    sandbox: my-sandbox
    id: gh-read
  - deny: http
    hosts: ["paste.example.com"]
    methods: [POST]
    id: no-paste
  - allow: network
    hosts: ["paste.example.com:443"]
    id: paste
  - allow: network
    hosts: ["host.sandpit.internal:8080"]
    id: host-8080
  - allow: network
    hosts: ["internal.corp.example:443"]
    id: corp
  - allow: network
    hosts: ["**.wide.example"]
    id: wide
  - deny: network
    hosts: ["10.9.9.9"]
    id: deny-ip
  - allow: http
    hosts: ["noallow.example"]
    methods: [GET]
    id: http-only
`

// newTestEngine writes the policy to a temporary file and loads it.
func newTestEngine(t *testing.T, policy string, opts Options) *Engine {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.yaml")
	if policy != "" {
		if err := os.WriteFile(path, []byte(policy), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	opts.Path = path
	e, err := NewEngine(opts)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return e
}

type decideCase struct {
	name     string
	req      Request
	action   Action
	ruleID   string
	explicit bool
	http     bool
}

func ip(s string) netip.Addr { return netip.MustParseAddr(s) }

func conn(sandbox, host string, port uint16) Request {
	return Request{Sandbox: sandbox, Host: host, Port: port}
}

func httpReq(sandbox, host string, port uint16, method, path string) Request {
	return Request{Sandbox: sandbox, Host: host, Port: port, Method: method, Path: path, Phase: PhaseHTTP}
}

func runDecideCases(t *testing.T, e *Engine, cases []decideCase) {
	t.Helper()
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			d := e.Decide(context.Background(), tt.req)
			if d.Action != tt.action || d.RuleID != tt.ruleID {
				t.Fatalf("Decide(%+v) = %s %s (%s), want %s %s", tt.req, d.Action, d.RuleID, d.Reason, tt.action, tt.ruleID)
			}
			if d.Explicit != tt.explicit {
				t.Errorf("Explicit = %v, want %v", d.Explicit, tt.explicit)
			}
			if d.HTTPRules != tt.http {
				t.Errorf("HTTPRules = %v, want %v", d.HTTPRules, tt.http)
			}
			if d.Reason == "" {
				t.Error("empty Reason")
			}
			if d.Rule != nil && d.Rule.ID != d.RuleID {
				t.Errorf("Rule.ID = %q, RuleID = %q", d.Rule.ID, d.RuleID)
			}
			if strings.HasPrefix(d.RuleID, "builtin:") || d.RuleID == RulePresetDefault || strings.HasPrefix(d.RuleID, RuleHookPrefix) {
				if d.Rule != nil {
					t.Errorf("Rule = %+v for a built-in decision", d.Rule)
				}
			} else if d.Rule == nil {
				t.Errorf("no Rule for rule ID %s", d.RuleID)
			}
		})
	}
}

func TestDecideBalanced(t *testing.T) {
	e := newTestEngine(t, decidePolicy, Options{})
	runDecideCases(t, e, []decideCase{
		// Network allow rules.
		{name: "exact host", req: conn("s1", "api.example.com", 443), action: Allow, ruleID: "main", explicit: true},
		{name: "exact host any port", req: conn("s1", "api.example.com", 8443), action: Allow, ruleID: "main", explicit: true},
		{name: "exact host upper case", req: conn("s1", "API.Example.COM.", 443), action: Allow, ruleID: "main", explicit: true},
		{name: "subdomain of exact", req: conn("s1", "x.api.example.com", 443), action: Deny, ruleID: RulePresetDefault},
		{name: "one level wildcard", req: conn("s1", "x.cdn.example.com", 443), action: Allow, ruleID: "main", explicit: true},
		{name: "one level wildcard wrong port", req: conn("s1", "x.cdn.example.com", 80), action: Deny, ruleID: RulePresetDefault},
		{name: "one level wildcard too deep", req: conn("s1", "a.b.cdn.example.com", 443), action: Deny, ruleID: RulePresetDefault},
		{name: "deep wildcard", req: conn("s1", "a.b.wide.example", 9999), action: Allow, ruleID: "wide", explicit: true},
		{name: "deep wildcard apex", req: conn("s1", "wide.example", 443), action: Deny, ruleID: RulePresetDefault},
		{name: "preset rule", req: conn("s1", "registry.npmjs.org", 443), action: Allow, ruleID: "balanced:npm"},
		{name: "preset rule wrong port", req: conn("s1", "registry.npmjs.org", 80), action: Deny, ruleID: RulePresetDefault},
		{name: "preset has no ssh", req: conn("s1", "github.com", 22), action: Deny, ruleID: RulePresetDefault},
		{name: "unknown host", req: conn("s1", "unknown.example", 443), action: Deny, ruleID: RulePresetDefault},

		// Deny rules win.
		{name: "deny rule", req: conn("s1", "telemetry.example.com", 443), action: Deny, ruleID: "deny-telemetry", explicit: true},
		{name: "deny beats wildcard allow", req: conn("s1", "bad.cdn.example.com", 443), action: Deny, ruleID: "deny-telemetry", explicit: true},
		{name: "sandbox deny beats preset", req: conn("locked-box", "registry.npmjs.org", 443), action: Deny, ruleID: "deny-npm-locked", explicit: true},
		{name: "deny by IP beats private block", req: Request{Sandbox: "s1", IP: ip("10.9.9.9"), Port: 80}, action: Deny, ruleID: "deny-ip", explicit: true},
		{name: "deny by IP with a host", req: Request{Sandbox: "s1", Host: "api.example.com", IP: ip("10.9.9.9"), Port: 443}, action: Deny, ruleID: "deny-ip", explicit: true},

		// Scopes.
		{name: "sandbox rule in its sandbox", req: conn("my-sandbox", "only-mine.example.com", 443), action: Allow, ruleID: "mine", explicit: true},
		{name: "sandbox rule in another sandbox", req: conn("other", "only-mine.example.com", 443), action: Deny, ruleID: RulePresetDefault},
		{name: "sandbox rule with no sandbox", req: conn("", "only-mine.example.com", 443), action: Deny, ruleID: RulePresetDefault},

		// IP rules on public addresses.
		{name: "public IP rule", req: Request{Sandbox: "s1", IP: ip("1.2.3.4"), Port: 22}, action: Allow, ruleID: "main", explicit: true},
		{name: "public IP rule wrong port", req: Request{Sandbox: "s1", IP: ip("1.2.3.4"), Port: 23}, action: Deny, ruleID: RulePresetDefault},
		{name: "raw TCP IP only", req: Request{Sandbox: "s1", IP: ip("8.8.8.8"), Port: 443}, action: Deny, ruleID: RulePresetDefault},
		{name: "raw TCP with DNS map host", req: Request{Sandbox: "s1", Host: "api.example.com", IP: ip("8.8.8.8"), Port: 443}, action: Allow, ruleID: "main", explicit: true},

		// The private address block.
		{name: "private IP with IP rule", req: Request{Sandbox: "s1", IP: ip("10.1.2.3"), Port: 22}, action: Allow, ruleID: "main", explicit: true},
		{name: "private IP literal host with IP rule", req: conn("s1", "10.1.2.3", 22), action: Allow, ruleID: "main", explicit: true},
		{name: "mapped private IP with IP rule", req: Request{Sandbox: "s1", IP: ip("::ffff:10.1.2.3"), Port: 22}, action: Allow, ruleID: "main", explicit: true},
		{name: "private IP rule wrong port", req: Request{Sandbox: "s1", IP: ip("10.1.2.3"), Port: 23}, action: Deny, ruleID: RulePrivateAddress},
		{name: "private IP no rule", req: Request{Sandbox: "s1", IP: ip("10.1.2.4"), Port: 22}, action: Deny, ruleID: RulePrivateAddress},
		{name: "private CIDR rule", req: Request{Sandbox: "s1", IP: ip("192.168.50.7"), Port: 5432}, action: Allow, ruleID: "main", explicit: true},
		{name: "private CIDR rule wrong port", req: Request{Sandbox: "s1", IP: ip("192.168.50.7"), Port: 5433}, action: Deny, ruleID: RulePrivateAddress},
		{name: "private IPv6 CIDR rule", req: Request{Sandbox: "s1", IP: ip("fd00::1"), Port: 443}, action: Allow, ruleID: "main", explicit: true},
		{name: "IPv6 loopback", req: conn("s1", "[::1]", 80), action: Deny, ruleID: RulePrivateAddress},
		{name: "metadata", req: Request{Sandbox: "s1", IP: ip("169.254.169.254"), Port: 80}, action: Deny, ruleID: RulePrivateAddress},
		{name: "host rule never opens private IP", req: Request{Sandbox: "s1", Host: "internal.corp.example", IP: ip("10.0.0.5"), Port: 443}, action: Deny, ruleID: RulePrivateAddress},
		{name: "host rule with no IP", req: conn("s1", "internal.corp.example", 443), action: Allow, ruleID: "corp", explicit: true},
		{name: "rebinding of an allowed host", req: Request{Sandbox: "s1", Host: "api.example.com", IP: ip("127.0.0.1"), Port: 443}, action: Deny, ruleID: RulePrivateAddress},
		{name: "localhost name", req: conn("s1", "localhost", 80), action: Deny, ruleID: RulePrivateAddress},
		{name: "localhost subdomain", req: conn("s1", "app.localhost", 80), action: Deny, ruleID: RulePrivateAddress},

		// Host services.
		{name: "host services allowed", req: conn("s1", "host.sandpit.internal", 8080), action: Allow, ruleID: "host-8080", explicit: true},
		{name: "host services by IP", req: Request{Sandbox: "s1", IP: ip("192.168.127.254"), Port: 8080}, action: Allow, ruleID: "host-8080", explicit: true},
		{name: "host services other port", req: conn("s1", "host.sandpit.internal", 8081), action: Deny, ruleID: RuleHostServices},
		{name: "host services IP other port", req: Request{Sandbox: "s1", IP: ip("192.168.127.254"), Port: 22}, action: Deny, ruleID: RuleHostServices},
		{name: "host services IP with another SNI", req: Request{Sandbox: "s1", Host: "api.example.com", IP: ip("192.168.127.254"), Port: 22}, action: Deny, ruleID: RuleHostServices},
		{name: "host services IP with a Host header", req: Request{Sandbox: "s1", Host: "app.example", IP: ip("192.168.127.254"), Port: 8080}, action: Allow, ruleID: "host-8080", explicit: true},
		{name: "host services name with another IP", req: Request{Sandbox: "s1", Host: "host.sandpit.internal", IP: ip("10.0.0.1"), Port: 8080}, action: Deny, ruleID: RuleHostServices},
		{name: "host services name with a public IP", req: Request{Sandbox: "s1", Host: "host.sandpit.internal", IP: ip("8.8.8.8"), Port: 8080}, action: Deny, ruleID: RuleHostServices},
		{name: "host services name and IP", req: Request{Sandbox: "s1", Host: "host.sandpit.internal", IP: ip("192.168.127.254"), Port: 8080}, action: Allow, ruleID: "host-8080", explicit: true},

		// The sandbox network.
		{name: "gateway address", req: Request{Sandbox: "s1", IP: ip("192.168.127.1"), Port: 80}, action: Deny, ruleID: RuleGateway},
		{name: "gateway name", req: conn("s1", "gateway.sandpit.internal", 80), action: Deny, ruleID: RuleGateway},
		{name: "guest address", req: Request{Sandbox: "s1", IP: ip("192.168.127.2"), Port: 80}, action: Deny, ruleID: RuleGateway},

		// HTTP rules.
		{name: "http rule connection", req: conn("my-sandbox", "api.github.com", 443), action: Allow, ruleID: "balanced:github", http: true},
		{name: "http rule allows GET", req: httpReq("my-sandbox", "api.github.com", 443, "GET", "/repos/myorg/app/issues?page=2"), action: Allow, ruleID: "gh-read", explicit: true, http: true},
		{name: "http rule allows HEAD", req: httpReq("my-sandbox", "api.github.com", 443, "HEAD", "/user"), action: Allow, ruleID: "gh-read", explicit: true, http: true},
		{name: "http rule allows repo root", req: httpReq("my-sandbox", "api.github.com", 443, "GET", "/repos/myorg"), action: Allow, ruleID: "gh-read", explicit: true, http: true},
		{name: "http rule refuses POST", req: httpReq("my-sandbox", "api.github.com", 443, "POST", "/repos/myorg/app/issues"), action: Deny, ruleID: RuleHTTPNarrowed, explicit: true, http: true},
		{name: "http rule refuses lower-case get", req: httpReq("my-sandbox", "api.github.com", 443, "get", "/user"), action: Deny, ruleID: RuleHTTPNarrowed, explicit: true, http: true},
		{name: "http rule refuses other path", req: httpReq("my-sandbox", "api.github.com", 443, "GET", "/repos/other/app"), action: Deny, ruleID: RuleHTTPNarrowed, explicit: true, http: true},
		{name: "http rule refuses dot segments", req: httpReq("my-sandbox", "api.github.com", 443, "GET", "/repos/myorg/../../admin"), action: Deny, ruleID: RuleHTTPNarrowed, explicit: true, http: true},
		{name: "http rule refuses encoded dot segments", req: httpReq("my-sandbox", "api.github.com", 443, "GET", "/repos/myorg/%2e%2e/other/x"), action: Deny, ruleID: RuleHTTPNarrowed, explicit: true, http: true},
		{name: "http rule not in other sandbox", req: httpReq("other", "api.github.com", 443, "POST", "/x"), action: Allow, ruleID: "balanced:github"},
		{name: "http deny rule connection", req: conn("s1", "paste.example.com", 443), action: Allow, ruleID: "paste", explicit: true, http: true},
		{name: "http deny rule POST", req: httpReq("s1", "paste.example.com", 443, "POST", "/new"), action: Deny, ruleID: "no-paste", explicit: true},
		{name: "http deny rule lower-case post", req: httpReq("s1", "paste.example.com", 443, "post", "/new"), action: Deny, ruleID: "no-paste", explicit: true},
		{name: "http deny rule GET", req: httpReq("s1", "paste.example.com", 443, "GET", "/x"), action: Allow, ruleID: "paste", explicit: true, http: true},
		{name: "http allow cannot open a host", req: conn("s1", "noallow.example", 443), action: Deny, ruleID: RulePresetDefault},
		{name: "http allow cannot open a host (request)", req: httpReq("s1", "noallow.example", 443, "GET", "/"), action: Deny, ruleID: RulePresetDefault},

		// Requests that are not valid.
		{name: "no destination", req: Request{Sandbox: "s1", Port: 443}, action: Deny, ruleID: RuleInvalidRequest},
		{name: "bad host name", req: conn("s1", "bad host", 443), action: Deny, ruleID: RuleInvalidRequest},
		{name: "numeric host name", req: conn("s1", "0x7f000001", 80), action: Deny, ruleID: RuleInvalidRequest},
		{name: "short IPv4 form", req: conn("s1", "127.1", 80), action: Deny, ruleID: RuleInvalidRequest},
		{name: "host with port", req: conn("s1", "api.example.com:443", 443), action: Deny, ruleID: RuleInvalidRequest},
	})
}

func TestDecideApprovals(t *testing.T) {
	var on atomic.Bool
	e := newTestEngine(t, decidePolicy, Options{Approvals: on.Load})
	if d := e.Decide(context.Background(), conn("s1", "unknown.example", 443)); d.Action != Deny || d.RuleID != RulePresetDefault {
		t.Fatalf("approvals off: %+v", d)
	}
	on.Store(true)
	runDecideCases(t, e, []decideCase{
		{name: "ask", req: conn("s1", "unknown.example", 443), action: Ask, ruleID: RulePresetDefault},
		{name: "ask raw IP", req: Request{Sandbox: "s1", IP: ip("8.8.8.8"), Port: 443}, action: Ask, ruleID: RulePresetDefault},
		{name: "ask with http rules", req: conn("s1", "noallow.example", 443), action: Ask, ruleID: RulePresetDefault, http: true},
		{name: "no ask for a deny rule", req: conn("s1", "telemetry.example.com", 443), action: Deny, ruleID: "deny-telemetry", explicit: true},
		{name: "no ask for an allow rule", req: conn("s1", "api.example.com", 443), action: Allow, ruleID: "main", explicit: true},
		{name: "no ask for private", req: Request{Sandbox: "s1", IP: ip("10.1.1.1"), Port: 22}, action: Deny, ruleID: RulePrivateAddress},
		{name: "no ask for host services", req: conn("s1", "host.sandpit.internal", 9000), action: Deny, ruleID: RuleHostServices},
	})
}

func TestDecidePresets(t *testing.T) {
	const rules = `
rules:
  - allow: http
    hosts: ["api.github.com"]
    methods: [GET]
    id: gh-get
  - allow: network
    hosts: ["host.sandpit.internal:3000"]
    id: h3000
`
	t.Run("allow-all", func(t *testing.T) {
		e := newTestEngine(t, "default: allow-all"+rules, Options{Approvals: func() bool { return true }})
		runDecideCases(t, e, []decideCase{
			{name: "any public host", req: conn("s1", "unknown.example", 443), action: Allow, ruleID: RulePresetAllowAll},
			{name: "any public IP", req: Request{Sandbox: "s1", IP: ip("8.8.8.8"), Port: 22}, action: Allow, ruleID: RulePresetAllowAll},
			{name: "no balanced rules", req: conn("s1", "registry.npmjs.org", 443), action: Allow, ruleID: RulePresetAllowAll},
			{name: "private stays blocked", req: Request{Sandbox: "s1", IP: ip("10.0.0.1"), Port: 22}, action: Deny, ruleID: RulePrivateAddress},
			{name: "metadata stays blocked", req: Request{Sandbox: "s1", Host: "metadata.example", IP: ip("169.254.169.254"), Port: 80}, action: Deny, ruleID: RulePrivateAddress},
			{name: "host services need a rule", req: conn("s1", "host.sandpit.internal", 8080), action: Deny, ruleID: RuleHostServices},
			{name: "host services rule", req: conn("s1", "host.sandpit.internal", 3000), action: Allow, ruleID: "h3000", explicit: true},
			{name: "narrowed connection", req: conn("s1", "api.github.com", 443), action: Allow, ruleID: RulePresetAllowAll, http: true},
			{name: "narrowed GET", req: httpReq("s1", "api.github.com", 443, "GET", "/user"), action: Allow, ruleID: "gh-get", explicit: true, http: true},
			{name: "narrowed POST", req: httpReq("s1", "api.github.com", 443, "POST", "/user"), action: Deny, ruleID: RuleHTTPNarrowed, explicit: true, http: true},
		})
	})
	t.Run("deny-all", func(t *testing.T) {
		e := newTestEngine(t, "default: deny-all"+rules, Options{})
		runDecideCases(t, e, []decideCase{
			{name: "no preset rules", req: conn("s1", "registry.npmjs.org", 443), action: Deny, ruleID: RulePresetDefault},
			{name: "http allow cannot open", req: conn("s1", "api.github.com", 443), action: Deny, ruleID: RulePresetDefault},
			{name: "host services rule", req: conn("s1", "host.sandpit.internal", 3000), action: Allow, ruleID: "h3000", explicit: true},
		})
	})
	t.Run("missing file", func(t *testing.T) {
		e := newTestEngine(t, "", Options{})
		if e.Preset() != PresetBalanced {
			t.Fatalf("preset %s, want balanced", e.Preset())
		}
		if len(e.Rules("", false)) != 0 {
			t.Fatal("rules in a missing file")
		}
		d := e.Decide(context.Background(), conn("s1", "pypi.org", 443))
		if d.Action != Allow || d.RuleID != "balanced:pypi" || d.Explicit {
			t.Fatalf("%+v", d)
		}
	})
}

// TestDecideUnspecified checks that no rule opens 0.0.0.0 and ::. A
// connection to them goes to a loopback address of the host, so a wide rule
// would pass a deny rule for the loopback addresses.
func TestDecideUnspecified(t *testing.T) {
	e := newTestEngine(t, `
default: allow-all
rules:
  - allow: network
    hosts: ["0.0.0.0/0", "[::/0]", "0.0.0.0", "[::]", "zero.example"]
    id: wide
  - deny: network
    hosts: ["127.0.0.0/8", "[::1]"]
    id: no-loopback
`, Options{Approvals: func() bool { return true }})
	runDecideCases(t, e, []decideCase{
		{name: "IPv4", req: Request{Sandbox: "s1", IP: ip("0.0.0.0"), Port: 80}, action: Deny, ruleID: RulePrivateAddress},
		{name: "IPv4 as the host", req: conn("s1", "0.0.0.0", 80), action: Deny, ruleID: RulePrivateAddress},
		{name: "IPv6", req: Request{Sandbox: "s1", IP: ip("::"), Port: 80}, action: Deny, ruleID: RulePrivateAddress},
		{name: "IPv4-mapped", req: Request{Sandbox: "s1", IP: ip("::ffff:0.0.0.0"), Port: 80}, action: Deny, ruleID: RulePrivateAddress},
		{name: "a name", req: Request{Sandbox: "s1", Host: "zero.example", IP: ip("0.0.0.0"), Port: 80}, action: Deny, ruleID: RulePrivateAddress},
		{name: "the deny rule", req: Request{Sandbox: "s1", IP: ip("127.0.0.1"), Port: 80}, action: Deny, ruleID: "no-loopback", explicit: true},
		{name: "another address", req: Request{Sandbox: "s1", IP: ip("10.1.1.1"), Port: 80}, action: Allow, ruleID: "wide", explicit: true},
	})
	d := e.Decide(context.Background(), conn("s1", "0.0.0.0", 80))
	if !strings.Contains(d.Reason, "No rule can allow it.") {
		t.Errorf("reason %q", d.Reason)
	}
}

type fakeHook struct {
	name  string
	fn    func(Request) (Action, error)
	calls atomic.Int32
	last  atomic.Pointer[Request]
}

func (h *fakeHook) Name() string { return h.name }

func (h *fakeHook) Decide(_ context.Context, req Request) (Action, error) {
	h.calls.Add(1)
	h.last.Store(&req)
	return h.fn(req)
}

func TestDecideHooks(t *testing.T) {
	failing := &fakeHook{name: "failing", fn: func(Request) (Action, error) { return Allow, errors.New("broken") }}
	panicking := &fakeHook{name: "panicking", fn: func(Request) (Action, error) { panic("boom") }}
	abstain := &fakeHook{name: "abstain", fn: func(Request) (Action, error) { return "", nil }}
	asking := &fakeHook{name: "asking", fn: func(Request) (Action, error) { return Ask, nil }}
	company := &fakeHook{name: "company", fn: func(r Request) (Action, error) {
		switch {
		case strings.HasSuffix(r.Host, ".corp.example"):
			return Allow, nil
		case r.Host == "blocked.example":
			return Deny, nil
		}
		return "", nil
	}}
	hooks := []DecisionHook{failing, panicking, abstain, asking, company}
	e := newTestEngine(t, decidePolicy+`
  - allow: http
    hosts: ["git.corp.example"]
    methods: [GET]
    id: corp-get
`, Options{Hooks: hooks, Approvals: func() bool { return true }})
	runDecideCases(t, e, []decideCase{
		{name: "hook allows", req: conn("s1", "git.corp.example", 443), action: Allow, ruleID: "hook:company", http: true},
		{name: "hook allow is narrowed", req: httpReq("s1", "git.corp.example", 443, "POST", "/x"), action: Deny, ruleID: RuleHTTPNarrowed, explicit: true, http: true},
		{name: "hook denies", req: conn("s1", "blocked.example", 443), action: Deny, ruleID: "hook:company"},
		{name: "all abstain", req: conn("s1", "other.example", 443), action: Ask, ruleID: RulePresetDefault},
	})

	for _, h := range []*fakeHook{failing, panicking, abstain, asking, company} {
		h.calls.Store(0)
	}
	// Hooks do not run when a rule matched or a block applies.
	for _, req := range []Request{
		conn("s1", "api.example.com", 443),
		conn("s1", "registry.npmjs.org", 443),
		conn("s1", "telemetry.example.com", 443),
		{Sandbox: "s1", IP: ip("10.0.0.1"), Port: 80},
		conn("s1", "host.sandpit.internal", 9999),
	} {
		e.Decide(context.Background(), req)
	}
	if n := company.calls.Load(); n != 0 {
		t.Errorf("the hook ran %d times for decisions that rules made", n)
	}

	// The hook gets the normalised request with no query string.
	e.Decide(context.Background(), Request{Sandbox: "s1", Host: "X.Corp.Example.", IP: ip("::ffff:8.8.8.8"), Port: 443,
		Phase: PhaseHTTP, Method: "GET", Path: "/a?token=secret"})
	got := company.last.Load()
	if got.Host != "x.corp.example" || got.IP != ip("8.8.8.8") || got.Path != "/a" || got.Method != "GET" {
		t.Errorf("hook request %+v", got)
	}

	// Hooks run before the allow-all default.
	e2 := newTestEngine(t, "default: allow-all\n", Options{Hooks: []DecisionHook{company}})
	if d := e2.Decide(context.Background(), conn("s1", "blocked.example", 443)); d.Action != Deny || d.RuleID != "hook:company" {
		t.Errorf("allow-all with a hook: %+v", d)
	}
}

func TestDNSAllowed(t *testing.T) {
	var on atomic.Bool
	e := newTestEngine(t, decidePolicy+`
  - deny: network
    hosts: ["port-deny.example:443"]
  - allow: network
    hosts: ["port-deny.example"]
`, Options{Approvals: on.Load})
	tests := []struct {
		sandbox, name string
		off, on       bool
	}{
		{"s1", "registry.npmjs.org", true, true},
		{"s1", "REGISTRY.npmjs.org.", true, true},
		{"s1", "api.example.com", true, true},
		{"s1", "x.cdn.example.com", true, true},
		{"s1", "a.b.cdn.example.com", false, true},
		{"s1", "deep.x.wide.example", true, true},
		{"s1", "unknown.example", false, true},
		{"s1", "telemetry.example.com", false, false},
		{"s1", "bad.cdn.example.com", false, false},
		{"s1", "port-deny.example", true, true},
		{"locked-box", "registry.npmjs.org", false, false},
		{"my-sandbox", "only-mine.example.com", true, true},
		{"other", "only-mine.example.com", false, true},
		{"s1", "host.sandpit.internal", true, true},
		{"s1", "gateway.sandpit.internal", true, true},
		{"s1", "localhost", false, false},
		{"s1", "1.2.3.4", false, false},
		{"s1", "bad name", false, false},
		{"s1", "", false, false},
		{"s1", "noallow.example", false, true},
	}
	for _, tt := range tests {
		on.Store(false)
		if got := e.DNSAllowed(tt.sandbox, tt.name); got != tt.off {
			t.Errorf("approvals off: DNSAllowed(%q, %q) = %v, want %v", tt.sandbox, tt.name, got, tt.off)
		}
		on.Store(true)
		if got := e.DNSAllowed(tt.sandbox, tt.name); got != tt.on {
			t.Errorf("approvals on: DNSAllowed(%q, %q) = %v, want %v", tt.sandbox, tt.name, got, tt.on)
		}
	}

	all := newTestEngine(t, "default: allow-all\nrules:\n  - deny: network\n    hosts: [\"**.tracker.example\"]\n", Options{})
	if !all.DNSAllowed("s1", "unknown.example") {
		t.Error("allow-all: unknown name refused")
	}
	if all.DNSAllowed("s1", "a.tracker.example") {
		t.Error("allow-all: denied name allowed")
	}
	none := newTestEngine(t, "default: deny-all\n", Options{})
	if none.DNSAllowed("s1", "registry.npmjs.org") {
		t.Error("deny-all: preset name allowed")
	}
}

func TestIntercept(t *testing.T) {
	e := newTestEngine(t, decidePolicy, Options{})
	tests := []struct {
		sandbox, host string
		port          uint16
		want          bool
	}{
		{"my-sandbox", "api.github.com", 443, true},
		{"my-sandbox", "API.GITHUB.COM", 443, true},
		{"other", "api.github.com", 443, false},
		{"s1", "paste.example.com", 443, true},
		{"s1", "api.example.com", 443, false},
		{"s1", "noallow.example", 443, true},
		{"s1", "bad host", 443, false},
		{"s1", "gateway.sandpit.internal", 3128, false},
	}
	for _, tt := range tests {
		if got := e.Intercept(tt.sandbox, tt.host, tt.port); got != tt.want {
			t.Errorf("Intercept(%q, %q, %d) = %v, want %v", tt.sandbox, tt.host, tt.port, got, tt.want)
		}
	}
}

func TestDecideRuleSpecificity(t *testing.T) {
	e := newTestEngine(t, `default: balanced
rules:
  - allow: network
    hosts: ["**"]
    id: everything
  - allow: network
    hosts: ["**.example.com"]
    id: deep
  - allow: network
    hosts: ["*.example.com"]
    id: one
  - allow: network
    hosts: ["a.example.com"]
    id: exact
  - allow: network
    hosts: ["a.example.com:443"]
    id: exact-port
  - allow: network
    hosts: ["registry.npmjs.org:443"]
    sandbox: box
    id: box-npm
`, Options{})
	tests := []struct {
		req  Request
		want string
	}{
		{conn("s", "a.example.com", 443), "exact-port"},
		{conn("s", "a.example.com", 80), "exact"},
		{conn("s", "b.example.com", 80), "one"},
		{conn("s", "c.b.example.com", 80), "deep"},
		{conn("s", "other.test", 80), "everything"},
		{conn("box", "registry.npmjs.org", 443), "box-npm"},
		{conn("s", "registry.npmjs.org", 443), "balanced:npm"},
	}
	for _, tt := range tests {
		if d := e.Decide(context.Background(), tt.req); d.RuleID != tt.want {
			t.Errorf("Decide(%s:%d) = %s, want %s", tt.req.Host, tt.req.Port, d.RuleID, tt.want)
		}
	}
}

func TestDecideTemplateRules(t *testing.T) {
	e := newTestEngine(t, decidePolicy, Options{})
	if err := e.SetTemplateRules("my-sandbox", []Rule{
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"template.example:443"}},
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"pypi.org"}},
	}); err != nil {
		t.Fatal(err)
	}
	d := e.Decide(context.Background(), conn("my-sandbox", "template.example", 443))
	if d.Action != Allow || !strings.HasPrefix(d.RuleID, "t-") || d.Rule.Source != SourceTemplate || !d.Explicit {
		t.Fatalf("template allow: %+v", d)
	}
	if d := e.Decide(context.Background(), conn("other", "template.example", 443)); d.Action != Deny {
		t.Fatalf("template rule in another sandbox: %+v", d)
	}
	if d := e.Decide(context.Background(), conn("my-sandbox", "pypi.org", 443)); d.Action != Deny || d.Rule == nil || d.Rule.Source != SourceTemplate {
		t.Fatalf("template deny: %+v", d)
	}
	if d := e.Decide(context.Background(), conn("other", "pypi.org", 443)); d.Action != Allow {
		t.Fatalf("template deny in another sandbox: %+v", d)
	}
}

func TestDecideByAddress(t *testing.T) {
	e := newTestEngine(t, decidePolicy+`
  - allow: http
    hosts: ["1.2.3.4"]
    methods: [GET]
    id: ip-get
`, Options{})
	tests := []struct {
		name string
		req  Request
		want bool
	}{
		{"name rule", conn("s1", "api.example.com", 443), false},
		{"name rule with an address", Request{Sandbox: "s1", Host: "api.example.com", IP: ip("8.8.8.8"), Port: 443}, false},
		{"IP rule with no name", Request{Sandbox: "s1", IP: ip("1.2.3.4"), Port: 22}, true},
		{"IP rule with another name", Request{Sandbox: "s1", Host: "evil.example", IP: ip("1.2.3.4"), Port: 22}, true},
		{"IP literal host", conn("s1", "1.2.3.4", 22), true},
		{"private IP rule", Request{Sandbox: "s1", Host: "db.internal.example", IP: ip("10.1.2.3"), Port: 22}, true},
		{"narrowed by an HTTP rule", Request{Sandbox: "s1", Host: "evil.example", IP: ip("1.2.3.4"), Port: 22, Phase: PhaseHTTP, Method: "GET", Path: "/"}, true},
	}
	for _, tt := range tests {
		d := e.Decide(context.Background(), tt.req)
		if d.Action != Allow || d.ByAddress != tt.want {
			t.Errorf("%s: %s %s, ByAddress %v, want allow and %v", tt.name, d.Action, d.RuleID, d.ByAddress, tt.want)
		}
	}
}

func TestDecisionRuleIsACopy(t *testing.T) {
	e := newTestEngine(t, decidePolicy, Options{})
	d := e.Decide(context.Background(), conn("s1", "api.example.com", 443))
	d.Rule.Hosts[0] = "changed.example"
	d2 := e.Decide(context.Background(), conn("s1", "api.example.com", 443))
	if d2.Rule.Hosts[0] != "api.example.com" {
		t.Fatal("a caller changed the rule of the engine")
	}
}

func BenchmarkDecide(b *testing.B) {
	path := filepath.Join(b.TempDir(), "policy.yaml")
	if err := os.WriteFile(path, []byte(decidePolicy), 0o600); err != nil {
		b.Fatal(err)
	}
	e, err := NewEngine(Options{Path: path})
	if err != nil {
		b.Fatal(err)
	}
	req := conn("s1", "unknown.example", 443)
	b.ReportAllocs()
	for b.Loop() {
		e.Decide(context.Background(), req)
	}
}

// TestDeniedAddr checks the deny step for the addresses that a name
// resolves to (review finding: a name bypassed IP and CIDR deny rules,
// because Decide saw only the name).
func TestDeniedAddr(t *testing.T) {
	e := newTestEngine(t, `default: deny-all
rules:
  - allow: network
    hosts: ["**.example.com"]
    id: wide
  - deny: network
    hosts: ["34.100.7.0/24", "[2001:db8:7::/48]:443"]
    id: deny-range
  - deny: network
    hosts: ["34.100.9.9:22"]
    sandbox: box
    id: deny-box
  - deny: network
    hosts: ["named.example.com"]
    id: deny-name
  - deny: http
    hosts: ["34.100.8.0/24"]
    methods: [POST]
    id: deny-http
  - allow: network
    hosts: ["10.0.0.0/8"]
    id: lan
  - deny: network
    hosts: ["10.1.2.0/24"]
    id: deny-sub
`, Options{})
	tests := []struct {
		name    string
		sandbox string
		ip      string
		port    uint16
		want    string
	}{
		{"public CIDR", "s1", "34.100.7.7", 443, "deny-range"},
		{"public CIDR, other port", "s1", "34.100.7.7", 22, "deny-range"},
		{"IPv4-mapped form", "s1", "::ffff:34.100.7.7", 443, "deny-range"},
		{"IPv6 range with a port", "s1", "2001:db8:7::1", 443, "deny-range"},
		{"IPv6 range, other port", "s1", "2001:db8:7::1", 80, ""},
		{"outside the range", "s1", "34.100.6.7", 443, ""},
		{"sandbox rule in its sandbox", "box", "34.100.9.9", 22, "deny-box"},
		{"sandbox rule, other port", "box", "34.100.9.9", 443, ""},
		{"sandbox rule in another sandbox", "s1", "34.100.9.9", 22, ""},
		{"HTTP deny rules do not count", "s1", "34.100.8.1", 443, ""},
		{"private sub-range", "s1", "10.1.2.3", 22, "deny-sub"},
		{"private, allowed", "s1", "10.2.0.1", 22, ""},
		// The preset default never counts: deny-all denies 8.8.8.8 in
		// Decide, but no deny rule matches it.
		{"preset default", "s1", "8.8.8.8", 443, ""},
	}
	for _, tt := range tests {
		r := e.DeniedAddr(tt.sandbox, ip(tt.ip), tt.port)
		got := ""
		if r != nil {
			got = r.ID
			if r.Action != Deny || r.Kind != KindNetwork {
				t.Errorf("%s: rule %+v", tt.name, r)
			}
		}
		if got != tt.want {
			t.Errorf("%s: DeniedAddr(%s, %s, %d) = %q, want %q", tt.name, tt.sandbox, tt.ip, tt.port, got, tt.want)
		}
	}
	if r := e.DeniedAddr("s1", netip.Addr{}, 443); r != nil {
		t.Errorf("invalid address: %+v", r)
	}
	// The returned rule is a copy.
	r := e.DeniedAddr("s1", ip("34.100.7.7"), 443)
	r.Hosts[0] = "changed.example"
	if r2 := e.DeniedAddr("s1", ip("34.100.7.7"), 443); r2.Hosts[0] != "34.100.7.0/24" {
		t.Fatal("a caller changed the rule of the engine")
	}
	// By name, Decide allows the host: the gateway must check the
	// addresses of the name with DeniedAddr.
	if d := e.Decide(context.Background(), conn("s1", "a.example.com", 443)); d.Action != Allow || d.RuleID != "wide" {
		t.Fatalf("by name: %s %s", d.Action, d.RuleID)
	}
}
