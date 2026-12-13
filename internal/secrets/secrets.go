// Package secrets keeps credentials on the host.
//
// Secrets go in the OS keychain: Keychain on macOS, Credential Manager on
// Windows and Secret Service on Linux. On headless Linux (no Secret Service
// on the session bus), the fallback is a mode-0600 file under
// $XDG_CONFIG_HOME/sandpit, encrypted with systemd-creds when the host has
// it. On Windows, when Credential Manager does not work (for example in an
// OpenSSH logon), the fallback file is encrypted with DPAPI for the user
// (BackendFileDPAPI). The daemon never reads secrets from the shell
// environment.
//
// A keychain item holds at most 1800 bytes of a value. The keychain backend
// splits a larger value into parts and keeps a header with the SHA-256 of
// the value in the main item, so that values up to MaxValueSize fit in each
// keychain. A write is safe if it stops: until the header is written, a
// read gets the old value.
//
// The keychain has no list operation, so the store also keeps an index file
// with scopes and names only, never values.
package secrets

import (
	"errors"
	"time"
)

// Scopes.
const (
	// ScopeGlobal applies to all sandboxes.
	ScopeGlobal = "global"
	// ScopeSystem holds daemon secrets, such as the CA private key. List
	// does not return them.
	ScopeSystem = "system"
)

// Backend names.
const (
	BackendKeychain    = "keychain"
	BackendFile        = "file"
	BackendFileSDCreds = "file+systemd-creds"
	BackendFileDPAPI   = "file+dpapi" // Windows: the file, encrypted with DPAPI for the user
	BackendMemory      = "memory"     // tests only
)

// ErrNotFound is returned when a secret does not exist.
var ErrNotFound = errors.New("secret not found")

// Entry describes a secret, with no value.
type Entry struct {
	Scope     string    `json:"scope"`
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Store keeps secrets. Implementations are safe for concurrent use. Get is
// called for each proxied request, so implementations cache values in memory
// and drop the cache entry on Set and Delete.
type Store interface {
	Get(scope, name string) ([]byte, error)
	Set(scope, name string, value []byte) error
	Delete(scope, name string) error
	// List returns all entries except ScopeSystem, sorted by scope and name.
	List() ([]Entry, error)
	// Backend returns one of the Backend names.
	Backend() string
}

// Options configure Open.
type Options struct {
	// FilePath is the file fallback, paths.SecretsFile().
	FilePath string
	// IndexPath is the index file, paths.SecretsIndexFile().
	IndexPath string
	// Backend forces a backend: "", "auto", BackendKeychain or BackendFile.
	Backend string
}

// Open returns the keychain store when it works, else the file store. The
// file store encrypts the file with systemd-creds on Linux and with DPAPI on
// Windows, when they work.
func Open(opts Options) (Store, error) { return open(opts) }

// NewMemory returns a store in memory, for tests.
func NewMemory() Store { return newMemory() }

// ValidName tells if a scope or a name is valid: 1 to 128 characters of
// letters, digits, ".", "_" and "-", starting with a letter or digit.
func ValidName(s string) bool { return validName(s) }
