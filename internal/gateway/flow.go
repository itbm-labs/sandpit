package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/policy"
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
	// creds are the credential bindings of the sandbox at the start of the
	// connection, or nil.
	creds *credentials.Sandbox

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
		creds: sb.CurrentCreds(),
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
		return f.g.notApproved(f.ctx, ruleID)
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

// notApproved is the decision for a deny of approvals.Manager.Ask with
// ruleID.
func (g *gw) notApproved(ctx context.Context, ruleID string) policy.Decision {
	d := policy.Decision{Action: policy.Deny, RuleID: ruleID, Reason: g.opts.Approvals.DenyReason(ruleID)}
	if ruleID == policy.RuleApprovalDenied && ctx.Err() != nil {
		d.Reason = "The connection ended before the user answered the approval."
	}
	return d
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
	if req.Host != "" && !literal(req.Host).IsValid() {
		// The gateway dials the name: the address that the guest chose does
		// not count, as in the engine. The rules of the addresses of the
		// name apply when the gateway resolves it (see decideAddrs).
		req.IP = netip.Addr{}
	}
	return narrowOnce(f.g.opts.Policy.HostRules(f.sb.Name), req, d)
}

// audit writes a record of the flow, with the rate limit of the sandbox.
// It first removes the secret values of the sandbox from the record (see
// redact), and it returns the record that it wrote.
func (f *flow) audit(r audit.Record) audit.Record {
	r = f.redact(r)
	f.g.auditLimited(f.st, r)
	return r
}

// auditFailed is audit for an allowed connection or request with no connection
// to a server: a program that tries a server that is down again and again must
// not flood the log.
func (f *flow) auditFailed(r audit.Record) audit.Record {
	r = f.redact(r)
	f.g.auditFailed(f.st, r)
	return r
}

// redact replaces each placeholder and each real value of the credential
// bindings of the sandbox in the text of a record with "[redacted]". The
// guest chooses the host, the method and the path, and an agent that can
// read a real value (for example in a workspace file) can put it there. No
// record, event or log line has a secret value.
func (f *flow) redact(r audit.Record) audit.Record {
	return redactRecord(f.g.redactValues(f.creds), r)
}

// redactValues returns the values that redactRecord removes for a sandbox
// with the bindings creds, or nil when it has none. It can run a credential
// helper. On a store error, the values redact all text.
func (g *gw) redactValues(creds *credentials.Sandbox) *credentials.Values {
	if g.opts.Injector == nil || creds == nil || len(creds.Bindings) == 0 {
		return nil
	}
	vals, _ := g.opts.Injector.Load(creds)
	return vals
}

// redactRecord removes vals from the text of r (see flow.redact).
func redactRecord(vals *credentials.Values, r audit.Record) audit.Record {
	if vals == nil {
		return r
	}
	r.Host = vals.Redact(r.Host)
	r.Method = vals.Redact(r.Method)
	r.Path = vals.Redact(r.Path)
	r.Reason = vals.Redact(r.Reason)
	return r
}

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
	r = f.audit(r)
	f.log.Debug("gateway: connection denied", "host", r.Host, "ip", r.IP, "port", port, "rule", d.RuleID)
}

// packetsDropped writes the record of the packets that the network stack
// dropped: UDP other than DNS, or ICMP echo requests. The stack reports each
// destination at most once each minute, with the number of packets.
func (f *flow) packetsDropped() {
	ip, port := f.hdr.Dst.Addr().WithZone("").Unmap(), f.hdr.Dst.Port()
	n := max(f.hdr.Count, 1)
	var pt audit.PathType
	d := policy.Decision{Action: policy.Deny}
	switch f.hdr.Transport {
	case "udp":
		pt, d.RuleID = audit.PathUDP, ruleUDPBlocked
		d.Reason = "The gateway sends no UDP packets, except DNS queries to its own DNS server. Use a TCP protocol. No rule can allow UDP."
	case "icmp":
		pt, d.RuleID = audit.PathICMP, ruleICMPBlocked
		d.Reason = "The gateway sends no ICMP packets, so ping does not work. To test a host, use TCP, for example curl. No rule can allow ICMP."
	default:
		f.log.Debug("gateway: drop report of an unknown transport")
		return
	}
	if !ip.IsValid() {
		return
	}
	if n > 1 {
		d.Reason += fmt.Sprintf(" The sandbox sent %d packets to this destination since the last record.", n)
	}
	host, placeholder := f.st.dns.entry(ip, time.Now())
	switch {
	case ip == netconf.HostServicesIP:
		host = netconf.HostName
	case ip == netconf.GatewayIP:
		host = netconf.GatewayName
	}
	if placeholder {
		// The address stands only for the name.
		ip = netip.Addr{}
	}
	f.audit(f.record(pt, host, ip, port, d))
}

// decideAddrs applies the rules of the addresses that the gateway dials
// for a host name to the decision for the name (see
// policy.Engine.DecideAddrs).
func (f *flow) decideAddrs(req policy.Request, addrs []netip.Addr, d policy.Decision) policy.Decision {
	req.Sandbox = f.sb.Name
	return f.g.opts.Policy.DecideAddrs(req, addrs, d)
}

// pinAddrs is for an allowed connection that the gateway dials by name. It
// resolves the name on the host, keeps the addresses on u for the dial, and
// applies the rules of these addresses to u.dec, which can then be a deny
// or have HTTPRules. IP and CIDR rules then count for the addresses that
// the gateway dials, and not for the address that the guest chose. It
// returns the dial error when the gateway cannot dial the name.
//
// With canIntercept, a host that the gateway decrypts for its name alone is
// not resolved here: each request resolves it, after the credential check
// of the request (httpProxy.checkAddrs), because the name can hold a value
// and the lookup sends it to the DNS servers of the host. Any other host is
// resolved now, as the dial would do.
func (f *flow) pinAddrs(u *upstream, canIntercept bool) error {
	if u.dec.Action != policy.Allow || !u.byName() {
		return nil
	}
	if canIntercept && f.needsIntercept(u.host, u.ip, u.port, u.dec) {
		return nil
	}
	addrs, err := f.g.checkedAddrs(f.ctx, f.sb, u)
	if err != nil {
		return err
	}
	if len(addrs) == 0 {
		u.dec.Reason += proxyResolvesNote
		return nil
	}
	u.addrs = addrs
	host, _, _ := u.target()
	u.dec = f.decideAddrs(policy.Request{Host: host, Port: u.port}, addrs, u.dec)
	return nil
}

// needsIntercept tells if the gateway must decrypt TLS for the host: for a
// credential binding, for a registry login of docker-auth@1, for HTTP rules
// or for a host that takes only the credentials of the gateway
// (credentials.only_injected). ip is the destination when the guest gives no
// host name. Only HTTP rules and the binding of a custom secret can be for an
// address.
func (f *flow) needsIntercept(host string, ip netip.Addr, port uint16, d policy.Decision) bool {
	if d.HTTPRules {
		return true
	}
	inj := f.g.opts.Injector
	if host == "" {
		return ip.IsValid() && inj != nil && f.creds != nil &&
			inj.Bound(f.creds, net.JoinHostPort(addrString(ip), strconv.Itoa(int(port))))
	}
	if f.g.opts.Policy.Intercept(f.sb.Name, host, port) {
		return true
	}
	// The registry logins of docker-auth@1.
	if credentials.DockerAuthFor(f.sb.ID).Intercepts(host, port) {
		return true
	}
	hp := net.JoinHostPort(host, strconv.Itoa(int(port)))
	return inj != nil && (inj.HostKeys(hp) != credentials.KeysAny || f.creds != nil && inj.Bound(f.creds, hp))
}

// oauthSandbox returns the sandbox for the OAuth endpoints: its name and
// the available credential services with an OAuth provider that it binds.
// It returns nil when the gateway has no OAuth endpoints or no credential
// injector, or the sandbox binds no such service. With no injector, no
// credential check runs before the endpoints and no scrub runs after them.
func (f *flow) oauthSandbox() *oauth.Sandbox {
	if f.g.opts.OAuth == nil || f.g.opts.Injector == nil || f.creds == nil {
		return nil
	}
	var services []string
	for _, b := range f.creds.Bindings {
		if b.Custom || b.KeyOnly || slices.Contains(services, b.Service) {
			continue
		}
		if svc, ok := credentials.LookupService(b.Service); ok && svc.Available() && svc.OAuth != "" {
			services = append(services, b.Service)
		}
	}
	if len(services) == 0 {
		return nil
	}
	return &oauth.Sandbox{Name: f.sb.Name, Services: services}
}

// misuse reports a blocked credential: an audit record of kind
// credential-misuse, a log line and an alert. None has a secret value:
// the value can be in the host or the path, so they use the redacted
// record. r is the record of the request, with its method, path, status,
// bytes and duration. A placeholder that went to another host of its own
// provider gives a usual deny record, with no alert: Codex with an API key
// asks chatgpt.com for its models, for example, when the refresh of its
// model list is on. Over the limit of the sandbox, one summary at the end
// of the time window stands for a misuse (see credentials.MisuseLimiter).
func (f *flow) misuse(r audit.Record, m *credentials.Misuse) {
	r.Decision = string(policy.Deny)
	r.RuleID = misuseRule(m)
	r.Reason = m.Error()
	if r.Status == 0 {
		r.Status = http.StatusForbidden
	}
	if m.SameProvider {
		r = f.audit(r)
		f.log.Info("gateway: a credential is not for this host of its provider", "host", r.Host, "service", m.Service, "where", m.Where)
		return
	}
	r.Kind = audit.KindCredentialMisuse
	r = f.redact(r)
	if !f.st.misuse.Allow(time.Now(), m.Service, r.Host, func(s credentials.MisuseSummary) { f.misuseSummary(r, m, s) }) {
		return
	}
	f.g.audit(r)
	f.log.Warn("gateway: credential misuse blocked", "host", r.Host, "service", m.Service, "where", m.Where)
	f.misuseAlert(r, m, "Sandpit blocked a request that sent a credential to a host outside its binding: "+r.Reason)
}

// misuseSummary reports the blocked requests that misuse only counted. r
// and m are the last of them.
func (f *flow) misuseSummary(r audit.Record, m *credentials.Misuse, s credentials.MisuseSummary) {
	sum := audit.Record{
		Sandbox:  r.Sandbox,
		Host:     r.Host,
		Port:     r.Port,
		PathType: r.PathType,
		Decision: r.Decision,
		RuleID:   r.RuleID,
		Reason:   cleanText(s.Text(), 1000),
		Kind:     r.Kind,
		Count:    s.Count,
		Since:    s.Since.UTC(),
	}
	if len(s.Hosts) > 1 {
		sum.Host, sum.Port = audit.ManyHosts, 0
	}
	f.g.audit(sum)
	f.log.Warn("gateway: more credential misuse blocked", "count", s.Count, "last_host", r.Host, "last_service", m.Service)
	f.misuseAlert(r, m, cleanText(s.Text(), 1000))
}

// misuseAlert sends the alert of a blocked credential.
func (f *flow) misuseAlert(r audit.Record, m *credentials.Misuse, message string) {
	if f.g.opts.Bus == nil {
		return
	}
	f.g.opts.Bus.Alert(f.sb.Name, events.Alert{
		Kind:    events.AlertCredentialMisuse,
		Message: message,
		Details: map[string]string{
			"sandbox": f.sb.Name,
			"host":    r.Host,
			"service": m.Service,
			"where":   m.Where,
		},
	})
}

// Limits of the own-credential alerts of one sandbox. The guest chooses the
// host, and a wildcard host has many names.
const (
	ownKeyAlertEvery = 10 * time.Minute
	maxOwnKeyHosts   = 32
)

// ownKeyAlert sends the alert of a request that the gateway blocked because
// it has a credential that is not from the gateway. For each host, it sends
// one alert in ownKeyAlertEvery. host is a host of credentials.HostKeys.
func (f *flow) ownKeyAlert(host, reason string) {
	if f.g.opts.Bus == nil {
		return
	}
	now := time.Now()
	st := f.st
	st.ownKeyMu.Lock()
	maps.DeleteFunc(st.ownKeys, func(_ string, at time.Time) bool { return now.Sub(at) >= ownKeyAlertEvery })
	_, had := st.ownKeys[host]
	if had || len(st.ownKeys) >= maxOwnKeyHosts {
		st.ownKeyMu.Unlock()
		return
	}
	if st.ownKeys == nil {
		st.ownKeys = map[string]time.Time{}
	}
	st.ownKeys[host] = now
	st.ownKeyMu.Unlock()
	f.log.Warn("gateway: blocked a request with a credential that is not from the gateway", "host", host)
	f.g.opts.Bus.Alert(f.sb.Name, events.Alert{
		Kind:    events.AlertOwnCredential,
		Message: "The sandbox used a credential that is not from Sandpit for " + host + ". The gateway blocked the request. A program in the sandbox can use the key of another person to send data to the account of that person.",
		Details: map[string]string{"sandbox": f.sb.Name, "host": host, "reason": reason},
	})
}

// misuseRule returns the rule ID of a blocked credential.
func misuseRule(m *credentials.Misuse) string {
	if m.SameProvider {
		return policy.RuleCredentialHost
	}
	return ruleCredentialMisuse
}
