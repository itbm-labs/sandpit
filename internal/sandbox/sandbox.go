// Package sandbox is the sandbox manager of the daemon.
//
// A sandbox is keyed by workspace path and agent: a second create for the
// same path and agent returns the existing sandbox. Its disk stays until
// Remove. The manager keeps the state of each sandbox in
// <data>/sandboxes/<id>/sandbox.json, and finds running sandboxes again
// after a daemon restart.
//
// Long operations (create, start, stop, remove, template pull, template
// save) run in the background. They return an Operation at once.
// RunHostOp runs a long operation that belongs to no sandbox, for example
// an OAuth login on the host (OpSecretLogin). CancelOperation cancels an
// operation that has not ended, when its kind allows it: a create, a login,
// a template pull and others (cancelKinds in hostops.go).
//
// # Backends
//
// A create uses the backend of the request, else the backend setting. The
// value auto selects the first backend of libkrun, vz, openvmm and gvisor
// that the daemon has and whose cached check passes. The value microvm is
// libkrun on Linux, vz on macOS and openvmm on Windows. The sandbox keeps
// its backend.
//
// A driver that implements backend.DiskImager starts a sandbox from the
// base disk of the template: a pull for it makes only the base disk
// (templates.PullOptions), and a start makes the base disk when the store
// has none (templates.Store.EnsureDisk). A start on another driver
// unpacks the root file system when the store has none
// (templates.Store.EnsureRootfs). The manager does not stop a sandbox of
// a backend.DeviceDiskLimit driver at its disk limit: the guest gets
// ENOSPC, and the sandbox runs on.
//
// # Official agent templates
//
// The manager makes an official agent template on the host at its first
// use, with no Docker: a create or PullTemplate downloads the base image
// and the pinned files of the agent, and adds one layer to the base image
// (official.go). PullTemplate also looks for a new base image, and
// MakeAgentTemplate does this for the template that the settings of an agent
// select. The manager never pulls a reference with an official name, because
// the registry host of the name does not resolve. An official name of
// another Sandpit version or of another base image that the template store
// does not have gives CodeNotFound with a hint.
//
// # Published ports
//
// PublishPort forwards a host address and port to a TCP port of the guest
// (portfwd.Mapping). The default host address is 127.0.0.1. With the host
// port 0, the manager selects a free host port. A create request can also
// give ports (CreateRequest.Ports). The manager
// keeps the port in the state file. A running sandbox opens the host port
// at once; a stopped sandbox opens it at the next start. A host address
// belongs to one sandbox only: a clash gives a conflict with a
// "sandpit port rm" hint. The same publish again is not an error, and it
// tries a failed bind again. A bind failure at a start gives the port the
// state failed, and the start continues. A stop closes the host ports, a
// daemon restart opens them again, and Remove releases the addresses.
// Each change of the state of a port sends an events.TypePortState event.
// The daemon carries each connection over the guest agent channel
// (guestproto.OpPortForward), only when the guest agent lists
// guestproto.FeaturePortForward. No log line, event or error contains
// data of a connection.
//
// # SSH agent forwarding
//
// SSH agent forwarding is off by default. A sandbox turns it on at create
// with SSHAgentConfig, and the settings are fixed from then on. With
// forwarding on, the guest gets SSH_AUTH_SOCK=guestproto.SSHAgentSocket and
// guestproto.Config.SSHAgent. The guest agent listens on that socket. The
// daemon keeps one guestproto.OpSSHAgentAccept call open, and serves at
// most 8 guest connections at the same time. Each guest connection gets
// its own connection to the SSH agent of the host and its own
// sshagent.Filter, so that the guest sees and uses only the selected keys.
// By default, each signature needs an approval (approvals.KindSSHSign). A
// "sandbox" answer keeps a grant for the key in memory until the sandbox
// stops. Each signature request sends an events.TypeSSHSignature event. No
// log line, event or error contains the data to sign, key material or the
// path of the host socket. The daemon uses the accept call only when the
// guest agent lists guestproto.FeatureSSHAgent.
//
// # Display
//
// The virtual display is off by default. A sandbox turns it on at create
// with CreateRequest.Display, and the screen size is fixed from then on.
// The organisation policy can refuse it (sandboxes.display), at create, at
// start and at the import of a move. A start with a display gives the guest
// guestproto.Config.Display and DISPLAY=guestproto.DisplayName, and the
// guest agent runs a VNC server on guestproto.DisplayAddr inside the guest.
// DisplayStatus asks the guest agent for the state of the server.
// DialDisplay opens a guestproto.OpDisplayConnect stream to the VNC server:
// the daemon does not read the RFB data. A sandbox has at most
// display.MaxViewers open viewer connections. Each connection sends an
// events.TypeDisplayConnected event at the start and an
// events.TypeDisplayDisconnected event at the end, with the byte counts. No
// log line, event or error contains data of a connection.
//
// # File events
//
// For a sandbox in direct mode, the manager watches the host folders of
// the mounts that the guest can write (Options.FileEvents), and sends the
// host file events on a guestproto.OpFSEvents stream. The guest agent
// replays them, so that file watchers in the guest see the host changes.
// The replay runs when file_events.enabled is on at the start and the
// guest agent lists guestproto.FeatureFSEvents. A running sandbox keeps the
// file_events settings of its start. When the watch gets to its cap, the
// sandbox gets the limited feature LimitedFileEvents.
//
// # OAuth logins
//
// The daemon keeps the real tokens of the OAuth login of an agent on the
// host (Options.OAuth, package oauth). The guest gets placeholder tokens.
// At each start, the manager gets the placeholders of the sandbox for the
// OAuth service of its agent adapter, when the sandbox binds that service.
// The adapter makes the credential files of the agent
// (agents.Agent.AgentFiles). They go to the guest in
// guestproto.Config.Files, and the guest agent writes them before the
// agent starts. PushAgentFiles sends them to a running sandbox. When the
// setting oauth.browser_shim is on, the guest gets the BROWSER shim
// (guestproto.Config.Browser) and BROWSER=guestproto.BrowserShim, before
// the adapter and user variables. Remove forgets the placeholders of the
// sandbox. With no OAuth hooks, a sandbox gets no agent files and no
// BROWSER shim. No log line, event or error contains a placeholder or the
// data of an agent file.
//
// The API server runs an OAuth login on the host in a host operation
// (RunHostOp with OpSecretLogin). After a login, and after each other
// change of a secret, PushCredential gives the credential to the running
// sandboxes that use it (credpush.go).
//
// # Review mode
//
// In review mode (ModeReview), the host workspace is the read-only lower
// layer of an overlay in the sandbox. The writes of the guest go to the
// upper layer on the sandbox disk, and the host files do not change. The
// mount of the workspace has ReadOnly and Review set, and the backend makes
// the overlay. Extra mounts must be read-only, and shadow folders and
// Worktree are allowed. For a linked worktree, the guest also gets the main
// Git folder read-only at its own path, so that git status and git diff
// work. git commit then fails in the guest, and the create gives a
// warning. The Git guard watches no folder, because the guest cannot write
// a host folder. The manager does not replay host file events in review
// mode, because a replay would copy each file to the upper layer.
//
// Diff compares the upper layer with the host workspace (package review).
// Patch writes the changes as a patch, and Apply copies the selected
// changes to the host or discards them. The upper layer comes from the
// guest agent of a running sandbox (guestproto.OpReviewList and
// guestproto.OpReviewGet, feature guestproto.FeatureReview), or from the
// driver of a stopped sandbox that implements backend.ReviewReader (the
// gVisor backend). Apply holds the operation lock of the sandbox, so a
// start, a stop or a remove waits for it. Each apply or discard sends an
// events.TypeReview event.
//
// The review state (review.State) records the applied and the discarded
// changes. The manager keeps these records in the file review-state.json
// in the data folder of the sandbox, and gives them to the backend as the
// prune list of the next start (backend.Spec.ReviewPrune). The state file
// keeps only the summary (Sandbox.Review): the number of changes at the
// last check, and the times of the last check and the last apply. Diff,
// Apply and a stop update the summary. A stop with a timeout lists the
// changes one time, for at most 10 seconds, before it stops the guest.
// Remove gives a warning when changes were not applied at the last check.
//
// # Clone mode
//
// In clone mode (ModeClone), the workspace must be the top folder of a Git
// repository: a normal repository or a linked worktree. It must not be in
// /tmp or /run, which are a tmpfs in the guest. The guest gets the
// workspace read-only at /run/sandbox/source. For a linked worktree, the
// guest also gets the main Git folder read-only at its own path. The Git
// guard does not watch these folders, because the guest cannot write them.
// Shadow folders and Worktree are refused.
//
// The create adds the remote sandpit-<name> with the URL sandpit::<name>
// to the host repository ("git remote add --no-tags"). A fetch from that
// remote runs git-remote-sandpit, and writes only
// refs/remotes/sandpit-<name>/*. When the host repository has a remote with
// that name and another URL, the create fails with CodeConflict.
//
// The first start makes the clone before the agent starts: the manager
// runs git clone in the guest as the agent user, from /run/sandbox/source to
// the workspace path on the sandbox disk. The clone has the remote source.
// While the clone runs (at most 10 minutes), the sandbox has the state
// starting. A clone that fails stops the sandbox with the state error. A stop
// during the clone stops git and the sandbox. The next start tries again.
//
// After git clone, the manager adds the remote origin of the host repository
// with no credentials in its URL (CloneOrigin), and copies the host files that
// Git does not have: the ignored files that .worktreeinclude selects, the files
// of CreateRequest.Include, and with IncludeUncommitted the changes that are
// not committed. Without IncludeUncommitted, a warning names these changes.
// A step that does not work gives a warning. Then CloneState.Ready is true,
// and the agent session starts.
//
// The commits of the agent are only on the sandbox disk. At a stop, before a
// forced remove of a running sandbox, and in CheckClone, the manager counts
// the commits that no ref of the host repository has and the files that are
// not committed, and keeps the numbers in CloneState. With the setting
// clone.auto_fetch, it first gets the commits: git in the guest writes a
// bundle, and the manager imports it and writes the branches
// refs/remotes/sandpit-<name>/*. A check that does not work never stops the
// operation. CloneState.Unknown then tells that the numbers can be too
// small, and the remove gives a warning. Get and List count the commits on
// the host again when its refs changed.
//
// Remove keeps the branches refs/remotes/sandpit-<name>/* that have commits
// that no other ref has, and gives a warning with their names. The next
// create with the same name moves such branches to sandpit-<name>_<N>.
//
// Diff and Patch show the difference between the newest commit that the host
// repository also has and the files of the clone, with the files that are not
// committed (clonediff.go). In a running sandbox, git in the guest makes it. For
// a stopped sandbox, git on the host compares the commits that the last check
// fetched. The branches of sandpit-<name> do not count as commits of the host.
// Apply is only for review mode.
//
// Remove removes the remote, but only when its URL is still
// sandpit::<name>. A remote that the user changed stays. A remote that the
// manager cannot remove gives a warning, not an error: the remove
// operation then shows the sandbox with the warning. After the daemon
// changes the config of a host repository, the Git guard of each running
// sandbox takes the sums of that config again, so that the change gives no
// alert after a restart of the daemon.
//
// # Worktrees
//
// CreateRequest.Worktree makes a Git worktree of the workspace on the host in
// "<main work tree>.worktrees/<branch>", and copies the same host files into it
// as into a clone. A worktree that is there is used as it is. The Git commands
// run no command of the repository configuration. Sandbox.Worktree has the
// repository and the branch.
//
// Remove leaves the worktree. RemoveWithWorktree also removes it, and the
// branch when Sandpit made it, but only when nothing is lost: no file is
// uncommitted, another ref has each commit, no lock and no submodule is there,
// and no other sandbox has a mount in the folder. It checks this before the
// remove and again after it, because the sandbox can write until its stop. In
// the second case, the worktree stays with a warning.
//
// # Template save
//
// SaveTemplate makes a new template from a stopped sandbox: the template of
// the sandbox, plus one layer with the changes of the sandbox to its root
// file system (operation OpTemplateSave). The driver must implement
// backend.ChangeExporter. A running sandbox gives CodeConflict, unless
// SaveRequest.Stop is set: the manager then stops the sandbox first and
// starts it again after the save. A restart that fails is a warning of the
// operation; the new template stays.
//
// The layer leaves out these paths: the files that Sandpit writes in the
// guest, the shell history files in the home folders, the mounts, the
// shadow folders, the state paths of the agent adapter
// (agents.Agent.StatePaths), the paths of the template label
// templates.LabelSaveExclude and the paths of the request. In mountless
// and clone mode, the workspace on the sandbox disk is also left out,
// unless SaveRequest.IncludeWorkspace is set. In review mode, the changes
// that wait for a review are never in the template: they are on the upper
// layer of the review overlay, not on the root file system, and the
// workspace path is left out.
//
// Package savelayer reads the layer from the driver again. It removes the
// Sandpit CA and the host Git identity, and scans each entry for the
// placeholders and the secret values of the sandbox, for the placeholders
// of all sandboxes and for the OAuth placeholders of the daemon. A finding
// makes the save fail with CodeConflict. The error names at most 20 paths
// and the kind of each finding, never a value. A free disk space of less
// than the disk usage of the sandbox plus 1 GiB in the templates folder
// gives CodeUnavailable. CancelOperation stops a save: the export stops,
// and the store removes the part of the layer that it wrote.
//
// # Checkpoints and forks
//
// CreateCheckpoint copies the disk of a sandbox, and the workspace on the
// host when the sandbox shows it. The sandbox can run on: only the last
// step of the copy pauses its writes. RestoreCheckpoint puts a checkpoint
// back, and first keeps the state of now in a checkpoint of its own.
// DiffCheckpoint compares a checkpoint with another one or with the state
// of now, and RemoveCheckpoint removes one. The manager makes checkpoints
// itself before a run of the agent and before an apply, when the settings
// ask for them (config.Checkpoints), and it keeps only the newest ones of
// these. A checkpoint has no memory state, so a restore stops the
// processes of the sandbox. A copy of the workspace is in a Git repository
// of the daemon (package gitsnap), and never in the repository of the user.
//
// Fork makes a new sandbox from the disk and the settings of a sandbox, or
// from one of its checkpoints. The fork works on the same workspace, or on
// a new folder or a new Git worktree with a copy of the files. The driver
// must implement backend.Snapshotter for a checkpoint and for a fork. The
// files checkpoint.go, checkpoint_restore.go, checkpoint_diff.go and
// fork.go describe the steps and what a stop of the daemon leaves.
//
// # The work of a sandbox as a branch
//
// MakeBranch makes a branch of the host repository from the work of a
// sandbox: the commits of a clone, and the files that are not in a commit.
// It never changes a branch that a work tree has checked out, and it moves
// a branch only forward. CollectWork gives the same work with no change of
// the repository. The file work.go describes the steps.
//
// # Labels
//
// A sandbox can have labels (Sandbox.Labels), for example the labels
// io.sandpit.env.file and io.sandpit.env.key that "sandpit env up" sets to
// find the sandboxes of an environment file. The create sets the labels,
// and they are fixed from then on. CheckLabels gives the rules: at most
// MaxLabels labels, a key of 1 to MaxLabelKey lower-case letters, digits,
// ".", "_", "/" and "-" that starts and ends with a letter or a digit, and
// a value of at most MaxLabelValue bytes of printable text. A create that
// finds the sandbox for the same workspace and agent, or the sandbox with
// the same name, uses that sandbox only when the request has no labels or
// the same labels. Other labels give CodeConflict. The manager keeps the
// labels in the state file. List with ListFilter.Labels returns only the
// sandboxes that have all the labels of the filter.
//
// # Registry mirror
//
// The daemon has one pull-through registry mirror (Options.Mirror, package
// mirror), and the gateway serves it at netconf.MirrorURL. When the daemon
// has a mirror and the setting mirror.enabled is on at the start of a
// sandbox, the guest gets guestproto.Config.RegistryMirror, and Docker
// Engine in the guest pulls images through the mirror. The sandbox keeps
// this choice until its next start (Sandbox.Mirror), also after a restart
// of the daemon. For a sandbox that started without the mirror, the
// gateway denies connections to the mirror (gateway.Sandbox.NoMirror).
//
// # Organisation policy
//
// The manager reads the limits of the organisation policy
// (Options.Org, orgpolicy.Constraints) at each create and at each start.
// When the policy is not valid or expired, it refuses each create and each
// start with CodeForbidden and ReasonOrgPolicyInvalid; running sandboxes
// keep running, and the policy engine denies their network traffic. A
// backend, a driver plug-in (a backend that is not built in), a workspace
// mode or SSH agent forwarding that the policy does not allow gives
// CodeForbidden and ReasonOrgLocked. The value auto of the backend setting
// selects only a backend that the policy allows. The Docker Engine of a
// new sandbox is on only when the setting docker and the policy allow it,
// and a start turns the Docker Engine and the BROWSER shim off when the
// policy does not allow them.
//
// # Agents of the user
//
// Options.Agents holds the agent files of the user (package agentdef). A
// create reads the file of its agent, and a file wins over the built-in
// agent with the same name. The sandbox keeps the definition of its create
// (Sandbox.Definition), so a change of the file changes only new
// sandboxes. The kits of the file are the first kits of the request. For a
// file with install lines, the first create makes the template
// (agentbuild.go). Agents, Agent, PutAgent and RemoveAgent are the calls of
// the API.
//
// # Helper sandboxes
//
// A local (stdio) MCP server runs in a helper sandbox, not on the host.
// EnsureHelper makes the helper of a server for a running sandbox (the
// parent) at the first use, and starts it when it does not run. The name
// is "<parent>-mcp-<server>". When that name is not valid, for example
// because it is too long, the name is cut and gets "-" and 6 hex digits of
// SHA-256. A helper has the labels LabelMCPParent and LabelMCPServer, and
// Sandbox.Helper. Only EnsureHelper sets them: a create request with one
// of these label keys gives CodeInvalid, and a helper cannot be the
// parent of a helper.
//
// A helper is mountless and uses the shell agent, with no agent session.
// It has the backend of its parent, and the image of the server, else the
// template of the shell agent. Its resources are those of the server,
// else mcp.helper.resources, else the resources setting. It has no Docker
// Engine, no SSH agent forwarding, no BROWSER shim and no registry mirror.
// Its template rules are the rules of its template and the network_allow
// patterns of the server. The rules of the parent do not apply to it. It
// binds only the credential services and the custom secrets that the
// secrets of the server name. Each variable of the secrets gets the
// placeholder of its binding. The secret scope of a helper is its own
// name, so a helper finds the secrets of the global scope, not those of
// the scope of the parent.
//
// A helper stops when its parent stops, and when it had no MCP request
// for mcp.helper.idle_timeout (0 turns this off). A request that waits for
// an answer counts as a use for mcp.call_timeout, or for the timeout of
// the server when that is longer. A helper goes when its parent goes. A
// check runs every 15 seconds and after each stop and remove, so a helper
// also follows a parent that stopped by itself or a restart of the daemon.
// A server definition that changed gives a new helper at the next use. A
// helper that the user removed comes back at the next use.
//
// A builder is a helper of the kind HelperKindBuild: it makes the template
// of an agent file (agentbuild.go). Its parent is the sandbox that is being
// made, and the create removes it.
//
// StartHelperProcess runs the command of the server in a helper, with no
// terminal (HelperProcess). The broker of package mcpgw speaks MCP with
// the process over its standard input and output. The guest keeps a
// process whose stream closed, so a process whose stream ends with no exit
// code gets SIGKILL with a guest call.
//
// # Builder sandboxes
//
// A client that builds an image does that in a builder sandbox, because the
// Docker Engine of the host is not part of Sandpit (CreateRequest.Builder,
// builder.go). A builder is mountless and uses the shell agent, with no
// agent session, no credentials, no MCP gateway and no BROWSER shim. The
// manager gives it the name BuilderNamePrefix and 6 hex digits.
//
// The client has a lease on its builder, and renews it with RenewLease. A
// client that ends in any way, for example because its terminal closes,
// stops the renewals: the manager then ends the build. The lease goes on
// after a restart of the daemon. The client ends the lease itself with
// ReleaseBuilder.
//
// A builder with a cache key (BuilderRequest.Cache) does not go at the end
// of the build. It stops, and its disk keeps the data of the Docker Engine
// with the build cache. The next build with the same key, template and
// backend gets it. While a build uses it, a second build gets a temporary
// builder. The kept builders go when their template changes, when they do
// not start, and the one with the oldest use goes first when all together
// are larger than templates.build_cache_size (0 keeps no builder), or when
// there are more than maxKeptBuilders. The CLI uses one key for each project,
// because a build can change the cache for the next build.
// PruneBuildCache removes them all. DiskUsage does not count the builders,
// BuildCacheUsage does.
//
// # Settings that change
//
// Update changes the resources, the environment, the extra mounts and the
// shadow folders of a sandbox, and its restart policy, idle timeout and
// automatic removal. The other settings are fixed at create. A running
// sandbox keeps the settings of its start: the new ones wait in
// Sandbox.Pending. So each part of the manager that reads Sandbox sees what
// the guest has.
//
// # Use, idle timeout and automatic removal
//
// The manager measures the use of a running sandbox (Sandbox.LastUsedAt).
// The use counts for the idle timeout. After the idle timeout, the manager
// stops the sandbox. It removes a sandbox with AutoRemove after a stop, and
// when its agent ends, but not when the user could lose changes of review
// mode, and not after an error. activity.go has the rules.
//
// # Restart policy
//
// With RestartUnlessStopped, a daemon that starts and finds the sandbox
// stopped starts it again, unless somebody stopped it (restart.go).
//
// Each sandbox that is not a helper has an MCP gateway token
// (Sandbox.MCPToken). The create makes it, and a start makes it for a
// sandbox of an earlier version. Operations and events do not show it.
package sandbox

import (
	"context"
	"crypto/x509"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/fsevents"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/mirror"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/sshagent"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Error codes. The server maps them to HTTP status codes.
const (
	CodeInvalid        = "invalid_argument" // 400
	CodeNotFound       = "not_found"        // 404
	CodeConflict       = "conflict"         // 409
	CodeForbidden      = "forbidden"        // 403
	CodeNotImplemented = "not_implemented"  // 501
	CodeUnavailable    = "unavailable"      // 503
	CodeInternal       = "internal"         // 500
	// CodeTooManyRequests: a limit of open connections is reached, for
	// example display.MaxViewers.
	CodeTooManyRequests = "too_many_requests" // 429
)

// Error is an error with a code and an optional hint.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	// Reason is the machine-readable cause of the error, for example
	// ReasonKitInvalid. Empty means no reason. The API sends it to the
	// client with the code.
	Reason string `json:"reason,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// ErrorReason returns the reason of the error, or "" when it has none.
func (e *Error) ErrorReason() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// Mode is the workspace mode. It is fixed at create time.
type Mode string

// Modes. All four modes are available.
const (
	ModeDirect    Mode = "direct"
	ModeMountless Mode = "mountless"
	ModeClone     Mode = "clone"
	ModeReview    Mode = "review"
)

// State is the state of a sandbox.
type State string

// States.
const (
	StateCreating State = "creating"
	StateStopped  State = "stopped"
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateStopping State = "stopping"
	StateRemoving State = "removing"
	StateError    State = "error"
)

// TemplateRef names the template of a sandbox.
type TemplateRef struct {
	Ref    string `json:"ref"`
	Digest string `json:"digest,omitempty"`
	// Base is the short name of the base template that the template starts
	// from (officialtemplates.BaseSlim, BaseDocker or BaseFull). It is
	// empty when the template does not tell it.
	Base string `json:"base,omitempty"`
}

// Sandbox is the state of one sandbox.
type Sandbox struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Agent     string      `json:"agent"`
	Workspace string      `json:"workspace,omitempty"`
	Mode      Mode        `json:"mode"`
	Backend   string      `json:"backend"`
	Template  TemplateRef `json:"template"`
	State     State       `json:"state"`
	Error     string      `json:"error,omitempty"`
	// Repair is what the sandbox needs before it can start again, or ""
	// (repair.go).
	Repair Repair `json:"repair,omitempty"`
	// StartAgain tells that the manager stopped the running sandbox for an
	// operation that starts it again at its end: a template save, a
	// recreate or a restart. When the daemon stops during the operation,
	// the next daemon starts the sandbox (startAgain). A start and a stop
	// clear it.
	StartAgain bool `json:"start_again,omitempty"`

	Resources backend.Resources `json:"resources"`
	Mounts    []backend.Mount   `json:"mounts"`
	Shadows   []string          `json:"shadows,omitempty"`
	Workdir   string            `json:"workdir"`
	// StartDir is the folder where the agent and the commands with no
	// folder start, when the create request gave one (startdir.go). Empty
	// means Workdir. Use WorkFolder to get the folder.
	StartDir  string            `json:"start_dir,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	StartedAt time.Time         `json:"started_at,omitzero"`
	Limited   []string          `json:"limited,omitempty"`
	Warnings  []string          `json:"warnings,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	AgentArgs []string          `json:"agent_args,omitempty"`
	// NoPersonal tells that the sandbox gets no part of the personal setup of
	// the user (personal.go). It is fixed at create.
	NoPersonal bool `json:"no_personal,omitempty"`
	// Setup tells that the sandbox makes a personal image (personal.go). The
	// manager removes it after that, and also when a daemon starts.
	Setup *SetupInfo `json:"setup,omitempty"`
	// AgentConfig tells if the sandbox gets the configuration of the user
	// for the agent at each start (agentconfig.go). Nil means the setting
	// agent_config. Get and List give the value for the next start.
	AgentConfig *bool                `json:"agent_config,omitempty"`
	Creds       *credentials.Sandbox `json:"creds,omitempty"`
	// StopReason tells why a sandbox stopped or stops when no user stopped
	// it, for example StopReasonMemoryLimit. It is empty when the manager
	// does not know. Error has the text for the user.
	StopReason string `json:"stop_reason,omitempty"`
	// DiskStop is the disk use, in bytes, above which the manager stops
	// a sandbox that started above its disk limit (disklimit.go). Zero
	// means the disk limit itself.
	DiskStop int64 `json:"disk_stop,omitempty"`
	// GitDirs are the Git directories that the GitGuard watches.
	GitDirs []string `json:"git_dirs,omitempty"`
	// ShadowFiles are the shadows that are files, also those that Update
	// removed (ShadowDirs). The others are folders. ShadowFilesOf gives the
	// files of Shadows.
	ShadowFiles []string `json:"shadow_files,omitempty"`
	// Docker tells if the sandbox has the Docker Engine. The docker
	// setting gives it at create; a later change of the setting is for new
	// sandboxes only. A state file of an older daemon has no value: the
	// manager sets it from the setting when it loads the file.
	Docker *bool `json:"docker,omitempty"`
	// Ports are the published ports of the sandbox, in the normal form of
	// portfwd.Mapping.Validate and sorted by host address and port. Use
	// PublishPort and UnpublishPort to change them.
	Ports []portfwd.Mapping `json:"ports,omitempty"`
	// SSHAgent is the SSH agent forwarding of the sandbox, in the normal
	// form of SSHAgentConfig.Check. It is fixed at create. Nil means that
	// forwarding is off.
	SSHAgent *SSHAgentConfig `json:"ssh_agent,omitempty"`
	// Display is the screen size of the virtual display of the sandbox
	// (display.go). It is fixed at create. The zero value means that the
	// sandbox has no display.
	Display display.Size `json:"display,omitzero"`
	// FileEvents are the file_events settings of the current start
	// (fsevents.go). The manager sets them when the sessions of a start
	// in direct mode begin.
	FileEvents FileEventsStart `json:"file_events,omitzero"`
	// Clone is the clone of a sandbox in clone mode, and nil in the other
	// modes.
	Clone *CloneState `json:"clone,omitempty"`
	// Worktree is the Git worktree of CreateRequest.Worktree, or nil.
	Worktree *WorktreeState `json:"worktree,omitempty"`
	// CopiedFiles are the host files that Sandpit copied into the clone or
	// the new worktree, or nil.
	CopiedFiles *CopiedFiles `json:"copied_files,omitempty"`
	// Review is the summary of the review state of a sandbox in review
	// mode, and nil in the other modes. It has only Pending, CheckedAt and
	// AppliedAt. The manager keeps the records of the applied and the
	// discarded changes in another file (see the package documentation),
	// so Applied and Discarded are always nil here.
	Review *review.State `json:"review,omitempty"`
	// History tells if the history of the conversations is complete
	// (history.go). The create and each stop set it. It is nil while the
	// sandbox runs, and after an end with no copy.
	History *HistoryState `json:"history,omitempty"`
	// HistoryGap is filled by Get, List and the stop operation: one sentence
	// that tells why a remove of the stopped sandbox loses conversations of
	// the agent, or "".
	HistoryGap string `json:"-"`
	// DiskUsage is filled by Get and List.
	DiskUsage int64 `json:"-"`
	// MemoryUsage is filled by Get, and by List with Usage, when the
	// sandbox runs: the bytes of memory that the sandbox uses on the host,
	// as the helper measures them (helperproto.ControlResponse.MemoryBytes).
	// On the vz and openvmm backends, it is the memory that the guest uses,
	// as the guest agent measures it (guestproto.Stats). Zero means that the
	// daemon cannot measure it.
	MemoryUsage int64 `json:"-"`
	// CPUUsage is filled by Get, and by List with Usage, when the sandbox
	// runs: the CPU time in nanoseconds that the sandbox used on the host
	// since its start, as the helper measures it
	// (helperproto.ControlResponse.CPUNanos), or as the guest agent
	// measures it on the vz and openvmm backends. Zero means that the
	// daemon cannot measure it.
	CPUUsage int64 `json:"-"`
	// MemoryKill is filled by Get, and by List with Usage, when the sandbox
	// runs and the kernel of the host killed processes in it. Nil also means
	// that the daemon cannot tell, for example on a microVM backend.
	MemoryKill *MemoryKill `json:"-"`
	// Services is filled by Get and List: the services with a secret.
	Services []string `json:"-"`
	// SharedWith is filled by Get, List, and the create and start
	// operations: the names of the other running sandboxes that can write
	// files in the workspace of this sandbox (sharedWith).
	SharedWith []string `json:"-"`
	// Guard has the open alerts of the workspace guards. Get and List fill
	// it. Nil means that there is none.
	Guard *GuardInfo `json:"-"`
	// AgentSession is filled by Get when the sandbox runs.
	AgentSession *Exec `json:"-"`
	// AgentStatus is filled by Get and List: what the agent does now. It
	// is nil when the sandbox does not run, when the agent did not start,
	// and when the guest agent is too old to tell it.
	AgentStatus *agentstate.Status `json:"-"`
	// PortStatus is filled by Get, List and the start and stop
	// operations: the live state of each port of Ports, in the same order.
	PortStatus []PortStatus `json:"-"`
	// Listening is filled at the same time: the TCP ports that programs of
	// the running sandbox listen on (portwatch.go), sorted by port.
	Listening []ListeningPort `json:"-"`
	// Labels are the labels of the sandbox (see CheckLabels). The create
	// sets them, and they are fixed from then on. Nil means no labels.
	Labels map[string]string `json:"labels,omitempty"`
	// Accounts gives the account of each credential service that does not
	// use the global secret (accounts.go). They are fixed at create.
	Accounts map[string]string `json:"accounts,omitempty"`
	// Mirror tells that the current start of the sandbox has the registry
	// mirror: the guest config names it, and the gateway serves it. Each
	// start sets it from mirror.enabled. A running sandbox keeps it, also
	// after a restart of the daemon.
	Mirror bool `json:"mirror,omitempty"`
	// Helper tells that the sandbox is a helper sandbox, and which sandbox
	// it serves (see the package documentation). Nil means that the
	// sandbox is not a helper. It does not change after the create.
	Helper *HelperInfo `json:"helper,omitempty"`
	// Builder tells that the sandbox is a builder sandbox (see the package
	// documentation), or is nil. ReleaseBuilder with keep makes a builder an
	// ordinary sandbox.
	Builder *BuilderInfo `json:"builder,omitempty"`
	// MCPToken is the MCP gateway token of a sandbox that is not a helper:
	// "sandpit-mcp-" and 32 hex digits. The guest sends it to the MCP
	// gateway. Operations and events never show it, and the API must not
	// show it.
	MCPToken string `json:"mcp_token,omitempty"`
	// NoMCP turns the MCP gateway off for the sandbox: a start gives the
	// guest no MCP gateway entry and no MCP gateway variables. The create
	// sets it (CreateRequest.NoMCP), and it does not change after that.
	NoMCP bool `json:"no_mcp,omitempty"`
	// NoCredentials gives the sandbox no binding for the services of its
	// agent and for the custom secrets. The create sets it
	// (CreateRequest.NoCredentials), and it does not change after that.
	NoCredentials bool `json:"no_credentials,omitempty"`
	// Kit is the kit part of a sandbox with kits (kits.go), or nil. The
	// create sets it, and a recreate changes it. KitState gives the kit
	// state.
	Kit *KitSummary `json:"kit,omitempty"`
	// BaseMounts is the number of mounts at the start of Mounts that come
	// from the workspace and not from the user. Zero means that a daemon
	// before Update made the sandbox (baseMounts).
	BaseMounts int `json:"base_mounts,omitempty"`
	// ShadowDirs are the guest paths of the folders and files shadow/<n> of
	// the sandbox, by n. A removed shadow keeps its place, so that no other
	// shadow gets its data. Nil means that they have the order of Shadows.
	ShadowDirs []string `json:"shadow_dirs,omitempty"`
	// Pending are the settings of an Update that a run cannot get. The
	// sandbox gets them when it stops, and at the next start at the latest.
	Pending *Settings `json:"pending,omitempty"`
	// RestartPolicy tells what the daemon does with the sandbox when it
	// starts (restart.go). Empty means RestartNo.
	RestartPolicy RestartPolicy `json:"restart_policy,omitempty"`
	// KeepRunning is true from a start until somebody stops the sandbox, or
	// the daemon stops it for a reason that a new start does not change
	// (its disk limit, its idle timeout). With RestartUnlessStopped, the
	// daemon then starts the sandbox again when it finds it stopped.
	KeepRunning bool `json:"keep_running,omitempty"`
	// IdleTimeout is the time with no use after which the daemon stops the
	// sandbox (activity.go). Zero means never.
	IdleTimeout time.Duration `json:"idle_timeout,omitempty"`
	// AutoRemove makes the daemon remove the sandbox when it stops
	// (activity.go).
	AutoRemove bool `json:"auto_remove,omitempty"`
	// LastUsedAt is the last time that somebody or the agent used the
	// sandbox (activity.go). The zero time means that it never ran.
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	// NetReceived and NetSent are filled by Get and List when the sandbox
	// runs: the bytes of its network connections since the daemon connected
	// to this run.
	NetReceived int64 `json:"-"`
	NetSent     int64 `json:"-"`
	// Definition is the agent file of the agent at the create
	// (useragents.go), or nil for a built-in agent. It does not change
	// after the create, and nobody changes the value that it points to.
	Definition *agentdef.Definition `json:"definition,omitempty"`
	// Model is the model server of the agent (model.go). It is fixed at
	// create. Nil means the model service of the agent.
	Model *ModelConfig `json:"model,omitempty"`
	// Ask keeps the permission prompts of the agent in its agent session
	// (ask.go).
	Ask bool `json:"ask,omitempty"`
	// AgentChanged tells that the agent file of the agent changed after the
	// create, so a new sandbox gets other values. Only Get sets it.
	AgentChanged bool `json:"-"`
	// Caches are the package caches of the sandbox (pkgcache.go), or nil.
	// The create sets them.
	Caches *PackageCaches `json:"caches,omitempty"`
	// ForkedFrom is the sandbox that a fork made this sandbox from, or nil.
	ForkedFrom *ForkSource `json:"forked_from,omitempty"`
	// ForkMissing is what a fork does not have from its source, or nil. The
	// warnings name it (forkmissing.go).
	ForkMissing *ForkMissing `json:"fork_missing,omitempty"`
	// Checkpoints is filled by Get and List: the number of checkpoints.
	Checkpoints int `json:"-"`
}

// CloneState is the clone of a sandbox in clone mode.
type CloneState struct {
	// Source is the host repository: the workspace path. The guest has it
	// read-only at /run/sandbox/source.
	Source string `json:"source"`
	// Remote is the name of the remote in the host repository:
	// "sandpit-" and the sandbox name. Its URL is "sandpit::" and the
	// sandbox name.
	Remote string `json:"remote"`
	// Path is the guest path of the clone. It is the workspace path, and
	// the working folder of the agent.
	Path string `json:"path"`
	// Ready tells that the clone is complete. The first start makes it.
	Ready bool `json:"ready"`
	// Start is the commit of HEAD of the source when the clone was complete.
	// The work of the sandbox comes after it. It is empty for a clone of an
	// older daemon.
	Start string `json:"start,omitempty"`
	// Include and IncludeUncommitted select the host files that the first
	// start copies into the clone (CreateRequest).
	Include            []string `json:"include,omitempty"`
	IncludeUncommitted bool     `json:"include_uncommitted,omitempty"`
	// NoOrigin tells that the clone gets no remote origin. Origin is the URL
	// of origin, with no credentials, or empty when the clone got none.
	NoOrigin bool   `json:"no_origin,omitempty"`
	Origin   string `json:"origin,omitempty"`

	// The result of the last check of the clone (clonesync.go). Unknown
	// tells if it can be too old.

	// CheckedAt is the time of the last check that worked.
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// Unchecked tells that the clone can have more commits and changes than
	// the numbers tell: the sandbox started after the last check of a stop, or
	// the check did not see all commits.
	Unchecked bool `json:"unchecked,omitempty"`
	// UnfetchedCommits is the number of commits that are only on the
	// sandbox disk: no ref of the host repository has them.
	UnfetchedCommits int `json:"unfetched_commits,omitempty"`
	// UnmergedCommits is the number of commits that the host repository has
	// only in the refs refs/remotes/<Remote>/*.
	UnmergedCommits int `json:"unmerged_commits,omitempty"`
	// UncommittedFiles is the number of files that git status shows in the
	// clone, without the files that Sandpit copied from the host and that did
	// not change.
	UncommittedFiles int `json:"uncommitted_files,omitempty"`
	// Stashes is the number of Git stash entries of the clone.
	Stashes int `json:"stashes,omitempty"`
	// Branch is the branch of HEAD, or empty for a detached HEAD, and Head
	// is its commit.
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	// Branches are the branches of the clone, and the branches that Sandpit
	// makes for commits that no branch has (clonetags.go). The list is empty
	// when there are more than maxStoredBranches.
	Branches []CloneBranch `json:"branches,omitempty"`
	// Note tells why the last check or the last automatic fetch did not
	// work, or is empty.
	Note string `json:"note,omitempty"`
}

// CreateRequest is the input of Create.
type CreateRequest struct {
	Agent string
	// Name is optional. The default is "<agent>-<workspace base name>",
	// changed to a valid name, with a short suffix if the name is taken.
	Name string
	// Workspace is an absolute host path. Empty means a mountless sandbox.
	Workspace string
	// Mode is optional: direct when Workspace is set, else mountless.
	// ModeClone needs a Workspace that is the top folder of a Git
	// repository, and no Shadows and no Worktree. ModeReview needs a
	// Workspace, and accepts only read-only Mounts.
	Mode     Mode
	Template string
	// BaseImage is an image that gets the files of the agent, in the place
	// of the base image of the settings (baseimage.go). It does not work
	// with Template.
	BaseImage string
	Backend   string
	Resources backend.Resources
	Mounts    []backend.Mount
	// Shadows are paths in the workspace that get a folder or a file on the
	// sandbox disk. A path that ends with ":file" is a file, also when the
	// host does not have it. See resolveShadows.
	Shadows []string
	// Worktree makes a Git worktree and branch of Workspace on the host and
	// uses it as the workspace.
	Worktree string
	// WorktreeAllowed tells if the request can use the folder that Git gave
	// for Worktree. The create is refused when it returns false. Nil allows
	// each folder.
	WorktreeAllowed func(workspace.Info) bool
	// WorktreeFrom is the commit, the branch or the tag at which the new
	// branch of Worktree starts. Empty means the HEAD of Workspace.
	WorktreeFrom string
	// Include are patterns in the syntax of .gitignore. The new clone or
	// the new worktree gets the files of the workspace that Git does not
	// track and that a pattern matches. It always gets the ignored files that
	// the file .worktreeinclude of the repository selects.
	Include []string
	// IncludeUncommitted copies the changes of the workspace that are not
	// committed into the new clone or the new worktree.
	IncludeUncommitted bool
	// CloneOrigin tells if the clone gets the remote origin of the host
	// repository. Nil means the setting clone.origin. It needs ModeClone.
	CloneOrigin *bool

	Env       map[string]string
	AgentArgs []string
	Start     bool
	// SSHAgent turns on SSH agent forwarding. Nil means off. The create
	// checks it with SSHAgentConfig.Check. When a sandbox for the same
	// workspace and agent exists, an SSHAgent that is not nil must be the
	// same as the settings of that sandbox.
	SSHAgent *SSHAgentConfig
	// Display turns on the virtual display with this screen size. The zero
	// value means no display. The create checks it with display.Size.Validate
	// and the organisation policy. When a sandbox for the same workspace and
	// agent exists, a Display that is not zero must be the same as the
	// display of that sandbox.
	Display display.Size
	// Labels are the labels of the new sandbox. The create checks them
	// with CheckLabels. When the request finds a sandbox that exists, Labels
	// that are not empty must be the same as the labels of that sandbox.
	Labels map[string]string
	// Accounts gives the account of a credential service: the sandbox then
	// uses the secret of the account and never the global secret. The
	// secret must exist. When the request finds a sandbox that exists,
	// Accounts that are not empty must be the same as its accounts.
	Accounts map[string]string
	// Ports are the ports to publish on the host. The host port 0 means
	// that the manager selects a free host port. The create reserves the
	// host ports before it pulls the template. When the request finds a
	// sandbox that exists, the manager publishes the ports that are
	// missing.
	Ports []portfwd.Mapping
	// Workdir is the folder of the sandbox where the agent and the commands
	// with no folder start (startdir.go): an absolute guest path, or a path
	// in the workspace. Empty means the workspace. Like the mode, it is
	// fixed at create: a request that finds a sandbox that exists does not
	// change its folder.
	Workdir string
	// Pull tells when the create pulls the template. Empty means
	// PullMissing.
	Pull PullPolicy
	// AllowNetwork and DenyNetwork are host patterns, as for a network rule
	// of the policy. Each one becomes one user rule with the scope of the
	// sandbox (createrules.go), before the first start. When the request
	// finds a sandbox that exists, the manager adds the rules that are
	// missing.
	AllowNetwork []string
	DenyNetwork  []string
	// Kits are the kit references with their arguments, the workload kit
	// first (kits.go). They make a kit sandbox: the composed image of the
	// kits is its template, so Template must be empty. When a sandbox for
	// the same workspace and agent exists, Kits that are not empty must
	// be the same as the kits of that sandbox.
	Kits []kits.RefArgs
	// RejectCapabilities are the optional capability types of the kits to
	// turn off, in short or full form. They need Kits.
	RejectCapabilities []string
	// KitOptions are the host values for some capability types. They need
	// Kits. Nil means the defaults.
	KitOptions *KitOptions
	// NoMCP turns the MCP gateway off for the new sandbox (Sandbox.NoMCP).
	NoMCP bool
	// Caches are the names of the package caches (PackageCacheNames) that
	// the new sandbox shares with other sandboxes, and CacheScope tells with
	// which ones. Empty means CacheScopeProject, which needs a Workspace. A
	// kit sandbox and a helper sandbox have no package caches.
	Caches     []string
	CacheScope CacheScope
	// NoCredentials gives the new sandbox no credential services and no
	// custom secrets (Sandbox.NoCredentials).
	NoCredentials bool
	// Builder makes the request the request for a builder sandbox (see the
	// package documentation). Only Template, Backend, Resources and Pull
	// can have a value then, and the agent must be shell or empty. The
	// operation can fail with ReasonBuilderLost: then try again one time.
	Builder *BuilderRequest
	// AgentConfig shares the configuration of the user for the agent with
	// the sandbox, or not (agentconfig.go). Nil means the setting
	// agent_config at each start.
	AgentConfig *bool
	// AllowSensitive accepts a workspace or a mount that is the home folder
	// of the user, that holds it, or that has keys or logins
	// (sensitive.go).
	AllowSensitive bool

	// RestartPolicy, IdleTimeout and AutoRemove are the settings of the new
	// sandbox (Sandbox).
	RestartPolicy RestartPolicy
	IdleTimeout   time.Duration
	AutoRemove    bool

	// NoPersonal makes the sandbox with no part of the personal setup of the
	// user (personal.go).
	NoPersonal bool

	// setup makes the request the create of a setup sandbox (personal.go).
	setup *SetupInfo
	// Model is the model server of the agent. Nil means the server of the
	// setting agent_models, or else the model service of the agent. When a
	// sandbox for the same workspace and agent exists, the values that are
	// not zero must be the same as the values of that sandbox.
	Model *ModelRequest
	// Ask keeps the permission prompts of the agent in its agent session.
	// Nil means the setting agent_ask for a new sandbox, and no change for a
	// sandbox that exists.
	Ask *bool

	// helper makes the request the create of a helper sandbox. Only
	// EnsureHelper sets it (mcphelper.go).
	helper *helperPlan
}

// PullPolicy tells when a create pulls the template of the sandbox.
type PullPolicy string

// Pull policies.
const (
	// PullMissing pulls the template when the template store does not have
	// it.
	PullMissing PullPolicy = "missing"
	// PullAlways pulls the template each time, so that a tag that moved
	// gives the new template. When the pull fails, the create fails. The
	// daemon never pulls an official agent template (official.go), so for
	// such a template it is the same as PullMissing. The same is true for
	// a template that the daemon made from an agent file (agentbuild.go).
	// When the daemon makes such a template, the policy is for its base
	// image.
	PullAlways PullPolicy = "always"
	// PullNever never pulls the template. The create fails when the store
	// does not have it.
	PullNever PullPolicy = "never"
)

// SSHAgentConfig is the SSH agent forwarding of a sandbox. The settings
// are fixed at create.
type SSHAgentConfig struct {
	// Enabled forwards the SSH agent of the host to the guest. The default
	// is off.
	Enabled bool `json:"enabled"`
	// Keys select the keys that the guest can see and use. Each entry is a
	// SHA256 fingerprint ("SHA256:..."), the exact comment of a key, or
	// the path of a public key file (see sshagent.Options.Keys). Enabled
	// needs at least one entry.
	Keys []string `json:"keys,omitempty"`
	// Confirm asks for an approval before each signature. Nil means true.
	Confirm *bool `json:"confirm,omitempty"`
}

// Confirms tells if each signature needs an approval. It is true when
// Confirm is nil.
func (c SSHAgentConfig) Confirms() bool { return c.Confirm == nil || *c.Confirm }

// ListFilter selects sandboxes.
type ListFilter struct {
	Workspace string
	Agent     string
	// Usage makes List ask the helper of each running sandbox for its
	// memory and CPU use (MemoryUsage and CPUUsage). This makes List
	// slower: List asks at most 8 helpers at the same time, and waits up
	// to 2 seconds for each.
	Usage bool
	// Labels selects the sandboxes that have all these labels, each with
	// the same value. Empty selects all sandboxes.
	Labels map[string]string
}

// OpState is the state of an operation.
type OpState string

// Operation states.
const (
	OpPending   OpState = "pending"
	OpRunning   OpState = "running"
	OpSucceeded OpState = "succeeded"
	OpFailed    OpState = "failed"
)

// Operation kinds.
const (
	OpCreate       = "sandbox.create"
	OpStart        = "sandbox.start"
	OpStop         = "sandbox.stop"
	OpRemove       = "sandbox.remove"
	OpRestart      = "sandbox.restart"
	OpTemplatePull = "template.pull"
	// OpSecretLogin is an OAuth login on the host.
	OpSecretLogin = "secret.login"
	// OpTemplateSave saves a sandbox as a template.
	OpTemplateSave = "template.save"
	// OpSandboxImport imports a sandbox that another host exported.
	OpSandboxImport = "sandbox.import"
	// OpTemplatePush copies a template to a registry.
	OpTemplatePush = "template.push"
	// OpTemplateImport imports a template from an archive.
	OpTemplateImport = "template.import"
	// OpKitPull pulls a kit image into the template store.
	OpKitPull = "kit.pull"
	// OpRecreate makes a sandbox again from its settings and its kits.
	OpRecreate = "sandbox.recreate"
	// OpMCPLogin is an OAuth login on the host for an MCP server.
	OpMCPLogin = "mcp.login"
	// OpCheckpointCreate makes a checkpoint of a sandbox.
	OpCheckpointCreate = "checkpoint.create"
	// OpCheckpointRestore puts the state of a checkpoint back.
	OpCheckpointRestore = "checkpoint.restore"
	// OpFork makes a new sandbox from the state of a sandbox.
	OpFork = "sandbox.fork"
	// OpBranch makes a branch of the host repository from the work of a
	// sandbox.
	OpBranch = "sandbox.branch"
	// OpBuilderRelease ends the use of a builder sandbox by a build.
	OpBuilderRelease = "builder.release"
	// OpAgentUpdate makes the template with another version of an agent.
	OpAgentUpdate = "agent.update"
)

// Operation is a long operation.
type Operation struct {
	ID       string  `json:"id"`
	Kind     string  `json:"kind"`
	Target   string  `json:"target"`
	State    OpState `json:"state"`
	Progress string  `json:"progress,omitempty"`
	// Warnings tell the user what is special in the result. The warnings of
	// a sandbox are in Sandbox.Warnings.
	Warnings   []string            `json:"warnings,omitempty"`
	Err        *Error              `json:"error,omitempty"`
	Sandbox    *Sandbox            `json:"sandbox,omitempty"`
	Template   *templates.Template `json:"template,omitempty"`
	CreatedAt  time.Time           `json:"created_at"`
	FinishedAt time.Time           `json:"finished_at,omitzero"`
	// Checkpoint is the checkpoint that the operation made, or nil: the
	// checkpoint of an OpCheckpointCreate, and the state that an
	// OpCheckpointRestore replaced.
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
	// Branch is the branch that an OpBranch made, or nil.
	Branch *BranchResult `json:"branch,omitempty"`
	// Reused is set only for OpCreate. It tells if the sandbox existed
	// before the request, so that the client knows whose sandbox it is.
	Reused *bool `json:"reused,omitempty"`
	// Login is the OAuth login on the host of an operation of the kind
	// OpSecretLogin or OpMCPLogin, or nil. The function of RunHostOp sets it with
	// SetOperationLogin. Its AuthorizeURL has the state value of the
	// login, and its UserCode is the code of a device login. So Login is
	// not in the JSON form of the operation, and an operation event never
	// shows it. Only the API answers of the operation show it.
	Login *oauth.HostLogin `json:"-"`
	// Revision grows with each change of the state, the progress text, the
	// login or the download (see WaitOperation). It is not in the operation
	// events.
	Revision int64 `json:"-"`
	// stateRevision is the Revision of the last change that is more than a
	// change of the progress text or the download.
	stateRevision int64
	// Sandboxes are the running sandboxes that got the login of an
	// operation of the kind OpSecretLogin, with what each of them needs.
	// It is set when the login is complete (SetOperationSandboxes). Only
	// the API answers of the operation show it.
	Sandboxes []CredentialSandbox `json:"-"`

	// Download is the download of the layers of a template while the
	// operation pulls one, or nil. It changes some times each second, so no
	// event tells about it, and it is not in the events. Only the API
	// answers of the operation show it.
	Download *Download `json:"-"`

	// ended is FinishedAt with the reading of the monotonic clock, for the
	// age of the operation (pruneOpsLocked).
	ended time.Time
}

// Download is the state of a download.
type Download struct {
	DoneBytes  int64
	TotalBytes int64
}

// ExecRequest is the input of Exec.
type ExecRequest struct {
	// Agent returns the agent session, and starts the agent if it does not run.
	Agent bool
	// AgentArgs are the arguments of the agent for this run, in the place
	// of those that the sandbox keeps (CreateRequest.AgentArgs). Nil means
	// the arguments of the sandbox. Only with Agent.
	AgentArgs *[]string
	// Resume goes on with the last conversation of the agent. An agent
	// with no conversation starts a new one. Only with Agent.
	Resume bool
	// Headless runs the command of the agent as a command of its own, with
	// no terminal, beside the agent session. Only with Agent.
	Headless bool
	// Prompt is one task that the agent does with no terminal. It includes
	// Headless. Only with Agent.
	Prompt  string
	Cmd     []string
	Env     map[string]string
	Workdir string
	User    string
	TTY     bool
	Stdin   bool
	Rows    int
	Cols    int
	// Detach starts the command at once. Else it starts at the first attach.
	Detach bool
}

// Exec is a command session.
type Exec struct {
	ID        string    `json:"id"`
	SandboxID string    `json:"sandbox_id"`
	Cmd       []string  `json:"cmd"`
	TTY       bool      `json:"tty"`
	Running   bool      `json:"running"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	CreatedAt time.Time `json:"created_at"`

	// Agent tells that this is the answer to a request with
	// ExecRequest.Agent. Only then the next fields have a value.
	Agent bool `json:"-"`
	// Started tells that the request started the agent. It is false when
	// the agent session ran already.
	Started bool `json:"-"`
	// Resumed tells that the agent goes on with its last conversation.
	Resumed bool `json:"-"`
	// Conversation tells that the agent had a conversation before this
	// start.
	Conversation bool `json:"-"`
	// PromptConversation tells that a request with ExecRequest.Resume and
	// no prompt found only a conversation that needs a prompt.
	PromptConversation bool `json:"-"`
}

// TemplateInfo is a template and its use.
type TemplateInfo struct {
	*templates.Template
	InUse bool
	// Agent is the agent label of the template.
	Agent string
	// Space is the disk space of the template.
	Space templates.Space
}

// Usage is the disk usage of one sandbox.
type Usage struct {
	ID    string
	Name  string
	Bytes int64
	// CheckpointBytes are the bytes of the checkpoints. Bytes does not
	// have them. On a file system with clones, blocks that a checkpoint
	// shares with the sandbox can count two times.
	CheckpointBytes int64
	// Limit is the disk limit.
	Limit      int64
	State      State
	LastUsedAt time.Time
}

// TemplatePrune is the request of PruneTemplates.
type TemplatePrune struct {
	// All also selects the templates that have a reference, when no sandbox
	// uses them.
	All bool
	// DryRun removes nothing.
	DryRun bool
}

// TemplatePruneResult is the result of PruneTemplates.
type TemplatePruneResult struct {
	Templates []TemplateInfo
	// LeftoverBytes is the part of FreedBytes that no template used.
	LeftoverBytes int64
	FreedBytes    int64
}

// Options configure a Manager.
type Options struct {
	Paths paths.Paths
	// Settings returns the current settings.
	Settings func() config.Settings
	// Drivers are the backends by name.
	Drivers   map[string]backend.Driver
	Templates *templates.Store
	Policy    *policy.Engine
	Secrets   secrets.Store
	Bus       *events.Bus
	Gateway   *gateway.Gateway
	// Transport sends the requests for the files and the versions of the
	// agents of the official templates. Nil means the proxy of the
	// environment and the certificates of the system.
	Transport http.RoundTripper
	// CACertPEM is installed in each guest.
	CACertPEM []byte
	Logger    *slog.Logger
	// CustomSecrets holds the definitions of the custom secrets. At create
	// and at start, a sandbox gets a binding for each custom secret of the
	// global scope and of its own scope. Remove deletes the definitions of
	// the sandbox scope. The gateway and the API must use the same store.
	// Nil means no custom secrets.
	CustomSecrets *credentials.CustomStore
	// Accounts gets the accounts of all sandboxes. Give the same value to
	// the secret store (secrets.HelperOptions.Accounts). Nil means that the
	// accounts of a sandbox have no effect.
	Accounts *secrets.Accounts
	// PortRegistry records the published host addresses of all
	// sandboxes. Give the same registry to the gateway, so that it
	// refuses a guest connection to a published port. Nil means a new
	// registry (see Manager.PortRegistry).
	PortRegistry *portfwd.Registry
	// ReservedPort tells if a connection to ip and port goes to the TLS
	// listener or the HTTP listener of the daemon. Give the function of
	// the gateway (gateway.Options.ReservedPort), so that a kit host port
	// (host-port@1) cannot connect to a listener either. Nil means no
	// reserved port.
	ReservedPort func(ip netip.Addr, port uint16) bool
	// SignConfirmer returns the Confirmer that asks the user before a
	// signature with a forwarded SSH key of the sandbox with this name.
	// The daemon gives approvals.Manager.SignConfirmer. The manager uses
	// it only for a sandbox that asks before each signature
	// (SSHAgentConfig.Confirms). With nil, such a sandbox gets no
	// signature, because nobody can answer.
	SignConfirmer func(sandbox string) sshagent.Confirmer
	// FileEvents is the host file watcher of the daemon. The manager
	// replays its events in the guests of sandboxes in direct mode (see
	// FileEventsStart). Give one Source for the daemon, and close it after
	// Close of the Manager. Nil means no replay.
	FileEvents fsevents.Source
	// OAuth connects the manager to the OAuth logins of the daemon: the
	// placeholder tokens for the agent files, the BROWSER shim, and the
	// placeholders to forget at Remove. Nil means no OAuth logins: no
	// sandbox gets agent files or the BROWSER shim.
	OAuth OAuthHooks
	// MCPServers tells if the MCP gateway has a server that a sandbox with
	// the agent can use: a definition that is approved and enabled. Some
	// agents get the gateway entry only then (agents.MCPAdapter). Nil means
	// yes. Call Manager.MCPServersChanged after a change.
	MCPServers func(sandbox, agent string) bool
	// MCPServerNames returns the names of the MCP servers of a scope, for the
	// warnings of the forks. Nil means that a fork keeps its warning.
	MCPServerNames func(scope string) []string
	// OAuthPlaceholders returns each OAuth placeholder that the daemon
	// gave to a sandbox, of all sandboxes (oauth.State.KnownAll). A
	// template save refuses a layer that holds one of them. Nil means
	// only the placeholders of the saved sandbox (OAuth).
	OAuthPlaceholders func() []string
	// Mirror is the registry mirror of the daemon. Give the same mirror to
	// the gateway. When mirror.enabled is on at the start of a sandbox,
	// the guest gets the address of the mirror, and Docker Engine in the
	// guest pulls images through it. Nil means no mirror: no sandbox gets
	// it.
	Mirror *mirror.Mirror
	// KitGrants holds the permission surfaces that the user approved for
	// kits (paths.KitGrantsFile). The manager compares the surface of the
	// kits of a sandbox with it, and PutKitGrant and the answer "always"
	// to a kit approval write it. Give the same store to the API server.
	// Nil means no grants: the kits of each sandbox need an approval.
	KitGrants *kits.GrantStore
	// Skills gives the skills of the store (skills.Store). Nil means no
	// skills.
	Skills SkillSource
	// AskKit asks the user to approve kits that ask for more than their
	// grant. The daemon gives approvals.Manager.AskKit. The manager uses
	// it only when approvals are on. With nil, such kits need a grant
	// first.
	AskKit KitAsker
	// SetAgentVersion writes the setting agents.<name>.version
	// (config.Live.SetAgentVersion). With nil, UpdateAgent gives an error.
	SetAgentVersion func(agent, version string) error
	// Org returns the limits of the organisation policy. The manager
	// reads them at each create and at each start (see the package
	// documentation). The kit code reads Constraints.KitAllowed and
	// Constraints.KitCapabilityAllowed. Nil, or a nil result, means no
	// organisation policy.
	Org func() *orgpolicy.Constraints
	// Agents holds the agent files of the user (paths.AgentsDir). Nil means
	// no such files.
	Agents *agentdef.Store
	// UpstreamProxy returns the proxy for a connection of the daemon to a
	// URL, or nil for no proxy. The check of a model server uses it. Nil
	// means no proxy.
	UpstreamProxy func(*url.URL) (*url.URL, error)
	// UpstreamRoots are the roots for the TLS certificate of a model server.
	// Nil means the roots of the system.
	UpstreamRoots *x509.CertPool
}

// Manager manages sandboxes. It is safe for concurrent use.
type Manager struct{ impl *manager }

// NewManager loads the state files, sets the template rules of each sandbox
// in the policy engine, and connects again to the helpers and guests of
// sandboxes that run.
func NewManager(ctx context.Context, opts Options) (*Manager, error) { return newManager(ctx, opts) }

// Create validates the request and starts a create operation. When a
// sandbox for the same workspace and agent exists, the operation returns it
// (and starts it if Start is true). Validation errors return at once.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (*Operation, error) {
	return m.impl.create(ctx, req)
}

// Start starts a stopped sandbox. key is an ID or a name.
func (m *Manager) Start(ctx context.Context, key string) (*Operation, error) {
	return m.impl.start(ctx, key)
}

// Stop stops a sandbox. The disk stays, unless the sandbox has AutoRemove:
// then the operation also removes the sandbox, and has no sandbox when it
// ends. The guest gets timeout to stop its processes; then the backend
// kills it. A timeout of 0 kills the guest at once.
func (m *Manager) Stop(ctx context.Context, key string, timeout time.Duration) (*Operation, error) {
	return m.impl.stop(ctx, key, timeout)
}

// Restart stops a sandbox as Stop does, and starts it. It starts a sandbox
// that does not run. A sandbox with AutoRemove stays.
func (m *Manager) Restart(ctx context.Context, key string, timeout time.Duration) (*Operation, error) {
	return m.impl.restart(ctx, key, timeout)
}

// Update changes the settings of a sandbox, and returns the sandbox with
// the new settings. key is an ID or a name. A run cannot get most of the
// settings: they then wait in Sandbox.Pending until the sandbox stops. See
// UpdateRequest.
func (m *Manager) Update(ctx context.Context, key string, req UpdateRequest) (*Sandbox, error) {
	return m.impl.updateSettings(ctx, key, req)
}

// Remove stops (with force) and removes a sandbox, its disk, its sandbox
// rules and its sandbox secrets. For a sandbox in clone mode, it also
// removes the remote of the host repository when the remote still has its
// URL. The operation of a remove that succeeds has no sandbox, unless the
// remove has warnings: then the operation shows the sandbox with only
// these warnings.
func (m *Manager) Remove(ctx context.Context, key string, force bool) (*Operation, error) {
	return m.impl.remove(ctx, key, force)
}

// RemoveWithWorktree removes a sandbox as Remove does, then the Git worktree
// that is its workspace, and the branch when Sandpit made it. It refuses a
// worktree with files that are not committed or with commits that no other
// ref has, and then removes nothing.
func (m *Manager) RemoveWithWorktree(ctx context.Context, key string, force bool) (*Operation, error) {
	return m.impl.removeWithWorktree(ctx, key, force)
}

// Get returns a copy of a sandbox. It fills DiskUsage, Services and
// AgentSession, and MemoryUsage and CPUUsage, so it can measure the disk
// and call the guest and the helper.
func (m *Manager) Get(ctx context.Context, key string) (*Sandbox, error) { return m.impl.get(ctx, key) }

// Lookup returns a copy of a sandbox by ID or name, from the memory of the
// manager. It does not measure the disk and does not call the guest, so it
// is fast. The copy has no DiskUsage, MemoryUsage, CPUUsage, Services or
// AgentSession.
func (m *Manager) Lookup(key string) (*Sandbox, error) { return m.impl.lookupCopy(key) }

// List returns copies of the sandboxes, sorted by name. It fills
// DiskUsage (the last measurement), Services, AgentStatus and PortStatus. With
// f.Usage, it also fills MemoryUsage and CPUUsage of the running
// sandboxes.
func (m *Manager) List(ctx context.Context, f ListFilter) []*Sandbox { return m.impl.list(ctx, f) }

// GuardAlerts returns the alerts of the workspace guards, the newest first.
// key is the ID or the name of a sandbox, also of a removed one, or empty for
// all. With closed, it also returns the alerts that the user accepted or
// restored.
func (m *Manager) GuardAlerts(key string, closed bool) ([]GuardAlert, error) {
	return m.impl.listGuardAlerts(key, closed)
}

// GuardChange returns an alert with the change that it tells about.
func (m *Manager) GuardChange(id string) (*GuardChange, error) { return m.impl.guardChange(id) }

// RestoreGuardAlert writes the copy of an alert back: a Git hook or Git config
// values that a guard removed, or the content of a file at the start of the
// session. The Git guards then trust it. When another file is in the place, it
// stays as the copy of a closed alert.
func (m *Manager) RestoreGuardAlert(ctx context.Context, id string) (*GuardAlert, error) {
	return m.impl.restoreGuardAlert(ctx, id)
}

// AcceptGuardAlert closes an alert: the user accepts the files as they are.
func (m *Manager) AcceptGuardAlert(id string) (*GuardAlert, error) {
	return m.impl.acceptGuardAlert(id)
}

// RemoveGuardAlert deletes an alert and its copy.
func (m *Manager) RemoveGuardAlert(id string) error { return m.impl.removeGuardAlert(id) }

// CheckGuards compares the files of the workspace that run on the host now, and
// returns the open alerts of the sandbox that no earlier call returned.
func (m *Manager) CheckGuards(ctx context.Context, key string) ([]GuardAlert, error) {
	return m.impl.checkSandboxGuards(ctx, key)
}

// Operation returns an operation. Finished operations stay for 1 hour.
func (m *Manager) Operation(id string) (*Operation, error) { return m.impl.operation(id) }

// WaitOperation returns an operation when its Revision is not revision, and
// when it has ended. It waits for this for at most timeout, or until ctx
// ends, and then returns the operation as it is. After a change of only the
// progress text, it answers not earlier than opProgressGap after the call.
func (m *Manager) WaitOperation(ctx context.Context, id string, revision int64, timeout time.Duration) (*Operation, error) {
	return m.impl.waitOperation(ctx, id, revision, timeout)
}

// Exec makes a command session in a running sandbox.
func (m *Manager) Exec(ctx context.Context, key string, req ExecRequest) (*Exec, error) {
	return m.impl.exec(ctx, key, req)
}

// AgentStatus returns what the agent of a running sandbox does now. It is
// fast: it does not call the guest. ok is false when the sandbox does not
// run and when the state is not known.
func (m *Manager) AgentStatus(key string) (st agentstate.Status, ok bool) {
	return m.impl.agentStatusOf(key)
}

// AgentInUse tells if a user is at a terminal of the agent of a sandbox:
// the user typed there a moment ago. It is also true for a user who ended
// the agent program a moment ago.
func (m *Manager) AgentInUse(key string) bool { return m.impl.agentInUse(key) }

// NotifyHooks runs the programs of the settings key hooks.notify for a
// notification about a sandbox, in the background.
func (m *Manager) NotifyHooks(key, event, title, message string) {
	m.impl.notifyHooks(key, event, title, message)
}

// NotifyTaskHooks does the same for the end of a task (package tasks).
// repository is the folder of its Git repository.
func (m *Manager) NotifyTaskHooks(task, repository, event, title, message string) {
	m.impl.notifyTaskHooks(task, repository, event, title, message)
}

// GetExec returns a command session.
func (m *Manager) GetExec(ctx context.Context, id string) (*Exec, error) {
	return m.impl.getExec(ctx, id)
}

// Logs gives the logs of a sandbox to emit: the output of its agent, and the
// log of its helper process. It first gives the entries of before, in one
// call. With Follow, it then gives new entries as they come, until the
// sandbox stops or ctx ends. While there is no new entry, emit gets an empty
// list from time to time, so that the caller finds a client that is gone.
// emit runs in the goroutine of the caller.
func (m *Manager) Logs(ctx context.Context, key string, req LogRequest, emit func([]LogEntry) error) error {
	return m.impl.logs(ctx, key, req, emit)
}

// Attach starts the session if it waits for its first attach, and returns
// the guest attach stream. The stream carries guestproto typed frames. The
// caller closes it.
func (m *Manager) Attach(ctx context.Context, execID string) (net.Conn, error) {
	return m.impl.attach(ctx, execID)
}

// CopyFrom returns a tar stream of path from a running sandbox. The stream
// is untrusted data from the guest.
func (m *Manager) CopyFrom(ctx context.Context, key, path string, followLinks bool) (io.ReadCloser, error) {
	return m.impl.copyFrom(ctx, key, path, followLinks)
}

// CopyTo extracts a tar stream into the folder path of a running sandbox.
func (m *Manager) CopyTo(ctx context.Context, key, path string, tar io.Reader) error {
	return m.impl.copyTo(ctx, key, path, tar)
}

// PushAgentFiles sends the credential files of the OAuth adapter of the
// agent to a running sandbox, for example after a login. key is an ID or
// a name. The guest agent merges the files into the home folder of the
// agent user (guestproto.OpAgentFiles). It waits while another operation
// of the sandbox runs. A sandbox that does not run, or that has no OAuth
// login, gets nothing, and the result is nil.
func (m *Manager) PushAgentFiles(ctx context.Context, key string) error {
	e, xerr := m.impl.lookup(key)
	if xerr != nil {
		return xerr
	}
	return m.impl.pushAgentFiles(ctx, e)
}

// DiffOptions are the options of Diff.
type DiffOptions struct {
	// Paths selects the changes at these paths or under these folders.
	// With no paths, Diff gives all changes. A path is relative to the
	// workspace, or an absolute path in the workspace (the guest path or
	// the real host path). The path "." selects all changes.
	Paths []string
	// Stat also counts the added and deleted lines of each change
	// (review.Stat). This reads the content of the changed files.
	Stat bool
	// Git and Ignored also give the changes in the .git folders and in the
	// ignored paths (review.CompareOptions).
	Git, Ignored bool
}

// PatchOptions are the options of Patch.
type PatchOptions struct {
	// Paths selects the changes, as DiffOptions.Paths does.
	Paths []string
	// Context is the number of context lines around each change, from 0
	// to review.MaxContext. The API default is review.DefaultContext.
	Context int
	// Binary puts the content of the binary files in the patch
	// (review.PatchOptions.Binary).
	Binary bool
	// Git and Ignored select the changes, as in DiffOptions.
	Git, Ignored bool
	// Expect holds the digests of the changes that the client saw, in the
	// form of review.ApplyRequest.Expect. With expect items, Patch first
	// checks that the changes are exactly these changes
	// (review.CheckSeen). The guest tar stream must then match the
	// SHA-256 of these digests, so the patch shows the content that an
	// apply with the same expect items writes.
	Expect []review.Expect
}

// Diff compares the changes of a sandbox in review mode with the host
// workspace, and returns them. key is an ID or a name. A running sandbox
// needs a guest agent with guestproto.FeatureReview. A stopped sandbox
// needs a backend that can read its upper layer (backend.ReviewReader).
// Diff updates the summary of the review state when it compares all
// changes (Sandbox.Review).
//
// The error codes: CodeInvalid for a sandbox in another mode or a bad
// path; CodeConflict for a stopped sandbox whose backend cannot read the
// upper layer, and while an operation changes the state of the sandbox;
// CodeUnavailable when the guest agent cannot list the changes. The paths
// and link targets of the result come from the guest, so show them only in
// an escaped form.
func (m *Manager) Diff(ctx context.Context, key string, o DiffOptions) (*review.Diff, error) {
	return m.impl.diff(ctx, key, o)
}

// Patch writes the changes of a sandbox in review mode as a patch in the
// format of "git diff" (review.WritePatch). key is an ID or a name. Patch
// compares the changes first, so the errors of Diff come before the body.
// Patch also reads the first 4 MiB of the patch before it returns, so the
// error of a patch of up to 4 MiB also comes before the body. After that,
// the rest of the patch streams, and a Read of the stream returns an error
// that stops the patch, for example review.ErrPatchLimit. The caller
// closes the stream, and ctx must stay valid until then. The patch is
// guest data. With o.Expect, a change that is not a change of o.Expect
// gives CodeConflict, and there is no patch.
func (m *Manager) Patch(ctx context.Context, key string, o PatchOptions) (io.ReadCloser, error) {
	return m.impl.patch(ctx, key, o)
}

// Apply copies the selected changes of a sandbox in review mode to the
// host workspace, or discards them (review.Apply). key is an ID or a name.
// Apply holds the operation lock of the sandbox, so a start, a stop and a
// remove wait for it. It records the applied and the discarded changes in
// the review state, and sends an events.TypeReview event after each apply
// or discard that is not a dry run. A path of req.Paths has the forms of
// DiffOptions.Paths.
//
// The result lists each change, also the refused changes and the
// conflicts. When an I/O error stops the apply, Apply returns the result
// and the error: the result tells what Apply did. The error codes are as
// for Diff, and also CodeInvalid for a request that review.CheckApplyRequest
// refuses, for a path that selects no change, and for an apply of all
// changes when the list of the changes is not complete.
func (m *Manager) Apply(ctx context.Context, key string, req review.ApplyRequest) (*review.ApplyResult, error) {
	return m.impl.apply(ctx, key, req)
}

// CheckClone counts the commits and the files that are only in the clone of a
// running sandbox in clone mode, and returns the sandbox with the numbers.
// With clone.auto_fetch, it first fetches the commits into the host
// repository (see also SetCloneHold). For a stopped sandbox, it returns the
// numbers of its stop.
func (m *Manager) CheckClone(ctx context.Context, key string) (*Sandbox, error) {
	return m.impl.checkCloneNow(ctx, key)
}

// SetCloneHold sets a function that tells why the commits of a sandbox in clone
// mode must not go to the host repository now, or "". Each other sandbox of the
// repository can read all that is there. The manager then only counts the
// commits, as with clone.auto_fetch off. f must not wait for the manager.
func (m *Manager) SetCloneHold(f func(sb *Sandbox) string) {
	m.impl.mu.Lock()
	defer m.impl.mu.Unlock()
	m.impl.cloneHold = f
}

// PullTemplate starts a template pull operation.
func (m *Manager) PullTemplate(ctx context.Context, ref string) (*Operation, error) {
	return m.impl.pullTemplate(ctx, ref)
}

// MakeAgentTemplate starts an operation of the kind OpTemplatePull that makes
// the official template of an agent again, on the newest base image. The
// template has the version of the agent that the settings select. base is
// slim, docker, full or the base image of the settings. When it is empty, the
// settings select the base image, as for a new sandbox.
//
// The error codes before the operation starts: CodeInvalid for an unknown
// agent, an agent with no official template and another base image, and
// CodeUnavailable with no template store.
func (m *Manager) MakeAgentTemplate(ctx context.Context, agent, base string) (*Operation, error) {
	return m.impl.makeAgentTemplate(agent, base)
}

// SandboxOperation returns the ID of the operation that works on the sandbox
// with the ID id, or "" when there is none. With several operations, it is
// the oldest one, because the other ones wait for it.
func (m *Manager) SandboxOperation(id string) string {
	return m.impl.sandboxOperation(id)
}

// SaveRequest is the request of SaveTemplate.
type SaveRequest struct {
	// Sandbox is the name or the ID of the sandbox.
	Sandbox string
	// Ref is the reference of the new template, for example
	// "my-template:1". It must be a registry reference with no digest,
	// and not the name of an official template.
	Ref string
	// Stop stops a running sandbox first, and starts it again after the
	// save.
	Stop bool
	// IncludeWorkspace also saves the workspace on the sandbox disk. Only
	// a sandbox in mountless or clone mode can use it.
	IncludeWorkspace bool
	// Exclude are more guest paths to leave out of the template. Each
	// path is absolute or starts with "~/", the home folder of the agent
	// user. At most 64 paths.
	Exclude []string

	// labels and createdBy go into the config of the image (personal.go).
	labels    map[string]string
	createdBy string
}

// SaveTemplate starts an operation of the kind OpTemplateSave, which saves
// a sandbox as a template (see the section Template save of the package
// documentation). Its Target is the normalised reference of the new
// template. When it succeeds, Operation.Template is the new template, and
// Operation.Sandbox is the sandbox, with a warning for the entries that
// the template cannot hold and for a restart that failed.
//
// The error codes before the operation starts: CodeInvalid for a bad
// request, CodeNotFound for an unknown sandbox, CodeNotImplemented for a
// backend that cannot export the changes of a sandbox, CodeConflict for a
// running sandbox without Stop and for a sandbox that is being created or
// removed, and CodeUnavailable when the template store or the backend is
// not available. The operation fails with CodeConflict when the layer has
// secret material, or when it is larger than a limit or not valid. It
// fails with CodeUnavailable when the disk has too little free space.
func (m *Manager) SaveTemplate(ctx context.Context, req SaveRequest) (*Operation, error) {
	return m.impl.saveTemplate(ctx, req)
}

// UpdateAgent starts an operation of the kind OpAgentUpdate, which gives
// the new sandboxes of an agent another version of the agent: it makes the
// template with this version, and then writes the setting
// agents.<name>.version. The sandboxes that exist keep their template. Its
// Target is the name of the agent, and Operation.Template is the template.
//
// version is a value of the setting: config.VersionPinned,
// config.VersionLatest or a version number. An empty version is the newest
// version, and the setting then stays config.VersionLatest, or gets the
// number of this version. It never gives an older version.
//
// The error codes before the operation starts: CodeInvalid for an unknown
// agent, an agent with no version and a bad version, CodeConflict for an
// agent with a template in the settings, and CodeUnavailable with no
// template store.
func (m *Manager) UpdateAgent(ctx context.Context, name, version string) (*Operation, error) {
	return m.impl.updateAgent(name, version)
}

// Templates returns the templates and their use.
func (m *Manager) Templates() []TemplateInfo { return m.impl.templates() }

// RemoveTemplate removes a template that no sandbox uses.
func (m *Manager) RemoveTemplate(key string) error { return m.impl.removeTemplate(key) }

// RenewLease starts the lease time of a builder sandbox again. It gives
// CodeConflict when the builder does not have this lease (any more).
func (m *Manager) RenewLease(key, lease string) error { return m.impl.renewLease(key, lease) }

// ReleaseBuilder ends the lease of a builder sandbox at the end of a build
// (operation OpBuilderRelease or OpRemove). A builder with a cache stops
// and stays for the next build. Another builder goes. With keep, the
// builder becomes an ordinary sandbox and runs on.
func (m *Manager) ReleaseBuilder(key, lease string, keep bool) (*Operation, error) {
	return m.impl.releaseBuilder(key, lease, keep)
}

// PruneBuildCache removes the kept builder sandboxes that no build uses.
func (m *Manager) PruneBuildCache(ctx context.Context) (*BuildCachePruned, error) {
	return m.impl.pruneBuildCache(ctx)
}

// BuildCacheUsage returns the bytes of the builder sandboxes.
func (m *Manager) BuildCacheUsage(ctx context.Context) int64 { return m.impl.buildCacheUsage(ctx) }

// PruneTemplates removes the templates that no sandbox uses, and the files
// that a pull left when it stopped. It returns a conflict while a pull, a
// create, a recreate or an import runs.
func (m *Manager) PruneTemplates(ctx context.Context, req TemplatePrune) (*TemplatePruneResult, error) {
	return m.impl.pruneTemplatesNow(ctx, req)
}

// TemplateLeftovers returns the bytes of the files in the template store that
// no template uses. DiskUsage includes them. ok is false while a pull runs.
func (m *Manager) TemplateLeftovers() (n int64, ok bool) {
	if m.impl.tpl == nil {
		return 0, true
	}
	return m.impl.tpl.LeftoverBytes()
}

// DiskUsage returns the bytes of the template store and of each sandbox
// that is not a builder.
func (m *Manager) DiskUsage(ctx context.Context) (int64, []Usage) { return m.impl.diskUsage(ctx) }

// Counts returns the number of sandboxes and of running sandboxes.
func (m *Manager) Counts() (total, running int) { return m.impl.counts() }

// Ports returns the published ports of a sandbox with their live state,
// sorted by host address and port. key is an ID or a name.
func (m *Manager) Ports(ctx context.Context, key string) ([]PortStatus, error) {
	return m.impl.ports(ctx, key)
}

// PublishPort publishes the guest port of p on the host address and port
// of p. A zero p.HostIP means 127.0.0.1. The manager sets p.CreatedAt.
//
// With the host port 0, the manager selects a free host port: the number of
// the guest port when it is free and not below 1024, else a port from the
// system. The manager keeps the port that it selected. When the guest port
// has a host port on the same host address already, PublishPort returns
// that port.
//
// The manager keeps the port in the state of the sandbox. When the sandbox
// runs, it opens the host port at once, and a bind error returns. When the
// sandbox is stopped, it opens the host port at the next start. A publish
// that is the same as a published port returns that port, and tries the
// bind again if its state is failed.
//
// The error codes: CodeInvalid for a mapping that is not correct or a
// host address that the host does not have; CodeConflict when another
// sandbox, another program or another port of this sandbox has the
// address, when the sandbox has portfwd.MaxMappings ports, and while the
// sandbox is created or removed; CodeForbidden when the host does not let
// the daemon listen on the address. When the guest agent of a running
// sandbox cannot forward ports, the port is kept with the state failed.
func (m *Manager) PublishPort(ctx context.Context, key string, p portfwd.Mapping) (PortStatus, error) {
	return m.impl.publishPortMapping(ctx, key, p, publishOptions{})
}

// UnpublishPort removes the published ports of a sandbox on hostPort. When
// hostIP is not nil, it removes only the port on that host address; else
// it removes the ports on all host addresses. It closes the host ports and
// their connections, releases the addresses, and returns the number of
// ports that it removed. No match gives CodeNotFound.
func (m *Manager) UnpublishPort(ctx context.Context, key string, hostIP *netip.Addr, hostPort uint16) (int, error) {
	return m.impl.unpublishPortMapping(ctx, key, hostIP, hostPort)
}

// PortRegistry returns the registry of the published ports of all
// sandboxes: Options.PortRegistry, or the registry that the manager made.
func (m *Manager) PortRegistry() *portfwd.Registry { return m.impl.portReg }

// EnsureHelper returns the name of the helper sandbox of the stdio MCP
// server srv for the sandbox parent (an ID or a name), and makes sure that
// the helper runs (see the section Helper sandboxes of the package
// documentation). It makes the helper when the parent has none for the
// name of srv, and makes it again when the definition changed. It waits
// for the create or the start, so it can take a long time, for example
// for a template pull. When ctx ends first, the operation continues.
//
// The error codes: CodeInvalid for a definition that is not a valid stdio
// server and for a parent that is a helper; CodeNotFound for an unknown
// parent; CodeConflict for a parent that does not run and when the names
// of the helper are taken; and the codes of Create and Start.
func (m *Manager) EnsureHelper(ctx context.Context, parent string, srv mcpdef.Server) (string, error) {
	return m.impl.ensureHelper(ctx, parent, srv)
}

// StartHelperProcess starts the command argv in the running helper
// sandbox helper (an ID or a name), with standard input and output and no
// terminal. The process gets the guest variables of the helper and env.
// It runs until it ends, until Kill, or until the helper stops. Its use
// prevents the idle stop of the helper. A sandbox that is not a helper
// gives CodeInvalid.
func (m *Manager) StartHelperProcess(ctx context.Context, helper string, argv []string, env map[string]string) (*HelperProcess, error) {
	return m.impl.startHelperProcess(ctx, helper, argv, env)
}

// HelperName returns the name of the helper sandbox of the MCP server
// server (a name, or a key "<scope>/<name>") for the sandbox with the name
// parent: the name of the helper that exists, else "<parent>-mcp-<server>"
// in the form that EnsureHelper gives.
func (m *Manager) HelperName(parent, server string) string { return m.impl.helperName(parent, server) }

// Close stops the background work. It does not stop the sandboxes.
func (m *Manager) Close() error { return m.impl.close() }
