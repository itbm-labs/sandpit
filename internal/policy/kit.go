package policy

import (
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// Kit network policy.
//
// A kit can select a network policy (network-policy@1 or @2 of the Kit
// Specification). The sandbox manager then gives the kit rules of the
// install phase and of the runtime phase to the engine (SetKitRules), and
// tells it the current phase (SetKitPhase). Only the kit rules of the
// current phase apply. These rules have the source SourceKit, and the
// engine does not write them to the policy file.
//
// For a sandbox with kit rules, Decide runs these steps:
//
//  1. The organisation layer, as for each sandbox. Kit rules cannot widen
//     it.
//  2. The deny rules of the user, of the environment files, of the
//     approvals and of the templates.
//  3. The kit deny rules of the current phase. They win over each kit
//     allow rule and each local allow rule. A deny rule of the runtime
//     phase does not apply in the install phase.
//  4. The built-in blocks: the sandbox network, host services and private
//     addresses. A kit rule cannot open them.
//  5. The kit allow rules of the current phase (see below).
//  6. The allow rules of the organisation, of the user, of the
//     environment files, of the approvals and of the templates, then the
//     decision hooks.
//  7. The default deny of the kits (RuleKitDefaultDeny). The preset does
//     not apply. In the runtime phase, with approvals on, the user is
//     asked. In the install phase, no one is asked, so that the install
//     cannot wait for a person.
//
// A kit network allow rule is bounded when the kit rules of the same phase
// also have an HTTP allow rule for its host pattern. A network-policy@2
// entry with methods or paths gives such a pair. A bounded host allows only
// the HTTP requests that an HTTP allow rule of the kits allows: the
// decision at PhaseConnection has HTTPRules, so that the gateway checks
// each request, and the gateway refuses traffic that is not HTTP with
// RuleKitHTTPOnly. It also refuses the connection when it cannot decrypt
// TLS, for example for a client that pins its certificates.
//
// When an unbounded kit allow rule matches the destination, the bounded
// rules do not apply to it: the kits together allow all its traffic. For
// example, with "api.example.com" bounded and "api.example.com:22"
// unbounded, port 22 is open for all traffic, and the other ports only for
// the HTTP requests that the HTTP rules allow. A local allow rule for a
// bounded host also opens it for all traffic, because a local allow rule
// can widen the kit rules (step 6).

// Added kit rules. A sandbox with mixin kits on a built-in agent keeps the
// rules of the agent. AddKitRules then sets the kit rules in place of
// SetKitRules: steps 1 to 6 are the same, but the preset stays, and step 7
// is the default of the preset. A bounded kit allow rule never narrows a
// host that the preset allows. In the install phase, no one is asked.

// maxKitRules is the largest number of kit rules of one phase.
const maxKitRules = 4096

// kitLayer holds the kit rules of one sandbox. A kitLayer is never changed
// after the engine installs it.
type kitLayer struct {
	phase   KitPhase
	install kitRules
	runtime kitRules
	// added tells that the rules add to the preset (AddKitRules). Without
	// it, the default deny of the kits replaces the preset.
	added bool
}

// replacesPreset tells if the default deny of the kits replaces the
// preset. k can be nil.
func (k *kitLayer) replacesPreset() bool { return k != nil && !k.added }

// kitRules are the compiled kit rules of one phase.
type kitRules struct {
	rules []*cRule
	// bounded holds the canonical host patterns of the HTTP allow rules of
	// the phase. A network allow pattern in this set is bounded.
	bounded map[string]bool
}

// active returns the rules of the current phase.
func (k *kitLayer) active() *kitRules {
	if k.phase == KitPhaseRuntime {
		return &k.runtime
	}
	return &k.install
}

// has tells if a kit rule of either phase has the ID.
func (k *kitLayer) has(id string) bool {
	for _, rs := range []*kitRules{&k.install, &k.runtime} {
		for _, r := range rs.rules {
			if r.ID == id {
				return true
			}
		}
	}
	return false
}

// SetKitRules replaces the kit rules of a sandbox: the rules of the install
// phase and the rules of the runtime phase. A rule must have the source
// SourceKit or no source, the sandbox or no sandbox, and the kit phase of
// its list or no kit phase. The engine sets these three fields. A rule
// with no ID gets the computed ID that starts with "k-".
//
// After SetKitRules, the sandbox has a kit network policy, also with no
// rules: its default is deny (see the comment at the top of kit.go), and
// the preset does not apply to it. The kit phase stays as it was. For a
// sandbox that had no kit rules, it is KitPhaseInstall. The rules are not
// written to the policy file: the sandbox manager sets them again at each
// start. Rules lists the kit rules of the current phase.
func (e *Engine) SetKitRules(sandbox string, install, runtime []Rule) error {
	return e.impl.setKitRules(sandbox, install, runtime, false)
}

// AddKitRules is SetKitRules for mixin kits on a built-in agent: the kit
// rules add to the other rules of the sandbox, and the preset and its
// default still apply. A deny rule of the kits wins, as with SetKitRules.
func (e *Engine) AddKitRules(sandbox string, install, runtime []Rule) error {
	return e.impl.setKitRules(sandbox, install, runtime, true)
}

// CheckKitRules tells if SetKitRules accepts the kit rules of a sandbox.
// It changes nothing. Use it to check new kit rules before the sandbox
// can use them, for example while the sandbox still runs with its old
// kits.
func CheckKitRules(sandbox string, install, runtime []Rule) error {
	if err := validateSandboxName(sandbox); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	now := time.Now().UTC()
	if _, err := compileKitRules(sandbox, KitPhaseInstall, install, now); err != nil {
		return err
	}
	_, err := compileKitRules(sandbox, KitPhaseRuntime, runtime, now)
	return err
}

// SetKitPhase sets the kit phase of a sandbox: KitPhaseInstall or
// KitPhaseRuntime. Only the kit rules of that phase apply. It refuses a
// sandbox with no kit rules with ErrInvalid. KitPhaseNone removes the kit
// rules of the sandbox, and the preset then applies again.
func (e *Engine) SetKitPhase(sandbox string, p KitPhase) error {
	return e.impl.setKitPhase(sandbox, p)
}

// KitPhaseOf returns the kit phase of a sandbox, or KitPhaseNone when the
// sandbox has no kit rules.
func (e *Engine) KitPhaseOf(sandbox string) KitPhase {
	if k := e.impl.snapshot().kitOf(sandbox); k != nil {
		return k.phase
	}
	return KitPhaseNone
}

// KitHTTPOnly tells if the kit rules of the current phase allow only some
// HTTP requests to host on the port: a bounded kit allow rule matches it,
// and no unbounded kit allow rule and no local allow rule matches it. The
// gateway then refuses traffic that is not HTTP with RuleKitHTTPOnly. It
// is false for a sandbox with no kit rules.
func (e *Engine) KitHTTPOnly(sandbox, host string, port uint16) bool {
	st := e.impl.snapshot()
	k := st.kitOf(sandbox)
	if k == nil {
		return false
	}
	t, ok := newTarget(host, netip.Addr{}, port)
	if !ok || t.gateway || t.hostServices {
		return false
	}
	return st.kitBounded(k, sandbox, &t)
}

func (e *engine) setKitRules(sandbox string, install, runtime []Rule, added bool) error {
	if err := validateSandboxName(sandbox); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	now := e.now().UTC()
	in, err := compileKitRules(sandbox, KitPhaseInstall, install, now)
	if err != nil {
		return err
	}
	rt, err := compileKitRules(sandbox, KitPhaseRuntime, runtime, now)
	if err != nil {
		return err
	}
	return e.change(false, func(st *state) (bool, error) {
		k := &kitLayer{phase: KitPhaseInstall, install: in, runtime: rt, added: added}
		if old := st.kit[sandbox]; old != nil {
			k.phase = old.phase
			keepCreated(&k.install, &old.install)
			keepCreated(&k.runtime, &old.runtime)
		}
		st.kit[sandbox] = k
		return false, nil
	})
}

func (e *engine) setKitPhase(sandbox string, p KitPhase) error {
	switch p {
	case KitPhaseNone, KitPhaseInstall, KitPhaseRuntime:
	default:
		return fmt.Errorf("%w: unknown kit phase %d", ErrInvalid, int(p))
	}
	return e.change(false, func(st *state) (bool, error) {
		old := st.kit[sandbox]
		switch {
		case p == KitPhaseNone:
			delete(st.kit, sandbox)
		case old == nil:
			return false, fmt.Errorf("%w: sandbox %q has no kit rules; set the kit rules before the kit phase", ErrInvalid, clipText(sandbox))
		case old.phase != p:
			k := *old
			k.phase = p
			st.kit[sandbox] = &k
		}
		return false, nil
	})
}

// compileKitRules validates and compiles the kit rules of one phase.
func compileKitRules(sandbox string, phase KitPhase, rules []Rule, now time.Time) (kitRules, error) {
	if len(rules) > maxKitRules {
		return kitRules{}, fmt.Errorf("%w: the kits have more than %d network rules for the %s phase", ErrInvalid, maxKitRules, phase)
	}
	out := kitRules{bounded: map[string]bool{}}
	ids := map[string]string{}
	for i, r := range rules {
		switch {
		case r.Source != "" && r.Source != SourceKit:
			return kitRules{}, fmt.Errorf("%w: %s kit rule %d has the source %q; a kit rule has the source %q", ErrInvalid, phase, i+1, clipText(string(r.Source)), SourceKit)
		case r.Sandbox != "" && r.Sandbox != sandbox:
			return kitRules{}, fmt.Errorf("%w: %s kit rule %d is for another sandbox", ErrInvalid, phase, i+1)
		case r.KitPhase != KitPhaseNone && r.KitPhase != phase:
			return kitRules{}, fmt.Errorf("%w: %s kit rule %d has the kit phase %s", ErrInvalid, phase, i+1, r.KitPhase)
		}
		r.Source, r.Sandbox, r.KitPhase = SourceKit, sandbox, phase
		c, err := compileRule(r, "k-")
		if err != nil {
			return kitRules{}, fmt.Errorf("%w: %s kit rule %d: %v", ErrInvalid, phase, i+1, err)
		}
		if c.explicitID && strings.HasPrefix(c.ID, orgIDPrefix) {
			return kitRules{}, fmt.Errorf("%w: %s kit rule %d has an ID that starts with %q, which is for the organisation policy", ErrInvalid, phase, i+1, orgIDPrefix)
		}
		if canon, dup := ids[c.ID]; dup {
			if canon == c.canon {
				continue // The same rule twice.
			}
			return kitRules{}, fmt.Errorf("%w: %s kit rule %d has the ID %q of another kit rule", ErrInvalid, phase, i+1, c.ID)
		}
		ids[c.ID] = c.canon
		if c.CreatedAt.IsZero() {
			c.CreatedAt = now
		}
		out.rules = append(out.rules, c)
		if c.Kind == KindHTTP && c.Action == Allow {
			for _, p := range c.pats {
				out.bounded[p.String()] = true
			}
		}
	}
	return out, nil
}

// keepCreated gives the new rules the creation time of the old rules with
// the same ID. The rules of next are not installed yet.
func keepCreated(next, old *kitRules) {
	created := make(map[string]time.Time, len(old.rules))
	for _, r := range old.rules {
		created[r.ID] = r.CreatedAt
	}
	for _, r := range next.rules {
		if t, ok := created[r.ID]; ok {
			r.CreatedAt = t
		}
	}
}

// kitOf returns the kit layer of the sandbox, or nil.
func (st *state) kitOf(sandbox string) *kitLayer {
	if sandbox == "" || st.kit == nil {
		return nil
	}
	return st.kit[sandbox]
}

// findDeny returns the first kit deny rule of the current phase that
// matches the target: a network rule, or at PhaseHTTP an HTTP rule that
// also matches the method and the path. k can be nil.
func (k *kitLayer) findDeny(t *target, req *Request, forms []string) *cRule {
	if k == nil {
		return nil
	}
	for _, r := range k.active().rules {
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

// findDeniedAddr returns the first kit network deny rule of the current
// phase with an IP or CIDR pattern that matches ip on the port. k can be
// nil.
func (k *kitLayer) findDeniedAddr(ip netip.Addr, port uint16) *cRule {
	if k == nil {
		return nil
	}
	for _, r := range k.active().rules {
		if r.Action != Deny || r.Kind != KindNetwork {
			continue
		}
		if _, ok := r.matchIPOnly(ip, port); ok {
			return r
		}
	}
	return nil
}

// httpDenies tells if a kit HTTP deny rule of the current phase applies to
// the target. The gateway must then decrypt TLS, so that the rule can be
// checked for each request. k can be nil.
func (k *kitLayer) httpDenies(t *target) bool {
	if k == nil {
		return false
	}
	for _, r := range k.active().rules {
		if r.Action != Deny || r.Kind != KindHTTP {
			continue
		}
		if _, ok := r.match(t); ok {
			return true
		}
	}
	return false
}

// markHTTP sets HTTPRules on an allow or an ask when a kit HTTP deny rule
// applies to the target t. k can be nil.
func (k *kitLayer) markHTTP(t *target, d Decision) Decision {
	if d.Action != Deny && !d.HTTPRules && k.httpDenies(t) {
		d.HTTPRules = true
	}
	return d
}

// kitMatch is a kit network allow rule that matches a target.
type kitMatch struct {
	r     *cRule
	score int
	// byName tells that the pattern matched the host name, not only an
	// address.
	byName  bool
	bounded bool
}

// findAllow returns the kit network allow rule of the current phase for
// the target: the rule with the most specific unbounded pattern that
// matches, else the rule with the most specific bounded pattern that
// matches.
func (k *kitLayer) findAllow(t *target) (kitMatch, bool) {
	rs := k.active()
	var open, bounded kitMatch
	for _, r := range rs.rules {
		if r.Action != Allow || r.Kind != KindNetwork {
			continue
		}
		for i := range r.pats {
			p := &r.pats[i]
			ok, byName := patternMatch(p, t)
			if !ok {
				continue
			}
			m := kitMatch{r: r, score: p.specificity(), byName: byName, bounded: rs.bounded[p.String()]}
			best := &open
			if m.bounded {
				best = &bounded
			}
			if best.r == nil || m.score > best.score {
				*best = m
			}
		}
	}
	if open.r != nil {
		return open, true
	}
	return bounded, bounded.r != nil
}

// patternMatch tells if the pattern matches the target on its port, and if
// it matched the host name (not only an address). It is cRule.matchBy for
// one pattern.
func patternMatch(p *Pattern, t *target) (ok, byName bool) {
	if !p.portOK(t.port) {
		return false, false
	}
	if t.name != "" && p.matchName(t.name) {
		return true, true
	}
	for _, ip := range t.ips {
		if p.matchAddr(ip) {
			return true, false
		}
	}
	return false, false
}

// findHTTPAllow returns the first kit HTTP allow rule of the current phase
// that matches the target, the method and the path.
func (k *kitLayer) findHTTPAllow(t *target, req *Request, forms []string) *cRule {
	for _, r := range k.active().rules {
		if r.Action != Allow || r.Kind != KindHTTP {
			continue
		}
		if _, ok := r.match(t); ok && r.matchRequest(req.Method, forms) {
			return r
		}
	}
	return nil
}

// kitBounded tells if the kits allow only some HTTP requests to the
// target: a bounded kit allow rule matches it, and no unbounded kit allow
// rule and no local allow rule matches it.
func (st *state) kitBounded(k *kitLayer, sandbox string, t *target) bool {
	m, ok := k.findAllow(t)
	return ok && m.bounded && !st.opensBounded(k, sandbox, t)
}

// opensBounded tells if a local allow rule, or the allow-all preset under
// added kit rules, opens a bounded host for all traffic.
func (st *state) opensBounded(k *kitLayer, sandbox string, t *target) bool {
	return k.added && st.effectivePreset() == PresetAllowAll || st.findAllow(sandbox, t) != nil
}

// allowsName tells if a kit network allow rule of the current phase can
// match the name on some port. k can be nil.
func (k *kitLayer) allowsName(name string) bool {
	return k.namePattern(name, Allow, false)
}

// deniesName tells if a kit network deny rule of the current phase for all
// ports matches the name. k can be nil.
func (k *kitLayer) deniesName(name string) bool {
	return k.namePattern(name, Deny, true)
}

func (k *kitLayer) namePattern(name string, a Action, allPorts bool) bool {
	if k == nil {
		return false
	}
	for _, r := range k.active().rules {
		if r.Action != a || r.Kind != KindNetwork {
			continue
		}
		for i := range r.pats {
			if p := &r.pats[i]; (!allPorts || p.Port == 0) && p.matchName(name) {
				return true
			}
		}
	}
	return false
}

// ruleText names a rule in a reason: "Rule ID", or "Rule ID of the kits"
// for a kit rule.
func ruleText(r *cRule) string {
	if r.Source == SourceKit {
		return "Rule " + r.ID + " of the kits"
	}
	return "Rule " + r.ID
}

// kitAllow is step 5 for a sandbox with kit rules: the kit allow rules of
// the current phase. It returns false when no kit allow rule decides, so
// that the local allow rules come next.
func (e *engine) kitAllow(st *state, k *kitLayer, req *Request, t *target, forms []string) (Decision, bool) {
	m, ok := k.findAllow(t)
	if !ok {
		return Decision{}, false
	}
	dest := t.String()
	d := Decision{
		Action:    Allow,
		RuleID:    m.r.ID,
		Rule:      ruleCopy(m.r),
		Reason:    fmt.Sprintf("Rule %s of the kits allows %s.", m.r.ID, dest),
		Explicit:  true,
		ByAddress: !m.byName,
	}
	dt := dialTarget(t, d)
	if !m.bounded {
		return k.markHTTP(dt, e.narrow(st, req, dt, forms, d)), true
	}
	// A bounded host. A local allow rule opens it for all traffic.
	if st.opensBounded(k, req.Sandbox, t) {
		return Decision{}, false
	}
	if req.Phase != PhaseHTTP {
		d.HTTPRules = true
		d.Reason = fmt.Sprintf("Rule %s of the kits allows only some HTTP requests to %s. The gateway checks each request, and it refuses traffic that is not HTTP.", m.r.ID, dest)
		return d, true
	}
	r := k.findHTTPAllow(dt, req, forms)
	if r == nil {
		// A group rule of the user can allow more requests to the host.
		if d, ok := st.boundedAllow(req, t, forms); ok {
			return k.markHTTP(dt, d), true
		}
		return Decision{
			Action:    Deny,
			RuleID:    RuleHTTPNarrowed,
			Reason:    fmt.Sprintf("The HTTP rules of the kits for %s do not allow %s.", dest, describe("this request", req)),
			Explicit:  true,
			HTTPRules: true,
		}, true
	}
	hd := Decision{
		Action:    Allow,
		RuleID:    r.ID,
		Rule:      ruleCopy(r),
		Reason:    fmt.Sprintf("HTTP rule %s of the kits allows %s.", r.ID, describe(dest, req)),
		Explicit:  true,
		ByAddress: d.ByAddress,
	}
	// The local HTTP rules of the host can narrow it more.
	hd = e.narrow(st, req, dt, forms, hd)
	hd.HTTPRules = true
	return hd, true
}

// kitDefault is step 7 for a sandbox with kit rules: no rule allows the
// target.
func (e *engine) kitDefault(st *state, k *kitLayer, req *Request, t *target) Decision {
	dest := t.String()
	approvals := e.approvalsOn(st)
	if approvals && k.phase == KitPhaseRuntime {
		d := Decision{
			Action: Ask,
			RuleID: RuleKitDefaultDeny,
			Reason: fmt.Sprintf("No rule allows %s, and the kits of this sandbox deny all other destinations. The user must approve the connection.", dest),
		}
		if req.Phase == PhaseConnection {
			dt := dialTarget(t, d)
			_, d.HTTPRules = st.httpRules(req.Sandbox, dt)
			d = k.markHTTP(dt, d)
		}
		return d
	}
	reason := fmt.Sprintf("No rule allows %s, and the kits of this sandbox deny all other destinations.", dest)
	if approvals {
		reason += " The user is not asked during the install phase of the kits."
	}
	return Decision{Action: Deny, RuleID: RuleKitDefaultDeny, Reason: withGroupHint(reason, t, req)}
}
