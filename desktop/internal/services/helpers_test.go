package services

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/opener"
	"github.com/itbm-labs/sandpit/desktop/internal/prefs"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// env is a set of services against the fake daemon, with fakes for the
// parts of the host.
type env struct {
	srv     *clienttest.Server
	set     *Set
	paths   paths.Paths
	dialogs *fakeDialogs
	windows *fakeWindows
	emitter *fakeEmitter
	auto    *fakeAutostart
	runner  *fakeRunner
	cli     *fakeCLI
	svc     *fakeManager

	mu   sync.Mutex
	urls []string
}

func newEnv(t *testing.T, mod ...func(*Deps)) *env {
	t.Helper()
	srv := clienttest.New(t)
	c, err := client.New(srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	e := &env{
		srv:     srv,
		paths:   paths.Paths{ConfigDir: filepath.Join(dir, "config"), DataDir: filepath.Join(dir, "data"), StateDir: filepath.Join(dir, "state"), RuntimeDir: filepath.Join(dir, "run")},
		dialogs: &fakeDialogs{},
		windows: &fakeWindows{},
		emitter: &fakeEmitter{},
		auto:    &fakeAutostart{},
		runner:  &fakeRunner{},
		cli:     &fakeCLI{},
		svc:     &fakeManager{kind: service.KindSystemd},
	}
	d := Deps{
		Client:  c,
		Paths:   e.paths,
		CLI:     e.cli,
		Dialogs: e.dialogs,
		Windows: e.windows,
		Emitter: e.emitter,
		Opener: &opener.Opener{
			Runner:   e.runner,
			LookPath: func(name string) (string, error) { return fakeLookPath(name) },
			GOOS:     openerGOOS,
			Getenv: func(k string) string {
				if k == "SystemRoot" {
					return `C:\Windows`
				}
				return os.Getenv(k)
			},
			OpenURL: func(_ context.Context, u *url.URL) error {
				e.mu.Lock()
				defer e.mu.Unlock()
				e.urls = append(e.urls, u.String())
				return nil
			},
		},
		Autostart:  e.auto,
		NewService: func() (service.Manager, error) { return e.svc, nil },
		Locate:     func(string) (string, error) { return "", errors.New("not found") },
		Version:    "1.2.3",
		Commit:     "abc123",
		NumCPU:     4,
	}
	for _, m := range mod {
		m(&d)
	}
	set, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	e.set = set
	set.Job.jobs.poll = 5 * time.Millisecond
	t.Cleanup(func() {
		_ = set.Job.ServiceShutdown()
		_ = set.Template.ServiceShutdown()
	})
	return e
}

// openedURLs returns the URLs that the opener opened.
func (e *env) openedURLs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.urls)
}

// openerGOOS is the operating system of the opener in the tests: windows on
// Windows, else linux. The tests open real temporary folders, so the form of
// a path must be the form of this computer.
var openerGOOS = func() string {
	if runtime.GOOS == "windows" {
		return "windows"
	}
	return "linux"
}()

// fakeFileManager is the program that opens a folder in the tests.
var fakeFileManager = func() string {
	if openerGOOS == "windows" {
		return `C:\Windows\explorer.exe`
	}
	return fakeProgram("xdg-open")
}()

// fakeProgram returns the path of a program that does not exist, in the
// form of this computer.
func fakeProgram(name string) string {
	if openerGOOS == "windows" {
		return `C:\Program Files\Fake\` + name + ".exe"
	}
	return "/usr/bin/" + name
}

// fakeLookPath finds xdg-open and the editors code and zed.
func fakeLookPath(name string) (string, error) {
	switch name {
	case "xdg-open", "code", "zed":
		return fakeProgram(name), nil
	}
	return "", errors.New("not in PATH")
}

// writePrefs writes a preferences file.
func (e *env) writePrefs(t *testing.T, text string) {
	t.Helper()
	p := e.paths.DesktopSettingsFile()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

type fakeDialogs struct {
	mu       sync.Mutex
	answer   bool
	err      error
	messages []string
	titles   []string
	pick     string
	// names are the names that SaveFile got.
	names []string
}

func (f *fakeDialogs) Confirm(_ context.Context, title, message, okLabel string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.titles = append(f.titles, title)
	f.messages = append(f.messages, message)
	return f.answer, f.err
}

func (f *fakeDialogs) PickFolder(_ context.Context, title string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.titles = append(f.titles, title)
	return f.pick, nil
}

func (f *fakeDialogs) PickFile(_ context.Context, title string) (string, error) {
	return f.PickFolder(context.Background(), title)
}

func (f *fakeDialogs) SaveFile(_ context.Context, title, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.titles = append(f.titles, title)
	f.names = append(f.names, name)
	return f.pick, nil
}

func (f *fakeDialogs) confirms() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.messages)
}

type fakeWindows struct {
	mu     sync.Mutex
	routes []string
}

func (f *fakeWindows) ShowMain(route string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append(f.routes, route)
	return nil
}

type fakeEmitter struct {
	mu     sync.Mutex
	events []BuildEvent
	jobs   []Job
	starts []DaemonStart
	other  []string
}

func (f *fakeEmitter) Emit(name string, data any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ev, ok := data.(BuildEvent); ok && name == EventBuild {
		f.events = append(f.events, ev)
		return
	}
	if j, ok := data.(Job); ok && name == EventJob {
		f.jobs = append(f.jobs, j)
		return
	}
	if st, ok := data.(DaemonStart); ok && name == EventDaemonStart {
		f.starts = append(f.starts, st)
		return
	}
	f.other = append(f.other, name)
}

// buildEvents returns the events of a build.
func (f *fakeEmitter) buildEvents(id string) []BuildEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []BuildEvent
	for _, ev := range f.events {
		if ev.ID == id {
			out = append(out, ev)
		}
	}
	return out
}

// jobEvents returns the events of a job.
func (f *fakeEmitter) jobEvents(id string) []Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Job
	for _, j := range f.jobs {
		if j.ID == id {
			out = append(out, j)
		}
	}
	return out
}

type fakeAutostart struct {
	mu    sync.Mutex
	calls []bool
	err   error
}

func (f *fakeAutostart) Enable() error  { return f.call(true) }
func (f *fakeAutostart) Disable() error { return f.call(false) }

func (f *fakeAutostart) call(on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, on)
	return f.err
}

type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
}

func (f *fakeRunner) Start(_ context.Context, name string, args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{name}, args...))
	return nil
}

func (f *fakeRunner) all() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// fakeCLI answers CLI calls with functions.
type fakeCLI struct {
	mu     sync.Mutex
	calls  [][]string
	output func(args []string) (CLIResult, error)
	start  func(args []string, line func(string)) (Process, error)
}

func (f *fakeCLI) Output(ctx context.Context, args ...string) (CLIResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, slices.Clone(args))
	fn := f.output
	f.mu.Unlock()
	if fn == nil {
		return CLIResult{}, &Error{Code: CodeUnavailable, Message: "cannot find the sandpit command-line tool"}
	}
	return fn(args)
}

func (f *fakeCLI) Start(args []string, line func(string)) (Process, error) {
	f.mu.Lock()
	f.calls = append(f.calls, slices.Clone(args))
	fn := f.start
	f.mu.Unlock()
	if fn == nil {
		return nil, &Error{Code: CodeUnavailable, Message: "cannot find the sandpit command-line tool"}
	}
	return fn(args, line)
}

func (f *fakeCLI) all() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// fakeProcess is a CLI process that ends when end is called or when it is
// interrupted.
type fakeProcess struct {
	once        sync.Once
	done        chan struct{}
	code        int
	mu          sync.Mutex
	interrupted int
}

func newFakeProcess() *fakeProcess { return &fakeProcess{done: make(chan struct{})} }

func (p *fakeProcess) end(code int) {
	p.once.Do(func() {
		p.code = code
		close(p.done)
	})
}

func (p *fakeProcess) Wait() (int, error) {
	<-p.done
	return p.code, nil
}

func (p *fakeProcess) Interrupt() error {
	p.mu.Lock()
	p.interrupted++
	p.mu.Unlock()
	p.end(130)
	return nil
}

func (p *fakeProcess) interrupts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.interrupted
}

// fakeManager is a per-user service manager.
type fakeManager struct {
	mu         sync.Mutex
	kind       service.Kind
	installed  bool
	installErr error
	calls      []string
}

func (m *fakeManager) Kind() service.Kind { return m.kind }

func (m *fakeManager) Install(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "install")
	if m.installErr != nil {
		return m.installErr
	}
	m.installed = true
	return nil
}

func (m *fakeManager) Uninstall(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "uninstall")
	m.installed = false
	return nil
}

func (m *fakeManager) Start(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "start")
	return nil
}

func (m *fakeManager) Stop(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "stop")
	return nil
}

func (m *fakeManager) Status(context.Context) (service.Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return service.Status{Kind: m.kind, Installed: m.installed, Enabled: m.installed, Running: true, Path: "/home/u/.config/systemd/user/sandpitd.service\x1b[31m"}, nil
}

// errCode returns the code of err as MarshalError sends it.
func errCode(err error) string {
	if err == nil {
		return ""
	}
	return AsError(err).Code
}

// waitFor waits until cond is true, for at most 10 seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// mustPrefs loads the preferences file of e.
func (e *env) mustPrefs(t *testing.T) prefs.Prefs {
	t.Helper()
	p, err := prefs.NewStore(e.paths.DesktopSettingsFile()).Load()
	if err != nil {
		t.Fatal(err)
	}
	return p
}
