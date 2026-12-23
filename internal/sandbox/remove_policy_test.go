package sandbox

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// TestRemoveWithInvalidPolicyFile checks that a policy file with an error
// stops the removal of a sandbox before its rules go, and that the hint
// tells the user to correct the file. A new try alone does not help.
func TestRemoveWithInvalidPolicyFile(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	if _, err := te.pol.AddRule(policy.Rule{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"example.com"}, Sandbox: sb.Name}); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(te.paths.PolicyFile())
	if err != nil {
		t.Fatal(err)
	}
	bad := "default: balanced\nrules:\n  - allow: not-a-kind\n    hosts: [\"example.org\"]\n"
	if err := os.WriteFile(te.paths.PolicyFile(), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}

	op, err := te.m.Remove(bg, sb.Name, true)
	if err != nil {
		t.Fatal(err)
	}
	o := te.wait(op)
	if o.State != OpFailed || o.Err == nil {
		t.Fatalf("the removal with an invalid policy file: %+v", o)
	}
	if !strings.Contains(o.Err.Message, "line 3") || !strings.Contains(o.Err.Hint, "Correct the policy file "+te.paths.PolicyFile()) ||
		!strings.Contains(o.Err.Hint, "sandpit rm -f "+sb.Name) {
		t.Fatalf("error %q, hint %q", o.Err.Message, o.Err.Hint)
	}
	// The sandbox and its rule stay, so that no new sandbox with the same
	// name gets the rule.
	if got := te.get(sb.Name); got.State != StateError {
		t.Fatalf("state %s", got.State)
	}
	if rules := te.pol.Rules(sb.Name, false); !slices.ContainsFunc(rules, func(r policy.Rule) bool { return r.Sandbox == sb.Name && r.Source == policy.SourceUser }) {
		t.Fatalf("the rule of the sandbox is gone: %+v", rules)
	}

	// With the file corrected, the removal works.
	if err := os.WriteFile(te.paths.PolicyFile(), good, 0o600); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Remove(bg, sb.Name, true))
	if rules := te.pol.Rules(sb.Name, false); slices.ContainsFunc(rules, func(r policy.Rule) bool { return r.Sandbox == sb.Name }) {
		t.Fatalf("rules of the removed sandbox remain: %+v", rules)
	}
}

// TestRemoveFailureHint checks the hint of another removal error.
func TestRemoveFailureHint(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	te.drv.mu.Lock()
	te.drv.stopErrs = 1
	te.drv.mu.Unlock()
	op, err := te.m.Remove(bg, sb.Name, true)
	if err != nil {
		t.Fatal(err)
	}
	o := te.wait(op)
	if o.State != OpFailed || o.Err == nil || o.Err.Hint != "Try again: sandpit rm -f "+sb.Name {
		t.Fatalf("the removal with a stop error: %+v", o.Err)
	}
	te.mustOp(te.m.Remove(bg, sb.Name, true))
}
