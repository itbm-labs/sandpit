package secrets

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// MaxValueSize is the largest secret value that the store accepts.
const MaxValueSize = 64 << 10

// maxNameLen is the largest length of a scope or a name.
const maxNameLen = 128

// validName implements ValidName.
func validName(s string) bool {
	if len(s) == 0 || len(s) > maxNameLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case (c == '.' || c == '_' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// checkKey returns an error if the scope or the name is not valid. The error
// names the bad field but never contains a value.
func checkKey(scope, name string) error {
	if !validName(scope) {
		return fmt.Errorf("invalid secret scope %q: use 1 to %d letters, digits, '.', '_' or '-', and start with a letter or a digit", truncate(scope), maxNameLen)
	}
	if !validName(name) {
		return fmt.Errorf("invalid secret name %q: use 1 to %d letters, digits, '.', '_' or '-', and start with a letter or a digit", truncate(name), maxNameLen)
	}
	return nil
}

func truncate(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

func checkValue(v []byte) error {
	if len(v) == 0 {
		return errors.New("secret value is empty")
	}
	if len(v) > MaxValueSize {
		return fmt.Errorf("secret value is too large: the limit is %d bytes", MaxValueSize)
	}
	return nil
}

// key identifies a secret.
type key struct{ scope, name string }

func (k key) String() string { return k.scope + "/" + k.name }

// backend is the storage part of a store. The store adds validation, the
// cache and the index. The store serialises calls to set and del.
type backend interface {
	name() string
	// get returns ErrNotFound when the secret does not exist.
	get(k key) ([]byte, error)
	set(k key, value []byte, at time.Time) error
	// del returns ErrNotFound when the secret does not exist.
	del(k key) error
	// entries returns all entries when the backend can list them. ok is
	// false when the backend cannot list (the keychain).
	entries() (list []Entry, ok bool, err error)
}

// cached is one cache entry. missing is true for a negative entry.
type cached struct {
	value   []byte
	missing bool
	at      time.Time
}

// store is the Store implementation for all backends.
type store struct {
	be  backend
	idx *index

	// wmu serialises Set and Delete.
	wmu sync.Mutex

	cmu   sync.RWMutex
	cache map[key]cached
	// gen changes on each write. A Get that started before a write does not
	// put its (maybe old) result in the cache.
	gen uint64
	// negTTL is how long a negative cache entry lives. Zero means forever.
	negTTL time.Duration

	now func() time.Time
}

func newStore(be backend, idx *index, negTTL time.Duration) *store {
	return &store{
		be:     be,
		idx:    idx,
		cache:  make(map[key]cached),
		negTTL: negTTL,
		now:    time.Now,
	}
}

func (s *store) Backend() string { return s.be.name() }

func (s *store) Get(scope, name string) ([]byte, error) {
	if err := checkKey(scope, name); err != nil {
		return nil, err
	}
	k := key{scope, name}

	s.cmu.RLock()
	c, ok := s.cache[k]
	gen := s.gen
	s.cmu.RUnlock()
	if ok {
		if !c.missing {
			return slices.Clone(c.value), nil
		}
		if s.negTTL == 0 || s.now().Sub(c.at) < s.negTTL {
			return nil, ErrNotFound
		}
	}

	v, err := s.be.get(k)
	missing := errors.Is(err, ErrNotFound)
	if err != nil && !missing {
		return nil, err
	}

	s.cmu.Lock()
	if s.gen == gen {
		s.cache[k] = cached{value: slices.Clone(v), missing: missing, at: s.now()}
	}
	s.cmu.Unlock()
	if missing {
		return nil, ErrNotFound
	}
	return v, nil
}

func (s *store) Set(scope, name string, value []byte) error {
	if err := checkKey(scope, name); err != nil {
		return err
	}
	if err := checkValue(value); err != nil {
		return err
	}
	k := key{scope, name}
	v := slices.Clone(value)

	s.wmu.Lock()
	defer s.wmu.Unlock()

	// Drop the cache entry first, so that no reader sees the old value
	// after the backend has the new one.
	s.invalidate(k)
	if err := s.be.set(k, v, s.now().UTC().Truncate(time.Microsecond)); err != nil {
		return fmt.Errorf("store secret %s: %w", k, err)
	}
	// Until now, a reader got the old value. A keychain that asks the user
	// can need some time.
	at := changeTime(s.now)
	s.cmu.Lock()
	s.gen++
	s.cache[k] = cached{value: v, at: s.now()}
	s.cmu.Unlock()

	if err := s.idx.put(Entry{Scope: scope, Name: name, UpdatedAt: at}, s.be.name()); err != nil {
		return fmt.Errorf("secret %s is stored, but the index update failed: %w", k, err)
	}
	return nil
}

// clockSteps is the number of times that changeTime looks at the clock, and
// clockStep is the time between two of them. Together they are longer than a
// step of the Windows clock, which has up to 16 ms.
const (
	clockSteps = 100
	clockStep  = 200 * time.Microsecond
)

// changeTime returns the time for Entry.UpdatedAt. credentials.Rejections
// compares it with the time at which the gateway read a value, so it has
// more than the milliseconds, and it is later than each time before the call:
// on a clock with long steps, changeTime waits for the next step. Else a
// refusal of the old value can have the same time as the new value, and
// counts for it.
func changeTime(now func() time.Time) time.Time {
	first := now()
	t := first.UTC().Truncate(time.Microsecond)
	for i := 0; i < clockSteps && !t.After(first); i++ {
		time.Sleep(clockStep)
		t = now().UTC().Truncate(time.Microsecond)
	}
	return t
}

func (s *store) Delete(scope, name string) error {
	if err := checkKey(scope, name); err != nil {
		return err
	}
	k := key{scope, name}

	s.wmu.Lock()
	defer s.wmu.Unlock()

	s.invalidate(k)
	err := s.be.del(k)
	notFound := errors.Is(err, ErrNotFound)
	if err != nil && !notFound {
		return fmt.Errorf("delete secret %s: %w", k, err)
	}
	s.cmu.Lock()
	s.gen++
	s.cache[k] = cached{missing: true, at: s.now()}
	s.cmu.Unlock()

	had, ierr := s.idx.remove(k, s.be.name())
	if ierr != nil {
		return fmt.Errorf("secret %s is deleted, but the index update failed: %w", k, ierr)
	}
	if notFound && !had {
		return ErrNotFound
	}
	return nil
}

func (s *store) invalidate(k key) {
	s.cmu.Lock()
	s.gen++
	delete(s.cache, k)
	s.cmu.Unlock()
}

func (s *store) List() ([]Entry, error) {
	list := s.idx.list()
	out := list[:0]
	for _, e := range list {
		if e.Scope != ScopeSystem {
			out = append(out, e)
		}
	}
	sortEntries(out)
	return out, nil
}

func sortEntries(list []Entry) {
	slices.SortFunc(list, func(a, b Entry) int {
		if c := strings.Compare(a.Scope, b.Scope); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
}

// newMemory implements NewMemory.
func newMemory() Store {
	return newStore(&memBackend{data: make(map[key][]byte)}, newIndex(""), 0)
}

// memBackend keeps secrets in a map. The store serialises writes, but get
// can run at the same time as a write, so it has its own lock.
type memBackend struct {
	mu   sync.RWMutex
	data map[key][]byte
}

func (m *memBackend) name() string { return BackendMemory }

func (m *memBackend) get(k key) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.data[k]
	if !ok {
		return nil, ErrNotFound
	}
	return slices.Clone(v), nil
}

func (m *memBackend) set(k key, value []byte, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[k] = slices.Clone(value)
	return nil
}

func (m *memBackend) del(k key) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.data[k]; !ok {
		return ErrNotFound
	}
	delete(m.data, k)
	return nil
}

func (m *memBackend) entries() ([]Entry, bool, error) { return nil, false, nil }
