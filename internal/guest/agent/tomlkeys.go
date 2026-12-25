//go:build linux

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// errTOMLKeyTable tells that a key of the root table is a table in the file.
var errTOMLKeyTable = errors.New("the file has a table with the name of a key")

// writeTOMLKeys is the boot step of guestproto.Config.TOMLKeys. It runs
// before writeAgentFiles, which can write tables into the same files. It has
// the same rules for the folders and the files as the agent files (see
// agentfiles.go). An error of one file goes to the log.
func (a *agent) writeTOMLKeys() {
	if len(a.cfg.TOMLKeys) == 0 {
		return
	}
	if err := guestproto.ValidateTOMLKeys(a.cfg.TOMLKeys); err != nil {
		a.log.printf("write the TOML keys: %v", err)
		return
	}
	agentFilesMu.Lock()
	defer agentFilesMu.Unlock()
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err == nil && (!path.IsAbs(u.Home) || path.Clean(u.Home) == "/") {
		err = fmt.Errorf("the agent user %s has no home folder", u.Name)
	}
	if err != nil {
		a.log.printf("write the TOML keys: %v", err)
		return
	}
	home := a.sys.path(path.Clean(u.Home))
	for _, k := range a.cfg.TOMLKeys {
		written, err := writeTOMLKeysFile(home, u.UID, u.GID, k)
		switch {
		case err != nil:
			a.log.printf("write the keys of ~/%s: %v", k.Path, err)
		case written:
			a.log.printf("wrote the keys %s of ~/%s", strings.Join(slices.Sorted(maps.Keys(k.Set)), ", "), k.Path)
		}
	}
}

// writeTOMLKeysFile sets the keys of k in the file in the folder home (a real
// path). uid and gid are the agent user. k must be valid. It returns false
// when the file has the values already.
func writeTOMLKeysFile(home string, uid, gid int, k guestproto.TOMLKeys) (bool, error) {
	dirfd, err := openAgentHome(home, uid)
	if err != nil {
		return false, err
	}
	defer func() { unix.Close(dirfd) }()
	if dir := path.Dir(k.Path); dir != "." {
		names := strings.Split(dir, "/")
		for i, name := range names {
			next, err := openAgentDir(dirfd, name, uid, gid)
			if err != nil {
				return false, fmt.Errorf("~/%s: %w", strings.Join(names[:i+1], "/"), err)
			}
			unix.Close(dirfd)
			dirfd = next
		}
	}
	name := path.Base(k.Path)
	old, perm, exists, err := readAgentFile(dirfd, name, uid)
	if err != nil {
		return false, err
	}
	if !exists {
		perm = 0o600
	}
	out, err := setTOMLKeys(old, k.Set)
	switch {
	case err != nil:
		return false, err
	case string(out) == string(old):
		return false, nil
	case len(out) > guestproto.MaxAgentFileSize:
		return false, errAgentFileMerged
	}
	if err := replaceAgentFile(dirfd, name, out, perm, uid, gid, false); err != nil {
		return false, err
	}
	return true, nil
}

// setTOMLKeys returns the TOML text old with the keys of set in its root
// table. A key of the file gets its new value at its place, and a new key
// goes to the start of the file, because the root table ends at the first
// table header. The other lines do not change.
func setTOMLKeys(old []byte, set map[string]json.RawMessage) ([]byte, error) {
	lines, endsNL, err := scanTOML(string(old))
	if err != nil {
		return nil, err
	}
	entry := func(name string) (string, error) {
		var b strings.Builder
		b.WriteString(name + " = ")
		err := writeTOMLValue(&b, set[name], 0)
		return b.String(), err
	}
	var (
		out  []string
		done = map[string]bool{}
		// root tells that the line is in the root table, and skip that it
		// belongs to a value that is replaced.
		root = true
		skip = false
	)
	for _, l := range lines {
		if l.kind == tomlTable || l.kind == tomlArray {
			root = false
			if len(l.path) > 0 && set[l.path[0]] != nil {
				return nil, errTOMLKeyTable
			}
		}
		if l.kind == tomlMore {
			if !skip {
				out = append(out, l.text)
			}
			continue
		}
		skip = false
		if !root || l.kind != tomlKey || set[l.path[0]] == nil {
			out = append(out, l.text)
			continue
		}
		if len(l.path) > 1 {
			return nil, errTOMLKeyTable
		}
		name := l.path[0]
		skip = true
		if done[name] {
			// A second value for the same key is an error in TOML.
			continue
		}
		done[name] = true
		text, err := entry(name)
		if err != nil {
			return nil, err
		}
		out = append(out, text)
	}
	var head []string
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if done[name] {
			continue
		}
		text, err := entry(name)
		if err != nil {
			return nil, err
		}
		head = append(head, text)
	}
	text := strings.Join(append(head, out...), "\n")
	if endsNL || len(lines) == 0 {
		text += "\n"
	}
	return []byte(text), nil
}
