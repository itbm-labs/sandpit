package mcpgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//lint:file-ignore SA1019 The gateway passes the roots and the sampling of MCP on while the go-sdk has them.

// Requests from a server to the guest.
//
// In a guest session (see session.go), a server can send requests to the
// client: roots/list, sampling/createMessage and elicitation/create. The
// upstream session of the server gives them to the broker through
// SessionHooks. The broker does these things:
//
//   - It answers roots/list with the roots of the guest client. The paths
//     go to the server as they are.
//   - It passes sampling/createMessage and elicitation/create to the guest
//     only when the approved definition of the server lists them in
//     forward, and the guest client has the feature. Otherwise the server
//     gets a method-not-found error.
//   - It writes a Call record for each sampling and elicitation request,
//     with the method, the server and the decision. The record never holds
//     the body.
//   - It passes at most MaxForwardsPerMinute sampling and elicitation
//     requests for each guest session.
//
// A sampling request goes to the guest with no includeContext and no
// _meta, so that the guest client adds no context of other servers.

// Limits of the requests from a server to the guest.
const (
	// MaxForwardsPerMinute is the largest number of sampling and
	// elicitation requests that the broker passes to one guest session in
	// one minute.
	MaxForwardsPerMinute = 10
	// MaxForwardSize is the largest request from a server to the guest, in
	// bytes of JSON.
	MaxForwardSize = 1 << 20
	// maxForwardsInFlight is the largest number of sampling and
	// elicitation requests that wait for the guest in one session.
	maxForwardsInFlight = 4
	// minorPerMinute limits the roots/list requests and the elicitation
	// notifications of the servers for one guest session, in one minute.
	minorPerMinute = 60
	// maxRoots is the largest number of roots that a server gets.
	maxRoots = 256
)

// Methods of the requests from a server to the client.
const (
	methodListRoots     = "roots/list"
	methodCreateMessage = "sampling/createMessage"
	methodElicit        = "elicitation/create"
)

// SessionHooks connect the upstream session of a server to a guest
// session. The broker puts them in the context of each request to such an
// upstream (SessionHooksFrom), and in the context of Options.Connect. An
// Upstream that keeps a session of its own, such as SessionUpstream, reads
// them at its first connection. It offers Capabilities to the server, and
// passes the requests and the notifications of the server to the hooks.
// An Upstream without hooks keeps the behaviour of a request with no
// guest session.
type SessionHooks struct {
	// Capabilities are the client capabilities that the upstream offers to
	// the server: roots when the guest client has roots, sampling and
	// elicitation when the definition lists them in forward and the guest
	// client has them.
	Capabilities *mcp.ClientCapabilities
	// ListRoots answers a roots/list request of the server.
	ListRoots func(ctx context.Context) (*mcp.ListRootsResult, error)
	// CreateMessage answers a sampling/createMessage request of the
	// server.
	CreateMessage func(ctx context.Context, p *mcp.CreateMessageWithToolsParams) (*mcp.CreateMessageWithToolsResult, error)
	// Elicit answers an elicitation/create request of the server.
	Elicit func(ctx context.Context, p *mcp.ElicitParams) (*mcp.ElicitResult, error)
	// ElicitationComplete gets a notifications/elicitation/complete of the
	// server.
	ElicitationComplete func(ctx context.Context, p *mcp.ElicitationCompleteParams)
	// ListChanged gets a list-changed notification of the server. kind is
	// "tools", "prompts" or "resources".
	ListChanged func(kind string)
	// RootsChanged registers f. The broker calls f when the roots of the
	// guest change; the upstream then sends notifications/roots/list_changed
	// to the server. The returned function removes f.
	RootsChanged func(f func()) (remove func())
}

// sessionHooksKey is the context key of the SessionHooks.
type sessionHooksKey struct{}

// WithSessionHooks returns ctx with the hooks of a guest session.
func WithSessionHooks(ctx context.Context, h *SessionHooks) context.Context {
	return context.WithValue(ctx, sessionHooksKey{}, h)
}

// SessionHooksFrom returns the hooks of the guest session of a request, or
// nil for a request with no guest session.
func SessionHooksFrom(ctx context.Context) *SessionHooks {
	h, _ := ctx.Value(sessionHooksKey{}).(*SessionHooks)
	return h
}

// Errors of the requests from a server to the guest. They go to the
// server.
var (
	errNotForwarded = &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound,
		Message: "The MCP gateway does not pass this request to the client."}
	errForwardBusy = &jsonrpc.Error{Code: CodeBusy,
		Message: "The MCP gateway got too many requests for the client. Try again later."}
	errForwardTooLarge = &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams,
		Message: "The request is larger than the limit of the MCP gateway."}
	errForwardInvalid = &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams,
		Message: "The request has no valid parameters."}
	errForwardNoClient = &jsonrpc.Error{Code: CodeUnavailable,
		Message: "The client cannot take the request now."}
	errForwardTimeout = &jsonrpc.Error{Code: CodeUnavailable,
		Message: "The client did not answer in time."}
)

// clientMiddleware returns the receiving middleware of the client of an
// upstream session. It gives the requests of the server to the hooks.
func (h *SessionHooks) clientMiddleware() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch r := req.(type) {
			case *mcp.ListRootsRequest:
				if h.ListRoots == nil {
					return nil, errNotForwarded
				}
				res, err := h.ListRoots(ctx)
				if err != nil {
					return nil, err
				}
				return res, nil
			case *mcp.CreateMessageWithToolsRequest:
				if h.CreateMessage == nil {
					return nil, errNotForwarded
				}
				res, err := h.CreateMessage(ctx, r.Params)
				if err != nil {
					return nil, err
				}
				return res, nil
			case *mcp.ElicitRequest:
				if h.Elicit == nil {
					return nil, errNotForwarded
				}
				res, err := h.Elicit(ctx, r.Params)
				if err != nil {
					return nil, err
				}
				return res, nil
			}
			return next(ctx, method, req)
		}
	}
}

// redactHooks returns ctx with a copy of its SessionHooks that removes
// the secret values from each request of the server, before the broker
// gets the request. redactor gives the redaction for one request. A ctx
// with no hooks stays as it is.
func redactHooks(ctx context.Context, redactor func() func(string) string) context.Context {
	h := SessionHooksFrom(ctx)
	if h == nil || redactor == nil {
		return ctx
	}
	return WithSessionHooks(ctx, h.redacted(redactor))
}

// redacted returns a copy of the hooks that removes the secret values
// from each request of the server, before the broker gets the request.
func (h *SessionHooks) redacted(redactor func() func(string) string) *SessionHooks {
	out := *h
	if create := h.CreateMessage; create != nil {
		out.CreateMessage = func(ctx context.Context, p *mcp.CreateMessageWithToolsParams) (*mcp.CreateMessageWithToolsResult, error) {
			q, err := redactParams(p, redactor())
			if err != nil {
				return nil, forwardParamsError(err)
			}
			return create(ctx, q)
		}
	}
	if elicit := h.Elicit; elicit != nil {
		out.Elicit = func(ctx context.Context, p *mcp.ElicitParams) (*mcp.ElicitResult, error) {
			q, err := redactParams(p, redactor())
			if err != nil {
				return nil, forwardParamsError(err)
			}
			return elicit(ctx, q)
		}
	}
	if complete := h.ElicitationComplete; complete != nil {
		out.ElicitationComplete = func(ctx context.Context, p *mcp.ElicitationCompleteParams) {
			if q, err := redactParams(p, redactor()); err == nil {
				complete(ctx, q)
			}
		}
	}
	return &out
}

// forwardParamsError returns the error for the server when the broker
// cannot read the params of its request.
func forwardParamsError(err error) error {
	// errors.Is compares the codes of JSON-RPC errors, and the two errors
	// have the same code.
	if err == errForwardTooLarge {
		return errForwardTooLarge
	}
	return errForwardInvalid
}

// redactParams returns a copy of the params p in which redact changed
// each string and each object key. A request larger than MaxForwardSize
// gives an error.
func redactParams[T any](p *T, redact func(string) string) (*T, error) {
	if p == nil {
		return nil, errForwardInvalid
	}
	if redact == nil {
		return p, checkForward(p)
	}
	data, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxForwardSize {
		return nil, errForwardTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	data, err = json.Marshal(redactValue(v, redact))
	if err != nil {
		return nil, err
	}
	out := new(T)
	if err := json.Unmarshal(data, out); err != nil {
		return nil, err
	}
	return out, nil
}

// redactValue applies redact to each string and each object key of a
// decoded JSON value.
func redactValue(v any, redact func(string) string) any {
	switch x := v.(type) {
	case string:
		return redact(x)
	case []any:
		for i := range x {
			x[i] = redactValue(x[i], redact)
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[redact(k)] = redactValue(val, redact)
		}
		return out
	}
	return v
}

// rateWindow allows at most max events in each window.
type rateWindow struct {
	max    int
	window time.Duration
	times  []time.Time
}

// allow records an event at now and tells if the window allows it.
func (w *rateWindow) allow(now time.Time) bool {
	keep := w.times[:0]
	for _, t := range w.times {
		if now.Sub(t) < w.window {
			keep = append(keep, t)
		}
	}
	w.times = keep
	if len(w.times) >= w.max {
		return false
	}
	w.times = append(w.times, now)
	return true
}

// forwardState is the state of the requests from the servers in one guest
// session. It has its own lock, so that a request does not wait for the
// lock of the sandbox.
type forwardState struct {
	mu       sync.Mutex
	forwards rateWindow
	minor    rateWindow
	inFlight int
}

// newForwardState returns the state of a new guest session.
func newForwardState() *forwardState {
	return &forwardState{
		forwards: rateWindow{max: MaxForwardsPerMinute, window: time.Minute},
		minor:    rateWindow{max: minorPerMinute, window: time.Minute},
	}
}

// enter takes a place for one sampling or elicitation request. It returns
// errForwardBusy when the session has too many requests.
func (f *forwardState) enter() (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inFlight >= maxForwardsInFlight || !f.forwards.allow(time.Now()) {
		return nil, errForwardBusy
	}
	f.inFlight++
	return func() {
		f.mu.Lock()
		f.inFlight--
		f.mu.Unlock()
	}, nil
}

// allowMinor tells if the session can take one more roots/list request or
// elicitation notification.
func (f *forwardState) allowMinor() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.minor.allow(time.Now())
}

// upstreamCaps returns the client capabilities that the upstream of def
// offers to the server, from the capabilities of the guest client.
func upstreamCaps(guest *mcp.ClientCapabilities, def mcpdef.Server) *mcp.ClientCapabilities {
	out := &mcp.ClientCapabilities{}
	if guest == nil {
		return out
	}
	if guest.RootsV2 != nil {
		out.RootsV2 = &mcp.RootCapabilities{ListChanged: guest.RootsV2.ListChanged}
	}
	if def.AllowsForward(mcpdef.ForwardSampling) && guest.Sampling != nil {
		// The broker sends no includeContext, so the upstream does not
		// offer Context.
		out.Sampling = &mcp.SamplingCapabilities{}
		if guest.Sampling.Tools != nil {
			out.Sampling.Tools = &mcp.SamplingToolsCapabilities{}
		}
	}
	if def.AllowsForward(mcpdef.ForwardElicitation) && guest.Elicitation != nil {
		out.Elicitation = &mcp.ElicitationCapabilities{}
		if guest.Elicitation.Form != nil {
			out.Elicitation.Form = &mcp.FormElicitationCapabilities{}
		}
		if guest.Elicitation.URL != nil {
			out.Elicitation.URL = &mcp.URLElicitationCapabilities{}
		}
	}
	return out
}

// hooks returns the hooks of the upstream session of the server def in a
// guest session. uctx ends when the upstream closes.
func (gs *guestSession) hooks(def mcpdef.Server, uctx context.Context) *SessionHooks {
	name := def.Name
	return &SessionHooks{
		Capabilities: upstreamCaps(gs.guestCaps(), def),
		ListRoots: func(ctx context.Context) (*mcp.ListRootsResult, error) {
			return gs.listRoots(ctx, uctx, name)
		},
		CreateMessage: func(ctx context.Context, p *mcp.CreateMessageWithToolsParams) (*mcp.CreateMessageWithToolsResult, error) {
			return forwardTo(gs, ctx, uctx, def, mcpdef.ForwardSampling, methodCreateMessage,
				func() error { return checkForward(p) },
				func(fctx context.Context, ss *mcp.ServerSession) (*mcp.CreateMessageWithToolsResult, error) {
					q := *p
					q.Meta = nil
					q.IncludeContext = ""
					res, err := ss.CreateMessageWithTools(fctx, &q)
					if res != nil {
						res.Meta = nil
					}
					return res, err
				})
		},
		Elicit: func(ctx context.Context, p *mcp.ElicitParams) (*mcp.ElicitResult, error) {
			return forwardTo(gs, ctx, uctx, def, mcpdef.ForwardElicitation, methodElicit,
				func() error { return checkForward(p) },
				func(fctx context.Context, ss *mcp.ServerSession) (*mcp.ElicitResult, error) {
					q := *p
					q.Meta = nil
					res, err := ss.Elicit(fctx, &q)
					if res != nil {
						res.Meta = nil
					}
					return res, err
				})
		},
		ElicitationComplete: func(ctx context.Context, p *mcp.ElicitationCompleteParams) {
			gs.elicitationComplete(ctx, uctx, def, p)
		},
		ListChanged:  func(kind string) { gs.serverListChanged(name, kind) },
		RootsChanged: gs.subscribeRoots,
	}
}

// checkForward checks the params of a request of a server: they must be
// there, and they must not be larger than MaxForwardSize.
func checkForward[T any](p *T) error {
	if p == nil {
		return errForwardInvalid
	}
	data, err := json.Marshal(p)
	if err != nil {
		return errForwardInvalid
	}
	if len(data) > MaxForwardSize {
		return errForwardTooLarge
	}
	return nil
}

// allowForward tells if the guest session passes a request of the kind
// (mcpdef.ForwardSampling or mcpdef.ForwardElicitation) from the server
// def to the guest. The definition must still be the served definition,
// it must list the kind in forward, and the guest client must have the
// feature.
func (gs *guestSession) allowForward(def mcpdef.Server, kind string) bool {
	if !def.AllowsForward(kind) {
		return false
	}
	cur, ok := gs.s.currentDef(def.Name)
	if !ok || cur.Key() != def.Key() || !cur.SameSpec(def) {
		return false
	}
	caps := gs.guestCaps()
	if caps == nil {
		return false
	}
	switch kind {
	case mcpdef.ForwardSampling:
		return caps.Sampling != nil
	case mcpdef.ForwardElicitation:
		return caps.Elicitation != nil
	}
	return false
}

// forwardTo passes a sampling or elicitation request of the server def to
// the guest, and writes its Call record. check checks the params. send
// sends the request to the guest session.
func forwardTo[R any](gs *guestSession, ctx, uctx context.Context, def mcpdef.Server, kind, method string,
	check func() error, send func(context.Context, *mcp.ServerSession) (*R, error)) (*R, error) {
	start := time.Now()
	c := Call{Server: def, Method: method, Rule: def.RuleID()}
	if !gs.allowForward(def, kind) {
		c.Status = jsonrpc.CodeMethodNotFound
		gs.s.record(c)
		return nil, errNotForwarded
	}
	release, err := gs.fwd.enter()
	if err == nil {
		if err = check(); err != nil {
			release()
		}
	}
	if err != nil {
		c.Status = errorCode(err)
		gs.s.record(c)
		return nil, err
	}
	defer release()
	c.Allowed = true
	ss := gs.session()
	if ss == nil {
		c.Status = CodeUnavailable
		gs.s.record(c)
		return nil, errForwardNoClient
	}
	res, err := sendToGuest(gs, ctx, uctx, def.Name, gs.s.forwardTimeout(def), func(fctx context.Context) (*R, error) {
		return send(fctx, ss)
	})
	c.Duration = time.Since(start)
	if err != nil {
		c.Status = errorCode(err)
		gs.s.record(c)
		return nil, err
	}
	c.Bytes = jsonSize(res)
	gs.s.record(c)
	return res, nil
}

// errRejected matches the go-sdk errors with codeRejected (errors.Is
// compares the codes of JSON-RPC errors). The go-sdk gives such an error
// for a message to the guest that the transport refused, for example a
// message for a stream that closed.
var errRejected = &jsonrpc.Error{Code: codeRejected}

// forwardError turns an error of a request to the guest into the error
// for the server. It keeps the code of an error answer of the guest, with
// its message cleaned, and gives fixed texts for the other errors.
func forwardError(ctx context.Context, err error) error {
	var werr *jsonrpc.Error
	switch {
	case errors.Is(err, errRejected):
		return errForwardNoClient
	case errors.As(err, &werr):
		msg := cleanText(werr.Message, maxErrorText)
		if msg == "" {
			msg = "The client answered with an error."
		}
		return &jsonrpc.Error{Code: werr.Code, Message: msg}
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return errForwardTimeout
	}
	return errForwardNoClient
}

// listRoots answers a roots/list request of a server with the roots of
// the guest client. A server gets the roots as the guest gives them, but
// with no _meta, and at most maxRoots of them.
func (gs *guestSession) listRoots(ctx, uctx context.Context, server string) (*mcp.ListRootsResult, error) {
	caps := gs.guestCaps()
	if caps == nil || caps.RootsV2 == nil {
		return nil, errNotForwarded
	}
	if !gs.fwd.allowMinor() {
		return nil, errForwardBusy
	}
	ss := gs.session()
	if ss == nil {
		return nil, errForwardNoClient
	}
	res, err := sendToGuest(gs, ctx, uctx, server, gs.s.callTimeout(), func(fctx context.Context) (*mcp.ListRootsResult, error) {
		return ss.ListRoots(fctx, nil)
	})
	if err != nil {
		return nil, err
	}
	out := &mcp.ListRootsResult{Roots: []*mcp.Root{}}
	if res == nil {
		return out, nil
	}
	for _, r := range res.Roots {
		if len(out.Roots) == maxRoots {
			break
		}
		if r == nil || r.URI == "" || len(r.URI) > MaxURISize || len(r.Name) > MaxTitleSize {
			continue
		}
		out.Roots = append(out.Roots, &mcp.Root{URI: r.URI, Name: r.Name})
	}
	return out, nil
}

// elicitationComplete passes a notifications/elicitation/complete of the
// server def to the guest, when the guest session passes elicitation
// requests of the server.
func (gs *guestSession) elicitationComplete(ctx, uctx context.Context, def mcpdef.Server, p *mcp.ElicitationCompleteParams) {
	if p == nil || p.ElicitationID == "" || len(p.ElicitationID) > MaxNameLength ||
		!gs.allowForward(def, mcpdef.ForwardElicitation) || !gs.fwd.allowMinor() {
		return
	}
	ss := gs.session()
	if ss == nil {
		return
	}
	q := &mcp.ElicitationCompleteParams{ElicitationID: p.ElicitationID}
	_, _ = sendToGuest(gs, ctx, uctx, def.Name, gs.s.callTimeout(), func(fctx context.Context) (struct{}, error) {
		return struct{}{}, ss.NotifyElicitationComplete(fctx, q)
	})
}

// sendToGuest sends a request or a notification of a server to the
// guest with send, with the time limit timeout. When a guest request to
// the server is in progress, the message goes on the stream of that guest
// request. Otherwise it goes on the stream of the session (the GET
// stream). When the guest request ended just before the send, the go-sdk
// refuses the message, and sendToGuest sends it again on the stream of
// the session. sendToGuest returns the error for the server
// (forwardError).
func sendToGuest[R any](gs *guestSession, ctx, uctx context.Context, server string, timeout time.Duration, send func(context.Context) (R, error)) (R, error) {
	base := gs.callContext(server)
	first := base
	if first == nil {
		first = context.Background()
	}
	res, err := sendOn(first, ctx, uctx, timeout, send)
	if errors.Is(err, errRejected) && base != nil && gs.callContext(server) != base {
		res, err = sendOn(context.Background(), ctx, uctx, timeout, send)
	}
	if err != nil {
		if errors.Is(err, errRejected) {
			err = errForwardNoClient
		}
		var zero R
		return zero, err
	}
	return res, nil
}

// sendOn runs send with a context that has the values of base. The
// context ends with base, with ctx (the request of the server), with uctx
// (the upstream) and after timeout. An error is the error for the server,
// but an error of the go-sdk that refused the message stays as it is, so
// that sendToGuest can see it.
func sendOn[R any](base, ctx, uctx context.Context, timeout time.Duration, send func(context.Context) (R, error)) (R, error) {
	fctx, cancel := context.WithTimeout(base, timeout)
	defer cancel()
	stop1 := context.AfterFunc(ctx, cancel)
	defer stop1()
	stop2 := context.AfterFunc(uctx, cancel)
	defer stop2()
	res, err := send(fctx)
	if err != nil && !errors.Is(err, errRejected) {
		err = forwardError(fctx, err)
	}
	return res, err
}

// forwardTimeout returns the time limit of a sampling or elicitation
// request of the server def to the guest: the timeout of the server when
// it is longer than mcp.call_timeout, because the user can take time to
// answer. The guest request that is in progress keeps its own limit.
func (s *sandboxState) forwardTimeout(def mcpdef.Server) time.Duration {
	return max(s.callTimeout(), def.Timeout)
}

// currentDef returns the definition of a server of the sandbox, as the
// store has it now, and tells if the broker serves it. It does not change
// the state of the sandbox, so that a request of an upstream can use it.
func (s *sandboxState) currentDef(name string) (mcpdef.Server, bool) {
	for _, d := range s.b.opts.Definitions.Merged(s.sb.Name) {
		if d.Name == name {
			return d, served(d, s.sb.Agent)
		}
	}
	return mcpdef.Server{}, false
}
