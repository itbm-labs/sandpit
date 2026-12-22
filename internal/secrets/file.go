package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// fileVersion is the format version of the secret file.
const fileVersion = 1

// secretFile is the JSON form of the secret file. With systemd-creds, the
// file on disk is this JSON, encrypted.
type secretFile struct {
	Version int          `json:"version"`
	Secrets []fileSecret `json:"secrets"`
}

type fileSecret struct {
	Scope string `json:"scope"`
	Name  string `json:"name"`
	// Value is base64 in the JSON (encoding/json does this for []byte).
	Value     []byte    `json:"value"`
	UpdatedAt time.Time `json:"updated_at"`
}

type fileRecord struct {
	value   []byte
	updated time.Time
}

// fileBackend keeps all secrets in one file with mode 0600. It keeps the
// decoded file in memory. Each write reads the file again under a file
// lock, changes it and writes it atomically.
type fileBackend struct {
	path string
	// crypt encrypts the file. Nil means plain JSON.
	crypt crypter
	// crypters are all modes that work on this host. Decryption tries each.
	crypters []crypter

	mu   sync.RWMutex
	data map[key]fileRecord
}

// openFileBackend reads the secret file. A missing file is an empty store.
// When crypters is not empty, the file is encrypted with the first one; a
// plain file is encrypted at once.
func openFileBackend(path string, crypters []crypter) (*fileBackend, error) {
	if path == "" {
		return nil, errors.New("secret file path is empty")
	}
	b := &fileBackend{path: path, crypters: crypters}
	if len(crypters) > 0 {
		b.crypt = crypters[0]
	}
	lk, err := lockFile(path + ".lock")
	if err != nil {
		return nil, err
	}
	defer lk.unlock()
	data, exists, encrypted, err := b.readLocked()
	if err != nil {
		return nil, err
	}
	b.data = data
	if exists {
		if err := fixMode(path); err != nil {
			return nil, err
		}
		if !encrypted && b.crypt != nil {
			// Encrypt a plain file now that systemd-creds works.
			if err := b.writeLocked(data); err != nil {
				return nil, err
			}
		}
	}
	return b, nil
}

// fixMode makes sure that only the owner can read the file.
func fixMode(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return fmt.Errorf("set mode 0600 on %s: %w", path, err)
		}
	}
	return nil
}

func (b *fileBackend) name() string {
	// A crypter other than systemd-creds gives its own name, for example
	// BackendFileDPAPI.
	if n, ok := b.crypt.(interface{ backendName() string }); ok {
		return n.backendName()
	}
	if b.crypt != nil {
		return BackendFileSDCreds
	}
	return BackendFile
}

// readLocked reads and decodes the file. The caller holds the file lock.
func (b *fileBackend) readLocked() (data map[key]fileRecord, exists, encrypted bool, err error) {
	raw, err := os.ReadFile(b.path)
	if errors.Is(err, fs.ErrNotExist) {
		return make(map[key]fileRecord), false, false, nil
	}
	if err != nil {
		return nil, false, false, fmt.Errorf("read secret file: %w", err)
	}
	plain := raw
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return make(map[key]fileRecord), true, false, nil
	}
	if trimmed[0] != '{' {
		encrypted = true
		plain, err = b.decrypt(raw)
		if err != nil {
			return nil, true, true, err
		}
		defer clear(plain)
	}
	var f secretFile
	if err := json.Unmarshal(plain, &f); err != nil {
		return nil, true, encrypted, fmt.Errorf("read secret file %s: %w", b.path, jsonError(err))
	}
	if f.Version != fileVersion {
		return nil, true, encrypted, fmt.Errorf("read secret file %s: unknown version %d", b.path, f.Version)
	}
	data = make(map[key]fileRecord, len(f.Secrets))
	for _, s := range f.Secrets {
		if checkKey(s.Scope, s.Name) != nil || len(s.Value) == 0 {
			continue
		}
		data[key{s.Scope, s.Name}] = fileRecord{value: s.Value, updated: s.UpdatedAt}
	}
	return data, true, encrypted, nil
}

func (b *fileBackend) decrypt(raw []byte) ([]byte, error) {
	if len(b.crypters) == 0 {
		return nil, fmt.Errorf("read secret file %s: %w", b.path, errNoCrypter)
	}
	var errs []string
	for _, c := range b.crypters {
		plain, err := c.decrypt(raw)
		if err == nil {
			return plain, nil
		}
		errs = append(errs, err.Error())
	}
	return nil, fmt.Errorf("read secret file %s: %w (%s)", b.path, errNoCrypter, strings.Join(errs, "; "))
}

// writeLocked encodes and writes the file. The caller holds the file lock.
func (b *fileBackend) writeLocked(data map[key]fileRecord) error {
	f := secretFile{Version: fileVersion, Secrets: make([]fileSecret, 0, len(data))}
	for k, r := range data {
		f.Secrets = append(f.Secrets, fileSecret{Scope: k.scope, Name: k.name, Value: r.value, UpdatedAt: r.updated})
	}
	slices.SortFunc(f.Secrets, func(a, b fileSecret) int {
		if c := strings.Compare(a.Scope, b.Scope); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	out, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("encode secret file: %w", err)
	}
	out = append(out, '\n')
	if b.crypt != nil {
		enc, err := b.crypt.encrypt(out)
		clear(out)
		if err != nil {
			return fmt.Errorf("encrypt secret file: %w", err)
		}
		out = enc
	}
	if err := writeFileAtomic(b.path, out, 0o600); err != nil {
		return fmt.Errorf("write secret file: %w", err)
	}
	return nil
}

// update reads the file again, applies fn and writes the file.
func (b *fileBackend) update(fn func(map[key]fileRecord) error) error {
	lk, err := lockFile(b.path + ".lock")
	if err != nil {
		return err
	}
	defer lk.unlock()
	data, _, _, err := b.readLocked()
	if err != nil {
		return err
	}
	if err := fn(data); err != nil {
		if errors.Is(err, ErrNotFound) {
			// Keep the fresh copy of the file in memory.
			b.mu.Lock()
			b.data = data
			b.mu.Unlock()
		}
		return err
	}
	if err := b.writeLocked(data); err != nil {
		return err
	}
	b.mu.Lock()
	b.data = data
	b.mu.Unlock()
	return nil
}

func (b *fileBackend) get(k key) ([]byte, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	r, ok := b.data[k]
	if !ok {
		return nil, ErrNotFound
	}
	return slices.Clone(r.value), nil
}

func (b *fileBackend) set(k key, value []byte, at time.Time) error {
	return b.update(func(m map[key]fileRecord) error {
		m[k] = fileRecord{value: slices.Clone(value), updated: at}
		return nil
	})
}

func (b *fileBackend) del(k key) error {
	return b.update(func(m map[key]fileRecord) error {
		if _, ok := m[k]; !ok {
			return ErrNotFound
		}
		delete(m, k)
		return nil
	})
}

func (b *fileBackend) entries() ([]Entry, bool, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Entry, 0, len(b.data))
	for k, r := range b.data {
		out = append(out, Entry{Scope: k.scope, Name: k.name, UpdatedAt: r.updated})
	}
	sortEntries(out)
	return out, true, nil
}
