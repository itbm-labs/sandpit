package services

import (
	"context"
	"slices"
	"sync"

	"github.com/itbm-labs/sandpit/desktop/internal/opener"
	"github.com/itbm-labs/sandpit/desktop/internal/prefs"
)

// PrefsState is the preferences of the app and the state of their file.
type PrefsState struct {
	// Prefs are the preferences. When the file is bad, they are the
	// defaults.
	Prefs prefs.Prefs `json:"prefs"`
	// Path is the preferences file.
	Path string `json:"path"`
	// Problem tells why the app cannot read the file. Set saves a new
	// file.
	Problem string `json:"problem,omitempty"`
}

// EditorInfo is an editor that the editor preference can name.
type EditorInfo struct {
	// Name is the name of the command.
	Name string `json:"name"`
	// Available tells that the editor is on this computer.
	Available bool `json:"available"`
	// SSH tells that the editor can open a sandbox over SSH, for example
	// VS Code (code). See prefs.Prefs.EditorRemote.
	SSH bool `json:"ssh"`
}

// PrefsService reads and changes the preferences of the app.
type PrefsService struct {
	d  *Deps
	mu sync.Mutex
}

// Get returns the preferences. A bad file does not give an error: Get
// returns the defaults and tells the problem in PrefsState.Problem.
func (s *PrefsService) Get(ctx context.Context) PrefsState {
	p, err := s.d.Prefs.Load()
	st := PrefsState{Prefs: p, Path: s.d.Prefs.Path()}
	if err != nil {
		st.Problem = cleanText(err.Error(), maxErrorText)
	}
	return st
}

// Set checks and saves the preferences. When StartAtLogin changes, Set
// first turns the start at login on or off. Set saves nothing when a
// step fails.
func (s *PrefsService) Set(ctx context.Context, p prefs.Prefs) (PrefsState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := p.Validate(); err != nil {
		return PrefsState{}, &Error{Code: CodeInvalid, Message: err.Error()}
	}
	old, _ := s.d.Prefs.Load()
	if p.StartAtLogin != old.StartAtLogin {
		if err := s.setAutostart(p.StartAtLogin); err != nil {
			return PrefsState{}, err
		}
	}
	if err := s.d.Prefs.Save(p); err != nil {
		if p.StartAtLogin != old.StartAtLogin {
			// Put the start at login back, so that it agrees with the
			// file.
			_ = s.setAutostart(old.StartAtLogin)
		}
		return PrefsState{}, errorf(CodeInternal, "cannot save the preferences: %s", err)
	}
	return PrefsState{Prefs: p, Path: s.d.Prefs.Path()}, nil
}

func (s *PrefsService) setAutostart(on bool) error {
	a := s.d.Autostart
	if a == nil {
		return &Error{Code: CodeNotImplemented, Message: "the app cannot start at login on this computer"}
	}
	var err error
	if on {
		err = a.Enable()
	} else {
		err = a.Disable()
	}
	if err != nil {
		return errorf(CodeInternal, "cannot change the start at login: %s", err)
	}
	return nil
}

// Editors returns the editors that the editor preference can name, in the
// order of the automatic choice.
func (s *PrefsService) Editors(ctx context.Context) []EditorInfo {
	out := make([]EditorInfo, 0, len(opener.Editors))
	for _, name := range opener.Editors {
		out = append(out, EditorInfo{Name: name, Available: s.d.Opener.Available(name), SSH: slices.Contains(opener.SSHEditors, name)})
	}
	return out
}
