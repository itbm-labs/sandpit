// Package server implements the sandpitd REST API (api/openapi.yaml) on top
// of the sandbox manager, the policy engine and the other daemon parts.
//
// It implements api.ServerInterface. It adds:
//
//   - Idempotency: a POST with an Idempotency-Key header gets the first
//     response again for 24 hours (key, method and path).
//   - Errors: each error is an api.Error JSON body. sandbox.Error codes map
//     to 400, 403, 404, 409, 501, 503 and 500. The code unauthenticated
//     gives 401. An error with an ErrorReason method also gives
//     Error.reason.
//   - GET /v1/execs/{id}/attach: a WebSocket (github.com/coder/websocket)
//     that carries the frames of the OpenAPI description, bridged to the
//     guest attach stream.
//   - GET /v1/events: server-sent events from the event bus, with
//     Last-Event-ID replay and a comment line every 15 seconds.
//   - GET and PUT /v1/sandboxes/{id}/files: tar streams.
//   - /v1/sandboxes/{id}/ports: the published ports of the sandbox
//     manager. POST gives 201, also for a publish that is the same as a
//     published port. DELETE without host_ip removes the ports on the
//     host port on all host addresses. The errors of package portfwd map
//     to 400 (portfwd.ErrInvalid), 403 (portfwd.ErrForbidden) and 409
//     (portfwd.ErrConflict); portfwd.ErrClosed and a listen error of
//     another kind give 500.
//
// No handler ever returns a secret value.
package server

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/mirror"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Options configure the server.
type Options struct {
	Manager   *sandbox.Manager
	Policy    *policy.Engine
	Approvals *approvals.Manager
	Audit     *audit.Log
	Secrets   secrets.Store
	Bus       *events.Bus
	Settings  *config.Live
	Paths     paths.Paths
	Drivers   map[string]backend.Driver
	// DefaultBackend returns the backend that a new sandbox gets.
	DefaultBackend func() string
	// CheckBackend checks a backend of Drivers now, and keeps the result
	// for the next create. Nil means the check of the driver.
	CheckBackend func(ctx context.Context, name string) backend.Check
	Logger       *slog.Logger
	// CustomSecrets holds the definitions of the custom secrets. The
	// gateway and the sandbox manager must use the same store. With nil,
	// the API refuses to make a custom secret.
	CustomSecrets *credentials.CustomStore
	// Rejections keeps the secrets that a server refused. The injector of
	// the gateway must use the same value. Nil means that the API shows no
	// refused secret.
	Rejections *credentials.Rejections
	// VerifyClient sends the request that checks a secret (POST
	// /v1/secrets/{scope}/{name}/verify). With nil, the endpoint answers
	// 501 not_implemented.
	VerifyClient *http.Client
	// Shutdown stops the daemon, as SIGTERM does. POST
	// /v1/system/shutdown calls it after it writes the answer. It must
	// not block. With nil, the endpoint answers 503 unavailable.
	Shutdown func()
	// Reload reads the settings and the policy again, as SIGHUP does. POST
	// /v1/system/reload calls it. With nil, the endpoint answers 503
	// unavailable.
	Reload func() ReloadReport
	// SystemProxy returns the proxy of the settings of the operating system
	// that the daemon uses when nothing else gives one, or "", and tells if
	// these settings have a proxy script. It can be nil.
	SystemProxy func() (proxy string, script bool)
	// RestartKeys returns the settings with a new value that applies only
	// after a restart of the daemon. Nil means none.
	RestartKeys func() []string
	// LogLevel returns the level of the daemon log. PUT
	// /v1/system/log-level changes it. With nil, or a nil result, the
	// endpoint answers 503 unavailable.
	LogLevel func() *slog.LevelVar
	// OAuth runs the OAuth logins on the host (POST
	// /v1/secrets/{scope}/{name}/login), and revokes an OAuth record that
	// DELETE /v1/secrets/{scope}/{name} removes. With nil, the login
	// endpoints answer 503 unavailable.
	OAuth *oauth.Manager
	// Connections gives the open connections of the sandboxes. The gateway
	// implements it. With nil, GET /v1/policy/connections answers 503
	// unavailable.
	Connections ConnectionLister
	// Mirror is the registry mirror of the daemon: GET /v1/system/info
	// and GET /v1/system/df give the size of its cache, and DELETE
	// /v1/system/mirror empties it. With nil, the system info has no
	// mirror, and DELETE /v1/system/mirror answers 503 unavailable.
	Mirror *mirror.Mirror
	// The fields below are for the features of tokens.go, remote.go,
	// kitgrants.go, mcp.go, mcplogin.go, org.go, sinks.go and
	// plugins.go. Each type is declared in its file.

	// Tokens holds the API tokens.
	Tokens TokenStore
	// Remote gives the remote access settings of the daemon.
	Remote RemoteAccess
	// KitGrants holds the kit grants.
	KitGrants KitGrantStore
	// Skills holds the skills of the user.
	Skills SkillStore
	// MCP is the MCP gateway.
	MCP MCPService
	// MCPLogins runs the OAuth logins of MCP servers.
	MCPLogins MCPLoginService
	// Org is the organisation policy.
	Org OrgPolicy
	// Sinks are the event sinks.
	Sinks SinkService
	// Notifications makes the notifications about the agents. With nil,
	// SystemInfo has no notifications.
	Notifications NotificationService
	// Usage has the tokens of the agents and the budgets. With nil, its
	// endpoints give not_implemented.
	Usage UsageService
	// Plugins lists the driver plug-ins.
	Plugins PluginLister
	// Tasks runs the tasks (tasks.go). With nil, their endpoints answer
	// 503 unavailable.
	Tasks TaskService
	// DaemonID is the stable ID of this daemon, for
	// SystemInfo.daemon_id.
	DaemonID string
}

// hookTrace receives the name of each hook that runs, when a test sets
// it. The hooks are the functions that the feature files fill in.
var hookTrace atomic.Pointer[func(name string)]

// traceHook tells a test that the hook name runs. It does nothing when
// no test listens.
func traceHook(name string) {
	if f := hookTrace.Load(); f != nil {
		(*f)(name)
	}
}

// New returns the HTTP handler of the API.
func New(opts Options) (http.Handler, error) { return newServer(opts) }
