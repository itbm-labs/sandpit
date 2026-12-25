package cli

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestPolicyAllowGitHubRepo(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "copilot"})
	box := "box"
	h.srv.Lock()
	h.srv.Rules = []api.PolicyRule{
		{Id: "r-old", Decision: api.RuleDecisionAllow, Kind: api.Http, Hosts: []string{"*.github.com"}, Paths: &[]string{"/repos/octo/other/**"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-ssh", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"ssh.github.com:443"}, Sandbox: &box, Source: api.PolicyRuleSourceUser},
		{Id: "r-net", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"github.com:443"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-deny", Decision: api.RuleDecisionDeny, Kind: api.Http, Hosts: []string{"github.com"}, Source: api.PolicyRuleSourceUser},
	}
	h.srv.Unlock()
	h.mustRun(0, "policy", "allow", "github-repo", "octo/app", "--sandbox", "box")
	var got api.PolicyRuleCreate
	h.body("POST", "/v1/policy/rules", &got)
	// The network rule comes last, so that no host is open with no path rule.
	if got.Kind != api.Network || str(got.Sandbox) != "box" {
		t.Errorf("last rule %+v", got)
	}
	if out := h.out(); strings.Count(out, "Added rule ") != 4 || !strings.Contains(out, "paths /octo/app") || !strings.Contains(out, "/repos/octo/app/**") {
		t.Errorf("output %q", out)
	}
	for _, want := range []string{"read and change only the repository octo/app on github.com", "gh api repos/octo/app/pulls",
		"sandpit policy allow http api.github.com --method POST --path /graphql --sandbox box",
		"Rule r-old also opens", "Rule r-ssh also opens", "sandpit policy rm r-old r-ssh", "/copilot_internal/**"} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("no %q in %q", want, h.errs())
		}
	}
	if strings.Contains(h.errs(), "r-net") || strings.Contains(h.errs(), "r-deny") {
		t.Errorf("stderr %q", h.errs())
	}

	h.mustRun(0, "policy", "allow", "github-repo", "https://jo:hunter2@github.com/octo/lib.git", "--read-only", "--format", "json")
	var rules []api.PolicyRule
	if err := json.Unmarshal([]byte(h.out()), &rules); err != nil || len(rules) != 5 || strings.Contains(h.out()+h.errs(), "hunter2") {
		t.Errorf("json %q (%v)", h.out(), err)
	}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"allow", "github-repo"}, "OWNER/NAME"},
		{[]string{"allow", "github-repo", "octo/a", "octo/b"}, "one repository"},
		{[]string{"allow", "github-repo", "octo"}, "OWNER/NAME"},
		{[]string{"allow", "github-repo", "https://jo:hunter2@gitlab.com/octo/a"}, "not on github.com"},
		{[]string{"allow", "github-repo", "octo/a", "--path", "/x"}, "need the rule kind http"},
		{[]string{"allow", "network", "a.example", "--read-only"}, "only for allow github-repo"},
		{[]string{"deny", "github-repo", "octo/a"}, "unknown rule kind"},
		{[]string{"allow", "github-repo", "origin"}, "origin"}, // The folder is no repository.
	} {
		if code := h.run(append([]string{"policy"}, tt.args...)...); code != 125 || !strings.Contains(h.errs(), tt.want) || strings.Contains(h.errs(), "hunter2") {
			t.Errorf("%v: exit %d, stderr %q", tt.args, code, h.errs())
		}
	}
}

func TestPolicyAllowGitHubRepoOrigin(t *testing.T) {
	h := newHarness(t)
	h.wd = t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:octo/app.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = h.wd
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	h.mustRun(0, "policy", "allow", "github-repo", "origin", "--read-only")
	if !strings.Contains(h.errs(), "Each sandbox can now read only the repository octo/app on") {
		t.Errorf("stderr %q", h.errs())
	}
}

// A rule that the daemon refuses removes the rules before it.
func TestPolicyAllowGitHubRepoRollback(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.RefuseRuleKind = api.Network
	h.srv.Unlock()
	if code := h.run("policy", "allow", "github-repo", "octo/app"); code == 0 {
		t.Errorf("exit 0, output %q", h.out())
	}
	h.srv.Lock()
	defer h.srv.Unlock()
	if len(h.srv.Rules) != 0 {
		t.Errorf("rules %+v", h.srv.Rules)
	}
}
