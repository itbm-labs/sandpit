package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// sandboxManager is the part of *sandbox.Manager that the server uses.
// Tests replace it with a fake.
type sandboxManager interface {
	Create(ctx context.Context, req sandbox.CreateRequest) (*sandbox.Operation, error)
	Start(ctx context.Context, key string) (*sandbox.Operation, error)
	Stop(ctx context.Context, key string, timeout time.Duration) (*sandbox.Operation, error)
	Restart(ctx context.Context, key string, timeout time.Duration) (*sandbox.Operation, error)
	Logs(ctx context.Context, key string, req sandbox.LogRequest, emit func([]sandbox.LogEntry) error) error
	Update(ctx context.Context, key string, req sandbox.UpdateRequest) (*sandbox.Sandbox, error)
	Remove(ctx context.Context, key string, force bool) (*sandbox.Operation, error)
	RemoveWithWorktree(ctx context.Context, key string, force bool) (*sandbox.Operation, error)
	Get(ctx context.Context, key string) (*sandbox.Sandbox, error)
	CheckClone(ctx context.Context, key string) (*sandbox.Sandbox, error)
	Lookup(key string) (*sandbox.Sandbox, error)
	List(ctx context.Context, f sandbox.ListFilter) []*sandbox.Sandbox
	Operation(id string) (*sandbox.Operation, error)
	WaitOperation(ctx context.Context, id string, revision int64, timeout time.Duration) (*sandbox.Operation, error)
	SandboxOperation(id string) string
	Exec(ctx context.Context, key string, req sandbox.ExecRequest) (*sandbox.Exec, error)
	GetExec(ctx context.Context, id string) (*sandbox.Exec, error)
	Attach(ctx context.Context, execID string) (net.Conn, error)
	CopyFrom(ctx context.Context, key, path string, followLinks bool) (io.ReadCloser, error)
	CopyTo(ctx context.Context, key, path string, tar io.Reader) error
	PullTemplate(ctx context.Context, ref string) (*sandbox.Operation, error)
	MakeAgentTemplate(ctx context.Context, agent, base string) (*sandbox.Operation, error)
	SaveTemplate(ctx context.Context, req sandbox.SaveRequest) (*sandbox.Operation, error)
	Agents(ctx context.Context, check bool) ([]sandbox.AgentInfo, error)
	UpdateAgent(ctx context.Context, name, version string) (*sandbox.Operation, error)
	Templates() []sandbox.TemplateInfo
	RemoveTemplate(key string) error
	PruneTemplates(ctx context.Context, req sandbox.TemplatePrune) (*sandbox.TemplatePruneResult, error)
	TemplateLeftovers() (int64, bool)
	DiskUsage(ctx context.Context) (int64, []sandbox.Usage)
	Counts() (total, running int)
	Ports(ctx context.Context, key string) ([]sandbox.PortStatus, error)
	PublishPort(ctx context.Context, key string, p portfwd.Mapping) (sandbox.PortStatus, error)
	UnpublishPort(ctx context.Context, key string, hostIP *netip.Addr, hostPort uint16) (int, error)
	Diff(ctx context.Context, key string, o sandbox.DiffOptions) (*review.Diff, error)
	Patch(ctx context.Context, key string, o sandbox.PatchOptions) (io.ReadCloser, error)
	Apply(ctx context.Context, key string, req review.ApplyRequest) (*review.ApplyResult, error)
	RunHostOp(kind, target string, fn func(ctx context.Context, op *sandbox.Operation) error) (*sandbox.Operation, error)
	CancelOperation(id string) (*sandbox.Operation, error)
	GuardAlerts(key string, closed bool) ([]sandbox.GuardAlert, error)
	GuardChange(id string) (*sandbox.GuardChange, error)
	RestoreGuardAlert(ctx context.Context, id string) (*sandbox.GuardAlert, error)
	AcceptGuardAlert(id string) (*sandbox.GuardAlert, error)
	RemoveGuardAlert(id string) error
	CheckGuards(ctx context.Context, key string) ([]sandbox.GuardAlert, error)
	SetOperationLogin(id string, l *oauth.HostLogin) error
	SetOperationSandboxes(id string, list []sandbox.CredentialSandbox) error
	PushCredential(ctx context.Context, c sandbox.CredentialChange) []sandbox.CredentialSandbox
}

var _ sandboxManager = (*sandbox.Manager)(nil)

// loginManager is the part of *oauth.Manager that the server uses for the
// OAuth logins on the host. Tests replace it with a fake.
type loginManager interface {
	StartHostLoginWith(ctx context.Context, scope, service string, method oauth.LoginMethod, o oauth.HostLoginOptions) (*oauth.HostLogin, <-chan oauth.LoginResult, error)
	SubmitCode(id, code string) error
	RemoveRecord(ctx context.Context, scope, service string) error
}

var _ loginManager = (*oauth.Manager)(nil)

// Default intervals.
const (
	// sseKeepAlive is the interval of the SSE comment lines.
	sseKeepAlive = 15 * time.Second
	// wsKeepAlive is the interval of the pings on the WebSockets of the HTTP
	// listener (keepOpen).
	wsKeepAlive = 30 * time.Second
	// streamWriteTimeout drops a stream client that does not read.
	streamWriteTimeout = 30 * time.Second
)

// server implements api.ServerInterface.
type server struct {
	opts Options
	// mgr is nil when Options.Manager is nil. The sandbox endpoints then
	// answer 503.
	mgr sandboxManager
	// logins is nil when Options.OAuth is nil. The login endpoints then
	// answer 503.
	logins    loginManager
	log       *slog.Logger
	idem      *idemCache
	injector  *credentials.Injector
	keepAlive time.Duration
	// pingInterval is wsKeepAlive. Tests replace it.
	pingInterval time.Duration
	// customMu serialises the changes of custom secrets, so that the
	// value and the definition of one PUT stay together.
	customMu sync.Mutex
	// streams counts the open event streams.
	streams atomic.Int64
	// scopes is the scope of each route (scopes.go).
	scopes scopeTable
	// mux is the router of handler. The idempotency middleware uses it
	// to find the route of a request.
	mux *http.ServeMux
	// limiter counts the failed authentications (auth.go).
	limiter *authLimiter
	// active holds the requests of each token, so that a revoke can
	// cancel them.
	active *activeRequests
}

var _ api.ServerInterface = (*server)(nil)

func newServer(opts Options) (http.Handler, error) {
	s, err := build(opts)
	if err != nil {
		return nil, err
	}
	return s.handler(), nil
}

// build checks the options and makes the server.
func build(opts Options) (*server, error) {
	switch {
	case opts.Policy == nil:
		return nil, errors.New("server: the policy engine is not set")
	case opts.Approvals == nil:
		return nil, errors.New("server: the approvals manager is not set")
	case opts.Audit == nil:
		return nil, errors.New("server: the audit log is not set")
	case opts.Secrets == nil:
		return nil, errors.New("server: the secret store is not set")
	case opts.Bus == nil:
		return nil, errors.New("server: the event bus is not set")
	case opts.Settings == nil:
		return nil, errors.New("server: the settings are not set")
	}
	// The injector of the server answers policy checks. It reads the same
	// definitions of the custom secrets as the gateway.
	var custom credentials.CustomLookup
	if opts.CustomSecrets != nil {
		custom = opts.CustomSecrets
	}
	scopes, err := loadScopes()
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	s := &server{
		opts:         opts,
		log:          opts.Logger,
		idem:         newIdemCache(time.Now),
		injector:     credentials.NewInjectorOptions(credentials.InjectorOptions{Store: opts.Secrets, Custom: custom, Settings: opts.Settings.Get}),
		keepAlive:    sseKeepAlive,
		pingInterval: wsKeepAlive,
		scopes:       scopes,
		limiter:      newAuthLimiter(time.Now),
		active:       newActiveRequests(),
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if opts.Manager != nil {
		s.mgr = opts.Manager
	}
	if opts.OAuth != nil {
		s.logins = opts.OAuth
	}
	return s, nil
}

// handler returns the HTTP handler with all middleware. A request goes
// through logRequests, authenticate, refuseBrowsers, idempotency and the
// router, which checks the scope of the route (authorize).
func (s *server) handler() http.Handler {
	mux := &apiMux{mux: http.NewServeMux(), s: s}
	s.mux = mux.mux
	api.HandlerWithOptions(s, api.StdHTTPServerOptions{
		BaseRouter:       mux,
		ErrorHandlerFunc: s.paramError,
	})
	var h http.Handler = mux
	h = s.idempotency(h)
	h = s.refuseBrowsers(h)
	h = s.authenticate(h)
	h = s.logRequests(h)
	return h
}

// paramError answers a request with a parameter that is not valid.
func (s *server) paramError(w http.ResponseWriter, r *http.Request, err error) {
	s.writeError(w, r, invalid("%s", err.Error()))
}

// manager returns the sandbox manager, or writes 503 and returns false.
func (s *server) manager(w http.ResponseWriter, r *http.Request) (sandboxManager, bool) {
	if s.mgr == nil {
		s.writeError(w, r, unavailable("the sandbox manager is not available"))
		return nil, false
	}
	return s.mgr, true
}

// sandboxName returns the name of the sandbox with this ID or name. Policy
// rules, secrets, audit records and events use names. When no sandbox
// matches, it returns key. It uses Lookup, which does not measure the disk
// and does not call the guest.
func (s *server) sandboxName(_ context.Context, key string) string {
	if key == "" || s.mgr == nil {
		return key
	}
	sb, err := s.mgr.Lookup(key)
	if err != nil || sb == nil || sb.Name == "" {
		return key
	}
	return sb.Name
}

// apiMux is the router. It answers unknown paths and methods with an API
// error body. Before it calls the handler of a route, it checks the scope
// of the principal against the scope of the route.
type apiMux struct {
	mux *http.ServeMux
	s   *server
}

func (m *apiMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.mux.HandleFunc(pattern, h)
}

func (m *apiMux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if _, pattern := m.mux.Handler(r); pattern != "" {
		if ri := requestInfoOf(r); ri != nil {
			ri.pattern = pattern
		}
		if err := m.s.authorize(r, pattern); err != nil {
			m.s.writeError(w, r, err)
			return
		}
		if err := m.s.authorizeRoute(r, pattern); err != nil {
			m.s.writeError(w, r, err)
			return
		}
		m.mux.ServeHTTP(w, r)
		return
	}
	// No route. Let the mux find the status (404, 405 or a redirect), and
	// write an API error in place of its text body.
	rec := &statusRecorder{header: http.Header{}}
	m.mux.ServeHTTP(rec, r)
	switch {
	case rec.status == http.StatusMethodNotAllowed:
		if a := rec.header.Get("Allow"); a != "" {
			w.Header().Set("Allow", a)
		}
		writeJSON(w, http.StatusMethodNotAllowed, apiErrorBody(newError(http.StatusMethodNotAllowed,
			sandbox.CodeInvalid, "method %s is not allowed for %s", r.Method, r.URL.Path)))
	case rec.status >= 300 && rec.status < 400:
		if l := rec.header.Get("Location"); l != "" {
			w.Header().Set("Location", l)
		}
		w.WriteHeader(rec.status)
	default:
		writeJSON(w, http.StatusNotFound, apiErrorBody(notFound("no API endpoint %s %s", r.Method, r.URL.Path).
			withHint("The API paths start with /v1. See api/openapi.yaml.")))
	}
}

// statusRecorder keeps only the status and the header of an answer.
type statusRecorder struct {
	header http.Header
	status int
}

func (r *statusRecorder) Header() http.Header { return r.header }
func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}
func (r *statusRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return len(p), nil
}

// refuseBrowsers refuses requests from web browsers. The API is local, and
// only the CLI, the SDKs and the desktop app use it. A browser sends an
// Origin header (or Sec-Fetch-* headers), so a web page cannot use the
// socket through a local proxy. It comes after authenticate, so that the
// limiter also counts the requests of a web page with no token.
func (s *server) refuseBrowsers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, origin := r.Header["Origin"]
		if origin || r.Header.Get("Sec-Fetch-Site") != "" || r.Header.Get("Sec-Fetch-Mode") != "" {
			s.log.Warn("refused a request from a web browser", "method", r.Method, "path", logPath(r))
			s.writeError(w, r, forbidden("the daemon does not accept requests from web browsers").
				withHint("Use the sandpit CLI or an SDK. Requests with an Origin header are refused."))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// logWriter records the status and the size of an answer.
type logWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *logWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *logWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *logWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// logRequests logs each request at debug level, with no query and no
// header values, and turns a panic into a 500 answer. It logs a request
// on the remote socket, on the TLS listener or on the HTTP listener at info
// level, with the transport, the token ID and name, and the route. A request
// that the limiter refuses is at debug level. The log never has the token
// value.
func (s *server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		lw := &logWriter{ResponseWriter: w}
		ri := &requestInfo{transport: transportOf(r)}
		r = r.WithContext(context.WithValue(r.Context(), requestInfoKey{}, ri))
		defer func() {
			v := recover()
			if v != nil && v != http.ErrAbortHandler { //nolint:errorlint // ErrAbortHandler is a sentinel value.
				s.log.Error("panic in an API handler", "method", r.Method, "path", logPath(r),
					"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				if lw.status == 0 {
					s.writeError(lw, r, newError(http.StatusInternalServerError, sandbox.CodeInternal, "internal error"))
					v = nil
				} else {
					v = http.ErrAbortHandler
				}
			}
			status := lw.status
			if status == 0 {
				status = http.StatusOK
			}
			if ri.transport != TransportLocal {
				level := slog.LevelInfo
				if ri.blocked {
					level = slog.LevelDebug
				}
				s.log.Log(r.Context(), level, "remote api request", "transport", ri.transport, "token_id", ri.tokenID,
					"token_name", ri.tokenName, "method", r.Method, "pattern", ri.pattern, "status", status,
					"duration_ms", time.Since(start).Milliseconds())
			} else {
				s.log.Debug("api request", "method", r.Method, "path", logPath(r), "status", status,
					"duration_ms", time.Since(start).Milliseconds(), "bytes", lw.bytes)
			}
			if v != nil {
				panic(v)
			}
		}()
		next.ServeHTTP(lw, r)
	})
}

// Small helpers for the generated models.

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func ptrIf[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

func ptr[T any](v T) *T { return &v }

func slicePtr[T any](s []T) *[]T {
	if len(s) == 0 {
		return nil
	}
	c := append([]T(nil), s...)
	return &c
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
