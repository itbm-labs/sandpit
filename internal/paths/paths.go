// Package paths finds the folders and files that Sandpit uses on the host.
//
// The folders follow the XDG base directory specification:
//
//   - Config: $XDG_CONFIG_HOME/sandpit (policy.yaml, settings.yaml, ca.pem, the
//     secret file fallback).
//   - Data: $XDG_DATA_HOME/sandpit (templates, sandbox disks).
//   - State: $XDG_STATE_HOME/sandpit (audit log, daemon log).
//   - Runtime: $XDG_RUNTIME_DIR/sandpit (API socket, helper and guest sockets).
//
// The variables SANDPIT_CONFIG_DIR, SANDPIT_DATA_DIR, SANDPIT_STATE_DIR and
// SANDPIT_RUNTIME_DIR override each folder.
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
		} else {
			p.RuntimeDir = filepath.Join(os.TempDir(), fmt.Sprintf("sandpit-%d", os.Getuid()))
		}
	}
	return p, nil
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
// that another user owns.
func (p Paths) Ensure() error {
	for _, d := range []string{p.ConfigDir, p.DataDir, p.StateDir, p.RuntimeDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("make folder %s: %w", d, err)
		}
	}
	fi, err := os.Stat(p.RuntimeDir)
	if err != nil {
		return err
	}
	if !ownedByMe(fi) {
		return errors.New("runtime folder " + p.RuntimeDir + " belongs to another user")
	}
	return os.Chmod(p.RuntimeDir, 0o700)
}

// Socket is the API socket of the daemon.
func (p Paths) Socket() string { return filepath.Join(p.RuntimeDir, "sandpitd.sock") }

// PIDFile holds the process ID of the daemon.
func (p Paths) PIDFile() string { return filepath.Join(p.RuntimeDir, "sandpitd.pid") }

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

// TemplatesDir holds pulled templates.
func (p Paths) TemplatesDir() string { return filepath.Join(p.DataDir, "templates") }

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
