// Package approvals holds connections that no rule matches while approvals
// are on, and asks the user to decide. It also asks the user before a
// signature with a forwarded SSH key.
//
// # Kinds
//
// An approval has one of two kinds:
//
//   - KindNetwork: a connection that the gateway holds. Ask makes it.
//   - KindSSHSign: a signature request through the forwarded SSH agent of
//     a sandbox. AskSignature makes it, and SignConfirmer connects it to
//     package sshagent.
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
// A deny answers one request only, so its scope is always "once". With no
// answer before the timeout, the decision is deny.
//
// # Limits
//
// The manager limits the rate of prompts. It joins network requests for
// the same sandbox, host and port into one approval. It never joins
// signature requests. Both kinds count in one limit of approvals that wait
// for each sandbox (MaxPendingPerSandbox, 5 by default). A new request
// over the limit gets a deny at once.
//
// # Guest data
//
// The process data and the purpose of a signature come from the guest. The
// manager removes control characters from all text, and limits its length,
// before the text goes into an approval or an event. An approval never
// holds the data to sign.
package approvals

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/itbm/sandpit/internal/events"
	"github.com/itbm/sandpit/internal/policy"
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

// Request describes a held connection, or a signature request.
type Request struct {
	// Kind is KindNetwork or KindSSHSign. Ask takes KindNetwork or "",
	// and AskSignature sets KindSSHSign.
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
}

// Pending is an approval. It is also the data of approval events. A
// signature approval has an empty Host and a Port of 0.
type Pending struct {
	ID string `json:"id"`
	// Kind is KindNetwork or KindSSHSign.
	Kind      string       `json:"kind"`
	Sandbox   string       `json:"sandbox"`
	Host      string       `json:"host"`
	IP        string       `json:"ip,omitempty"`
	Port      uint16       `json:"port"`
	PathType  string       `json:"path_type,omitempty"`
	Process   *ProcessInfo `json:"process,omitempty"`
	SSH       *SSHSign     `json:"ssh,omitempty"`
	Warning   string       `json:"warning,omitempty"`
	State     string       `json:"state"`
	CreatedAt time.Time    `json:"created_at"`
	ExpiresAt time.Time    `json:"expires_at"`
}

// Answer is the answer of the user.
type Answer struct {
	Decision policy.Action // policy.Allow or policy.Deny
	// Scope is ScopeOnce, ScopeSandbox or ScopeAlways. A deny answers the
	// connection only, so its scope must be ScopeOnce (or empty). A
	// signature approval takes ScopeOnce or ScopeSandbox only.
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
	// The default is 5.
	MaxPendingPerSandbox int
}

// Manager holds approvals. It is safe for concurrent use.
type Manager struct{ impl *manager }

// NewManager returns a manager.
func NewManager(opts Options) *Manager { return newManager(opts) }

// Ask holds the caller until the user answers, the timeout ends or ctx ends.
// It returns the decision and the rule ID (policy.RuleApprovalOnce, the ID
// of the added rule, or policy.RuleApprovalDenied). It is for network
// approvals only: a request with another kind gets a deny.
func (m *Manager) Ask(ctx context.Context, req Request) (policy.Action, string) {
	return m.impl.ask(ctx, req)
}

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
// approval adds no rule, and "always" gives ErrInvalidAnswer.
func (m *Manager) Answer(id string, a Answer) (Pending, error) { return m.impl.answer(id, a) }
