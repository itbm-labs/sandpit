package approvals

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Limits of a kit approval. The text of a kit approval comes partly from
// the kits, so AskKit cleans and cuts it.
const (
	// MaxKitWidenings is the largest number of widenings in a kit
	// approval. AskKit counts the other widenings in KitRequest.More.
	MaxKitWidenings = 256
	// MaxKitOptional is the largest number of optional capabilities in a
	// kit approval, and of types in the reject list of an answer.
	MaxKitOptional = 128
	// MaxKitRefs is the largest number of kit references in a kit
	// approval.
	MaxKitRefs = 32
	// MaxKitVolumes is the largest number of kept volumes in a kit
	// approval.
	MaxKitVolumes = 64

	// maxKitIdentity limits the identity of a kit approval, in bytes.
	maxKitIdentity = 4096
	// maxKitDetail limits a reference, a detail or a description, in
	// bytes.
	maxKitDetail = 1024
	// maxKitName limits the other text fields, in bytes.
	maxKitName = maxProcessText
	// maxKitText limits all the text of a kit approval together, in
	// bytes. JSON can write one byte as six ("\u003c"), so the approval
	// event stays below the line limit of an event stream (1 MiB).
	maxKitText = 128 << 10
	// kitNamespace is the namespace of the capability types of Sandpit.
	// A reject type can have it or not.
	kitNamespace = "com.docker.sandbox/"
)

// ErrInvalidKitRequest is returned by AskKit for a request with no
// sandbox, no identity or no widening. It contains no kit data.
var ErrInvalidKitRequest = errors.New("the kit approval request has no sandbox, no kit identity or no widening")

// Warning texts of a kit approval.
const (
	warnKitWiden = "The kits ask for more permissions than you approved before. Check each widening before you allow."
	warnKitMore  = "%d more widenings are not shown. Use \"sandpit kit inspect\" to see all of them."
	warnKitScope = "The scope always stores a grant for these kits. Later versions of the kits need no question while they ask for no more."
	warnKitKept  = "The sandbox gets the kept volumes of the list again, with the data in them. Check each kept volume before you allow."
)

// KitWidening is one way in which the kits ask for more than their grant.
// The fields have the names of the API model KitWidening.
type KitWidening struct {
	// Kind is the kind of widening, for example "network.runtime.allow".
	Kind string `json:"kind"`
	// Type is the capability type in short form, for example
	// "network-policy@2".
	Type string `json:"type"`
	// Detail is what is new, for example a host. It comes from the kits.
	Detail string `json:"detail,omitempty"`
	// Warning tells a risk of the widening, or is empty.
	Warning string `json:"warning,omitempty"`
}

// KitCapability is an optional capability that an answer can turn off.
// The fields have the names of the API model KitCapability.
type KitCapability struct {
	// Type is the capability type in short form, for example "port@1".
	Type string `json:"type"`
	// Name is the name of the capability in the kit.
	Name string `json:"name,omitempty"`
	// Kit is the reference of the kit that asks for the capability.
	Kit string `json:"kit,omitempty"`
	// Group is the optional group of the capability.
	Group string `json:"group,omitempty"`
	// Description comes from the kit.
	Description string `json:"description,omitempty"`
}

// KitVolume is a kept block volume (volume@1) that the sandbox gets again
// with its data. The fields have the names of the API model
// KitRetainedVolume.
type KitVolume struct {
	// Name is the volume name.
	Name string `json:"name"`
	// Path is the guest path of the volume.
	Path string `json:"path"`
	// UsedBytes is the disk space that the data uses on the host, or -1
	// when it is not known.
	UsedBytes int64 `json:"used_bytes"`
}

// KitRequest describes the kits of a sandbox that ask for more than their
// grant. The fields have the names of the API model KitApproval. The
// display name, the widenings and the optional capabilities come from the
// kits, so they are untrusted.
type KitRequest struct {
	// Identity is the identity of the kits, for display. AskKit needs it.
	Identity string `json:"identity"`
	// DisplayName is the display name of the workload kit.
	DisplayName string `json:"display_name,omitempty"`
	// Refs are the kit references of the sandbox.
	Refs []string `json:"refs,omitempty"`
	// Widenings are the widenings. AskKit needs at least one.
	Widenings []KitWidening `json:"widenings"`
	// More is the number of widenings that AskKit removed because of
	// MaxKitWidenings or the size limit of the text. The warning of the
	// approval tells it.
	More int `json:"more,omitempty"`
	// Optional are the optional capabilities that the answer can turn
	// off with a reject list. AskKit removes those over MaxKitOptional or
	// the size limit of the text: the answer cannot turn them off.
	Optional []KitCapability `json:"optional,omitempty"`
	// Retained are the kept block volumes of the sandbox name that the
	// sandbox gets again, with their data. AskKit keeps at most
	// MaxKitVolumes of them.
	Retained []KitVolume `json:"retained_volumes,omitempty"`
}

// KitAnswer is the answer to a kit approval.
type KitAnswer struct {
	// Decision is policy.Allow or policy.Deny.
	Decision policy.Action
	// Scope is ScopeOnce or ScopeAlways. ScopeOnce allows this create or
	// recreate only. ScopeAlways also tells the caller to store a grant.
	// A deny has ScopeOnce.
	Scope string
	// Reject are the optional capability types to turn off, in short
	// form, sorted. Only an allow can have them. Each one is the type of
	// an optional capability of the approval.
	Reject []string
}

// AskKit asks the user before a sandbox uses kits that ask for more than
// their grant. It holds the caller until the user answers, the timeout
// ends or ctx ends. It uses req.Sandbox and req.Kit, and it ignores the
// other fields. The approval has no host and the port 0.
//
// AskKit removes control characters from the text of req.Kit and cuts it.
// It keeps at most MaxKitWidenings widenings, MaxKitOptional optional
// capabilities, MaxKitRefs references and MaxKitVolumes kept volumes, and
// at most 128 KiB of text in all.
//
// It never joins requests: each call is one approval. The approval counts
// in the limit of approvals that wait for the sandbox, and it has the
// approval timeout. It adds no rule.
//
// An allow gives the scope ScopeOnce or ScopeAlways and the reject list
// of the answer. With ScopeAlways, the caller stores a grant. A deny or
// the timeout gives a deny with ScopeOnce. An error is also a deny:
// ErrInvalidKitRequest, ErrTooManyPending, or the error of ctx. When ctx
// ends, the approval ends with the state "expired".
func (m *Manager) AskKit(ctx context.Context, req Request) (KitAnswer, error) {
	return m.impl.askKit(ctx, req)
}

// AnswerKit answers an approval with a reject list. Only a kit approval
// takes a reject list: for another kind, a reject list gives
// ErrInvalidAnswer, and an empty list answers as Answer does.
func (m *Manager) AnswerKit(id string, a KitAnswer) (Pending, error) {
	return m.impl.answerKit(id, a)
}

// denyKit is the answer of a deny, the timeout and an error.
var denyKit = KitAnswer{Decision: policy.Deny, Scope: ScopeOnce}

func (m *manager) askKit(ctx context.Context, req Request) (KitAnswer, error) {
	if req.Sandbox == "" || req.Kit == nil {
		return denyKit, ErrInvalidKitRequest
	}
	kit := cleanKit(req.Kit)
	if kit.Identity == "" || len(kit.Widenings) == 0 {
		return denyKit, ErrInvalidKitRequest
	}
	if err := ctx.Err(); err != nil {
		return denyKit, err
	}

	m.mu.Lock()
	if m.perSandbox[req.Sandbox] >= m.opts.MaxPendingPerSandbox {
		m.mu.Unlock()
		return denyKit, ErrTooManyPending
	}
	// The key is empty, so that no other request joins this approval.
	e, err := m.newEntry(Request{Kind: KindKit, Sandbox: req.Sandbox, Kit: kit}, "")
	if err != nil {
		m.mu.Unlock()
		return denyKit, err
	}
	p := copyPending(e.p)
	m.mu.Unlock()
	m.publish(events.TypeApprovalRequested, p)

	select {
	case <-e.done:
		return kitResult(e), nil
	case <-ctx.Done():
		m.mu.Lock()
		ok := m.finish(e, policy.Deny, "", StateExpired)
		p := copyPending(e.p)
		m.mu.Unlock()
		if !ok {
			// An answer came first. Keep it.
			return kitResult(e), nil
		}
		m.publish(events.TypeApprovalResolved, p)
		return denyKit, ctx.Err()
	}
}

// kitResult returns the result of a kit approval that is done: an answer
// or the timeout. The timeout is a deny.
func kitResult(e *entry) KitAnswer {
	if e.action != policy.Allow {
		return denyKit
	}
	return KitAnswer{Decision: policy.Allow, Scope: e.scope, Reject: slices.Clone(e.reject)}
}

// checkKitAnswer checks the decision and the scope of an answer to a kit
// approval. It returns the scope, with ScopeOnce for an empty scope.
func checkKitAnswer(a KitAnswer) (string, error) {
	switch a.Decision {
	case policy.Allow, policy.Deny:
	default:
		return "", fmt.Errorf("%w: the decision must be allow or deny, not %q", ErrInvalidAnswer, a.Decision)
	}
	scope := a.Scope
	if scope == "" {
		scope = ScopeOnce
	}
	switch scope {
	case ScopeOnce, ScopeAlways:
	case ScopeSandbox:
		return "", fmt.Errorf("%w: a kit approval takes the scope once or always, not sandbox", ErrInvalidAnswer)
	default:
		return "", fmt.Errorf("%w: the scope must be once or always, not %q", ErrInvalidAnswer, a.Scope)
	}
	if a.Decision == policy.Deny && scope != ScopeOnce {
		return "", fmt.Errorf("%w: a deny answers this request only, so its scope must be once, not %q", ErrInvalidAnswer, a.Scope)
	}
	if a.Decision == policy.Deny && len(a.Reject) > 0 {
		return "", fmt.Errorf("%w: only an allow can turn off optional capabilities", ErrInvalidAnswer)
	}
	if len(a.Reject) > MaxKitOptional {
		return "", fmt.Errorf("%w: the answer turns off %d capability types; the limit is %d", ErrInvalidAnswer, len(a.Reject), MaxKitOptional)
	}
	return scope, nil
}

func (m *manager) answerKit(id string, a KitAnswer) (Pending, error) {
	if len(a.Reject) == 0 {
		m.mu.Lock()
		e := m.byID[id]
		kind := ""
		if e != nil {
			kind = e.p.Kind
		}
		m.mu.Unlock()
		if kind != KindKit {
			// Answer gives ErrNotFound for an unknown approval.
			return m.answer(id, Answer{Decision: a.Decision, Scope: a.Scope})
		}
	}
	scope, err := checkKitAnswer(a)
	if err != nil {
		return Pending{}, err
	}
	m.mu.Lock()
	e := m.byID[id]
	if e == nil {
		m.mu.Unlock()
		return Pending{}, ErrNotFound
	}
	if e.p.Kind != KindKit {
		m.mu.Unlock()
		return Pending{}, fmt.Errorf("%w: only a kit approval takes a reject list", ErrInvalidAnswer)
	}
	p, err := m.answerKitLocked(e, a.Decision, scope, a.Reject)
	m.mu.Unlock()
	if err != nil {
		return Pending{}, err
	}
	m.publish(events.TypeApprovalResolved, p)
	return p, nil
}

// answerKitAlone answers a kit approval with no reject list, for Answer.
// The caller holds m.mu.
func (m *manager) answerKitAlone(e *entry, decision policy.Action, scope string) (Pending, error) {
	scope, err := checkKitAnswer(KitAnswer{Decision: decision, Scope: scope})
	if err != nil {
		return Pending{}, err
	}
	return m.answerKitLocked(e, decision, scope, nil)
}

// answerKitLocked answers a kit approval. The caller holds m.mu, and has
// checked the decision and the scope with checkKitAnswer. Each type of
// reject must be the type of an optional capability of the approval.
func (m *manager) answerKitLocked(e *entry, decision policy.Action, scope string, reject []string) (Pending, error) {
	types, err := kitRejectTypes(e.p.Kit, reject)
	if err != nil {
		return Pending{}, err
	}
	action, st := policy.Deny, StateDenied
	if decision == policy.Allow {
		action, st = policy.Allow, StateAllowed
	}
	e.scope = scope
	e.reject = types
	m.finish(e, action, "", st)
	return copyPending(e.p), nil
}

// kitRejectTypes returns the types of a reject list in short form, sorted
// and without duplicates. Each one must be the type of an optional
// capability of k.
func kitRejectTypes(k *KitRequest, reject []string) ([]string, error) {
	if len(reject) == 0 {
		return nil, nil
	}
	optional := map[string]bool{}
	if k != nil {
		for _, c := range k.Optional {
			optional[strings.TrimPrefix(c.Type, kitNamespace)] = true
		}
	}
	out := make([]string, 0, len(reject))
	for _, t := range reject {
		short := strings.TrimPrefix(strings.TrimSpace(t), kitNamespace)
		if !optional[short] {
			return nil, fmt.Errorf("%w: %q is not the type of an optional capability of this approval", ErrInvalidAnswer, cleanKitText(t, maxKitName))
		}
		out = append(out, short)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// cleanKit returns a copy of k with clean text in each field and the
// limits of a kit approval.
func cleanKit(k *KitRequest) *KitRequest {
	if k == nil {
		return nil
	}
	out := &KitRequest{
		Identity:    cleanKitText(k.Identity, maxKitIdentity),
		DisplayName: cleanKitText(k.DisplayName, maxKitName),
		More:        max(k.More, 0),
	}
	// The identity, the name and the references use at most 37 KiB, so
	// the first widening always fits.
	budget := maxKitText - len(out.Identity) - len(out.DisplayName)
	for i, r := range k.Refs {
		if i == MaxKitRefs {
			break
		}
		r = cleanKitText(r, maxKitDetail)
		budget -= len(r)
		out.Refs = append(out.Refs, r)
	}
	for i, w := range k.Widenings {
		c := KitWidening{
			Kind:    cleanKitText(w.Kind, maxKitName),
			Type:    cleanKitText(w.Type, maxKitName),
			Detail:  cleanKitText(w.Detail, maxKitDetail),
			Warning: cleanKitText(w.Warning, maxKitDetail),
		}
		size := len(c.Kind) + len(c.Type) + len(c.Detail) + len(c.Warning)
		if i == MaxKitWidenings || size > budget {
			out.More += len(k.Widenings) - i
			break
		}
		budget -= size
		out.Widenings = append(out.Widenings, c)
	}
	for i, c := range k.Optional {
		o := KitCapability{
			Type:        cleanKitText(c.Type, maxKitName),
			Name:        cleanKitText(c.Name, maxKitName),
			Kit:         cleanKitText(c.Kit, maxKitDetail),
			Group:       cleanKitText(c.Group, maxKitName),
			Description: cleanKitText(c.Description, maxKitDetail),
		}
		size := len(o.Type) + len(o.Name) + len(o.Kit) + len(o.Group) + len(o.Description)
		if i == MaxKitOptional || size > budget {
			break
		}
		budget -= size
		out.Optional = append(out.Optional, o)
	}
	for i, v := range k.Retained {
		c := KitVolume{
			Name:      cleanKitText(v.Name, maxKitName),
			Path:      cleanKitText(v.Path, maxKitDetail),
			UsedBytes: max(v.UsedBytes, -1),
		}
		size := len(c.Name) + len(c.Path)
		if i == MaxKitVolumes || size > budget {
			break
		}
		budget -= size
		out.Retained = append(out.Retained, c)
	}
	return out
}

// copyKit returns a deep copy of k.
func copyKit(k *KitRequest) *KitRequest {
	if k == nil {
		return nil
	}
	c := *k
	c.Refs = slices.Clone(k.Refs)
	c.Widenings = slices.Clone(k.Widenings)
	c.Optional = slices.Clone(k.Optional)
	c.Retained = slices.Clone(k.Retained)
	return &c
}

// cleanKitText replaces each control character, bidirectional control,
// line or paragraph separator and byte that is not valid UTF-8 with '?'.
// It cuts the text at a character boundary to at most max bytes, and then
// "..." shows the cut.
func cleanKitText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = '?'
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// kitWarning returns the warning of a kit approval.
func kitWarning(k *KitRequest) string {
	parts := []string{warnKitWiden}
	if k != nil && k.More > 0 {
		parts = append(parts, fmt.Sprintf(warnKitMore, k.More))
	}
	if k != nil && len(k.Retained) > 0 {
		parts = append(parts, warnKitKept)
	}
	return strings.Join(append(parts, warnKitScope), " ")
}
