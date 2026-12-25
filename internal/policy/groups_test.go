package policy

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestGroupFile(t *testing.T) {
	groups := Groups()
	if len(groups) < 25 {
		t.Errorf("only %d groups", len(groups))
	}
	names := make([]string, 0, len(groups))
	for _, g := range groups {
		names = append(names, g.Name)
		if !strings.HasPrefix(g.Docs, "https://") {
			t.Errorf("%s: docs %q", g.Name, g.Docs)
		}
		for _, h := range g.Hosts {
			p, err := ParsePattern(h)
			if err != nil {
				t.Errorf("%s: %v", g.Name, err)
				continue
			}
			if p.Port != 443 && p.Port != 80 {
				t.Errorf("%s: %s needs port 443 or 80", g.Name, h)
			}
			// Shared storage: each person can have a bucket there.
			for _, shared := range []string{"storage.googleapis.com", "amazonaws.com", "blob.core.windows.net", "r2.cloudflarestorage.com", "digitaloceanspaces.com"} {
				if p.Host == shared || strings.HasSuffix(p.Host, "."+shared) {
					t.Errorf("%s: %s is a shared storage host; put it into downloads", g.Name, h)
				}
			}
		}
		for _, d := range g.Downloads {
			for _, p := range d.Paths {
				if strings.HasPrefix(d.Host, "storage.googleapis.com") && (p == "/**" || !strings.HasSuffix(p, "/**")) {
					t.Errorf("%s: %s needs the bucket in the path, not %s", g.Name, d.Host, p)
				}
			}
		}
	}
	if !slices.IsSorted(names) {
		t.Errorf("the groups are not in order: %v", names)
	}
	// A policy file can name these groups: never remove one of them.
	for _, n := range []string{
		"android", "bun", "cypress", "dart", "deno", "docs", "dotnet", "github-extra", "go", "huggingface", "java", "kubernetes",
		"linux-distros", "llvm", "nix", "nodesource", "opentofu", "php", "playwright", "postgresql", "prisma", "puppeteer",
		"python", "python-ml", "pytorch", "ruby", "rust", "terraform",
	} {
		if _, ok := GroupByName(n); !ok {
			t.Errorf("the group %s is missing", n)
		}
	}
}

func TestParseGroupFileErrors(t *testing.T) {
	const ok = "name: a, description: d, docs: 'https://a.example/'"
	for name, in := range map[string]string{
		"empty":            "groups: []\n",
		"unknown key":      "groups:\n  - {" + ok + ", hosts: [a.example], extra: 1}\n",
		"bad name":         "groups:\n  - {name: A B, description: d, docs: 'https://a.example/', hosts: [a.example]}\n",
		"no description":   "groups:\n  - {name: a, docs: 'https://a.example/', hosts: [a.example]}\n",
		"no docs":          "groups:\n  - {name: a, description: d, hosts: [a.example]}\n",
		"no hosts":         "groups:\n  - {" + ok + "}\n",
		"all hosts":        "groups:\n  - {" + ok + ", hosts: ['**']}\n",
		"address":          "groups:\n  - {" + ok + ", hosts: [1.2.3.4]}\n",
		"host twice":       "groups:\n  - {" + ok + ", hosts: [a.example, 'a.example:443']}\n",
		"name twice":       "groups:\n  - {" + ok + ", hosts: [a.example]}\n  - {" + ok + ", hosts: [b.example]}\n",
		"no paths":         "groups:\n  - {" + ok + ", downloads: [{host: a.example}]}\n",
		"bad path":         "groups:\n  - {" + ok + ", downloads: [{host: a.example, paths: [x]}]}\n",
		"unknown included": "groups:\n  - {" + ok + ", include: [b]}\n",
	} {
		if _, err := parseGroupFile([]byte(in)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

const groupPolicy = `default: deny-all
rules:
  - allow: group
    groups: [puppeteer, playwright]
    id: browsers
  - allow: group
    groups: [rust]
    sandbox: rusty
`

func TestDecideGroups(t *testing.T) {
	e := newTestEngine(t, groupPolicy, Options{})
	rust := e.Rules("rusty", false)[1]
	runDecideCases(t, e, []decideCase{
		{"host", conn("s", "cdn.playwright.dev", 443), Allow, "browsers", true, false},
		{"other port", conn("s", "cdn.playwright.dev", 80), Deny, RulePresetDefault, false, false},
		{"scope", conn("s", "static.crates.io", 443), Deny, RulePresetDefault, false, false},
		{"scope match", conn("rusty", "static.crates.io", 443), Allow, rust.ID, true, false},
		{"download connection", conn("s", "storage.googleapis.com", 443), Allow, "browsers", true, true},
		{"download", httpReq("s", "storage.googleapis.com", 443, "GET", "/chrome-for-testing-public/x.zip"), Allow, "browsers", true, true},
		{"upload", httpReq("s", "storage.googleapis.com", 443, "PUT", "/chrome-for-testing-public/x.zip"), Deny, RuleHTTPNarrowed, false, true},
		{"other bucket", httpReq("s", "storage.googleapis.com", 443, "GET", "/other/x.zip"), Deny, RuleHTTPNarrowed, false, true},
	})
	d := e.Decide(t.Context(), conn("s", "cdn.playwright.dev", 443))
	if d.Rule == nil || d.Rule.Kind != KindGroup || !slices.Equal(d.Rule.Groups, []string{"puppeteer", "playwright"}) {
		t.Errorf("the decision has the rule %+v, want the group rule", d.Rule)
	}
	if !strings.Contains(d.Reason, "group playwright") {
		t.Errorf("reason %q does not name the group", d.Reason)
	}
	if !e.DNSAllowed("s", "cdn.playwright.dev") || !e.DNSAllowed("s", "storage.googleapis.com") || e.DNSAllowed("s", "static.crates.io") {
		t.Error("the DNS filter does not follow the groups")
	}
	if !e.Intercept("s", "storage.googleapis.com", 443) || e.Intercept("s", "cdn.playwright.dev", 443) {
		t.Error("Intercept must be true only for the download host")
	}
	// The rules of the gateway have the hosts and the ID of the group rule.
	var hosts []string
	for _, r := range e.HostRules("s") {
		if r.Kind == KindGroup {
			t.Errorf("HostRules has the group rule %s", r.ID)
		}
		if r.ID == "browsers" && r.Bounded == (r.Hosts[0] == "storage.googleapis.com:443") {
			hosts = append(hosts, r.Hosts...)
		}
	}
	if !slices.Contains(hosts, "cdn.playwright.dev:443") || !slices.Contains(hosts, "storage.googleapis.com:443") {
		t.Errorf("HostRules gave the hosts %v", hosts)
	}
}

// A bounded rule must never narrow the access that another rule gives.
func TestBoundedRules(t *testing.T) {
	const host = "storage.googleapis.com"
	t.Run("user rule opens the host", func(t *testing.T) {
		e := newTestEngine(t, "rules:\n  - {allow: network, hosts: ['"+host+"'], id: mine}\n  - {allow: group, groups: [go]}\n", Options{})
		runDecideCases(t, e, []decideCase{
			{"connection", conn("s", host, 443), Allow, "mine", true, false},
			{"upload", httpReq("s", host, 443, "PUT", "/my-bucket/x"), Allow, "mine", true, false},
			{"download", httpReq("s", host, 443, "GET", "/proxy-golang-org-prod/x"), Allow, "mine", true, false},
		})
		if e.Intercept("s", host, 443) {
			t.Error("the gateway must not decrypt TLS for a host that the user opened")
		}
	})
	t.Run("user http rule adds requests", func(t *testing.T) {
		e := newTestEngine(t, "rules:\n  - {allow: http, hosts: ['"+host+"'], methods: [GET], paths: [/mine/**], id: mine}\n", Options{})
		runDecideCases(t, e, []decideCase{
			{"mine", httpReq("s", host, 443, "GET", "/mine/x"), Allow, "mine", true, true},
			{"preset", httpReq("s", host, 443, "GET", "/proxy-golang-org-prod/x"), Allow, "balanced:google-storage-read", false, true},
			{"other", httpReq("s", host, 443, "GET", "/other/x"), Deny, RuleHTTPNarrowed, false, true},
			{"upload", httpReq("s", host, 443, "PUT", "/mine/x"), Deny, RuleHTTPNarrowed, false, true},
		})
		// The addresses that the gateway dials do not change the decision.
		req := httpReq("s", host, 443, "GET", "/proxy-golang-org-prod/x")
		if d := e.DecideAddrs(req, []netip.Addr{ip("142.250.1.1")}, e.Decide(t.Context(), req)); d.Action != Allow || !d.HTTPRules {
			t.Errorf("DecideAddrs: %s %s, HTTPRules %v", d.Action, d.Reason, d.HTTPRules)
		}
	})
	t.Run("deny rule wins", func(t *testing.T) {
		e := newTestEngine(t, "rules:\n  - {deny: network, hosts: ['"+host+"'], id: no}\n  - {allow: group, groups: [go]}\n", Options{})
		runDecideCases(t, e, []decideCase{
			{"connection", conn("s", host, 443), Deny, "no", true, false},
			{"download", httpReq("s", host, 443, "GET", "/proxy-golang-org-prod/x"), Deny, "no", true, false},
		})
	})
	t.Run("address deny rule", func(t *testing.T) {
		e := newTestEngine(t, "rules:\n  - {deny: network, hosts: ['142.250.0.0/16'], id: no}\n", Options{})
		req := httpReq("s", host, 443, "GET", "/proxy-golang-org-prod/x")
		if d := e.DecideAddrs(req, []netip.Addr{ip("142.250.1.1")}, e.Decide(t.Context(), req)); d.Action != Deny || d.RuleID != "no" {
			t.Errorf("DecideAddrs: %s %s", d.Action, d.RuleID)
		}
	})
	t.Run("allow-all", func(t *testing.T) {
		e := newTestEngine(t, "default: allow-all\nrules:\n  - {allow: group, groups: [go]}\n", Options{})
		runDecideCases(t, e, []decideCase{
			{"connection", conn("s", host, 443), Allow, RulePresetAllowAll, false, false},
			{"upload", httpReq("s", host, 443, "PUT", "/x"), Allow, RulePresetAllowAll, false, false},
		})
	})
	t.Run("approvals", func(t *testing.T) {
		e := newTestEngine(t, "", Options{Approvals: func() bool { return true }})
		runDecideCases(t, e, []decideCase{
			{"connection", conn("s", host, 443), Allow, "balanced:google-storage", false, true},
			{"download", httpReq("s", host, 443, "GET", "/proxy-golang-org-prod/x"), Allow, "balanced:google-storage-read", false, true},
			{"other", httpReq("s", host, 443, "GET", "/other/x"), Ask, RulePresetDefault, false, false},
		})
	})
	t.Run("kits", func(t *testing.T) {
		e := newTestEngine(t, "rules:\n  - {allow: group, groups: [go], id: grp}\n", Options{})
		kit := []Rule{
			{Action: Allow, Kind: KindNetwork, Hosts: []string{host}},
			{Action: Allow, Kind: KindHTTP, Hosts: []string{host}, Methods: []string{"GET"}, Paths: []string{"/kit/**"}},
		}
		if err := e.SetKitRules("kitbox", nil, kit); err != nil {
			t.Fatal(err)
		}
		if err := e.SetKitPhase("kitbox", KitPhaseRuntime); err != nil {
			t.Fatal(err)
		}
		if d := e.Decide(t.Context(), httpReq("kitbox", host, 443, "GET", "/kit/x")); d.Action != Allow {
			t.Errorf("the kit rule: %s", d.Reason)
		}
		runDecideCases(t, e, []decideCase{
			{"group", httpReq("kitbox", host, 443, "GET", "/proxy-golang-org-prod/x"), Allow, "grp", true, true},
			{"other", httpReq("kitbox", host, 443, "GET", "/other/x"), Deny, RuleHTTPNarrowed, true, true},
			{"group host", conn("kitbox", "proxy.golang.org", 443), Allow, "grp", true, false},
		})
	})
}

// The default deny names the group that has the host.
func TestGroupHint(t *testing.T) {
	e := newTestEngine(t, "default: deny-all\n", Options{})
	for _, tt := range []struct {
		req  Request
		want string
	}{
		{conn("s", "cdn.playwright.dev", 443), "The group playwright has this host."},
		{conn("s", "download.pytorch.org", 443), "The groups pytorch and python-ml have this host."},
		{httpReq("s", "storage.googleapis.com", 443, "GET", "/chrome-for-testing-public/x"), "The group puppeteer has this host."},
	} {
		if d := e.Decide(t.Context(), tt.req); d.Action != Deny || !strings.Contains(d.Reason, tt.want) {
			t.Errorf("%s: %q, want %q", tt.req.Host, d.Reason, tt.want)
		}
	}
	for _, req := range []Request{
		conn("s", "example.com", 443),
		conn("s", "cdn.playwright.dev", 22),
		conn("s", "storage.googleapis.com", 443),
		httpReq("s", "storage.googleapis.com", 443, "GET", "/evil/x"),
	} {
		if d := e.Decide(t.Context(), req); d.Action != Deny || strings.Contains(d.Reason, "group") {
			t.Errorf("%s%s: %q names a group", req.Host, req.Path, d.Reason)
		}
	}
}

func TestEngineGroupRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.yaml")
	e, err := NewEngine(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.AddRule(Rule{Action: Allow, Kind: KindGroup, Groups: []string{"rust", "playwright"}, Sandbox: "box"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.ID, "r-") || !slices.Contains(r.Hosts, "sh.rustup.rs:443") || !slices.Contains(r.Hosts, "cdn.playwright.dev:443") {
		t.Errorf("rule %+v", r)
	}
	// The order of the names does not change the ID.
	again, err := e.AddRule(Rule{Action: Allow, Kind: KindGroup, Groups: []string{"playwright", "rust", "rust"}, Sandbox: "box"})
	if err != nil || again.ID != r.ID {
		t.Errorf("the same groups gave the rule %s (%v), want %s", again.ID, err, r.ID)
	}
	// The file has the names, and not the hosts.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "- allow: group\n    groups: [rust, playwright]\n    sandbox: box\n") || strings.Contains(string(data), "rustup") {
		t.Errorf("the policy file is\n%s", data)
	}
	reloaded, err := NewEngine(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Rules("box", false); len(got) != 1 || got[0].ID != r.ID {
		t.Errorf("rules after a reload: %+v", got)
	}
	if err := e.RemoveRule(r.ID); err != nil {
		t.Error(err)
	}
	if d := e.Decide(t.Context(), conn("box", "uploads.github.com", 443)); d.Action != Deny {
		t.Error("a removed group rule still allows a host")
	}

	for name, bad := range map[string]Rule{
		"deny":     {Action: Deny, Kind: KindGroup, Groups: []string{"rust"}},
		"no group": {Action: Allow, Kind: KindGroup},
		"unknown":  {Action: Allow, Kind: KindGroup, Groups: []string{"nope"}},
		"methods":  {Action: Allow, Kind: KindGroup, Groups: []string{"rust"}, Methods: []string{"GET"}},
		"network":  {Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Groups: []string{"rust"}},
	} {
		if _, err := e.AddRule(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindGroup, Groups: []string{"Playwright"}}); err == nil || !strings.Contains(err.Error(), "did you mean playwright?") {
		t.Errorf("no hint for a name in upper case: %v", err)
	}
	for wrong, right := range map[string]string{"playwrihgt": "playwright", "hugingface": "huggingface", "postgres": "postgresql", "pyton": "python"} {
		if err := CheckGroups([]string{wrong}); err == nil || !strings.Contains(err.Error(), "(did you mean "+right+"?)") {
			t.Errorf("%s: %v, want a hint for %s", wrong, err, right)
		}
	}
	if err := CheckGroups([]string{"xyzzy"}); err == nil || strings.Contains(err.Error(), "did you mean") {
		t.Errorf("a name that is like no group: %v", err)
	}
	// Only user, approval and env rules can have groups.
	if err := e.SetTemplateRules("box", []Rule{{Action: Allow, Kind: KindGroup, Groups: []string{"rust"}}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("template rule: %v", err)
	}
	if err := e.SetKitRules("box", nil, []Rule{{Action: Allow, Kind: KindGroup, Groups: []string{"rust"}}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("kit rule: %v", err)
	}
}

func TestParseFileGroupErrors(t *testing.T) {
	for in, want := range map[string]string{
		"rules:\n  - {deny: group, groups: [rust]}\n":                        "can only allow",
		"rules:\n  - {allow: group, groups: [nope]}\n":                       `no group "nope"`,
		"rules:\n  - {allow: group, groups: []}\n":                           "at least one group",
		"rules:\n  - {allow: group, groups: [rust], hosts: [a.example]}\n":   "not hosts",
		"rules:\n  - {allow: network, groups: [rust], hosts: [a.example]}\n": "only for group rules",
	} {
		if _, err := ParseFile([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseFile(%q) = %v, want %q", in, err, want)
		}
	}
}

// A group rule is refused only when the organisation policy blocks all of
// its hosts.
func TestGroupRulesAndOrg(t *testing.T) {
	e := newTestEngine(t, "", Options{})
	e.SetOrg(&Org{State: OrgActive, Mode: OrgModeOpen, Rules: []Rule{
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"*.nodesource.com", "crates.io"}},
	}})
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindGroup, Groups: []string{"nodesource"}}); !errors.Is(err, ErrLocked) {
		t.Errorf("nodesource: %v, want ErrLocked", err)
	}
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindGroup, Groups: []string{"rust"}}); err != nil {
		t.Errorf("rust: %v", err)
	}
	if d := e.Decide(t.Context(), conn("s", "crates.io", 443)); d.Action != Deny {
		t.Error("the group rule wins over the organisation policy")
	}
}

// TestNetworkPolicyDoc compares the tables of docs/network-policy.md with
// the preset and the groups.
func TestNetworkPolicyDoc(t *testing.T) {
	b, err := os.ReadFile("../../docs/network-policy.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	last := 0
	for _, m := range regexp.MustCompile("(?m)^\\| `([0-9]+)` \\|").FindAllStringSubmatch(doc, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		if n != last+1 {
			t.Errorf("version %d comes after version %d in the version table", n, last)
		}
		last = n
	}
	if want := presetVersion(); strconv.Itoa(last) != want {
		t.Errorf("the version table ends with version %d, and the preset has version %s", last, want)
	}

	_, section, ok := strings.Cut(doc, "\n## Groups of hosts\n")
	section, _, end := strings.Cut(section, "\n## ")
	if !ok || !end {
		t.Fatal("the page has no section about groups")
	}
	var names []string
	for _, line := range strings.Split(section, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 3 || !strings.HasPrefix(line, "| `") {
			continue
		}
		for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(cells[1], -1) {
			names = append(names, m[1])
		}
	}
	var want []string
	for _, g := range Groups() {
		want = append(want, g.Name)
	}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("the table of groups has %v, want %v", names, want)
	}
}
