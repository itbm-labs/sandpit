// Package service installs and controls the daemon (sandpitd) as a
// per-user service. The desktop app and the CLI use it.
//
// Each operating system has one kind of service:
//
//   - Linux: a systemd user unit, sandpitd.service. When a package or "make
//     install" gave the unit, Install only enables it. Else Install writes
//     the unit to ~/.config/systemd/user. Install does not change a unit in
//     that folder that the user wrote or changed. With no systemd user
//     manager (for example in a container), the kind is "process".
//   - macOS: a launchd agent with the label io.github.itbm-labs.sandpit.sandpitd
//     in ~/Library/LaunchAgents. The agent has AbandonProcessGroup, so the
//     sandbox helpers keep running when the daemon stops.
//   - Windows: the start-up entry "Sandpit Daemon" in the Run key of the
//     user (HKCU). It needs no administrator rights. Windows runs it only
//     at login.
//   - Other systems: the kind "process". There is no service; Start runs
//     sandpitd in the background.
//
// The service manager must never stop the sandboxes. The systemd unit has
// KillMode=process and the launchd agent has AbandonProcessGroup, so a
// stop ends only the daemon process. A new daemon finds the sandboxes
// again.
//
// The kinds startup and process have no service manager that can stop the
// daemon. Their Stop calls Options.Stop, which the CLI and the desktop app
// set to the shutdown call of the API. Their Start runs sandpitd in the
// background, in a new session (a new process group on Windows), with its
// output in the daemon log.
//
// Install never installs the service for root (or, on Windows, for the
// LocalSystem, LocalService or NetworkService accounts). The daemon runs
// as the user who owns the sandboxes. Install does not start the daemon:
// call Start after Install.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// Kind is the kind of per-user service.
type Kind string

// The kinds of service.
const (
	// KindSystemd is a systemd user unit (Linux).
	KindSystemd Kind = "systemd"
	// KindLaunchd is a launchd agent in the gui/<uid> domain (macOS).
	KindLaunchd Kind = "launchd"
	// KindStartup is a start-up entry in the HKCU Run key (Windows).
	KindStartup Kind = "startup"
	// KindProcess means that there is no service manager. The daemon runs
	// as a background process, and it does not start at login.
	KindProcess Kind = "process"
)

// The names of the service.
const (
	// UnitName is the name of the systemd user unit.
	UnitName = "sandpitd.service"
	// LaunchdLabel is the label of the launchd agent.
	LaunchdLabel = "io.github.itbm-labs.sandpit.sandpitd"
	// StartupValueName is the name of the value in the HKCU Run key.
	StartupValueName = "Sandpit Daemon"
	// DesktopBundleID is the bundle ID of the desktop app. The launchd
	// agent names it, so that macOS shows the agent with the app.
	DesktopBundleID = "io.github.itbm-labs.sandpit.desktop"
)

// Errors of the package.
var (
	// ErrRoot tells that Install refused to install the service for root,
	// or for a Windows service account.
	ErrRoot = errors.New("the daemon service is never installed for root or for a system account; install it as your own user")
	// ErrNoServiceManager tells that the host has no per-user service
	// manager. It wraps errors.ErrUnsupported.
	ErrNoServiceManager = fmt.Errorf("no per-user service manager: %w", errors.ErrUnsupported)
	// ErrTranslocated tells that macOS runs the app of the daemon from a
	// temporary folder, which is not there at the next login.
	ErrTranslocated = errors.New("macOS runs Sandpit.app from a temporary folder, because the app is not in the Applications folder; quit Sandpit, drag Sandpit.app to the Applications folder, start it from there, and install the service again")
	// ErrNotInstalled tells that the service is not installed.
	ErrNotInstalled = errors.New("the daemon service is not installed")
)

// Status tells the state of the service.
type Status struct {
	// Kind is the kind of service.
	Kind Kind `json:"kind"`
	// Installed tells if the service manager knows the service: the
	// systemd unit, the launchd property list or the Run value exists.
	Installed bool `json:"installed"`
	// Enabled tells if the service starts at login.
	Enabled bool `json:"enabled"`
	// Running tells if the daemon runs. For systemd and launchd, the
	// service manager tells it. For the kinds startup and process,
	// Options.Running tells it.
	Running bool `json:"running"`
	// Path is the unit file, the property list or the registry value of
	// the service.
	Path string `json:"path,omitempty"`
	// Detail is a short note for the user, for example why the kind is
	// process. It is plain text with no control characters.
	Detail string `json:"detail,omitempty"`
}

// Runner runs a command and returns its combined output.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

// RunnerFunc is a Runner from a function.
type RunnerFunc func(ctx context.Context, name string, args ...string) (string, error)

// Run calls f.
func (f RunnerFunc) Run(ctx context.Context, name string, args ...string) (string, error) {
	return f(ctx, name, args...)
}

// Options configure a Manager. All fields are optional.
type Options struct {
	// DaemonPath is the absolute path of sandpitd (sandpitd.exe on
	// Windows). Install needs it, unless a package gave the systemd unit.
	// Start of the kinds startup and process also needs it.
	DaemonPath string
	// HomeDir is the home folder of the user. Empty: os.UserHomeDir.
	HomeDir string
	// ConfigDir is the base config folder of the user. Install writes the
	// systemd user unit to ConfigDir/systemd/user. Empty: HomeDir/.config,
	// which the systemd user manager reads.
	ConfigDir string
	// LogDir is the folder of the daemon log (sandpitd.log). The launchd
	// agent and the kinds startup and process send the output of
	// sandpitd to that file. Empty: the state folder of paths.Default.
	LogDir string
	// UID is the user ID, for the launchd domain gui/<UID>. Zero: the ID
	// of the current process.
	UID int
	// Run runs the service manager commands (systemctl and launchctl).
	// Nil: a runner that uses os/exec and keeps at most 64 KiB of output.
	Run Runner
	// LookPath finds a command in PATH. Nil: exec.LookPath.
	LookPath func(string) (string, error)
	// Stop asks the running daemon to stop, for example with the shutdown
	// call of the API. The kinds startup and process use it, because they
	// have no service manager that can stop the daemon. It returns an
	// error that wraps errors.ErrUnsupported when the daemon cannot do
	// this. Nil: Stop of these kinds gives such an error.
	Stop func(ctx context.Context) error
	// Running tells if the daemon answers. The kinds startup and process
	// use it for Status.Running. Nil: Running is false.
	Running func(ctx context.Context) bool
}

// Manager installs and controls the per-user service of the daemon.
type Manager interface {
	// Kind returns the kind of service.
	Kind() Kind
	// Install writes the service file (when no package gave it) and makes
	// the daemon start at login. It does not start the daemon. It refuses
	// root with ErrRoot.
	Install(ctx context.Context) error
	// Uninstall removes the start at login and the service file that
	// Install wrote. It never removes a file that a package installed, or
	// a systemd unit that the user wrote or changed.
	// For systemd and launchd, it also stops the daemon, because the
	// service manager runs it. The sandboxes keep running.
	Uninstall(ctx context.Context) error
	// Start starts the daemon. It does not wait until the daemon answers,
	// and it does not check if a daemon runs already.
	Start(ctx context.Context) error
	// Stop stops the daemon. The sandboxes keep running.
	Stop(ctx context.Context) error
	// Status returns the state of the service.
	Status(ctx context.Context) (Status, error)
}

// New returns the Manager of this operating system. On Linux with no
// systemd user manager, and on systems with no supported service manager,
// it returns a Manager of the kind process.
func New(o Options) (Manager, error) {
	if err := o.fill(); err != nil {
		return nil, err
	}
	return newPlatform(o)
}

// getuid returns the user ID of the process. Tests replace it.
var getuid = os.Getuid

// systemAccountFn tells if the process runs as a Windows service account.
// Tests replace it.
var systemAccountFn = systemAccount

// fill sets the defaults of o.
func (o *Options) fill() error {
	if o.HomeDir == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("find the home folder: %w", err)
		}
		o.HomeDir = h
	}
	if o.ConfigDir == "" {
		o.ConfigDir = filepath.Join(o.HomeDir, ".config")
	}
	if o.LogDir == "" {
		p, err := paths.Default()
		if err != nil {
			return err
		}
		o.LogDir = p.StateDir
	}
	o.LogDir = filepath.Clean(o.LogDir)
	if o.DaemonPath != "" {
		o.DaemonPath = filepath.Clean(o.DaemonPath)
	}
	if o.UID == 0 {
		o.UID = getuid()
	}
	if o.Run == nil {
		o.Run = RunnerFunc(execRun)
	}
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	return nil
}

// privileged tells if the process runs as root or as a Windows service
// account. Install refuses then.
func (o *Options) privileged() bool {
	return getuid() == 0 || o.UID == 0 || systemAccountFn()
}

// running calls o.Running.
func (o *Options) running(ctx context.Context) bool {
	return o.Running != nil && o.Running(ctx)
}

// stop calls o.Stop.
func (o *Options) stop(ctx context.Context) error {
	if o.Stop == nil {
		return fmt.Errorf("stop the daemon: %w", errors.ErrUnsupported)
	}
	return o.Stop(ctx)
}

// logFile is the daemon log in LogDir. It is the same file as
// paths.Paths.DaemonLog.
func (o *Options) logFile() string { return filepath.Join(o.LogDir, "sandpitd.log") }

// maxOutput is the most output that the default runner keeps.
const maxOutput = 64 << 10

// execRun runs a command with os/exec.
func execRun(ctx context.Context, name string, args ...string) (string, error) {
	var buf limitedBuffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	return buf.String(), err
}

// limitedBuffer keeps the first maxOutput bytes that it gets.
type limitedBuffer struct{ b bytes.Buffer }

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxOutput - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string { return l.b.String() }

// run runs a command with the runner of o. When the command fails, the
// error names the command and holds the start of its output.
func (o *Options) run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := o.Run.Run(ctx, name, args...)
	if err != nil {
		return out, commandError(name, args, out, err)
	}
	return out, nil
}

// commandError makes the error of a command that failed.
func commandError(name string, args []string, out string, err error) error {
	line := strings.Join(append([]string{filepath.Base(name)}, args...), " ")
	if msg := cleanText(out, 300); msg != "" {
		return fmt.Errorf("%s failed: %s", line, msg)
	}
	return fmt.Errorf("%s failed: %w", line, err)
}

// cleanText makes command output or a registry value safe to show: it
// joins the lines, replaces control and bidi characters with a space and
// cuts the text to at most limit bytes.
func cleanText(s string, limit int) string {
	if len(s) > 4*limit {
		s = s[:4*limit]
	}
	var b strings.Builder
	space := false
	for _, r := range s {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' || unicode.IsSpace(r) {
			space = true
			continue
		}
		sep := space && b.Len() > 0
		space = false
		n := utf8.RuneLen(r)
		if sep {
			n++
		}
		if b.Len()+n > limit {
			break
		}
		if sep {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// checkPath checks a path that goes into a service file: an absolute,
// clean path in valid UTF-8 with no control characters. With windows true,
// it uses the rules of Windows paths and also refuses a double quote.
func checkPath(what, p string, windows bool) error {
	switch {
	case p == "":
		return fmt.Errorf("the %s is not set", what)
	case !utf8.ValidString(p):
		return fmt.Errorf("the %s is not valid UTF-8", what)
	case strings.IndexFunc(p, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029'
	}) >= 0:
		return fmt.Errorf("the %s has a control character", what)
	}
	if windows {
		if strings.Contains(p, `"`) {
			return fmt.Errorf("the %s has a double quote", what)
		}
		if !isWindowsAbs(p) {
			return fmt.Errorf("the %s %q is not an absolute Windows path", what, p)
		}
		return nil
	}
	if !strings.HasPrefix(p, "/") || cleanSlash(p) != p {
		return fmt.Errorf("the %s %q is not an absolute, clean path", what, p)
	}
	return nil
}

// cleanSlash cleans a path with forward slashes, on all systems.
func cleanSlash(p string) string { return filepath.ToSlash(filepath.Clean(filepath.FromSlash(p))) }

// isWindowsAbs tells if p is an absolute Windows path: a drive path
// (C:\x) or a UNC path (\\server\share\x). It works on all systems.
func isWindowsAbs(p string) bool {
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0] | 0x20
		return c >= 'a' && c <= 'z'
	}
	if strings.HasPrefix(p, `\\`) && !strings.HasPrefix(p, `\\?\`) && !strings.HasPrefix(p, `\\.\`) {
		parts := strings.Split(p[2:], `\`)
		return len(parts) >= 3 && parts[0] != "" && parts[1] != ""
	}
	return false
}

// writeFile writes data to name with mode 0644: it writes a temporary file
// in the same folder and renames it. It makes the folder (mode 0755) when
// it does not exist. It returns false when the file has this data already.
func writeFile(name string, data []byte) (bool, error) {
	if old, err := readSmall(name); err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	f, err := os.CreateTemp(dir, ".sandpit-*.tmp")
	if err != nil {
		return false, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, name); err != nil {
		return false, err
	}
	return true, nil
}

// readSmall reads a regular file of at most 1 MiB. It does not follow a
// symbolic link at name.
func readSmall(name string) ([]byte, error) {
	fi, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

// spawnFunc starts a command and does not wait for it. Tests replace it.
type spawnFunc func(*exec.Cmd) error

// startDetached starts sandpitd in the background, in a new session (a new
// process group on Windows), with its output appended to the daemon log.
// A goroutine waits for the process, so that it does not stay as a
// zombie.
func startDetached(o *Options, windows bool, spawn spawnFunc) error {
	if err := checkPath("daemon path", o.DaemonPath, windows); err != nil {
		return err
	}
	if err := os.MkdirAll(o.LogDir, 0o700); err != nil {
		return fmt.Errorf("make the log folder: %w", err)
	}
	logf, err := os.OpenFile(o.logFile(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open the daemon log: %w", err)
	}
	defer logf.Close()
	var lastErr error
	for _, attempt := range detachAttempts() {
		cmd := exec.Command(o.DaemonPath)
		cmd.Stdin = nil
		cmd.Stdout, cmd.Stderr = logf, logf
		cmd.Dir = rootDir(o.DaemonPath)
		attempt(cmd)
		if lastErr = spawn(cmd); lastErr == nil {
			if cmd.Process != nil {
				go func() { _ = cmd.Wait() }()
			}
			return nil
		}
	}
	return fmt.Errorf("start %s: %w", o.DaemonPath, lastErr)
}

// startCmd is the default spawnFunc.
func startCmd(cmd *exec.Cmd) error { return cmd.Start() }
