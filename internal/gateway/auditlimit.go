package gateway

import (
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// auditLimits are the limits of the audit records of one sandbox. A guest can
// make DNS records and records of denied connections and requests at a high
// rate for almost no cost, so audit.Limiter limits them.
//
// A record of an allowed connection or request with a connection to a server
// has no limit: the stream and upstream limits bound them. But without this
// connection, for example because the name does not exist, the record costs the
// guest as little as a denied one, so it has the limit (see auditFailed).
// Records of credential misuse and of closed streams do not use this limit:
// they have their own limits (see flow.misuse and dropStream). Tests change it.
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

// limited tells if the rate limit applies to a record of a connection that
// did not fail.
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

// auditFailed writes a record of the sandbox with the rate limit, for an
// allowed connection or request with no connection to a server. The limit does
// not look at the method and the path of the request.
func (g *gw) auditFailed(st *sbState, r audit.Record) {
	if st == nil || st.limiter == nil {
		g.audit(r)
		return
	}
	st.limiter.WriteFailed(r)
}
