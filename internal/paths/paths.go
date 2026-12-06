// Package paths finds the folders and files that Sandpit uses on the host.
//
// The folders follow the XDG base directory specification:
//
//   - Config: $XDG_CONFIG_HOME/sandpit (policy.yaml, settings.yaml, ca.pem, the
//     secret file fallback, the custom secret definitions, the trusted
//     environment files, the settings of the desktop app).
//   - Data: $XDG_DATA_HOME/sandpit (templates, template base disks, sandbox
//     disks, the cache of the registry mirror).
//   - State: $XDG_STATE_HOME/sandpit (audit log, daemon log, OAuth
//     placeholders).
//   - Runtime: $XDG_RUNTIME_DIR/sandpit (API socket, helper and guest sockets).
//     With no XDG_RUNTIME_DIR, /run/user/<uid>/sandpit when /run/user/<uid>
//     is a folder of the user, else /tmp/sandpit-<uid>.
//
// The variables SANDPIT_CONFIG_DIR, SANDPIT_DATA_DIR, SANDPIT_STATE_DIR and
// SANDPIT_RUNTIME_DIR override each folder.
//
// The runtime folder holds the API socket, so it must be a folder of the
// user that no other user can write to. /tmp is open to all users, and
// another user can make /tmp/sandpit-<uid> first. CheckRuntimeDir refuses
// such a folder. The daemon (Ensure) and the SDK (for the local daemon)
// call it.
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

// Paths holds the base folders.
type Paths struct {
	ConfigDir  string `json:"config"`
	DataDir    string `json:"data"`
	StateDir   string `json:"state"`
	RuntimeDir string `json:"runtime"`
}

// Default returns the folders for the current user. It does not make them.
func Default() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, fmt.Errorf("find home folder: %w", err)
	}
	p := Paths{
		ConfigDir:  pick("SANDPIT_CONFIG_DIR", "XDG_CONFIG_HOME", filepath.Join(home, ".config")),
		DataDir:    pick("SANDPIT_DATA_DIR", "XDG_DATA_HOME", filepath.Join(home, ".local", "share")),
		StateDir:   pick("SANDPIT_STATE_DIR", "XDG_STATE_HOME", filepath.Join(home, ".local", "state")),
		RuntimeDir: os.Getenv("SANDPIT_RUNTIME_DIR"),
	}
	if p.RuntimeDir == "" {
		if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
			p.RuntimeDir = filepath.Join(x, "sandpit")
		} else if d := loginRuntimeDir(); d != "" {
			// Some SSH and su sessions do not set XDG_RUNTIME_DIR. The
			// folder that systemd-logind makes for the user is the one
			// that the systemd user service of the daemon uses.
			p.RuntimeDir = filepath.Join(d, "sandpit")
		} else {
			p.RuntimeDir = filepath.Join(os.TempDir(), fmt.Sprintf("sandpit-%d", os.Getuid()))
		}
	}
	return p, nil
}

// userRuntimeBase is the folder of the per-user runtime folders of
// systemd-logind. Tests change it.
var userRuntimeBase = "/run/user"

// loginRuntimeDir returns /run/user/<uid> when it is a folder of this user
// that no other user can write to, else "".
func loginRuntimeDir() string {
	d := filepath.Join(userRuntimeBase, strconv.Itoa(os.Getuid()))
	fi, err := os.Lstat(d)
	if err != nil || checkPrivateDir(d, fi) != nil {
		return ""
	}
	return d
}

// UnsafeDirError tells that a runtime folder is not safe to use: another
// user can own it, or change what is in it.
type UnsafeDirError struct {
	Dir    string
	Reason string
}

func (e *UnsafeDirError) Error() string { return "runtime folder " + e.Dir + " " + e.Reason }

// Hint tells the user what to do.
func (e *UnsafeDirError) Hint() string {
	return "Remove " + e.Dir + ", or set XDG_RUNTIME_DIR or SANDPIT_RUNTIME_DIR to a folder that only you can write to (the daemon of a systemd user service uses /run/user/" +
		strconv.Itoa(os.Getuid()) + "/sandpit)."
}

// CheckRuntimeDir checks that dir is a folder of this user, not a symbolic
// link, and that no other user can write to it. A folder that does not exist
// passes: no daemon listens in it.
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

// checkPrivateDir checks the file info of a runtime folder, from Lstat.
func checkPrivateDir(dir string, fi os.FileInfo) error {
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return &UnsafeDirError{Dir: dir, Reason: "is a symbolic link"}
	case !fi.IsDir():
		return &UnsafeDirError{Dir: dir, Reason: "is not a folder"}
	}
	if uid, ok := ownerOf(fi); ok && uid != os.Getuid() {
		return &UnsafeDirError{Dir: dir, Reason: fmt.Sprintf("belongs to another user (uid %d)", uid)}
	}
	if othersCanWrite(fi) {
		return &UnsafeDirError{Dir: dir, Reason: fmt.Sprintf("can be changed by other users (mode %04o)", fi.Mode().Perm())}
	}
	return nil
}

func pick(override, xdg, fallback string) string {
	if v := os.Getenv(override); v != "" {
		return v
	}
	if v := os.Getenv(xdg); v != "" {
		return filepath.Join(v, "sandpit")
	}
	return filepath.Join(fallback, "sandpit")
}

// Ensure makes the base folders with mode 0700. It refuses a runtime folder
// that CheckRuntimeDir refuses: a symbolic link, a folder of another user,
// or a folder that other users can write to.
func (p Paths) Ensure() error {
	for _, d := range []string{p.ConfigDir, p.DataDir, p.StateDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("make folder %s: %w", d, err)
		}
	}
	rt := filepath.Clean(p.RuntimeDir)
	if err := os.MkdirAll(filepath.Dir(rt), 0o700); err != nil {
		return fmt.Errorf("make folder %s: %w", filepath.Dir(rt), err)
	}
	// Mkdir, not MkdirAll: MkdirAll follows a symbolic link.
	if err := os.Mkdir(rt, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("make folder %s: %w", rt, err)
	}
	fi, err := os.Lstat(rt)
	if err != nil {
		return err
	}
	if err := checkPrivateDir(rt, fi); err != nil {
		return fmt.Errorf("%w; remove it, or set SANDPIT_RUNTIME_DIR to a folder that only you can write to", err)
	}
	// The folder is ours, and no other user can change what is in it. (In
	// /tmp, the sticky bit keeps other users from moving it away.)
	return os.Chmod(rt, 0o700)
}

// Socket is the API socket of the daemon.
func (p Paths) Socket() string { return filepath.Join(p.RuntimeDir, "sandpitd.sock") }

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

// SandboxRuntimeDir holds the sockets and the runtime files of one sandbox.
func (p Paths) SandboxRuntimeDir(id string) string {
	return filepath.Join(p.RuntimeDir, "sb", id)
}

// AuditLog is the network decision log, one JSON record on each line.
func (p Paths) AuditLog() string { return filepath.Join(p.StateDir, "audit.jsonl") }

// DaemonLog is the log file of the daemon.
func (p Paths) DaemonLog() string { return filepath.Join(p.StateDir, "sandpitd.log") }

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

// EnvTrustFile holds the environment files (sandpit.yaml) that the user
// trusts: the absolute path and the SHA-256 digest of each file. The file
// has mode 0600.
func (p Paths) EnvTrustFile() string { return filepath.Join(p.ConfigDir, "env-trust.json") }

// DesktopSettingsFile holds the settings of the desktop app. The daemon
// does not read it.
func (p Paths) DesktopSettingsFile() string { return filepath.Join(p.ConfigDir, "desktop.yaml") }
