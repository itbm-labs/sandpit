package plugin

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// Default times of a driver.
const (
	// DefaultStartTimeout is the time that a plug-in gets to write its
	// handshake line.
	DefaultStartTimeout = 10 * time.Second
	// RestartWindow is the time after a restart in which the driver does
	// not start a plug-in again: a plug-in that stops in this time stays
	// failed.
	RestartWindow = 10 * time.Minute

	// infoTimeout is the time that the Info call of a start gets.
	infoTimeout = 30 * time.Second
	// pollInterval is the time between two checks of the process.
	pollInterval = 250 * time.Millisecond
	// healthInterval is the time between two health checks.
	healthInterval = 30 * time.Second
	// healthTimeout is the time that a health check gets.
	healthTimeout = 5 * time.Second
	// healthFailures is the number of failed health checks in a row
	// after which the driver stops the plug-in.
	healthFailures = 3
	// restartDelay is the time between a stop and the restart.
	restartDelay = 500 * time.Millisecond
	// killWait is the time that a stop of a plug-in process gets.
	killWait = 5 * time.Second
	// crashWait is the time that a call that failed with "unavailable"
	// waits until the driver sees that the process stopped.
	crashWait = 2 * time.Second
	// diskFileTimeout is the time of the DiskFile call, which has no
	// context.
	diskFileTimeout = 30 * time.Second
	// maxEnv is the largest number of items of Options.Env.
	maxEnv = 64
	// maxEnvItem is the largest item of Options.Env in bytes.
	maxEnvItem = 32 << 10
)

// timing holds the times of a driver. Tests make them shorter.
type timing struct {
	start          time.Duration
	info           time.Duration
	poll           time.Duration
	health         time.Duration
	healthTimeout  time.Duration
	healthFailures int
	restartDelay   time.Duration
	restartWindow  time.Duration
	killWait       time.Duration
	crashWait      time.Duration
}

func defaultTiming() timing {
	return timing{
		start:          DefaultStartTimeout,
		info:           infoTimeout,
		poll:           pollInterval,
		health:         healthInterval,
		healthTimeout:  healthTimeout,
		healthFailures: healthFailures,
		restartDelay:   restartDelay,
		restartWindow:  RestartWindow,
		killWait:       killWait,
		crashWait:      crashWait,
	}
}

// Options configure the drivers of the plug-ins.
type Options struct {
	// SocketDir is the folder of the plug-in sockets and logs: the
	// PluginsDir of the daemon. The driver makes it with mode 0700. Each
	// start of a plug-in gets a new folder <name>.<random> in it, and the
	// driver removes the old folders of the plug-in.
	SocketDir string
	// SandboxesDir is the folder of the data folders of the sandboxes
	// (driverplugin.Host.SandboxesDir).
	SandboxesDir string
	// RuntimeDir is the folder of the runtime folders of the sandboxes
	// (driverplugin.Host.RuntimeDir). The endpoints of a sandbox must be
	// in RuntimeDir/<id>.
	RuntimeDir string
	// StateDir is a folder for the files of the plug-in. It can be empty.
	// The driver makes it with mode 0700.
	StateDir string
	// Version is the Sandpit version of the daemon.
	Version string
	// Env are more environment variables of the plug-in, as KEY=VALUE.
	// An item replaces a variable of the clean environment with the same
	// name. Names that start with PLUGIN_ and the handshake cookie are not
	// allowed.
	Env []string
	// StartTimeout is the time that a plug-in gets to start. Zero means
	// DefaultStartTimeout.
	StartTimeout time.Duration
	// Logger gets the messages of the driver and the clean log lines of
	// the plug-in. Nil means no log.
	Logger *slog.Logger
	// Bus gets the driver-plugin alerts. It can be nil.
	Bus *events.Bus

	// timing replaces the default times in tests.
	timing *timing
}

// State is the state of a plug-in.
type State string

// States of a plug-in.
const (
	// StateStarting: the first start of the program runs.
	StateStarting State = "starting"
	// StateRunning: the program runs and answers.
	StateRunning State = "running"
	// StateRestarting: the program stopped, and the driver starts it
	// again.
	StateRestarting State = "restarting"
	// StateFailed: the program did not start, or stopped again soon after
	// a restart. Snapshot.Error tells why.
	StateFailed State = "failed"
	// StateStopped: Close stopped the program.
	StateStopped State = "stopped"
)

// Snapshot describes a plug-in at one time.
type Snapshot struct {
	// Name, Path and SHA256 come from the settings.
	Name   string
	Path   string
	SHA256 string
	State  State
	// Error tells why the plug-in is failed, restarting or starting. It is
	// clean text, and it is empty while the plug-in runs.
	Error string
	// Kind, Capabilities and Version come from the plug-in. They are empty
	// when the plug-in never started.
	Kind         string
	Capabilities []string
	Version      string
	// PID is the process ID of the running program, or 0.
	PID int
	// Restarts is the number of restarts after a stop of the program.
	Restarts int
	// StartedAt is the start time of the running program.
	StartedAt time.Time
}

// Driver is the host side of one driver plug-in. Backend returns the
// backend.Driver of the plug-in. A Driver is safe for concurrent use.
type Driver struct {
	p     config.DriverPlugin
	o     Options
	t     timing
	sum   []byte
	log   *slog.Logger
	logf  *capWriter
	run   string // o.RuntimeDir, clean
	data  string // o.SandboxesDir, clean
	be    backend.Driver
	close chan struct{}

	mu       sync.Mutex
	state    State
	err      string
	proc     *process
	info     driverplugin.Info
	hasInfo  bool
	restarts int
	restart  time.Time // the time of the last restart
	changed  chan struct{}
	closed   bool
	// wg counts the goroutines that own a process.
	wg sync.WaitGroup
}

var _ backend.Driver = (*Driver)(nil)

// Load starts the plug-ins of the settings in parallel. It returns a
// driver for each plug-in name, also for a plug-in that did not start: its
// Check tells why, and its Snapshot has StateFailed. It skips a second
// plug-in with the same name.
func Load(ctx context.Context, plugins []config.DriverPlugin, o Options) map[string]*Driver {
	out := make(map[string]*Driver, len(plugins))
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	seen := make(map[string]bool, len(plugins))
	for _, p := range plugins {
		if seen[p.Name] {
			logger(o).Warn("the settings have a second driver plug-in with the same name; the daemon ignores it", "plugin", cleanText(p.Name, 64))
			continue
		}
		seen[p.Name] = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := New(ctx, p, o)
			mu.Lock()
			out[p.Name] = d
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// New starts the plug-in p and returns its driver. It returns when the
// plug-in answers or when the start fails. The start fails when ctx ends
// before the plug-in gives its information. A driver whose start failed
// is not nil: its state is StateFailed. The caller must call Close.
func New(ctx context.Context, p config.DriverPlugin, o Options) *Driver {
	p.Args = slices.Clone(p.Args)
	o.Env = slices.Clone(o.Env)
	d := &Driver{
		p:       p,
		o:       o,
		t:       defaultTiming(),
		log:     logger(o).With("plugin", cleanText(p.Name, 64)),
		close:   make(chan struct{}),
		state:   StateStarting,
		changed: make(chan struct{}),
	}
	if o.timing != nil {
		d.t = *o.timing
	}
	if o.StartTimeout > 0 {
		d.t.start = o.StartTimeout
	}
	d.be = d
	if err := d.prepare(); err != nil {
		d.failStart(err)
		return d
	}
	proc, err := d.launch(ctx)
	if err != nil {
		d.failStart(err)
		return d
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		proc.requestStop()
		return d
	}
	d.proc = proc
	d.info = proc.info
	d.hasInfo = true
	d.be = variant(d, proc.info)
	d.setState(StateRunning, "")
	proc.adopted()
	d.mu.Unlock()
	d.log.Info("the driver plug-in started", "pid", proc.pid, "kind", string(proc.info.Kind), "capabilities", capStrings(proc.info))
	return d
}

func logger(o Options) *slog.Logger {
	if o.Logger != nil {
		return o.Logger
	}
	return slog.New(slog.DiscardHandler)
}

// prepare checks the settings and the options, and makes the folders and
// the log file.
func (d *Driver) prepare() error {
	if err := checkPlugin(d.p); err != nil {
		return err
	}
	sum, err := hex.DecodeString(d.p.SHA256)
	if err != nil {
		return errors.New("the sha256 of the plug-in is not 64 hex digits")
	}
	d.sum = sum
	for _, f := range []struct {
		what string
		p    *string
	}{
		{"the plug-in socket folder", &d.o.SocketDir},
		{"the sandboxes folder", &d.o.SandboxesDir},
		{"the runtime folder", &d.o.RuntimeDir},
	} {
		if *f.p == "" || !filepath.IsAbs(*f.p) {
			return fmt.Errorf("%s must be an absolute path", f.what)
		}
		*f.p = filepath.Clean(*f.p)
	}
	if d.o.StateDir != "" {
		if !filepath.IsAbs(d.o.StateDir) {
			return errors.New("the plug-in state folder must be an absolute path")
		}
		d.o.StateDir = filepath.Clean(d.o.StateDir)
		if err := os.MkdirAll(d.o.StateDir, 0o700); err != nil {
			return fmt.Errorf("make the plug-in state folder: %w", err)
		}
	}
	d.run, d.data = d.o.RuntimeDir, d.o.SandboxesDir
	if err := checkEnv(d.o.Env); err != nil {
		return err
	}
	if err := prepareSocketDir(d.o.SocketDir, d.p.Name); err != nil {
		return err
	}
	f, err := openCapWriter(filepath.Join(d.o.SocketDir, d.p.Name+".log"), maxLogFile)
	if err != nil {
		return fmt.Errorf("open the plug-in log file: %w", err)
	}
	d.logf = f
	return nil
}

// checkPlugin checks an entry of drivers.plugins. The error does not hold
// the arguments.
func checkPlugin(p config.DriverPlugin) error {
	switch {
	case !validName(p.Name):
		return errors.New("the plug-in name must be 1 to 32 lower-case letters, digits and \"-\", and start with a letter")
	case p.Path == "" || !filepath.IsAbs(p.Path) || strings.IndexFunc(p.Path, unsafeRune) >= 0 || len(p.Path) > driverplugin.MaxPath:
		return errors.New("the plug-in path must be an absolute path with no control character")
	case !validSHA256(p.SHA256):
		return errors.New("the sha256 of the plug-in must be 64 hex digits")
	case len(p.Args) > config.MaxPluginArgs:
		return fmt.Errorf("the plug-in has more than %d arguments", config.MaxPluginArgs)
	}
	for i, a := range p.Args {
		if len(a) > maxArg || strings.IndexByte(a, 0) >= 0 {
			return fmt.Errorf("argument %d of the plug-in is longer than %d bytes or has a NUL byte", i+1, maxArg)
		}
	}
	return nil
}

// maxArg is the largest argument of a plug-in (the limit of package
// config).
const maxArg = 4096

// validName accepts a plug-in name: 1 to 32 lower-case letters, digits
// and "-", and the first character is a letter.
func validName(s string) bool {
	if s == "" || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// checkEnv checks Options.Env. The error does not hold the values.
func checkEnv(env []string) error {
	if len(env) > maxEnv {
		return fmt.Errorf("the plug-in environment has more than %d items", maxEnv)
	}
	for i, e := range env {
		k, _, ok := strings.Cut(e, "=")
		switch {
		case !ok || !validEnvName(k):
			return fmt.Errorf("item %d of the plug-in environment is not KEY=VALUE with a valid name", i+1)
		case len(e) > maxEnvItem || strings.IndexByte(e, 0) >= 0:
			return fmt.Errorf("item %d of the plug-in environment is longer than %d bytes or has a NUL byte", i+1, maxEnvItem)
		case strings.HasPrefix(strings.ToUpper(k), "PLUGIN_") || strings.EqualFold(k, driverplugin.MagicCookieKey):
			return fmt.Errorf("the plug-in environment cannot set %s", k)
		}
	}
	return nil
}

func validEnvName(k string) bool {
	if k == "" || len(k) > 256 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// failStart records a first start that failed.
func (d *Driver) failStart(err error) {
	msg := cleanText(err.Error(), maxErrText)
	d.mu.Lock()
	if !d.closed {
		d.setState(StateFailed, msg)
	}
	d.mu.Unlock()
	d.log.Error("the driver plug-in did not start", "err", msg)
	d.alert(fmt.Sprintf("The driver plug-in %s did not start: %s", d.p.Name, msg),
		map[string]string{"reason": "start", "action": "none"})
}

// setState sets the state and wakes the goroutines that wait for a
// change. d.mu must be held.
func (d *Driver) setState(s State, msg string) {
	d.state = s
	d.err = msg
	close(d.changed)
	d.changed = make(chan struct{})
}

// alert sends a driver-plugin alert. The message and the details are
// clean text.
func (d *Driver) alert(msg string, details map[string]string) {
	if d.o.Bus == nil {
		return
	}
	details["plugin"] = cleanText(d.p.Name, maxWord)
	d.o.Bus.Alert("", events.Alert{Kind: events.AlertDriverPlugin, Message: cleanText(msg, maxErrText), Details: details})
}

// launch starts a process of the plug-in in a new goroutine, which then
// watches the process until it ends. It returns when the process answers
// or when the start fails. The caller must use the process (Driver.proc
// and process.adopted) or stop it (process.requestStop): the goroutine
// starts to watch the process only after one of the two.
func (d *Driver) launch(ctx context.Context) (*process, error) {
	type result struct {
		p   *process
		err error
	}
	ch := make(chan result, 1)
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		if lockStartThread {
			// The parent-death signal of the plug-in belongs to the
			// thread that starts it (see sysProcAttr). This goroutine
			// keeps its thread until the process ends, and Go ends the
			// thread when the goroutine returns.
			runtime.LockOSThread()
		}
		p, err := d.startProcess(ctx)
		ch <- result{p, err}
		if err != nil {
			return
		}
		select {
		case <-p.ready:
		case <-p.stop:
		}
		d.watch(p)
	}()
	r := <-ch
	return r.p, r.err
}

// Close stops the plug-in and waits until its process ends. The sandboxes
// of the plug-in keep running. Close always returns nil.
func (d *Driver) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	p := d.proc
	d.proc = nil
	d.setState(StateStopped, "")
	d.mu.Unlock()
	close(d.close)
	if p != nil {
		p.requestStop()
	}
	d.wg.Wait()
	if d.logf != nil {
		_ = d.logf.Close()
	}
	d.log.Info("the driver plug-in stopped")
	return nil
}

// Backend returns the backend.Driver of the plug-in. It implements the
// optional interfaces of the capabilities of the plug-in (see the package
// documentation). It does not change after New.
func (d *Driver) Backend() backend.Driver { return d.be }

// Snapshot returns the state of the plug-in.
func (d *Driver) Snapshot() Snapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := Snapshot{
		Name:     d.p.Name,
		Path:     d.p.Path,
		SHA256:   d.p.SHA256,
		State:    d.state,
		Error:    d.err,
		Restarts: d.restarts,
	}
	if d.hasInfo {
		s.Kind = string(d.info.Kind)
		s.Capabilities = capStrings(d.info)
		s.Version = d.info.Version
	}
	if d.proc != nil && d.state == StateRunning {
		s.PID = d.proc.pid
		s.StartedAt = d.proc.started
	}
	return s
}

func capStrings(i driverplugin.Info) []string {
	out := make([]string, 0, len(i.Capabilities))
	for _, c := range i.Capabilities {
		out = append(out, string(c))
	}
	return out
}

// has tells if the plug-in has the capability c.
func (d *Driver) has(c driverplugin.Capability) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hasInfo && d.info.Has(c)
}

// stopping sets the state before terminate closes the connection to p, which
// can take killWait. So a new call waits for the next process.
func (d *Driver) stopping(p *process, msg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed && d.proc == p {
		d.setState(StateRestarting, msg)
	}
}

// crashed handles a process that stopped by itself (reason "exited") or
// that did not answer the health check (reason "health"). It starts the
// plug-in again when the restart budget allows it.
func (d *Driver) crashed(p *process, reason, msg string) {
	d.mu.Lock()
	if d.closed || d.proc != p {
		d.mu.Unlock()
		return
	}
	d.proc = nil
	now := time.Now()
	if d.restarts > 0 && now.Sub(d.restart) < d.t.restartWindow {
		m := fmt.Sprintf("%s, again within %s of a restart", msg, d.t.restartWindow)
		d.setState(StateFailed, m)
		d.mu.Unlock()
		d.log.Error("the driver plug-in stopped again; the daemon does not start it again", "reason", reason)
		d.alert(fmt.Sprintf("The driver plug-in %s stopped again soon after a restart (%s). The daemon does not start it again. Restart the daemon to start the plug-in.", d.p.Name, msg),
			map[string]string{"reason": reason, "action": "none"})
		return
	}
	d.setState(StateRestarting, msg)
	d.mu.Unlock()
	d.log.Warn("the driver plug-in stopped; the daemon starts it again", "reason", reason)
	d.alert(fmt.Sprintf("The driver plug-in %s stopped (%s). The daemon starts it again. The sandboxes of the plug-in continue to run.", d.p.Name, msg),
		map[string]string{"reason": reason, "action": "restart"})

	select {
	case <-d.close:
		return
	case <-time.After(d.t.restartDelay):
	}
	// Close cancels the context of the restart, so that the start does
	// not wait for the information of the plug-in.
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	go func() {
		select {
		case <-d.close:
			cancel()
		case <-stop:
		}
	}()
	np, err := d.launch(ctx)
	close(stop)
	cancel()
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		if np != nil {
			np.requestStop()
		}
		return
	}
	if err == nil {
		if err = sameInfo(d.info, np.info); err != nil {
			np.requestStop()
		}
	}
	if err != nil {
		m := cleanText(err.Error(), maxErrText)
		d.setState(StateFailed, "the plug-in did not start again: "+m)
		d.mu.Unlock()
		d.log.Error("the driver plug-in did not start again", "err", m)
		d.alert(fmt.Sprintf("The driver plug-in %s did not start again: %s. Restart the daemon after you correct the problem.", d.p.Name, m),
			map[string]string{"reason": "start", "action": "none"})
		return
	}
	d.proc = np
	d.restarts++
	d.restart = now
	d.setState(StateRunning, "")
	np.adopted()
	d.mu.Unlock()
	d.log.Info("the driver plug-in started again", "pid", np.pid)
}

// sameInfo checks that a restarted plug-in has the kind and the
// capabilities of its first start: the backend of the daemon does not
// change while the daemon runs.
func sameInfo(first, now driverplugin.Info) error {
	if first.Kind != now.Kind || !slices.Equal(first.Capabilities, now.Capabilities) {
		return errors.New("the plug-in gave another kind or other capabilities than at its first start")
	}
	return nil
}

// current returns the running process. It waits while the plug-in starts
// or restarts, until ctx ends.
func (d *Driver) current(ctx context.Context) (*process, error) {
	for {
		d.mu.Lock()
		switch d.state {
		case StateRunning:
			p := d.proc
			d.mu.Unlock()
			return p, nil
		case StateStarting, StateRestarting:
			ch := d.changed
			d.mu.Unlock()
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			err := d.unavailable()
			d.mu.Unlock()
			return nil, err
		}
	}
}

// unavailable returns the error of a plug-in that is failed or stopped.
// d.mu must be held.
func (d *Driver) unavailable() error {
	msg := "the driver plug-in " + d.p.Name + " is not available"
	switch {
	case d.state == StateStopped:
		msg += ": the daemon stopped it"
	case d.err != "":
		msg += ": " + d.err
	}
	return &Error{msg: cleanText(msg, maxErrText), err: driverplugin.ErrUnavailable}
}

// replacement waits until the driver replaces the process old after a
// stop of old. It returns an error when the driver does not see a stop of
// old in crashWait, when the plug-in fails, or when ctx ends.
func (d *Driver) replacement(ctx context.Context, old *process) (*process, error) {
	deadline := time.NewTimer(d.t.crashWait)
	defer deadline.Stop()
	for {
		d.mu.Lock()
		state, p, ch := d.state, d.proc, d.changed
		d.mu.Unlock()
		switch {
		case state == StateRunning && p != old:
			return p, nil
		case state == StateRunning:
			// The driver has not seen a stop of old yet.
			select {
			case <-ch:
			case <-deadline.C:
				return nil, errors.New("the plug-in did not stop")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case state == StateRestarting || state == StateStarting:
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			return nil, errors.New("the plug-in is not available")
		}
	}
}

// call runs f on the client of the running process. When f fails because
// the plug-in does not answer, and retry is true, call waits for the
// restart of the plug-in and runs f once more. Use retry only for calls
// that can run twice with no harm.
func (d *Driver) call(ctx context.Context, retry bool, f func(c *driverplugin.Client) error) error {
	p, err := d.current(ctx)
	if err != nil {
		return err
	}
	err = p.callError(ctx, f(p.client))
	if err == nil {
		return nil
	}
	if retry && ctx.Err() == nil && errors.Is(err, driverplugin.ErrUnavailable) {
		if np, rerr := d.replacement(ctx, p); rerr == nil {
			err = np.callError(ctx, f(np.client))
			if err == nil {
				return nil
			}
		}
	}
	return d.wrap(err)
}

// callError returns the error err of a call. The driver closes the
// connection of a process that stopped, and gRPC then ends the calls on it
// with the status Canceled. When the caller did not cancel ctx, that is a
// plug-in that does not answer.
func (p *process) callError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) && ctx.Err() == nil && p.conn != nil && p.conn.GetState() == connectivity.Shutdown {
		return &driverplugin.RemoteError{Code: codes.Unavailable, Message: "the plug-in stopped during the call; try again"}
	}
	return err
}

// Error is an error of a driver plug-in. Its message is clean text. It
// wraps the error of the call, so errors.Is works with the errors of
// package driverplugin and with backend.ErrNotRunning.
type Error struct {
	msg string
	err error
}

func (e *Error) Error() string { return e.msg }

// Unwrap returns the error of the call.
func (e *Error) Unwrap() error { return e.err }

// wrap adds the plug-in name to err and cleans its message.
func (d *Driver) wrap(err error) error {
	if err == nil {
		return nil
	}
	var pe *Error
	if errors.As(err, &pe) {
		return err
	}
	return &Error{msg: cleanText("driver plug-in "+d.p.Name+": "+err.Error(), maxErrText), err: err}
}

// errorf returns an *Error that wraps err with a message from format.
func (d *Driver) errorf(err error, format string, args ...any) error {
	return &Error{msg: cleanText("driver plug-in "+d.p.Name+": "+fmt.Sprintf(format, args...), maxErrText), err: err}
}
