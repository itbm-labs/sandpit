// Package recordrule makes a network rule from one record of the network
// log. The terminal dashboard (sandpit tui) and the desktop app use it, so
// that a rule from a log line is the same in both.
//
// The rule is always for the exact host and port of the record. When the
// record has no host name, the rule is for the exact IP address and port.
// The rule never has a wildcard, an address range or a path.
//
// The host name of a record comes from the guest, for example from the
// TLS server name or from the Host header. Rule checks it strictly, and
// its errors never contain it.
package recordrule

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Decisions of a rule.
const (
	Allow = "allow"
	Deny  = "deny"
)

// Scopes of a rule.
const (
	// ScopeSandbox makes a rule for the sandbox of the record only.
	ScopeSandbox = "sandbox"
	// ScopeGlobal makes a rule for all sandboxes.
	ScopeGlobal = "global"
)

// Limits of the fields of a Record.
const (
	// MaxSandbox is the largest sandbox name or ID in bytes.
	MaxSandbox = 256
	// MaxHost is the largest host name in bytes (the DNS limit).
	MaxHost = 253
)

// Record is the request for a rule from one record of the network log.
type Record struct {
	// Sandbox is the sandbox name or ID of the record. A rule with the
	// scope ScopeSandbox is for this sandbox only.
	Sandbox string
	// Host is the host name of the record. It is empty when the record
	// has only an address.
	Host string
	// IP is the address of the record. Rule uses it only when Host is
	// empty.
	IP string
	// Port is the port of the record, from 1 to 65535.
	Port int
	// PathType and Kind are the path type and the kind of the record.
	// They can be empty. Rule refuses a record that a network rule does
	// not change: a DNS query, a connection to a host port of a kit, an
	// MCP call and a blocked secret.
	PathType string
	Kind     string
	// RuleID is the rule ID of the record. It can be empty. Rule refuses
	// a record of a credential that is not for the host: each policy
	// blocks that request.
	RuleID string
	// Decision is Allow or Deny.
	Decision string
	// Scope is ScopeSandbox or ScopeGlobal.
	Scope string
}

// FromNetworkRecord returns the request for a rule from a record of the
// API, with the decision and the scope of the rule.
func FromNetworkRecord(r api.NetworkRecord, decision, scope string) Record {
	out := Record{
		Sandbox:  r.Sandbox,
		Host:     r.Host,
		Port:     r.Port,
		PathType: string(r.PathType),
		RuleID:   r.RuleId,
		Decision: decision,
		Scope:    scope,
	}
	if r.Ip != nil {
		out.IP = *r.Ip
	}
	if r.Kind != nil {
		out.Kind = *r.Kind
	}
	return out
}

// Error is an error of Rule. It tells why Rule cannot make the rule. Its
// text never contains the host name or the address of the record.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func invalid(msg string) error { return &Error{msg: msg} }

// IsInvalid tells if err is an error of Rule.
func IsInvalid(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// Rule returns the network rule for r: the exact host and port of the
// record, or the exact address and port when the record has no host name.
// It returns an *Error when the record or the request is not valid.
func Rule(r Record) (api.PolicyRuleCreate, error) {
	var rule api.PolicyRuleCreate
	switch r.Decision {
	case Allow:
		rule.Decision = api.RuleDecisionAllow
	case Deny:
		rule.Decision = api.RuleDecisionDeny
	default:
		return rule, invalid("the decision must be allow or deny")
	}
	switch {
	case r.PathType == string(api.PathTypeDns):
		return rule, invalid("the record is a DNS query; make the rule from the record of the connection")
	case r.PathType == string(api.PathTypeUdp) || r.PathType == string(api.PathTypeIcmp):
		return rule, invalid("the record is a dropped UDP or ICMP packet; a network rule opens only TCP")
	case r.PathType == string(api.PathTypeHostPort):
		return rule, invalid("the record is a connection to a host port of a kit; a network rule does not change it")
	case r.Kind == "mcp-call":
		return rule, invalid("the record is an MCP call; a network rule does not change it. Use the tool rules of the MCP server (sandpit mcp)")
	case r.Kind == "credential-misuse":
		return rule, invalid("the record is a blocked secret; a network rule does not change it")
	case r.Host == audit.ManyHosts:
		return rule, invalid("the record is a summary for more than one host; make the rule from the record of one connection")
	case r.RuleID == "builtin:credential-host":
		return rule, invalid("the credential of the sandbox is not for this host; a network rule does not change it")
	}
	if r.Port < 1 || r.Port > 65535 {
		return rule, invalid("the port must be from 1 to 65535")
	}
	port := strconv.Itoa(r.Port)
	allowed := func(a netip.Addr) error {
		switch {
		case r.Decision != Allow || !a.IsUnspecified():
			return nil
		case r.PathType == string(api.PathTypeMcp):
			return invalid("no rule can allow this address; for an MCP server on the host, use 127.0.0.1 in its URL and in the rule")
		}
		return invalid("no rule can allow this address; for a service on the host, use " + netconf.HostName + " in the sandbox")
	}
	switch {
	case r.Host != "":
		h, err := exactHost(r.Host)
		if err != nil {
			return rule, err
		}
		if a, err := netip.ParseAddr(h); err == nil {
			if err := allowed(a); err != nil {
				return rule, err
			}
			rule.Hosts = []string{hostPort(a, port)}
		} else {
			rule.Hosts = []string{h + ":" + port}
		}
	case r.IP != "":
		a, err := netip.ParseAddr(r.IP)
		if err != nil || a.Zone() != "" {
			return rule, invalid("the address is not a valid IP address")
		}
		if err := allowed(a.Unmap()); err != nil {
			return rule, err
		}
		rule.Hosts = []string{hostPort(a.Unmap(), port)}
	default:
		return rule, invalid("the record has no host and no address")
	}
	rule.Kind = api.Network
	switch r.Scope {
	case ScopeSandbox:
		if err := checkSandbox(r.Sandbox); err != nil {
			return rule, err
		}
		s := r.Sandbox
		rule.Sandbox = &s
	case ScopeGlobal:
	default:
		return rule, invalid("the scope must be sandbox or global")
	}
	return rule, nil
}

// AllowGroup returns the name of the group of hosts whose rule opens the
// destination of a denied record, or "". It is the smallest group with the
// host. A group rule does not open a destination that a deny rule or the
// organisation policy blocks, a blocked secret, UDP or ping.
func AllowGroup(r api.NetworkRecord) string {
	if r.Decision != api.NetworkRecordDecisionDeny || r.Kind != nil && *r.Kind != "" && *r.Kind != "network" ||
		r.PathType == api.PathTypeUdp || r.PathType == api.PathTypeIcmp || !policy.AllowRuleHelps(r.RuleId) {
		return ""
	}
	port, path := r.Port, ""
	if r.PathType == api.PathTypeDns {
		port = 443 // The record does not have the port of the destination.
	}
	if port < 1 || port > 65535 {
		return ""
	}
	if r.Path != nil {
		path = *r.Path
	}
	names := policy.GroupsFor(r.Host, uint16(port), path)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// checkSandbox checks the sandbox of a rule for one sandbox: not empty, at
// most MaxSandbox bytes, valid UTF-8, and no control or bidi characters.
func checkSandbox(s string) error {
	switch {
	case s == "":
		return invalid("the sandbox is not set")
	case len(s) > MaxSandbox || !utf8.ValidString(s) || termtext.OneLine(s, 0) != s:
		return invalid("the sandbox is not valid")
	}
	return nil
}

// exactHost checks a host name from the network log for a rule: a host
// name or an IP address, with no wildcard, port, path or space. It returns
// the host in lower case with no trailing dot. It refuses the names that
// the policy refuses too: a name that ends in a number, a name of numbers
// only (some resolvers read it as an IPv4 address), and the name of the
// gateway.
func exactHost(h string) (string, error) {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	if a, err := netip.ParseAddr(h); err == nil && a.Zone() == "" {
		return a.Unmap().String(), nil
	}
	if h == "" || len(h) > MaxHost {
		return "", invalid("the host name is not valid")
	}
	labels := strings.Split(h, ".")
	numeric := true
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", invalid("the host name is not valid")
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return "", invalid("the host name is not valid; a rule from a record never has a wildcard")
			}
		}
		if !numericLabel(label) {
			numeric = false
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" || numeric && len(labels) <= 4 {
		return "", invalid("the host name is not a valid host name or IP address")
	}
	if h == netconf.GatewayName {
		return "", invalid("the gateway of the sandbox cannot be the host of a rule")
	}
	return h, nil
}

// numericLabel tells if a label is a decimal, octal or hexadecimal number.
func numericLabel(l string) bool {
	if strings.HasPrefix(l, "0x") {
		return strings.Trim(l[2:], "0123456789abcdef") == ""
	}
	return strings.Trim(l, "0123456789") == ""
}

// hostPort writes an address and a port for a rule: [v6]:port or v4:port.
func hostPort(a netip.Addr, port string) string {
	if a.Is6() && !a.Is4In6() {
		return "[" + a.String() + "]:" + port
	}
	return a.Unmap().String() + ":" + port
}
