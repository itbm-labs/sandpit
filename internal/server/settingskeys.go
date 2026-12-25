package server

import (
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/scrub"
	"github.com/itbm-labs/sandpit/internal/settings"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The endpoints of the keys of settings.yaml, for "sandpit settings" and
// other clients of a remote daemon, and the level of the daemon log. The
// other settings endpoints (settings.go) have typed fields for a small part
// of the keys.

// Limits of one change. The schema SettingsChange has the same limits.
const (
	maxSettingsKeys   = 256
	maxSettingsValues = 1024
)

// reasonHostOnly is the Error.reason for a key that only a client on the
// computer of the daemon can change (config.Key.HostOnly).
const reasonHostOnly = "host_only"

// ListSettings implements api.ServerInterface.
func (s *server) ListSettings(w http.ResponseWriter, r *http.Request) {
	list, err := s.settingsList()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, api.SettingsList{
		File:        s.opts.Paths.SettingsFile(),
		Error:       ptrIf(s.settingsFileError()),
		RestartKeys: slicePtr(s.restartKeys()),
		Settings:    list,
	})
}

// settingsList returns the settings in use. No value has a password or a
// token.
func (s *server) settingsList() ([]api.Setting, error) {
	data, err := os.ReadFile(s.opts.Paths.SettingsFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	list, err := settings.List(s.opts.Settings.Get(), data)
	if err != nil {
		return nil, err
	}
	e := settings.Effective{Getenv: os.Getenv, SystemProxy: s.opts.SystemProxy}
	if s.opts.Org != nil {
		e.Bundle, e.Status = s.opts.Org.Current()
	}
	e.Apply(list)
	for i := range list {
		if err := settings.Hide(&list[i]); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// settingsFileError returns the error of the settings file as it is now, or
// "". The daemon then uses the settings from before the error.
func (s *server) settingsFileError() string {
	_, err := config.Load(s.opts.Paths.SettingsFile())
	if err == nil {
		return ""
	}
	// The YAML parser quotes a part of a bad value.
	return scrub.Secrets(err.Error())
}

// restartKeys returns the settings with a new value that applies only after
// a restart of the daemon.
func (s *server) restartKeys() []string {
	if s.opts.RestartKeys == nil {
		return nil
	}
	return s.opts.RestartKeys()
}

// ChangeSettings implements api.ServerInterface.
func (s *server) ChangeSettings(w http.ResponseWriter, r *http.Request) {
	var body api.SettingsChange
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	set, keys, err := checkSettingsChange(body)
	if err == nil && transportOf(r) != TransportLocal {
		err = s.checkHostOnly(set, keys)
	}
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	names, unset := keyNames(keys), deref(body.Unset)
	missing, err := s.opts.Settings.Change(set, unset)
	if err != nil {
		s.writeError(w, r, settingsChangeError(err))
		return
	}
	// The log has only the names: a value can have a password.
	s.log.Info("settings changed", "keys", names, "transport", transportOf(r))
	res := api.SettingsChangeResult{File: s.opts.Paths.SettingsFile(), Settings: []api.Setting{}, NotSet: nonNil(missing), Reload: s.reload()}
	all, err := s.settingsList()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	for _, name := range names {
		x, err := settings.Find(all, name)
		if err != nil {
			s.writeError(w, r, settingsChangeError(err))
			return
		}
		res.Settings = append(res.Settings, x)
	}
	writeJSON(w, http.StatusOK, res)
}

// checkSettingsChange checks the names of a change. set are the new values,
// and keys has each key that changes, with the keys of a group in place of
// the group. It has no key two times.
func checkSettingsChange(b api.SettingsChange) (set []config.KeyValues, keys []config.Key, err error) {
	if n := len(deref(b.Set)) + len(deref(b.Unset)); n == 0 {
		return nil, nil, invalid("the request has no change").
			withHint(`Give the changes, for example {"set": [{"key": "docker", "values": ["false"]}]}.`)
	} else if n > maxSettingsKeys {
		return nil, nil, invalid("one request can change at most %d keys, not %d", maxSettingsKeys, n)
	}
	seen := map[string]bool{}
	for _, x := range deref(b.Set) {
		k, err := config.FindKey(x.Key)
		if err != nil {
			return nil, nil, settingsChangeError(err)
		}
		if len(x.Values) == 0 || len(x.Values) > maxSettingsValues {
			return nil, nil, invalid("give 1 to %d values for %s, not %d", maxSettingsValues, k.Name, len(x.Values))
		}
		if seen[k.Name] {
			return nil, nil, invalid("the request sets %s two times", k.Name)
		}
		seen[k.Name] = true
		set = append(set, config.KeyValues{Key: k, Values: x.Values})
		keys = append(keys, k)
	}
	for _, name := range deref(b.Unset) {
		sub := config.KeysBelow(name)
		if len(sub) == 0 {
			k, err := config.FindKey(name)
			if err != nil {
				return nil, nil, settingsChangeError(err)
			}
			sub = []config.Key{k}
		}
		for _, k := range sub {
			if !seen[k.Name] {
				seen[k.Name] = true
				keys = append(keys, k)
			}
		}
	}
	return set, keys, nil
}

// checkHostOnly refuses a change of a key with HostOnly, for a client that
// is not on the computer of the daemon. keys are the keys of
// checkSettingsChange. To remove a key that the file does not have is no
// change: so a remote client can remove a group such as network.
func (s *server) checkHostOnly(set []config.KeyValues, keys []config.Key) error {
	data, err := os.ReadFile(s.opts.Paths.SettingsFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var refused []string
	for i, k := range keys {
		if k.HostOnly && (i < len(set) || k.InFile(data)) {
			refused = append(refused, k.Name)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return forbidden("a remote client cannot change %s: such a key names a program or a file of the computer of the daemon, or opens that computer to others", strings.Join(refused, ", ")).
		withReason(reasonHostOnly).
		withHint("Run the command on the computer of the daemon.")
}

func keyNames(keys []config.Key) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k.Name
	}
	return out
}

// settingsChangeError maps an error of package config to an API error.
func settingsChangeError(err error) error {
	var ke *config.KeyError
	var ve *config.ValueError
	switch {
	case errors.As(err, &ke):
		e := invalid("%s", ke.Error())
		if len(ke.Near) > 0 {
			return e.withHint("Use " + strings.Join(ke.Near, " or ") + ".")
		}
		return e.withHint("List the keys: sandpit settings ls")
	case errors.As(err, &ve):
		return invalid("%s", scrub.Secrets(ve.Error()))
	case errors.Is(err, config.ErrFileChanged), errors.Is(err, config.ErrLocked):
		return conflict("%s", err.Error()).withHint("Try again.")
	}
	return err
}

// logLevels are the names of the levels of the daemon log, from the lowest
// level.
var logLevels = []struct {
	name  api.LogLevel
	level slog.Level
}{
	{api.LogLevelDebug, slog.LevelDebug},
	{api.LogLevelInfo, slog.LevelInfo},
	{api.LogLevelWarn, slog.LevelWarn},
	{api.LogLevelError, slog.LevelError},
}

// logLevel returns the level of the daemon log, or "" when this server
// cannot change it.
func (s *server) logLevel() api.LogLevel {
	if s.opts.LogLevel == nil {
		return ""
	}
	v := s.opts.LogLevel()
	if v == nil {
		return ""
	}
	out := logLevels[0].name
	for _, l := range logLevels {
		if v.Level() >= l.level {
			out = l.name
		}
	}
	return out
}

// SetLogLevel implements api.ServerInterface.
func (s *server) SetLogLevel(w http.ResponseWriter, r *http.Request) {
	var body api.LogLevelSettings
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	for _, l := range logLevels {
		if l.name != body.Level {
			continue
		}
		old := s.logLevel()
		if old == "" {
			s.writeError(w, r, unavailable("this server cannot change the level of the daemon log").
				withHint("Start the daemon with the flag -log-level."))
			return
		}
		// Write the line while the lower level is in use, so that the log
		// has it.
		v := s.opts.LogLevel()
		if l.level < v.Level() {
			v.Set(l.level)
		}
		s.log.Info("log level changed", "from", string(old), "to", string(l.name))
		v.Set(l.level)
		writeJSON(w, http.StatusOK, api.LogLevelSettings{Level: l.name})
		return
	}
	s.writeError(w, r, invalid("the level must be debug, info, warn or error, not %q", cleanLevel(string(body.Level))))
}

// cleanLevel limits a bad level in an error text.
func cleanLevel(s string) string {
	if len(s) > 32 {
		return s[:32] + "..."
	}
	return s
}
