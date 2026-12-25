package config

import (
	"errors"

	"go.yaml.in/yaml/v3"
)

// KeyValues is a new value of a key: one text, or the texts of a list. See
// SetKey.
type KeyValues struct {
	Key    Key
	Values []string
}

// ValueError is the error for a change that Load would refuse. The file did
// not change.
type ValueError struct{ Err error }

func (e *ValueError) Error() string { return e.Err.Error() }
func (e *ValueError) Unwrap() error { return e.Err }

// errNoChange stops a write when the file has none of the keys to remove.
var errNoChange = errors.New("the settings file has none of the keys")

// change is a set of changes to a settings file.
type change struct {
	set    []KeyValues
	values []*yaml.Node
	unset  []Key
	// missing are the names of unset that the file did not have. It is
	// valid after edit.
	missing []string
}

// newChange reads the values of set and the names of unset. An unknown name
// is a *KeyError, and a bad value is a *ValueError.
func newChange(set []KeyValues, unset []string) (*change, error) {
	c := &change{set: set}
	for _, name := range unset {
		k, err := keyOrGroup(name)
		if err != nil {
			return nil, err
		}
		c.unset = append(c.unset, k)
	}
	for _, kv := range set {
		n, err := kv.Key.newValue(kv.Values)
		if err != nil {
			return nil, &ValueError{err}
		}
		c.values = append(c.values, n)
	}
	return c, nil
}

// edit removes the keys, and then writes the new values. updateFile can
// call it more than one time, each time with a new root.
func (c *change) edit(root *yaml.Node) error {
	c.missing = nil
	for _, k := range c.unset {
		if !k.unsetIn(root) {
			c.missing = append(c.missing, k.Name)
		}
	}
	if len(c.set) == 0 && len(c.missing) == len(c.unset) {
		return errNoChange
	}
	for i, kv := range c.set {
		if err := kv.Key.setIn(root, c.values[i]); err != nil {
			return &ValueError{err}
		}
	}
	return nil
}

// ChangeFile removes the keys of unset from the settings file at path, and
// writes the values of set, all in one step. A name of unset is a key, an
// entry of a map or a group of keys. It keeps the comments and the other
// keys, and it does not write a file that Load refuses, or a value that is
// out of its limits: the error is then a *ValueError. missing are the names
// of unset that the file does not have.
func ChangeFile(path string, set []KeyValues, unset []string) (missing []string, err error) {
	c, err := newChange(set, unset)
	if err != nil {
		return nil, err
	}
	if err := updateFile(path, c.edit); err != nil && !errors.Is(err, errNoChange) {
		return nil, err
	}
	return c.missing, nil
}

// Change is ChangeFile for the file of the daemon. It also reloads the
// settings. As ChangeFile, it can correct a file with an error in the value
// of a key.
func (l *Live) Change(set []KeyValues, unset []string) (missing []string, err error) {
	c, err := newChange(set, unset)
	if err != nil {
		return nil, err
	}
	l.wmu.Lock()
	defer l.wmu.Unlock()
	if err := updateFile(l.path, c.edit); err != nil && !errors.Is(err, errNoChange) {
		return nil, err
	}
	s, err := Load(l.path)
	if err != nil {
		return nil, err
	}
	l.set(s)
	return c.missing, nil
}
