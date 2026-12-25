package gateway

import (
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// The audit records of the host ports of kits.
//
// A host port (the host-port@1 capability of a kit) makes a service on the
// loopback address of the host available in the sandbox. The connections
// do not go through the gateway: the sandbox manager carries them on the
// guest agent session. The manager writes one audit record for each
// connection or UDP flow through AuditHostPort, so that the records go in
// the same audit log, with the same rate limit, as the records of the
// gateway.

// AuditHostPort writes the audit record r of one connection or UDP flow of
// a host port of the sandbox with the ID sandboxID. It sets the path type
// to audit.PathHostPort, and the time when r has none. failed tells that
// the connection could not start, for example because no service listens
// on the host port.
//
// A record of an allowed connection that started has no rate limit, as
// the records of the other allowed connections. A record of a denied
// connection or of a connection that could not start uses the rate limit
// of the sandbox, so that a guest program that connects again and again
// cannot fill the audit log. It does nothing when the gateway has no
// audit log.
func (g *Gateway) AuditHostPort(sandboxID string, r audit.Record, failed bool) {
	g.impl.auditHostPort(sandboxID, r, failed)
}

func (g *gw) auditHostPort(sandboxID string, r audit.Record, failed bool) {
	if g.opts.Audit == nil {
		return
	}
	r.PathType = audit.PathHostPort
	r.Reason = cleanText(r.Reason, 1000)
	if r.Time.IsZero() {
		r.Time = time.Now()
	}
	if r.Decision == string(policy.Allow) && !failed {
		g.audit(r)
		return
	}
	// A record can come after the sandbox stops. Do not keep the state of
	// a sandbox that the gateway does not know.
	g.mu.Lock()
	st := g.sandbox[sandboxID]
	g.mu.Unlock()
	if st == nil {
		g.audit(r)
		return
	}
	if st.limiter.bucket.take(time.Now(), auditRate, auditBurst) {
		g.audit(r)
		return
	}
	st.limiter.count(r, func() { g.flushAudit(r.Sandbox, st) })
}
