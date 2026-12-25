package gateway

import (
	"net/http"
	"strings"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// blockedPage builds the plain text page for a blocked request. The values
// can come from the guest, so control characters are removed and the
// values are cut to a safe length. The page is plain text, so no other
// escape is necessary.
func blockedPage(host, ruleID, reason string) (int, http.Header, []byte) {
	host = cleanText(host, 260)
	ruleID = cleanText(ruleID, 100)
	reason = cleanText(reason, 1000)
	if host == "" {
		host = "(unknown host)"
	}
	var b strings.Builder
	b.WriteString("Blocked by Sandpit policy\n\n")
	b.WriteString("Host:   " + host + "\n")
	b.WriteString("Rule:   " + ruleID + "\n")
	if reason != "" {
		b.WriteString("Reason: " + reason + "\n")
	}
	b.WriteString("\n")
	b.WriteString(allowHint(host, ruleID, reason))
	h := http.Header{}
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	return http.StatusForbidden, h, []byte(b.String())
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

// allowHint tells the user how to allow the request. reason is the cleaned
// reason of the block.
func allowHint(host, ruleID, reason string) string {
	switch {
	case ruleID == policy.RuleGateway:
		return "No rule can allow an address of the sandbox network.\n"
	case ruleID == policy.RuleDaemonAPI:
		return "No rule can allow the API of the Sandpit daemon. Use the sandpit command on the\n" +
			"host, not in the sandbox.\n"
	case ruleID == policy.RulePublishedPort:
		return "No rule can allow the host address of a published port. In the sandbox that\n" +
			"publishes the port, connect to the guest port on 127.0.0.1.\n"
	case ruleID == ruleCredentialMisuse && customMisuse(reason):
		return "The request sent a custom secret to a host other than the host of the secret,\n" +
			"or in a plain HTTP request. The gateway writes the value only into HTTPS requests\n" +
			"to that one host. \"sandpit secret ls\" shows the host. See the credential-misuse\n" +
			"records in \"sandpit policy log\".\n"
	case ruleID == ruleCredentialMisuse:
		return "The request sent a credential to a host outside the binding of its service.\n" +
			"Use the default API host of the service. See the credential-misuse records in\n" +
			"\"sandpit policy log\".\n"
	case ruleID == policy.RuleCredentialHost:
		return "Sandpit does not send the credential of the sandbox to this host. The API key and\n" +
			"the login of one provider have different hosts. No network rule changes this.\n"
	case ruleID == policy.RulePrivateAddress:
		return "The address is in a blocked range. Only an IP or CIDR rule can allow it, for\n" +
			"example, on the host:\n\n  sandpit policy allow network 10.1.2.3:22\n"
	case ruleID == policy.RuleHTTPNarrowed && strings.HasPrefix(reason, "The HTTP rules of the kits "):
		return "The kits of the sandbox allow only some HTTP requests to this host. To allow all\n" +
			"traffic to it, run on the host:\n\n  sandpit policy allow network " + host + "\n"
	case ruleID == policy.RuleHTTPNarrowed:
		return "The HTTP rules of the host do not allow this request. To allow it, run on the host:\n\n" +
			"  sandpit policy allow http " + host + " --method METHOD --path PATH\n"
	case ruleID == policy.RuleHostServices:
		return "A host service needs a rule for its port. To allow it, run on the host:\n\n" +
			"  sandpit policy allow network host.sandpit.internal:PORT\n"
	case ruleID == ruleStreamLimit || ruleID == ruleNoInterception || ruleID == policy.RuleInvalidRequest:
		return "See \"sandpit policy log\" for the details.\n"
	case ruleID == "" || ruleID == policy.RulePresetDefault || ruleID == policy.RuleApprovalDenied ||
		ruleID == policy.RuleKitDefaultDeny || strings.HasPrefix(ruleID, policy.RuleHookPrefix):
		return "To allow this host, run on the host:\n\n  sandpit policy allow network " + host + "\n"
	case ruleID == policy.RuleKitHTTPOnly:
		return "The kits of the sandbox allow only some HTTP requests to this host. See \"sandpit\n" +
			"policy log\" for the details.\n"
	case strings.HasPrefix(ruleID, "k-") && strings.Contains(reason, " of the kits "):
		return "A network rule of the kits of the sandbox denies this request. A deny rule\n" +
			"always wins. The rule changes only when the kits of the sandbox change.\n"
	}
	return "A deny rule matches this request. A deny rule always wins. To change this,\n" +
		"remove the rule on the host:\n\n  sandpit policy rm " + ruleID + "\n"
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
