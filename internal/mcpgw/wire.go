package mcpgw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The MCP gateway of the daemon.
//
// Service joins the parts of the MCP gateway: the server definitions
// (package mcpdef), the Broker and its Auditor, the upstreams of the
// remote servers and the upstreams of the stdio servers. The daemon makes
// one Service. The gateway of the sandboxes gets it as its MCPHandler
// (gateway.Gateway.SetMCP), and the API uses its other methods.
//
// A remote server gets the requests of a sandbox through the transport of
// the gateway of that sandbox (ServiceOptions.Transport), so the network
// policy of the sandbox applies, and each connection gets an audit record.
// When no rule decides about the host of an approved definition, the
// transport allows it with the rule mcp:<scope>/<name>. A stdio server
// runs in a helper sandbox (sandbox.Manager.EnsureHelper and
// StartHelperProcess), never on the host.
//
// The Service follows the sandbox.state events. When a sandbox stops, it
// closes the upstreams of the sandbox and drops the state of the sandbox
// in the Broker and the Auditor. When a sandbox goes, it also removes the
// definitions of the scope of the sandbox, as the policy removes the rules
// of the scope. A check every minute does the same for a sandbox whose
// event was lost.
//
// Each change of the state of a server in a sandbox gives an mcp.server
// event. No log line, event, error or record has a request or result
// body, a token, a header value or the MCP token of a sandbox.

// Times and sizes of the Service.
const (
	// sweepInterval is the interval of the check of the sandboxes that the
	// Service serves.
	sweepInterval = time.Minute
	// statusToolsTimeout limits a status request that reads the tool
	// lists of the servers.
	statusToolsTimeout = 30 * time.Second
	// stateEventBuffer is the buffer of the subscription to the
	// sandbox.state events.
	stateEventBuffer = 4096
	// maxNetworkText limits the text of a network error of a remote
	// server.
	maxNetworkText = 300
	// helperRemoveTimeout limits the remove of the helper sandboxes of a
	// definition that goes.
	helperRemoveTimeout = 30 * time.Second
)

// Values of AuthState, as McpServer.auth_state in the API.
const (
	// AuthNone is a definition with no authentication.
	AuthNone = "none"
	// AuthSecret is a definition whose auth.secret exists.
	AuthSecret = "secret"
	// AuthMissing is a definition whose auth.secret does not exist.
	AuthMissing = "missing"
	// AuthOAuth is a definition with an OAuth login that works.
	AuthOAuth = "oauth"
	// AuthLoginNeeded is a definition with auth.oauth and no login.
	AuthLoginNeeded = "login_needed"
	// AuthLoginExpired is a definition whose OAuth tokens do not work any
	// more.
	AuthLoginExpired = "login_expired"
)

// Sandboxes is the part of the sandbox manager that the Service uses.
// *sandbox.Manager satisfies it.
type Sandboxes interface {
	Lookup(key string) (*sandbox.Sandbox, error)
	List(ctx context.Context, f sandbox.ListFilter) []*sandbox.Sandbox
	Remove(ctx context.Context, key string, force bool) (*sandbox.Operation, error)
	PullTemplate(ctx context.Context, ref string) (*sandbox.Operation, error)
	EnsureHelper(ctx context.Context, parent string, srv mcpdef.Server) (string, error)
	StartHelperProcess(ctx context.Context, helper string, argv []string, env map[string]string) (*sandbox.HelperProcess, error)
	HelperName(parent, server string) string
}

var _ Sandboxes = (*sandbox.Manager)(nil)

// OAuthStates gives the state of the OAuth login of a server. The OAuth
// login of the gateway (OAuthTokens) can implement it. Without it, a
// definition with auth.oauth has the auth state AuthLoginNeeded.
type OAuthStates interface {
	// LoginState returns AuthOAuth, AuthLoginNeeded or AuthLoginExpired.
	LoginState(srv mcpdef.Server) string
}

// OAuthLogins removes the OAuth login of a server. The OAuth login of the
// gateway (OAuthTokens) can implement it. When a definition with
// auth.oauth goes, Service.Remove calls it, so that no token of a removed
// server stays.
type OAuthLogins interface {
	// RemoveLogin removes the tokens and the client registration of the
	// server. A server with no login is not an error. The text of the
	// error must hold no token and no code.
	RemoveLogin(ctx context.Context, srv mcpdef.Server) error
}

// FileError is the error when the file of the server definitions cannot be
// read or written, or has an error. The definition in the request can be
// valid: correct or remove the file, then try again. The text of Err holds
// no value of a header, a variable or a command argument.
type FileError struct {
	// Path is the path of the file.
	Path string
	// Err is the error of the file. It wraps mcpdef.ErrInvalid when the
	// content of the file is not valid.
	Err error
}

// Error returns the error with the path of the file. Most errors of the
// file already name the file, so the path is not added a second time.
func (e *FileError) Error() string {
	msg := e.Err.Error()
	if e.Path != "" && strings.Contains(msg, e.Path) {
		return msg
	}
	return "the MCP server file " + e.Path + ": " + msg
}

// Unwrap returns the error of the file.
func (e *FileError) Unwrap() error { return e.Err }

// ServiceOptions configure a Service.
type ServiceOptions struct {
	// Definitions holds the server definitions. It must not be nil.
	Definitions *mcpdef.Store
	// Sandboxes is the sandbox manager. It must not be nil.
	Sandboxes Sandboxes
	// Transport returns the transport of the requests of a sandbox to a
	// remote server: Gateway.UpstreamTransport with audit.PathMCP. It
	// must not add credentials. Nil, or a nil transport, fails the remote
	// servers.
	Transport func(sb *gateway.Sandbox, implicit gateway.ImplicitAllow) http.RoundTripper
	// Forget drops the state of a removed sandbox in the gateway
	// (Gateway.Forget). The Service calls it after it closed the
	// upstreams of the sandbox, because the last audit records of their
	// connections make that state again. Nil does nothing.
	Forget func(sandboxID string)
	// Secrets is the secret store of the host.
	Secrets secrets.Store
	// Injector checks the requests to remote servers with the credential
	// bindings of the sandbox, and redacts the texts of the stdio servers
	// and the audit records. It must be the injector of the gateway.
	Injector *credentials.Injector
	// OAuth gives the OAuth tokens of the servers with auth.oauth. With
	// nil, such a server needs a login.
	OAuth OAuthTokens
	// Settings returns the current settings. Nil means the defaults.
	Settings func() config.Settings
	// Audit gets the audit records of the calls. Nil drops them.
	Audit AuditWriter
	// Bus gets the mcp.server events and the alerts, and gives the
	// sandbox.state events. Nil means no events: then the Service does
	// not see the stops of the sandboxes, and only the check every minute
	// drops the state of a sandbox that stopped.
	Bus *events.Bus
	// Changed is called after a change of a definition of the scope: "global"
	// or a sandbox name. It must not block. Nil does nothing.
	Changed func(scope string)
	// Logger gets the log lines of the Service. Nil means no log.
	Logger *slog.Logger
	// UserAgent tells if name is an agent of the user (package agentdef),
	// for the agent list of a server. Nil means that the user has none.
	UserAgent func(name string) bool
}

// Service is the MCP gateway of the daemon. Its methods are safe for
// concurrent use.
type Service struct {
	opts   ServiceOptions
	defs   *mcpdef.Store
	broker *Broker
	audit  *Auditor
	log    *slog.Logger

	// startProcess starts a process in a helper sandbox. Tests replace
	// it.
	startProcess func(ctx context.Context, helper string, argv []string, env map[string]string) (StdioProcess, error)

	// handshakes remembers how the sessions with the stdio servers start.
	handshakes handshakes

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	sub    *events.Subscription

	mu sync.Mutex
	// served holds the ID of each sandbox (by name) that the gateway
	// served.
	served map[string]string
	closed bool
}

var _ gateway.MCPHandler = (*Service)(nil)

// NewService returns a Service. It starts the work that follows the
// sandbox events. Call Close when the daemon stops.
func NewService(opts ServiceOptions) (*Service, error) {
	if opts.Definitions == nil {
		return nil, errors.New("mcpgw: the MCP gateway needs the server definitions")
	}
	if opts.Sandboxes == nil {
		return nil, errors.New("mcpgw: the MCP gateway needs the sandbox manager")
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Service{opts: opts, defs: opts.Definitions, log: log, served: map[string]string{}, done: make(chan struct{})}
	s.startProcess = s.startHelperProcess
	ao := AuditOptions{
		Log:        opts.Audit,
		Logger:     log,
		HelperName: opts.Sandboxes.HelperName,
		Redact:     s.redactSandbox,
	}
	if opts.Bus != nil {
		// Only a real bus: a nil *events.Bus in the interface would not
		// be nil.
		ao.Alerts = opts.Bus
	}
	s.audit = NewAuditor(ao)
	b, err := New(Options{
		Definitions: opts.Definitions,
		Connect:     s.connect,
		Settings:    opts.Settings,
		Record:      s.audit.Record,
		OnState:     s.onState,
		Logger:      log,
	})
	if err != nil {
		return nil, err
	}
	s.broker = b
	s.ctx, s.cancel = context.WithCancel(context.Background())
	if opts.Bus != nil {
		s.sub = opts.Bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeSandboxState}}, stateEventBuffer)
	}
	go s.watch(sweepInterval)
	return s, nil
}

// Close stops the work of the Service and closes all upstreams. After
// Close, the handlers answer 503.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	<-s.done
	if s.sub != nil {
		s.sub.Close()
	}
	return s.broker.Close()
}

// FlushRecords writes the records, and sends the alerts, that the Service only
// counted until now because of the limits of a sandbox. Call it after Close,
// when the connections of the sandboxes ended.
func (s *Service) FlushRecords() { s.audit.Flush() }

// Handler implements gateway.MCPHandler. It returns the handler of the
// broker for the sandbox, or nil (a deny) for a sandbox with no MCP
// gateway or no MCP token.
func (s *Service) Handler(sb *gateway.Sandbox) http.Handler {
	if sb == nil || sb.NoMCP || sb.MCPToken == "" || sb.ID == "" || sb.Name == "" {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.served[sb.Name] = sb.ID
	s.mu.Unlock()
	return s.broker.Handler(Sandbox{ID: sb.ID, Name: sb.Name, Agent: sb.Agent, Token: sb.MCPToken})
}

// ---- Definitions ----

// List returns the definitions of a scope, or of all scopes when scope is
// "". With a sandbox name, it returns the definitions that the sandbox can
// use, in all states (mcpdef.Store.Merged), and only those of scope when
// scope is set. The error wraps mcpdef.ErrInvalid for a scope or a sandbox
// name that is not valid.
func (s *Service) List(scope, sandboxName string) ([]mcpdef.Server, error) {
	if scope != "" {
		norm, err := mcpdef.NormaliseScope(scope)
		if err != nil {
			return nil, err
		}
		scope = norm
	}
	if sandboxName == "" {
		return s.defs.List(scope), nil
	}
	name, err := mcpdef.NormaliseScope(sandboxName)
	if err != nil {
		return nil, &mcpdef.FieldError{Field: "sandbox", Msg: strings.TrimPrefix(err.Error(), "scope: ")}
	}
	if name == mcpdef.ScopeGlobal {
		return nil, &mcpdef.FieldError{Field: "sandbox", Msg: "give the name of a sandbox, not global"}
	}
	var out []mcpdef.Server
	for _, srv := range s.defs.Merged(name) {
		if scope == "" || srv.Scope == scope {
			out = append(out, srv)
		}
	}
	return out, nil
}

// Get returns one definition. The error wraps mcpdef.ErrNotFound when it
// does not exist.
func (s *Service) Get(scope, name string) (mcpdef.Server, error) {
	return s.defs.Get(scope, name)
}

// Put adds or replaces a definition (mcpdef.Store.Put). It also checks
// that each agent of the definition exists and that the image is a
// template reference. When the image of a stdio server is new, Put starts
// a pull of the image in the background, so that the first start of a
// helper sandbox is fast.
//
// An error of the definition wraps mcpdef.ErrInvalid, and a full scope or
// file wraps mcpdef.ErrLimit. An error of the file is a *FileError.
func (s *Service) Put(srv mcpdef.Server) (mcpdef.Server, error) {
	if err := mcpdef.ValidateNew(srv); err != nil {
		return mcpdef.Server{}, err
	}
	if err := s.checkNames(srv); err != nil {
		return mcpdef.Server{}, err
	}
	var oldImage string
	if old, err := s.defs.Get(srv.Scope, srv.Name); err == nil && old.Transport == mcpdef.TransportStdio {
		oldImage = old.Image
	}
	out, err := s.defs.Put(srv)
	if err != nil {
		return mcpdef.Server{}, s.fileError(err)
	}
	s.log.Info("MCP server definition saved", "definition", out)
	s.changed(out.Scope)
	if out.Transport == mcpdef.TransportStdio && out.Image != "" && out.Image != oldImage {
		s.pull(out)
	}
	return out, nil
}

// changed calls ServiceOptions.Changed.
func (s *Service) changed(scope string) {
	if s.opts.Changed != nil {
		s.opts.Changed(scope)
	}
}

// Serves tells if the gateway has a server that an agent in a sandbox can
// use: a definition that is approved and enabled.
func (s *Service) Serves(sandboxName, agent string) bool {
	return len(s.defs.ForSandbox(sandboxName, agent)) > 0
}

// checkNames checks the names that mcpdef checks only for their syntax:
// each agent must be an agent of Sandpit or of the user, and the image must
// be a template reference.
func (s *Service) checkNames(srv mcpdef.Server) error {
	for _, a := range srv.Agents {
		if _, ok := agents.Lookup(a); !ok && (s.opts.UserAgent == nil || !s.opts.UserAgent(a)) {
			return &mcpdef.FieldError{Field: "agents",
				Msg: fmt.Sprintf("the agent %s is not known: use the name of an agent, for example claude or codex (sandpit agent ls shows them)", strconv.Quote(cleanText(a, 64)))}
		}
	}
	if srv.Image != "" {
		if _, err := templates.NormaliseRef(srv.Image); err != nil {
			return &mcpdef.FieldError{Field: "image",
				Msg: "use a template reference: an image reference, oci-layout:/path[:tag] or docker-archive:/path.tar"}
		}
	}
	return nil
}

// pull starts the pull of the image of a stdio server. The pull is an
// operation of the sandbox manager.
func (s *Service) pull(srv mcpdef.Server) {
	op, err := s.opts.Sandboxes.PullTemplate(s.ctx, srv.Image)
	if err != nil {
		s.log.Warn("the pull of the image of an MCP server did not start", "server", srv.Key(),
			"error", cleanText(err.Error(), maxErrorText))
		return
	}
	if op != nil {
		s.log.Info("pulling the image of an MCP server", "server", srv.Key(), "operation", op.ID)
	}
}

// fileError returns err, or a *FileError for an error of the file. Call
// it only for an error of a change of the Store after the check of the
// request: then only a full scope or file (mcpdef.ErrLimit) and a
// definition that does not exist (mcpdef.ErrNotFound) are not errors of
// the file.
func (s *Service) fileError(err error) error {
	if err == nil || errors.Is(err, mcpdef.ErrLimit) || errors.Is(err, mcpdef.ErrNotFound) {
		return err
	}
	var fe *FileError
	if errors.As(err, &fe) {
		return err
	}
	return &FileError{Path: s.defs.Path(), Err: err}
}

// checkKey checks the scope and the name of a request. It reads the copy
// in memory, so a definition that is not there now is not an error.
func (s *Service) checkKey(scope, name string) error {
	if _, err := s.defs.Get(scope, name); err != nil && !errors.Is(err, mcpdef.ErrNotFound) {
		return err
	}
	return nil
}

// Approve approves a definition. The error wraps mcpdef.ErrNotFound when
// it does not exist, and mcpdef.ErrInvalid when the scope or the name is
// not valid. An error of the file is a *FileError.
func (s *Service) Approve(scope, name string) (mcpdef.Server, error) {
	if err := s.checkKey(scope, name); err != nil {
		return mcpdef.Server{}, err
	}
	out, err := s.defs.Approve(scope, name)
	if err != nil {
		return mcpdef.Server{}, s.fileError(err)
	}
	s.log.Info("MCP server definition approved", "definition", out)
	s.changed(out.Scope)
	return out, nil
}

// Remove removes a definition. It also removes the helper sandboxes of the
// server and its OAuth login. The error wraps mcpdef.ErrNotFound when the
// definition does not exist, and mcpdef.ErrInvalid when the scope or the
// name is not valid. An error of the file is a *FileError.
func (s *Service) Remove(ctx context.Context, scope, name string) (mcpdef.Server, error) {
	if err := s.checkKey(scope, name); err != nil {
		return mcpdef.Server{}, err
	}
	old, err := s.defs.Remove(scope, name)
	if err != nil {
		return mcpdef.Server{}, s.fileError(err)
	}
	s.log.Info("MCP server definition removed", "definition", old)
	s.changed(old.Scope)
	s.removeHelpers(ctx, old.Key())
	s.removeLogin(ctx, old)
	return old, nil
}

// removeLogin removes the OAuth login of a removed definition, when the
// OAuth login of the gateway can do that (OAuthLogins).
func (s *Service) removeLogin(ctx context.Context, srv mcpdef.Server) {
	if !srv.Auth.OAuth {
		return
	}
	l, ok := s.opts.OAuth.(OAuthLogins)
	if !ok || l == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperRemoveTimeout)
	defer cancel()
	if err := l.RemoveLogin(ctx, srv.Clone()); err != nil {
		s.log.Warn("cannot remove the OAuth login of a removed MCP server", "server", srv.Key(),
			"error", cleanText(err.Error(), maxErrorText))
	}
}

// removeHelpers removes the helper sandboxes of a server, of all parents.
// The removes are operations of the sandbox manager. A helper that does
// not go now goes with its parent.
func (s *Service) removeHelpers(ctx context.Context, key string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperRemoveTimeout)
	defer cancel()
	list := s.opts.Sandboxes.List(ctx, sandbox.ListFilter{Labels: map[string]string{sandbox.LabelMCPServer: key}})
	for _, sb := range list {
		if sb == nil || sb.Helper == nil || sb.Helper.Server != key {
			continue
		}
		if _, err := s.opts.Sandboxes.Remove(ctx, sb.ID, true); err != nil {
			s.log.Warn("cannot remove the helper sandbox of a removed MCP server", "sandbox", sb.Name, "server", key,
				"error", cleanText(err.Error(), maxErrorText))
			continue
		}
		s.log.Info("removing the helper sandbox of a removed MCP server", "sandbox", sb.Name, "server", key)
	}
}

// Count returns the number of definitions.
func (s *Service) Count() int { return s.defs.Count() }

// Reload reads the file of the definitions again. With an error, the old
// definitions stay.
func (s *Service) Reload() error {
	if err := s.defs.Reload(); err != nil {
		return err
	}
	s.changed(mcpdef.ScopeGlobal)
	return nil
}

// AuthStates returns the auth state of each definition of list, in the
// same order: AuthNone, AuthSecret, AuthMissing, or a state of the OAuth
// login. A value is "" when the Service cannot tell, for example when the
// secret store does not answer.
func (s *Service) AuthStates(list []mcpdef.Server) []string {
	out := make([]string, len(list))
	var have map[string]bool
	listed := false
	for i, srv := range list {
		switch {
		case srv.Auth.OAuth:
			out[i] = AuthLoginNeeded
			if st, ok := s.opts.OAuth.(OAuthStates); ok && st != nil {
				out[i] = st.LoginState(srv.Clone())
			}
		case srv.Auth.Secret != "":
			if !listed {
				have, listed = s.secretNames(), true
			}
			if have == nil {
				out[i] = ""
				continue
			}
			out[i] = AuthMissing
			if have[srv.Scope+"/"+srv.Auth.Secret] || have[secrets.ScopeGlobal+"/"+srv.Auth.Secret] {
				out[i] = AuthSecret
			}
		default:
			out[i] = AuthNone
		}
	}
	return out
}

// secretNames returns the set of "<scope>/<name>" of the secrets, or nil
// when the secret store does not answer. It reads no value.
func (s *Service) secretNames() map[string]bool {
	if s.opts.Secrets == nil {
		return map[string]bool{}
	}
	entries, err := s.opts.Secrets.List()
	if err != nil {
		s.log.Warn("cannot list the secrets for the auth state of the MCP servers", "error", cleanText(err.Error(), maxErrorText))
		return nil
	}
	out := make(map[string]bool, len(entries))
	for _, e := range entries {
		out[e.Scope+"/"+e.Name] = true
	}
	return out
}

// ---- Status ----

// Status returns the MCP state of a sandbox (Broker.Status). With tools, it
// reads the tool lists of the servers, for at most 30 seconds. Ask for the
// tools only for a sandbox that runs: for a sandbox with no state in the
// broker, the read connects the servers for a short time.
func (s *Service) Status(ctx context.Context, sb Sandbox, tools bool) SandboxStatus {
	if tools {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, statusToolsTimeout)
		defer cancel()
	}
	return s.broker.Status(ctx, Sandbox{ID: sb.ID, Name: sb.Name, Agent: sb.Agent}, tools)
}

// HelperName returns the name of the helper sandbox of a stdio server
// (a name, or a key "<scope>/<name>") for the sandbox with the name
// parent.
func (s *Service) HelperName(parent, server string) string {
	return s.opts.Sandboxes.HelperName(parent, server)
}

// ---- Upstreams ----

// connect is the ConnectFunc of the broker.
func (s *Service) connect(_ context.Context, sb Sandbox, srv mcpdef.Server) (Upstream, error) {
	switch {
	case srv.Transport.Remote():
		return NewHTTPUpstream(sb, srv, HTTPOptions{
			Transport:   s.transport,
			Secrets:     s.opts.Secrets,
			Injector:    s.opts.Injector,
			Credentials: s.credentials,
			OAuth:       s.opts.OAuth,
			Auditor:     s.audit,
			Logger:      s.log,
		})
	case srv.Transport == mcpdef.TransportStdio:
		server := srv.Name
		u, err := NewStdioUpstream(sb, srv, StdioOptions{
			Start:  s.startStdio,
			Redact: s.helperRedactor(sb.Name, server),
			Logger: s.log,
			OnEnd: func(state State, text string) {
				s.publish(sb.Name, sb.ID, server, state, text)
			},
			handshakes: &s.handshakes,
		})
		if err != nil {
			return nil, err
		}
		return &stdioScrub{inner: u, svc: s, sb: sb, srv: srv.Clone()}, nil
	}
	return nil, &gatewayError{state: StateFailed, msg: "The MCP gateway cannot connect to this kind of server."}
}

// errNoHelper is the error of a result of a stdio server whose helper
// sandbox is gone: the gateway cannot check the result.
var errNoHelper = &gatewayError{state: StateFailed,
	msg: "The MCP gateway cannot find the helper sandbox of the MCP server, so it cannot remove secret values from the answer. Try again."}

// stdioScrub is the Upstream of a stdio server. In each result, it
// replaces the real values of the credential bindings of the helper
// sandbox with their placeholders. The process of the server gets only
// placeholders, but a service that the server calls through the gateway
// can send a real value back in its answer.
type stdioScrub struct {
	inner Upstream
	svc   *Service
	sb    Sandbox
	srv   mcpdef.Server
}

// Unwrap returns the stdio upstream.
func (u *stdioScrub) Unwrap() Upstream { return u.inner }

// scrubber returns the Scrubber of the credential bindings of the helper
// sandbox, or nil when the helper has no binding.
func (u *stdioScrub) scrubber() (*credentials.Scrubber, error) {
	if u.svc.opts.Injector == nil {
		return nil, nil
	}
	sbx := u.svc.opts.Sandboxes
	h, err := sbx.Lookup(sbx.HelperName(u.sb.Name, u.srv.Name))
	if err != nil || h == nil || h.Helper == nil || h.Helper.Parent != u.sb.Name ||
		(u.sb.ID != "" && h.Helper.ParentID != "" && h.Helper.ParentID != u.sb.ID) {
		return nil, errNoHelper
	}
	if h.Creds == nil {
		return nil, nil
	}
	vals, err := u.svc.opts.Injector.Load(h.Creds)
	if err != nil {
		return nil, errNoResultCheck
	}
	return vals.Scrubber(), nil
}

// scrubbed removes the secret values from a result of a stdio server.
func scrubbed[T any](u *stdioScrub, r *T, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	if r == nil {
		return r, nil
	}
	sc, err := u.scrubber()
	if err != nil {
		return nil, err
	}
	out, changed, err := redactResult(r, sc)
	if err != nil {
		return nil, err
	}
	if changed {
		u.svc.audit.Scrubbed(u.sb, u.srv)
	}
	return out, nil
}

// ListTools implements Upstream.
func (u *stdioScrub) ListTools(ctx context.Context, cursor string) (*mcp.ListToolsResult, error) {
	r, err := u.inner.ListTools(ctx, cursor)
	return scrubbed(u, r, err)
}

// CallTool implements Upstream.
func (u *stdioScrub) CallTool(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	r, err := u.inner.CallTool(ctx, params)
	return scrubbed(u, r, err)
}

// ListPrompts implements Upstream.
func (u *stdioScrub) ListPrompts(ctx context.Context, cursor string) (*mcp.ListPromptsResult, error) {
	r, err := u.inner.ListPrompts(ctx, cursor)
	return scrubbed(u, r, err)
}

// GetPrompt implements Upstream.
func (u *stdioScrub) GetPrompt(ctx context.Context, params *mcp.GetPromptParams) (*mcp.GetPromptResult, error) {
	r, err := u.inner.GetPrompt(ctx, params)
	return scrubbed(u, r, err)
}

// ListResources implements Upstream.
func (u *stdioScrub) ListResources(ctx context.Context, cursor string) (*mcp.ListResourcesResult, error) {
	r, err := u.inner.ListResources(ctx, cursor)
	return scrubbed(u, r, err)
}

// ListResourceTemplates implements Upstream.
func (u *stdioScrub) ListResourceTemplates(ctx context.Context, cursor string) (*mcp.ListResourceTemplatesResult, error) {
	r, err := u.inner.ListResourceTemplates(ctx, cursor)
	return scrubbed(u, r, err)
}

// ReadResource implements Upstream.
func (u *stdioScrub) ReadResource(ctx context.Context, params *mcp.ReadResourceParams) (*mcp.ReadResourceResult, error) {
	r, err := u.inner.ReadResource(ctx, params)
	return scrubbed(u, r, err)
}

// Close implements Upstream.
func (u *stdioScrub) Close() error { return u.inner.Close() }

// transport is HTTPOptions.Transport: the transport of the gateway of the
// sandbox, with the implicit allow of the host of the definition.
func (s *Service) transport(sb Sandbox, srv mcpdef.Server) (http.RoundTripper, error) {
	if s.opts.Transport == nil {
		return nil, nil
	}
	base := s.opts.Transport(&gateway.Sandbox{ID: sb.ID, Name: sb.Name, Agent: sb.Agent}, implicitAllow(srv))
	if base == nil {
		return nil, nil
	}
	return &policyTransport{base: base}, nil
}

// implicitAllow returns the implicit allow of a definition: the host and
// the port of its URL, with the rule mcp:<scope>/<name>, while the
// definition is approved. It allows no other destination.
func implicitAllow(srv mcpdef.Server) gateway.ImplicitAllow {
	host, port := srv.HostPort()
	if !srv.Approved || host == "" || port == 0 {
		return nil
	}
	rule := srv.RuleID()
	return func(h string, p uint16) (string, bool) {
		h = strings.TrimSuffix(strings.Trim(h, "[]"), ".")
		if p != port || !strings.EqualFold(h, host) {
			return "", false
		}
		return rule, true
	}
}

// policyTransport is the transport of the gateway for one server. It turns
// the errors of the gateway into errors that hold no URL path, no header
// value and no body.
type policyTransport struct {
	base http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t *policyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, networkError(err)
	}
	return resp, nil
}

// CloseIdleConnections closes the idle connections of the transport of the
// gateway. The upstream calls it when it closes.
func (t *policyTransport) CloseIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// networkError returns the error of a request that the transport of the
// gateway refused or could not send. A refusal of the policy gives the
// state denied, with the text of the gateway: the host, the port, the rule
// and the reason. Another error gives the state failed. The text of a
// *url.Error names the URL with its path, so only its cause is in the
// text.
func networkError(err error) error {
	var denied *gateway.UpstreamDenied
	if errors.As(err, &denied) {
		return &gatewayError{state: StateDenied, msg: cleanText(denied.Error(), maxErrorText)}
	}
	ge := &gatewayError{state: StateFailed}
	switch {
	case errors.Is(err, context.Canceled):
		ge.base = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		ge.base = context.DeadlineExceeded
	}
	cause := err
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		cause = uerr.Err
		if errors.As(cause, &uerr) {
			// A cause that is a *url.Error again: keep no text of it.
			cause = errors.New("the request failed")
		}
	}
	ge.msg = "The MCP gateway cannot reach the MCP server: " + cleanText(cause.Error(), maxNetworkText)
	return ge
}

// credentials is HTTPOptions.Credentials: the credential bindings of the
// sandbox, or nil.
func (s *Service) credentials(sb Sandbox) *credentials.Sandbox {
	cur, err := s.opts.Sandboxes.Lookup(sb.ID)
	if err != nil || cur == nil || cur.Name != sb.Name {
		return nil
	}
	return cur.Creds
}

// startStdio is StdioOptions.Start. It makes sure that the helper sandbox
// of the server runs, and starts the command of the server in it. The
// process gets the variables of the helper: the env of the definition and
// the placeholders of its secrets.
func (s *Service) startStdio(ctx context.Context, sb Sandbox, srv mcpdef.Server) (StdioProcess, error) {
	parent := sb.ID
	if parent == "" {
		parent = sb.Name
	}
	helper, err := s.opts.Sandboxes.EnsureHelper(ctx, parent, srv)
	if err != nil {
		return nil, s.helperError(parent, err)
	}
	p, err := s.startProcess(ctx, helper, srv.Command, nil)
	if err != nil {
		return nil, s.helperError(parent, err)
	}
	return p, nil
}

// startHelperProcess starts a process in a helper sandbox. It never
// returns a nil *sandbox.HelperProcess in the interface.
func (s *Service) startHelperProcess(ctx context.Context, helper string, argv []string, env map[string]string) (StdioProcess, error) {
	p, err := s.opts.Sandboxes.StartHelperProcess(ctx, helper, argv, env)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errors.New("the sandbox manager gave no process")
	}
	return p, nil
}

// helperError maps an error of the sandbox manager for a helper sandbox to
// the error of the start. A conflict or a "not found" error when the
// sandbox does not run or is gone gives the state stopped. A conflict when
// the sandbox runs (the helper changes or stops) gives the state starting.
// A sandbox that starts counts as running: the hooks of its kits can use
// the server.
// These are not failures of the server, so they do not count for the wait
// before the next start. A "not found" error when the sandbox runs (for
// example, the image of the server is not found) is a failure: the server
// waits before the next start.
func (s *Service) helperError(parent string, err error) error {
	var se *sandbox.Error
	if !errors.As(err, &se) {
		return err
	}
	msg := cleanText(se.Message, maxStartText)
	switch se.Code {
	case sandbox.CodeConflict, sandbox.CodeNotFound:
		cur, lerr := s.opts.Sandboxes.Lookup(parent)
		if lerr != nil || cur == nil || cur.State != sandbox.StateRunning && cur.State != sandbox.StateStarting {
			return &gatewayError{state: StateStopped, msg: msg}
		}
		if se.Code == sandbox.CodeConflict {
			return &gatewayError{state: StateStarting, msg: msg}
		}
	}
	return errors.New(msg)
}

// helperRedactor returns StdioOptions.Redact for a stdio server of a
// sandbox: the redaction of the credential bindings of its helper sandbox.
func (s *Service) helperRedactor(parent, server string) func(string) string {
	return func(text string) string {
		if s.opts.Injector == nil {
			return text
		}
		h, err := s.opts.Sandboxes.Lookup(s.opts.Sandboxes.HelperName(parent, server))
		if err != nil || h == nil || h.Helper == nil || h.Helper.Parent != parent || h.Creds == nil {
			return text
		}
		return s.opts.Injector.Redact(h.Creds, text)
	}
}

// redactSandbox is AuditOptions.Redact: the redaction of the credential
// bindings of a sandbox.
func (s *Service) redactSandbox(name, text string) string {
	if s.opts.Injector == nil {
		return text
	}
	sb, err := s.opts.Sandboxes.Lookup(name)
	if err != nil || sb == nil || sb.Creds == nil {
		return text
	}
	return s.opts.Injector.Redact(sb.Creds, text)
}

// ---- Events ----

// onState is Options.OnState of the broker: an mcp.server event for each
// change of the state of a server in a sandbox.
func (s *Service) onState(c StateChange) {
	_, name, ok := strings.Cut(c.Server, "/")
	if !ok {
		name = c.Server
	}
	s.publish(c.Sandbox, s.sandboxID(c.Sandbox), name, c.State, c.Error)
}

// sandboxID returns the ID of a sandbox by name: the ID that the gateway
// served, else the ID of the sandbox manager, else "".
func (s *Service) sandboxID(name string) string {
	s.mu.Lock()
	id := s.served[name]
	s.mu.Unlock()
	if id != "" {
		return id
	}
	if sb, err := s.opts.Sandboxes.Lookup(name); err == nil && sb != nil && sb.Name == name {
		return sb.ID
	}
	return ""
}

// publish sends an mcp.server event. text is the cleaned error text, or
// "". It holds no output of the server and no secret.
func (s *Service) publish(sandboxName, sandboxID, server string, state State, text string) {
	if s.opts.Bus == nil {
		return
	}
	s.opts.Bus.Publish(events.Event{
		Type:    events.TypeMCPServer,
		Sandbox: sandboxName,
		Data: events.MCPServerEvent{
			Sandbox: sandboxID,
			Server:  server,
			State:   string(state),
			Error:   cleanText(text, maxErrorText),
		},
	})
}

// stateEvent is the data of a sandbox.state event.
type stateEvent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// stateRemoved is the state in the last event of a removed sandbox.
const stateRemoved = "removed"

// watch follows the sandbox.state events, and checks the served sandboxes
// at each interval, until Close.
func (s *Service) watch(interval time.Duration) {
	defer close(s.done)
	t := time.NewTicker(interval)
	defer t.Stop()
	var evs <-chan events.Event
	if s.sub != nil {
		evs = s.sub.C
	}
	for {
		select {
		case <-s.ctx.Done():
			return
		case ev, ok := <-evs:
			if !ok {
				evs = nil
				continue
			}
			s.stateChanged(ev)
		case <-t.C:
			s.sweep()
		}
	}
}

// stateChanged handles one sandbox.state event. A sandbox that does not
// run loses its state in the broker. A removed sandbox also loses its
// definitions and its state in the gateway.
func (s *Service) stateChanged(ev events.Event) {
	data, err := json.Marshal(ev.Data)
	if err != nil {
		return
	}
	var st stateEvent
	if err := json.Unmarshal(data, &st); err != nil || st.Name == "" {
		return
	}
	switch sandbox.State(st.State) {
	case sandbox.StateRunning, sandbox.StateStarting, sandbox.StateCreating:
		return
	}
	s.forget(st.Name, st.ID, st.State == stateRemoved)
}

// sweep drops the state of each served sandbox that does not run any
// more, for an event that the subscription lost.
func (s *Service) sweep() {
	s.mu.Lock()
	served := maps.Clone(s.served)
	s.mu.Unlock()
	for name, id := range served {
		sb, err := s.opts.Sandboxes.Lookup(id)
		if err == nil && sb != nil && sb.Name == name &&
			(sb.State == sandbox.StateRunning || sb.State == sandbox.StateStarting) {
			continue
		}
		var se *sandbox.Error
		gone := errors.As(err, &se) && se.Code == sandbox.CodeNotFound
		s.forget(name, id, gone)
	}
}

// forget drops the state of the sandbox with this name and ID. A state of
// another ID with the same name stays: it is a new sandbox. For a removed
// sandbox, it also drops the state of the gateway, and removes the
// definitions of the scope of the sandbox and their OAuth logins when no
// sandbox has the name now.
func (s *Service) forget(name, id string, removed bool) {
	s.mu.Lock()
	cur, ok := s.served[name]
	mine := !ok || id == "" || cur == id
	if ok && mine {
		delete(s.served, name)
	}
	s.mu.Unlock()
	if mine {
		s.broker.Forget(name)
		s.audit.Forget(name)
	}
	if !removed {
		return
	}
	if id != "" && s.opts.Forget != nil {
		s.opts.Forget(id)
	}
	if _, err := s.opts.Sandboxes.Lookup(name); err == nil {
		return
	}
	if _, err := mcpdef.NormaliseScope(name); err != nil {
		return
	}
	gone, err := s.defs.RemoveScope(name)
	if err != nil {
		s.log.Warn("cannot remove the MCP server definitions of a removed sandbox", "sandbox", name,
			"error", cleanText(err.Error(), maxErrorText))
		return
	}
	if len(gone) > 0 {
		s.log.Info("removed the MCP server definitions of a removed sandbox", "sandbox", name, "count", len(gone))
	}
	// Their OAuth logins go too, so that a new sandbox with the same name
	// does not get the tokens.
	for _, srv := range gone {
		s.removeLogin(s.ctx, srv)
	}
}
