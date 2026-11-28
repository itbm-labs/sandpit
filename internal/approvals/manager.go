package approvals

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm/sandpit/internal/events"
	"github.com/itbm/sandpit/internal/policy"
)

// Defaults of Options.
const (
	defaultTimeout    = 30 * time.Second
	defaultMaxPending = 5
)

// Limits of untrusted process information from the guest.
const maxProcessText = 256

// ErrInvalidAnswer is returned for an answer with an unknown decision or
// scope.
var ErrInvalidAnswer = errors.New("invalid approval answer")

// Warning texts.
const (
	warnNoHost = "The host name is not known. A rule allows the IP address only."
	warnScope  = "An answer allows only %s on port %d."
)

type manager struct {
	opts Options

	mu sync.Mutex
	// byID holds the approvals that wait.
	byID map[string]*entry
	// byKey joins requests for the same sandbox, host and port.
	byKey map[string]*entry
	// perSandbox counts the approvals that wait for each sandbox.
	perSandbox map[string]int
}

// entry is one approval and the callers that wait for it.
type entry struct {
	p     Pending
	key   string
	timer *time.Timer
	// done is closed when the approval has a result.
	done   chan struct{}
	action policy.Action
	ruleID string
}

func newManager(opts Options) *Manager {
	if opts.MaxPendingPerSandbox <= 0 {
		opts.MaxPendingPerSandbox = defaultMaxPending
	}
	return &Manager{impl: &manager{
		opts:       opts,
		byID:       map[string]*entry{},
		byKey:      map[string]*entry{},
		perSandbox: map[string]int{},
	}}
}

func (m *manager) timeout() time.Duration {
	if m.opts.Timeout != nil {
		if d := m.opts.Timeout(); d > 0 {
			return d
		}
	}
	return defaultTimeout
}

// destination returns the host (or the IP address) of a request.
func destination(req Request) string {
	if req.Host != "" {
		return req.Host
	}
	if req.IP.IsValid() {
		return req.IP.WithZone("").Unmap().String()
	}
	return ""
}

func (m *manager) ask(ctx context.Context, req Request) (policy.Action, string) {
	dest := destination(req)
	if dest == "" || req.Sandbox == "" || ctx.Err() != nil {
		return policy.Deny, policy.RuleApprovalDenied
	}
	key := req.Sandbox + "\x00" + dest + "\x00" + strconv.Itoa(int(req.Port))

	m.mu.Lock()
	e := m.byKey[key]
	if e == nil {
		if m.perSandbox[req.Sandbox] >= m.opts.MaxPendingPerSandbox {
			// Too many prompts wait for this sandbox. Deny at once.
			m.mu.Unlock()
			return policy.Deny, policy.RuleApprovalDenied
		}
		var err error
		if e, err = m.newEntry(req, key); err != nil {
			m.mu.Unlock()
			return policy.Deny, policy.RuleApprovalDenied
		}
		p := copyPending(e.p)
		m.mu.Unlock()
		m.publish(events.TypeApprovalRequested, p)
	} else {
		m.mu.Unlock()
	}

	select {
	case <-e.done:
		return e.action, e.ruleID
	case <-ctx.Done():
		// The approval stays, so that the user can still answer with a rule
		// for the next connection.
		return policy.Deny, policy.RuleApprovalDenied
	}
}

// newEntry makes and registers an approval. The caller holds m.mu.
func (m *manager) newEntry(req Request, key string) (*entry, error) {
	id, err := m.newID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	d := m.timeout()
	p := Pending{
		ID:        id,
		Sandbox:   req.Sandbox,
		Host:      req.Host,
		Port:      req.Port,
		PathType:  req.PathType,
		Process:   cleanProcess(req.Process),
		State:     StatePending,
		CreatedAt: now,
		ExpiresAt: now.Add(d),
	}
	if req.IP.IsValid() {
		p.IP = req.IP.WithZone("").Unmap().String()
	}
	p.Warning = warning(p)
	e := &entry{p: p, key: key, done: make(chan struct{})}
	m.byID[id] = e
	m.byKey[key] = e
	m.perSandbox[req.Sandbox]++
	e.timer = time.AfterFunc(d, func() { m.expire(e) })
	return e, nil
}

func (m *manager) newID() (string, error) {
	for range 8 {
		var b [6]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		id := hex.EncodeToString(b[:])
		if _, taken := m.byID[id]; !taken {
			return id, nil
		}
	}
	return "", errors.New("approvals: no free ID")
}

func warning(p Pending) string {
	if p.Host == "" {
		return warnNoHost + " " + fmt.Sprintf(warnScope, p.IP, p.Port)
	}
	return fmt.Sprintf(warnScope, p.Host, p.Port)
}

// cleanProcess copies process information from the guest, with no control
// characters and a limited length.
func cleanProcess(pi *ProcessInfo) *ProcessInfo {
	if pi == nil {
		return nil
	}
	return &ProcessInfo{PID: pi.PID, Command: cleanText(pi.Command), User: cleanText(pi.User)}
}

func cleanText(s string) string {
	if len(s) > maxProcessText {
		s = s[:maxProcessText]
	}
	s = strings.ToValidUTF8(s, "?")
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return '?'
		}
		return r
	}, s)
}

// finish removes an approval and gives its result to all callers. The
// caller holds m.mu. It returns false when the approval is already done.
func (m *manager) finish(e *entry, action policy.Action, ruleID, st string) bool {
	if m.byID[e.p.ID] != e {
		return false
	}
	delete(m.byID, e.p.ID)
	delete(m.byKey, e.key)
	if m.perSandbox[e.p.Sandbox]--; m.perSandbox[e.p.Sandbox] <= 0 {
		delete(m.perSandbox, e.p.Sandbox)
	}
	e.timer.Stop()
	e.p.State = st
	e.action, e.ruleID = action, ruleID
	close(e.done)
	return true
}

func (m *manager) expire(e *entry) {
	m.mu.Lock()
	ok := m.finish(e, policy.Deny, policy.RuleApprovalDenied, StateExpired)
	p := e.p
	m.mu.Unlock()
	if ok {
		m.publish(events.TypeApprovalResolved, p)
	}
}

func (m *manager) list() []Pending {
	m.mu.Lock()
	out := make([]Pending, 0, len(m.byID))
	for _, e := range m.byID {
		out = append(out, copyPending(e.p))
	}
	m.mu.Unlock()
	slices.SortFunc(out, func(a, b Pending) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func copyPending(p Pending) Pending {
	if p.Process != nil {
		pi := *p.Process
		p.Process = &pi
	}
	return p
}

func (m *manager) answer(id string, a Answer) (Pending, error) {
	switch a.Decision {
	case policy.Allow, policy.Deny:
	default:
		return Pending{}, fmt.Errorf("%w: the decision must be allow or deny, not %q", ErrInvalidAnswer, a.Decision)
	}
	scope := a.Scope
	if scope == "" {
		scope = ScopeOnce
	}
	switch scope {
	case ScopeOnce, ScopeSandbox, ScopeAlways:
	default:
		return Pending{}, fmt.Errorf("%w: the scope must be once, sandbox or always, not %q", ErrInvalidAnswer, a.Scope)
	}
	if a.Decision == policy.Deny && scope != ScopeOnce {
		// A deny adds no rule. To block a host for longer, the user adds
		// a deny rule to the policy.
		return Pending{}, fmt.Errorf("%w: a deny answers this connection only, so its scope must be once, not %q", ErrInvalidAnswer, a.Scope)
	}

	// The lock is held while the rule is added, so that the timeout or
	// another answer cannot finish the approval at the same time.
	m.mu.Lock()
	e := m.byID[id]
	if e == nil {
		m.mu.Unlock()
		return Pending{}, ErrNotFound
	}
	action, ruleID, st := policy.Deny, policy.RuleApprovalDenied, StateDenied
	if a.Decision == policy.Allow {
		action, ruleID, st = policy.Allow, policy.RuleApprovalOnce, StateAllowed
		if scope != ScopeOnce {
			r, err := m.addRule(e.p, scope)
			if err != nil {
				m.mu.Unlock()
				return Pending{}, err
			}
			ruleID = r.ID
		}
	}
	m.finish(e, action, ruleID, st)
	p := copyPending(e.p)
	m.mu.Unlock()
	m.publish(events.TypeApprovalResolved, p)
	return p, nil
}

// addRule adds the rule of a "sandbox" or "always" answer: a network allow
// rule for the host (or the IP address) and the port only.
func (m *manager) addRule(p Pending, scope string) (policy.Rule, error) {
	if m.opts.Rules == nil {
		return policy.Rule{}, errors.New("approvals cannot add rules: the manager has no rule store")
	}
	if p.Port == 0 {
		return policy.Rule{}, errors.New("the approval has no port, so a rule would allow all ports; answer once")
	}
	r := policy.Rule{
		Action: policy.Allow,
		Kind:   policy.KindNetwork,
		Hosts:  []string{hostPattern(p)},
		Source: policy.SourceApproval,
	}
	if scope == ScopeSandbox {
		r.Sandbox = p.Sandbox
	}
	added, err := m.opts.Rules.AddRule(r)
	if err != nil {
		return policy.Rule{}, fmt.Errorf("add the rule for the approval: %w", err)
	}
	return added, nil
}

// hostPattern returns "host:port", "ip:port" or "[ipv6]:port". The host
// can be an IPv6 literal with no brackets: the gateway sends one for
// CONNECT and for an absolute URL. It must get brackets, else the port
// would read as the last group of another IPv6 address, on all ports.
func hostPattern(p Pending) string {
	host := p.Host
	if host == "" {
		host = p.IP
	}
	if len(host) > 1 && host[0] == '[' && host[len(host)-1] == ']' {
		host = host[1 : len(host)-1]
	}
	if p.Port == 0 {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(int(p.Port)))
}

func (m *manager) publish(typ string, p Pending) {
	if m.opts.Bus == nil {
		return
	}
	m.opts.Bus.Publish(events.Event{Type: typ, Sandbox: p.Sandbox, Data: copyPending(p)})
}
