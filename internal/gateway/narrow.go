package gateway

import (
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// narrowOnce applies the HTTP allow rules of a host to a request on a
// destination that the user allowed once. The engine returns "ask" for
// such a request and does not apply the HTTP rules, because no network rule
// allows the host. An approval for one connection is only a network allow:
// it must not open methods and paths that the HTTP rules of the host do
// not allow.
//
// The match is the narrow match of the engine for HTTP allow rules (see
// package policy): a host pattern of the rule matches the host or the
// address and the port; the method is the same, in the same case; and each
// clean form of the path matches one path pattern of the rule.
//
// As in the engine, the local HTTP allow rules of the host replace the
// HTTP allow rules of the organisation when both apply: the engine checks
// the rules of the organisation first, so a local rule can only narrow
// them more (see httpAllows).
//
// TODO(policy): the engine needs an entry point for this, for example a
// Request field that tells that the user approved the destination. Then
// this copy of the match can go.
func narrowOnce(rules []policy.Rule, req policy.Request, base policy.Decision) policy.Decision {
	allows, orgOnly, found := httpAllows(rules, req)
	if found {
		base.HTTPRules = true
	}
	if req.Phase != policy.PhaseHTTP || len(allows) == 0 {
		return base
	}
	forms := pathForms(req.Path)
	what := describeRequest(req)
	for _, r := range allows {
		if requestMatches(r, req.Method, forms) {
			base.Reason = fmt.Sprintf("The user allowed this connection one time, and HTTP rule %s allows %s.", r.ID, what)
			return base
		}
	}
	return policy.Decision{
		Action:    policy.Deny,
		RuleID:    narrowedRuleID(orgOnly),
		Reason:    fmt.Sprintf("The HTTP rules for %s do not allow %s. An approval for one connection does not change the HTTP rules.", destLabel(req), what),
		Explicit:  true,
		HTTPRules: true,
	}
}

// httpAllows returns the HTTP allow rules for the host of the request, and
// tells if any HTTP rule applies to the host. When local HTTP allow rules
// apply, it returns only them, as the engine does: the engine applies the
// HTTP allow rules of the organisation first, and a local rule can only
// narrow them more. orgOnly tells that the allow rules are rules of the
// organisation. The bounded rules of a group or of the preset never narrow
// the access that the user gave (see policy.Rule.Bounded).
func httpAllows(rules []policy.Rule, req policy.Request) (allows []policy.Rule, orgOnly, found bool) {
	var org []policy.Rule
	for _, r := range rules {
		if r.Kind != policy.KindHTTP || r.Bounded || !hostMatches(r.Hosts, req) {
			continue
		}
		found = true
		switch {
		case r.Action != policy.Allow:
		case r.Source == policy.SourceOrg:
			org = append(org, r)
		default:
			allows = append(allows, r)
		}
	}
	if len(allows) == 0 && len(org) > 0 {
		return org, true, found
	}
	return allows, false, found
}

// narrowedRuleID is the rule ID of a request that the HTTP allow rules of
// its host do not allow: the rule of the organisation when only its rules
// apply, as in the engine.
func narrowedRuleID(orgOnly bool) string {
	if orgOnly {
		return policy.RuleOrgHTTPNotAllowed
	}
	return policy.RuleHTTPNarrowed
}

// hostMatches tells if a host pattern matches the host or the address of
// the request, on its port.
func hostMatches(hosts []string, req policy.Request) bool {
	for _, h := range hosts {
		p, err := policy.ParsePattern(h)
		if err != nil {
			continue
		}
		if req.Host != "" && p.MatchHost(req.Host, req.Port) {
			return true
		}
		if req.IP.IsValid() && p.MatchIP(req.IP, req.Port) {
			return true
		}
	}
	return false
}

// requestMatches is the narrow match of an HTTP allow rule.
func requestMatches(r policy.Rule, method string, forms []string) bool {
	if len(r.Methods) > 0 && !slices.Contains(r.Methods, "ANY") && !slices.Contains(r.Methods, method) {
		return false
	}
	if len(r.Paths) == 0 {
		return true
	}
	if len(forms) == 0 {
		return false
	}
	for _, p := range r.Paths {
		all := true
		for _, f := range forms {
			if !pathMatches(p, f) {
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

// pathForms returns the clean forms of a request path: the path as sent and
// the path after percent-decoding, each also with backslashes as slashes.
// It returns nil when the path does not start with "/".
func pathForms(raw string) []string {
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

// pathMatches matches a clean request path against a path pattern of a
// rule: "*" matches text in one segment, and a "**" segment matches any
// number of segments.
func pathMatches(pattern, p string) bool {
	clean := pattern
	if len(clean) > 1 {
		clean = strings.TrimSuffix(clean, "/")
	}
	var pat []string
	if clean != "/" {
		pat = strings.Split(clean[1:], "/")
	}
	var segs []string
	if p != "/" {
		segs = strings.Split(strings.TrimPrefix(p, "/"), "/")
	}
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(segs) {
		switch {
		case pi < len(pat) && pat[pi] == "**":
			star, mark = pi, si
			pi++
		case pi < len(pat) && segmentMatches(pat[pi], segs[si]):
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

func segmentMatches(pat, s string) bool {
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

// describeRequest returns "METHOD /path" for messages, with no query.
func describeRequest(req policy.Request) string {
	p := req.Path
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if p == "" {
		p = "/"
	}
	return cleanText(req.Method, 16) + " " + cleanText(p, 200)
}

// destLabel returns "host:port" of a request for messages.
func destLabel(req policy.Request) string {
	h := req.Host
	if h == "" {
		h = addrString(req.IP)
	}
	return fmt.Sprintf("%s:%d", h, req.Port)
}
