package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompileRuleEnvSource(t *testing.T) {
	base := Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"registry.npmjs.org"}, Sandbox: "web"}

	user, err := compileRule(base, "r-")
	if err != nil {
		t.Fatal(err)
	}
	// The ID of a user rule does not change: it is the hash of the
	// canonical text with no source line.
	sum := sha256.Sum256([]byte("allow network\nhosts: registry.npmjs.org\nmethods: \npaths: \nsandbox: web"))
	if want := "r-" + hex.EncodeToString(sum[:4]); user.ID != want || user.Source != SourceUser {
		t.Errorf("user rule ID %s, source %s; want %s, user", user.ID, user.Source, want)
	}

	env := base
	env.Source = SourceEnv
	c, err := compileRule(env, "r-")
	if err != nil {
		t.Fatal(err)
	}
	if c.Source != SourceEnv || !strings.HasPrefix(c.ID, "r-") || c.ID == user.ID || c.explicitID {
		t.Errorf("env rule %+v (explicit %v), want its own computed ID", c.Rule, c.explicitID)
	}
	if again, _ := compileRule(env, "r-"); again.ID != c.ID {
		t.Errorf("the env rule ID changed: %s, then %s", c.ID, again.ID)
	}

	// A rule of an environment file must have a sandbox.
	env.Sandbox = ""
	if _, err := compileRule(env, "r-"); err == nil || !strings.Contains(err.Error(), "a rule with the source env must have a sandbox") {
		t.Errorf("env rule with no sandbox: %v", err)
	}
	// An unknown source stays an error.
	other := base
	other.Source = "nosuch"
	if _, err := compileRule(other, "r-"); err == nil || !strings.Contains(err.Error(), `unknown rule source "nosuch"`) {
		t.Errorf("unknown source: %v", err)
	}
}

func TestEngineEnvRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.yaml")
	e, err := NewEngine(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// A global env rule is refused, and the file stays empty.
	_, err = e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"pkgs.example.org"}, Source: SourceEnv})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "must have a sandbox") {
		t.Fatalf("global env rule: %v", err)
	}
	if n := len(e.Rules("", false)); n != 0 {
		t.Fatalf("%d rules after a refused env rule", n)
	}

	env, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"pkgs.example.org"}, Sandbox: "web", Source: SourceEnv})
	if err != nil {
		t.Fatal(err)
	}
	if env.Source != SourceEnv || env.Sandbox != "web" {
		t.Fatalf("env rule %+v", env)
	}
	if d := e.Decide(ctx, conn("web", "pkgs.example.org", 443)); d.Action != Allow || d.RuleID != env.ID {
		t.Errorf("decision in the sandbox %+v, want allow by %s", d, env.ID)
	}
	if d := e.Decide(ctx, conn("other", "pkgs.example.org", 443)); d.RuleID == env.ID {
		t.Errorf("the env rule applies to another sandbox: %+v", d)
	}
	// The same rule again gives the same rule.
	if again, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"PKGS.example.org."}, Sandbox: "web", Source: SourceEnv}); err != nil || again.ID != env.ID {
		t.Errorf("env rule again: %+v, %v", again, err)
	}

	// The file keeps the source, and a new engine reads it.
	if got := fileSources(t, path); len(got) != 1 || got[0] != SourceEnv {
		t.Fatalf("the file has the rule sources %v, want [env]:\n%s", got, readFile(t, path))
	}
	e2, err := NewEngine(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if got := e2.Rules("web", false); len(got) != 1 || got[0].ID != env.ID || got[0].Source != SourceEnv {
		t.Fatalf("rules after a load: %+v", got)
	}

	// A user rule with the same text is another rule. A user rule wins
	// over an env rule, and an env rule wins over an approval rule, for
	// the same host in the same scope.
	user, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"pkgs.example.org"}, Sandbox: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if user.ID == env.ID || user.Source != SourceUser {
		t.Fatalf("user rule %+v has the ID of the env rule", user)
	}
	if d := e.Decide(ctx, conn("web", "pkgs.example.org", 443)); d.RuleID != user.ID {
		t.Errorf("decision %+v, want the user rule %s", d, user.ID)
	}
	if err := e.RemoveRule(user.ID); err != nil {
		t.Fatal(err)
	}
	appr, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"pkgs.example.org"}, Sandbox: "web", Source: SourceApproval})
	if err != nil {
		t.Fatal(err)
	}
	if d := e.Decide(ctx, conn("web", "pkgs.example.org", 443)); d.RuleID != env.ID {
		t.Errorf("decision %+v, want the env rule %s over the approval rule %s", d, env.ID, appr.ID)
	}

	// The opposite decision for the same hosts and scope is a conflict.
	_, err = e.AddRule(Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"pkgs.example.org"}, Sandbox: "web"})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("deny over an env allow: %v", err)
	}

	// Remove by ID, then by scope, then forget the sandbox.
	if err := e.RemoveRule(env.ID); err != nil {
		t.Fatal(err)
	}
	if got := fileSources(t, path); len(got) != 1 || got[0] != SourceApproval {
		t.Errorf("the file has the rule sources %v, want [approval]:\n%s", got, readFile(t, path))
	}
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindHTTP, Hosts: []string{"api.github.com"}, Methods: []string{"GET"}, Sandbox: "web", Source: SourceEnv}); err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveScope("web"); err != nil {
		t.Fatal(err)
	}
	if n := len(e.Rules("web", false)); n != 0 {
		t.Errorf("%d rules after RemoveScope", n)
	}
	if _, err := e.AddRule(Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"evil.example"}, Sandbox: "web", Source: SourceEnv}); err != nil {
		t.Fatal(err)
	}
	if err := e.ForgetSandbox("web"); err != nil {
		t.Fatal(err)
	}
	if n := len(e.Rules("web", false)); n != 0 {
		t.Errorf("%d rules after ForgetSandbox", n)
	}
}

// fileSources returns the source of each rule of a policy file.
func fileSources(t *testing.T, path string) []Source {
	t.Helper()
	f, err := ParseFile([]byte(readFile(t, path)))
	if err != nil {
		t.Fatal(err)
	}
	var out []Source
	for _, r := range f.Rules {
		out = append(out, r.Source)
	}
	return out
}

func TestParseFileEnvSource(t *testing.T) {
	f, err := ParseFile([]byte(`default: deny-all
rules:
  - allow: network
    hosts: ["registry.npmjs.org"]
    sandbox: web
    source: env
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Rules) != 1 || f.Rules[0].Source != SourceEnv || f.Rules[0].Sandbox != "web" {
		t.Fatalf("rules %+v", f.Rules)
	}
	// Marshal writes the source, and a parse gives the same rule.
	out, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	g, err := ParseFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Rules) != 1 || g.Rules[0].ID != f.Rules[0].ID || g.Rules[0].Source != SourceEnv {
		t.Fatalf("after a round trip %+v\n%s", g.Rules, out)
	}
	if strings.Contains(string(out), "id:") {
		t.Errorf("the computed ID of an env rule is written to the file:\n%s", out)
	}

	for name, tc := range map[string]struct{ data, want string }{
		"env with no sandbox": {"rules:\n  - allow: network\n    hosts: [a.example]\n    source: env\n", "line 2: a rule with the source env must have a sandbox"},
		"template source":     {"rules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: web\n    source: template\n", `source must be user, approval or env, not "template"`},
		"env with a sandbox":  {"rules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: web\n    source: env\n", ""},
	} {
		_, err := ParseFile([]byte(tc.data))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
}

// A kit rule needs a sandbox and a kit phase, and gets its own ID for each
// phase. Only a kit rule can have a kit phase. AddRule and the policy file
// cannot add a kit rule.
func TestCompileRuleKitSource(t *testing.T) {
	base := Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"registry.npmjs.org"}, Sandbox: "web"}
	user, err := compileRule(base, "r-")
	if err != nil {
		t.Fatal(err)
	}

	install := base
	install.Source = SourceKit
	install.KitPhase = KitPhaseInstall
	ci, err := compileRule(install, "k-")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("allow network\nhosts: registry.npmjs.org\nmethods: \npaths: \nsandbox: web\nsource: kit\nkit_phase: install"))
	if want := "k-" + hex.EncodeToString(sum[:4]); ci.ID != want || ci.Source != SourceKit || ci.KitPhase != KitPhaseInstall || ci.explicitID {
		t.Errorf("kit rule %+v (explicit %v), want ID %s", ci.Rule, ci.explicitID, want)
	}
	runtime := install
	runtime.KitPhase = KitPhaseRuntime
	cr, err := compileRule(runtime, "k-")
	if err != nil {
		t.Fatal(err)
	}
	if cr.ID == ci.ID || cr.ID == "k-"+strings.TrimPrefix(user.ID, "r-") {
		t.Errorf("the runtime rule has the ID %s of another rule", cr.ID)
	}

	for _, tc := range []struct {
		name string
		mod  func(r *Rule)
		want string
	}{
		{"kit rule with no sandbox", func(r *Rule) { r.Sandbox = "" }, "a rule with the source kit must have a sandbox"},
		{"kit rule with no phase", func(r *Rule) { r.KitPhase = KitPhaseNone }, "must have the kit phase install or runtime"},
		{"kit rule with an unknown phase", func(r *Rule) { r.KitPhase = 7 }, "must have the kit phase install or runtime"},
		{"user rule with a phase", func(r *Rule) { r.Source = SourceUser }, "only a rule with the source kit can have a kit phase"},
		{"env rule with a phase", func(r *Rule) { r.Source = SourceEnv }, "only a rule with the source kit can have a kit phase"},
		{"template rule with a phase", func(r *Rule) { r.Source = SourceTemplate }, "only a rule with the source kit can have a kit phase"},
	} {
		r := install
		tc.mod(&r)
		if _, err := compileRule(r, "k-"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", tc.name, err, tc.want)
		}
	}

	e, err := NewEngine(Options{Path: filepath.Join(t.TempDir(), "policy.yaml")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddRule(install); !errors.Is(err, ErrInvalid) {
		t.Errorf("AddRule of a kit rule: %v, want ErrInvalid", err)
	}
	if _, err := ParseFile([]byte("rules:\n  - allow: network\n    hosts: [a.example]\n    sandbox: web\n    source: kit\n")); err == nil {
		t.Error("ParseFile took a kit rule")
	}
}

// Rule.KitPhase goes in JSON as kit_phase with the name of the phase, and
// a rule with no kit phase has no kit_phase key.
func TestRuleKitPhaseJSON(t *testing.T) {
	for _, tc := range []struct {
		phase KitPhase
		want  string
	}{
		{KitPhaseNone, ""},
		{KitPhaseInstall, `"kit_phase":"install"`},
		{KitPhaseRuntime, `"kit_phase":"runtime"`},
	} {
		r := Rule{ID: "k-1", Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Sandbox: "web", Source: SourceKit, KitPhase: tc.phase}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case tc.want == "" && strings.Contains(string(b), "kit_phase"):
			t.Errorf("a rule with no kit phase has a kit_phase key: %s", b)
		case tc.want != "" && !strings.Contains(string(b), tc.want):
			t.Errorf("phase %v: %s does not have %s", tc.phase, b, tc.want)
		}
		var back Rule
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if back.KitPhase != tc.phase {
			t.Errorf("phase %v after a round trip: %v", tc.phase, back.KitPhase)
		}
	}
	var r Rule
	for _, bad := range []string{`{"kit_phase":"build"}`, `{"kit_phase":1}`, `{"kit_phase":"INSTALL"}`} {
		if err := json.Unmarshal([]byte(bad), &r); err == nil {
			t.Errorf("Unmarshal took %s", bad)
		}
	}
	if _, err := json.Marshal(Rule{KitPhase: 9}); err == nil {
		t.Error("Marshal took an unknown kit phase")
	}
	if KitPhaseInstall.String() != "install" || KitPhaseRuntime.String() != "runtime" || KitPhaseNone.String() != "" || KitPhase(9).String() != "KitPhase(9)" {
		t.Error("KitPhase.String gives the wrong names")
	}
}

// The new rule IDs, the kit source and ErrLocked keep the values that the
// API and the audit log show.
func TestNewRuleIDs(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{string(SourceKit), "kit"},
		{RuleDaemonAPI, "builtin:daemon-api"},
		{RuleOrgInvalid, "org:invalid"},
		{RuleOrgNotAllowed, "org:not-allowed"},
		{RuleOrgHTTPNotAllowed, "org:http-not-allowed"},
		{RuleKitDefaultDeny, "kit:default-deny"},
		{RuleKitHTTPOnly, "kit:http-only"},
		{RuleMCPToolDenied, "mcp:tool-denied"},
		{RuleMCPNotApproved, "mcp:not-approved"},
		{RuleCredentialRateLimit, "builtin:credential-rate-limit"},
		{RuleCredentialPlace, "builtin:credential-place"},
		{RuleCredentialHost, "builtin:credential-host"},
		{RuleUsageBudget, "builtin:usage-budget"},
		{ErrLocked.Error(), "locked by the organisation policy"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	if err := fmt.Errorf("change rule: %w", ErrLocked); !errors.Is(err, ErrLocked) {
		t.Error("a wrapped ErrLocked is not ErrLocked")
	}
}
