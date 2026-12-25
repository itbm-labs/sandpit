// Package recent keeps the workspace folders of the last new sandboxes, for
// the "New sandbox" dialog. The file desktop-folders.json in the state
// folder of Sandpit has them, the newest first. Only the app reads it. The
// file has no value that Sandpit needs: an app with no file, or with a
// broken file, starts with an empty list.
package recent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Limits of the list.
const (
	// Max is the most folders that the list keeps.
	Max = 10
	// MaxPath is the longest path in bytes.
	MaxPath = 4096
	// maxFile is the largest file in bytes that List reads.
	maxFile = 256 << 10
)

// file is the form of the file.
type file struct {
	Folders []string `json:"folders"`
}

// Store reads and writes the list. It is safe for concurrent use.
type Store struct {
	path string
	mu   sync.Mutex
}

// NewStore returns a Store for the file at path.
func NewStore(path string) *Store { return &Store{path: path} }

// List returns the folders, the newest first. The folders can be gone. A
// file that does not exist gives an empty list.
func (s *Store) List() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *Store) load() ([]string, error) {
	// Check the type first, because an open of a named pipe can wait for
	// ever.
	fi, err := os.Stat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the recent folders: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the file of the recent folders %s is not a regular file", s.path)
	}
	f, err := os.Open(s.path)
	if err != nil {
		return nil, fmt.Errorf("read the recent folders: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, fmt.Errorf("read the recent folders: %w", err)
	}
	return parse(data)
}

// parse reads the content of the file. It drops the entries that are not a
// path of a folder.
func parse(data []byte) ([]string, error) {
	if len(data) > maxFile {
		return nil, fmt.Errorf("the file of the recent folders has more than %d bytes", maxFile)
	}
	var v file
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("the file of the recent folders is not valid: %w", err)
	}
	var out []string
	for _, p := range v.Folders {
		if len(out) == Max {
			break
		}
		if valid(p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// valid tells if p can be in the list: a clean absolute path with no
// control character.
func valid(p string) bool {
	if p == "" || len(p) > MaxPath || !utf8.ValidString(p) || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return false
	}
	for _, r := range p {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return false
		}
	}
	return true
}

// Add puts a folder at the start of the list. It replaces a broken file.
func (s *Store) Add(path string) error {
	if !valid(path) {
		return errors.New("the folder is not a clean absolute path")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list, _ := s.load()
	list = slices.DeleteFunc(list, func(p string) bool { return p == path })
	list = slices.Insert(list, 0, path)
	if len(list) > Max {
		list = list[:Max]
	}
	data, err := json.MarshalIndent(file{Folders: list}, "", "  ")
	if err != nil {
		return err
	}
	return s.write(append(data, '\n'))
}

// write writes a temporary file with mode 0600 in the same folder and
// renames it, so that a reader never sees a part of the file.
func (s *Store) write(data []byte) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make the state folder: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".desktop-folders-*.json")
	if err != nil {
		return fmt.Errorf("write the recent folders: %w", err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(0o600)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.path)
	}
	if err != nil {
		return fmt.Errorf("write the recent folders: %w", err)
	}
	return nil
}
