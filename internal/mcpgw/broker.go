// Package mcpgw is the MCP gateway of the sandboxes: a broker on the host
// that ends the MCP protocol on both sides.
//
// The guest side is one MCP server for each sandbox. It has the routes
// /mcp (the tools, prompts and resources of all servers of the sandbox)
// and /mcp/<server> (one server). A guest client that starts with
// initialize gets a guest session (session.go): the broker then passes
// list-changed notifications, roots, and the sampling and elicitation
// requests that the definition allows (forward.go). The broker answers a
// request with no session ID with no session (stateless Streamable
// HTTP), so that a client that does not keep a session still works. The
// gateway of the sandbox sends the requests to Broker.Handler.
//
// The upstream side is one Upstream for each server of a sandbox, for the
// requests with no session, and one Upstream for each server that a guest
// session uses. The Options.Connect function makes them: an HTTP upstream
// for a remote server or a stdio upstream for a local server in a helper
// sandbox. SessionUpstream is an Upstream on a go-sdk client session.
//
// The broker treats each server as untrusted. It checks each item that a
// server lists against the limits in this package, and it makes each
// result again with only the fields of the MCP specification. It applies
// the tool filter (tools_allow and tools_deny) and the tool_prefix of
// each server definition. It serves only definitions that are approved
// and enabled.
//
// The broker never puts a request or a result body, an argument or a
// header value in a log, an error or a Call record.
package mcpgw

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//lint:file-ignore SA1019 The gateway passes the roots and the sampling of MCP on while the go-sdk has them.

// Sandbox is the sandbox of a guest client.
type Sandbox struct {
	// ID is the ID of the sandbox. A new ID for the same name gives a new
	// state in the broker.
	ID string
	// Name is the name of the sandbox. It is the sandbox scope of the
	// server definitions.
	Name string
	// Agent is the agent of the sandbox. A definition with an agent list
	// applies only to these agents. Empty skips the agent check.
	Agent string
	// Token is the token that the guest sends in the Authorization
	// header (the MCP_SENTINEL_TOKEN_NAME of the guest). The handler
	// refuses each request when Token is empty.
	Token string
}

// Definitions gives the MCP server definitions. *mcpdef.Store satisfies
// it.
type Definitions interface {
	// Merged returns the definitions of a sandbox in all states, sorted
	// by name, as mcpdef.Store.Merged does.
	Merged(sandbox string) []mcpdef.Server
	// Version returns a number that changes each time the definitions
	// change.
	Version() uint64
}

// Upstream is the connection of the broker to one MCP server for one
// sandbox. Its methods must be safe for concurrent use.
//
// The results come from an untrusted server: the broker checks them. The
// text of an error must hold no secret, because the broker shows it,
// cleaned, in the status of the server. An error of type *jsonrpc.Error
// is an error answer of the server. An error that has a State method
// (StateError) names the state of the server, for example
// StateNeedsLogin. A method that the server does not have gives a
// *jsonrpc.Error with the code jsonrpc.CodeMethodNotFound.
//
// For calls, gets and reads, ProgressFunc(ctx) gives the function that
// passes progress notifications to the guest, or nil.
type Upstream interface {
	ListTools(ctx context.Context, cursor string) (*mcp.ListToolsResult, error)
	CallTool(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error)
	ListPrompts(ctx context.Context, cursor string) (*mcp.ListPromptsResult, error)
	GetPrompt(ctx context.Context, params *mcp.GetPromptParams) (*mcp.GetPromptResult, error)
	ListResources(ctx context.Context, cursor string) (*mcp.ListResourcesResult, error)
	ListResourceTemplates(ctx context.Context, cursor string) (*mcp.ListResourceTemplatesResult, error)
	ReadResource(ctx context.Context, params *mcp.ReadResourceParams) (*mcp.ReadResourceResult, error)
	// Close closes the connection. The broker calls it when the
	// definition changes, when the server stops being served, and in
	// Forget and Close.
	Close() error
}

// ConnectFunc makes the Upstream of a server for a sandbox. It can return
// an Upstream that connects later, at its first request. The broker calls
// it again only after it closed the Upstream.
type ConnectFunc func(ctx context.Context, sb Sandbox, srv mcpdef.Server) (Upstream, error)

// State is the state of a server in a sandbox. The values are those of
// McpServerStatus.state in the API.
type State string

// States.
const (
	StateReady         State = "ready"
	StateStarting      State = "starting"
	StateStopped       State = "stopped"
	StateFailed        State = "failed"
	StateNeedsApproval State = "needs_approval"
	StateNeedsLogin    State = "needs_login"
	StateDenied        State = "denied"
	StateDisabled      State = "disabled"
)

// StateError is an error of an Upstream that names the state of the
// server, for example StateNeedsLogin or StateDenied.
type StateError interface {
	error
	State() State
}

// Call describes one tools/call, prompts/get or resources/read request of
// a guest, each request to a server route that the broker refuses, and
// each sampling or elicitation request of a server to a guest session. It
// never holds an argument, a result, a request body or a header value.
type Call struct {
	// Sandbox and SandboxID name the sandbox.
	Sandbox   string
	SandboxID string
	// Server is the definition of the server.
	Server mcpdef.Server
	// Method is "tools/call", "prompts/get" or "resources/read". For a
	// request of a server to the guest, it is "sampling/createMessage" or
	// "elicitation/create". It is empty for a request that the broker
	// refused before it read the body.
	Method string
	// Name is the tool or the prompt name on the server. It is empty for
	// resources/read.
	Name string
	// Allowed is false when the broker refused the request.
	Allowed bool
	// Rule is the rule of the decision: the rule of the server
	// (mcp:<scope>/<name>), policy.RuleMCPToolDenied or
	// policy.RuleMCPNotApproved.
	Rule string
	// Status is 0, or the JSON-RPC error code of the answer.
	Status int
	// Bytes is the size of the result to the guest, in bytes of JSON.
	Bytes int64
	// Duration is the time of the request.
	Duration time.Duration
}

// StateChange tells that the state of a server in a sandbox changed.
type StateChange struct {
	Sandbox string
	// Server is "<scope>/<name>".
	Server string
	State  State
	// Error is the cleaned error text, or empty.
	Error string
}

// Options configure a Broker.
type Options struct {
	// Definitions gives the server definitions. It must not be nil.
	Definitions Definitions
	// Connect makes the Upstream of a server. Nil fails each server.
	Connect ConnectFunc
	// Settings returns the current settings. The broker reads
	// mcp.call_timeout and mcp.max_result for each request. Nil means the
	// defaults.
	Settings func() config.Settings
	// Record gets each Call. It must return soon. Nil drops the calls.
	Record func(Call)
	// OnState gets each change of the state of a server. It must return
	// soon. Nil drops the changes.
	OnState func(StateChange)
	// Logger gets the state changes of the servers. Nil means no log.
	Logger *slog.Logger

	// Values that tests change. Zero means the default.
	sessionIdle  time.Duration
	maxSessions  int
	sessionGrace time.Duration
}

// Times of the caches of the broker.
const (
	// viewTTL is the longest age of a view for the next pages of a list.
	viewTTL = time.Minute
	// callTTL is the longest age of a view to find the server of a call.
	callTTL = 10 * time.Minute
	// minRefresh is the shortest age of a view that a call with an
	// unknown name reads again.
	minRefresh = 2 * time.Second
	// statusTTL is the longest age of a view for the status.
	statusTTL = 30 * time.Second
)

// codeCancelled is the status of a Call that the guest cancelled.
const codeCancelled = -32800

// Broker is the MCP broker of the sandboxes. Its methods are safe for
// concurrent use.
type Broker struct {
	opts Options
	log  *slog.Logger

	mu        sync.Mutex
	sandboxes map[string]*sandboxState
	closed    bool

	// results are the last results of the temporary states of Status.
	results results
}

// New returns a Broker.
func New(opts Options) (*Broker, error) {
	if opts.Definitions == nil {
		return nil, errors.New("mcpgw: the broker needs the server definitions")
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Broker{opts: opts, log: log, sandboxes: map[string]*sandboxState{}}, nil
}

// sessionIdle returns the idle timeout of the guest sessions.
func (b *Broker) sessionIdle() time.Duration {
	if b.opts.sessionIdle > 0 {
		return b.opts.sessionIdle
	}
	return SessionIdleTimeout
}

// maxSessions returns the largest number of guest sessions of a sandbox.
func (b *Broker) maxSessions() int {
	if b.opts.maxSessions > 0 {
		return b.opts.maxSessions
	}
	return MaxGuestSessions
}

// sessionGrace returns the age after which the broker can close a guest
// session whose client never used its ID.
func (b *Broker) sessionGrace() time.Duration {
	if b.opts.sessionGrace > 0 {
		return b.opts.sessionGrace
	}
	return unusedGrace
}

// settings returns the current settings.
func (b *Broker) settings() config.Settings {
	if b.opts.Settings == nil {
		return config.Settings{}
	}
	return b.opts.Settings()
}

// Forget closes the upstreams and the guest sessions of a sandbox and
// drops its state. Call it when the sandbox stops. A later request of the
// sandbox makes a new state.
func (b *Broker) Forget(sandbox string) {
	b.mu.Lock()
	s := b.sandboxes[sandbox]
	delete(b.sandboxes, sandbox)
	b.mu.Unlock()
	b.results.forget(sandbox)
	if s != nil {
		closeAll(s.retire())
	}
}

// ForgetServer closes the upstreams of the server scope/name in all
// sandboxes and drops its tool lists and its state. Call it when the login
// of the server goes away: a kept list would show the server as ready.
func (b *Broker) ForgetServer(scope, name string) {
	b.mu.Lock()
	all := make([]*sandboxState, 0, len(b.sandboxes))
	for _, s := range b.sandboxes {
		all = append(all, s)
	}
	b.mu.Unlock()
	key := mcpdef.Server{Scope: scope, Name: name}.Key()
	for _, s := range all {
		s.mu.Lock()
		ss := s.servers[name]
		found := ss != nil && ss.def.Key() == key
		if found {
			ss.stale = true
			s.synced = false
		}
		s.mu.Unlock()
		if found {
			s.sync()
		}
	}
}

// Close closes all upstreams. After Close, the handlers answer 503.
func (b *Broker) Close() error {
	b.mu.Lock()
	b.closed = true
	all := b.sandboxes
	b.sandboxes = map[string]*sandboxState{}
	b.mu.Unlock()
	for _, s := range all {
		closeAll(s.retire())
	}
	return nil
}

// sandbox returns the state of a sandbox. It makes the state when it does
// not exist, or when the ID of the sandbox changed. It returns nil after
// Close.
func (b *Broker) sandbox(sb Sandbox) *sandboxState {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	s := b.sandboxes[sb.Name]
	var old *sandboxState
	if s != nil && s.sb.ID != sb.ID {
		old, s = s, nil
	}
	if s == nil {
		s = newSandboxState(b, sb)
		b.sandboxes[sb.Name] = s
	}
	b.mu.Unlock()
	if old != nil {
		closeAll(old.retire())
	}
	return s
}

// closeAll closes upstreams at the same time, so that one slow upstream
// does not hold back the others.
func closeAll(ups []Upstream) {
	var wg sync.WaitGroup
	for _, up := range ups {
		wg.Go(func() { _ = up.Close() })
	}
	wg.Wait()
}

// sandboxState is the state of the broker for one sandbox.
type sandboxState struct {
	b   *Broker
	sb  Sandbox
	sem chan struct{}
	sdk *mcp.StreamableHTTPHandler
	// sessions is the handler of the guest sessions.
	sessions *mcp.StreamableHTTPHandler
	// temp is true for a state that only Status uses. Its state changes
	// go to no log and no OnState hook.
	temp bool

	mu      sync.Mutex
	synced  bool
	version uint64
	gone    bool
	servers map[string]*serverState
	routes  map[string]*mcp.Server
	views   map[viewKey]cachedView
	// guests are the guest sessions, by ID.
	guests map[string]*guestSession
}

// viewKey names a view: a route and a kind.
type viewKey struct {
	route string
	kind  kind
}

// cachedView is a view and the time when the broker made it.
type cachedView struct {
	v  *view
	at time.Time
}

// serverState is the state of one server in a sandbox.
type serverState struct {
	def    mcpdef.Server
	served bool
	// closed is true when the definition changed or went away. A closed
	// state takes no new upstream.
	closed bool
	// stale is true when the login of the server went away. The next sync
	// replaces the state, also when the definition is the same.
	stale bool
	// connSem is full while the broker makes the upstream. A request that
	// waits for it stops when its context is done.
	connSem  chan struct{}
	up       Upstream
	state    State
	err      string
	lastCall time.Time
	lists    [numKinds]cachedListing
}

// newServerState returns the state of a server that has no upstream.
func newServerState() *serverState {
	return &serverState{state: StateStopped, connSem: make(chan struct{}, 1)}
}

// cachedListing is a listing and the time when the broker read it.
type cachedListing struct {
	l  *listing
	at time.Time
}

// newSandboxState returns an empty state for a sandbox.
func newSandboxState(b *Broker, sb Sandbox) *sandboxState {
	s := &sandboxState{
		b:       b,
		sb:      Sandbox{ID: sb.ID, Name: sb.Name, Agent: sb.Agent},
		sem:     make(chan struct{}, MaxConcurrentCalls),
		servers: map[string]*serverState{},
		routes:  map[string]*mcp.Server{},
		views:   map[viewKey]cachedView{},
		guests:  map[string]*guestSession{},
	}
	s.sdk = mcp.NewStreamableHTTPHandler(s.getServer, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		MaxRequestBodyBytes:          MaxRequestBody,
		PropagateRequestCancellation: true,
		DisableLocalhostProtection:   true,
	})
	s.sessions = s.newSessionHandler()
	return s
}

// retire marks the state as gone and returns its upstreams, for Close.
// It ends the guest sessions: their go-sdk sessions close in the
// background, because a close waits for the guest requests in progress.
func (s *sandboxState) retire() []Upstream {
	s.mu.Lock()
	s.gone = true
	var ups []Upstream
	for _, ss := range s.servers {
		if up := ss.retire(); up != nil {
			ups = append(ups, up)
		}
	}
	guests, gups := s.takeGuestsLocked()
	ups = append(ups, gups...)
	s.servers = map[string]*serverState{}
	s.routes = map[string]*mcp.Server{}
	s.views = map[viewKey]cachedView{}
	s.mu.Unlock()
	for _, gs := range guests {
		go gs.closeSession()
	}
	return ups
}

// retire closes the state of a server and returns its upstream, or nil.
// The caller holds the lock of the sandbox state.
func (ss *serverState) retire() Upstream {
	ss.closed = true
	up := ss.up
	ss.up = nil
	return up
}

// served tells if the broker serves a definition to the agent of a
// sandbox.
func served(def mcpdef.Server, agent string) bool {
	return def.Approved && def.Enabled && forAgent(def, agent)
}

// forAgent tells if a definition applies to an agent.
func forAgent(def mcpdef.Server, agent string) bool {
	return agent == "" || len(def.Agents) == 0 || slices.Contains(def.Agents, agent)
}

// sync reads the definitions again when they changed. It replaces the
// state of each server whose definition changed or whose state is stale. It closes the upstreams
// of the servers that went away or that the broker no longer serves.
func (s *sandboxState) sync() {
	defs := s.b.opts.Definitions
	v := defs.Version()
	s.mu.Lock()
	if s.gone || s.synced && v == s.version {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	merged := defs.Merged(s.sb.Name)
	var closers []Upstream
	s.mu.Lock()
	if s.gone {
		s.mu.Unlock()
		return
	}
	seen := map[string]bool{}
	for _, d := range merged {
		if seen[d.Name] {
			continue
		}
		seen[d.Name] = true
		ss := s.servers[d.Name]
		var names *listing
		stale := ss != nil && ss.stale
		if ss != nil && (ss.stale || ss.def.Key() != d.Key() || !ss.def.SameSpec(d)) {
			if up := ss.retire(); up != nil {
				closers = append(closers, up)
			}
			names = ss.lists[kindTools].l
			ss = nil
		}
		if ss == nil {
			ss = newServerState()
			if (stale || !served(d, s.sb.Agent)) && names != nil {
				// Keep the tool names of the old state with no time, so
				// that a call to one of them gets the right error while
				// the new definition waits for approval, or while the
				// server waits for a login.
				// The broker never serves a listing with no time.
				ss.lists[kindTools] = cachedListing{l: names}
			}
			s.servers[d.Name] = ss
		}
		ss.def = d
		ss.served = served(d, s.sb.Agent)
		if !ss.served && ss.up != nil {
			closers = append(closers, ss.up)
			ss.up = nil
			ss.state = StateStopped
		}
	}
	for name, ss := range s.servers {
		if !seen[name] {
			if up := ss.retire(); up != nil {
				closers = append(closers, up)
			}
			delete(s.servers, name)
		}
	}
	closers = append(closers, s.syncGuestsLocked()...)
	s.synced = true
	s.version = v
	s.routes = map[string]*mcp.Server{}
	s.views = map[viewKey]cachedView{}
	s.mu.Unlock()
	closeAll(closers)
}

// acquire takes a place for one request to the servers. It returns false
// when the sandbox has MaxConcurrentCalls requests in progress.
func (s *sandboxState) acquire() (func(), bool) {
	select {
	case s.sem <- struct{}{}:
		return func() { <-s.sem }, true
	default:
		return nil, false
	}
}

// routeServers returns the served servers of a route in the order of
// their names.
func (s *sandboxState) routeServers(rt route) []*serverState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rt.server != "" {
		if ss := s.servers[rt.server]; ss != nil && ss.served {
			return []*serverState{ss}
		}
		return nil
	}
	var out []*serverState
	for _, ss := range s.servers {
		if ss.served {
			out = append(out, ss)
		}
	}
	slices.SortFunc(out, func(a, b *serverState) int { return cmp.Compare(a.def.Name, b.def.Name) })
	return out
}

// checkRoute checks the server of a route. The result is 0 when the
// broker serves the route, or an HTTP status and a message. A server that
// waits for approval gives a Call record.
func (s *sandboxState) checkRoute(rt route) (int, string) {
	if rt.server == "" {
		return 0, ""
	}
	s.sync()
	s.mu.Lock()
	ss := s.servers[rt.server]
	var def mcpdef.Server
	if ss != nil {
		def = ss.def
	}
	s.mu.Unlock()
	switch {
	case ss == nil || !forAgent(def, s.sb.Agent):
		return http.StatusNotFound, fmt.Sprintf("The MCP server %s is not available in this sandbox.", rt.server)
	case !def.Approved:
		s.record(Call{Server: def, Rule: policy.RuleMCPNotApproved, Status: jsonrpc.CodeInvalidRequest})
		return http.StatusForbidden, fmt.Sprintf("The MCP server %s waits for approval. Approve it on the host with sandpit mcp approve.", rt.server)
	case !def.Enabled:
		return http.StatusNotFound, fmt.Sprintf("The MCP server %s is disabled.", rt.server)
	}
	return 0, ""
}

// record sends a Call to Options.Record.
func (s *sandboxState) record(c Call) {
	if s.b.opts.Record == nil {
		return
	}
	c.Sandbox = s.sb.Name
	c.SandboxID = s.sb.ID
	c.Server = c.Server.Clone()
	s.b.opts.Record(c)
}

// setState sets the state of a server and reports a change.
func (s *sandboxState) setState(ss *serverState, state State, errText string) {
	s.mu.Lock()
	if ss.closed || ss.state == state && ss.err == errText {
		s.mu.Unlock()
		return
	}
	ss.state = state
	ss.err = errText
	key := ss.def.Key()
	s.mu.Unlock()
	if s.temp {
		return
	}
	if errText != "" {
		s.b.log.Info("MCP server state", "sandbox", s.sb.Name, "server", key, "state", string(state), "error", errText)
	} else {
		s.b.log.Info("MCP server state", "sandbox", s.sb.Name, "server", key, "state", string(state))
	}
	if s.b.opts.OnState != nil {
		s.b.opts.OnState(StateChange{Sandbox: s.sb.Name, Server: key, State: state, Error: errText})
	}
}

// errGone is the error when a definition changed or went away during a
// request.
var errGone = errors.New("the MCP server definition changed")

// upstream returns the upstream of a server. A request of a guest session
// gets the upstream of its session; another request gets sharedUpstream.
func (s *sandboxState) upstream(ctx context.Context, ss *serverState) (Upstream, error) {
	if gs := guestFrom(ctx); gs != nil {
		return gs.upstream(ctx, ss)
	}
	return s.sharedUpstream(ctx, ss)
}

// sharedUpstream returns the upstream of a server for the requests with
// no guest session. It makes the upstream when the server has none.
func (s *sandboxState) sharedUpstream(ctx context.Context, ss *serverState) (Upstream, error) {
	s.mu.Lock()
	up, closed := ss.up, ss.closed || !ss.served
	s.mu.Unlock()
	if closed {
		return nil, errGone
	}
	if up != nil {
		return up, nil
	}
	select {
	case ss.connSem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-ss.connSem }()
	s.mu.Lock()
	up, closed = ss.up, ss.closed || !ss.served
	def := ss.def.Clone()
	s.mu.Unlock()
	if closed {
		return nil, errGone
	}
	if up != nil {
		return up, nil
	}
	up, err := s.connectUpstream(ctx, def)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if ss.closed || !ss.served {
		s.mu.Unlock()
		_ = up.Close()
		return nil, errGone
	}
	ss.up = up
	s.mu.Unlock()
	return up, nil
}

// connectUpstream makes an upstream with Options.Connect.
func (s *sandboxState) connectUpstream(ctx context.Context, def mcpdef.Server) (Upstream, error) {
	if s.b.opts.Connect == nil {
		return nil, errors.New("the MCP gateway cannot connect to this kind of server")
	}
	up, err := s.b.opts.Connect(ctx, s.sb, def)
	if err != nil {
		return nil, err
	}
	if up == nil {
		return nil, errors.New("the MCP gateway cannot connect to this kind of server")
	}
	return up, nil
}

// callTimeout returns the time limit of a request that is not a tool
// call: mcp.call_timeout.
func (s *sandboxState) callTimeout() time.Duration { return s.b.settings().MCPCallTimeout() }

// fetchListing reads a list of the kind k from a server, page by page,
// and checks each item. A server that does not have the method gives an
// empty listing.
func fetchListing(ctx context.Context, up Upstream, k kind, srv mcpdef.Server) (*listing, error) {
	l := newListing(k)
	cursor := ""
	seen := map[string]bool{}
	for page := 0; !l.full; page++ {
		if page == maxListPages {
			l.morePages = true
			break
		}
		var next string
		switch k {
		case kindTools:
			r, err := up.ListTools(ctx, cursor)
			if err != nil {
				return emptyIfMissing(l, err)
			}
			if r != nil {
				l.addTools(srv, r.Tools)
				next = r.NextCursor
			}
		case kindPrompts:
			r, err := up.ListPrompts(ctx, cursor)
			if err != nil {
				return emptyIfMissing(l, err)
			}
			if r != nil {
				l.addPrompts(r.Prompts)
				next = r.NextCursor
			}
		case kindResources:
			r, err := up.ListResources(ctx, cursor)
			if err != nil {
				return emptyIfMissing(l, err)
			}
			if r != nil {
				l.addResources(r.Resources)
				next = r.NextCursor
			}
		default:
			r, err := up.ListResourceTemplates(ctx, cursor)
			if err != nil {
				return emptyIfMissing(l, err)
			}
			if r != nil {
				l.addTemplates(r.ResourceTemplates)
				next = r.NextCursor
			}
		}
		if next == "" || seen[next] || len(next) > MaxURISize {
			break
		}
		seen[next] = true
		cursor = next
	}
	return l, nil
}

// emptyIfMissing returns an empty listing for the error of a method that
// the server does not have, and the error for other errors. A method
// that is missing on the first page gives an empty listing; on a later
// page it gives the items so far.
func emptyIfMissing(l *listing, err error) (*listing, error) {
	var werr *jsonrpc.Error
	if errors.As(err, &werr) && werr.Code == jsonrpc.CodeMethodNotFound {
		return l, nil
	}
	return nil, err
}

// listing returns the listing of the kind k of a server. It reads the
// list again when the copy in the cache is older than maxAge. A guest
// session has a cache of its own, because its upstream sessions can list
// other items. The last listing also goes to the cache of the server, for
// Status.
func (s *sandboxState) listing(ctx context.Context, ss *serverState, k kind, maxAge time.Duration) (*listing, error) {
	gs := guestFrom(ctx)
	s.mu.Lock()
	c, def := ss.lists[k], ss.def.Clone()
	if gs != nil {
		c = gs.lists[listKey{server: def.Name, kind: k}]
	}
	s.mu.Unlock()
	if c.l != nil && !c.at.IsZero() && time.Since(c.at) < maxAge {
		return c.l, nil
	}
	up, err := s.upstream(ctx, ss)
	if err != nil {
		return nil, err
	}
	lctx, cancel := context.WithTimeout(ctx, s.callTimeout())
	defer cancel()
	l, err := fetchListing(lctx, up, k, def)
	if err != nil {
		return nil, waitFor(k.method(), err)
	}
	s.mu.Lock()
	if !ss.closed {
		cl := cachedListing{l: l, at: time.Now()}
		ss.lists[k] = cl
		if gs != nil && !gs.closed {
			gs.lists[listKey{server: def.Name, kind: k}] = cl
		}
	}
	s.mu.Unlock()
	s.setState(ss, StateReady, "")
	return l, nil
}

// view returns the view of the kind k of a route. It makes the view again
// when the copy in the cache is older than maxAge. It reads the list of a
// server again when its copy is older than maxAge. On the /mcp route, a
// server that fails is left out; on a server route, its error is the
// result.
func (s *sandboxState) view(ctx context.Context, rt route, k kind, maxAge time.Duration) (*view, error) {
	s.sync()
	key := viewKey{route: rt.server, kind: k}
	gs := guestFrom(ctx)
	s.mu.Lock()
	c := s.views[key]
	if gs != nil {
		c = gs.views[key]
	}
	s.mu.Unlock()
	if c.v != nil && time.Since(c.at) < maxAge {
		return c.v, nil
	}
	servers := s.routeServers(rt)
	if rt.server != "" && len(servers) == 0 {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: fmt.Sprintf("The MCP server %s is not available.", rt.server)}
	}
	start := time.Now()
	listings := make([]serverListing, len(servers))
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, ss := range servers {
		wg.Go(func() {
			l, err := s.listing(ctx, ss, k, maxAge)
			s.mu.Lock()
			listings[i] = serverListing{def: ss.def, l: l}
			s.mu.Unlock()
			errs[i] = err
		})
	}
	wg.Wait()
	var ok []serverListing
	for i, ss := range servers {
		if errs[i] != nil {
			timeout := s.callTimeout()
			switch err := ctx.Err(); {
			case errors.Is(err, context.DeadlineExceeded):
				// The time of the caller is over (Service.Status), but the
				// other servers did answer.
				timeout = time.Since(start).Round(time.Second)
			case err != nil:
				return nil, err
			}
			guest := s.serverError(ss, errs[i], timeout)
			if rt.server != "" {
				return nil, guest
			}
			continue
		}
		ok = append(ok, listings[i])
	}
	v := buildView(k, ok, rt.server == "")
	s.mu.Lock()
	switch {
	case gs != nil:
		if !gs.closed {
			gs.views[key] = cachedView{v: v, at: time.Now()}
		}
	case !s.gone:
		s.views[key] = cachedView{v: v, at: time.Now()}
	}
	s.mu.Unlock()
	return v, nil
}

// serverError turns an error of a server into the error for the guest,
// and sets the state of the server. A JSON-RPC error of the server keeps
// its code; the broker cleans its message and drops its data.
func (s *sandboxState) serverError(ss *serverState, err error, timeout time.Duration) error {
	s.mu.Lock()
	name := ss.def.Name
	s.mu.Unlock()
	var werr *jsonrpc.Error
	if errors.As(err, &werr) {
		s.setState(ss, StateReady, "")
		code := werr.Code
		switch code {
		case mcp.CodeHeaderMismatch, mcp.CodeMissingRequiredClientCapabilities, mcp.CodeUnsupportedProtocolVersion:
			code = jsonrpc.CodeInternalError
		case mcp.CodeURLElicitationRequired:
			return errInputRequired()
		}
		msg := cleanText(werr.Message, maxErrorText)
		if msg == "" {
			msg = "The MCP server answered with an error."
		}
		return &jsonrpc.Error{Code: code, Message: msg}
	}
	switch {
	case errors.Is(err, errGone):
		return &jsonrpc.Error{Code: CodeUnavailable, Message: fmt.Sprintf("The definition of the MCP server %s changed. Try again.", name)}
	case errors.Is(err, errSessionEnded):
		return &jsonrpc.Error{Code: CodeUnavailable, Message: "The MCP session ended. Start a new session."}
	}
	text := cleanText(err.Error(), maxErrorText)
	state := StateFailed
	var serr StateError
	if errors.As(err, &serr) && serr.State() != "" {
		state = serr.State()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		s.setState(ss, StateFailed, noAnswer("The MCP server", err, timeout))
		return &jsonrpc.Error{Code: CodeUnavailable, Message: noAnswer("The MCP server "+name, err, timeout)}
	}
	s.setState(ss, state, text)
	return unavailable(name, state)
}

// errorCode returns the JSON-RPC code of an error for a Call record.
func errorCode(err error) int {
	var werr *jsonrpc.Error
	if errors.As(err, &werr) {
		return int(werr.Code)
	}
	if errors.Is(err, context.Canceled) {
		return codeCancelled
	}
	return CodeUnavailable
}

// server returns the state of a served server by name.
func (s *sandboxState) server(name string) *serverState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ss := s.servers[name]; ss != nil && ss.served {
		return ss
	}
	return nil
}

// findTool returns the server and the name on the server of a tool name
// of the guest. It refuses a tool that the tool filter blocks and a tool
// of a server that waits for approval, with a Call record.
func (s *sandboxState) findTool(ctx context.Context, rt route, name string) (target, *serverState, error) {
	unknown := &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("Unknown tool %q.", cleanText(name, MaxNameLength))}
	if !validName(name) {
		return target{}, nil, unknown
	}
	for _, maxAge := range []time.Duration{callTTL, minRefresh} {
		v, err := s.view(ctx, rt, kindTools, maxAge)
		if err != nil {
			return target{}, nil, err
		}
		if t, ok := v.lookup(name); ok {
			if ss := s.server(t.server); ss != nil {
				return t, ss, nil
			}
		}
		if t, ok := v.blocked[name]; ok {
			if ss := s.server(t.server); ss != nil {
				s.mu.Lock()
				def := ss.def
				s.mu.Unlock()
				s.record(Call{Server: def, Method: "tools/call", Name: t.key, Rule: policy.RuleMCPToolDenied, Status: jsonrpc.CodeInvalidParams})
				return target{}, nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams,
					Message: fmt.Sprintf("The tool %q is blocked by the tool filter of the MCP server %s.", name, t.server)}
			}
		}
	}
	// A tool of a server that waits for approval: the broker does not
	// connect to the server, but it can know the tool from an earlier
	// listing.
	s.mu.Lock()
	var waiting *mcpdef.Server
	var key string
	for _, ss := range s.servers {
		if ss.served || ss.def.Approved || !ss.def.Enabled || !forAgent(ss.def, s.sb.Agent) {
			continue
		}
		if rt.server != "" && rt.server != ss.def.Name {
			continue
		}
		if it := ss.knownTool(name); it != nil {
			d := ss.def
			waiting, key = &d, it.key
			break
		}
	}
	// A server that fails is not in the view. Tell the agent the cause when
	// an earlier listing had the tool.
	var failed string
	var state State
	for _, ss := range s.servers {
		if !ss.served || ss.state == StateReady || ss.state == StateStopped {
			continue
		}
		if it := ss.knownTool(name); it != nil && it.allowed && (failed == "" || ss.def.Name < failed) {
			failed, state = ss.def.Name, ss.state
		}
	}
	s.mu.Unlock()
	if waiting != nil {
		s.record(Call{Server: *waiting, Method: "tools/call", Name: key, Rule: policy.RuleMCPNotApproved, Status: jsonrpc.CodeInvalidParams})
		return target{}, nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams,
			Message: fmt.Sprintf("The MCP server %s waits for approval. Approve it on the host with sandpit mcp approve.", waiting.Name)}
	}
	if failed != "" {
		return target{}, nil, unavailable(failed, state)
	}
	return target{}, nil, unknown
}

// knownTool returns the tool with the name of the guest in the last listing
// of the server, or nil. The listing can be old. The caller holds the lock
// of the sandbox state.
func (ss *serverState) knownTool(name string) *item {
	l := ss.lists[kindTools].l
	if l == nil {
		return nil
	}
	for i := range l.items {
		n := ss.def.ToolPrefix + l.items[i].key
		if n == name || ss.def.Name+collisionSep+n == name {
			return &l.items[i]
		}
	}
	return nil
}

// unavailable returns the error for a guest when a server is in a state
// that takes no request.
func unavailable(server string, state State) error {
	return &jsonrpc.Error{Code: CodeUnavailable, Message: fmt.Sprintf("The MCP server %s is not available (%s).", server, state)}
}

// done finishes a forwarded request: it sets the state of the server,
// records the Call and returns the error for the guest. A request that the
// gateway refused (refusedError) has its record already.
func (s *sandboxState) done(ss *serverState, method, name string, start time.Time, timeout time.Duration, size int64, err error) error {
	s.mu.Lock()
	def := ss.def
	ss.lastCall = time.Now()
	s.mu.Unlock()
	c := Call{Server: def, Method: method, Name: name, Allowed: true, Rule: def.RuleID(), Duration: time.Since(start), Bytes: size}
	if err == nil {
		s.setState(ss, StateReady, "")
		s.record(c)
		return nil
	}
	var guest error
	switch {
	case errors.Is(err, context.Canceled):
		guest = err
	case errors.Is(err, errNeedsInput):
		s.setState(ss, StateReady, "")
		guest = errInputRequired()
	default:
		guest = s.serverError(ss, err, timeout)
	}
	c.Status = errorCode(guest)
	if refused := (*refusedError)(nil); !errors.As(err, &refused) {
		s.record(c)
	}
	return guest
}

// jsonSize returns the size of the JSON of v.
func jsonSize(v any) int64 {
	data, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return int64(len(data))
}

// tooLarge returns the error text for a result over mcp.max_result.
func tooLarge(limit int64) string {
	return fmt.Sprintf("The result is larger than the limit of the MCP gateway (%d bytes). Ask for less data.", limit)
}

// callTool forwards a tools/call request.
func (s *sandboxState) callTool(ctx context.Context, rt route, req *mcp.CallToolRequest) (mcp.Result, error) {
	p := req.Params
	if p == nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "The request has no tool name."}
	}
	t, ss, err := s.findTool(ctx, rt, p.Name)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	s.mu.Lock()
	timeout := ss.def.Timeout
	s.mu.Unlock()
	if timeout <= 0 {
		timeout = s.callTimeout()
	}
	up, err := s.upstream(ctx, ss)
	if err != nil {
		return nil, s.done(ss, "tools/call", t.key, start, timeout, 0, err)
	}
	cctx, cancel := context.WithTimeout(guestProgress(ctx, req), timeout)
	defer cancel()
	params := &mcp.CallToolParams{Name: t.key}
	if len(p.Arguments) > 0 {
		params.Arguments = p.Arguments
	}
	res, err := up.CallTool(cctx, params)
	if err != nil {
		return nil, s.done(ss, "tools/call", t.key, start, timeout, 0, err)
	}
	out, err := cleanCallResult(res)
	if err != nil {
		return nil, s.done(ss, "tools/call", t.key, start, timeout, 0, err)
	}
	limit := s.b.settings().MCPMaxResult()
	size := jsonSize(out)
	if size > limit {
		out = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: tooLarge(limit)}}, IsError: true}
		size = jsonSize(out)
	}
	if err := s.done(ss, "tools/call", t.key, start, timeout, size, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// getPrompt forwards a prompts/get request.
func (s *sandboxState) getPrompt(ctx context.Context, rt route, req *mcp.GetPromptRequest) (mcp.Result, error) {
	p := req.Params
	if p == nil || !validName(p.Name) {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Unknown prompt."}
	}
	var t target
	var ss *serverState
	for _, maxAge := range []time.Duration{callTTL, minRefresh} {
		v, err := s.view(ctx, rt, kindPrompts, maxAge)
		if err != nil {
			return nil, err
		}
		if found, ok := v.lookup(p.Name); ok {
			if ss = s.server(found.server); ss != nil {
				t = found
				break
			}
		}
	}
	if ss == nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("Unknown prompt %q.", p.Name)}
	}
	start := time.Now()
	timeout := s.callTimeout()
	up, err := s.upstream(ctx, ss)
	if err != nil {
		return nil, s.done(ss, "prompts/get", t.key, start, timeout, 0, err)
	}
	cctx, cancel := context.WithTimeout(guestProgress(ctx, req), timeout)
	defer cancel()
	res, err := up.GetPrompt(cctx, &mcp.GetPromptParams{Name: t.key, Arguments: p.Arguments})
	if err != nil {
		return nil, s.done(ss, "prompts/get", t.key, start, timeout, 0, err)
	}
	out, err := cleanPromptResult(res)
	if err != nil {
		return nil, s.done(ss, "prompts/get", t.key, start, timeout, 0, err)
	}
	limit := s.b.settings().MCPMaxResult()
	size := jsonSize(out)
	if size > limit {
		err := &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: tooLarge(limit)}
		return nil, s.done(ss, "prompts/get", t.key, start, timeout, 0, err)
	}
	if err := s.done(ss, "prompts/get", t.key, start, timeout, size, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// readResource forwards a resources/read request. The URI goes to the
// server that lists it, or else to the server with the resource template
// that matches it best.
func (s *sandboxState) readResource(ctx context.Context, rt route, req *mcp.ReadResourceRequest) (mcp.Result, error) {
	p := req.Params
	if p == nil || !validURI(p.URI) {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "The resource URI is not valid."}
	}
	var ss *serverState
	for _, maxAge := range []time.Duration{callTTL, minRefresh} {
		v, err := s.view(ctx, rt, kindResources, maxAge)
		if err != nil {
			return nil, err
		}
		t, ok := v.lookup(p.URI)
		if !ok {
			tv, err := s.view(ctx, rt, kindTemplates, maxAge)
			if err != nil {
				return nil, err
			}
			t, ok = tv.matchTemplate(p.URI)
		}
		if ok {
			if ss = s.server(t.server); ss != nil {
				break
			}
		}
	}
	if ss == nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Resource not found."}
	}
	start := time.Now()
	timeout := s.callTimeout()
	up, err := s.upstream(ctx, ss)
	if err != nil {
		return nil, s.done(ss, "resources/read", "", start, timeout, 0, err)
	}
	cctx, cancel := context.WithTimeout(guestProgress(ctx, req), timeout)
	defer cancel()
	res, err := up.ReadResource(cctx, &mcp.ReadResourceParams{URI: p.URI})
	if err != nil {
		return nil, s.done(ss, "resources/read", "", start, timeout, 0, err)
	}
	out, err := cleanReadResult(res)
	if err != nil {
		return nil, s.done(ss, "resources/read", "", start, timeout, 0, err)
	}
	limit := s.b.settings().MCPMaxResult()
	size := jsonSize(out)
	if size > limit {
		err := &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: tooLarge(limit)}
		return nil, s.done(ss, "resources/read", "", start, timeout, 0, err)
	}
	if err := s.done(ss, "resources/read", "", start, timeout, size, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// list answers a list request of the kind k with one page of the view of
// the route. The first page reads the lists of the servers again.
func (s *sandboxState) list(ctx context.Context, rt route, k kind, cursor string) (mcp.Result, error) {
	maxAge := time.Duration(0)
	if cursor != "" {
		maxAge = viewTTL
	}
	v, err := s.view(ctx, rt, k, maxAge)
	if err != nil {
		return nil, err
	}
	items, next, ok := v.page(cursor)
	if !ok {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "The cursor is not valid. Ask for the list again with no cursor."}
	}
	switch k {
	case kindTools:
		return toolsResult(items, next), nil
	case kindPrompts:
		return promptsResult(items, next), nil
	case kindResources:
		return resourcesResult(items, next), nil
	default:
		return templatesResult(items, next), nil
	}
}

// ServerStatus is the state of one server in a sandbox.
type ServerStatus struct {
	// Name, Scope and Transport come from the definition.
	Name      string
	Scope     string
	Transport mcpdef.Transport
	State     State
	// Error is the last error, cleaned, or empty.
	Error string
	// Tools is the number of tools that agents can use, from the last
	// list.
	Tools int
	// LastCallAt is the time of the last call, get or read, or zero.
	LastCallAt time.Time
	// Warnings tell about the items that the broker left out, and about a
	// sandbox definition that hides the global definition with the same
	// name while it waits for approval or is disabled.
	Warnings []string
	// Last is the last known result of a server that has no connection now
	// (StateStopped), from an earlier Status with tools. Nil means that
	// there is none.
	Last *LastResult
}

// ToolInfo is a tool of a server in a sandbox.
type ToolInfo struct {
	// Server is "<scope>/<name>".
	Server string
	// Name is the name that the guest sees. For a blocked tool, it is the
	// name with the tool prefix.
	Name string
	// UpstreamName is the name of the tool on the server.
	UpstreamName string
	// Description is the cleaned description from the server.
	Description string
	// Allowed is false when the tool filter blocks the tool.
	Allowed bool
}

// SandboxStatus is the MCP state of a sandbox.
type SandboxStatus struct {
	// Servers are the servers of the sandbox, in the order of their
	// names. A definition for other agents is not in the list.
	Servers []ServerStatus
	// Tools are the tools of the served servers, when the caller asked
	// for them.
	Tools []ToolInfo
	// Warnings tell about the tools that the /mcp route left out.
	Warnings []string
}

// Status returns the MCP state of a sandbox. With tools, it reads the tool
// lists of the served servers when they are older than 30 s. A server
// that fails gets the state failed and its error.
//
// For a sandbox that has no state in the broker (for example a sandbox
// that is stopped), Status uses a new state and closes its upstreams
// before it returns, so that a status request does not keep a connection
// or a helper process open for that sandbox. The broker keeps the result of
// each server (LastResult) for the later status requests.
func (b *Broker) Status(ctx context.Context, sb Sandbox, tools bool) SandboxStatus {
	s, temp := b.statusState(sb)
	if s == nil {
		return SandboxStatus{}
	}
	if temp {
		defer func() { closeAll(s.retire()) }()
	}
	s.sync()
	var out SandboxStatus
	if tools {
		s.dropFailedView()
		v, err := s.view(ctx, route{}, kindTools, statusTTL)
		if err == nil {
			out.Warnings = slices.Clone(v.warnings)
			for _, it := range v.items {
				t := it.value.(*mcp.Tool)
				out.Tools = append(out.Tools, ToolInfo{
					Server:       s.serverKey(it.target.server),
					Name:         it.name,
					UpstreamName: it.target.key,
					Description:  cleanText(t.Description, MaxDescriptionSize),
					Allowed:      true,
				})
			}
		}
	}
	// A definition of the sandbox scope hides the global definition with
	// the same name, also when it waits for approval or is disabled.
	globals := map[string]bool{}
	for _, d := range b.opts.Definitions.Merged("") {
		if d.Scope == mcpdef.ScopeGlobal {
			globals[d.Name] = true
		}
	}
	if temp && tools {
		b.results.keep(s)
	}
	last := b.results.get(sb)
	s.mu.Lock()
	names := make([]string, 0, len(s.servers))
	for name := range s.servers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		ss := s.servers[name]
		def := ss.def
		if !forAgent(def, s.sb.Agent) {
			continue
		}
		st := ServerStatus{Name: def.Name, Scope: def.Scope, Transport: def.Transport, State: ss.state,
			Error: ss.err, LastCallAt: ss.lastCall}
		hides := def.Scope != mcpdef.ScopeGlobal && globals[def.Name]
		switch {
		case !def.Approved:
			st.State, st.Error = StateNeedsApproval, ""
			if hides {
				st.Warnings = append(st.Warnings, "This sandbox definition waits for approval and hides the global definition with the same name. The sandbox gets no server with this name until you approve this definition.")
			}
		case !def.Enabled:
			st.State, st.Error = StateDisabled, ""
			if hides {
				st.Warnings = append(st.Warnings, "This sandbox definition is disabled and hides the global definition with the same name. The sandbox gets no server with this name.")
			}
		}
		if ss.served && ss.state == StateStopped && ss.err == "" {
			st.Last = last.of(def)
		}
		if l := ss.lists[kindTools].l; l != nil && ss.served {
			st.Tools = l.allowed
			st.Warnings = l.warnings()
			if tools {
				for _, it := range l.items {
					if !it.allowed {
						out.Tools = append(out.Tools, ToolInfo{
							Server:       def.Key(),
							Name:         def.ToolPrefix + it.key,
							UpstreamName: it.key,
							Description:  cleanText(it.tool.Description, MaxDescriptionSize),
						})
					}
				}
			}
		}
		out.Servers = append(out.Servers, st)
	}
	s.mu.Unlock()
	return out
}

// statusState returns the state of a sandbox for Status, or nil after
// Close. temp is true when the broker had no state for the sandbox: the
// broker does not keep the new state, and the caller retires it.
func (b *Broker) statusState(sb Sandbox) (s *sandboxState, temp bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, false
	}
	if s := b.sandboxes[sb.Name]; s != nil && s.sb.ID == sb.ID {
		return s, false
	}
	s = newSandboxState(b, sb)
	s.temp = true
	return s, true
}

// serverKey returns "<scope>/<name>" of a server of the sandbox.
func (s *sandboxState) serverKey(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ss := s.servers[name]; ss != nil {
		return ss.def.Key()
	}
	return name
}

// progressKey is the context key of the progress function of a request.
type progressKey struct{}

// ProgressFunc returns the function that passes the progress of a call,
// a get or a read to the guest, or nil when the guest asked for no
// progress. An Upstream calls it for each progress notification of the
// server. The function drops notifications that come faster than 20 a
// second.
func ProgressFunc(ctx context.Context) func(progress, total float64, message string) {
	f, _ := ctx.Value(progressKey{}).(func(progress, total float64, message string))
	return f
}

// guestProgress returns ctx with a progress function when the guest
// request has a progress token.
func guestProgress(ctx context.Context, req mcp.Request) context.Context {
	params := req.GetParams()
	if params == nil {
		return ctx
	}
	token := params.GetMeta()["progressToken"]
	switch token.(type) {
	case string, float64, int64, json.Number:
	default:
		return ctx
	}
	session, ok := req.GetSession().(*mcp.ServerSession)
	if !ok {
		return ctx
	}
	var mu sync.Mutex
	var last time.Time
	f := func(progress, total float64, message string) {
		mu.Lock()
		now := time.Now()
		if now.Sub(last) < 50*time.Millisecond {
			mu.Unlock()
			return
		}
		last = now
		mu.Unlock()
		_ = session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: token,
			Progress:      progress,
			Total:         total,
			Message:       cleanText(message, maxProgressText),
		})
	}
	return context.WithValue(ctx, progressKey{}, f)
}

// SessionUpstream is an Upstream on a go-sdk client session. It connects
// at the first request with the transport that its connect function
// returns, and connects again after an error that is not an answer of
// the server.
//
// The context of the first connection decides the client. With no
// SessionHooks, the client offers no capabilities to the server (no
// roots, sampling or elicitation), and it returns a result that asks for
// input to the broker, which refuses it. With the SessionHooks of a guest
// session, the client offers the capabilities of the hooks, gives the
// requests of the server (also the input requests of a result) to the
// hooks, and passes the list-changed notifications of the server to them.
type SessionUpstream struct {
	connect func(ctx context.Context) (mcp.Transport, error)
	// client is the client of the sessions. The first connection can
	// replace it (clientFor); after that it does not change.
	client *mcp.Client
	// chosen tells that the first connection chose the client.
	chosen bool
	// unhook removes the function that the client registered with
	// SessionHooks.RootsChanged, or is nil.
	unhook func()
	// connSem is full while a request connects. A request that waits for
	// it stops when its context is done.
	connSem chan struct{}
	// closing is cancelled by Close. It stops a connection in progress, so
	// that Close does not wait for it.
	closing     context.Context
	stopClosing context.CancelFunc

	mu     sync.Mutex
	cs     *mcp.ClientSession
	closed bool

	next     atomic.Uint64
	progress sync.Map // token string -> progress function
}

// NewSessionUpstream returns a SessionUpstream. connect returns the
// transport of a new session, for example a StreamableClientTransport or
// an IOTransport.
func NewSessionUpstream(connect func(ctx context.Context) (mcp.Transport, error)) *SessionUpstream {
	u := &SessionUpstream{connect: connect, connSem: make(chan struct{}, 1)}
	u.closing, u.stopClosing = context.WithCancel(context.Background())
	u.client = mcp.NewClient(&mcp.Implementation{Name: "sandpit-mcp-gateway", Version: version.Version}, &mcp.ClientOptions{
		Capabilities:                &mcp.ClientCapabilities{},
		MultiRoundTrip:              &mcp.MultiRoundTripOptions{Disabled: true},
		ProgressNotificationHandler: u.onProgress,
	})
	return u
}

// errClosed is the error of a closed SessionUpstream.
var errClosed = errors.New("the connection to the MCP server is closed")

// current returns the client session, or nil when there is none, or
// errClosed after Close.
func (u *SessionUpstream) current() (*mcp.ClientSession, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return nil, errClosed
	}
	return u.cs, nil
}

// session returns the client session. It connects when there is none. One
// request connects at a time; the others wait for it, or stop when their
// context is done. Close stops a connection in progress.
func (u *SessionUpstream) session(ctx context.Context) (*mcp.ClientSession, error) {
	if cs, err := u.current(); cs != nil || err != nil {
		return cs, err
	}
	select {
	case u.connSem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-u.closing.Done():
		return nil, errClosed
	}
	defer func() { <-u.connSem }()
	if cs, err := u.current(); cs != nil || err != nil {
		return cs, err
	}
	client := u.clientFor(ctx)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(u.closing, cancel)
	defer stop()
	cs, err := u.dial(cctx, client)
	if err == nil {
		u.mu.Lock()
		if u.closed {
			u.mu.Unlock()
			_ = cs.Close()
			return nil, errClosed
		}
		u.cs = cs
		u.mu.Unlock()
		return cs, nil
	}
	if u.closing.Err() != nil {
		return nil, errClosed
	}
	return nil, err
}

// dial makes a transport and starts a session on it. It connects one more
// time when the transport tells that this can help (discoverTransport).
func (u *SessionUpstream) dial(ctx context.Context, client *mcp.Client) (*mcp.ClientSession, error) {
	for try := 0; ; try++ {
		t, err := u.connect(ctx)
		if err != nil {
			return nil, err
		}
		dt, _ := t.(*discoverTransport)
		var opts *mcp.ClientSessionOptions
		if dt != nil {
			opts = dt.sessionOptions()
		}
		cs, err := client.Connect(ctx, t, opts)
		if err == nil {
			return cs, nil
		}
		if dt == nil {
			return nil, waitFor(methodInitialize, err)
		}
		if !dt.again() || try > 0 || ctx.Err() != nil {
			return nil, dt.failed(err)
		}
	}
}

// clientFor returns the client of the upstream. At the first connection,
// it makes the client of the SessionHooks in ctx, when there are hooks.
// The caller holds connSem.
func (u *SessionUpstream) clientFor(ctx context.Context) *mcp.Client {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.chosen {
		return u.client
	}
	u.chosen = true
	h := SessionHooksFrom(ctx)
	if h == nil || u.closed {
		return u.client
	}
	caps := &mcp.ClientCapabilities{}
	if h.Capabilities != nil {
		caps = h.Capabilities
	}
	listChanged := func(kind string) {
		if h.ListChanged != nil {
			h.ListChanged(kind)
		}
	}
	opts := &mcp.ClientOptions{
		Capabilities:                caps,
		ProgressNotificationHandler: u.onProgress,
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			listChanged(changedTools)
		},
		PromptListChangedHandler: func(context.Context, *mcp.PromptListChangedRequest) {
			listChanged(changedPrompts)
		},
		ResourceListChangedHandler: func(context.Context, *mcp.ResourceListChangedRequest) {
			listChanged(changedResources)
		},
	}
	if h.ElicitationComplete != nil {
		opts.ElicitationCompleteHandler = func(ctx context.Context, req *mcp.ElicitationCompleteNotificationRequest) {
			if req != nil && req.Params != nil {
				h.ElicitationComplete(ctx, req.Params)
			}
		}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "sandpit-mcp-gateway", Version: version.Version}, opts)
	client.AddReceivingMiddleware(h.clientMiddleware())
	u.client = client
	if h.RootsChanged != nil && caps.RootsV2 != nil && caps.RootsV2.ListChanged {
		// The client sends notifications/roots/list_changed when its roots
		// change. The hooks answer roots/list, so the marker root never
		// goes to the server.
		u.unhook = h.RootsChanged(func() {
			client.AddRoots(&mcp.Root{URI: "sandpit:" + changedMarker})
		})
	}
	return client
}

// check drops the session after an error that is not an answer of the
// server, or after the connection closed. The next request then connects
// again. check returns err.
func (u *SessionUpstream) check(cs *mcp.ClientSession, err error) error {
	if err == nil {
		return nil
	}
	var werr *jsonrpc.Error
	answer := errors.As(err, &werr) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	if answer && !errors.Is(err, mcp.ErrConnectionClosed) {
		return err
	}
	u.mu.Lock()
	if u.cs == cs {
		u.cs = nil
	}
	u.mu.Unlock()
	_ = cs.Close()
	return err
}

// has tells if the server of the session has a feature, from its
// capabilities.
func has(cs *mcp.ClientSession, k kind) bool {
	r := cs.InitializeResult()
	if r == nil || r.Capabilities == nil {
		return true
	}
	switch k {
	case kindTools:
		return r.Capabilities.Tools != nil
	case kindPrompts:
		return r.Capabilities.Prompts != nil
	default:
		return r.Capabilities.Resources != nil
	}
}

// ListTools implements Upstream.
func (u *SessionUpstream) ListTools(ctx context.Context, cursor string) (*mcp.ListToolsResult, error) {
	cs, err := u.session(ctx)
	if err != nil {
		return nil, err
	}
	if !has(cs, kindTools) {
		return &mcp.ListToolsResult{}, nil
	}
	r, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
	return r, u.check(cs, err)
}

// ListPrompts implements Upstream.
func (u *SessionUpstream) ListPrompts(ctx context.Context, cursor string) (*mcp.ListPromptsResult, error) {
	cs, err := u.session(ctx)
	if err != nil {
		return nil, err
	}
	if !has(cs, kindPrompts) {
		return &mcp.ListPromptsResult{}, nil
	}
	r, err := cs.ListPrompts(ctx, &mcp.ListPromptsParams{Cursor: cursor})
	return r, u.check(cs, err)
}

// ListResources implements Upstream.
func (u *SessionUpstream) ListResources(ctx context.Context, cursor string) (*mcp.ListResourcesResult, error) {
	cs, err := u.session(ctx)
	if err != nil {
		return nil, err
	}
	if !has(cs, kindResources) {
		return &mcp.ListResourcesResult{}, nil
	}
	r, err := cs.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
	return r, u.check(cs, err)
}

// ListResourceTemplates implements Upstream.
func (u *SessionUpstream) ListResourceTemplates(ctx context.Context, cursor string) (*mcp.ListResourceTemplatesResult, error) {
	cs, err := u.session(ctx)
	if err != nil {
		return nil, err
	}
	if !has(cs, kindTemplates) {
		return &mcp.ListResourceTemplatesResult{}, nil
	}
	r, err := cs.ListResourceTemplates(ctx, &mcp.ListResourceTemplatesParams{Cursor: cursor})
	return r, u.check(cs, err)
}

// CallTool implements Upstream.
func (u *SessionUpstream) CallTool(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	cs, err := u.session(ctx)
	if err != nil {
		return nil, err
	}
	p := *params
	p.Meta = nil
	if done := u.withProgress(ctx, &p); done != nil {
		defer done()
	}
	r, err := cs.CallTool(ctx, &p)
	return r, u.check(cs, err)
}

// GetPrompt implements Upstream.
func (u *SessionUpstream) GetPrompt(ctx context.Context, params *mcp.GetPromptParams) (*mcp.GetPromptResult, error) {
	cs, err := u.session(ctx)
	if err != nil {
		return nil, err
	}
	p := *params
	p.Meta = nil
	if done := u.withProgress(ctx, &p); done != nil {
		defer done()
	}
	r, err := cs.GetPrompt(ctx, &p)
	return r, u.check(cs, err)
}

// ReadResource implements Upstream.
func (u *SessionUpstream) ReadResource(ctx context.Context, params *mcp.ReadResourceParams) (*mcp.ReadResourceResult, error) {
	cs, err := u.session(ctx)
	if err != nil {
		return nil, err
	}
	p := *params
	p.Meta = nil
	if done := u.withProgress(ctx, &p); done != nil {
		defer done()
	}
	r, err := cs.ReadResource(ctx, &p)
	return r, u.check(cs, err)
}

// progressParams are the params that take a progress token.
type progressParams interface {
	SetProgressToken(any)
}

// withProgress gives the request a progress token of its own when the
// guest asked for progress. The returned function forgets the token.
func (u *SessionUpstream) withProgress(ctx context.Context, p progressParams) func() {
	f := ProgressFunc(ctx)
	if f == nil {
		return nil
	}
	token := "sandpit-" + strconv.FormatUint(u.next.Add(1), 10)
	p.SetProgressToken(token)
	u.progress.Store(token, f)
	return func() { u.progress.Delete(token) }
}

// onProgress passes a progress notification of the server to the guest
// request with the same token.
func (u *SessionUpstream) onProgress(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
	if req == nil || req.Params == nil {
		return
	}
	token, ok := req.Params.ProgressToken.(string)
	if !ok {
		return
	}
	if f, ok := u.progress.Load(token); ok {
		f.(func(progress, total float64, message string))(req.Params.Progress, req.Params.Total, req.Params.Message)
	}
}

// Close implements Upstream. It stops a connection in progress and does
// not wait for it.
func (u *SessionUpstream) Close() error {
	u.mu.Lock()
	cs := u.cs
	u.cs = nil
	u.closed = true
	unhook := u.unhook
	u.unhook = nil
	u.mu.Unlock()
	u.stopClosing()
	if unhook != nil {
		unhook()
	}
	if cs != nil {
		return cs.Close()
	}
	return nil
}
