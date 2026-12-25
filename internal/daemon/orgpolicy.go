package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sshagent"
)

// The organisation policy in the daemon.
//
// A Watcher of package orgpolicy reads the signed bundle in
// paths.OrgPolicyDir(). The daemon converts each new state into the
// organisation layer of the policy engine (Engine.SetOrg), and gives the
// limits of the bundle (orgpolicy.Constraints) to the sandbox manager.
// When the bundle is not valid or expired, the daemon fails closed: the
// engine denies all network traffic, and the manager refuses new
// sandboxes and each start. Running sandboxes keep running, with no
// network. With approvals off, nobody is asked: each question is a deny.

// orgMaxErrText limits the error text of the state of an organisation
// policy.
const orgMaxErrText = 512

// orgAskHint is the hint of each refusal of the organisation policy.
const orgAskHint = "Ask your administrator. Run: sandpit policy org show"

// orgWatcher is the part of *orgpolicy.Watcher that the daemon uses.
type orgWatcher interface {
	Current() (*orgpolicy.Bundle, orgpolicy.Status)
	Reload() (*orgpolicy.Bundle, orgpolicy.Status)
	Run(ctx context.Context)
}

// Hooks for tests. They are the real functions in the daemon.
var (
	// orgPolicyDir returns the folder of the organisation policy.
	orgPolicyDir = paths.OrgPolicyDir
	// newOrgWatcher makes the watcher of the organisation policy.
	newOrgWatcher = func(o orgpolicy.WatchOptions) orgWatcher { return orgpolicy.NewWatcher(o) }
)

// orgView is one state of the organisation policy, as the daemon applies
// it. It never changes after the daemon installs it.
type orgView struct {
	// bundle is the bundle that the daemon applies, or nil when the state
	// is not StateActive.
	bundle *orgpolicy.Bundle
	// status is the state of the bundle. It is StateInvalid when the
	// policy engine refused an active bundle.
	status orgpolicy.Status
	// constraints are the limits of the state (orgpolicy.ConstraintsFor):
	// nil with no organisation policy, and limits that refuse all when the
	// daemon fails closed.
	constraints *orgpolicy.Constraints
}

// orgPolicy connects the watcher of the organisation policy to the policy
// engine, the event bus, the sandbox manager and the API. It is safe for
// concurrent use.
type orgPolicy struct {
	engine *policy.Engine
	bus    *events.Bus
	log    *slog.Logger
	w      orgWatcher

	// mu makes the changes happen one at a time, in order.
	mu   sync.Mutex
	view atomic.Pointer[orgView]

	// stop ends Run, and done closes when Run returns.
	stop context.CancelFunc
	done chan struct{}
}

// orgOptions configure newOrgPolicy.
type orgOptions struct {
	// Dir is the folder of the bundle. Empty means orgPolicyDir().
	Dir string
	// StateFile keeps the serial of the last valid bundle.
	StateFile string
	// Engine gets the organisation layer. It is required.
	Engine *policy.Engine
	// Bus gets the org.policy events and the org-policy alerts. Nil means
	// no events.
	Bus *events.Bus
	// Log gets a line for each change. Nil means no log.
	Log *slog.Logger
	// Interval is the time between two checks of the folder. 0 means
	// orgpolicy.DefaultInterval.
	Interval time.Duration
	// Now returns the time. Nil means time.Now.
	Now func() time.Time
}

// newOrgPolicy reads the organisation policy and installs it in the policy
// engine. Call start to watch the folder, and close to stop.
func newOrgPolicy(o orgOptions) *orgPolicy {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Dir == "" {
		o.Dir = orgPolicyDir()
	}
	op := &orgPolicy{engine: o.Engine, bus: o.Bus, log: o.Log}
	op.w = newOrgWatcher(orgpolicy.WatchOptions{
		Dir:           o.Dir,
		StateFile:     o.StateFile,
		Interval:      o.Interval,
		Now:           o.Now,
		Log:           o.Log,
		OnChange:      op.onChange,
		OnExpiresSoon: op.onExpiresSoon,
	})
	b, st := op.w.Current()
	op.apply(b, st, true)
	return op
}

// start watches the folder until close.
func (o *orgPolicy) start() {
	if o == nil || o.stop != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	o.stop, o.done = cancel, make(chan struct{})
	go func() {
		defer close(o.done)
		o.w.Run(ctx)
	}()
}

// close stops the watcher and waits for it. The organisation layer stays
// in the policy engine.
func (o *orgPolicy) close() {
	if o == nil || o.stop == nil {
		return
	}
	o.stop()
	<-o.done
}

// onChange is WatchOptions.OnChange.
func (o *orgPolicy) onChange(b *orgpolicy.Bundle, st orgpolicy.Status) { o.apply(b, st, false) }

// Current returns the bundle and the state that the daemon applies. The
// bundle is nil when the state is not StateActive. Do not change the
// bundle.
func (o *orgPolicy) Current() (*orgpolicy.Bundle, orgpolicy.Status) {
	v := o.view.Load()
	return v.bundle, v.status
}

// Reload reads the folder now and applies the result (SIGHUP and POST
// /v1/policy/org/reload). It returns the state that the daemon applies.
func (o *orgPolicy) Reload() (*orgpolicy.Bundle, orgpolicy.Status) {
	o.w.Reload()
	return o.Current()
}

// Constraints returns the limits of the current state for the sandbox
// manager (sandbox.Options.Org). Do not change them.
func (o *orgPolicy) Constraints() *orgpolicy.Constraints {
	if o == nil {
		return nil
	}
	return o.view.Load().constraints
}

// approvalsOff tells if nobody may be asked: the organisation policy
// turns approvals off, or the daemon fails closed.
func (o *orgPolicy) approvalsOff() bool {
	if o == nil {
		return false
	}
	v := o.view.Load()
	if v.status.FailClosed() {
		return true
	}
	return v.bundle != nil && !v.bundle.Doc.Network.Approvals.Allowed()
}

// apply installs a state of the watcher. When the policy engine refuses an
// active bundle (a rule that does not compile), the daemon fails closed as
// for a bundle that is not valid. It publishes an org.policy event for each
// change (at the start only when there is a policy), and an org-policy
// alert when the daemon fails closed.
func (o *orgPolicy) apply(b *orgpolicy.Bundle, st orgpolicy.Status, first bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if st.State != orgpolicy.StateActive {
		b = nil
	}
	if err := o.engine.SetOrg(orgFor(b, st, o.log)); err != nil {
		// SetOrg installed a layer that denies all traffic.
		st.State = orgpolicy.StateInvalid
		st.Error = orgClean("the policy engine refused the organisation policy: "+err.Error(), orgMaxErrText)
		b = nil
		o.log.Error("organisation policy: the daemon fails closed", "name", st.Name, "serial", st.Serial, "error", st.Error)
	}
	v := &orgView{bundle: b, status: st, constraints: orgpolicy.ConstraintsFor(b, st)}
	prev := o.view.Swap(v)
	if first && st.State == orgpolicy.StateNone {
		return
	}
	if prev != nil && prev.status == st {
		return
	}
	o.publish(st)
}

// publish sends the org.policy event of a state, and the org-policy alert
// when the daemon fails closed.
func (o *orgPolicy) publish(st orgpolicy.Status) {
	if o.bus == nil {
		return
	}
	o.bus.Publish(events.Event{Type: events.TypeOrgPolicy, Data: events.OrgPolicyEvent{
		State:  string(st.State),
		Name:   st.Name,
		Serial: st.Serial,
		Error:  st.Error,
	}})
	if !st.FailClosed() {
		return
	}
	what := "is not valid"
	if st.State == orgpolicy.StateExpired {
		what = "expired"
		if !st.Expires.IsZero() {
			what = "expired on " + st.Expires.UTC().Format(time.RFC3339)
		}
	}
	o.bus.Alert("", events.Alert{
		Kind:    events.AlertOrgPolicy,
		Message: fmt.Sprintf("The organisation policy %s. Sandpit denies all network traffic of the sandboxes and starts no sandbox. %s", what, orgAskHint),
		Details: orgDetails(st),
	})
}

// onExpiresSoon is WatchOptions.OnExpiresSoon: the watcher calls it at most
// once a day while an active bundle expires in less than 7 days.
func (o *orgPolicy) onExpiresSoon(st orgpolicy.Status) {
	o.log.Warn("organisation policy: the bundle expires soon", "name", st.Name, "serial", st.Serial, "expires", st.Expires.UTC().Format(time.RFC3339))
	if o.bus == nil {
		return
	}
	o.bus.Alert("", events.Alert{
		Kind: events.AlertOrgPolicy,
		Message: fmt.Sprintf("The organisation policy %s expires on %s. After that, Sandpit denies all network traffic of the sandboxes and starts no sandbox. Ask your administrator for a new bundle.",
			orgClean(st.Name, 128), st.Expires.UTC().Format(time.RFC3339)),
		Details: orgDetails(st),
	})
}

// orgDetails returns the details of an org-policy alert. A bundle holds no
// secret, so each value can be shown.
func orgDetails(st orgpolicy.Status) map[string]string {
	d := map[string]string{"state": string(st.State)}
	if st.Name != "" {
		d["name"] = orgClean(st.Name, 128)
		d["serial"] = strconv.FormatInt(st.Serial, 10)
	}
	if !st.Expires.IsZero() {
		d["expires"] = st.Expires.UTC().Format(time.RFC3339)
	}
	if st.Error != "" {
		d["error"] = orgClean(st.Error, orgMaxErrText)
	}
	return d
}

// orgFor converts a state of the watcher into the organisation layer of the
// policy engine: nil with no organisation policy, a layer that denies all
// traffic for StateInvalid and StateExpired, and the rules, the presets,
// the mode, the approvals and the decision hooks of an active bundle. The
// hooks write their failures to log.
func orgFor(b *orgpolicy.Bundle, st orgpolicy.Status, log *slog.Logger) *policy.Org {
	switch st.State {
	case orgpolicy.StateNone:
		return nil
	case orgpolicy.StateExpired:
		return &policy.Org{State: policy.OrgExpired, Name: st.Name, Serial: st.Serial}
	case orgpolicy.StateActive:
		if b != nil {
			break
		}
		fallthrough
	default:
		return &policy.Org{State: policy.OrgInvalid, Name: st.Name, Serial: st.Serial}
	}
	n := b.Doc.Network
	o := &policy.Org{
		State:     policy.OrgActive,
		Name:      b.Doc.Metadata.Name,
		Serial:    b.Doc.Metadata.Serial,
		Mode:      policy.OrgMode(n.Mode),
		Preset:    policy.Preset(n.Preset),
		MaxPreset: policy.Preset(n.MaxPreset),
		Approvals: policy.OrgApprovalsAllowed,
	}
	if !n.Approvals.Allowed() {
		o.Approvals = policy.OrgApprovalsOff
	}
	for _, r := range n.Rules {
		o.Rules = append(o.Rules, policy.Rule{
			ID:      r.ID,
			Action:  policy.Action(r.Action),
			Kind:    policy.Kind(r.Kind),
			Hosts:   append([]string(nil), r.Hosts...),
			Methods: append([]string(nil), r.Methods...),
			Paths:   append([]string(nil), r.Paths...),
			Source:  policy.SourceOrg,
			Locked:  true,
		})
	}
	for _, h := range n.DecisionHooks {
		switch {
		case h.Exec != "":
			o.DecisionHooks = append(o.DecisionHooks, policy.LogHook(policy.NewExecHook(h.Exec, h.Timeout.D()), log))
		case h.URL != "":
			o.DecisionHooks = append(o.DecisionHooks, policy.LogHook(policy.NewHTTPHook(h.URL, h.Timeout.D()), log))
		}
	}
	return o
}

// settings returns the settings of get, with approvals.enabled set to
// false while approvals are off (approvalsOff). The OAuth manager reads
// them: a BROWSER URL that needs an approval is then a deny with the
// reason that approvals are off, and the manager asks nobody.
func (o *orgPolicy) settings(get func() config.Settings) func() config.Settings {
	return func() config.Settings {
		s := get()
		if o.approvalsOff() {
			s.Approvals.Enabled = false
		}
		return s
	}
}

// browserApprover returns an approver that asks nothing while approvals
// are off (approvalsOff): each browser approval is then a deny. Else it
// asks next.
func (o *orgPolicy) browserApprover(next oauth.BrowserApprover) oauth.BrowserApprover {
	return orgBrowserApprover{org: o, next: next}
}

// orgBrowserApprover is the approver of browserApprover.
type orgBrowserApprover struct {
	org  *orgPolicy
	next oauth.BrowserApprover
}

// AskBrowser implements oauth.BrowserApprover.
func (a orgBrowserApprover) AskBrowser(ctx context.Context, req approvals.Request) (bool, string, error) {
	if a.org.approvalsOff() || a.next == nil {
		return false, approvals.ScopeOnce, nil
	}
	return a.next.AskBrowser(ctx, req)
}

// signConfirmer returns the confirmers of SSH signatures. While approvals
// are off (approvalsOff), a confirmer asks nothing, and each signature that
// needs an approval is a deny. Else it asks the confirmer of next.
func (o *orgPolicy) signConfirmer(next func(sandbox string) sshagent.Confirmer) func(sandbox string) sshagent.Confirmer {
	return func(sandbox string) sshagent.Confirmer {
		var inner sshagent.Confirmer
		if next != nil {
			inner = next(sandbox)
		}
		return sshagent.ConfirmFunc(func(ctx context.Context, req sshagent.SignRequest) (sshagent.Answer, error) {
			if o.approvalsOff() || inner == nil {
				return sshagent.Answer{Allow: false}, nil
			}
			return inner.ConfirmSign(ctx, req)
		})
	}
}

// orgClean makes a text safe for a log, an event or an alert: no control
// characters and at most max bytes, cut at a character boundary.
func orgClean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return s
}
