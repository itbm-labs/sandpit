package services

import (
	"context"
	"slices"

	"github.com/itbm-labs/sandpit/internal/recordrule"
	"github.com/itbm-labs/sandpit/pkg/api"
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
	// PathType is the path type of the record, for example dns or
	// host-port. It can be empty. A network rule does not change some
	// path types, and RuleForRecord refuses them.
	PathType string `json:"path_type,omitempty"`
	// Kind is the kind of the record, for example mcp-call. It can be
	// empty. RuleForRecord refuses the kinds that a network rule does not
	// change.
	Kind string `json:"kind,omitempty"`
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
	if len(r.PathType) > maxRecordWord || len(r.Kind) > maxRecordWord || hasControl(r.PathType) || hasControl(r.Kind) {
		return api.PolicyRuleCreate{}, invalidf("the path type or the kind of the record is not valid")
	}
	rule, err := recordrule.Rule(recordrule.Record{
		Sandbox:  r.Sandbox,
		Host:     r.Host,
		IP:       r.IP,
		Port:     r.Port,
		PathType: r.PathType,
		Kind:     r.Kind,
		Decision: r.Decision,
		Scope:    r.Scope,
	})
	if err != nil {
		return api.PolicyRuleCreate{}, invalidf("%s", err.Error())
	}
	return rule, nil
}

// maxRecordWord is the longest path type or kind of a record in bytes.
const maxRecordWord = 64

// Limits of the organisation policy that OrgPolicy returns. They are the
// limits of the daemon.
const (
	// maxOrgRules is the largest number of rules of the organisation
	// policy.
	maxOrgRules = 1024
	// maxOrgList is the largest number of items in a list of the
	// constraints.
	maxOrgList = 64
	// maxOrgItem is the longest item of a list of the constraints in
	// bytes.
	maxOrgItem = 256
	// maxOrgWord is the longest state, mode, preset or switch in bytes.
	maxOrgWord = 32
)

// OrgPolicy returns the organisation policy of the daemon: its state,
// name, serial, expiry time, mode, presets, switches, constraints and
// locked rules. The state none means that the computer has no
// organisation policy. The text in the result is clean and has limits,
// because the bundle comes from a file on the host.
func (s *NetworkService) OrgPolicy(ctx context.Context) (*api.OrgPolicy, error) {
	p, err := s.d.Client.OrgPolicy(ctx)
	if err != nil {
		return nil, err
	}
	return cleanOrgPolicy(p), nil
}

// ReloadOrgPolicy makes the daemon read and check the organisation policy
// bundle now, and returns its new state. The daemon also reads the bundle
// every 30 seconds. A bundle that is not valid gives the state invalid.
func (s *NetworkService) ReloadOrgPolicy(ctx context.Context) (*api.OrgPolicy, error) {
	p, err := s.d.Client.ReloadOrgPolicy(ctx)
	if err != nil {
		return nil, err
	}
	return cleanOrgPolicy(p), nil
}

// cleanOrgPolicy returns a copy of p with clean text and with lists in
// the limits. It does not change p. A nil p gives the state none.
func cleanOrgPolicy(p *api.OrgPolicy) *api.OrgPolicy {
	if p == nil {
		return &api.OrgPolicy{State: api.OrgPolicyStateNone}
	}
	out := *p
	out.State = api.OrgPolicyState(cleanText(string(p.State), maxOrgWord))
	out.Dir = cleanText(p.Dir, maxPathText)
	out.Name = cleanPtr(p.Name, maxOrgItem)
	out.KeyId = cleanPtr(p.KeyId, maxOrgItem)
	out.Error = cleanPtr(p.Error, maxErrorText)
	out.Approvals = cleanWord(p.Approvals)
	out.Mode = cleanWord(p.Mode)
	out.Preset = cleanWord(p.Preset)
	out.MaxPreset = cleanWord(p.MaxPreset)
	if p.DecisionHooks != nil && *p.DecisionHooks < 0 {
		out.DecisionHooks = ptr(0)
	}
	if p.Rules != nil {
		rules := *p.Rules
		if len(rules) > maxOrgRules {
			rules = rules[:maxOrgRules]
		}
		rules = slices.Clone(rules)
		out.Rules = &rules
	}
	if c := p.Constraints; c != nil {
		oc := *c
		oc.Backends = cleanOrgList(c.Backends, maxOrgList, maxOrgItem)
		oc.DeniedKitCapabilities = cleanOrgList(c.DeniedKitCapabilities, maxOrgList, maxOrgItem)
		oc.Helpers = cleanOrgList(c.Helpers, maxOrgList, maxOrgItem)
		oc.KitsAllowed = cleanOrgList(c.KitsAllowed, maxOrgList, maxOrgItem)
		oc.SignedImages = cleanOrgList(c.SignedImages, maxOrgList, maxOrgItem)
		oc.Sinks = cleanOrgList(c.Sinks, maxOrgList, maxOrgItem)
		oc.WorkspaceModes = cleanOrgList(c.WorkspaceModes, maxOrgList, maxOrgItem)
		oc.BrowserShim = cleanWord(c.BrowserShim)
		oc.Docker = cleanWord(c.Docker)
		oc.ImportEnv = cleanWord(c.ImportEnv)
		oc.MirrorHostCredentials = cleanWord(c.MirrorHostCredentials)
		oc.Plugins = cleanWord(c.Plugins)
		oc.SshAgent = cleanWord(c.SshAgent)
		out.Constraints = &oc
	}
	return &out
}

// maxPathText is the longest path in bytes that the app shows.
const maxPathText = 1024

// cleanPtr returns a clean copy of the text at p, or nil.
func cleanPtr(p *string, max int) *string {
	if p == nil {
		return nil
	}
	return ptr(cleanText(*p, max))
}

// cleanWord returns a clean copy of a short enum value at p, or nil.
func cleanWord[T ~string](p *T) *T {
	if p == nil {
		return nil
	}
	return ptr(T(cleanText(string(*p), maxOrgWord)))
}

// cleanOrgList returns a clean copy of the list at p with at most maxItems
// items of at most max bytes each, or nil. It leaves out empty items.
func cleanOrgList(p *[]string, maxItems, max int) *[]string {
	if p == nil {
		return nil
	}
	out := make([]string, 0, min(len(*p), maxItems))
	for _, v := range *p {
		if len(out) == maxItems {
			break
		}
		if v = cleanText(v, max); v != "" {
			out = append(out, v)
		}
	}
	return &out
}
