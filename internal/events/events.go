// Package events is the in-process event bus of the daemon. The API sends
// these events to clients as server-sent events on GET /v1/events.
package events

import (
	"sync"
	"sync/atomic"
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
	// TypePortListen is sent when a program in a sandbox starts or stops to
	// listen on a TCP port that a published port can reach. Data: a
	// PortListenEvent as JSON.
	TypePortListen = "port.listen"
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
	// TypeToken is sent when an API token is created or revoked, and when
	// the daemon refuses a token. Data: a TokenEvent as JSON. The data
	// never contains the value of a token.
	TypeToken = "token"
	// TypeKitPhase is sent when a step of the install or runtime phase of
	// the kits of a sandbox starts and ends. Data: a KitPhaseEvent as
	// JSON.
	TypeKitPhase = "kit.phase"
	// TypeSSHSession is sent when an SSH session to a sandbox opens and
	// closes. Data: an SSHSessionEvent as JSON. The data never contains
	// the content of the session.
	TypeSSHSession = "ssh.session"
	// TypeMCPServer is sent when the state of an MCP server of a sandbox
	// changes. Data: an MCPServerEvent as JSON.
	TypeMCPServer = "mcp.server"
	// TypeOrgPolicy is sent when the daemon loads the organisation policy,
	// and when its state changes. Data: an OrgPolicyEvent as JSON.
	TypeOrgPolicy = "org.policy"
	// TypeDisplayConnected is sent when a viewer connects to the display
	// of a sandbox. Data: a DisplayEvent as JSON. The data never contains
	// the content of the connection.
	TypeDisplayConnected = "display.connected"
	// TypeDisplayDisconnected is sent when a viewer connection to the
	// display of a sandbox ends. Data: a DisplayEvent as JSON, with the
	// byte counts.
	TypeDisplayDisconnected = "display.disconnected"
	// TypeAgentState is sent when the state of the agent of a sandbox
	// changes. Data: an AgentStateEvent as JSON.
	TypeAgentState = "agent.state"
	// TypeNotification is sent when the user must know something about an
	// agent or a task, for example that an agent waits. Data: a
	// NotificationEvent as JSON.
	TypeNotification = "notification"
)

// Alert kinds.
const (
	AlertCredentialMisuse = "credential-misuse"
	AlertGitHookRestored  = "git-hook-restored"
	AlertGitConfig        = "git-config"
	// AlertHostFile tells that a file of a workspace changed that programs
	// of the host run commands from, for example .vscode/tasks.json.
	AlertHostFile      = "host-file"
	AlertHardLink      = "hard-link"
	AlertNetworkFolder = "network-folder"
	AlertDiskLimit     = "disk-limit"
	// AlertDiskUsage tells that the disk of a sandbox nears its limit, or
	// that a sandbox starts above its limit.
	AlertDiskUsage = "disk-usage"
	// AlertHostDisk tells that the disk of the host, with the sandboxes and
	// the templates, has little free space.
	AlertHostDisk = "host-disk"
	// AlertMemoryUsage tells that a sandbox nears its memory limit.
	AlertMemoryUsage = "memory-usage"
	// AlertMemoryLimit tells that the kernel of the host stopped a sandbox
	// or processes in it because of the memory: the sandbox needed more than
	// its limit, or the host had no free memory. With processes in the
	// details, the sandbox continues to run.
	AlertMemoryLimit = "memory-limit"
	// AlertOAuthNeedsLogin tells that an OAuth login expired, and that the
	// user must log in again.
	AlertOAuthNeedsLogin = "oauth-needs-login"
	// AlertOrgPolicy tells that the organisation policy is not valid or
	// expired, or that it expires in less than 7 days.
	AlertOrgPolicy = "org-policy"
	// AlertEventSink tells that an event sink failed for 5 minutes.
	AlertEventSink = "event-sink"
	// AlertCredentialHelper tells that a credential helper failed or did
	// not answer in time.
	AlertCredentialHelper = "credential-helper"
	// AlertDriverPlugin tells that a driver plug-in stopped or failed its
	// health check.
	AlertDriverPlugin = "driver-plugin"
	// AlertAuthBlocked tells that the daemon blocks a source after too
	// many failed authentications.
	AlertAuthBlocked = "auth-blocked"
	// AlertCredentialRate tells that a credential binding of a sandbox is
	// over its rate limit.
	AlertCredentialRate = "credential-rate"
	// AlertUsageBudget tells that a sandbox used most or all of its budget
	// for the model APIs, or that its budget cannot count a model.
	AlertUsageBudget = "usage-budget"
	// AlertCredentialRejected tells that a server refused a secret that
	// the gateway wrote into a request, for example with HTTP 401.
	AlertCredentialRejected = "credential-rejected"
	// AlertOwnCredential tells that a sandbox used a credential that is not
	// from the gateway for a model API or a code host, while the
	// setting credentials.only_injected is on. The gateway blocked the
	// request.
	AlertOwnCredential = "own-credential"
	// AlertAutoRemove tells that the daemon did not remove a sandbox with
	// automatic removal after its stop, for example because the user did
	// not apply the changes of review mode.
	AlertAutoRemove = "auto-remove"
)

// AgentStateEvent is the data of a TypeAgentState event.
type AgentStateEvent struct {
	Sandbox string `json:"sandbox"`
	Agent   string `json:"agent"`
	// State and Previous are states of package agentstate. Previous is
	// empty for the first state after a start of the sandbox.
	State    string    `json:"state"`
	Previous string    `json:"previous,omitempty"`
	Since    time.Time `json:"since"`
	// Source is a source of package agentstate. Guess tells that the state
	// can be wrong.
	Source string `json:"source"`
	Guess  bool   `json:"guess"`
	// Message is a short clean text of the agent. It is guest data.
	Message string `json:"message,omitempty"`
}

// Places that show a notification (NotificationEvent.ShownBy).
const (
	// ShownByApp: the desktop app shows it.
	ShownByApp = "app"
	// ShownByDesktop: the daemon showed it on the desktop of the user.
	ShownByDesktop = "desktop"
	// ShownByNone: no desktop shows it. A terminal can show it.
	ShownByNone = "none"
)

// NotificationEvent is the data of a TypeNotification event.
type NotificationEvent struct {
	// Sandbox is empty for the end of a task (package tasks). Task then has
	// the name of the task.
	Sandbox string `json:"sandbox,omitempty"`
	Task    string `json:"task,omitempty"`
	Agent   string `json:"agent,omitempty"`
	// Event is one of the events of the settings key notifications.events.
	Event string `json:"event"`
	// Title and Message are the text of the notification. Message can hold
	// clean guest data.
	Title   string `json:"title"`
	Message string `json:"message,omitempty"`
	// ShownBy tells which program shows the notification: ShownByApp,
	// ShownByDesktop or ShownByNone.
	ShownBy string `json:"shown_by"`
	// Terminal tells that a terminal that is attached to the agent must
	// show the notification.
	Terminal bool `json:"terminal"`
}

// States of the PortListenEvent.
const (
	PortListenOpen   = "open"
	PortListenClosed = "closed"
)

// PortListenEvent is the data of a TypePortListen event. The port and the
// process come from the guest and are untrusted. The process has no control
// character.
type PortListenEvent struct {
	Sandbox string `json:"sandbox"`
	// GuestPort is the TCP port in the guest.
	GuestPort uint16 `json:"guest_port"`
	// State is PortListenOpen or PortListenClosed.
	State string `json:"state"`
	// Process is the name of the program, or empty when the guest cannot
	// tell it.
	Process string `json:"process,omitempty"`
	// Agent tells that the coding agent itself listens on the port.
	Agent bool `json:"agent,omitempty"`
}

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

// Actions of the TokenEvent.
const (
	TokenCreated = "created"
	TokenRevoked = "revoked"
	TokenRefused = "refused"
)

// Transports of the TokenEvent.
const (
	// TokenTransportLocal is the local socket of the daemon.
	TokenTransportLocal = "local"
	// TokenTransportSSH is the remote socket, which SSH clients use.
	TokenTransportSSH = "ssh"
	// TokenTransportTLS is the TLS listener of the daemon.
	TokenTransportTLS = "tls"
	// TokenTransportHTTP is the HTTP listener of the daemon, on a loopback
	// address.
	TokenTransportHTTP = "http"
)

// TokenEvent is the data of a TypeToken event. It never contains the value
// of a token.
type TokenEvent struct {
	// Action is TokenCreated, TokenRevoked or TokenRefused.
	Action string `json:"action"`
	// ID is the public ID of the token. It is empty when the daemon
	// refuses a token that it does not know.
	ID string `json:"id,omitempty"`
	// Name is the name of the token.
	Name string `json:"name,omitempty"`
	// Scope is the scope of the token: read, run or admin.
	Scope string `json:"scope,omitempty"`
	// Transport is the transport of the request: TokenTransportLocal,
	// TokenTransportSSH, TokenTransportTLS or TokenTransportHTTP.
	Transport string `json:"transport,omitempty"`
}

// Phases of the KitPhaseEvent.
const (
	// KitPhaseInstall is the install phase: the install hooks and the
	// template of the kits.
	KitPhaseInstall = "install"
	// KitPhaseRuntime is the runtime phase: the files, the startup hooks
	// and the workload of the kits.
	KitPhaseRuntime = "runtime"
)

// States of the KitPhaseEvent.
const (
	KitStepStarted = "started"
	KitStepDone    = "done"
	KitStepFailed  = "failed"
)

// KitPhaseEvent is the data of a TypeKitPhase event.
type KitPhaseEvent struct {
	// Sandbox is the ID of the sandbox.
	Sandbox string `json:"sandbox"`
	// Phase is KitPhaseInstall or KitPhaseRuntime.
	Phase string `json:"phase"`
	// Step names the step, for example a hook or "files".
	Step string `json:"step"`
	// State is KitStepStarted, KitStepDone or KitStepFailed.
	State string `json:"state"`
	// Error tells why the step failed.
	Error string `json:"error,omitempty"`
}

// States of the SSHSessionEvent.
const (
	SSHSessionOpened = "opened"
	SSHSessionClosed = "closed"
)

// SSHSessionEvent is the data of a TypeSSHSession event. It never contains
// the content of the session.
type SSHSessionEvent struct {
	// Sandbox is the ID of the sandbox.
	Sandbox string `json:"sandbox"`
	// Session is the ID of the session.
	Session string `json:"session"`
	// State is SSHSessionOpened or SSHSessionClosed.
	State string `json:"state"`
	// BytesIn and BytesOut count the bytes to and from the sandbox. A
	// closed session has them.
	BytesIn  int64 `json:"bytes_in,omitempty"`
	BytesOut int64 `json:"bytes_out,omitempty"`
	// DurationMS is the length of a closed session in milliseconds.
	DurationMS int64 `json:"duration_ms,omitempty"`
	// Error tells why the session closed with an error.
	Error string `json:"error,omitempty"`
}

// DisplayEvent is the data of a TypeDisplayConnected or a
// TypeDisplayDisconnected event. It never contains the content of the
// connection.
type DisplayEvent struct {
	// Sandbox is the ID of the sandbox.
	Sandbox string `json:"sandbox"`
	// Viewer is the ID of the viewer connection.
	Viewer string `json:"viewer"`
	// Client names the API client: "token NAME", "certificate SUBJECT"
	// or the transport, for example "local".
	Client string `json:"client,omitempty"`
	// Viewers is the number of open viewer connections of the sandbox
	// after the change.
	Viewers int `json:"viewers"`
	// BytesIn and BytesOut count the bytes to and from the sandbox. A
	// disconnected event has them.
	BytesIn  int64 `json:"bytes_in,omitempty"`
	BytesOut int64 `json:"bytes_out,omitempty"`
	// DurationMS is the length of the connection in milliseconds.
	DurationMS int64 `json:"duration_ms,omitempty"`
	// Error tells why the connection ended with an error.
	Error string `json:"error,omitempty"`
}

// MCPServerEvent is the data of a TypeMCPServer event.
type MCPServerEvent struct {
	// Sandbox is the ID of the sandbox.
	Sandbox string `json:"sandbox"`
	// Server is the name of the MCP server.
	Server string `json:"server"`
	// State is the new state of the server, as the MCP status of the
	// sandbox shows it: for example ready, starting, stopped or failed.
	State string `json:"state"`
	// Error tells why the server failed.
	Error string `json:"error,omitempty"`
}

// States of the OrgPolicyEvent.
const (
	OrgPolicyNone    = "none"
	OrgPolicyActive  = "active"
	OrgPolicyInvalid = "invalid"
	OrgPolicyExpired = "expired"
)

// OrgPolicyEvent is the data of a TypeOrgPolicy event.
type OrgPolicyEvent struct {
	// State is OrgPolicyNone, OrgPolicyActive, OrgPolicyInvalid or
	// OrgPolicyExpired.
	State string `json:"state"`
	// Name is the name of the policy bundle.
	Name string `json:"name,omitempty"`
	// Serial is the serial number of the policy bundle.
	Serial int64 `json:"serial,omitempty"`
	// Error tells why the policy is not valid.
	Error string `json:"error,omitempty"`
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
	// dropped counts the events that did not fit in ch.
	dropped atomic.Uint64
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
				s.dropped.Add(1)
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
	s := b.subscribe(f, defaultBuffer)
	var once sync.Once
	return s.ch, func() { once.Do(func() { b.unsubscribe(s) }) }
}

// Buffer sizes of a subscription.
const (
	// defaultBuffer is the buffer of a Subscribe channel, and of a
	// SubscribeBuffered channel with a size of 0 or less.
	defaultBuffer = 256
	// MaxSubscriptionBuffer is the largest buffer of a SubscribeBuffered
	// channel. A larger size gets this size.
	MaxSubscriptionBuffer = 1 << 20
)

// Subscription is a subscription with a buffer of its own size, from
// SubscribeBuffered. It counts the events that it loses.
type Subscription struct {
	// C gets the events that match the filter of the subscription. Close
	// closes it.
	C <-chan Event

	b    *Bus
	s    *sub
	once sync.Once
}

// SubscribeBuffered returns a subscription to the events that match f,
// with a channel buffer of size events. Use it for a consumer that must
// know how many events it lost, for example an event sink.
//
// As with Subscribe, Publish never waits for the subscriber: when the
// buffer is full, the subscription drops the event and counts it. Dropped
// returns the count. A replay (f.AfterSeq) also drops and counts the
// events that do not fit. A size of 0 or less gives the buffer of
// Subscribe (256 events). A size larger than MaxSubscriptionBuffer gives
// MaxSubscriptionBuffer.
func (b *Bus) SubscribeBuffered(f Filter, size int) *Subscription {
	switch {
	case size <= 0:
		size = defaultBuffer
	case size > MaxSubscriptionBuffer:
		size = MaxSubscriptionBuffer
	}
	s := b.subscribe(f, size)
	return &Subscription{C: s.ch, b: b, s: s}
}

// Dropped returns the number of events that the subscription lost because
// its buffer was full.
func (s *Subscription) Dropped() uint64 { return s.s.dropped.Load() }

// Close ends the subscription and closes C. The events that wait in C stay
// there, and a receive gets them before it sees the close. Close is safe
// to call more than once.
func (s *Subscription) Close() { s.once.Do(func() { s.b.unsubscribe(s.s) }) }

// subscribe adds a subscriber with a channel of size events, and copies
// the replay of f into it.
func (b *Bus) subscribe(f Filter, size int) *sub {
	s := &sub{f: f, ch: make(chan Event, size)}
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
					s.dropped.Add(1)
				}
			}
		}
	}
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

// unsubscribe removes a subscriber and closes its channel. The caller
// calls it once for each subscriber.
func (b *Bus) unsubscribe(s *sub) {
	b.mu.Lock()
	delete(b.subs, s)
	b.mu.Unlock()
	close(s.ch)
}
