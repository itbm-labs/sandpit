package orgpolicy

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is a clock that tests move.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// recorder records the calls of OnChange and OnExpiresSoon.
type recorder struct {
	changes chan Status
	alerts  chan Status
}

func newRecorder() *recorder {
	return &recorder{changes: make(chan Status, 100), alerts: make(chan Status, 100)}
}

func (r *recorder) options(o WatchOptions) WatchOptions {
	o.OnChange = func(b *Bundle, st Status) {
		if (b != nil) != (st.State == StateActive || st.State == StateExpired) {
			panic("OnChange: the bundle does not agree with the state " + string(st.State))
		}
		r.changes <- st
	}
	o.OnExpiresSoon = func(st Status) { r.alerts <- st }
	return o
}

// none fails the test when a call is waiting.
func (r *recorder) none(t *testing.T) {
	t.Helper()
	select {
	case st := <-r.changes:
		t.Fatalf("unexpected OnChange: %+v", st)
	case st := <-r.alerts:
		t.Fatalf("unexpected OnExpiresSoon: %+v", st)
	default:
	}
}

// change returns the next call of OnChange.
func (r *recorder) change(t *testing.T) Status {
	t.Helper()
	select {
	case st := <-r.changes:
		return st
	default:
		t.Fatal("no OnChange call")
		return Status{}
	}
}

// waitFor waits for a call of OnChange that ok accepts.
func (r *recorder) waitFor(t *testing.T, what string, ok func(Status) bool) Status {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case st := <-r.changes:
			if ok(st) {
				return st
			}
		case <-timeout:
			t.Fatalf("no OnChange call with %s", what)
			return Status{}
		}
	}
}

// setBundle writes a signed bundle of doc to dir, over the bundle that is
// there.
func setBundle(t *testing.T, dir string, k testKey, doc string) {
	t.Helper()
	writeBundle(t, dir, []byte(doc), k.sign(t, doc), k.pub)
}

func TestWatcherInitialState(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	rec := newRecorder()

	missing := filepath.Join(t.TempDir(), "org-policy")
	w := newWatcher(rec.options(WatchOptions{Dir: missing, Now: func() time.Time { return testNow }}), testRule())
	if b, st := w.Current(); b != nil || st.State != StateNone || st.Dir != missing || w.Constraints() != nil {
		t.Fatalf("missing folder: %v %+v", b, st)
	}

	dir := bundleDir(t, k, testDoc)
	state := filepath.Join(t.TempDir(), "state", "org-policy.json")
	w = newWatcher(rec.options(WatchOptions{Dir: dir, StateFile: state, Now: func() time.Time { return testNow }}), testRule())
	b, st := w.Current()
	if b == nil || st.State != StateActive || st.Serial != 7 || w.Status() != st {
		t.Fatalf("active folder: %v %+v", b, st)
	}
	if c := w.Constraints(); c == nil || c.FailClosed() || c.BackendAllowed("docker") || !c.BackendAllowed("vz") {
		t.Fatalf("constraints %+v", c)
	}
	rec.none(t)

	saved, err := ReadSavedState(state)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Serial != 7 || saved.Name != "acme-eng" || saved.Digest != st.Digest || saved.KeyID != k.key.ID() ||
		!saved.Expires.Equal(st.Expires) || !saved.Updated.Equal(testNow) {
		t.Fatalf("saved state %+v", saved)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{state: 0o600, filepath.Dir(state): 0o700} {
			fi, err := os.Stat(path)
			if err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s: mode %v (%v); want %v", path, fi.Mode().Perm(), err, want)
			}
		}
	}
}

func TestWatcherReload(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	rec := newRecorder()
	dir := filepath.Join(t.TempDir(), "org-policy")
	w := newWatcher(rec.options(WatchOptions{Dir: dir, Now: func() time.Time { return testNow }}), testRule())

	// No change: no call.
	if _, st := w.Reload(); st.State != StateNone {
		t.Fatalf("Reload = %+v", st)
	}
	rec.none(t)

	setBundle(t, dir, k, testDoc)
	b, st := w.Reload()
	if b == nil || st.State != StateActive {
		t.Fatalf("Reload = %v %+v", b, st)
	}
	if got := rec.change(t); got != st {
		t.Fatalf("OnChange %+v; want %+v", got, st)
	}
	w.Reload()
	rec.none(t)

	// A changed policy file: the bundle is not valid.
	writeFile(t, filepath.Join(dir, PolicyFile), []byte(testDoc+"# changed\n"), 0o644)
	b, st = w.Reload()
	if b != nil || st.State != StateInvalid || !strings.Contains(st.Error, "does not match") {
		t.Fatalf("Reload = %v %+v", b, st)
	}
	if got := rec.change(t); got.State != StateInvalid {
		t.Fatalf("OnChange %+v", got)
	}
	if c := w.Constraints(); !c.FailClosed() || c.DockerAllowed() || !strings.Contains(c.Closed, "does not match") {
		t.Fatalf("constraints %+v", c)
	}

	// A new valid bundle.
	setBundle(t, dir, k, strings.Replace(testDoc, "serial: 7", "serial: 8", 1))
	if _, st := w.Reload(); st.State != StateActive || st.Serial != 8 {
		t.Fatalf("Reload = %+v", st)
	}
	if got := rec.change(t); got.Serial != 8 {
		t.Fatalf("OnChange %+v", got)
	}

	// The folder goes away.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, st := w.Reload(); st.State != StateNone {
		t.Fatalf("Reload = %+v", st)
	}
	if got := rec.change(t); got.State != StateNone {
		t.Fatalf("OnChange %+v", got)
	}
	rec.none(t)
}

func TestWatcherSerialRollback(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	rec := newRecorder()
	dir := filepath.Join(t.TempDir(), "org-policy")
	state := filepath.Join(t.TempDir(), "org-policy.json")
	now := func() time.Time { return testNow }
	opts := rec.options(WatchOptions{Dir: dir, StateFile: state, Now: now})

	setBundle(t, dir, k, docWithSerial("5"))
	w := newWatcher(opts, testRule())
	if st := w.Status(); st.State != StateActive || st.Serial != 5 {
		t.Fatalf("status %+v", st)
	}

	// An older bundle.
	setBundle(t, dir, k, docWithSerial("4"))
	_, st := w.Reload()
	if st.State != StateInvalid || !strings.Contains(st.Error, "serial 4 of the bundle is lower than the serial 5") {
		t.Fatalf("Reload = %+v", st)
	}
	if !w.Constraints().FailClosed() {
		t.Fatal("an older bundle does not fail closed")
	}

	// The same serial is allowed, also with other content.
	other := strings.Replace(docWithSerial("5"), "name: small", "name: small-2", 1)
	setBundle(t, dir, k, other)
	if _, st := w.Reload(); st.State != StateActive || st.Name != "small-2" {
		t.Fatalf("Reload = %+v", st)
	}

	// The state file keeps the serial over a restart.
	setBundle(t, dir, k, docWithSerial("4"))
	w2 := newWatcher(opts, testRule())
	if st := w2.Status(); st.State != StateInvalid || !strings.Contains(st.Error, "lower than the serial 5") {
		t.Fatalf("restart: %+v", st)
	}

	// A newer bundle.
	setBundle(t, dir, k, docWithSerial("6"))
	if _, st := w2.Reload(); st.State != StateActive || st.Serial != 6 {
		t.Fatalf("Reload = %+v", st)
	}
	if saved, err := ReadSavedState(state); err != nil || saved.Serial != 6 {
		t.Fatalf("saved %+v, %v", saved, err)
	}

	// With no state file, the serial check only knows the bundles that
	// the watcher saw.
	setBundle(t, dir, k, docWithSerial("2"))
	w3 := newWatcher(WatchOptions{Dir: dir, Now: now}, testRule())
	if st := w3.Status(); st.State != StateActive || st.Serial != 2 {
		t.Fatalf("no state file: %+v", st)
	}
	setBundle(t, dir, k, docWithSerial("1"))
	if _, st := w3.Reload(); st.State != StateInvalid {
		t.Fatalf("Reload = %+v", st)
	}
}

func TestWatcherBadStateFile(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	dir := bundleDir(t, k, docWithSerial("3"))
	state := filepath.Join(t.TempDir(), "org-policy.json")
	writeFile(t, state, []byte("{not json"), 0o600)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	w := newWatcher(WatchOptions{Dir: dir, StateFile: state, Now: func() time.Time { return testNow }, Log: log}, testRule())
	if st := w.Status(); st.State != StateActive {
		t.Fatalf("status %+v", st)
	}
	if !strings.Contains(logs.String(), "cannot read the state of the organisation policy") {
		t.Errorf("log %q", logs.String())
	}
	// The watcher writes a new state file.
	if saved, err := ReadSavedState(state); err != nil || saved.Serial != 3 {
		t.Fatalf("saved %+v, %v", saved, err)
	}
}

func TestWatcherLog(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	dir := bundleDir(t, k, testDoc)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	w := newWatcher(WatchOptions{Dir: dir, Now: func() time.Time { return testNow }, Log: log}, testRule())
	out := logs.String()
	if !strings.Contains(out, "level=INFO") || !strings.Contains(out, "state=active") || !strings.Contains(out, "name=acme-eng") ||
		!strings.Contains(out, "serial=7") || !strings.Contains(out, "key_id="+k.key.ID()) {
		t.Errorf("log %q", out)
	}
	logs.Reset()
	writeFile(t, filepath.Join(dir, SignatureFile), []byte("garbage"), 0o644)
	w.Reload()
	out = logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "fails closed") || !strings.Contains(out, "state=invalid") {
		t.Errorf("log %q", out)
	}
	// The log never holds the content of the document or the keys.
	if strings.Contains(out, "pastebin") || strings.Contains(out, k.key.String()) {
		t.Errorf("the log holds content: %q", out)
	}
}

func TestWatcherExpiry(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	dir := bundleDir(t, k, testDoc) // It expires on 2027-03-01.
	state := filepath.Join(t.TempDir(), "org-policy.json")
	clock := newFakeClock(time.Date(2027, 2, 20, 0, 0, 0, 0, time.UTC))
	rec := newRecorder()
	opts := rec.options(WatchOptions{Dir: dir, StateFile: state, Now: clock.Now})
	w := newWatcher(opts, testRule())

	// More than 7 days: no alert.
	w.Reload()
	rec.none(t)

	clock.Add(5 * 24 * time.Hour) // 2027-02-25
	w.Reload()
	select {
	case st := <-rec.alerts:
		if st.State != StateActive || st.Serial != 7 {
			t.Fatalf("alert %+v", st)
		}
	default:
		t.Fatal("no alert")
	}
	rec.none(t)

	// One alert in 24 hours.
	clock.Add(23 * time.Hour)
	w.Reload()
	rec.none(t)

	// A restart in that time: no alert.
	w2 := newWatcher(opts, testRule())
	w2.Reload()
	rec.none(t)

	clock.Add(2 * time.Hour)
	w2.Reload()
	if len(rec.alerts) != 1 {
		t.Fatalf("%d alerts after 25 hours; want 1", len(rec.alerts))
	}
	<-rec.alerts

	// Run checks the expiry when it starts.
	clock.Add(25 * time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w2.Run(ctx); close(done) }()
	select {
	case <-rec.alerts:
	case <-time.After(10 * time.Second):
		t.Fatal("no alert from Run")
	}
	cancel()
	<-done

	// The bundle expires.
	clock.Add(5 * 24 * time.Hour) // 2027-03-03
	b, st := w2.Reload()
	if b == nil || st.State != StateExpired || !strings.Contains(st.Error, "expired") || !st.FailClosed() {
		t.Fatalf("Reload = %v %+v", b, st)
	}
	if got := rec.change(t); got.State != StateExpired {
		t.Fatalf("OnChange %+v", got)
	}
	if c := w2.Constraints(); !c.FailClosed() || c.BackendAllowed("vz") {
		t.Fatalf("constraints %+v", c)
	}
	rec.none(t) // No alert for an expired bundle.
}

func TestWatcherRetry(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	doc8 := strings.Replace(testDoc, "serial: 7", "serial: 8", 1)

	start := func(t *testing.T, retry time.Duration) (*Watcher, *recorder, string) {
		dir := bundleDir(t, k, testDoc)
		rec := newRecorder()
		w := newWatcher(rec.options(WatchOptions{Dir: dir, Retry: retry, Now: func() time.Time { return testNow }}), testRule())
		// A deploy that is half done: the new document with the old
		// signature.
		writeFile(t, filepath.Join(dir, PolicyFile), []byte(doc8), 0o644)
		return w, rec, dir
	}

	t.Run("deploy ends before the second check", func(t *testing.T) {
		w, rec, dir := start(t, 10*time.Millisecond)
		calls := 0
		w.retryHook = func() {
			calls++
			writeFile(t, filepath.Join(dir, SignatureFile), k.sign(t, doc8), 0o644)
		}
		w.poll(context.Background())
		if calls != 1 {
			t.Fatalf("%d second checks", calls)
		}
		if got := rec.change(t); got.State != StateActive || got.Serial != 8 {
			t.Fatalf("OnChange %+v", got)
		}
		rec.none(t)
	})
	t.Run("bundle stays not valid", func(t *testing.T) {
		w, rec, _ := start(t, 10*time.Millisecond)
		w.poll(context.Background())
		if got := rec.change(t); got.State != StateInvalid {
			t.Fatalf("OnChange %+v", got)
		}
		rec.none(t)
		// The same result: no second check and no call.
		w.retryHook = func() { t.Error("a second check for the same result") }
		w.poll(context.Background())
		rec.none(t)
	})
	t.Run("no second check", func(t *testing.T) {
		w, rec, _ := start(t, -1)
		w.retryHook = func() { t.Error("a second check with Retry < 0") }
		w.poll(context.Background())
		if got := rec.change(t); got.State != StateInvalid {
			t.Fatalf("OnChange %+v", got)
		}
	})
	t.Run("parts removed in a deploy", func(t *testing.T) {
		dir := bundleDir(t, k, testDoc)
		rec := newRecorder()
		w := newWatcher(rec.options(WatchOptions{Dir: dir, Retry: 10 * time.Millisecond, Now: func() time.Time { return testNow }}), testRule())
		// The deploy removes the old parts first.
		for _, p := range []string{PolicyFile, SignatureFile, filepath.Join(KeysDir, "keya.pub")} {
			if err := os.Remove(filepath.Join(dir, p)); err != nil {
				t.Fatal(err)
			}
		}
		calls := 0
		w.retryHook = func() {
			calls++
			if st := w.Status(); st.State != StateActive {
				t.Errorf("the watcher drops the policy before the second check: %+v", st)
			}
			setBundle(t, dir, k, doc8)
		}
		w.poll(context.Background())
		if calls != 1 {
			t.Fatalf("%d second checks", calls)
		}
		if got := rec.change(t); got.State != StateActive || got.Serial != 8 {
			t.Fatalf("OnChange %+v", got)
		}
		rec.none(t)
	})
	t.Run("bundle removed", func(t *testing.T) {
		dir := bundleDir(t, k, testDoc)
		rec := newRecorder()
		w := newWatcher(rec.options(WatchOptions{Dir: dir, Retry: 10 * time.Millisecond, Now: func() time.Time { return testNow }}), testRule())
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		calls := 0
		w.retryHook = func() { calls++ }
		w.poll(context.Background())
		if got := rec.change(t); calls != 1 || got.State != StateNone {
			t.Fatalf("%d second checks, OnChange %+v", calls, got)
		}
		rec.none(t)
	})
	t.Run("context ends in the wait", func(t *testing.T) {
		w, rec, _ := start(t, time.Hour)
		ctx, cancel := context.WithCancel(context.Background())
		w.retryHook = cancel
		w.poll(ctx)
		rec.none(t)
		if st := w.Status(); st.State != StateActive || st.Serial != 7 {
			t.Fatalf("status %+v", st)
		}
	})
}

// runWatcher runs w until the test ends. It returns when Run watches the
// folder.
func runWatcher(t *testing.T, w *Watcher) {
	t.Helper()
	ready := make(chan struct{})
	w.readyHook = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("Run does not start")
	}
}

func TestWatcherRunFileEvents(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	parent := t.TempDir()
	dir := filepath.Join(parent, "org-policy")
	rec := newRecorder()
	// The interval is long, so that only file events start a check.
	w := newWatcher(rec.options(WatchOptions{Dir: dir, Interval: time.Hour, Retry: -1, Now: func() time.Time { return testNow }}), testRule())
	runWatcher(t, w)

	// Deploy a whole bundle with one rename.
	staging := filepath.Join(parent, ".staging")
	setBundle(t, staging, k, testDoc)
	if err := os.Rename(staging, dir); err != nil {
		t.Fatal(err)
	}
	rec.waitFor(t, "an active bundle", func(st Status) bool { return st.State == StateActive && st.Serial == 7 })

	// Change the bundle in place.
	setBundle(t, dir, k, strings.Replace(testDoc, "serial: 7", "serial: 8", 1))
	rec.waitFor(t, "serial 8", func(st Status) bool { return st.State == StateActive && st.Serial == 8 })

	// Change a key file.
	other := newTestKey(t)
	writeFile(t, filepath.Join(dir, KeysDir, "keya.pub"), other.pub, 0o644)
	st := rec.waitFor(t, "a key that is not trusted", func(st Status) bool { return st.State == StateInvalid })
	if !strings.Contains(st.Error, "is not a trusted key") {
		t.Fatalf("status %+v", st)
	}

	// Remove the folder.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	rec.waitFor(t, "no bundle", func(st Status) bool { return st.State == StateNone })
}

// TestWatcherRunChangeInCheck changes the bundle while the watcher checks
// a folder that appeared just now. The watcher must see the change with a
// file event, not at the next interval.
func TestWatcherRunChangeInCheck(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	parent := t.TempDir()
	dir := filepath.Join(parent, "org-policy")
	staging := filepath.Join(parent, ".staging")
	setBundle(t, staging, k, testDoc)
	doc8 := strings.Replace(testDoc, "serial: 7", "serial: 8", 1)
	sig8 := k.sign(t, doc8)

	rec := newRecorder()
	opts := rec.options(WatchOptions{Dir: dir, Interval: time.Hour, Retry: -1, Now: func() time.Time { return testNow }})
	onChange := opts.OnChange
	opts.OnChange = func(b *Bundle, st Status) {
		if st.State == StateActive && st.Serial == 7 {
			for name, data := range map[string][]byte{PolicyFile: []byte(doc8), SignatureFile: sig8} {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
					t.Error(err)
				}
			}
		}
		onChange(b, st)
	}
	runWatcher(t, newWatcher(opts, testRule()))
	if err := os.Rename(staging, dir); err != nil {
		t.Fatal(err)
	}
	rec.waitFor(t, "serial 8", func(st Status) bool { return st.State == StateActive && st.Serial == 8 })
}

func TestWatcherRunPoll(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	dir := filepath.Join(t.TempDir(), "org-policy")
	rec := newRecorder()
	w := newWatcher(rec.options(WatchOptions{Dir: dir, Interval: 20 * time.Millisecond, Retry: -1, Now: func() time.Time { return testNow }}), testRule())
	runWatcher(t, w)
	setBundle(t, dir, k, testDoc)
	rec.waitFor(t, "an active bundle", func(st Status) bool { return st.State == StateActive })
	// Reload works while Run runs.
	if _, st := w.Reload(); st.State != StateActive {
		t.Fatalf("Reload = %+v", st)
	}
}

func TestWatcherRelevant(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "org-policy")
	w := &Watcher{dir: dir}
	cases := map[string]bool{
		dir:                                  true,
		filepath.Join(dir, PolicyFile):       true,
		filepath.Join(dir, KeysDir, "a.pub"): true,
		dir + "-other":                       false,
		filepath.Join(filepath.Dir(dir), ".stage"): false,
		filepath.Join(filepath.Dir(dir), "x", "y"): false,
	}
	for name, want := range cases {
		if got := w.relevant(name); got != want {
			t.Errorf("relevant(%q) = %v; want %v", name, got, want)
		}
	}
}

func TestSavedState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "org-policy.json")
	if _, err := ReadSavedState(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	want := SavedState{Name: "acme", Serial: 9, Digest: "sha256:00", KeyID: "0123456789ABCDEF",
		Expires: testNow.Add(time.Hour), Updated: testNow, ExpiryAlert: testNow, ExpiryAlertDigest: "sha256:00"}
	if err := WriteSavedState(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSavedState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != want.Name || got.Serial != want.Serial || got.Digest != want.Digest || got.KeyID != want.KeyID ||
		!got.Expires.Equal(want.Expires) || !got.Updated.Equal(want.Updated) || !got.ExpiryAlert.Equal(want.ExpiryAlert) ||
		got.ExpiryAlertDigest != want.ExpiryAlertDigest {
		t.Fatalf("ReadSavedState = %+v; want %+v", got, want)
	}
	// Write again: the rename replaces the file and leaves no temporary
	// file.
	if err := WriteSavedState(path, SavedState{Serial: 10}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries %v, %v", entries, err)
	}

	writeFile(t, path, []byte("[1, 2]"), 0o600)
	if _, err := ReadSavedState(path); err == nil {
		t.Error("no error for JSON that is not an object")
	}
	writeFile(t, path, bytes.Repeat([]byte(" "), maxStateFile+1), 0o600)
	if _, err := ReadSavedState(path); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("large file: %v", err)
	}
	// A file in place of the folder.
	block := filepath.Join(dir, "block")
	writeFile(t, block, []byte("x"), 0o600)
	if err := WriteSavedState(filepath.Join(block, "s.json"), SavedState{}); err == nil {
		t.Error("no error when the folder is a file")
	}
}
