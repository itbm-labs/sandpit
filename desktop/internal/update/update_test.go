package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/updater"
)

// fakeHost is the host of a real Wails updater in the tests.
type fakeHost struct{ quits atomic.Int32 }

func (*fakeHost) Emit(string, ...any) bool                              { return true }
func (*fakeHost) OnEvent(string, func(any)) func()                      { return func() {} }
func (*fakeHost) OpenWindow(updater.WindowOptions) updater.WindowHandle { return nil }
func (h *fakeHost) Quit()                                               { h.quits.Add(1) }

// testKey returns a release key from a fixed seed.
func testKey(seed byte) (ed25519.PublicKey, ed25519.PrivateKey) {
	s := make([]byte, ed25519.SeedSize)
	for i := range s {
		s[i] = seed
	}
	priv := ed25519.NewKeyFromSeed(s)
	return priv.Public().(ed25519.PublicKey), priv
}

// server is an update server over TLS. It serves the manifests of the
// channels and the artefacts, and counts the requests.
type server struct {
	*httptest.Server
	mu        sync.Mutex
	manifests map[string][]byte
	files     map[string][]byte
	manReqs   atomic.Int32
	fileReqs  atomic.Int32
	extra     func(w http.ResponseWriter, r *http.Request) bool
}

func newServer(t *testing.T) *server {
	t.Helper()
	s := &server{manifests: map[string][]byte{}, files: map[string][]byte{}}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.extra != nil && s.extra(w, r) {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if name, ok := strings.CutPrefix(r.URL.Path, "/desktop-updates/"); ok {
			s.manReqs.Add(1)
			data, ok := s.manifests[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(data)
			return
		}
		if name, ok := strings.CutPrefix(r.URL.Path, "/dl/"); ok {
			s.fileReqs.Add(1)
			data, ok := s.files[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *server) setManifest(t *testing.T, channel string, m any) {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.manifests[channel+".json"] = data
}

func (s *server) setFile(name string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[name] = data
}

// release makes a signed manifest of one Linux artefact with the data
// payload, served by s at /dl/<name>.
func (s *server) release(t *testing.T, key ed25519.PrivateKey, channel, version string, payload []byte) *Manifest {
	t.Helper()
	name := "sandpit-desktop-" + version
	s.setFile(name, payload)
	m := &Manifest{
		SchemaVersion: SchemaVersion,
		Version:       version,
		Channel:       channel,
		Notes:         "New:\r\n- faster\ttabs\u202e\n",
		PublishedAt:   "2026-12-01T10:00:00Z",
	}
	a := Artifact{URL: s.URL + "/dl/" + name, Filename: name, Size: int64(len(payload)), Platform: "linux", Arch: "amd64"}
	sum := sha256.Sum256(payload)
	if err := m.SignArtifact(key, &a, sum[:]); err != nil {
		t.Fatal(err)
	}
	m.Artifacts = []Artifact{a}
	return m
}

// testManager makes a Manager with a real Wails updater for s.
type testManager struct {
	*Manager
	engine  *updater.Updater
	host    *fakeHost
	channel atomic.Value
}

func newTestManager(t *testing.T, s *server, pub ed25519.PublicKey, mod func(*Options)) *testManager {
	t.Helper()
	tm := &testManager{host: &fakeHost{}}
	tm.channel.Store(ChannelStable)
	tm.engine = updater.New(tm.host)
	o := Options{
		Engine:      tm.engine,
		Version:     "0.4.0",
		PublicKey:   pub,
		Channel:     func() string { return tm.channel.Load().(string) },
		URL:         s.URL + "/desktop-updates/{{channel}}.json",
		HTTPClient:  s.Client(),
		Installable: func() (bool, string) { return true, "" },
		StateDir:    t.TempDir(),
		Platform:    "linux",
		Arch:        "amd64",
	}
	if mod != nil {
		mod(&o)
	}
	m, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	tm.Manager = m
	t.Cleanup(func() {
		// The Wails updater keeps the download next to the test program.
		if p := tm.engine.DownloadedPath(); p != "" {
			_ = os.RemoveAll(filepath.Dir(p))
		}
	})
	return tm
}

// waitState waits until the state of m is one of states.
func waitState(t *testing.T, m *Manager, states ...string) Status {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := m.Status()
		for _, s := range states {
			if st.State == s {
				return st
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("state %q (%s), want one of %v", st.State, st.Message, states)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRoundTrip(t *testing.T) {
	pub, priv := testKey(1)
	s := newServer(t)
	payload := []byte("#!/bin/sh\necho new version\n")
	s.setManifest(t, ChannelStable, s.release(t, priv, ChannelStable, "0.5.0", payload))
	m := newTestManager(t, s, pub, nil)

	st := m.Status()
	if !st.Enabled || st.State != StateIdle || st.Channel != ChannelStable || st.Current != "0.4.0" || !st.CanInstall || st.ReleasesURL != ReleasesURL {
		t.Fatalf("status before the check = %+v", st)
	}
	st, err := m.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if st.State != StateAvailable || st.Release == nil || st.Release.Version != "0.5.0" || st.Release.Channel != ChannelStable ||
		st.Release.Size != int64(len(payload)) || st.Release.PublishedAt != "2026-12-01T10:00:00Z" || st.CheckedAt == "" {
		t.Fatalf("status after the check = %+v", st)
	}
	if st.Release.Notes != "New:\n- faster tabs" {
		t.Errorf("notes = %q", st.Release.Notes)
	}
	if n := s.fileReqs.Load(); n != 0 {
		t.Errorf("the check downloaded the artefact %d times", n)
	}

	if _, err := m.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	st = waitState(t, m.Manager, StateReady, StateError)
	if st.State != StateReady {
		t.Fatalf("state after the install = %+v", st)
	}
	got, err := os.ReadFile(m.engine.DownloadedPath())
	if err != nil || string(got) != string(payload) {
		t.Fatalf("staged file = %q, %v", got, err)
	}
	if _, err := m.Check(context.Background()); !errors.Is(err, ErrReady) {
		t.Errorf("a check after the install: %v, want ErrReady", err)
	}
	if _, err := m.Install(context.Background()); !errors.Is(err, ErrReady) {
		t.Errorf("a second install: %v, want ErrReady", err)
	}
}

func TestUpToDate(t *testing.T) {
	pub, priv := testKey(1)
	s := newServer(t)
	s.setManifest(t, ChannelStable, s.release(t, priv, ChannelStable, "0.4.0", []byte("same")))
	m := newTestManager(t, s, pub, nil)
	st, err := m.Check(context.Background())
	if err != nil || st.State != StateUpToDate || st.Release != nil {
		t.Fatalf("Check = %+v, %v", st, err)
	}
	if _, err := m.Install(context.Background()); !errors.Is(err, ErrNoUpdate) {
		t.Errorf("Install: %v, want ErrNoUpdate", err)
	}
	// No manifest on the channel: up to date.
	m.channel.Store(ChannelBeta)
	st, err = m.Check(context.Background())
	if err != nil || st.State != StateUpToDate {
		t.Fatalf("Check with no manifest = %+v, %v", st, err)
	}
}

func TestNoKey(t *testing.T) {
	_, priv := testKey(1)
	s := newServer(t)
	s.setManifest(t, ChannelStable, s.release(t, priv, ChannelStable, "0.5.0", []byte("x")))
	m := newTestManager(t, s, nil, nil)
	st := m.Status()
	if st.Enabled || st.State != StateOff || !strings.Contains(st.Message, "no release key") || st.CanInstall {
		t.Fatalf("status = %+v", st)
	}
	if _, err := m.Check(context.Background()); !errors.Is(err, ErrNoKey) {
		t.Errorf("Check: %v, want ErrNoKey", err)
	}
	if _, err := m.Install(context.Background()); !errors.Is(err, ErrNoKey) {
		t.Errorf("Install: %v, want ErrNoKey", err)
	}
	if err := m.Restart(context.Background()); !errors.Is(err, ErrNoKey) {
		t.Errorf("Restart: %v, want ErrNoKey", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Run(ctx)
	if n := s.manReqs.Load() + s.fileReqs.Load(); n != 0 {
		t.Errorf("the app made %d requests with no key", n)
	}
	// The Wails updater stays unconfigured, so it cannot install an
	// unsigned release.
	if st := m.engine.State(); st != updater.StateUnconfigured {
		t.Errorf("Wails updater state = %q, want unconfigured", st)
	}
	if _, err := m.engine.Check(context.Background()); !errors.Is(err, updater.ErrNotConfigured) {
		t.Errorf("Wails Check: %v", err)
	}
}

func TestWrongKey(t *testing.T) {
	pub, _ := testKey(1)
	_, other := testKey(2)
	s := newServer(t)
	s.setManifest(t, ChannelStable, s.release(t, other, ChannelStable, "0.5.0", []byte("payload")))
	m := newTestManager(t, s, pub, nil)
	st, err := m.Check(context.Background())
	if err == nil || st.State != StateError || st.Release != nil || !strings.Contains(st.Message, "release key") {
		t.Fatalf("Check = %+v, %v", st, err)
	}
	if _, err := m.Install(context.Background()); !errors.Is(err, ErrNoUpdate) {
		t.Errorf("Install: %v, want ErrNoUpdate", err)
	}
	if n := s.fileReqs.Load(); n != 0 {
		t.Errorf("the app downloaded an artefact %d times", n)
	}
}

// TestWrongStatementKey: the artefact signature agrees with the key, but
// the statement signature comes from another key.
func TestWrongStatementKey(t *testing.T) {
	pub, priv := testKey(1)
	_, other := testKey(2)
	s := newServer(t)
	man := s.release(t, priv, ChannelStable, "0.5.0", []byte("payload"))
	bad := s.release(t, other, ChannelStable, "0.5.0", []byte("payload"))
	man.Metadata = bad.Metadata
	s.setManifest(t, ChannelStable, man)
	m := newTestManager(t, s, pub, nil)
	if st, err := m.Check(context.Background()); err == nil || !strings.Contains(st.Message, "release signature") {
		t.Fatalf("Check = %+v, %v", st, err)
	}
}

func TestOtherChannel(t *testing.T) {
	pub, priv := testKey(1)
	s := newServer(t)
	m := newTestManager(t, s, pub, nil)
	m.channel.Store(ChannelBeta)

	// A stable manifest at the beta address: the endpoint provider of
	// Wails sees no update for the beta channel.
	s.setManifest(t, ChannelBeta, s.release(t, priv, ChannelStable, "0.5.0", []byte("x")))
	st, err := m.Check(context.Background())
	if err != nil || st.State != StateUpToDate || st.Release != nil {
		t.Fatalf("stable manifest on beta: %+v, %v", st, err)
	}

	// A manifest that names no channel.
	man := s.release(t, priv, ChannelBeta, "0.5.0-beta.1", []byte("x"))
	man.Channel = ""
	s.setManifest(t, ChannelBeta, man)
	if st, err := m.Check(context.Background()); err == nil || st.State != StateError || !strings.Contains(st.Message, "not for the beta channel") {
		t.Fatalf("manifest with no channel: %+v, %v", st, err)
	}

	// A stable release that the manifest gives as beta: the statement
	// names the stable channel.
	man = s.release(t, priv, ChannelStable, "0.5.0", []byte("x"))
	man.Channel = ChannelBeta
	s.setManifest(t, ChannelBeta, man)
	if st, err := m.Check(context.Background()); err == nil || !strings.Contains(st.Message, "release signature") {
		t.Fatalf("relabelled manifest: %+v, %v", st, err)
	}
	if n := s.fileReqs.Load(); n != 0 {
		t.Errorf("the app downloaded an artefact %d times", n)
	}
}

func TestChangedVersion(t *testing.T) {
	pub, priv := testKey(1)
	s := newServer(t)
	man := s.release(t, priv, ChannelStable, "0.3.0", []byte("old"))
	man.Version = "9.9.9"
	s.setManifest(t, ChannelStable, man)
	m := newTestManager(t, s, pub, nil)
	if st, err := m.Check(context.Background()); err == nil || st.Release != nil {
		t.Fatalf("Check = %+v, %v", st, err)
	}
	// Changed notes also break the statement.
	man = s.release(t, priv, ChannelStable, "0.5.0", []byte("new"))
	man.Notes = "Install this other thing."
	s.setManifest(t, ChannelStable, man)
	if st, err := m.Check(context.Background()); err == nil || st.Release != nil {
		t.Fatalf("Check with changed notes = %+v, %v", st, err)
	}
}

func TestInsecureArtifactURL(t *testing.T) {
	pub, priv := testKey(1)
	s := newServer(t)
	man := s.release(t, priv, ChannelStable, "0.5.0", []byte("x"))
	man.Artifacts[0].URL = strings.Replace(man.Artifacts[0].URL, "https://", "http://", 1)
	s.setManifest(t, ChannelStable, man)
	m := newTestManager(t, s, pub, nil)
	if st, err := m.Check(context.Background()); err == nil || !strings.Contains(st.Message, "https") {
		t.Fatalf("Check = %+v, %v", st, err)
	}
}

func TestDownloadRefused(t *testing.T) {
	pub, priv := testKey(1)
	cases := []struct {
		name   string
		served []byte
		want   string
	}{
		{"more bytes", []byte("payload and more"), "more bytes"},
		{"other bytes", []byte("PAYLOAD"), "digest"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newServer(t)
			s.setManifest(t, ChannelStable, s.release(t, priv, ChannelStable, "0.5.0", []byte("payload")))
			s.setFile("sandpit-desktop-0.5.0", c.served)
			m := newTestManager(t, s, pub, nil)
			if _, err := m.Check(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			st := waitState(t, m.Manager, StateReady, StateError)
			if st.State != StateError || !strings.Contains(st.Message, c.want) {
				t.Fatalf("status = %+v", st)
			}
			if p := m.engine.DownloadedPath(); p != "" {
				t.Errorf("the updater staged %s", p)
			}
			if err := m.Restart(context.Background()); !errors.Is(err, ErrNotReady) {
				t.Errorf("Restart: %v, want ErrNotReady", err)
			}
		})
	}
}

func TestRedirects(t *testing.T) {
	pub, priv := testKey(1)
	s := newServer(t)
	man := s.release(t, priv, ChannelStable, "0.5.0", []byte("payload"))
	man.Artifacts[0].URL = s.URL + "/redirect?token=SECRET1"
	// The URL is part of no signature, so the change keeps the
	// signatures good.
	s.setManifest(t, ChannelStable, man)
	var target atomic.Value
	s.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/redirect" {
			return false
		}
		http.Redirect(w, r, target.Load().(string), http.StatusFound)
		return true
	}
	for _, c := range []struct{ to, want string }{
		{"http://example.com/file?sig=SECRET2", "not https"},
		{"https://127.0.0.1:1/file?sig=SECRET2", "cannot get the artefact from 127.0.0.1"},
	} {
		target.Store(c.to)
		m := newTestManager(t, s, pub, nil)
		if _, err := m.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Install(context.Background()); err != nil {
			t.Fatal(err)
		}
		st := waitState(t, m.Manager, StateReady, StateError)
		if st.State != StateError || !strings.Contains(st.Message, c.want) || strings.Contains(st.Message, "SECRET") {
			t.Fatalf("redirect to %s: status = %+v", c.to, st)
		}
	}
}

func TestManifestFetchErrorHidesQuery(t *testing.T) {
	pub, _ := testKey(1)
	s := newServer(t)
	m := newTestManager(t, s, pub, func(o *Options) {
		o.URL = "https://127.0.0.1:1/{{channel}}.json?token=SECRET"
	})
	st, err := m.Check(context.Background())
	if err == nil || st.State != StateError || strings.Contains(st.Message, "SECRET") || strings.Contains(err.Error(), "SECRET") ||
		!strings.Contains(st.Message, "cannot get the update manifest from 127.0.0.1") {
		t.Fatalf("Check = %+v, %v", st, err)
	}
}

func TestNotInstallable(t *testing.T) {
	pub, priv := testKey(1)
	s := newServer(t)
	s.setManifest(t, ChannelStable, s.release(t, priv, ChannelStable, "0.5.0", []byte("x")))
	m := newTestManager(t, s, pub, func(o *Options) {
		o.Installable = func() (bool, string) { return false, "use the package manager" }
	})
	st, err := m.Check(context.Background())
	if err != nil || st.State != StateAvailable || st.CanInstall || st.InstallNote != "use the package manager" {
		t.Fatalf("Check = %+v, %v", st, err)
	}
	if _, err := m.Install(context.Background()); !errors.Is(err, ErrNotInstallable) {
		t.Errorf("Install: %v, want ErrNotInstallable", err)
	}
	if n := s.fileReqs.Load(); n != 0 {
		t.Errorf("the app downloaded an artefact %d times", n)
	}
}

func TestChannelOffAndChanged(t *testing.T) {
	pub, priv := testKey(1)
	s := newServer(t)
	s.setManifest(t, ChannelStable, s.release(t, priv, ChannelStable, "0.5.0", []byte("x")))
	m := newTestManager(t, s, pub, nil)

	m.channel.Store(ChannelOff)
	st, err := m.Check(context.Background())
	if !errors.Is(err, ErrOff) || st.State != StateOff || st.Channel != ChannelOff || !strings.Contains(st.Message, "channel is off") {
		t.Fatalf("Check with channel off = %+v, %v", st, err)
	}
	m.channel.Store("nightly")
	if _, err := m.Check(context.Background()); !errors.Is(err, ErrOff) {
		t.Errorf("Check with an unknown channel: %v, want ErrOff", err)
	}
	if n := s.manReqs.Load(); n != 0 {
		t.Errorf("the app made %d requests with the channel off", n)
	}

	m.channel.Store(ChannelStable)
	if _, err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.channel.Store(ChannelBeta)
	if _, err := m.Install(context.Background()); !errors.Is(err, ErrChannelChanged) {
		t.Errorf("Install after a channel change: %v, want ErrChannelChanged", err)
	}
	m.channel.Store(ChannelOff)
	if _, err := m.Install(context.Background()); !errors.Is(err, ErrOff) {
		t.Errorf("Install with the channel off: %v, want ErrOff", err)
	}
}

func TestRun(t *testing.T) {
	pub, priv := testKey(1)
	s := newServer(t)
	s.setManifest(t, ChannelStable, s.release(t, priv, ChannelStable, "0.5.0", []byte("x")))
	found := make(chan Release, 4)
	m := newTestManager(t, s, pub, func(o *Options) {
		o.FirstCheck = time.Millisecond
		o.Interval = 10 * time.Millisecond
		o.OnAvailable = func(r Release) { found <- r }
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Run(ctx)
	}()
	select {
	case r := <-found:
		if r.Version != "0.5.0" || r.Channel != ChannelStable {
			t.Errorf("release = %+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no automatic check found the update")
	}
	// Later checks find the same version and do not call OnAvailable.
	for s.manReqs.Load() < 4 {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	select {
	case r := <-found:
		t.Errorf("OnAvailable called again for %+v", r)
	default:
	}
	if n := s.fileReqs.Load(); n != 0 {
		t.Errorf("an automatic check downloaded the artefact %d times", n)
	}
}

// fakeEngine is an Engine for the tests of Restart.
type fakeEngine struct {
	mu         sync.Mutex
	cfg        *updater.Config
	state      updater.State
	release    *updater.Release
	restarts   int
	restartErr error
}

func (e *fakeEngine) Init(cfg updater.Config) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg = &cfg
	e.state = updater.StateIdle
	return nil
}

func (e *fakeEngine) Check(context.Context) (*updater.Release, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state = updater.StateAvailable
	return e.release, nil
}

func (e *fakeEngine) DownloadAndInstall(context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state = updater.StateReady
	return nil
}

func (e *fakeEngine) Restart(context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.restarts++
	return e.restartErr
}

func (e *fakeEngine) State() updater.State {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state
}

func TestNewConfig(t *testing.T) {
	pub, _ := testKey(1)
	e := &fakeEngine{}
	if _, err := New(Options{Engine: e, Version: "1.0.0", PublicKey: pub, URL: "http://example.com/{{channel}}.json"}); err == nil {
		t.Error("New takes an http manifest URL")
	}
	if _, err := New(Options{Version: "1.0.0", PublicKey: pub}); err == nil {
		t.Error("New takes no engine")
	}
	m, err := New(Options{Engine: e, Version: "dev", PublicKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.Enabled || st.State != StateOff || !strings.Contains(st.Message, "not a release version") || e.cfg != nil {
		t.Errorf("status of a dev build = %+v, engine config %+v", st, e.cfg)
	}
	m, err = New(Options{Engine: e, Version: "1.0.0", PublicKey: pub, Installable: func() (bool, string) { return true, "" }})
	if err != nil {
		t.Fatal(err)
	}
	c := e.cfg
	if c == nil || c.CurrentVersion != "1.0.0" || string(c.PublicKey) != string(pub) || c.Window != updater.WindowNone ||
		c.CheckInterval != 0 || len(c.Providers) != 1 || c.Providers[0].Name() != providerName {
		t.Fatalf("engine config = %+v", c)
	}
	if !m.Enabled() || m.Status().Channel != ChannelStable {
		t.Errorf("status = %+v", m.Status())
	}
}

func TestRestartAndAfterUpdate(t *testing.T) {
	pub, _ := testKey(1)
	dir := t.TempDir()
	e := &fakeEngine{release: &updater.Release{Version: "1.1.0", Channel: ChannelStable, Artifact: updater.Artifact{Size: 10}}}
	m, err := New(Options{Engine: e, Version: "1.0.0", PublicKey: pub, StateDir: dir, Installable: func() (bool, string) { return true, "" }})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Restart(context.Background()); !errors.Is(err, ErrNotReady) {
		t.Fatalf("Restart before the install: %v", err)
	}
	if _, err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitState(t, m, StateReady)

	e.restartErr = errors.New("cannot start the helper")
	if err := m.Restart(context.Background()); err == nil {
		t.Fatal("Restart hides the error of the engine")
	}
	if _, err := os.Stat(filepath.Join(dir, MarkerFile)); !os.IsNotExist(err) {
		t.Errorf("a failed restart keeps the marker: %v", err)
	}
	e.restartErr = nil
	if err := m.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.restarts != 2 {
		t.Errorf("restarts = %d", e.restarts)
	}

	// The old version runs again: the marker is not for it.
	old, _ := New(Options{Engine: &fakeEngine{}, Version: "1.0.0", PublicKey: pub, StateDir: dir})
	if err := m.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := old.AfterUpdate(); ok {
		t.Error("AfterUpdate is true for the old version")
	}
	if err := m.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	next, _ := New(Options{Engine: &fakeEngine{}, Version: "1.1.0", PublicKey: pub, StateDir: dir})
	from, ok := next.AfterUpdate()
	if !ok || from != "1.0.0" {
		t.Fatalf("AfterUpdate = %q, %v", from, ok)
	}
	if _, ok := next.AfterUpdate(); ok {
		t.Error("AfterUpdate is true a second time")
	}
	// A bad marker.
	if err := os.WriteFile(filepath.Join(dir, MarkerFile), []byte(strings.Repeat("x", maxMarker+10)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := next.AfterUpdate(); ok {
		t.Error("AfterUpdate takes a bad marker")
	}
}

// TestChannelOffAfterInstall: an installed update stays ready for a
// restart when the user sets the channel to off.
func TestChannelOffAfterInstall(t *testing.T) {
	pub, _ := testKey(1)
	var channel atomic.Value
	channel.Store(ChannelStable)
	e := &fakeEngine{release: &updater.Release{Version: "1.1.0", Channel: ChannelStable, Artifact: updater.Artifact{Size: 10}}}
	m, err := New(Options{
		Engine: e, Version: "1.0.0", PublicKey: pub, StateDir: t.TempDir(),
		Channel:     func() string { return channel.Load().(string) },
		Installable: func() (bool, string) { return true, "" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	channel.Store(ChannelOff)
	if st := m.Status(); st.State != StateOff || st.Channel != ChannelOff {
		t.Fatalf("status with the channel off before the install = %+v", st)
	}
	channel.Store(ChannelStable)
	if _, err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitState(t, m, StateReady)
	channel.Store(ChannelOff)
	st := m.Status()
	if st.State != StateReady || st.Channel != ChannelOff || st.Release == nil || st.Release.Version != "1.1.0" {
		t.Fatalf("status with the channel off after the install = %+v", st)
	}
	if err := m.Restart(context.Background()); err != nil {
		t.Fatalf("Restart with the channel off: %v", err)
	}
}

func TestCleanNotes(t *testing.T) {
	cases := map[string]string{
		"a\r\nb":                "a\nb",
		"tab\there":             "tab here",
		"bidi\u202egnirts":      "bidi gnirts",
		"\x00bad\xffutf8\n":     "bad utf8",
		strings.Repeat("é", 10): strings.Repeat("é", 5) + "...",
	}
	for in, want := range cases {
		max := 1 << 10
		if strings.HasPrefix(in, "é") {
			max = 11
		}
		if got := cleanNotes(in, max); got != want {
			t.Errorf("cleanNotes(%q) = %q, want %q", in, got, want)
		}
	}
}
