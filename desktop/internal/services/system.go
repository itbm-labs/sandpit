package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itbm/sandpit/desktop/internal/doctor"
	"github.com/itbm/sandpit/desktop/internal/logs"
	"github.com/itbm/sandpit/internal/service"
	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

// daemonWait is how long StartDaemon and InstallService wait for the
// daemon to answer.
const daemonWait = 30 * time.Second

// DaemonState tells if the app can reach the daemon.
type DaemonState struct {
	// Connected tells that the daemon answers.
	Connected bool `json:"connected"`
	// Version is the version of the daemon.
	Version string `json:"version,omitempty"`
	// PID is the process ID of the daemon, or 0.
	PID int `json:"pid,omitempty"`
	// Socket is the API socket that the app uses.
	Socket string `json:"socket"`
	// Error tells why the app cannot reach the daemon.
	Error string `json:"error,omitempty"`
}

// ServiceStatus is the state of the per-user service of the daemon.
type ServiceStatus struct {
	// Kind is systemd, launchd, startup or process. The kind process
	// means that the computer has no per-user service manager.
	Kind string `json:"kind"`
	// Installed tells that the service exists.
	Installed bool `json:"installed"`
	// Enabled tells that the service starts the daemon at login.
	Enabled bool `json:"enabled"`
	// Running tells that the daemon runs.
	Running bool `json:"running"`
	// Path is the unit file, the property list or the registry value.
	Path string `json:"path,omitempty"`
	// Detail is a short note, for example why the kind is process.
	Detail string `json:"detail,omitempty"`
}

// SystemService shows the state of the daemon and controls it.
type SystemService struct {
	d *Deps
}

// Info returns the system information of the daemon.
func (s *SystemService) Info(ctx context.Context) (*api.SystemInfo, error) {
	return s.d.Client.SystemInfo(ctx)
}

// DiskUsage returns the disk use of templates and sandboxes.
func (s *SystemService) DiskUsage(ctx context.Context) (*api.DiskUsage, error) {
	return s.d.Client.DiskUsage(ctx)
}

// DaemonSettings returns the default backend and resources of the daemon.
func (s *SystemService) DaemonSettings(ctx context.Context) (*api.DaemonSettings, error) {
	return s.d.Client.DaemonSettings(ctx)
}

// UpdateDaemonSettings changes the default backend and resources. Send
// only the fields that change, so that the daemon does not write its
// current defaults into settings.yaml. A resources value of 0 selects the
// default of the host.
func (s *SystemService) UpdateDaemonSettings(ctx context.Context, u api.DaemonSettingsUpdate) (*api.DaemonSettings, error) {
	if err := checkSettingsUpdate(u); err != nil {
		return nil, err
	}
	return s.d.Client.UpdateDaemonSettings(ctx, u)
}

// Limits of the daemon settings, as in the daemon. The value 0 selects
// the default of the host.
const (
	maxSettingsCPUs   = 256
	minSettingsMemory = 256 << 20
	minSettingsDisk   = 1 << 30
	maxSettingsSize   = 1 << 50
)

// settingsBackends are the backend names that the daemon settings take.
var settingsBackends = []string{"auto", "gvisor", "libkrun", "vz", "microvm", "openvmm"}

// checkSettingsUpdate checks a change of the daemon settings before the app
// sends it, with the rules of the daemon.
func checkSettingsUpdate(u api.DaemonSettingsUpdate) error {
	if u.Backend != nil && !slices.Contains(settingsBackends, *u.Backend) {
		return invalidf("the backend must be auto, gvisor, libkrun, vz, microvm or openvmm")
	}
	r := u.Resources
	if r == nil {
		return nil
	}
	if r.Cpus != nil && (*r.Cpus < 0 || *r.Cpus > maxSettingsCPUs) {
		return invalidf("the number of CPUs must be from 0 to %d", maxSettingsCPUs)
	}
	if r.MemoryBytes != nil && (*r.MemoryBytes < 0 || *r.MemoryBytes > maxSettingsSize ||
		*r.MemoryBytes > 0 && *r.MemoryBytes < minSettingsMemory) {
		return invalidf("the memory must be 0 or from 256 MiB to 1 PiB")
	}
	if r.DiskBytes != nil && (*r.DiskBytes < 0 || *r.DiskBytes > maxSettingsSize ||
		*r.DiskBytes > 0 && *r.DiskBytes < minSettingsDisk) {
		return invalidf("the disk size must be 0 or from 1 GiB to 1 PiB")
	}
	return nil
}

// State tells if the daemon answers.
func (s *SystemService) State(ctx context.Context) DaemonState {
	st := DaemonState{Socket: s.d.Client.Socket()}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := s.d.Client.SystemInfo(ctx)
	if err != nil {
		st.Error = AsError(err).Message
		return st
	}
	st.Connected = true
	st.Version = cleanText(info.Version, 128)
	if info.Pid != nil {
		st.PID = *info.Pid
	}
	return st
}

// ServiceStatus returns the state of the per-user service of the daemon.
func (s *SystemService) ServiceStatus(ctx context.Context) (*ServiceStatus, error) {
	m, err := s.d.NewService()
	if err != nil {
		return nil, errorf(CodeUnavailable, "%v", err)
	}
	return s.status(ctx, m)
}

func (s *SystemService) status(ctx context.Context, m service.Manager) (*ServiceStatus, error) {
	st, err := m.Status(ctx)
	if err != nil {
		return nil, errorf(CodeUnavailable, "%v", err)
	}
	return &ServiceStatus{
		Kind:      string(st.Kind),
		Installed: st.Installed,
		Enabled:   st.Enabled,
		Running:   st.Running,
		Path:      cleanText(st.Path, 1024),
		Detail:    cleanText(st.Detail, 1024),
	}, nil
}

// InstallService installs the per-user service of the daemon (a systemd
// user unit, a launchd agent or a Windows start-up entry), so that the
// daemon starts at login. Then it starts the daemon when it does not run.
func (s *SystemService) InstallService(ctx context.Context) (*ServiceStatus, error) {
	m, err := s.d.NewService()
	if err != nil {
		return nil, errorf(CodeUnavailable, "%v", err)
	}
	if err := m.Install(ctx); err != nil {
		switch {
		case errors.Is(err, service.ErrRoot):
			return nil, &Error{Code: CodeForbidden, Message: err.Error()}
		case errors.Is(err, service.ErrNoServiceManager):
			return nil, &Error{Code: CodeConflict, Message: err.Error(), Hint: "Start the daemon with Start instead. It then does not start at login."}
		}
		return nil, errorf(CodeInternal, "%v", err)
	}
	if !healthy(ctx, s.d.Client) {
		if _, err := s.StartDaemon(ctx); err != nil {
			return nil, err
		}
	}
	return s.status(ctx, m)
}

// UninstallService removes the per-user service of the daemon. For systemd
// and launchd, this also stops the daemon. The sandboxes keep running.
func (s *SystemService) UninstallService(ctx context.Context) (*ServiceStatus, error) {
	m, err := s.d.NewService()
	if err != nil {
		return nil, errorf(CodeUnavailable, "%v", err)
	}
	if err := m.Uninstall(ctx); err != nil {
		return nil, errorf(CodeInternal, "%v", err)
	}
	return s.status(ctx, m)
}

// StartDaemon starts the daemon with "sandpit daemon start", which uses the
// per-user service when it is installed. It waits until the daemon
// answers.
func (s *SystemService) StartDaemon(ctx context.Context) (*DaemonState, error) {
	if healthy(ctx, s.d.Client) {
		st := s.State(ctx)
		return &st, nil
	}
	ctx, cancel := context.WithTimeout(ctx, daemonWait+10*time.Second)
	defer cancel()
	if err := s.runCLI(ctx, "--no-input", "daemon", "start", "--timeout", daemonWait.String()); err != nil {
		return nil, err
	}
	st := s.State(ctx)
	return &st, nil
}

// StopDaemon stops the daemon with "sandpit daemon stop". The sandboxes
// keep running.
func (s *SystemService) StopDaemon(ctx context.Context) (*DaemonState, error) {
	ctx, cancel := context.WithTimeout(ctx, daemonWait)
	defer cancel()
	if err := s.runCLI(ctx, "--no-input", "daemon", "stop"); err != nil {
		var e *Error
		if !errors.As(err, &e) || e.Code != CodeUnavailable {
			return nil, err
		}
		// No CLI: ask the daemon to stop over the API.
		if serr := shutdown(ctx, s.d.Client); serr != nil {
			return nil, err
		}
	}
	st := s.State(ctx)
	return &st, nil
}

// RestartDaemon stops and starts the daemon. The sandboxes keep running.
func (s *SystemService) RestartDaemon(ctx context.Context) (*DaemonState, error) {
	if _, err := s.StopDaemon(ctx); err != nil {
		return nil, err
	}
	return s.StartDaemon(ctx)
}

// runCLI runs the CLI and turns a failure into an *Error with the last
// line of its error output.
func (s *SystemService) runCLI(ctx context.Context, args ...string) error {
	res, err := s.d.CLI.Output(ctx, args...)
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			return e
		}
		if ctx.Err() != nil {
			return errorf(CodeUnavailable, "sandpit %s did not end in time", strings.Join(args[1:3], " "))
		}
		return errorf(CodeInternal, "run sandpit %s: %v", strings.Join(args[1:3], " "), err)
	}
	if res.Code != 0 {
		msg := lastErrorLine(res.Stderr)
		if msg == "" {
			msg = "sandpit " + strings.Join(args[1:3], " ") + " failed"
		}
		return &Error{Code: CodeUnavailable, Message: msg, Hint: "Look at the daemon log in Settings."}
	}
	return nil
}

// lastErrorLine returns the last line of CLI error output that is not
// empty, with no "error: " prefix.
func lastErrorLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return cleanText(strings.TrimPrefix(l, "error: "), 500)
		}
	}
	return ""
}

// shutdown asks the daemon to stop over the API. A daemon with no shutdown
// call gives an error that wraps errors.ErrUnsupported.
func shutdown(ctx context.Context, c *client.Client) error {
	err := c.ShutdownDaemon(ctx)
	var e *client.Error
	if errors.As(err, &e) && (e.Code == client.CodeNotImplemented || e.Status == http.StatusNotFound ||
		e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented) {
		return errors.ErrUnsupported
	}
	return err
}

// Logs returns the last lines of the daemon log, at most 1000. The log is
// a file, so this also works when the daemon does not run. Give the offset
// of the result to LogsAfter to get the next lines.
func (s *SystemService) Logs(ctx context.Context, tail int) (*logs.Page, error) {
	p, err := logs.Tail(s.logPath(ctx), tail)
	if err != nil {
		return nil, errorf(CodeNotFound, "%v", err)
	}
	return &p, nil
}

// LogsAfter returns the lines of the daemon log after offset, at most n.
// Call it again with the new offset to follow the log.
func (s *SystemService) LogsAfter(ctx context.Context, offset int64, n int) (*logs.Page, error) {
	p, err := logs.After(s.logPath(ctx), offset, n)
	if err != nil {
		return nil, errorf(CodeNotFound, "%v", err)
	}
	return &p, nil
}

// logPath returns the path of the daemon log: the path that the daemon
// reports, else the default path of this user.
func (s *SystemService) logPath(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if info, err := s.d.Client.SystemInfo(ctx); err == nil {
		if p := info.Paths["daemon_log"]; isAbsClean(p) && filepath.Base(p) == "sandpitd.log" {
			return p
		}
	}
	return s.d.Paths.DaemonLog()
}

// Doctor runs "sandpit doctor" and returns its checks. It also works when
// the daemon does not run.
func (s *SystemService) Doctor(ctx context.Context) ([]doctor.Check, error) {
	checks, err := doctor.Run(ctx, func(ctx context.Context, args ...string) (doctor.Result, error) {
		res, err := s.d.CLI.Output(ctx, args...)
		return doctor.Result(res), err
	})
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			return nil, e
		}
		return nil, errorf(CodeUnavailable, "%v", err)
	}
	return checks, nil
}

// maxTokens is the largest number of tokens that Tokens returns.
const maxTokens = 1000

// RemoteAccess returns how programs on other computers can reach the
// daemon: the remote socket for SSH and the TLS listener. It has no
// secret. The app itself connects only to the local daemon.
func (s *SystemService) RemoteAccess(ctx context.Context) (*api.RemoteAccess, error) {
	return s.d.Client.RemoteAccess(ctx)
}

// Tokens returns the API tokens of the daemon, with their names, scopes,
// expiry times and last use. The daemon never returns the value of a
// token. To make a token, use the CLI: sandpit token create.
func (s *SystemService) Tokens(ctx context.Context) ([]api.Token, error) {
	list, err := s.d.Client.ListTokens(ctx)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []api.Token{}
	}
	if len(list) > maxTokens {
		list = list[:maxTokens]
	}
	return list, nil
}

// RevokeToken revokes an API token, after the user agrees in a native
// dialog. It returns false when the user cancels. A program that uses the
// token cannot connect to the daemon after this.
func (s *SystemService) RevokeToken(ctx context.Context, id string) (bool, error) {
	if err := checkID("token", id); err != nil {
		return false, err
	}
	list, err := s.d.Client.ListTokens(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(list, func(t api.Token) bool { return t.Id == id })
	if i < 0 {
		return false, errorf(CodeNotFound, "the token does not exist")
	}
	t := list[i]
	if s.d.Dialogs == nil {
		return false, errorf(CodeUnavailable, "the app cannot show dialogs")
	}
	msg := fmt.Sprintf("Revoke the token %s with the scope %s?\n\nA program that uses this token cannot connect to the daemon after this. You cannot undo this.",
		quoteText(t.Name), cleanText(string(t.Scope), 16))
	ok, err := s.d.Dialogs.Confirm(ctx, "Revoke the token", msg, "Revoke")
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return false, nil
		}
		return false, err
	}
	if !ok {
		return false, nil
	}
	if err := s.d.Client.DeleteToken(ctx, t.Id); err != nil {
		return false, err
	}
	return true, nil
}
