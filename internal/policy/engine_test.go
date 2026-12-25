package policy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/hosttest"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEngineAddRule(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "policy.yaml")
	e, err := NewEngine(Options{Path: path, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"api.stripe.com"}, Sandbox: "claude-my-app"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.ID, "r-") || r.Source != SourceUser || !r.CreatedAt.Equal(now) {
		t.Fatalf("rule %+v", r)
	}
	hosttest.CheckMode(t, path, 0o600)
	// The ID in the file is the same after a parse.
	f, err := ParseFile([]byte(readFile(t, path)))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Rules) != 1 || f.Rules[0].ID != r.ID || f.Rules[0].Sandbox != "claude-my-app" {
		t.Fatalf("file rules %+v", f.Rules)
	}
	if d := e.Decide(context.Background(), conn("claude-my-app", "api.stripe.com", 443)); d.Action != Allow || d.RuleID != r.ID {
		t.Fatalf("decision %+v", d)
	}

	// The same rule again gives the same rule, and the file has one rule.
	r2, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"API.stripe.com."}, Sandbox: "claude-my-app"})
	if err != nil || r2.ID != r.ID {
		t.Fatalf("second add: %+v, %v", r2, err)
	}
	if n := len(e.Rules("", false)); n != 1 {
		t.Fatalf("%d rules, want 1", n)
	}

	// A new engine reads the file.
	e2, err := NewEngine(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if got := e2.Rules("claude-my-app", false); len(got) != 1 || got[0].ID != r.ID {
		t.Fatalf("rules after load %+v", got)
	}

	// Approval rules keep their source in the file.
	a, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"approved.example:443"}, Source: SourceApproval})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, path), "source: approval") {
		t.Errorf("file has no approval marker:\n%s", readFile(t, path))
	}
	if err := e2.Reload(); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, x := range e2.Rules("", false) {
		if x.ID == a.ID {
			found = x.Source == SourceApproval
		}
	}
	if !found {
		t.Error("the approval rule lost its source")
	}
}

func TestEngineAddRuleErrors(t *testing.T) {
	e := newTestEngine(t, "", Options{})
	tests := []struct {
		r    Rule
		want error
	}{
		{Rule{Action: Ask, Kind: KindNetwork, Hosts: []string{"a.example"}}, ErrInvalid},
		{Rule{Action: Allow, Kind: "tcp", Hosts: []string{"a.example"}}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"*.*"}}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Sandbox: "-"}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Methods: []string{"GET"}}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindHTTP, Hosts: []string{"a.example"}, Methods: []string{"get"}}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindHTTP, Hosts: []string{"a.example"}, Paths: []string{"x"}}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Source: SourcePreset}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Source: SourceTemplate}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Source: SourceOrg}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, Locked: true}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}, ID: "builtin:x"}, ErrInvalid},
		{Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"host.sandpit.internal"}}, ErrInvalid},
	}
	for _, tt := range tests {
		if _, err := e.AddRule(tt.r); !errors.Is(err, tt.want) {
			t.Errorf("AddRule(%+v) = %v, want %v", tt.r, err, tt.want)
		}
	}
	if n := len(e.Rules("", false)); n != 0 {
		t.Errorf("%d rules after failed adds", n)
	}
}

func TestEngineConflicts(t *testing.T) {
	e := newTestEngine(t, "", Options{})
	allow := Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"x.example", "y.example"}}
	first, err := e.AddRule(allow)
	if err != nil {
		t.Fatal(err)
	}
	deny := Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"Y.example", "x.example."}}
	_, err = e.AddRule(deny)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("opposite rule: %v, want ErrConflict", err)
	}
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.ID != first.ID {
		t.Errorf("the conflict names the rule %+v, want %s", ce, first.ID)
	}
	if !strings.Contains(err.Error(), "remove that rule first") || !strings.Contains(err.Error(), "allows network") {
		t.Errorf("message %q", err)
	}
	// Another scope, another kind or other hosts do not conflict.
	for _, r := range []Rule{
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"x.example", "y.example"}, Sandbox: "box"},
		{Action: Deny, Kind: KindHTTP, Hosts: []string{"x.example", "y.example"}, Methods: []string{"POST"}},
		{Action: Deny, Kind: KindNetwork, Hosts: []string{"x.example"}},
	} {
		if _, err := e.AddRule(r); err != nil {
			t.Errorf("AddRule(%+v): %v", r, err)
		}
	}
	// An explicit ID that another rule has.
	if _, err := e.AddRule(Rule{ID: "mine", Action: Allow, Kind: KindNetwork, Hosts: []string{"m.example"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddRule(Rule{ID: "mine", Action: Allow, Kind: KindNetwork, Hosts: []string{"n.example"}}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate ID: %v", err)
	}
	// After the old rule is removed, the opposite rule is accepted.
	id := e.Rules("", false)[0].ID
	if err := e.RemoveRule(id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddRule(deny); err != nil {
		t.Errorf("after remove: %v", err)
	}
}

func TestEngineRemove(t *testing.T) {
	e := newTestEngine(t, `rules:
  - {allow: network, hosts: [g1.example], id: g1}
  - {allow: network, hosts: [g2.example], id: g2, source: approval}
  - {allow: network, hosts: [s1.example], id: s1, sandbox: box}
  - {allow: network, hosts: [s2.example], id: s2, sandbox: box, source: approval}
  - {allow: network, hosts: [o1.example], id: o1, sandbox: other}
`, Options{})
	if err := e.SetTemplateRules("box", []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"t.example"}}}); err != nil {
		t.Fatal(err)
	}
	ids := func(sandbox string) string {
		var out []string
		for _, r := range e.Rules(sandbox, false) {
			out = append(out, r.ID)
		}
		return strings.Join(out, ",")
	}
	all := ids("")
	if !strings.HasPrefix(all, "g1,g2,s1,s2,o1,t-") {
		t.Fatalf("rules %s", all)
	}
	if got := ids("other"); got != "g1,g2,o1" {
		t.Errorf("rules of other: %s", got)
	}

	if err := e.RemoveRule("nope"); !errors.Is(err, ErrRuleNotFound) {
		t.Errorf("unknown rule: %v", err)
	}
	if err := e.RemoveRule("balanced:npm"); err == nil || errors.Is(err, ErrRuleNotFound) {
		t.Errorf("preset rule: %v", err)
	}
	if err := e.RemoveRule("g2"); err != nil {
		t.Fatal(err)
	}
	// A template rule comes back at the next daemon start, so the engine
	// refuses to remove it (review finding: the removal did not last).
	tmpl := e.Rules("box", false)[len(e.Rules("box", false))-1].ID
	if err := e.RemoveRule(tmpl); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "add a deny rule") {
		t.Errorf("template rule: %v", err)
	}
	if d := e.Decide(context.Background(), conn("box", "t.example", 443)); d.Action != Allow || d.RuleID != tmpl {
		t.Errorf("the template rule does not apply: %s %s", d.Action, d.RuleID)
	}
	if got := ids("box"); got != "g1,s1,s2,"+tmpl {
		t.Errorf("after removes: %s", got)
	}
	// A deny rule for the sandbox blocks the host of the template rule.
	if _, err := e.AddRule(Rule{Action: Deny, Kind: KindNetwork, Hosts: []string{"t.example"}, Sandbox: "box", ID: "no-t"}); err != nil {
		t.Fatal(err)
	}
	if d := e.Decide(context.Background(), conn("box", "t.example", 443)); d.Action != Deny || d.RuleID != "no-t" {
		t.Errorf("deny for a template host: %s %s", d.Action, d.RuleID)
	}
	if err := e.RemoveRule("no-t"); err != nil {
		t.Fatal(err)
	}

	if err := e.RemoveScope("box"); err != nil {
		t.Fatal(err)
	}
	// RemoveScope removes only the user and approval rules.
	if got := ids(""); got != "g1,o1,"+tmpl {
		t.Errorf("after RemoveScope(box): %s", got)
	}
	if err := e.RemoveScope(""); err != nil {
		t.Fatal(err)
	}
	if got := ids(""); got != "o1,"+tmpl {
		t.Errorf("after RemoveScope(\"\"): %s", got)
	}
}

func TestEngineForgetSandbox(t *testing.T) {
	e := newTestEngine(t, `rules:
  - {allow: network, hosts: [g.example], id: g}
  - {allow: network, hosts: [s.example], id: s, sandbox: box}
`, Options{})
	if err := e.SetTemplateRules("box", []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"t.example"}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.ForgetSandbox(""); err == nil {
		t.Error("ForgetSandbox(\"\") gave no error")
	}
	if err := e.ForgetSandbox("box"); err != nil {
		t.Fatal(err)
	}
	if got := e.Rules("box", false); len(got) != 1 || got[0].ID != "g" {
		t.Errorf("rules after forget %+v", got)
	}
	if d := e.Decide(context.Background(), conn("box", "t.example", 443)); d.Action != Deny {
		t.Errorf("template rule still applies: %+v", d)
	}
}

func TestEngineTemplateRules(t *testing.T) {
	e := newTestEngine(t, "", Options{})
	path := e.impl.opts.Path
	rules := []Rule{
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"t.example:443"}},
		{Action: Allow, Kind: KindNetwork, Hosts: []string{"t.example:443"}},
		{Action: Deny, Kind: KindHTTP, Hosts: []string{"t.example"}, Methods: []string{"DELETE"}, Sandbox: "box"},
	}
	if err := e.SetTemplateRules("box", rules); err != nil {
		t.Fatal(err)
	}
	got := e.Rules("box", false)
	if len(got) != 2 {
		t.Fatalf("%d template rules, want 2: %+v", len(got), got)
	}
	for _, r := range got {
		if r.Source != SourceTemplate || r.Sandbox != "box" || !strings.HasPrefix(r.ID, "t-") {
			t.Errorf("template rule %+v", r)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("template rules wrote the policy file: %v", err)
	}
	if err := e.SetTemplateRules("box", []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{"t.example"}, Sandbox: "other"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("rule for another sandbox: %v", err)
	}
	if err := e.SetTemplateRules("", nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty sandbox: %v", err)
	}
	if err := e.SetTemplateRules("box", []Rule{{Action: Allow, Kind: KindNetwork}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad rule: %v", err)
	}
	// The failed calls kept the old rules.
	if n := len(e.Rules("box", false)); n != 2 {
		t.Errorf("%d rules after failed calls", n)
	}
	// Template rules stay after a reload of the file, and nil clears them.
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if n := len(e.Rules("box", false)); n != 2 {
		t.Errorf("%d rules after reload", n)
	}
	if err := e.SetTemplateRules("box", nil); err != nil {
		t.Fatal(err)
	}
	if n := len(e.Rules("box", false)); n != 0 {
		t.Errorf("%d rules after clear", n)
	}
}

func TestEnginePresetAndReload(t *testing.T) {
	e := newTestEngine(t, "default: balanced\nrules:\n  - {allow: network, hosts: [a.example], id: a}\n", Options{})
	path := e.impl.opts.Path
	if e.Preset() != PresetBalanced || e.PresetVersion() != "5" {
		t.Fatalf("preset %s %s", e.Preset(), e.PresetVersion())
	}
	if err := e.SetPreset("strict"); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown preset: %v", err)
	}
	if err := e.SetPreset(PresetDenyAll); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, path), "default: deny-all") || !strings.Contains(readFile(t, path), "id: a") {
		t.Errorf("file after SetPreset:\n%s", readFile(t, path))
	}

	// Rules with includePreset.
	if n := len(e.Rules("", true)); n != 1 {
		t.Errorf("deny-all: %d rules with presets, want 1", n)
	}
	if err := e.SetPreset(PresetAllowAll); err != nil {
		t.Fatal(err)
	}
	if got := e.Rules("", true); len(got) != 2 || got[1].ID != RulePresetAllowAll {
		t.Errorf("allow-all rules %+v", got)
	}
	if err := e.SetPreset(PresetBalanced); err != nil {
		t.Fatal(err)
	}
	if n := len(e.Rules("", true)); n != 1+len(balancedPreset().rules) {
		t.Errorf("balanced: %d rules", n)
	}

	// An edit of the file shows after Reload.
	if err := os.WriteFile(path, []byte("default: deny-all\nrules:\n  - {deny: network, hosts: [b.example], id: b}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if e.Preset() != PresetDenyAll || e.Rules("", false)[0].ID != "b" {
		t.Errorf("after reload: %s %+v", e.Preset(), e.Rules("", false))
	}

	// A bad file: Reload fails, and the engine keeps the old policy.
	if err := os.WriteFile(path, []byte("default: strict\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), path) {
		t.Errorf("bad file: %v", err)
	}
	if e.Preset() != PresetDenyAll || len(e.Rules("", false)) != 1 {
		t.Error("a failed reload changed the policy")
	}
	// A change also fails, and it does not write over the file of the user.
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"c.example"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("AddRule with a bad file: %v", err)
	}
	if readFile(t, path) != "default: strict\n" {
		t.Error("AddRule wrote over a bad file")
	}
	if _, err := NewEngine(Options{Path: path}); !errors.Is(err, ErrInvalid) {
		t.Errorf("NewEngine with a bad file: %v", err)
	}

	// A missing file after a load means balanced and no rules.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if e.Preset() != PresetBalanced || len(e.Rules("", false)) != 0 {
		t.Error("missing file after reload")
	}
}

func TestEngineKeepsExternalEdits(t *testing.T) {
	e := newTestEngine(t, "rules:\n  - {allow: network, hosts: [a.example], id: a}\n", Options{})
	path := e.impl.opts.Path
	// The user edits the file. The daemon has not reloaded it yet.
	if err := os.WriteFile(path, []byte("rules:\n  - {allow: network, hosts: [a.example], id: a}\n  - {allow: network, hosts: [edit.example], id: edit}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"new.example"}}); err != nil {
		t.Fatal(err)
	}
	s := readFile(t, path)
	if !strings.Contains(s, "edit.example") || !strings.Contains(s, "new.example") {
		t.Errorf("file lost a rule:\n%s", s)
	}
}

func TestEngineCreatedAtSurvivesReload(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	e := newTestEngine(t, "", Options{Now: func() time.Time { return now }})
	r, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"b.example"}}); err != nil {
		t.Fatal(err)
	}
	if got := e.Rules("", false)[0]; got.ID != r.ID || !got.CreatedAt.Equal(r.CreatedAt) {
		t.Errorf("first rule %+v, want created at %v", got, r.CreatedAt)
	}
}

func TestEngineSymlinkedFile(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "policy.yaml")
	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("default: balanced\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "policy.yaml")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symbolic links:", err)
	}
	e, err := NewEngine(Options{Path: link})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SetPreset(PresetDenyAll); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced")
	}
	if !strings.Contains(readFile(t, real), "deny-all") {
		t.Error("the target was not written")
	}
}

func TestEngineInMemory(t *testing.T) {
	e, err := NewEngine(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{"a.example"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.SetPreset(PresetDenyAll); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if e.Preset() != PresetDenyAll || len(e.Rules("", false)) != 1 {
		t.Error("in-memory engine lost its state")
	}
}

func TestEngineConcurrency(t *testing.T) {
	e := newTestEngine(t, decidePolicy, Options{})
	ctx := context.Background()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				e.Decide(ctx, conn("s1", "api.example.com", 443))
				e.Decide(ctx, httpReq("my-sandbox", "api.github.com", 443, "GET", "/user"))
				e.DNSAllowed("s1", fmt.Sprintf("h%d.example", i))
				e.Intercept("s1", "paste.example.com", 443)
				e.Rules("s1", true)
			}
		}()
	}
	for i := range 20 {
		r, err := e.AddRule(Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{fmt.Sprintf("h%d.example", i)}})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.SetTemplateRules("s1", []Rule{{Action: Allow, Kind: KindNetwork, Hosts: []string{fmt.Sprintf("t%d.example", i)}}}); err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 {
			if err := e.RemoveRule(r.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	close(stop)
	wg.Wait()
	if n := len(e.Rules("", false)); n != 12+10+1 {
		t.Errorf("%d rules", n)
	}
}
