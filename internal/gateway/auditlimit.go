package gateway

import (
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// auditLimits are the limits of the audit records of one sandbox. A guest can
// make DNS records and records of denied connections and requests at a high
// rate for almost no cost, so audit.Limiter limits them.
//
// Records of allowed connections and requests are not limited: each one
// has a real upstream connection, which the stream and upstream limits
// bound. Records of credential misuse and of closed streams do not use this
// limit: they have their own limits (see flow.misuse and dropStream). Tests
// change it.
var auditLimits = audit.DefaultLimits()

// newAuditLimiter returns the limiter of a sandbox, or nil when the gateway
// has no audit log.
func (g *gw) newAuditLimiter() *audit.Limiter {
	if g.opts.Audit == nil {
		return nil
	}
	return audit.NewLimiter(g.opts.Audit, auditLimits, func(sandbox string, n int) {
		g.log.Warn("gateway: audit records were rate limited", "sandbox", sandbox, "records", n)
	})
}

// limited tells if the rate limit applies to the record.
func limited(r audit.Record) bool {
	return r.PathType == audit.PathDNS || r.Decision != string(policy.Allow)
}

// auditLimited writes a record of the sandbox, with the rate limit if it
// applies to the record.
func (g *gw) auditLimited(st *sbState, r audit.Record) {
	if !limited(r) {
		g.audit(r)
		return
	}
	g.auditCounted(st, r)
}

// auditCounted writes a record of the sandbox with the rate limit, also for
// an allow decision.
func (g *gw) auditCounted(st *sbState, r audit.Record) {
	if st == nil || st.limiter == nil {
		g.audit(r)
		return
	}
	st.limiter.Write(r)
}
