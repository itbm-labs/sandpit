package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// DNS limits.
const (
	// dnsTTL is the TTL of each answer. It is short, so that a change of
	// policy or of the upstream address has an effect soon.
	dnsTTL = 60
	// dnsMaxAnswers limits the A records of one answer.
	dnsMaxAnswers = 16
	// dnsMapMax limits the entries of the DNS map of one sandbox.
	dnsMapMax = 4096
	// dnsUDPMin is the DNS message size that each UDP client accepts.
	dnsUDPMin = 512
	// dnsUDPMax limits the EDNS size that the gateway uses.
	dnsUDPMax = 4096
)

// dnsMapTTL is the time that the DNS map keeps an answer. It is longer
// than the TTL, because programs keep addresses longer than the TTL.
var dnsMapTTL = time.Hour

// placeholderPrefix is the range of the placeholder addresses. It is the
// benchmark range of RFC 2544. policy.IsPrivate blocks it, so it is not a
// destination unless a CIDR rule allows it. The gateway never gives a real
// answer in this range.
var placeholderPrefix = netip.MustParsePrefix("198.18.0.0/15")

// dnsMap maps the addresses that the gateway gave to the guest to their
// names. The transparent path uses it when a connection has no SNI and no
// Host header.
//
// It also holds the placeholder addresses. With approvals on, a name that
// no allow rule can match gets a placeholder address, not a lookup on the
// host: a lookup sends the name to its DNS servers, so DNS would carry data
// to any domain with no approval. A connection to a placeholder address
// goes to the name, which the gateway resolves only for an allowed
// connection. A name that resolves to a loopback address of the host, which
// an IP rule opens, also gets a placeholder address, because the loopback
// address in the guest is the guest itself.
type dnsMap struct {
	mu sync.Mutex
	m  map[netip.Addr]dnsEntry
	// names maps a name to its placeholder address.
	names map[string]netip.Addr
	// next is the offset of the last placeholder address in the range.
	next uint32
}

type dnsEntry struct {
	name        string
	expires     time.Time
	placeholder bool
}

// del removes an entry. The caller holds mu.
func (d *dnsMap) del(ip netip.Addr) {
	if e, ok := d.m[ip]; ok && e.placeholder && d.names[e.name] == ip {
		delete(d.names, e.name)
	}
	delete(d.m, ip)
}

// set adds or replaces an entry, and keeps the map in its size limit. The
// caller holds mu.
func (d *dnsMap) set(ip netip.Addr, e dnsEntry, now time.Time) {
	if d.m == nil {
		d.m = map[netip.Addr]dnsEntry{}
		d.names = map[string]netip.Addr{}
	}
	if _, ok := d.m[ip]; ok {
		d.del(ip)
	} else if len(d.m) >= dnsMapMax {
		// Remove the expired entries, then the entry that expires first.
		var oldest netip.Addr
		var oldestT time.Time
		for k, e := range d.m {
			if !e.expires.After(now) {
				d.del(k)
				continue
			}
			if !oldest.IsValid() || e.expires.Before(oldestT) {
				oldest, oldestT = k, e.expires
			}
		}
		if len(d.m) >= dnsMapMax && oldest.IsValid() {
			d.del(oldest)
		}
	}
	d.m[ip] = e
	if e.placeholder {
		d.names[e.name] = ip
	}
}

func (d *dnsMap) put(ip netip.Addr, name string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.set(ip, dnsEntry{name: name, expires: now.Add(dnsMapTTL)}, now)
}

// placeholder returns the placeholder address of name. It gives the same
// address for the same name while the entry lives. It returns an invalid
// address when the range has no free address.
func (d *dnsMap) placeholder(name string, now time.Time) netip.Addr {
	d.mu.Lock()
	defer d.mu.Unlock()
	if a, ok := d.names[name]; ok {
		if e := d.m[a]; e.placeholder && e.name == name && e.expires.After(now) {
			e.expires = now.Add(dnsMapTTL)
			d.m[a] = e
			return a
		}
		d.del(a)
	}
	base := placeholderPrefix.Addr().As4()
	start := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
	size := uint32(1) << (32 - placeholderPrefix.Bits())
	for range size {
		d.next = (d.next + 1) % size
		v := start + d.next
		if b := byte(v); b == 0 || b == 255 {
			continue // Some programs refuse .0 and .255 addresses.
		}
		a := netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
		if e, ok := d.m[a]; ok && e.expires.After(now) {
			continue
		}
		d.set(a, dnsEntry{name: name, expires: now.Add(dnsMapTTL), placeholder: true}, now)
		return a
	}
	return netip.Addr{}
}

// entry returns the name of an address, and tells if the address is a
// placeholder.
func (d *dnsMap) entry(ip netip.Addr, now time.Time) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ip = ip.WithZone("").Unmap()
	e, ok := d.m[ip]
	if !ok {
		return "", false
	}
	if !e.expires.After(now) {
		d.del(ip)
		return "", false
	}
	return e.name, e.placeholder
}

func (d *dnsMap) lookup(ip netip.Addr, now time.Time) string {
	name, _ := d.entry(ip, now)
	return name
}

func (g *gw) handleDNS(ctx context.Context, sb *Sandbox, st *sbState, h helperproto.StreamHeader, conn net.Conn) {
	ctx, cancel := context.WithTimeout(ctx, dnsAnswerTimeout)
	defer cancel()
	_ = conn.SetDeadline(time.Now().Add(dnsTimeout))
	q, err := helperproto.ReadFrame(conn)
	if err != nil {
		return
	}
	ans := g.answerDNS(ctx, sb, st, q, h.Transport != "tcp")
	// An empty frame tells the helper to drop the query.
	_ = helperproto.WriteFrame(conn, ans)
}

// answerDNS answers one DNS message. It returns nil to drop the message.
func (g *gw) answerDNS(ctx context.Context, sb *Sandbox, st *sbState, q []byte, udp bool) []byte {
	var req dns.Msg
	if err := req.Unpack(q); err != nil {
		return formErr(q)
	}
	if req.Response {
		return nil // Not a query.
	}
	resp := new(dns.Msg)
	resp.Id = req.Id
	resp.Response = true
	resp.Opcode = req.Opcode
	resp.RecursionDesired = req.RecursionDesired
	resp.RecursionAvailable = true
	resp.CheckingDisabled = req.CheckingDisabled
	resp.Compress = true
	maxSize := dnsUDPMin
	edns := false
	if opt := req.IsEdns0(); opt != nil {
		edns = true
		maxSize = min(max(int(opt.UDPSize()), dnsUDPMin), dnsUDPMax)
		if opt.Version() != 0 {
			resp.Rcode = dns.RcodeBadVers
		}
	}
	done := func() []byte {
		if edns {
			resp.SetEdns0(uint16(maxSize), false)
		}
		return pack(resp, maxSize, udp)
	}
	switch {
	case resp.Rcode != dns.RcodeSuccess:
		return done()
	case req.Opcode != dns.OpcodeQuery:
		resp.Rcode = dns.RcodeNotImplemented
		return done()
	case len(req.Question) == 0:
		resp.Rcode = dns.RcodeFormatError
		return done()
	case len(req.Question) > 1:
		// Each message has one question in practice (RFC 9619).
		resp.Rcode = dns.RcodeRefused
		return done()
	}
	qq := req.Question[0]
	resp.Question = []dns.Question{qq}
	if qq.Qclass != dns.ClassINET {
		resp.Rcode = dns.RcodeRefused
		return done()
	}
	name := strings.ToLower(strings.TrimSuffix(qq.Name, "."))
	switch netconf.Canonical(name) {
	case netconf.GatewayName, netconf.MirrorName, netconf.MCPName:
		// The registry mirror and the MCP gateway are services of the
		// gateway. Their names resolve also when the service is off: the
		// gateway then denies the connection with policy.RuleGateway.
		if qq.Qtype == dns.TypeA {
			resp.Answer = []dns.RR{aRecord(qq.Name, netconf.GatewayIP)}
		}
		return done()
	case netconf.HostName:
		if qq.Qtype == dns.TypeA {
			resp.Answer = []dns.RR{aRecord(qq.Name, netconf.HostServicesIP)}
		}
		return done()
	}
	rec := audit.Record{
		Sandbox:  sb.Name,
		Host:     cleanText(name, 260),
		Port:     netconf.DNSPort,
		PathType: audit.PathDNS,
	}
	qtype := dns.TypeToString[qq.Qtype]
	if qtype == "" {
		qtype = fmt.Sprintf("TYPE%d", qq.Qtype)
	}
	// A decision hook can allow a name that no rule allows (PhaseDNS).
	dd := g.decideDNS(ctx, sb.Name, name, qq.Qtype)
	if !dd.Allowed {
		resp.Rcode = dns.RcodeNameError
		rec.Decision = string(policy.Deny)
		if rec.RuleID = dd.RuleID; rec.RuleID == "" {
			rec.RuleID = g.dnsRuleID(sb.Name, name, false)
		}
		switch {
		case isLocalhostName(name):
			rec.RuleID = policy.RulePrivateAddress
			rec.Reason = fmt.Sprintf("%s query: the name is a loopback name. No rule can allow it, so the gateway does not resolve it.", qtype)
		case dd.Reason != "":
			rec.Reason = fmt.Sprintf("%s query: %s The gateway does not resolve the name.", qtype, dd.Reason)
		case rec.RuleID == policy.RulePresetDefault || rec.RuleID == policy.RuleKitDefaultDeny:
			rec.Reason = fmt.Sprintf("%s query: no allow rule can match the name, so the gateway does not resolve it.", qtype)
		case rec.RuleID == policy.RuleOrgInvalid:
			rec.Reason = fmt.Sprintf("%s query: the organisation policy is not valid or it expired, so the gateway resolves no name.", qtype)
		case rec.RuleID == policy.RuleOrgNotAllowed:
			rec.Reason = fmt.Sprintf("%s query: no rule of the organisation policy can match the name, so the gateway does not resolve it.", qtype)
		default:
			rec.Reason = fmt.Sprintf("%s query: rule %s denies the name, so the gateway does not resolve it.", qtype, rec.RuleID)
		}
		g.auditLimited(st, rec)
		return done()
	}
	rec.Decision = string(policy.Allow)
	if rec.RuleID = dd.RuleID; rec.RuleID == "" {
		rec.RuleID = g.dnsRuleID(sb.Name, name, true)
	}
	if qq.Qtype != dns.TypeA {
		g.answerRecords(ctx, st, qq, name, qtype, resp, rec)
		return done()
	}
	if rec.RuleID == ruleDNSApprovals {
		// Only approvals let the name through, and no approval is given
		// yet. The gateway does not send the name to the DNS servers of
		// the host.
		a := st.dns.placeholder(name, time.Now())
		if !a.IsValid() {
			resp.Rcode = dns.RcodeServerFailure
			rec.Reason = "A query: the gateway has no free placeholder address."
			g.auditLimited(st, rec)
			return done()
		}
		resp.Answer = []dns.RR{aRecord(qq.Name, a)}
		rec.IP = a.String()
		rec.Reason = "A query: no rule allows the name. The gateway gives a placeholder address, and resolves the name only for a connection that the user allows."
		g.auditLimited(st, rec)
		return done()
	}
	addrs, err := g.lookupGuest(ctx, sb, name)
	if errors.Is(err, errProxyResolves) {
		// The guest gets an address that stands for the name. The gateway
		// then sends the name to the upstream proxy.
		if a := st.dns.placeholder(name, time.Now()); a.IsValid() {
			resp.Answer = []dns.RR{aRecord(qq.Name, a)}
			rec.IP = a.String()
			rec.Reason = "A query: the host cannot resolve the name, but the upstream proxy may (network.upstream_proxy_resolves). The gateway gives a placeholder address."
		} else {
			resp.Rcode = dns.RcodeServerFailure
			rec.Reason = "A query: the gateway has no free placeholder address."
		}
		g.auditLimited(st, rec)
		return done()
	}
	if err != nil {
		var de *net.DNSError
		if errors.As(err, &de) && de.IsNotFound {
			resp.Rcode = dns.RcodeNameError
			rec.Reason = "A query: the name does not exist."
		} else {
			resp.Rcode = dns.RcodeServerFailure
			rec.Reason = "A query: the lookup on the host failed."
		}
		g.auditLimited(st, rec)
		return done()
	}
	now := time.Now()
	var blocked, denied netip.Addr
	var deniedBy *policy.Rule
	var rules []policy.Rule
	var loopback netip.Addr
	for _, a := range addrs {
		if len(resp.Answer) >= dnsMaxAnswers {
			break
		}
		if placeholderPrefix.Contains(a) {
			// The range of the placeholder addresses is never a real
			// answer.
			blocked = a
			continue
		}
		if r := g.opts.Policy.DeniedAddr(sb.Name, a, 0); r != nil {
			// An IP or CIDR deny rule for all ports denies each connection
			// to the address, so the guest gets the other addresses.
			denied, deniedBy = a, r
			continue
		}
		if policy.IsPrivate(a) {
			if rules == nil {
				rules = g.opts.Policy.HostRules(sb.Name)
			}
			if !ipRuleAllows(rules, a) {
				blocked = a
				continue
			}
			if a.IsLoopback() {
				loopback = a
				continue
			}
		}
		resp.Answer = append(resp.Answer, aRecord(qq.Name, a))
		st.dns.put(a, name, now)
		if rec.IP == "" {
			rec.IP = a.String()
		}
	}
	placeholder := false
	if len(resp.Answer) == 0 && loopback.IsValid() {
		// An IP rule opens a loopback address of the host. In the guest,
		// that address is the guest itself, so the guest gets a placeholder
		// address. The gateway then dials the name, with all the checks of
		// the address.
		if a := st.dns.placeholder(name, now); a.IsValid() {
			resp.Answer = []dns.RR{aRecord(qq.Name, a)}
			rec.IP = a.String()
			placeholder = true
		}
	}
	switch {
	case placeholder:
		rec.Reason = fmt.Sprintf("A query: the name resolves to %s, a loopback address of the host. The gateway gives a placeholder address, and connects to the name.", loopback)
	case loopback.IsValid() && len(resp.Answer) == 0:
		resp.Rcode = dns.RcodeServerFailure
		rec.Reason = "A query: the gateway has no free placeholder address."
	case len(resp.Answer) > 0:
		rec.Reason = fmt.Sprintf("A query: %d addresses.", len(resp.Answer))
	case deniedBy != nil:
		// An empty answer: the name has only denied or blocked addresses.
		rec.Decision = string(policy.Deny)
		rec.RuleID = deniedBy.ID
		rec.IP = denied.String()
		rec.Reason = fmt.Sprintf("A query: the name resolves to %s, and rule %s denies it.", denied, deniedBy.ID)
	case blocked.IsValid():
		// An empty answer: the name has only blocked addresses.
		rec.Decision = string(policy.Deny)
		rec.RuleID = policy.RulePrivateAddress
		rec.IP = blocked.String()
		rec.Reason = fmt.Sprintf("A query: the name resolves to %s, a private, loopback, link-local or metadata address. Only an IP or CIDR rule can allow it.", blocked)
	default:
		rec.Reason = "A query: the name has no IPv4 address."
	}
	g.auditLimited(st, rec)
	return done()
}

// isLocalhostName tells if a name is a loopback name (RFC 6761). The policy
// engine never allows these names.
func isLocalhostName(name string) bool {
	return name == "localhost" || strings.HasSuffix(name, ".localhost")
}

// lookupHost resolves name on the host (see lookupAgain).
func (g *gw) lookupHost(ctx context.Context, network, name string) ([]netip.Addr, error) {
	return lookupAgain(ctx, func(ctx context.Context) ([]netip.Addr, error) {
		return g.res.LookupNetIP(ctx, network, name)
	})
}

// lookupTries is the largest number of tries of one lookup on the host.
const lookupTries = 3

// lookupAgain does a lookup on the host, in lookupTimeout at most, or until
// ctx ends. When no answer comes in lookupRetry, it asks again, because a DNS
// packet can get lost. The last try gets the rest of the time. An answer,
// also "no such host", ends the lookup.
func lookupAgain[T any](ctx context.Context, lookup func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	end, _ := ctx.Deadline()
	for range lookupTries - 1 {
		if time.Until(end) < lookupRetry+lookupLast {
			break
		}
		// The end of a try must come before the next one starts: the Go
		// resolver joins two lookups of a name that run at the same time.
		try, cancelTry := context.WithTimeout(ctx, lookupRetry)
		out, err := lookup(try)
		again := err != nil && try.Err() != nil && ctx.Err() == nil
		cancelTry()
		if !again {
			return out, err
		}
	}
	return lookup(ctx)
}

// lookup resolves name to IPv4 addresses on the host.
func (g *gw) lookup(ctx context.Context, name string) ([]netip.Addr, error) {
	addrs, err := g.lookupHost(ctx, "ip4", name)
	return onlyIPv4(addrs), err
}

// onlyIPv4 returns the IPv4 addresses of a list, each one time.
func onlyIPv4(addrs []netip.Addr) []netip.Addr {
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		a = a.WithZone("").Unmap()
		if a.Is4() && !containsAddr(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func containsAddr(list []netip.Addr, a netip.Addr) bool {
	for _, b := range list {
		if a == b {
			return true
		}
	}
	return false
}

// ipRuleAllows tells if an IP or CIDR allow rule contains the address, on
// any port. The connection that follows gets its own decision. A kit rule
// cannot open a private address (see package policy), so it does not
// count.
func ipRuleAllows(rules []policy.Rule, a netip.Addr) bool {
	for _, r := range rules {
		if r.Action != policy.Allow || r.Kind != policy.KindNetwork || r.Source == policy.SourceKit {
			continue
		}
		for _, h := range r.Hosts {
			p, err := policy.ParsePattern(h)
			if err == nil && p.IsIP() && p.Prefix.Contains(a) {
				return true
			}
		}
	}
	return false
}

// dnsRuleID finds the rule for a DNS audit record: the deny rule for all
// ports that matches the name, or the first allow rule that can match it.
// For a refused name, the organisation policy comes first, in the order
// of policy.Engine.DNSAllowed: a policy that is not valid or that expired
// gives policy.RuleOrgInvalid, a deny rule of the organisation gives its
// ID, and the closed mode gives policy.RuleOrgNotAllowed when no allow
// rule of the organisation can match the name.
func (g *gw) dnsRuleID(sandbox, name string, allowed bool) string {
	var org *policy.Org
	if !allowed {
		org = g.opts.Policy.Org()
		if org != nil && (org.State == policy.OrgInvalid || org.State == policy.OrgExpired) {
			return policy.RuleOrgInvalid
		}
		if org != nil && org.State != policy.OrgActive {
			org = nil
		}
		if org != nil {
			if id := denyRuleForName(org.Rules, name); id != "" {
				return id
			}
			if org.Mode != policy.OrgModeOpen && len(org.DecisionHooks) == 0 && !orgCouldAllow(org.Rules, name) {
				return policy.RuleOrgNotAllowed
			}
		}
	}
	for _, r := range g.opts.Policy.HostRules(sandbox) {
		if r.Kind != policy.KindNetwork {
			continue
		}
		if allowed != (r.Action == policy.Allow) {
			continue
		}
		for _, h := range r.Hosts {
			p, err := policy.ParsePattern(h)
			if err != nil || p.IsIP() {
				continue
			}
			if allowed && p.CouldMatchName(name) || !allowed && p.Port == 0 && p.MatchHost(name, 0) {
				return r.ID
			}
		}
	}
	// The preset does not apply to a sandbox whose kits set a network
	// policy.
	kit := g.opts.Policy.KitPhaseOf(sandbox) != policy.KitPhaseNone
	switch {
	case !allowed && kit:
		return policy.RuleKitDefaultDeny
	case !allowed:
		return policy.RulePresetDefault
	case !kit && g.opts.Policy.Preset() == policy.PresetAllowAll:
		return policy.RulePresetAllowAll
	default:
		return ruleDNSApprovals
	}
}

// denyRuleForName returns the ID of the first network deny rule for all
// ports that matches the name, or "".
func denyRuleForName(rules []policy.Rule, name string) string {
	for _, r := range rules {
		if r.Kind != policy.KindNetwork || r.Action != policy.Deny {
			continue
		}
		for _, h := range r.Hosts {
			p, err := policy.ParsePattern(h)
			if err == nil && !p.IsIP() && p.Port == 0 && p.MatchHost(name, 0) {
				return r.ID
			}
		}
	}
	return ""
}

// orgCouldAllow tells if an allow rule of the organisation (network or
// HTTP) can match the name on some port, as the closed mode of the engine
// checks it.
func orgCouldAllow(rules []policy.Rule, name string) bool {
	for _, r := range rules {
		if r.Action != policy.Allow {
			continue
		}
		for _, h := range r.Hosts {
			p, err := policy.ParsePattern(h)
			if err == nil && !p.IsIP() && p.CouldMatchName(name) {
				return true
			}
		}
	}
	return false
}

func aRecord(name string, ip netip.Addr) dns.RR {
	return &dns.A{
		Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: dnsTTL},
		A:   ip.AsSlice(),
	}
}

// pack packs the answer. For UDP, a large answer is cut to the size that
// the client accepts, with the TC bit set.
func pack(m *dns.Msg, maxSize int, udp bool) []byte {
	if udp {
		m.Truncate(maxSize)
	}
	b, err := m.Pack()
	if err != nil || len(b) > helperproto.MaxFrame {
		return nil
	}
	return b
}

// formErr answers a message that cannot be parsed with FORMERR, when its
// header can be read. It returns nil (drop) for a short message or for a
// response.
func formErr(q []byte) []byte {
	if len(q) < 12 || q[2]&0x80 != 0 {
		return nil
	}
	out := make([]byte, 12)
	copy(out[:2], q[:2])
	// QR, the opcode and RD of the query; RA; RCODE FORMERR.
	out[2] = 0x80 | q[2]&0x79
	out[3] = 0x80 | byte(dns.RcodeFormatError)
	return out
}
