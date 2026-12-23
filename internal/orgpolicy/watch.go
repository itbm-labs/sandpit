package orgpolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/fswatch"
)

// Defaults of the Watcher.
const (
	// DefaultInterval is the time between two checks of the folder. File
	// events can miss a change that device management makes, so the
	// watcher checks the folder at this interval too.
	DefaultInterval = 30 * time.Second
	// DefaultRetry is the time after which the watcher checks a new
	// bundle that is not valid a second time, because a deploy can be
	// half done. It does the same when the parts of a bundle go away.
	DefaultRetry = 2 * time.Second
	// ExpiryAlertInterval is the shortest time between two calls of
	// WatchOptions.OnExpiresSoon for one bundle.
	ExpiryAlertInterval = 24 * time.Hour

	// eventDelay is the time that the watcher waits after a file event
	// before it checks the folder, so that one check sees a deploy of
	// several files.
	eventDelay = 200 * time.Millisecond
	// maxStateFile limits the state file.
	maxStateFile = 64 << 10
)

// WatchOptions configure a Watcher.
type WatchOptions struct {
	// Dir is the folder of the bundle: paths.OrgPolicyDir().
	Dir string
	// StateFile is the file in which the watcher keeps the serial of the
	// last valid bundle (paths.Paths.OrgPolicyStateFile). Empty means no
	// file: the watcher then compares the serial only with the bundles
	// that it saw since it started.
	StateFile string
	// Interval is the time between two checks of the folder. 0 means
	// DefaultInterval.
	Interval time.Duration
	// Retry is the time after which the watcher checks a new bundle that
	// is not valid, or a folder that has no bundle now, a second time.
	// 0 means DefaultRetry. A negative value turns the second check off.
	Retry time.Duration
	// Now returns the time. Nil means time.Now.
	Now func() time.Time
	// Log gets a line for each change of the state. Nil means no log.
	Log *slog.Logger
	// OnChange is called after each change of the state, the bundle or
	// the error, but not for the first check (NewWatcher): read the first
	// state with Current. The calls come one at a time, in order. OnChange
	// can call Current, Status and Constraints, but not Reload.
	OnChange func(*Bundle, Status)
	// OnExpiresSoon is called when the bundle is active and expires in
	// less than ExpiryWarning: at most once in ExpiryAlertInterval for
	// each bundle, also over a restart when StateFile is set. The first
	// call can come when Run starts. The same rules as for OnChange
	// apply.
	OnExpiresSoon func(Status)
}

// SavedState is the content of the state file of the Watcher. The user
// can change the file, so the serial check is weak protection. The expiry
// date is the real limit of a bundle.
type SavedState struct {
	// Name, Serial, Digest, KeyID and Expires describe the last valid
	// bundle.
	Name    string    `json:"name,omitempty"`
	Serial  int64     `json:"serial"`
	Digest  string    `json:"digest,omitempty"`
	KeyID   string    `json:"key_id,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	// Updated is the time that the watcher saw that bundle first.
	Updated time.Time `json:"updated,omitzero"`
	// ExpiryAlert is the time of the last call of OnExpiresSoon, for the
	// bundle with the digest ExpiryAlertDigest.
	ExpiryAlert       time.Time `json:"expiry_alert,omitzero"`
	ExpiryAlertDigest string    `json:"expiry_alert_digest,omitempty"`
}

// ReadSavedState reads a state file. A missing file gives an empty state
// and an error that wraps fs.ErrNotExist.
func ReadSavedState(path string) (SavedState, error) {
	f, err := os.Open(path)
	if err != nil {
		return SavedState{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStateFile+1))
	if err != nil {
		return SavedState{}, err
	}
	if len(data) > maxStateFile {
		return SavedState{}, fmt.Errorf("the state file has more than %d bytes", maxStateFile)
	}
	var s SavedState
	if err := json.Unmarshal(data, &s); err != nil {
		return SavedState{}, fmt.Errorf("the state file is not valid JSON: %s", cleanText(err.Error(), 200))
	}
	return s, nil
}

// WriteSavedState writes a state file with mode 0600. It writes a new
// file and renames it, so that a reader never sees half a file. It makes
// the folder of the file with mode 0700 when it is missing.
func WriteSavedState(path string, s SavedState) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".org-policy-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(data, '\n'))
	if werr == nil {
		werr = f.Chmod(0o600)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		os.Remove(tmp)
		return werr
	}
	return nil
}

// Watcher keeps the current organisation policy. It checks the folder
// when a file in it changes, at an interval, and when Reload is called
// (for SIGHUP and the API). It refuses a bundle with a lower serial than
// the last valid bundle.
type Watcher struct {
	opts     WatchOptions
	dir      string
	rule     ownerRule
	interval time.Duration
	retry    time.Duration
	log      *slog.Logger

	// loadMu makes the checks, the state file and the callbacks happen
	// one at a time.
	loadMu sync.Mutex
	saved  SavedState

	mu     sync.RWMutex
	bundle *Bundle
	status Status

	// retryHook, when it is set, is called before the wait for the second
	// check, and readyHook when Run watches the folder. Tests use them.
	retryHook func()
	readyHook func()
}

// NewWatcher makes a Watcher and checks the folder once. Call Run to watch
// the folder.
func NewWatcher(opts WatchOptions) *Watcher { return newWatcher(opts, rootOnly) }

func newWatcher(opts WatchOptions, rule ownerRule) *Watcher {
	w := &Watcher{
		opts:     opts,
		dir:      filepath.Clean(opts.Dir),
		rule:     rule,
		interval: opts.Interval,
		retry:    opts.Retry,
		log:      opts.Log,
	}
	if w.interval <= 0 {
		w.interval = DefaultInterval
	}
	if w.retry == 0 {
		w.retry = DefaultRetry
	}
	if w.log == nil {
		w.log = slog.New(slog.DiscardHandler)
	}
	if opts.StateFile != "" {
		s, err := ReadSavedState(opts.StateFile)
		switch {
		case err == nil:
			w.saved = s
		case !errors.Is(err, fs.ErrNotExist):
			w.log.Warn("cannot read the state of the organisation policy; the serial check starts again", "error", cleanText(err.Error(), 300))
		}
	}
	w.loadMu.Lock()
	defer w.loadMu.Unlock()
	b, st := w.evaluate(w.now())
	w.install(b, st, false)
	return w
}

// now returns the time of the options.
func (w *Watcher) now() time.Time {
	if w.opts.Now != nil {
		return w.opts.Now()
	}
	return time.Now()
}

// Current returns the current bundle and its status. The bundle is nil for
// StateNone and StateInvalid. Do not change the bundle.
func (w *Watcher) Current() (*Bundle, Status) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.bundle, w.status
}

// Status returns the current status.
func (w *Watcher) Status() Status {
	_, st := w.Current()
	return st
}

// Constraints returns the limits of the current state (ConstraintsFor):
// nil with no organisation policy, and limits that refuse all when the
// bundle is not valid or expired.
func (w *Watcher) Constraints() *Constraints { return ConstraintsFor(w.Current()) }

// Reload checks the folder now, installs the result and returns it. It
// does not check a bundle that is not valid a second time.
func (w *Watcher) Reload() (*Bundle, Status) {
	w.loadMu.Lock()
	defer w.loadMu.Unlock()
	now := w.now()
	b, st := w.evaluate(now)
	if _, cur := w.Current(); st != cur {
		w.install(b, st, true)
	}
	w.checkExpiry(now)
	return w.Current()
}

// Run watches the folder until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	w.loadMu.Lock()
	w.checkExpiry(w.now())
	w.loadMu.Unlock()

	fw, err := fswatch.New()
	if err != nil {
		fw = nil
		w.log.Debug("no file events for the organisation policy; the daemon checks the folder at an interval", "error", cleanText(err.Error(), 300))
	} else {
		defer fw.Close()
		w.addWatches(fw)
	}
	if w.readyHook != nil {
		w.readyHook()
	}
	tick := time.NewTicker(w.interval)
	defer tick.Stop()
	var delay *time.Timer
	var delayC <-chan time.Time
	defer func() {
		if delay != nil {
			delay.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			w.addWatches(fw)
			w.poll(ctx)
		case <-fw.Wake():
			names, err := fw.Take()
			if err != nil {
				w.log.Debug("file events of the organisation policy", "error", cleanText(err.Error(), 300))
			} else if !slices.ContainsFunc(names, w.relevant) {
				continue
			}
			if delay == nil {
				delay = time.NewTimer(eventDelay)
			} else {
				delay.Reset(eventDelay)
			}
			delayC = delay.C
		case <-delayC:
			delayC = nil
			w.addWatches(fw)
			w.poll(ctx)
		}
	}
}

// addWatches adds file watches on the folder, its keys folder and the
// folder above it, when they exist. A watch on the folder above sees when
// the folder appears.
//
// Run adds the watches before each check, not after it: a change after a
// watch gives an event, and the check sees a change before it. In the other
// order, a change between the check and the watch of a new folder waits for
// the next interval.
func (w *Watcher) addWatches(fw *fswatch.Watcher) {
	if fw == nil {
		return
	}
	for _, p := range []string{filepath.Dir(w.dir), w.dir, filepath.Join(w.dir, KeysDir)} {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			_ = fw.Add(p)
		}
	}
}

// relevant tells if a file event is about the folder or a file in it.
func (w *Watcher) relevant(name string) bool {
	name = filepath.Clean(name)
	return name == w.dir || strings.HasPrefix(name, w.dir+string(filepath.Separator))
}

// poll checks the folder and installs a changed result. A new bundle that
// is not valid gets a second check after the retry time. So does a folder
// that has no bundle now: a deploy can remove the old parts before it
// writes the new parts, and the watcher must not drop the organisation
// policy for that time.
func (w *Watcher) poll(ctx context.Context) {
	w.loadMu.Lock()
	defer w.loadMu.Unlock()
	now := w.now()
	b, st := w.evaluate(now)
	_, cur := w.Current()
	if st != cur && (st.State == StateInvalid || st.State == StateNone) && w.retry > 0 {
		if w.retryHook != nil {
			w.retryHook()
		}
		t := time.NewTimer(w.retry)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		now = w.now()
		b, st = w.evaluate(now)
	}
	if st != cur {
		w.install(b, st, true)
	}
	w.checkExpiry(now)
}

// evaluate loads the bundle and compares its serial with the last valid
// bundle. The caller holds loadMu.
func (w *Watcher) evaluate(now time.Time) (*Bundle, Status) {
	b, st := load(w.dir, now, w.rule)
	if st.State == StateActive && st.Serial < w.saved.Serial {
		st.State = StateInvalid
		st.Error = fmt.Sprintf("the serial %d of the bundle is lower than the serial %d of the last valid bundle; give a new bundle a higher serial", st.Serial, w.saved.Serial)
		return nil, st
	}
	return b, st
}

// install makes a result current, saves the serial of a valid bundle and
// calls OnChange when notify is true. The caller holds loadMu.
func (w *Watcher) install(b *Bundle, st Status, notify bool) {
	w.mu.Lock()
	w.bundle, w.status = b, st
	w.mu.Unlock()
	attrs := []any{"state", st.State, "folder", w.dir}
	if st.Name != "" {
		attrs = append(attrs, "name", st.Name, "serial", st.Serial, "key_id", st.KeyID, "expires", st.Expires.Format(time.RFC3339))
	}
	if st.Error != "" {
		attrs = append(attrs, "error", st.Error)
	}
	if st.FailClosed() {
		w.log.Warn("organisation policy: the daemon fails closed", attrs...)
	} else {
		w.log.Info("organisation policy", attrs...)
	}
	if st.State == StateActive && (st.Serial != w.saved.Serial || st.Digest != w.saved.Digest) {
		w.saved.Name, w.saved.Serial, w.saved.Digest = st.Name, st.Serial, st.Digest
		w.saved.KeyID, w.saved.Expires, w.saved.Updated = st.KeyID, st.Expires, w.now()
		w.writeSaved()
	}
	if notify && w.opts.OnChange != nil {
		w.opts.OnChange(b, st)
	}
}

// checkExpiry calls OnExpiresSoon when it is due. The caller holds
// loadMu.
func (w *Watcher) checkExpiry(now time.Time) {
	if w.opts.OnExpiresSoon == nil {
		return
	}
	_, st := w.Current()
	if !st.ExpiresSoon(now) {
		return
	}
	last := w.saved.ExpiryAlert
	if w.saved.ExpiryAlertDigest == st.Digest && !last.After(now) && now.Sub(last) < ExpiryAlertInterval {
		return
	}
	w.saved.ExpiryAlert, w.saved.ExpiryAlertDigest = now, st.Digest
	w.writeSaved()
	w.opts.OnExpiresSoon(st)
}

// writeSaved writes the state file. The caller holds loadMu.
func (w *Watcher) writeSaved() {
	if w.opts.StateFile == "" {
		return
	}
	if err := WriteSavedState(w.opts.StateFile, w.saved); err != nil {
		w.log.Warn("cannot write the state of the organisation policy", "error", cleanText(err.Error(), 300))
	}
}
