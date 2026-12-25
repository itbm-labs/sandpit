package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// Errors of rule changes. The engine wraps them, so use errors.Is.
var (
	// ErrInvalid is returned for a rule or a policy file that is not valid.
	ErrInvalid = errors.New("invalid policy")
	// ErrConflict is returned when a new rule has the opposite decision of
	// an existing rule for the same kind, hosts and scope.
	ErrConflict = errors.New("policy rule conflict")
	// ErrRuleNotFound is returned for an unknown rule ID.
	ErrRuleNotFound = errors.New("policy rule not found")
)

// A ConflictError is an ErrConflict with the rule that a new rule conflicts
// with.
type ConflictError struct {
	// ID is the ID of the existing rule.
	ID     string
	action Action
	kind   Kind
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("%v: rule %s already %s %s access to the same hosts in the same scope; remove that rule first",
		ErrConflict, e.ID, verb(e.action), e.kind)
}

func (e *ConflictError) Unwrap() error { return ErrConflict }

// RuleInvalidRequest is the rule ID of a decision for a request that has no
// valid destination, for example a host name that is not valid.
const RuleInvalidRequest = "builtin:invalid-request"

// Limits of one rule.
const (
	maxHostsPerRule   = 256
	maxMethodsPerRule = 16
	maxPathsPerRule   = 64
	maxPathLen        = 1024
	maxPathPattern    = 200
	maxIDLen          = 64
)

// methodAny is the method that matches all methods.
const methodAny = "ANY"

var knownMethods = map[string]bool{
	"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true,
	"DELETE": true, "OPTIONS": true, "CONNECT": true, "TRACE": true,
	methodAny: true,
}

// cRule is a validated rule with its compiled patterns. A cRule is never
// changed after compileRule returns it, so that many goroutines can read it.
type cRule struct {
	Rule
	pats []Pattern
	// hostsKey is the sorted canonical host list, for conflict checks.
	hostsKey string
	// canon is the canonical rule text.
	canon string
	// methods are the allowed methods, nil for all methods.
	methods []string
	// paths are the path globs, nil for all paths.
	paths []pathGlob
	// explicitID tells if the ID is not the computed ID.
	explicitID bool
	// parts are the rules of a group rule (see groups.go). The engine
	// decides with them.
	parts []*cRule
	// parent is the group rule of a part, and group is the name of its
	// group.
	parent *cRule
	group  string
}

// invalidf returns an error that wraps ErrInvalid.
func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// compileRule validates a rule and gives it an ID when it has none. The
// idPrefix is "r-" for user and approval rules, "t-" for template rules
// and "k-" for kit rules. It refuses an organisation rule: only the
// organisation layer adds them (compileOrgRule). The caller wraps the
// error with ErrInvalid.
func compileRule(r Rule, idPrefix string) (*cRule, error) { return compile(r, idPrefix, false) }

// compile is compileRule. With org, it also accepts a rule with the source
// SourceOrg; the idPrefix of such a rule is "o-".
func compile(r Rule, idPrefix string, org bool) (*cRule, error) {
	c := &cRule{Rule: cloneRule(r)}
	switch c.Action {
	case Allow, Deny:
	default:
		return nil, fmt.Errorf(`the decision must be "allow" or "deny", not %q`, c.Action)
	}
	switch c.Kind {
	case KindNetwork, KindHTTP, KindGroup:
	default:
		return nil, fmt.Errorf(`the kind must be "network", "http" or "group", not %q`, c.Kind)
	}
	if c.Source == "" {
		c.Source = SourceUser
	}
	switch c.Source {
	case SourceUser, SourceApproval, SourceTemplate, SourcePreset:
	case SourceEnv:
		// An environment file sets the rules of its own sandboxes only.
		if c.Sandbox == "" {
			return nil, fmt.Errorf("a rule with the source env must have a sandbox")
		}
	case SourceKit:
		// A kit sets the rules of its own sandbox only, for one phase.
		if c.Sandbox == "" {
			return nil, fmt.Errorf("a rule with the source kit must have a sandbox")
		}
		if c.KitPhase != KitPhaseInstall && c.KitPhase != KitPhaseRuntime {
			return nil, fmt.Errorf("a rule with the source kit must have the kit phase install or runtime")
		}
	case SourceOrg:
		// Only the organisation layer of the engine (Engine.SetOrg) adds
		// organisation rules, and they apply to all sandboxes.
		if !org {
			return nil, fmt.Errorf("organisation rules come only from the organisation policy")
		}
		if c.Sandbox != "" {
			return nil, fmt.Errorf("an organisation rule cannot have a sandbox")
		}
	default:
		return nil, fmt.Errorf("unknown rule source %q", c.Source)
	}
	if c.Source != SourceKit && c.KitPhase != KitPhaseNone {
		return nil, fmt.Errorf("only a rule with the source kit can have a kit phase")
	}
	if c.Locked && c.Source != SourceOrg {
		return nil, fmt.Errorf("only organisation rules can be locked")
	}
	if c.Sandbox != "" {
		if err := validateSandboxName(c.Sandbox); err != nil {
			return nil, err
		}
	}

	if c.Kind == KindGroup {
		return compileGroups(c, idPrefix)
	}
	if len(c.Groups) > 0 {
		return nil, fmt.Errorf("groups are only for group rules, for example allow: group")
	}
	if len(c.Hosts) == 0 {
		return nil, fmt.Errorf("a rule needs at least one host")
	}
	if len(c.Hosts) > maxHostsPerRule {
		return nil, fmt.Errorf("a rule can have at most %d hosts", maxHostsPerRule)
	}
	canonHosts := make([]string, 0, len(c.Hosts))
	for i, h := range c.Hosts {
		p, err := ParsePattern(h)
		if err != nil {
			return nil, fmt.Errorf("hosts[%d]: %v", i, err)
		}
		c.Hosts[i] = p.Raw
		if c.Action == Deny && p.aliasNoPort() {
			p.Host = netconf.HostName
		}
		c.pats = append(c.pats, p)
		canonHosts = append(canonHosts, p.String())
	}
	slices.Sort(canonHosts)
	canonHosts = slices.Compact(canonHosts)
	c.hostsKey = strings.Join(canonHosts, ",")

	if c.Kind == KindNetwork && (len(c.Methods) > 0 || len(c.Paths) > 0) {
		return nil, fmt.Errorf("methods and paths are only for http rules")
	}
	var canonMethods []string
	if len(c.Methods) > maxMethodsPerRule {
		return nil, fmt.Errorf("a rule can have at most %d methods", maxMethodsPerRule)
	}
	anyMethod := len(c.Methods) == 0
	for i, m := range c.Methods {
		if !knownMethods[m] {
			if knownMethods[strings.ToUpper(m)] {
				return nil, fmt.Errorf("methods[%d]: write the method in upper case: %s", i, strings.ToUpper(m))
			}
			return nil, fmt.Errorf("methods[%d]: unknown HTTP method %q", i, m)
		}
		if m == methodAny {
			anyMethod = true
		}
		canonMethods = append(canonMethods, m)
	}
	if anyMethod {
		canonMethods = nil
	} else {
		slices.Sort(canonMethods)
		canonMethods = slices.Compact(canonMethods)
		c.methods = canonMethods
	}

	if len(c.Paths) > maxPathsPerRule {
		return nil, fmt.Errorf("a rule can have at most %d paths", maxPathsPerRule)
	}
	var canonPaths []string
	for i, p := range c.Paths {
		g, err := compilePath(p)
		if err != nil {
			return nil, fmt.Errorf("paths[%d]: %v", i, err)
		}
		c.paths = append(c.paths, g)
		canonPaths = append(canonPaths, g.clean)
	}
	slices.Sort(canonPaths)
	canonPaths = slices.Compact(canonPaths)

	var b strings.Builder
	b.WriteString(string(c.Action))
	b.WriteByte(' ')
	b.WriteString(string(c.Kind))
	b.WriteString("\nhosts: ")
	b.WriteString(c.hostsKey)
	b.WriteString("\nmethods: ")
	b.WriteString(strings.Join(canonMethods, ","))
	b.WriteString("\npaths: ")
	b.WriteString(strings.Join(canonPaths, ","))
	b.WriteString("\nsandbox: ")
	b.WriteString(c.Sandbox)
	if c.Source == SourceEnv {
		// An env rule gets its own ID, so that the rules of an
		// environment file never take the ID of a user rule with the
		// same text. The text of the other rules stays as it was, so
		// that their IDs do not change.
		b.WriteString("\nsource: env")
	}
	if c.Source == SourceKit {
		// A kit rule gets its own ID for each phase, for the same
		// reason.
		b.WriteString("\nsource: kit\nkit_phase: ")
		b.WriteString(c.KitPhase.String())
	}
	c.canon = b.String()
	if err := c.setID(idPrefix); err != nil {
		return nil, err
	}
	return c, nil
}

// setID gives the rule its computed ID when it has none, and checks the ID
// that it has. The caller set canon.
func (c *cRule) setID(idPrefix string) error {
	sum := sha256.Sum256([]byte(c.canon))
	computed := idPrefix + hex.EncodeToString(sum[:4])
	if c.ID == "" {
		c.ID = computed
	} else if c.Source != SourcePreset {
		if err := validateRuleID(c.ID); err != nil {
			return err
		}
	}
	c.explicitID = c.ID != computed
	return nil
}

// validateRuleID checks an ID that a user gives.
func validateRuleID(id string) error {
	if len(id) > maxIDLen {
		return fmt.Errorf("the rule ID is longer than %d characters", maxIDLen)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if i == 0 && !alnum {
			return fmt.Errorf("rule ID %q must start with a letter or a digit", id)
		}
		if !alnum && c != '-' && c != '_' && c != '.' {
			return fmt.Errorf("rule ID %q can have only letters, digits, hyphens, underscores and periods", id)
		}
	}
	return nil
}

// reservedSandboxNames cannot be sandbox names.
var reservedSandboxNames = map[string]bool{"default": true, "global": true, "system": true}

// validateSandboxName checks a sandbox name: 2 to 63 ASCII letters, digits,
// hyphens or periods, and each dot-separated part starts and ends with a
// letter or a digit.
func validateSandboxName(s string) error {
	if len(s) < 2 || len(s) > 63 {
		return fmt.Errorf("sandbox name %q must have 2 to 63 characters", s)
	}
	if reservedSandboxNames[s] {
		return fmt.Errorf("sandbox name %q is reserved", s)
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' }
	for _, part := range strings.Split(s, ".") {
		if part == "" || !alnum(part[0]) || !alnum(part[len(part)-1]) {
			return fmt.Errorf("sandbox name %q is not valid: each part between periods must start and end with a letter or a digit", s)
		}
		for i := 0; i < len(part); i++ {
			if !alnum(part[i]) && part[i] != '-' {
				return fmt.Errorf("sandbox name %q can have only letters, digits, hyphens and periods", s)
			}
		}
	}
	return nil
}

// cloneRule returns a deep copy of r.
func cloneRule(r Rule) Rule {
	r.Hosts = slices.Clone(r.Hosts)
	r.Groups = slices.Clone(r.Groups)
	r.Methods = slices.Clone(r.Methods)
	r.Paths = slices.Clone(r.Paths)
	return r
}

// applies tells if the rule applies to the sandbox.
func (c *cRule) applies(sandbox string) bool { return c.Sandbox == "" || c.Sandbox == sandbox }

// match tells if a host pattern of the rule matches the target, and gives
// the specificity of the best pattern that matches.
func (c *cRule) match(t *target) (int, bool) {
	s, ok, _ := c.matchBy(t)
	return s, ok
}

// matchBy is match, and also tells if a pattern matched the host name (not
// only an address).
func (c *cRule) matchBy(t *target) (best int, ok, byName bool) {
	for i := range c.pats {
		p := &c.pats[i]
		if !p.portOK(t.port) {
			continue
		}
		hit := t.name != "" && p.matchName(t.name)
		if hit {
			byName = true
		}
		for _, ip := range t.ips {
			if hit {
				break
			}
			hit = p.matchAddr(ip)
		}
		if hit {
			if s := p.specificity(); !ok || s > best {
				best = s
			}
			ok = true
		}
	}
	return best, ok, byName
}

// matchIPOnly tells if an IP or CIDR pattern of the rule matches ip on the
// port.
func (c *cRule) matchIPOnly(ip netip.Addr, port uint16) (int, bool) {
	best, ok := 0, false
	for i := range c.pats {
		p := &c.pats[i]
		if p.IsIP() && p.portOK(port) && p.Prefix.Contains(ip) {
			if s := p.specificity(); !ok || s > best {
				best = s
			}
			ok = true
		}
	}
	return best, ok
}

// matchExactName tells if a pattern names name exactly (no wildcard) on
// the port.
func (c *cRule) matchExactName(name string, port uint16) bool {
	for i := range c.pats {
		p := &c.pats[i]
		if p.Wildcard == "" && !p.IsIP() && p.Host == name && p.portOK(port) {
			return true
		}
	}
	return false
}

// matchRequest tells if the method and the path of an HTTP request match
// the rule. A deny rule matches in a broad way: the method and the path
// are compared with no regard to case, and any form of the path can match.
// An allow rule matches in a narrow way: the case must be the same, and all
// forms of the path must match.
func (c *cRule) matchRequest(method string, forms []string) bool {
	deny := c.Action == Deny
	if c.methods != nil {
		found := false
		for _, m := range c.methods {
			if m == method || deny && strings.EqualFold(m, method) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if c.paths == nil {
		return true
	}
	if len(forms) == 0 {
		return false
	}
	for _, g := range c.paths {
		if deny {
			for _, f := range forms {
				if g.match(strings.ToLower(f), true) {
					return true
				}
			}
			continue
		}
		all := true
		for _, f := range forms {
			if !g.match(f, false) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// pathGlob is a compiled path pattern.
type pathGlob struct {
	clean string
	segs  []string
	lower []string
}

func compilePath(p string) (pathGlob, error) {
	if !strings.HasPrefix(p, "/") {
		return pathGlob{}, fmt.Errorf("path %q must start with /", p)
	}
	if len(p) > maxPathLen {
		return pathGlob{}, fmt.Errorf("the path is longer than %d bytes", maxPathLen)
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c <= ' ' || c == 0x7f {
			return pathGlob{}, fmt.Errorf("path %q has a space or a control character", p)
		}
		if c == '?' || c == '#' {
			return pathGlob{}, fmt.Errorf("path %q must not have a query string or a fragment; the engine ignores the query string", p)
		}
	}
	clean := p
	if len(clean) > 1 {
		clean = strings.TrimSuffix(clean, "/")
	}
	g := pathGlob{clean: clean}
	if clean == "/" {
		return g, nil
	}
	for _, s := range strings.Split(clean[1:], "/") {
		switch {
		case s == "":
			return pathGlob{}, fmt.Errorf("path %q has an empty segment", p)
		case s == "." || s == "..":
			return pathGlob{}, fmt.Errorf("path %q must not have . or .. segments", p)
		case strings.Contains(s, "**") && s != "**":
			return pathGlob{}, fmt.Errorf(`path %q: "**" must be a full segment`, p)
		}
		g.segs = append(g.segs, s)
		g.lower = append(g.lower, strings.ToLower(s))
	}
	return g, nil
}

// match matches a clean request path. With fold, path must be in lower case.
func (g pathGlob) match(p string, fold bool) bool {
	pat := g.segs
	if fold {
		pat = g.lower
	}
	var segs []string
	if p != "/" {
		segs = strings.Split(strings.TrimPrefix(p, "/"), "/")
	}
	// Wildcard matching with backtracking to the last "**".
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(segs) {
		switch {
		case pi < len(pat) && pat[pi] == "**":
			star, mark = pi, si
			pi++
		case pi < len(pat) && matchSegment(pat[pi], segs[si]):
			pi++
			si++
		case star >= 0:
			pi = star + 1
			mark++
			si = mark
		default:
			return false
		}
	}
	for pi < len(pat) && pat[pi] == "**" {
		pi++
	}
	return pi == len(pat)
}

// matchSegment matches one path segment. "*" matches any text in the
// segment.
func matchSegment(pat, s string) bool {
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(s) {
		switch {
		case pi < len(pat) && pat[pi] == '*':
			star, mark = pi, si
			pi++
		case pi < len(pat) && pat[pi] == s[si]:
			pi++
			si++
		case star >= 0:
			pi = star + 1
			mark++
			si = mark
		default:
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

// requestPathForms returns the clean forms of a request path: the path as
// sent and the path after percent-decoding. The query string and the
// fragment are removed. It returns nil when the path does not start with
// "/".
func requestPathForms(raw string) []string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	if raw == "" {
		raw = "/"
	}
	if !strings.HasPrefix(raw, "/") {
		return nil
	}
	forms := []string{path.Clean(raw)}
	add := func(s string) {
		if !strings.HasPrefix(s, "/") {
			s = "/" + s
		}
		s = path.Clean(s)
		if !slices.Contains(forms, s) {
			forms = append(forms, s)
		}
	}
	if strings.Contains(raw, "\\") {
		add(strings.ReplaceAll(raw, "\\", "/"))
	}
	if dec, err := url.PathUnescape(raw); err == nil && dec != raw {
		add(dec)
		if strings.Contains(dec, "\\") {
			add(strings.ReplaceAll(dec, "\\", "/"))
		}
	}
	return forms
}

// plainPathChars are the characters of a path that PathPattern keeps.
const plainPathChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._~:@+,=-"

// pathPattern returns a pattern for the paths of an HTTP rule that matches
// the request path raw (see PathPattern).
func pathPattern(raw string) string {
	forms := requestPathForms(raw)
	if len(forms) == 0 {
		return ""
	}
	segs := strings.Split(forms[0][1:], "/")
	for i, s := range segs {
		if strings.Trim(s, plainPathChars) != "" {
			segs[i] = "*"
		}
	}
	for _, p := range []string{"/" + strings.Join(segs, "/"), "/**"} {
		g, err := compilePath(p)
		if err == nil && len(p) <= maxPathPattern && !slices.ContainsFunc(forms, func(f string) bool { return !g.match(f, false) }) {
			return p
		}
	}
	return ""
}

// stripQuery removes the query string and the fragment of a path, because
// they can hold secrets.
func stripQuery(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		return p[:i]
	}
	return p
}
