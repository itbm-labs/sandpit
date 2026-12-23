package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/backend/plugin"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The driver plug-ins (drivers.plugins). The daemon starts each plug-in
// of the settings once, when it starts, and adds its backend to the
// built-in backends. A change of drivers.plugins needs a restart of the
// daemon. The plug-in runs as the daemon user. Before the start, the
// daemon checks that only root and the daemon user can change the program
// and its folder (checkPluginProgram). Then package plugin checks the
// SHA-256 digest of the program.
//
// When the organisation policy does not allow driver plug-ins at the
// start (or the daemon fails closed), the daemon does not start them.
// Each such backend then has a driver that is never available, and the
// list of the API shows the plug-in as disabled. When the policy turns
// plug-ins off later, the plug-ins keep running, so that the daemon can
// still stop their sandboxes. The sandbox manager refuses new sandboxes
// and starts on them, and the list shows them as disabled.

// errPluginsOff is the error of each call to a plug-in that the daemon
// did not start because of the organisation policy.
var errPluginsOff = errors.New("the organisation policy does not allow driver plug-ins, so the daemon did not start this plug-in; restart the daemon after the policy allows plug-ins")

// pluginOptions are the inputs of startPlugins.
type pluginOptions struct {
	Paths    paths.Paths
	Settings config.Settings
	// Allowed tells if the organisation policy allows driver plug-ins
	// now. Nil means always.
	Allowed func() bool
	Bus     *events.Bus
	Logger  *slog.Logger
}

// pluginSet holds the driver plug-ins of the daemon. It implements
// server.PluginLister.
type pluginSet struct {
	allowed func() bool
	items   []pluginItem
}

// pluginItem is one plug-in of the settings.
type pluginItem struct {
	cfg config.DriverPlugin
	// drv is nil when the daemon did not start the plug-in.
	drv *plugin.Driver
	// err tells why the daemon did not start the plug-in (drv is nil):
	// errPluginsOff, or a problem of the program.
	err error
}

// startPlugins starts the plug-ins of drivers.plugins in parallel. It
// returns when each plug-in answers or fails to start. A plug-in that does
// not start still has a backend: its check tells why.
func startPlugins(ctx context.Context, o pluginOptions) *pluginSet {
	set := &pluginSet{allowed: o.Allowed}
	cfgs := o.Settings.Drivers.Plugins
	if len(cfgs) == 0 {
		return set
	}
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	set.items = make([]pluginItem, len(cfgs))
	if !set.allowedNow() {
		log.Warn("the organisation policy does not allow driver plug-ins; the daemon does not start them", "plugins", len(cfgs))
		for i, p := range cfgs {
			set.items[i] = pluginItem{cfg: p, err: errPluginsOff}
		}
		return set
	}
	var wg sync.WaitGroup
	for i, p := range cfgs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Another user who can change the program could replace it
			// after the check of its digest.
			if err := checkPluginProgram(p.Path); err != nil {
				log.Error("the driver plug-in did not start", "plugin", p.Name, "err", err)
				if o.Bus != nil {
					o.Bus.Alert("", events.Alert{
						Kind:    events.AlertDriverPlugin,
						Message: fmt.Sprintf("The driver plug-in %s did not start: %v", p.Name, err),
						Details: map[string]string{"plugin": p.Name, "reason": "start", "action": "none"},
					})
				}
				set.items[i] = pluginItem{cfg: p, err: err}
				return
			}
			set.items[i] = pluginItem{cfg: p, drv: plugin.New(ctx, p, plugin.Options{
				SocketDir:    o.Paths.PluginsDir(),
				SandboxesDir: o.Paths.SandboxesDir(),
				// The folder of paths.Paths.SandboxRuntimeDir.
				RuntimeDir: filepath.Join(o.Paths.RuntimeDir, "sb"),
				StateDir:   filepath.Join(o.Paths.StateDir, "plugins", p.Name),
				Version:    version.String(),
				Logger:     log,
				Bus:        o.Bus,
			})}
		}()
	}
	wg.Wait()
	return set
}

// allowedNow tells if the organisation policy allows plug-ins now.
func (s *pluginSet) allowedNow() bool { return s.allowed == nil || s.allowed() }

// names returns the backend names of the plug-ins.
func (s *pluginSet) names() []string {
	out := make([]string, 0, len(s.items))
	for _, it := range s.items {
		out = append(out, it.cfg.Name)
	}
	return out
}

// addDrivers adds the backend of each plug-in to drivers. A name of a
// built-in backend never comes here: the settings refuse it. It does not
// replace a driver that is already in the map.
func (s *pluginSet) addDrivers(drivers map[string]backend.Driver) {
	for _, it := range s.items {
		if _, ok := drivers[it.cfg.Name]; ok {
			continue
		}
		if it.drv != nil {
			drivers[it.cfg.Name] = it.drv.Backend()
		} else {
			drivers[it.cfg.Name] = pluginOff{name: it.cfg.Name, err: it.err}
		}
	}
}

// DriverPlugins implements server.PluginLister. The API state is
// running, failed or disabled: a plug-in that the daemon starts again, or
// that the daemon stopped, is failed, and the error tells why.
func (s *pluginSet) DriverPlugins() []api.DriverPlugin {
	allowed := s.allowedNow()
	out := make([]api.DriverPlugin, 0, len(s.items))
	for _, it := range s.items {
		p := api.DriverPlugin{Name: it.cfg.Name, Path: it.cfg.Path, Sha256: it.cfg.SHA256}
		if it.drv == nil {
			// The daemon did not start the plug-in: the policy, or a
			// program that other users can change.
			cause := pluginOff{err: it.err}.cause()
			p.State, p.Error = api.DriverPluginStateFailed, ptrTo(cause.Error())
			if !allowed || errors.Is(cause, errPluginsOff) {
				p.State, p.Error = api.DriverPluginStateDisabled, ptrTo(errPluginsOff.Error())
			}
			out = append(out, p)
			continue
		}
		snap := it.drv.Snapshot()
		if snap.Kind != "" {
			p.Kind = ptrTo(snap.Kind)
		}
		if snap.Capabilities != nil {
			caps := append([]string(nil), snap.Capabilities...)
			p.Capabilities = &caps
		}
		switch snap.State {
		case plugin.StateRunning:
			p.State = api.DriverPluginStateRunning
		case plugin.StateRestarting, plugin.StateStarting:
			p.State = api.DriverPluginStateFailed
			p.Error = ptrTo(joinReason("the plug-in stopped, and the daemon starts it again", snap.Error))
		case plugin.StateStopped:
			p.State = api.DriverPluginStateFailed
			p.Error = ptrTo("the daemon stopped the plug-in")
		default:
			p.State = api.DriverPluginStateFailed
			p.Error = ptrTo(joinReason("the plug-in does not run", snap.Error))
		}
		if !allowed {
			// The plug-in keeps running for its sandboxes, but the
			// manager refuses new work on it.
			p.State = api.DriverPluginStateDisabled
			p.Error = ptrTo("the organisation policy does not allow driver plug-ins; the plug-in runs only for the sandboxes that it has")
		}
		out = append(out, p)
	}
	return out
}

// joinReason adds the reason of the plug-in driver to msg.
func joinReason(msg, reason string) string {
	if reason == "" {
		return msg
	}
	return msg + ": " + reason
}

func ptrTo[T any](v T) *T { return &v }

// close stops each plug-in that runs. The sandboxes of the plug-ins keep
// running.
func (s *pluginSet) close() {
	if s == nil {
		return
	}
	var wg sync.WaitGroup
	for _, it := range s.items {
		if it.drv == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = it.drv.Close()
		}()
	}
	wg.Wait()
}

// pluginOff is the backend of a plug-in that the daemon did not start:
// the organisation policy does not allow plug-ins, or other users can
// change the program. It is never available. Each call returns err
// (errPluginsOff when err is nil).
type pluginOff struct {
	name string
	err  error
}

var _ backend.Driver = pluginOff{}

func (p pluginOff) Name() string { return p.name }

func (p pluginOff) Check(context.Context) backend.Check {
	return backend.Check{Name: p.name, Reason: p.cause().Error()}
}

// cause returns err, or errPluginsOff when err is nil.
func (p pluginOff) cause() error {
	if p.err == nil {
		return errPluginsOff
	}
	return p.err
}

func (p pluginOff) Prepare(context.Context, *backend.Spec) error      { return p.cause() }
func (p pluginOff) Start(context.Context, *backend.Spec) error        { return p.cause() }
func (p pluginOff) Stop(context.Context, string, time.Duration) error { return p.cause() }
func (p pluginOff) Remove(context.Context, string) error              { return p.cause() }
func (p pluginOff) Status(context.Context, string) (backend.Status, error) {
	return backend.Status{}, p.cause()
}
func (p pluginOff) DialHelper(context.Context, string) (net.Conn, error) { return nil, p.cause() }
func (p pluginOff) DialGuest(context.Context, string) (net.Conn, error)  { return nil, p.cause() }
func (p pluginOff) DiskUsage(context.Context, string) (int64, error)     { return 0, p.cause() }
func (p pluginOff) UnpackLayers(context.Context, []string, string) error { return p.cause() }
