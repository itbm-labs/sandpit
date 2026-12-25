package update

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"
)

// CheckInterval is the shortest time between two checks for a new version
// that the user did not ask for, and between two hints.
const CheckInterval = 24 * time.Hour

// State is what the CLI knows about the latest release between two commands
// (updates.check). The file is in the state folder.
type State struct {
	// Checked is the time of the last check, also when it failed.
	Checked time.Time `json:"checked,omitzero"`
	// Latest is the version of the latest release, or empty.
	Latest string `json:"latest,omitempty"`
	// Hinted is the time of the last hint.
	Hinted time.Time `json:"hinted,omitzero"`
}

// StateFile is the path of the file in the state folder.
func StateFile(stateDir string) string { return filepath.Join(stateDir, "update-check.json") }

// LoadState reads the state. A file that does not exist or that is damaged
// gives an empty state: the next check writes it again.
func LoadState(file string) State {
	f, err := os.Open(file)
	if err != nil {
		return State{}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return State{}
	}
	var s State
	if json.Unmarshal(data, &s) != nil {
		return State{}
	}
	if _, err := ParseVersion(s.Latest); err != nil {
		s.Latest = ""
	}
	return s
}

// Save writes the state by rename.
func (s State) Save(file string) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), ".update-check-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

// due tells if the interval is over since last. A time in the future is from
// a wrong clock, so it counts as over.
func due(last, now time.Time) bool {
	return last.IsZero() || last.After(now) || now.Sub(last) >= CheckInterval
}

// CheckDue tells if it is time for a check.
func (s State) CheckDue(now time.Time) bool { return due(s.Checked, now) }

// Hint returns the version to tell the user about, when the latest release
// is newer than the version current and it is time for a hint.
func (s State) Hint(current Version, now time.Time) (Version, bool) {
	latest, err := ParseVersion(s.Latest)
	if err != nil || latest.Compare(current) <= 0 || !due(s.Hinted, now) {
		return Version{}, false
	}
	return latest, true
}
