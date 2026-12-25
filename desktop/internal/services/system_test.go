package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/desktop/internal/doctor"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// downClient is a client of a daemon that does not run.
func downClient(t *testing.T) func(*Deps) {
	return func(d *Deps) {
		c, err := client.New("unix://" + filepath.Join(t.TempDir(), "none.sock"))
		if err != nil {
			t.Fatal(err)
		}
		d.Client = c
	}
}

func TestDoctor(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	out := `[{"name":"runsc","status":"ok","message":"found"},{"name":"kvm","status":"fail","message":"no /dev/kvm","hint":"Load the kvm module."},{"name":"x","status":"odd","message":"m"}]`
	e.cli.output = func(args []string) (CLIResult, error) {
		if !slices.Equal(args, doctor.Args) {
			t.Errorf("args = %q", args)
		}
		return CLIResult{Stdout: []byte(out), Code: 1}, nil
	}
	checks, err := e.set.System.Doctor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 3 || checks[1].Status != "fail" || checks[1].Hint != "Load the kvm module." || checks[2].Status != "warn" {
		t.Fatalf("checks = %+v", checks)
	}

	e.cli.output = func([]string) (CLIResult, error) {
		return CLIResult{Stderr: "error: unknown flag --format\n", Code: 2}, nil
	}
	if _, err := e.set.System.Doctor(ctx); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("Doctor with exit code 2 = %v", err)
	}

	e.cli.output = nil
	if _, err := e.set.System.Doctor(ctx); errCode(err) != CodeUnavailable {
		t.Fatalf("Doctor with no CLI = %v", err)
	}
}

func TestLogs(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.set.System.Logs(ctx, 10); errCode(err) != CodeNotFound {
		t.Fatalf("Logs with no file = %v", err)
	}
	if err := os.MkdirAll(e.paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	text := `{"time":"2026-01-02T03:04:05Z","level":"INFO","msg":"daemon started","pid":42}
{"time":"2026-01-02T03:04:06Z","level":"WARN","msg":"slow"}
`
	if err := os.WriteFile(e.paths.DaemonLog(), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := e.set.System.Logs(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Lines) != 2 || p.Lines[0].Message != "daemon started" || p.Path != e.paths.DaemonLog() {
		t.Fatalf("Logs = %+v", p)
	}

	// Follow: new lines after the offset.
	f, err := os.OpenFile(e.paths.DaemonLog(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"level":"ERROR","msg":"third"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	next, err := e.set.System.LogsAfter(ctx, p.Offset, 100)
	if err != nil || len(next.Lines) != 1 || next.Lines[0].Message != "third" {
		t.Fatalf("LogsAfter = %+v, %v", next, err)
	}

	// The path that the daemon reports wins, but only a file named
	// sandpitd.log.
	other := filepath.Join(t.TempDir(), "sandpitd.log")
	if err := os.WriteFile(other, []byte(`{"msg":"other"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.srv.Lock()
	e.srv.Info.Paths = map[string]string{"daemon_log": other}
	e.srv.Unlock()
	if p, err := e.set.System.Logs(ctx, 10); err != nil || p.Path != other {
		t.Fatalf("Logs with a reported path = %+v, %v", p, err)
	}
	secret := filepath.Join(t.TempDir(), "secrets.json")
	if err := os.WriteFile(secret, []byte(`{"msg":"secret"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{secret, "relative/sandpitd.log", filepath.Dir(other) + "/x/../sandpitd.log"} {
		e.srv.Lock()
		e.srv.Info.Paths = map[string]string{"daemon_log": bad}
		e.srv.Unlock()
		if p, err := e.set.System.Logs(ctx, 10); err != nil || p.Path != e.paths.DaemonLog() {
			t.Errorf("Logs with the reported path %q = %+v, %v", bad, p, err)
		}
	}
}

func TestStartStopDaemon(t *testing.T) {
	e := newEnv(t, downClient(t))
	ctx := context.Background()
	e.cli.output = func(args []string) (CLIResult, error) {
		if args[1] == "daemon" && args[2] == "start" {
			return CLIResult{Stderr: "Starting sandpitd...\nError: cannot start the daemon: no runsc\nHint: Install runsc.\n", Code: 1}, nil
		}
		return CLIResult{}, nil
	}
	_, err := e.set.System.StartDaemon(ctx)
	if errCode(err) != CodeUnavailable || AsError(err).Message != "cannot start the daemon: no runsc" || AsError(err).Hint != "Install runsc." {
		t.Fatalf("StartDaemon = %v", err)
	}
	st, err := e.set.System.StopDaemon(ctx)
	if err != nil || st.Connected {
		t.Fatalf("StopDaemon = %+v, %v", st, err)
	}
	if err := e.set.System.restartForTest(ctx); err == nil {
		t.Fatal("RestartDaemon worked with a daemon that cannot start")
	}
	want := [][]string{
		{"--no-input", "daemon", "start", "--timeout", "30s"},
		{"--no-input", "daemon", "stop"},
		{"--no-input", "daemon", "stop"},
		{"--no-input", "daemon", "start", "--timeout", "30s"},
	}
	if got := e.cli.all(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("CLI calls = %q", got)
	}
	if st := e.set.System.State(ctx); st.Connected || st.Error == "" || st.Socket == "" {
		t.Fatalf("State = %+v", st)
	}
}

// restartForTest calls RestartDaemon and drops the state.
func (s *SystemService) restartForTest(ctx context.Context) error {
	_, err := s.RestartDaemon(ctx)
	return err
}

func TestStopDaemonNoCLI(t *testing.T) {
	// With no CLI, StopDaemon asks the daemon over the API. The fake
	// daemon answers 202 and then stops, as the real daemon does.
	e := newEnv(t)
	if _, err := e.set.System.StopDaemon(context.Background()); err != nil {
		t.Fatalf("StopDaemon = %v", err)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/system/shutdown")); n != 1 {
		t.Fatalf("shutdown requests = %d", n)
	}
}

func TestStartDaemonRunning(t *testing.T) {
	e := newEnv(t)
	e.srv.Lock()
	e.srv.Info.Version = "9.9.9"
	e.srv.Info.Pid = ptr(4242)
	e.srv.Unlock()
	st, err := e.set.System.StartDaemon(context.Background())
	if err != nil || !st.Connected || st.Version != "9.9.9" || st.PID != 4242 {
		t.Fatalf("StartDaemon = %+v, %v", st, err)
	}
	if n := len(e.cli.all()); n != 0 {
		t.Fatalf("StartDaemon ran the CLI for a running daemon: %q", e.cli.all())
	}
}

func TestServiceInstall(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	st, err := e.set.System.ServiceStatus(ctx)
	if err != nil || st.Installed || st.Kind != "systemd" {
		t.Fatalf("ServiceStatus = %+v, %v", st, err)
	}
	if strings.ContainsRune(st.Path, 0x1b) {
		t.Errorf("the path has a control character: %q", st.Path)
	}
	st, err = e.set.System.InstallService(ctx)
	if err != nil || !st.Installed {
		t.Fatalf("InstallService = %+v, %v", st, err)
	}
	// The daemon runs, so InstallService does not start it.
	if n := len(e.cli.all()); n != 0 {
		t.Fatalf("CLI calls = %q", e.cli.all())
	}
	st, err = e.set.System.UninstallService(ctx)
	if err != nil || st.Installed {
		t.Fatalf("UninstallService = %+v, %v", st, err)
	}
	if want := []string{"install", "uninstall"}; !slices.Equal(e.svc.calls, want) {
		t.Fatalf("manager calls = %q", e.svc.calls)
	}

	e.svc.installErr = service.ErrRoot
	if _, err := e.set.System.InstallService(ctx); errCode(err) != CodeForbidden {
		t.Errorf("InstallService as root = %v", err)
	}
	e.svc.installErr = service.ErrTranslocated
	if _, err := e.set.System.InstallService(ctx); errCode(err) != CodeConflict {
		t.Errorf("InstallService from the disk image = %v", err)
	}
	e.svc.installErr = service.ErrNoServiceManager
	if _, err := e.set.System.InstallService(ctx); errCode(err) != CodeConflict {
		t.Errorf("InstallService with no service manager = %v", err)
	}
	e.svc.installErr = errors.New("disk full")
	if _, err := e.set.System.InstallService(ctx); errCode(err) != CodeInternal {
		t.Errorf("InstallService with an error = %v", err)
	}
}

func TestServiceInstallStartsDaemon(t *testing.T) {
	e := newEnv(t, downClient(t))
	e.cli.output = func([]string) (CLIResult, error) { return CLIResult{}, nil }
	if _, err := e.set.System.InstallService(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"--no-input", "daemon", "start", "--timeout", "30s"}}
	if got := e.cli.all(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("CLI calls = %q", got)
	}
}

func TestServiceManagerError(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.NewService = func() (service.Manager, error) { return nil, errors.New("no home folder") }
	})
	if _, err := e.set.System.ServiceStatus(context.Background()); errCode(err) != CodeUnavailable {
		t.Fatalf("ServiceStatus = %v", err)
	}
}

func TestSystemInfo(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.set.System.Info(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.System.DiskUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.System.DaemonSettings(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := e.set.System.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Backend: ptr("gvisor")})
	if err != nil || s.Backend != "gvisor" {
		t.Fatalf("UpdateDaemonSettings = %+v, %v", s, err)
	}
}

func TestUpdateDaemonSettingsChecks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := func(r api.Resources) api.DaemonSettingsUpdate { return api.DaemonSettingsUpdate{Resources: &r} }
	bad := []api.DaemonSettingsUpdate{
		{Backend: ptr("docker")},
		{Backend: ptr("")},
		res(api.Resources{Cpus: ptr(-1)}),
		res(api.Resources{Cpus: ptr(257)}),
		res(api.Resources{MemoryBytes: ptr(int64(-1))}),
		res(api.Resources{MemoryBytes: ptr(int64(255 << 20))}),
		res(api.Resources{MemoryBytes: ptr(int64(1<<50 + 1))}),
		res(api.Resources{DiskBytes: ptr(int64(1<<30 - 1))}),
		res(api.Resources{DiskBytes: ptr(int64(1<<50 + 1))}),
	}
	for _, u := range bad {
		if _, err := e.set.System.UpdateDaemonSettings(ctx, u); errCode(err) != CodeInvalid {
			t.Errorf("UpdateDaemonSettings(%+v) = %v, want invalid", u, err)
		}
	}
	if n := len(e.srv.RequestsTo("PUT", "/v1/system/settings")); n != 0 {
		t.Fatalf("the daemon got %d bad changes", n)
	}
	// 0 selects the default of the host, and the smallest sizes pass.
	for _, u := range []api.DaemonSettingsUpdate{
		res(api.Resources{Cpus: ptr(0), MemoryBytes: ptr(int64(0)), DiskBytes: ptr(int64(0))}),
		res(api.Resources{Cpus: ptr(256), MemoryBytes: ptr(int64(256 << 20)), DiskBytes: ptr(int64(1 << 30))}),
		{Backend: ptr("auto")},
	} {
		if _, err := e.set.System.UpdateDaemonSettings(ctx, u); err != nil {
			t.Errorf("UpdateDaemonSettings(%+v) = %v", u, err)
		}
	}
}

// The app starts the daemon at its own start, unless a preference, another
// host or a daemon that runs says no.
func TestAutoStartDaemon(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, prefs, host string
		up                bool
		want              int
	}{
		{name: "the default", want: 1},
		{name: "the name of the local daemon", host: "local", want: 1},
		{name: "a preferences file with an error", prefs: "editor: [", want: 1},
		{name: "off", prefs: "start_daemon: false\n"},
		{name: "another socket", host: "unix:///tmp/other.sock"},
		{name: "the daemon runs", up: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			mods := []func(*Deps){func(d *Deps) { d.Host = c.host }}
			if !c.up {
				mods = append(mods, downClient(t))
			}
			e := newEnv(t, mods...)
			if c.prefs != "" {
				e.writePrefs(t, c.prefs)
			}
			e.cli.output = func([]string) (CLIResult, error) { return CLIResult{}, nil }
			if err := AutoStartDaemon(ctx, e.set.System); err != nil {
				t.Fatal(err)
			}
			if got := len(e.cli.all()); got != c.want {
				t.Errorf("%d CLI calls, want %d", got, c.want)
			}
		})
	}
}

// State and the events tell that a start runs, and why it failed.
func TestDaemonStartState(t *testing.T) {
	e := newEnv(t, downClient(t))
	ctx := context.Background()
	var in DaemonState
	fail := true
	e.cli.output = func([]string) (CLIResult, error) {
		in = e.set.System.State(ctx)
		if fail {
			return CLIResult{Stderr: "Error: no runsc\n", Code: 1}, nil
		}
		return CLIResult{}, nil
	}
	if err := AutoStartDaemon(ctx, e.set.System); errCode(err) != CodeUnavailable {
		t.Fatalf("AutoStartDaemon = %v", err)
	}
	if !in.Start.Running || in.Start.Error != nil {
		t.Errorf("the state in the start: %+v", in.Start)
	}
	if st := e.set.System.State(ctx); st.Connected || st.Start.Running || st.Start.Error == nil || st.Start.Error.Message != "no runsc" {
		t.Errorf("the state after the failed start: %+v", st.Start)
	}
	fail = false
	if _, err := e.set.System.StartDaemon(ctx); err != nil {
		t.Fatal(err)
	}
	if st := e.set.System.State(ctx); st.Start != (DaemonStart{}) {
		t.Errorf("the state after the start: %+v", st.Start)
	}
	e.emitter.mu.Lock()
	defer e.emitter.mu.Unlock()
	if s := e.emitter.starts; len(s) != 4 || !s[0].Running || s[1].Error == nil || !s[2].Running || s[3] != (DaemonStart{}) {
		t.Errorf("events %+v", s)
	}
}

// The error of a failed start is gone after a daemon has answered, also
// when that daemon stops again: it is not the reason any more.
func TestDaemonStartErrorGoes(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "d.sock")
	c, err := client.New("unix://" + socket)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, func(d *Deps) { d.Client = c })
	ctx := context.Background()
	e.cli.output = func([]string) (CLIResult, error) {
		return CLIResult{Stderr: "Error: no runsc\n", Code: 1}, nil
	}
	if err := AutoStartDaemon(ctx, e.set.System); err == nil {
		t.Fatal("AutoStartDaemon gave no error")
	}
	if st := e.set.System.State(ctx); st.Start.Error == nil {
		t.Fatalf("the state after the failed start: %+v", st)
	}
	srv, err := clienttest.StartAt(socket)
	if err != nil {
		t.Fatal(err)
	}
	st := e.set.System.State(ctx)
	srv.Close()
	if !st.Connected || st.Start.Error != nil {
		t.Errorf("the state with a daemon: %+v", st)
	}
	if st := e.set.System.State(ctx); st.Connected || st.Start.Error != nil {
		t.Errorf("the state after the daemon stopped: %+v", st)
	}
}
