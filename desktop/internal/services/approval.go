package services

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Kinds of the items of the approval queue. An approval has the kind of
// the approval (network, ssh-sign, browser or kit).
const (
	// ItemNetwork is a network approval: a connection that no rule
	// allows.
	ItemNetwork = string(api.ApprovalKindNetwork)
	// ItemSSHSign is a signature with a forwarded SSH key.
	ItemSSHSign = string(api.ApprovalKindSSHSign)
	// ItemBrowser is a URL that a program in a sandbox wants to open in
	// the browser of the host.
	ItemBrowser = string(api.ApprovalKindBrowser)
	// ItemKit is a kit approval: the kits of a new or recreated sandbox
	// ask for more than their grant.
	ItemKit = string(api.ApprovalKindKit)
	// ItemCredentialMisuse is an alert: the gateway blocked a request that
	// sent a credential to a host outside its binding.
	ItemCredentialMisuse = "credential-misuse"
	// ItemLogin is a login page that a sandbox asked to open, and that the
	// daemon could not open. The app opens it after a click.
	ItemLogin = "login"
	// ItemAlert is another alert of the daemon. Only the Approvals view
	// shows it, not the approval window.
	ItemAlert = "alert"
)

// EventApprovals is the Wails event with the state of the approval queue
// (ApprovalQueue). The app sends it when the queue changes.
const EventApprovals = "sandpit:approvals"

// ApprovalItem is one item of the approval queue. All text in it comes
// from the daemon or from a guest: show it only as escaped text.
type ApprovalItem struct {
	// ID identifies the item. For an approval, it is the ID of the
	// approval.
	ID string `json:"id"`
	// Kind is one of the Item constants.
	Kind string `json:"kind"`
	// Sandbox is the name or the ID of the sandbox.
	Sandbox string `json:"sandbox"`
	// Time is the time of the request or the alert.
	Time time.Time `json:"time"`
	// Window tells that the approval window shows the item. The Approvals
	// view of the main window shows all items.
	Window bool `json:"window"`
	// Approval is set for the kinds network, ssh-sign, browser and kit.
	// The kit data of a kit approval is cleaned (CleanKitApproval).
	Approval *api.Approval `json:"approval,omitempty"`
	// KitMore is the number of entries of a kit approval that the app
	// does not show, because of the limits of CleanKitApproval.
	KitMore int `json:"kit_more,omitempty"`
	// Alert is set for the kinds credential-misuse and alert.
	Alert *ApprovalAlert `json:"alert,omitempty"`
	// Login is set for the kind login.
	Login *LoginPrompt `json:"login,omitempty"`
}

// ApprovalAlert is an alert of the daemon.
type ApprovalAlert struct {
	// Kind is the kind of the alert, for example credential-misuse.
	Kind string `json:"kind"`
	// Message tells what happened.
	Message string `json:"message"`
	// Host, Service and Where are the details of a credential-misuse
	// alert: the host of the request, the credential service and the part
	// of the request that held the credential.
	Host    string `json:"host,omitempty"`
	Service string `json:"service,omitempty"`
	Where   string `json:"where,omitempty"`
}

// LoginPrompt is a login page of an OAuth provider that a sandbox asked
// to open. The app keeps the full URL, and the page gets only its host
// and its path.
type LoginPrompt struct {
	Host string `json:"host"`
	Path string `json:"path"`
	// ExpiresAt is the time when the app forgets the prompt.
	ExpiresAt time.Time `json:"expires_at"`
}

// ApprovalQueue is the state of the approval queue.
type ApprovalQueue struct {
	// Items are the items, oldest first.
	Items []ApprovalItem `json:"items"`
	// Tray tells that the desktop shows the tray icon of the app.
	Tray bool `json:"tray"`
	// Notifications tells that the app can send native notifications.
	Notifications bool `json:"notifications"`
	// Shown counts the times that the approval window showed. When it
	// changes, the page disables its buttons for a short time again.
	Shown int `json:"shown"`
	// Limit is the most approvals that wait for one sandbox. The daemon
	// denies each new request of a sandbox that has this many, and asks no
	// question. Zero: not known.
	Limit int `json:"limit"`
}

// ApprovalQueuer is the approval queue of package approvalui. The
// ApprovalService uses it when package app connects it with
// UseApprovalQueue.
type ApprovalQueuer interface {
	// Snapshot returns the state of the queue.
	Snapshot() ApprovalQueue
	// Dismiss removes an alert or a login prompt. It returns false when
	// no such item waits.
	Dismiss(id string) bool
	// LoginURL returns the full URL of a login prompt.
	LoginURL(id string) (string, bool)
	// Answered tells the queue that the user answered an approval.
	Answered(id string)
	// ApprovalKind returns the kind of an approval in the queue.
	ApprovalKind(id string) (string, bool)
	// AllowReady tells if an allow can go to the daemon now. It is false
	// for a short time after the approval window shows, so that a click
	// that the user meant for another window does not allow a request.
	AllowReady() bool
	// FitWindow gives the approval window the height of its content.
	// content is the height that the page needs, and view is the height
	// that it has, in pixels.
	FitWindow(content, view int)
}

// ApprovalService lists and answers the approvals that wait, and shows
// the approval queue of the app.
type ApprovalService struct {
	d *Deps

	qmu sync.Mutex
	q   ApprovalQueuer
}

// UseApprovalQueue connects the service to the approval queue of the
// app. It is a function and not a method, so that the front end cannot
// call it.
func UseApprovalQueue(s *ApprovalService, q ApprovalQueuer) {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	s.q = q
}

func (s *ApprovalService) queue() ApprovalQueuer {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	return s.q
}

// maxPageHeight is the largest height of a page that FitWindow takes.
const maxPageHeight = 100000

// FitWindow gives the approval window the height of its content, so that the
// user sees the request and the buttons with no scrolling. content is the
// height that the page needs, and view is the height that it has now, in
// pixels. The queue keeps the height between a smallest and a largest value.
func (s *ApprovalService) FitWindow(content, view int) error {
	if content < 1 || content > maxPageHeight || view < 0 || view > maxPageHeight {
		return invalidf("the height of the approval page is not valid")
	}
	if q := s.queue(); q != nil {
		q.FitWindow(content, view)
	}
	return nil
}

// List returns the approvals that wait.
func (s *ApprovalService) List(ctx context.Context) ([]api.Approval, error) {
	return s.d.Client.ListApprovals(ctx)
}

// Answer answers an approval. decision is allow or deny. scope is once,
// sandbox or always; empty means once. A deny always has the scope once.
// The daemon also refuses a scope that the kind of approval does not
// allow, for example always for an SSH signature.
//
// When the app has its approval queue, Answer also refuses always for an
// SSH signature or a browser request, refuses sandbox for a kit approval,
// and refuses an allow for a short time after the approval window shows.
func (s *ApprovalService) Answer(ctx context.Context, id, decision, scope string) (*api.Approval, error) {
	a, err := approvalAnswer(id, decision, scope)
	if err != nil {
		return nil, err
	}
	q := s.queue()
	if q != nil {
		if kind, ok := q.ApprovalKind(id); ok && kind == ItemKit && *a.Scope == api.ApprovalAnswerScopeSandbox {
			return nil, invalidf("a kit approval can be allowed only once or always for these kits")
		}
	}
	return s.send(ctx, q, id, a)
}

// AnswerKit answers a kit approval. decision is allow or deny. scope is
// once or always; empty means once. always also stores a grant for the
// kits. reject lists the optional capability types to turn off; only an
// allow takes it. When the app has its approval queue, AnswerKit refuses
// an approval of another kind, and refuses an allow for a short time
// after the approval window shows.
func (s *ApprovalService) AnswerKit(ctx context.Context, id, decision, scope string, reject []string) (*api.Approval, error) {
	a, err := approvalAnswer(id, decision, scope)
	if err != nil {
		return nil, err
	}
	if *a.Scope == api.ApprovalAnswerScopeSandbox {
		return nil, invalidf("a kit approval can be allowed only once or always for these kits")
	}
	if len(reject) > 0 {
		if a.Decision != api.ApprovalAnswerDecisionAllow {
			return nil, invalidf("only an allow can turn off optional capabilities")
		}
		if len(reject) > MaxKitRejects {
			return nil, invalidf("at most %d capability types to turn off", MaxKitRejects)
		}
		list := append([]string(nil), reject...)
		if err := checkKitTypes("capability type to turn off", &list); err != nil {
			return nil, err
		}
		a.Reject = &list
	}
	q := s.queue()
	if q != nil {
		if kind, ok := q.ApprovalKind(id); ok && kind != ItemKit {
			return nil, invalidf("the approval is not a kit approval")
		}
	}
	return s.send(ctx, q, id, a)
}

// approvalAnswer checks an answer from the front end.
func approvalAnswer(id, decision, scope string) (api.ApprovalAnswer, error) {
	var a api.ApprovalAnswer
	if err := checkID("approval", id); err != nil {
		return a, err
	}
	switch decision {
	case "allow":
		a.Decision = api.ApprovalAnswerDecisionAllow
	case "deny":
		a.Decision = api.ApprovalAnswerDecisionDeny
	default:
		return a, invalidf("the decision must be allow or deny")
	}
	switch scope {
	case "", "once":
		a.Scope = ptr(api.ApprovalAnswerScopeOnce)
	case "sandbox":
		a.Scope = ptr(api.ApprovalAnswerScopeSandbox)
	case "always":
		a.Scope = ptr(api.ApprovalAnswerScopeAlways)
	default:
		return a, invalidf("the scope must be once, sandbox or always")
	}
	if a.Decision == api.ApprovalAnswerDecisionDeny && *a.Scope != api.ApprovalAnswerScopeOnce {
		return a, invalidf("a deny blocks only this request, so its scope must be once")
	}
	return a, nil
}

// send sends an answer to the daemon. With the queue q, it refuses always
// for an SSH signature or a browser request, and an allow for a short
// time after the approval window shows. After the answer it tells q.
func (s *ApprovalService) send(ctx context.Context, q ApprovalQueuer, id string, a api.ApprovalAnswer) (*api.Approval, error) {
	if q != nil && a.Decision == api.ApprovalAnswerDecisionAllow {
		if kind, ok := q.ApprovalKind(id); ok && *a.Scope == api.ApprovalAnswerScopeAlways {
			switch kind {
			case ItemSSHSign:
				return nil, invalidf("an SSH signature can be allowed only once or until the sandbox stops")
			case ItemBrowser:
				return nil, invalidf("a browser request can be allowed only once or for this sandbox")
			}
		}
		if !q.AllowReady() {
			return nil, &Error{
				Code:    CodeConflict,
				Message: "the approval window has just opened",
				Hint:    "Read the request, then select the button again.",
			}
		}
	}
	out, err := s.d.Client.AnswerApproval(ctx, id, a)
	if err != nil {
		return nil, err
	}
	if q != nil {
		q.Answered(id)
	}
	return out, nil
}

// Queue returns the approval queue: the approvals that wait, the
// credential-misuse alerts and other alerts, and the login pages that the
// daemon could not open. Without the queue of the app (in tests), it
// returns the approvals that wait.
func (s *ApprovalService) Queue(ctx context.Context) (ApprovalQueue, error) {
	if q := s.queue(); q != nil {
		out := q.Snapshot()
		if out.Items == nil {
			out.Items = []ApprovalItem{}
		}
		return out, nil
	}
	list, err := s.d.Client.ListApprovals(ctx)
	if err != nil {
		return ApprovalQueue{}, err
	}
	out := ApprovalQueue{Items: make([]ApprovalItem, 0, len(list))}
	for i := range list {
		out.Items = append(out.Items, ItemForApproval(list[i]))
	}
	return out, nil
}

// ItemForApproval returns the queue item of an approval. The item keeps
// the full URL of a browser request, because the daemon opens exactly
// this URL after an allow and the user must see it first. The page shows
// it only as escaped text. The item has its own copy of the browser data.
// The kit data of a kit approval goes through CleanKitApproval.
func ItemForApproval(a api.Approval) ApprovalItem {
	kind := ItemNetwork
	if a.Kind != nil && *a.Kind != "" {
		kind = string(*a.Kind)
	}
	if a.Browser != nil {
		b := *a.Browser
		a.Browser = &b
	}
	more := 0
	a.Kit, more = CleanKitApproval(a.Kit)
	return ApprovalItem{ID: a.Id, Kind: kind, Sandbox: a.Sandbox, Time: a.CreatedAt, Window: true, Approval: &a, KitMore: more}
}

// Dismiss removes an alert or a login prompt from the queue. An approval
// needs an answer (Answer), so Dismiss does not take one.
func (s *ApprovalService) Dismiss(ctx context.Context, id string) error {
	if err := checkID("item", id); err != nil {
		return err
	}
	q := s.queue()
	if q == nil || !q.Dismiss(id) {
		return errorf(CodeNotFound, "no alert or login page with this ID waits")
	}
	return nil
}

// errLoginURL is the message when the URL of a login prompt fails the
// checks. It never quotes the URL.
var errLoginURL = errors.New("the app does not open this page, because its URL is not a login URL of a known provider")

// OpenLogin opens the login page of a login prompt in the browser of the
// host, and removes the prompt. The page gives only the ID of the prompt:
// the URL comes from the daemon. Before it opens the URL, OpenLogin checks
// it again with CheckLoginURL. It opens the canonical form of the URL.
func (s *ApprovalService) OpenLogin(ctx context.Context, id string) error {
	if err := checkID("item", id); err != nil {
		return err
	}
	q := s.queue()
	if q == nil {
		return errorf(CodeNotFound, "no login page with this ID waits")
	}
	raw, ok := q.LoginURL(id)
	if !ok {
		return errorf(CodeNotFound, "no login page with this ID waits")
	}
	u, err := CheckLoginURL(raw)
	if err != nil {
		q.Dismiss(id)
		return &Error{Code: CodeInvalid, Message: err.Error()}
	}
	if err := s.d.Opener.URL(ctx, u); err != nil {
		return errorf(CodeInternal, "cannot open the login page in the browser")
	}
	q.Dismiss(id)
	return nil
}

// CheckLoginURL checks the URL of a login prompt and returns its
// canonical form. The URL must pass oauth.ParseBrowserURL (https, port
// 443, no user information, no fragment), and the login check of a known
// OAuth provider (oauth.Provider.MatchAuthorize). The error never quotes
// the URL.
func CheckLoginURL(raw string) (string, error) {
	u, err := oauth.ParseBrowserURL(raw)
	if err != nil {
		return "", errLoginURL
	}
	for _, p := range oauth.Providers() {
		if _, ok := p.MatchAuthorize(u); ok {
			return u.String(), nil
		}
	}
	return "", errLoginURL
}
