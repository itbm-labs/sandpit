package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
)

// The adapter keeps a small record for each sandbox that it made, in its
// state folder (SANDPIT_KIT_TCK_STATE). The record has the kit operands and
// the argument values of the last create or recreate, so that a recreate
// with no kits or with some arguments can give the daemon the full kit
// list. The record never has a secret.

const (
	// envState names the state folder of the adapter.
	envState = "SANDPIT_KIT_TCK_STATE"
	// maxRecordBytes is the largest record that the adapter reads.
	maxRecordBytes = 1 << 20
)

// record is the state of one sandbox.
type record struct {
	Name string `json:"name"`
	// Kits are the kit operands, the workload kit first.
	Kits []string `json:"kits"`
	// Refs are the kit references that the daemon got for Kits, in the
	// same order. A built kit folder has the reference of its build.
	Refs []string `json:"refs,omitempty"`
	// Args are the argument values of the suite, by name.
	Args map[string]string `json:"args,omitempty"`
	// Rejects are the types that the last create or recreate turned off.
	Rejects []string `json:"rejects,omitempty"`
	// Policy is the list of selection-policy for the next recreate, or nil.
	Policy *[]string `json:"policy,omitempty"`
}

// store is the state folder.
type store struct{ dir string }

// openStore opens the state folder, and makes it when it does not exist.
// The folder has the mode 0700. The path has no symbolic link, because
// the daemon refuses some host paths with a link (the skill store).
func openStore(getenv func(string) string) (*store, error) {
	dir := getenv(envState)
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "sandpit-kit-tck-"+strconv.Itoa(os.Getuid()))
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("%s must be an absolute path", envState)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("cannot make the state folder: %w", err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot open the state folder: %w", err)
	}
	fi, err := os.Lstat(real)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("the state folder %s is not a folder", real)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(real, 0o700); err != nil {
			return nil, err
		}
	}
	for _, sub := range []string{"sandboxes", "files"} {
		if err := os.MkdirAll(filepath.Join(real, sub), 0o700); err != nil {
			return nil, err
		}
	}
	return &store{dir: real}, nil
}

// recordPath returns the file of the record of the sandbox name. The
// caller checked the name (checkSandboxID), so it is one path element.
func (s *store) recordPath(name string) string {
	return filepath.Join(s.dir, "sandboxes", name+".json")
}

// filesDir returns the folder of the host files that the adapter made for
// the sandbox name: an empty skill store, a Docker configuration file.
func (s *store) filesDir(name string) string {
	return filepath.Join(s.dir, "files", name)
}

// load reads the record of the sandbox name. It returns nil and no error
// when there is no record.
func (s *store) load(name string) (*record, error) {
	f, err := os.Open(s.recordPath(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRecordBytes {
		return nil, fmt.Errorf("the state of %s is too large", name)
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("the state of %s is not valid: %w", name, err)
	}
	if r.Name != name {
		return nil, fmt.Errorf("the state of %s has another name", name)
	}
	return &r, nil
}

// save writes the record. It writes a new file and renames it, so a reader
// never sees half a record.
func (s *store) save(r *record) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.recordPath(r.Name), data, 0o600)
}

// remove removes the record and the host files of the sandbox name.
func (s *store) remove(name string) error {
	err := os.Remove(s.recordPath(name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.RemoveAll(s.filesDir(name))
}

// writeFileAtomic writes data to a new file beside p and renames it to p.
func writeFileAtomic(p string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}
