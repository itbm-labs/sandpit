package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
)

// fakeSystemd is a systemd user manager for tests.
type fakeSystemd struct {
	mu       sync.Mutex
	unitPath string // the unit that Install writes
	pkgUnit  bool   // a package gave /usr/lib/systemd/user/sandpitd.service
	enabled  bool
	active   bool
	reloads  int
	failOn   string // a command line that fails with output
}

func (f *fakeSystemd) known() bool { return f.pkgUnit || exists(f.unitPath) }

func (f *fakeSystemd) run(line string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if line == f.failOn {
		return "Failed to start sandpitd.service: \x1b[31mUnit failed\x1b[0m\nSee journalctl.\n", errors.New("exit status 1")
	}
	fail := errors.New("exit status 1")
	switch line {
	case "systemctl --user show --property=Version":
		return "Version=255.4-1ubuntu8\n", nil
	case "systemctl --user cat sandpitd.service":
		if f.known() {
			return "# unit\n", nil
		}
		return "No files found for sandpitd.service.\n", fail
	case "systemctl --user show --property=FragmentPath --value sandpitd":
		switch {
		case f.pkgUnit:
			return "/usr/lib/systemd/user/sandpitd.service\n", nil
		case exists(f.unitPath):
			return f.unitPath + "\n", nil
		}
		return "\n", nil
	case "systemctl --user daemon-reload":
		f.reloads++
		return "", nil
	case "systemctl --user enable sandpitd":
		if !f.known() {
			return "Failed to enable unit: Unit file sandpitd.service does not exist.\n", fail
		}
		f.enabled = true
		return "", nil
	case "systemctl --user disable --now sandpitd":
		f.enabled, f.active = false, false
		return "", nil
	case "systemctl --user is-enabled sandpitd":
		if f.enabled {
			return "enabled\n", nil
		}
		return "disabled\n", fail
	case "systemctl --user is-active --quiet sandpitd":
		if f.active {
			return "", nil
		}
		return "", fail
	case "systemctl --user start sandpitd":
		f.active = true
		return "", nil
	case "systemctl --user stop sandpitd":
		f.active = false
		return "", nil
	}
	return "unknown command", fail
}

func newFakeSystemd(t *testing.T) (*systemdManager, *fakeSystemd, *fakeRunner) {
	t.Helper()
	fs := &fakeSystemd{}
	r := &fakeRunner{fn: fs.run}
	o := testOptions(t, r)
	o.DaemonPath = "/opt/sandpit/bin/sandpitd"
	m, ok := newSystemd(o).(*systemdManager)
	if !ok {
		t.Fatal("newSystemd did not return the systemd manager")
	}
	fs.unitPath = m.unitPath()
	return m, fs, r
}

func TestNewSystemdKind(t *testing.T) {
	r := &fakeRunner{}
	o := testOptions(t, r)
	o.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	m := newSystemd(o)
	st, err := m.Status(t.Context())
	if m.Kind() != KindProcess || err != nil || st.Kind != KindProcess || !strings.Contains(st.Detail, "systemctl is not in PATH") {
		t.Errorf("no systemctl: kind %s, status %+v, %v", m.Kind(), st, err)
	}
	if len(r.commands()) != 0 {
		t.Errorf("commands with no systemctl: %q", r.commands())
	}

	// systemctl is there, but no user manager answers (a container).
	o = testOptions(t, r)
	m = newSystemd(o)
	st, _ = m.Status(t.Context())
	if m.Kind() != KindProcess || !strings.Contains(st.Detail, "no systemd user manager answers") {
		t.Errorf("no user manager: kind %s, status %+v", m.Kind(), st)
	}
	if err := m.Install(t.Context()); !errors.Is(err, ErrNoServiceManager) || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Install with no user manager: %v", err)
	}

	sm, _, _ := newFakeSystemd(t)
	if sm.Kind() != KindSystemd {
		t.Errorf("kind %s", sm.Kind())
	}
	if !strings.HasSuffix(sm.unitPath(), "/.config/systemd/user/sandpitd.service") {
		t.Errorf("unit path %s", sm.unitPath())
	}
}

func TestSystemdInstallWritesUnit(t *testing.T) {
	asUser(t, 1000)
	m, fs, r := newFakeSystemd(t)
	ctx := t.Context()

	st, err := m.Status(ctx)
	if err != nil || st.Installed || st.Enabled || st.Running || st.Path != fs.unitPath {
		t.Fatalf("status before Install: %+v, %v", st, err)
	}
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(fs.unitPath)
	if err != nil || string(data) != string(SystemdUnit("/opt/sandpit/bin/sandpitd")) {
		t.Fatalf("unit file = %q (%v)", data, err)
	}
	if mode(t, fs.unitPath) != 0o644 || fs.reloads != 1 || !fs.enabled || fs.active {
		t.Errorf("mode %v, reloads %d, enabled %v, active %v", mode(t, fs.unitPath), fs.reloads, fs.enabled, fs.active)
	}
	st, _ = m.Status(ctx)
	if !st.Installed || !st.Enabled || st.Running || st.Path != fs.unitPath || st.Kind != KindSystemd {
		t.Errorf("status after Install: %+v", st)
	}

	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ = m.Status(ctx); !st.Running {
		t.Errorf("status after Start: %+v", st)
	}

	// The same Install again changes nothing.
	if err := m.Install(ctx); err != nil || fs.reloads != 1 {
		t.Errorf("second Install: %v, reloads %d", err, fs.reloads)
	}
	// The daemon moved: Install writes the new path.
	m.o.DaemonPath = "/usr/local/bin/sandpitd"
	if err := m.Install(ctx); err != nil || fs.reloads != 2 {
		t.Errorf("Install after a move: %v, reloads %d", err, fs.reloads)
	}
	if data, _ := os.ReadFile(fs.unitPath); !strings.Contains(string(data), "\nExecStart=/usr/local/bin/sandpitd\n") {
		t.Errorf("unit after a move:\n%s", data)
	}

	if err := m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ = m.Status(ctx); st.Running {
		t.Errorf("status after Stop: %+v", st)
	}

	r.reset()
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(fs.unitPath) || fs.enabled || fs.reloads != 3 || !r.has("systemctl --user disable --now sandpitd") {
		t.Errorf("after Uninstall: file %v, enabled %v, reloads %d, commands %q", exists(fs.unitPath), fs.enabled, fs.reloads, r.commands())
	}
	if st, _ = m.Status(ctx); st.Installed {
		t.Errorf("status after Uninstall: %+v", st)
	}
	// A second Uninstall does nothing.
	r.reset()
	if err := m.Uninstall(ctx); err != nil || r.has("systemctl --user disable --now sandpitd") {
		t.Errorf("second Uninstall: %v, %q", err, r.commands())
	}
}

func TestSystemdPackageUnit(t *testing.T) {
	asUser(t, 1000)
	m, fs, r := newFakeSystemd(t)
	fs.pkgUnit = true
	m.o.DaemonPath = ""
	ctx := t.Context()
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(fs.unitPath) || fs.reloads != 0 || !fs.enabled {
		t.Errorf("Install with a package unit: file %v, reloads %d, enabled %v", exists(fs.unitPath), fs.reloads, fs.enabled)
	}
	st, _ := m.Status(ctx)
	if !st.Installed || !st.Enabled || st.Path != "/usr/lib/systemd/user/sandpitd.service" {
		t.Errorf("status: %+v", st)
	}
	// Uninstall disables the package unit, and keeps its file.
	r.reset()
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if fs.enabled || fs.reloads != 0 || !r.has("systemctl --user disable --now sandpitd") {
		t.Errorf("Uninstall: enabled %v, reloads %d, %q", fs.enabled, fs.reloads, r.commands())
	}
}

// TestSystemdUserUnit checks that Install and Uninstall keep a unit in
// ~/.config/systemd/user that the user wrote or changed, for example from
// docs/install.md with an extra Environment line.
func TestSystemdUserUnit(t *testing.T) {
	asUser(t, 1000)
	m, fs, r := newFakeSystemd(t)
	ctx := t.Context()
	own := strings.Replace(string(SystemdUnit("/home/me/.local/bin/sandpitd")), "[Service]\n", "[Service]\nEnvironment=SANDPIT_LOG=debug\n", 1)
	if err := os.MkdirAll(m.o.ConfigDir+"/systemd/user", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fs.unitPath, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(fs.unitPath); string(data) != own || fs.reloads != 0 || !fs.enabled {
		t.Errorf("Install changed the unit of the user: reloads %d, enabled %v\n%s", fs.reloads, fs.enabled, data)
	}
	r.reset()
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if !exists(fs.unitPath) || fs.enabled || !r.has("systemctl --user disable --now sandpitd") {
		t.Errorf("Uninstall: file %v, enabled %v, %q", exists(fs.unitPath), fs.enabled, r.commands())
	}

	// systemd does not use the file (another XDG_CONFIG_HOME), and
	// Sandpit did not write it: Install does not write over it.
	fs.unitPath = m.o.ConfigDir + "/other/sandpitd.service"
	if err := m.Install(ctx); err == nil || !strings.Contains(err.Error(), "Sandpit did not write it") {
		t.Errorf("Install over a file that systemd does not use: %v", err)
	}
	if data, _ := os.ReadFile(m.unitPath()); string(data) != own {
		t.Errorf("Install wrote over the file:\n%s", data)
	}
}

func TestIsGeneratedUnit(t *testing.T) {
	pkg, err := os.ReadFile("../../packaging/systemd/sandpitd.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/usr/bin/sandpitd", "/opt/My Apps/sandpitd", "/a\nb"} {
		if !isGeneratedUnit(SystemdUnit(p)) {
			t.Errorf("the unit of %q is not generated", p)
		}
	}
	if !isGeneratedUnit(pkg) {
		t.Error("the packaged unit is not generated")
	}
	two := strings.Replace(string(pkg), "ExecStart=/usr/bin/sandpitd\n", "ExecStart=/a\nExecStartPre=/b\n", 1)
	for _, s := range []string{"", "ExecStart=/x\n", two, string(pkg) + "\n", "#" + string(pkg),
		strings.Replace(string(pkg), "ExecStart=", "ExecStop=", 1)} {
		if isGeneratedUnit([]byte(s)) {
			t.Errorf("isGeneratedUnit(%q) is true", s)
		}
	}
}

func TestSystemdInstallRefusals(t *testing.T) {
	m, fs, r := newFakeSystemd(t)
	r.reset()
	asUser(t, 0)
	if err := m.Install(t.Context()); !errors.Is(err, ErrRoot) {
		t.Errorf("Install as root: %v", err)
	}
	if exists(fs.unitPath) || len(r.commands()) != 0 {
		t.Errorf("Install as root did something: %q", r.commands())
	}

	asUser(t, 1000)
	m.o.UID = 1000
	for _, p := range []string{"", "sandpitd", "/opt/../sandpitd", "/opt/sandpitd\nExecStartPre=/bin/evil"} {
		m.o.DaemonPath = p
		if err := m.Install(t.Context()); err == nil {
			t.Errorf("Install with daemon path %q gives no error", p)
		}
	}
	if exists(fs.unitPath) {
		t.Error("a bad daemon path wrote a unit")
	}
}

func TestSystemdErrors(t *testing.T) {
	m, fs, _ := newFakeSystemd(t)
	fs.failOn = "systemctl --user start sandpitd"
	err := m.Start(t.Context())
	if err == nil || err.Error() != "systemctl --user start sandpitd failed: Failed to start sandpitd.service: [31mUnit failed [0m See journalctl." {
		t.Errorf("Start error = %v", err)
	}
	// With no output, the error wraps the error of the runner.
	r := &fakeRunner{fn: func(string) (string, error) { return "", errors.New("exit status 5") }}
	m.o.Run = r
	if err := m.Stop(t.Context()); err == nil || err.Error() != "systemctl --user stop sandpitd failed: exit status 5" {
		t.Errorf("Stop error = %v", err)
	}
}

// TestSystemdOldSystemctl checks Uninstall with a systemctl that cannot
// tell the unit file.
func TestSystemdOldSystemctl(t *testing.T) {
	asUser(t, 1000)
	m, fs, _ := newFakeSystemd(t)
	m.o.UID = 1000
	if err := m.Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	old := m.o.Run
	m.o.Run = RunnerFunc(func(ctx context.Context, name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "--value") {
			return "systemctl: unrecognized option '--value'\n", errors.New("exit status 1")
		}
		return old.Run(ctx, name, args...)
	})
	if st, _ := m.Status(t.Context()); !st.Installed || st.Path != fs.unitPath {
		t.Errorf("status: %+v", st)
	}
	if err := m.Uninstall(t.Context()); err != nil || exists(fs.unitPath) {
		t.Errorf("Uninstall: %v, unit file %v", err, exists(fs.unitPath))
	}
}
