package guestproto

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

// Kits (Kit Specification v3).
//
// A kit adds a workload and its set-up to a sandbox. The daemon reads the
// kits of a sandbox, makes a plan, and sends the part of the plan that
// runs in the guest in Config.Kit. The guest agent runs it with these
// operations:
//
//   - OpKitInstall: the guest runs the install hooks of
//     Config.Kit.Install, one at a time and in that sequence. It stops at
//     the first hook that fails. Then it answers with one Response frame.
//     Response.Kit has one KitHookResult for each hook that ran. The
//     daemon calls OpKitInstall once for each sandbox, before the first
//     OpKitStart.
//   - OpKitStart: the guest writes the files of Config.Kit.Files, runs the
//     startup hooks of Config.Kit.Startup, and makes the workload ready to
//     start. Then it answers with one Response frame. Response.Kit has one
//     KitHookResult for each startup hook that ended. A background hook
//     has no result. The daemon calls OpKitStart at each start of the
//     sandbox. Then it starts the agent session (AgentExecID), which runs
//     the workload (Config.Kit.Launch). The guest refuses to start the
//     agent session of a kit sandbox before OpKitStart succeeds.
//   - OpPortReverse: the guest listens on 127.0.0.1:GuestPort of
//     Request.Reverse, with TCP or UDP. The guest never opens a stream, so
//     the daemon keeps one OpPortReverse call open for each port. The
//     guest answers the call two times. It writes the first OK Response
//     frame at once, when it listens on the port. A guest that cannot
//     listen answers at once with OK false. It writes the second OK
//     Response frame when a guest program connects (TCP), or when a
//     datagram comes from a new source address (UDP). Then the stream
//     carries that one connection or flow, and the daemon opens the next
//     call for the port. A TCP connection uses forward frames (see
//     ForwardConn). For UDP, each FrameFwdData frame holds one datagram of
//     0 to MaxReverseFrame bytes, and a FrameFwdCloseWrite frame with no
//     data ends the flow. A daemon that closes the stream before the
//     second Response frame cancels the call. When the guest sees the end
//     of the call before a connection comes, it gives the connection or
//     the datagram to the next call for the port. Otherwise the
//     connection gets a reset.
//
// The hello answer lists FeatureKit when the guest agent serves
// OpKitInstall and OpKitStart, FeatureKitConfine when it applies
// Config.Kit.Confine, FeatureKitDockerd when it applies
// Config.Kit.Dockerd, FeatureKitContext when it applies the agent context
// and the skills (kitcontext.go), and FeaturePortReverse when it serves
// OpPortReverse.
//
// A KitHookResult comes from the guest and is untrusted. The guest cuts
// each Output to MaxKitHookOutput bytes, and keeps the end of the output.
// It also cuts the outputs more when the Response frame would be larger
// than MaxFrame. The daemon checks the results with CheckKitHookResults.
//
// Config.Kit comes from kit descriptors, which are untrusted. The daemon
// and the guest agent check it with KitConfig.Validate. The errors of
// Validate give the field and the index, and quote only a short path or
// a name. They never quote a file content, an environment value or an
// argument.

// Operations and features of the kits.
const (
	// OpKitInstall runs the install hooks of Config.Kit. Feature:
	// FeatureKit.
	OpKitInstall = "kit.install"
	// OpKitStart writes the files of Config.Kit, runs its startup hooks
	// and starts its workload. Feature: FeatureKit.
	OpKitStart = "kit.start"
	// OpPortReverse makes a guest loopback port reach a host service.
	// Feature: FeaturePortReverse.
	OpPortReverse = "port.reverse"
	// FeatureKit is the feature of OpKitInstall and OpKitStart.
	FeatureKit = "kit"
	// FeatureKitConfine tells that the guest agent applies
	// Config.Kit.Confine.
	FeatureKitConfine = "kit-confine"
	// FeaturePortReverse is the feature of OpPortReverse.
	FeaturePortReverse = "port-reverse"
	// FeatureKitDockerd tells that the guest agent applies
	// Config.Kit.Dockerd.
	FeatureKitDockerd = "kit-dockerd"
	// FeatureKitGitIdentity tells that the guest agent applies
	// Config.Kit.GitIdentity.
	FeatureKitGitIdentity = "kit-git-identity"
	// FeatureKitSSHAgent tells that the guest agent applies
	// Config.Kit.SSHAgentInstallOnly.
	FeatureKitSSHAgent = "kit-ssh-agent"
	// FeatureKitOpenURL tells that the guest agent applies
	// Config.Kit.OpenURL: it makes KitOpenURLHelper and puts
	// KitOpenURLDir first in the PATH of the hooks, of the workload and of
	// each exec.
	FeatureKitOpenURL = "kit-open-url"
	// FeatureKitDockerAuth tells that the guest agent applies
	// Config.Kit.DockerAuth.
	FeatureKitDockerAuth = "kit-docker-auth"
)

// The Docker configuration of docker-auth@1 (KitConfig.DockerAuth).
const (
	// KitDockerConfigDir is the folder of the configuration. The daemon
	// sets DOCKER_CONFIG to it.
	KitDockerConfigDir = "/run/sandpit-docker"
	// KitDockerConfig is the configuration file.
	KitDockerConfig = KitDockerConfigDir + "/config.json"
	// MaxKitDockerAuth is the largest configuration, in bytes.
	MaxKitDockerAuth = 64 << 10
)

// The xdg-open helper of open-url@1 (KitConfig.OpenURL). The helper is a
// symbolic link to BrowserShim, so it sends the URL to the daemon through
// the BROWSER socket. The daemon sets BROWSER to KitOpenURLHelper.
const (
	// KitOpenURLDir is the folder of the helper.
	KitOpenURLDir = BrowserSocketDir + "/bin"
	// KitOpenURLHelper is the helper.
	KitOpenURLHelper = KitOpenURLDir + "/xdg-open"
)

// MaxKitGitText is the longest name and the longest email address of a
// KitGitIdentity, in bytes.
const MaxKitGitText = 1024

// The Docker Engine of dockerd@1 (KitConfig.Dockerd).
const (
	// MaxKitDockerdWait is the largest KitDockerd.WaitSec: 30 minutes.
	MaxKitDockerdWait = 30 * 60
	// KitDockerdNoAnswer is the end of the error text of an OpKitStart
	// answer when the Docker Engine did not answer GET /_ping in the time
	// limit (KitDockerd.WaitSec). The daemon compares the text with it,
	// and then gives its own error, which names the time limit. It never
	// shows the error text of the guest.
	KitDockerdNoAnswer = "the Docker Engine did not answer GET /_ping on /var/run/docker.sock in the time limit"
	// KitDockerdNoProgram is the end of the error text of an OpKitStart
	// answer when the PATH of the image has no dockerd. The daemon
	// compares the text with it, and then gives its own error.
	KitDockerdNoProgram = "the PATH of the image has no dockerd"
)

// KitDir is the guest folder of the kits: the guest agent writes the
// rendered credential files and the scratch files of the hooks there.
// Only root can open it (mode 0700). It is a tmpfs of gVisor in the gVisor
// backend, and a folder in the /run tmpfs of a microVM. Sandpit makes it,
// so a mount, a shadow folder or a kit file must not cover it or be in it.
const KitDir = "/run/sandpit-kit"

// Limits of a KitConfig.
const (
	// MaxKitHooks is the largest number of install and startup hooks
	// together.
	MaxKitHooks = 64
	// MaxKitFiles is the largest number of kit files. It is also the
	// largest number of context files and of skill folders.
	MaxKitFiles = 256
	// MaxKitFileBytes is the largest content of a kit file in bytes.
	MaxKitFileBytes = 1 << 20
	// MaxKitConfigBytes is the largest KitConfig in bytes, as JSON.
	MaxKitConfigBytes = 8 << 20
	// MaxKitHookOutput is the largest KitHookResult.Output in bytes.
	MaxKitHookOutput = 256 << 10
	// MaxReverseFrame is the largest datagram of an OpPortReverse stream
	// for UDP, in bytes.
	MaxReverseFrame = 64 << 10
)

// Other limits of a KitConfig. They keep a valid config far below the
// limits of the guest agent.
const (
	// maxKitText is the longest name of a kit, a hook or a skill, in
	// bytes.
	maxKitText = 512
	// maxKitArgs is the largest number of arguments of a command.
	maxKitArgs = 4096
	// maxKitArg is the longest argument, and the longest NAME=VALUE item,
	// in bytes.
	maxKitArg = 128 << 10
	// maxKitEnv is the largest number of environment variables of a hook
	// or of RuntimeEnv.
	maxKitEnv = 1024
	// maxKitPath is the longest guest path in bytes (PATH_MAX).
	maxKitPath = 4096
	// maxKitHookTimeout is the longest KitHook.TimeoutSec: one day.
	maxKitHookTimeout = 24 * 60 * 60
	// maxKitConfineItems is the largest number of capabilities, and of
	// devices, of a KitConfine.
	maxKitConfineItems = 64
	// maxKitCap is the longest capability name in bytes.
	maxKitCap = 40
)

// Users of a KitHook.
const (
	// KitUserImage runs the hook as the user of the image (the USER of the
	// image config). It is the empty value.
	KitUserImage = ""
	// KitUserAgent runs the hook as the agent user.
	KitUserAgent = "agent"
	// KitUserRoot runs the hook as root.
	KitUserRoot = "root"
)

// Values of KitConfine.Seccomp and KitConfine.PIDNS.
const (
	// KitSeccompDefault applies the seccomp filter of the guest agent to
	// the workload, but only when the confinement is not empty (see
	// KitConfine). The empty value is the same.
	KitSeccompDefault = "default"
	// KitSeccompOff applies no seccomp filter to the workload.
	KitSeccompOff = "off"
	// KitPIDNSChild runs the workload in a new PID namespace.
	KitPIDNSChild = "child"
	// KitPIDNSInitial runs the workload in the PID namespace of the guest
	// agent, as without a kit. The empty value is the same.
	KitPIDNSInitial = "initial"
)

// Protocols of a PortReverse.
const (
	ReverseTCP = "tcp"
	ReverseUDP = "udp"
)

// KitConfig is the part of the kit plan that runs in the guest
// (Config.Kit).
type KitConfig struct {
	// AgentBase tells that the kits are mixins on the template of a
	// built-in agent. The guest agent then sets up the Docker Engine as in
	// a sandbox with no kits, unless Dockerd is set.
	AgentBase bool `json:"agent_base,omitempty"`
	// ImageUser runs the workload as the user of the image, and not as
	// the agent user.
	ImageUser bool `json:"image_user,omitempty"`
	// User is the user of the image config (its USER): a name or a UID,
	// with an optional ":group" or ":GID" part. With ImageUser, the guest
	// agent finds this user in /etc/passwd and runs the workload, the
	// hooks of KitUserImage and the file writes as this user.
	User string `json:"user,omitempty"`
	// Shell is the guest path of the shell of an interactive session, for
	// example /bin/bash. Empty means the login shell of the user.
	Shell string `json:"shell,omitempty"`
	// RuntimeEnv is added to the environment of the workload and of each
	// exec, after Config.Env and the environment of the request. A hook
	// gets only the variables of KitHook.Env.
	RuntimeEnv map[string]string `json:"runtime_env,omitempty"`
	// Install are the install hooks. OpKitInstall runs them in this
	// sequence.
	Install []KitHook `json:"install,omitempty"`
	// Startup are the startup hooks. OpKitStart runs them in this
	// sequence, after it writes Files.
	Startup []KitHook `json:"startup,omitempty"`
	// Files are the files that OpKitStart writes before the startup
	// hooks.
	Files []KitFile `json:"files,omitempty"`
	// Launch is the command of the workload. Empty means no workload.
	Launch []string `json:"launch,omitempty"`
	// Interactive is the argument list that an interactive (TTY) session
	// adds to Launch.
	Interactive []string `json:"interactive,omitempty"`
	// Confine is the confinement of the workload. An empty confinement
	// (see KitConfine) changes nothing. The zero value is empty.
	Confine KitConfine `json:"confine,omitzero"`
	// Context are the agent context files.
	Context []AgentFile `json:"context,omitempty"`
	// Skills are the skill folders of the agent.
	Skills []KitSkillMount `json:"skills,omitempty"`
	// OpenURL is the open-url setting. Nil means that kit URLs use the
	// BROWSER shim rules.
	OpenURL *KitOpenURL `json:"open_url,omitempty"`
	// Dockerd is the Docker Engine of dockerd@1. Nil means that the guest
	// agent never starts a Docker Engine, also when the image has
	// dockerd.
	Dockerd *KitDockerd `json:"dockerd,omitempty"`
	// Profiles are the profile files of the agent context
	// (kitcontext.go).
	Profiles []KitProfile `json:"profiles,omitempty"`
	// SkillStores are the skill folders where the backend mounts the
	// skill store of the host (kitcontext.go).
	SkillStores []string `json:"skill_stores,omitempty"`
	// GitIdentity is the Git identity of git-identity@1. The guest agent
	// writes it to the global Git configuration of the user of the
	// workload (~/.gitconfig) at the start of OpKitInstall and of
	// OpKitStart, before the hooks. It replaces user.name and user.email
	// there, and keeps the other settings. It does not change a symbolic
	// link, a file that is not a regular file or a file that Git cannot
	// read: then it writes a log line. Nil means that the guest agent
	// writes no identity for the kits. The guest agent applies it only
	// when FeatureKitGitIdentity is in its hello answer.
	GitIdentity *KitGitIdentity `json:"git_identity,omitempty"`
	// SSHAgentInstallOnly closes the SSH agent socket (SSHAgentSocket) at
	// the end of OpKitInstall: the SSH agent of ssh-agent@1 is for the
	// install hooks only. The socket stays closed until the guest stops.
	// The guest agent applies it only when FeatureKitSSHAgent is in its
	// hello answer.
	SSHAgentInstallOnly bool `json:"ssh_agent_install_only,omitempty"`
	// Sessions are the session verbs of the kits (kitsessions.go). Nil
	// means that the kits declare no session capability. A table with no
	// verb means that no verb of the kits applies. The guest agent applies
	// it only when FeatureKitSessions is in its hello answer.
	Sessions *KitSessions `json:"sessions,omitempty"`
	// Clipboard turns on the clipboard helpers of clipboard@1
	// (kitclipboard.go). The guest agent applies it only when
	// FeatureKitClipboard is in its hello answer.
	Clipboard bool `json:"clipboard,omitempty"`
	// DockerAuth is the Docker configuration of docker-auth@1, with
	// placeholder logins only. The guest agent writes it to
	// KitDockerConfig at the start of OpKitInstall and of OpKitStart,
	// before the hooks, and replaces the file that is there. Empty means
	// no file. The guest agent applies it only when FeatureKitDockerAuth
	// is in its hello answer.
	DockerAuth []byte `json:"docker_auth,omitempty"`
}

// KitGitIdentity is the Git identity of git-identity@1. Each value is
// data: the guest agent quotes it in the Git configuration.
type KitGitIdentity struct {
	// Name is the value of user.name.
	Name string `json:"name"`
	// Email is the value of user.email.
	Email string `json:"email"`
}

// validate checks the Git identity. The error does not quote a value.
func (g *KitGitIdentity) validate() error {
	if g == nil {
		return nil
	}
	for _, v := range []struct{ field, value string }{{"name", g.Name}, {"email", g.Email}} {
		if v.value == "" || len(v.value) > MaxKitGitText || !utf8.ValidString(v.value) || hasControl(v.value) {
			return fmt.Errorf("kit: the Git identity %s is not valid text of 1 to %d bytes", v.field, MaxKitGitText)
		}
	}
	return nil
}

// KitDockerd is the Docker Engine of dockerd@1. The guest agent applies it
// only when FeatureKitDockerd is in its hello answer.
type KitDockerd struct {
	// AutoStart starts the engine at each OpKitStart, before the startup
	// hooks. Without it, the guest agent never starts the engine: the
	// kit starts it.
	AutoStart bool `json:"auto_start,omitempty"`
	// WaitSec is the time limit in seconds for the engine to answer GET
	// /_ping on /var/run/docker.sock, 1 to MaxKitDockerdWait. It must be
	// set when AutoStart is set.
	WaitSec int `json:"wait_sec,omitempty"`
}

// KitHook is one install or startup hook. It runs in the guest only,
// never on the host.
type KitHook struct {
	// Kit is the reference of the kit of the hook, for errors and logs.
	Kit string `json:"kit"`
	// Name names the hook in errors and logs, for example its
	// description.
	Name string `json:"name,omitempty"`
	// Argv is the command and its arguments.
	Argv []string `json:"argv"`
	// User is KitUserImage, KitUserAgent or KitUserRoot.
	User string `json:"user,omitempty"`
	// Env is the environment of the hook, as NAME=VALUE items. The hook
	// gets these variables and the baseline variables (PATH, HOME and the
	// variables that a shell sets).
	Env []string `json:"env,omitempty"`
	// Cwd is the guest folder where the hook starts. Empty means the home
	// folder of the user.
	Cwd string `json:"cwd,omitempty"`
	// Background starts the hook and does not wait for it. Only a startup
	// hook can have it.
	Background bool `json:"background,omitempty"`
	// TimeoutSec is the time limit of the hook in seconds. Zero means the
	// limit of the guest agent.
	TimeoutSec int `json:"timeout_sec,omitempty"`
}

// KitFile is one file that OpKitStart writes.
type KitFile struct {
	// Path is the absolute, clean guest path of the file.
	Path string `json:"path"`
	// Content is the content of the file. It has at most MaxKitFileBytes
	// bytes.
	Content []byte `json:"content"`
	// Mode holds the permission bits of the file, for example 0o644. Zero
	// means the mode of the guest agent.
	Mode uint32 `json:"mode,omitempty"`
	// Overwrite replaces a file that exists. Without it, the guest agent
	// keeps a file that exists.
	Overwrite bool `json:"overwrite,omitempty"`
}

// KitConfine is the confinement of the workload. The guest agent applies
// it only when FeatureKitConfine is in its hello answer.
//
// A confinement is empty when it has no Caps, no Devices, the Seccomp
// value KitSeccompDefault or "", and the PIDNS value KitPIDNSInitial or
// "". The guest agent does not apply an empty confinement: the workload
// then runs with no new namespace and with no seccomp filter. Thus the
// default seccomp filter applies only together with another field, for
// example KitPIDNSChild. The daemon and the guest agent use the same rule.
type KitConfine struct {
	// Caps are the capabilities of the workload, for example
	// CAP_SYS_ADMIN. Empty means the capabilities of the user.
	Caps []string `json:"caps,omitempty"`
	// Seccomp is KitSeccompDefault or KitSeccompOff. Empty means
	// KitSeccompDefault. KitSeccompDefault loads the default seccomp
	// filter, but only when the confinement is not empty.
	Seccomp string `json:"seccomp,omitempty"`
	// PIDNS is KitPIDNSInitial (also the empty value) or KitPIDNSChild.
	PIDNS string `json:"pidns,omitempty"`
	// Devices are the guest device paths that the workload can open, for
	// example /dev/fuse.
	Devices []string `json:"devices,omitempty"`
}

// KitSkillMount is one skill folder of the agent.
type KitSkillMount struct {
	// Name is the name of the skill. It is a single path element.
	Name string `json:"name"`
	// Source is the absolute guest path of the skill folder.
	Source string `json:"source"`
	// Target is the absolute guest path where the agent finds the skill.
	Target string `json:"target"`
	// ReadOnly makes the skill read-only for the agent.
	ReadOnly bool `json:"read_only,omitempty"`
	// Optional skips the skill when it cannot show at its target. Without
	// it, OpKitStart fails.
	Optional bool `json:"optional,omitempty"`
}

// KitOpenURL is the open-url setting of a kit.
type KitOpenURL struct {
	// Isolated keeps the URLs in the sandbox: the host opens none.
	Isolated bool `json:"isolated,omitempty"`
	// Budget is the number of URLs that the sandbox can open. Zero means
	// the limit of the daemon.
	Budget int `json:"budget,omitempty"`
}

// KitHookResult is the result of one hook. It comes from the guest and is
// untrusted.
type KitHookResult struct {
	// Name is KitHook.Name of the hook.
	Name string `json:"name"`
	// Exit is the exit code of the hook. A hook that the guest agent
	// could not start, or that a signal or the time limit stopped, has a
	// code other than zero.
	Exit int `json:"exit"`
	// Output is the end of the combined output of the hook (stdout and
	// stderr). It has at most MaxKitHookOutput bytes.
	Output []byte `json:"output,omitempty"`
}

// PortReverse is the request of an OpPortReverse call.
type PortReverse struct {
	// Proto is ReverseTCP or ReverseUDP.
	Proto string `json:"proto"`
	// GuestPort is the port on the guest loopback address, 1 to 65535.
	GuestPort uint16 `json:"guest_port"`
}

// WorkloadCommand returns the command that starts argv as the workload of
// the kits. With sbx@1 (ImageUser), bash starts it, so that bash reads the
// file of BASH_ENV first: bash -c with no terminal is not interactive. Then
// exec gives the process to the workload. A nil KitConfig and an empty
// command change nothing.
func (k *KitConfig) WorkloadCommand(argv []string) []string {
	if k == nil || !k.ImageUser || len(argv) == 0 {
		return argv
	}
	return append([]string{"/bin/bash", "-c", `exec "$@"`, "bash"}, argv...)
}

// Validate checks a KitConfig:
//
//   - The user: valid text of at most 512 bytes.
//   - The hooks: at most MaxKitHooks install and startup hooks together.
//     Each hook has a kit, a command, a valid user (KitUserImage,
//     KitUserAgent or KitUserRoot), NAME=VALUE environment items, an
//     absolute or empty folder and a time limit from 0 to one day. An
//     install hook cannot be a background hook.
//   - The files: at most MaxKitFiles files with different paths. Each
//     path is absolute and clean. It is not a Sandpit system path, it is
//     not in one (for example KitDir or /.sandpit), and it does not cover
//     one (for example /run). Each content has at most MaxKitFileBytes
//     bytes. Each mode has only permission bits.
//   - The commands: Launch and Interactive have at most 4096 arguments
//     with no NUL byte. When Launch has arguments, its first argument is
//     not empty.
//   - The confinement: Seccomp and PIDNS have a value of the list, and
//     the capabilities and the devices have a valid form.
//   - The context files are valid agent files (AgentFile.Validate) with
//     different paths. The skill folders have valid names and different
//     targets. A source is not in a Sandpit system path, and a target
//     follows the rule of the file paths.
//   - The Docker Engine: with AutoStart, a time limit from 1 to
//     MaxKitDockerdWait seconds; without it, no time limit.
//   - The Git identity: a name and an email address of 1 to
//     MaxKitGitText bytes of valid text with no control character.
//   - The profiles, the skill store folders and the skills follow the
//     rules of validateContext.
//   - The session verbs follow the rules of KitSessions.validate.
//   - The Docker configuration is a JSON object of at most
//     MaxKitDockerAuth bytes.
//   - The JSON form has at most MaxKitConfigBytes bytes.
//
// Validate does not check that a user, a file or a program exists in the
// guest: the guest agent does that when it runs the kit.
func (k *KitConfig) Validate() error {
	if k == nil {
		return errors.New("kit: no configuration")
	}
	if err := checkKitPathOrEmpty("kit: shell", k.Shell); err != nil {
		return err
	}
	if err := checkKitText("kit: the user", k.User); err != nil {
		return err
	}
	if err := checkKitEnvMap(k.RuntimeEnv); err != nil {
		return err
	}
	if n := len(k.Install) + len(k.Startup); n > MaxKitHooks {
		return fmt.Errorf("kit: %d hooks; the limit is %d", n, MaxKitHooks)
	}
	for i, h := range k.Install {
		if err := h.validate(); err != nil {
			return fmt.Errorf("kit: install hook %d: %w", i, err)
		}
		if h.Background {
			return fmt.Errorf("kit: install hook %d is a background hook; only a startup hook can be one", i)
		}
	}
	for i, h := range k.Startup {
		if err := h.validate(); err != nil {
			return fmt.Errorf("kit: startup hook %d: %w", i, err)
		}
	}
	if len(k.Files) > MaxKitFiles {
		return fmt.Errorf("kit: %d files; the limit is %d", len(k.Files), MaxKitFiles)
	}
	seen := make(map[string]int, len(k.Files))
	for i, f := range k.Files {
		if err := f.validate(); err != nil {
			return fmt.Errorf("kit: file %d: %w", i, err)
		}
		if j, ok := seen[f.Path]; ok {
			return fmt.Errorf("kit: file %d has the same path as file %d", i, j)
		}
		seen[f.Path] = i
	}
	if err := checkKitArgv("kit: launch", k.Launch, len(k.Launch) > 0); err != nil {
		return err
	}
	if err := checkKitArgv("kit: interactive", k.Interactive, false); err != nil {
		return err
	}
	if err := k.Confine.validate(); err != nil {
		return err
	}
	if len(k.Context) > MaxKitFiles {
		return fmt.Errorf("kit: %d context files; the limit is %d", len(k.Context), MaxKitFiles)
	}
	ctx := make(map[string]int, len(k.Context))
	for i, f := range k.Context {
		if err := f.Validate(); err != nil {
			return fmt.Errorf("kit: context file %d: %w", i, err)
		}
		if j, ok := ctx[f.Path]; ok {
			return fmt.Errorf("kit: context file %d has the same path as context file %d", i, j)
		}
		ctx[f.Path] = i
	}
	if len(k.Skills) > MaxKitFiles {
		return fmt.Errorf("kit: %d skill folders; the limit is %d", len(k.Skills), MaxKitFiles)
	}
	targets := make(map[string]int, len(k.Skills))
	for i, s := range k.Skills {
		if err := s.validate(); err != nil {
			return fmt.Errorf("kit: skill %d: %w", i, err)
		}
		if j, ok := targets[s.Target]; ok {
			return fmt.Errorf("kit: skill %d has the same target as skill %d", i, j)
		}
		targets[s.Target] = i
	}
	if k.OpenURL != nil && k.OpenURL.Budget < 0 {
		return errors.New("kit: the open-url budget is less than zero")
	}
	if err := k.Dockerd.validate(); err != nil {
		return err
	}
	if err := k.GitIdentity.validate(); err != nil {
		return err
	}
	if err := k.validateContext(); err != nil {
		return err
	}
	if err := k.Sessions.validate(); err != nil {
		return err
	}
	if len(k.DockerAuth) > MaxKitDockerAuth {
		return fmt.Errorf("kit: the Docker configuration has %d bytes; the limit is %d", len(k.DockerAuth), MaxKitDockerAuth)
	}
	if len(k.DockerAuth) > 0 {
		var obj map[string]json.RawMessage
		if json.Unmarshal(k.DockerAuth, &obj) != nil || obj == nil {
			return errors.New("kit: the Docker configuration is not a JSON object")
		}
	}
	// The other checks limit each part, so this marshal has a bounded
	// size.
	b, err := json.Marshal(k)
	if err != nil {
		return fmt.Errorf("kit: %w", err)
	}
	if len(b) > MaxKitConfigBytes {
		return fmt.Errorf("kit: the configuration has %d bytes as JSON; the limit is %d", len(b), MaxKitConfigBytes)
	}
	return nil
}

// validate checks one hook. The error does not quote a value.
func (h KitHook) validate() error {
	if h.Kit == "" {
		return errors.New("no kit")
	}
	if err := checkKitText("the kit", h.Kit); err != nil {
		return err
	}
	if err := checkKitText("the name", h.Name); err != nil {
		return err
	}
	if err := checkKitArgv("the command", h.Argv, true); err != nil {
		return err
	}
	switch h.User {
	case KitUserImage, KitUserAgent, KitUserRoot:
	default:
		return errors.New("the user is not the image user, agent or root")
	}
	if err := checkKitEnvList(h.Env); err != nil {
		return err
	}
	if err := checkKitPathOrEmpty("the folder", h.Cwd); err != nil {
		return err
	}
	if h.TimeoutSec < 0 || h.TimeoutSec > maxKitHookTimeout {
		return fmt.Errorf("the time limit is not 0 to %d seconds", maxKitHookTimeout)
	}
	return nil
}

// validate checks one kit file. The error quotes the path only when it is
// short, valid text, and never the content.
func (f KitFile) validate() error {
	if err := checkKitPath("the path", f.Path); err != nil {
		return err
	}
	if sp := kitSystemPath(f.Path, true); sp != "" {
		return fmt.Errorf("%q covers or is in the Sandpit system path %s", clip(f.Path), sp)
	}
	if len(f.Content) > MaxKitFileBytes {
		return fmt.Errorf("%q: the content has %d bytes; the limit is %d", clip(f.Path), len(f.Content), MaxKitFileBytes)
	}
	if f.Mode&^0o777 != 0 {
		return fmt.Errorf("%q: the mode %#o has bits other than permission bits", clip(f.Path), f.Mode)
	}
	return nil
}

// validate checks the confinement.
func (c KitConfine) validate() error {
	switch c.Seccomp {
	case "", KitSeccompDefault, KitSeccompOff:
	default:
		return fmt.Errorf("kit: confine.seccomp is not %q or %q", KitSeccompDefault, KitSeccompOff)
	}
	switch c.PIDNS {
	case "", KitPIDNSInitial, KitPIDNSChild:
	default:
		return fmt.Errorf("kit: confine.pidns is not %q or %q", KitPIDNSInitial, KitPIDNSChild)
	}
	if len(c.Caps) > maxKitConfineItems {
		return fmt.Errorf("kit: confine.caps has %d items; the limit is %d", len(c.Caps), maxKitConfineItems)
	}
	for i, cp := range c.Caps {
		if !validCapName(cp) {
			return fmt.Errorf("kit: confine.caps[%d] is not a capability name such as CAP_SYS_ADMIN", i)
		}
	}
	if len(c.Devices) > maxKitConfineItems {
		return fmt.Errorf("kit: confine.devices has %d items; the limit is %d", len(c.Devices), maxKitConfineItems)
	}
	for i, d := range c.Devices {
		if err := checkKitPath(fmt.Sprintf("kit: confine.devices[%d]", i), d); err != nil {
			return err
		}
		if !strings.HasPrefix(d, "/dev/") {
			return fmt.Errorf("kit: confine.devices[%d] is not in /dev", i)
		}
	}
	return nil
}

// validate checks the Docker Engine setting. Nil is valid.
func (d *KitDockerd) validate() error {
	switch {
	case d == nil:
		return nil
	case d.AutoStart && (d.WaitSec < 1 || d.WaitSec > MaxKitDockerdWait):
		return fmt.Errorf("kit: dockerd.wait_sec is not 1 to %d seconds", MaxKitDockerdWait)
	case !d.AutoStart && d.WaitSec != 0:
		return errors.New("kit: dockerd.wait_sec is set, but dockerd.auto_start is not")
	}
	return nil
}

// validate checks one skill folder.
func (s KitSkillMount) validate() error {
	switch {
	case s.Name == "":
		return errors.New("no name")
	case len(s.Name) > maxKitText || !utf8.ValidString(s.Name) || hasControl(s.Name):
		return errors.New("the name is not valid text")
	case s.Name == "." || s.Name == ".." || strings.ContainsAny(s.Name, `/\`):
		return errors.New("the name is not a single path element")
	}
	if err := checkKitPath("the source", s.Source); err != nil {
		return err
	}
	if sp := kitSystemPath(s.Source, false); sp != "" {
		return fmt.Errorf("the source %q is in the Sandpit system path %s", clip(s.Source), sp)
	}
	if err := checkKitPath("the target", s.Target); err != nil {
		return err
	}
	if sp := kitSystemPath(s.Target, true); sp != "" {
		return fmt.Errorf("the target %q covers or is in the Sandpit system path %s", clip(s.Target), sp)
	}
	return nil
}

// Validate checks a PortReverse: a protocol of the list and a port that is
// not zero.
func (p *PortReverse) Validate() error {
	if p == nil {
		return errors.New("port reverse: no request")
	}
	switch p.Proto {
	case ReverseTCP, ReverseUDP:
	default:
		return fmt.Errorf("port reverse: the protocol is not %q or %q", ReverseTCP, ReverseUDP)
	}
	if p.GuestPort == 0 {
		return errors.New("port reverse: the guest port is 0; use a port from 1 to 65535")
	}
	return nil
}

// CheckKitHookResults checks the results of an OpKitInstall or OpKitStart
// answer against the hooks of the request: at most one result for each
// hook, a name of valid text, and at most MaxKitHookOutput bytes of
// output. The error does not quote the data of the guest.
func CheckKitHookResults(results []KitHookResult, hooks int) error {
	if len(results) > hooks {
		return fmt.Errorf("kit: the guest gave %d hook results for %d hooks", len(results), hooks)
	}
	for i, r := range results {
		if len(r.Name) > maxKitText || !utf8.ValidString(r.Name) || hasControl(r.Name) {
			return fmt.Errorf("kit: the name of hook result %d is not valid text", i)
		}
		if len(r.Output) > MaxKitHookOutput {
			return fmt.Errorf("kit: hook result %d has %d bytes of output; the limit is %d", i, len(r.Output), MaxKitHookOutput)
		}
	}
	return nil
}

// kitSystemPath returns the Sandpit system path that p is or is in, or "".
// With cover, it also returns a system path that is in p. p is clean and
// absolute.
func kitSystemPath(p string, cover bool) string {
	for _, sp := range bootSystemPaths {
		if pathWithin(p, sp) || cover && pathWithin(sp, p) {
			return sp
		}
	}
	return ""
}

// checkKitText checks a name: at most maxKitText bytes of valid UTF-8 with
// no control character. It can be empty.
func checkKitText(field, s string) error {
	if len(s) > maxKitText || !utf8.ValidString(s) || hasControl(s) {
		return fmt.Errorf("%s is not valid text of at most %d bytes", field, maxKitText)
	}
	return nil
}

// checkKitPath checks a guest path: absolute, clean, not /, at most
// maxKitPath bytes of valid UTF-8 with no control character.
func checkKitPath(field, p string) error {
	if p == "" || len(p) > maxKitPath || !utf8.ValidString(p) || hasControl(p) ||
		!strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "/" {
		return fmt.Errorf("%s is not an absolute, clean guest path other than /", field)
	}
	return nil
}

// checkKitPathOrEmpty is checkKitPath for a path that can be empty.
func checkKitPathOrEmpty(field, p string) error {
	if p == "" {
		return nil
	}
	return checkKitPath(field, p)
}

// checkKitArgv checks a command: at most maxKitArgs arguments of at most
// maxKitArg bytes with no NUL byte. A command that must be there needs a
// first argument that is not empty.
func checkKitArgv(field string, argv []string, required bool) error {
	if required && (len(argv) == 0 || argv[0] == "") {
		return fmt.Errorf("%s is empty", field)
	}
	if len(argv) > maxKitArgs {
		return fmt.Errorf("%s has %d arguments; the limit is %d", field, len(argv), maxKitArgs)
	}
	for i, a := range argv {
		if len(a) > maxKitArg || strings.IndexByte(a, 0) >= 0 {
			return fmt.Errorf("%s: argument %d is longer than %d bytes or has a NUL byte", field, i, maxKitArg)
		}
	}
	return nil
}

// checkKitEnvList checks NAME=VALUE items: at most maxKitEnv items, each
// with a valid name, no NUL byte and at most maxKitArg bytes.
func checkKitEnvList(env []string) error {
	if len(env) > maxKitEnv {
		return fmt.Errorf("the environment has %d variables; the limit is %d", len(env), maxKitEnv)
	}
	for i, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !validKitEnvName(k) || len(kv) > maxKitArg || strings.IndexByte(v, 0) >= 0 {
			return fmt.Errorf("environment item %d is not NAME=VALUE with a valid name and no NUL byte", i)
		}
	}
	return nil
}

// checkKitEnvMap checks KitConfig.RuntimeEnv as checkKitEnvList does. The
// error names the variable only when its name is valid.
func checkKitEnvMap(env map[string]string) error {
	if len(env) > maxKitEnv {
		return fmt.Errorf("kit: runtime_env has %d variables; the limit is %d", len(env), maxKitEnv)
	}
	for k, v := range env {
		if !validKitEnvName(k) {
			return errors.New("kit: runtime_env has a variable name that is not valid")
		}
		if len(k)+1+len(v) > maxKitArg || strings.IndexByte(v, 0) >= 0 {
			return fmt.Errorf("kit: runtime_env: the value of %s is longer than %d bytes or has a NUL byte", k, maxKitArg)
		}
	}
	return nil
}

// validKitEnvName tells if s is a portable environment variable name:
// letters, digits and '_', not starting with a digit, at most 256 bytes.
func validKitEnvName(s string) bool {
	if s == "" || len(s) > 256 || s[0] >= '0' && s[0] <= '9' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// validCapName tells if s has the form of a capability name: CAP_ and
// upper-case letters, digits and '_'.
func validCapName(s string) bool {
	if len(s) <= len("CAP_") || len(s) > maxKitCap || !strings.HasPrefix(s, "CAP_") {
		return false
	}
	for i := len("CAP_"); i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}
