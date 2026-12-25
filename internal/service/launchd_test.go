package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeLaunchd is launchd for tests, for the user 501.
type fakeLaunchd struct {
	mu       sync.Mutex
	plist    string
	loaded   bool
	running  bool
	disabled bool
	oldForm  bool // print-disabled of macOS 10.15 (=> true)
	noGUI    bool // the user has no graphical session
	// slow is how many more looks at the agent find it after bootout. The
	// daemon still stops, and bootout gives EINPROGRESS.
	slow     int
	stopping bool
}

const testTarget = "gui/501/" + LaunchdLabel

func (f *fakeLaunchd) run(line string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fail := errors.New("exit status 1")
	if f.noGUI {
		if strings.Contains(line, "gui/501") {
			return "Domain does not support specified action\n", errors.New("exit status 125")
		}
		if data, err := os.ReadFile(f.plist); strings.HasPrefix(line, "launchctl bootstrap ") && err == nil && !strings.Contains(string(data), "Background") {
			return "Bootstrap failed: 5: Input/output error\n", errors.New("exit status 5")
		}
		line = strings.ReplaceAll(line, "user/501", "gui/501")
	}
	switch line {
	case "launchctl print gui/501":
		return "gui/501 = {\n\ttype = login\n}\n", nil
	case "launchctl print " + testTarget:
		if f.stopping {
			if f.slow--; f.slow < 0 {
				f.stopping, f.loaded, f.running = false, false, false
			}
		}
		if !f.loaded {
			return "Could not find service \"" + LaunchdLabel + "\" in domain for user gui: 501\n", errors.New("exit status 113")
		}
		state := "not running"
		if f.running {
			state = "running"
		}
		return testTarget + " = {\n\tactive count = 1\n\tpath = " + f.plist + "\n\ttype = LaunchAgent\n\tstate = " + state +
			"\n\n\tendpoints = {\n\t}\n\tproperties = runatload | keepalive\n}\n", nil
	case "launchctl bootstrap gui/501 " + f.plist:
		if f.disabled {
			return "Bootstrap failed: 5: Input/output error\n", errors.New("exit status 5")
		}
		if !exists(f.plist) {
			return "Bootstrap failed: 2: No such file or directory\n", errors.New("exit status 2")
		}
		f.loaded, f.running = true, true
		return "", nil
	case "launchctl kickstart " + testTarget:
		if !f.loaded || f.stopping {
			return "Could not find service\n", errors.New("exit status 113")
		}
		f.running = true
		return "", nil
	case "launchctl bootout " + testTarget:
		if f.slow > 0 {
			f.stopping = true
			return "Boot-out failed: 36: Operation now in progress\n", errors.New("exit status 36")
		}
		f.loaded, f.running = false, false
		return "", nil
	case "launchctl enable " + testTarget:
		f.disabled = false
		return "", nil
	case "launchctl print-disabled gui/501":
		value := "enabled"
		switch {
		case f.disabled && f.oldForm:
			value = "true"
		case f.disabled:
			value = "disabled"
		case f.oldForm:
			value = "false"
		}
		return "disabled services = {\n\t\"com.apple.Siri.agent\" => disabled\n\t\"" + LaunchdLabel + "\" => " + value + "\n}\n", nil
	}
	return "unknown command", fail
}

func newFakeLaunchd(t *testing.T) (*launchdManager, *fakeLaunchd, *fakeRunner) {
	t.Helper()
	fl := &fakeLaunchd{}
	r := &fakeRunner{fn: fl.run}
	o := testOptions(t, r)
	o.UID = 501
	o.DaemonPath = "/Applications/Sandpit.app/Contents/MacOS/sandpitd"
	m := newLaunchd(o).(*launchdManager)
	m.poll = time.Millisecond
	fl.plist = m.plistPath()
	return m, fl, r
}

func TestLaunchdLifecycle(t *testing.T) {
	asUser(t, 501)
	m, fl, r := newFakeLaunchd(t)
	ctx := t.Context()
	if m.Kind() != KindLaunchd || !strings.HasSuffix(fl.plist, "/Library/LaunchAgents/io.github.itbm-labs.sandpit.sandpitd.plist") {
		t.Fatalf("kind %s, plist %s", m.Kind(), fl.plist)
	}
	if err := m.Start(ctx); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("Start before Install: %v", err)
	}
	st, err := m.Status(ctx)
	if err != nil || st.Installed || st.Enabled || st.Running || st.Path != fl.plist {
		t.Errorf("status before Install: %+v, %v", st, err)
	}

	fl.disabled = true
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	want, _ := LaunchdPlist(LaunchdLabel, m.o.DaemonPath, m.o.LogDir, false)
	if data, err := os.ReadFile(fl.plist); err != nil || string(data) != string(want) {
		t.Fatalf("plist = %q (%v)", data, err)
	}
	if mode(t, fl.plist) != 0o644 || mode(t, m.o.LogDir) != 0o700 || mode(t, m.o.logFile()) != 0o600 {
		t.Errorf("plist mode %v, log folder mode %v, log mode %v", mode(t, fl.plist), mode(t, m.o.LogDir), mode(t, m.o.logFile()))
	}
	// Install does not start the daemon, and undoes a "launchctl disable".
	if fl.loaded || fl.disabled || !r.has("launchctl enable "+testTarget) {
		t.Errorf("after Install: loaded %v, disabled %v, %q", fl.loaded, fl.disabled, r.commands())
	}
	if st, _ = m.Status(ctx); !st.Installed || !st.Enabled || st.Running {
		t.Errorf("status after Install: %+v", st)
	}

	r.reset()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.has("launchctl bootstrap gui/501 "+fl.plist) || !r.has("launchctl kickstart "+testTarget) {
		t.Errorf("Start: %q", r.commands())
	}
	if st, _ = m.Status(ctx); !st.Running {
		t.Errorf("status after Start: %+v", st)
	}

	// The agent is loaded, but the daemon stopped: Start only kicks it.
	fl.running = false
	r.reset()
	if err := m.Start(ctx); err != nil || r.has("launchctl bootstrap gui/501 "+fl.plist) || !fl.running {
		t.Errorf("Start of a loaded agent: %v, %q", err, r.commands())
	}

	if err := m.Stop(ctx); err != nil || fl.loaded {
		t.Errorf("Stop: %v, loaded %v", err, fl.loaded)
	}
	if st, _ = m.Status(ctx); st.Running || !st.Installed {
		t.Errorf("status after Stop: %+v", st)
	}
	// Stop of an agent that is not loaded does nothing.
	r.reset()
	if err := m.Stop(ctx); err != nil || r.has("launchctl bootout "+testTarget) {
		t.Errorf("second Stop: %v, %q", err, r.commands())
	}

	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(fl.plist) || fl.loaded {
		t.Errorf("after Uninstall: plist %v, loaded %v", exists(fl.plist), fl.loaded)
	}
	if err := m.Uninstall(ctx); err != nil {
		t.Errorf("second Uninstall: %v", err)
	}
}

// TestLaunchdSlowStop stops a daemon that needs some time. bootout then fails
// with EINPROGRESS before the daemon ends, and the agent stays loaded for a
// moment.
func TestLaunchdSlowStop(t *testing.T) {
	asUser(t, 501)
	m, fl, r := newFakeLaunchd(t)
	ctx := t.Context()
	// Install does not take the paths of Windows, so the test writes the
	// property list. TestLaunchdLifecycle has Install.
	start := func() {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(fl.plist), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fl.plist, []byte("plist"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	start()
	fl.slow = 3
	if err := m.Stop(ctx); err != nil || fl.loaded {
		t.Fatalf("Stop: %v, loaded %v, %q", err, fl.loaded, r.commands())
	}
	// Start after Stop loads the agent again.
	r.reset()
	if err := m.Start(ctx); err != nil || !fl.running || !r.has("launchctl bootstrap gui/501 "+fl.plist) {
		t.Errorf("Start: %v, running %v, %q", err, fl.running, r.commands())
	}
	fl.slow = 3
	if err := m.Uninstall(ctx); err != nil || fl.loaded || exists(fl.plist) {
		t.Errorf("Uninstall: %v, loaded %v, plist %v", err, fl.loaded, exists(fl.plist))
	}

	// The agent goes away between the look of Start and its kickstart.
	start()
	fl.slow, fl.stopping = 1, true
	r.reset()
	if err := m.Start(ctx); err != nil || !fl.running {
		t.Errorf("Start in an unload: %v, running %v, %q", err, fl.running, r.commands())
	}

	// A daemon that never ends.
	fl.slow = 1 << 30
	m.unloadWait = 5 * time.Millisecond
	if err := m.Stop(ctx); err == nil || !strings.Contains(err.Error(), "did not stop the daemon") {
		t.Errorf("Stop of a daemon that does not end: %v", err)
	}
	m.unloadWait = time.Minute
	short, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
	defer cancel()
	if err := m.Stop(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stop with an end of the context: %v", err)
	}

	// The context ends while launchctl looks at the agent, and launchctl then
	// fails. This is not the end of the daemon.
	ended, end := context.WithCancel(ctx)
	defer end()
	run, stopped := m.o.Run, false
	m.o.Run = RunnerFunc(func(ctx context.Context, name string, args ...string) (string, error) {
		if stopped {
			end()
			return "", errors.New("signal: killed")
		}
		stopped = args[0] == "bootout"
		return run.Run(ctx, name, args...)
	})
	for range 2 {
		if err := m.Stop(ended); !errors.Is(err, context.Canceled) || !fl.loaded {
			t.Errorf("Stop with an end of the context in launchctl: %v, loaded %v", err, fl.loaded)
		}
	}
}

func TestLaunchdInProgress(t *testing.T) {
	if !launchdInProgress("Boot-out failed: 36: Operation now in progress\n", errors.New("x")) {
		t.Error("EINPROGRESS is not found")
	}
	if launchdInProgress("Boot-out failed: 5: Input/output error\n", errors.New("exit status 5")) {
		t.Error("another error counts as EINPROGRESS")
	}
}

func TestLaunchdStatusDisabled(t *testing.T) {
	asUser(t, 501)
	m, fl, _ := newFakeLaunchd(t)
	if err := m.Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, old := range []bool{false, true} {
		fl.disabled, fl.oldForm = true, old
		st, _ := m.Status(t.Context())
		if !st.Installed || st.Enabled || !strings.Contains(st.Detail, "disabled") {
			t.Errorf("old form %v: status %+v", old, st)
		}
		fl.disabled = false
		if st, _ = m.Status(t.Context()); !st.Enabled || st.Detail != "" {
			t.Errorf("old form %v, enabled: status %+v", old, st)
		}
	}
	// A disabled agent cannot load.
	fl.disabled = true
	if err := m.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "launchctl bootstrap gui/501 ") || !strings.Contains(err.Error(), "Input/output error") {
		t.Errorf("Start of a disabled agent: %v", err)
	}
}

func TestLaunchdParsers(t *testing.T) {
	out := "disabled services = {\n\t\"" + LaunchdLabel + ".x\" => disabled\n\t\"x" + LaunchdLabel + "\" => disabled\n}\n"
	if launchdDisabled(out, LaunchdLabel) {
		t.Error("a label with the same start counts")
	}
	if !launchdDisabled("\t\""+LaunchdLabel+"\" => true\n", LaunchdLabel) || launchdDisabled("\""+LaunchdLabel+"\" => false", LaunchdLabel) {
		t.Error("the old form is not read")
	}
	if launchdDisabled("", LaunchdLabel) || launchdRunning("") || launchdRunning("state = not running\n") {
		t.Error("empty output")
	}
	if !launchdRunning("x = {\n\tstate = running\n}") {
		t.Error("running is not read")
	}
}

func TestLaunchdInstallRefusals(t *testing.T) {
	m, fl, r := newFakeLaunchd(t)
	asUser(t, 0)
	if err := m.Install(t.Context()); !errors.Is(err, ErrRoot) || exists(fl.plist) || len(r.commands()) != 0 {
		t.Errorf("Install as root: %v, %q", err, r.commands())
	}
	asUser(t, 501)
	m.o.DaemonPath = "Sandpit.app/sandpitd"
	if err := m.Install(t.Context()); err == nil || exists(fl.plist) {
		t.Errorf("Install with a relative path: %v", err)
	}
	// An app that runs from the disk image or from Downloads.
	m.o.DaemonPath = "/private/var/folders/ab/cd/T/AppTranslocation/01234567-89AB/d/Sandpit.app/Contents/MacOS/sandpitd"
	if err := m.Install(t.Context()); !errors.Is(err, ErrTranslocated) || exists(fl.plist) {
		t.Errorf("Install from a temporary folder: %v", err)
	}
}

// TestLaunchdNoGUI installs the agent of a user with no graphical session,
// for example over SSH, and then again in a graphical session.
func TestLaunchdNoGUI(t *testing.T) {
	asUser(t, 501)
	m, fl, r := newFakeLaunchd(t)
	fl.noGUI = true
	ctx := t.Context()
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx); err != nil {
		t.Fatalf("Start: %v, %q", err, r.commands())
	}
	if !r.has("launchctl bootstrap user/501 " + fl.plist) {
		t.Errorf("Start: %q", r.commands())
	}
	if st, err := m.Status(ctx); err != nil || !st.Installed || !st.Enabled || !st.Running {
		t.Errorf("Status: %+v, %v", st, err)
	}

	// The user logs in, and installs again: the agent moves.
	r.reset()
	fl.mu.Lock()
	fl.noGUI = false
	fl.mu.Unlock()
	r.fn = func(line string) (string, error) { return fl.run(strings.ReplaceAll(line, "user/501", "gui/501")) }
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.has("launchctl bootout user/501/" + LaunchdLabel) {
		t.Errorf("the agent of the user domain stays: %q", r.commands())
	}
	if err := m.Start(ctx); err != nil || !r.has("launchctl bootstrap gui/501 "+fl.plist) {
		t.Errorf("Start: %v, %q", err, r.commands())
	}
}
