package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Limits of the answers of the DNS types other than A.
const (
	// dnsMaxRecords limits the records of one answer.
	dnsMaxRecords = 64
	// dnsMaxText limits the text of all TXT records of one answer.
	dnsMaxText = 16 << 10
	// dnsMaxService is the length of a service name (RFC 6335).
	dnsMaxService = 15
)

// Limits of the lookups of these types for one sandbox: recordBurst at
// once, and recordRate each second after that. Programs make few of these
// queries. Tests change the values.
var (
	recordRate  = 10.0
	recordBurst = 100.0
)

// RecordResolver looks up the DNS records other than addresses.
// *net.Resolver satisfies it. When Options.Resolver does not, the gateway
// gives empty answers for these types.
type RecordResolver interface {
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupSRV(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

var _ RecordResolver = (*net.Resolver)(nil)

// decideDNS decides a query of the guest for a name that is not a name of
// the gateway.
//
// The name of an SRV query starts with a service and a protocol, for
// example _mongodb._tcp.db.example.com. A rule for db.example.com also
// lets this query through, when no rule denies the complete name.
func (g *gw) decideDNS(ctx context.Context, sandbox, name string, qtype uint16) policy.DNSDecision {
	if qtype == dns.TypeSRV {
		if id := g.serviceRule(sandbox, name); id != "" {
			return policy.DNSDecision{Allowed: true, RuleID: id}
		}
	}
	return g.opts.Policy.DecideDNS(ctx, sandbox, name)
}

// serviceRule returns the ID of the rule for the host of a service name, or
// "" when the usual decision for the complete name applies.
func (g *gw) serviceRule(sandbox, name string) string {
	host, ok := serviceHost(name)
	if !ok || gatewayName(host) {
		return ""
	}
	e := g.opts.Policy
	if e.DNSAllowed(sandbox, name) {
		if g.dnsRuleID(sandbox, name, true) != ruleDNSApprovals {
			return "" // A rule allows the complete name.
		}
	} else {
		switch g.dnsRuleID(sandbox, name, false) {
		case policy.RulePresetDefault, policy.RuleKitDefaultDeny, policy.RuleOrgNotAllowed:
		default:
			return "" // A rule denies the complete name.
		}
	}
	if !e.DNSAllowed(sandbox, host) {
		return ""
	}
	if id := g.dnsRuleID(sandbox, host, true); id != ruleDNSApprovals {
		return id
	}
	return ""
}

// serviceHost returns the host of a service name (RFC 2782): the name with
// no _service and _proto labels. The guest selects the service name, so it
// must have the form of RFC 6335: this leaves almost no room for data.
func serviceHost(name string) (string, bool) {
	service, rest, ok := strings.Cut(name, ".")
	if !ok || !strings.HasPrefix(service, "_") {
		return "", false
	}
	service = service[1:]
	if service == "" || len(service) > dnsMaxService {
		return "", false
	}
	letter := false
	for i := 0; i < len(service); i++ {
		switch c := service[i]; {
		case c >= 'a' && c <= 'z':
			letter = true
		case c >= '0' && c <= '9', c == '-' && i > 0 && i < len(service)-1 && service[i-1] != '-':
		default:
			return "", false
		}
	}
	proto, host, ok := strings.Cut(rest, ".")
	if !letter || !ok || host == "" {
		return "", false
	}
	switch proto {
	case "_tcp", "_udp", "_tls", "_sctp":
		return host, true
	}
	return "", false
}

// gatewayName tells if the gateway itself answers for the name.
func gatewayName(name string) bool {
	switch netconf.Canonical(name) {
	case netconf.GatewayName, netconf.MirrorName, netconf.MCPName, netconf.HostName:
		return true
	}
	return false
}

// answerRecords answers a query for a type other than A of a name that the
// policy allows. rec is the audit record of the query.
func (g *gw) answerRecords(ctx context.Context, st *sbState, qq dns.Question, name, qtype string, resp *dns.Msg, rec audit.Record) {
	defer func() { g.auditLimited(st, rec) }()
	switch qq.Qtype {
	case dns.TypeSRV, dns.TypeTXT, dns.TypeMX, dns.TypeCNAME:
	case dns.TypeAAAA:
		rec.Reason = "AAAA query: the answer is empty, because the sandbox has no IPv6 route. The program uses the A records."
		return
	case dns.TypeHTTPS, dns.TypeSVCB:
		// These records can have keys that hide the host name of a TLS
		// connection (ECH), and the policy needs that name.
		rec.Reason = qtype + " query: the answer is empty, so that the host name of the TLS connection stays visible for the policy. The program uses the A records."
		return
	default:
		rec.Reason = qtype + " query: the answer is empty. The gateway answers only A, CNAME, MX, SRV and TXT queries."
		return
	}
	if rec.RuleID == ruleDNSApprovals {
		// As for an A query, the name does not go to the DNS servers of
		// the host. No connection follows, so there is nothing to approve.
		rec.Reason = qtype + " query: no rule allows the name, so the answer is empty. Add an allow rule for the name to get these records."
		return
	}
	res, ok := g.res.(RecordResolver)
	if !ok {
		rec.Reason = qtype + " query: the answer is empty, because the resolver of the gateway gives only addresses."
		return
	}
	if !st.records.take(time.Now(), recordRate, recordBurst) {
		resp.Rcode = dns.RcodeRefused
		rec.Decision = string(policy.Deny)
		rec.RuleID = policy.RuleDNSLimit
		rec.Reason = fmt.Sprintf("%s query: the sandbox sent too many CNAME, MX, SRV and TXT queries. The gateway resolves at most %g each second.", qtype, recordRate)
		return
	}
	rrs, cut, err := g.lookupRecords(ctx, res, qq, name)
	if err != nil {
		// The host cannot tell a missing name from a name with no record of
		// this type. NXDOMAIN would also hide the A records of the name, so
		// the answer is then empty.
		var de *net.DNSError
		if errors.As(err, &de) && de.IsNotFound {
			rec.Reason = qtype + " query: the name has no record of this type."
			return
		}
		resp.Rcode = dns.RcodeServerFailure
		rec.Reason = qtype + " query: the lookup on the host failed."
		return
	}
	resp.Answer = rrs
	switch {
	case cut:
		rec.Reason = fmt.Sprintf("%s query: %d records. The gateway left out records that are not valid or that are over its limits.", qtype, len(rrs))
	default:
		rec.Reason = fmt.Sprintf("%s query: %d records.", qtype, len(rrs))
	}
}

// lookupRecords looks up the records of a query on the host. It leaves out
// records that are not valid or that are over the limits, and then returns
// cut as true.
func (g *gw) lookupRecords(ctx context.Context, res RecordResolver, qq dns.Question, name string) (rrs []dns.RR, cut bool, err error) {
	// With the dot at the end, the resolver adds no search domain.
	fqdn := name + "."
	hdr := dns.RR_Header{Name: qq.Name, Rrtype: qq.Qtype, Class: dns.ClassINET, Ttl: dnsTTL}
	add := func(target string, rr dns.RR) {
		if len(rrs) >= dnsMaxRecords || target != "." && !plainName(target) {
			cut = true
			return
		}
		rrs = append(rrs, rr)
	}
	switch qq.Qtype {
	case dns.TypeSRV:
		list, err := lookupAgain(ctx, func(ctx context.Context) ([]*net.SRV, error) {
			_, l, err := res.LookupSRV(ctx, "", "", fqdn)
			return partial(l, err)
		})
		if err != nil {
			return nil, false, err
		}
		for _, r := range list {
			t := dns.Fqdn(r.Target)
			add(t, &dns.SRV{Hdr: hdr, Priority: r.Priority, Weight: r.Weight, Port: r.Port, Target: t})
		}
	case dns.TypeMX:
		list, err := lookupAgain(ctx, func(ctx context.Context) ([]*net.MX, error) {
			return partial(res.LookupMX(ctx, fqdn))
		})
		if err != nil {
			return nil, false, err
		}
		for _, r := range list {
			t := dns.Fqdn(r.Host)
			add(t, &dns.MX{Hdr: hdr, Preference: r.Pref, Mx: t})
		}
	case dns.TypeCNAME:
		target, err := lookupAgain(ctx, func(ctx context.Context) (string, error) {
			return res.LookupCNAME(ctx, fqdn)
		})
		if err != nil {
			return nil, false, err
		}
		// The host gives the name itself when it has no CNAME record.
		if t := dns.Fqdn(target); target != "" && !strings.EqualFold(t, fqdn) {
			add(t, &dns.CNAME{Hdr: hdr, Target: t})
		}
	case dns.TypeTXT:
		list, err := lookupAgain(ctx, func(ctx context.Context) ([]string, error) {
			return res.LookupTXT(ctx, fqdn)
		})
		if err != nil {
			return nil, false, err
		}
		size := 0
		for _, s := range list {
			if size += len(s); size > dnsMaxText {
				return rrs, true, nil
			}
			add(".", &dns.TXT{Hdr: hdr, Txt: textStrings(s)})
		}
	}
	return rrs, cut, nil
}

// partial drops the error of a lookup that also gave records: the resolver
// left out a record that is not valid.
func partial[T any](list []T, err error) ([]T, error) {
	if len(list) > 0 {
		return list, nil
	}
	return list, err
}

// plainName tells if a name of a record has only the characters of host
// names. name ends with a dot.
func plainName(name string) bool {
	if _, ok := dns.IsDomainName(name); !ok {
		return false
	}
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

// textStrings splits the text of a TXT record into the strings of 255 bytes
// that the record can hold, in the notation of package dns.
func textStrings(s string) []string {
	const most = 255
	out := make([]string, 0, len(s)/most+1)
	for {
		n := min(len(s), most)
		out = append(out, strings.ReplaceAll(s[:n], `\`, `\\`))
		if s = s[n:]; s == "" {
			return out
		}
	}
}
