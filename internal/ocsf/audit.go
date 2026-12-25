package ocsf

import (
	"math"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// FromAudit maps a record of the policy log to an OCSF record:
//
//   - kind credential-misuse: 2004 Detection Finding;
//   - path type dns: 4003 DNS Activity;
//   - path type mcp, or kind mcp-call: 4002 HTTP Activity, with the MCP
//     fields under unmapped.sandpit;
//   - a record with an HTTP method: 4002 HTTP Activity;
//   - every other record (forward, transparent, tcp, mirror, host-port, udp,
//     icmp): 4001 Network Activity.
//
// A record with a decision other than "allow" maps as a deny. A summary record
// has the attributes count, start_time and end_time of an aggregate record.
func FromAudit(r audit.Record, m Meta) Record {
	return fromAudit(r, m, source{logName: LogPolicy})
}

// networkExtra holds the fields of a decision record that have no OCSF
// attribute. OCSF keeps duration for aggregate records, so the duration of
// a connection goes here.
type networkExtra struct {
	PathType   string `json:"path_type,omitempty"`
	Kind       string `json:"kind,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	// Method is an HTTP method that OCSF does not list.
	Method    string `json:"method,omitempty"`
	MCPServer string `json:"mcp_server,omitempty"`
	MCPTool   string `json:"mcp_tool,omitempty"`
	MCPMethod string `json:"mcp_method,omitempty"`
	// MCPStatus is the JSON-RPC error code of an MCP call, or zero.
	MCPStatus int `json:"mcp_status,omitempty"`
	// HTTPStatus is the HTTP status of a credential misuse finding, or
	// zero.
	HTTPStatus int `json:"http_status,omitempty"`
}

func fromAudit(r audit.Record, m Meta, src source) Record {
	allow := r.Decision == "allow"
	var rec Record
	switch {
	case r.Kind == audit.KindCredentialMisuse:
		rec = misuseRecord(r, m, src, allow)
	case r.PathType == audit.PathDNS:
		rec = dnsRecord(r, m, src, allow)
	case r.PathType == audit.PathMCP || r.Kind == audit.KindMCPCall:
		rec = mcpRecord(r, m, src, allow)
	case r.Method != "":
		rec = httpRecord(r, m, src, allow)
	default:
		activity := 5 // Refuse
		if allow {
			activity = 6 // Traffic
		}
		rec = newRecord(ClassNetworkActivity, activity, "", r.Time, m, src)
		networkFields(&rec, r, m, allow)
		rec.Unmapped = &Unmapped{Sandpit: baseExtra(r)}
	}
	if r.Count > 0 {
		// A summary record is an aggregate record of OCSF.
		rec.Count = r.Count
		if start := r.Since.UnixMilli(); start > 0 && start <= rec.Time {
			rec.StartTime, rec.EndTime = start, rec.Time
		}
	}
	return rec.finish()
}

// networkFields sets the attributes that all decision records share.
func networkFields(rec *Record, r audit.Record, m Meta, allow bool) {
	if allow {
		rec.setAction(actionAllowed, dispositionAllowed)
		rec.setStatus(statusSuccess, r.Reason)
	} else {
		rec.setAction(actionDenied, dispositionBlocked)
		rec.setStatus(statusFailure, r.Reason)
		rec.setSeverity(severityLow)
	}
	rec.SrcEndpoint = sourceEndpoint(r.Sandbox)
	rec.DstEndpoint = hostEndpoint(r.Host, r.IP, int(r.Port))
	ruleFields(rec, r.RuleID, m)
	if r.PathType == audit.PathDNS {
		return // A DNS query has no connection of its own.
	}
	proto := "tcp"
	if r.PathType == audit.PathUDP || r.PathType == audit.PathICMP {
		proto = string(r.PathType)
	}
	rec.ConnectionInfo = &ConnectionInfo{ProtocolName: proto, DirectionID: directionOutbound, Direction: "Outbound"}
	rec.Traffic = &Traffic{
		Bytes:    addBytes(nonNegative(r.BytesSent), nonNegative(r.BytesReceived)),
		BytesIn:  nonNegative(r.BytesReceived),
		BytesOut: nonNegative(r.BytesSent),
	}
}

// ruleFields sets firewall_rule and policy from a rule ID.
func ruleFields(rec *Record, ruleID string, m Meta) {
	if fr := firewallRule(ruleID); fr != nil {
		rec.FirewallRule = fr
		rec.Policy = policyOf(ruleID, m)
	}
}

// sourceEndpoint returns the endpoint of the sandbox of a decision. A
// record with no sandbox gets the name "unknown", because a network class
// needs a source or a destination.
func sourceEndpoint(sandbox string) *Endpoint {
	if e := sandboxEndpoint(sandbox); e != nil {
		return e
	}
	return &Endpoint{Name: "unknown", TypeID: endpointVirtual, Type: "Virtual"}
}

// addBytes adds two byte counts that are not negative. The sum stops at
// the largest int64.
func addBytes(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func nonNegative(n int64) int64 {
	if n < 0 {
		return 0
	}
	return n
}

func baseExtra(r audit.Record) networkExtra {
	return networkExtra{
		PathType:   cleanText(string(r.PathType), maxName),
		Kind:       cleanText(r.Kind, maxName),
		DurationMS: nonNegative(r.DurationMS),
	}
}

// dnsRecord maps a DNS query. A deny gets the rcode NXDomain, because the
// gateway answers a denied name with NXDOMAIN, or Refused for a query over
// the rate limit. An allow with an address
// gets NoError and the address as an answer. An allow with no address
// gets no rcode, because the record does not tell the answer.
func dnsRecord(r audit.Record, m Meta, src source, allow bool) Record {
	rec := newRecord(ClassDNSActivity, 1, "", r.Time, m, src)
	networkFields(&rec, r, m, allow)
	host := strings.TrimSuffix(cleanText(r.Host, maxHost), ".")
	// The destination of a query is the DNS service of the gateway, not
	// the host of the name.
	rec.DstEndpoint = nil
	if host != "" {
		rec.Query = &DNSQuery{Hostname: host}
	}
	switch ip, ok := parseIP(r.IP); {
	case !allow:
		if rec.Query != nil {
			rcode := rcodeNXDomain
			if r.RuleID == policy.RuleDNSLimit {
				rcode = rcodeRefused
			}
			rec.setRcode(rcode)
		}
	case ok:
		rec.setRcode(rcodeNoError)
		typ := "A"
		if strings.Contains(ip, ":") {
			typ = "AAAA"
		}
		rec.Answers = []DNSAnswer{{Rdata: ip, Type: typ, Hostname: host}}
	}
	rec.Unmapped = &Unmapped{Sandpit: baseExtra(r)}
	return rec
}

func (r *Record) setRcode(id int) {
	r.RcodeID = &id
	r.Rcode = rcodeNames[id]
}

// httpRecord maps a request that the gateway decrypted or read.
func httpRecord(r audit.Record, m Meta, src source, allow bool) Record {
	method := strings.ToUpper(cleanText(r.Method, maxName))
	extra := baseExtra(r)
	req := &HTTPRequest{}
	var rec Record
	if hm, ok := httpMethods[method]; ok {
		rec = newRecord(ClassHTTPActivity, hm.id, "", r.Time, m, src)
		req.HTTPMethod = method
	} else {
		rec = newRecord(ClassHTTPActivity, activityOther, method, r.Time, m, src)
		extra.Method = method
	}
	networkFields(&rec, r, m, allow)
	req.URL = requestURL(r)
	rec.HTTPRequest = req
	if r.Status > 0 && r.Status < 1000 {
		rec.HTTPResponse = &HTTPResponse{Code: r.Status}
	}
	rec.Unmapped = &Unmapped{Sandpit: extra}
	return rec
}

// requestURL returns the URL of a request with no query, or nil when the
// record has no path.
func requestURL(r audit.Record) *URL {
	path := cleanText(r.Path, maxPath)
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if path == "" {
		return nil
	}
	u := &URL{Path: path, Port: int(r.Port)}
	switch {
	case r.PathType == audit.PathIntercepted || r.Port == 443:
		u.Scheme = "https"
	case r.Port == 80:
		u.Scheme = "http"
	}
	if h := cleanText(r.Host, maxHost); isHostname(h) {
		u.Hostname = h
	} else if a, ok := parseIP(h); ok {
		u.Hostname = a
	}
	return u
}

// mcpRecord maps a call to an MCP server. An MCP call is a JSON-RPC
// request in an HTTP POST, also for a local (stdio) server, so it maps to
// HTTP Activity with the activity Post. The status of an MCP record is a
// JSON-RPC code, not an HTTP code, so it goes under unmapped.
func mcpRecord(r audit.Record, m Meta, src source, allow bool) Record {
	rec := newRecord(ClassHTTPActivity, httpMethods["POST"].id, "", r.Time, m, src)
	networkFields(&rec, r, m, allow)
	rec.HTTPRequest = &HTTPRequest{HTTPMethod: "POST"}
	extra := baseExtra(r)
	extra.MCPServer = cleanText(r.MCPServer, maxName)
	extra.MCPTool = cleanText(r.MCPTool, maxName)
	extra.MCPMethod = cleanText(r.MCPMethod, maxName)
	extra.MCPStatus = r.Status
	rec.Unmapped = &Unmapped{Sandpit: extra}
	return rec
}

// misuseRecord maps a request that sent a credential to a host outside
// its binding. It is a finding with a high severity.
func misuseRecord(r audit.Record, m Meta, src source, allow bool) Record {
	rec := newRecord(ClassDetectionFinding, 1, "", r.Time, m, src)
	rec.setSeverity(severityHigh)
	if allow {
		rec.setAction(actionAllowed, dispositionAllowed)
	} else {
		rec.setAction(actionDenied, dispositionBlocked)
	}
	reason := cleanText(r.Reason, maxText)
	rec.setFindingStatus(reason)
	rec.IsAlert = true
	rec.Message = reason
	uid := rec.Metadata.UID
	if uid == "" {
		uid = digest(audit.KindCredentialMisuse, r.Time.UTC().Format(time.RFC3339Nano),
			r.Sandbox, r.Host, r.IP, string(r.PathType), r.RuleID, r.Reason)
	}
	rec.FindingInfo = &FindingInfo{
		UID:         uid,
		Title:       "Credential misuse",
		Desc:        reason,
		Types:       []string{audit.KindCredentialMisuse},
		CreatedTime: rec.Time,
	}
	ev := Evidence{SrcEndpoint: sourceEndpoint(r.Sandbox), DstEndpoint: hostEndpoint(r.Host, r.IP, int(r.Port))}
	rec.Evidences = []Evidence{ev}
	ruleFields(&rec, r.RuleID, m)
	extra := baseExtra(r)
	extra.MCPServer = cleanText(r.MCPServer, maxName)
	extra.MCPTool = cleanText(r.MCPTool, maxName)
	extra.MCPMethod = cleanText(r.MCPMethod, maxName)
	if r.PathType == audit.PathMCP {
		extra.MCPStatus = r.Status
	} else {
		extra.Method = strings.ToUpper(cleanText(r.Method, maxName))
		extra.HTTPStatus = r.Status
	}
	rec.Unmapped = &Unmapped{Sandpit: extra}
	return rec
}
