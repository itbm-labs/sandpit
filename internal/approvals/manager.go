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

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sshagent"
)

// defaultTimeout is the default of Options.Timeout.
const defaultTimeout = 30 * time.Second

// DefaultMaxPending is the default of Options.MaxPendingPerSandbox. The
// daemon uses it. The desktop app tells the user when a sandbox reaches it.
const DefaultMaxPending = 5

// maxProcessText limits each text field of untrusted data from the guest:
// the process data, the signature data and the host of a browser
// approval.
const maxProcessText = 256

// ErrInvalidAnswer is returned for an answer with an unknown decision or
// scope.
var ErrInvalidAnswer = errors.New("invalid approval answer")

// Warning texts.
const (
	warnNoHost = "The host name is not known. A rule allows the IP address only."
	warnScope  = "An answer allows only %s on port %d."
	// warnPunycode is for a name with a label that starts with "xn--".
	warnPunycode = "The host name has encoded letters (xn--), so it can look like the name of another site."

	warnSignUnknown = "Sandpit cannot tell what the data to sign is for."
	warnSignHostKey = "The guest reports the server host key. Nothing checked it."
	warnSignScope   = "The scope sandbox allows each signature with this key until the sandbox stops."
)

type manager struct {
	opts Options

	mu sync.Mutex
	// byID holds the approvals that wait.
	byID map[string]*entry
	// byKey joins network requests for the same sandbox, host and port.
	// Signature and browser approvals are not in it.
	byKey map[string]*entry
	// perSandbox counts the approvals of all kinds that wait for each
	// sandbox.
	perSandbox map[string]int
}

// entry is one approval and the callers that wait for it.
type entry struct {
	p Pending
	// key is the key in byKey, or "" for a signature or browser approval.
	key   string
	timer *time.Timer
	// done is closed when the approval has a result.
	done   chan struct{}
	action policy.Action
	ruleID string
	// scope is the scope of the answer of a signature, browser or kit
	// approval.
	scope string
	// reject are the optional capability types that the answer of a kit
	// approval turns off.
	reject []string
}

func newManager(opts Options) *Manager {
	if opts.MaxPendingPerSandbox <= 0 {
		opts.MaxPendingPerSandbox = DefaultMaxPending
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
	if req.Kind != "" && req.Kind != KindNetwork {
		// A signature request must not join a network approval, and an
		// allow must not add a network rule for it.
		return policy.Deny, policy.RuleApprovalDenied
	}
	req.Kind, req.SSH, req.Browser = KindNetwork, nil, nil
	key := req.Sandbox + "\x00" + dest + "\x00" + strconv.Itoa(int(req.Port))

	m.mu.Lock()
	e := m.byKey[key]
	if e == nil {
		if m.perSandbox[req.Sandbox] >= m.opts.MaxPendingPerSandbox {
			// Too many prompts wait for this sandbox. Deny at once.
			m.mu.Unlock()
			return policy.Deny, policy.RuleApprovalLimit
		}
		var err error
		if e, err = m.newEntry(req, key); err != nil {
			m.mu.Unlock()
			return policy.Deny, policy.RuleApprovalDenied
		}
	}
	m.mu.Unlock()

	select {
	case <-e.done:
		return e.action, e.ruleID
	case <-ctx.Done():
		// The approval stays, so that the user can still answer with a rule
		// for the next connection.
		return policy.Deny, policy.RuleApprovalDenied
	}
}

// askSignature holds the caller of a signature request. See
// Manager.AskSignature.
func (m *manager) askSignature(ctx context.Context, req Request) (bool, string, error) {
	if req.Sandbox == "" || req.SSH == nil || req.SSH.KeyFingerprint == "" {
		return false, ScopeOnce, ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return false, ScopeOnce, err
	}
	// Only the sandbox, the process and the signature data count. A
	// signature approval has no host and no port.
	return m.askAlone(ctx, Request{Kind: KindSSHSign, Sandbox: req.Sandbox, Process: req.Process, SSH: req.SSH})
}

// askAlone makes an approval that no other request joins, for a signature
// or a browser request, and holds the caller until it is done. The caller
// has checked req.
func (m *manager) askAlone(ctx context.Context, req Request) (bool, string, error) {
	m.mu.Lock()
	if m.perSandbox[req.Sandbox] >= m.opts.MaxPendingPerSandbox {
		m.mu.Unlock()
		return false, ScopeOnce, ErrTooManyPending
	}
	// The key is empty, so that no other request joins this approval.
	e, err := m.newEntry(req, "")
	if err != nil {
		m.mu.Unlock()
		return false, ScopeOnce, err
	}
	m.mu.Unlock()

	select {
	case <-e.done:
		return signResult(e)
	case <-ctx.Done():
		// No rule can come from such an approval, and no other request
		// joins it. So it ends with the caller.
		m.mu.Lock()
		ok := m.finish(e, policy.Deny, "", StateExpired)
		m.mu.Unlock()
		if !ok {
			// An answer came first. Keep it, so that a "sandbox" answer
			// still gives a grant.
			return signResult(e)
		}
		return false, ScopeOnce, ctx.Err()
	}
}

// signResult returns the result of a signature or browser approval that is
// done: an answer or the timeout. The timeout is a deny.
func signResult(e *entry) (bool, string, error) {
	if e.action != policy.Allow {
		return false, ScopeOnce, nil
	}
	return true, e.scope, nil
}

// newEntry makes and registers an approval, and publishes its event. The
// caller holds m.mu. An empty key registers an approval that no request
// joins.
func (m *manager) newEntry(req Request, key string) (*entry, error) {
	id, err := m.newID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	d := m.timeout()
	kind := req.Kind
	if kind == "" {
		kind = KindNetwork
	}
	p := Pending{
		ID:        id,
		Kind:      kind,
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
	switch kind {
	case KindSSHSign:
		p.SSH = cleanSSH(req.SSH)
	case KindBrowser:
		// AskBrowser has checked the URL. It is never cut.
		p.Browser = copyBrowser(req.Browser)
	case KindKit:
		// AskKit has cleaned the text.
		p.Kit = copyKit(req.Kit)
	}
	p.Warning = warning(p)
	e := &entry{p: p, key: key, done: make(chan struct{})}
	m.byID[id] = e
	if key != "" {
		m.byKey[key] = e
	}
	m.perSandbox[req.Sandbox]++
	e.timer = time.AfterFunc(d, func() { m.expire(e) })
	m.publish(events.TypeApprovalRequested, e.p)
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

// warning returns the warning of an approval, or "" when nothing is unusual:
// a warning with each request would have no meaning.
func warning(p Pending) string {
	switch p.Kind {
	case KindSSHSign:
		return signWarning(p.SSH)
	case KindBrowser:
		return browserWarning(p.Browser)
	case KindKit:
		return kitWarning(p.Kit)
	}
	if p.Host == "" {
		return warnNoHost + " " + fmt.Sprintf(warnScope, p.IP, p.Port)
	}
	if h := "." + strings.ToLower(p.Host); strings.Contains(h, ".xn--") {
		return warnPunycode
	}
	return ""
}

// signWarning returns the warning of a signature approval.
func signWarning(s *SSHSign) string {
	var parts []string
	if s != nil {
		if s.Purpose != sshagent.PurposeAuth && s.Purpose != sshagent.PurposeSSHSig {
			parts = append(parts, warnSignUnknown)
		}
		if s.ServerHostKey != "" && !s.ServerHostKeyVerified {
			parts = append(parts, warnSignHostKey)
		}
	}
	return strings.Join(append(parts, warnSignScope), " ")
}

// cleanSSH copies signature data, with no control characters and a
// limited length in each text field.
func cleanSSH(s *SSHSign) *SSHSign {
	if s == nil {
		return nil
	}
	return &SSHSign{
		KeyFingerprint:        cleanText(s.KeyFingerprint),
		KeyType:               cleanText(s.KeyType),
		KeyComment:            cleanText(s.KeyComment),
		Purpose:               cleanText(s.Purpose),
		User:                  cleanText(s.User),
		Namespace:             cleanText(s.Namespace),
		ServerHostKey:         cleanText(s.ServerHostKey),
		ServerHostKeyVerified: s.ServerHostKeyVerified,
	}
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

// finish removes an approval, publishes the event of its result, and gives
// the result to all callers. The caller holds m.mu, and has set the scope
// and the reject list. It returns false when the approval is already done.
func (m *manager) finish(e *entry, action policy.Action, ruleID, st string) bool {
	if m.byID[e.p.ID] != e {
		return false
	}
	delete(m.byID, e.p.ID)
	if e.key != "" {
		delete(m.byKey, e.key)
	}
	if m.perSandbox[e.p.Sandbox]--; m.perSandbox[e.p.Sandbox] <= 0 {
		delete(m.perSandbox, e.p.Sandbox)
	}
	e.timer.Stop()
	e.p.State = st
	e.action, e.ruleID = action, ruleID
	m.publish(events.TypeApprovalResolved, e.p)
	close(e.done)
	return true
}

func (m *manager) expire(e *entry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.finish(e, policy.Deny, policy.RuleApprovalTimeout, StateExpired)
}

// denyReason is the text for a rule ID of ask. See Manager.DenyReason.
func (m *manager) denyReason(ruleID string) string {
	switch ruleID {
	case policy.RuleApprovalLimit:
		return fmt.Sprintf("No rule allows the connection, and the gateway did not ask the user: %d approvals already wait for this sandbox.", m.opts.MaxPendingPerSandbox)
	case policy.RuleApprovalTimeout:
		return fmt.Sprintf("No rule allows the connection, and the user did not answer the approval in %s.", m.timeout())
	}
	return "The user denied the connection."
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
	if p.SSH != nil {
		s := *p.SSH
		p.SSH = &s
	}
	p.Browser = copyBrowser(p.Browser)
	p.Kit = copyKit(p.Kit)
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
	defer m.mu.Unlock()
	e := m.byID[id]
	if e == nil {
		return Pending{}, ErrNotFound
	}
	if e.p.Kind == KindKit {
		// A kit approval takes the scope once or always, and adds no rule.
		// AnswerKit takes a reject list.
		return m.answerKitAlone(e, a.Decision, scope)
	}
	if e.p.Kind == KindSSHSign || e.p.Kind == KindBrowser {
		return m.answerSignature(e, a.Decision, scope)
	}
	action, ruleID, st := policy.Deny, policy.RuleApprovalDenied, StateDenied
	if a.Decision == policy.Allow {
		action, ruleID, st = policy.Allow, policy.RuleApprovalOnce, StateAllowed
		if scope != ScopeOnce {
			r, err := m.addRule(e.p, scope)
			if err != nil {
				return Pending{}, err
			}
			ruleID = r.ID
		}
	}
	m.finish(e, action, ruleID, st)
	return copyPending(e.p), nil
}

// answerSignature answers a signature or browser approval. The caller
// holds m.mu, and has checked the decision and the scope as for a network
// approval. Such an approval adds no rule, so "always" is not valid.
func (m *manager) answerSignature(e *entry, decision policy.Action, scope string) (Pending, error) {
	if scope == ScopeAlways {
		what := "a signature"
		if e.p.Kind == KindBrowser {
			what = "a browser"
		}
		return Pending{}, fmt.Errorf("%w: %s approval takes the scope once or sandbox, not always", ErrInvalidAnswer, what)
	}
	action, st := policy.Deny, StateDenied
	if decision == policy.Allow {
		action, st = policy.Allow, StateAllowed
	}
	e.scope = scope
	m.finish(e, action, "", st)
	return copyPending(e.p), nil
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

// publish publishes an event of an approval. The caller holds m.mu, so that
// the event of a request always comes before the event of its result: an
// answer can come as soon as the list has the approval. Publish of the bus
// does not block and calls no other code.
func (m *manager) publish(typ string, p Pending) {
	if m.opts.Bus == nil {
		return
	}
	m.opts.Bus.Publish(events.Event{Type: typ, Sandbox: p.Sandbox, Data: copyPending(p)})
}
