// Package guestproto is the protocol between the daemon and sandpit-init,
// the guest agent.
//
// On the gVisor backend, the helper listens on a Unix socket in the runtime
// folder of the sandbox, and gives each connection to sandpit-init over the
// file descriptor of ConnsFDFlag (package connpass). The microVM backends
// use vsock port VsockPort with the same protocol. In a microVM, sandpit-init
// first reads a BootConfig from BootConfigPath.
//
// The daemon runs a yamux client on the connection, and opens one stream for
// each call. The guest never opens a stream: the daemon ends the session
// when it does. A stream starts with a Request frame from the daemon and a
// Response frame from the guest. Some calls then carry more data:
//
//   - OpExecAttach: frames in both directions (see Frame types).
//   - OpFilesGet: a tar stream from the guest, then EOF.
//   - OpFilesPut: a tar stream from the daemon; the daemon closes its write
//     side, and the guest writes a second Response frame when it is done.
//   - OpPortForward: forward frames in both directions (FrameFwdData and
//     FrameFwdCloseWrite). Before it answers, the guest agent connects to
//     TCP port Request.GuestPort on a loopback address of the guest. It
//     connects to no other address.
//   - OpSSHAgentAccept: the guest answers at once. When a guest program
//     connects to SSHAgentSocket, the guest writes one SSHAgentConn frame.
//     Then the stream carries the raw bytes of the SSH agent protocol in
//     both directions. The daemon keeps one such call open, so that the
//     guest never opens a stream.
//   - OpFSEvents: Request.Roots gives the guest folders. The daemon writes
//     FSBatch frames, and the guest answers each batch with an FSAck frame.
//     WriteFSBatch, ReadFSBatch and ReadFSAck apply the limits.
//   - OpDiskBuild: Request.Layers gives the layers. After an OK Response
//     frame, the daemon writes exactly Layer.Size raw bytes for each layer,
//     in that sequence, with no frames. Then it closes its write side. The
//     guest writes a second Response frame when all the layers are on the
//     disk. It does not wait for the end of the stream. After an error, the
//     guest writes the second Response frame at once, and then reads and
//     discards the rest of the stream.
//   - OpReviewList, OpReviewBoot and OpReviewGet: the upper layer of the
//     review overlay (see review.go). OpReviewList and OpReviewBoot write
//     ReviewBatch frames, and OpReviewGet writes a tar stream of the
//     entries of Request.Paths.
//   - OpReviewSync: after an OK Response frame, the daemon writes the host
//     versions of applied files as batches of ReviewSync frames with their
//     content, and the guest answers each one with a ReviewSynced frame
//     (see reviewsync.go).
//   - OpBrowserAccept: as OpSSHAgentAccept, for the BROWSER shim (see
//     browser.go). The guest writes one BrowserOpen frame, and the daemon
//     answers with one BrowserResult frame.
//   - OpAgentState: after an OK Response frame, the guest writes an
//     AgentState frame for each change of the state of the agent session
//     (see agentstate.go). The daemon keeps one such call open.
//   - OpClock: the guest compares its clock with Request.Clock, and
//     corrects a large difference (see clock.go). It answers with one
//     Response frame.
//   - OpStats: the guest answers with one Response frame with the CPU time
//     and the memory that it uses (see stats.go).
//   - OpAgentFiles: the guest writes the agent files of Request.Files and
//     answers with one Response frame.
//   - OpLayerExport: only an export VM serves it (see layer.go). After an
//     OK Response frame, the guest writes the layer in FrameLayerData
//     frames and ends with one FrameLayerEnd frame.
//   - OpKitInstall and OpKitStart: the guest runs the hooks of
//     Config.Kit, and OpKitStart also writes the kit files and starts the
//     workload (see kit.go). The guest answers with one Response frame
//     with Response.Kit.
//   - OpPortReverse: the guest listens on the loopback port of
//     Request.Reverse, and answers with an OK Response frame. It answers
//     with a second OK Response frame when a guest program connects, and
//     then the stream carries that connection as forward frames (see
//     kit.go).
//   - OpSSHServe: after an OK Response frame, the stream carries the raw
//     bytes of one SSH connection, with the guest agent as the SSH server
//     (see ssh.go). Request.SSH holds a private key: it never goes in a
//     log.
//   - OpPortWatch: after an OK Response frame, the guest writes a PortList
//     frame, and a new one each time the listening ports of the guest
//     change (see portwatch.go).
//   - OpAgentConversation: the guest answers with one Response frame with
//     Response.Found (see conversation.go).
//   - OpDisplayStatus: the guest answers with one Response frame with
//     Response.Display (see display.go).
//   - OpDisplayConnect: after an OK Response frame, the stream carries the
//     raw bytes of one RFB (VNC) connection to the VNC server of the
//     display (see display.go).
//   - OpDiskFreeze: the guest writes nothing to its disk until the daemon
//     sends one byte or closes the stream (see freeze.go).
//
// OpPortForward, OpSSHAgentAccept, OpFSEvents, OpDiskBuild, OpClock,
// OpStats, OpReviewList, OpReviewBoot, OpReviewGet, OpReviewSync,
// OpBrowserAccept, OpAgentFiles, OpLayerExport, OpKitInstall, OpKitStart,
// OpPortReverse, OpSSHServe, OpPortWatch, OpDisplayStatus,
// OpDisplayConnect, OpAgentConversation and OpDiskFreeze are optional.
// An older guest agent answers an operation that it does not know with
// OK false.
// The hello and health answers list the optional operations that the guest
// agent supports in Response.Features, for example FeaturePortForward. The
// daemon uses an operation only when its feature is in that list. An older
// guest agent sends no list, and it answers "unknown operation". The hello
// and health answers also list the features that work only in part in
// Response.Limited, for example LimitedDockerNetwork.
//
// The guest agent answers hello, health and shutdown at once. Each other
// request waits until the boot steps end. When its stream closes in that
// time, the guest agent drops the request: the client has gone, and its
// command must not run later. The daemon closes the stream of a call that
// it does not wait for any more.
//
// A frame is a 4-byte big-endian length and the payload. Request and
// Response are JSON. All data from the guest is untrusted.
package guestproto

import (
	"context"
	"io"
	"net"
	"time"
)

// Version is the protocol version.
const Version = 1

// MaxFrame is the largest frame.
const MaxFrame = 1 << 20

// ListenPath is the guest path of the agent socket when sandpit-init starts
// with no ConnsFDFlag and not in a microVM. No backend starts it like this
// now. Guest agents before ConnsFDFlag used it on the gVisor backend.
const ListenPath = "/run/sandpit/agent.sock"

// ConnsFDFlag is the flag of sandpit-init with the number of the file
// descriptor that gives the connections of the daemon (package connpass).
// The gVisor backend uses it.
const ConnsFDFlag = "conns-fd"

// GuestDir is the read-only folder in the guest with the config and the CA
// certificate.
const GuestDir = "/.sandpit"

// ConfigPath is the guest path of the Config file.
const ConfigPath = GuestDir + "/config.json"

// CACertPath is the guest path of the Sandpit CA certificate.
const CACertPath = GuestDir + "/ca.pem"

// AgentExecID is the ID of the agent session.
const AgentExecID = "agent"

// ErrAgentRunning is the error text of an OpExecStart with Request.New for
// an agent session that runs.
const ErrAgentRunning = "the agent session is already running"

// Operations.
const (
	OpHello         = "hello"
	OpHealth        = "health"
	OpExecStart     = "exec.start"
	OpExecAttach    = "exec.attach"
	OpExecStatus    = "exec.status"
	OpExecSignal    = "exec.signal"
	OpExecResize    = "exec.resize"
	OpFilesGet      = "files.get"
	OpFilesPut      = "files.put"
	OpProcessLookup = "process.lookup"
	OpShutdown      = "shutdown"

	// Optional operations. A guest agent supports each one only when its
	// feature is in the hello answer.

	// OpPortForward connects a stream to a TCP port on the guest loopback
	// address. Feature: FeaturePortForward.
	OpPortForward = "port.forward"
	// OpSSHAgentAccept waits for one guest connection to SSHAgentSocket.
	// Feature: FeatureSSHAgent.
	OpSSHAgentAccept = "ssh-agent.accept"
	// OpFSEvents replays host file events in the guest. Feature:
	// FeatureFSEvents.
	OpFSEvents = "fs.events"
	// OpDiskBuild writes the layers of a template to the disk of a builder
	// VM. Feature: FeatureDiskBuild.
	OpDiskBuild = "disk.build"
)

// Features of the guest agent. The hello and health answers list them in
// Response.Features.
const (
	FeaturePortForward = "port-forward"
	FeatureSSHAgent    = "ssh-agent"
	FeatureFSEvents    = "fs-events"
	FeatureDiskBuild   = "disk-build"
)

// Limited features. The hello and health answers list them in
// Response.Limited.
const (
	// LimitedDockerNetwork: dockerd runs, but containers on a Docker
	// bridge network cannot connect out of the sandbox. Containers with the
	// host network still work.
	LimitedDockerNetwork = "docker-network"
)

// Frame types of an OpPortForward stream. Both sides use them. A stream
// that ends with no FrameFwdCloseWrite from the peer is an abort. A frame
// of an unknown type, or with more than MaxFwdData bytes of data, also
// aborts the stream.
const (
	// FrameFwdData carries connection data.
	FrameFwdData byte = 16
	// FrameFwdCloseWrite tells that the sender sends no more data. The
	// sender can still read.
	FrameFwdCloseWrite byte = 17
)

// MaxFwdData is the largest data of a FrameFwdData frame.
const MaxFwdData = 64 << 10

// The guest paths of the SSH agent socket. The folder is on a tmpfs, not
// on a host folder.
const (
	SSHAgentSocketDir = "/run/sandpit-ssh"
	SSHAgentSocket    = SSHAgentSocketDir + "/agent.sock"
)

// Limits of an FSBatch.
const (
	// MaxFSBatch is the largest number of events in a batch.
	MaxFSBatch = 1024
	// MaxFSPath is the largest length of FSEvent.Path in bytes.
	MaxFSPath = 4096
)

// Kinds of an FSEvent.
const (
	FSCreate = "create"
	FSWrite  = "write"
	FSRemove = "remove"
	FSRename = "rename"
	FSAttrib = "attrib"
	// FSOverflow tells that the host lost events.
	FSOverflow = "overflow"
)

// MicroVM boot values.
const (
	// VsockPort is the vsock port of the guest agent in a microVM.
	VsockPort uint32 = 1024
	// BootConfigPath is the guest path of the BootConfig file in the boot
	// share.
	BootConfigPath = "/vm.json"
	// BootModeSandbox boots a sandbox.
	BootModeSandbox = "sandbox"
	// BootModeBuild boots a builder VM that writes a template disk.
	BootModeBuild = "build"
	// DiskSerialBase is the serial of the read-only base disk.
	DiskSerialBase = "sandpit-base"
	// DiskSerialLayers is the serial of the read-only layers disk.
	DiskSerialLayers = "sandpit-layers"
	// DiskSerialRW is the serial of the read-write disk.
	DiskSerialRW = "sandpit-rw"
)

// The default UID and GID of the agent user. The daemon sends them on a
// host that has no Unix user IDs, for example Windows. When Config has no
// agent UID, sandpit-init uses DefaultAgentUID. When Config has no agent
// GID, sandpit-init uses the agent UID.
const (
	DefaultAgentUID = 1000
	DefaultAgentGID = 1000
)

// Config is the guest configuration. The backend writes it to ConfigPath
// as JSON before the guest starts.
type Config struct {
	SandboxID string `json:"sandbox_id"`
	Name      string `json:"name"`
	Hostname  string `json:"hostname"`
	// AgentUser is the non-root user that runs the agent, normally "agent".
	// sandpit-init makes the user if the template has no such user.
	AgentUser string `json:"agent_user"`
	AgentUID  int    `json:"agent_uid"`
	AgentGID  int    `json:"agent_gid"`
	AgentHome string `json:"agent_home"`
	// Workdir is where the agent starts.
	Workdir string `json:"workdir"`
	// StartDir is the folder where the agent and the commands with no
	// folder start, in place of Workdir. When it does not exist, they start
	// in Workdir. Empty means Workdir.
	StartDir string `json:"start_dir,omitempty"`
	// MakeStartDir makes StartDir at the boot when it does not exist. The
	// daemon does not set it for a folder in the workspace: the guest must
	// not make a folder on the host, or in a clone that does not exist yet.
	MakeStartDir bool `json:"make_start_dir,omitempty"`
	// AgentCommand is the agent start command and its arguments.
	AgentCommand []string `json:"agent_command"`
	// AgentAutostart starts the agent session at boot.
	AgentAutostart bool `json:"agent_autostart"`
	// Env is added to the environment of the agent and of each exec. It has
	// the credential placeholders, the proxy variables and the CA variables.
	Env map[string]string `json:"env"`
	// GitName and GitEmail come from the host Git configuration.
	GitName  string `json:"git_name,omitempty"`
	GitEmail string `json:"git_email,omitempty"`
	// Docker turns on lazy start of dockerd on the first use of
	// /var/run/docker.sock.
	Docker bool `json:"docker"`
	// DockerArgs are extra dockerd arguments for this backend.
	DockerArgs []string `json:"docker_args,omitempty"`
	// Sudo gives the agent user password-less sudo.
	Sudo bool `json:"sudo"`
	// SSHAgent turns on the SSH agent socket at SSHAgentSocket.
	SSHAgent bool `json:"ssh_agent"`
	// DockerSNAT turns on IP forwarding and a source NAT rule for the
	// Docker networks before the first start of dockerd.
	DockerSNAT bool `json:"docker_snat"`
	// DockerLegacyIPTables makes dockerd use the legacy iptables programs.
	DockerLegacyIPTables bool `json:"docker_legacy_iptables"`
	// DockerAnnounce makes each container announce its network address to
	// its neighbours when it starts. The netstack of gVisor needs it (see
	// package runcwrap).
	DockerAnnounce bool `json:"docker_announce,omitempty"`
	// DockerContainerCA gives each container and each RUN step of a build
	// the Sandpit CA, with a read-only mount and variables (see package
	// runcwrap).
	DockerContainerCA bool `json:"docker_container_ca,omitempty"`
	// Review turns on review mode: the workspace is an overlay, and the
	// guest agent serves OpReviewList and OpReviewGet. Nil is direct
	// mode.
	Review *ReviewConfig `json:"review,omitempty"`
	// Browser turns on the BROWSER shim at BrowserShim and its socket at
	// BrowserSocket.
	Browser bool `json:"browser,omitempty"`
	// Files are the agent files that the guest agent writes before the
	// agent starts. They have at most MaxAgentFiles items.
	Files []AgentFile `json:"files,omitempty"`
	// Context has the instruction files of the agents that get or lose
	// the section of Sandpit before the agent starts (see
	// agentcontext.go). They have at most MaxContextFiles items.
	Context []ContextFile `json:"context,omitempty"`
	// Seeds are the text files that the guest agent writes into the home
	// folder of the agent user before Files (see seed.go). A guest agent
	// that does not know the field writes none; at a start, the guest agent
	// is always the one of the daemon.
	Seeds []SeedFile `json:"seeds,omitempty"`
	// TOMLKeys are the keys that the guest agent sets in TOML files after
	// Seeds and before Files (see tomlkeys.go). As for Seeds, the guest
	// agent of a start always knows the field.
	TOMLKeys []TOMLKeys `json:"toml_keys,omitempty"`
	// AgentConfig is the configuration of the user for the agent (see
	// agentconfig.go). Nil means that the guest agent changes nothing.
	AgentConfig *AgentConfig `json:"agent_config,omitempty"`
	// RegistryMirror is the URL of the registry mirror of the gateway, for
	// example "http://registry.sandpit.internal:5000". Empty means no
	// mirror.
	RegistryMirror string `json:"registry_mirror,omitempty"`
	// Kit is the kit configuration of the sandbox (see kit.go). Nil means
	// a sandbox with no kit.
	Kit *KitConfig `json:"kit,omitempty"`
	// Display turns on the virtual display of the sandbox (see
	// display.go). Nil means no display.
	Display *DisplayConfig `json:"display,omitempty"`
	// MountParents are the guest paths of mounts whose mount points the
	// backend made as root. The folders above them in AgentHome go to the
	// agent user, so that a program can make other files there.
	MountParents []string `json:"mount_parents,omitempty"`
	// AgentState turns on OpAgentState (see agentstate.go).
	AgentState bool `json:"agent_state,omitempty"`
	// AgentHooks makes the guest agent write the hook files of the agent
	// programs for OpAgentState.
	AgentHooks bool `json:"agent_hooks,omitempty"`
	// Terminal are the variables of the terminal of the client that starts
	// the sandbox, for example COLORTERM (package termenv). The agent
	// session gets them when the Terminal of its request is nil. Env wins.
	Terminal map[string]string `json:"terminal,omitempty"`
}

// Request is the first frame of a stream.
type Request struct {
	Op string `json:"op"`

	// Exec fields.
	ExecID string            `json:"exec_id,omitempty"`
	Argv   []string          `json:"argv,omitempty"`
	Env    map[string]string `json:"env,omitempty"`
	Cwd    string            `json:"cwd,omitempty"`
	// User is a user name or a UID. Empty means the agent user.
	User   string `json:"user,omitempty"`
	TTY    bool   `json:"tty,omitempty"`
	Stdin  bool   `json:"stdin,omitempty"`
	Rows   int    `json:"rows,omitempty"`
	Cols   int    `json:"cols,omitempty"`
	Signal string `json:"signal,omitempty"`
	// Foreground tells an OpExecStart that the daemon attaches at once,
	// and that this client must get all the output. The output of the
	// command then waits for the client, as with a pipe: the command
	// stops in its write while the client does not read. It has no effect
	// for a TTY session and for the agent session. An older guest agent
	// ignores it, and drops a client that is too slow.
	Foreground bool `json:"foreground,omitempty"`
	// Terminal are the variables of the terminal of the client (package
	// termenv), for a session with TTY. Config.Env and Env win. An empty
	// map that is not nil tells that the terminal has no variables.
	Terminal map[string]string `json:"terminal,omitzero"`
	// New asks for a new agent session: the guest refuses the start with
	// ErrAgentRunning when the session runs. Without it, the answer is the
	// session that runs. An older guest agent ignores the field.
	New bool `json:"new,omitempty"`
	// Unset are the names of the variables that an OpAgentEnv request
	// removes. Env has the variables that it sets.
	Unset []string `json:"unset,omitempty"`

	// File fields.
	Path        string `json:"path,omitempty"`
	FollowLinks bool   `json:"follow_links,omitempty"`

	// Process lookup fields.
	SrcPort uint16 `json:"src_port,omitempty"`

	// Shutdown fields. TimeoutMS is the time that the processes get to
	// stop. 0 means the default of the guest agent. Use ShutdownTimeoutMS
	// to get it from a stop timeout, which can be 0.
	TimeoutMS int `json:"timeout_ms,omitempty"`

	// Port forward fields. GuestPort is the TCP port in the guest.
	GuestPort uint16 `json:"guest_port,omitempty"`

	// File event fields. Roots are the guest folders of the events.
	// FSEvent.Root is an index in this list.
	Roots []string `json:"roots,omitempty"`

	// Disk build fields. Layers are the layers that the daemon writes after
	// the Response, in this sequence.
	Layers []Layer `json:"layers,omitempty"`

	// Review fields. Paths are the entries of an OpReviewGet request,
	// relative to the workspace. They have at most MaxReviewGetPaths
	// items. NoHash makes an OpReviewList stream with no SHA-256
	// (FeatureReviewScan).
	Paths  []string `json:"paths,omitempty"`
	NoHash bool     `json:"no_hash,omitempty"`

	// Agent file fields. Files are the agent files of an OpAgentFiles
	// request. They have at most MaxAgentFiles items.
	Files []AgentFile `json:"files,omitempty"`

	// Layer export fields. Exclude are the guest paths that an
	// OpLayerExport request leaves out of the layer.
	Exclude []string `json:"exclude,omitempty"`

	// Clock is the time of the host of an OpClock request, in nanoseconds
	// since 1970.
	Clock int64 `json:"clock,omitempty"`

	// Find are the files of an OpAgentConversation request (see
	// conversation.go).
	Find []ConversationFind `json:"find,omitempty"`

	// Reverse is the protocol and the guest port of an OpPortReverse
	// request.
	Reverse *PortReverse `json:"reverse,omitempty"`

	// SSH is the host key and the users of an OpSSHServe request. It
	// holds a private key, so it never goes in a log.
	SSH *SSHServe `json:"ssh,omitempty"`
}

// Response is the answer of the guest.
type Response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`

	// Hello and health.
	Version int    `json:"version,omitempty"`
	Uptime  int64  `json:"uptime_ms,omitempty"`
	Agent   string `json:"agent_version,omitempty"`
	// Features are the optional operations that the guest agent supports,
	// for example FeaturePortForward.
	Features []string `json:"features,omitempty"`
	// Limited are the features that work only in part in this guest, for
	// example LimitedDockerNetwork. The guest agent answers hello and
	// health before its boot steps end, and a boot step can add a name.
	// Thus a later answer can have more names than the first hello.
	Limited []string `json:"limited,omitempty"`
	// CPUNanos is the CPU time in nanoseconds that the guest used since its
	// boot. Zero means that the guest does not know it. An older guest
	// agent does not send it. The value is untrusted.
	CPUNanos int64 `json:"cpu_nanos,omitempty"`
	// Boot is the boot step that runs now, for example "install the
	// Sandpit CA". It is empty when the boot steps ended, and an older
	// guest agent never sends it. The text is untrusted.
	Boot string `json:"boot,omitempty"`

	// Stats is the answer of OpStats.
	Stats *Stats `json:"stats,omitempty"`

	// Exec status.
	Running  bool `json:"running,omitempty"`
	ExitCode *int `json:"exit_code,omitempty"`
	PID      int  `json:"pid,omitempty"`

	// Changed tells that an OpAgentEnv request changed a variable.
	Changed bool `json:"changed,omitempty"`

	// Found tells that an OpAgentConversation request found a conversation.
	Found bool `json:"found,omitempty"`

	// Process lookup.
	Command string `json:"command,omitempty"`
	User    string `json:"user,omitempty"`

	// Kit holds the results of the hooks of an OpKitInstall or OpKitStart
	// call. The data is untrusted (see CheckKitHookResults).
	Kit []KitHookResult `json:"kit,omitempty"`

	// Display is the state of the display of an OpDisplayStatus call.
	// The data is untrusted.
	Display *DisplayStatus `json:"display,omitempty"`
}

// Frame types of an attach stream. They are the same as the WebSocket
// frame types of GET /v1/execs/{id}/attach.
const (
	FrameStdin      byte = 0
	FrameStdout     byte = 1
	FrameStderr     byte = 2
	FrameResize     byte = 3 // JSON {"cols": N, "rows": N}
	FrameExit       byte = 4 // JSON {"exit_code": N}
	FrameCloseStdin byte = 5
	FrameSignal     byte = 6 // JSON {"signal": "SIGINT"}
)

// Resize is the payload of FrameResize.
type Resize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// Exit is the payload of FrameExit.
type Exit struct {
	ExitCode int `json:"exit_code"`
}

// Signal is the payload of FrameSignal.
type Signal struct {
	Signal string `json:"signal"`
}

// Layer is one layer of an OpDiskBuild request.
type Layer struct {
	// MediaType is the OCI media type of the layer, for example
	// "application/vnd.oci.image.layer.v1.tar+gzip".
	MediaType string `json:"media_type"`
	// Size is the number of bytes that the daemon writes for the layer.
	Size int64 `json:"size"`
}

// SSHAgentConn is the first frame from the guest on an OpSSHAgentAccept
// stream after a guest program connects. The guest agent gets the PID from
// the peer credentials of the connection, and the command and the user
// from that process. The data is untrusted.
type SSHAgentConn struct {
	PID     int    `json:"pid"`
	Command string `json:"command"`
	User    string `json:"user"`
}

// FSBatch is a frame of host file events from the daemon on an OpFSEvents
// stream. It has at most MaxFSBatch events. Its JSON frame also has at
// most MaxFrame bytes, so a batch of long paths has fewer events.
type FSBatch struct {
	Events []FSEvent `json:"events"`
}

// FSEvent is one host file event.
type FSEvent struct {
	// Root is an index in Request.Roots.
	Root uint16 `json:"root"`
	// Path is relative to the root, with "/" between the names, for
	// example "src/main.go". It has at most MaxFSPath bytes. The path "."
	// or an empty path names the root folder. An FSOverflow event has no
	// path.
	Path string `json:"path"`
	// Kind is FSCreate, FSWrite, FSRemove, FSRename, FSAttrib or
	// FSOverflow.
	Kind string `json:"kind"`
	// Dir tells that the path is a folder.
	Dir bool `json:"dir"`
}

// FSAck is the answer of the guest to an FSBatch. The data is untrusted.
type FSAck struct {
	// N is the number of events of the batch that the guest handled.
	N int `json:"n"`
	// Skipped is the number of those events that the guest did not replay,
	// for example the events of a symbolic link or a read-only folder.
	Skipped int `json:"skipped"`
}

// BootConfig is the microVM boot configuration. The backend writes it as
// JSON to BootConfigPath in the boot share. Stage 0 of sandpit-init reads
// it before the root file system is ready.
type BootConfig struct {
	// Mode is BootModeSandbox, BootModeBuild or BootModeExport.
	Mode string `json:"mode"`
	// BaseSerial is the serial of the read-only base disk, normally
	// DiskSerialBase. A builder VM has it only when it makes a layers disk.
	BaseSerial string `json:"base_serial"`
	// LayersSerial is the serial of the read-only layers disk, normally
	// DiskSerialLayers. It has the changes of the layers of the template
	// that are not on the base disk. Empty means that the base disk has all
	// the layers. Only a sandbox can have it.
	LayersSerial string `json:"layers_serial,omitempty"`
	// RWSerial is the serial of the read-write disk, normally DiskSerialRW.
	// In a builder VM, it is the new disk: a base disk, or with BaseSerial
	// the layers disk above that base disk. An export VM has one disk, the
	// read-write disk of the sandbox.
	RWSerial string `json:"rw_serial"`
	// Shares are the virtio-fs shares that stage 0 mounts.
	Shares []Share `json:"shares"`
	// Shadows are the folders and the files on the read-write disk that
	// stage 0 mounts over guest paths.
	Shadows []Shadow `json:"shadows"`
	// Net is the configuration of the network card.
	Net NetConfig `json:"net"`
	// DockerDir is the guest folder for the data of dockerd, normally
	// /var/lib/docker. Stage 0 puts it on the read-write disk.
	DockerDir string `json:"docker_dir"`
	// Env is the image environment, as NAME=VALUE items. sandpit-init
	// gives it to the guest processes, as the process environment of the
	// OCI spec does in the gVisor backend.
	Env []string `json:"env,omitempty"`
	// Review is the review overlay of the workspace. Nil is direct mode.
	Review *BootReview `json:"review,omitempty"`
	// ResetRoot tells stage 0 to remove upper/ and work/ of the root
	// overlay on the read-write disk before it mounts the overlay. The
	// root file system then has no changes, and the other folders of the
	// disk (docker/, shadow/<n> and review/) stay. The backend sets it on
	// the first boot after a recreate. Only a sandbox can have it.
	ResetRoot bool `json:"reset_root,omitempty"`
}

// Share is one virtio-fs share of a microVM.
type Share struct {
	// Tag is the virtio-fs tag.
	Tag string `json:"tag"`
	// Path is the guest path of the mount.
	Path string `json:"path"`
	// ReadOnly mounts the share read-only.
	ReadOnly bool `json:"read_only"`
	// AgentOwner makes all files of the share belong to the agent user, or
	// to the image user of an sbx@1 kit (KitConfig.ImageUser).
	// The virtio-fs server of Virtualization.framework gives no useful
	// owner: it reports the user of the process that asks. Stage 0 then
	// mounts the share with the options uid= and gid= of the Sandpit
	// guest kernel (packaging/guest/patches), and a change of the owner
	// in the share has no effect.
	AgentOwner bool `json:"agent_owner,omitempty"`
}

// Shadow is one shadow folder or shadow file of a microVM. Stage 0 makes
// the folder or the file shadow/<Index> on the read-write disk and mounts it
// over GuestPath.
type Shadow struct {
	Index     int    `json:"index"`
	GuestPath string `json:"guest_path"`
	// File tells that the shadow is a file.
	File bool `json:"file,omitempty"`
}

// NetConfig is the configuration of the microVM network card.
type NetConfig struct {
	// MAC is the hardware address of the card.
	MAC string `json:"mac"`
	// Address is the guest address with its prefix length, for example
	// "192.168.127.2/30".
	Address string `json:"address"`
	// Gateway is the address of the default route.
	Gateway string `json:"gateway"`
	// MTU is the MTU of the card.
	MTU int `json:"mtu"`
	// Transport is empty for a virtio-net card, or NetTransportVsock for
	// Ethernet frames over vsock port NetVsockPort (see netframe.go). The
	// vsock transport needs a MAC.
	Transport string `json:"transport,omitempty"`
}

// WriteFrame writes a length-prefixed frame.
func WriteFrame(w io.Writer, payload []byte) error { return writeFrame(w, payload) }

// ReadFrame reads a length-prefixed frame. It refuses frames larger than
// MaxFrame.
func ReadFrame(r io.Reader) ([]byte, error) { return readFrame(r) }

// WriteJSON writes v as a JSON frame.
func WriteJSON(w io.Writer, v any) error { return writeJSON(w, v) }

// ReadJSON reads a JSON frame into v.
func ReadJSON(r io.Reader, v any) error { return readJSON(r, v) }

// WriteTyped writes an attach frame: a frame whose payload is the type byte
// and the data.
func WriteTyped(w io.Writer, typ byte, data []byte) error { return writeTyped(w, typ, data) }

// ReadTyped reads an attach frame.
func ReadTyped(r io.Reader) (byte, []byte, error) { return readTyped(r) }

// ShutdownTimeoutMS returns the TimeoutMS of an OpShutdown request for a
// stop timeout. A request with 0 milliseconds means the default of the
// guest agent, 10 seconds. So a timeout of 0 or less, which means that the
// processes get no time, becomes 1 millisecond. An older guest agent also
// understands it.
func ShutdownTimeoutMS(timeout time.Duration) int {
	return int(max(timeout.Milliseconds(), 1))
}

// Client is the daemon side. It is safe for concurrent use.
type Client struct{ impl *client }

// NewClient starts a yamux client on conn and checks OpHello.
func NewClient(conn net.Conn) (*Client, Response, error) { return newClient(conn) }

// Call sends a request on a new stream and reads the response. For calls
// that carry more data, use Stream.
func (c *Client) Call(req Request) (Response, error) {
	return c.impl.call(context.Background(), req)
}

// CallContext is Call with a context. When ctx ends before the response, it
// closes the stream and returns the error of ctx. The guest agent drops a
// request that waits for the boot steps when its stream closes, so that a
// command of a client that has gone does not run later.
func (c *Client) CallContext(ctx context.Context, req Request) (Response, error) {
	return c.impl.call(ctx, req)
}

// Stream sends a request on a new stream, reads the response and returns the
// open stream for more data. The caller closes it. If the response has
// OK false, Stream closes the stream and returns an error.
func (c *Client) Stream(req Request) (net.Conn, Response, error) {
	return c.impl.stream(context.Background(), req)
}

// StreamContext is Stream with a context, as CallContext. The end of ctx
// after the return does not change the stream.
func (c *Client) StreamContext(ctx context.Context, req Request) (net.Conn, Response, error) {
	return c.impl.stream(ctx, req)
}

// Close closes the session.
func (c *Client) Close() error { return c.impl.close() }

// Done is closed when the session ends.
func (c *Client) Done() <-chan struct{} { return c.impl.done() }

// Handler serves requests in the guest. sandpit-init implements it.
type Handler interface {
	// Serve handles one stream. req is already read. The handler writes the
	// Response frame and any more data, and closes the stream.
	Serve(req Request, stream net.Conn)
}

// Serve runs a yamux server on conn and calls h for each stream.
func Serve(conn net.Conn, h Handler) error { return serve(conn, h) }
