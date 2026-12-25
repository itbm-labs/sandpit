package services

import (
	"context"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// appSettings are the keys of settings.yaml that the app shows and changes
// with SystemService.Settings and ChangeSettings. A page can call these
// methods, so no key here can name a program, a file or a host, and none
// opens the daemon to other computers.
var appSettings = []string{
	"history.keep",
	"history.max_size",
	"history.max_age",
	"notifications.desktop",
	"notifications.terminal",
	"notifications.events",
}

// Limits of a value of ChangeSettings.
const (
	maxSettingItems = 32
	maxSettingText  = 256
)

// Settings returns the settings of appSettings, in this order. An older
// daemon can have less of them.
func (s *SystemService) Settings(ctx context.Context) ([]api.Setting, error) {
	list, err := s.d.Client.Settings(ctx)
	if err != nil {
		return nil, settingKeysError(err)
	}
	out := []api.Setting{}
	for _, key := range appSettings {
		if i := slices.IndexFunc(list.Settings, func(x api.Setting) bool { return x.Key == key }); i >= 0 {
			out = append(out, list.Settings[i])
		}
	}
	return out, nil
}

// ChangeSettings changes settings of appSettings in settings.yaml, and
// returns all of them. A list with no items is the value "[]". The change
// applies at once.
func (s *SystemService) ChangeSettings(ctx context.Context, set []api.SettingValue) ([]api.Setting, error) {
	if len(set) == 0 || len(set) > len(appSettings) {
		return nil, invalidf("there is no setting to change")
	}
	for _, v := range set {
		if !slices.Contains(appSettings, v.Key) {
			return nil, &Error{Code: CodeForbidden, Message: "the app cannot change this setting", Hint: "Use: sandpit settings set"}
		}
		if len(v.Values) == 0 || len(v.Values) > maxSettingItems {
			return nil, invalidf("the value of %s is not valid", v.Key)
		}
		for _, x := range v.Values {
			if len(x) > maxSettingText || hasControl(x) || strings.TrimSpace(x) == "" {
				return nil, invalidf("the value of %s is not valid", v.Key)
			}
		}
	}
	if _, err := s.d.Client.ChangeSettings(ctx, api.SettingsChange{Set: &set}); err != nil {
		return nil, settingKeysError(err)
	}
	return s.Settings(ctx)
}

// settingKeysError explains the error of a daemon that has no calls for the
// keys of its settings file.
func settingKeysError(err error) error {
	if client.IsUnknownCall(err) {
		return &Error{Code: client.CodeNotImplemented, Message: "this version of the daemon has no call for these settings", Hint: "Update the daemon, or change the file settings.yaml."}
	}
	return err
}
