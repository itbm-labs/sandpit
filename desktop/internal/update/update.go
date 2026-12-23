// Package update looks for new versions of the desktop app and installs
// them with the updater of Wails (package updater of Wails v3).
//
// The rules:
//
//   - The release key is an ed25519 key. The build pins its public key
//     with the linker flag
//     -X github.com/itbm-labs/sandpit/desktop/internal/update.publicKeyB64=KEY,
//     where KEY is the standard base64 form of the 32 bytes of the key
//     ("sandpit-update-manifest public-key" writes it). With no key, the
//     app never looks for updates and never installs one.
//   - The update channel is a preference of the app: stable, beta or off.
//     With off, the app makes no request to the update server.
//   - The manifest of a channel is
//     https://github.com/itbm-labs/sandpit/releases/download/desktop-updates/<channel>.json
//     ("sandpit-update-manifest write" makes it). The app refuses a
//     release when the manifest names another channel, when a signature
//     does not agree with the release key, or when a URL is not https.
//   - The app looks for an update one minute after it starts, then once a
//     day, and when the user selects "Check now". A check never
//     downloads an artefact. The download and the install start only
//     when the user selects "Install". The app restarts only when the
//     user selects "Restart".
//   - The app replaces its own files only when the user can write them:
//     the app bundle on macOS, or the folder of a Linux tarball. A .deb or
//     .rpm package, the Windows installer and an app that runs as root
//     only show that an update exists.
//
// The Wails updater checks the SHA-256 digest of the download and its
// signature with the release key, keeps the old version until the new one
// starts, and puts the old version back when the new one does not start.
package update

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wailsapp/wails/v3/pkg/updater"

	"github.com/itbm-labs/sandpit/desktop/internal/security"
)

// publicKeyB64 is the public release key, set at build time with
// -ldflags "-X github.com/itbm-labs/sandpit/desktop/internal/update.publicKeyB64=KEY".
var publicKeyB64 string

// BuildKey returns the public release key of this build. It returns
// ErrNoKey when the build has no key.
func BuildKey() (ed25519.PublicKey, error) { return ParsePublicKey(publicKeyB64) }

// The update channels. They are the values of the update_channel
// preference.
const (
	ChannelStable = "stable"
	ChannelBeta   = "beta"
	ChannelOff    = "off"
)

// ValidChannel tells if c is a channel that has a manifest: stable or
// beta.
func ValidChannel(c string) bool { return c == ChannelStable || c == ChannelBeta }

// Addresses and times of the updater.
const (
	// DefaultURL is the manifest URL. The updater puts the channel in
	// the place of {{channel}}.
	DefaultURL = "https://github.com/itbm-labs/sandpit/releases/download/desktop-updates/{{channel}}.json"
	// ReleasesURL is the page of the releases, for a manual install.
	ReleasesURL = "https://github.com/itbm-labs/sandpit/releases"
	// DefaultFirstCheck is the time from the start of the app to the
	// first automatic check.
	DefaultFirstCheck = time.Minute
	// DefaultInterval is the time between two automatic checks.
	DefaultInterval = 24 * time.Hour
	// CheckTimeout is the longest time of a check.
	CheckTimeout = time.Minute
	// DownloadTimeout is the longest time of a download and its install.
	DownloadTimeout = 30 * time.Minute
	// MarkerFile is the name of the file in the state folder that tells
	// the next start of the app that it was updated.
	MarkerFile = "desktop-update.json"
	// maxMarker is the largest marker file in bytes that AfterUpdate
	// reads.
	maxMarker = 4 << 10
	// maxShownNotes is the longest release notes text in bytes that the
	// status gives.
	maxShownNotes = 8 << 10
	// maxMessage is the longest message in bytes that the status gives.
	maxMessage = 600
)

// Errors of the Manager. Package services gives each one a code for the
// front end.
var (
	// ErrNoKey tells that the build has no release key.
	ErrNoKey = errors.New("this build has no release key, so updates are off")
	// ErrOff tells that updates are off.
	ErrOff = errors.New("updates are off")
	// ErrBusy tells that a check or a download runs.
	ErrBusy = errors.New("a check or a download of an update runs")
	// ErrNoUpdate tells that no update waits for an install.
	ErrNoUpdate = errors.New("no update is available; check for updates first")
	// ErrChannelChanged tells that the channel changed after the check.
	ErrChannelChanged = errors.New("the update channel changed after the check; check for updates again")
	// ErrNotInstallable tells that the app cannot replace its own files.
	ErrNotInstallable = errors.New("the app cannot replace its own files; install the new version in the same way as this one")
	// ErrNotReady tells that no installed update waits for a restart.
	ErrNotReady = errors.New("no update is ready; install the update first")
	// ErrReady tells that an installed update waits for a restart.
	ErrReady = errors.New("an update is ready; restart the app to use it")
)

// The states of the status. They are the states of the Wails updater,
// and StateOff.
const (
	StateOff         = "off"
	StateIdle        = string(updater.StateIdle)
	StateChecking    = string(updater.StateChecking)
	StateUpToDate    = string(updater.StateUpToDate)
	StateAvailable   = string(updater.StateAvailable)
	StateDownloading = string(updater.StateDownloading)
	StateVerifying   = string(updater.StateVerifying)
	StateInstalling  = string(updater.StateInstalling)
	StateReady       = string(updater.StateReady)
	StateError       = string(updater.StateError)
)

// Engine is the part of the Wails updater (*updater.Updater, app.Updater)
// that the Manager uses.
type Engine interface {
	Init(cfg updater.Config) error
	Check(ctx context.Context) (*updater.Release, error)
	DownloadAndInstall(ctx context.Context) error
	Restart(ctx context.Context) error
	State() updater.State
}

// Release is a new version that a check found.
type Release struct {
	// Version is the version of the release.
	Version string `json:"version"`
	// Channel is the channel of the release.
	Channel string `json:"channel"`
	// Notes are the release notes. They come from the update server: show
	// them only as text. They can have line feeds.
	Notes string `json:"notes,omitempty"`
	// PublishedAt is the publication time (RFC 3339), if the manifest
	// gives it.
	PublishedAt string `json:"published_at,omitempty"`
	// Size is the size of the download in bytes.
	Size int64 `json:"size"`
}

// Progress is the progress of a download.
type Progress struct {
	Written int64 `json:"written"`
	Total   int64 `json:"total"`
}

// Status is the state of the updater for the front end.
type Status struct {
	// Enabled tells that this build can look for updates: it has a
	// release key and a release version.
	Enabled bool `json:"enabled"`
	// State is off, idle, checking, up-to-date, available, downloading,
	// verifying, installing, ready or error.
	State string `json:"state"`
	// Message tells why updates are off, or what went wrong in the last
	// step.
	Message string `json:"message,omitempty"`
	// Channel is the update channel: stable, beta or off.
	Channel string `json:"channel"`
	// Current is the version of this app.
	Current string `json:"current"`
	// Release is the new version that the last check found.
	Release *Release `json:"release,omitempty"`
	// CanInstall tells that the app can install an update itself. When it
	// is false, the app only shows that an update exists.
	CanInstall bool `json:"can_install"`
	// InstallNote tells why the app cannot install an update itself.
	InstallNote string `json:"install_note,omitempty"`
	// Progress is the progress of the download.
	Progress *Progress `json:"progress,omitempty"`
	// CheckedAt is the time of the last check (RFC 3339).
	CheckedAt string `json:"checked_at,omitempty"`
	// ReleasesURL is the page of the releases, for a manual install.
	ReleasesURL string `json:"releases_url"`
}

// Options configure a Manager.
type Options struct {
	// Engine is the Wails updater (app.Updater). Required.
	Engine Engine
	// Version is the version of the app.
	Version string
	// PublicKey is the public release key. Nil: updates are off.
	PublicKey ed25519.PublicKey
	// Channel returns the update channel of the preferences. Nil: stable.
	Channel func() string
	// URL is the manifest URL with {{channel}}. Empty: DefaultURL. It
	// must be an https URL.
	URL string
	// HTTPClient is the base of the HTTP client. Nil: a client with the
	// proxy of the environment.
	HTTPClient *http.Client
	// Installable tells if the app can replace its own files, and why
	// not. Nil: Installable of this package for os.Executable.
	Installable func() (bool, string)
	// StateDir is the folder of MarkerFile. Empty: no marker.
	StateDir string
	// OnAvailable is called when an automatic check finds a version that
	// it did not find before in this run of the app. It must not block.
	OnAvailable func(Release)
	// Logger gets the results of the automatic checks. Nil: no log.
	Logger *slog.Logger
	// Now returns the time. Nil: time.Now.
	Now func() time.Time
	// FirstCheck is the time to the first automatic check. Zero:
	// DefaultFirstCheck.
	FirstCheck time.Duration
	// Interval is the time between automatic checks. Zero:
	// DefaultInterval.
	Interval time.Duration
	// Platform and Arch are the platform and the architecture of the
	// artefact. Empty: runtime.GOOS and runtime.GOARCH.
	Platform string
	Arch     string
}

// Manager looks for updates and installs them. It is safe for concurrent
// use.
type Manager struct {
	o        Options
	prov     *provider
	enabled  bool
	offWhy   string
	canInst  bool
	instNote string

	mu        sync.Mutex
	busy      bool
	runCtx    context.Context
	release   *Release
	message   string
	progress  *Progress
	checkedAt time.Time
	notified  string
}

// New makes a Manager. When the build has a release key and a release
// version, New configures the Wails updater, with no window and no
// automatic checks of its own. Otherwise New leaves the Wails updater
// unconfigured, so that nothing can install an update.
func New(o Options) (*Manager, error) {
	if o.Engine == nil {
		return nil, errors.New("update: the Wails updater is not set")
	}
	if o.URL == "" {
		o.URL = DefaultURL
	}
	if u, err := url.Parse(strings.ReplaceAll(o.URL, "{{channel}}", ChannelStable)); err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("update: the manifest URL must be an https URL")
	}
	if o.Channel == nil {
		o.Channel = func() string { return ChannelStable }
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.FirstCheck <= 0 {
		o.FirstCheck = DefaultFirstCheck
	}
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	if o.Platform == "" {
		o.Platform = runtime.GOOS
	}
	if o.Arch == "" {
		o.Arch = runtime.GOARCH
	}
	if o.Installable == nil {
		o.Installable = func() (bool, string) {
			exe, err := os.Executable()
			if err != nil {
				return false, "The app cannot find its own program file."
			}
			return Installable(runtime.GOOS, exe)
		}
	}
	m := &Manager{o: o}
	switch {
	case len(o.PublicKey) != ed25519.PublicKeySize:
		m.offWhy = "This build has no release key, so the app does not look for updates. Install new versions in the same way that you installed this one."
	case !ValidVersion(o.Version):
		m.offWhy = fmt.Sprintf("This build has the version %q, which is not a release version, so the app does not look for updates.", security.CleanText(o.Version, MaxVersion))
	default:
		m.enabled = true
	}
	if !m.enabled {
		return m, nil
	}
	m.canInst, m.instNote = o.Installable()
	m.prov = &provider{
		url:      o.URL,
		pub:      o.PublicKey,
		client:   newHTTPClient(o.HTTPClient),
		channel:  o.Channel,
		progress: m.setProgress,
	}
	err := o.Engine.Init(updater.Config{
		CurrentVersion: o.Version,
		Providers:      []updater.Provider{m.prov},
		PublicKey:      o.PublicKey,
		Platform:       o.Platform,
		Arch:           o.Arch,
		Window:         updater.WindowNone,
	})
	if err != nil {
		return nil, fmt.Errorf("update: %w", err)
	}
	return m, nil
}

// Enabled tells that this build can look for updates.
func (m *Manager) Enabled() bool { return m.enabled }

// channel returns the update channel of the preferences.
func (m *Manager) channel() string {
	switch c := m.o.Channel(); c {
	case ChannelStable, ChannelBeta:
		return c
	default:
		return ChannelOff
	}
}

func (m *Manager) setProgress(written, total int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.progress = &Progress{Written: written, Total: total}
}

// Status returns the state of the updater.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *Manager) statusLocked() Status {
	st := Status{
		Enabled:     m.enabled,
		Channel:     m.channel(),
		Current:     security.CleanText(m.o.Version, MaxVersion),
		CanInstall:  m.canInst,
		InstallNote: m.instNote,
		ReleasesURL: ReleasesURL,
	}
	if !m.enabled {
		st.State = StateOff
		st.Message = m.offWhy
		st.CanInstall = false
		st.InstallNote = ""
		return st
	}
	engine := m.o.Engine.State()
	if st.Channel == ChannelOff && !installStarted(engine) {
		st.State = StateOff
		st.Message = "The update channel is off, so the app does not look for updates. To look for updates, select the stable or the beta channel."
	} else {
		// An install that the user started goes on, and Restart stays
		// available, also when the user sets the channel to off.
		st.State = string(engine)
		st.Message = m.message
	}
	if m.release != nil {
		r := *m.release
		st.Release = &r
	}
	if m.progress != nil && (st.State == StateDownloading || st.State == StateVerifying || st.State == StateInstalling) {
		p := *m.progress
		st.Progress = &p
	}
	if !m.checkedAt.IsZero() {
		st.CheckedAt = m.checkedAt.UTC().Format(time.RFC3339)
	}
	return st
}

// installStarted tells if the Wails updater downloads, checks or
// installs an update, or has an installed update that waits for a
// restart.
func installStarted(s updater.State) bool {
	switch s {
	case updater.StateDownloading, updater.StateVerifying, updater.StateInstalling, updater.StateReady:
		return true
	}
	return false
}

// Check looks for a new version on the channel of the preferences. It
// never downloads the artefact.
func (m *Manager) Check(ctx context.Context) (Status, error) {
	_, err := m.check(ctx)
	return m.Status(), err
}

// check runs one check. It returns the release that it found, or nil.
func (m *Manager) check(ctx context.Context) (*Release, error) {
	if !m.enabled {
		return nil, ErrNoKey
	}
	channel := m.channel()
	if channel == ChannelOff {
		return nil, ErrOff
	}
	m.mu.Lock()
	if m.busy {
		m.mu.Unlock()
		return nil, ErrBusy
	}
	if m.o.Engine.State() == updater.StateReady {
		m.mu.Unlock()
		return nil, ErrReady
	}
	m.busy = true
	m.message = ""
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	rel, err := m.o.Engine.Check(ctx)
	if perr := m.prov.takeErr(); perr != nil && err != nil {
		err = perr
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.busy = false
	m.checkedAt = m.o.Now()
	m.progress = nil
	if err != nil {
		m.release = nil
		m.message = "The check for updates failed: " + security.CleanText(err.Error(), maxMessage)
		return nil, err
	}
	if rel == nil {
		m.release = nil
		return nil, nil
	}
	m.release = &Release{
		Version: rel.Version,
		Channel: rel.Channel,
		Notes:   cleanNotes(rel.Notes, maxShownNotes),
		Size:    rel.Artifact.Size,
	}
	if !rel.PublishedAt.IsZero() {
		m.release.PublishedAt = rel.PublishedAt.UTC().Format(time.RFC3339)
	}
	r := *m.release
	return &r, nil
}

// Install downloads, checks and installs the release that the last check
// found. It returns when the download starts; Status shows the progress.
// After the install, Restart starts the new version.
func (m *Manager) Install(ctx context.Context) (Status, error) {
	if !m.enabled {
		return m.Status(), ErrNoKey
	}
	channel := m.channel()
	if channel == ChannelOff {
		return m.Status(), ErrOff
	}
	if !m.canInst {
		return m.Status(), ErrNotInstallable
	}
	m.mu.Lock()
	switch state := m.o.Engine.State(); {
	case m.busy:
		m.mu.Unlock()
		return m.Status(), ErrBusy
	case state == updater.StateReady:
		m.mu.Unlock()
		return m.Status(), ErrReady
	case m.release == nil || (state != updater.StateAvailable && state != updater.StateError):
		m.mu.Unlock()
		return m.Status(), ErrNoUpdate
	case m.release.Channel != channel:
		m.mu.Unlock()
		return m.Status(), ErrChannelChanged
	}
	m.busy = true
	m.message = ""
	m.progress = &Progress{Total: m.release.Size}
	base := m.runCtx
	m.mu.Unlock()

	if base == nil {
		base = context.Background()
	}
	dctx, cancel := context.WithTimeout(base, DownloadTimeout)
	done := make(chan struct{})
	go func() {
		defer cancel()
		defer close(done)
		err := m.o.Engine.DownloadAndInstall(dctx)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.busy = false
		if err != nil {
			m.message = "The install of the update failed: " + security.CleanText(err.Error(), maxMessage)
			if m.o.Logger != nil {
				m.o.Logger.Info("The install of the update failed.", "error", security.CleanText(err.Error(), maxMessage))
			}
		}
	}()
	// Wait a short time, so that the status shows that the download
	// started.
	select {
	case <-done:
	case <-time.After(50 * time.Millisecond):
	case <-ctx.Done():
	}
	return m.Status(), nil
}

// marker is the content of MarkerFile.
type marker struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Restart starts the installed update: the Wails updater starts a helper
// that replaces the files of the app when the app ends, and then ends
// the app. The helper starts the new version.
func (m *Manager) Restart(ctx context.Context) error {
	if !m.enabled {
		return ErrNoKey
	}
	m.mu.Lock()
	if m.o.Engine.State() != updater.StateReady || m.release == nil {
		m.mu.Unlock()
		return ErrNotReady
	}
	to := m.release.Version
	m.mu.Unlock()
	path := m.markerPath()
	if path != "" {
		data, _ := json.Marshal(marker{From: m.o.Version, To: to})
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
			_ = writeFile(path, data)
		}
	}
	if err := m.o.Engine.Restart(ctx); err != nil {
		if path != "" {
			_ = os.Remove(path)
		}
		return err
	}
	return nil
}

func (m *Manager) markerPath() string {
	if m.o.StateDir == "" {
		return ""
	}
	return filepath.Join(m.o.StateDir, MarkerFile)
}

// AfterUpdate tells if this run of the app is the first run after an
// update by Restart. It removes the marker, so it returns true only once.
// from is the old version.
func (m *Manager) AfterUpdate() (from string, ok bool) {
	path := m.markerPath()
	if path == "" {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxMarker+1))
	_ = f.Close()
	_ = os.Remove(path)
	if err != nil || len(data) > maxMarker {
		return "", false
	}
	var mk marker
	if json.Unmarshal(data, &mk) != nil || mk.To != m.o.Version || !ValidVersion(mk.From) {
		return "", false
	}
	return mk.From, true
}

// Run makes the automatic checks until ctx ends: the first one after
// FirstCheck, then one each Interval. A check that finds a new version
// calls OnAvailable once for each version. Install uses ctx for its
// downloads.
func (m *Manager) Run(ctx context.Context) {
	m.mu.Lock()
	m.runCtx = ctx
	m.mu.Unlock()
	if !m.enabled {
		return
	}
	t := time.NewTimer(m.o.FirstCheck)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.autoCheck(ctx)
		t.Reset(m.o.Interval)
	}
}

// autoCheck runs an automatic check. It does nothing when the channel is
// off, or when a check, a download or a restart waits.
func (m *Manager) autoCheck(ctx context.Context) {
	if m.channel() == ChannelOff {
		return
	}
	rel, err := m.check(ctx)
	switch {
	case errors.Is(err, ErrBusy), errors.Is(err, ErrReady), errors.Is(err, ErrOff):
		return
	case err != nil:
		if m.o.Logger != nil {
			m.o.Logger.Info("The check for updates failed.", "error", security.CleanText(err.Error(), maxMessage))
		}
		return
	case rel == nil:
		return
	}
	m.mu.Lock()
	first := m.notified != rel.Version
	m.notified = rel.Version
	m.mu.Unlock()
	if first {
		if m.o.Logger != nil {
			m.o.Logger.Info("An update of the app is available.", "version", rel.Version, "channel", rel.Channel)
		}
		if m.o.OnAvailable != nil {
			m.o.OnAvailable(*rel)
		}
	}
}

// cleanNotes makes release notes safe to show as text. It keeps line
// feeds, changes tabs to spaces, and replaces the other control
// characters, the bidi controls and bad UTF-8 with spaces. It cuts the
// text to at most max bytes and then adds "...".
func cleanNotes(s string, max int) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		switch {
		case r == '\n':
		case r == utf8.RuneError && size <= 1, unicode.IsControl(r), r == '\u2028', r == '\u2029',
			unicode.Is(unicode.Bidi_Control, r):
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// writeFile writes data to a new file next to path, and then renames it
// to path.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
