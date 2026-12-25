package cli

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// installFake is a fakeService that installs and uninstalls. pkgUnit is
// true when a package gave the service file, so that it stays after an
// uninstall.
type installFake struct {
	*fakeService
	pkgUnit    bool
	installErr error
}

func (f *installFake) Install(ctx context.Context) error {
	if f.installErr != nil {
		return f.installErr
	}
	f.installed = true
	return f.fakeService.Install(ctx)
}

func (f *installFake) Uninstall(ctx context.Context) error {
	if f.running && serviceManaged(f.kind) {
		f.srv.Close()
		f.running = false
	}
	f.installed = false
	return f.fakeService.Uninstall(ctx)
}

func (f *installFake) Status(ctx context.Context) (service.Status, error) {
	st, err := f.fakeService.Status(ctx)
	st.Enabled, st.Installed = st.Installed, st.Installed || f.pkgUnit
	st.Path = "/home/user/.config/systemd/user/sandpitd.service"
	if f.kind == service.KindProcess {
		st.Path, st.Detail = "", "systemctl is not in PATH"
	}
	return st, err
}

// lingerFake is an installFake with the lingering of systemd.
type lingerFake struct {
	*installFake
	on        bool
	unknown   bool
	lingerErr error
}

func (f *lingerFake) Linger(context.Context) (bool, bool) { return f.on, !f.unknown }

func (f *lingerFake) EnableLinger(context.Context) error {
	f.calls = append(f.calls, "linger")
	if f.lingerErr == nil {
		f.on = true
	}
	return f.lingerErr
}

// installHarness is a harness with no daemon and with the service manager
// of kind.
func installHarness(t *testing.T, kind service.Kind) (*harness, *lingerFake) {
	t.Helper()
	h := newHarness(t)
	sock := noSocket(t, h)
	h.probes = newFakeHost(t).probes(t)
	h.probes.goos = "linux"
	h.probes.executable = func() (string, error) { return testDaemon(t), nil }
	h.probes.stat = osStatFirst(h.probes.stat)
	f := &lingerFake{installFake: &installFake{fakeService: &fakeService{t: t, kind: kind, sock: sock}}}
	useManager(t, f, f.fakeService)
	return h, f
}

// useManager makes the CLI use m as the per-user service. f gets the
// options.
func useManager(t *testing.T, m service.Manager, f *fakeService) {
	t.Helper()
	old := newServiceManager
	newServiceManager = func(o service.Options) (service.Manager, error) {
		f.opts = o
		return m, nil
	}
	t.Cleanup(func() { newServiceManager = old })
}

// TestDaemonInstallXDG checks the XDG variables of the shell on macOS, which
// launchd does not give to the daemon.
func TestDaemonInstallXDG(t *testing.T) {
	home := filepath.FromSlash("/Users/user")
	for _, tt := range []struct {
		name, goos string
		env        map[string]string
		launchd    map[string]string // the variables of "launchctl setenv"
		want       string            // the variables in the error
	}{
		{"no variable", "darwin", nil, nil, ""},
		{"the defaults", "darwin", map[string]string{"XDG_CONFIG_HOME": home + "/.config/", "XDG_DATA_HOME": home + "/.local/share"}, nil, ""},
		{"other folders", "darwin", map[string]string{"XDG_DATA_HOME": "/Volumes/x", "XDG_RUNTIME_DIR": "/Users/user/run"}, nil, "XDG_DATA_HOME, XDG_RUNTIME_DIR"},
		{"launchctl setenv", "darwin", map[string]string{"XDG_DATA_HOME": "/Volumes/x"}, map[string]string{"XDG_DATA_HOME": "/Volumes/x"}, ""},
		{"another value in launchd", "darwin", map[string]string{"XDG_DATA_HOME": "/Volumes/x"}, map[string]string{"XDG_DATA_HOME": "/Volumes/y"}, "XDG_DATA_HOME"},
		{"both variables", "darwin", map[string]string{"SANDPIT_DATA_DIR": "/a", "XDG_DATA_HOME": "/Volumes/x"}, nil, "SANDPIT_DATA_DIR"},
		{"linux", "linux", map[string]string{"XDG_DATA_HOME": "/mnt/x", "XDG_RUNTIME_DIR": "/run/user/1000"}, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{"HOME": home}
			maps.Copy(env, tt.env)
			a := &app{d: Deps{Getenv: func(k string) string { return env[k] }}, probes: &probes{
				goos: tt.goos,
				run: func(name string, args ...string) (string, error) {
					if tt.goos != "darwin" || name != "launchctl" || len(args) != 2 || args[0] != "getenv" {
						t.Errorf("runs %s %q", name, args)
						return "", errors.New("not found")
					}
					// launchctl prints nothing for a variable that is not set.
					if v := tt.launchd[args[1]]; v != "" {
						return v + "\n", nil
					}
					return "", nil
				},
			}}
			err := a.checkMovedFolders()
			if tt.want == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			var no *noServiceError
			if !errors.As(err, &no) || !strings.Contains(err.Error(), "the service does not get "+tt.want+" from this shell") {
				t.Errorf("error %v, want %q", err, tt.want)
			}
		})
	}
}

func TestDaemonInstall(t *testing.T) {
	h, f := installHarness(t, service.KindSystemd)
	h.mustRun(0, "daemon", "install")
	if got := strings.Join(f.calls, ","); got != "install,start" {
		t.Errorf("calls %q", got)
	}
	if h.out() != "The daemon is installed as a systemd user service, and it runs.\n" {
		t.Errorf("out: %q", h.out())
	}
	if !strings.Contains(h.errs(), "Service: /home/user/.config/systemd/user/sandpitd.service") {
		t.Errorf("err: %q", h.errs())
	}
	// This session has no display, as on a server.
	if !strings.Contains(h.errs(), "To keep them running: sandpit daemon install --linger") {
		t.Errorf("no hint for lingering: %q", h.errs())
	}

	// A second install does not start or stop the daemon.
	f.calls = nil
	h.env["DISPLAY"] = ":0"
	h.mustRun(0, "daemon", "install")
	if got := strings.Join(f.calls, ","); got != "install" || !strings.Contains(h.out(), "was installed already") || strings.Contains(h.errs(), "linger") {
		t.Errorf("second install: calls %q, %q, %q", got, h.out(), h.errs())
	}

	h.mustRun(0, "daemon", "install", "--linger")
	if !f.on || !strings.Contains(h.errs(), "Lingering is on") {
		t.Errorf("--linger: %v, %q", f.on, h.errs())
	}
	h.mustRun(0, "daemon", "install", "--format", "json")
	var res serviceResult
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || res.Kind != service.KindSystemd || !res.Enabled || !res.Running || res.Linger == nil || !*res.Linger {
		t.Errorf("json: %v, %s", err, h.out())
	}

	f.on, f.lingerErr = false, errors.New("turn on lingering: Interactive authentication required.")
	if code := h.run("daemon", "install", "--linger"); code != 125 || !strings.Contains(h.errs(), "authentication required") || !strings.Contains(h.errs(), "Hint: Run: sudo loginctl enable-linger user") {
		t.Errorf("--linger with no rights: exit %d, %q", code, h.errs())
	}
}

// TestDaemonInstallReplacesBackground checks that install stops a daemon
// that runs in the background, so that the service can start its own.
func TestDaemonInstallReplacesBackground(t *testing.T) {
	h, f := installHarness(t, service.KindLaunchd)
	srv, err := clienttest.StartAt(f.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	h.mustRun(0, "daemon", "install")
	if n := len(srv.RequestsTo("POST", "/v1/system/shutdown")); n != 1 {
		t.Errorf("%d shutdown calls", n)
	}
	if got := strings.Join(f.calls, ","); got != "install,start" || !strings.Contains(h.out(), "as a launchd agent") {
		t.Errorf("calls %q, %q", got, h.out())
	}
}

func TestDaemonInstallRefusals(t *testing.T) {
	h, f := installHarness(t, service.KindProcess)
	if code := h.run("daemon", "install"); code != 125 || !strings.Contains(h.errs(), "no per-user service manager: systemctl is not in PATH") || !strings.Contains(h.errs(), "sandpit daemon start") {
		t.Errorf("no service manager: exit %d, %q", code, h.errs())
	}
	if code := h.run("daemon", "uninstall"); code != 125 || !strings.Contains(h.errs(), "no per-user service manager") {
		t.Errorf("uninstall with no service manager: exit %d, %q", code, h.errs())
	}
	f.kind = service.KindSystemd
	f.installErr = service.ErrRoot
	if code := h.run("daemon", "install"); code != 125 || !strings.Contains(h.errs(), "never installed for root") || !strings.Contains(h.errs(), "with no sudo") {
		t.Errorf("root: exit %d, %q", code, h.errs())
	}
	f.installErr = nil
	h.env["SANDPIT_RUNTIME_DIR"] = "/x"
	if code := h.run("daemon", "install"); code != 125 || !strings.Contains(h.errs(), "does not get SANDPIT_RUNTIME_DIR") {
		t.Errorf("SANDPIT_RUNTIME_DIR: exit %d, %q", code, h.errs())
	}
	delete(h.env, "SANDPIT_RUNTIME_DIR")
	h.probes.executable = func() (string, error) { return "/nonexistent/sandpit", nil }
	if code := h.run("daemon", "install"); code != 125 || !strings.Contains(h.errs(), "cannot find sandpitd") {
		t.Errorf("no daemon: exit %d, %q", code, h.errs())
	}
	if len(f.calls) != 0 {
		t.Errorf("calls %q", f.calls)
	}
	h.env["SANDPIT_HOST"] = "unix:///tmp/sandpit-other-" + t.Name() + ".sock"
	for _, c := range []string{"install", "uninstall"} {
		if code := h.run("daemon", c); code != 125 || !strings.Contains(h.errs(), "manages only the local daemon at "+h.paths.Socket()) {
			t.Errorf("%s of a remote daemon: exit %d, %q", c, code, h.errs())
		}
	}
}

func TestDaemonUninstall(t *testing.T) {
	h, f := installHarness(t, service.KindSystemd)
	h.mustRun(0, "daemon", "uninstall")
	if !strings.Contains(h.errs(), "The daemon service is not installed.") || len(f.calls) != 0 {
		t.Errorf("not installed: %q, calls %q", h.errs(), f.calls)
	}
	h.mustRun(0, "daemon", "install")
	h.mustRun(0, "daemon", "uninstall")
	if h.out() != "The systemd user service is removed.\n" || !strings.Contains(h.errs(), "sandboxes keep running") || f.running {
		t.Errorf("uninstall: %q, %q", h.out(), h.errs())
	}
	f.pkgUnit = true
	h.mustRun(0, "daemon", "install")
	h.mustRun(0, "daemon", "uninstall")
	if !strings.Contains(h.out(), "is off. Its file /home/user/.config/systemd/user/sandpitd.service stays") {
		t.Errorf("unit of a package: %q", h.out())
	}
	h.mustRun(0, "daemon", "uninstall")
	if !strings.Contains(h.errs(), "is not installed") {
		t.Errorf("second uninstall: %q", h.errs())
	}
}

// TestBrewOptPath checks that the service of the daemon gets a path that
// stays after an upgrade with Homebrew.
func TestBrewOptPath(t *testing.T) {
	for p, want := range map[string]string{
		"/opt/homebrew/Cellar/sandpit/0.1.0/bin/sandpitd":            "/opt/homebrew/opt/sandpit/bin/sandpitd",
		"/home/linuxbrew/.linuxbrew/Cellar/sandpit/1.0/bin/sandpitd": "/home/linuxbrew/.linuxbrew/opt/sandpit/bin/sandpitd",
		"/usr/local/bin/sandpitd":                                    "",
		"/opt/homebrew/Cellar/sandpit":                               "",
	} {
		if got := brewOptPath(filepath.FromSlash(p)); got != filepath.FromSlash(want) {
			t.Errorf("brewOptPath(%s) = %q, want %q", p, got, want)
		}
	}

	prefix := t.TempDir()
	bin := filepath.Join(prefix, "Cellar", "sandpit", "0.1.0", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, daemonExe()), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &app{probes: &probes{stat: os.Stat, executable: func() (string, error) { return filepath.Join(bin, "sandpit"), nil }}}
	// With no opt folder, the path of the version is the only one.
	if got, err := a.daemonBinary(); err != nil || got != filepath.Join(bin, daemonExe()) {
		t.Errorf("daemonBinary = %q, %v", got, err)
	}
	if err := os.Mkdir(filepath.Join(prefix, "opt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(prefix, "Cellar", "sandpit", "0.1.0"), filepath.Join(prefix, "opt", "sandpit")); err != nil {
		t.Skip("cannot make a symbolic link: ", err)
	}
	if got, err := a.daemonBinary(); err != nil || got != filepath.Join(prefix, "opt", "sandpit", "bin", daemonExe()) {
		t.Errorf("daemonBinary = %q, %v", got, err)
	}
}
