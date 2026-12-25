package policy

import (
	"context"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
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
	f.Add([]byte(groupPolicy))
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
	// Hosts of the kit rules (see fuzzKitRules).
	f.Add("dl.example.com", "93.184.216.34", uint16(443), "GET", "/", false)
	f.Add("api.bounded.example", "", uint16(443), "GET", "/v1/models", true)
	f.Add("api.bounded.example", "", uint16(443), "POST", "/v1/../admin", true)
	f.Add("api.bounded.example", "", uint16(22), "", "", false)
	f.Add("x.deny.kit.example", "9.9.1.1", uint16(443), "DELETE", "/", true)
	f.Add("api.open.example", "10.9.9.9", uint16(443), "DELETE", "/x", true)
	f.Add("telemetry.example.com", "", uint16(443), "GET", "/", false)
	f.Add("x.example.com", "", uint16(443), "GET", "/", false)
	path := f.TempDir() + "/policy.yaml"
	if err := writeFileAtomic(path, []byte(decidePolicy)); err != nil {
		f.Fatal(err)
	}
	e, err := NewEngine(Options{Path: path})
	if err != nil {
		f.Fatal(err)
	}
	// ke has the same policy file and the kit rules of three sandboxes:
	// one in the install phase, one in the runtime phase, and one in the
	// runtime phase whose kits also allow all hosts ("**"). Approvals are
	// on.
	ke, err := NewEngine(Options{Path: path, Approvals: func() bool { return true }})
	if err != nil {
		f.Fatal(err)
	}
	install, runtime := fuzzKitRules()
	wide := append(slices.Clone(runtime), Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"**"}})
	kitPhases := map[string]KitPhase{"kit-install": KitPhaseInstall, "kit-runtime": KitPhaseRuntime, "kit-wide": KitPhaseRuntime}
	for sb, phase := range kitPhases {
		rt := runtime
		if sb == "kit-wide" {
			rt = wide
		}
		if err := ke.SetKitRules(sb, install, rt); err != nil {
			f.Fatal(err)
		}
		if err := ke.SetKitPhase(sb, phase); err != nil {
			f.Fatal(err)
		}
	}
	kitDeny, _ := ParsePattern("**.deny.kit.example")
	// A deny rule of the user for all sandboxes in decidePolicy.
	userDeny, _ := ParsePattern("telemetry.example.com")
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

		for sb, phase := range kitPhases {
			req.Sandbox = sb
			d := ke.Decide(context.Background(), req)
			checkKitDecision(t, req, d, phase)
			// The guest can send any name to the address of host
			// services: the engine then decides for host services.
			toHostServices := req.IP.IsValid() && req.IP.WithZone("").Unmap() == netconf.HostServicesIP
			if phase == KitPhaseRuntime && d.Action != Deny && kitDeny.MatchHost(host, port) && !toHostServices {
				t.Fatalf("%s: a kit deny rule matches %q, but the decision is %+v", sb, host, d)
			}
			if d.Action != Deny && userDeny.MatchHost(host, port) && !toHostServices {
				t.Fatalf("%s: a deny rule of the user matches %q, but the decision is %+v", sb, host, d)
			}
			if !phaseHTTP && d.Action == Allow && ke.KitHTTPOnly(sb, host, port) && !d.HTTPRules {
				t.Fatalf("%s: %q is HTTP only, but the decision has no HTTP rules: %+v", sb, host, d)
			}
			if req.IP.IsValid() && d.Action == Allow {
				ke.DecideAddrs(req, []netip.Addr{req.IP}, d)
			}
			ke.DNSAllowed(sb, host)
			ke.Intercept(sb, host, port)
			if a, err := netip.ParseAddr(addr); err == nil {
				ke.DeniedAddr(sb, a, port)
			}
		}
	})
}

// fuzzKitRules are the kit rules of FuzzDecide.
func fuzzKitRules() (install, runtime []Rule) {
	install = []Rule{
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"dl.example.com", "*.pkg.example.com"}},
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"bad.pkg.example.com"}},
	}
	runtime = []Rule{
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"**.example.org", "api.open.example", "*.example.com"}},
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"**.deny.kit.example", "dl.example.com", "9.9.0.0/16"}},
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.bounded.example"}},
		{Action: Allow, Kind: KindHTTP, Hosts: []string{"api.bounded.example"}, Methods: []string{"GET"}, Paths: []string{"/v1/**"}},
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.bounded.example:22"}},
		{Action: Deny, Kind: KindHTTP, Hosts: []string{"api.open.example"}, Methods: []string{"DELETE"}},
	}
	return install, runtime
}

// checkKitDecision checks the invariants of a decision for a sandbox with
// kit rules in the phase: the preset never applies, the user is never
// asked during the install, a kit rule that decides is a rule of the
// sandbox and of the phase, and only an IP or CIDR rule opens a private
// address.
func checkKitDecision(t *testing.T, req Request, d Decision, phase KitPhase) {
	t.Helper()
	switch {
	case d.Action != Allow && d.Action != Deny && d.Action != Ask:
		t.Fatalf("unknown action %+v", d)
	case d.RuleID == RulePresetAllowAll || d.RuleID == RulePresetDefault || strings.HasPrefix(d.RuleID, string(PresetBalanced)+":"):
		t.Fatalf("%s phase: the preset decided %+v", phase, d)
	case d.Action == Ask && phase != KitPhaseRuntime:
		t.Fatalf("%s phase: the decision asks the user: %+v", phase, d)
	case d.Action == Ask && d.RuleID != RuleKitDefaultDeny:
		t.Fatalf("ask with the rule %s", d.RuleID)
	case d.RuleID == RuleKitDefaultDeny && d.Explicit:
		t.Fatalf("the default deny of the kits is explicit: %+v", d)
	}
	if r := d.Rule; r != nil && r.Source == SourceKit && (r.KitPhase != phase || r.Sandbox != req.Sandbox) {
		t.Fatalf("%s phase, sandbox %s: decision by the kit rule %+v", phase, req.Sandbox, r)
	}
	if d.Action == Allow && req.IP.IsValid() && IsPrivate(req.IP) && req.IP.Unmap() != ip("192.168.127.254") {
		if d.Rule == nil || d.Rule.Source == SourceKit && d.Rule.Kind == KindNetwork {
			t.Fatalf("private %s allowed by %s", req.IP, d.RuleID)
		}
	}
}

// FuzzDecideOrg checks that untrusted hosts, addresses, methods and paths
// from a guest never pass the organisation layer, whatever the local
// policy allows: an organisation deny rule always denies, the closed mode
// allows only what the organisation allows, the HTTP rules of the
// organisation narrow each request, approvals that are off never ask, and
// a policy that is not valid denies all.
func FuzzDecideOrg(f *testing.F) {
	f.Add("api.anthropic.com", "", uint16(443), "GET", "/v1/messages", false, uint8(0))
	f.Add("pastebin.com", "1.1.1.1", uint16(443), "POST", "/new", true, uint8(1))
	f.Add("a.b.pastebin.com", "9.9.9.9", uint16(80), "", "", false, uint8(0))
	f.Add("api.github.com", "140.82.112.5", uint16(443), "POST", "/repos/x?y", true, uint8(0))
	f.Add("evil.example", "8.8.8.8", uint16(53), "", "", false, uint8(0))
	f.Add("api.anthropic.com", "5.6.7.8", uint16(443), "", "", false, uint8(0))
	f.Add("", "10.1.2.3", uint16(22), "", "", false, uint8(1))
	f.Add("host.sandpit.internal", "192.168.127.254", uint16(8080), "GET", "/", true, uint8(0))
	f.Add("unknown.example", "", uint16(443), "get", "%2e%2e/x", true, uint8(2))
	f.Add("[::ffff:9.9.9.9]", "", uint16(443), "", "", false, uint8(1))
	f.Add("mcp.example", "7.7.7.7", uint16(443), "GET", "/", true, uint8(3))
	f.Add("localhost", "8.8.8.8", uint16(53), "", "", false, uint8(0))

	const user = orgUserPolicy + `  - allow: network
    hosts: ["0.0.0.0/0", "[::/0]", "pastebin.com:443"]
    id: user-cidr-all
  - allow: http
    hosts: ["**"]
    methods: [ANY]
    id: user-http-all
`
	path := f.TempDir() + "/policy.yaml"
	if err := writeFileAtomic(path, []byte(user)); err != nil {
		f.Fatal(err)
	}
	newEngine := func(o *Org) *Engine {
		e, err := NewEngine(Options{Path: path, Approvals: func() bool { return true }})
		if err != nil {
			f.Fatal(err)
		}
		if err := e.SetOrg(o); err != nil {
			f.Fatal(err)
		}
		return e
	}
	closed := testOrg(OrgModeClosed)
	closed.MaxPreset = PresetBalanced
	open := testOrg(OrgModeOpen)
	open.Approvals = OrgApprovalsOff
	open.Preset = PresetDenyAll
	invalid := testOrg(OrgModeOpen)
	invalid.State = OrgInvalid
	// closedOff is a closed policy with approvals off and a forced
	// deny-all preset, and an HTTP allow rule for addresses only.
	closedOff := testOrg(OrgModeClosed)
	closedOff.Approvals = OrgApprovalsOff
	closedOff.Preset = PresetDenyAll
	closedOff.Rules = append(closedOff.Rules, Rule{ID: "ip-http", Action: Allow, Kind: KindHTTP, Hosts: []string{"7.7.7.0/24"}, Methods: []string{"GET"}})
	orgs := []*Org{closed, open, invalid, closedOff}
	engines := make([]*Engine, len(orgs))
	for i, o := range orgs {
		engines[i] = newEngine(o)
	}

	// The host patterns of the organisation rules of each policy.
	type orgPatterns struct{ denies, allows, httpAllows []Pattern }
	patterns := make([]orgPatterns, len(orgs))
	for i, o := range orgs {
		for _, r := range o.Rules {
			for _, h := range r.Hosts {
				p, err := ParsePattern(h)
				if err != nil {
					f.Fatal(err)
				}
				switch {
				case r.Action == Deny && r.Kind == KindNetwork:
					patterns[i].denies = append(patterns[i].denies, p)
				case r.Action == Allow:
					patterns[i].allows = append(patterns[i].allows, p)
					if r.Kind == KindHTTP {
						patterns[i].httpAllows = append(patterns[i].httpAllows, p)
					}
				}
			}
		}
	}
	matchAny := func(pats []Pattern, host string, a netip.Addr, port uint16) bool {
		for _, p := range pats {
			if host != "" && p.MatchHost(host, port) || a.IsValid() && p.MatchIP(a, port) {
				return true
			}
		}
		return false
	}

	f.Fuzz(func(t *testing.T, host, addr string, port uint16, method, p string, phaseHTTP bool, which uint8) {
		mode := int(which) % len(engines)
		e := engines[mode]
		denies, allows, httpAllows := patterns[mode].denies, patterns[mode].allows, patterns[mode].httpAllows
		closedMode := mode == 0 || mode == 3
		req := Request{Sandbox: "my-sandbox", Host: host, Port: port, Method: method, Path: p}
		if a, err := netip.ParseAddr(addr); err == nil {
			req.IP = a
		}
		if phaseHTTP {
			req.Phase = PhaseHTTP
		}
		d := e.Decide(context.Background(), req)
		e.DNSAllowed("my-sandbox", host)
		e.Intercept("my-sandbox", host, port)
		passed := d.Action == Allow || d.Action == Ask

		// The target as the engine sees it.
		tg, ok := newTarget(req.Host, req.IP, req.Port)
		if !ok {
			if passed {
				t.Fatalf("a request that is not valid passed: %+v", d)
			}
			return
		}
		if mode == 2 {
			if passed || d.RuleID != RuleOrgInvalid && d.RuleID != RuleInvalidRequest {
				t.Fatalf("an invalid organisation policy did not deny: %+v", d)
			}
			if e.DNSAllowed("my-sandbox", host) && tg.name != "" && !tg.hostServices && !tg.gateway {
				t.Fatalf("an invalid organisation policy resolves %q", host)
			}
			return
		}
		if tg.hostServices || tg.gateway {
			return // Built-in rules.
		}

		// An organisation deny rule always wins.
		for _, a := range append([]netip.Addr{{}}, tg.ips...) {
			if matchAny(denies, tg.name, a, port) && passed {
				t.Fatalf("an organisation deny rule matches %q %s, but the decision is %+v", tg.name, a, d)
			}
		}
		if mode == 1 || mode == 3 {
			// Approvals off and a forced deny-all preset.
			if d.Action == Ask {
				t.Fatalf("approvals are off, but the decision asks: %+v", d)
			}
			if strings.HasPrefix(d.RuleID, "balanced:") || d.RuleID == RulePresetAllowAll {
				t.Fatalf("a preset rule decided with a forced deny-all preset: %+v", d)
			}
		}
		// In the closed mode, an allow, an ask and a deny that is not
		// explicit (an implicit allow of the gateway can replace it) are
		// only for a destination that the organisation allows: the
		// destination that the gateway dials.
		if closedMode && (passed || d.Action == Deny && !d.Explicit) {
			if d.RuleID == RulePresetAllowAll {
				t.Fatalf("the allow-all preset decided over a balanced maximum: %+v", d)
			}
			if d.ByAddress || tg.name == "" {
				for _, a := range tg.ips {
					if !matchAny(allows, "", a, port) {
						t.Fatalf("closed mode allows the address %s: %+v", a, d)
					}
				}
			} else if !matchAny(allows, tg.name, netip.Addr{}, port) {
				t.Fatalf("closed mode allows the name %q: %+v", tg.name, d)
			}
		}
		// The organisation HTTP rules allow only GET, for the host name
		// and for each address, also an address that the guest chose.
		if req.Phase == PhaseHTTP && passed && req.Method != "GET" {
			for _, a := range append([]netip.Addr{{}}, tg.ips...) {
				if matchAny(httpAllows, tg.name, a, port) {
					t.Fatalf("an organisation HTTP rule allows %q: %+v", req.Method, d)
				}
			}
		}

		// The addresses that the gateway resolves for an allowed name.
		if d.Action == Allow && !d.ByAddress && tg.name != "" {
			for _, a := range []netip.Addr{req.IP, netip.MustParseAddr("9.9.9.7")} {
				if !a.IsValid() {
					continue
				}
				d2 := e.DecideAddrs(req, []netip.Addr{a}, d)
				if d2.Action == Allow && matchAny(denies, "", a.Unmap(), port) {
					t.Fatalf("DecideAddrs allows the denied address %s: %+v", a, d2)
				}
			}
		}
	})
}
