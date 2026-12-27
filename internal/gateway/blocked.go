package gateway

import (
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// blockedHeader is the response header with the rule ID of a block. A
// program can find a block of the policy with it, and need not read the
// page.
const blockedHeader = "X-Sandpit-Blocked"

// block is a request or a connection that the policy blocks. The host, the
// method and the path come from the guest.
type block struct {
	host string
	// port is 0 when the gateway does not know it.
	port uint16
	// method and path are set for an HTTP request that the gateway reads.
	method, path string
	sandbox      string
	// rule is the rule of the decision, if any.
	rule           *policy.Rule
	ruleID, reason string
	// place is set for a block with the rule policy.RuleCredentialPlace.
	place *credentials.PlaceError
	// ownKey is set for a block with the rule policy.RuleOnlyInjected.
	ownKey *credentials.OwnKeyError
}

// blocked returns the block of a decision for the upstream u.
func (f *flow) blocked(u *upstream, d policy.Decision) block {
	return block{host: u.label(), port: u.port, sandbox: f.sb.Name, rule: d.Rule, ruleID: d.RuleID, reason: d.Reason}
}

// blockedDial returns the block of a dial that the policy denies.
func (f *flow) blockedDial(u *upstream, dd *dialDenied) block {
	return block{host: u.label(), port: u.port, sandbox: f.sb.Name, ruleID: dd.ruleID, reason: dd.reason}
}

// request returns b for an HTTP request.
func (b block) request(method, path string) block {
	b.method, b.path = method, path
	return b
}

// blockedPage builds the plain text page for a block. The values can come
// from the guest, so control characters are removed and the values are cut
// to a safe length. The page is plain text, so no other escape is
// necessary.
func blockedPage(b block) (int, http.Header, []byte) {
	b.host = cleanText(b.host, 260)
	b.ruleID = cleanText(b.ruleID, 100)
	b.reason = cleanText(b.reason, 1000)
	host := b.host
	if host == "" {
		host = "(unknown host)"
	} else if b.port != 0 {
		host = net.JoinHostPort(host, strconv.Itoa(int(b.port)))
	}
	var t strings.Builder
	t.WriteString(blockedTitle + "\n\n")
	t.WriteString("Host:   " + host + "\n")
	t.WriteString("Rule:   " + b.ruleID + "\n")
	if b.reason != "" {
		t.WriteString("Reason: " + b.reason + "\n")
	}
	t.WriteString("\n")
	t.WriteString(b.hint())
	h := http.Header{}
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set(blockedHeader, asciiText(b.ruleID, 100))
	return http.StatusForbidden, h, []byte(t.String())
}

// blockedTitle is the first line of the blocked page, and the start of the
// status line of a blocked CONNECT.
const blockedTitle = "Blocked by Sandpit policy"

// asciiText returns s for a status line or a header: with printable ASCII
// characters only, and with a safe length.
func asciiText(s string, max int) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return '?'
		}
		return r
	}, cleanText(s, max))
}

// customMisusePrefixes start the reason of a misuse block for a custom
// secret (see credentials.Misuse.Error). The gateway makes this text, so
// the guest cannot select the hint with it.
var customMisusePrefixes = []string{
	"credential misuse: a placeholder of custom secret ",
	"credential misuse: the real value of custom secret ",
}

// customMisuse tells if reason is the reason of a misuse block for a custom
// secret.
func customMisuse(reason string) bool {
	for _, p := range customMisusePrefixes {
		if strings.HasPrefix(reason, p) {
			return true
		}
	}
	return false
}

// hint tells the user how to allow the request. Its commands are complete,
// so that the user can paste them: they name the port, the method, the path
// and the sandbox of the block, when these are known. The reason and the
// rule ID must be clean.
func (b block) hint() string {
	ruleID, reason := b.ruleID, b.reason
	const toAllow = "To allow it, run on the host:\n\n"
	switch {
	case ruleID == policy.RuleGateway:
		return "No rule can allow an address of the sandbox network.\n"
	case ruleID == policy.RuleDaemonAPI:
		return "No rule can allow the API of the Sandpit daemon. Use the sandpit command on the\n" +
			"host, not in the sandbox.\n"
	case ruleID == policy.RulePublishedPort:
		return "No rule can allow the host address of a published port. In the sandbox that\n" +
			"publishes the port, connect to the guest port on 127.0.0.1.\n"
	case b.rule != nil && b.rule.Source == policy.SourceOrg || strings.HasPrefix(ruleID, "org:"):
		return "The organisation policy of this computer blocks this request. Your rules cannot\n" +
			"change it. Ask your administrator. To see the policy, run on the host:\n\n" +
			"  sandpit policy org show\n"
	case ruleID == ruleCredentialMisuse && customMisuse(reason):
		return "The request sent a custom secret to a host that is not a host of the secret, or in\n" +
			"a plain HTTP request. The gateway writes the value only into HTTPS requests to the\n" +
			"hosts of the secret. \"sandpit secret ls\" shows the hosts. See the\n" +
			"credential-misuse records in \"sandpit policy log\".\n"
	case ruleID == ruleCredentialMisuse:
		return "The request sent a credential to a host outside the binding of its service.\n" +
			"Use the default API host of the service. See the credential-misuse records in\n" +
			"\"sandpit policy log\".\n"
	case b.place != nil:
		return "The server can store a value in the " + b.place.Place + ", and show it to other users. If the\n" +
			"service needs the value there, run on the host:\n\n  " + b.place.Command() + "\n"
	case b.ownKey != nil:
		return b.ownKey.Hint()
	case ruleID == policy.RuleCredentialHost:
		return "Sandpit does not send the credential of the sandbox to this host. The API key and\n" +
			"the login of one provider have different hosts. No network rule changes this.\n"
	case ruleID == policy.RulePrivateAddress:
		return b.privateHint()
	case ruleID == policy.RuleHTTPNarrowed && strings.HasPrefix(reason, "The HTTP rules of the kits "):
		return "The kits of the sandbox allow only some HTTP requests to this host. To allow all\n" +
			"traffic to it, run on the host:\n\n" + b.allowNetwork()
	case ruleID == policy.RuleHTTPNarrowed:
		return "The HTTP rules of the host do not allow this request. " + toAllow + b.allowHTTP()
	case ruleID == policy.RuleHostServices:
		return "A host service needs a rule for its port. " + toAllow + b.allowNetwork()
	case ruleID == ruleStreamLimit || ruleID == ruleNoInterception || ruleID == policy.RuleInvalidRequest:
		return "See \"sandpit policy log\" for the details.\n"
	case ruleID == policy.RuleApprovalTimeout || ruleID == policy.RuleApprovalLimit:
		return "To answer an approval, run \"sandpit approvals\" on the host, then send the request\n" +
			"again. To allow this host with no question, run on the host:\n\n" + b.allowNetwork() + b.allowGroup()
	case ruleID == "" || ruleID == policy.RulePresetDefault || ruleID == policy.RuleApprovalDenied ||
		ruleID == policy.RuleKitDefaultDeny || strings.HasPrefix(ruleID, policy.RuleHookPrefix):
		return "To allow this host, run on the host:\n\n" + b.allowNetwork() + b.allowGroup()
	case ruleID == policy.RuleKitHTTPOnly:
		return "The kits of the sandbox allow only some HTTP requests to this host. See \"sandpit\n" +
			"policy log\" for the details.\n"
	case strings.HasPrefix(ruleID, "k-") && strings.Contains(reason, " of the kits "):
		return "A network rule of the kits of the sandbox denies this request. A deny rule\n" +
			"always wins. The rule changes only when the kits of the sandbox change.\n"
	}
	return "A deny rule matches this request. A deny rule always wins. To change this,\n" +
		"remove the rule on the host:\n\n  sandpit policy rm " + shellArg(ruleID) + "\n"
}

// privateHint is the hint for an address in a blocked range.
func (b block) privateHint() string {
	ip := literal(b.host)
	switch {
	case isLocalhostName(b.host) || ip.IsLoopback() || ip.IsUnspecified():
		// The guest means the sandbox itself or the host.
		port := "PORT"
		if b.port != 0 {
			port = strconv.Itoa(int(b.port))
		}
		return "The proxy settings must not apply to an address of the sandbox itself. To reach a\n" +
			"service on the host, use " + netconf.HostName + " and run on the host:\n\n" +
			"  sandpit policy allow network " + netconf.HostName + ":" + port + b.scope() + "\n"
	case !policy.AnyRuleHelps(b.reason):
		return "The DNS server or the hosts file of the host gives this address for the name.\n" +
			"A block list often does this. To use the name, change it there.\n"
	case ip.IsValid() && ip.IsPrivate():
		return "The address is in a private range. To allow it, run on the host:\n\n" + b.allowNetwork()
	}
	return "The address is in a blocked range. Only an IP or CIDR rule can allow it, for\n" +
		"example, on the host:\n\n  sandpit policy allow network 10.1.2.3:22" + b.scope() + "\n"
}

// allowNetwork is the command that allows the host and the port.
func (b block) allowNetwork() string {
	return "  sandpit policy allow network " + b.hostArg() + b.scope() + "\n"
}

// allowGroup names the group with the host, and gives the command that
// allows the group. It is empty when no group has the host.
func (b block) allowGroup() string {
	names := policy.GroupsFor(b.host, b.port, b.path)
	if len(names) == 0 {
		return ""
	}
	g, _ := policy.GroupByName(names[0])
	return "\nThe group " + g.Name + " has this host (" + g.Description + "). To allow all\n" +
		"hosts of the group, run on the host:\n\n  sandpit policy allow group " + g.Name + b.scope() + "\n"
}

// allowHTTP is the command that allows the method and the path.
func (b block) allowHTTP() string {
	method, path := "ANY", ""
	switch b.method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE":
		method = b.method
	}
	if p := policy.PathPattern(b.path); p != "" {
		path = " --path " + shellArg(p)
	}
	return "  sandpit policy allow http " + b.hostArg() + " --method " + method + path + b.scope() + "\n"
}

// hostArg is the host and the port as an argument. The guest chooses the
// host name, so a name with a character that has a meaning in a shell gives
// HOST.
func (b block) hostArg() string {
	host := "HOST"
	if ip := literal(b.host); ip.IsValid() {
		if host = ip.String(); ip.Is6() && b.port != 0 {
			host = "[" + host + "]"
		}
	} else if b.host != "" && strings.Trim(b.host, hostChars) == "" && b.host[0] != '-' {
		host = b.host
	}
	if b.port != 0 {
		host += ":" + strconv.Itoa(int(b.port))
	}
	return host
}

// hostChars are the characters of a host name in a rule.
const hostChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-_"

// scope is the option for the sandbox, with a space before it.
func (b block) scope() string {
	if b.sandbox == "" {
		return ""
	}
	return " --sandbox " + shellArg(b.sandbox)
}

// shellArg returns s as one argument for the shells of Linux and macOS.
func shellArg(s string) string {
	if s != "" && strings.Trim(s, hostChars+"/:@%+,=") == "" && s[0] != '-' {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// cleanText removes control characters from untrusted text and limits its
// length.
func cleanText(s string, max int) string {
	if len(s) > max {
		s = s[:max] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == 0xfffd || r >= 0x80 && r < 0xa0 {
			return '?'
		}
		return r
	}, s)
}
