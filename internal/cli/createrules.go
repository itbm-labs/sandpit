package cli

import (
	"context"

	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the options --allow-network and --deny-network of run and
// create. They take the hosts of sandpit policy allow network and sandpit
// policy deny network, and make rules with the scope of the sandbox.

// registerNetworkRules adds the options --allow-network and --deny-network
// to fs.
func registerNetworkRules(fs *pflag.FlagSet, allow, deny *[]string) {
	fs.StringArrayVar(allow, "allow-network", nil, "let the sandbox connect to HOST[:PORT], for example api.example.com or 10.1.2.3:22 (repeatable, or separate with commas; see sandpit policy allow)")
	fs.StringArrayVar(deny, "deny-network", nil, "do not let the sandbox connect to HOST[:PORT] (repeatable, or separate with commas; see sandpit policy deny)")
}

// listPtr returns a pointer to list, or nil when list is empty.
func listPtr(list []string) *[]string {
	if len(list) == 0 {
		return nil
	}
	return &list
}

// addNetworkRules adds the network rules of req to the sandbox sb, which
// exists. The daemon keeps a rule that sb has already as one rule. The deny
// rules come first: when an allow rule fails, the sandbox has fewer
// rights, not more.
func (a *app) addNetworkRules(ctx context.Context, c *client.Client, sb *api.Sandbox, req api.SandboxCreate) error {
	for _, l := range []struct {
		decision api.RuleDecision
		hosts    []string
	}{{api.RuleDecisionDeny, strs(req.DenyNetwork)}, {api.RuleDecisionAllow, strs(req.AllowNetwork)}} {
		for _, h := range l.hosts {
			if _, err := c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: l.decision, Kind: api.Network, Hosts: []string{h}, Sandbox: &sb.Name}); err != nil {
				return err
			}
		}
	}
	return nil
}
