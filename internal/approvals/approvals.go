// Package approvals holds connections that no rule matches while approvals
// are on, and asks the user to decide. It also asks the user before a
// signature with a forwarded SSH key, and before the daemon opens a URL
// from the BROWSER shim of a sandbox.
//
// # Kinds
//
// An approval has one of four kinds:
//
//   - KindNetwork: a connection that the gateway holds. Ask makes it.
//   - KindSSHSign: a signature request through the forwarded SSH agent of
//     a sandbox. AskSignature makes it, and SignConfirmer connects it to
//     package sshagent.
//   - KindBrowser: a URL that a program in a sandbox wants to open in the
//     browser of the host, and that is not a login URL of a known OAuth
//     provider (see package oauth). AskBrowser makes it.
//   - KindKit: the permissions that the kits of a sandbox ask for, before
//     the sandbox uses them, and again when a kit asks for more.
//
// # Answers
//
// For a network approval, the user can allow once, allow for this sandbox,
// allow always or deny. A "sandbox" or "always" allow adds a network rule.
//
// For a signature, the user can allow once, allow for this sandbox or deny.
// A "sandbox" allow adds no rule. The caller keeps a grant for the key
// until the sandbox stops. The scope "always" is not valid for a signature.
//
// For a browser approval, the user can allow once, allow for this sandbox
// or deny. "once" opens this URL only. A "sandbox" allow adds no rule. The
// caller keeps a grant for the host of the URL until the sandbox stops.
// The scope "always" is not valid for a browser approval.
//
// For a kit approval, the user can allow once, allow always or deny.
// "once" allows this create or recreate only. "always" also tells the
// caller to store a grant for the kits. An allow can turn off optional
// capabilities with a reject list (AnswerKit). A kit approval adds no
// rule. The scope "sandbox" is not valid for a kit approval.
//
// A deny answers one request only, so its scope is always "once". With no
// answer before the timeout, the decision is deny.
//
// # Limits
//
// The manager limits the rate of prompts. It joins network requests for
// the same sandbox, host and port into one approval. It never joins
// signature, browser or kit requests. All kinds count in one limit of
// approvals that wait for each sandbox (MaxPendingPerSandbox, 5 by
// default). A new request over the limit gets a deny at once.
//
// # Guest data
//
// The process data, the purpose of a signature and the URL of a browser
// approval come from the guest. The manager removes control characters
// from all text, and limits its length, before the text goes into an
// approval or an event. The kits give the display name, the widenings and
// the optional capabilities of a kit approval, so the manager cleans them
// too. An approval never holds the data to sign. The URL
// of a browser approval is the exception: the manager refuses a URL with a
// control character and never cuts it, because the user must see the full
// URL that opens.
package approvals

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Answer scopes.
const (
	ScopeOnce    = "once"
	ScopeSandbox = "sandbox"
	ScopeAlways  = "always"
)

// Approval kinds.
const (
	// KindNetwork is a connection that no rule matches.
	KindNetwork = "network"
	// KindSSHSign is a signature with a forwarded SSH key.
	KindSSHSign = "ssh-sign"
	// KindBrowser is a URL from the BROWSER shim of a sandbox that is not
	// a login URL of a known provider. Its answer scope is "once" or
	// "sandbox".
	KindBrowser = "browser"
	// KindKit is the permission surface of a kit: the capabilities that
	// a kit asks for before a sandbox uses it.
	KindKit = "kit"
)

// Approval states.
const (
	StatePending = "pending"
	StateAllowed = "allowed"
	StateDenied  = "denied"
	StateExpired = "expired"
)

// ErrNotFound is returned for an unknown or finished approval.
var ErrNotFound = errors.New("approval not found")

// Errors of AskSignature. They contain no guest data.
var (
	// ErrInvalidRequest is returned for a signature request with no
	// sandbox or no key fingerprint.
	ErrInvalidRequest = errors.New("the signature request has no sandbox or no key")
	// ErrTooManyPending is returned when too many approvals wait for the
	// sandbox.
	ErrTooManyPending = errors.New("too many approvals wait for this sandbox")
)

// ProcessInfo is the guest process that opened the connection.
type ProcessInfo struct {
	PID     int    `json:"pid,omitempty"`
	Command string `json:"command,omitempty"`
	User    string `json:"user,omitempty"`
}

// SSHSign describes a signature request through the forwarded SSH agent of
// a sandbox. The fields have the names of the API model SSHSignRequest.
// The daemon reads Purpose, User, Namespace and ServerHostKey from the data
// to sign, which comes from the guest. So these fields are untrusted. It
// never holds the data to sign.
type SSHSign struct {
	// KeyFingerprint is the SHA256 fingerprint of the key, for example
	// "SHA256:...". AskSignature needs it.
	KeyFingerprint string `json:"key_fingerprint,omitempty"`
	// KeyType is the key type, for example "ssh-ed25519".
	KeyType string `json:"key_type,omitempty"`
	// KeyComment is the comment of the key in the host agent.
	KeyComment string `json:"key_comment,omitempty"`
	// Purpose is what the signature is for: "ssh-auth", "sshsig" or
	// "unknown" (the Purpose constants of package sshagent).
	Purpose string `json:"purpose,omitempty"`
	// User is the user name of an SSH login.
	User string `json:"user,omitempty"`
	// Namespace is the namespace of an SSHSIG signature, for example "git".
	Namespace string `json:"namespace,omitempty"`
	// ServerHostKey is the SHA256 fingerprint of the server host key of an
	// SSH login, as the guest reports it.
	ServerHostKey string `json:"server_host_key,omitempty"`
	// ServerHostKeyVerified is true when a checked session-bind request
	// gives ServerHostKey. When it is false, the warning of the approval
	// tells that nothing checked the host key. The API has no field for it.
	ServerHostKeyVerified bool `json:"-"`
}

// Request describes a held connection, a signature request, a browser
// request or a kit request.
type Request struct {
	// Kind is KindNetwork, KindSSHSign, KindBrowser or KindKit. Ask takes
	// KindNetwork or "", AskSignature sets KindSSHSign, AskBrowser sets
	// KindBrowser, and AskKit sets KindKit.
	Kind     string
	Sandbox  string
	Host     string
	IP       netip.Addr
	Port     uint16
	PathType string
	Process  *ProcessInfo
	// SSH describes a signature request. AskSignature needs it, and Ask
	// ignores it.
	SSH *SSHSign
	// Browser describes a browser request. AskBrowser needs it, and Ask
	// and AskSignature ignore it.
	Browser *BrowserRequest
	// Kit describes a kit request. AskKit needs it, and the other Ask
	// methods ignore it.
	Kit *KitRequest
}

// Pending is an approval. It is also the data of approval events. A
// signature or kit approval has an empty Host and a Port of 0. A browser
// approval has the host of the URL and the port BrowserPort.
type Pending struct {
	ID string `json:"id"`
	// Kind is KindNetwork, KindSSHSign, KindBrowser or KindKit.
	Kind     string       `json:"kind"`
	Sandbox  string       `json:"sandbox"`
	Host     string       `json:"host"`
	IP       string       `json:"ip,omitempty"`
	Port     uint16       `json:"port"`
	PathType string       `json:"path_type,omitempty"`
	Process  *ProcessInfo `json:"process,omitempty"`
	SSH      *SSHSign     `json:"ssh,omitempty"`
	// Browser is set for a browser approval. It holds the full URL.
	Browser *BrowserRequest `json:"browser,omitempty"`
	// Kit is set for a kit approval. Its text is clean.
	Kit       *KitRequest `json:"kit,omitempty"`
	Warning   string      `json:"warning,omitempty"`
	State     string      `json:"state"`
	CreatedAt time.Time   `json:"created_at"`
	ExpiresAt time.Time   `json:"expires_at"`
}

// Answer is the answer of the user.
type Answer struct {
	Decision policy.Action // policy.Allow or policy.Deny
	// Scope is ScopeOnce, ScopeSandbox or ScopeAlways. A deny answers the
	// connection only, so its scope must be ScopeOnce (or empty). A
	// signature or browser approval takes ScopeOnce or ScopeSandbox only.
	// A kit approval takes ScopeOnce or ScopeAlways only.
	Scope string
}

// RuleAdder adds the rule for a "sandbox" or "always" answer.
// *policy.Engine satisfies it.
type RuleAdder interface {
	AddRule(r policy.Rule) (policy.Rule, error)
}

// Options configure a Manager.
type Options struct {
	Rules RuleAdder
	Bus   *events.Bus
	// Timeout returns the current approval timeout.
	Timeout func() time.Duration
	// MaxPendingPerSandbox limits the approvals that wait for one sandbox.
	// The default is DefaultMaxPending.
	MaxPendingPerSandbox int
}

// Manager holds approvals. It is safe for concurrent use.
type Manager struct{ impl *manager }

// NewManager returns a manager.
func NewManager(opts Options) *Manager { return newManager(opts) }

// Ask holds the caller until the user answers, the timeout ends or ctx ends.
// It returns the decision and the rule ID. For an allow, this is
// policy.RuleApprovalOnce or the ID of the added rule. For a deny, it tells
// the cause: policy.RuleApprovalDenied for the answer of the user or the end
// of ctx, policy.RuleApprovalTimeout, or policy.RuleApprovalLimit when too
// many approvals wait. Ask is for network approvals only: a request with
// another kind gets a deny.
func (m *Manager) Ask(ctx context.Context, req Request) (policy.Action, string) {
	return m.impl.ask(ctx, req)
}

// DenyReason explains a deny of Ask in plain words. ruleID is the rule ID
// that Ask returned.
func (m *Manager) DenyReason(ruleID string) string { return m.impl.denyReason(ruleID) }

// AskSignature asks the user before a signature with a forwarded SSH key.
// It holds the caller until the user answers, the timeout ends or ctx ends.
// It uses req.Sandbox, req.Process and req.SSH, and it ignores the network
// fields.
//
// It never joins requests: each call is one approval. The approval counts
// in the limit of approvals that wait for the sandbox. It adds no rule.
//
// An answer gives true or false, and the scope ScopeOnce or ScopeSandbox.
// With ScopeSandbox, the caller keeps a grant for the key until the
// sandbox stops. A deny or the timeout gives false and ScopeOnce. An error
// is also a deny: ErrInvalidRequest, ErrTooManyPending, or the error of
// ctx. When ctx ends, the approval ends with the state "expired".
func (m *Manager) AskSignature(ctx context.Context, req Request) (bool, string, error) {
	return m.impl.askSignature(ctx, req)
}

// List returns the approvals that wait, oldest first.
func (m *Manager) List() []Pending { return m.impl.list() }

// Answer answers an approval. For a network approval, a "sandbox" or
// "always" allow adds a rule with source policy.SourceApproval. A signature
// or browser approval adds no rule, and "always" gives ErrInvalidAnswer. A
// kit approval adds no rule, and "sandbox" gives ErrInvalidAnswer.
func (m *Manager) Answer(id string, a Answer) (Pending, error) { return m.impl.answer(id, a) }
