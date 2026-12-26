package daemon

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	registry "github.com/google/go-containerregistry/pkg/v1/remote"
	"golang.org/x/net/http/httpproxy"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/ca"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/daemonlog"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/fsevents"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/mcpgw"
	"github.com/itbm-labs/sandpit/internal/mirror"
	"github.com/itbm-labs/sandpit/internal/notifier"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/peercred"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/server"
	"github.com/itbm-labs/sandpit/internal/skills"
	"github.com/itbm-labs/sandpit/internal/tasks"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/internal/usage"
	"github.com/itbm-labs/sandpit/internal/version"
)

// Settings of the daemon.
const (
	// auditMaxBytes rotates the audit log at this size.
	auditMaxBytes = 64 << 20
	// eventHistory is the number of events that the bus keeps for replay.
	eventHistory = 4096
	// shutdownTimeout is the time that open requests get at a stop.
	shutdownTimeout = 5 * time.Second
	// healthTimeout is the time that the health check of another daemon
	// gets.
	healthTimeout = 2 * time.Second
	// maxUpstreamCAFile is the largest upstream CA file.
	maxUpstreamCAFile = 4 << 20
	// defaultBackendTimeout limits a backend check that the default
	// backend of the system information needs and that the manager does
	// not have in its cache.
	defaultBackendTimeout = 5 * time.Second
)

// Hooks for tests. They are the real functions in the daemon.
var (
	newGateway  = gateway.New
	newManager  = sandbox.NewManager
	openSecrets = secrets.Open
	newFSEvents = fsevents.New
	// systemProxy returns the proxy settings of the system, or nil when the
	// system has none (see upstreamProxyOS).
	systemProxy = upstreamProxyOS
)

func run(ctx context.Context, opts Options) (err error) {
	// Take the signals first. Until signal.Notify runs, a SIGHUP (a reload)
	// ends the process.
	sigs := opts.Signals
	if sigs == nil {
		ch := make(chan os.Signal, 8)
		signal.Notify(ch, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
		defer signal.Stop(ch)
		sigs = ch
	}
	p := opts.Paths
	if p.ConfigDir == "" || p.DataDir == "" || p.StateDir == "" || p.RuntimeDir == "" {
		return errors.New("the daemon folders are not set")
	}
	var long *paths.LongDirError
	if err := p.CheckRuntimeDirLength(); errors.As(err, &long) {
		return fmt.Errorf("%w. %s", long, long.Hint())
	}
	if err := p.Ensure(); err != nil {
		return err
	}
	first, err := parseLevel(opts.LogLevel)
	if err != nil {
		return err
	}
	level := new(slog.LevelVar) // The API can change it.
	level.Set(first)
	logFile, err := daemonlog.Open(p.DaemonLog(), 0)
	if err != nil {
		return err
	}
	defer logFile.Close()
	var out io.Writer = logFile
	if opts.LogToStderr {
		out = io.MultiWriter(logFile, os.Stderr)
	}
	logHandler := slog.NewJSONHandler(out, &slog.HandlerOptions{Level: level})
	log := slog.New(logHandler)

	// One daemon for each user: the runtime folder and the other folders.
	inst, err := acquireInstance(p, log)
	if err != nil {
		return err
	}
	defer inst.release()
	logFile.StartRotation()

	log.Info("sandpitd starts", "version", version.String(), "pid", os.Getpid(), "uid", os.Getuid(),
		"socket", p.Socket(), "log_level", first.String())
	if os.Geteuid() == 0 {
		log.Warn("sandpitd runs as root; rootless mode (the daemon as a normal user) is recommended")
	}
	defer func() {
		if err != nil {
			log.Error(daemonlog.StopError, "error", err)
		} else {
			log.Info("sandpitd stopped")
		}
	}()
	if err := checkDataLayout(p, log); err != nil {
		return err
	}
	removeLeftovers(p, time.Now(), log)

	d, err := assemble(ctx, p, log)
	if err != nil {
		return err
	}
	defer d.close()
	d.notifySocket = opts.NotifySocket
	d.logLevel = level

	return d.serve(ctx, inst, logHandler, sigs)
}

// parseLevel reads a log level name. Empty means info.
func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "", "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("unknown log level %q: use debug, info, warn or error", s)
}

// daemon holds the parts of a running daemon.
type daemon struct {
	paths   paths.Paths
	log     *slog.Logger
	live    *config.Live
	store   secrets.Store
	audit   *audit.Log
	bus     *events.Bus
	policy  *policy.Engine
	appr    *approvals.Manager
	drivers map[string]backend.Driver
	manager *sandbox.Manager
	// tasks runs the tasks, or is nil. close closes it before the manager.
	tasks    *tasks.Service
	handler  http.Handler
	mgrClose context.CancelFunc
	// gw is the gateway. After the manager, close writes the records that the
	// gateway only counted.
	gw *gateway.Gateway
	// fsrc is the host file watcher for the replay of file events in all
	// sandboxes, or nil. close closes it after the manager.
	fsrc fsevents.Source
	// mirror is the registry mirror of the gateway, or nil when its cache
	// does not open. close closes it after the manager.
	mirror *mirror.Mirror
	// org is the organisation policy (orgpolicy.go). close stops its
	// watcher.
	org *orgPolicy
	// tokens holds the API tokens, or nil when the token file does not
	// open. close writes its last changes.
	tokens *tokens.Store
	// mcp is the MCP gateway, or nil when the file of the MCP server
	// definitions does not open. close closes it before the manager.
	mcp *mcpgw.Service
	// sysProxy are the proxy settings of the system, or nil.
	sysProxy *sysProxyCache
	// remote is the remote socket, the TLS listener and the HTTP listener
	// (remote.go).
	remote *remote
	// plugins are the driver plug-ins (drivers_plugin.go). close stops
	// them after the manager.
	plugins *pluginSet
	// sinks are the event sinks (sinks.go). close stops them after the
	// other parts, so that they get the last events.
	sinks *eventSinks
	// notifier makes the notifications about the agents. notifierStop
	// ends it, and close calls it before the manager closes.
	notifier     *notifier.Notifier
	notifierStop func()
	// usage counts the tokens of the agents and has the budgets.
	usage *usage.Store
	// started are the settings at the start. The restart keys keep these
	// values until the daemon stops.
	started config.Settings
	// notifySocket is NOTIFY_SOCKET of systemd, or "".
	notifySocket string
	// apiStop closes when a client asks the daemon to stop over the API
	// (POST /v1/system/shutdown). requestStop closes it.
	apiStop  chan struct{}
	stopOnce sync.Once
	// reloadMu lets only one reload run at a time (reload.go). It guards
	// closing: after close, no reload runs.
	reloadMu sync.Mutex
	closing  bool
	// logLevel is the level of the daemon log. Run sets it before the API
	// starts. It is nil in a test that has its own log.
	logLevel *slog.LevelVar
}

// requestStop asks the daemon to stop, as SIGTERM does. The shutdown
// endpoint of the API calls it. It does not block, and a second call does
// nothing.
func (d *daemon) requestStop() {
	d.stopOnce.Do(func() { close(d.apiStop) })
}

// helperStore returns base in a secrets.HelperStore. The references of
// the helper secrets are in paths.Paths.SecretHelpersFile. The runner
// reads the settings for each call, so a reload of the settings changes
// the folders, the time limit, the variables and the cache time at once.
// The organisation policy gives the helpers that secrets can use. When
// it is not valid or expired, it allows no helper.
func helperStore(base secrets.Store, p paths.Paths, settings func() config.Settings, org *orgPolicy, accounts *secrets.Accounts, bus *events.Bus, log *slog.Logger) (*secrets.HelperStore, error) {
	refs, err := secrets.LoadHelperRefs(p.SecretHelpersFile())
	if err != nil {
		// The error has no key. A file that is not valid stops the
		// daemon, as a custom secrets file does, so that no secret
		// silently changes its value.
		return nil, err
	}
	run := credhelper.NewRunner(credhelper.Options{
		Config: func() credhelper.Config { return credhelper.FromSettings(p, settings()) },
	})
	return secrets.NewHelperStore(base, secrets.HelperOptions{
		Refs:     refs,
		Runner:   run,
		Accounts: accounts,
		Allowed:  func(helper string) bool { return org.Constraints().HelperAllowed(helper) },
		CacheTTL: func() time.Duration { return settings().CredentialHelperCacheTTL() },
		Bus:      bus,
		Logger:   log,
	}), nil
}

// assemble opens and connects all parts of the daemon.
func assemble(ctx context.Context, p paths.Paths, log *slog.Logger) (_ *daemon, err error) {
	d := &daemon{paths: p, log: log, apiStop: make(chan struct{})}
	defer func() {
		if err != nil {
			d.close()
		}
	}()

	d.live, err = config.NewLive(p.SettingsFile())
	if err != nil {
		return nil, fmt.Errorf("read the settings: %w", err)
	}
	settings := d.live.Get()
	d.started = settings
	d.logSettingsProblems(settings)

	d.store, err = openSecrets(secrets.Options{FilePath: p.SecretsFile(), IndexPath: p.SecretsIndexFile()})
	if err != nil {
		return nil, fmt.Errorf("open the secret store: %w", err)
	}
	log.Info("secret store is open", "backend", d.store.Backend())
	// One store of custom secret definitions for the gateway, the sandbox
	// manager and the API, so that a change has an effect at once.
	custom, err := credentials.OpenCustomStore(p.CustomSecretsFile())
	if err != nil {
		return nil, fmt.Errorf("open the custom secrets: %w", err)
	}

	authority, err := ca.LoadOrCreate(d.store, p.CACertFile())
	if err != nil {
		return nil, fmt.Errorf("load the Sandpit CA: %w", err)
	}
	// The remote socket, the TLS listener and the HTTP listener. The keys
	// of the TLS listener are in the system scope of the store, as the key
	// of the Sandpit CA. The gateway refuses guest connections to the
	// listeners.
	d.remote = newRemote(settings, p, d.store, log.With("part", "remote"))

	d.bus = events.NewBus(eventHistory)
	// The event sinks of the settings start at once, so that they get
	// the events of the start. setOrg below adds the sinks of the
	// organisation policy. The CA above uses the same store: the sink
	// credentials are in its system scope.
	d.sinks, err = newEventSinks(sinkOptions{Bus: d.bus, Store: d.store, Settings: d.live.Get, Log: log.With("part", "sinks")})
	if err != nil {
		return nil, fmt.Errorf("start the event sinks: %w", err)
	}
	d.audit, err = audit.Open(audit.Options{Path: p.AuditLog(), MaxBytes: auditMaxBytes, Bus: d.bus, Logger: log})
	if err != nil {
		return nil, fmt.Errorf("open the audit log: %w", err)
	}

	hooks := decisionHooks(settings, log)
	d.policy, err = policy.NewEngine(policy.Options{
		Path:      p.PolicyFile(),
		Approvals: func() bool { return d.live.Get().Approvals.Enabled },
		Hooks:     hooks,
	})
	if err != nil {
		return nil, fmt.Errorf("load the policy: %w", err)
	}
	d.appr = approvals.NewManager(approvals.Options{
		Rules:   d.policy,
		Bus:     d.bus,
		Timeout: d.approvalTimeout,
	})
	// The organisation policy: the signed bundle of the administrator in
	// paths.OrgPolicyDir(). Its rules and limits are above the settings
	// and the policy file. When the bundle is not valid or expired, the
	// daemon fails closed.
	d.org = newOrgPolicy(orgOptions{
		StateFile: p.OrgPolicyStateFile(),
		Engine:    d.policy,
		Bus:       d.bus,
		Log:       log.With("part", "org-policy"),
	})
	d.org.start()
	d.sinks.setOrg(d.org)

	// Credential helpers: a secret can get its value from a program on
	// the host. The wrapper gives these values to each reader of the
	// store: the gateway, the sandbox manager, the OAuth logins, the MCP
	// gateway and the API. The CA above uses the store under it, because
	// the system scope has no helper secrets.
	//
	// The store also knows the accounts of the sandboxes. The sandbox
	// manager fills them.
	accounts := secrets.NewAccounts()
	d.store, err = helperStore(d.store, p, d.live.Get, d.org, accounts, d.bus, log.With("part", "credential-helper"))
	if err != nil {
		return nil, err
	}

	d.drivers, err = makeDrivers(p, d.live.Get, log.With("part", "backend"))
	if err != nil {
		return nil, err
	}
	// The template store unpacks the layers with a built-in driver, so
	// the store opens before the plug-ins add their backends.
	tmpl, err := templates.Open(p.TemplatesDir(), unpacker(d.drivers))
	if err != nil {
		return nil, fmt.Errorf("open the template store: %w", err)
	}
	if err := tmpl.OpenErr(); err != nil {
		log.Warn("cannot write the index of the templates; the daemon goes on with the templates that it found", "error", err)
	}
	// The driver plug-ins of drivers.plugins: one more backend for each
	// plug-in. The daemon starts them only when the organisation policy
	// allows plug-ins.
	d.plugins = startPlugins(ctx, pluginOptions{
		Paths:    p,
		Settings: settings,
		Allowed:  func() bool { return d.org.Constraints().PluginsAllowed() },
		Bus:      d.bus,
		Logger:   log.With("part", "plugin"),
	})
	d.plugins.addDrivers(d.drivers)
	server.RegisterPluginBackends(d.plugins.names()...)

	roots, upstreamPEM, err := upstreamRoots(settings.Network.UpstreamCAFile)
	if err != nil {
		return nil, err
	}
	// Each guest trusts the Sandpit CA. It also trusts the upstream CA of
	// the settings: a TLS-inspecting company proxy signs the connections
	// that the gateway does not intercept, and the guest sees them.
	guestCAs := append(slices.Clone(authority.CertPEM()), upstreamPEM...)
	d.sysProxy = systemProxy()
	proxy, err := upstreamProxy(d.live.Get, d.sysProxy)
	if err != nil {
		return nil, err
	}
	downloads := registryTransport(d.live.Get, proxy, roots)
	tmpl.SetTransport(downloads)
	tmpl.SetUpstreams(mirrorUpstreams(d.live.Get))
	// One registry of the published ports for the manager and the
	// gateway. The manager reserves the host addresses, and the gateway
	// refuses guest connections to them, so that there is no route
	// between sandboxes.
	ports := portfwd.NewRegistry()
	// A sandbox cannot publish a port on an address of the daemon. The
	// sandboxes open their ports before the daemon opens its listeners.
	ports.SetReserved(d.remote.reservedHostAddr)

	// The OAuth logins of the agents. The real tokens stay on the host:
	// the guests get placeholders, and the gateway puts the real tokens
	// in the requests. The refresh requests use the upstream proxy and
	// the upstream CA of the gateway. The OAuth manager needs the sandbox
	// manager for the redirect forwards and the agent files, and the
	// daemon makes the sandbox manager later, so link connects them.
	ostate, err := oauth.OpenState(p.OAuthStateFile())
	if err != nil {
		return nil, fmt.Errorf("open the OAuth placeholders: %w; move the file away to start the daemon, and the sandboxes get new placeholders at their next start", err)
	}
	link := &sandboxLink{}
	om, err := oauth.NewManager(oauth.Options{
		Store:      d.store,
		State:      ostate,
		HTTPClient: oauthClient(proxy, roots),
		Bus:        d.bus,
		Policy:     d.policy,
		// While the organisation policy turns approvals off, the OAuth
		// manager sees approvals off: a URL that needs an approval is a
		// deny, and nobody is asked.
		Approvals:  d.org.browserApprover(d.appr),
		Settings:   d.org.settings(d.live.Get),
		Redirector: link,
		AgentFiles: link.pushAgentFiles,
		Logger:     log.With("part", "oauth"),
	})
	if err != nil {
		return nil, fmt.Errorf("start the OAuth manager: %w", err)
	}

	// The registry mirror. Its cache is on the host, in the data folder.
	// The mirror reads mirror.max_size and mirror.host_credentials each
	// time it uses them. It uses the Docker configuration and the
	// credential helpers of the host user, as the template pulls do.
	d.mirror = openMirror(p, d.live.Get, d.org.Constraints, tmpl, log.With("part", "mirror"))

	// One injector for the gateway and the MCP gateway, so that both
	// see the same credential bindings and placeholders. They also share
	// the rate limits of the bindings (credentials.rate_limits), which
	// the limiter reads from the live settings for each request.
	rateLimits := credentials.NewRateLimiter(credentials.RateLimitOptions{
		Settings: d.live.Get,
		Alerts:   d.bus,
		Logger:   log.With("part", "credentials"),
	})
	// The secrets that a server refused, for the alerts and for the state
	// in the API.
	rejections := credentials.NewRejections(credentials.RejectionOptions{
		Bus:    d.bus,
		Logger: log.With("part", "credentials"),
		Helper: func(scope, name string) string {
			hs, ok := d.store.(secrets.HelperLister)
			if !ok {
				return ""
			}
			ref, _ := hs.HelperRef(scope, name)
			return ref.Helper
		},
	})
	injector := credentials.NewInjectorOptions(credentials.InjectorOptions{
		Store:      d.store,
		Custom:     custom,
		OAuth:      om.InjectorHooks(),
		RateLimits: rateLimits,
		Rejections: rejections,
		Settings:   d.live.Get,
	})
	// The tokens of the agents and the budgets of the sandboxes. The
	// gateway counts, and the API shows the numbers.
	d.usage, err = usage.Open(p.UsageDir(), usage.Options{
		Settings: func() config.Usage { return d.live.Get().Usage },
		Alerts:   d.bus,
		Logger:   log.With("part", "usage"),
	})
	if err != nil {
		return nil, fmt.Errorf("start the usage counter: %w", err)
	}
	gw, err := newGateway(gateway.Options{
		Usage:         d.usage,
		Policy:        d.policy,
		Approvals:     d.appr,
		Audit:         d.audit,
		Bus:           d.bus,
		Injector:      injector,
		OAuth:         om.Proxy(),
		CA:            authority,
		UpstreamProxy: proxy,
		UpstreamProxyResolves: func() bool {
			return d.live.Get().Network.UpstreamProxyResolves
		},
		UpstreamRootCAs: roots,
		PublishedPorts:  ports,
		ReservedPort:    d.remote.reserved,
		Mirror:          d.mirror,
		Logger:          log.With("part", "gateway"),
	})
	if err != nil {
		return nil, fmt.Errorf("start the gateway: %w", err)
	}
	d.gw = gw

	// One file watcher for all sandboxes: on Linux it is one inotify
	// instance, and the host limit of instances for each user is low.
	d.fsrc = fileEventSource(log)

	// The manager runs background work until the daemon stops.
	mctx, mcancel := context.WithCancel(context.WithoutCancel(ctx))
	d.mgrClose = mcancel
	// A removed sandbox loses its rate limit buckets.
	go rateLimits.Watch(mctx, d.bus)
	// A removed sandbox loses its budget, and its usage stays.
	go d.usage.Watch(mctx, d.bus)
	// The kit grants: the manager and the API use the same store.
	kitGrants := kits.NewGrantStore(p.KitGrantsFile())
	skillStore := skills.NewStore(p.SkillsDir())
	if err := skillStore.Clean(); err != nil {
		log.Warn("cannot remove the half skills of an earlier daemon", "err", err)
	}
	userAgents := agentdef.NewStore(p.AgentsDir())
	var mcpLink atomic.Pointer[mcpgw.Service]
	d.manager, err = newManager(mctx, sandbox.Options{
		Paths:     p,
		Settings:  d.live.Get,
		Drivers:   d.drivers,
		Templates: tmpl,
		Policy:    d.policy,
		Secrets:   d.store,
		Bus:       d.bus,
		Gateway:   gw,
		// The agents of the official templates come from their vendors, by
		// the same proxy as the images.
		Transport: downloads,
		CACertPEM: guestCAs,
		Logger:    log.With("part", "manager"),
		// The same store as the gateway and the API.
		CustomSecrets: custom,
		// The accounts for the secret store.
		Accounts: accounts,
		// The same registry as the gateway.
		PortRegistry: ports,
		// The same check of the listeners of the daemon as the gateway,
		// for the kit host ports.
		ReservedPort: d.remote.reserved,
		// Each signature with a forwarded SSH key of a sandbox that asks
		// first is an ssh-sign approval. While the organisation policy
		// turns approvals off, it asks nothing and is a deny.
		SignConfirmer: d.org.signConfirmer(d.appr.SignConfirmer),
		// The host file events of sandboxes in direct mode.
		FileEvents: d.fsrc,
		// The placeholders and agent files of the OAuth logins, and the
		// BROWSER shim.
		OAuth: om,
		// Some agents get the MCP gateway entry only with a server. The
		// daemon makes the MCP gateway after the manager.
		MCPServers: func(sandbox, agent string) bool {
			svc := mcpLink.Load()
			return svc == nil || svc.Serves(sandbox, agent)
		},
		MCPServerNames: func(scope string) []string {
			svc := mcpLink.Load()
			if svc == nil {
				return nil
			}
			list, err := svc.List(scope, "")
			if err != nil {
				log.Warn("cannot list the MCP servers", "scope", scope, "error", err)
			}
			var names []string
			for _, srv := range list {
				names = append(names, srv.Name)
			}
			return names
		},
		// A template save looks for the OAuth placeholders of all
		// sandboxes in the files of a sandbox.
		OAuthPlaceholders: ostate.KnownAll,
		// The same mirror as the gateway: a sandbox that starts with
		// mirror.enabled gets its address.
		Mirror: d.mirror,
		// Kits that ask for more than their grant are a kit approval.
		KitGrants: kitGrants,
		Skills:    skillStore,
		AskKit:    d.appr.AskKit,
		// An agent update writes the version into the settings file.
		SetAgentVersion: d.live.SetAgentVersion,
		// The limits of the organisation policy for each create and start.
		Org: d.org.Constraints,
		// The agent files of the user.
		Agents: userAgents,
		// The check of a model server connects as the gateway does.
		UpstreamProxy: proxy,
		UpstreamRoots: roots,
	})
	if err != nil {
		return nil, fmt.Errorf("start the sandbox manager: %w", err)
	}
	link.set(d.manager)
	d.startNotifier()

	// The MCP gateway: the server definitions, the broker, and the paths
	// to the MCP servers. A remote server gets the requests through the
	// policy of the sandbox. A stdio server runs in a helper sandbox.
	var mcpService server.MCPService
	var mcpLogins server.MCPLoginService
	if svc := openMCP(p, mcpgw.ServiceOptions{
		Sandboxes: d.manager,
		Transport: func(sb *gateway.Sandbox, implicit gateway.ImplicitAllow) http.RoundTripper {
			return gw.UpstreamTransport(sb, audit.PathMCP, implicit)
		},
		Forget:   gw.Forget,
		Secrets:  d.store,
		Injector: injector,
		Settings: d.live.Get,
		Audit:    d.audit,
		Bus:      d.bus,
		Changed:  d.manager.MCPServersChanged,
		OAuth:    mcpgw.NewOAuth(mcpgw.OAuthOptions{Secrets: d.store, Proxy: proxy, RootCAs: roots, Logger: log.With("part", "mcp-oauth")}),
		Logger:   log.With("part", "mcp"),
		// A server can name the agents of the user.
		UserAgent: userAgents.Has,
	}, log); svc != nil {
		d.mcp = svc
		mcpLink.Store(svc)
		gw.SetMCP(svc)
		// Set the interfaces only for a service, so that they never hold
		// a nil pointer.
		mcpService, mcpLogins = svc, svc
	}

	// The API tokens. A token file that does not open does not stop the
	// daemon: the local socket needs no token, and the API refuses each
	// token until the file is fixed.
	var tokenStore server.TokenStore
	if store, terr := tokens.Open(p.TokensFile(), nil); terr != nil {
		log.Error("the token file does not open; the API refuses all API tokens", "path", p.TokensFile(), "error", terr)
	} else {
		// Set the interface only for a store, so that it never holds a
		// nil pointer.
		d.tokens, tokenStore = store, store
	}
	daemonID, idErr := loadDaemonID(p.DaemonIDFile(), log)
	if idErr != nil {
		log.Warn("the daemon has no daemon ID", "path", p.DaemonIDFile(), "error", idErr)
	}

	// The tasks. A folder that does not open stops only the tasks.
	var taskService server.TaskService
	if svc, terr := tasks.New(mctx, tasks.Options{
		Sandboxes: d.manager, Dir: p.TasksDir(), Settings: d.live.Get, Logger: log.With("part", "tasks"),
		Ended: func(t *tasks.Task) { d.notifier.TaskEnded(endOfTask(t)) },
	}); terr != nil {
		log.Error("the tasks do not open; the API refuses them", "path", p.TasksDir(), "error", terr)
	} else {
		d.tasks, taskService = svc, svc
	}

	d.handler, err = server.New(server.Options{
		Manager:        d.manager,
		Policy:         d.policy,
		Approvals:      d.appr,
		Audit:          d.audit,
		Secrets:        d.store,
		Bus:            d.bus,
		Settings:       d.live,
		Paths:          p,
		Drivers:        d.drivers,
		DefaultBackend: defaultBackend(d.manager),
		CheckBackend:   d.manager.CheckBackend,
		Logger:         log.With("part", "api"),
		// The same store as the gateway and the manager.
		CustomSecrets: custom,
		// The same refused secrets as the gateway.
		Rejections: rejections,
		// The check of a secret uses the upstream proxy and the upstream CA,
		// as the requests of the gateway do.
		VerifyClient: oauthClient(proxy, roots),
		// POST /v1/system/shutdown stops the daemon as SIGTERM does.
		// Windows has no SIGTERM.
		Shutdown: d.requestStop,
		// POST /v1/system/reload does the same as SIGHUP.
		Reload:      func() server.ReloadReport { return d.reload("api") },
		SystemProxy: d.sysProxy.describe,
		RestartKeys: func() []string { return changedRestartKeys(d.started, d.live.Get()) },
		LogLevel:    func() *slog.LevelVar { return d.logLevel },
		// The OAuth logins on the host (secret login) and the revoke of
		// an OAuth record at secret rm.
		OAuth: om,
		// GET /v1/policy/connections.
		Connections: gw,
		// The size of the cache of the mirror (system info, df) and
		// DELETE /v1/system/mirror.
		Mirror: d.mirror,
		// GET /v1/kits/grants and DELETE /v1/kits/grants/{id}.
		KitGrants: kitGrants,
		// The routes /v1/skills.
		Skills: skillStore,
		// GET /v1/policy/org and POST /v1/policy/org/reload.
		Org: d.org,
		// The tokens of the API, and SystemInfo.daemon_id.
		Tokens:   tokenStore,
		DaemonID: daemonID,
		// The MCP server definitions and the MCP state of the sandboxes.
		// The OAuth logins of the MCP servers come from the same service.
		MCP:       mcpService,
		MCPLogins: mcpLogins,
		// GET /v1/system/remote and the client bundles of the TLS
		// listener.
		Remote: d.remote,
		// GET /v1/system/plugins.
		Plugins: d.plugins,
		// GET /v1/system/sinks and the sink credentials.
		Sinks: d.sinks,
		// /v1/tasks.
		Tasks: taskService,
		// The notifications of SystemInfo, and the desktop app that shows
		// them.
		Notifications: d.notifier,
		// GET /v1/usage and the budgets.
		Usage: d.usage,
	})
	if err != nil {
		return nil, fmt.Errorf("make the API server: %w", err)
	}
	return d, nil
}

// daemonIDDigits is the length of a daemon ID: 32 hexadecimal digits.
const daemonIDDigits = 32

// loadDaemonID returns the ID of the daemon in the file at path. When the
// file is missing, it makes the file with a new random ID and mode 0600.
// When the file does not hold a valid ID, it logs a warning and replaces
// the file.
func loadDaemonID(path string, log *slog.Logger) (string, error) {
	id, err := readDaemonID(path)
	switch {
	case err == nil:
		return id, nil
	case errors.Is(err, fs.ErrNotExist):
	default:
		log.Warn("the daemon ID file is not valid; the daemon makes a new ID", "path", path, "error", err)
		if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			return "", fmt.Errorf("remove the daemon ID file: %w", rerr)
		}
	}
	var b [daemonIDDigits / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("make a daemon ID: %w", err)
	}
	id = hex.EncodeToString(b[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("make the folder of the daemon ID file: %w", err)
	}
	// O_EXCL: never write through a file or a link that is there now.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("make the daemon ID file: %w", err)
	}
	_, werr := f.WriteString(id + "\n")
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("write the daemon ID file: %w", werr)
	}
	return id, nil
}

// readDaemonID reads the daemon ID file at path. It reads at most 128
// bytes, and it refuses a file that is not a regular file or that does
// not hold 32 lower-case hexadecimal digits.
func readDaemonID(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("the daemon ID file is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	// The file that is open must be the file that Lstat saw, not a link
	// that took its place.
	if ofi, err := f.Stat(); err != nil || !os.SameFile(fi, ofi) {
		return "", errors.New("the daemon ID file changed while the daemon read it")
	}
	data, err := io.ReadAll(io.LimitReader(f, 128))
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if len(id) != daemonIDDigits || strings.Trim(id, "0123456789abcdef") != "" {
		return "", errors.New("the daemon ID file does not hold 32 hexadecimal digits")
	}
	return id, nil
}

// approvalTimeout returns the current approval timeout.
func (d *daemon) approvalTimeout() time.Duration {
	return d.live.Get().Approvals.Wait()
}

// close closes the parts in the reverse order. Sandboxes keep running.
func (d *daemon) close() {
	// A reload that runs ends first, and no other reload starts: it uses
	// the parts that close removes.
	d.reloadMu.Lock()
	d.closing = true
	d.reloadMu.Unlock()
	if d.notifierStop != nil {
		d.notifierStop()
		d.notifierStop = nil
	}
	// Before the manager: the attempts of the tasks use it. Their commands
	// run on.
	if d.tasks != nil {
		_ = d.tasks.Close()
		d.tasks = nil
	}
	// Before the manager: the MCP gateway closes its upstreams, and so
	// stops the processes in the helper sandboxes.
	if d.mcp != nil {
		if err := d.mcp.Close(); err != nil {
			d.log.Warn("close the MCP gateway", "error", err)
		}
	}
	if d.manager != nil {
		if err := d.manager.Close(); err != nil {
			d.log.Warn("close the sandbox manager", "error", err)
		}
		d.manager = nil
	}
	if d.mgrClose != nil {
		d.mgrClose()
		d.mgrClose = nil
	}
	// After the manager: the plug-ins stop, and their sandboxes keep
	// running.
	if d.plugins != nil {
		d.plugins.close()
		d.plugins = nil
	}
	// After the manager: the sandboxes stop using the mirror. The cache
	// stays on disk.
	if d.mirror != nil {
		if err := d.mirror.Close(); err != nil {
			d.log.Warn("close the registry mirror", "error", err)
		}
		d.mirror = nil
	}
	// After the manager: its Close stops the watches of all sandboxes.
	if d.fsrc != nil {
		if err := d.fsrc.Close(); err != nil {
			d.log.Warn("close the host file watcher", "error", err)
		}
		d.fsrc = nil
	}
	d.org.close()
	// After the manager: its Close ends the connections of the sandboxes. The
	// gateways and the audit log then write the records that they only counted,
	// before the sinks close, so that the sinks get them too.
	if d.mcp != nil {
		d.mcp.FlushRecords()
		d.mcp = nil
	}
	if d.gw != nil {
		d.gw.FlushRecords()
		d.gw = nil
	}
	// After the manager: no sandbox sends more requests. Before the sinks: an
	// alert of a budget goes to them.
	if d.usage != nil {
		if err := d.usage.Close(); err != nil {
			d.log.Warn("save the usage of the agents", "error", err)
		}
		d.usage = nil
	}
	if d.audit != nil {
		if err := d.audit.Close(); err != nil {
			d.log.Warn("close the audit log", "error", err)
		}
		d.audit = nil
	}
	// After the other parts: the sinks send the last events.
	if d.sinks != nil {
		d.sinks.close()
		d.sinks = nil
	}
	// After the API: write the last-use times of the tokens.
	if d.tokens != nil {
		if err := d.tokens.Flush(); err != nil {
			d.log.Warn("save the token file", "error", err)
		}
		d.tokens = nil
	}
}

// openMCP opens the MCP server definitions in p.MCPFile() and returns the
// MCP gateway. It returns nil when the file does not open or the gateway
// does not start: the daemon then runs with no MCP gateway. The gateway of
// the sandboxes denies the MCP requests, and the MCP endpoints of the API
// answer 503 until the daemon starts again with a good file.
func openMCP(p paths.Paths, opts mcpgw.ServiceOptions, log *slog.Logger) *mcpgw.Service {
	defs, err := mcpdef.Open(p.MCPFile())
	if err != nil {
		log.Error("the MCP server definitions do not open; the MCP gateway is off until you correct the file and restart the daemon",
			"path", p.MCPFile(), "error", err)
		return nil
	}
	opts.Definitions = defs
	svc, err := mcpgw.NewService(opts)
	if err != nil {
		log.Error("the MCP gateway did not start", "error", err)
		return nil
	}
	log.Info("MCP gateway is ready", "servers", defs.Count())
	return svc
}

// openMirror opens the registry mirror with its cache in p.MirrorDir(). It
// returns nil when the cache does not open: the daemon then runs with no
// mirror, and Docker Engine in the sandboxes pulls from the registries
// itself, through the policy. The mirror uses the registry credentials of
// the host only when the settings and the organisation policy (org) let
// it. A builder sandbox gets the images of local first.
func openMirror(p paths.Paths, settings func() config.Settings, org func() *orgpolicy.Constraints, local mirror.LocalImages, log *slog.Logger) *mirror.Mirror {
	m, err := mirror.Open(mirror.Options{
		Dir:      p.MirrorDir(),
		MaxBytes: func() int64 { return settings().MirrorMaxBytes() },
		HostCredentials: func() bool {
			return settings().MirrorHostCredentials() && org().MirrorHostCredentialsAllowed()
		},
		Upstreams: mirrorUpstreams(settings),
		Local:     local,
		Logger:    log,
	})
	if err != nil {
		log.Warn("the registry mirror is off, because its cache does not open; sandboxes pull images from the registries themselves", "error", err)
		return nil
	}
	return m
}

// fileEventSource makes the host file watcher of the daemon. It returns nil
// when the host has no file watcher: then no sandbox gets the replay of
// host file events, and the daemon runs on.
func fileEventSource(log *slog.Logger) fsevents.Source {
	src, err := newFSEvents()
	switch {
	case errors.Is(err, fsevents.ErrUnsupported):
		log.Info("host file events are not supported on this OS; programs in sandboxes that watch files do not see host changes")
		return nil
	case err != nil:
		log.Warn("cannot start the host file watcher; programs in sandboxes that watch files do not see host changes", "error", err)
		return nil
	}
	return src
}

// decisionHooks makes the decision hooks of the settings.
func decisionHooks(s config.Settings, log *slog.Logger) []policy.DecisionHook {
	var hooks []policy.DecisionHook
	for _, h := range s.DecisionHooks {
		switch {
		case h.Exec != "":
			hooks = append(hooks, policy.LogHook(policy.NewExecHook(h.Exec, h.Timeout.D()), log))
			log.Info("decision hook", "exec", h.Exec)
			// The hook checks its program before each run and abstains
			// when the program is not safe. Tell this at the start, and
			// not only at the first decision.
			if _, err := policy.CheckHookFile(h.Exec); err != nil {
				log.Warn("decision hook: the program is not safe to run, so the hook does not decide", "exec", h.Exec, "error", err, "hint", policy.HookFileHint)
			}
		case h.URL != "":
			hooks = append(hooks, policy.LogHook(policy.NewHTTPHook(h.URL, h.Timeout.D()), log))
			log.Info("decision hook", "url", redactURL(h.URL))
		}
	}
	return hooks
}

// redactURL removes the user information and the query of a URL for the
// log, because they can hold a token.
func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "(not a valid URL)"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// oauthClient returns the HTTP client of the OAuth refresh requests. It
// uses the upstream proxy and the upstream roots of the gateway, so that a
// refresh works where the gateway works.
func oauthClient(proxy func(*url.URL) (*url.URL, error), roots *x509.CertPool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = func(r *http.Request) (*url.URL, error) { return proxy(r.URL) }
	tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: tr}
}

// registryTransport returns the HTTP transport of the pulls of templates and
// kits, and of the downloads of the agents of the official templates. It
// uses the upstream proxy and the upstream roots of the gateway, so that a
// pull works where the gateway works. With the proxy of the settings, the
// pulls use network.no_proxy and also NO_PROXY of the daemon. A registry on
// the loopback address never uses a proxy.
func registryTransport(settings func() config.Settings, proxy func(*url.URL) (*url.URL, error), roots *x509.CertPool) http.RoundTripper {
	tr := registry.DefaultTransport.(*http.Transport).Clone()
	noProxy := httpproxy.FromEnvironment().NoProxy
	tr.Proxy = func(r *http.Request) (*url.URL, error) {
		n := settings().Network
		s := n.UpstreamProxy
		if s == "" {
			return proxy(r.URL)
		}
		c := httpproxy.Config{HTTPProxy: s, HTTPSProxy: s, NoProxy: strings.Join(append([]string{noProxy}, n.NoProxy...), ",")}
		return c.ProxyFunc()(r.URL)
	}
	tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return tr
}

// errNoSandboxManager tells that the OAuth manager needs the sandbox
// manager before the daemon made it.
var errNoSandboxManager = errors.New("the sandbox manager is not ready")

// sandboxLink gives the OAuth manager the sandbox manager, which the daemon
// makes after the OAuth manager. Before set, it opens no redirect forward
// and sends no agent files.
type sandboxLink struct {
	m atomic.Pointer[sandbox.Manager]
}

// set gives the link the sandbox manager.
func (l *sandboxLink) set(m *sandbox.Manager) { l.m.Store(m) }

// OpenRedirect implements oauth.Redirector with
// sandbox.Manager.OpenRedirect.
func (l *sandboxLink) OpenRedirect(ctx context.Context, sb string, port uint16, v6 bool) (func(), error) {
	m := l.m.Load()
	if m == nil {
		return nil, errNoSandboxManager
	}
	return m.OpenRedirect(ctx, sb, port, v6)
}

// pushAgentFiles sends the agent files of the sandbox to its guest
// (sandbox.Manager.PushAgentFiles).
func (l *sandboxLink) pushAgentFiles(ctx context.Context, sb string) error {
	m := l.m.Load()
	if m == nil {
		return errNoSandboxManager
	}
	return m.PushAgentFiles(ctx, sb)
}

// upstreamRoots returns the system roots and the certificates of the
// upstream CA file of the settings. It also returns the certificates of the
// file as PEM, with nothing else, for the guests.
func upstreamRoots(caFile string) (*x509.CertPool, []byte, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if caFile == "" {
		return pool, nil, nil
	}
	f, err := os.Open(caFile)
	if err != nil {
		return nil, nil, fmt.Errorf("read network.upstream_ca_file of the settings: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUpstreamCAFile+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read network.upstream_ca_file of the settings: %w", err)
	}
	if len(data) > maxUpstreamCAFile {
		return nil, nil, fmt.Errorf("network.upstream_ca_file %s is larger than %d bytes", caFile, maxUpstreamCAFile)
	}
	var out []byte
	for rest := data; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			continue
		}
		pool.AddCert(cert)
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.Bytes})...)
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("network.upstream_ca_file %s has no PEM certificate", caFile)
	}
	return pool, out, nil
}

// upstreamProxy returns the proxy function of the gateway: the proxy of the
// settings when it is set, else the proxy of the daemon environment
// (HTTPS_PROXY, HTTP_PROXY and NO_PROXY), else the proxy sys of the system
// settings (upstreamProxyOS, only on macOS and Windows). A host of
// network.no_proxy gets none of them, and a loopback address gets no proxy:
// it is this computer, for example an MCP server. It reads the settings at
// each call, so a reload changes the proxy. It refuses a proxy of the
// settings with a scheme that the gateway does not support, and such a proxy
// of the environment when the settings have no proxy.
func upstreamProxy(settings func() config.Settings, sys *sysProxyCache) (func(*url.URL) (*url.URL, error), error) {
	envCfg := httpproxy.FromEnvironment()
	env := envCfg.ProxyFunc()
	// With no proxy variables, the gateway uses the proxy of the system
	// settings of the user, when the system has one (macOS and Windows). A
	// daemon that the system starts at login has no proxy variables.
	if envCfg.HTTPProxy == "" && envCfg.HTTPSProxy == "" && sys != nil {
		env = sys.proxyFor
	}
	if s := settings().Network.UpstreamProxy; s != "" {
		if _, err := parseProxyURL(s); err != nil {
			return nil, err
		}
	} else if err := checkEnvProxy(env); err != nil {
		return nil, err
	}
	var (
		mu     sync.Mutex
		cached string
		curl   *url.URL
		cerr   error
		direct noProxyList
	)
	return func(u *url.URL) (*url.URL, error) {
		n := settings().Network
		if loopbackURL(u) || direct.has(n.NoProxy, u) {
			return nil, nil
		}
		s := n.UpstreamProxy
		if s == "" {
			return env(u)
		}
		mu.Lock()
		defer mu.Unlock()
		if s != cached {
			cached = s
			curl, cerr = parseProxyURL(s)
		}
		return curl, cerr
	}, nil
}

// parseProxyURL checks network.upstream_proxy of the settings. The settings
// file has the same check (config.Settings.Validate), so a reload keeps the
// old settings when the proxy is not valid.
func parseProxyURL(s string) (*url.URL, error) { return config.ParseUpstreamProxy(s) }

// envProxyProbes are the URLs that checkEnvProxy gives to the proxy function
// of the environment: one for HTTPS_PROXY and one for HTTP_PROXY.
var envProxyProbes = []string{"https://sandpit-proxy-check.invalid/", "http://sandpit-proxy-check.invalid/"}

// checkEnvProxy checks the proxy of the daemon environment. The error names
// only the scheme, because the variable can hold a password.
func checkEnvProxy(env func(*url.URL) (*url.URL, error)) error {
	for _, raw := range envProxyProbes {
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		pu, err := env(u)
		if err != nil {
			return errors.New("the proxy of the daemon environment (HTTPS_PROXY or HTTP_PROXY) is not a valid URL; use for example http://proxy.example.com:3128")
		}
		if pu == nil {
			continue
		}
		if !config.ValidProxyScheme(pu.Scheme) {
			return fmt.Errorf("the proxy of the daemon environment (HTTPS_PROXY or HTTP_PROXY) uses the scheme %s://; the gateway supports http://, https:// and socks5h:// proxies", pu.Scheme)
		}
	}
	return nil
}

// defaultBackend returns the function that gives the backend of a new
// sandbox for the system information (sandbox.Manager.DefaultBackend). The
// value auto selects a backend by the cached checks of the manager. The
// function keeps mgr, because close sets daemon.manager to nil while a
// request can still run.
func defaultBackend(mgr *sandbox.Manager) func() string {
	return func() string {
		ctx, cancel := context.WithTimeout(context.Background(), defaultBackendTimeout)
		defer cancel()
		return mgr.DefaultBackend(ctx)
	}
}

// noUnpacker is the template unpacker on a host with no backend.
type noUnpacker struct{}

func (noUnpacker) UnpackLayers(context.Context, []string, string) error {
	return errNoBackend
}

// unpacker returns the template unpacker: the gVisor driver, else the
// first driver by name that starts a sandbox from an unpacked root file
// system. A driver that starts a sandbox from a base disk
// (backend.DiskImager) never unpacks layers on the host: its UnpackLayers
// always fails, and the store makes its base disk with a builder VM.
func unpacker(drivers map[string]backend.Driver) templates.Unpacker {
	if d := drivers["gvisor"]; d != nil {
		return d
	}
	names := slices.Sorted(maps.Keys(drivers))
	for _, n := range names {
		d := drivers[n]
		if di, ok := d.(backend.DiskImager); d != nil && (!ok || !di.UsesBaseDisk()) {
			return d
		}
	}
	return noUnpacker{}
}

// serve listens on the socket and serves the API until a stop.
func (d *daemon) serve(ctx context.Context, inst *instance, logHandler slog.Handler, sigs <-chan os.Signal) error {
	ln, err := listen(d.paths.Socket())
	if err != nil {
		return err
	}
	inst.socketMade = true
	// The peer check refuses another user. On Windows, it also refuses a
	// process of this user with a restricted token, an AppContainer token
	// or an integrity level below Medium, for example the jailed helper
	// of a sandbox.
	pl := &peercred.Listener{Listener: ln, OnReject: func(err error) {
		d.log.Warn("refused an API connection: the peer is not this user with full access", "error", err)
	}}

	baseCtx, cancelBase := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelBase()
	// One HTTP server for each listener, all with the same handler. Each
	// connection of the local socket is local: a request with no token
	// gets the admin scope. Each request on the remote socket, on the TLS
	// listener and on the HTTP listener needs a token.
	listeners := []apiListener{{ln: pl, transport: server.TransportLocal}}
	if d.remote != nil {
		listeners = append(listeners, d.remote.listeners()...)
		defer d.remote.close()
	}
	servers := make([]*http.Server, 0, len(listeners))
	serveErr := make(chan error, len(listeners))
	for _, l := range listeners {
		errLog := slog.NewLogLogger(logHandler, slog.LevelWarn)
		if l.tls {
			errLog = tlsErrorLog(logHandler)
		}
		srv := &http.Server{
			Handler:           d.handler,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       2 * time.Minute,
			MaxHeaderBytes:    64 << 10,
			ErrorLog:          errLog,
			BaseContext:       func(net.Listener) context.Context { return baseCtx },
			ConnContext:       server.ConnContext(l.transport),
		}
		// At a stop, end the event streams and the attach sessions,
		// which never end by themselves.
		srv.RegisterOnShutdown(cancelBase)
		servers = append(servers, srv)
		go func() {
			if err := srv.Serve(l.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				serveErr <- fmt.Errorf("%s listener: %w", l.transport, err)
				return
			}
			serveErr <- http.ErrServerClosed
		}()
	}
	d.log.Info("the API listens", "socket", d.paths.Socket())
	// With Type=notify, systemd waits for READY=1 before it sends a reload
	// (SIGHUP) or counts the start as done.
	d.notify("READY=1")

	var result error
loop:
	for {
		select {
		case <-ctx.Done():
			d.log.Info("stop requested")
			break loop
		case <-d.apiStop:
			d.log.Info("stop requested over the API (POST /v1/system/shutdown)", "cause", "api")
			break loop
		case err := <-serveErr:
			if !errors.Is(err, http.ErrServerClosed) {
				result = fmt.Errorf("serve the API: %w", err)
			}
			break loop
		case sig := <-sigs:
			if sig == syscall.SIGHUP {
				d.reload("SIGHUP") // The log has the result.
				continue
			}
			d.log.Info("stop signal", "signal", sig.String())
			break loop
		}
	}

	d.notify("STOPPING=1")
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	// All servers stop together, in the same time limit.
	var wg sync.WaitGroup
	for _, srv := range servers {
		wg.Go(func() {
			if err := srv.Shutdown(sctx); err != nil {
				d.log.Warn("the API did not stop in time; closing the open connections", "error", err)
				_ = srv.Close()
			}
		})
	}
	wg.Wait()
	return result
}

// restartKeys are the settings that the daemon reads only at start.
// decision_hooks go into the policy engine and network.upstream_ca_file
// goes into the gateway when the daemon starts, and these parts have no
// way to change them later. The daemon opens the remote socket
// (remote.ssh), the TLS listener (the remote.tls keys) and the HTTP listener
// (the remote.http keys), and starts the driver plug-ins (drivers.plugins),
// only when it starts.
var restartKeys = []struct {
	key  string
	same func(a, b config.Settings) bool
}{
	{"decision_hooks", func(a, b config.Settings) bool { return slices.Equal(a.DecisionHooks, b.DecisionHooks) }},
	{"network.upstream_ca_file", func(a, b config.Settings) bool { return a.Network.UpstreamCAFile == b.Network.UpstreamCAFile }},
	{"remote.ssh", func(a, b config.Settings) bool { return a.RemoteSSHEnabled() == b.RemoteSSHEnabled() }},
	{"remote.tls", func(a, b config.Settings) bool { return a.Remote.TLS.Equal(b.Remote.TLS) }},
	{"remote.http", func(a, b config.Settings) bool { return a.Remote.HTTP == b.Remote.HTTP }},
	{"drivers.plugins", func(a, b config.Settings) bool {
		return slices.EqualFunc(a.Drivers.Plugins, b.Drivers.Plugins, config.DriverPlugin.Equal)
	}},
}

// changedRestartKeys returns the restart keys that differ between a and b.
func changedRestartKeys(a, b config.Settings) []string {
	var out []string
	for _, k := range restartKeys {
		if !k.same(a, b) {
			out = append(out, k.key)
		}
	}
	return out
}
