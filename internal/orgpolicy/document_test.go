package orgpolicy

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
)

func TestParseDocumentFull(t *testing.T) {
	d, err := ParseDocument([]byte(testDoc))
	if err != nil {
		t.Fatal(err)
	}
	m := d.Metadata
	if m.Name != "acme-eng" || m.Serial != 7 ||
		!m.Issued.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) ||
		!m.Expires.Equal(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("metadata %+v", m)
	}
	n := d.Network
	if n.Mode != ModeClosed || n.Preset != "" || n.MaxPreset != PresetBalanced || n.Approvals != SwitchOff {
		t.Errorf("network %+v", n)
	}
	wantRules := []Rule{
		{Action: "allow", Kind: "network", Hosts: []string{"api.anthropic.com", "*.npmjs.org"}},
		{ID: "no-paste", Action: "deny", Kind: "network", Hosts: []string{"*.pastebin.com"}},
		{Action: "allow", Kind: "http", Hosts: []string{"api.github.com"}, Methods: []string{"GET"}, Paths: []string{"/repos/**"}},
	}
	if fmt.Sprint(n.Rules) != fmt.Sprint(wantRules) {
		t.Errorf("rules %+v", n.Rules)
	}
	if len(n.DecisionHooks) != 2 || n.DecisionHooks[0].URL != "https://opa.acme.example/v1/sandpit" ||
		n.DecisionHooks[0].Timeout.D() != 5*time.Second || n.DecisionHooks[1].Exec != testHookExec {
		t.Errorf("hooks %+v", n.DecisionHooks)
	}
	s := d.Sandboxes
	if !slices.Equal(s.Backends, []string{"libkrun", "vz", "openvmm"}) || !slices.Equal(s.WorkspaceModes, []string{"direct", "review"}) ||
		s.SSHAgent != SwitchOff || s.BrowserShim != SwitchAllowed || s.Docker != SwitchAllowed || s.Plugins != SwitchOff ||
		s.Display != SwitchOff {
		t.Errorf("sandboxes %+v", s)
	}
	if !slices.Equal(d.Secrets.Helpers, []string{"vault", "1password"}) || d.Secrets.ImportEnv != SwitchOff {
		t.Errorf("secrets %+v", d.Secrets)
	}
	if !slices.Equal(d.Kits.Allowed, []string{"ghcr.io/acme/kits/**"}) ||
		!slices.Equal(d.Kits.DeniedCapabilities, []string{"docker-auth@1", "com.docker.sandbox/privileged"}) {
		t.Errorf("kits %+v", d.Kits)
	}
	if d.Mirror.HostCredentials != SwitchOff {
		t.Errorf("mirror %+v", d.Mirror)
	}
	if len(d.EventSinks) != 1 || d.EventSinks[0].Name != "acme-siem" || d.EventSinks[0].SyslogNetwork() != config.SyslogTLS ||
		d.EventSinks[0].RecordFormat() != config.SinkFormatOCSF {
		t.Errorf("sinks %+v", d.EventSinks)
	}
}

func TestParseDocumentDefaults(t *testing.T) {
	d, err := ParseDocument([]byte(minimalDoc))
	if err != nil {
		t.Fatal(err)
	}
	if d.Network.Mode != ModeClosed || d.Network.Approvals != SwitchAllowed || d.Network.Preset != "" || d.Network.MaxPreset != "" {
		t.Errorf("network %+v", d.Network)
	}
	for name, s := range map[string]Switch{
		"ssh_agent": d.Sandboxes.SSHAgent, "browser_shim": d.Sandboxes.BrowserShim, "docker": d.Sandboxes.Docker,
		"plugins": d.Sandboxes.Plugins, "display": d.Sandboxes.Display, "import_env": d.Secrets.ImportEnv, "host_credentials": d.Mirror.HostCredentials,
	} {
		if s != SwitchAllowed {
			t.Errorf("%s = %q", name, s)
		}
	}
	if d.Network.Rules != nil || d.Sandboxes.Backends != nil || d.Kits.Allowed != nil || d.EventSinks != nil {
		t.Errorf("lists: %+v", d)
	}
	// An empty list is the same as no list.
	d2, err := ParseDocument([]byte(minimalDoc + "sandboxes: {backends: []}\nkits: {allowed: []}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if d2.Sandboxes.Backends != nil || d2.Kits.Allowed != nil {
		t.Errorf("empty lists: %+v", d2)
	}
}

func TestParseDocumentErrors(t *testing.T) {
	// The path of a jsonl sink must be absolute on this system.
	absA := "/a"
	if runtime.GOOS == "windows" {
		absA = "C:/a"
	}
	replace := func(old, new string) string {
		if !strings.Contains(minimalDoc, old) {
			panic(old)
		}
		return strings.Replace(minimalDoc, old, new, 1)
	}
	many := func(n int, item string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, item, i)
		}
		return b.String()
	}
	cases := []struct {
		name, doc, want string
	}{
		{"empty", "", "is empty"},
		{"comment only", "# nothing\n", "is empty"},
		{"two documents", minimalDoc + "---\n" + minimalDoc, "only one YAML document"},
		{"not a mapping", "- a\n", "not valid"},
		{"unknown key", minimalDoc + "extra: 1\n", "unknown key extra"},
		{"unknown nested key", minimalDoc + "network: {modus: open}\n", "unknown key modus"},
		{"rule with a sandbox", minimalDoc + "network:\n  rules:\n    - allow: network\n      hosts: [a.com]\n      sandbox: box\n", "unknown key sandbox"},
		{"rule with a source", minimalDoc + "network:\n  rules:\n    - allow: network\n      hosts: [a.com]\n      source: user\n", "unknown key source"},
		{"duplicate key", minimalDoc + "kits: {}\nkits: {}\n", "already defined"},
		{"bad utf-8", minimalDoc + "# \xff\n", "not valid UTF-8"},
		{"too large", minimalDoc + "#" + strings.Repeat("x", MaxDocument), "more than"},
		{"api version", replace("sandpit.dev/v1", "sandpit.dev/v2"), "apiVersion must be sandpit.dev/v1"},
		{"kind", replace("kind: OrgPolicy", "kind: Policy"), "kind must be OrgPolicy"},
		{"no name", replace("name: small", "name: \"\""), "metadata.name"},
		{"upper case name", replace("name: small", "name: Small"), "metadata.name"},
		{"long name", replace("name: small", "name: "+strings.Repeat("a", 65)), "metadata.name"},
		{"serial 0", replace("serial: 1", "serial: 0"), "metadata.serial"},
		{"negative serial", replace("serial: 1", "serial: -3"), "metadata.serial"},
		{"serial text", replace("serial: 1", "serial: seven"), "not valid"},
		{"no issued", replace("  issued: 2026-12-01T00:00:00Z\n", ""), "metadata.issued is missing"},
		{"no expires", replace("  expires: 2027-03-01T00:00:00Z\n", ""), "metadata.expires is missing"},
		{"date only", replace("2026-12-01T00:00:00Z", "2026-12-01"), "RFC 3339"},
		{"no time zone", replace("2026-12-01T00:00:00Z", "2026-12-01T00:00:00"), "RFC 3339"},
		{"expires before issued", replace("2027-03-01T00:00:00Z", "2026-11-01T00:00:00Z"), "must be after"},
		{"expires equals issued", replace("2027-03-01T00:00:00Z", "2026-12-01T00:00:00Z"), "must be after"},
		{"validity too long", replace("2027-03-01T00:00:00Z", "2028-01-05T00:00:01Z"), "at most 400 days"},
		{"bad mode", minimalDoc + "network: {mode: half}\n", "network.mode must be closed or open"},
		{"bad preset", minimalDoc + "network: {preset: wide}\n", "network.preset must be"},
		{"bad max preset", minimalDoc + "network: {max_preset: wide}\n", "network.max_preset must be"},
		{"preset wider than max", minimalDoc + "network: {preset: allow-all, max_preset: balanced}\n", "allows more than"},
		{"bad switch", minimalDoc + "network: {approvals: maybe}\n", "network.approvals must be allowed or off"},
		{"boolean switch", minimalDoc + "sandboxes: {docker: true}\n", "sandboxes.docker must be allowed or off"},
		{"bad mirror switch", minimalDoc + "mirror: {host_credentials: no}\n", "mirror.host_credentials must be allowed or off"},
		{"allow and deny", minimalDoc + "network: {rules: [{allow: network, deny: network, hosts: [a.com]}]}\n", "only one of allow and deny"},
		{"no decision", minimalDoc + "network: {rules: [{hosts: [a.com]}]}\n", "must have allow or deny"},
		{"bad kind", minimalDoc + "network: {rules: [{allow: dns, hosts: [a.com]}]}\n", "allow must be network or http"},
		{"no hosts", minimalDoc + "network: {rules: [{deny: network}]}\n", "at least one host"},
		{"empty host", minimalDoc + "network: {rules: [{deny: network, hosts: [\"\"]}]}\n", "hosts[0]"},
		{"host with a space", minimalDoc + "network: {rules: [{deny: network, hosts: [\"a .com\"]}]}\n", "hosts[0]"},
		{"too many hosts", minimalDoc + "network: {rules: [{deny: network, hosts: [" + strings.TrimSuffix(many(257, "h%d.com,"), ",") + "]}]}\n", "at most 256 hosts"},
		{"network rule with methods", minimalDoc + "network: {rules: [{allow: network, hosts: [a.com], methods: [GET]}]}\n", "only for http rules"},
		{"lower case method", minimalDoc + "network: {rules: [{allow: http, hosts: [a.com], methods: [get]}]}\n", "unknown HTTP method"},
		{"path without a slash", minimalDoc + "network: {rules: [{allow: http, hosts: [a.com], paths: [repos]}]}\n", "paths[0] must start with /"},
		{"bad id", minimalDoc + "network: {rules: [{allow: network, id: -x, hosts: [a.com]}]}\n", "id must be"},
		{"long id", minimalDoc + "network: {rules: [{allow: network, id: " + strings.Repeat("a", 61) + ", hosts: [a.com]}]}\n", "id must be"},
		{"same id", minimalDoc + "network: {rules: [{allow: network, id: x, hosts: [a.com]}, {deny: network, id: x, hosts: [b.com]}]}\n", "same id"},
		{"too many rules", minimalDoc + "network:\n  rules:\n" + many(MaxRules+1, "    - {deny: network, hosts: [h%d.com]}\n"), "the limit is 1024"},
		{"too many hooks", minimalDoc + "network:\n  decision_hooks:\n" + many(MaxDecisionHooks+1, "    - {exec: /bin/hook%d}\n"), "the limit is 8"},
		{"hook with exec and url", minimalDoc + "network: {decision_hooks: [{exec: /bin/h, url: \"https://a.example\"}]}\n", "set exec or url"},
		{"hook with neither", minimalDoc + "network: {decision_hooks: [{timeout: 1s}]}\n", "set exec or url"},
		{"hook relative exec", minimalDoc + "network: {decision_hooks: [{exec: bin/h}]}\n", "absolute path"},
		{"hook plain http", minimalDoc + "network: {decision_hooks: [{url: \"http://opa.example/v1\"}]}\n", "loopback"},
		{"hook other scheme", minimalDoc + "network: {decision_hooks: [{url: \"ftp://opa.example/v1\"}]}\n", "must start with https://"},
		{"hook long timeout", minimalDoc + "network: {decision_hooks: [{exec: /bin/h, timeout: 2m}]}\n", "timeout must be"},
		{"hook bad timeout", minimalDoc + "network: {decision_hooks: [{exec: /bin/h, timeout: soon}]}\n", "bad duration"},
		{"same backend twice", minimalDoc + "sandboxes: {backends: [vz, vz]}\n", "also an earlier entry"},
		{"bad backend", minimalDoc + "sandboxes: {backends: [\"Bad Name\"]}\n", "sandboxes.backends[0] is not valid"},
		{"bad workspace mode", minimalDoc + "sandboxes: {workspace_modes: [copy]}\n", "the modes are direct, mountless, clone, review"},
		{"bad helper", minimalDoc + "secrets: {helpers: [\"-x\"]}\n", "secrets.helpers[0] is not valid"},
		{"too many helpers", minimalDoc + "secrets: {helpers: [" + strings.TrimSuffix(many(65, "h%d,"), ",") + "]}\n", "the limit is 64"},
		{"kit pattern with a space", minimalDoc + "kits: {allowed: [\"ghcr.io/a b\"]}\n", "kits.allowed[0]"},
		{"bad capability", minimalDoc + "kits: {denied_capabilities: [\"docker@\"]}\n", "kits.denied_capabilities[0] is not valid"},
		{"capability version text", minimalDoc + "kits: {denied_capabilities: [\"docker@v1\"]}\n", "kits.denied_capabilities[0] is not valid"},
		{"kits allowed is text", minimalDoc + "kits: {allowed: ghcr.io/acme}\n", "kits.allowed must be a list of kit reference patterns, true or false"},
		{"kits allowed is a mapping", minimalDoc + "kits: {allowed: {a: b}}\n", "kits.allowed must be a list"},
		{"kits allowed list of lists", minimalDoc + "kits: {allowed: [[a]]}\n", "not valid"},
		{"bad sink", minimalDoc + "event_sinks: [{name: s, type: carrier}]\n", "type must be jsonl"},
		{"same sink twice", minimalDoc + "event_sinks: [{name: s, type: jsonl, path: " + absA + "}, {name: s, type: jsonl, path: " + absA + "b}]\n", "the name \"s\" is also"},
		{"sink with an unknown key", minimalDoc + "event_sinks: [{name: s, type: jsonl, path: " + absA + ", colour: red}]\n", "unknown key colour"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, err := ParseDocument([]byte(c.doc))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("ParseDocument: %v, %+v; want an error with %q", err, d, c.want)
			}
		})
	}
}

// TestParseDocumentHookURLNotInError checks that an error about the URL
// of a decision hook does not show the URL, which can hold a token.
func TestParseDocumentHookURLNotInError(t *testing.T) {
	for _, u := range []string{"https://user:hunter2@opa.example/", "http://opa.example/?token=hunter2", "https://opa.example/#hunter2"} {
		_, err := ParseDocument([]byte(minimalDoc + "network: {decision_hooks: [{url: \"" + u + "\"}]}\n"))
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestParseDocumentSwitchWords(t *testing.T) {
	for in, want := range map[string]Switch{"allowed": SwitchAllowed, "on": SwitchAllowed, "off": SwitchOff, `""`: SwitchAllowed} {
		d, err := ParseDocument([]byte(minimalDoc + "network: {approvals: " + in + "}\n"))
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if d.Network.Approvals != want {
			t.Errorf("%s: %q", in, d.Network.Approvals)
		}
	}
}

func TestParseDocumentKitsAllowed(t *testing.T) {
	cases := []struct {
		in      string
		allowed []string
		denyAll bool
	}{
		{"true", nil, false},
		{"false", nil, true},
		{"[]", nil, false},
		{"null", nil, false},
		{"[\"ghcr.io/acme/**\"]", []string{"ghcr.io/acme/**"}, false},
	}
	for _, c := range cases {
		d, err := ParseDocument([]byte(minimalDoc + "kits: {allowed: " + c.in + "}\n"))
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if !slices.Equal(d.Kits.Allowed, c.allowed) || d.Kits.DenyAll != c.denyAll {
			t.Errorf("%s: kits %+v", c.in, d.Kits)
		}
		c2 := (&Bundle{Doc: *d}).Constraints()
		if got := c2.KitAllowed("ghcr.io/acme/node:1"); got == c.denyAll {
			t.Errorf("%s: KitAllowed = %v", c.in, got)
		}
		if c2.NoKits != c.denyAll {
			t.Errorf("%s: NoKits = %v", c.in, c2.NoKits)
		}
	}
}

func TestParseDocumentValidLimits(t *testing.T) {
	// The longest validity, a 60-character ID and the loopback hook URL
	// are valid.
	doc := strings.Replace(minimalDoc, "2027-03-01T00:00:00Z", "2028-01-05T00:00:00Z", 1) +
		"network:\n  mode: open\n  preset: deny-all\n  max_preset: balanced\n" +
		"  rules: [{allow: network, id: " + strings.Repeat("a", 60) + ", hosts: [a.com]}]\n" +
		"  decision_hooks: [{url: \"http://127.0.0.1:8181/v1\", timeout: 1m}, {url: \"http://localhost/x\"}]\n"
	d, err := ParseDocument([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if d.Network.Mode != ModeOpen || d.Network.Preset != PresetDenyAll {
		t.Errorf("network %+v", d.Network)
	}
}

func TestWiderPreset(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{PresetAllowAll, PresetBalanced, true},
		{PresetBalanced, PresetDenyAll, true},
		{PresetDenyAll, PresetBalanced, false},
		{PresetBalanced, PresetBalanced, false},
		{"", PresetBalanced, true},
		{PresetAllowAll, "", false},
	}
	for _, c := range cases {
		if got := WiderPreset(c.a, c.b); got != c.want {
			t.Errorf("WiderPreset(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestValidCapability(t *testing.T) {
	for s, want := range map[string]bool{
		"docker-auth":                      true,
		"docker-auth@1":                    true,
		"com.docker.sandbox/docker-auth@1": true,
		"example.com/team/gpu@12":          true,
		"":                                 false,
		"@1":                               false,
		"docker@":                          false,
		"docker@x":                         false,
		"/docker":                          false,
		"Docker":                           false,
		"a b":                              false,
		strings.Repeat("a", 129):           false,
	} {
		if got := validCapability(s); got != want {
			t.Errorf("validCapability(%q) = %v", s, got)
		}
	}
}

func TestParseDocumentSignatures(t *testing.T) {
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFUHglVyondunw9muuPx5iK6kAly94X72cNq2+pWEfSk"
	d, err := ParseDocument([]byte(minimalDoc + "signatures:\n  - images: [\"ghcr.io/acme/**\"]\n    keys: [\"" + key + "\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	c := (&Bundle{Doc: *d}).Constraints()
	if len(c.Signatures) != 1 || !slices.Equal(c.Signatures[0].Keys, []string{key}) || !slices.Equal(c.SignedImages(), []string{"ghcr.io/acme/**"}) {
		t.Errorf("signatures %+v", c.Signatures)
	}
	for _, bad := range []string{"[{images: [a/b]}]", "[{keys: [\"" + key + "\"]}]", "[{images: [a/b], keys: [x]}]", "[{images: [a/b], identities: [x]}]"} {
		if _, err := ParseDocument([]byte(minimalDoc + "signatures: " + bad + "\n")); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
