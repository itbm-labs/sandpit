package mcpgw

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//lint:file-ignore SA1019 The gateway passes the roots and the sampling of MCP on while the go-sdk has them.

// Guest sessions.
//
// A guest client that starts with the initialize handshake gets a
// session: the answer has an Mcp-Session-Id header, and the client sends
// the ID with each later request. A session has an MCP server of its own
// on the guest side, and one upstream session for each server that it
// uses (Options.Connect makes it, with SessionHooks). Through the session,
// the gateway does these things:
//
//   - It passes the list-changed notifications of the servers to the
//     guest: notifications/tools/list_changed, prompts/list_changed and
//     resources/list_changed.
//   - It asks the guest for its roots when a server asks for them, and it
//     tells the servers when the roots of the guest change.
//   - It passes the sampling and elicitation requests of a server to the
//     guest, when the definition of the server lists them in forward (see
//     forward.go).
//
// A sandbox has at most MaxGuestSessions sessions. When a new session
// needs a place, the broker closes a session whose client never used its
// ID. When it cannot close one, the client gets no session: the stateless
// MCP server of the route answers it, so the client still works, but
// with no notifications and no requests of the servers. A session ends
// when the guest deletes it, after SessionIdleTimeout with no request,
// and when the sandbox stops. A request with an unknown session ID gets
// 404, so that the client starts a new session.
//
// A stdio server gets one process for each session that uses it, in the
// same helper sandbox, at most MaxStdioSessions. On the route of that
// server, a further new session gets 503. On /mcp, a further session uses
// the process of the requests with no session for that server.
//
// A request with no session ID goes to the stateless MCP server of the
// route. So a guest client of an old protocol version, or a client that
// does not send the session ID, still works without a session.
//
// A client of protocol version 2026-07-28 or later asks with
// server/discover first. The handler of the sessions answers it, and it
// offers only the versions of the initialize handshake. The client then
// starts a session with initialize.

// Limits of the guest sessions.
const (
	// MaxGuestSessions is the largest number of guest sessions of a
	// sandbox.
	MaxGuestSessions = 16
	// SessionIdleTimeout is the time with no request after which the
	// broker closes a guest session.
	SessionIdleTimeout = 30 * time.Minute
	// MaxStdioSessions is the largest number of guest sessions that use one
	// stdio server of a sandbox. Each of them has a process of its own.
	MaxStdioSessions = 4
)

const (
	// sessionHeader is the HTTP header of the session ID.
	sessionHeader = "Mcp-Session-Id"
	// sessionIDLen is the length of a session ID: 16 random bytes in
	// lower-case hex.
	sessionIDLen = 32
	// unusedGrace is the age after which the broker can close a session
	// whose client never used its ID, to make a place for a new session.
	unusedGrace = 2 * time.Second
	// notifyGap is the shortest time between two notifications of the
	// same kind to one guest session.
	notifyGap = time.Second
)

// Kinds of the change notifications of a guest session.
const (
	changedTools     = "tools"
	changedPrompts   = "prompts"
	changedResources = "resources"
	changedRoots     = "roots"
)

// Errors of the guest sessions.
var (
	// errSessionEnded is the error of a request whose guest session
	// ended.
	errSessionEnded = errors.New("the MCP session ended")
)

// unknownSession is the text of the answer to a request with an unknown
// session ID.
const unknownSession = "The MCP session is not known. Start a new session with initialize."

// newSessionID returns a new random session ID.
func newSessionID() (string, error) {
	var b [sessionIDLen / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// parseSessionID checks the value of an Mcp-Session-Id header. A valid ID
// has sessionIDLen lower-case hex digits.
func parseSessionID(s string) (string, bool) {
	if len(s) != sessionIDLen {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return s, true
}

// startsSession tells if a request body starts a session: it is one
// JSON-RPC request (not a batch) for initialize or server/discover.
func startsSession(body []byte) bool {
	var m struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
	}
	if len(body) == 0 || json.Unmarshal(body, &m) != nil {
		return false
	}
	id := bytes.TrimSpace(m.ID)
	if m.JSONRPC != "2.0" || len(id) == 0 || bytes.Equal(id, []byte("null")) {
		return false
	}
	return m.Method == "initialize" || m.Method == "server/discover"
}

// sessionKind tells how the handler serves a request.
type sessionKind int

const (
	// noSession: the stateless handler serves the request.
	noSession sessionKind = iota
	// knownID: the request has a valid session ID.
	knownID
	// badID: the session ID is not valid. The answer is 404.
	badID
	// manyIDs: the request has more than one session ID. The answer is
	// 400.
	manyIDs
	// startSession: the request starts a session.
	startSession
)

// classifyRequest decides how the handler serves a request, from its
// HTTP method, the values of its Mcp-Session-Id header and its body. body
// is nil when the handler did not read the body. It returns the session
// ID for knownID.
func classifyRequest(method string, ids []string, body []byte) (sessionKind, string) {
	switch {
	case len(ids) > 1:
		return manyIDs, ""
	case len(ids) == 1:
		id, ok := parseSessionID(ids[0])
		if !ok {
			return badID, ""
		}
		return knownID, id
	case method == http.MethodPost && startsSession(body):
		return startSession, ""
	}
	return noSession, ""
}

// peekBody reads the body of a request, at most MaxRequestBody bytes, and
// puts it back. It returns an HTTP status when it cannot read the body.
func peekBody(r *http.Request) ([]byte, int) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, 0
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBody+1))
	if err != nil {
		return nil, http.StatusBadRequest
	}
	if len(data) > MaxRequestBody {
		return nil, http.StatusRequestEntityTooLarge
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return data, 0
}

// guestKey is the context key of the guest session of a request.
type guestKey struct{}

// guestFrom returns the guest session of a request, or nil.
func guestFrom(ctx context.Context) *guestSession {
	gs, _ := ctx.Value(guestKey{}).(*guestSession)
	return gs
}

// listKey names a listing of a server in a guest session.
type listKey struct {
	server string
	kind   kind
}

// sessionUp is the upstream of one server in a guest session.
type sessionUp struct {
	// sem is full while a request makes the upstream.
	sem chan struct{}
	// up is the upstream, or nil.
	up Upstream
	// slot tells that the upstream counts for MaxStdioSessions.
	slot bool
}

// guestCall is a guest request to a server that is in progress.
type guestCall struct {
	ctx context.Context
}

// guestSession is a session of a guest client.
type guestSession struct {
	s       *sandboxState
	id      string
	rt      route
	srv     *mcp.Server
	created time.Time
	fwd     *forwardState
	// ctx ends when the session ends.
	ctx    context.Context
	cancel context.CancelFunc
	// hits counts the requests with the session ID.
	hits atomic.Int64

	// closed, ups, lists and views are guarded by the lock of the
	// sandbox state.
	closed bool
	ups    map[*serverState]*sessionUp
	lists  map[listKey]cachedListing
	views  map[viewKey]cachedView

	mu       sync.Mutex
	ss       *mcp.ServerSession
	calls    map[string][]*guestCall
	notified map[string]time.Time
	pending  map[string]bool
	roots    map[uint64]func()
	nextRoot uint64
}

// newSessionHandler returns the go-sdk handler of the guest sessions of
// a sandbox.
func (s *sandboxState) newSessionHandler() *mcp.StreamableHTTPHandler {
	return mcp.NewStreamableHTTPHandler(s.sessionServer, &mcp.StreamableHTTPOptions{
		MaxRequestBodyBytes:        MaxRequestBody,
		DisableLocalhostProtection: true,
		SessionTimeout:             s.b.sessionIdle(),
	})
}

// sessionServer returns the MCP server of a new guest session. The
// handler of the sessions calls it only for a request that starts a
// session; serveSession puts the session in the context.
func (s *sandboxState) sessionServer(r *http.Request) *mcp.Server {
	if gs := guestFrom(r.Context()); gs != nil {
		return gs.srv
	}
	return nil
}

// serveSession serves a request that belongs to a guest session, or that
// starts one. It returns false for a request with no session, which the
// stateless handler serves.
func (s *sandboxState) serveSession(w http.ResponseWriter, r *http.Request, rt route) bool {
	ids := r.Header.Values(sessionHeader)
	var body []byte
	if len(ids) == 0 && r.Method == http.MethodPost {
		var status int
		if body, status = peekBody(r); status != 0 {
			msg := "The MCP gateway cannot read the request body."
			if status == http.StatusRequestEntityTooLarge {
				msg = fmt.Sprintf("The request body is larger than the limit of the MCP gateway (%d bytes).", MaxRequestBody)
			}
			http.Error(w, msg, status)
			return true
		}
	}
	kind, id := classifyRequest(r.Method, ids, body)
	switch kind {
	case manyIDs:
		http.Error(w, "The request has more than one Mcp-Session-Id header.", http.StatusBadRequest)
	case badID:
		http.Error(w, unknownSession, http.StatusNotFound)
	case knownID:
		gs := s.lookupGuest(id, rt)
		if gs == nil {
			http.Error(w, unknownSession, http.StatusNotFound)
			return true
		}
		gs.hits.Add(1)
		s.sessions.ServeHTTP(w, r)
	case startSession:
		gs, status, msg := s.newGuestSession(rt)
		switch {
		case gs != nil:
			s.sessions.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), guestKey{}, gs)))
			s.startedSession(gs)
		case status == 0:
			// The sandbox has no place for a new session. The stateless
			// handler serves the request, so that the client still works
			// without a session.
			return false
		default:
			http.Error(w, msg, status)
		}
	default:
		return false
	}
	return true
}

// lookupGuest returns the open guest session with the ID on the route, or
// nil.
func (s *sandboxState) lookupGuest(id string, rt route) *guestSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	gs := s.guests[id]
	if gs == nil || gs.closed || gs.rt != rt {
		return nil
	}
	return gs
}

// newGuestSession makes a guest session on a route and takes a place for
// it. When it makes no session, it returns an HTTP status and a message
// for the answer, or the status 0 when the sandbox has MaxGuestSessions
// sessions that it cannot close: the request then gets no session.
func (s *sandboxState) newGuestSession(rt route) (*guestSession, int, string) {
	id, err := newSessionID()
	if err != nil {
		return nil, http.StatusInternalServerError, "The MCP gateway cannot make a session ID."
	}
	gs := &guestSession{
		s: s, id: id, rt: rt, created: time.Now(), fwd: newForwardState(),
		ups:      map[*serverState]*sessionUp{},
		lists:    map[listKey]cachedListing{},
		views:    map[viewKey]cachedView{},
		calls:    map[string][]*guestCall{},
		notified: map[string]time.Time{},
		pending:  map[string]bool{},
		roots:    map[uint64]func(){},
	}
	gs.ctx, gs.cancel = context.WithCancel(context.Background())
	gs.srv = gs.newServer()
	limit := s.b.maxSessions()
	s.mu.Lock()
	switch {
	case s.gone:
		s.mu.Unlock()
		gs.cancel()
		return nil, http.StatusServiceUnavailable, "The MCP gateway is stopping."
	case rt.server != "" && s.stdioFullLocked(rt.server):
		s.mu.Unlock()
		gs.cancel()
		return nil, http.StatusServiceUnavailable, fmt.Sprintf(
			"The MCP server %s has %d sessions in this sandbox, the most that the MCP gateway allows. Close a session and try again.",
			rt.server, MaxStdioSessions)
	}
	var victim *guestSession
	var closers []Upstream
	if len(s.guests) >= limit {
		victim = s.unusedGuestLocked(time.Now())
		if victim == nil {
			s.mu.Unlock()
			gs.cancel()
			return nil, 0, ""
		}
		closers = s.dropGuestLocked(victim)
	}
	s.guests[id] = gs
	s.mu.Unlock()
	if victim != nil {
		closeAll(closers)
		go victim.closeSession()
	}
	return gs, 0, ""
}

// unusedGuestLocked returns the oldest guest session whose client never
// used its ID, and that is older than the grace time, or nil. The caller
// holds the lock of the sandbox state.
func (s *sandboxState) unusedGuestLocked(now time.Time) *guestSession {
	grace := s.b.sessionGrace()
	var out *guestSession
	for _, gs := range s.guests {
		if gs.hits.Load() != 0 || now.Sub(gs.created) < grace {
			continue
		}
		if out == nil || gs.created.Before(out.created) {
			out = gs
		}
	}
	return out
}

// startedSession watches a guest session after the request that started
// it. A request that made no session (for example server/discover, or an
// initialize that failed) frees the place at once. When the broker closed
// the guest session during that request (the sandbox stopped, or the
// broker took its place), the go-sdk session closes too.
func (s *sandboxState) startedSession(gs *guestSession) {
	ss := gs.session()
	if ss == nil {
		s.endSession(gs)
		return
	}
	s.mu.Lock()
	closed := gs.closed
	s.mu.Unlock()
	if closed {
		go gs.closeSession()
	}
	go func() {
		_ = ss.Wait()
		s.endSession(gs)
	}()
}

// endSession frees the place of a guest session and closes its
// upstreams.
func (s *sandboxState) endSession(gs *guestSession) {
	s.mu.Lock()
	closers := s.dropGuestLocked(gs)
	s.mu.Unlock()
	closeAll(closers)
}

// dropGuestLocked marks a guest session as closed, frees its place and
// returns its upstreams, for Close. The caller holds the lock of the
// sandbox state.
func (s *sandboxState) dropGuestLocked(gs *guestSession) []Upstream {
	if gs.closed {
		return nil
	}
	gs.closed = true
	gs.cancel()
	if s.guests[gs.id] == gs {
		delete(s.guests, gs.id)
	}
	var ups []Upstream
	for _, e := range gs.ups {
		if e.up != nil {
			ups = append(ups, e.up)
		}
	}
	gs.ups = map[*serverState]*sessionUp{}
	gs.lists = map[listKey]cachedListing{}
	gs.views = map[viewKey]cachedView{}
	return ups
}

// takeGuestsLocked drops all guest sessions of the sandbox. It returns
// the sessions and their upstreams. The caller holds the lock of the
// sandbox state.
func (s *sandboxState) takeGuestsLocked() ([]*guestSession, []Upstream) {
	var guests []*guestSession
	var ups []Upstream
	for _, gs := range s.guests {
		guests = append(guests, gs)
		ups = append(ups, s.dropGuestLocked(gs)...)
	}
	return guests, ups
}

// syncGuestsLocked closes the upstreams of the guest sessions whose
// definition changed or that the broker no longer serves, and drops the
// caches of the sessions. The caller holds the lock of the sandbox state.
func (s *sandboxState) syncGuestsLocked() []Upstream {
	var closers []Upstream
	for _, gs := range s.guests {
		for ss, e := range gs.ups {
			if ss.closed || !ss.served {
				if e.up != nil {
					closers = append(closers, e.up)
				}
				delete(gs.ups, ss)
			}
		}
		gs.lists = map[listKey]cachedListing{}
		gs.views = map[viewKey]cachedView{}
	}
	return closers
}

// stdioSessionsLocked returns the number of guest sessions that have a
// process of the stdio server name. The caller holds the lock of the
// sandbox state.
func (s *sandboxState) stdioSessionsLocked(name string) int {
	n := 0
	for _, gs := range s.guests {
		for ss, e := range gs.ups {
			if e.slot && ss.def.Name == name {
				n++
			}
		}
	}
	return n
}

// stdioFullLocked tells if the served stdio server name has
// MaxStdioSessions sessions. The caller holds the lock of the sandbox
// state.
func (s *sandboxState) stdioFullLocked(name string) bool {
	ss := s.servers[name]
	return ss != nil && ss.served && ss.def.Transport == mcpdef.TransportStdio &&
		s.stdioSessionsLocked(name) >= MaxStdioSessions
}

// newServer returns the MCP server of the guest session. It has the
// middleware of the route, and it can send list-changed notifications.
func (gs *guestSession) newServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "sandpit-mcp-gateway", Version: version.Version}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{ListChanged: true},
			Prompts:   &mcp.PromptCapabilities{ListChanged: true},
			Resources: &mcp.ResourceCapabilities{ListChanged: true},
		},
		GetSessionID: func() string { return gs.id },
		RootsListChangedHandler: func(context.Context, *mcp.RootsListChangedRequest) {
			gs.notify(changedRoots)
		},
	})
	routeMW := gs.s.middleware(gs.rt)
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		h := routeMW(next)
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if ss, ok := req.GetSession().(*mcp.ServerSession); ok {
				gs.setSession(ss)
			}
			return h(context.WithValue(ctx, guestKey{}, gs), method, req)
		}
	})
	return srv
}

// setSession keeps the go-sdk session of the guest session.
func (gs *guestSession) setSession(ss *mcp.ServerSession) {
	gs.mu.Lock()
	if gs.ss == nil {
		gs.ss = ss
	}
	gs.mu.Unlock()
}

// session returns the go-sdk session of the guest session, or nil before
// the first request.
func (gs *guestSession) session() *mcp.ServerSession {
	gs.mu.Lock()
	ss := gs.ss
	gs.mu.Unlock()
	if ss != nil {
		return ss
	}
	for ss := range gs.srv.Sessions() {
		gs.setSession(ss)
		return ss
	}
	return nil
}

// closeSession closes the go-sdk session of the guest session. It can
// wait for the guest requests in progress, so the broker calls it with
// no lock held.
func (gs *guestSession) closeSession() {
	if ss := gs.session(); ss != nil {
		_ = ss.Close()
	}
}

// guestCaps returns the capabilities of the guest client, or nil before
// initialize.
func (gs *guestSession) guestCaps() *mcp.ClientCapabilities {
	ss := gs.session()
	if ss == nil {
		return nil
	}
	p := ss.InitializeParams()
	if p == nil {
		return nil
	}
	return p.Capabilities
}

// upstream returns the upstream of a server in the guest session. It
// makes the upstream when the session has none, with the hooks of the
// session in the context of Options.Connect. When a stdio server has
// MaxStdioSessions sessions, it returns the upstream of the requests with
// no session (sharedUpstream).
func (gs *guestSession) upstream(ctx context.Context, ss *serverState) (Upstream, error) {
	s := gs.s
	s.mu.Lock()
	if err := gs.usableLocked(ss); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	e := gs.ups[ss]
	if e == nil {
		e = &sessionUp{sem: make(chan struct{}, 1)}
		gs.ups[ss] = e
	}
	up := e.up
	s.mu.Unlock()
	if up != nil {
		return up, nil
	}
	select {
	case e.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-e.sem }()
	s.mu.Lock()
	if err := gs.usableLocked(ss); err != nil || gs.ups[ss] != e {
		s.mu.Unlock()
		if err == nil {
			err = errGone
		}
		return nil, err
	}
	if e.up != nil {
		up := e.up
		s.mu.Unlock()
		return up, nil
	}
	def := ss.def.Clone()
	if def.Transport == mcpdef.TransportStdio && !e.slot {
		if s.stdioSessionsLocked(def.Name) >= MaxStdioSessions {
			s.mu.Unlock()
			// The server has a process for MaxStdioSessions sessions. This
			// session uses the process of the requests with no session, with
			// no notifications and no requests of the server to the guest.
			// A later request takes a process of its own when a place is
			// free.
			return s.sharedUpstream(ctx, ss)
		}
		e.slot = true
	}
	s.mu.Unlock()

	uctx, ucancel := context.WithCancel(gs.ctx)
	hooks := gs.hooks(def, uctx)
	inner, err := s.connectUpstream(WithSessionHooks(ctx, hooks), def)
	if err != nil {
		ucancel()
		s.mu.Lock()
		if e.up == nil {
			e.slot = false
		}
		s.mu.Unlock()
		return nil, err
	}
	hu := &hookedUpstream{inner: inner, hooks: hooks, gs: gs, server: def.Name, cancel: ucancel}
	s.mu.Lock()
	if err := gs.usableLocked(ss); err != nil || gs.ups[ss] != e {
		s.mu.Unlock()
		_ = hu.Close()
		if err == nil {
			err = errGone
		}
		return nil, err
	}
	e.up = hu
	s.mu.Unlock()
	return hu, nil
}

// usableLocked returns an error when the guest session ended, or when the
// broker no longer serves the server. The caller holds the lock of the
// sandbox state.
func (gs *guestSession) usableLocked(ss *serverState) error {
	if gs.closed {
		return errSessionEnded
	}
	if ss.closed || !ss.served {
		return errGone
	}
	return nil
}

// beginCall records a guest request to a server that is in progress. The
// requests of the server to the guest go on the stream of that request.
// The returned function ends the record.
func (gs *guestSession) beginCall(ctx context.Context, server string) func() {
	c := &guestCall{ctx: ctx}
	gs.mu.Lock()
	gs.calls[server] = append(gs.calls[server], c)
	gs.mu.Unlock()
	return func() {
		gs.mu.Lock()
		defer gs.mu.Unlock()
		list := gs.calls[server]
		if i := slices.Index(list, c); i >= 0 {
			list = slices.Delete(list, i, i+1)
		}
		if len(list) == 0 {
			delete(gs.calls, server)
		} else {
			gs.calls[server] = list
		}
	}
}

// callContext returns the context of the newest guest request to a
// server that is in progress, or nil.
func (gs *guestSession) callContext(server string) context.Context {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	list := gs.calls[server]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].ctx.Err() == nil {
			return list[i].ctx
		}
	}
	return nil
}

// serverListChanged handles a list-changed notification of a server:
// it drops the lists of the session for that kind and tells the guest.
// what is "tools", "prompts" or "resources".
func (gs *guestSession) serverListChanged(server, what string) {
	var kinds []kind
	switch what {
	case changedTools:
		kinds = []kind{kindTools}
	case changedPrompts:
		kinds = []kind{kindPrompts}
	case changedResources:
		kinds = []kind{kindResources, kindTemplates}
	default:
		return
	}
	s := gs.s
	s.mu.Lock()
	if gs.closed {
		s.mu.Unlock()
		return
	}
	for _, k := range kinds {
		delete(gs.lists, listKey{server: server, kind: k})
		for key := range gs.views {
			if key.kind == k {
				delete(gs.views, key)
			}
		}
	}
	s.mu.Unlock()
	gs.notify(what)
}

// notify sends a change notification of the kind what to the guest, or
// to the servers for changedRoots. It sends at most one notification of
// each kind in notifyGap; a later change waits for the end of the gap,
// and changes in the gap give one notification.
func (gs *guestSession) notify(what string) {
	gs.mu.Lock()
	if gs.pending[what] {
		gs.mu.Unlock()
		return
	}
	wait := time.Until(gs.notified[what].Add(notifyGap))
	if wait <= 0 {
		gs.notified[what] = time.Now()
		gs.mu.Unlock()
		gs.send(what)
		return
	}
	gs.pending[what] = true
	gs.mu.Unlock()
	time.AfterFunc(wait, func() {
		gs.mu.Lock()
		gs.pending[what] = false
		gs.notified[what] = time.Now()
		gs.mu.Unlock()
		gs.send(what)
	})
}

// send sends a change notification of the kind what.
//
// The go-sdk sends list-changed notifications to a session of the
// initialize handshake only when an item of the server changes. So the
// broker adds a marker item to the MCP server of the session. The guest
// never sees it: the middleware of the route answers each list and each
// request of tools, prompts and resources.
func (gs *guestSession) send(what string) {
	if gs.ctx.Err() != nil {
		return
	}
	switch what {
	case changedTools:
		gs.srv.AddTool(&mcp.Tool{Name: changedMarker, InputSchema: map[string]any{"type": "object"}}, markerTool)
	case changedPrompts:
		gs.srv.AddPrompt(&mcp.Prompt{Name: changedMarker}, markerPrompt)
	case changedResources:
		gs.srv.AddResource(&mcp.Resource{Name: changedMarker, URI: "sandpit:" + changedMarker}, markerResource)
	case changedRoots:
		gs.mu.Lock()
		fs := slices.Collect(maps.Values(gs.roots))
		gs.mu.Unlock()
		for _, f := range fs {
			go f()
		}
	}
}

// changedMarker is the name of the marker items of send.
const changedMarker = "sandpit-list-changed"

// errMarker is the answer of a marker item. The guest cannot reach it.
var errMarker = errors.New("the MCP gateway does not serve this item")

func markerTool(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return nil, errMarker
}

func markerPrompt(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	return nil, errMarker
}

func markerResource(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	return nil, errMarker
}

// subscribeRoots is SessionHooks.RootsChanged: it registers f, which
// notify calls when the roots of the guest change.
func (gs *guestSession) subscribeRoots(f func()) func() {
	gs.mu.Lock()
	id := gs.nextRoot
	gs.nextRoot++
	gs.roots[id] = f
	gs.mu.Unlock()
	return func() {
		gs.mu.Lock()
		delete(gs.roots, id)
		gs.mu.Unlock()
	}
}

// hookedUpstream is the upstream of a server in a guest session. It puts
// the hooks of the session in the context of each request, and it records
// the calls, gets and reads in progress for sendToGuest.
type hookedUpstream struct {
	inner  Upstream
	hooks  *SessionHooks
	gs     *guestSession
	server string
	// cancel stops the requests of the server to the guest.
	cancel context.CancelFunc
}

// Unwrap returns the upstream that Options.Connect made.
func (u *hookedUpstream) Unwrap() Upstream { return u.inner }

// with returns ctx with the hooks.
func (u *hookedUpstream) with(ctx context.Context) context.Context {
	return WithSessionHooks(ctx, u.hooks)
}

// call returns ctx with the hooks, and records the request in progress.
func (u *hookedUpstream) call(ctx context.Context) (context.Context, func()) {
	ctx = u.with(ctx)
	return ctx, u.gs.beginCall(ctx, u.server)
}

// ListTools implements Upstream.
func (u *hookedUpstream) ListTools(ctx context.Context, cursor string) (*mcp.ListToolsResult, error) {
	return u.inner.ListTools(u.with(ctx), cursor)
}

// CallTool implements Upstream.
func (u *hookedUpstream) CallTool(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	ctx, done := u.call(ctx)
	defer done()
	return u.inner.CallTool(ctx, params)
}

// ListPrompts implements Upstream.
func (u *hookedUpstream) ListPrompts(ctx context.Context, cursor string) (*mcp.ListPromptsResult, error) {
	return u.inner.ListPrompts(u.with(ctx), cursor)
}

// GetPrompt implements Upstream.
func (u *hookedUpstream) GetPrompt(ctx context.Context, params *mcp.GetPromptParams) (*mcp.GetPromptResult, error) {
	ctx, done := u.call(ctx)
	defer done()
	return u.inner.GetPrompt(ctx, params)
}

// ListResources implements Upstream.
func (u *hookedUpstream) ListResources(ctx context.Context, cursor string) (*mcp.ListResourcesResult, error) {
	return u.inner.ListResources(u.with(ctx), cursor)
}

// ListResourceTemplates implements Upstream.
func (u *hookedUpstream) ListResourceTemplates(ctx context.Context, cursor string) (*mcp.ListResourceTemplatesResult, error) {
	return u.inner.ListResourceTemplates(u.with(ctx), cursor)
}

// ReadResource implements Upstream.
func (u *hookedUpstream) ReadResource(ctx context.Context, params *mcp.ReadResourceParams) (*mcp.ReadResourceResult, error) {
	ctx, done := u.call(ctx)
	defer done()
	return u.inner.ReadResource(ctx, params)
}

// Close implements Upstream. It stops the requests of the server to the
// guest first, so that the close does not wait for the guest.
func (u *hookedUpstream) Close() error {
	u.cancel()
	return u.inner.Close()
}
