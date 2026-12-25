package agentdef

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// Extension is the file name extension of an agent file in a Store.
const Extension = ".yaml"

// maxFiles limits the files that a Store lists.
const maxFiles = 256

var (
	// ErrNotFound is the error of an agent that the store does not have.
	ErrNotFound = errors.New("no agent file for this agent")
	// ErrExists is the error of Put for an agent that the store has.
	ErrExists = errors.New("the agent exists")
)

// Store keeps the agent files of the user in a folder: the file of the agent
// NAME is NAME.yaml, as the user wrote it. The store reads the files for each
// call, because the user can edit them. A Store is safe for use by more than
// one goroutine. A nil Store has no files.
type Store struct {
	dir string
	// mu serialises the changes.
	mu sync.Mutex
}

// NewStore returns the store for the folder dir (paths.AgentsDir). The
// folder does not have to exist: the first change makes it.
func NewStore(dir string) *Store { return &Store{dir: dir} }

// Entry is one agent file of a store.
type Entry struct {
	// Name is the name of the agent: the name of the file with no
	// extension.
	Name string
	// Path is the path of the file.
	Path string
	// Text is the content of the file.
	Text string
	// Def is the definition, or nil when Err is set.
	Def *Definition
	// Err tells why the file is not valid.
	Err error
}

// List returns the entries, sorted by name. A file that is not valid is an
// entry with Err. A file with another extension, a folder and a hidden file
// are not entries.
func (s *Store) List() ([]Entry, error) {
	if s == nil {
		return nil, nil
	}
	list, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, de := range list {
		name, ok := strings.CutSuffix(de.Name(), Extension)
		if !ok || name == "" || strings.HasPrefix(name, ".") || de.IsDir() || len(out) >= maxFiles {
			continue
		}
		if e, err := s.read(name); !errors.Is(err, ErrNotFound) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b Entry) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

// Get returns the entry of an agent. The error is ErrNotFound when the store
// has no file for it, and the error of the file when it is not valid.
func (s *Store) Get(name string) (Entry, error) {
	if s == nil || !ValidName(name) {
		return Entry{}, ErrNotFound
	}
	return s.read(name)
}

// Has tells if the store has a file for an agent, valid or not.
func (s *Store) Has(name string) bool {
	if s == nil || !ValidName(name) {
		return false
	}
	_, err := os.Stat(filepath.Join(s.dir, name+Extension))
	return err == nil
}

// read reads the file of the agent name.
func (s *Store) read(name string) (Entry, error) {
	e := Entry{Name: name, Path: filepath.Join(s.dir, name+Extension)}
	data, err := ReadFile(e.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Entry{}, ErrNotFound
	case err != nil:
		e.Err = err
		return e, err
	}
	def, err := Parse(e.Path, data)
	if err == nil && def.Name != name {
		err = &Error{File: termtext.OneLine(e.Path, 0), Field: "name",
			Msg: fmt.Sprintf("the file is for the agent %s; give the file the name %s", def.Name, def.Name+Extension)}
	}
	if len(data) <= MaxFileSize {
		e.Text = strings.ToValidUTF8(string(data), "\uFFFD")
	}
	if err != nil {
		e.Err = err
		return e, err
	}
	e.Def = def
	return e, nil
}

// Put checks the agent file text and writes it. origin tells where the file
// comes from, for example its URL. When it is not empty, a comment at the
// start of the stored file has it. Without replace, the error is ErrExists
// when the store has a file for the agent.
func (s *Store) Put(text, origin string, replace bool) (Entry, error) {
	if s == nil {
		return Entry{}, errors.New("the daemon has no folder for the agent files")
	}
	def, err := Parse("agent file", []byte(text))
	if err != nil {
		return Entry{}, err
	}
	if origin = termtext.OneLine(origin, 1024); origin != "" {
		text = originComment + origin + "\n" + dropOrigin(text)
		// The comment can make the file too large.
		if _, err := Parse("agent file", []byte(text)); err != nil {
			return Entry{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file := filepath.Join(s.dir, def.Name+Extension)
	if _, err := os.Lstat(file); err == nil && !replace {
		return Entry{}, ErrExists
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Entry{}, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return Entry{}, err
	}
	if err := writeFile(file, []byte(text)); err != nil {
		return Entry{}, err
	}
	return Entry{Name: def.Name, Path: file, Text: text, Def: def}, nil
}

// originComment starts the comment line with the origin of a file.
const originComment = "# Added by sandpit agent add from "

// dropOrigin removes the origin comment of an earlier Put, so that a file
// that goes through more than one computer has only the last one.
func dropOrigin(text string) string {
	if !strings.HasPrefix(text, originComment) {
		return text
	}
	_, rest, _ := strings.Cut(text, "\n")
	return rest
}

// Remove removes the file of an agent, also when the file is not valid.
func (s *Store) Remove(name string) error {
	if s == nil || !ValidName(name) {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := os.Remove(filepath.Join(s.dir, name+Extension))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// writeFile writes a file with the mode 0600. It writes a temporary file in
// the same folder and renames it, so that a reader never sees a part of it.
func writeFile(name string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".agent-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}
