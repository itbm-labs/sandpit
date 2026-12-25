package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/events"
)

// HelperRef tells which credential helper gives the value of a secret: a
// helper secret. The reference file (paths.Paths.SecretHelpersFile) keeps
// the references. It has no values.
type HelperRef struct {
	// Scope is ScopeGlobal or a sandbox name. ScopeSystem cannot have a
	// reference.
	Scope string
	// Name is the name of the secret.
	Name string
	// Helper is the helper name (credhelper.ValidName).
	Helper string
	// Key is the key of the value in the helper (credhelper.ValidKey).
	// Key names can tell what the secrets are, so the key never goes in
	// a log, an event or an error.
	Key string
	// CacheTTL is the time for which the daemon keeps the value in
	// memory: 0, or credhelper.MinCacheTTL to credhelper.MaxCacheTTL. 0
	// means the setting credential_helpers.cache_ttl.
	CacheTTL time.Duration
	// UpdatedAt is the time of the last change of the reference.
	UpdatedAt time.Time
}

// Check returns an error if the reference is not valid. The error never
// has the key.
func (r HelperRef) Check() error {
	if err := checkKey(r.Scope, r.Name); err != nil {
		return err
	}
	if r.Scope == ScopeSystem {
		return fmt.Errorf("a secret of the scope %s cannot use a credential helper", ScopeSystem)
	}
	if !credhelper.ValidName(r.Helper) {
		return fmt.Errorf("invalid credential helper name %q: use 1 to %d lower case letters, digits or '-', and start with a letter or a digit", truncate(r.Helper), credhelper.MaxNameLen)
	}
	if !credhelper.ValidKey(r.Key) {
		return fmt.Errorf("invalid credential helper key: use 1 to %d printable characters", credhelper.MaxKeyLen)
	}
	if r.CacheTTL != 0 && (r.CacheTTL < credhelper.MinCacheTTL || r.CacheTTL > credhelper.MaxCacheTTL) {
		return fmt.Errorf("the cache time of a helper secret must be 0 or from %s to %s, not %s", credhelper.MinCacheTTL, credhelper.MaxCacheTTL, r.CacheTTL)
	}
	return nil
}

// Limits of the reference file.
const (
	// MaxHelperRefs is the largest number of helper secrets.
	MaxHelperRefs = 1024
	// maxHelperRefsFile is the largest size of the reference file.
	maxHelperRefsFile = 8 << 20
	// helperRefsVersion is the format version of the reference file.
	helperRefsVersion = 1
)

// helperRefsFile is the JSON form of the reference file.
type helperRefsFile struct {
	Version int             `json:"version"`
	Refs    []helperRefJSON `json:"refs"`
}

type helperRefJSON struct {
	Scope        string    `json:"scope"`
	Name         string    `json:"name"`
	Helper       string    `json:"helper"`
	Key          string    `json:"key"`
	CacheSeconds int64     `json:"cache_seconds,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// HelperRefs is the list of helper secrets. With an empty path, it stays
// in memory. It is safe for concurrent use.
type HelperRefs struct {
	path string

	mu   sync.Mutex
	refs map[key]HelperRef
}

// NewHelperRefs returns an empty list in memory, for tests.
func NewHelperRefs() *HelperRefs { return &HelperRefs{refs: map[key]HelperRef{}} }

// LoadHelperRefs reads the reference file at path
// (paths.Paths.SecretHelpersFile). A missing file gives an empty list. A
// reference that is not valid is skipped. The error never has a key.
func LoadHelperRefs(path string) (*HelperRefs, error) {
	x := &HelperRefs{path: path, refs: map[key]HelperRef{}}
	if path == "" {
		return x, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return x, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the credential helper references: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxHelperRefsFile+1))
	if err != nil {
		return nil, fmt.Errorf("read the credential helper references: %w", err)
	}
	refs, err := parseHelperRefs(b)
	if err != nil {
		return nil, fmt.Errorf("read the credential helper references %s: %w", path, err)
	}
	x.refs = refs
	return x, nil
}

// parseHelperRefs reads the reference file. It skips each reference that
// is not valid. The error never has a part of data.
func parseHelperRefs(data []byte) (map[key]HelperRef, error) {
	if len(data) > maxHelperRefsFile {
		return nil, fmt.Errorf("the file is larger than %d bytes", maxHelperRefsFile)
	}
	var f helperRefsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, jsonError(err)
	}
	if f.Version != helperRefsVersion {
		return nil, fmt.Errorf("unknown version %d", f.Version)
	}
	if len(f.Refs) > MaxHelperRefs {
		return nil, fmt.Errorf("the file has %d references; the limit is %d", len(f.Refs), MaxHelperRefs)
	}
	refs := make(map[key]HelperRef, len(f.Refs))
	for _, j := range f.Refs {
		if j.CacheSeconds < 0 || j.CacheSeconds > int64(credhelper.MaxCacheTTL/time.Second) {
			continue
		}
		r := HelperRef{
			Scope:     j.Scope,
			Name:      j.Name,
			Helper:    j.Helper,
			Key:       j.Key,
			CacheTTL:  time.Duration(j.CacheSeconds) * time.Second,
			UpdatedAt: j.UpdatedAt,
		}
		if r.Check() != nil {
			continue
		}
		refs[key{r.Scope, r.Name}] = r
	}
	return refs, nil
}

// encodeHelperRefs returns the reference file of refs.
func encodeHelperRefs(refs map[key]HelperRef) ([]byte, error) {
	f := helperRefsFile{Version: helperRefsVersion, Refs: make([]helperRefJSON, 0, len(refs))}
	for _, r := range sortedRefs(refs) {
		f.Refs = append(f.Refs, helperRefJSON{
			Scope:        r.Scope,
			Name:         r.Name,
			Helper:       r.Helper,
			Key:          r.Key,
			CacheSeconds: int64(r.CacheTTL / time.Second),
			UpdatedAt:    r.UpdatedAt,
		})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// sortedRefs returns the references sorted by scope and name.
func sortedRefs(refs map[key]HelperRef) []HelperRef {
	out := make([]HelperRef, 0, len(refs))
	for _, r := range refs {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b HelperRef) int {
		if c := strings.Compare(a.Scope, b.Scope); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// Get returns the reference of a secret.
func (x *HelperRefs) Get(scope, name string) (HelperRef, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	r, ok := x.refs[key{scope, name}]
	return r, ok
}

// List returns all references, sorted by scope and name.
func (x *HelperRefs) List() []HelperRef {
	x.mu.Lock()
	defer x.mu.Unlock()
	return sortedRefs(x.refs)
}

// Put adds or replaces a reference and writes the file. On error, the
// list does not change.
func (x *HelperRefs) Put(r HelperRef) error {
	if err := r.Check(); err != nil {
		return err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	k := key{r.Scope, r.Name}
	old, had := x.refs[k]
	if !had && len(x.refs) >= MaxHelperRefs {
		return fmt.Errorf("there are %d helper secrets; the limit is %d", len(x.refs), MaxHelperRefs)
	}
	x.refs[k] = r
	if err := x.saveLocked(); err != nil {
		if had {
			x.refs[k] = old
		} else {
			delete(x.refs, k)
		}
		return err
	}
	return nil
}

// Remove removes a reference and writes the file. It tells if the
// reference was there. On error, the list does not change.
func (x *HelperRefs) Remove(scope, name string) (bool, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	k := key{scope, name}
	old, had := x.refs[k]
	if !had {
		return false, nil
	}
	delete(x.refs, k)
	if err := x.saveLocked(); err != nil {
		x.refs[k] = old
		return false, err
	}
	return true, nil
}

func (x *HelperRefs) saveLocked() error {
	if x.path == "" {
		return nil
	}
	b, err := encodeHelperRefs(x.refs)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(x.path, b, 0o600); err != nil {
		return fmt.Errorf("write the credential helper references: %w", err)
	}
	return nil
}

// HelperRunner runs credential helpers. *credhelper.Runner implements it.
type HelperRunner interface {
	// Get runs the verb get of a helper.
	Get(ctx context.Context, helper, key string) (credhelper.Value, error)
	// List runs the verb list of a helper.
	List(ctx context.Context, helper string) ([]credhelper.Key, error)
	// Check tells if a secret can get its value from the key of a helper.
	// It runs no program.
	Check(helper, key string) error
	// Helpers returns the helper programs that the daemon finds.
	Helpers(ctx context.Context) []credhelper.Helper
}

// HelperLister is the part of a HelperStore that the API uses. The
// server finds it with a type assertion on its secret store.
type HelperLister interface {
	// Helpers returns the helper programs that the daemon finds and may
	// use, sorted by name.
	Helpers(ctx context.Context) []credhelper.Helper
	// HelperKeys runs the verb list of a helper. Key names can tell
	// what the secrets are.
	HelperKeys(ctx context.Context, helper string) ([]credhelper.Key, error)
	// SetHelper makes a secret a helper secret, and removes the value
	// that the store has for it.
	SetHelper(ref HelperRef) (Entry, error)
	// HelperRef returns the reference of a helper secret.
	HelperRef(scope, name string) (HelperRef, bool)
}

// HelperChecker is the part of a HelperStore that gives the state of the
// helper secrets. The server finds it with a type assertion on its secret
// store.
type HelperChecker interface {
	// HelperStatus returns the result of the last call of the helper of a
	// secret. It runs no helper.
	HelperStatus(scope, name string) (HelperStatus, bool)
	// CheckHelper runs the helper of a secret one time and returns the
	// value.
	CheckHelper(scope, name string) ([]byte, error)
}

// ErrHelperNotAllowed tells that the organisation policy does not allow
// a credential helper.
var ErrHelperNotAllowed = errors.New("the organisation policy does not allow this credential helper")

// HelperError is the error of a helper secret that the store could not
// get. errors.Is(err, ErrNotFound) is true when the helper has no value
// for the key (exit code 2). The text never has the key or data of the
// helper (see credhelper.Error).
type HelperError struct {
	Scope  string
	Name   string
	Helper string
	// Err is a *credhelper.Error or ErrHelperNotAllowed.
	Err error
}

func (e *HelperError) Error() string {
	var ce *credhelper.Error
	if errors.As(e.Err, &ce) {
		return fmt.Sprintf("secret %s/%s: %v", e.Scope, e.Name, e.Err)
	}
	return fmt.Sprintf("secret %s/%s: credential helper %q: %v", e.Scope, e.Name, e.Helper, e.Err)
}

// Unwrap returns the cause.
func (e *HelperError) Unwrap() error { return e.Err }

// Is makes a helper with no value for the key count as a missing secret.
func (e *HelperError) Is(target error) bool {
	return target == ErrNotFound && errors.Is(e.Err, credhelper.ErrNotFound)
}

// ErrorHint returns the hint of the cause, for the API.
func (e *HelperError) ErrorHint() string {
	var ce *credhelper.Error
	if errors.As(e.Err, &ce) {
		return ce.Hint
	}
	if errors.Is(e.Err, ErrHelperNotAllowed) {
		return "Ask the administrator of the organisation policy to allow the helper, or use another helper."
	}
	return ""
}

// Cache and alert times of a HelperStore.
const (
	// helperErrorTTL is the time for which a HelperStore keeps the error
	// of a helper call, so that a helper that fails does not run for
	// each request.
	helperErrorTTL = 10 * time.Second
	// helperAlertEvery is the shortest time between two alerts for one
	// secret.
	helperAlertEvery = 5 * time.Minute
	// warmParallel is the largest number of helper calls of Warm at the
	// same time.
	warmParallel = 4
)

// HelperOptions configure NewHelperStore.
type HelperOptions struct {
	// Refs is the list of helper secrets. Nil means an empty list in
	// memory.
	Refs *HelperRefs
	// Runner runs the helpers. It is required.
	Runner HelperRunner
	// Accounts are the accounts of the sandboxes (see LookupScopes). Nil
	// means that no sandbox has one.
	Accounts *Accounts
	// Allowed tells if the organisation policy allows a helper. Nil
	// allows each helper.
	Allowed func(helper string) bool
	// CacheTTL returns the setting credential_helpers.cache_ttl, the
	// cache time of a reference with no cache time. 0 means no cache.
	// Nil means credhelper.DefaultCacheTTL.
	CacheTTL func() time.Duration
	// Bus gets an alert of kind events.AlertCredentialHelper when a
	// helper call fails, at most one each 5 minutes for each secret. Nil
	// means no alerts.
	Bus *events.Bus
	// Logger logs the failed helper calls. Nil means no log.
	Logger *slog.Logger
}

// HelperStore is a Store that gets the values of helper secrets from
// credential helpers. It wraps another store, which keeps the other
// secrets. So each reader of the store (the credential injection, the
// custom secrets, kit credentials, MCP authentication) gets the helper
// values with no change.
//
//   - Get of a helper secret runs the helper, with one call at a time for
//     each secret. The value stays in memory for the cache time of the
//     reference (the setting credential_helpers.cache_ttl when it has
//     none), but never after the expires_at time of the helper. The value
//     is never written to disk. An error stays for 10 seconds.
//   - Set writes a value, and removes the reference of the secret.
//   - Delete removes the reference and the value.
//   - List adds the helper secrets, with Entry.Helper.
//   - SetHelper makes a secret a helper secret (HelperLister).
//
// A failed helper call is logged and gives an alert of kind
// events.AlertCredentialHelper. The log and the alert have the helper,
// the scope, the name and the exit code. They never have the key, the
// value or stdout.
type HelperStore struct {
	base     Store
	refs     *HelperRefs
	run      HelperRunner
	accounts *Accounts
	allowed  func(string) bool
	cacheTTL func() time.Duration
	bus      *events.Bus
	log      *slog.Logger
	now      func() time.Time

	// wmu serialises Set, Delete and SetHelper, so that the reference
	// and the value of the base store agree.
	wmu sync.Mutex

	mu sync.Mutex
	// gen changes on each write. A helper call that started before a
	// write does not put its result in the cache.
	gen     uint64
	cache   map[key]helperCached
	calls   map[key]*helperCall
	alerted map[key]time.Time
	// last is the result of the last helper call of each secret.
	last map[key]helperResult
}

// helperResult is the result of a helper call. helper and key are those of
// the reference.
type helperResult struct {
	helper, key string
	HelperStatus
}

// HelperStatus is the result of the last call of the helper of a secret.
type HelperStatus struct {
	// Time is the time of the result.
	Time time.Time
	// Err is a *HelperError, or nil when the helper gave the value.
	Err error
}

// helperCached is a value or an error in the cache, until the time
// until. helper and key are those of the reference that gave it.
type helperCached struct {
	helper, key string
	value       []byte
	err         error
	until       time.Time
}

// helperCall is a helper call that runs for the helper and the key of a
// reference. Other Get calls for the same reference wait for it.
type helperCall struct {
	helper, key string
	done        chan struct{}
	gen         uint64
	value       []byte
	err         error
}

// sameRef tells if two references give the same value from the same
// helper call.
func sameRef(a, b HelperRef) bool {
	return a.Helper == b.Helper && a.Key == b.Key && a.CacheTTL == b.CacheTTL
}

var (
	_ Store         = (*HelperStore)(nil)
	_ HelperLister  = (*HelperStore)(nil)
	_ HelperChecker = (*HelperStore)(nil)
	_ AccountStore  = (*HelperStore)(nil)
)

// NewHelperStore returns a store that wraps base. It panics with no
// Runner.
func NewHelperStore(base Store, o HelperOptions) *HelperStore {
	if o.Runner == nil {
		panic("secrets: NewHelperStore needs a Runner")
	}
	refs := o.Refs
	if refs == nil {
		refs = NewHelperRefs()
	}
	ttl := o.CacheTTL
	if ttl == nil {
		ttl = func() time.Duration { return credhelper.DefaultCacheTTL }
	}
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &HelperStore{
		base:     base,
		refs:     refs,
		run:      o.Runner,
		accounts: o.Accounts,
		allowed:  o.Allowed,
		cacheTTL: ttl,
		bus:      o.Bus,
		log:      log,
		now:      time.Now,
		cache:    map[key]helperCached{},
		calls:    map[key]*helperCall{},
		alerted:  map[key]time.Time{},
		last:     map[key]helperResult{},
	}
}

// Backend returns the backend of the wrapped store.
func (s *HelperStore) Backend() string { return s.base.Backend() }

// Account returns the account of the sandbox for a service, or "".
func (s *HelperStore) Account(sandbox, service string) string {
	return s.accounts.Get(sandbox, service)
}

// helperAllowed tells if the organisation policy allows a helper.
func (s *HelperStore) helperAllowed(helper string) bool {
	return s.allowed == nil || s.allowed(helper)
}

// Get returns the value of a secret: from its helper for a helper secret,
// else from the wrapped store.
func (s *HelperStore) Get(scope, name string) ([]byte, error) {
	if err := checkKey(scope, name); err != nil {
		return nil, err
	}
	ref, ok := s.refs.Get(scope, name)
	if !ok {
		return s.base.Get(scope, name)
	}
	return s.getHelper(ref)
}

// getHelper returns the value of a helper secret from the cache or from
// the helper.
func (s *HelperStore) getHelper(ref HelperRef) ([]byte, error) {
	if !s.helperAllowed(ref.Helper) {
		err := &HelperError{Scope: ref.Scope, Name: ref.Name, Helper: ref.Helper, Err: ErrHelperNotAllowed}
		s.report(ref, err)
		return nil, err
	}
	k := key{ref.Scope, ref.Name}
	s.mu.Lock()
	if c, ok := s.cache[k]; ok {
		// An entry of an older reference can stay until the write that
		// changed the reference calls forget.
		if c.helper == ref.Helper && c.key == ref.Key && s.now().Before(c.until) {
			s.mu.Unlock()
			if c.err != nil {
				return nil, c.err
			}
			return slices.Clone(c.value), nil
		}
		clear(c.value)
		delete(s.cache, k)
	}
	// A write changes the reference and then calls forget, which changes
	// s.gen under s.mu. Read the reference again under s.mu. When it is
	// the same, a write after this point changes s.gen, and the result of
	// a call that starts now does not go in the cache. When it changed, a
	// write is in progress or done: read the secret again.
	if cur, ok := s.refs.Get(ref.Scope, ref.Name); !ok || !sameRef(cur, ref) {
		s.mu.Unlock()
		return s.Get(ref.Scope, ref.Name)
	}
	if call, ok := s.calls[k]; ok && call.gen == s.gen && call.helper == ref.Helper && call.key == ref.Key {
		s.mu.Unlock()
		<-call.done
		if call.err != nil {
			return nil, call.err
		}
		return slices.Clone(call.value), nil
	}
	call := &helperCall{helper: ref.Helper, key: ref.Key, done: make(chan struct{}), gen: s.gen}
	s.calls[k] = call
	s.mu.Unlock()

	v, err := s.run.Get(context.Background(), ref.Helper, ref.Key)
	if err != nil {
		call.err = &HelperError{Scope: ref.Scope, Name: ref.Name, Helper: ref.Helper, Err: err}
	} else {
		call.value = v.Data
	}

	s.mu.Lock()
	if s.calls[k] == call {
		delete(s.calls, k)
	}
	now := s.now()
	if cur, ok := s.refs.Get(ref.Scope, ref.Name); ok && sameRef(cur, ref) {
		s.last[k] = helperResult{helper: ref.Helper, key: ref.Key, HelperStatus: HelperStatus{Time: now, Err: call.err}}
	}
	if call.gen == s.gen {
		if call.err != nil {
			s.cache[k] = helperCached{helper: ref.Helper, key: ref.Key, err: call.err, until: now.Add(helperErrorTTL)}
		} else if ttl := s.valueTTL(ref, v, now); ttl > 0 {
			s.cache[k] = helperCached{helper: ref.Helper, key: ref.Key, value: slices.Clone(call.value), until: now.Add(ttl)}
		}
	}
	if call.err == nil {
		delete(s.alerted, k)
	}
	s.mu.Unlock()
	close(call.done)

	if call.err != nil {
		s.report(ref, call.err)
		return nil, call.err
	}
	return slices.Clone(call.value), nil
}

// valueTTL returns the cache time of a helper value: the cache time of
// the reference, else the setting, and never after the expires_at time.
func (s *HelperStore) valueTTL(ref HelperRef, v credhelper.Value, now time.Time) time.Duration {
	ttl := ref.CacheTTL
	if ttl == 0 {
		ttl = s.cacheTTL()
	}
	if !v.ExpiresAt.IsZero() {
		ttl = min(ttl, v.ExpiresAt.Sub(now))
	}
	return ttl
}

// report logs a failed helper call and sends an alert, at most one each
// helperAlertEvery for each secret. The error cache limits the log of a
// failed call to one each helperErrorTTL. A helper that the organisation
// policy does not allow does not run and has no cache entry, so its log
// comes only with the alert: each request of a sandbox can get the
// secret.
func (s *HelperStore) report(ref HelperRef, err error) {
	k := key{ref.Scope, ref.Name}
	now := s.now()
	s.mu.Lock()
	last, ok := s.alerted[k]
	send := !ok || now.Sub(last) >= helperAlertEvery
	if send {
		s.alerted[k] = now
	}
	s.mu.Unlock()
	if !send && errors.Is(err, ErrHelperNotAllowed) {
		return
	}

	attrs := []any{"helper", ref.Helper, "scope", ref.Scope, "name", ref.Name, "err", err}
	details := map[string]string{"helper": ref.Helper, "scope": ref.Scope, "name": ref.Name}
	var ce *credhelper.Error
	if errors.As(err, &ce) {
		if ce.Code > 0 {
			attrs = append(attrs, "exit_code", ce.Code)
			details["exit_code"] = strconv.Itoa(ce.Code)
		}
		if ce.Detail != "" {
			attrs = append(attrs, "detail", ce.Detail)
		}
		if ce.Stderr != "" {
			attrs = append(attrs, "stderr", ce.Stderr)
		}
	}
	s.log.Warn("credential helper: the daemon could not get a secret", attrs...)
	if !send || s.bus == nil {
		return
	}
	msg := fmt.Sprintf("Sandpit could not get the %v.", err)
	var he *HelperError
	if errors.As(err, &he) {
		if h := he.ErrorHint(); h != "" {
			msg += " " + h
		}
	}
	s.bus.Alert(ScopeSandbox(ref.Scope), events.Alert{Kind: events.AlertCredentialHelper, Message: msg, Details: details})
}

// forget drops the cache entry of a secret, and stops the helper calls
// that run from filling the cache.
func (s *HelperStore) forget(k key) {
	s.mu.Lock()
	s.gen++
	if c, ok := s.cache[k]; ok {
		clear(c.value)
		delete(s.cache, k)
	}
	delete(s.alerted, k)
	delete(s.last, k)
	s.mu.Unlock()
}

// HelperStatus returns the result of the last call of the helper of a
// secret. ok is false when the secret has no helper, or when the helper did
// not run since the daemon started or the reference changed. A helper that
// the organisation policy does not allow has a status with
// ErrHelperNotAllowed. HelperStatus runs no helper.
func (s *HelperStore) HelperStatus(scope, name string) (HelperStatus, bool) {
	ref, ok := s.refs.Get(scope, name)
	if !ok {
		return HelperStatus{}, false
	}
	if !s.helperAllowed(ref.Helper) {
		return HelperStatus{Time: s.now(), Err: &HelperError{Scope: scope, Name: name, Helper: ref.Helper, Err: ErrHelperNotAllowed}}, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.last[key{scope, name}]
	if !ok || r.helper != ref.Helper || r.key != ref.Key {
		return HelperStatus{}, false
	}
	return r.HelperStatus, true
}

// CheckHelper runs the helper of a secret one time, also when the cache has
// a value or an error, and returns the value. The caller tells the user
// about an error, so CheckHelper sends no alert.
func (s *HelperStore) CheckHelper(scope, name string) ([]byte, error) {
	ref, ok := s.refs.Get(scope, name)
	if !ok {
		return nil, ErrNotFound
	}
	k := key{scope, name}
	s.forget(k)
	s.mu.Lock()
	s.alerted[k] = s.now()
	s.mu.Unlock()
	return s.getHelper(ref)
}

// Set writes a value to the wrapped store and removes the reference of
// the secret, so that the secret uses the value.
func (s *HelperStore) Set(scope, name string, value []byte) error {
	if err := checkKey(scope, name); err != nil {
		return err
	}
	k := key{scope, name}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := s.base.Set(scope, name, value); err != nil {
		return err
	}
	_, err := s.refs.Remove(scope, name)
	s.forget(k)
	if err != nil {
		return fmt.Errorf("secret %s is stored, but the removal of its credential helper reference failed: %w", k, err)
	}
	return nil
}

// Delete removes the reference and the value of a secret. It returns
// ErrNotFound when the secret has neither.
func (s *HelperStore) Delete(scope, name string) error {
	if err := checkKey(scope, name); err != nil {
		return err
	}
	k := key{scope, name}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	had, err := s.refs.Remove(scope, name)
	if err != nil {
		return fmt.Errorf("delete secret %s: %w", k, err)
	}
	s.forget(k)
	err = s.base.Delete(scope, name)
	if had && errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// List returns the entries of the wrapped store and the helper secrets,
// sorted by scope and name. A helper secret has Entry.Helper.
func (s *HelperStore) List() ([]Entry, error) {
	list, err := s.base.List()
	if err != nil {
		return nil, err
	}
	refs := s.refs.List()
	isRef := make(map[key]bool, len(refs))
	out := make([]Entry, 0, len(list)+len(refs))
	for _, r := range refs {
		isRef[key{r.Scope, r.Name}] = true
		out = append(out, Entry{Scope: r.Scope, Name: r.Name, UpdatedAt: r.UpdatedAt, Helper: r.Helper})
	}
	for _, e := range list {
		if !isRef[key{e.Scope, e.Name}] && e.Scope != ScopeSystem {
			out = append(out, e)
		}
	}
	sortEntries(out)
	return out, nil
}

// SetHelper makes a secret a helper secret. The organisation policy must
// allow the helper, and the daemon must find its program or, for the helper
// credhelper.ExecName, a command with the key. SetHelper then
// removes the value that the wrapped store has for the secret, so that
// no old copy of the value stays. The error never has the key.
func (s *HelperStore) SetHelper(ref HelperRef) (Entry, error) {
	if err := ref.Check(); err != nil {
		return Entry{}, err
	}
	if !s.helperAllowed(ref.Helper) {
		return Entry{}, &HelperError{Scope: ref.Scope, Name: ref.Name, Helper: ref.Helper, Err: ErrHelperNotAllowed}
	}
	if err := s.run.Check(ref.Helper, ref.Key); err != nil {
		return Entry{}, err
	}
	k := key{ref.Scope, ref.Name}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	ref.UpdatedAt = s.now().UTC().Truncate(time.Microsecond) // As store.changeTime.
	if err := s.refs.Put(ref); err != nil {
		return Entry{}, err
	}
	s.forget(k)
	if err := s.base.Delete(ref.Scope, ref.Name); err != nil && !errors.Is(err, ErrNotFound) {
		return Entry{}, fmt.Errorf("secret %s now uses the credential helper, but the removal of its old value failed: %w", k, err)
	}
	return Entry{Scope: ref.Scope, Name: ref.Name, UpdatedAt: ref.UpdatedAt, Helper: ref.Helper}, nil
}

// HelperRef returns the reference of a helper secret.
func (s *HelperStore) HelperRef(scope, name string) (HelperRef, bool) {
	return s.refs.Get(scope, name)
}

// Helpers returns the helper programs that the daemon finds and that the
// organisation policy allows, sorted by name.
func (s *HelperStore) Helpers(ctx context.Context) []credhelper.Helper {
	return slices.DeleteFunc(s.run.Helpers(ctx), func(h credhelper.Helper) bool { return !s.helperAllowed(h.Name) })
}

// HelperKeys runs the verb list of a helper that the organisation policy
// allows.
func (s *HelperStore) HelperKeys(ctx context.Context, helper string) ([]credhelper.Key, error) {
	if !credhelper.ValidName(helper) {
		return nil, fmt.Errorf("invalid credential helper name %q: use 1 to %d lower case letters, digits or '-', and start with a letter or a digit", truncate(helper), credhelper.MaxNameLen)
	}
	if !s.helperAllowed(helper) {
		return nil, fmt.Errorf("credential helper %q: %w", helper, ErrHelperNotAllowed)
	}
	return s.run.List(ctx, helper)
}

// Warm gets the values of the helper secrets of the scopes, so that they
// are in the cache, for example before a sandbox starts. It runs at most
// 4 helpers at the same time, and returns when all calls end. It reports
// errors as Get does.
func (s *HelperStore) Warm(scopes ...string) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, warmParallel)
	for _, r := range s.refs.List() {
		if !slices.Contains(scopes, r.Scope) {
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			_, _ = s.getHelper(r)
		})
	}
	wg.Wait()
}
