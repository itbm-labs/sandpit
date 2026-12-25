package policy

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// TestHostAliases checks that host.docker.internal and
// gateway.docker.internal are other names of host.sandpit.internal, in rules
// and in requests.
func TestHostAliases(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t, "default: allow-all\n", Options{})
	check := func(host string, ip netip.Addr, port uint16, want Action, ruleID string) {
		t.Helper()
		d := e.Decide(ctx, Request{Host: host, IP: ip, Port: port})
		if d.Action != want || ruleID != "" && d.RuleID != ruleID {
			t.Errorf("%s:%d: %s %s (%s)", host, port, d.Action, d.RuleID, d.Reason)
		}
	}
	none := netip.Addr{}
	check("host.docker.internal", none, 3000, Deny, RuleHostServices)
	r, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"Host.Docker.Internal.:3000"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"host.docker.internal", "gateway.docker.internal", "HOST.docker.internal.", netconf.HostName} {
		check(h, none, 3000, Allow, r.ID)
		check(h, netconf.HostServicesIP, 3000, Allow, r.ID)
		check(h, none, 3001, Deny, RuleHostServices)
		// Another address is not the host service.
		check(h, netip.MustParseAddr("1.2.3.4"), 3000, Deny, RuleHostServices)
		if !e.DNSAllowed("", h) {
			t.Errorf("%s does not resolve", h)
		}
	}
	check("kubernetes.docker.internal", none, 3000, Allow, RulePresetAllowAll)
	check("x.host.docker.internal", none, 3000, Allow, RulePresetAllowAll)

	// The same destination cannot have an allow and a deny rule.
	if _, err := e.AddRule(Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"host.sandpit.internal:3000"}}); !errors.Is(err, ErrConflict) {
		t.Errorf("a rule with the other name: %v", err)
	}
	// A wildcard never opens a host service.
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"**.docker.internal", "*.docker.internal:4000"}}); err != nil {
		t.Fatal(err)
	}
	check("host.docker.internal", none, 4000, Deny, RuleHostServices)

	_, err = e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"host.docker.internal"}})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "needs a port, for example host.docker.internal:8080") {
		t.Errorf("an allow rule with no port: %v", err)
	}
	// A deny rule with no port matches all ports.
	if _, err := e.AddRule(Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"gateway.docker.internal"}, ID: "no-host"}); err != nil {
		t.Fatal(err)
	}
	check(netconf.HostName, none, 3000, Deny, "no-host")
}

// TestHostAliasOldFile checks that a policy file of an earlier version, where
// the alias was a usual host name with no port, still loads, and that its
// rule opens nothing.
func TestHostAliasOldFile(t *testing.T) {
	e := newTestEngine(t, "default: deny-all\nrules:\n  - allow: network\n    hosts: [\"host.docker.internal\", \"ok.example\"]\n", Options{})
	for _, h := range []string{"host.docker.internal", netconf.HostName} {
		if d := e.Decide(context.Background(), Request{Host: h, Port: 80}); d.Action != Deny {
			t.Errorf("%s: %+v", h, d)
		}
	}
	if d := e.Decide(context.Background(), Request{Host: "ok.example", Port: 80}); d.Action != Allow {
		t.Errorf("ok.example: %+v", d)
	}
}

// TestHostAliasKit checks that a kit rule with an alias opens no host
// service.
func TestHostAliasKit(t *testing.T) {
	e := newTestEngine(t, "default: allow-all\n", Options{})
	if err := e.SetKitRules("box", nil, []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"host.docker.internal:3000", "host.docker.internal"}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.SetKitPhase("box", KitPhaseRuntime); err != nil {
		t.Fatal(err)
	}
	if d := e.Decide(context.Background(), Request{Sandbox: "box", Host: "host.docker.internal", Port: 3000}); d.Action != Deny || d.RuleID != RuleHostServices {
		t.Errorf("%+v", d)
	}
}
