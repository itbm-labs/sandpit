package sandbox

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/diskcopy"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/fsevents"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/guardstore"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/history"
	"github.com/itbm-labs/sandpit/internal/hosttz"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/mirror"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/sshagent"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	"github.com/itbm-labs/sandpit/internal/templates/agentversions"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Timeouts and intervals. The manager copies them, so that tests can change
// them for one manager.
const (
	defaultStartTimeout = 60 * time.Second
	defaultStopTimeout  = 10 * time.Second
	defaultDiskInterval = 30 * time.Second
	// diskMinInterval is the shortest wait between two disk checks of a
	// running sandbox. The checks come this often when the disk grows fast
	// near its limit.
	diskMinInterval = 2 * time.Second
	// diskStopTimeout is the stop timeout when a running sandbox uses
	// more disk than its limit.
	diskStopTimeout    = time.Second
	defaultHookTimeout = 30 * time.Second
	// removeStopTimeout is the stop timeout of a forced remove. It is
	// short, because the user asked for the end of the sandbox. It is not
	// 0, so that a program can finish a write to the workspace on the host.
	removeStopTimeout = time.Second
	// closeWait is the time that Close waits for running operations.
	closeWait = 15 * time.Second
	// usageTTL is the age of a cached disk usage value that Get and List
	// use. It is longer than the interval of the disk check of a running
	// sandbox, so that Get seldom waits for a measurement.
	usageTTL = 2 * defaultDiskInterval
	// usageWait limits the time that Get waits for a disk usage
	// measurement. Then it uses the cached value.
	usageWait = 3 * time.Second
	// measureTimeout limits one disk usage measurement. The guest controls
	// the number of files on its disk.
	measureTimeout = 5 * time.Minute
	// defaultPullTimeout limits a template pull.
	defaultPullTimeout = time.Hour
	// opKeep is the time that a finished operation stays.
	opKeep = time.Hour
	// maxOps limits the number of operations that the manager keeps.
	maxOps = 10000
	// opProgressGap is the shortest time between the start of a wait for an
	// operation and the answer after a change of only the progress text.
	opProgressGap = 100 * time.Millisecond
)

// gatewayAPI is the part of the gateway that the manager uses. Tests
// replace it.
type gatewayAPI interface {
	Serve(ctx context.Context, sb *gateway.Sandbox, sess *helperproto.Session) error
	Forget(sandboxID string)
}

// entry is one sandbox of the manager.
type entry struct {
	// sb, ag, rt, execs, gone and the usage fields are guarded by
	// manager.mu.
	sb    *Sandbox
	ag    agentState
	rt    *runtime
	execs map[string]*execEntry
	gone  bool
	// terminal is the terminal of the agent session (terminal.go), or nil.
	// It is guarded by manager.mu, and nobody changes the map.
	terminal map[string]string
	// agentCmd is the command of the last start of the agent session with
	// the arguments of one run (agentrun.go), or nil. It is guarded by
	// manager.mu, and nobody changes the slice.
	agentCmd []string

	usage   int64
	usageAt time.Time
	// usageDone is not nil while a disk usage measurement runs. It closes
	// when the measurement ends.
	usageDone chan struct{}
	// diskLevel is the last alert level of the disk use (diskLevel).
	diskLevel int
	// users is the number of clients that use the sandbox now
	// (activity.go).
	users int

	// logs are the logs of the sandbox (logs.go), or nil. It is guarded by
	// manager.mu.
	logs *logBook

	// cancelPull stops the template pull of the running operation, or is
	// nil. removeWanted is true while a forced remove waits for the
	// operation lock; a new pull then does not start.
	cancelPull   context.CancelCauseFunc
	removeWanted bool
	// cancelBoot stops the part of a start after the guest boots: the kit
	// phases (kitphase.go) and the clone (clone.go). Else it is nil. A
	// stop and a forced remove use it. stopWaits counts the stops that
	// wait for the operation lock; while it is not 0, no kit phase and no
	// clone starts (bootContext).
	cancelBoot context.CancelCauseFunc
	stopWaits  int

	// lock serialises the operations of the sandbox. It has a capacity of
	// one.
	lock chan struct{}
	// saveMu serialises the writes of the state file.
	saveMu sync.Mutex
	// portsMu serialises the changes of the published ports and of their
	// listeners (ports.go). Take it before manager.mu.
	portsMu sync.Mutex

	// review is the review state of a sandbox in review mode, with the
	// records of the applied and the discarded changes (reviewmode.go), or
	// nil. It is guarded by manager.mu, and nobody changes the State that
	// it points to: a change makes a new State (updateReview).
	review *review.State
	// reviewLock serialises the changes of the review state and of its
	// file. It has a capacity of one. Take it after the operation lock
	// and before manager.mu.
	reviewLock chan struct{}

	// cloneLock serialises the checks of the clone of a sandbox in clone
	// mode (clonesync.go). It has a capacity of one. Take it after the
	// operation lock. cloneHost is the last count of the commits on the
	// host. It is guarded by manager.mu.
	cloneLock chan struct{}
	cloneHost cloneHostCounts

	// hostMu serialises the checks of the host files (hostfiles.go), and
	// guards hostChecked, the time of the last one.
	hostMu      sync.Mutex
	hostChecked time.Time
	// guardNotes are the warnings for the alerts that the guard store has no
	// room for, and that no client showed yet (noteUnkept). It is guarded by
	// manager.mu.
	guardNotes []string

	// helper is the use of a helper sandbox (mcphelper.go), or nil. It is
	// guarded by manager.mu.
	helper *helperUse

	// leaseUntil is the end of the lease of a builder sandbox, and
	// leaseTimer fires at that time (builder.go). Both are guarded by
	// manager.mu.
	leaseUntil time.Time
	leaseTimer *time.Timer

	// kit is the kit state of a sandbox with kits (kits.go), or nil. It is
	// nil also when kit.json is missing or not valid; the sandbox then
	// cannot start until a recreate. kitRun is the kit plan of the running
	// start, or nil. Both are guarded by manager.mu, and nobody changes the
	// values that they point to.
	kit    *kits.KitState
	kitRun *kitRun

	// cps are the checkpoints, the oldest first (checkpoint.go). They are
	// guarded by manager.mu, and nobody changes a slice or a file of it: a
	// change makes a new slice. cpLock guards the checkpoint folder. It has
	// a capacity of one. Take it after the operation lock and before the
	// review lock. cpCancel stops the work that holds cpLock and not the
	// operation lock, or is nil. cpClosing tells that a remove waits for
	// cpLock (sharedCheckpoints).
	cps       []*checkpointFile
	cpLock    chan struct{}
	cpCancel  context.CancelCauseFunc
	cpClosing bool
}

// The manager gives InspectKit the surface of the stored grant.
var _ kitGrantSource = (*manager)(nil)

func newEntry(sb *Sandbox, ag agentState) *entry {
	return &entry{sb: sb, ag: ag, lock: make(chan struct{}, 1), reviewLock: make(chan struct{}, 1), cloneLock: make(chan struct{}, 1), cpLock: make(chan struct{}, 1), execs: map[string]*execEntry{}}
}

type manager struct {
	paths    paths.Paths
	settings func() config.Settings
	drivers  map[string]backend.Driver
	tpl      *templates.Store
	pol      *policy.Engine
	sec      secrets.Store
	custom   customStore
	accounts *secrets.Accounts
	portReg  *portfwd.Registry
	// reservedPort is Options.ReservedPort, or nil.
	reservedPort func(ip netip.Addr, port uint16) bool
	bus          *events.Bus
	gw           gatewayAPI
	caPEM        []byte
	log          *slog.Logger
	// signConfirmer is Options.SignConfirmer (sshagent.go).
	signConfirmer func(sandbox string) sshagent.Confirmer
	// fsrc is Options.FileEvents (fsevents.go), or nil.
	fsrc fsevents.Source
	// oauth is Options.OAuth (oauthfiles.go), or nil.
	oauth OAuthHooks
	// mcpServers is Options.MCPServers.
	mcpServers func(sandbox, agent string) bool
	// mcpServerNames is Options.MCPServerNames.
	mcpServerNames func(scope string) []string
	// oauthAll is Options.OAuthPlaceholders (save.go), or nil.
	oauthAll func() []string
	// mirror is Options.Mirror (lifecycle.go), or nil.
	mirror *mirror.Mirror
	// agents is Options.Agents (useragents.go), or nil.
	agents *agentdef.Store
	// modelProxy and modelRoots are Options.UpstreamProxy and
	// Options.UpstreamRoots (model.go), or nil.
	modelProxy func(*url.URL) (*url.URL, error)
	modelRoots *x509.CertPool
	// agentBuildTimeout limits a build of the template of an agent file
	// (agentbuild.go). Tests change it.
	agentBuildTimeout time.Duration

	// ctx ends at Close. Operations and background loops use it.
	ctx    context.Context
	cancel context.CancelFunc
	// wg counts operations and background goroutines.
	wg sync.WaitGroup
	// rtWG counts the goroutines of runtimes.
	rtWG sync.WaitGroup

	mu     sync.Mutex
	closed bool
	byID   map[string]*entry
	byName map[string]*entry

	// repoMu serialises the changes that the manager makes to the config
	// of host Git repositories (changeRepoConfig in clone.go). Git does
	// not wait for the lock file of a config file, so two changes of one
	// repository at the same time could fail.
	repoMu sync.Mutex
	// cloneHold is the function of SetCloneHold, or nil. m.mu guards it.
	cloneHold func(sb *Sandbox) string

	// guards keeps the alerts of the workspace guards (guard.go). guardMu
	// serialises the restores, and baselineMu the changes of the baseline
	// files of the Git guard (gitbaseline.go).
	guards     *guardstore.Store
	guardMu    sync.Mutex
	baselineMu sync.Mutex
	// subIDPlan has the subordinate IDs of the user (subIDs).
	subIDOnce sync.Once
	subIDPlan userns.Plan
	subIDErr  error

	opMu sync.Mutex
	ops  map[string]*Operation
	// opCancels holds the cancel function of the context of each
	// operation that runs, by operation ID (hostops.go). Guarded by opMu.
	opCancels map[string]context.CancelCauseFunc
	// opChange closes at the next change of an operation (waitOperation).
	// Guarded by opMu.
	opChange chan struct{}

	// present has the terminals that are attached to the agents
	// (presence.go).
	present presence

	// hist holds the conversations of the agents (history.go).
	hist *history.Store

	checkMu sync.Mutex
	checks  map[string]*checkState

	// kitGrants is Options.KitGrants, and askKit is Options.AskKit
	// (kitgrants.go). Both can be nil.
	kitGrants *kits.GrantStore
	askKit    KitAsker
	// skills is Options.Skills (skills.go), or nil.
	skills SkillSource
	// transport is Options.Transport, or nil.
	transport http.RoundTripper
	// org is Options.Org (create.go), or nil.
	org func() *orgpolicy.Constraints

	// helperLocks are the locks of EnsureHelper, by parent ID and server
	// name. helperJobs are the IDs of the helpers that the helper check
	// stops or removes. Both are guarded by mu. helperKick asks the helper
	// loop for a check now (mcphelper.go).
	helperLocks map[string]*keyLock
	helperJobs  map[string]bool
	helperKick  chan struct{}

	// trimMu serialises the trims of the build cache (builder.go).
	trimMu sync.Mutex

	// Values that tests change.
	startTimeout   time.Duration
	pullTimeout    time.Duration
	diskInterval   time.Duration
	clockInterval  time.Duration
	useInterval    time.Duration
	hookTimeout    time.Duration
	backoffMin     time.Duration
	backoffMax     time.Duration
	portPace       time.Duration
	uid, gid       int
	gitIdentity    func(context.Context) (string, string)
	timeZone       func() string
	createWorktree func(ctx context.Context, repo string, o workspace.WorktreeOptions) (*workspace.Worktree, error)
	// homeFolders returns the home folders of the check for sensitive
	// folders (sensitive.go).
	homeFolders func(p string) []string
	// userHome returns the home folder with the configuration of the user
	// for the agents (agentconfig.go).
	userHome func() (string, error)
	// protected are the real paths of the Sandpit folders. No mount may
	// hold them or be in them.
	protected []string
	// opHook, when it is not nil, runs at the start of each operation
	// goroutine. Tests use it to change the order of goroutines.
	opHook func(kind, target, opID string)
	// stateWrite replaces a state file (writeState). It is
	// writeFileAtomic. The crash tests set another function: it records the
	// state after each write, or a write fails.
	stateWrite func(file string, data []byte) error
	// portListen, when it is not nil, opens the listeners of the
	// published ports (portfwd.Options.Listen).
	portListen func(ctx context.Context, network, address string) (net.Listener, error)
	// saveTimeout limits a template save (save.go).
	saveTimeout time.Duration
	// diskFree returns the free disk space of the file system of a
	// folder (save.go).
	diskFree func(dir string) (int64, error)
	// canClone tells if a copy in a folder shares the blocks of its source,
	// so that it needs no free disk space (checkpoint.go).
	canClone func(dir string) bool
	// hostDiskEvery is the time between two checks of the free space of
	// the host, and hostDiskLow tells that the user knows that it is low
	// (hostdisk.go). mu guards hostDiskLow.
	hostDiskEvery time.Duration
	hostDiskLow   bool
	// layers makes the layers of the official agent templates
	// (official.go).
	layers layerMaker
	// versions has the versions of the agents, and setAgentVersion is
	// Options.SetAgentVersion, or nil (agentversions.go).
	versions agentVersions
	// extraBases are the base images of create requests (baseimage.go).
	extraBases      []string
	setAgentVersion func(agent, version string) error
	// helperInterval is the interval of the helper check (mcphelper.go).
	helperInterval time.Duration
	// cpLockWait is the time that a removal of a checkpoint waits for
	// another checkpoint operation. cpHook, when it is not nil, runs at each
	// step of a checkpoint, a restore and a fork (checkpoint.go).
	cpLockWait time.Duration
	// reserved are the default names of the forks that run. They are
	// guarded by mu.
	reserved map[string]bool
	cpHook   func(step string)
	// leaseSecond is the length of a second of a lease (builder.go).
	leaseSecond time.Duration
}

func newManager(ctx context.Context, opts Options) (*Manager, error) {
	return newManagerWith(ctx, opts, nil)
}

// newManagerWith is newManager. setup, when it is not nil, changes the
// manager before it loads the state files. Tests use it.
func newManagerWith(ctx context.Context, opts Options, setup func(*manager)) (*Manager, error) {
	if opts.Paths.DataDir == "" || opts.Paths.RuntimeDir == "" {
		return nil, errors.New("sandbox manager: the data and runtime folders are not set")
	}
	m := &manager{
		paths:          opts.Paths,
		settings:       opts.Settings,
		drivers:        map[string]backend.Driver{},
		tpl:            opts.Templates,
		pol:            opts.Policy,
		sec:            opts.Secrets,
		custom:         opts.CustomSecrets,
		accounts:       opts.Accounts,
		portReg:        opts.PortRegistry,
		reservedPort:   opts.ReservedPort,
		bus:            opts.Bus,
		caPEM:          slices.Clone(opts.CACertPEM),
		log:            opts.Logger,
		signConfirmer:  opts.SignConfirmer,
		fsrc:           opts.FileEvents,
		oauth:          opts.OAuth,
		mcpServers:     opts.MCPServers,
		mcpServerNames: opts.MCPServerNames,
		oauthAll:       opts.OAuthPlaceholders,
		mirror:         opts.Mirror,
		byID:           map[string]*entry{},
		byName:         map[string]*entry{},
		ops:            map[string]*Operation{},
		opCancels:      map[string]context.CancelCauseFunc{},
		opChange:       make(chan struct{}),
		checks:         map[string]*checkState{},
		startTimeout:   defaultStartTimeout,
		pullTimeout:    defaultPullTimeout,
		diskInterval:   defaultDiskInterval,
		clockInterval:  defaultClockInterval,
		useInterval:    defaultUseInterval,
		hookTimeout:    defaultHookTimeout,
		backoffMin:     200 * time.Millisecond,
		backoffMax:     5 * time.Second,
		portPace:       portWatchPace,
		gitIdentity:    workspace.GitIdentity,
		timeZone:       hosttz.Name,
		createWorktree: workspace.CreateWorktree,
		stateWrite:     writeFileAtomic,
		homeFolders:    workspace.HomeFolders,
		userHome:       os.UserHomeDir,
		saveTimeout:    defaultSaveTimeout,
		diskFree:       diskspace.Free,
		canClone:       diskcopy.CanClone,
		hostDiskEvery:  defaultHostDiskInterval,
		layers:         agentlayer.New(opts.Transport),
		helperLocks:    map[string]*keyLock{},
		helperJobs:     map[string]bool{},
		helperKick:     make(chan struct{}, 1),
		helperInterval: defaultHelperInterval,
		cpLockWait:     checkpointLockWait,
		reserved:       map[string]bool{},
		leaseSecond:    time.Second,

		agentBuildTimeout: defaultAgentBuildTimeout,
	}
	m.uid, m.gid = hostIDs(hostOS)
	m.kitGrants, m.askKit = opts.KitGrants, opts.AskKit
	m.skills = opts.Skills
	m.transport = opts.Transport
	m.org = opts.Org
	m.agents = opts.Agents
	m.modelProxy, m.modelRoots = opts.UpstreamProxy, opts.UpstreamRoots
	if m.settings == nil {
		m.settings = config.Defaults
	}
	if m.portReg == nil {
		m.portReg = portfwd.NewRegistry()
	}
	if m.log == nil {
		m.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	m.versions = agentversions.Open(opts.Paths.AgentVersionsFile(), agentversions.NewSource(agentlayer.New(opts.Transport)), m.log)
	m.setAgentVersion = opts.SetAgentVersion
	for name, d := range opts.Drivers {
		if d != nil {
			m.drivers[name] = d
		}
	}
	if opts.Gateway != nil {
		m.gw = opts.Gateway
	} else {
		m.gw = dropGateway{}
	}
	folders := []string{opts.Paths.ConfigDir, opts.Paths.DataDir, opts.Paths.StateDir, opts.Paths.RuntimeDir}
	for _, d := range opts.Paths.Earlier {
		if _, err := os.Lstat(d); err == nil {
			folders = append(folders, d)
		}
	}
	for _, d := range folders {
		if d == "" {
			continue
		}
		if abs, err := filepath.Abs(d); err == nil {
			m.protected = append(m.protected, abs)
			if real, err := realpath.Eval(abs); err == nil && real != abs {
				m.protected = append(m.protected, real)
			}
		}
	}
	m.ctx, m.cancel = context.WithCancel(context.WithoutCancel(ctx))
	m.openGuards()
	if setup != nil {
		setup(m)
	}
	if err := os.MkdirAll(m.paths.SandboxesDir(), 0o700); err != nil {
		m.cancel()
		return nil, err
	}
	// The staging folders of the imports that a stopped daemon left
	// (move_import.go).
	m.cleanImportDir()
	m.openHistory()
	if m.tpl != nil {
		m.tpl.SetInUse(m.digestInUse)
		m.tpl.SetSignatureCheck(m.checkPullSignature)
	}
	if err := m.load(ctx); err != nil {
		m.cancel()
		return nil, err
	}
	// Templates that lost their last reference while a sandbox of an
	// earlier daemon used them, and root file systems that no template
	// names.
	m.goBackground(func() {
		m.pruneTemplates()
		m.removeOrphanRootfs()
	})
	// Warm the cache of the backend checks, so that the first create does
	// not wait for a slow check.
	for _, d := range m.drivers {
		m.goBackground(func() { m.checkDriver(m.ctx, d) })
	}
	// The helper sandboxes follow their sandboxes (mcphelper.go).
	m.goBackground(m.helperLoop)
	m.goBackground(m.hostDiskLoop)
	m.goBackground(m.historyLoop)
	// The limit of the build cache can be smaller than at the last run.
	m.goBackground(m.trimBuildCache)
	m.goBackground(m.guardPruneLoop)
	return &Manager{impl: m}, nil
}

// goBackground runs f in a goroutine that Close waits for.
func (m *manager) goBackground(f func()) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		f()
	}()
	return true
}

// load reads the state files, sets the template rules and finds the state
// of each sandbox again.
func (m *manager) load(ctx context.Context) error {
	dirs, err := os.ReadDir(m.paths.SandboxesDir())
	if err != nil {
		return err
	}
	var orphans []string
	// The sandboxes that can be read take their names first.
	unreadable := map[string]error{}
	for _, d := range dirs {
		if !d.IsDir() || !validID(d.Name()) {
			continue
		}
		dir := filepath.Join(m.paths.SandboxesDir(), d.Name())
		sb, ag, err := readState(dir, d.Name())
		if errors.Is(err, fs.ErrNotExist) {
			orphans = append(orphans, d.Name())
			continue
		}
		if err != nil {
			unreadable[d.Name()] = err
			continue
		}
		if other := m.byName[sb.Name]; other != nil {
			unreadable[d.Name()] = fmt.Errorf("the sandbox %s with the ID %s has the same name", sb.Name, other.sb.ID)
			continue
		}
		if sb.Mounts == nil {
			sb.Mounts = []backend.Mount{}
		}
		migrate := false
		if sb.Docker == nil {
			// A state file of an older daemon: the sandbox keeps the
			// Docker setting that its last start used.
			docker := m.settings().DockerEnabled()
			sb.Docker, migrate = &docker, true
		}
		if sb.LastUsedAt.IsZero() {
			sb.LastUsedAt = oldLastUse(dir, sb.CreatedAt)
			migrate = migrate || !sb.LastUsedAt.IsZero()
		}
		m.reservePorts(sb)
		e := newEntry(sb, ag)
		if sb.Mode == ModeReview {
			m.loadReview(e)
		}
		if sb.Kit != nil {
			st, err := readKitState(m.paths.SandboxDataDir(sb.ID), sb)
			if err != nil {
				// The sandbox cannot start until a recreate.
				m.log.Warn("cannot read the kit state of a sandbox", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
			} else {
				// The daemon writes the kit state first, so the summary
				// can be older.
				e.kit = st
				sb.Kit.Refs, sb.Kit.Phase = refRefs(st.Refs), st.Phase
			}
		}
		m.loadCheckpoints(e)
		m.byID[sb.ID] = e
		m.byName[sb.Name] = e
		m.accounts.Set(sb.Name, sb.Accounts)
		if migrate {
			if err := m.save(e); err != nil {
				m.log.Warn("cannot write the sandbox state", "sandbox", sb.Name, "err", err)
			}
		}
	}
	for id, cause := range unreadable {
		m.addUnreadable(id, cause)
	}
	// Take the entries before the first recover, because a recover can start
	// a remove that changes the maps.
	ids := make([]string, 0, len(m.byID))
	for id := range m.byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	entries := make([]*entry, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, m.byID[id])
	}
	stale := m.staleCheckpoints()
	for _, e := range entries {
		m.recover(ctx, e)
		if e.sb.Builder != nil {
			m.recoverBuilder(e)
		}
	}
	// A guest that works answers at once. Then the first answer of the API
	// has its limited features and its published ports.
	m.waitRuntimes(loadWait, entries...)
	if len(orphans) > 0 {
		m.goBackground(func() { m.removeOrphans(orphans) })
	}
	if len(stale) > 0 {
		m.goBackground(func() { m.cleanCheckpoints(stale) })
	}
	m.goBackground(m.removeLostMoves)
	m.goBackground(m.removeOldLogs)
	return nil
}

// oldLastUse returns the last use of a sandbox of an older daemon, which did
// not record it: the time of the last change of its state, for example the
// last stop. It returns zero when the state did not change after the create,
// because the sandbox then never ran.
func oldLastUse(dir string, created time.Time) time.Time {
	fi, err := os.Stat(filepath.Join(dir, stateFileName))
	if err != nil || created.IsZero() || fi.ModTime().Sub(created) < time.Minute {
		return time.Time{}
	}
	return fi.ModTime().UTC()
}

// recover sets the template rules of a loaded sandbox and fixes its state:
// a sandbox whose helper runs is running and gets its sessions again, a
// sandbox whose helper is gone is stopped, and an unfinished create or
// remove is finished or marked as an error.
func (m *manager) recover(ctx context.Context, e *entry) {
	sb, ag := m.snapshot(e)
	if sb.Repair == RepairStateFile {
		return
	}
	m.setTemplateRules(sb.Name, ag.Rules, sb.Model)
	m.addBaselineRun(sb)
	drv := m.drivers[sb.Backend]
	st := backend.Status{State: backend.StateStopped}
	var statusErr error
	if drv != nil {
		s, err := drv.Status(ctx, sb.ID)
		if err != nil {
			m.log.Warn("cannot get the status of a sandbox", "sandbox", sb.Name, "err", err)
			statusErr = err
		} else {
			st = s
		}
	}
	if sb.State == StateRemoving || sb.Setup != nil {
		// A setup sandbox is of no use after the end of its daemon.
		m.log.Info("finishing the removal of a sandbox", "sandbox", sb.Name)
		if _, err := m.startRemove(e, true, nil); err != nil {
			m.log.Warn("cannot finish the removal of a sandbox", "sandbox", sb.Name, "err", err)
		}
		return
	}
	if sb.State == StateCreating && sb.Repair == RepairRemove {
		// The bundle of the import, or the staged copy of the fork, is gone,
		// so nothing can finish the create.
		what := "import"
		if sb.ForkedFrom != nil {
			what = "fork"
		}
		m.log.Info("removing a sandbox whose "+what+" did not finish; try the "+what+" again", "sandbox", sb.Name)
		if _, err := m.startRemove(e, true, nil); err != nil {
			m.log.Warn("cannot remove a sandbox whose "+what+" did not finish", "sandbox", sb.Name, "err", err)
		}
		return
	}
	if sb.State == StateCreating && m.finishCreate(e, sb, ag, drv) {
		return
	}
	// A sandbox that needs a repair does not run.
	if st.State == backend.StateRunning && st.Unreachable && sb.State != StateCreating && sb.Repair == "" {
		m.recoverUnreachable(e, drv, sb)
		return
	}
	restoreErr := ""
	if statusErr == nil && drv != nil && sb.State != StateRemoving {
		// A restore of a checkpoint that did not finish.
		restoreErr = m.recoverRestore(ctx, e, st.State == backend.StateRunning)
	}
	state, msg, startedAt, repair, startAgain, reason := sb.State, sb.Error, sb.StartedAt, sb.Repair, sb.StartAgain && restoreErr == "", ""
	reconnect, unguarded := false, false
	switch {
	case sb.State == StateCreating, sb.State == StateError && sb.Template.Digest == "" && repair == "":
		// An older daemon wrote no marker.
		repair = RepairCreate
		fallthrough
	case repair != "":
		if state != StateError || msg == "" {
			state, msg, startedAt = StateError, stoppedText(repair), time.Time{}
		}
	case drv == nil:
		state, msg, startedAt = StateError, "the backend "+sb.Backend+" is not available", time.Time{}
	case st.State == backend.StateRunning:
		state, msg = StateRunning, ""
		switch {
		case sb.State == StateStopping:
			// The guest can shut down already. resumeStop finishes the
			// stop, and the sandbox keeps the reason of the stop.
			state, msg, reason = StateStopping, sb.Error, sb.StopReason
		case needsClone(sb) || m.kitUnfinished(e, sb):
			// resumeStart finishes the start.
			state = StateStarting
		}
		if state != StateStopping {
			// The last daemon did not stop the sandbox, or it started
			// the sandbox again already. With the mark, a later daemon
			// would start the sandbox although no operation stopped it.
			startAgain = false
		}
		if startedAt.IsZero() {
			startedAt = st.StartedAt.UTC()
		}
		if startedAt.IsZero() {
			startedAt = time.Now().UTC()
		}
		reconnect = true
	case statusErr != nil && !builtinBackend(sb.Backend) &&
		(sb.State == StateRunning || sb.State == StateStarting || sb.State == StateStopping):
		// A driver plug-in that does not run cannot tell if the sandbox
		// stopped, and its helper can still run. So the sandbox is not
		// stopped, and the Git directories keep their baseline for the
		// next start or reconnect.
		state, msg, startedAt = StateError, "the backend "+sb.Backend+" is not available: "+cleanText(statusErr.Error(), maxErrText), time.Time{}
	case sb.State == StateRunning || sb.State == StateStarting || sb.State == StateStopping:
		// The sandbox stopped while no daemon watched its Git
		// directories.
		state, startedAt = StateStopped, time.Time{}
		if st.StopReason != "" {
			reason, msg = endedBy(sb, st)
		}
		unguarded = true
		m.logBook(e).endRun()
	}
	if state != sb.State || msg != sb.Error || !startedAt.Equal(sb.StartedAt) || repair != sb.Repair || startAgain != sb.StartAgain {
		m.log.Info("sandbox state fixed after a restart", "sandbox", sb.Name, "old", sb.State, "state", state)
		m.mu.Lock()
		e.sb.State, e.sb.Error, e.sb.StartedAt, e.sb.Repair, e.sb.StartAgain = state, msg, startedAt, repair, startAgain
		if state != StateStopped || reason != "" {
			e.sb.StopReason = reason
		}
		if state == StateRunning {
			e.sb.History = nil
		}
		e.sb.settle()
		m.mu.Unlock()
		if err := m.save(e); err != nil {
			m.log.Warn("cannot write the sandbox state", "sandbox", sb.Name, "err", err)
		}
	}
	if restoreErr != "" {
		m.update(e, func(s *Sandbox) { s.Error = restoreErr })
	}
	m.alertEnded(sb, reason, msg)
	if unguarded {
		// Restore the Git directories now, before the user runs Git on
		// the host, and not only at the next start. sb has the mounts of
		// the run that ended, and e.sb can have those of an update.
		m.restoreAfterOutage(sb)
		m.endHostFiles(e)
		// In the background: a walk of a large folder can take some seconds.
		m.goBackground(func() { m.giveBackAtStop(m.ctx, e) })
	}
	switch {
	case reconnect || repair != "" || restoreErr != "":
		// A sandbox that needs a repair does not start. The error text of a
		// restore that did not finish names the commands that finish it, and a
		// start would clear it.
	case state == StateStopped && startAgain:
		m.startAgain(e)
	case drv != nil && statusErr == nil && (state == StateStopped || state == StateError):
		// The restart policy (restart.go) and auto-restart@1
		// (kit_restart.go) start the sandbox again later. sb has the state
		// of the state file.
		m.restartAtLoad(e, sb.Name, sb.State)
	}
	// The sessions start after the save, because they can change the state.
	if reconnect {
		if err := m.kitRecovered(ctx, e); err != nil {
			m.stopNoKits(e, drv, sb, asError(err, CodeInternal))
			return
		}
		// The load waits one time for the guests of all sandboxes
		// (waitRuntimes).
		m.openRuntime(e, nil)
		// The kit phases, the clone or the stop that the last daemon did
		// not finish.
		m.resumeStart(e)
		m.resumeStop(e)
	}
}

// recoverUnreachable stops the helper of a loaded sandbox that runs with no
// runtime files. A stop can take some seconds, so it runs in the
// background: the API of the daemon must answer soon after the start, also
// when many sandboxes are in this state. The sandbox has the state stopping
// until then. The state file keeps the state sb, so that the next daemon
// does the same if this one stops first.
func (m *manager) recoverUnreachable(e *entry, drv backend.Driver, sb *Sandbox) {
	m.mu.Lock()
	e.sb.State, e.sb.Error = StateStopping, ""
	m.mu.Unlock()
	m.goBackground(func() {
		if err := lockEntry(m.ctx, e); err != nil {
			return
		}
		defer unlockEntry(e)
		// Another operation, for example a start, can have the sandbox now.
		m.mu.Lock()
		done := e.gone || e.rt != nil || e.sb.State != StateStopping
		m.mu.Unlock()
		if done {
			return
		}
		state, msg, startedAt, ended := StateStopped, "", time.Time{}, true
		ran := sb.State == StateRunning || sb.State == StateStarting || sb.State == StateStopping
		if !ran {
			state, msg, startedAt = sb.State, sb.Error, sb.StartedAt
		}
		if st, err := drv.Status(m.ctx, sb.ID); err == nil && st.State == backend.StateRunning && !m.stopUnreachable(m.ctx, drv, sb, st) {
			if m.ctx.Err() != nil {
				return
			}
			state, startedAt, ended = StateError, time.Time{}, false
			msg = "another program removed the runtime files of the sandbox, and its helper did not stop; try again: sandpit stop " + sb.Name
		}
		m.update(e, func(s *Sandbox) { s.State, s.Error, s.StartedAt = state, msg, startedAt })
		if !ended {
			return
		}
		// The rest is as in recover: no daemon watched the logs and the Git
		// directories, and the sandbox can start again.
		if ran {
			m.logBook(e).endRun()
			m.restoreAfterOutage(sb)
			m.endHostFiles(e)
			m.giveBackAtStop(m.ctx, e)
		}
		if state == StateStopped && sb.StartAgain {
			// It gets the operation lock after this function.
			m.startAgain(e)
			return
		}
		m.restartAtLoad(e, sb.Name, sb.State)
	})
}

// stopUnreachable stops a helper that runs with no runtime files (see
// backend.Status), and tells if it did so. No new daemon can connect to such
// a helper, and a second helper cannot start while it has the disk.
func (m *manager) stopUnreachable(ctx context.Context, drv backend.Driver, sb *Sandbox, st backend.Status) bool {
	if drv == nil || st.State != backend.StateRunning || !st.Unreachable {
		return false
	}
	m.log.Warn("the runtime files of a running sandbox are gone; the manager stops it", "sandbox", sb.Name)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := drv.Stop(cctx, sb.ID, defaultStopTimeout); err != nil {
		m.log.Warn("cannot stop a sandbox", "sandbox", sb.Name, "err", err)
		return false
	}
	return true
}

// stopNoKits stops a loaded sandbox that runs, but whose kits the manager
// cannot restore because of cause: the host part of the kits is missing, so
// the sandbox must not run. The stop can take some seconds, so it runs in
// the background.
func (m *manager) stopNoKits(e *entry, drv backend.Driver, sb *Sandbox, cause *Error) {
	m.log.Warn("cannot restore the kits of a running sandbox; the manager stops it", "sandbox", sb.Name, "err", cause.Message)
	// Nobody has the lock before the sandbox has a runtime, so this does
	// not wait.
	e.lock <- struct{}{}
	m.setState(e, StateStopping, "")
	if !m.goBackground(func() {
		defer unlockEntry(e)
		cctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
		defer cancel()
		if err := drv.Stop(cctx, sb.ID, 0); err != nil {
			m.log.Warn("cannot stop a sandbox", "sandbox", sb.Name, "err", err)
		}
		m.logBook(e).endRun()
		m.kitStopped(e)
		if m.ctx.Err() == nil {
			m.update(e, func(s *Sandbox) { s.State, s.Error, s.StartedAt = StateError, cause.Message, time.Time{} })
		}
	}) {
		unlockEntry(e)
	}
}

// finishCreate finishes a create that a stop of the daemon interrupted, when
// the state file has the template and the template is in the store: only
// the disk is missing. It prepares the disk in the background and holds
// the operation lock meanwhile, because a disk can take a long time. It
// returns false when it cannot finish the create.
func (m *manager) finishCreate(e *entry, sb *Sandbox, ag agentState, drv backend.Driver) bool {
	if drv == nil || sb.Template.Digest == "" || len(ag.Command) == 0 || m.tpl == nil {
		return false
	}
	tpl, err := m.tpl.Get(sb.Template.Digest)
	if err != nil {
		return false
	}
	// Nobody else has the entry yet, so this does not wait.
	e.lock <- struct{}{}
	m.log.Info("finishing the create of a sandbox", "sandbox", sb.Name)
	if !m.goBackground(func() {
		defer unlockEntry(e)
		err := drv.Prepare(m.ctx, m.buildSpec(m.ctx, sb, ag, tpl))
		switch {
		case err == nil:
			if err := m.createDone(e); err != nil {
				msg := asError(err, CodeInternal).Message
				m.log.Warn("cannot finish the create of a sandbox", "sandbox", sb.Name, "err", msg)
				m.setBroken(e, RepairCreate, msg)
			}
		case m.ctx.Err() != nil:
			// The daemon stops. The next one finishes the create.
		default:
			msg := "cannot prepare the disk of the sandbox: " + cleanText(err.Error(), maxErrText)
			m.log.Warn("cannot finish the create of a sandbox", "sandbox", sb.Name, "err", msg)
			m.setBroken(e, RepairCreate, msg)
		}
	}) {
		unlockEntry(e)
	}
	return true
}

// removeOrphans removes sandbox folders that have no state file. A crash
// during a create or a remove leaves them.
func (m *manager) removeOrphans(ids []string) {
	for _, id := range ids {
		m.mu.Lock()
		_, known := m.byID[id]
		m.mu.Unlock()
		if known {
			continue
		}
		running := false
		for _, d := range m.drivers {
			if st, err := d.Status(m.ctx, id); err == nil && st.State == backend.StateRunning {
				running = true
			}
		}
		if running {
			// The user can remove it.
			m.addUnreadable(id, errNoStateFile)
			continue
		}
		m.log.Info("removing a sandbox folder with no state file", "id", id)
		for _, d := range m.drivers {
			if err := d.Remove(m.ctx, id); err != nil {
				m.log.Warn("cannot remove a sandbox folder", "id", id, "backend", d.Name(), "err", err)
			}
		}
		if err := m.removeSandboxCheckpoints(id, ""); err != nil {
			m.log.Warn("cannot remove the checkpoints of a sandbox folder with no state file", "id", id, "err", err)
		}
		// The data folder goes last: it tells the next daemon what to remove.
		_ = os.RemoveAll(m.paths.SandboxRuntimeDir(id))
		_ = os.RemoveAll(m.paths.SandboxDataDir(id))
	}
}

// removeOrphanRootfs removes the root file systems in the template store
// that no template names and that no sandbox uses.
func (m *manager) removeOrphanRootfs() {
	if m.tpl == nil || m.unknownTemplate() != "" {
		return
	}
	n, err := m.tpl.RemoveOrphans(m.ctx, m.digestInUse)
	switch {
	case err != nil:
		m.log.Debug("cannot look for root file systems that no template names", "err", err)
	case n > 0:
		m.log.Info("removed root file systems that no template names", "bytes", n)
	}
}

// close stops the background work and the sessions, and saves the last use of
// the sandboxes that run. It does not stop the sandboxes.
func (m *manager) close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	for _, e := range m.byID {
		m.stopLeaseLocked(e)
	}
	m.mu.Unlock()
	m.lastScans()
	m.cancel()

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(closeWait):
		m.log.Warn("some sandbox operations did not stop in time")
	}

	m.mu.Lock()
	var rts []*runtime
	for _, e := range m.byID {
		if e.rt != nil {
			rts = append(rts, e.rt)
		}
	}
	m.mu.Unlock()
	for _, rt := range rts {
		rt.stop()
	}
	m.rtWG.Wait()
	for _, rt := range rts {
		rt.saveUse()
	}
	if err := m.guards.Flush(); err != nil {
		m.log.Warn("cannot write the alerts of the workspace guards", "err", err)
	}
	return nil
}

// find returns the entry of an ID or a name. The caller holds m.mu.
func (m *manager) findLocked(key string) *entry {
	if e := m.byID[key]; e != nil {
		return e
	}
	return m.byName[key]
}

// lookup returns the entry of key, or a not-found error.
func (m *manager) lookup(key string) (*entry, *Error) {
	if key == "" {
		return nil, errInvalid("Give a sandbox name or ID.", "no sandbox name or ID")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.findLocked(key)
	if e == nil || e.gone {
		return nil, errNotFound(key)
	}
	return e, nil
}

// snapshot returns a copy of the sandbox and of the agent state.
func (m *manager) snapshot(e *entry) (*Sandbox, agentState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sb := cloneSandbox(e.sb)
	if e.users > 0 {
		sb.LastUsedAt = time.Now()
	}
	if e.rt != nil {
		sb.NetReceived, sb.NetSent = e.rt.gsb.Traffic.Received(), e.rt.gsb.Traffic.Sent()
	}
	return sb, e.ag.clone()
}

// answer returns the sandbox for the answer of an operation: a snapshot with
// the live state of the ports. So the user sees the host ports that the
// daemon selected, and the ports that failed to open.
func (m *manager) answer(e *entry) *Sandbox {
	sb, _ := m.snapshot(e)
	m.fillPorts(e, sb)
	sb.HistoryGap = m.historyGap(sb)
	return sb
}

// lockEntry takes the operation lock of a sandbox.
func lockEntry(ctx context.Context, e *entry) error {
	select {
	case e.lock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func unlockEntry(e *entry) { <-e.lock }

// save writes the state file of a sandbox.
func (m *manager) save(e *entry) error {
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	m.mu.Lock()
	if e.gone {
		m.mu.Unlock()
		return nil
	}
	if e.sb.Repair == RepairStateFile {
		m.mu.Unlock()
		return errStateUnreadable
	}
	data, err := encodeState(e.sb, e.ag)
	id := e.sb.ID
	m.mu.Unlock()
	if err != nil {
		return err
	}
	dir := m.paths.SandboxDataDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return m.writeState(filepath.Join(dir, stateFileName), data)
}

// writeState writes a state file of a sandbox: sandbox.json, kit.json or
// the state of the review.
func (m *manager) writeState(file string, data []byte) error {
	return m.stateWrite(file, data)
}

// update changes a sandbox under the lock, writes the state file and sends
// a state event when the state or the error changed.
func (m *manager) update(e *entry, f func(sb *Sandbox)) {
	m.mu.Lock()
	if e.gone {
		m.mu.Unlock()
		return
	}
	oldState, oldErr := e.sb.State, e.sb.Error
	f(e.sb)
	if e.sb.State != StateStopped && e.sb.State != StateStopping {
		e.sb.StopReason = ""
	}
	e.sb.settle()
	if e.sb.State == StateRunning && oldState != StateRunning {
		// A start counts as a use.
		e.sb.LastUsedAt = time.Now()
	}
	if e.sb.State == StateRunning {
		e.sb.History = nil // the agent can write from now on
	}
	changed := e.sb.State != oldState || e.sb.Error != oldErr
	id, name, state, msg := e.sb.ID, e.sb.Name, e.sb.State, e.sb.Error
	m.mu.Unlock()
	if err := m.save(e); err != nil && !errors.Is(err, errStateUnreadable) {
		m.log.Warn("cannot write the sandbox state", "sandbox", name, "err", err)
	}
	if changed {
		m.publishState(id, name, string(state), msg)
	}
}

// settle changes the fields of sb that follow from its state. A sandbox that
// runs keeps running after a restart of the daemon (Sandbox.KeepRunning),
// and a stopped sandbox gets the settings that waited for its stop.
func (sb *Sandbox) settle() {
	switch sb.State {
	case StateRunning:
		sb.KeepRunning = true
	case StateStopped:
		sb.applyPending()
	}
}

// setState sets the state and the error of a sandbox.
func (m *manager) setState(e *entry, s State, msg string) {
	m.update(e, func(sb *Sandbox) {
		sb.State, sb.Error, sb.StopReason = s, msg, ""
	})
}

// stateEvent is the data of a sandbox.state event.
type stateEvent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
	Error string `json:"error"`
}

// stateRemoved is the state in the last event of a removed sandbox.
const stateRemoved = "removed"

func (m *manager) publishState(id, name, state, msg string) {
	if m.bus == nil {
		return
	}
	m.bus.Publish(events.Event{
		Type:    events.TypeSandboxState,
		Sandbox: name,
		Data:    stateEvent{ID: id, Name: name, State: state, Error: msg},
	})
}

func (m *manager) alert(sandbox, kind, msg string, details map[string]string) {
	if m.bus == nil {
		return
	}
	m.bus.Alert(sandbox, events.Alert{Kind: kind, Message: msg, Details: details})
}

// digestInUse tells if a sandbox uses a template digest. The template store
// calls it.
func (m *manager) digestInUse(digest string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.byID {
		if !e.gone && e.sb.Template.Digest == digest {
			return true
		}
	}
	return false
}

// pruneTemplates removes the templates that lost their last reference and
// that no sandbox uses (templates.Store.PruneDangling). The tag of such a
// template moved to a new digest while a sandbox used the old one. It does
// nothing while a sandbox is being made, because a create can choose a
// template by its ID before the sandbox records its digest.
func (m *manager) pruneTemplates() { m.pruneTemplatesAfter("") }

// pruneTemplatesAfter is pruneTemplates at the end of the operation opID.
// The operation still runs, so the composed images do not stay for it
// when it is a recreate. An empty opID is no operation.
func (m *manager) pruneTemplatesAfter(opID string) {
	if m.tpl == nil {
		return
	}
	if m.creating() != "" || m.unknownTemplate() != "" {
		return
	}
	freed, err := m.tpl.PruneDangling(m.digestInUse)
	if err != nil {
		m.log.Warn("cannot remove the templates that no sandbox uses", "err", err)
	}
	if freed > 0 {
		m.log.Info("removed the templates that no sandbox uses", "bytes", freed)
	}
	// The composed image of the kits of a removed sandbox, of a sandbox
	// that a recreate gave new kits, or of a kit create that failed. Each
	// one holds a full root file system. A recreate and an import make their
	// image before they hold it with a lease (composeKits, importTemplates),
	// so the images stay while another one runs.
	if m.makesImage(opID) {
		return
	}
	freed, err = m.tpl.PruneComposed(m.digestInUse)
	if err != nil {
		m.log.Warn("cannot remove the kit images that no sandbox uses", "err", err)
	}
	if freed > 0 {
		m.log.Info("removed the kit images that no sandbox uses", "bytes", freed)
	}
}

// makesImage reports whether a recreate (OpRecreate) or an import
// (OpSandboxImport) other than the operation except is pending or runs.
func (m *manager) makesImage(except string) bool {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	for _, o := range m.ops {
		if o.ID != except && (o.Kind == OpRecreate || o.Kind == OpSandboxImport) && (o.State == OpPending || o.State == OpRunning) {
			return true
		}
	}
	return false
}

// setTemplateRules sets the template rules of a sandbox: one network allow
// rule for each host pattern of the agent, and the rules of its model server
// (modelRules). An empty list and no model server remove them.
func (m *manager) setTemplateRules(name string, hosts []string, model *ModelConfig) error {
	if m.pol == nil {
		return nil
	}
	var rules []policy.Rule
	for _, h := range hosts {
		rules = append(rules, policy.Rule{
			Action:  policy.Allow,
			Kind:    policy.KindNetwork,
			Hosts:   []string{h},
			Sandbox: name,
			Source:  policy.SourceTemplate,
		})
	}
	rules = append(rules, modelRules(name, model)...)
	if err := m.pol.SetTemplateRules(name, rules); err != nil {
		m.log.Warn("cannot set the template rules of a sandbox", "sandbox", name, "err", err)
		return err
	}
	return nil
}

func (m *manager) get(ctx context.Context, key string) (*Sandbox, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	sb.DiskUsage = m.usageFor(ctx, e, true)
	sb.AgentChanged = m.agentChanged(e)
	m.refreshClone(ctx, e, sb)
	m.fillAgentConfig(sb)
	if sb.Creds != nil && m.sec != nil {
		sb.Services = sb.Creds.Services(m.sec)
	}
	if sb.State == StateRunning {
		// The two calls go to different processes, so they run at the
		// same time.
		u := make(chan hostUse, 1)
		go func() { u <- m.helperUsage(ctx, e) }()
		sb.AgentSession = m.agentStatus(ctx, e, sb)
		sb.setHostUse(<-u)
	}
	m.fillPorts(e, sb)
	sb.SharedWith = m.sharedWith(sb)
	m.refreshHostFiles(e, sb)
	sb.Guard = m.guardInfo(sb.ID)
	sb.AgentStatus = m.runningAgentStatus(e)
	sb.HistoryGap = m.historyGap(sb)
	sb.Checkpoints = m.checkpointCount(e)
	return sb, nil
}

// maxMemoryUsage is the largest memory value of a helper that the manager
// accepts, 1 PiB. A larger value is not real.
const maxMemoryUsage = 1 << 50

// maxCPUUsage is the largest CPU time of a helper that the manager accepts,
// in nanoseconds (about 146 years). A larger value is not real.
const maxCPUUsage = 1 << 62

// memoryUsage returns the bytes of memory that a running sandbox uses on
// the host, from the helper (OpStats), or 0 when the helper cannot tell.
func (m *manager) memoryUsage(ctx context.Context, e *entry) int64 {
	return m.helperUsage(ctx, e).mem
}

// hostUse is what a sandbox uses on the host, as its helper tells it.
type hostUse struct {
	// mem is the memory in bytes and cpu the CPU time in nanoseconds. A
	// value is 0 when the helper cannot tell.
	mem, cpu int64
	// work is the part of mem that the kernel of the host cannot free, or 0
	// when the helper cannot tell (memoryalert.go).
	work int64
	// kill is nil when the kernel killed no process, or when the helper
	// cannot tell.
	kill *MemoryKill
}

// setHostUse sets the fields of sb that come from the helper.
func (sb *Sandbox) setHostUse(u hostUse) {
	sb.MemoryUsage, sb.CPUUsage, sb.MemoryKill = u.mem, u.cpu, u.kill
}

// helperUsage asks the helper of a running sandbox for its counters
// (OpStats). The answer comes from the helper, so helperUsage accepts only a
// known source and a value that can be real. When the helper cannot measure
// a microVM, the values come from its guest (guestUsage).
func (m *manager) helperUsage(ctx context.Context, e *entry) (u hostUse) {
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		return u
	}
	resp, ok := rt.helperStats(ctx)
	if !ok {
		return u
	}
	if resp.MemorySource == "" && resp.CPUSource == "" {
		u.mem, u.cpu = rt.guestUsage(ctx)
	}
	switch resp.MemorySource {
	case helperproto.MemorySourceCgroup, helperproto.MemorySourcePSS, helperproto.MemorySourceRSS:
		if resp.MemoryBytes > 0 && resp.MemoryBytes <= maxMemoryUsage {
			u.mem = resp.MemoryBytes
		}
	}
	switch resp.CPUSource {
	case helperproto.CPUSourceCgroup, helperproto.CPUSourceProc, helperproto.CPUSourceRusage:
		if resp.CPUNanos > 0 && resp.CPUNanos <= maxCPUUsage {
			u.cpu = resp.CPUNanos
		}
	}
	u.work = workingSet(resp)
	u.kill = memoryKill(resp, time.Now())
	return u
}

// maxUsageCalls is the largest number of helpers that List with Usage asks
// at the same time.
const maxUsageCalls = 8

// listUsage fills MemoryUsage and CPUUsage of the running sandboxes in out.
// out[i] is the copy of es[i]. It asks at most maxUsageCalls helpers at the
// same time, and each call waits up to statusTimeout (see helperStats).
func (m *manager) listUsage(ctx context.Context, es []*entry, out []*Sandbox) {
	sem := make(chan struct{}, maxUsageCalls)
	var wg sync.WaitGroup
	for i, sb := range out {
		if sb.State != StateRunning {
			continue
		}
		e := es[i]
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			sb.setHostUse(m.helperUsage(ctx, e))
		})
	}
	wg.Wait()
}

func (m *manager) lookupCopy(key string) (*Sandbox, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	return sb, nil
}

func (m *manager) list(ctx context.Context, f ListFilter) []*Sandbox {
	var wsClean, wsReal string
	if f.Workspace != "" {
		wsClean = filepath.Clean(f.Workspace)
		if r, err := realpath.Eval(wsClean); err == nil {
			wsReal = r
		}
	}
	m.mu.Lock()
	var es []*entry
	for _, e := range m.byID {
		if e.gone {
			continue
		}
		if f.Agent != "" && e.sb.Agent != f.Agent {
			continue
		}
		if f.Workspace != "" && !sameWorkspace(e.sb, wsClean, wsReal) {
			continue
		}
		if !matchLabels(e.sb, f.Labels) {
			continue
		}
		es = append(es, e)
	}
	m.mu.Unlock()
	out := make([]*Sandbox, 0, len(es))
	for _, e := range es {
		sb, _ := m.snapshot(e)
		sb.DiskUsage = m.usageFor(ctx, e, false)
		m.refreshClone(ctx, e, sb)
		m.fillAgentConfig(sb)
		if sb.Creds != nil && m.sec != nil {
			sb.Services = sb.Creds.Services(m.sec)
		}
		m.fillPorts(e, sb)
		sb.SharedWith = m.sharedWith(sb)
		sb.Guard = m.guardInfo(sb.ID)
		sb.AgentStatus = m.runningAgentStatus(e)
		sb.HistoryGap = m.historyGap(sb)
		sb.Checkpoints = m.checkpointCount(e)
		out = append(out, sb)
	}
	if f.Usage {
		m.listUsage(ctx, es, out)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// matchLabels tells if a sandbox has all the labels of a filter, each with
// the same value. An empty filter matches all sandboxes.
func matchLabels(sb *Sandbox, filter map[string]string) bool {
	for k, v := range filter {
		if got, ok := sb.Labels[k]; !ok || got != v {
			return false
		}
	}
	return true
}

// sameWorkspace tells if a sandbox has the workspace with the clean path or
// the real path. Only a sandbox in direct, clone or review mode has a
// workspace.
func sameWorkspace(sb *Sandbox, clean, real string) bool {
	if !hasWorkspace(sb.Mode) || sb.Workspace == "" {
		return false
	}
	if sb.Workspace == clean {
		return true
	}
	return real != "" && len(sb.Mounts) > 0 && realpath.Same(sb.Mounts[0].Source, real)
}

func (m *manager) counts() (total, running int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.byID {
		if e.gone {
			continue
		}
		total++
		if e.sb.State == StateRunning {
			running++
		}
	}
	return total, running
}

// usageFor returns the disk usage of a sandbox. A value that is older than
// usageTTL is measured again in the background. When wait is true, usageFor
// waits up to usageWait for the measurement; else it returns the cached
// value at once. Callers share one measurement of a sandbox.
func (m *manager) usageFor(ctx context.Context, e *entry, wait bool) int64 {
	m.mu.Lock()
	v, at := e.usage, e.usageAt
	id, be := e.sb.ID, e.sb.Backend
	m.mu.Unlock()
	if time.Since(at) < usageTTL {
		return v
	}
	drv := m.drivers[be]
	if drv == nil {
		return v
	}
	done := m.refreshUsage(e, drv, id)
	if !wait {
		return v
	}
	wctx, cancel := context.WithTimeout(ctx, usageWait)
	defer cancel()
	select {
	case <-done:
	case <-wctx.Done():
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return e.usage
}

// measure measures the disk usage and waits for the value, or until ctx
// ends. It joins a measurement that runs.
func (m *manager) measure(ctx context.Context, e *entry, drv backend.Driver, id string) int64 {
	done := m.refreshUsage(e, drv, id)
	select {
	case <-done:
	case <-ctx.Done():
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return e.usage
}

// refreshUsage starts a disk usage measurement, unless one runs. It
// returns a channel that closes when the measurement ends. A measurement
// runs for at most measureTimeout.
func (m *manager) refreshUsage(e *entry, drv backend.Driver, id string) <-chan struct{} {
	m.mu.Lock()
	if e.usageDone != nil {
		done := e.usageDone
		m.mu.Unlock()
		return done
	}
	done := make(chan struct{})
	e.usageDone = done
	m.mu.Unlock()
	finish := func() {
		m.mu.Lock()
		e.usageDone = nil
		m.mu.Unlock()
		close(done)
	}
	if !m.goBackground(func() {
		defer finish()
		ctx, cancel := context.WithTimeout(m.ctx, measureTimeout)
		defer cancel()
		n, err := drv.DiskUsage(ctx, id)
		if err != nil {
			m.log.Debug("cannot measure the disk usage of a sandbox", "id", id, "err", err)
			return
		}
		m.mu.Lock()
		e.usage, e.usageAt = n, time.Now()
		m.mu.Unlock()
	}) {
		finish()
	}
	return done
}

func (m *manager) diskUsage(ctx context.Context) (int64, []Usage) {
	var tplBytes int64
	if m.tpl != nil {
		tplBytes = m.tpl.Usage()
	}
	m.mu.Lock()
	var es []*entry
	for _, e := range m.byID {
		if !e.gone && e.sb.Builder == nil {
			es = append(es, e)
		}
	}
	m.mu.Unlock()
	out := make([]Usage, 0, len(es))
	for _, e := range es {
		n, cps := m.usageFor(ctx, e, true), m.checkpointUsage(e)
		m.mu.Lock()
		out = append(out, Usage{ID: e.sb.ID, Name: e.sb.Name, Bytes: n, CheckpointBytes: cps, Limit: e.sb.Resources.DiskBytes, State: e.sb.State, LastUsedAt: e.sb.LastUsedAt})
		m.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return tplBytes, out
}

// within tells if p is base or a path in base. Both paths are clean and
// absolute. On Windows, filepath.Rel gives a relative path with
// backslashes, also for two slash paths of the guest.
func within(p, base string) bool {
	if p == base {
		return true
	}
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "."
}

// hostIDs returns the user and group IDs of the guest agent on the host
// system goos (runtime.GOOS). On Unix, they are the IDs of the user of the
// daemon, so that the files that the agent makes in a workspace belong to
// that user on the host. Windows has no such IDs (os.Getuid returns -1),
// so the agent gets guestproto.DefaultAgentUID and DefaultAgentGID: the
// openvmm backend shows the files of each share with these IDs.
func hostIDs(goos string) (uid, gid int) {
	if goos == "windows" {
		return guestproto.DefaultAgentUID, guestproto.DefaultAgentGID
	}
	return os.Getuid(), os.Getgid()
}

// checkState is the last availability check of a driver. The check of a
// backend can be slow, so the manager keeps a result: 10 minutes when the
// backend works, 15 seconds when it does not.
type checkState struct {
	res backend.Check
	// began and at are the times of the start and of the end of the check.
	began, at time.Time
	busy      chan struct{}
}

// CheckBackend checks the backend with the name name for the system
// information, and does not use an old result. A create uses the new result
// too, so that it agrees with the system information.
func (m *Manager) CheckBackend(ctx context.Context, name string) backend.Check {
	d := m.impl.drivers[name]
	if d == nil {
		return backend.Check{Name: name, Reason: "the daemon does not have this backend"}
	}
	return m.impl.checkSince(ctx, d, time.Now())
}

// checkDriver returns the cached availability check of a driver.
func (m *manager) checkDriver(ctx context.Context, d backend.Driver) backend.Check {
	return m.checkSince(ctx, d, time.Time{})
}

// checkSince returns a check of a driver that began after since. With the zero
// time, it returns the cached check while that is not too old.
func (m *manager) checkSince(ctx context.Context, d backend.Driver, since time.Time) backend.Check {
	name := d.Name()
	for {
		m.checkMu.Lock()
		cs := m.checks[name]
		if cs == nil {
			cs = &checkState{}
			m.checks[name] = cs
		}
		if cs.busy == nil {
			ttl := 15 * time.Second
			if cs.res.Available {
				ttl = 10 * time.Minute
			}
			good := time.Since(cs.at) < ttl
			if !since.IsZero() {
				// A clock with large steps gives a check that began
				// before the call the time of the call.
				good = cs.began.After(since)
			}
			if !cs.at.IsZero() && good {
				res := cs.res
				m.checkMu.Unlock()
				return res
			}
			busy := make(chan struct{})
			cs.busy = busy
			m.checkMu.Unlock()
			began := time.Now()
			res := d.Check(ctx)
			if res.Name == "" {
				res.Name = name
			}
			m.checkMu.Lock()
			if ctx.Err() == nil {
				cs.res, cs.began, cs.at = res, began, time.Now()
			}
			cs.busy = nil
			close(busy)
			m.checkMu.Unlock()
			return res
		}
		busy := cs.busy
		m.checkMu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return backend.Check{Name: name, Reason: "the check of the backend did not finish: " + ctx.Err().Error()}
		}
	}
}
