package policy

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// target is the normalised destination of a request.
type target struct {
	// name is the host name, or "" when only the address is known.
	name string
	// ips are the known addresses, with no zone and no IPv4 mapping: the IP
	// literal of the host, and the destination address.
	ips  []netip.Addr
	port uint16
	// hostServices is true for host.sandpit.internal.
	hostServices bool
	// gateway is true for the addresses of the sandbox network itself.
	gateway bool
}

// newTarget normalises a destination. It returns false when the host is not
// valid, or when there is no host and no address.
func newTarget(host string, ip netip.Addr, port uint16) (target, bool) {
	t := target{port: port}
	if host != "" {
		name, hip, ok := normaliseHost(host)
		if !ok {
			return t, false
		}
		if hip.IsValid() {
			t.ips = append(t.ips, hip)
		} else {
			t.name = name
		}
	}
	if ip.IsValid() {
		ip = ip.WithZone("").Unmap()
		if len(t.ips) == 0 || t.ips[0] != ip {
			t.ips = append(t.ips, ip)
		}
	}
	if t.name == "" && len(t.ips) == 0 {
		return t, false
	}
	switch t.name {
	case netconf.GatewayName:
		t.gateway = true
	case netconf.HostName:
		t.hostServices = true
	}
	for _, a := range t.ips {
		if netconf.GuestPrefix.Contains(a) {
			t.gateway = true
		}
		if a == netconf.HostServicesIP {
			t.hostServices = true
		}
	}
	if t.hostServices {
		// The destination is the host service, whatever name the guest sent.
		t.name = netconf.HostName
	}
	return t, true
}

// hostServicesMismatch tells if the guest sent host.sandpit.internal with
// another destination address. In the guest, the name is always
// netconf.HostServicesIP, so another address means that the guest changed
// its name resolution.
func hostServicesMismatch(req *Request) bool {
	if !req.IP.IsValid() || req.IP.WithZone("").Unmap() == netconf.HostServicesIP {
		return false
	}
	name, _, ok := normaliseHost(req.Host)
	return ok && name == netconf.HostName
}

// String returns "host:port" for messages.
func (t *target) String() string {
	host := t.name
	if host == "" && len(t.ips) > 0 {
		host = t.ips[0].String()
		if t.ips[0].Is6() && t.port != 0 {
			host = "[" + host + "]"
		}
	}
	if t.port == 0 {
		return host
	}
	return host + ":" + strconv.Itoa(int(t.port))
}

// eachRule calls fn for each rule that applies to the sandbox: the
// organisation rules, the user, approval and env rules, the template rules
// of the sandbox, then the rules of the preset that applies. No preset
// applies to a sandbox whose kit rules replace it. The kit rules are not in
// the list: see kit.go. For a group rule, it calls fn for each part of the
// rule. It stops when fn returns false.
func (st *state) eachRule(sandbox string, fn func(*cRule) bool) {
	if st.org != nil {
		for _, r := range st.org.rules {
			if !fn(r) {
				return
			}
		}
	}
	for _, r := range st.file {
		if r.applies(sandbox) && !r.each(fn) {
			return
		}
	}
	if sandbox != "" {
		for _, r := range st.template[sandbox] {
			if !fn(r) {
				return
			}
		}
	}
	if st.effectivePreset() == PresetBalanced && !st.kitOf(sandbox).replacesPreset() {
		for _, r := range balancedPreset().rules {
			if !fn(r) {
				return
			}
		}
	}
}

// rank orders rules that match with the same specificity: an organisation
// rule first, then a sandbox rule before a global rule, then user, env,
// approval, template and preset rules. A rank is less than 16 (see
// bestRule).
func rank(r *cRule) int {
	if r.Source == SourceOrg {
		return 15
	}
	n := 0
	if r.Sandbox != "" {
		n += 8
	}
	switch r.Source {
	case SourceUser:
		n += 4
	case SourceEnv:
		n += 3
	case SourceApproval:
		n += 2
	case SourceTemplate:
		n++
	}
	return n
}

// bestRule returns the matching rule with the most specific pattern.
func (st *state) bestRule(sandbox string, match func(*cRule) (int, bool)) *cRule {
	var best *cRule
	bestScore := 0
	st.eachRule(sandbox, func(r *cRule) bool {
		s, ok := match(r)
		if !ok {
			return true
		}
		if score := s*16 + rank(r); best == nil || score > bestScore {
			best, bestScore = r, score
		}
		return true
	})
	return best
}

func (st *state) findDeny(sandbox string, t *target, req *Request, forms []string) *cRule {
	var found *cRule
	st.eachRule(sandbox, func(r *cRule) bool {
		if r.Action != Deny || r.Kind == KindHTTP && req.Phase != PhaseHTTP {
			return true
		}
		if _, ok := r.match(t); !ok {
			return true
		}
		if r.Kind == KindHTTP && !r.matchRequest(req.Method, forms) {
			return true
		}
		found = r
		return false
	})
	return found
}

// findDeniedAddr returns the first network deny rule with an IP or CIDR
// pattern that matches ip on the port, in the scope of findDeny. It runs
// only the deny step, so a preset default never counts.
func (st *state) findDeniedAddr(sandbox string, ip netip.Addr, port uint16) *cRule {
	var found *cRule
	st.eachRule(sandbox, func(r *cRule) bool {
		if r.Action != Deny || r.Kind != KindNetwork {
			return true
		}
		if _, ok := r.matchIPOnly(ip, port); !ok {
			return true
		}
		found = r
		return false
	})
	return found
}

func (e *engine) deniedAddr(sandbox string, ip netip.Addr, port uint16) *Rule {
	if !ip.IsValid() {
		return nil
	}
	st := e.snapshot()
	ip = ip.WithZone("").Unmap()
	if st.org != nil && st.org.failClosed {
		// The organisation policy is not valid: each address is denied.
		return &Rule{
			ID:     RuleOrgInvalid,
			Action: Deny,
			Kind:   KindNetwork,
			Hosts:  []string{ip.String()},
			Source: SourceOrg,
			Locked: true,
		}
	}
	if r := st.findDeniedAddr(sandbox, ip, port); r != nil {
		return ruleCopy(r)
	}
	if r := st.kitOf(sandbox).findDeniedAddr(ip, port); r != nil {
		return ruleCopy(r)
	}
	return nil
}

// decideAddrs applies the deny rules and the HTTP rules of the addresses
// that the gateway dials for a host name to the decision for the name. See
// Engine.DecideAddrs.
func (e *engine) decideAddrs(req Request, addrs []netip.Addr, base Decision) Decision {
	if base.Action != Allow || base.ByAddress || len(addrs) == 0 {
		return base
	}
	// The address that the guest chose (req.IP) does not count: the
	// gateway does not dial it.
	t, ok := newTarget(req.Host, netip.Addr{}, req.Port)
	if !ok || t.name == "" || t.hostServices || t.gateway {
		return base
	}
	st := e.snapshot()
	if st.org != nil && st.org.failClosed {
		return st.org.invalidDecision(t.String())
	}
	var forms []string
	if req.Phase == PhaseHTTP {
		forms = requestPathForms(req.Path)
	}
	out := base
	k := st.kitOf(req.Sandbox)
	// When the name has HTTP allow rules, base already names the rule (or
	// the approval) that allows the request.
	nameAllows, _ := st.httpRules(req.Sandbox, &t)
	if base.bounded {
		// The rules of the name allowed the request already.
		nameAllows = nil
	}
	for _, a := range addrs {
		a = a.WithZone("").Unmap()
		if !a.IsValid() {
			continue
		}
		at := target{name: t.name, ips: []netip.Addr{a}, port: t.port}
		// 2. Deny rules. A deny rule always wins. The kit deny rules of
		// the current phase come next.
		r := st.findDeny(req.Sandbox, &at, &req, forms)
		if r == nil {
			r = k.findDeny(&at, &req, forms)
		}
		if r != nil {
			return Decision{
				Action:   Deny,
				RuleID:   r.ID,
				Rule:     ruleCopy(r),
				Reason:   fmt.Sprintf("%s denies %s: %s resolves to %s.", ruleText(r), describe(t.String(), &req), t.name, a),
				Explicit: r.Source != SourcePreset,
			}
		}
		// 1. The HTTP allow rules of the organisation for the name and
		// the address.
		if st.org != nil {
			if d, ok := st.org.narrowHTTP(&req, &at, forms); ok {
				d.Reason += fmt.Sprintf(" %s resolves to %s.", t.name, a)
				return d
			}
		}
		// 4. The HTTP rules of the name and of the address.
		nt := at
		if base.bounded {
			nt.name = "" // Only the rules of the address remain.
		}
		d := e.narrow(st, &req, &nt, forms, base)
		if d.Action != Allow {
			d.Reason += fmt.Sprintf(" %s resolves to %s.", t.name, a)
			return d
		}
		if (d.HTTPRules || k.httpDenies(&at)) && !out.HTTPRules {
			out.HTTPRules = true
		}
		if len(nameAllows) == 0 && d.RuleID != base.RuleID && out.RuleID == base.RuleID {
			// The HTTP rule of the address that allows the request.
			out.RuleID, out.Rule, out.Reason, out.Explicit = d.RuleID, d.Rule, d.Reason, d.Explicit
		}
	}
	return out
}

// findAllow returns the network allow rule for the target. It does not
// return a bounded rule: see findBounded.
func (st *state) findAllow(sandbox string, t *target) *cRule {
	return st.bestRule(sandbox, func(r *cRule) (int, bool) {
		if r.Action != Allow || r.Kind != KindNetwork || r.Bounded {
			return 0, false
		}
		return r.match(t)
	})
}

// findBounded returns the bounded network allow rule for the target, or nil.
// The caller checked that no other network rule allows the target (see
// groups.go). The allow-all preset allows each target, so the bounded rules
// do not count there.
func (st *state) findBounded(sandbox string, t *target) *cRule {
	if t.name == "" || st.effectivePreset() == PresetAllowAll && st.kitOf(sandbox) == nil {
		return nil
	}
	return st.bestRule(sandbox, func(r *cRule) (int, bool) {
		if r.Action != Allow || r.Kind != KindNetwork || !r.Bounded {
			return 0, false
		}
		return r.match(t)
	})
}

// boundedAllow is the decision of the bounded network rules for the target:
// an allow at PhaseConnection, which has HTTPRules, and an allow for a
// request that an HTTP allow rule allows. That can be a bounded rule of a
// group or of the preset, or an HTTP rule of the user, which adds requests
// to the bounded rules. It returns false when the bounded rules do not allow
// the request.
func (st *state) boundedAllow(req *Request, t *target, forms []string) (Decision, bool) {
	r := st.findBounded(req.Sandbox, t)
	if r == nil {
		return Decision{}, false
	}
	dest := t.String()
	if req.Phase != PhaseHTTP {
		d := allowDecision(r, dest)
		d.Reason += " It allows only some HTTP requests to this host. The gateway checks each request."
		d.HTTPRules, d.bounded = true, true
		return d, true
	}
	dt := *t
	dt.ips = nil // The gateway dials the name.
	var h *cRule
	st.eachRule(req.Sandbox, func(x *cRule) bool {
		if x.Kind != KindHTTP || x.Action != Allow || x.Source == SourceOrg {
			return true
		}
		if _, ok := x.match(&dt); ok && x.matchRequest(req.Method, forms) {
			h = x
			return false
		}
		return true
	})
	if h == nil {
		return Decision{}, false
	}
	d := allowDecision(h, describe(dest, req))
	d.HTTPRules, d.bounded = true, true
	return d, true
}

// boundedDeny is the default deny for a request to a host of which the
// bounded rule r allows only some requests. It is not explicit: no rule
// matches the request.
func boundedDeny(r *cRule, t *target, req *Request) Decision {
	return Decision{
		Action:    Deny,
		RuleID:    RuleHTTPNarrowed,
		Reason:    fmt.Sprintf("%s allows only some HTTP requests to %s, and not %s.", ruleText(r), t.String(), describe("this request", req)),
		HTTPRules: true,
	}
}

// findPrivateAllow returns an IP or CIDR allow rule for each private
// address, or nil when one address has no such rule.
func (st *state) findPrivateAllow(sandbox string, ips []netip.Addr, port uint16) *cRule {
	var first *cRule
	for _, ip := range ips {
		r := st.bestRule(sandbox, func(r *cRule) (int, bool) {
			if r.Action != Allow || r.Kind != KindNetwork {
				return 0, false
			}
			return r.matchIPOnly(ip, port)
		})
		if r == nil {
			return nil
		}
		if first == nil {
			first = r
		}
	}
	return first
}

func (st *state) findHostServices(sandbox string, port uint16) *cRule {
	var found *cRule
	st.eachRule(sandbox, func(r *cRule) bool {
		if r.Action == Allow && r.Kind == KindNetwork && r.matchExactName(netconf.HostName, port) {
			found = r
			return false
		}
		return true
	})
	return found
}

// httpRules returns the HTTP allow rules for the target, and tells if any
// HTTP rule applies to it. Bounded HTTP rules do not count: they never
// narrow an allow (see groups.go).
func (st *state) httpRules(sandbox string, t *target) (allows []*cRule, found bool) {
	st.eachRule(sandbox, func(r *cRule) bool {
		if r.Kind != KindHTTP || r.Bounded {
			return true
		}
		if _, ok := r.match(t); !ok {
			return true
		}
		found = true
		if r.Action == Allow {
			allows = append(allows, r)
		}
		return true
	})
	return allows, found
}

// approvalsOn tells if the proxy can ask the user. The organisation policy
// can turn approvals off.
func (e *engine) approvalsOn(st *state) bool {
	if o := st.org; o != nil && (o.failClosed || o.approvalsOff) {
		return false
	}
	return e.opts.Approvals != nil && e.opts.Approvals()
}

// ruleCopy returns a copy of the rule for a decision. For a part of a group
// rule, it is the group rule.
func ruleCopy(r *cRule) *Rule {
	if r.parent != nil {
		r = r.parent
	}
	c := cloneRule(r.Rule)
	return &c
}

func (e *engine) decide(ctx context.Context, req Request) Decision {
	t, ok := newTarget(req.Host, req.IP, req.Port)
	if !ok {
		return Decision{
			Action: Deny,
			RuleID: RuleInvalidRequest,
			Reason: "The request has no valid host name or IP address.",
		}
	}
	st := e.snapshot()
	var forms []string
	if req.Phase == PhaseHTTP {
		forms = requestPathForms(req.Path)
	}

	// 1. The organisation layer. Local rules cannot widen it.
	d, orgHook, decided := e.orgDecision(ctx, st, &req, &t, forms)
	if decided {
		return d
	}
	d = e.decideLocal(ctx, st, &req, &t, forms, orgHook)
	return st.orgFinal(&t, d, orgHook != nil)
}

// decideLocal runs steps 2 to 6 for a request that the organisation layer
// lets pass. orgHook is the allow of a decision hook of the organisation,
// or nil. For a sandbox with kit rules, the kit rules of the current phase
// also apply, and the default deny of the kits replaces the preset (see
// kit.go).
func (e *engine) decideLocal(ctx context.Context, st *state, reqp *Request, tp *target, forms []string, orgHook *Decision) Decision {
	req, t := *reqp, *tp
	dest := t.String()
	k := st.kitOf(req.Sandbox)

	// 2. Deny rules. A deny rule always wins. The kit deny rules of the
	// current phase come next.
	r := st.findDeny(req.Sandbox, &t, &req, forms)
	if r == nil {
		r = k.findDeny(&t, &req, forms)
	}
	if r != nil {
		return Decision{
			Action:   Deny,
			RuleID:   r.ID,
			Rule:     ruleCopy(r),
			Reason:   fmt.Sprintf("%s denies %s.", ruleText(r), describe(dest, &req)),
			Explicit: r.Source != SourcePreset,
		}
	}

	// 3. The built-in blocks: the sandbox network, host services and
	// private addresses.
	if t.gateway {
		return Decision{
			Action: Deny,
			RuleID: RuleGateway,
			Reason: fmt.Sprintf("%s is an address of the sandbox network. It cannot be a destination.", dest),
		}
	}
	if t.hostServices {
		if hostServicesMismatch(&req) {
			return Decision{
				Action: Deny,
				RuleID: RuleHostServices,
				Reason: fmt.Sprintf("%s is %s in the sandbox, not %s.", netconf.HostName, netconf.HostServicesIP, req.IP.WithZone("").Unmap()),
			}
		}
		r := st.findHostServices(req.Sandbox, t.port)
		if r == nil {
			return Decision{
				Action: Deny,
				RuleID: RuleHostServices,
				Reason: fmt.Sprintf("Host services need a rule that allows %s:%d.", netconf.HostName, t.port),
			}
		}
		return k.markHTTP(&t, e.narrow(st, &req, &t, forms, allowDecision(r, dest)))
	}
	if isLocalhostName(t.name) {
		return Decision{
			Action: Deny,
			RuleID: RulePrivateAddress,
			Reason: fmt.Sprintf("%s is a loopback name. %s", t.name, noRule),
		}
	}
	var private []netip.Addr
	for _, a := range t.ips {
		if a.IsUnspecified() {
			// A connection to it goes to a loopback address of the host,
			// which another rule can deny.
			return Decision{
				Action: Deny,
				RuleID: RulePrivateAddress,
				Reason: fmt.Sprintf("%s is %s", a, PrivateText(a)),
			}
		}
		if isPrivate(a) {
			private = append(private, a)
		}
	}
	if len(private) > 0 {
		r := st.findPrivateAllow(req.Sandbox, private, t.port)
		if r == nil {
			return Decision{
				Action: Deny,
				RuleID: RulePrivateAddress,
				Reason: fmt.Sprintf("%s is %s", private[0], PrivateText(private[0])),
			}
		}
		d := allowDecision(r, dest)
		d.ByAddress = true
		return k.markHTTP(&t, e.narrow(st, &req, &t, forms, d))
	}

	// 4. Network allow rules, then HTTP rules. The kit allow rules of the
	// current phase come first.
	if k != nil {
		if d, ok := e.kitAllow(st, k, &req, &t, forms); ok {
			return d
		}
	}
	if r := st.findAllow(req.Sandbox, &t); r != nil {
		d := allowDecision(r, dest)
		_, _, byName := r.matchBy(&t)
		d.ByAddress = !byName
		dt := dialTarget(&t, d)
		return k.markHTTP(dt, e.narrow(st, &req, dt, forms, d))
	}

	// 5. Decision hooks. A decision hook of the organisation that allowed
	// the target in step 1 counts first, as an organisation allow rule.
	if orgHook != nil {
		dt := dialTarget(&t, *orgHook)
		return k.markHTTP(dt, e.narrow(st, &req, dt, forms, *orgHook))
	}

	// The rules of the groups and of the preset that allow only some
	// requests to a host. A request that they do not allow gets the decision
	// of the steps below.
	bounded := st.findBounded(req.Sandbox, &t)
	if bounded != nil {
		if d, ok := st.boundedAllow(&req, &t, forms); ok {
			return k.markHTTP(dialTarget(&t, d), d)
		}
	}
	for _, h := range e.opts.Hooks {
		a, reason := runHook(ctx, h, hookRequest(req, &t))
		if a != Allow && a != Deny {
			continue
		}
		d := Decision{
			Action: a,
			RuleID: RuleHookPrefix + h.Name(),
			Reason: fmt.Sprintf("The decision hook %s %s %s.", h.Name(), pastTense(a), dest),
		}
		if reason != "" {
			d.Reason += " " + reason
		}
		if a == Deny {
			return d
		}
		dt := dialTarget(&t, d)
		return k.markHTTP(dt, e.narrow(st, &req, dt, forms, d))
	}

	// 6. The default of the preset, or the default deny of the kits.
	if k.replacesPreset() {
		d := e.kitDefault(st, k, &req, &t)
		if d.Action == Deny && bounded != nil {
			return boundedDeny(bounded, &t, &req)
		}
		return d
	}
	// With added kit rules, no one is asked in the install phase, so that
	// the install cannot wait for a person.
	installing := k != nil && k.phase == KitPhaseInstall
	preset := st.effectivePreset()
	switch {
	case preset == PresetAllowAll:
		d := Decision{
			Action: Allow,
			RuleID: RulePresetAllowAll,
			Rule:   ptr(cloneRule(allowAllRule)),
			Reason: fmt.Sprintf("The allow-all preset allows %s.", dest),
		}
		dt := dialTarget(&t, d)
		return k.markHTTP(dt, e.narrow(st, &req, dt, forms, d))
	case e.approvalsOn(st) && !installing:
		d := Decision{
			Action: Ask,
			RuleID: RulePresetDefault,
			Reason: fmt.Sprintf("No rule allows %s. The user must approve the connection.", dest),
		}
		if req.Phase == PhaseConnection {
			dt := dialTarget(&t, d)
			_, d.HTTPRules = st.httpRules(req.Sandbox, dt)
			d = k.markHTTP(dt, d)
		}
		return d
	case bounded != nil:
		return boundedDeny(bounded, &t, &req)
	default:
		reason := withGroupHint(fmt.Sprintf("No rule allows %s, and the %s preset denies all other destinations.", dest, preset), &t, &req)
		if installing && e.approvalsOn(st) {
			reason += " The user is not asked during the install phase of the kits."
		}
		return Decision{Action: Deny, RuleID: RulePresetDefault, Reason: reason}
	}
}

// withGroupHint adds the names of the groups that have the target to the
// reason of a default deny.
func withGroupHint(reason string, t *target, req *Request) string {
	path := ""
	if req.Phase == PhaseHTTP {
		path = req.Path
	}
	if h := GroupHint(t.name, t.port, path); h != "" {
		return reason + " " + h
	}
	return reason
}

// allowDecision is the decision of a network allow rule.
func allowDecision(r *cRule, dest string) Decision {
	d := Decision{
		Action:   Allow,
		RuleID:   r.ID,
		Rule:     ruleCopy(r),
		Explicit: r.Source != SourcePreset,
	}
	switch {
	case r.Source == SourcePreset:
		d.Reason = fmt.Sprintf("The balanced preset allows %s (rule %s).", dest, r.ID)
	case r.group != "":
		d.Reason = fmt.Sprintf("Rule %s allows %s (group %s).", r.ID, dest, r.group)
	default:
		d.Reason = fmt.Sprintf("Rule %s allows %s.", r.ID, dest)
	}
	return d
}

// dialTarget is the target whose HTTP rules apply to the decision d. The
// gateway dials a host name by name, unless d is ByAddress (see
// Decision.ByAddress): the address that the guest chose then does not
// count, because the gateway does not dial it, and the guest controls it.
// The gateway applies the rules of the addresses that it resolves for the
// name with DecideAddrs. The deny rules (step 2) still match the address
// that the guest chose.
func dialTarget(t *target, d Decision) *target {
	if d.ByAddress || t.name == "" || len(t.ips) == 0 {
		return t
	}
	nt := *t
	nt.ips = nil
	return &nt
}

// narrow applies the HTTP rules to a network allow. At PhaseConnection it
// only sets HTTPRules. At PhaseHTTP, when local HTTP allow rules apply to
// the host, one of them must allow the method and the path. The
// organisation layer already applied the HTTP allow rules of the
// organisation (orgState.narrowHTTP), so a local HTTP rule can only narrow
// them more. When only organisation HTTP allow rules apply, the decision
// names the one that allows the request.
func (e *engine) narrow(st *state, req *Request, t *target, forms []string, base Decision) Decision {
	allows, found := st.httpRules(req.Sandbox, t)
	base.HTTPRules = found
	if req.Phase != PhaseHTTP || len(allows) == 0 {
		return base
	}
	local := slices.DeleteFunc(slices.Clone(allows), func(r *cRule) bool { return r.Source == SourceOrg })
	if len(local) > 0 {
		allows = local
	}
	for _, r := range allows {
		if r.matchRequest(req.Method, forms) {
			return Decision{
				Action:    Allow,
				RuleID:    r.ID,
				Rule:      ruleCopy(r),
				Reason:    fmt.Sprintf("HTTP rule %s allows %s.", r.ID, describe(t.String(), req)),
				Explicit:  true,
				HTTPRules: true,
				ByAddress: base.ByAddress,
			}
		}
	}
	if len(local) == 0 {
		// Only organisation rules apply, and the organisation layer
		// checks them first. This keeps the deny if it did not.
		return Decision{
			Action:    Deny,
			RuleID:    RuleOrgHTTPNotAllowed,
			Reason:    fmt.Sprintf("The HTTP rules of the organisation policy for %s do not allow %s.", t.String(), describe("this request", req)),
			Explicit:  true,
			HTTPRules: true,
		}
	}
	return Decision{
		Action:    Deny,
		RuleID:    RuleHTTPNarrowed,
		Reason:    fmt.Sprintf("The HTTP rules for %s do not allow %s.", t.String(), describe("this request", req)),
		Explicit:  true,
		HTTPRules: true,
	}
}

// describe adds the method and the path of an HTTP request to a
// destination, for messages.
func describe(dest string, req *Request) string {
	if req.Phase != PhaseHTTP {
		return dest
	}
	p := stripQuery(req.Path)
	if p == "" {
		p = "/"
	}
	return fmt.Sprintf("%s %s (%s)", safeText(req.Method, 16), safeText(p, 200), dest)
}

// safeText removes control characters from untrusted text and limits its
// length.
func safeText(s string, max int) string {
	if len(s) > max {
		s = s[:max] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			return '?'
		}
		return r
	}, s)
}

func pastTense(a Action) string {
	if a == Deny {
		return "denied"
	}
	return "allowed"
}

func ptr[T any](v T) *T { return &v }

// dnsStep is the result of the rules of the DNS filter for a name.
type dnsStep int

const (
	// dnsRefuse: a rule or a built-in block refuses the name.
	dnsRefuse dnsStep = iota
	// dnsResolve: the rules let the name resolve.
	dnsResolve
	// dnsUnmatched: no rule lets the name resolve. A decision hook can
	// allow it (see decideDNS).
	dnsUnmatched
)

func (e *engine) dnsAllowed(sandbox, name string) bool {
	step, _, _ := e.dnsRules(sandbox, name)
	return step == dnsResolve
}

// dnsRules applies the rules of the DNS filter to a name. It returns the
// result, the normalised name and the state that it used.
func (e *engine) dnsRules(sandbox, name string) (dnsStep, string, *state) {
	n, ip, ok := normaliseHost(name)
	if !ok || ip.IsValid() {
		return dnsRefuse, "", nil
	}
	if n == netconf.HostName || n == netconf.GatewayName {
		return dnsResolve, n, nil
	}
	if isLocalhostName(n) {
		return dnsRefuse, n, nil
	}
	st := e.snapshot()
	if o := st.org; o != nil {
		if o.failClosed {
			return dnsRefuse, n, st
		}
		// In the closed mode, an organisation allow rule must be able to
		// match the name, unless a decision hook of the organisation
		// can allow it.
		if o.closed && !o.nameAllowed(n) && len(o.hooks) == 0 {
			return dnsRefuse, n, st
		}
	}
	k := st.kitOf(sandbox)
	denied := k.deniesName(n)
	st.eachRule(sandbox, func(r *cRule) bool {
		if denied || r.Action != Deny || r.Kind != KindNetwork {
			return !denied
		}
		for i := range r.pats {
			if p := &r.pats[i]; p.Port == 0 && p.matchName(n) {
				denied = true
				return false
			}
		}
		return true
	})
	if denied {
		return dnsRefuse, n, st
	}
	switch {
	case k.allowsName(n):
		return dnsResolve, n, st
	case k.replacesPreset():
		// The preset does not apply. The user is asked only in the
		// runtime phase.
		if k.phase == KitPhaseRuntime && e.approvalsOn(st) {
			return dnsResolve, n, st
		}
	case st.effectivePreset() == PresetAllowAll || e.approvalsOn(st):
		return dnsResolve, n, st
	}
	allowed := false
	st.eachRule(sandbox, func(r *cRule) bool {
		if r.Action != Allow || r.Kind != KindNetwork {
			return true
		}
		for i := range r.pats {
			if r.pats[i].matchName(n) {
				allowed = true
				return false
			}
		}
		return true
	})
	if allowed {
		return dnsResolve, n, st
	}
	return dnsUnmatched, n, st
}

// decideDNS is dnsAllowed with the decision hooks. The hooks run only for
// a name that no rule lets resolve, so that a hook can widen the DNS
// filter but never narrow it: a hook that refuses port 0 does not break
// a name that a rule allows. The order is the order of step 1 and step 5
// of decide. The hooks of the organisation run first, when no
// organisation allow rule can match the name. In the closed mode, the
// name is then refused when they abstain. Then the decision hooks of the
// settings run. The first hook that allows or denies decides.
func (e *engine) decideDNS(ctx context.Context, sandbox, name string) DNSDecision {
	step, n, st := e.dnsRules(sandbox, name)
	switch step {
	case dnsResolve:
		return DNSDecision{Allowed: true}
	case dnsRefuse:
		return DNSDecision{}
	}
	req := Request{Sandbox: sandbox, Host: n, Phase: PhaseDNS}
	if o := st.org; o != nil && !o.nameAllowed(n) {
		for _, h := range o.hooks {
			if d, ok := dnsHookDecision(ctx, h, req, RuleOrgHookPrefix, " of the organisation policy"); ok {
				return d
			}
		}
		if o.closed {
			return DNSDecision{RuleID: RuleOrgNotAllowed}
		}
	}
	for _, h := range e.opts.Hooks {
		if d, ok := dnsHookDecision(ctx, h, req, RuleHookPrefix, ""); ok {
			return d
		}
	}
	return DNSDecision{}
}

// dnsHookDecision asks one decision hook about a name at PhaseDNS. It
// returns false when the hook abstains.
func dnsHookDecision(ctx context.Context, h DecisionHook, req Request, prefix, owner string) (DNSDecision, bool) {
	a, reason := runHook(ctx, h, req)
	if a != Allow && a != Deny {
		return DNSDecision{}, false
	}
	d := DNSDecision{
		Allowed: a == Allow,
		RuleID:  prefix + h.Name(),
		Reason:  fmt.Sprintf("The decision hook %s%s %s the name %s.", h.Name(), owner, pastTense(a), req.Host),
	}
	if reason != "" {
		d.Reason += " " + reason
	}
	return d, true
}

func (e *engine) intercept(sandbox, host string, port uint16) bool {
	t, ok := newTarget(host, netip.Addr{}, port)
	if !ok || t.gateway {
		return false
	}
	st := e.snapshot()
	if st.org != nil && st.org.failClosed {
		// The organisation layer denies each connection.
		return false
	}
	_, found := st.httpRules(sandbox, &t)
	if !found {
		found = st.findAllow(sandbox, &t) == nil && st.findBounded(sandbox, &t) != nil
	}
	if !found {
		if k := st.kitOf(sandbox); k != nil {
			found = k.httpDenies(&t) || st.kitBounded(k, sandbox, &t)
		}
	}
	return found
}
