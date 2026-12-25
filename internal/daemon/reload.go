package daemon

import (
	"fmt"
	"strings"

	"golang.org/x/net/http/httpproxy"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/server"
	"github.com/itbm-labs/sandpit/internal/sinks"
)

// restartHint tells how to restart the daemon, for a log message.
const restartHint = "sandpit daemon stop, then sandpit daemon start"

// reload reads the settings, the policy file, the organisation policy and
// the MCP server definitions again, and applies the event sinks. SIGHUP and
// POST /v1/system/reload call it; cause names one of them for the log. A
// part with an error keeps its old state, and the other parts reload. The
// daemon log and the report have the result. A change of a restart key does
// not apply until the daemon starts again; the log says so at the error
// level.
func (d *daemon) reload(cause string) server.ReloadReport {
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()
	if d.closing {
		return server.ReloadReport{Warnings: []string{"The daemon stops, so it did not reload."}}
	}
	d.log.Info("reload requested", "cause", cause)
	var rep server.ReloadReport
	part := func(name string, err error, detail string) {
		rep.Parts = append(rep.Parts, server.ReloadPart{Name: name, Err: err, Detail: detail})
	}

	if err := d.live.Reload(); err != nil {
		d.log.Error("reload the settings: the old settings stay", "error", err)
		part(server.ReloadSettings, err, "")
	} else {
		part(server.ReloadSettings, nil, "")
		s := d.live.Get()
		rep.RestartKeys = changedRestartKeys(d.started, s)
		if keys := rep.RestartKeys; len(keys) > 0 {
			d.log.Error("settings reloaded, but the changes of "+strings.Join(keys, " and ")+
				" apply only after a restart of the daemon ("+restartHint+"); until then the old values stay in use",
				"restart_keys", keys)
		} else {
			d.log.Info("settings reloaded")
		}
		for _, w := range d.settingsProblems(s) {
			d.log.Warn("a value in the settings file has no effect or does not work", "problem", w)
			rep.Warnings = append(rep.Warnings, "settings.yaml: "+w)
		}
		if s.Network.UpstreamProxy == "" {
			// With no proxy in the settings, the gateway uses the proxy of
			// the environment. The start checked it only when the
			// settings had no proxy.
			if err := checkEnvProxy(httpproxy.FromEnvironment().ProxyFunc()); err != nil {
				const msg = "the settings have no network.upstream_proxy, and the gateway cannot use the proxy of the daemon environment; each connection through it fails until you set network.upstream_proxy"
				d.log.Error(msg, "error", err)
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: %v", msg, err))
			}
		}
	}

	if err := d.policy.Reload(); err != nil {
		d.log.Error("reload the policy: the old policy stays", "error", err)
		part(server.ReloadPolicy, err, "")
	} else {
		preset := string(d.policy.Preset())
		d.log.Info("policy reloaded", "preset", preset)
		part(server.ReloadPolicy, nil, fmt.Sprintf("preset %s, %d rules", preset, len(d.policy.Rules("", false))))
	}

	if d.org != nil {
		_, st := d.org.Reload()
		d.log.Info("organisation policy reloaded", "state", string(st.State))
		var err error
		if st.FailClosed() {
			err = fmt.Errorf("the state is %s: %s", st.State, st.Error)
		}
		part(server.ReloadOrg, err, "state "+string(st.State))
	}

	// After the settings and the organisation policy: the sinks of both.
	if d.sinks != nil {
		d.sinks.apply()
		list := d.sinks.SinkStatus()
		d.log.Info("event sinks reloaded", "sinks", len(list))
		part(server.ReloadSinks, disabledSinks(list), fmt.Sprintf("%d sinks", len(list)))
	}

	if d.mcp != nil {
		if err := d.mcp.Reload(); err != nil {
			d.log.Error("reload the MCP server definitions: the old definitions stay", "error", err)
			part(server.ReloadMCP, err, "")
		} else {
			d.log.Info("MCP server definitions reloaded", "servers", d.mcp.Count())
			part(server.ReloadMCP, nil, fmt.Sprintf("%d servers", d.mcp.Count()))
		}
	}
	return rep
}

// maxSettingsProblems is the largest number of problems that one reload
// tells about.
const maxSettingsProblems = 10

// settingsProblems returns the problems of the settings file that do not
// stop a reload: the values of s that are out of their limits, and the keys
// that have no effect, for example with a typing error.
func (d *daemon) settingsProblems(s config.Settings) []string {
	var out []string
	for _, err := range s.LimitErrors() {
		out = append(out, err.Error())
	}
	// The reload read the file already, so an error means that the file
	// changed again. The next reload gives it.
	keys, _ := config.UnknownKeys(d.paths.SettingsFile())
	for _, k := range keys {
		out = append(out, k.String())
	}
	if n := len(out); n > maxSettingsProblems {
		out = append(out[:maxSettingsProblems], fmt.Sprintf("the file has %d more problems", n-maxSettingsProblems))
	}
	return out
}

// disabledSinks returns an error that names each sink that cannot run, or
// nil. The text of a sink status has no credential.
func disabledSinks(list []sinks.Status) error {
	var out []string
	for _, s := range list {
		if s.State != sinks.StateDisabled {
			continue
		}
		name := s.Name
		if name == "" {
			name = "(no name)"
		}
		out = append(out, fmt.Sprintf("sink %s is disabled. %s", name, s.LastError))
	}
	if len(out) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(out, " "))
}
