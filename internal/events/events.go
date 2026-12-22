// Package events is the in-process event bus of the daemon. The API sends
// these events to clients as server-sent events on GET /v1/events.
package events

import (
	"sync"
	"time"
)

// Event types.
const (
	// TypeSandboxState is sent when the state of a sandbox changes.
	// Data: {"id", "name", "state", "error"}.
	TypeSandboxState = "sandbox.state"
	// TypeNetworkDecision is sent for each audit record. Data: an
	// audit.Record as JSON.
	TypeNetworkDecision = "network.decision"
	// TypeApprovalRequested is sent when the proxy holds a connection.
	// Data: an approvals.Pending as JSON.
	TypeApprovalRequested = "approval.requested"
	// TypeApprovalResolved is sent when an approval gets an answer or expires.
	TypeApprovalResolved = "approval.resolved"
	// TypeAlert is sent for security alerts. Data: an Alert as JSON.
	TypeAlert = "alert"
	// TypeOperation is sent when a long operation changes state.
	TypeOperation = "operation"
	// TypePortState is sent when the state of a published port changes.
	// Data: {"sandbox", "host_ip", "host_port", "guest_port", "protocol",
	// "state", "error"}. The state is "listening", "stopped", "failed" or
	// "removed".
	TypePortState = "port.state"
	// TypeSSHSignature is sent for each signature request to the SSH agent
	// of a sandbox. Data: {"sandbox", "fingerprint", "comment", "purpose",
	// "decision", "scope"}. The data never contains the data to sign or
	// the signature.
	TypeSSHSignature = "ssh.signature"
	// TypeReview is sent after an apply or a discard of the changes of a
	// sandbox in review mode. Data: a Review as JSON. The data never
	// contains the content of a file or a link target.
	TypeReview = "review"
	// TypeOAuthBrowser is sent for each URL that the BROWSER shim of a
	// sandbox sends to the daemon, also when the daemon does not open it.
	// Data: an OAuthBrowser as JSON.
	TypeOAuthBrowser = "oauth.browser"
	// TypeOAuthLogin is sent when an OAuth login starts and ends. Data: an
	// OAuthLogin as JSON. The data never contains a token, a code, a
	// verifier or a state value.
	TypeOAuthLogin = "oauth.login"
	// TypeOAuthRefresh is sent after the host refreshes an OAuth token.
	// Data: an OAuthRefresh as JSON. The data never contains a token.
	TypeOAuthRefresh = "oauth.refresh"
)

// Alert kinds.
const (
	AlertCredentialMisuse = "credential-misuse"
	AlertGitHookRestored  = "git-hook-restored"
	AlertGitConfig        = "git-config"
	AlertHardLink         = "hard-link"
	AlertNetworkFolder    = "network-folder"
	AlertDiskLimit        = "disk-limit"
	// AlertOAuthNeedsLogin tells that an OAuth login expired, and that the
	// user must log in again.
	AlertOAuthNeedsLogin = "oauth-needs-login"
)

// Review actions of the Review event.
const (
	ReviewActionApply   = "apply"
	ReviewActionDiscard = "discard"
)

// Review is the data of a TypeReview event.
type Review struct {
	Sandbox string `json:"sandbox"`
	// Action is ReviewActionApply or ReviewActionDiscard.
	Action string `json:"action"`
	// Applied is the number of changes that the action copied to the
	// host workspace.
	Applied int `json:"applied"`
	// Discarded is the number of changes that the action discarded.
	Discarded int `json:"discarded"`
	// Refused is the number of changes that Sandpit refused to apply.
	Refused int `json:"refused"`
	// Conflicts is the number of changes whose host file changed.
	Conflicts int `json:"conflicts"`
}

// Decisions of the OAuthBrowser event.
const (
	// OAuthBrowserOpened: the host browser opened the URL.
	OAuthBrowserOpened = "opened"
	// OAuthBrowserNotOpened: the URL is allowed, but the daemon could not
	// open a browser, for example on a host with no desktop.
	OAuthBrowserNotOpened = "not-opened"
	// OAuthBrowserDenied: the policy, the URL checks or the user refused
	// the URL.
	OAuthBrowserDenied = "denied"
	// OAuthBrowserAsked: the daemon asks the user with a browser approval.
	OAuthBrowserAsked = "asked"
)

// OAuthBrowser is the data of a TypeOAuthBrowser event. The URL comes from
// the guest and is untrusted.
type OAuthBrowser struct {
	Sandbox string `json:"sandbox"`
	// Decision is OAuthBrowserOpened, OAuthBrowserNotOpened,
	// OAuthBrowserDenied or OAuthBrowserAsked.
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
	// Host and Path are the host and the path of the URL, with no query.
	Host string `json:"host"`
	Path string `json:"path"`
	// Login tells that the URL is a login URL of a known provider.
	Login bool `json:"login"`
	// RedirectPort is the guest port of the login redirect, or zero.
	RedirectPort int `json:"redirect_port,omitempty"`
	// URL is the full URL. It is set only when Decision is
	// OAuthBrowserNotOpened and Login is true, so that the desktop app
	// can open the login URL.
	URL string `json:"url,omitempty"`
}

// Origins of an OAuth login.
const (
	// OAuthOriginHost: the user logged in on the host, with "sandpit
	// secret login" or the desktop app.
	OAuthOriginHost = "host"
	// OAuthOriginSandbox: an agent in a sandbox logged in.
	OAuthOriginSandbox = "sandbox"
)

// States of the OAuthLogin event.
const (
	OAuthLoginStarted   = "started"
	OAuthLoginSucceeded = "succeeded"
	OAuthLoginFailed    = "failed"
	OAuthLoginCancelled = "cancelled"
)

// OAuthLogin is the data of a TypeOAuthLogin event.
type OAuthLogin struct {
	// ID is the ID of the operation of a host login, or empty.
	ID string `json:"id,omitempty"`
	// Origin is OAuthOriginHost or OAuthOriginSandbox.
	Origin string `json:"origin"`
	// Scope and Service name the secret of the login.
	Scope   string `json:"scope"`
	Service string `json:"service"`
	// State is OAuthLoginStarted, OAuthLoginSucceeded, OAuthLoginFailed or
	// OAuthLoginCancelled.
	State        string `json:"state"`
	Error        string `json:"error,omitempty"`
	AccountEmail string `json:"account_email,omitempty"`
}

// OAuthRefresh is the data of a TypeOAuthRefresh event.
type OAuthRefresh struct {
	Scope   string `json:"scope"`
	Service string `json:"service"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// Alert is the data of a TypeAlert event.
type Alert struct {
	Kind    string            `json:"kind"`
	Message string            `json:"message"`
	Details map[string]string `json:"details,omitempty"`
}

// Event is one event.
type Event struct {
	Seq     int64     `json:"seq"`
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`
	Sandbox string    `json:"sandbox,omitempty"`
	Data    any       `json:"data"`
}

// Filter selects events.
type Filter struct {
	// Types selects event types. Empty selects all types.
	Types []string
	// Sandbox selects events of one sandbox (ID or name). Empty selects all.
	Sandbox string
	// AfterSeq replays events from the history with a larger sequence number.
	// A number that this bus did not give, for example one of the daemon
	// before a restart, replays the whole history.
	AfterSeq int64
}

func (f Filter) match(e Event) bool {
	if f.Sandbox != "" && e.Sandbox != f.Sandbox {
		return false
	}
	if len(f.Types) == 0 {
		return true
	}
	for _, t := range f.Types {
		if t == e.Type {
			return true
		}
	}
	return false
}

// Bus fans out events to subscribers. A slow subscriber loses events; it
// never blocks Publish.
//
// The sequence numbers of a bus start after the time of its start in
// microseconds, so they keep going up across daemon restarts. (They stay
// below 2^53, so a JavaScript number holds them.)
type Bus struct {
	mu sync.Mutex
	// base is the sequence number before the first event of this bus.
	base    int64
	seq     int64
	history []Event
	max     int
	subs    map[*sub]struct{}
}

type sub struct {
	f  Filter
	ch chan Event
}

// NewBus returns a bus that keeps the last history events for replay.
func NewBus(history int) *Bus {
	if history <= 0 {
		history = 1024
	}
	base := time.Now().UnixMicro()
	return &Bus{base: base, seq: base, max: history, subs: map[*sub]struct{}{}}
}

// Publish sends an event to all matching subscribers. It sets Seq and, if
// it is zero, Time.
func (b *Bus) Publish(e Event) Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	e.Seq = b.seq
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	b.history = append(b.history, e)
	if len(b.history) > b.max {
		b.history = b.history[len(b.history)-b.max:]
	}
	for s := range b.subs {
		if s.f.match(e) {
			select {
			case s.ch <- e:
			default: // The subscriber is too slow. Drop the event.
			}
		}
	}
	return e
}

// Alert publishes a TypeAlert event.
func (b *Bus) Alert(sandbox string, a Alert) {
	b.Publish(Event{Type: TypeAlert, Sandbox: sandbox, Data: a})
}

// Subscribe returns a channel of events that match f, and a function that
// ends the subscription and closes the channel.
func (b *Bus) Subscribe(f Filter) (<-chan Event, func()) {
	s := &sub{f: f, ch: make(chan Event, 256)}
	b.mu.Lock()
	if f.AfterSeq > 0 {
		after := f.AfterSeq
		if after < b.base || after > b.seq {
			// Not a number of this bus: the client saw the events of an
			// earlier daemon, and missed all the events of this one.
			after = b.base
		}
		for _, e := range b.history {
			if e.Seq > after && f.match(e) {
				select {
				case s.ch <- e:
				default:
				}
			}
		}
	}
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return s.ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, s)
			b.mu.Unlock()
			close(s.ch)
		})
	}
}
