package clienttest

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/settings"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The endpoints of the keys of the settings file and of the log level. The
// fake uses the code of the daemon on a real file: the file with the path
// Settings.File when its folder exists, else a file in a temporary folder.

// settingsPathLocked returns the file that the fake reads and writes. The
// caller holds s.mu.
func (s *Server) settingsPathLocked() (string, error) {
	if fi, err := os.Stat(filepath.Dir(s.Settings.File)); err == nil && fi.IsDir() && s.Settings.File != fakeSettingsFile {
		return s.Settings.File, nil
	}
	if s.settingsDir == "" {
		dir, err := os.MkdirTemp("", "sp-settings")
		if err != nil {
			return "", err
		}
		s.settingsDir = dir
	}
	return filepath.Join(s.settingsDir, "settings.yaml"), nil
}

// settingsListLocked returns the settings of the file. The caller holds
// s.mu.
func (s *Server) settingsListLocked() (api.SettingsList, error) {
	out := api.SettingsList{File: s.Settings.File}
	path, err := s.settingsPathLocked()
	if err != nil {
		return out, err
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	cur, err := config.Load(path)
	if err != nil {
		// The daemon uses the settings from before the error.
		out.Error, cur = ptr(err.Error()), config.Defaults()
	}
	if out.Settings, err = settings.List(cur, data); err != nil {
		return out, err
	}
	if s.EditSettings != nil {
		s.EditSettings(&out)
	}
	for i := range out.Settings {
		if err := settings.Hide(&out.Settings[i]); err != nil {
			return out, err
		}
	}
	return out, nil
}

// ListSettings implements api.ServerInterface.
func (s *Server) ListSettings(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, err := s.settingsListLocked()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error(), "")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ChangeSettings implements api.ServerInterface. With RemoteClient, it
// refuses the keys that only a client on the computer of the daemon can
// change.
func (s *Server) ChangeSettings(w http.ResponseWriter, r *http.Request) {
	var body api.SettingsChange
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad JSON body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.settingsPathLocked()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error(), "")
		return
	}
	data, _ := os.ReadFile(path)
	var set []config.KeyValues
	var names, refused []string
	add := func(k config.Key, set bool) {
		names = append(names, k.Name)
		if k.HostOnly && s.RemoteClient && (set || k.InFile(data)) {
			refused = append(refused, k.Name)
		}
	}
	bad := func(err error) { writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "") }
	for _, x := range deref(body.Set) {
		k, err := config.FindKey(x.Key)
		if err != nil {
			bad(err)
			return
		}
		set = append(set, config.KeyValues{Key: k, Values: x.Values})
		add(k, true)
	}
	for _, name := range deref(body.Unset) {
		sub := config.KeysBelow(name)
		if len(sub) == 0 {
			k, err := config.FindKey(name)
			if err != nil {
				bad(err)
				return
			}
			sub = []config.Key{k}
		}
		for _, k := range sub {
			add(k, false)
		}
	}
	if len(refused) > 0 {
		writeAPIError(w, &api.Error{Code: "forbidden", Reason: ptr("host_only"),
			Message: "a remote client cannot change " + strings.Join(refused, ", "), Hint: ptr("Run the command on the computer of the daemon.")})
		return
	}
	missing, err := config.ChangeFile(path, set, deref(body.Unset))
	if err != nil {
		bad(err)
		return
	}
	list, err := s.settingsListLocked()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error(), "")
		return
	}
	out := api.SettingsChangeResult{File: s.Settings.File, Settings: []api.Setting{}, NotSet: append([]string{}, missing...), Reload: s.reloadLocked()}
	for i, name := range names {
		if slices.Contains(names[:i], name) {
			continue
		}
		x, err := settings.Find(list.Settings, name)
		if err != nil {
			bad(err)
			return
		}
		out.Settings = append(out.Settings, x)
	}
	writeJSON(w, http.StatusOK, out)
}

// SetLogLevel implements api.ServerInterface. The level is in
// Info.LogLevel.
func (s *Server) SetLogLevel(w http.ResponseWriter, r *http.Request) {
	var body api.LogLevelSettings
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad JSON body: "+err.Error(), "")
		return
	}
	switch body.Level {
	case api.LogLevelDebug, api.LogLevelInfo, api.LogLevelWarn, api.LogLevelError:
	default:
		writeError(w, http.StatusBadRequest, "invalid_argument", "the level must be debug, info, warn or error", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Info.LogLevel = &body.Level
	writeJSON(w, http.StatusOK, body)
}
