package policy

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/itbm/sandpit/internal/gateway/netconf"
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

// eachRule calls fn for each rule that applies to the sandbox: the user and
// approval rules, the template rules of the sandbox, then the preset rules.
// It stops when fn returns false.
func (st *state) eachRule(sandbox string, fn func(*cRule) bool) {
	for _, r := range st.file {
		if r.applies(sandbox) && !fn(r) {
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
	if st.preset == PresetBalanced {
		for _, r := range balancedPreset().rules {
			if !fn(r) {
				return
			}
		}
	}
}

// rank orders rules that match with the same specificity: a sandbox rule
// before a global rule, then user, approval, template and preset rules.
func rank(r *cRule) int {
	n := 0
	if r.Sandbox != "" {
		n += 8
	}
	switch r.Source {
	case SourceUser:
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

func (st *state) findAllow(sandbox string, t *target) *cRule {
	return st.bestRule(sandbox, func(r *cRule) (int, bool) {
		if r.Action != Allow || r.Kind != KindNetwork {
			return 0, false
		}
		return r.match(t)
	})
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
// HTTP rule applies to it.
func (st *state) httpRules(sandbox string, t *target) (allows []*cRule, found bool) {
	st.eachRule(sandbox, func(r *cRule) bool {
		if r.Kind != KindHTTP {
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

func (e *engine) approvalsOn() bool { return e.opts.Approvals != nil && e.opts.Approvals() }

func ruleCopy(r *cRule) *Rule {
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
	dest := t.String()

	// 1. Locked organisation rules.
	if d, ok := e.orgDecision(st, &req, &t); ok {
		return d
	}

	// 2. Deny rules. A deny rule always wins.
	if r := st.findDeny(req.Sandbox, &t, &req, forms); r != nil {
		return Decision{
			Action:   Deny,
			RuleID:   r.ID,
			Rule:     ruleCopy(r),
			Reason:   fmt.Sprintf("Rule %s denies %s.", r.ID, describe(dest, &req)),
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
		return e.narrow(st, &req, &t, forms, allowDecision(r, dest))
	}
	if isLocalhostName(t.name) {
		return Decision{
			Action: Deny,
			RuleID: RulePrivateAddress,
			Reason: fmt.Sprintf("%s is a loopback name. No rule can allow it.", t.name),
		}
	}
	var private []netip.Addr
	for _, a := range t.ips {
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
				Reason: fmt.Sprintf("%s is a private, loopback, link-local or metadata address. Only an IP or CIDR rule can allow it.", private[0]),
			}
		}
		d := allowDecision(r, dest)
		d.ByAddress = true
		return e.narrow(st, &req, &t, forms, d)
	}

	// 4. Network allow rules, then HTTP rules.
	if r := st.findAllow(req.Sandbox, &t); r != nil {
		d := allowDecision(r, dest)
		_, _, byName := r.matchBy(&t)
		d.ByAddress = !byName
		return e.narrow(st, &req, &t, forms, d)
	}

	// 5. Decision hooks.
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
		return e.narrow(st, &req, &t, forms, d)
	}

	// 6. The default of the preset.
	switch {
	case st.preset == PresetAllowAll:
		return e.narrow(st, &req, &t, forms, Decision{
			Action: Allow,
			RuleID: RulePresetAllowAll,
			Rule:   ptr(cloneRule(allowAllRule)),
			Reason: fmt.Sprintf("The allow-all preset allows %s.", dest),
		})
	case e.approvalsOn():
		d := Decision{
			Action: Ask,
			RuleID: RulePresetDefault,
			Reason: fmt.Sprintf("No rule allows %s. The user must approve the connection.", dest),
		}
		if req.Phase == PhaseConnection {
			_, d.HTTPRules = st.httpRules(req.Sandbox, &t)
		}
		return d
	default:
		return Decision{
			Action: Deny,
			RuleID: RulePresetDefault,
			Reason: fmt.Sprintf("No rule allows %s, and the %s preset denies all other destinations.", dest, st.preset),
		}
	}
}

// orgDecision is the slot for the locked organisation rules of phase 4.
// Local rules cannot widen these rules. It returns false when no locked
// rule makes a decision.
func (e *engine) orgDecision(*state, *Request, *target) (Decision, bool) {
	return Decision{}, false
}

// allowDecision is the decision of a network allow rule.
func allowDecision(r *cRule, dest string) Decision {
	d := Decision{
		Action:   Allow,
		RuleID:   r.ID,
		Rule:     ruleCopy(r),
		Explicit: r.Source != SourcePreset,
	}
	if r.Source == SourcePreset {
		d.Reason = fmt.Sprintf("The balanced preset allows %s (rule %s).", dest, r.ID)
	} else {
		d.Reason = fmt.Sprintf("Rule %s allows %s.", r.ID, dest)
	}
	return d
}

// narrow applies the HTTP rules to a network allow. At PhaseConnection it
// only sets HTTPRules. At PhaseHTTP, when HTTP allow rules apply to the
// host, one of them must allow the method and the path.
func (e *engine) narrow(st *state, req *Request, t *target, forms []string, base Decision) Decision {
	allows, found := st.httpRules(req.Sandbox, t)
	base.HTTPRules = found
	if req.Phase != PhaseHTTP || len(allows) == 0 {
		return base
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

func (e *engine) dnsAllowed(sandbox, name string) bool {
	n, ip, ok := normaliseHost(name)
	if !ok || ip.IsValid() {
		return false
	}
	if n == netconf.HostName || n == netconf.GatewayName {
		return true
	}
	if isLocalhostName(n) {
		return false
	}
	st := e.snapshot()
	denied := false
	st.eachRule(sandbox, func(r *cRule) bool {
		if r.Action != Deny || r.Kind != KindNetwork {
			return true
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
		return false
	}
	if st.preset == PresetAllowAll || e.approvalsOn() {
		return true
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
	return allowed
}

func (e *engine) intercept(sandbox, host string, port uint16) bool {
	t, ok := newTarget(host, netip.Addr{}, port)
	if !ok || t.gateway {
		return false
	}
	_, found := e.snapshot().httpRules(sandbox, &t)
	return found
}
