package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// testKey is the helper key of the tests. It must never be in a log, an
// event or an error.
const testKey = "op://Private/ZQXJ-item/token"

// fakeRunner is a HelperRunner in memory.
type fakeRunner struct {
	mu    sync.Mutex
	calls int
	keys  []string
	// get gives the result of a Get. Nil gives "value-of-<key>".
	get func(helper, key string) (credhelper.Value, error)
	// block, when it is not nil, makes Get wait until it is closed.
	// started gets a value when a Get starts to wait.
	block   chan struct{}
	started chan struct{}
	helpers []credhelper.Helper
	list    []credhelper.Key
	findErr error
}

func (f *fakeRunner) Get(_ context.Context, helper, key string) (credhelper.Value, error) {
	f.mu.Lock()
	f.calls++
	f.keys = append(f.keys, key)
	get, block, started := f.get, f.block, f.started
	f.mu.Unlock()
	if block != nil {
		if started != nil {
			started <- struct{}{}
		}
		<-block
	}
	if get != nil {
		return get(helper, key)
	}
	return credhelper.Value{Data: []byte("value-of-" + key)}, nil
}

func (f *fakeRunner) List(context.Context, string) ([]credhelper.Key, error) { return f.list, nil }

func (f *fakeRunner) Check(string, string) error {
	return f.findErr
}

func (f *fakeRunner) Helpers(context.Context) []credhelper.Helper { return slices.Clone(f.helpers) }

func (f *fakeRunner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// testClock is a clock that the tests move.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// newTestHelperStore returns a HelperStore on a memory store, with a test
// clock, a bus and a log buffer.
func newTestHelperStore(t *testing.T, run *fakeRunner, o HelperOptions) (*HelperStore, *testClock, *events.Bus, *bytes.Buffer) {
	t.Helper()
	bus := events.NewBus(100)
	var logBuf bytes.Buffer
	var logMu sync.Mutex
	o.Runner = run
	o.Bus = bus
	o.Logger = slog.New(slog.NewJSONHandler(&lockedWriter{w: &logBuf, mu: &logMu}, nil))
	s := NewHelperStore(NewMemory(), o)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s.now = clock.now
	return s, clock, bus, &logBuf
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// A secret can use the helper exec, which has no program: the daemon runs a
// command of the settings.
func TestSetHelperExec(t *testing.T) {
	prog := filepath.Join(t.TempDir(), "get-token")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\necho made-up-token\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := credhelper.Config{Timeout: 30 * time.Second, Commands: map[string][]string{"ci-token": {prog}}}
	s := NewHelperStore(NewMemory(), HelperOptions{Runner: credhelper.NewRunner(credhelper.Options{Config: func() credhelper.Config { return c }})})
	ref := HelperRef{Scope: ScopeGlobal, Name: "github", Helper: credhelper.ExecName, Key: "ci-token"}
	if e, err := s.SetHelper(ref); err != nil || e.Helper != credhelper.ExecName {
		t.Fatalf("link a secret to a command: %+v, %v", e, err)
	}
	if runtime.GOOS != "windows" { // The command is a shell script.
		if v, err := s.Get(ScopeGlobal, "github"); err != nil || string(v) != "made-up-token" {
			t.Errorf("value %q, %v", v, err)
		}
	}
	ref.Key = "typo"
	if _, err := s.SetHelper(ref); !errors.Is(err, credhelper.ErrNotFound) {
		t.Errorf("a key with no command: %v", err)
	}
	if ref, _ := s.HelperRef(ScopeGlobal, "github"); ref.Key != "ci-token" {
		t.Errorf("a wrong key replaced the link: %+v", ref)
	}
}

func setHelper(t *testing.T, s *HelperStore, scope, name, key string, ttl time.Duration) {
	t.Helper()
	if _, err := s.SetHelper(HelperRef{Scope: scope, Name: name, Helper: "vault", Key: key, CacheTTL: ttl}); err != nil {
		t.Fatal(err)
	}
}

func mustGet(t *testing.T, s Store, scope, name, want string) {
	t.Helper()
	v, err := s.Get(scope, name)
	if err != nil || string(v) != want {
		t.Fatalf("Get(%s, %s) = %q, %v; want %q", scope, name, v, err, want)
	}
}

func TestHelperStoreCache(t *testing.T) {
	run := &fakeRunner{}
	s, clock, _, _ := newTestHelperStore(t, run, HelperOptions{})
	setHelper(t, s, ScopeGlobal, "anthropic", testKey, 0)

	mustGet(t, s, ScopeGlobal, "anthropic", "value-of-"+testKey)
	mustGet(t, s, ScopeGlobal, "anthropic", "value-of-"+testKey)
	if run.count() != 1 {
		t.Fatalf("calls = %d, want 1 (the cache)", run.count())
	}
	// The default cache time is 5 minutes.
	clock.add(5*time.Minute - time.Second)
	mustGet(t, s, ScopeGlobal, "anthropic", "value-of-"+testKey)
	if run.count() != 1 {
		t.Fatalf("calls = %d, want 1", run.count())
	}
	clock.add(2 * time.Second)
	mustGet(t, s, ScopeGlobal, "anthropic", "value-of-"+testKey)
	if run.count() != 2 {
		t.Fatalf("calls = %d, want 2 (the cache expired)", run.count())
	}
	// A value that the caller changes does not change the cache.
	v, _ := s.Get(ScopeGlobal, "anthropic")
	v[0] = 'X'
	mustGet(t, s, ScopeGlobal, "anthropic", "value-of-"+testKey)
}

func TestHelperStoreCacheTimes(t *testing.T) {
	t.Run("no cache", func(t *testing.T) {
		run := &fakeRunner{}
		s, _, _, _ := newTestHelperStore(t, run, HelperOptions{CacheTTL: func() time.Duration { return 0 }})
		setHelper(t, s, ScopeGlobal, "a", testKey, 0)
		mustGet(t, s, ScopeGlobal, "a", "value-of-"+testKey)
		mustGet(t, s, ScopeGlobal, "a", "value-of-"+testKey)
		if run.count() != 2 {
			t.Fatalf("calls = %d, want 2", run.count())
		}
	})
	t.Run("time of the reference", func(t *testing.T) {
		run := &fakeRunner{}
		s, clock, _, _ := newTestHelperStore(t, run, HelperOptions{CacheTTL: func() time.Duration { return time.Hour }})
		setHelper(t, s, ScopeGlobal, "a", testKey, 30*time.Second)
		mustGet(t, s, ScopeGlobal, "a", "value-of-"+testKey)
		clock.add(29 * time.Second)
		mustGet(t, s, ScopeGlobal, "a", "value-of-"+testKey)
		clock.add(2 * time.Second)
		mustGet(t, s, ScopeGlobal, "a", "value-of-"+testKey)
		if run.count() != 2 {
			t.Fatalf("calls = %d, want 2", run.count())
		}
	})
	t.Run("expires_at", func(t *testing.T) {
		var clock *testClock
		run := &fakeRunner{}
		run.get = func(_, _ string) (credhelper.Value, error) {
			return credhelper.Value{Data: []byte("short"), ExpiresAt: clock.now().Add(20 * time.Second)}, nil
		}
		var s *HelperStore
		s, clock, _, _ = newTestHelperStore(t, run, HelperOptions{})
		setHelper(t, s, ScopeGlobal, "a", testKey, 0)
		mustGet(t, s, ScopeGlobal, "a", "short")
		clock.add(19 * time.Second)
		mustGet(t, s, ScopeGlobal, "a", "short")
		clock.add(2 * time.Second)
		mustGet(t, s, ScopeGlobal, "a", "short")
		if run.count() != 2 {
			t.Fatalf("calls = %d, want 2", run.count())
		}
	})
	t.Run("expired value", func(t *testing.T) {
		var clock *testClock
		run := &fakeRunner{}
		run.get = func(_, _ string) (credhelper.Value, error) {
			return credhelper.Value{Data: []byte("old"), ExpiresAt: clock.now().Add(-time.Second)}, nil
		}
		var s *HelperStore
		s, clock, _, _ = newTestHelperStore(t, run, HelperOptions{})
		setHelper(t, s, ScopeGlobal, "a", testKey, 0)
		mustGet(t, s, ScopeGlobal, "a", "old")
		mustGet(t, s, ScopeGlobal, "a", "old")
		if run.count() != 2 {
			t.Fatalf("calls = %d, want 2 (no cache)", run.count())
		}
	})
}

func TestHelperStoreOneCallAtATime(t *testing.T) {
	run := &fakeRunner{block: make(chan struct{}), started: make(chan struct{}, 1)}
	s, _, _, _ := newTestHelperStore(t, run, HelperOptions{})
	setHelper(t, s, ScopeGlobal, "a", testKey, 0)
	const n = 10
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			v, err := s.Get(ScopeGlobal, "a")
			if err == nil && string(v) != "value-of-"+testKey {
				err = fmt.Errorf("value %q", v)
			}
			errs <- err
		})
	}
	<-run.started
	// One call runs the helper, and the others wait for its result.
	waittest.Blocked(t, n, "secrets.(*HelperStore).Get")
	close(run.block)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if run.count() != 1 {
		t.Errorf("calls = %d, want 1", run.count())
	}
}

// history returns the events that the bus has.
func history(bus *events.Bus) []events.Event {
	// A sequence number that the bus did not give replays the whole
	// history.
	ch, stop := bus.Subscribe(events.Filter{AfterSeq: 1})
	defer stop()
	var out []events.Event
	for {
		select {
		case e := <-ch:
			out = append(out, e)
		default:
			return out
		}
	}
}

// alerts returns the alerts that the bus has.
func alerts(bus *events.Bus) []events.Alert {
	var out []events.Alert
	for _, e := range history(bus) {
		if e.Type == events.TypeAlert {
			out = append(out, e.Data.(events.Alert))
		}
	}
	return out
}

func TestHelperStoreErrors(t *testing.T) {
	helperErr := &credhelper.Error{Helper: "vault", Verb: credhelper.VerbGet, Code: 3, Err: credhelper.ErrNeedsLogin,
		Stderr: "vault is sealed", Hint: "Log in to the helper."}
	fail := true
	run := &fakeRunner{}
	run.get = func(_, key string) (credhelper.Value, error) {
		if fail {
			return credhelper.Value{}, helperErr
		}
		return credhelper.Value{Data: []byte("ok")}, nil
	}
	s, clock, bus, logBuf := newTestHelperStore(t, run, HelperOptions{})
	setHelper(t, s, "box1", "anthropic", testKey, 0)

	_, err := s.Get("box1", "anthropic")
	if !errors.Is(err, credhelper.ErrNeedsLogin) || errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	var he *HelperError
	if !errors.As(err, &he) || he.Helper != "vault" || he.Scope != "box1" || he.ErrorHint() != "Log in to the helper." {
		t.Fatalf("err = %#v", err)
	}
	if want := `secret box1/anthropic: credential helper "vault": the helper needs a login or is locked (exit code 3)`; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
	// The error stays for 10 seconds.
	clock.add(9 * time.Second)
	if _, err := s.Get("box1", "anthropic"); !errors.Is(err, credhelper.ErrNeedsLogin) || run.count() != 1 {
		t.Fatalf("err = %v, calls = %d", err, run.count())
	}
	clock.add(2 * time.Second)
	if _, err := s.Get("box1", "anthropic"); err == nil || run.count() != 2 {
		t.Fatalf("err = %v, calls = %d", err, run.count())
	}
	// One alert for the two failed calls.
	got := alerts(bus)
	if len(got) != 1 {
		t.Fatalf("alerts = %#v, want 1", got)
	}
	a := got[0]
	if a.Kind != events.AlertCredentialHelper || a.Details["helper"] != "vault" || a.Details["scope"] != "box1" ||
		a.Details["name"] != "anthropic" || a.Details["exit_code"] != "3" {
		t.Errorf("alert = %#v", a)
	}
	if !strings.Contains(a.Message, "Log in to the helper.") || !strings.Contains(a.Message, "secret box1/anthropic") {
		t.Errorf("alert message = %q", a.Message)
	}
	// After 5 minutes, a new failure gives a new alert.
	clock.add(5 * time.Minute)
	_, _ = s.Get("box1", "anthropic")
	if got := alerts(bus); len(got) != 2 {
		t.Errorf("alerts = %d, want 2", len(got))
	}
	// A call that works resets the alerts.
	fail = false
	clock.add(11 * time.Second)
	mustGet(t, s, "box1", "anthropic", "ok")
	fail = true
	clock.add(6 * time.Minute)
	_, _ = s.Get("box1", "anthropic")
	if got := alerts(bus); len(got) != 3 {
		t.Errorf("alerts = %d, want 3", len(got))
	}

	logs := logBuf.String()
	if !strings.Contains(logs, `"exit_code":3`) || !strings.Contains(logs, `"stderr":"vault is sealed"`) {
		t.Errorf("log = %s", logs)
	}
	for _, e := range history(bus) {
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), "ZQXJ") {
			t.Errorf("event %s has the key", b)
		}
	}
	if strings.Contains(logs, "ZQXJ") {
		t.Errorf("log has the key: %s", logs)
	}
}

func TestHelperStoreNotFound(t *testing.T) {
	run := &fakeRunner{}
	run.get = func(_, _ string) (credhelper.Value, error) {
		return credhelper.Value{}, &credhelper.Error{Helper: "vault", Code: 2, Err: credhelper.ErrNotFound}
	}
	s, _, _, _ := newTestHelperStore(t, run, HelperOptions{})
	setHelper(t, s, ScopeGlobal, "a", testKey, 0)
	_, err := s.Get(ScopeGlobal, "a")
	if !errors.Is(err, ErrNotFound) || !errors.Is(err, credhelper.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if strings.Contains(err.Error(), "ZQXJ") {
		t.Errorf("err = %q has the key", err)
	}
}

func TestHelperStoreNotAllowed(t *testing.T) {
	run := &fakeRunner{helpers: []credhelper.Helper{{Name: "aws"}, {Name: "vault"}}}
	allowed := map[string]bool{"aws": true, "vault": true}
	var mu sync.Mutex
	s, _, bus, logBuf := newTestHelperStore(t, run, HelperOptions{Allowed: func(h string) bool {
		mu.Lock()
		defer mu.Unlock()
		return allowed[h]
	}})
	setHelper(t, s, ScopeGlobal, "a", testKey, 0)
	mustGet(t, s, ScopeGlobal, "a", "value-of-"+testKey)

	// The organisation policy changes: vault is not allowed any more,
	// also for a value in the cache.
	mu.Lock()
	allowed["vault"] = false
	mu.Unlock()
	_, err := s.Get(ScopeGlobal, "a")
	if !errors.Is(err, ErrHelperNotAllowed) || run.count() != 1 {
		t.Fatalf("err = %v, calls = %d", err, run.count())
	}
	// Each request of a sandbox can get the secret: the log and the alert
	// come once for each 5 minutes.
	for range 5 {
		if _, err := s.Get(ScopeGlobal, "a"); !errors.Is(err, ErrHelperNotAllowed) {
			t.Fatalf("err = %v", err)
		}
	}
	if len(alerts(bus)) != 1 {
		t.Error("no alert, or more than one")
	}
	if n := strings.Count(logBuf.String(), "could not get a secret"); n != 1 {
		t.Errorf("%d log lines, want 1", n)
	}
	if _, err := s.SetHelper(HelperRef{Scope: ScopeGlobal, Name: "b", Helper: "vault", Key: "k"}); !errors.Is(err, ErrHelperNotAllowed) {
		t.Errorf("SetHelper err = %v", err)
	}
	if _, err := s.HelperKeys(context.Background(), "vault"); !errors.Is(err, ErrHelperNotAllowed) {
		t.Errorf("HelperKeys err = %v", err)
	}
	if got := s.Helpers(context.Background()); len(got) != 1 || got[0].Name != "aws" {
		t.Errorf("Helpers = %#v", got)
	}
}

func TestHelperStoreWrites(t *testing.T) {
	run := &fakeRunner{list: []credhelper.Key{{Key: "k1"}}}
	s, _, _, _ := newTestHelperStore(t, run, HelperOptions{})
	base := s.base
	if err := base.Set(ScopeGlobal, "a", []byte("stored")); err != nil {
		t.Fatal(err)
	}
	if err := base.Set(ScopeGlobal, "plain", []byte("p")); err != nil {
		t.Fatal(err)
	}

	// SetHelper removes the value of the store.
	e, err := s.SetHelper(HelperRef{Scope: ScopeGlobal, Name: "a", Helper: "vault", Key: testKey})
	if err != nil || e.Helper != "vault" || e.Scope != ScopeGlobal || e.Name != "a" || e.UpdatedAt.IsZero() {
		t.Fatalf("SetHelper = %#v, %v", e, err)
	}
	if _, err := base.Get(ScopeGlobal, "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the old value stays: %v", err)
	}
	mustGet(t, s, ScopeGlobal, "a", "value-of-"+testKey)
	if r, ok := s.HelperRef(ScopeGlobal, "a"); !ok || r.Key != testKey {
		t.Errorf("HelperRef = %#v, %v", r, ok)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "a" || list[0].Helper != "vault" || list[1].Name != "plain" || list[1].Helper != "" {
		t.Errorf("List = %#v", list)
	}
	if keys, err := s.HelperKeys(context.Background(), "vault"); err != nil || len(keys) != 1 {
		t.Errorf("HelperKeys = %v, %v", keys, err)
	}

	// Set gives the secret a value again and removes the reference.
	if err := s.Set(ScopeGlobal, "a", []byte("manual")); err != nil {
		t.Fatal(err)
	}
	mustGet(t, s, ScopeGlobal, "a", "manual")
	if _, ok := s.HelperRef(ScopeGlobal, "a"); ok {
		t.Error("the reference stays after Set")
	}

	// Delete removes the reference and the value.
	setHelper(t, s, ScopeGlobal, "a", testKey, 0)
	if err := s.Delete(ScopeGlobal, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ScopeGlobal, "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete: %v", err)
	}
	if err := s.Delete(ScopeGlobal, "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete: %v", err)
	}
	if err := s.Delete(ScopeGlobal, "plain"); err != nil {
		t.Errorf("Delete of a plain secret: %v", err)
	}
	if s.Backend() != BackendMemory {
		t.Errorf("Backend = %q", s.Backend())
	}
}

func TestHelperStoreSetHelperChecks(t *testing.T) {
	run := &fakeRunner{}
	s, _, _, _ := newTestHelperStore(t, run, HelperOptions{})
	for _, ref := range []HelperRef{
		{Scope: ScopeSystem, Name: "ca", Helper: "vault", Key: "k"},
		{Scope: "bad scope", Name: "a", Helper: "vault", Key: "k"},
		{Scope: ScopeGlobal, Name: "a", Helper: "Vault", Key: "k"},
		{Scope: ScopeGlobal, Name: "a", Helper: "vault", Key: ""},
		{Scope: ScopeGlobal, Name: "a", Helper: "vault", Key: "ZQXJ\n"},
		{Scope: ScopeGlobal, Name: "a", Helper: "vault", Key: "k", CacheTTL: time.Second},
		{Scope: ScopeGlobal, Name: "a", Helper: "vault", Key: "k", CacheTTL: 25 * time.Hour},
	} {
		_, err := s.SetHelper(ref)
		if err == nil {
			t.Errorf("SetHelper(%#v) is ok", ref)
			continue
		}
		if strings.Contains(err.Error(), "ZQXJ") {
			t.Errorf("err = %q has the key", err)
		}
	}
	run.findErr = &credhelper.Error{Helper: "vault", Code: -1, Err: credhelper.ErrNoHelper}
	if _, err := s.SetHelper(HelperRef{Scope: ScopeGlobal, Name: "a", Helper: "vault", Key: "k"}); !errors.Is(err, credhelper.ErrNoHelper) {
		t.Errorf("SetHelper with no program: %v", err)
	}
	if _, ok := s.HelperRef(ScopeGlobal, "a"); ok {
		t.Error("a refused reference is in the list")
	}
	if _, err := s.HelperKeys(context.Background(), "../x"); err == nil {
		t.Error("HelperKeys with a bad name is ok")
	}
}

// TestHelperStoreWriteDuringCall checks that a call that started before
// a write does not put its old result in the cache.
func TestHelperStoreWriteDuringCall(t *testing.T) {
	run := &fakeRunner{block: make(chan struct{}), started: make(chan struct{}, 1)}
	s, _, _, _ := newTestHelperStore(t, run, HelperOptions{})
	setHelper(t, s, ScopeGlobal, "a", "old-key", 0)
	done := make(chan []byte)
	go func() {
		v, _ := s.Get(ScopeGlobal, "a")
		done <- v
	}()
	<-run.started
	setHelper(t, s, ScopeGlobal, "a", "new-key", 0)
	run.mu.Lock()
	block := run.block
	run.block = nil
	run.mu.Unlock()
	close(block)
	if v := <-done; string(v) != "value-of-old-key" {
		t.Errorf("the first Get = %q", v)
	}
	mustGet(t, s, ScopeGlobal, "a", "value-of-new-key")
	if !slices.Equal(run.keys, []string{"old-key", "new-key"}) {
		t.Errorf("keys = %q", run.keys)
	}
}

// TestHelperStoreStaleRef checks a Get that read the reference before a
// write changed it. It gets the value of the new reference, and the cache
// never gives the value of the old key for the new reference.
func TestHelperStoreStaleRef(t *testing.T) {
	run := &fakeRunner{}
	s, _, _, _ := newTestHelperStore(t, run, HelperOptions{})
	setHelper(t, s, ScopeGlobal, "a", "old-key", 0)
	old, _ := s.HelperRef(ScopeGlobal, "a")
	setHelper(t, s, ScopeGlobal, "a", "new-key", 0)
	if v, err := s.getHelper(old); err != nil || string(v) != "value-of-new-key" {
		t.Fatalf("getHelper of the old reference = %q, %v", v, err)
	}
	mustGet(t, s, ScopeGlobal, "a", "value-of-new-key")
	if !slices.Equal(run.keys, []string{"new-key"}) {
		t.Errorf("keys = %q", run.keys)
	}
	// An entry of the old key that stays in the cache is not used.
	s.mu.Lock()
	s.cache[key{ScopeGlobal, "a"}] = helperCached{helper: "vault", key: "old-key", value: []byte("stale"), until: s.now().Add(time.Hour)}
	s.mu.Unlock()
	mustGet(t, s, ScopeGlobal, "a", "value-of-new-key")
	// A removed reference gives the value of the wrapped store.
	cur, _ := s.HelperRef(ScopeGlobal, "a")
	if err := s.Set(ScopeGlobal, "a", []byte("plain")); err != nil {
		t.Fatal(err)
	}
	if v, err := s.getHelper(cur); err != nil || string(v) != "plain" {
		t.Errorf("getHelper of a removed reference = %q, %v", v, err)
	}
}

func TestHelperStoreWarm(t *testing.T) {
	run := &fakeRunner{}
	s, _, _, _ := newTestHelperStore(t, run, HelperOptions{})
	setHelper(t, s, ScopeGlobal, "a", "k-global", 0)
	setHelper(t, s, "box1", "a", "k-box1", 0)
	setHelper(t, s, "box2", "a", "k-box2", 0)
	s.Warm(ScopeGlobal, "box1")
	if run.count() != 2 {
		t.Fatalf("calls = %d, want 2", run.count())
	}
	mustGet(t, s, ScopeGlobal, "a", "value-of-k-global")
	mustGet(t, s, "box1", "a", "value-of-k-box1")
	if run.count() != 2 {
		t.Errorf("calls = %d, want 2 (the cache)", run.count())
	}
}

func TestHelperRefsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "secret-helpers.json")
	refs, err := LoadHelperRefs(path)
	if err != nil || len(refs.List()) != 0 {
		t.Fatalf("LoadHelperRefs of no file = %v, %v", refs, err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r1 := HelperRef{Scope: ScopeGlobal, Name: "anthropic", Helper: "vault", Key: "secret/data/app#<token>", CacheTTL: time.Minute, UpdatedAt: at}
	r2 := HelperRef{Scope: "box1", Name: "github", Helper: "1password", Key: "op://Private/GitHub/token", UpdatedAt: at}
	for _, r := range []HelperRef{r1, r2} {
		if err := refs.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"key": "secret/data/app#<token>"`) || !strings.Contains(string(b), `"cache_seconds": 60`) {
		t.Errorf("file = %s", b)
	}
	again, err := LoadHelperRefs(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.List(); len(got) != 2 || !refEqual(got[0], r2) || !refEqual(got[1], r1) {
		t.Errorf("List = %#v", got)
	}
	if had, err := again.Remove("box1", "github"); err != nil || !had {
		t.Fatalf("Remove = %v, %v", had, err)
	}
	if had, err := again.Remove("box1", "github"); err != nil || had {
		t.Fatalf("second Remove = %v, %v", had, err)
	}
	again, _ = LoadHelperRefs(path)
	if got := again.List(); len(got) != 1 || got[0].Name != "anthropic" {
		t.Errorf("List after Remove = %#v", got)
	}

	// A file write that fails changes nothing.
	bad := &HelperRefs{path: filepath.Join(path, "not-a-folder", "x.json"), refs: map[key]HelperRef{}}
	if err := bad.Put(r1); err == nil || len(bad.List()) != 0 {
		t.Errorf("Put to a bad path: %v, %d", err, len(bad.List()))
	}
}

func refEqual(a, b HelperRef) bool {
	return a.Scope == b.Scope && a.Name == b.Name && a.Helper == b.Helper && a.Key == b.Key &&
		a.CacheTTL == b.CacheTTL && a.UpdatedAt.Equal(b.UpdatedAt)
}

func TestHelperRefsParse(t *testing.T) {
	good := `{"scope":"global","name":"a","helper":"vault","key":"k","updated_at":"2026-12-01T10:00:00Z"}`
	data := `{"version":1,"refs":[` + good + `,
		{"scope":"system","name":"ca","helper":"vault","key":"k"},
		{"scope":"global","name":"b","helper":"Bad","key":"k"},
		{"scope":"global","name":"c","helper":"vault","key":""},
		{"scope":"global","name":"d","helper":"vault","key":"k","cache_seconds":-1},
		{"scope":"global","name":"e","helper":"vault","key":"k","cache_seconds":5}]}`
	refs, err := parseHelperRefs([]byte(data))
	if err != nil || len(refs) != 1 {
		t.Fatalf("parseHelperRefs = %v, %v", refs, err)
	}
	many := `{"version":1,"refs":[` + strings.TrimSuffix(strings.Repeat(good+",", MaxHelperRefs+1), ",") + `]}`
	for _, tt := range []struct{ in, want string }{
		{`{"version":2,"refs":[]}`, "unknown version 2"},
		{`{"version":1,"refs":[ZQXJ]}`, "not valid JSON"},
		{`{"version":1,"refs":{"ZQXJ":1}}`, "wrong type"},
		{many, "the limit is 1024"},
		{strings.Repeat(" ", maxHelperRefsFile+1), "larger than"},
	} {
		_, err := parseHelperRefs([]byte(tt.in))
		if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "ZQXJ") {
			t.Errorf("parseHelperRefs(%.40q) err = %v, want %q", tt.in, err, tt.want)
		}
	}
	path := filepath.Join(t.TempDir(), "secret-helpers.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"refs":[ZQXJ`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHelperRefs(path); err == nil || strings.Contains(err.Error(), "ZQXJ") {
		t.Errorf("LoadHelperRefs of a bad file: %v", err)
	}
}

func TestHelperRefsLimit(t *testing.T) {
	refs := NewHelperRefs()
	for i := range MaxHelperRefs {
		if err := refs.Put(HelperRef{Scope: ScopeGlobal, Name: fmt.Sprintf("s%d", i), Helper: "vault", Key: "k"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := refs.Put(HelperRef{Scope: ScopeGlobal, Name: "one-more", Helper: "vault", Key: "k"}); err == nil {
		t.Error("Put over the limit is ok")
	}
	// A change of a reference that exists is ok at the limit.
	if err := refs.Put(HelperRef{Scope: ScopeGlobal, Name: "s0", Helper: "aws", Key: "k2"}); err != nil {
		t.Error(err)
	}
}

func TestEntryJSON(t *testing.T) {
	b, _ := json.Marshal(Entry{Scope: "global", Name: "a"})
	if strings.Contains(string(b), "helper") {
		t.Errorf("an entry with no helper: %s", b)
	}
	b, _ = json.Marshal(Entry{Scope: "global", Name: "a", Helper: "vault"})
	if !strings.Contains(string(b), `"helper":"vault"`) {
		t.Errorf("an entry with a helper: %s", b)
	}
}

func TestHelperValueLimit(t *testing.T) {
	if credhelper.MaxValueSize != MaxValueSize {
		t.Errorf("credhelper.MaxValueSize = %d, MaxValueSize = %d", credhelper.MaxValueSize, MaxValueSize)
	}
}

func TestNewHelperStoreNeedsRunner(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	NewHelperStore(NewMemory(), HelperOptions{})
}

// TestHelperStoreWithRunner runs a real helper program (a shell script)
// through credhelper.Runner and the store.
func TestHelperStoreWithRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper is a shell script")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
in=$(cat)
case "$1" in
get)
	case "$in" in
	*'"key":"missing"'*) exit 2 ;;
	esac
	printf '{"version":1,"value":"from-script"}'
	;;
list) printf '{"version":1,"keys":[{"key":"app/token","description":"The token"}]}' ;;
version) printf '{"version":1,"name":"script","helper_version":"0.1"}' ;;
*) exit 4 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, credhelper.ProgramName("script")), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	run := credhelper.NewRunner(credhelper.Options{Config: func() credhelper.Config {
		return credhelper.Config{Dirs: []string{dir}, Timeout: 20 * time.Second}
	}})
	s := NewHelperStore(NewMemory(), HelperOptions{Runner: run})
	if _, err := s.SetHelper(HelperRef{Scope: ScopeGlobal, Name: "a", Helper: "script", Key: "app/token"}); err != nil {
		t.Fatal(err)
	}
	mustGet(t, s, ScopeGlobal, "a", "from-script")
	if _, err := s.SetHelper(HelperRef{Scope: ScopeGlobal, Name: "b", Helper: "script", Key: "missing"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ScopeGlobal, "b"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of a missing key: %v", err)
	}
	keys, err := s.HelperKeys(context.Background(), "script")
	if err != nil || len(keys) != 1 || keys[0].Key != "app/token" {
		t.Errorf("HelperKeys = %v, %v", keys, err)
	}
	h := s.Helpers(context.Background())
	if len(h) != 1 || h[0].Name != "script" || h[0].Version != "0.1" {
		t.Errorf("Helpers = %#v", h)
	}
	if _, err := s.SetHelper(HelperRef{Scope: ScopeGlobal, Name: "c", Helper: "absent", Key: "k"}); !errors.Is(err, credhelper.ErrNoHelper) {
		t.Errorf("SetHelper with no program: %v", err)
	}
}

func FuzzHelperRefs(f *testing.F) {
	f.Add([]byte(`{"version":1,"refs":[{"scope":"global","name":"a","helper":"vault","key":"k","cache_seconds":60,"updated_at":"2026-12-01T10:00:00Z"}]}`))
	f.Add([]byte(`{"version":1,"refs":[{"scope":"system","name":"a","helper":"vault","key":"k"}]}`))
	f.Add([]byte(`{"version":1,"refs":[{"scope":"g","name":"a","helper":"v","key":"\u0000","cache_seconds":1e3}]}`))
	f.Add([]byte(`{"version":1,"refs":null}`))
	f.Add([]byte(`{"version":2}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		refs, err := parseHelperRefs(data)
		if err != nil {
			return
		}
		if len(refs) > MaxHelperRefs {
			t.Fatalf("%d references", len(refs))
		}
		for k, r := range refs {
			if err := r.Check(); err != nil {
				t.Fatalf("reference %#v: %v", r, err)
			}
			if k != (key{r.Scope, r.Name}) {
				t.Fatalf("key %v for %v", k, r)
			}
		}
		// The file that Put writes gives the same references.
		b, err := encodeHelperRefs(refs)
		if err != nil {
			t.Fatal(err)
		}
		again, err := parseHelperRefs(b)
		if err != nil || len(again) != len(refs) {
			t.Fatalf("parse of the encoded file: %d, %v", len(again), err)
		}
		for k, r := range refs {
			if !refEqual(again[k], r) {
				t.Fatalf("reference %#v gives %#v", r, again[k])
			}
		}
	})
}

// TestHelperStatus checks the state of a helper secret: unknown before the
// first call, then the result of the last call, and unknown again after a
// change of the reference.
func TestHelperStatus(t *testing.T) {
	fail := true
	run := &fakeRunner{get: func(helper, key string) (credhelper.Value, error) {
		if fail {
			return credhelper.Value{}, &credhelper.Error{Helper: helper, Verb: "get", Code: 3, Err: credhelper.ErrNeedsLogin}
		}
		return credhelper.Value{Data: []byte("value")}, nil
	}}
	allowed := true
	bus := events.NewBus(0)
	alerts, cancel := bus.Subscribe(events.Filter{})
	defer cancel()
	s := NewHelperStore(NewMemory(), HelperOptions{Runner: run, Bus: bus, Allowed: func(string) bool { return allowed }})
	set := func(key string) {
		t.Helper()
		if _, err := s.SetHelper(HelperRef{Scope: ScopeGlobal, Name: "github", Helper: "pass", Key: key}); err != nil {
			t.Fatal(err)
		}
	}
	set("a")
	if st, ok := s.HelperStatus(ScopeGlobal, "github"); ok {
		t.Errorf("a new helper secret has the state %+v", st)
	}
	if _, err := s.CheckHelper(ScopeGlobal, "github"); !errors.Is(err, credhelper.ErrNeedsLogin) {
		t.Errorf("CheckHelper: %v", err)
	}
	st, ok := s.HelperStatus(ScopeGlobal, "github")
	if !ok || !errors.Is(st.Err, credhelper.ErrNeedsLogin) || st.Time.IsZero() {
		t.Errorf("state after an error: %+v, %v", st, ok)
	}
	select {
	case ev := <-alerts:
		t.Errorf("CheckHelper sent %+v", ev)
	default:
	}
	// CheckHelper does not use the error in the cache.
	fail = false
	if v, err := s.CheckHelper(ScopeGlobal, "github"); err != nil || string(v) != "value" {
		t.Errorf("CheckHelper: %q, %v", v, err)
	}
	if st, ok := s.HelperStatus(ScopeGlobal, "github"); !ok || st.Err != nil {
		t.Errorf("state after a value: %+v, %v", st, ok)
	}
	allowed = false
	if st, ok := s.HelperStatus(ScopeGlobal, "github"); !ok || !errors.Is(st.Err, ErrHelperNotAllowed) {
		t.Errorf("state of a helper that is not allowed: %+v, %v", st, ok)
	}
	allowed = true
	set("b")
	if st, ok := s.HelperStatus(ScopeGlobal, "github"); ok {
		t.Errorf("a new reference has the state %+v", st)
	}
	if _, ok := s.HelperStatus(ScopeGlobal, "anthropic"); ok {
		t.Error("a secret with no helper has a state")
	}
	if _, err := s.CheckHelper(ScopeGlobal, "anthropic"); !errors.Is(err, ErrNotFound) {
		t.Errorf("CheckHelper of a secret with no helper: %v", err)
	}
}
