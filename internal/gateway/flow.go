package gateway

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/itbm/sandpit/internal/approvals"
	"github.com/itbm/sandpit/internal/audit"
	"github.com/itbm/sandpit/internal/credentials"
	"github.com/itbm/sandpit/internal/events"
	"github.com/itbm/sandpit/internal/helperproto"
	"github.com/itbm/sandpit/internal/policy"
)

// flow is one guest TCP connection.
type flow struct {
	ctx   context.Context
	g     *gw
	sb    *Sandbox
	st    *sbState
	hdr   helperproto.StreamHeader
	log   *slog.Logger
	start time.Time

	mu sync.Mutex
	// once holds the destinations that the user allowed once for this
	// connection, so that the gateway does not ask again for each request.
	once map[string]bool
}

func newFlow(ctx context.Context, g *gw, sb *Sandbox, st *sbState, h helperproto.StreamHeader) *flow {
	return &flow{
		ctx:   ctx,
		g:     g,
		sb:    sb,
		st:    st,
		hdr:   h,
		log:   g.log.With("sandbox", sb.Name),
		start: time.Now(),
	}
}

// onceKey is the key of an approval: the host (or the address) and the
// port.
func onceKey(req policy.Request) string {
	h := req.Host
	if h == "" {
		h = addrString(req.IP)
	}
	return h + "\x00" + strconv.Itoa(int(req.Port))
}

func (f *flow) onceAllowed(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.once[key]
}

func (f *flow) setOnce(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.once == nil {
		f.once = map[string]bool{}
	}
	f.once[key] = true
}

// decide asks the policy engine, and for "ask" the user. The result is
// always Allow or Deny.
func (f *flow) decide(req policy.Request, pt audit.PathType) policy.Decision {
	req.Sandbox = f.sb.Name
	d := f.g.opts.Policy.Decide(f.ctx, req)
	if d.Action != policy.Ask {
		return d
	}
	key := onceKey(req)
	if f.onceAllowed(key) {
		return f.onceDecision(req, d)
	}
	if f.g.opts.Approvals == nil {
		return policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleApprovalDenied,
			Reason: "No rule allows the destination, and the gateway has no approvals manager.",
		}
	}
	areq := approvals.Request{
		Sandbox:  f.sb.Name,
		Host:     req.Host,
		IP:       req.IP,
		Port:     req.Port,
		PathType: string(pt),
	}
	if f.sb.ProcessLookup != nil {
		lctx, cancel := context.WithTimeout(f.ctx, processLookupTimeout)
		areq.Process = f.sb.ProcessLookup(lctx, f.hdr.Src.Port())
		cancel()
	}
	action, ruleID := f.g.opts.Approvals.Ask(f.ctx, areq)
	if action != policy.Allow {
		return policy.Decision{
			Action: policy.Deny,
			RuleID: ruleID,
			Reason: "The user denied the connection, or the approval timed out.",
		}
	}
	if ruleID != policy.RuleApprovalOnce {
		// The answer added a rule. Decide again, so that HTTP rules and
		// the other rules apply.
		if d2 := f.g.opts.Policy.Decide(f.ctx, req); d2.Action != policy.Ask {
			return d2
		}
	}
	f.setOnce(key)
	return f.onceDecision(req, d)
}

// onceDecision is the decision for a destination that the user allowed
// once. It keeps HTTPRules of the "ask" decision. The approval replaces
// only a network allow: for a request at PhaseHTTP, the HTTP allow rules of
// the host still apply (see narrowOnce).
func (f *flow) onceDecision(req policy.Request, ask policy.Decision) policy.Decision {
	d := policy.Decision{
		Action:    policy.Allow,
		RuleID:    policy.RuleApprovalOnce,
		Reason:    "The user allowed this connection one time.",
		HTTPRules: ask.HTTPRules,
	}
	return narrowOnce(f.g.opts.Policy.Rules(f.sb.Name, true), req, d)
}

// audit writes a record of the flow, with the rate limit of the sandbox.
func (f *flow) audit(r audit.Record) { f.g.auditLimited(f.st, r) }

// record returns an audit record for the flow.
func (f *flow) record(pt audit.PathType, host string, ip netip.Addr, port uint16, d policy.Decision) audit.Record {
	r := audit.Record{
		Sandbox:  f.sb.Name,
		Host:     cleanText(host, 260),
		IP:       addrString(ip),
		Port:     port,
		PathType: pt,
		Decision: string(policy.Deny),
		RuleID:   d.RuleID,
		Reason:   d.Reason,
	}
	if d.Action == policy.Allow {
		r.Decision = string(policy.Allow)
	}
	return r
}

// denyConn writes the audit record of a denied connection.
func (f *flow) denyConn(pt audit.PathType, host string, ip netip.Addr, port uint16, d policy.Decision) {
	if d.Action == policy.Allow {
		d.Action = policy.Deny
	}
	r := f.record(pt, host, ip, port, d)
	r.DurationMS = time.Since(f.start).Milliseconds()
	f.audit(r)
	f.log.Debug("gateway: connection denied", "host", r.Host, "ip", r.IP, "port", port, "rule", d.RuleID)
}

// needsIntercept tells if the gateway must decrypt TLS for the host: for a
// credential binding or for HTTP rules.
func (f *flow) needsIntercept(host string, port uint16, d policy.Decision) bool {
	if d.HTTPRules {
		return true
	}
	if host == "" {
		return false
	}
	if f.g.opts.Policy.Intercept(f.sb.Name, host, port) {
		return true
	}
	return f.g.opts.Injector != nil && f.sb.Creds != nil &&
		f.g.opts.Injector.Bound(f.sb.Creds, net.JoinHostPort(host, strconv.Itoa(int(port))))
}

// misuse reports a blocked credential: an audit record of kind
// credential-misuse and an alert. Neither has a secret value. r is the
// record of the request, with its method, path, status, bytes and
// duration.
func (f *flow) misuse(r audit.Record, m *credentials.Misuse) {
	r.Decision = string(policy.Deny)
	r.RuleID = ruleCredentialMisuse
	r.Reason = m.Error()
	r.Kind = audit.KindCredentialMisuse
	if r.Status == 0 {
		r.Status = http.StatusForbidden
	}
	f.audit(r)
	f.log.Warn("gateway: credential misuse blocked", "host", r.Host, "service", m.Service, "where", m.Where)
	if f.g.opts.Bus != nil {
		f.g.opts.Bus.Alert(f.sb.Name, events.Alert{
			Kind:    events.AlertCredentialMisuse,
			Message: "Sandpit blocked a request that sent a credential to a host outside its binding: " + m.Error(),
			Details: map[string]string{
				"sandbox": f.sb.Name,
				"host":    r.Host,
				"service": m.Service,
				"where":   m.Where,
			},
		})
	}
}
