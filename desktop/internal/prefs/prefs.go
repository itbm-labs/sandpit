// Package prefs keeps the preferences of the desktop app in desktop.yaml in
// the config folder of Sandpit (paths.Paths.DesktopSettingsFile). The
// daemon does not read this file.
//
// The file is YAML, for example:
//
//	update_channel: stable   # stable, beta or off
//	editor: code             # empty: the first editor on this computer
//	editor_remote: true      # open the editor in the sandbox over SSH
//	notifications: true
//	start_at_login: false
//	start_daemon: true       # start the daemon when the app starts
//	close_to_tray: true
//	theme: system            # system, light or dark
//
// A key that is not in the file gets its default. Load refuses a file with
// a bad value, and Save refuses bad values, so that a bad editor setting
// never reaches the opener. The editor is a name of opener.Editors or the
// absolute path of one of these programs, with no arguments.
package prefs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/desktop/internal/opener"
)

// The update channels.
const (
	ChannelStable = "stable"
	ChannelBeta   = "beta"
	ChannelOff    = "off"
)

// The themes of the app. ThemeSystem follows the setting of the desktop.
const (
	ThemeSystem = "system"
	ThemeLight  = "light"
	ThemeDark   = "dark"
)

// MaxFile is the largest preferences file in bytes that Load reads.
const MaxFile = 64 << 10

// Prefs are the preferences of the app.
type Prefs struct {
	// UpdateChannel is the update channel of the app: stable, beta or
	// off.
	UpdateChannel string `json:"update_channel"`
	// Editor is the editor that "Open in an editor" uses. Empty selects
	// the first of code, cursor, code-insiders, codium, windsurf, zed and
	// subl that is on this computer.
	Editor string `json:"editor"`
	// EditorRemote opens VS Code (code), Cursor (cursor), code-insiders,
	// codium and windsurf in the sandbox over SSH, with package editor, in
	// place of the host folder. The other editors always open the host
	// folder.
	EditorRemote bool `json:"editor_remote"`
	// Notifications turns the native notifications on.
	Notifications bool `json:"notifications"`
	// StartAtLogin starts the app when the user logs in.
	StartAtLogin bool `json:"start_at_login"`
	// StartDaemon starts the daemon of the user when the app starts and
	// the daemon does not run.
	StartDaemon bool `json:"start_daemon"`
	// CloseToTray hides the main window when the user closes it, so that
	// the app keeps running in the tray.
	CloseToTray bool `json:"close_to_tray"`
	// Theme selects the colours of the app: system, light or dark.
	Theme string `json:"theme"`
}

// Default returns the default preferences.
func Default() Prefs {
	return Prefs{UpdateChannel: ChannelStable, EditorRemote: true, Notifications: true, StartDaemon: true, CloseToTray: true, Theme: ThemeSystem}
}

// Validate checks the preferences.
func (p Prefs) Validate() error {
	switch p.UpdateChannel {
	case ChannelStable, ChannelBeta, ChannelOff:
	default:
		return fmt.Errorf("the update channel must be stable, beta or off")
	}
	switch p.Theme {
	case ThemeSystem, ThemeLight, ThemeDark:
	default:
		return fmt.Errorf("the theme must be system, light or dark")
	}
	if err := opener.CheckEditor(p.Editor); err != nil {
		return err
	}
	return nil
}

// file is the form of the file. A nil field is not in the file.
type file struct {
	UpdateChannel *string `yaml:"update_channel,omitempty"`
	Editor        *string `yaml:"editor,omitempty"`
	EditorRemote  *bool   `yaml:"editor_remote,omitempty"`
	Notifications *bool   `yaml:"notifications,omitempty"`
	StartAtLogin  *bool   `yaml:"start_at_login,omitempty"`
	StartDaemon   *bool   `yaml:"start_daemon,omitempty"`
	CloseToTray   *bool   `yaml:"close_to_tray,omitempty"`
	Theme         *string `yaml:"theme,omitempty"`
}

// Store reads and writes the preferences file. It is safe for concurrent
// use.
type Store struct {
	path string
	mu   sync.Mutex
}

// NewStore returns a Store for the file at path.
func NewStore(path string) *Store { return &Store{path: path} }

// Path returns the path of the file.
func (s *Store) Path() string { return s.path }

// Load reads the preferences. A file that does not exist gives Default.
func (s *Store) Load() (Prefs, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *Store) load() (Prefs, error) {
	p := Default()
	// Check the type first, because an open of a named pipe can wait for
	// ever.
	if fi, err := os.Stat(s.path); err == nil && !fi.Mode().IsRegular() {
		return p, fmt.Errorf("the preferences file %s is not a regular file", s.path)
	}
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, fmt.Errorf("open the preferences file: %w", err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return p, fmt.Errorf("the preferences file %s is not a regular file", s.path)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFile+1))
	if err != nil {
		return p, fmt.Errorf("read the preferences file: %w", err)
	}
	if len(data) > MaxFile {
		return p, fmt.Errorf("the preferences file %s has more than %d bytes", s.path, MaxFile)
	}
	var v file
	if len(bytes.TrimSpace(data)) > 0 {
		if err := yaml.Unmarshal(data, &v); err != nil {
			return p, fmt.Errorf("the preferences file %s is not valid YAML: %w", s.path, err)
		}
	}
	if v.UpdateChannel != nil {
		p.UpdateChannel = *v.UpdateChannel
	}
	if v.Editor != nil {
		p.Editor = *v.Editor
	}
	if v.EditorRemote != nil {
		p.EditorRemote = *v.EditorRemote
	}
	if v.Notifications != nil {
		p.Notifications = *v.Notifications
	}
	if v.StartAtLogin != nil {
		p.StartAtLogin = *v.StartAtLogin
	}
	if v.StartDaemon != nil {
		p.StartDaemon = *v.StartDaemon
	}
	if v.CloseToTray != nil {
		p.CloseToTray = *v.CloseToTray
	}
	if v.Theme != nil {
		p.Theme = *v.Theme
	}
	if err := p.Validate(); err != nil {
		return Default(), fmt.Errorf("the preferences file %s has a bad value: %w", s.path, err)
	}
	return p, nil
}

// Save checks and writes the preferences. It writes a temporary file with
// mode 0600 in the same folder and renames it, so that a reader never sees
// a part of the file. It makes the folder with mode 0700 when it does not
// exist.
func (s *Store) Save(p Prefs) error {
	if err := p.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := yaml.Marshal(file{
		UpdateChannel: &p.UpdateChannel,
		Editor:        &p.Editor,
		EditorRemote:  &p.EditorRemote,
		Notifications: &p.Notifications,
		StartAtLogin:  &p.StartAtLogin,
		StartDaemon:   &p.StartDaemon,
		CloseToTray:   &p.CloseToTray,
		Theme:         &p.Theme,
	})
	if err != nil {
		return err
	}
	data = append([]byte("# Preferences of the Sandpit desktop app. The app writes this file.\n"), data...)
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make the config folder: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".desktop-*.yaml")
	if err != nil {
		return fmt.Errorf("write the preferences file: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("write the preferences file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write the preferences file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("write the preferences file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write the preferences file: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("write the preferences file: %w", err)
	}
	return nil
}
