package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Limits of policy requests.
const (
	// maxLogLimit is the largest number of records of one log request.
	maxLogLimit = 10000
	// maxApprovalTimeout is the longest approval timeout in seconds.
	maxApprovalTimeout = int(config.MaxApprovalTimeout / time.Second)
)

// approvalSettings returns the approval settings of the API model.
func (s *server) approvalSettings() api.ApprovalSettings {
	a := s.opts.Settings.Get().Approvals
	secs := int((a.Wait() + time.Second - 1) / time.Second)
	return api.ApprovalSettings{Enabled: a.Enabled, TimeoutSeconds: secs}
}

func (s *server) policyInfo() api.Policy {
	return api.Policy{
		Default:       api.Preset(s.opts.Policy.Preset()),
		PresetVersion: s.opts.Policy.PresetVersion(),
		Approvals:     s.approvalSettings(),
		File:          ptrIf(s.opts.Paths.PolicyFile()),
	}
}

func (s *server) GetPolicy(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.policyInfo())
}

func validPreset(p api.Preset) bool {
	switch policy.Preset(p) {
	case policy.PresetAllowAll, policy.PresetBalanced, policy.PresetDenyAll:
		return true
	}
	return false
}

func (s *server) UpdatePolicy(w http.ResponseWriter, r *http.Request) {
	var body api.PolicyUpdate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	if body.Default != nil && !validPreset(*body.Default) {
		s.writeError(w, r, invalid("default must be allow-all, balanced or deny-all, not %q", *body.Default))
		return
	}
	if a := body.Approvals; a != nil && (a.TimeoutSeconds < 1 || a.TimeoutSeconds > maxApprovalTimeout) {
		s.writeError(w, r, invalid("approvals.timeout_seconds must be from 1 to %d", maxApprovalTimeout))
		return
	}
	// The organisation policy can turn approvals off. Then a change that
	// turns them on fails before the daemon changes a setting.
	if e := s.refuseApprovalsOn(body.Approvals); e != nil {
		s.writeError(w, r, e)
		return
	}
	// The approvals first: SetApprovals refuses a settings file with an
	// error, and then the preset stays as it was.
	if a := body.Approvals; a != nil {
		if err := s.opts.Settings.SetApprovals(a.Enabled, time.Duration(a.TimeoutSeconds)*time.Second); err != nil {
			s.writeError(w, r, s.policyChangeError(err))
			return
		}
		s.log.Info("approval settings changed", "enabled", a.Enabled, "timeout_seconds", a.TimeoutSeconds)
	}
	// A preset that is in use already changes nothing. But when the user
	// selects the default preset, the policy file gets it, so that the file
	// shows the choice.
	if body.Default != nil && (policy.Preset(*body.Default) != s.opts.Policy.Preset() || !s.opts.Policy.PresetSaved()) {
		if err := s.opts.Policy.SetPreset(policy.Preset(*body.Default)); err != nil {
			s.writeError(w, r, s.policyChangeError(err))
			return
		}
		s.log.Info("policy preset changed", "preset", string(*body.Default))
	}
	writeJSON(w, http.StatusOK, s.policyInfo())
}

func (s *server) ListPolicyRules(w http.ResponseWriter, r *http.Request, params api.ListPolicyRulesParams) {
	sb := s.sandboxName(r.Context(), deref(params.Sandbox))
	rules := s.opts.Policy.Rules(sb, deref(params.IncludePreset))
	out := make([]api.PolicyRule, 0, len(rules))
	for _, rl := range rules {
		out = append(out, apiRule(rl))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) CreatePolicyRule(w http.ResponseWriter, r *http.Request, _ api.CreatePolicyRuleParams) {
	var body api.PolicyRuleCreate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	switch policy.Action(body.Decision) {
	case policy.Allow, policy.Deny:
	default:
		s.writeError(w, r, invalid("decision must be allow or deny, not %q", body.Decision))
		return
	}
	switch policy.Kind(body.Kind) {
	case policy.KindNetwork, policy.KindHTTP:
		if len(body.Hosts) == 0 {
			s.writeError(w, r, invalid("hosts must have at least one host pattern"))
			return
		}
	case policy.KindGroup:
		if len(body.Hosts) > 0 {
			s.writeError(w, r, invalid("a rule with the kind group has groups, not hosts").
				withHint("Give the names of the groups in groups, and an empty hosts list."))
			return
		}
	default:
		s.writeError(w, r, invalid("kind must be network, http or group, not %q", body.Kind))
		return
	}
	source := policy.SourceUser
	switch src := deref(body.Source); src {
	case "", api.PolicyRuleCreateSourceUser:
	case api.PolicyRuleCreateSourceEnv:
		// A rule of an environment file is for one sandbox only.
		if deref(body.Sandbox) == "" {
			s.writeError(w, r, invalid("a rule with the source env must have a sandbox").
				withHint(`Give the sandbox, for example {"source": "env", "sandbox": "my-sandbox"}.`))
			return
		}
		source = policy.SourceEnv
	default:
		s.writeError(w, r, invalid("source must be user or env, not %q", src))
		return
	}
	rule := policy.Rule{
		Action:  policy.Action(body.Decision),
		Kind:    policy.Kind(body.Kind),
		Hosts:   body.Hosts,
		Groups:  deref(body.Groups),
		Methods: deref(body.Methods),
		Paths:   deref(body.Paths),
		Sandbox: s.sandboxName(r.Context(), deref(body.Sandbox)),
		Source:  source,
	}
	added, existed, err := s.opts.Policy.PutRule(rule)
	if err != nil {
		s.writeError(w, r, s.policyChangeError(err))
		return
	}
	if !existed {
		s.log.Info("policy rule added", "id", added.ID, "decision", string(added.Action), "kind", string(added.Kind), "sandbox", added.Sandbox, "source", string(added.Source))
	}
	out := apiRule(added)
	out.Existed = ptrIf(existed)
	out.Warnings = slicePtr(s.ruleWarnings(added))
	writeJSON(w, http.StatusCreated, out)
}

// ruleWarnings returns why the new rule has no effect now, or not the effect
// that the user expects.
func (s *server) ruleWarnings(r policy.Rule) []string {
	out := s.opts.Policy.RuleWarnings(r)
	// sandpit env adds the rules of an environment file before it makes the
	// sandbox.
	if r.Sandbox != "" && r.Source != policy.SourceEnv && !s.sandboxExists(r.Sandbox) {
		out = append(out, fmt.Sprintf("No sandbox has the name %s. The rule applies only when you make a sandbox with this name. To remove the rule, run: sandpit policy rm %s", r.Sandbox, r.ID))
	}
	return out
}

// sandboxExists tells if a sandbox has the name. It is true when the server
// cannot tell.
func (s *server) sandboxExists(name string) bool {
	if s.mgr == nil {
		return true
	}
	_, err := s.mgr.Lookup(name)
	var se *sandbox.Error
	return !errors.As(err, &se) || se.Code != sandbox.CodeNotFound
}

// ListPolicyGroups implements api.ServerInterface.
func (s *server) ListPolicyGroups(w http.ResponseWriter, _ *http.Request) {
	groups := policy.Groups()
	out := make([]api.PolicyGroup, 0, len(groups))
	for _, g := range groups {
		x := api.PolicyGroup{Name: g.Name, Description: g.Description, Docs: g.Docs, Note: ptrIf(g.Note), Hosts: nonNil(g.Hosts)}
		downloads := make([]api.PolicyGroupDownload, 0, len(g.Downloads))
		for _, d := range g.Downloads {
			downloads = append(downloads, api.PolicyGroupDownload{Host: d.Host, Paths: d.Paths})
		}
		x.Downloads = slicePtr(downloads)
		out = append(out, x)
	}
	writeJSON(w, http.StatusOK, out)
}

// logFilter returns the filter of the policy log for the parameters host and
// rule, or nil.
func logFilter(host, rule *string) (func(audit.Record) bool, error) {
	h, id := strings.TrimSpace(deref(host)), strings.TrimSpace(deref(rule))
	if h == "" && id == "" {
		return nil, nil
	}
	dest := func(string, string, uint16) bool { return true }
	if h != "" {
		var err error
		if dest, err = policy.DestMatcher(h); err != nil {
			return nil, invalid("%v", err)
		}
	}
	return func(r audit.Record) bool {
		return (id == "" || r.RuleID == id) && dest(r.Host, r.IP, r.Port)
	}, nil
}

func (s *server) DeletePolicyRules(w http.ResponseWriter, r *http.Request, params api.DeletePolicyRulesParams) {
	sb := s.sandboxName(r.Context(), deref(params.Sandbox))
	if id := deref(params.Id); id != "" {
		if params.Sandbox != nil && !s.ruleInScope(id, sb) {
			s.writeError(w, r, notFound("%s: no rule %s in this scope", policy.ErrRuleNotFound.Error(), id))
			return
		}
		if err := s.opts.Policy.RemoveRule(id); err != nil {
			s.writeError(w, r, s.policyChangeError(err))
			return
		}
		s.log.Info("policy rule removed", "id", id)
	} else {
		if err := s.opts.Policy.RemoveScope(sb); err != nil {
			s.writeError(w, r, s.policyChangeError(err))
			return
		}
		s.log.Info("policy rules of a scope removed", "sandbox", sb)
	}
	w.WriteHeader(http.StatusNoContent)
}

// policyChangeError returns the error answer of a policy change that
// failed. The organisation policy (org.go) can give its own answer, for
// example for a change of a locked rule.
func (s *server) policyChangeError(err error) error {
	if e := s.refuseLocked(err); e != nil {
		return e
	}
	return err
}

// ruleInScope tells if the rule id has the scope sandbox ("" is global).
func (s *server) ruleInScope(id, sandbox string) bool {
	for _, rl := range s.opts.Policy.Rules(sandbox, false) {
		if rl.ID == id {
			return rl.Sandbox == sandbox
		}
	}
	return false
}

// checkTarget is a destination of a policy check.
type checkTarget struct {
	host   string
	port   uint16
	method string
	path   string
	// http is true when the check is for one HTTP request.
	http bool
}

// defaultPorts are the ports of URL schemes.
var defaultPorts = map[string]uint16{"http": 80, "https": 443, "ws": 80, "wss": 443}

// parseCheck reads the destination of a policy check. It resolves nothing.
func parseCheck(req api.PolicyCheckRequest) (checkTarget, error) {
	var t checkTarget
	rawURL, host := strings.TrimSpace(deref(req.Url)), strings.TrimSpace(deref(req.Host))
	if rawURL == "" && strings.Contains(host, "://") {
		rawURL, host = host, ""
	}
	switch {
	case rawURL != "" && host != "":
		return t, invalid("give url or host, not both")
	case rawURL != "":
		u, err := url.Parse(rawURL)
		if err != nil || u.Host == "" {
			return t, invalid("url is not a valid absolute URL")
		}
		scheme := strings.ToLower(u.Scheme)
		def, ok := defaultPorts[scheme]
		if !ok {
			return t, invalid("url must start with http:// or https://, not %s://", scheme)
		}
		if u.User != nil {
			return t, invalid("url must not have a user name or a password")
		}
		t.host, t.port, t.http = u.Hostname(), def, true
		if p := u.Port(); p != "" {
			n, err := strconv.ParseUint(p, 10, 16)
			if err != nil || n == 0 {
				return t, invalid("the port of url is not valid")
			}
			t.port = uint16(n)
		}
		t.method, t.path = "GET", u.EscapedPath()
		if t.path == "" {
			t.path = "/"
		}
	case host != "":
		t.host, t.port = host, 443
		if h, p, err := net.SplitHostPort(host); err == nil {
			n, err := strconv.ParseUint(p, 10, 16)
			if err != nil || n == 0 {
				return t, invalid("the port of host is not valid")
			}
			t.host, t.port = h, uint16(n)
		} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			t.host = host[1 : len(host)-1]
		}
	default:
		return t, invalid("give url or host").withHint(`For example {"url": "https://api.github.com/user"} or {"host": "registry.npmjs.org:443"}.`)
	}
	if req.Port != nil {
		if *req.Port < 1 || *req.Port > 65535 {
			return t, invalid("port must be from 1 to 65535")
		}
		t.port = uint16(*req.Port)
	}
	if m := strings.TrimSpace(deref(req.Method)); m != "" {
		t.method, t.http = strings.ToUpper(m), true
	}
	if p := strings.TrimSpace(deref(req.Path)); p != "" {
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		t.path, t.http = p, true
	}
	if t.http {
		if t.method == "" {
			t.method = "GET"
		}
		if t.path == "" {
			t.path = "/"
		}
	}
	t.host = strings.TrimSuffix(strings.ToLower(t.host), ".")
	if t.host == "" {
		return t, invalid("the host is empty")
	}
	return t, nil
}

func (s *server) CheckPolicy(w http.ResponseWriter, r *http.Request) {
	var body api.PolicyCheckRequest
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	t, err := parseCheck(body)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	sbName := s.sandboxName(r.Context(), deref(body.Sandbox))
	preq := policy.Request{Sandbox: sbName, Host: t.host, Port: t.port, Phase: policy.PhaseConnection}
	if ip, err := netip.ParseAddr(t.host); err == nil {
		preq.IP = ip
	}
	// A check never waits for a decision hook for long.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	d := s.opts.Policy.Decide(ctx, preq)
	if d.RuleID == policy.RuleInvalidRequest {
		s.writeError(w, r, invalid("%q is not a valid host name or IP address", t.host))
		return
	}
	// With the port, as in the gateway: a custom secret can have one.
	hp := net.JoinHostPort(t.host, strconv.Itoa(int(t.port)))
	keys := s.injector.HostKeys(hp)
	intercept := s.opts.Policy.Intercept(sbName, t.host, t.port) || s.bound(r.Context(), sbName, hp) || keys != credentials.KeysAny
	if t.http && d.Action == policy.Allow && (d.HTTPRules || intercept) {
		preq.Phase, preq.Method, preq.Path = policy.PhaseHTTP, t.method, t.path
		d = s.opts.Policy.Decide(ctx, preq)
	}
	out := api.PolicyCheckResult{
		Decision:  api.PolicyCheckResultDecision(d.Action),
		RuleId:    d.RuleID,
		Reason:    d.Reason,
		Host:      t.host,
		Port:      int(t.port),
		Intercept: intercept || d.HTTPRules,
	}
	if d.Action != policy.Deny {
		switch keys {
		case credentials.KeysInjected:
			out.Reason += " The setting credentials.only_injected is on, so the gateway sends a request to this host only with a credential that it writes."
		case credentials.KeysNotOwn:
			out.Reason += " The setting credentials.only_injected is on, so the gateway blocks a request to this host with a credential that it does not write."
		}
	}
	if d.Rule != nil {
		rl := apiRule(*d.Rule)
		out.Rule = &rl
	}
	// The part of the organisation policy is in org.go.
	s.fillPolicyCheckOrg(&out, d)
	writeJSON(w, http.StatusOK, out)
}

// bound tells if host, with its port, has a credential binding with a secret.
// For a sandbox, it uses the bindings of that sandbox. With no sandbox, it
// uses all available services and the custom secrets of the global scope, each
// with a global secret.
func (s *server) bound(_ context.Context, sandboxName, host string) bool {
	if sandboxName != "" && s.mgr != nil {
		if sb, err := s.mgr.Lookup(sandboxName); err == nil && sb != nil {
			return sb.Creds != nil && s.injector.Bound(sb.Creds, host)
		}
		return false
	}
	if sandboxName != "" {
		return false
	}
	all := &credentials.Sandbox{}
	for _, svc := range credentials.Services() {
		if svc.Available() {
			all.Bindings = append(all.Bindings, credentials.Binding{Service: svc.Name, Placeholder: "check"})
		}
	}
	for _, c := range s.opts.CustomSecrets.List() {
		if c.Scope == secrets.ScopeGlobal {
			all.Bindings = append(all.Bindings, credentials.Binding{Service: c.Name, Placeholder: "check", Custom: true})
		}
	}
	return s.injector.Bound(all, host)
}

func (s *server) GetPolicyLog(w http.ResponseWriter, r *http.Request, params api.GetPolicyLogParams) {
	q := audit.Query{
		Sandbox: s.sandboxName(r.Context(), deref(params.Sandbox)),
		Limit:   100,
	}
	if params.Decision != nil {
		switch *params.Decision {
		case api.GetPolicyLogParamsDecisionAllow, api.GetPolicyLogParamsDecisionDeny:
			q.Decision = string(*params.Decision)
		default:
			s.writeError(w, r, invalid("decision must be allow or deny, not %q", *params.Decision))
			return
		}
	}
	if params.Since != nil {
		q.Since = *params.Since
	}
	match, err := logFilter(params.Host, params.Rule)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	q.Match = match
	if params.Limit != nil {
		switch {
		case *params.Limit < 0:
			s.writeError(w, r, invalid("limit must not be negative"))
			return
		case *params.Limit > maxLogLimit:
			q.Limit = maxLogLimit
		case *params.Limit > 0:
			q.Limit = *params.Limit
		}
	}
	recs, err := s.opts.Audit.Query(q)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := make([]api.NetworkRecord, 0, len(recs))
	for _, rec := range recs {
		out = append(out, apiRecord(rec))
	}
	writeJSON(w, http.StatusOK, out)
}
