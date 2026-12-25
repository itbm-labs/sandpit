package skills

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// maxSkills is the largest number of skills in the store.
const maxSkills = 500

// Store keeps the skills in one folder. Each skill has a folder with its
// record (skill.json) and its files (files). A change makes a new folder and
// renames it, so a start never reads a part of a skill: List and Read hold
// the lock.
type Store struct {
	dir string
	now func() time.Time

	mu sync.RWMutex
}

// NewStore returns the store in the folder dir. The first add makes dir.
func NewStore(dir string) *Store { return &Store{dir: dir, now: time.Now} }

// key is the name of the folder of a skill.
func key(name, scope, workspace string) string {
	sum := sha256.Sum256([]byte(scope + "\x00" + workspace))
	return name + "." + hex.EncodeToString(sum[:6])
}

// List returns the skills, sorted by name and scope. It leaves out a record
// that it cannot read.
func (s *Store) List() ([]Skill, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.list()
}

func (s *Store) list() ([]Skill, error) {
	list, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Skill
	for _, de := range list {
		if !de.IsDir() || strings.HasPrefix(de.Name(), ".") {
			continue
		}
		if sk, err := s.record(de.Name()); err == nil {
			out = append(out, sk)
		}
	}
	slices.SortFunc(out, func(a, b Skill) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(b.Scope, a.Scope), cmp.Compare(a.Workspace, b.Workspace))
	})
	return out, nil
}

// record reads the record of the folder k.
func (s *Store) record(k string) (Skill, error) {
	var sk Skill
	b, err := os.ReadFile(filepath.Join(s.dir, k, "skill.json"))
	if err != nil {
		return sk, err
	}
	if err := json.Unmarshal(b, &sk); err != nil {
		return sk, err
	}
	if err := CheckName(sk.Name); err != nil {
		return sk, err
	}
	if key(sk.Name, sk.Scope, sk.Workspace) != k {
		return sk, errors.New("the record is of another skill")
	}
	return sk, nil
}

// Put reads the files of a skill from the tar stream r and keeps them. sk has
// the source, the scope and the agents, and the name when the user gave one.
// The other fields come from the files. With replace, the skill replaces the
// one with the same name in the same scope. Without it, such a skill gives
// ErrExists.
func (s *Store) Put(sk Skill, r io.Reader, replace bool) (Skill, error) {
	if err := sk.CheckSource(); err != nil {
		return Skill{}, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return Skill{}, err
	}
	tmp, err := os.MkdirTemp(s.dir, ".new-")
	if err != nil {
		return Skill{}, err
	}
	defer os.RemoveAll(tmp)
	files := filepath.Join(tmp, "files")
	if err := os.Mkdir(files, 0o700); err != nil {
		return Skill{}, err
	}
	root, err := os.OpenRoot(files)
	if err != nil {
		return Skill{}, err
	}
	err = readTar(r, &sk, func(name string, exec bool, src io.Reader) error { return writeFile(root, name, exec, src) })
	if cerr := root.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Skill{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(sk.Name, sk.Scope, sk.Workspace)
	old, oldErr := s.record(k)
	switch {
	case oldErr == nil && !replace:
		return Skill{}, ErrExists
	case oldErr != nil:
		list, err := s.list()
		if err != nil {
			return Skill{}, err
		}
		if len(list) >= maxSkills {
			return Skill{}, fmt.Errorf("%w: the store has %d skills, which is the limit; remove one first", ErrInvalid, len(list))
		}
	}
	sk.Updated = s.now().UTC().Truncate(time.Second)
	sk.Added = sk.Updated
	if oldErr == nil {
		sk.Added = old.Added
	}
	b, err := json.MarshalIndent(sk, "", "  ")
	if err != nil {
		return Skill{}, err
	}
	if err := os.WriteFile(filepath.Join(tmp, "skill.json"), append(b, '\n'), 0o600); err != nil {
		return Skill{}, err
	}
	at := filepath.Join(s.dir, k)
	if err := s.discard(at); err != nil {
		return Skill{}, err
	}
	if err := os.Rename(tmp, at); err != nil {
		return Skill{}, err
	}
	return sk, nil
}

// writeFile writes one file of a skill. Only the user reads the store: the
// copy for a sandbox gets other modes.
func writeFile(root *os.Root, name string, exec bool, src io.Reader) error {
	name = filepath.FromSlash(name)
	if d := filepath.Dir(name); d != "." {
		if err := root.MkdirAll(d, 0o700); err != nil {
			// A file has the name of the folder.
			return fmt.Errorf("%w: cannot make the folder of %q", ErrInvalid, Text(name, 200))
		}
	}
	perm := fs.FileMode(0o600)
	if exec {
		perm = 0o700
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, src)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// discard removes the folder at with one rename first, so that a stop of the
// daemon leaves no half skill.
func (s *Store) discard(at string) error {
	if _, err := os.Lstat(at); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	tmp, err := os.MkdirTemp(s.dir, ".old-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	return os.Rename(at, filepath.Join(tmp, "skill"))
}

// Remove removes a skill and returns it.
func (s *Store) Remove(name, scope, workspace string) (Skill, error) {
	if err := CheckName(name); err != nil {
		return Skill{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(name, scope, workspace)
	sk, err := s.record(k)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Skill{}, ErrNotFound
		}
		return Skill{}, err
	}
	return sk, s.discard(filepath.Join(s.dir, k))
}

// Read calls fn for each skill that a sandbox of the agent with the workspace
// gets, with the folder of its files. A skill of a project wins over a skill
// of the user with the same name, and the nearest project wins. No skill
// changes before Read returns.
func (s *Store) Read(agent, workspace string, fn func(sk Skill, dir string)) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list, err := s.list()
	if err != nil {
		return err
	}
	best := map[string]Skill{}
	for _, sk := range list {
		if old, ok := best[sk.Name]; sk.For(agent, workspace) && (!ok || len(sk.Workspace) > len(old.Workspace)) {
			best[sk.Name] = sk
		}
	}
	for _, sk := range list {
		if b, ok := best[sk.Name]; ok && b.Scope == sk.Scope && b.Workspace == sk.Workspace {
			fn(sk, filepath.Join(s.dir, key(sk.Name, sk.Scope, sk.Workspace), "files"))
		}
	}
	return nil
}

// Clean removes what an earlier daemon left in the store: the folders of an
// add that did not end.
func (s *Store) Clean() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, de := range list {
		if n := de.Name(); strings.HasPrefix(n, ".new-") || strings.HasPrefix(n, ".old-") {
			err = errors.Join(err, os.RemoveAll(filepath.Join(s.dir, n)))
		}
	}
	return err
}
