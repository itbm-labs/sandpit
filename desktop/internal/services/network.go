package services

import (
	"context"
	"net/netip"
	"strconv"
	"strings"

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

// ruleForRecord makes the rule of RuleForRecord.
func ruleForRecord(r RecordRule) (api.PolicyRuleCreate, error) {
	var rule api.PolicyRuleCreate
	switch r.Decision {
	case "allow":
		rule.Decision = api.RuleDecisionAllow
	case "deny":
		rule.Decision = api.RuleDecisionDeny
	default:
		return rule, invalidf("the decision must be allow or deny")
	}
	if r.Port < 1 || r.Port > 65535 {
		return rule, invalidf("the port must be from 1 to 65535")
	}
	port := strconv.Itoa(r.Port)
	switch {
	case r.Host != "":
		h, err := exactHost(r.Host)
		if err != nil {
			return rule, err
		}
		if a, err := netip.ParseAddr(h); err == nil {
			rule.Hosts = []string{hostPort(a, port)}
		} else {
			rule.Hosts = []string{h + ":" + port}
		}
	case r.IP != "":
		a, err := netip.ParseAddr(r.IP)
		if err != nil || a.Zone() != "" {
			return rule, invalidf("the address is not a valid IP address")
		}
		rule.Hosts = []string{hostPort(a.Unmap(), port)}
	default:
		return rule, invalidf("the record has no host and no address")
	}
	rule.Kind = api.Network
	switch r.Scope {
	case "sandbox":
		if err := checkID("sandbox", r.Sandbox); err != nil {
			return rule, err
		}
		rule.Sandbox = ptr(r.Sandbox)
	case "global":
	default:
		return rule, invalidf("the scope must be sandbox or global")
	}
	return rule, nil
}

// exactHost checks a host name from the network log for a rule: a host
// name or an IP address, with no wildcard, port, path or space.
func exactHost(h string) (string, error) {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	if a, err := netip.ParseAddr(h); err == nil && a.Zone() == "" {
		return a.Unmap().String(), nil
	}
	if h == "" || len(h) > 253 {
		return "", invalidf("the host name is not valid")
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", invalidf("the host name is not valid")
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return "", invalidf("the host name is not valid; a rule from a record never has a wildcard")
			}
		}
	}
	return h, nil
}

// hostPort writes an address and a port for a rule: [v6]:port or v4:port.
func hostPort(a netip.Addr, port string) string {
	if a.Is6() && !a.Is4In6() {
		return "[" + a.String() + "]:" + port
	}
	return a.Unmap().String() + ":" + port
}
