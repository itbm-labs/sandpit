//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Timeouts of the harness. They are long, because the host can be slow and
// another test run can use the same CPUs.
const (
	// daemonStartTimeout is the time for a daemon to answer after its start.
	daemonStartTimeout = 60 * time.Second
	// daemonStopTimeout is the time for a daemon to stop after SIGTERM (on
	// Windows, after POST /v1/system/shutdown).
	daemonStopTimeout = 30 * time.Second
	// cliTimeout is the default time for one CLI command.
	cliTimeout = 3 * time.Minute
	// processTimeout is the time for the processes of a sandbox to stop
	// after its removal.
	processTimeout = 30 * time.Second
)

// Daemon is one sandpitd with its own folders. Make one with NewDaemon, or
// use the shared daemon with Shared.
//
// The methods that take a testing.TB stop the test with t.Fatal when the
// harness cannot do the step. They are safe to call from one goroutine at
// a time; Run, Exec and Client are also safe for concurrent use.
type Daemon struct {
	// Name is a short name for messages.
	Name string
	// Paths are the folders of the daemon.
	Paths paths.Paths
	// Home is the HOME of the daemon and of each CLI command.
	Home string
	// LogPath is the file with the stdout and stderr of sandpitd. The log
	// level is debug.
	LogPath string

	base      string
	settings  map[string]any
	extraEnv  []string
	noPull    bool
	pullOnce  sync.Once
	pullErr   error
	clientMu  sync.Mutex
	sdk       *client.Client
	stateMu   sync.Mutex
	cmd       *exec.Cmd
	exited    chan struct{}
	exitErr   error
	logOffset int64
}

// DaemonOption changes a new daemon.
type DaemonOption func(*Daemon)

// WithSettings adds settings to settings.yaml before the first start. The
// harness merges them into its base settings (see baseSettings). A nested
// map merges key by key.
func WithSettings(s map[string]any) DaemonOption {
	return func(d *Daemon) { d.settings = mergeMaps(d.settings, s) }
}

// WithEnv adds K=V variables to the environment of the daemon.
func WithEnv(kv ...string) DaemonOption {
	return func(d *Daemon) { d.extraEnv = append(d.extraEnv, kv...) }
}

// WithoutTemplate makes a daemon that does not pull the test template at
// its start.
func WithoutTemplate() DaemonOption {
	return func(d *Daemon) { d.noPull = true }
}

// NewDaemon makes and starts a daemon for the test. It pulls the test
// template (from a local archive after the first pull of the run). At the
// end of the test, the cleanup removes all sandboxes (sandpit rm -f),
// stops the daemon and checks that no runsc or sandpit-vmm process of the
// daemon is left. When the test failed, the cleanup writes the daemon log
// to the test log, and the logs to the folder of SANDPIT_E2E_LOGS.
func NewDaemon(t testing.TB, opts ...DaemonOption) *Daemon {
	t.Helper()
	requireSuite(t)
	d, err := newDaemon(sanitize(t.Name()), opts...)
	if err != nil {
		t.Fatalf("make a daemon: %v", err)
	}
	t.Cleanup(func() {
		// The removal of the sandboxes removes the logs of their helpers.
		d.keepLogs(t)
		err := d.shutdown()
		if err != nil {
			t.Errorf("stop daemon %s: %v", d.Name, err)
		}
		d.keepLogs(t)
		if t.Failed() {
			t.Logf("log of daemon %s (%s):\n%s", d.Name, d.LogPath, d.logTail(0))
		}
		d.removeFolders(t.Logf)
	})
	if err := d.start(); err != nil {
		t.Fatalf("start daemon %s: %v", d.Name, err)
	}
	if err := d.PullTemplateErr(); err != nil {
		t.Fatalf("daemon %s: %v", d.Name, err)
	}
	return d
}

func newDaemon(name string, opts ...DaemonOption) (*Daemon, error) {
	base, err := os.MkdirTemp("", "sandpit-e2e-")
	if err != nil {
		return nil, err
	}
	// The runtime folder holds the sockets of each sandbox, so it needs a
	// short path (see runtimeBase).
	rt, err := os.MkdirTemp(runtimeBase, "spe2e-")
	if err != nil {
		os.RemoveAll(base)
		return nil, err
	}
	if len(name) > 40 {
		name = name[:40]
	}
	d := &Daemon{
		Name: name,
		Paths: paths.Paths{
			ConfigDir:  filepath.Join(base, "config"),
			DataDir:    filepath.Join(base, "data"),
			StateDir:   filepath.Join(base, "state"),
			RuntimeDir: rt,
		},
		Home:     filepath.Join(base, "home"),
		LogPath:  filepath.Join(base, "sandpitd.out"),
		base:     base,
		settings: baseSettings(),
	}
	for _, o := range opts {
		o(d)
	}
	for _, dir := range []string{d.Paths.ConfigDir, d.Paths.DataDir, d.Paths.StateDir, d.Home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	if err := os.Chmod(rt, 0o700); err != nil {
		return nil, err
	}
	if err := d.writeSettings(d.settings); err != nil {
		return nil, err
	}
	// The secrets of the daemon, and the credentials that the CLI keeps for
	// remote hosts.
	for _, f := range []string{d.Paths.SecretsFile(), hostcreds.SecretsFile(d.Paths)} {
		if err := prepareSecretStore(f); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// baseSettings are the settings of each test daemon: the backend of the
// run (SANDPIT_E2E_BACKEND), runsc.path, network.upstream_ca_file and
// microvm.openvmm_path. The backend is always explicit, so that "auto"
// does not select another backend on a host that has more than one.
func baseSettings() map[string]any {
	s := map[string]any{"backend": suite.backend}
	if suite.runsc != "" {
		s["runsc"] = map[string]any{"path": suite.runsc}
	}
	if suite.upstreamCA != "" {
		s["network"] = map[string]any{"upstream_ca_file": suite.upstreamCA}
	}
	if suite.openvmm != "" {
		s["microvm"] = map[string]any{"openvmm_path": suite.openvmm}
	}
	return s
}

// mergeMaps returns a copy of a with the keys of b. Nested maps merge.
func mergeMaps(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		if bm, ok := v.(map[string]any); ok {
			if am, ok := out[k].(map[string]any); ok {
				out[k] = mergeMaps(am, bm)
				continue
			}
		}
		out[k] = v
	}
	return out
}

// sanitize makes a test name safe for a file name and a sandbox name.
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// SettingsPath returns the path of settings.yaml.
func (d *Daemon) SettingsPath() string { return d.Paths.SettingsFile() }

// WriteSettings writes settings.yaml: the base settings of the harness and
// extra (nested maps merge). The daemon reads the file at its start and at
// Reload.
func (d *Daemon) WriteSettings(t testing.TB, extra map[string]any) {
	t.Helper()
	if err := d.writeSettings(mergeMaps(baseSettings(), extra)); err != nil {
		t.Fatalf("write %s: %v", d.SettingsPath(), err)
	}
}

func (d *Daemon) writeSettings(s map[string]any) error {
	data, err := yaml.Marshal(s)
	if err != nil {
		return err
	}
	d.settings = s
	return os.WriteFile(d.SettingsPath(), data, 0o600)
}

// env returns the environment of the daemon and of the CLI: the
// environment of the test without the Sandpit, XDG, D-Bus and home
// variables, plus the home folder and the folders of the daemon. The CLI
// does not start a daemon: the harness starts and stops it.
func (d *Daemon) env() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(k, "SANDPIT_"), strings.HasPrefix(k, "XDG_"),
			k == "DBUS_SESSION_BUS_ADDRESS", homeVar(k):
			continue
		}
		out = append(out, kv)
	}
	out = append(out, homeEnv(d.Home)...)
	return append(out,
		"SANDPIT_CONFIG_DIR="+d.Paths.ConfigDir,
		"SANDPIT_DATA_DIR="+d.Paths.DataDir,
		"SANDPIT_STATE_DIR="+d.Paths.StateDir,
		"SANDPIT_RUNTIME_DIR="+d.Paths.RuntimeDir,
		"SANDPIT_AUTOSTART=0",
	)
}

// Env returns the environment for a CLI command of this daemon.
func (d *Daemon) Env() []string { return d.env() }

// Start starts the daemon and waits until it answers.
func (d *Daemon) Start(t testing.TB) {
	t.Helper()
	if err := d.start(); err != nil {
		t.Fatalf("start daemon %s: %v", d.Name, err)
	}
}

func (d *Daemon) start() error {
	d.stateMu.Lock()
	if d.runningLocked() {
		d.stateMu.Unlock()
		return errors.New("the daemon runs already")
	}
	cmd, exited, err := d.spawnLocked()
	d.stateMu.Unlock()
	if err != nil {
		return err
	}
	c := d.Client()
	deadline := time.Now().Add(daemonStartTimeout)
	for {
		select {
		case <-exited:
			return fmt.Errorf("sandpitd exited at its start (%v); log:\n%s", d.exitError(), d.logTail(d.logOffset))
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := c.Health(ctx)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			<-exited
			return fmt.Errorf("sandpitd did not answer in %v (%v); log:\n%s", daemonStartTimeout, err, d.logTail(d.logOffset))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// spawnLocked starts the sandpitd process. The caller holds stateMu.
func (d *Daemon) spawnLocked() (*exec.Cmd, chan struct{}, error) {
	logf, err := os.OpenFile(d.LogPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, err
	}
	defer logf.Close()
	if fi, err := logf.Stat(); err == nil {
		d.logOffset = fi.Size()
	}
	fmt.Fprintf(logf, "=== e2e: start sandpitd at %s\n", time.Now().UTC().Format(time.RFC3339Nano))
	cmd := exec.Command(filepath.Join(suite.binDir, programFile("sandpitd")), "--log-stderr", "--log-level", "debug")
	cmd.Env = append(d.env(), d.extraEnv...)
	cmd.Dir = daemonDir
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = daemonProcAttr()
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	exited := make(chan struct{})
	d.cmd, d.exited, d.exitErr = cmd, exited, nil
	go func() {
		err := cmd.Wait()
		d.stateMu.Lock()
		d.exitErr = err
		d.stateMu.Unlock()
		close(exited)
	}()
	return cmd, exited, nil
}

func (d *Daemon) exitError() error {
	d.stateMu.Lock()
	defer d.stateMu.Unlock()
	return d.exitErr
}

func (d *Daemon) runningLocked() bool {
	if d.cmd == nil {
		return false
	}
	select {
	case <-d.exited:
		return false
	default:
		return true
	}
}

// Running tells if the daemon process runs.
func (d *Daemon) Running() bool {
	d.stateMu.Lock()
	defer d.stateMu.Unlock()
	return d.runningLocked()
}

// PID returns the process ID of the daemon, or 0.
func (d *Daemon) PID() int {
	d.stateMu.Lock()
	defer d.stateMu.Unlock()
	if !d.runningLocked() {
		return 0
	}
	return d.cmd.Process.Pid
}

// Stop stops the daemon with SIGTERM (on Windows, with the request POST
// /v1/system/shutdown) and waits until it exits. The sandboxes keep
// running.
func (d *Daemon) Stop(t testing.TB) {
	t.Helper()
	if err := d.stop(syscall.SIGTERM); err != nil {
		t.Fatalf("stop daemon %s: %v", d.Name, err)
	}
}

// Kill stops the daemon with SIGKILL (on Windows, with TerminateProcess),
// as a crash does. The sandboxes keep running.
func (d *Daemon) Kill(t testing.TB) {
	t.Helper()
	if err := d.stop(syscall.SIGKILL); err != nil {
		t.Fatalf("kill daemon %s: %v", d.Name, err)
	}
}

// Restart stops the daemon as Stop does and starts it again.
func (d *Daemon) Restart(t testing.TB) {
	t.Helper()
	d.Stop(t)
	d.Start(t)
}

func (d *Daemon) stop(sig syscall.Signal) error {
	d.stateMu.Lock()
	if !d.runningLocked() {
		d.stateMu.Unlock()
		return nil
	}
	cmd, exited := d.cmd, d.exited
	d.stateMu.Unlock()
	if err := sendStop(d, cmd.Process, sig); err != nil && !errors.Is(err, os.ErrProcessDone) {
		select {
		case <-exited:
			// The daemon stopped anyway.
		default:
			_ = cmd.Process.Kill()
			<-exited
			return fmt.Errorf("stop sandpitd with %v: %w; it was killed", sig, err)
		}
	}
	select {
	case <-exited:
	case <-time.After(daemonStopTimeout):
		_ = cmd.Process.Kill()
		<-exited
		return fmt.Errorf("sandpitd did not stop in %v after %v; it was killed", daemonStopTimeout, sig)
	}
	if err := d.exitError(); err != nil && sig == syscall.SIGTERM {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 0 {
			return fmt.Errorf("sandpitd exited with an error after SIGTERM: %v", err)
		}
	}
	return nil
}

// Reload makes the daemon read the settings and the policy again. On Unix,
// it sends SIGHUP and waits until the log shows the reload. Windows has no
// SIGHUP, so there the daemon restarts (see Restart).
func (d *Daemon) Reload(t testing.TB) {
	t.Helper()
	d.reload(t)
}

// Client returns a Go SDK client of the daemon. It connects to the Unix
// socket of the daemon, or to its named pipe on Windows.
func (d *Daemon) Client() *client.Client {
	d.clientMu.Lock()
	defer d.clientMu.Unlock()
	if d.sdk == nil {
		c, err := client.New(hostURL(d.Paths.Socket()), client.WithUserAgent("sandpit-e2e"))
		if err != nil {
			panic(fmt.Sprintf("e2e: make a client for %s: %v", d.Paths.Socket(), err))
		}
		d.sdk = c
	}
	return d.sdk
}

// hostURL returns the host value of the SDK for the socket of a daemon:
// npipe:////./pipe/NAME for a named pipe (\\.\pipe\NAME on Windows), else
// unix:// and the socket path.
func hostURL(socket string) string {
	if name, ok := strings.CutPrefix(socket, paths.PipePrefix); ok {
		return "npipe:////./pipe/" + name
	}
	return "unix://" + socket
}

// Context returns a context for SDK calls that ends with the test or after
// cliTimeout.
func Context(t testing.TB) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), cliTimeout)
	t.Cleanup(cancel)
	return ctx
}

// logSize returns the size of the log file.
func (d *Daemon) logSize() int64 {
	fi, err := os.Stat(d.LogPath)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// maxLogDump is the most log that the harness writes to the test log.
const maxLogDump = 512 << 10

// logTail returns the log from offset from, at most maxLogDump bytes from
// its end.
func (d *Daemon) logTail(from int64) string {
	f, err := os.Open(d.LogPath)
	if err != nil {
		return fmt.Sprintf("(cannot read the log: %v)", err)
	}
	defer f.Close()
	size := d.logSize()
	if size-from > maxLogDump {
		from = size - maxLogDump
	}
	if from < 0 {
		from = 0
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return fmt.Sprintf("(cannot read the log: %v)", err)
	}
	b, _ := io.ReadAll(f)
	return string(b)
}

// Log returns the daemon log from the last start.
func (d *Daemon) Log() string { return d.logTail(d.logOffset) }

// shutdown removes all sandboxes, stops the daemon, and checks that no
// process of the daemon is left. It kills left processes.
func (d *Daemon) shutdown() error {
	var errs []error
	if !d.Running() {
		// The sandboxes can run without a daemon. Start it to remove them.
		if err := d.start(); err != nil {
			errs = append(errs, fmt.Errorf("start the daemon to remove the sandboxes: %w", err))
		}
	}
	if d.Running() {
		if err := d.removeAll(); err != nil {
			errs = append(errs, err)
		}
		// A rootless daemon unpacks the templates with subordinate IDs, so
		// only the daemon can remove them.
		if err := d.removeTemplates(); err != nil {
			errs = append(errs, err)
		}
		if err := d.stop(syscall.SIGTERM); err != nil {
			errs = append(errs, err)
		}
	}
	if left := waitNoProcesses(d.Paths.RuntimeDir+string(filepath.Separator), processTimeout); len(left) > 0 {
		killProcesses(left)
		errs = append(errs, fmt.Errorf("processes of the daemon were left after the removal of all sandboxes (now killed):\n%s", formatProcs(left)))
	}
	return errors.Join(errs...)
}

// removeAll removes all sandboxes with sandpit rm -f.
func (d *Daemon) removeAll() error {
	r := d.run(RunOptions{}, "ls", "-a", "-q")
	if r.Code != 0 {
		return fmt.Errorf("list the sandboxes: %s", r)
	}
	names := strings.Fields(r.Stdout)
	if len(names) == 0 {
		return nil
	}
	if r := d.run(RunOptions{}, append([]string{"rm", "-f"}, names...)...); r.Code != 0 {
		return fmt.Errorf("remove the sandboxes: %s", r)
	}
	return nil
}

// removeTemplates removes all templates with sandpit template rm.
func (d *Daemon) removeTemplates() error {
	r := d.run(RunOptions{}, "--format", "json", "template", "ls")
	if r.Code != 0 {
		return fmt.Errorf("list the templates: %s", r)
	}
	var list []api.Template
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		return fmt.Errorf("read the output of template ls: %v\n%s", err, r)
	}
	if len(list) == 0 {
		return nil
	}
	args := []string{"template", "rm"}
	for _, tpl := range list {
		args = append(args, tpl.Id)
	}
	if r := d.run(RunOptions{}, args...); r.Code != 0 {
		return fmt.Errorf("remove the templates: %s", r)
	}
	return nil
}

// removeFolders removes the folders of the daemon. Files of guest root in
// a rootless sandbox can belong to a subordinate ID (see removeTree), so an
// error is only logged.
func (d *Daemon) removeFolders(logf func(string, ...any)) {
	for _, dir := range []string{d.base, d.Paths.RuntimeDir} {
		if err := removeTree(dir); err != nil {
			logf("cannot remove %s: %v", dir, err)
		}
	}
}

// Result is the result of a CLI command.
type Result struct {
	Args   []string
	Stdout string
	Stderr string
	Code   int
}

// String describes the result for a failure message.
func (r Result) String() string {
	return fmt.Sprintf("sandpit %s: exit code %d\n--- stdout:\n%s\n--- stderr:\n%s", strings.Join(r.Args, " "), r.Code, r.Stdout, r.Stderr)
}

// RunOptions change a CLI command.
type RunOptions struct {
	// Stdin is the input of the command. The default is no input.
	Stdin io.Reader
	// Dir is the working folder. The default is the HOME of the daemon.
	Dir string
	// Env has more K=V variables.
	Env []string
	// Timeout is the longest time for the command. The default is
	// cliTimeout. At the timeout, the harness kills the command.
	Timeout time.Duration
}

// Run runs the sandpit CLI with args against the daemon, and returns its
// output and exit code. It fails the test only when the command cannot
// start or does not stop in time.
func (d *Daemon) Run(t testing.TB, args ...string) Result {
	t.Helper()
	return d.RunWith(t, RunOptions{}, args...)
}

// RunWith runs the sandpit CLI with options.
func (d *Daemon) RunWith(t testing.TB, o RunOptions, args ...string) Result {
	t.Helper()
	r := d.run(o, args...)
	if r.Code == -1 {
		t.Fatalf("%s", r)
	}
	return r
}

// MustRun runs the sandpit CLI and fails the test when the exit code is
// not 0.
func (d *Daemon) MustRun(t testing.TB, args ...string) Result {
	t.Helper()
	r := d.Run(t, args...)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	return r
}

func (d *Daemon) run(o RunOptions, args ...string) Result {
	r := Result{Args: args, Code: -1}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = cliTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := d.Command(ctx, args...)
	cmd.Env = append(cmd.Env, o.Env...)
	if o.Dir != "" {
		cmd.Dir = o.Dir
	}
	cmd.Stdin = o.Stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	r.Stdout, r.Stderr = stdout.String(), stderr.String()
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		r.Stderr += fmt.Sprintf("\n(e2e: the command did not stop in %v and was killed)", timeout)
	case err == nil:
		r.Code = 0
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		r.Code = ee.ExitCode()
	default:
		r.Stderr += fmt.Sprintf("\n(e2e: %v)", err)
	}
	return r
}

// Command returns an exec.Cmd for the sandpit CLI with the environment of
// the daemon. Use it for a command that needs a terminal (see StartTerm).
func (d *Daemon) Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(suite.binDir, programFile("sandpit")), args...)
	cmd.Env = d.env()
	cmd.Dir = d.Home
	return cmd
}
