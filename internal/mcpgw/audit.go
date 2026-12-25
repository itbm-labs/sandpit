package mcpgw

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// The audit records of the MCP gateway.
//
// The Auditor writes one record of the kind audit.KindMCPCall, with the
// path type audit.PathMCP, for each tools/call, prompts/get and
// resources/read request of a guest, and for each request that the
// broker refuses. A record has the server, the method, the tool name of a
// tools/call request, the decision, the rule, the status, the size of the
// result and the time. It never has an argument, a result, a header
// value or an error text of a server.
//
// The host of a record is the host of the URL of a remote server, or
// "stdio:<helper>" for a stdio server, where <helper> is the name of the
// helper sandbox.

// ruleCredentialMisuse is the rule ID of a request that sends a credential
// to a host outside its binding. The proxy of the gateway uses the same
// ID.
const ruleCredentialMisuse = "builtin:credential-misuse"

// Limits of the records of refused requests of one sandbox. A guest can
// make these records at a high rate for almost no cost: the broker does
// not send a refused request to a server. The audit log is shared by all
// sandboxes and it rotates, so a flood of these records can push out the
// records of other sandboxes. The Auditor writes at most auditBurst of
// them at once, and auditRate each second after that. It counts the other
// records, and writes one summary record for each rule each second. The
// records of requests that the broker sends to a server are not limited:
// MaxConcurrentCalls bounds them. The records of credential misuse have their
// own limit (credentials.MisuseLimiter). These are variables so that tests
// can change them.
var (
	auditRate  = 50.0
	auditBurst = 500.0
)

const (
	// auditKinds limits the number of summary records of one sandbox
	// each second.
	auditKinds = 16
	// maxAuditSandboxes is the number of sandboxes with a limiter above
	// which the Auditor drops the limiters that have no work.
	maxAuditSandboxes = 4096
	// scrubAlertGap is the shortest time between two alerts about a
	// secret value in the answers of one server in one sandbox.
	scrubAlertGap = time.Minute
	// maxScrubAlertKeys is the number of remembered alerts above which
	// the Auditor drops the old ones.
	maxScrubAlertKeys = 4096
)

// AuditWriter takes audit records. *audit.Log satisfies it.
type AuditWriter interface {
	Write(r audit.Record)
}

// Alerter sends alerts. *events.Bus satisfies it.
type Alerter interface {
	Alert(sandbox string, a events.Alert)
}

// AuditOptions configure an Auditor.
type AuditOptions struct {
	// Log gets the records. It must be safe for concurrent use. Nil drops
	// them.
	Log AuditWriter
	// Alerts gets the credential-misuse alerts. Nil drops them.
	Alerts Alerter
	// Logger gets a warning for each alert. Nil means no log.
	Logger *slog.Logger
	// HelperName returns the name of the helper sandbox of a stdio
	// server in a sandbox. Nil means "<sandbox>-mcp-<server>".
	HelperName func(sandbox, server string) string
	// Redact replaces the secret values of the credential bindings of a
	// sandbox in a text of a record, for example with
	// credentials.Injector.Redact. Nil leaves the text as it is.
	Redact func(sandbox, text string) string
}

// Auditor writes the audit records and the credential-misuse alerts of the
// MCP gateway. Use Auditor.Record as Options.Record of the Broker, and
// give the Auditor to HTTPOptions. Its methods are safe for concurrent
// use. A nil *Auditor writes nothing.
type Auditor struct {
	opts AuditOptions
	log  *slog.Logger

	mu      sync.Mutex
	limits  map[string]*auditLimiter
	scrubAt map[string]time.Time
}

// NewAuditor returns an Auditor.
func NewAuditor(opts AuditOptions) *Auditor {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Auditor{opts: opts, log: log, limits: map[string]*auditLimiter{}, scrubAt: map[string]time.Time{}}
}

// Record writes the audit record of a Call. The records of refused
// requests are rate limited for each sandbox.
func (a *Auditor) Record(c Call) {
	if a == nil || a.opts.Log == nil {
		return
	}
	r := a.callRecord(c)
	if c.Allowed {
		a.opts.Log.Write(r)
		return
	}
	a.writeLimited(r)
}

// Misuse writes a credential-misuse record for a request to a server that
// the HTTP upstream blocked, logs a warning and sends an alert. method and
// tool are the MCP method and the tool name of the request, or "". Over the
// limit of the sandbox, one summary at the end of the time window stands for
// the request (see credentials.MisuseLimiter).
func (a *Auditor) Misuse(sb Sandbox, srv mcpdef.Server, method, tool string, m *credentials.Misuse) {
	if a == nil || m == nil {
		return
	}
	host, port := a.target(sb.Name, srv)
	r := audit.Record{
		Sandbox:   sb.Name,
		Host:      host,
		Port:      port,
		PathType:  audit.PathMCP,
		Decision:  string(policy.Deny),
		RuleID:    ruleCredentialMisuse,
		Reason:    m.Error(),
		Kind:      audit.KindCredentialMisuse,
		Status:    jsonrpc.CodeInvalidParams,
		MCPServer: srv.Key(),
		MCPMethod: recordName(method),
	}
	if method == "tools/call" {
		r.MCPTool = recordName(tool)
	}
	r = a.redact(r)
	if !a.limiter(sb.Name).misuse.Allow(time.Now(), m.Service, r.Host, func(s credentials.MisuseSummary) { a.misuseSummary(r, m, s) }) {
		return
	}
	if a.opts.Log != nil {
		a.opts.Log.Write(r)
	}
	a.log.Warn("mcp gateway: credential misuse blocked", "sandbox", sb.Name, "server", srv.Key(),
		"service", m.Service, "where", m.Where)
	a.misuseAlert(r, m, "Sandpit blocked an MCP request that sent a credential to a host outside its binding: "+r.Reason)
}

// misuseSummary reports the blocked requests that Misuse only counted. r
// and m are the last of them.
func (a *Auditor) misuseSummary(r audit.Record, m *credentials.Misuse, s credentials.MisuseSummary) {
	r.Reason = cleanText(s.Text(), 1000)
	r.MCPMethod, r.MCPTool = "", ""
	if a.opts.Log != nil {
		a.opts.Log.Write(r)
	}
	a.log.Warn("mcp gateway: more credential misuse blocked", "sandbox", r.Sandbox, "count", s.Count,
		"last_server", r.MCPServer, "last_service", m.Service)
	a.misuseAlert(r, m, r.Reason)
}

// misuseAlert sends the alert of a blocked credential.
func (a *Auditor) misuseAlert(r audit.Record, m *credentials.Misuse, message string) {
	if a.opts.Alerts == nil {
		return
	}
	a.opts.Alerts.Alert(r.Sandbox, events.Alert{
		Kind:    events.AlertCredentialMisuse,
		Message: message,
		Details: map[string]string{
			"sandbox":    r.Sandbox,
			"host":       r.Host,
			"service":    m.Service,
			"where":      m.Where,
			"mcp_server": r.MCPServer,
		},
	})
}

// Scrubbed tells that the answer of a server had a secret value, which the
// HTTP upstream removed before the sandbox got the answer. It logs a
// warning and sends a credential-misuse alert, at most once a minute for
// each server in each sandbox.
func (a *Auditor) Scrubbed(sb Sandbox, srv mcpdef.Server) {
	if a == nil {
		return
	}
	key := sb.Name + "\x00" + srv.Key()
	now := time.Now()
	a.mu.Lock()
	if last, ok := a.scrubAt[key]; ok && now.Sub(last) < scrubAlertGap {
		a.mu.Unlock()
		return
	}
	if len(a.scrubAt) >= maxScrubAlertKeys {
		for k, t := range a.scrubAt {
			if now.Sub(t) >= scrubAlertGap {
				delete(a.scrubAt, k)
			}
		}
	}
	a.scrubAt[key] = now
	a.mu.Unlock()
	host, _ := a.target(sb.Name, srv)
	host = a.redactText(sb.Name, host)
	a.log.Warn("mcp gateway: a secret value was removed from an answer", "sandbox", sb.Name, "server", srv.Key())
	if a.opts.Alerts != nil {
		a.opts.Alerts.Alert(sb.Name, events.Alert{
			Kind: events.AlertCredentialMisuse,
			Message: fmt.Sprintf("The MCP server %s sent a secret value in its answer. The gateway removed the value before the sandbox got the answer.",
				srv.Key()),
			Details: map[string]string{
				"sandbox":    sb.Name,
				"host":       host,
				"mcp_server": srv.Key(),
			},
		})
	}
}

// Forget drops the state of a sandbox: its rate limit and its alert
// times. Call it when the sandbox stops.
func (a *Auditor) Forget(sandbox string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	l := a.limits[sandbox]
	delete(a.limits, sandbox)
	prefix := sandbox + "\x00"
	for k := range a.scrubAt {
		if strings.HasPrefix(k, prefix) {
			delete(a.scrubAt, k)
		}
	}
	a.mu.Unlock()
	if l != nil {
		l.stop()
		l.misuse.Flush()
	}
}

// helperName returns the name of the helper sandbox of a stdio server.
func (a *Auditor) helperName(sandbox, server string) string {
	if a.opts.HelperName != nil {
		return a.opts.HelperName(sandbox, server)
	}
	return sandbox + "-mcp-" + server
}

// target returns the host and the port of the records of a server: the
// host and the port of the URL of a remote server, or "stdio:<helper>"
// and 0 for a stdio server.
func (a *Auditor) target(sandbox string, srv mcpdef.Server) (string, uint16) {
	switch {
	case srv.Transport.Remote():
		if h, p := srv.HostPort(); h != "" {
			return h, p
		}
	case srv.Transport == mcpdef.TransportStdio:
		return "stdio:" + a.helperName(sandbox, srv.Name), 0
	}
	return srv.Key(), 0
}

// callRecord returns the audit record of a Call.
func (a *Auditor) callRecord(c Call) audit.Record {
	host, port := a.target(c.Sandbox, c.Server)
	rule := c.Rule
	if rule == "" {
		rule = c.Server.RuleID()
	}
	r := audit.Record{
		Sandbox:       c.Sandbox,
		Host:          host,
		Port:          port,
		PathType:      audit.PathMCP,
		Decision:      string(policy.Deny),
		RuleID:        rule,
		Reason:        callReason(c),
		Kind:          audit.KindMCPCall,
		BytesReceived: max(c.Bytes, 0),
		DurationMS:    max(c.Duration.Milliseconds(), 0),
		Status:        c.Status,
		MCPServer:     c.Server.Key(),
		MCPMethod:     recordName(c.Method),
	}
	if c.Allowed {
		r.Decision = string(policy.Allow)
	}
	if c.Method == "tools/call" {
		r.MCPTool = recordName(c.Name)
	}
	return a.redact(r)
}

// recordName returns a name for a record: clean, and at most
// MaxNameLength bytes long.
func recordName(s string) string {
	if len(s) <= MaxNameLength {
		return cleanText(s, MaxNameLength)
	}
	return cleanText(s, MaxNameLength-len("..."))
}

// callReason returns the fixed reason of a Call record. It never holds a
// text of the server.
func callReason(c Call) string {
	switch {
	case !c.Allowed && c.Rule == policy.RuleMCPToolDenied:
		return "The tool filter of the MCP server blocks the tool."
	case !c.Allowed && c.Rule == policy.RuleMCPNotApproved:
		return "The MCP server waits for approval."
	case !c.Allowed:
		return "The MCP gateway refused the request."
	case c.Status == codeCancelled:
		return "The guest cancelled the request."
	case c.Status == CodeUnavailable:
		return "The MCP server was not available, or it did not answer in time."
	case c.Status != 0:
		return "The MCP server answered with an error."
	}
	return ""
}

// redact replaces the secret values of the bindings of the sandbox in the
// texts of a record. A tool name or a host can hold a value.
func (a *Auditor) redact(r audit.Record) audit.Record {
	r.Host = a.redactText(r.Sandbox, r.Host)
	r.MCPTool = a.redactText(r.Sandbox, r.MCPTool)
	r.Reason = a.redactText(r.Sandbox, r.Reason)
	return r
}

// redactText is AuditOptions.Redact, or the text as it is.
func (a *Auditor) redactText(sandbox, s string) string {
	if a.opts.Redact == nil || s == "" {
		return s
	}
	return a.opts.Redact(sandbox, s)
}

// writeLimited writes a record of a refused request with the rate limit
// of its sandbox.
func (a *Auditor) writeLimited(r audit.Record) {
	l := a.limiter(r.Sandbox)
	if l.take(time.Now()) {
		a.opts.Log.Write(r)
		return
	}
	l.count(r, func() { a.flush(r.Sandbox, l) })
}

// limiter returns the limiter of a sandbox.
func (a *Auditor) limiter(sandbox string) *auditLimiter {
	a.mu.Lock()
	defer a.mu.Unlock()
	if l := a.limits[sandbox]; l != nil {
		return l
	}
	if len(a.limits) >= maxAuditSandboxes {
		now := time.Now()
		for k, l := range a.limits {
			if l.idle(now) {
				delete(a.limits, k)
			}
		}
	}
	l := &auditLimiter{}
	a.limits[sandbox] = l
	return l
}

// flush writes the summary records of a limiter.
func (a *Auditor) flush(sandbox string, l *auditLimiter) {
	dropped, since := l.takeDropped()
	for k, d := range dropped {
		what := fmt.Sprintf("records with the decision %s and the rule %s", k.decision, k.ruleID)
		if k == (auditKey{}) {
			what = "records"
		}
		r := audit.Record{
			Sandbox:  sandbox,
			Host:     d.host,
			Port:     d.port,
			PathType: audit.PathMCP,
			Decision: k.decision,
			RuleID:   k.ruleID,
			Kind:     audit.KindMCPCall,
			Reason: cleanText(fmt.Sprintf("The sandbox made more than %g of these MCP records each second. The gateway did not write %d %s in the last %s. The last one was for %s.",
				auditRate, d.n, what, time.Since(since).Round(time.Millisecond), d.host), 1000),
		}
		if r.Decision == "" {
			r.Decision = string(policy.Deny)
		}
		a.opts.Log.Write(r)
	}
	if len(dropped) > 0 {
		a.log.Warn("mcp gateway: audit records were rate limited", "sandbox", sandbox)
	}
}

// auditKey is the kind of a record for the summary.
type auditKey struct {
	decision string
	ruleID   string
}

// auditDrop counts the records of one kind that the limit dropped.
type auditDrop struct {
	n    int
	host string
	port uint16
}

// auditLimiter is a token bucket for the limited records of one sandbox.
type auditLimiter struct {
	// misuse limits the reports of credential misuse.
	misuse credentials.MisuseLimiter

	mu      sync.Mutex
	tokens  float64
	last    time.Time
	started bool
	dropped map[auditKey]*auditDrop
	since   time.Time
	timer   *time.Timer
	stopped bool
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
	if l.stopped {
		return
	}
	if l.dropped == nil {
		l.dropped = map[auditKey]*auditDrop{}
		l.since = time.Now()
	}
	k := auditKey{decision: r.Decision, ruleID: r.RuleID}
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
	d.host, d.port = r.Host, r.Port
	if l.timer == nil {
		l.timer = time.AfterFunc(time.Second, flush)
	}
}

// takeDropped returns the dropped counts and the time of the first drop,
// and resets them.
func (l *auditLimiter) takeDropped() (map[auditKey]*auditDrop, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	dropped, since := l.dropped, l.since
	l.dropped, l.timer = nil, nil
	return dropped, since
}

// idle tells if the limiter has a full bucket and no dropped records, and
// no misuse in its time window, so that the Auditor can drop it.
func (l *auditLimiter) idle(now time.Time) bool {
	if !l.misuse.Idle(now) {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dropped != nil || l.timer != nil {
		return false
	}
	return !l.started || l.tokens+now.Sub(l.last).Seconds()*auditRate >= auditBurst
}

// stop stops the timer of the summary. The limiter takes no more drops.
func (l *auditLimiter) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	l.dropped = nil
}
