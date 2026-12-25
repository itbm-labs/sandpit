// Package settings describes the settings file for the API and the CLI: each
// key with its value, its default and the source of the value. The daemon
// and the CLI both use it, so that a remote daemon, a local daemon and a
// daemon that does not run give the same list.
package settings

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/scrub"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// List returns the keys of the settings, in the order of config.Keys. After
// a map come its entries. s are the settings in use, and data is the text of
// the settings file, for the source of each value.
func List(s config.Settings, data []byte) ([]api.Setting, error) {
	s = s.Resolved()
	def := config.Defaults().Resolved()
	var out []api.Setting
	add := func(k config.Key, parent string) (config.Value, error) {
		x, v, err := describe(k, s, def, data)
		if err != nil {
			return v, fmt.Errorf("read %s: %w", k.Name, err)
		}
		if parent != "" {
			x.Parent = &parent
		}
		out = append(out, x)
		return v, nil
	}
	for _, k := range config.Keys() {
		v, err := add(k, "")
		if err != nil {
			return nil, err
		}
		for _, e := range v.Entries {
			ek, err := config.FindKey(k.Name + "." + e)
			if err != nil {
				return nil, err
			}
			if _, err := add(ek, k.Name); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func describe(k config.Key, s, def config.Settings, data []byte) (api.Setting, config.Value, error) {
	v, err := k.Value(s)
	if err != nil {
		return api.Setting{}, v, err
	}
	d, err := k.Value(def)
	if err != nil {
		return api.Setting{}, v, err
	}
	x := api.Setting{
		Key: k.Name, Type: string(k.Type), Value: v.Any, Text: v.Text, Summary: k.Short(v),
		Default: d.Any, DefaultSummary: k.Short(d), Source: api.SettingSourceDefault,
		Applies: string(k.Applies), Description: k.Doc, HostOnly: k.HostOnly,
	}
	// A file with an error has no keys here. Then the settings in use are
	// from before the error, and a value that is not the default comes from
	// the file.
	if k.InFile(data) || v.Text != d.Text {
		x.Source = api.SettingSourceFile
	}
	return x, v, nil
}

// Entry returns the setting for an entry that its map does not have, for
// example agents.claude. ok is false when name is not such an entry.
func Entry(name string) (x api.Setting, ok bool) {
	k, err := config.FindKey(name)
	if err != nil {
		return api.Setting{}, false
	}
	for _, m := range config.Keys() {
		if m.Type == config.TypeMap && strings.HasPrefix(name, m.Name+".") {
			return api.Setting{Key: k.Name, Type: string(k.Type), Source: api.SettingSourceDefault,
				Applies: string(k.Applies), Description: k.Doc, HostOnly: k.HostOnly, Parent: &m.Name}, true
		}
	}
	return api.Setting{}, false
}

// Hide removes the passwords and the tokens from the values of x. A URL
// keeps only its scheme and its host.
func Hide(x *api.Setting) error {
	if x.Value == nil {
		return nil
	}
	// The value can hold types of package config or YAML. The JSON form has
	// only the types that scrub.Value knows.
	b, err := json.Marshal(x.Value)
	if err != nil {
		return err
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	x.Value = scrub.Value(v)
	x.Summary = scrub.Secrets(x.Summary)
	switch x.Type {
	case string(config.TypeEntries), string(config.TypeMap):
		x.Text, err = config.YAMLText(x.Value)
	default:
		x.Text = scrub.Secrets(x.Text)
	}
	return err
}

// Select returns the settings with the names, in the order of the names. A
// name is a key, an entry of a map or a group of keys. A map with entries
// gives its entries in place of the map. The error for an unknown name is a
// *config.KeyError.
func Select(all []api.Setting, names []string) ([]api.Setting, error) {
	hasEntries := map[string]bool{}
	for _, x := range all {
		if x.Parent != nil {
			hasEntries[*x.Parent] = true
		}
	}
	rows := slices.DeleteFunc(slices.Clone(all), func(x api.Setting) bool { return hasEntries[x.Key] })
	if len(names) == 0 {
		return rows, nil
	}
	var out []api.Setting
	for _, name := range names {
		n := len(out)
		for _, x := range rows {
			if x.Key == name || strings.HasPrefix(x.Key, name+".") {
				out = append(out, x)
			}
		}
		if len(out) > n {
			continue
		}
		x, ok := Entry(name)
		if !ok {
			return nil, UnknownKey(name)
		}
		out = append(out, x)
	}
	return out, nil
}

// Find returns the setting with the exact name. The error for an unknown
// name, or for a group, is a *config.KeyError.
func Find(all []api.Setting, name string) (api.Setting, error) {
	for _, x := range all {
		if x.Key == name {
			return x, nil
		}
	}
	if x, ok := Entry(name); ok {
		return x, nil
	}
	return api.Setting{}, UnknownKey(name)
}

// UnknownKey returns the error for a name that is not a key: it names the
// keys of a group, or the keys with a like name.
func UnknownKey(name string) error {
	if _, err := config.FindKey(name); err != nil {
		return err
	}
	// This program knows the key, but the daemon does not have it.
	return &config.KeyError{Name: name}
}
