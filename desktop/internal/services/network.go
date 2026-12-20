package services

import (
	"context"

	"github.com/itbm/sandpit/internal/recordrule"
	"github.com/itbm/sandpit/pkg/api"
)

// RecordRule asks for a rule from a row of the network log.
type RecordRule struct {
	// Sandbox is the sandbox of the record. With the scope "sandbox", the
	// rule is for this sandbox only.
	Sandbox string `json:"sandbox"`
	// Host is the host name of the record. Empty when the record has only
	// an address.
	Host string `json:"host"`
	// IP is the address of the record, for a record with no host name.
	IP string `json:"ip"`
	// Port is the port of the record.
	Port int `json:"port"`
	// Decision is allow or deny.
	Decision string `json:"decision"`
	// Scope is "sandbox" (a rule for the sandbox) or "global" (a rule for
	// all sandboxes).
	Scope string `json:"scope"`
}

// NetworkService manages the network policy.
type NetworkService struct {
	d *Deps
}

// Policy returns the policy settings.
func (s *NetworkService) Policy(ctx context.Context) (*api.Policy, error) {
	return s.d.Client.GetPolicy(ctx)
}

// SetPreset sets the default preset: balanced, allow-all or deny-all.
func (s *NetworkService) SetPreset(ctx context.Context, preset string) (*api.Policy, error) {
	switch p := api.Preset(preset); p {
	case api.Balanced, api.AllowAll, api.DenyAll:
		return s.d.Client.UpdatePolicy(ctx, api.PolicyUpdate{Default: &p})
	}
	return nil, invalidf("the preset must be balanced, allow-all or deny-all")
}

// SetApprovals turns the approvals on or off and sets their timeout in
// seconds.
func (s *NetworkService) SetApprovals(ctx context.Context, enabled bool, timeoutSeconds int) (*api.Policy, error) {
	if timeoutSeconds < 0 || timeoutSeconds > 24*3600 {
		return nil, invalidf("the approval timeout must be from 0 to 86400 seconds")
	}
	return s.d.Client.UpdatePolicy(ctx, api.PolicyUpdate{Approvals: &api.ApprovalSettings{Enabled: enabled, TimeoutSeconds: timeoutSeconds}})
}

// Rules returns the rules. With a sandbox, it returns the global rules and
// the rules of that sandbox. With includePreset, it also returns the rules
// of the preset.
func (s *NetworkService) Rules(ctx context.Context, sandbox string, includePreset bool) ([]api.PolicyRule, error) {
	p := &api.ListPolicyRulesParams{}
	if sandbox != "" {
		if err := checkID("sandbox", sandbox); err != nil {
			return nil, err
		}
		p.Sandbox = &sandbox
	}
	if includePreset {
		p.IncludePreset = ptr(true)
	}
	return s.d.Client.ListPolicyRules(ctx, p)
}

// AddRule adds a rule.
func (s *NetworkService) AddRule(ctx context.Context, r api.PolicyRuleCreate) (*api.PolicyRule, error) {
	return s.d.Client.CreatePolicyRule(ctx, r)
}

// RemoveRule removes a rule by its ID.
func (s *NetworkService) RemoveRule(ctx context.Context, id string) error {
	if err := checkID("rule", id); err != nil {
		return err
	}
	return s.d.Client.DeletePolicyRules(ctx, api.DeletePolicyRulesParams{Id: &id})
}

// Check tells what the policy does with a request.
func (s *NetworkService) Check(ctx context.Context, req api.PolicyCheckRequest) (*api.PolicyCheckResult, error) {
	return s.d.Client.CheckPolicy(ctx, req)
}

// maxLogLimit is the largest number of records that Log asks for. The
// daemon has the same limit.
const maxLogLimit = 10000

// Log returns network decision records. The sandbox can be a sandbox ID or
// a name. The records name the sandbox by its name, so Log asks the daemon
// for the name of the sandbox first. When the daemon does not know the
// sandbox, Log uses the value as it is.
func (s *NetworkService) Log(ctx context.Context, p api.GetPolicyLogParams) ([]api.NetworkRecord, error) {
	if p.Limit != nil && (*p.Limit < 0 || *p.Limit > maxLogLimit) {
		return nil, invalidf("the limit must be from 0 to %d", maxLogLimit)
	}
	if p.Sandbox != nil && *p.Sandbox != "" {
		if err := checkID("sandbox", *p.Sandbox); err != nil {
			return nil, err
		}
		if sb, err := s.d.Client.GetSandbox(ctx, *p.Sandbox); err == nil && sb != nil && sb.Name != "" {
			p.Sandbox = ptr(sb.Name)
		}
	}
	return s.d.Client.PolicyLog(ctx, &p)
}

// RuleForRecord adds a rule for one row of the network log: a network rule
// for the exact host and port, or for the address and port when the row
// has no host name. It never makes a wildcard rule.
func (s *NetworkService) RuleForRecord(ctx context.Context, r RecordRule) (*api.PolicyRule, error) {
	rule, err := ruleForRecord(r)
	if err != nil {
		return nil, err
	}
	return s.d.Client.CreatePolicyRule(ctx, rule)
}

// ruleForRecord makes the rule of RuleForRecord. The rule comes from
// internal/recordrule, so that the terminal dashboard makes the same rule
// from the same record.
func ruleForRecord(r RecordRule) (api.PolicyRuleCreate, error) {
	if r.Scope == recordrule.ScopeSandbox {
		if err := checkID("sandbox", r.Sandbox); err != nil {
			return api.PolicyRuleCreate{}, err
		}
	}
	rule, err := recordrule.Rule(recordrule.Record{
		Sandbox:  r.Sandbox,
		Host:     r.Host,
		IP:       r.IP,
		Port:     r.Port,
		Decision: r.Decision,
		Scope:    r.Scope,
	})
	if err != nil {
		return api.PolicyRuleCreate{}, invalidf("%s", err.Error())
	}
	return rule, nil
}
