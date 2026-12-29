// Package policy is the network policy engine of Sandpit.
//
// The file format follows Docker Sandboxes, with CIDR rules added:
//
//	# ~/.config/sandpit/policy.yaml
//	default: balanced            # allow-all | balanced | deny-all
//	rules:
//	  - allow: network
//	    hosts: ["api.anthropic.com", "*.npmjs.org", "registry.npmjs.org"]
//	  - allow: network
//	    hosts: ["10.1.2.3:22", "192.168.50.0/24:5432"]
//	  - deny: network
//	    hosts: ["telemetry.example.com"]
//	  - allow: http                # narrows a network allow
//	    hosts: ["api.github.com"]
//	    methods: [GET]
//	    sandbox: my-sandbox
//	  - allow: group               # the hosts of common tools
//	    groups: [playwright, rust]
//
// The engine evaluates rules in this sequence:
//
//  1. The organisation policy (Engine.SetOrg; see org.go). Local rules
//     cannot widen it. A policy that is not valid or that expired denies
//     all traffic. An organisation deny rule denies. The decision hooks of
//     the organisation decide a destination that no organisation rule
//     matches. The closed mode denies a destination that the organisation
//     does not allow. The HTTP allow rules of the organisation narrow each
//     request. The organisation allow rules also allow in step 4.
//  2. Deny rules. A deny rule that matches always wins, whatever its scope.
//  3. The private address block, unless an IP or CIDR rule allows the address.
//  4. Network allow rules. HTTP rules can then narrow an allowed host to some
//     methods and paths. They cannot open a host that no network rule allows.
//     A group and the preset can allow only some downloads from a shared
//     storage host; such a bounded rule never narrows the access that
//     another network rule gives (see groups.go).
//     For an allow that the gateway dials by name (not ByAddress), only the
//     HTTP rules of the name apply here: the gateway applies the rules of
//     the addresses that it dials with DecideAddrs.
//  5. Decision hooks, when no explicit rule matched. They also decide a
//     DNS query for a name that no rule lets resolve (Engine.DecideDNS).
//  6. The default of the preset. With approvals on, "ask" replaces the
//     default deny.
//
// The organisation policy can force a preset, limit the preset of the
// user, and turn approvals off.
package policy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"
)

// Preset is a policy preset.
type Preset string

// Presets.
const (
	PresetAllowAll Preset = "allow-all"
	PresetBalanced Preset = "balanced"
	PresetDenyAll  Preset = "deny-all"
)

// Kind is the rule kind.
type Kind string

// Rule kinds.
const (
	KindNetwork Kind = "network"
	KindHTTP    Kind = "http"
	// KindGroup is a rule that allows the hosts of named groups. See
	// groups.go.
	KindGroup Kind = "group"
)

// Action is a decision.
type Action string

// Actions. A rule has only Allow or Deny. A decision can also be Ask.
const (
	Allow Action = "allow"
	Deny  Action = "deny"
	Ask   Action = "ask"
)

// Source tells where a rule comes from.
type Source string

// Rule sources.
const (
	SourceUser     Source = "user"
	SourcePreset   Source = "preset"
	SourceTemplate Source = "template"
	SourceApproval Source = "approval"
	SourceOrg      Source = "org"
	// SourceEnv is a rule of an environment file (sandpit.yaml). Such a
	// rule must have a sandbox scope.
	SourceEnv Source = "env"
	// SourceKit is a network rule of a kit. Such a rule must have a
	// sandbox scope and a kit phase. Its computed ID starts with "k-".
	// Only the engine adds kit rules: the policy file and AddRule cannot.
	SourceKit Source = "kit"
)

// KitPhase is the kit phase in which a kit rule applies.
type KitPhase int

// Kit phases. A rule that does not come from a kit has KitPhaseNone.
const (
	// KitPhaseNone is the phase of a rule that does not come from a kit.
	KitPhaseNone KitPhase = iota
	// KitPhaseInstall is the install phase: the install hooks of the kits
	// run.
	KitPhaseInstall
	// KitPhaseRuntime is the runtime phase: the workload of the kits runs.
	KitPhaseRuntime
)

// String returns "install", "runtime" or "" for KitPhaseNone.
func (p KitPhase) String() string {
	switch p {
	case KitPhaseNone:
		return ""
	case KitPhaseInstall:
		return "install"
	case KitPhaseRuntime:
		return "runtime"
	}
	return fmt.Sprintf("KitPhase(%d)", int(p))
}

// MarshalText writes the phase as "install" or "runtime". It refuses a
// value that is not a phase.
func (p KitPhase) MarshalText() ([]byte, error) {
	switch p {
	case KitPhaseNone, KitPhaseInstall, KitPhaseRuntime:
		return []byte(p.String()), nil
	}
	return nil, fmt.Errorf("unknown kit phase %d", int(p))
}

// UnmarshalText reads "install", "runtime" or "" (KitPhaseNone).
func (p *KitPhase) UnmarshalText(b []byte) error {
	switch string(b) {
	case "":
		*p = KitPhaseNone
	case "install":
		*p = KitPhaseInstall
	case "runtime":
		*p = KitPhaseRuntime
	default:
		return fmt.Errorf(`the kit phase must be "install" or "runtime", not %q`, clipText(string(b)))
	}
	return nil
}

// clipText shortens a value for an error message.
func clipText(s string) string {
	const n = 32
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// ErrLocked is returned for a change of a setting or a rule that the
// organisation policy locks. Use errors.Is.
var ErrLocked = errors.New("locked by the organisation policy")

// AllowRuleHelps tells if a new allow rule for the destination changes a deny
// with this rule ID: the default of the preset or of the kits, an approval
// that no person gave, or a hook.
func AllowRuleHelps(ruleID string) bool {
	switch ruleID {
	case RulePresetDefault, RuleKitDefaultDeny, RuleApprovalDenied, RuleApprovalTimeout, RuleApprovalLimit:
		return true
	}
	return strings.HasPrefix(ruleID, RuleHookPrefix)
}

// Built-in rule IDs for decisions that no explicit rule made.
const (
	RulePrivateAddress = "builtin:private-address"
	RuleGateway        = "builtin:gateway"
	RuleHostServices   = "builtin:host-services"
	RulePresetAllowAll = "preset:allow-all"
	RulePresetDefault  = "preset:default-deny"
	RuleApprovalOnce   = "approval:once"
	RuleApprovalDenied = "approval:denied"
	// RuleApprovalTimeout is the rule ID of an approval that no person
	// answered in time.
	RuleApprovalTimeout = "approval:timeout"
	// RuleApprovalLimit is the rule ID of a request that the gateway did
	// not ask about, because too many approvals wait for the sandbox.
	RuleApprovalLimit = "approval:limit"
	RuleHookPrefix    = "hook:"
	RuleHTTPNarrowed  = "builtin:http-not-allowed"
	// RulePublishedPort denies a connection from a sandbox to the host
	// address of a published port.
	RulePublishedPort = "builtin:published-port"
	// RuleOAuthBlocked is the rule ID of a request to an OAuth endpoint
	// that the gateway blocks, for example an endpoint that makes an API
	// key or a token exchange that the host does.
	RuleOAuthBlocked = "builtin:oauth-blocked"
	// RuleDNSLimit is the rule ID of a DNS query for records other than
	// addresses that is over the rate limit of the sandbox.
	RuleDNSLimit = "builtin:dns-limit"
	// RuleDaemonAPI denies sandbox traffic to the TLS listener of the
	// daemon.
	RuleDaemonAPI = "builtin:daemon-api"
	// RuleOrgInvalid denies all traffic while the organisation policy is
	// not valid or expired.
	RuleOrgInvalid = "org:invalid"
	// RuleOrgNotAllowed denies a target that no organisation rule allows,
	// in the closed mode of the organisation policy.
	RuleOrgNotAllowed = "org:not-allowed"
	// RuleOrgHTTPNotAllowed denies an HTTP request that the HTTP rules of
	// the organisation policy do not allow.
	RuleOrgHTTPNotAllowed = "org:http-not-allowed"
	// RuleKitDefaultDeny is the default deny of a sandbox whose kits set
	// a network policy.
	RuleKitDefaultDeny = "kit:default-deny"
	// RuleKitHTTPOnly denies traffic that is not HTTP to a host that the
	// kit rules allow only for some methods or paths.
	RuleKitHTTPOnly = "kit:http-only"
	// RuleMCPToolDenied denies a call to an MCP tool that the rules do
	// not allow.
	RuleMCPToolDenied = "mcp:tool-denied"
	// RuleMCPNotApproved denies a call to an MCP server that the user did
	// not approve. A decision for an MCP server uses the rule ID
	// "mcp:<scope>/<name>".
	RuleMCPNotApproved = "mcp:not-approved"
	// RuleCredentialRateLimit denies a request after a credential binding
	// of the sandbox is over its rate limit.
	RuleCredentialRateLimit = "builtin:credential-rate-limit"
	// RuleCredentialPlace denies a request that has the placeholder of a
	// custom secret only in a place where the gateway does not write the
	// value, for example in the body.
	RuleCredentialPlace = "builtin:credential-place"
	// RuleOnlyInjected denies a request to a model API or a code host that
	// does not have the credential of the gateway, while the setting
	// credentials.only_injected is on.
	RuleOnlyInjected = "builtin:only-injected"
	// RuleCredentialHost denies a request that sends the placeholder of a
	// credential to another host of its provider. The gateway makes this
	// decision after the policy.
	RuleCredentialHost = "builtin:credential-host"
	// RuleUsageBudget denies a request to a model API of a sandbox that
	// used its budget (usage.budget in the settings, or the budget of the
	// sandbox).
	RuleUsageBudget = "builtin:usage-budget"
)

// Rule is one policy rule.
type Rule struct {
	// ID is stable. For a rule with no ID in the file, it is "r-" and the
	// first 8 hex digits of the SHA-256 of the canonical rule text.
	ID     string `json:"id"`
	Action Action `json:"decision"`
	Kind   Kind   `json:"kind"`
	// Hosts are host patterns. See ParsePattern. For KindGroup, the engine
	// sets them to the hosts of the groups.
	Hosts []string `json:"hosts"`
	// Groups are the names of groups, for KindGroup only. See Groups.
	Groups []string `json:"groups,omitempty"`
	// Methods are HTTP methods, for KindHTTP only. Empty or "ANY" means all.
	Methods []string `json:"methods,omitempty"`
	// Paths are HTTP path patterns that start with "/", for KindHTTP only.
	// "*" matches in one segment, "**" matches any depth. Empty means all.
	Paths []string `json:"paths,omitempty"`
	// Sandbox is the scope. Empty means all sandboxes.
	Sandbox   string    `json:"sandbox,omitempty"`
	Source    Source    `json:"source"`
	Locked    bool      `json:"locked,omitempty"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	// KitPhase is the kit phase of a rule with SourceKit, and
	// KitPhaseNone for each other rule.
	KitPhase KitPhase `json:"kit_phase,omitempty"`
	// Bounded marks an allow rule of a group or of a preset for a host of
	// which only some HTTP requests are allowed. Such a rule never narrows
	// the access that another rule gives (see groups.go). Only the engine
	// sets it.
	Bounded bool `json:"-"`
}

// File is the policy file. Its YAML form is the format in the package
// documentation: each rule has "allow: <kind>" or "deny: <kind>", and an
// optional "id". The engine writes only user, approval and env rules to the
// file. An approval rule has the key "source: approval", and a rule of an
// environment file has the key "source: env" and a sandbox. A rule with no
// source key is a user rule.
type File struct {
	Default Preset `yaml:"default"`
	Rules   []Rule `yaml:"rules"`
}

// ParseFile reads a policy file. It validates each rule and each host
// pattern, and gives rules with no ID their stable ID.
func ParseFile(data []byte) (*File, error) { return parseFile(data) }

// Marshal writes the file in the documented YAML format.
func (f *File) Marshal() ([]byte, error) { return marshalFile(f) }

// Phase is the stage of a connection when the engine decides.
type Phase int

// Phases.
const (
	// PhaseConnection is a decision before any HTTP request is known.
	PhaseConnection Phase = iota
	// PhaseHTTP is a decision for one HTTP request in a connection.
	PhaseHTTP
)

// Request is the input of a decision.
type Request struct {
	// Sandbox is the sandbox name. Sandbox-scoped rules use names.
	Sandbox string
	// Host is the host name, in lower case, with no trailing dot. It can be
	// empty when only the IP address is known.
	Host string
	// IP is the destination address. It can be invalid when the host name is
	// not resolved yet.
	IP   netip.Addr
	Port uint16
	// Method and Path are set only for PhaseHTTP.
	Method string
	Path   string
	Phase  Phase
}

// Decision is the output of a decision.
type Decision struct {
	Action Action
	// RuleID is the ID of the rule that made the decision, or a built-in ID.
	RuleID string
	// Rule is the rule that made the decision, if any.
	Rule *Rule
	// Reason explains the decision in plain words.
	Reason string
	// Explicit is true when an explicit rule (not a preset default) matched.
	Explicit bool
	// HTTPRules is true when HTTP rules apply to this host and sandbox. The
	// proxy must then decrypt TLS and decide again for each request.
	HTTPRules bool
	// ByAddress is true for an allow that an IP or CIDR pattern made for the
	// destination address, when no pattern of that rule matched the host
	// name. The proxy must then dial that address, and not the addresses of
	// the host name.
	ByAddress bool
	// bounded is true for an allow that a bounded network rule made. The
	// HTTP rules for the host name then already allowed the request.
	bounded bool
}

// DecisionHook is called when no explicit rule matches, before approvals
// and the preset default. It returns Allow, Deny, or "" to abstain.
type DecisionHook interface {
	Name() string
	Decide(ctx context.Context, req Request) (Action, error)
}

// Options configure an Engine.
type Options struct {
	// Path is the policy file. A missing file means the balanced preset and
	// no user rules.
	Path string
	// Approvals tells if approvals are on. Nil means off.
	Approvals func() bool
	// Hooks are the decision hooks, in order.
	Hooks []DecisionHook
	// Now returns the time. Nil means time.Now.
	Now func() time.Time
}

// Engine evaluates policy. It is safe for concurrent use.
type Engine struct{ impl *engine }

// NewEngine loads the policy file and the presets.
func NewEngine(opts Options) (*Engine, error) { return newEngine(opts) }

// Decide evaluates a request. See the package documentation for the order.
func (e *Engine) Decide(ctx context.Context, req Request) Decision { return e.impl.decide(ctx, req) }

// DeniedAddr runs only the deny step (step 2) for one address: it returns
// the first network deny rule of the sandbox whose IP or CIDR pattern
// matches ip on the port, or nil. Organisation deny rules come first.
// While the organisation policy is not valid or expired, it returns a rule
// with the ID RuleOrgInvalid for each address. The gateway calls it for
// each address that a host name resolves to on the host, because Decide
// sees only the name, or the address that the guest chose. Unlike Decide,
// it never returns the default of the preset.
func (e *Engine) DeniedAddr(sandbox string, ip netip.Addr, port uint16) *Rule {
	return e.impl.deniedAddr(sandbox, ip, port)
}

// DecideAddrs applies the rules of the addresses that the gateway dials for
// a host name. base is the decision of Decide for req: an Allow by the name
// (not ByAddress). addrs are the addresses of req.Host that the gateway
// resolved on the host, and the only addresses that it dials for the
// request. Decide sees only the name and the address that the guest chose,
// so an IP or CIDR rule for an address of the name does not count there.
//
// For each address, with the name, a deny rule that matches denies (step
// 2), and at PhaseHTTP, when HTTP allow rules apply, one of them must allow
// the method and the path (steps 1 and 4). The request is allowed only when each
// address allows it. HTTPRules of the result is also true when an HTTP rule
// applies to an address, so that the gateway decrypts TLS. req.IP does not
// count: the guest chose it, and the gateway does not dial it. DecideAddrs
// returns base, base with HTTPRules or the HTTP rule that allows the
// request, or a Deny. It never asks the user.
func (e *Engine) DecideAddrs(req Request, addrs []netip.Addr, base Decision) Decision {
	return e.impl.decideAddrs(req, addrs, base)
}

// DNSAllowed tells if the gateway may resolve name for the sandbox. In
// balanced and deny-all mode it is true only when an allow rule can match the
// name (for any port), or when approvals are on. In allow-all mode it is true
// unless a deny rule for all ports matches the name. The names of the
// gateway and of host services always resolve. While the organisation
// policy is not valid or expired, each other name is refused. In the
// closed mode of the organisation policy, an organisation allow rule must
// also be able to match the name, unless the organisation has decision
// hooks. DNSAllowed asks no decision hook: DecideDNS also asks them.
func (e *Engine) DNSAllowed(sandbox, name string) bool { return e.impl.dnsAllowed(sandbox, name) }

// Intercept tells if HTTP rules apply to host for the sandbox, so that the
// proxy must decrypt TLS. Organisation HTTP rules count too.
func (e *Engine) Intercept(sandbox, host string, port uint16) bool {
	return e.impl.intercept(sandbox, host, port)
}

// Preset returns the preset that applies: the preset that the
// organisation policy forces, else the preset of the policy file, but
// never wider than the maximum preset of the organisation policy.
func (e *Engine) Preset() Preset { return e.impl.preset() }

// SetPreset changes the preset and writes the policy file. It returns an
// error that wraps ErrLocked when the organisation policy forces another
// preset, or when p is wider than its maximum preset.
func (e *Engine) SetPreset(p Preset) error { return e.impl.setPreset(p) }

// PresetSaved tells if the policy file has a preset. With no preset in the
// file, the engine uses balanced, and SetPreset(PresetBalanced) writes the
// choice of the user.
func (e *Engine) PresetSaved() bool { return e.impl.presetSaved() }

// PresetVersion is the version of the balanced preset file.
func (e *Engine) PresetVersion() string { return presetVersion() }

// Rules returns the rules that apply to the sandbox: the organisation
// rules first, then all global rules and the rules of that sandbox. An
// empty sandbox returns all rules. With includePreset, the list also has
// the rules of the preset that applies.
func (e *Engine) Rules(sandbox string, includePreset bool) []Rule {
	return e.impl.rules(sandbox, includePreset)
}

// AddRule validates a rule, gives it an ID and adds it. A user, approval or
// env rule goes to the policy file. A rule with the source SourceEnv must
// have a sandbox. It refuses a rule with the opposite decision for the same
// kind, hosts and scope; remove the old rule first. It refuses an
// organisation rule and a locked rule with ErrInvalid. It refuses a user or
// approval allow rule that the organisation policy makes useless with
// ErrLocked: an organisation deny rule covers one of its hosts, or, in the
// closed mode, no organisation allow rule can match one of its hosts. It
// refuses an allow rule for localhost with ErrInvalid.
func (e *Engine) AddRule(r Rule) (Rule, error) {
	r, _, err := e.impl.addRule(r)
	return r, err
}

// PutRule is AddRule, and also tells if the policy had the same rule
// already. The policy then does not change.
func (e *Engine) PutRule(r Rule) (_ Rule, existed bool, _ error) { return e.impl.addRule(r) }

// RemoveRule removes a user, approval or env rule by ID. It refuses a template
// rule and a preset rule with ErrInvalid: the sandbox manager sets the
// template rules again at each daemon start, so a deny rule is the lasting
// way to block their hosts. It refuses an organisation rule with ErrLocked.
func (e *Engine) RemoveRule(id string) error { return e.impl.removeRule(id) }

// RemoveScope removes all user, approval and env rules of a scope. An
// empty sandbox removes all global user and approval rules.
func (e *Engine) RemoveScope(sandbox string) error { return e.impl.removeScope(sandbox) }

// SetTemplateRules replaces the template rules of a sandbox. These rules are
// not written to the policy file. The sandbox manager sets them again at
// daemon start.
func (e *Engine) SetTemplateRules(sandbox string, rules []Rule) error {
	return e.impl.setTemplateRules(sandbox, rules)
}

// ForgetSandbox removes all rules of a sandbox, also from the file.
func (e *Engine) ForgetSandbox(sandbox string) error { return e.impl.forgetSandbox(sandbox) }

// Reload reads the policy file again.
func (e *Engine) Reload() error { return e.impl.reload() }

// IsPrivate tells if ip is in a blocked range: loopback, private (RFC 1918
// and RFC 4193), link-local, carrier-grade NAT, unspecified, multicast,
// broadcast, documentation and benchmark ranges, IPv4-mapped forms of these,
// and cloud metadata addresses such as 169.254.169.254 and fd00:ec2::254.
// An invalid address counts as private, so that a check fails closed.
func IsPrivate(ip netip.Addr) bool { return isPrivate(ip) }

// noRule ends the reason of a block with RulePrivateAddress that no rule can
// change.
const noRule = "No rule can allow it."

// PrivateText completes a reason for a blocked address (IsPrivate), after
// "<address> is" or "resolves to <address>,". No rule opens the unspecified
// addresses 0.0.0.0 and ::, because a connection to them goes to a loopback
// address of the host.
func PrivateText(ip netip.Addr) string {
	if ip.WithZone("").Unmap().IsUnspecified() {
		return "the unspecified address, which leads to the host itself. " + noRule
	}
	return "a private, loopback, link-local or metadata address. Only an IP or CIDR rule can allow it."
}

// AnyRuleHelps tells if a rule can change a block with RulePrivateAddress and
// this reason. No rule opens a loopback name or an unspecified address.
func AnyRuleHelps(reason string) bool { return !strings.Contains(reason, noRule) }

// PathPattern returns a path pattern for an HTTP rule that matches the
// request path. It is the path itself, with "*" in the place of each segment
// that has a percent escape or a special character. For a very long path, it
// is "/**". It returns "" when no pattern can match the path. A guest
// chooses the path: the pattern has no quote, no space and no other
// character that ends a quoted argument in a shell.
func PathPattern(path string) string { return pathPattern(path) }

// HookOutput is the JSON that a decision hook returns. Decision is "allow",
// "deny" or "" (abstain).
type HookOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// NewExecHook returns a hook that runs an executable with HookInput as JSON
// on stdin, and reads HookOutput as JSON from stdout. A failure, a timeout or
// bad output means abstain. The default timeout is 2 seconds.
func NewExecHook(path string, timeout time.Duration) DecisionHook { return newExecHook(path, timeout) }

// NewHTTPHook returns a hook that POSTs HookInput as JSON to url and reads
// HookOutput as JSON from the response. A failure, a timeout or bad output
// means abstain. The default timeout is 2 seconds.
func NewHTTPHook(url string, timeout time.Duration) DecisionHook { return newHTTPHook(url, timeout) }

// LogHook returns h with a warning in log when h fails, because a hook that
// fails only abstains, and the user does not see why. It writes at most one
// line in a minute. The line has no path and no query string of a request.
func LogHook(h DecisionHook, log *slog.Logger) DecisionHook { return newLogHook(h, log) }
