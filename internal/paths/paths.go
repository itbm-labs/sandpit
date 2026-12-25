// Package paths finds the folders and files that Sandpit uses on the host.
//
// On Linux and macOS, the folders follow the XDG base directory
// specification:
//
//   - Config: $XDG_CONFIG_HOME/sandpit (policy.yaml, settings.yaml, ca.pem, the
//     secret file fallback, the custom secret definitions, the trusted
//     environment files, the settings of the desktop app, the API tokens,
//     the remote hosts of the CLI, the MCP server definitions, the kit
//     grants, the credential helper references and helpers, the SSH files
//     of the editor integration, the agent files of the user).
//   - Data: $XDG_DATA_HOME/sandpit (templates, template base disks, sandbox
//     disks, the cache of the registry mirror, the certificates of the TLS
//     listener, the import staging folder, the daemon ID, the kit build
//     cache, the image archives of the builds, kit volumes and host mounts,
//     driver plug-in files).
//   - State: $XDG_STATE_HOME/sandpit (audit log, daemon log, OAuth
//     placeholders, the state of the organisation policy).
//   - Runtime: $XDG_RUNTIME_DIR/sandpit (API socket, remote socket, helper and
//     guest sockets). With no XDG_RUNTIME_DIR, /run/user/<uid>/sandpit when
//     /run/user/<uid> is a folder of the user, else on macOS
//     ~/.sandpit/run, else /tmp/sandpit-<uid>. A long home folder on macOS
//     also gives the temporary folder, because the path of a Unix socket
//     has a limit.
//
// On Windows, the folders are config, data, state and run in
// %LOCALAPPDATA%\sandpit. The XDG variables do not apply. When the
// sockets of a sandbox in run would be too long for an AF_UNIX socket
// path, the runtime folder is %LOCALAPPDATA%\sp. The API is the named pipe
// of PipeName, not a socket in the runtime folder, and the remote socket
// is the named pipe of RemotePipeName.
//
// The variables SANDPIT_CONFIG_DIR, SANDPIT_DATA_DIR, SANDPIT_STATE_DIR and
// SANDPIT_RUNTIME_DIR override each folder on each system.
//
// The organisation policy folder (OrgPolicyDir) is not a folder of the
// user. An administrator owns it, and no variable changes it in a release
// build.
//
// The runtime folder holds the API socket, so it must be a folder of the
// user that no other user can write to. /tmp is open to all users, and
// another user can make /tmp/sandpit-<uid> first. CheckRuntimeDir refuses
// such a folder. The daemon (Ensure) and the SDK (for the local daemon)
// call it. On Windows, Ensure gives the folders that it makes, and the
// runtime folder, an access list for the user and LocalSystem only.
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Paths holds the base folders.
type Paths struct {
	ConfigDir  string `json:"config"`
	DataDir    string `json:"data"`
	StateDir   string `json:"state"`
	RuntimeDir string `json:"runtime"`
	// Earlier are the default runtime folders of earlier versions of
	// Sandpit, when the default changed. A daemon or a sandbox that
	// started before an update still uses them.
	Earlier []string `json:"-"`
}

// Default returns the folders for the current user. It does not make them.
func Default() (Paths, error) { return defaultPaths(os.Getenv) }

// UnsafeDirError tells that a runtime folder is not safe to use: another
// user can own it, or change what is in it.
type UnsafeDirError struct {
	Dir    string
	Reason string
	// sudo is true when root found the folder of another user, and it is not
	// the folder that root would make in the temporary folder.
	sudo bool
}

func (e *UnsafeDirError) Error() string { return "runtime folder " + e.Dir + " " + e.Reason }

// Hint tells the user what to do.
func (e *UnsafeDirError) Hint() string {
	if e.sudo {
		// The daemon of that user can use the folder, so do not tell root
		// to remove it.
		return "Run the command as the owner of the folder, with no sudo. Or " + runtimeDirHint()
	}
	return "Remove " + e.Dir + ", or " + runtimeDirHint()
}

// CheckRuntimeDir checks that dir is a folder of this user, not a symbolic
// link, and that no other user can write to it. On Windows, the owner can
// also be the Administrators group (winsec.Security.PrivateDirProblem). A
// folder that does not exist passes: no daemon listens in it.
func CheckRuntimeDir(dir string) error {
	dir = filepath.Clean(dir)
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check the runtime folder %s: %w", dir, err)
	}
	return checkPrivateDir(dir, fi)
}

// MakeDir makes the folder d and its parents, as Ensure makes a base
// folder: for this user only. A folder that exists stays as it is. Use it
// for a base folder that a program makes before the daemon runs Ensure. On
// Windows, a folder of os.MkdirAll can take write access for other users
// from its parent, and Ensure then refuses the runtime folder.
func MakeDir(d string) error { return makeDir(d) }

// Ensure makes the base folders. It refuses a runtime folder that
// CheckRuntimeDir refuses: a symbolic link, a folder of another user, or a
// folder that other users can write to. On Linux and macOS, a new folder
// has mode 0700, and the runtime folder gets mode 0700. On Windows, a new
// folder and the runtime folder have the user as the owner, and an access
// list for the user and LocalSystem only (winsec.OwnerOnlyDirSDDL).
func (p Paths) Ensure() error {
	for _, d := range []string{p.ConfigDir, p.DataDir, p.StateDir} {
		if err := makeDir(d); err != nil {
			return fmt.Errorf("make folder %s: %w", d, err)
		}
	}
	return ensureRuntimeDir(filepath.Clean(p.RuntimeDir))
}

// Socket is the API socket of the daemon: sandpitd.sock in the runtime
// folder. On Windows, it is the named pipe of PipeName for the user and the
// runtime folder.
func (p Paths) Socket() string { return socketPath(p.RuntimeDir) }

// PIDFile holds the process ID of the daemon.
func (p Paths) PIDFile() string { return filepath.Join(p.RuntimeDir, "sandpitd.pid") }

// LockFiles are the lock files of the daemon in the config, data and state
// folders, with no duplicates: a running daemon holds a lock on each, so
// that a second daemon with another runtime folder cannot use the same
// folders.
func (p Paths) LockFiles() []string {
	var out []string
	for _, d := range []string{p.DataDir, p.ConfigDir, p.StateDir} {
		f := filepath.Join(filepath.Clean(d), "sandpitd.lock")
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// PolicyFile is the user policy file.
func (p Paths) PolicyFile() string { return filepath.Join(p.ConfigDir, "policy.yaml") }

// SettingsFile is the settings file.
func (p Paths) SettingsFile() string { return filepath.Join(p.ConfigDir, "settings.yaml") }

// CACertFile holds the public certificate of the Sandpit CA. The private key
// stays in the secret store.
func (p Paths) CACertFile() string { return filepath.Join(p.ConfigDir, "ca.pem") }

// SecretsFile is the encrypted file fallback of the secret store.
func (p Paths) SecretsFile() string { return filepath.Join(p.ConfigDir, "secrets.json") }

// SecretsIndexFile lists secret names and scopes, with no values.
func (p Paths) SecretsIndexFile() string { return filepath.Join(p.ConfigDir, "secrets-index.json") }

// CustomSecretsFile holds the definitions of the custom secrets: the scope,
// the name, the host, the variables and the prefix of each one. It holds no
// values; the values stay in the secret store. The file has mode 0600.
func (p Paths) CustomSecretsFile() string {
	return filepath.Join(p.ConfigDir, "custom-secrets.json")
}

// TemplatesDir holds pulled templates.
func (p Paths) TemplatesDir() string { return filepath.Join(p.DataDir, "templates") }

// TemplateDisksDir holds the base disks of the microVM backends: one
// read-only disk file for each template image. All sandboxes of a template
// share its base disk.
func (p Paths) TemplateDisksDir() string { return filepath.Join(p.TemplatesDir(), "disks") }

// SandboxesDir holds one folder for each sandbox.
func (p Paths) SandboxesDir() string { return filepath.Join(p.DataDir, "sandboxes") }

// SandboxDataDir holds the disk and the state file of one sandbox.
func (p Paths) SandboxDataDir(id string) string { return filepath.Join(p.SandboxesDir(), id) }

// CheckpointsDir holds one folder for each sandbox with checkpoints. It is
// not in the data folder of the sandbox, so that the checkpoints do not
// count for the disk limit of the sandbox.
func (p Paths) CheckpointsDir() string { return filepath.Join(p.DataDir, "checkpoints") }

// TasksDir has the tasks of "sandpit task": one folder for each task, with
// its prompt, its logs and its results.
func (p Paths) TasksDir() string { return filepath.Join(p.DataDir, "tasks") }

// SandboxCheckpointsDir holds the checkpoints of one sandbox.
func (p Paths) SandboxCheckpointsDir(id string) string { return filepath.Join(p.CheckpointsDir(), id) }

// SandboxRuntimeDir holds the sockets and the runtime files of one sandbox.
func (p Paths) SandboxRuntimeDir(id string) string {
	return filepath.Join(p.RuntimeDir, "sb", id)
}

// EarlierSandboxRuntimeDirs are the folders of SandboxRuntimeDir in the
// runtime folders of earlier versions (Earlier).
func (p Paths) EarlierSandboxRuntimeDirs(id string) []string {
	var out []string
	for _, d := range p.Earlier {
		out = append(out, Paths{RuntimeDir: d}.SandboxRuntimeDir(id))
	}
	return out
}

// AuditLog is the network decision log, one JSON record on each line.
func (p Paths) AuditLog() string { return filepath.Join(p.StateDir, "audit.jsonl") }

// DaemonLog is the log file of the daemon.
func (p Paths) DaemonLog() string { return filepath.Join(p.StateDir, "sandpitd.log") }

// GuardDir holds the alerts of the workspace guards, and the copies of the Git
// hooks and config values that they removed. The folder has mode 0700.
func (p Paths) GuardDir() string { return filepath.Join(p.StateDir, "guard") }

// SandboxLogsDir holds one folder with logs for each sandbox. They are not in
// the data folder of the sandbox, because its helper process can write there:
// a link in place of a log could then send the output of a guest to another
// file of the user.
func (p Paths) SandboxLogsDir() string { return filepath.Join(p.StateDir, "sandboxes") }

// SandboxLogDir holds the logs of one sandbox: the output of its agent and
// the log of its helper.
func (p Paths) SandboxLogDir(id string) string { return filepath.Join(p.SandboxLogsDir(), id) }

// AgentsDir holds the agent files of the user, NAME.yaml (package agentdef).
func (p Paths) AgentsDir() string { return filepath.Join(p.ConfigDir, "agents") }

// AgentBuildLog is the log file of the last build of the template of an
// agent file. The caller checks the name of the agent.
func (p Paths) AgentBuildLog(agent string) string {
	return filepath.Join(p.StateDir, "agent-builds", agent+".log")
}

// HooksDir holds lifecycle hook scripts that the user adds.
func (p Paths) HooksDir() string { return filepath.Join(p.ConfigDir, "hooks") }

// OAuthStateFile holds the OAuth placeholders that the daemon gave to the
// guests: the current and the earlier placeholders of each sandbox and
// service. It holds no tokens; the tokens stay in the secret store. The
// file has mode 0600.
func (p Paths) OAuthStateFile() string {
	return filepath.Join(p.StateDir, "oauth-placeholders.json")
}

// MirrorDir holds the cache of the registry mirror: the image manifests
// and blobs, which the mirror finds by their digests.
func (p Paths) MirrorDir() string { return filepath.Join(p.DataDir, "mirror") }

// HistoryDir returns the folder of the conversations of the agents that the
// daemon keeps (package history).
func (p Paths) HistoryDir() string { return filepath.Join(p.DataDir, "history") }

// UsageDir returns the folder of the token numbers of the agents and the
// budgets of the sandboxes (package usage).
func (p Paths) UsageDir() string { return filepath.Join(p.DataDir, "usage") }

// EnvTrustFile holds the environment files (sandpit.yaml) that the user
// trusts: the absolute path and the SHA-256 digest of each file. The file
// has mode 0600.
func (p Paths) EnvTrustFile() string { return filepath.Join(p.ConfigDir, "env-trust.json") }

// CLIShownFile holds the names of the warnings that the CLI shows one time
// and that it showed already.
func (p Paths) CLIShownFile() string { return filepath.Join(p.StateDir, "cli-shown.json") }

// DesktopSettingsFile holds the settings of the desktop app. The daemon
// does not read it.
func (p Paths) DesktopSettingsFile() string { return filepath.Join(p.ConfigDir, "desktop.yaml") }

// TokensFile holds the API tokens of the daemon: the ID, the name, the
// scope and a hash of each token, with no token value. The file has mode
// 0600.
func (p Paths) TokensFile() string { return filepath.Join(p.ConfigDir, "tokens.json") }

// RemoteSocket is the remote socket of the daemon: sandpitd-remote.sock in
// the runtime folder. A client on another host connects to it over SSH,
// and each request on it needs a token. On Windows, it is the named pipe
// of RemotePipeName for the user and the runtime folder.
func (p Paths) RemoteSocket() string { return remoteSocketPath(p.RuntimeDir) }

// RemoteTLSDir holds the certificates of the TLS listener: the Sandpit CA
// and the server certificate. It never holds a private key; the private
// keys stay in the secret store. The folder has mode 0700.
func (p Paths) RemoteTLSDir() string { return filepath.Join(p.DataDir, "remote-tls") }

// HostsFile holds the remote hosts of the CLI: the name and the URL of
// each host, and the references of its credentials in the secret store.
// It holds no token or private key.
func (p Paths) HostsFile() string { return filepath.Join(p.ConfigDir, "hosts.yaml") }

// ImportDir is the staging folder of template and sandbox imports. The
// daemon removes what an import leaves in it.
func (p Paths) ImportDir() string { return filepath.Join(p.DataDir, "import") }

// LayoutFile holds the version of the layout of the data folder, and the
// version of the last daemon that used the folder.
func (p Paths) LayoutFile() string { return filepath.Join(p.DataDir, "layout.json") }

// DaemonIDFile holds the ID of the daemon, which stays the same when the
// daemon restarts.
func (p Paths) DaemonIDFile() string { return filepath.Join(p.DataDir, "daemon-id") }

// MCPFile holds the MCP server definitions. It holds no secret value. The
// file has mode 0600.
func (p Paths) MCPFile() string { return filepath.Join(p.ConfigDir, "mcp.yaml") }

// KitGrantsFile holds the kit grants: the permissions of each kit that the
// user approved. It is trust data, like EnvTrustFile. The file has mode
// 0600.
func (p Paths) KitGrantsFile() string { return filepath.Join(p.ConfigDir, "kit-grants.json") }

// KitBuildsFile is the index of the local cache of "sandpit kit build".
func (p Paths) KitBuildsFile() string { return filepath.Join(p.DataDir, "kit-builds.json") }

// AgentVersionsFile is the record of the agent versions: the newest version
// of each agent, and the checksums of the versions that this computer used.
func (p Paths) AgentVersionsFile() string { return filepath.Join(p.DataDir, "agent-versions.json") }

// BuildsDir holds the image archives of the builds that run: "sandpit
// template build" and "sandpit kit build" copy the image of the builder
// sandbox there. An archive can be larger than a /tmp in memory.
func (p Paths) BuildsDir() string { return filepath.Join(p.DataDir, "builds") }

// VolumesDir holds the kit volumes. A volume stays when its sandbox is
// removed.
func (p Paths) VolumesDir() string { return filepath.Join(p.DataDir, "volumes") }

// PackageCachesDir holds the package caches that sandboxes share. A cache
// stays when its sandboxes are removed.
func (p Paths) PackageCachesDir() string { return filepath.Join(p.DataDir, "package-caches") }

// HostMountsDir holds the host mounts of kits.
func (p Paths) HostMountsDir() string { return filepath.Join(p.DataDir, "host-mounts") }

// OrgPolicyStateFile holds the state of the organisation policy: the
// digest and the serial of the last good bundle, for the expiry and
// serial checks.
func (p Paths) OrgPolicyStateFile() string { return filepath.Join(p.StateDir, "org-policy.json") }

// NotificationsFile holds the last notifications about the agents, so that
// a restart of the daemon does not repeat them. It has no text of an agent.
// The file has mode 0600.
func (p Paths) NotificationsFile() string { return filepath.Join(p.StateDir, "notifications.json") }

// SecretHelpersFile holds the credential helper references of the
// secrets: the helper and the key of each secret that a helper gives. It
// holds no values. The file has mode 0600.
func (p Paths) SecretHelpersFile() string {
	return filepath.Join(p.ConfigDir, "secret-helpers.json")
}

// CredentialHelpersDir is the default folder of the credential helpers
// (the setting credential_helpers.dirs).
func (p Paths) CredentialHelpersDir() string { return filepath.Join(p.ConfigDir, "helpers") }

// SkillsDir keeps the skills that the user adds (package skills).
func (p Paths) SkillsDir() string { return filepath.Join(p.DataDir, "skills") }

// PluginsDir holds the sockets and the logs of the driver plug-ins.
func (p Paths) PluginsDir() string { return filepath.Join(p.DataDir, "plugins") }

// EditorSSHDir holds the SSH files of "sandpit editor": the SSH
// configuration that ~/.ssh/config includes, and the known_hosts file of
// the sandboxes.
func (p Paths) EditorSSHDir() string { return filepath.Join(p.ConfigDir, "ssh") }

// RemotePipeName returns the named pipe of the remote socket on Windows
// for the user with the SID sid and the runtime folder runtimeDir:
//
//	\\.\pipe\sandpitd-remote-<sid>-<the hash of PipeName>
func RemotePipeName(sid, runtimeDir string) string {
	return PipePrefix + "sandpitd-remote-" + strings.TrimPrefix(PipeName(sid, runtimeDir), PipePrefix+"sandpitd-")
}

// OrgPolicyDir is the folder of the organisation policy: the signed policy
// bundle and the public keys that the daemon trusts. An administrator
// owns it:
//
//   - Linux and other systems: /etc/sandpit/org-policy
//   - macOS: /Library/Application Support/Sandpit/org-policy
//   - Windows: %ProgramData%\Sandpit\org-policy
//
// No variable changes the folder in a release build, because the user
// must not be able to move the policy away from the daemon. Only a test
// build (go build -tags e2e) reads SANDPIT_ORG_POLICY_DIR, an absolute
// path that replaces the folder.
func OrgPolicyDir() string {
	if d := orgPolicyDirOverride(); d != "" {
		return d
	}
	return orgPolicyDirFor(runtime.GOOS, programDataDir())
}

// orgPolicyDirFor returns the organisation policy folder of the system
// goos. programData is the ProgramData folder of Windows; empty means
// C:\ProgramData. The Windows path has backslashes on each system, so that
// a test can check it on Linux.
func orgPolicyDirFor(goos, programData string) string {
	switch goos {
	case "windows":
		if programData == "" {
			programData = `C:\ProgramData`
		}
		return strings.TrimRight(programData, `\/`) + `\Sandpit\org-policy`
	case "darwin", "ios":
		return "/Library/Application Support/Sandpit/org-policy"
	}
	return "/etc/sandpit/org-policy"
}
