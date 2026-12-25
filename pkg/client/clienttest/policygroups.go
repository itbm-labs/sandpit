package clienttest

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// ListPolicyGroups implements api.ServerInterface. It gives the groups of
// the daemon. With NoGroups, it answers as a daemon that has no groups.
func (s *Server) ListPolicyGroups(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.NoGroups {
		writeError(w, http.StatusNotFound, "not_found", "no API endpoint "+r.Method+" "+r.URL.Path, "")
		return
	}
	out := []api.PolicyGroup{}
	for _, g := range policy.Groups() {
		x := api.PolicyGroup{Name: g.Name, Description: g.Description, Docs: g.Docs, Hosts: append([]string{}, g.Hosts...)}
		if g.Note != "" {
			x.Note = ptr(g.Note)
		}
		if len(g.Downloads) > 0 {
			d := []api.PolicyGroupDownload{}
			for _, y := range g.Downloads {
				d = append(d, api.PolicyGroupDownload{Host: y.Host, Paths: y.Paths})
			}
			x.Downloads = &d
		}
		out = append(out, x)
	}
	writeJSON(w, http.StatusOK, out)
}

// checkRuleKind checks the kind, the hosts and the groups of a new rule as
// the daemon does, and returns the hosts of the rule. The caller holds s.mu.
func (s *Server) checkRuleKind(c api.PolicyRuleCreate) (hosts []string, e *api.Error) {
	bad := func(format string, args ...any) ([]string, *api.Error) {
		return nil, &api.Error{Code: "invalid_argument", Message: fmt.Sprintf(format, args...)}
	}
	groups := deref(c.Groups)
	switch {
	case c.Kind == s.RefuseRuleKind && c.Kind != "":
		return bad("policy rule conflict")
	case c.Groups != nil && s.NoGroups:
		return bad("bad JSON body: unknown field \"groups\"")
	case c.Kind == api.Group && s.NoGroups:
		return bad("kind must be network or http, not %q", c.Kind)
	case c.Kind != api.Group && len(c.Hosts) == 0:
		return bad("hosts must have at least one host pattern")
	case c.Kind != api.Group:
		return c.Hosts, nil
	case len(c.Hosts) > 0:
		return bad("a rule with the kind group has groups, not hosts")
	}
	if err := policy.CheckGroups(groups); err != nil {
		return bad("policy: invalid: %v", err)
	}
	for _, name := range groups {
		g, _ := policy.GroupByName(name)
		hosts = append(hosts, g.Hosts...)
	}
	return hosts, nil
}

// sameRule returns the rule of the fake that is equal to the new rule, or
// nil. The caller holds s.mu.
func (s *Server) sameRule(n api.PolicyRule) *api.PolicyRule {
	for i := range s.Rules {
		r := &s.Rules[i]
		if r.Decision == n.Decision && r.Kind == n.Kind && deref(r.Sandbox) == deref(n.Sandbox) && r.Source == n.Source &&
			slices.Equal(r.Hosts, n.Hosts) && slices.Equal(deref(r.Groups), deref(n.Groups)) &&
			slices.Equal(deref(r.Methods), deref(n.Methods)) && slices.Equal(deref(r.Paths), deref(n.Paths)) {
			return r
		}
	}
	return nil
}

// logMatch returns the filter of the policy log for the parameters host and
// rule, as in the daemon.
func logMatch(host, rule *string) (func(api.NetworkRecord) bool, error) {
	dest := func(string, string, uint16) bool { return true }
	if h := strings.TrimSpace(deref(host)); h != "" {
		var err error
		if dest, err = policy.DestMatcher(h); err != nil {
			return nil, err
		}
	}
	return func(r api.NetworkRecord) bool {
		return (deref(rule) == "" || r.RuleId == *rule) && dest(r.Host, deref(r.Ip), uint16(r.Port))
	}, nil
}
