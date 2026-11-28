// Package approvals holds connections that no rule matches while approvals
// are on, and asks the user to decide.
//
// The user can allow once, allow for this sandbox, allow always or deny.
// With no answer before the timeout, the decision is deny. The manager
// limits the rate of prompts: it joins requests for the same sandbox, host
// and port into one approval, and it denies new requests when a sandbox has
// too many approvals that wait.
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

// Approval states.
const (
	StatePending = "pending"
	StateAllowed = "allowed"
	StateDenied  = "denied"
	StateExpired = "expired"
)

// ErrNotFound is returned for an unknown or finished approval.
var ErrNotFound = errors.New("approval not found")

// ProcessInfo is the guest process that opened the connection.
type ProcessInfo struct {
	PID     int    `json:"pid,omitempty"`
	Command string `json:"command,omitempty"`
	User    string `json:"user,omitempty"`
}

// Request describes a held connection.
type Request struct {
	Sandbox  string
	Host     string
	IP       netip.Addr
	Port     uint16
	PathType string
	Process  *ProcessInfo
}

// Pending is an approval. It is also the data of approval events.
type Pending struct {
	ID        string       `json:"id"`
	Sandbox   string       `json:"sandbox"`
	Host      string       `json:"host"`
	IP        string       `json:"ip,omitempty"`
	Port      uint16       `json:"port"`
	PathType  string       `json:"path_type,omitempty"`
	Process   *ProcessInfo `json:"process,omitempty"`
	Warning   string       `json:"warning,omitempty"`
	State     string       `json:"state"`
	CreatedAt time.Time    `json:"created_at"`
	ExpiresAt time.Time    `json:"expires_at"`
}

// Answer is the answer of the user.
type Answer struct {
	Decision policy.Action // policy.Allow or policy.Deny
	// Scope is ScopeOnce, ScopeSandbox or ScopeAlways. A deny answers the
	// connection only, so its scope must be ScopeOnce (or empty).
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
// of the added rule, or policy.RuleApprovalDenied).
func (m *Manager) Ask(ctx context.Context, req Request) (policy.Action, string) {
	return m.impl.ask(ctx, req)
}

// List returns the approvals that wait, oldest first.
func (m *Manager) List() []Pending { return m.impl.list() }

// Answer answers an approval. A "sandbox" or "always" allow adds a rule with
// source policy.SourceApproval.
func (m *Manager) Answer(id string, a Answer) (Pending, error) { return m.impl.answer(id, a) }
