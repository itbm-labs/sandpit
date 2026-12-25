package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"
)

// indexVersion is the format version of the index file.
const indexVersion = 1

// indexFile is the JSON form of the index file. It has scopes, names and
// times only, never values.
type indexFile struct {
	Version int `json:"version"`
	// Backend is the backend that holds the values. Open uses it to stay
	// on the same backend between starts.
	Backend string  `json:"backend,omitempty"`
	Entries []Entry `json:"entries"`
}

// index is the list of secrets. With an empty path it stays in memory.
type index struct {
	path string

	mu      sync.Mutex
	backend string
	entries map[key]Entry
}

func newIndex(path string) *index {
	return &index{path: path, entries: make(map[key]Entry)}
}

// loadIndex reads the index file. A missing file gives an empty index.
func loadIndex(path string) (*index, error) {
	idx := newIndex(path)
	if path == "" {
		return idx, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return idx, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read secret index: %w", err)
	}
	var f indexFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("read secret index %s: %w", path, jsonError(err))
	}
	if f.Version != indexVersion {
		return nil, fmt.Errorf("read secret index %s: unknown version %d", path, f.Version)
	}
	idx.backend = f.Backend
	for _, e := range f.Entries {
		if checkKey(e.Scope, e.Name) != nil {
			continue
		}
		idx.entries[key{e.Scope, e.Name}] = e
	}
	return idx, nil
}

// recordedBackend returns the backend name in the index file.
func (x *index) recordedBackend() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.backend
}

func (x *index) list() []Entry {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]Entry, 0, len(x.entries))
	for _, e := range x.entries {
		out = append(out, e)
	}
	sortEntries(out)
	return out
}

func (x *index) put(e Entry, backend string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.entries[key{e.Scope, e.Name}] = e
	x.backend = backend
	return x.saveLocked()
}

// remove drops an entry. It tells if the entry was there.
func (x *index) remove(k key, backend string) (bool, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	_, had := x.entries[k]
	if !had && x.backend == backend {
		return false, nil
	}
	delete(x.entries, k)
	x.backend = backend
	return had, x.saveLocked()
}

// maxWriteTime is the longest time between the two times of one change: Set
// writes the secret file with the time before the write, and the index with
// the time after it.
const maxWriteTime = time.Minute

// replace sets all entries, for example from the secret file. It writes
// the file only if something changed, so that the daemon also starts with a
// full disk.
func (x *index) replace(list []Entry, backend string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	next := make(map[key]Entry, len(list))
	for _, e := range list {
		next[key{e.Scope, e.Name}] = e
	}
	same := x.backend == backend && len(next) == len(x.entries)
	if same {
		for k, e := range next {
			old, ok := x.entries[k]
			if d := old.UpdatedAt.Sub(e.UpdatedAt); !ok || d < 0 || d > maxWriteTime {
				same = false
				break
			}
		}
	}
	if same && x.path != "" {
		if _, err := os.Stat(x.path); err == nil {
			return nil
		}
	}
	x.entries = next
	x.backend = backend
	return x.saveLocked()
}

func (x *index) saveLocked() error {
	if x.path == "" {
		return nil
	}
	f := indexFile{Version: indexVersion, Backend: x.backend, Entries: make([]Entry, 0, len(x.entries))}
	for _, e := range x.entries {
		f.Entries = append(f.Entries, e)
	}
	sortEntries(f.Entries)
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := writeFileAtomic(x.path, b, 0o600); err != nil {
		return fmt.Errorf("write secret index: %w", err)
	}
	return nil
}

// jsonError returns a JSON error with no part of the input in its text.
// A syntax error message can quote one input character, and the input can
// be a secret file.
func jsonError(err error) error {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Errorf("the file is not valid JSON (error at byte %d)", se.Offset)
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		return fmt.Errorf("the file has a value of the wrong type for field %q", te.Field)
	}
	return errors.New("the file is not valid JSON")
}
