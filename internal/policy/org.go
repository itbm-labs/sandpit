package policy

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// The organisation layer of the engine.
//
// An organisation policy is a signed policy that an administrator puts on
// the computer (package orgpolicy reads and checks it). The daemon converts
// it into an Org and installs it with Engine.SetOrg. Local rules, presets,
// settings and approvals cannot widen it:
//
//   - A policy that is not valid or that expired denies all traffic
//     (RuleOrgInvalid). This is "fail closed".
//   - A deny rule of the organisation always wins.
//   - The decision hooks of the organisation run before all local rules,
//     for each destination that no organisation rule matches. A deny of
//     such a hook always wins.
//   - In the closed mode, only a destination that an allow rule (or a
//     decision hook) of the organisation allows can pass
//     (RuleOrgNotAllowed). The gateway and host services keep their
//     built-in rules.
//   - The HTTP allow rules of the organisation narrow each request to their
//     host (RuleOrgHTTPNotAllowed). Local HTTP rules can narrow it more.
//   - A forced preset replaces the preset of the user. A local preset can
//     never be wider than the maximum preset.
//   - With approvals off, a decision that would ask the user is a deny.
//
// The allow rules of the organisation also allow, as allow rules of step 4
// do. A local deny rule can still deny such a destination, because a local
// rule can narrow the organisation policy.

// OrgState is the state of the organisation policy.
type OrgState string

// The states of the organisation policy. They are the states of package
// orgpolicy.
const (
	// OrgNone means that there is no organisation policy. SetOrg with
	// this state removes the organisation layer.
	OrgNone OrgState = "none"
	// OrgActive means that the policy is valid. The engine applies it.
	OrgActive OrgState = "active"
	// OrgInvalid means that a policy is there, but it is not valid. The
	// engine denies all traffic.
	OrgInvalid OrgState = "invalid"
	// OrgExpired means that the policy is valid but expired. The engine
	// denies all traffic.
	OrgExpired OrgState = "expired"
)

// OrgMode is the network mode of the organisation policy.
type OrgMode string

// The network modes.
const (
	// OrgModeClosed allows only the destinations that an allow rule or a
	// decision hook of the organisation allows. It is the default.
	OrgModeClosed OrgMode = "closed"
	// OrgModeOpen puts the organisation rules on top of the local policy.
	OrgModeOpen OrgMode = "open"
)

// OrgApprovals tells if the proxy can ask the user.
type OrgApprovals string

// The values of OrgApprovals.
const (
	// OrgApprovalsAllowed lets the approval settings of the user apply. It
	// is the default.
	OrgApprovalsAllowed OrgApprovals = "allowed"
	// OrgApprovalsOff turns approvals off. A decision that would ask the
	// user is then a deny.
	OrgApprovalsOff OrgApprovals = "off"
)

// RuleOrgHookPrefix starts the rule ID of a decision that a decision hook
// of the organisation made. The name of the hook follows it.
const RuleOrgHookPrefix = "org:hook:"

// Limits of the organisation layer. They are the limits of package
// orgpolicy.
const (
	maxOrgRules = 1024
	maxOrgHooks = 8
	// orgIDPrefix comes before an ID that the organisation policy gives
	// to a rule.
	orgIDPrefix = "org-"
	// orgComputedPrefix starts the computed ID of an organisation rule.
	orgComputedPrefix = "o-"
)

// Org is the organisation layer of the policy. Engine.SetOrg installs it.
type Org struct {
	// State is the state of the policy. Only OrgActive applies the other
	// fields. OrgInvalid and OrgExpired deny all traffic.
	State OrgState
	// Name and Serial identify the policy.
	Name   string
	Serial int64
	// Mode is OrgModeClosed or OrgModeOpen. Empty is OrgModeClosed.
	Mode OrgMode
	// Preset is the preset that each sandbox must use, or "" to let the
	// user choose a preset up to MaxPreset.
	Preset Preset
	// MaxPreset is the widest preset that the user can choose, or "" for
	// no limit.
	MaxPreset Preset
	// Approvals is OrgApprovalsOff when the proxy must not ask the user.
	// Empty is OrgApprovalsAllowed.
	Approvals OrgApprovals
	// Rules are the locked rules of the organisation. A rule has no
	// sandbox. SetOrg gives each rule the source SourceOrg and Locked. A
	// rule with no ID gets the ID "o-" and 8 hex digits; an ID that the
	// policy gives gets the prefix "org-".
	Rules []Rule
	// DecisionHooks run before all local rules, for each destination that
	// no organisation rule matches. A local setting cannot remove them.
	DecisionHooks []DecisionHook
}

// orgState is the compiled organisation layer of a state. It is never
// changed after the engine installs it.
type orgState struct {
	// info is the Org that SetOrg installed, with the compiled rules.
	info Org
	// failClosed is true for OrgInvalid and OrgExpired.
	failClosed bool
	closed     bool
	preset     Preset
	maxPreset  Preset
	// approvalsOff turns approvals off.
	approvalsOff bool
	rules        []*cRule
	hooks        []DecisionHook
}

// SetOrg installs the organisation layer. A nil Org, or an Org with the
// state OrgNone, removes it. An Org with the state OrgInvalid or OrgExpired
// denies all traffic.
//
// SetOrg checks an active Org: each rule must compile and have no sandbox,
// and the mode, the presets and the approvals must be known values. When a
// check fails, SetOrg installs a layer that denies all traffic (fail
// closed), and returns an error that wraps ErrInvalid.
//
// SetOrg does not change the policy file.
func (e *Engine) SetOrg(o *Org) error { return e.impl.setOrg(o) }

// Org returns a copy of the organisation layer, with the compiled rules,
// or nil when there is none. After a SetOrg that failed, the state is
// OrgInvalid.
func (e *Engine) Org() *Org {
	o := e.impl.snapshot().org
	if o == nil {
		return nil
	}
	out := o.info
	out.Rules = make([]Rule, len(o.info.Rules))
	for i, r := range o.info.Rules {
		out.Rules[i] = cloneRule(r)
	}
	out.DecisionHooks = slices.Clone(o.info.DecisionHooks)
	return &out
}

// FromOrg tells if the organisation policy made the decision: a rule of the
// organisation, a decision hook of the organisation, or one of the rule IDs
// RuleOrgInvalid, RuleOrgNotAllowed and RuleOrgHTTPNotAllowed.
func (d Decision) FromOrg() bool {
	if d.Rule != nil && d.Rule.Source == SourceOrg {
		return true
	}
	switch d.RuleID {
	case RuleOrgInvalid, RuleOrgNotAllowed, RuleOrgHTTPNotAllowed:
		return true
	}
	return strings.HasPrefix(d.RuleID, RuleOrgHookPrefix)
}

func (e *engine) setOrg(o *Org) error {
	layer, err := compileOrg(o)
	if cerr := e.change(false, func(st *state) (bool, error) {
		st.org = layer
		return false, nil
	}); cerr != nil {
		return cerr
	}
	return err
}

// compileOrg checks and compiles an Org. When a check fails, it returns a
// layer that denies all traffic, and the error.
func compileOrg(o *Org) (*orgState, error) {
	if o == nil || o.State == OrgNone {
		return nil, nil
	}
	info := *o
	info.Rules = nil
	info.DecisionHooks = nil
	failed := func(err error) (*orgState, error) {
		info.State = OrgInvalid
		return &orgState{info: info, failClosed: true}, fmt.Errorf("%w: organisation policy: %v", ErrInvalid, err)
	}
	switch o.State {
	case OrgInvalid, OrgExpired:
		return &orgState{info: info, failClosed: true}, nil
	case OrgActive:
	default:
		return failed(fmt.Errorf("unknown state %q", clipText(string(o.State))))
	}

	ol := &orgState{info: info}
	switch o.Mode {
	case "", OrgModeClosed:
		ol.closed = true
		ol.info.Mode = OrgModeClosed
	case OrgModeOpen:
	default:
		return failed(fmt.Errorf("the mode must be closed or open, not %q", clipText(string(o.Mode))))
	}
	for _, p := range []Preset{o.Preset, o.MaxPreset} {
		if p != "" && presetRank(p) < 0 {
			return failed(fmt.Errorf("unknown preset %q; use allow-all, balanced or deny-all", clipText(string(p))))
		}
	}
	if o.Preset != "" && o.MaxPreset != "" && presetRank(o.Preset) > presetRank(o.MaxPreset) {
		return failed(fmt.Errorf("the preset %s allows more than the maximum preset %s", o.Preset, o.MaxPreset))
	}
	ol.preset, ol.maxPreset = o.Preset, o.MaxPreset
	switch o.Approvals {
	case "", OrgApprovalsAllowed:
		ol.info.Approvals = OrgApprovalsAllowed
	case OrgApprovalsOff:
		ol.approvalsOff = true
	default:
		return failed(fmt.Errorf("approvals must be allowed or off, not %q", clipText(string(o.Approvals))))
	}

	if len(o.Rules) > maxOrgRules {
		return failed(fmt.Errorf("the policy has %d rules; the limit is %d", len(o.Rules), maxOrgRules))
	}
	ids := map[string]string{}
	for i, r := range o.Rules {
		c, err := compileOrgRule(r)
		if err != nil {
			return failed(fmt.Errorf("rule %d: %v", i+1, err))
		}
		if canon, dup := ids[c.ID]; dup {
			if canon == c.canon {
				continue // The same rule twice.
			}
			return failed(fmt.Errorf("rule %d has the ID %q of another rule", i+1, c.ID))
		}
		ids[c.ID] = c.canon
		ol.rules = append(ol.rules, c)
		ol.info.Rules = append(ol.info.Rules, cloneRule(c.Rule))
	}

	if len(o.DecisionHooks) > maxOrgHooks {
		return failed(fmt.Errorf("the policy has %d decision hooks; the limit is %d", len(o.DecisionHooks), maxOrgHooks))
	}
	for i, h := range o.DecisionHooks {
		if h == nil {
			return failed(fmt.Errorf("decision hook %d is missing", i+1))
		}
	}
	ol.hooks = slices.Clone(o.DecisionHooks)
	ol.info.DecisionHooks = slices.Clone(o.DecisionHooks)
	return ol, nil
}

// compileOrgRule compiles a rule of the organisation policy: it gets the
// source SourceOrg, it is locked, and an ID that the policy gives gets the
// prefix "org-".
func compileOrgRule(r Rule) (*cRule, error) {
	if r.Source != "" && r.Source != SourceOrg {
		return nil, fmt.Errorf("an organisation rule cannot have the source %q", clipText(string(r.Source)))
	}
	r.Source = SourceOrg
	r.Locked = true
	if r.ID != "" {
		r.ID = orgIDPrefix + r.ID
	}
	return compile(r, orgComputedPrefix, true)
}

// presetRank orders the presets: a higher rank allows more. It is -1 for
// a preset that is not known.
func presetRank(p Preset) int {
	switch p {
	case PresetDenyAll:
		return 0
	case PresetBalanced:
		return 1
	case PresetAllowAll:
		return 2
	}
	return -1
}

// effectivePreset is the preset that applies: the forced preset of the
// organisation, else the preset of the user, but never wider than the
// maximum preset of the organisation.
func (st *state) effectivePreset() Preset {
	if o := st.org; o != nil && !o.failClosed {
		if o.preset != "" {
			return o.preset
		}
		if o.maxPreset != "" && presetRank(st.preset) > presetRank(o.maxPreset) {
			return o.maxPreset
		}
	}
	return st.preset
}

// checkPreset returns an error that wraps ErrLocked when the organisation
// does not let the user choose the preset p. It accepts a nil layer.
func (o *orgState) checkPreset(p Preset) error {
	if o == nil || o.failClosed {
		return nil
	}
	if o.preset != "" && p != o.preset {
		return fmt.Errorf("%w: the organisation policy sets the preset %s", ErrLocked, o.preset)
	}
	if o.maxPreset != "" && presetRank(p) > presetRank(o.maxPreset) {
		return fmt.Errorf("%w: the organisation policy allows presets up to %s, and %s allows more", ErrLocked, o.maxPreset, p)
	}
	return nil
}

// ruleByID returns the organisation rule with the ID, or nil. It accepts
// a nil layer.
func (o *orgState) ruleByID(id string) *cRule {
	if o == nil {
		return nil
	}
	for _, r := range o.rules {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// invalidDecision is the decision for each request while the policy is not
// valid or expired.
func (o *orgState) invalidDecision(dest string) Decision {
	what := "is not valid"
	if o.info.State == OrgExpired {
		what = "has expired"
	}
	return Decision{
		Action:   Deny,
		RuleID:   RuleOrgInvalid,
		Reason:   fmt.Sprintf("The organisation policy %s, so Sandpit denies all network traffic, also to %s. Ask your administrator.", what, dest),
		Explicit: true,
	}
}

// findDeny returns the first organisation deny rule that matches the
// target: a network rule, or an HTTP rule at PhaseHTTP.
func (o *orgState) findDeny(t *target, req *Request, forms []string) *cRule {
	for _, r := range o.rules {
		if r.Action != Deny || r.Kind == KindHTTP && req.Phase != PhaseHTTP {
			continue
		}
		if _, ok := r.match(t); !ok {
			continue
		}
		if r.Kind == KindHTTP && !r.matchRequest(req.Method, forms) {
			continue
		}
		return r
	}
	return nil
}

// allowMatch tells if an organisation allow rule (network or HTTP) matches
// the target, by the host name or by an address.
func (o *orgState) allowMatch(t *target) bool {
	for _, r := range o.rules {
		if r.Action != Allow {
			continue
		}
		if _, ok := r.match(t); ok {
			return true
		}
	}
	return false
}

// allowsName tells if an organisation allow rule matches the host name on
// the port. An address pattern does not count.
func (o *orgState) allowsName(name string, port uint16) bool {
	t := target{name: name, port: port}
	for _, r := range o.rules {
		if r.Action != Allow {
			continue
		}
		if _, ok, byName := r.matchBy(&t); ok && byName {
			return true
		}
	}
	return false
}

// allowsAddrs tells if an organisation allow rule matches each address on
// the port.
func (o *orgState) allowsAddrs(ips []netip.Addr, port uint16) (netip.Addr, bool) {
	for _, a := range ips {
		if !o.allowMatch(&target{ips: []netip.Addr{a}, port: port}) {
			return a, false
		}
	}
	return netip.Addr{}, true
}

// nameAllowed tells if an organisation allow rule can match the name on
// some port. The DNS filter uses it.
func (o *orgState) nameAllowed(name string) bool {
	for _, r := range o.rules {
		if r.Action != Allow {
			continue
		}
		for i := range r.pats {
			if r.pats[i].matchName(name) {
				return true
			}
		}
	}
	return false
}

// narrowHTTP applies the HTTP allow rules of the organisation to a request
// at PhaseHTTP. When such rules match the host, one of them must allow the
// method and the path. It returns a deny and true when none does.
func (o *orgState) narrowHTTP(req *Request, t *target, forms []string) (Decision, bool) {
	if req.Phase != PhaseHTTP {
		return Decision{}, false
	}
	found := false
	for _, r := range o.rules {
		if r.Action != Allow || r.Kind != KindHTTP {
			continue
		}
		if _, ok := r.match(t); !ok {
			continue
		}
		if r.matchRequest(req.Method, forms) {
			return Decision{}, false
		}
		found = true
	}
	if !found {
		return Decision{}, false
	}
	return Decision{
		Action:    Deny,
		RuleID:    RuleOrgHTTPNotAllowed,
		Reason:    fmt.Sprintf("The HTTP rules of the organisation policy for %s do not allow %s.", t.String(), describe("this request", req)),
		Explicit:  true,
		HTTPRules: true,
	}, true
}

// notAllowed is the deny of a target that the organisation policy does not
// allow in the closed mode.
func notAllowed(why string) Decision {
	return Decision{
		Action:   Deny,
		RuleID:   RuleOrgNotAllowed,
		Reason:   "The organisation policy allows only the destinations that its rules allow. " + why,
		Explicit: true,
	}
}

// orgDecision runs the organisation layer (step 1) for a request:
//
//  1. A policy that is not valid or that expired denies.
//  2. An organisation deny rule that matches denies.
//  3. When no organisation allow rule matches the target, the decision
//     hooks of the organisation run. A deny denies. The first allow lets
//     the target pass; hook is then that allow.
//  4. In the closed mode, a target that no organisation allow rule or hook
//     allows is denied.
//  5. At PhaseHTTP, the HTTP allow rules of the organisation narrow the
//     request.
//
// The gateway and host services keep their built-in rules: steps 3 and 4
// do not apply to them. It returns true when the layer made the decision.
func (e *engine) orgDecision(ctx context.Context, st *state, req *Request, t *target, forms []string) (d Decision, hook *Decision, decided bool) {
	o := st.org
	if o == nil {
		return Decision{}, nil, false
	}
	dest := t.String()
	if o.failClosed {
		return o.invalidDecision(dest), nil, true
	}
	if r := o.findDeny(t, req, forms); r != nil {
		return Decision{
			Action:   Deny,
			RuleID:   r.ID,
			Rule:     ruleCopy(r),
			Reason:   fmt.Sprintf("Rule %s of the organisation policy denies %s.", r.ID, describe(dest, req)),
			Explicit: true,
		}, nil, true
	}
	builtin := t.gateway || t.hostServices
	allowed := o.allowMatch(t)
	if !allowed && !builtin {
		for _, h := range o.hooks {
			a, reason := runHook(ctx, h, hookRequest(*req, t))
			if a != Allow && a != Deny {
				continue
			}
			hd := Decision{
				Action:   a,
				RuleID:   RuleOrgHookPrefix + h.Name(),
				Reason:   fmt.Sprintf("The decision hook %s of the organisation policy %s %s.", h.Name(), pastTense(a), describe(dest, req)),
				Explicit: true,
			}
			if reason != "" {
				hd.Reason += " " + reason
			}
			if a == Deny {
				return hd, nil, true
			}
			hook = &hd
			break
		}
	}
	if o.closed && !allowed && hook == nil && !builtin {
		return notAllowed(fmt.Sprintf("No rule of it allows %s.", dest)), nil, true
	}
	if d, ok := o.narrowHTTP(req, t, forms); ok {
		return d, nil, true
	}
	return Decision{}, hook, false
}

// orgFinal checks a decision of the local steps in the closed mode against
// the destination that the gateway dials. For a decision by address (and a
// target with no host name), the gateway dials the addresses of the
// target, so an organisation allow rule must match each of them. Else the
// gateway dials the host name, so an organisation allow rule must match
// the name: an address that the guest chose does not count. An allow of an
// organisation decision hook passes, because the hook saw the host name
// and the address.
//
// An explicit deny stays as it is. A deny that is not explicit, for
// example the default of the preset, gets the same check: the gateway can
// replace such a deny with an implicit allow, and the closed mode must
// also apply to that allow. A deny for a destination that the organisation
// policy does not allow becomes RuleOrgNotAllowed, which is explicit.
func (st *state) orgFinal(t *target, d Decision, byHook bool) Decision {
	o := st.org
	if o == nil || !o.closed || byHook || t.gateway || t.hostServices {
		return d
	}
	if d.Action == Deny && d.Explicit {
		return d
	}
	if d.ByAddress || t.name == "" {
		if a, ok := o.allowsAddrs(t.ips, t.port); !ok {
			if d.Action == Deny {
				return notAllowed(fmt.Sprintf("No rule of it allows the address %s.", a))
			}
			return notAllowed(fmt.Sprintf("The gateway connects to the address %s for this request, and no rule of the organisation policy allows that address.", a))
		}
		return d
	}
	if !o.allowsName(t.name, t.port) {
		if d.Action == Deny {
			return notAllowed(fmt.Sprintf("No rule of it allows the host name of %s.", t.String()))
		}
		return notAllowed(fmt.Sprintf("The gateway connects to %s by its host name, and no rule of the organisation policy allows that name.", t.String()))
	}
	return d
}

// checkLocalAllow returns an error that wraps ErrLocked when a new local
// allow rule can be shown to have no effect: an organisation network deny
// rule covers one of its patterns, or, in the closed mode, no organisation
// allow rule can match one of its patterns. Wildcard patterns are
// accepted; the engine applies the organisation rules to them at each
// decision. A group rule is refused only when none of its hosts can have an
// effect. It accepts a nil layer.
func (o *orgState) checkLocalAllow(c *cRule) error {
	if o == nil || o.failClosed || c.Action != Allow {
		return nil
	}
	var first error
	for i := range c.pats {
		err := o.checkLocalPattern(&c.pats[i])
		if err == nil && c.Kind == KindGroup {
			return nil
		}
		if err != nil && c.Kind != KindGroup {
			return err
		}
		if first == nil {
			first = err
		}
	}
	return first
}

// checkLocalPattern is checkLocalAllow for one host pattern.
func (o *orgState) checkLocalPattern(p *Pattern) error {
	if r := o.denies(p); r != nil {
		return fmt.Errorf("%w: rule %s of the organisation policy denies %s, so a local rule cannot allow it", ErrLocked, r.ID, p.String())
	}
	if o.closed && !o.mayAllow(p) {
		return fmt.Errorf("%w: the organisation policy allows only the destinations that its rules allow, and no rule of it allows %s", ErrLocked, p.String())
	}
	return nil
}

// denies returns the organisation network deny rule that covers the
// pattern p on each port of p, or nil. Only an exact host name, an IP
// address or a CIDR range can be covered.
func (o *orgState) denies(p *Pattern) *cRule {
	if p.Wildcard != "" {
		return nil
	}
	for _, r := range o.rules {
		if r.Action != Deny || r.Kind != KindNetwork {
			continue
		}
		for i := range r.pats {
			if covers(&r.pats[i], p) {
				return r
			}
		}
	}
	return nil
}

// covers tells if the pattern q matches each destination that the exact
// pattern p matches.
func covers(q, p *Pattern) bool {
	if q.Port != 0 && q.Port != p.Port {
		return false
	}
	switch {
	case p.IsIP() && q.IsIP():
		return q.Prefix.Bits() <= p.Prefix.Bits() && q.Prefix.Contains(p.Prefix.Addr())
	case p.IsIP():
		return p.Prefix.IsSingleIP() && q.matchAddr(p.Prefix.Addr())
	default:
		return !q.IsIP() && q.matchName(p.Host)
	}
}

// mayAllow tells if, in the closed mode, the local allow pattern p can
// match a destination that the organisation policy allows.
func (o *orgState) mayAllow(p *Pattern) bool {
	if p.Wildcard != "" || len(o.hooks) > 0 || !p.IsIP() && p.Host == netconf.HostName {
		return true
	}
	for _, r := range o.rules {
		if r.Action != Allow {
			continue
		}
		for i := range r.pats {
			q := &r.pats[i]
			if q.Port != 0 && p.Port != 0 && q.Port != p.Port {
				continue
			}
			switch {
			case !p.IsIP():
				// A host name: the gateway dials it by name, so only a
				// name pattern of the organisation counts.
				if !q.IsIP() && q.matchName(p.Host) {
					return true
				}
			case q.IsIP():
				if q.Prefix.Overlaps(p.Prefix) {
					return true
				}
			case q.Wildcard == wildAll:
				if !p.Prefix.IsSingleIP() || q.matchAddr(p.Prefix.Addr()) {
					return true
				}
			}
		}
	}
	return false
}
