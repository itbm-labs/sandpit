package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
