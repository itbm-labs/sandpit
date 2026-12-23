package gateway

import (
	"fmt"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Limits of the audit records of one sandbox. A guest can make DNS records
// and records of denied connections and requests at a high rate for almost
// no cost. The audit log is shared by all sandboxes and it rotates, so a
// flood of these records can push out the records of other sandboxes. The
// gateway writes at most auditBurst of them at once, and auditRate each
// second after that. It counts the other records, and writes one summary
// record for each kind each second.
//
// Records of allowed connections and requests are not limited: each one
// has a real upstream connection, which the stream and upstream limits
// bound. Records of credential misuse and of the stream limit are not
// limited either.
var (
	auditRate  = 50.0
	auditBurst = 500.0
)

// auditKinds limits the number of summary records each second.
const auditKinds = 16

// auditKey is the kind of a record for the summary.
type auditKey struct {
	pathType audit.PathType
	decision string
	ruleID   string
}

type auditDrop struct {
	n    int
	host string
}

// auditLimiter is a token bucket for the limited audit records of one
// sandbox.
type auditLimiter struct {
	mu      sync.Mutex
	tokens  float64
	last    time.Time
	started bool
	dropped map[auditKey]*auditDrop
	since   time.Time
	timer   *time.Timer
}

// limited tells if the rate limit applies to the record.
func limited(r audit.Record) bool {
	if r.Kind == audit.KindCredentialMisuse || r.RuleID == ruleStreamLimit {
		return false
	}
	return r.PathType == audit.PathDNS || r.Decision != string(policy.Allow)
}

// auditLimited writes a record of the sandbox with the rate limit.
func (g *gw) auditLimited(st *sbState, r audit.Record) {
	if g.opts.Audit == nil {
		return
	}
	if st == nil || !limited(r) || st.limiter.take(time.Now()) {
		g.audit(r)
		return
	}
	st.limiter.count(r, func() { g.flushAudit(r.Sandbox, st) })
}

// take takes one token. It returns false when the bucket is empty.
func (l *auditLimiter) take(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.started {
		l.started, l.tokens, l.last = true, auditBurst, now
	}
	if dt := now.Sub(l.last).Seconds(); dt > 0 {
		l.tokens = min(auditBurst, l.tokens+dt*auditRate)
		l.last = now
	}
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

// count counts a record that the limit dropped, and arms the timer that
// writes the summary.
func (l *auditLimiter) count(r audit.Record, flush func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dropped == nil {
		l.dropped = map[auditKey]*auditDrop{}
		l.since = time.Now()
	}
	k := auditKey{pathType: r.PathType, decision: r.Decision, ruleID: r.RuleID}
	d := l.dropped[k]
	if d == nil {
		if len(l.dropped) >= auditKinds {
			// Too many kinds: count the record in one record for all of
			// them.
			k = auditKey{}
			d = l.dropped[k]
		}
		if d == nil {
			d = &auditDrop{}
			l.dropped[k] = d
		}
	}
	d.n++
	d.host = r.Host
	if l.timer == nil {
		l.timer = time.AfterFunc(time.Second, flush)
	}
}

// flushAudit writes the summary records of a sandbox.
func (g *gw) flushAudit(sandbox string, st *sbState) {
	l := &st.limiter
	l.mu.Lock()
	dropped, since := l.dropped, l.since
	l.dropped, l.timer = nil, nil
	l.mu.Unlock()
	for k, d := range dropped {
		what := "records"
		if k.pathType != "" {
			what = fmt.Sprintf("%s records with the decision %s and the rule %s", k.pathType, k.decision, k.ruleID)
		}
		r := audit.Record{
			Sandbox:  sandbox,
			Host:     d.host,
			PathType: k.pathType,
			Decision: k.decision,
			RuleID:   k.ruleID,
			Reason: cleanText(fmt.Sprintf("The sandbox made more than %g of these records each second. The gateway did not write %d %s in the last %s. The last one was for %s.",
				auditRate, d.n, what, time.Since(since).Round(time.Millisecond), d.host), 1000),
		}
		if r.PathType == "" {
			r.PathType = audit.PathTCP
			r.Decision = string(policy.Deny)
		}
		g.audit(r)
	}
	if len(dropped) > 0 {
		g.log.Warn("gateway: audit records were rate limited", "sandbox", sandbox)
	}
}
