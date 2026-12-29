package policy

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// Advice for the rules that a user adds. A rule can be valid and still have
// no effect, for example because a deny rule wins. AddRule accepts such a
// rule, because a later change can make it work. RuleWarnings tells the user
// what to do.

// maxRuleWarnings limits the warnings of one rule.
const maxRuleWarnings = 8

// checkLoopback refuses an allow rule for a loopback name: no rule can open
// it. A policy file of an earlier version can have such a rule, so the
// parser accepts it, and only AddRule refuses it.
func checkLoopback(c *cRule) error {
	if c.Action != Allow || c.Kind == KindGroup {
		return nil
	}
	for i := range c.pats {
		p := &c.pats[i]
		name := strings.TrimPrefix(strings.TrimPrefix(p.Host, "**."), "*.")
		if p.IsIP() || p.Wildcard == wildAll || !isLocalhostName(name) {
			continue
		}
		return fmt.Errorf("%s is the sandbox itself, and no rule can open it; for a service on the host, allow %s and use this name in the sandbox",
			p.Raw, hostServiceExample(p.Port))
	}
	return nil
}

// hostServiceExample is the pattern of a host service on the port.
func hostServiceExample(port uint16) string {
	if port == 0 {
		return netconf.HostName + ":PORT"
	}
	return fmt.Sprintf("%s:%d", netconf.HostName, port)
}

// CheckLoopbackHost returns an error for a host pattern that names the
// loopback address, as AddRule does for an allow rule. It accepts a pattern
// that is not valid.
func CheckLoopbackHost(pattern string) error {
	p, err := ParsePattern(pattern)
	if err != nil {
		return nil
	}
	return checkLoopback(&cRule{Rule: Rule{Action: Allow, Kind: KindNetwork}, pats: []Pattern{p}})
}

// RuleWarnings returns the reasons why the allow rule r has no effect now,
// or not the effect that the user expects. Each text is complete: it has the
// command that corrects the problem. A deny rule has no warnings. r is a rule
// that AddRule returned.
func (e *Engine) RuleWarnings(r Rule) []string {
	if r.Action != Allow {
		return nil
	}
	c, err := compileRule(r, "r-")
	if err != nil {
		return nil
	}
	st := e.impl.snapshot()
	if c.Kind == KindGroup {
		return st.groupWarnings(c)
	}
	var out []string
	add := func(format string, args ...any) {
		if len(out) < maxRuleWarnings {
			out = append(out, fmt.Sprintf(format, args...))
		}
	}
	scope := ""
	if r.Sandbox != "" {
		scope = " --sandbox " + r.Sandbox
	}
	for i := range c.pats {
		p := &c.pats[i]
		if d := st.coveringDeny(r.Sandbox, p); d != nil {
			add("Rule %s denies %s, and a deny rule always wins. %s", d.ID, p.Raw, removeDeny(d))
			continue
		}
		if p.IsIP() && p.Prefix.IsSingleIP() && p.Prefix.Addr().IsUnspecified() {
			add("The rule for %s has no effect: %s is the unspecified address, and no rule can allow it. For a service on the host, allow %s, and use this name in the sandbox. For an MCP server on the host, use 127.0.0.1 in its URL and in the rule.", p.Raw, p.Prefix.Addr(), hostServiceExample(p.Port))
			continue
		}
		if c.Kind == KindNetwork && p.IsIP() && p.Prefix.Addr().IsLoopback() {
			// The gateway and its MCP servers use the address on the host.
			// Most programs connect to it with no proxy (NO_PROXY).
			add("The rule opens %s on the host, for example for an MCP server. But a program in the sandbox that connects to this address reaches the sandbox itself. For such a program, allow %s, and use this name in the sandbox.", p.Raw, hostServiceExample(p.Port))
		}
		if c.Kind != KindHTTP || e.impl.approvalsOn(st) {
			continue
		}
		switch st.reachOf(r.Sandbox, p) {
		case reachNone:
			add("No rule allows connections to %s, so this http rule has no effect. To allow the connections, run: sandpit policy allow network %s%s", p.Raw, shellPattern(p.Raw), scope)
		case reachAddress:
			add("No rule names %s, so this http rule has an effect only when the name has an address that a rule allows. To allow the connections to the name, run: sandpit policy allow network %s%s", p.Raw, shellPattern(p.Raw), scope)
		}
	}
	return out
}

// maxWarningHosts limits the hosts that the warning for a group rule names.
const maxWarningHosts = 5

// groupWarnings returns a warning for each deny rule that blocks hosts of the
// group rule c, with these hosts.
func (st *state) groupWarnings(c *cRule) []string {
	var denies []*cRule
	hosts := map[*cRule][]string{}
	for i := range c.pats {
		d := st.coveringDeny(c.Sandbox, &c.pats[i])
		if d == nil {
			continue
		}
		if hosts[d] == nil {
			denies = append(denies, d)
		}
		hosts[d] = append(hosts[d], c.pats[i].Raw)
	}
	var out []string
	for _, d := range denies[:min(len(denies), maxRuleWarnings)] {
		h, more := hosts[d], ""
		if n := len(h) - maxWarningHosts; n > 0 {
			h, more = h[:maxWarningHosts], fmt.Sprintf(" and %d more", n)
		}
		of := "the group " + c.Groups[0]
		if len(c.Groups) > 1 {
			of = "the groups"
		}
		out = append(out, fmt.Sprintf("Rule %s denies these hosts of %s, and a deny rule always wins: %s%s. %s", d.ID, of, strings.Join(h, ", "), more, removeDeny(d)))
	}
	return out
}

// removeDeny tells how to remove the deny rule r.
func removeDeny(r *cRule) string {
	switch r.Source {
	case SourceOrg:
		return "Only your administrator can change this rule."
	case SourceKit:
		return "The rule comes from the kits of the sandbox."
	case SourceTemplate:
		return "The rule comes from the template of the sandbox."
	}
	return "To remove that rule, run: sandpit policy rm " + r.ID
}

// coveringDeny returns a network deny rule that matches each destination of
// the pattern p in the scope of the sandbox, or nil.
func (st *state) coveringDeny(sandbox string, p *Pattern) *cRule {
	var found *cRule
	check := func(r *cRule) bool {
		if r.Action != Deny || r.Kind != KindNetwork {
			return true
		}
		for i := range r.pats {
			if coversAll(&r.pats[i], p) {
				found = r
				return false
			}
		}
		return true
	}
	st.eachRule(sandbox, check)
	if k := st.kitOf(sandbox); found == nil && k != nil {
		for _, r := range k.active().rules {
			if !check(r) {
				break
			}
		}
	}
	return found
}

// coversAll tells if the pattern q matches each destination that the pattern
// p matches. p can have a wildcard.
func coversAll(q, p *Pattern) bool {
	if p.Wildcard == "" {
		return covers(q, p)
	}
	if q.Port != 0 && q.Port != p.Port {
		return false
	}
	switch q.Wildcard {
	case wildAll:
		return true
	case wildDeep:
		return p.Wildcard != wildAll && strings.HasSuffix(strings.TrimLeft(p.Host, "*"), q.Host[2:])
	case wildOne:
		return p.Wildcard == wildOne && p.Host == q.Host
	}
	return false
}

// A reach tells how the network allow rules can match a destination.
type reach int

const (
	reachNone    reach = iota // No rule matches.
	reachAddress              // Only a rule for an address or a range can match a host name.
	reachRule                 // A rule matches.
)

// reachOf tells how a network allow rule can match a destination of the
// pattern p. For a global rule (an empty sandbox), a rule of any sandbox
// counts, because the global rule applies there too.
func (st *state) reachOf(sandbox string, p *Pattern) reach {
	if p.Wildcard != "" || st.effectivePreset() == PresetAllowAll {
		return reachRule
	}
	best := reachNone
	// check returns false when no other rule can change the result.
	check := func(r *cRule) bool {
		if r.Action != Allow || r.Kind != KindNetwork {
			return true
		}
		for i := range r.pats {
			q := &r.pats[i]
			switch {
			case !overlaps(q, p):
			case q.IsIP() && !p.IsIP():
				best = max(best, reachAddress)
			default:
				best = reachRule
				return false
			}
		}
		return true
	}
	st.eachRule(sandbox, check)
	if sandbox != "" {
		if k := st.kitOf(sandbox); best != reachRule && k != nil {
			for _, r := range k.active().rules {
				if !check(r) {
					break
				}
			}
		}
		return best
	}
	for _, r := range st.file {
		if best == reachRule || !r.each(check) {
			return reachRule
		}
	}
	for _, list := range st.template {
		for _, r := range list {
			if !check(r) {
				return reachRule
			}
		}
	}
	for _, k := range st.kit {
		for _, r := range k.active().rules {
			if !check(r) {
				return reachRule
			}
		}
	}
	return best
}

// overlaps tells if the pattern q can match a destination of the exact
// pattern p. A name can have any address, so an address pattern can match
// a destination that has a name, and the reverse.
func overlaps(q, p *Pattern) bool {
	if q.Port != 0 && p.Port != 0 && q.Port != p.Port {
		return false
	}
	switch {
	case p.IsIP() && q.IsIP():
		return q.Prefix.Overlaps(p.Prefix)
	case p.IsIP() || q.IsIP():
		return true
	}
	return q.matchName(p.Host)
}

// shellPattern returns a host pattern as one argument for a shell. A valid
// pattern has no quote.
func shellPattern(s string) string {
	if strings.ContainsAny(s, "*[]") {
		return "'" + s + "'"
	}
	return s
}

// manyHosts is the host of a summary record of the policy log for more than
// one host (audit.ManyHosts).
const manyHosts = "*"

// DestMatcher returns a function that tells if the destination of a record
// matches the host pattern s: the host name or the address, and the port when
// the pattern has one. "*" is not a host pattern: it matches the summary
// records for more than one host. The policy log uses it for its filter.
func DestMatcher(s string) (func(host, ip string, port uint16) bool, error) {
	s = strings.TrimSpace(s)
	if s == manyHosts {
		return func(host, _ string, _ uint16) bool { return host == manyHosts }, nil
	}
	p, err := ParsePattern(s)
	if err != nil {
		// These names need a port in a rule, but not in a filter.
		name := strings.TrimSuffix(strings.ToLower(s), ".")
		if name != netconf.HostName && name != netconf.GatewayName {
			return nil, err
		}
		return func(host, _ string, _ uint16) bool { return strings.EqualFold(host, name) }, nil
	}
	return func(host, ip string, port uint16) bool {
		if !p.portOK(port) {
			return false
		}
		if n, a, ok := normaliseHost(host); ok && host != "" {
			if a.IsValid() && p.IsIP() && p.Prefix.Contains(a) || !a.IsValid() && !p.IsIP() && p.matchName(n) {
				return true
			}
		}
		if p.IsIP() && ip != "" {
			if a, err := netip.ParseAddr(ip); err == nil {
				return p.Prefix.Contains(a.WithZone("").Unmap())
			}
		}
		// "**" matches each destination of the log.
		return p.Wildcard == wildAll
	}, nil
}
