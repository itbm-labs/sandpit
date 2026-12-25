package cli

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// kindGitHubRepo is the kind of policy allow for a repository on GitHub. It
// is not a kind of a rule: the command adds http rules and a network rule.
const kindGitHubRepo = "github-repo"

// originRemote is the word that stands for the remote origin of the current
// folder.
const originRemote = "origin"

// githubDocs is the section of the documentation about the rules.
const githubDocs = "docs/network-policy.md, One repository on GitHub"

// githubRepoArg returns the repository of the command. origin means the
// remote origin of the current folder.
func (a *app) githubRepoArg(ctx context.Context, arg string) (policy.GitHubRepo, error) {
	if arg != originRemote {
		return policy.ParseGitHubRepo(arg)
	}
	wd, err := a.d.Getwd()
	if err != nil {
		return policy.GitHubRepo{}, err
	}
	raw, err := workspace.RemoteURL(ctx, wd, originRemote)
	if err != nil {
		return policy.GitHubRepo{}, err
	}
	if raw == "" {
		return policy.GitHubRepo{}, fmt.Errorf("the current folder has no Git remote with the name origin; give the repository as OWNER/NAME")
	}
	r, err := policy.ParseGitHubRepo(raw)
	if err != nil {
		return r, fmt.Errorf("the Git remote origin of the current folder: %w", err)
	}
	return r, nil
}

// allowGitHubRepo adds the rules that let a sandbox use one repository on
// GitHub, and no other one.
func (a *app) allowGitHubRepo(cmd *cobra.Command, args []string, sandbox string, readOnly bool) error {
	if len(args) != 1 {
		return usagef(cmd, "give one repository as OWNER/NAME, or origin for the Git remote of the current folder")
	}
	ctx := cmd.Context()
	repo, err := a.githubRepoArg(ctx, args[0])
	if err != nil {
		return usagef(cmd, "%s", clean(err.Error()))
	}
	repo.ReadOnly = readOnly
	c, err := a.client()
	if err != nil {
		return err
	}
	rules, err := addGitHubRules(ctx, c, repo, sandbox)
	if err != nil {
		return err
	}
	switch {
	case a.jsonOut():
		return a.printJSON(rules)
	case a.quiet:
		for _, r := range rules {
			fmt.Fprintln(a.out, clean(r.Id))
		}
		return nil
	}
	for _, r := range rules {
		text := "Added rule %s: %s (%s).\n"
		if r.Existed != nil && *r.Existed {
			text = "Rule %s exists already: %s (%s).\n"
		}
		if _, err := fmt.Fprintf(a.out, text, clean(r.Id), ruleSummary(r), clean(ruleScope(r))); err != nil {
			return err
		}
	}
	who, scope := "Each sandbox", ""
	if sandbox != "" {
		who, scope = "The sandbox "+clean(sandbox), " --sandbox "+shellquote.Word(sandbox)
	}
	can := "read and change"
	if readOnly {
		can = "read"
	}
	a.infof("%s can now %s only the repository %s on %s. The gateway blocks the other paths of these hosts, and Git over SSH.",
		who, can, repo, strings.Join(policy.GitHubRepoHosts, ", "))
	a.infof("GraphQL is closed, because its requests do not name a repository in the path. So gh pr and gh issue do not work. Use the REST API, for example: gh api repos/%s/pulls. To open GraphQL for each repository of your token, run: %s",
		repo, a.sandpitCmd("policy allow http api.github.com --method POST --path /graphql"+scope))
	a.githubStillOpen(ctx, c, rules, sandbox)
	for _, r := range rules {
		for _, w := range strs(r.Warnings) {
			a.warnf("%s", oneLine(w))
		}
	}
	a.infof("What stays open: see %s.", githubDocs)
	return nil
}

// addGitHubRules adds the rules of repo. The network rule comes last. When a
// rule fails, it removes the rules that it added.
func addGitHubRules(ctx context.Context, c *client.Client, repo policy.GitHubRepo, sandbox string) ([]api.PolicyRule, error) {
	var out []api.PolicyRule
	var again []int
	want := repo.Rules()
	add := func(r policy.Rule) (*api.PolicyRule, error) {
		return c.CreatePolicyRule(ctx, githubRuleRequest(r, sandbox))
	}
	for i, r := range want {
		got, err := add(r)
		if err != nil {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			for _, o := range out {
				if o.Existed == nil || !*o.Existed {
					_ = c.DeletePolicyRules(rctx, api.DeletePolicyRulesParams{Id: &o.Id})
				}
			}
			return nil, err
		}
		if len(strs(got.Warnings)) > 0 && i < len(want)-1 {
			again = append(again, i)
		}
		out = append(out, *got)
	}
	// Without the network rule, the daemon can say that an http rule has no
	// effect. The same request gives the warnings that are true now.
	for _, i := range again {
		if got, err := add(want[i]); err == nil {
			out[i].Warnings = got.Warnings
		}
	}
	return out, nil
}

// githubRuleRequest returns the request that adds r in the scope sandbox.
func githubRuleRequest(r policy.Rule, sandbox string) api.PolicyRuleCreate {
	req := api.PolicyRuleCreate{Decision: api.RuleDecision(r.Action), Kind: api.RuleKind(r.Kind), Hosts: r.Hosts}
	if len(r.Methods) > 0 {
		req.Methods = &r.Methods
	}
	if len(r.Paths) > 0 {
		req.Paths = &r.Paths
	}
	if sandbox != "" {
		req.Sandbox = &sandbox
	}
	return req
}

// githubStillOpen names the rules that let the sandbox reach more of GitHub
// than the rules mine: a request needs only one http rule of its host.
func (a *app) githubStillOpen(ctx context.Context, c *client.Client, mine []api.PolicyRule, sandbox string) {
	params := &api.ListPolicyRulesParams{}
	if sandbox != "" {
		params.Sandbox = &sandbox
	}
	list, err := c.ListPolicyRules(ctx, params)
	if err != nil {
		a.warnf("Cannot read the other rules: %s. To see if one of them opens more of GitHub, run: %s", oneLine(err.Error()), a.sandpitCmd("policy ls"))
		return
	}
	var ids []string
	for _, r := range list {
		if r.Decision != api.RuleDecisionAllow || r.Source == api.PolicyRuleSourceOrg ||
			slices.ContainsFunc(mine, func(m api.PolicyRule) bool { return m.Id == r.Id }) {
			continue
		}
		hosts := policy.GitHubRepoHosts
		if r.Kind != api.Http {
			// Git over SSH, and gists, have other hosts.
			hosts = []string{"gist.github.com", "ssh.github.com"}
		}
		if !namesHost(r, hosts) {
			continue
		}
		a.warnf("Rule %s also opens a part of GitHub: %s (%s, source %s).", clean(r.Id), ruleSummary(r), clean(ruleScope(r)), r.Source)
		if r.Source == api.PolicyRuleSourceUser || r.Source == api.PolicyRuleSourceApproval {
			ids = append(ids, clean(r.Id))
		}
	}
	if len(ids) > 0 {
		a.infof("To close it, run: %s", a.sandpitCmd("policy rm "+strings.Join(ids, " ")))
	}
	if pol, err := c.GetPolicy(ctx); err == nil && pol.Default == api.AllowAll {
		a.warnf("The preset allow-all opens the other hosts of GitHub too, for example gist.github.com, and SSH to ssh.github.com. To close them, run: %s", a.sandpitCmd("policy init --preset balanced"))
	}
	if sandbox == "" {
		return
	}
	if sb, err := c.GetSandbox(ctx, sandbox); err == nil && sb.Agent == "copilot" {
		a.warnf("GitHub Copilot CLI needs more paths of api.github.com for its account. If it does not start, run: %s",
			a.sandpitCmd("policy allow http api.github.com --path '/copilot_internal/**' --sandbox "+shellquote.Word(sandbox)))
	}
}

// namesHost tells if a host pattern of r matches one of hosts.
func namesHost(r api.PolicyRule, hosts []string) bool {
	for _, h := range r.Hosts {
		p, err := policy.ParsePattern(h)
		if err != nil {
			continue
		}
		if slices.ContainsFunc(hosts, func(name string) bool { return p.MatchHost(name, cmp.Or(p.Port, 443)) }) {
			return true
		}
	}
	return false
}
