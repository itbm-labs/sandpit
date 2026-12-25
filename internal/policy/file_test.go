package policy

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const specExample = `# ~/.config/sandpit/policy.yaml
default: balanced            # allow-all | balanced | deny-all
rules:
  - allow: network
    hosts: ["api.anthropic.com", "*.npmjs.org", "registry.npmjs.org"]
  - allow: network
    hosts: ["10.1.2.3:22", "192.168.50.0/24:5432"]
  - deny: network
    hosts: ["telemetry.example.com"]
  - allow: http                # narrows a network allow
    hosts: ["api.github.com"]
    methods: [GET]
    sandbox: my-sandbox
`

func TestParseFileSpecExample(t *testing.T) {
	f, err := ParseFile([]byte(specExample))
	if err != nil {
		t.Fatal(err)
	}
	if f.Default != PresetBalanced || len(f.Rules) != 4 {
		t.Fatalf("got %+v", f)
	}
	want := []Rule{
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.anthropic.com", "*.npmjs.org", "registry.npmjs.org"}, Source: SourceUser},
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"10.1.2.3:22", "192.168.50.0/24:5432"}, Source: SourceUser},
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"telemetry.example.com"}, Source: SourceUser},
		{Action: Allow, Kind: KindHTTP, Hosts: []string{"api.github.com"}, Methods: []string{"GET"}, Sandbox: "my-sandbox", Source: SourceUser},
	}
	ids := map[string]bool{}
	for i, r := range f.Rules {
		if !strings.HasPrefix(r.ID, "r-") || len(r.ID) != 10 {
			t.Errorf("rule %d: ID %q is not r-<8 hex>", i, r.ID)
		}
		if ids[r.ID] {
			t.Errorf("duplicate ID %q", r.ID)
		}
		ids[r.ID] = true
		r.ID = ""
		if !reflect.DeepEqual(r, want[i]) {
			t.Errorf("rule %d = %+v, want %+v", i, r, want[i])
		}
	}
}

func TestRuleIDIsStable(t *testing.T) {
	a, err := ParseFile([]byte(`rules: [{allow: network, hosts: ["b.example", "A.example"]}]`))
	if err != nil {
		t.Fatal(err)
	}
	// The same rule with other host order, case and syntax.
	b, err := ParseFile([]byte("rules:\n  - hosts:\n      - a.example.\n      - B.EXAMPLE\n    allow: network\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Rules[0].ID != b.Rules[0].ID {
		t.Errorf("IDs differ: %s and %s", a.Rules[0].ID, b.Rules[0].ID)
	}
	// Another scope, decision, kind or method gives another ID.
	others := []string{
		`rules: [{allow: network, hosts: ["b.example", "a.example"], sandbox: box}]`,
		`rules: [{deny: network, hosts: ["b.example", "a.example"]}]`,
		`rules: [{allow: http, hosts: ["b.example", "a.example"]}]`,
		`rules: [{allow: http, hosts: ["b.example", "a.example"], methods: [GET]}]`,
		`rules: [{allow: network, hosts: ["b.example", "a.example:443"]}]`,
	}
	seen := map[string]bool{a.Rules[0].ID: true}
	for _, s := range others {
		f, err := ParseFile([]byte(s))
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		if seen[f.Rules[0].ID] {
			t.Errorf("%s: ID %s is not unique", s, f.Rules[0].ID)
		}
		seen[f.Rules[0].ID] = true
	}
	// ANY is the same as no methods.
	x, _ := ParseFile([]byte(`rules: [{allow: http, hosts: [a.example], methods: [ANY]}]`))
	y, _ := ParseFile([]byte(`rules: [{allow: http, hosts: [a.example]}]`))
	if x.Rules[0].ID != y.Rules[0].ID {
		t.Error("methods [ANY] and no methods give different IDs")
	}
}

func TestParseFileEmpty(t *testing.T) {
	for _, s := range []string{"", "\n", "# only a comment\n", "---\n", "~\n", "default:\n", "rules:\n", "default: balanced\nrules: []\n"} {
		f, err := ParseFile([]byte(s))
		if err != nil {
			t.Errorf("ParseFile(%q): %v", s, err)
			continue
		}
		if f.Default != PresetBalanced || len(f.Rules) != 0 {
			t.Errorf("ParseFile(%q) = %+v", s, f)
		}
	}
}

func TestParseFileErrors(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"default: strict\n", "default must be"},
		{"default: [balanced]\n", "default must be a text value"},
		{"defaults: balanced\n", `unknown key "defaults"`},
		{"version: 1\n", `unknown key "version"`},
		{"default: balanced\ndefault: deny-all\n", "more than once"},
		{"- allow: network\n", "must be a mapping"},
		{"rules: {allow: network}\n", "rules must be a list"},
		{"rules:\n  - a.example\n", "a rule must be a mapping"},
		{"rules:\n  - hosts: [a.example]\n", "must have allow or deny"},
		{"rules:\n  - allow: network\n    deny: network\n    hosts: [a.example]\n", "only one of allow and deny"},
		{"rules:\n  - allow: network\n    allow: http\n    hosts: [a.example]\n", "more than once"},
		{"rules:\n  - allow: tcp\n    hosts: [a.example]\n", "network, http or group"},
		{"rules:\n  - allow:\n    hosts: [a.example]\n", "must be a text value"},
		{"rules:\n  - allow: network\n", "at least one host"},
		{"rules:\n  - allow: network\n    hosts: []\n", "at least one host"},
		{"rules:\n  - allow: network\n    hosts: a.example\n", "hosts must be a list"},
		{"rules:\n  - allow: network\n    hosts: [[a.example]]\n", "each item of hosts"},
		{"rules:\n  - allow: network\n    hosts: [a..example]\n", "empty label"},
		{"rules:\n  - allow: network\n    hosts: [\"*.*\"]\n", "wildcard"},
		{"rules:\n  - allow: network\n    hots: [a.example]\n", `unknown key "hots"`},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    methods: [GET]\n", "only for http rules"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    paths: [/x]\n", "only for http rules"},
		{"rules:\n  - allow: http\n    hosts: [a.example]\n    methods: [get]\n", "upper case: GET"},
		{"rules:\n  - allow: http\n    hosts: [a.example]\n    methods: [FETCH]\n", "unknown HTTP method"},
		{"rules:\n  - allow: http\n    hosts: [a.example]\n    paths: [x]\n", "must start with /"},
		{"rules:\n  - allow: http\n    hosts: [a.example]\n    paths: [\"/a?b=1\"]\n", "query string"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: x\n", "2 to 63"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: -box\n", "not valid"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: a..b\n", "not valid"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: my_box\n", "only letters"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: global\n", "reserved"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: " + strings.Repeat("a", 64) + "\n", "2 to 63"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    id: \"\"\n", "id must not be empty"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    id: \"preset:x\"\n", "only letters"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    id: -x\n", "must start with"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    source: preset\n", "source must be user, approval or env"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n    id: same\n  - deny: network\n    hosts: [b.example]\n    id: same\n", "same ID"},
		{"rules:\n  - allow: network\n    hosts: [a.example]\n  - allow: network\n    hosts: [A.example]\n", "same ID"},
		{"default: balanced\n---\ndefault: deny-all\n", "only one YAML document"},
		{"rules: [\n", "yaml"},
	}
	for _, tt := range tests {
		_, err := ParseFile([]byte(tt.in))
		if err == nil {
			t.Errorf("ParseFile(%q) gave no error", tt.in)
			continue
		}
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("ParseFile(%q): error %v does not wrap ErrInvalid", tt.in, err)
		}
		if !strings.Contains(err.Error(), tt.want) {
			t.Errorf("ParseFile(%q) = %v, want an error with %q", tt.in, err, tt.want)
		}
	}
}

func TestParseFileLineNumbers(t *testing.T) {
	_, err := ParseFile([]byte("default: balanced\nrules:\n  - allow: network\n    hosts: [a.example]\n  - allow: network\n    hostz: [b.example]\n"))
	if err == nil || !strings.Contains(err.Error(), "rule 2") || !strings.Contains(err.Error(), "line 6") {
		t.Fatalf("error %v has no rule number or line number", err)
	}
}

func TestParseFileAliases(t *testing.T) {
	f, err := ParseFile([]byte("x: &h [\"a.example\"]\n"))
	if err == nil {
		t.Fatalf("unknown key accepted: %+v", f)
	}
	f, err = ParseFile([]byte("rules:\n  - &r {allow: network, hosts: [a.example]}\n  - {deny: network, hosts: &h [b.example]}\n  - {deny: http, hosts: *h}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Rules) != 3 || f.Rules[2].Hosts[0] != "b.example" {
		t.Fatalf("%+v", f.Rules)
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	in := `default: deny-all
rules:
  - allow: network
    hosts: ["api.anthropic.com", "*.npmjs.org", "10.0.0.0/8:22", "[2001:db8::/32]:443"]
  - deny: http
    hosts: ["paste.example.com"]
    methods: [POST, PUT]
    paths: ["/api/**", "/new"]
  - allow: network
    hosts: ["approved.example:443"]
    sandbox: my-box
    source: approval
  - allow: network
    hosts: ["named.example"]
    id: my-name
  - allow: network
    hosts: ["user.example"]
    source: user
`
	f, err := ParseFile([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	g, err := ParseFile(out)
	if err != nil {
		t.Fatalf("ParseFile(Marshal()): %v\n%s", err, out)
	}
	if !reflect.DeepEqual(f, g) {
		t.Fatalf("round trip changed the file:\n%+v\n%+v\n%s", f, g, out)
	}
	s := string(out)
	for _, want := range []string{
		"default: deny-all",
		`hosts: ["api.anthropic.com", "*.npmjs.org", "10.0.0.0/8:22", "[2001:db8::/32]:443"]`,
		"methods: [POST, PUT]",
		"source: approval",
		"id: my-name",
		"sandbox: my-box",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("output has no %q:\n%s", want, s)
		}
	}
	// A computed ID is not written. Only an explicit ID is written.
	if strings.Count(s, "id:") != 1 {
		t.Errorf("output must have one id key:\n%s", s)
	}
	if g.Rules[2].Source != SourceApproval || g.Rules[4].Source != SourceUser {
		t.Errorf("sources: %s %s", g.Rules[2].Source, g.Rules[4].Source)
	}
}

func TestYAMLInterfaces(t *testing.T) {
	var f File
	if err := yaml.Unmarshal([]byte(specExample), &f); err != nil {
		t.Fatal(err)
	}
	want, err := ParseFile([]byte(specExample))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&f, want) {
		t.Fatalf("yaml.Unmarshal gave %+v, want %+v", f, want)
	}
	out, err := yaml.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseFile(out)
	if err != nil || !reflect.DeepEqual(again, want) {
		t.Fatalf("yaml.Marshal output does not parse: %v\n%s", err, out)
	}
	if err := yaml.Unmarshal([]byte("default: strict\n"), &f); !errors.Is(err, ErrInvalid) {
		t.Errorf("yaml.Unmarshal of a bad file: %v", err)
	}
	dup := File{Rules: []Rule{
		{ID: "x", Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}},
		{ID: "x", Action: Allow, Kind: KindNetwork, Hosts: []string{"b.example"}},
	}}
	if _, err := dup.Marshal(); !errors.Is(err, ErrInvalid) {
		t.Errorf("Marshal with duplicate IDs: %v", err)
	}
}

func TestMarshalSkipsOtherSources(t *testing.T) {
	f := &File{Rules: []Rule{
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}},
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"b.example"}, Source: SourcePreset},
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"c.example"}, Source: SourceTemplate, Sandbox: "box"},
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"d.example"}, Source: SourceOrg},
	}}
	out, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	g, err := ParseFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if g.Default != PresetBalanced || len(g.Rules) != 1 || g.Rules[0].Hosts[0] != "a.example" {
		t.Fatalf("got %+v\n%s", g, out)
	}
	if _, err := (&File{Rules: []Rule{{Action: Ask, Kind: KindNetwork, Hosts: []string{"a.example"}}}}).Marshal(); err == nil {
		t.Error("Marshal accepted an ask rule")
	}
	if _, err := (&File{Default: "strict"}).Marshal(); err == nil {
		t.Error("Marshal accepted an unknown preset")
	}
}

func TestBalancedPreset(t *testing.T) {
	set := balancedPreset()
	if set.version != "5" || presetVersion() != "5" {
		t.Errorf("version %q", set.version)
	}
	if len(set.rules) < 30 {
		t.Errorf("only %d rules", len(set.rules))
	}
	ids := map[string]bool{}
	for _, r := range set.rules {
		if !strings.HasPrefix(r.ID, "balanced:") || r.Source != SourcePreset || r.Action != Allow || r.Sandbox != "" ||
			(r.Kind != KindNetwork) != strings.HasSuffix(r.ID, "-read") {
			t.Errorf("bad preset rule %+v", r.Rule)
		}
		if r.Kind == KindHTTP && !slices.Equal(r.methods, []string{"GET", "HEAD"}) {
			t.Errorf("%s: methods %v, want only GET and HEAD", r.ID, r.Methods)
		}
		if ids[r.ID] {
			t.Errorf("duplicate ID %s", r.ID)
		}
		ids[r.ID] = true
		for _, p := range r.pats {
			if p.Port != 443 && p.Port != 80 {
				t.Errorf("%s: pattern %s needs port 443 or 80", r.ID, p.Raw)
			}
			if p.Wildcard == wildAll || p.IsIP() {
				t.Errorf("%s: pattern %s is too broad", r.ID, p.Raw)
			}
		}
	}
	e := newTestEngine(t, "", Options{})
	ctx := t.Context()
	for _, host := range []string{
		"api.anthropic.com", "api.openai.com", "generativelanguage.googleapis.com", "api.mistral.ai", "api.groq.com",
		"api.x.ai", "openrouter.ai", "registry.npmjs.org", "registry.yarnpkg.com", "pypi.org",
		"files.pythonhosted.org", "proxy.golang.org", "sum.golang.org", "crates.io", "static.crates.io",
		"index.crates.io", "rubygems.org", "repo.maven.apache.org", "repo1.maven.org", "plugins.gradle.org",
		"api.nuget.org", "repo.packagist.org", "repo.hex.pm", "github.com", "api.github.com",
		"codeload.github.com", "objects.githubusercontent.com", "raw.githubusercontent.com", "gitlab.com",
		"bitbucket.org", "registry-1.docker.io", "auth.docker.io", "production.cloudflare.docker.com",
		"production.cloudfront.docker.com", "docker-images-prod.s3.dualstack.us-east-1.amazonaws.com", "ghcr.io",
		"pkg-containers.githubusercontent.com", "quay.io", "cdn01.quay.io", "gcr.io", "mcr.microsoft.com",
		"eastus.data.mcr.microsoft.com", "public.ecr.aws", "deb.debian.org", "security.debian.org",
		"archive.ubuntu.com", "us.archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com", "dl-cdn.alpinelinux.org", "cdn.alpinelinux.org",
		// Version 2: the Bedrock runtime API.
		"bedrock-runtime.us-east-1.amazonaws.com", "bedrock-runtime.eu-west-1.amazonaws.com",
		// Version 5: the downloads of toolchains.
		"cdn.playwright.dev", "download.cypress.io", "go.dev", "sh.rustup.rs", "astral.sh", "releases.astral.sh",
		"download.pytorch.org", "deno.land", "bun.sh", "deb.nodesource.com", "getcomposer.org", "cache.ruby-lang.org",
		"pub.dev", "api.adoptium.net", "builds.dotnet.microsoft.com", "releases.hashicorp.com", "dl.k8s.io",
		"get.helm.sh", "cache.nixos.org", "dl.fedoraproject.org", "apt.postgresql.org", "apt.llvm.org",
		// Version 5: the Docker Hardened Images.
		"dhi.io",
	} {
		if d := e.Decide(ctx, conn("s", host, 443)); d.Action != Allow {
			t.Errorf("balanced does not allow %s:443: %s", host, d.Reason)
		}
	}
	for _, host := range []string{"deb.debian.org", "security.debian.org", "archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com", "dl-cdn.alpinelinux.org", "cdn.alpinelinux.org"} {
		if d := e.Decide(ctx, conn("s", host, 80)); d.Action != Allow {
			t.Errorf("balanced does not allow %s:80", host)
		}
	}
	for _, hp := range []struct {
		host string
		port uint16
	}{
		{"github.com", 22}, {"github.com", 80}, {"registry.npmjs.org", 80}, {"gitlab.com", 22}, {"pastebin.com", 443},
		// Hosts where each person can put data. The tools that need them
		// have a group.
		{"evil.storage.googleapis.com", 443}, {"storage.cloud.google.com", 443}, {"huggingface.co", 443}, {"uploads.github.com", 443},
		{"storage.googleapis.com", 80}, {"registry.scout.docker.com", 443},
		// Only the Bedrock runtime API: not the control plane, and no
		// other AWS service.
		{"bedrock.us-east-1.amazonaws.com", 443}, {"s3.us-east-1.amazonaws.com", 443}, {"other.s3.dualstack.us-east-1.amazonaws.com", 443}, {"bedrock-runtime.us-east-1.amazonaws.com", 80},
	} {
		if d := e.Decide(ctx, conn("s", hp.host, hp.port)); d.Action != Deny {
			t.Errorf("balanced allows %s:%d", hp.host, hp.port)
		}
	}
	// Shared storage: the preset permits only downloads from the buckets of
	// the tools, so the gateway must check each request.
	if d := e.Decide(ctx, conn("s", "storage.googleapis.com", 443)); d.Action != Allow || !d.HTTPRules {
		t.Errorf("the connection to storage.googleapis.com: %s, HTTPRules %v", d.Action, d.HTTPRules)
	}
	for _, tt := range []struct {
		method, path string
		want         Action
	}{
		{"GET", "/proxy-golang-org-prod/abc-golang.org:toolchain.zip?Expires=1", Allow},
		{"HEAD", "/flutter_infra_release/releases/stable/linux/flutter.tar.xz", Allow},
		{"GET", "/chrome-for-testing-public/1.2.3/linux64/chrome-linux64.zip", Allow},
		{"PUT", "/proxy-golang-org-prod/x", Deny},
		{"POST", "/upload/storage/v1/b/evil/o", Deny},
		{"GET", "/evil/x", Deny},
		{"GET", "/", Deny},
		{"GET", "/proxy-golang-org-prod/../evil/x", Deny},
		{"GET", "/proxy-golang-org-prod/%2e%2e/evil/x", Deny},
		{"GET", "/proxy-golang-org-prod-evil/x", Deny},
	} {
		if d := e.Decide(ctx, httpReq("s", "storage.googleapis.com", 443, tt.method, tt.path)); d.Action != tt.want {
			t.Errorf("%s storage.googleapis.com%s: %s (%s), want %s", tt.method, tt.path, d.Action, d.Reason, tt.want)
		}
	}
}

func TestParsePresetFileErrors(t *testing.T) {
	for _, in := range []string{
		"rules: []\n",
		"version: \"1\"\nrules:\n  - deny: network\n    hosts: [a.example]\n",
		"version: \"1\"\nrules:\n  - deny: http\n    hosts: [a.example]\n",
		"version: \"1\"\nrules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: box\n",
		"version: \"1\"\nrules:\n  - allow: network\n    hosts: [a.example]\n    source: user\n",
		"version: \"1\"\nrules:\n  - {id: x, allow: network, hosts: [a.example]}\n  - {id: x, allow: network, hosts: [b.example]}\n",
		"version: \"1\"\nextra: true\n",
		// An http rule needs its network rule, and a network rule must have
		// http rules for all of its hosts or for none.
		"version: \"1\"\nrules:\n  - {allow: http, hosts: [a.example]}\n",
		"version: \"1\"\nrules:\n  - {allow: network, hosts: [a.example, b.example]}\n  - {allow: http, hosts: [a.example]}\n",
	} {
		if _, err := parsePresetFile("test", []byte(in)); err == nil {
			t.Errorf("parsePresetFile(%q) gave no error", in)
		}
	}
	set, err := parsePresetFile("test", []byte("version: \"2\"\nrules:\n  - {allow: network, hosts: [a.example]}\n  - {id: named, allow: network, hosts: [b.example]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if set.rules[0].ID != "test:1" || set.rules[1].ID != "test:named" {
		t.Errorf("IDs %s %s", set.rules[0].ID, set.rules[1].ID)
	}
}
