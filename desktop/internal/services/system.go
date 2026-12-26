package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/doctor"
	"github.com/itbm-labs/sandpit/desktop/internal/logs"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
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
	// Start tells about the last start of the daemon by this app. Only
	// SystemService.State sets it: the event of the event stream does not
	// (see EventDaemonStart).
	Start DaemonStart `json:"start"`
}

// EventDaemonStart carries the state of a start of the daemon by the app
// (DaemonStart) when it changes.
const EventDaemonStart = "sandpit:daemon-start"

// DaemonStart is the state of the start of the daemon by this app.
type DaemonStart struct {
	// Running tells that a start has not ended.
	Running bool `json:"running"`
	// Error is the error of the last start, or nil when it worked.
	Error *Error `json:"error,omitempty"`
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

	// startMu makes the starts of the daemon one at a time.
	startMu sync.Mutex
	mu      sync.Mutex
	start   DaemonStart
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
	st.Start = s.startState(err == nil)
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
		case errors.Is(err, service.ErrTranslocated):
			return nil, &Error{Code: CodeConflict, Message: err.Error()}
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
// answers. A second call waits for the first one.
func (s *SystemService) StartDaemon(ctx context.Context) (*DaemonState, error) {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if healthy(ctx, s.d.Client) {
		s.setStart(DaemonStart{})
		st := s.State(ctx)
		return &st, nil
	}
	s.setStart(DaemonStart{Running: true})
	ctx, cancel := context.WithTimeout(ctx, daemonWait+10*time.Second)
	defer cancel()
	if err := s.runCLI(ctx, "--no-input", "daemon", "start", "--timeout", daemonWait.String()); err != nil {
		s.setStart(DaemonStart{Error: AsError(err)})
		return nil, err
	}
	s.setStart(DaemonStart{})
	st := s.State(ctx)
	return &st, nil
}

// AutoStartDaemon starts the daemon when the app starts: when the
// preference StartDaemon is on, the app uses the local daemon of this user
// and the daemon does not run. It is a function and not a method, so that
// the front end cannot call it. The front end shows the result from
// SystemService.State and from the event EventDaemonStart.
func AutoStartDaemon(ctx context.Context, s *SystemService) error {
	// The CLI starts only the daemon of the default socket.
	if h := strings.TrimSpace(s.d.Host); h != "" && h != "local" {
		return nil
	}
	// A bad preferences file gives the defaults.
	if p, _ := s.d.Prefs.Load(); !p.StartDaemon {
		return nil
	}
	_, err := s.StartDaemon(ctx)
	return err
}

// startState returns the state of the last start. When the daemon answers,
// the error of an old start is gone: after the next stop of the daemon, it
// is not the reason any more.
func (s *SystemService) startState(connected bool) DaemonStart {
	s.mu.Lock()
	defer s.mu.Unlock()
	if connected {
		s.start.Error = nil
	}
	return s.start
}

// setStart changes the state of the start, and sends it when it changed.
func (s *SystemService) setStart(st DaemonStart) {
	s.mu.Lock()
	changed := s.start.Running != st.Running || s.start.Error != nil || st.Error != nil
	s.start = st
	s.mu.Unlock()
	if changed {
		s.d.Emitter.Emit(EventDaemonStart, st)
	}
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

// runCLI runs the CLI and turns a failure into an *Error with the message
// and the hint of its error output (cliError).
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
		msg, hint := cliError(strings.Split(res.Stderr, "\n"))
		if msg == "" {
			msg = "sandpit " + strings.Join(args[1:3], " ") + " failed"
		}
		if hint == "" {
			hint = "Look at the daemon log in Settings."
		}
		return &Error{Code: CodeUnavailable, Message: msg, Hint: hint}
	}
	return nil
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
// daemon: the remote socket for SSH, the TLS listener and the HTTP listener.
// It has no secret. The app itself connects only to the local daemon.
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

// Limits of the event sinks and the plug-ins that the app shows.
const (
	// maxSinks is the largest number of event sinks that Sinks returns:
	// the sinks of the settings and the sinks of the organisation policy.
	maxSinks = 128
	// maxPlugins is the largest number of driver plug-ins that Plugins
	// returns.
	maxPlugins = 64
	// maxSinkWord is the longest name, type, state or event type of a
	// sink or a plug-in in bytes.
	maxSinkWord = 64
	// maxSinkTypes is the largest number of event types of a sink.
	maxSinkTypes = 64
)

// Limits of a sink credential. They are the limits of the daemon.
const (
	// MaxSinkHeaders is the largest number of headers in the credential
	// of a sink.
	MaxSinkHeaders = 16
	// maxSinkHeaderName is the longest header name in bytes.
	maxSinkHeaderName = 64
	// maxSinkHeaderValue is the longest header value in bytes.
	maxSinkHeaderValue = 8 << 10
	// maxSinkHeaderTotal is the largest total size of the names and the
	// values of a credential.
	maxSinkHeaderTotal = 32 << 10
	// maxSinkName is the longest sink name in bytes.
	maxSinkName = 32
)

// SinkHeader is a credential header of an event sink: a name, for example
// Authorization, and its value. The value goes from the app to the daemon
// and nowhere else.
type SinkHeader struct {
	// Name is the header name.
	Name string `json:"name"`
	// Value is the secret value of the header.
	Value string `json:"value"`
}

// Sinks returns the event sinks of the daemon: the sinks of the settings
// and the sinks of the organisation policy (Locked), with their state and
// their counters. The result has no credential header and no value. The
// text in the result is clean and has limits.
func (s *SystemService) Sinks(ctx context.Context) ([]api.EventSink, error) {
	list, err := s.d.Client.EventSinks(ctx)
	if err != nil {
		return nil, err
	}
	return cleanSinks(list), nil
}

// cleanSinks returns a clean copy of list with at most maxSinks sinks. It
// does not change list.
func cleanSinks(list []api.EventSink) []api.EventSink {
	out := make([]api.EventSink, 0, min(len(list), maxSinks))
	for _, sk := range list {
		if len(out) == maxSinks {
			break
		}
		c := sk
		c.Name = cleanText(sk.Name, maxSinkWord)
		c.Type = api.EventSinkType(cleanText(string(sk.Type), maxSinkWord))
		c.State = api.EventSinkState(cleanText(string(sk.State), maxSinkWord))
		c.Format = api.EventSinkFormat(cleanText(string(sk.Format), maxSinkWord))
		c.Protocol = cleanWord(sk.Protocol)
		c.LastError = cleanPtr(sk.LastError, maxErrorText)
		c.Types = cleanOrgList(sk.Types, maxSinkTypes, maxSinkWord)
		for _, n := range []**int64{&c.Delivered, &c.Dropped, &c.Failed} {
			if *n != nil && **n < 0 {
				*n = ptr(int64(0))
			}
		}
		if c.Queued != nil && *c.Queued < 0 {
			c.Queued = ptr(0)
		}
		out = append(out, c)
	}
	return out
}

// SetSinkCredential sets the credential headers that the event sink name
// sends with each request, for example an Authorization header. Only
// sinks of type otlp and http send headers. A new credential replaces all
// headers of the old credential. The daemon keeps the values in its
// secret store. No method returns a value, and no error text contains
// one.
func (s *SystemService) SetSinkCredential(ctx context.Context, name string, headers []SinkHeader) error {
	if err := checkSinkName(name); err != nil {
		return err
	}
	if len(headers) == 0 {
		return invalidf("give at least one header; to remove the credential, use Remove")
	}
	cred, err := checkSinkHeaders(headers)
	if err != nil {
		return err
	}
	err = s.d.Client.PutEventSinkCredential(ctx, name, api.EventSinkCredential{Headers: cred})
	for _, h := range headers {
		err = scrub(err, h.Value)
	}
	return err
}

// RemoveSinkCredential removes the credential headers of the event sink
// name. The sink then sends no credential headers.
func (s *SystemService) RemoveSinkCredential(ctx context.Context, name string) error {
	if err := checkSinkName(name); err != nil {
		return err
	}
	return s.d.Client.PutEventSinkCredential(ctx, name, api.EventSinkCredential{Headers: map[string]string{}})
}

// checkSinkName checks the name of an event sink: 1 to 32 lower case
// letters, digits and "-", as in the daemon.
func checkSinkName(name string) error {
	if name == "" || len(name) > maxSinkName {
		return invalidf("the sink name must have 1 to %d characters", maxSinkName)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return invalidf("the sink name must have only lower case letters, digits and \"-\"")
		}
	}
	return nil
}

// sinkReservedHeaders are the headers that a sink sets itself, or that
// HTTP or gRPC do not allow in a credential. They are the same as in the
// daemon. The keys are in lower case.
var sinkReservedHeaders = map[string]bool{
	"accept-encoding": true, "connection": true, "content-encoding": true, "content-length": true,
	"content-type": true, "expect": true, "host": true, "keep-alive": true, "proxy-authenticate": true,
	"proxy-authorization": true, "proxy-connection": true, "te": true, "trailer": true,
	"transfer-encoding": true, "upgrade": true, "user-agent": true,
}

// checkSinkHeaders checks the credential headers of a sink with the rules
// of the daemon, and returns them as a map. An error can name a header,
// but it never contains a value.
func checkSinkHeaders(headers []SinkHeader) (map[string]string, error) {
	if len(headers) > MaxSinkHeaders {
		return nil, invalidf("the credential has %d headers; the limit is %d", len(headers), MaxSinkHeaders)
	}
	out := make(map[string]string, len(headers))
	seen := make(map[string]bool, len(headers))
	total := 0
	for _, h := range headers {
		if !validSinkHeaderName(h.Name) {
			return nil, invalidf("a header name is not valid; use 1 to %d letters, digits, \"-\", \"_\" and \".\", which start with a letter or a digit", maxSinkHeaderName)
		}
		lower := strings.ToLower(h.Name)
		if sinkReservedHeaders[lower] || strings.HasPrefix(lower, "grpc-") || strings.HasSuffix(lower, "-bin") {
			return nil, invalidf("the header %s is not allowed in a credential; the sink sets it itself, or gRPC does not allow it", h.Name)
		}
		if seen[lower] {
			return nil, invalidf("the header %s is in the credential more than once; header names do not use case", h.Name)
		}
		seen[lower] = true
		if !validSinkHeaderValue(h.Value) {
			return nil, invalidf("the value of the header %s is not valid; use 1 to %d printable ASCII characters, with no space at the start or at the end", h.Name, maxSinkHeaderValue)
		}
		total += len(h.Name) + len(h.Value)
		out[h.Name] = h.Value
	}
	if total > maxSinkHeaderTotal {
		return nil, invalidf("the credential headers have more than %d bytes", maxSinkHeaderTotal)
	}
	return out, nil
}

// validSinkHeaderName tells if name can be the name of a credential
// header: 1 to 64 letters, digits, "-", "_" and ".", which start with a
// letter or a digit.
func validSinkHeaderName(name string) bool {
	if name == "" || len(name) > maxSinkHeaderName {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case (c == '-' || c == '_' || c == '.') && i > 0:
		default:
			return false
		}
	}
	return true
}

// validSinkHeaderValue tells if v can be the value of a credential
// header: 1 to 8 KiB of printable ASCII, with no space at the start or at
// the end.
func validSinkHeaderValue(v string) bool {
	if v == "" || len(v) > maxSinkHeaderValue || v[0] == ' ' || v[len(v)-1] == ' ' {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

// Plugins returns the driver plug-ins of the daemon: their backend names,
// programs, SHA-256 sums, states and capabilities. A plug-in comes from
// the settings of the daemon. The app cannot add one. The text in the
// result is clean and has limits.
func (s *SystemService) Plugins(ctx context.Context) ([]api.DriverPlugin, error) {
	list, err := s.d.Client.DriverPlugins(ctx)
	if err != nil {
		return nil, err
	}
	return cleanPlugins(list), nil
}

// cleanPlugins returns a clean copy of list with at most maxPlugins
// plug-ins. It does not change list.
func cleanPlugins(list []api.DriverPlugin) []api.DriverPlugin {
	out := make([]api.DriverPlugin, 0, min(len(list), maxPlugins))
	for _, p := range list {
		if len(out) == maxPlugins {
			break
		}
		c := p
		c.Name = cleanText(p.Name, maxSinkWord)
		c.Path = cleanText(p.Path, maxPathText)
		c.Sha256 = cleanText(p.Sha256, maxSinkWord)
		c.State = api.DriverPluginState(cleanText(string(p.State), maxSinkWord))
		c.Kind = cleanPtr(p.Kind, maxSinkWord)
		c.Error = cleanPtr(p.Error, maxErrorText)
		c.Capabilities = cleanOrgList(p.Capabilities, maxSinkTypes, maxSinkWord)
		out = append(out, c)
	}
	return out
}
