package editor

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// lockName is the name of the lock file in Files.Dir.
const lockName = ".lock"

// AliasInUseError tells that another sandbox has the alias of an entry.
type AliasInUseError struct {
	// Alias is the alias.
	Alias string
	// Sandbox and Host are the sandbox and the host of the entry that has
	// the alias.
	Sandbox, Host string
}

func (e *AliasInUseError) Error() string {
	host := e.Host
	if host == "" {
		host = LocalHost
	}
	return fmt.Sprintf("the SSH alias %s is in use for the sandbox %s of the host %s", e.Alias, e.Sandbox, host)
}

// readLimited reads a whole file of at most max bytes. A file that does
// not exist gives no data and no error.
func readLimited(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	return data, nil
}

// ReadEntries reads the entries of the files, with their host keys. It
// leaves out each entry that is not valid or that has no host key. Files
// that do not exist give no entries.
func ReadEntries(f Files) ([]Entry, error) {
	cfg, err := readLimited(f.Config, MaxFile)
	if err != nil {
		return nil, err
	}
	kh, err := readLimited(f.KnownHosts, MaxFile)
	if err != nil {
		return nil, err
	}
	entries, err := ParseConfig(cfg)
	if err != nil {
		return nil, err
	}
	keys, err := ParseKnownHosts(kh)
	if err != nil {
		return nil, err
	}
	out := entries[:0]
	seen := map[string]bool{}
	for _, e := range entries {
		e.HostKey = keys[e.Alias]
		if e.HostKey == "" || seen[e.Alias] || checkEntry(e, f.goos()) != nil {
			continue
		}
		seen[e.Alias] = true
		out = append(out, e)
	}
	return out, nil
}

// Update changes the entries of the files under the lock. fn gets the
// entries of ReadEntries and returns the new entries. Update checks them,
// sorts them by alias and writes both files atomically with mode 0600.
// The folder gets mode 0700. When fn fails, Update changes nothing.
func Update(f Files, fn func([]Entry) ([]Entry, error)) error {
	if err := checkFilePath(f.KnownHosts, f.goos()); err != nil {
		return err
	}
	if err := os.MkdirAll(f.Dir, 0o700); err != nil {
		return fmt.Errorf("make the folder %s: %w", f.Dir, err)
	}
	l, err := lockFile(filepath.Join(f.Dir, lockName))
	if err != nil {
		return err
	}
	defer l.unlock()
	entries, err := ReadEntries(f)
	if err != nil {
		return err
	}
	entries, err = fn(entries)
	if err != nil {
		return err
	}
	entries = append([]Entry(nil), entries...)
	sortEntries(entries)
	cfg, err := RenderConfig(f, entries)
	if err != nil {
		return err
	}
	wild, err := RenderWildcards(f, entries)
	if err != nil {
		return err
	}
	cfg = append(cfg, wild...)
	kh, err := RenderKnownHosts(entries)
	if err != nil {
		return err
	}
	// Write the host keys first, so that a new block never has an old key.
	if err := writeFileAtomic(f.KnownHosts, kh, 0o600); err != nil {
		return err
	}
	return writeFileAtomic(f.Config, cfg, 0o600)
}

// WriteEntry adds the entry e to the files, or replaces the entry of the
// same sandbox of the same daemon. It fails with an *AliasInUseError when
// another sandbox has the alias of e.
func WriteEntry(f Files, e Entry) error {
	return WriteEntries(f, []Entry{e})
}

// WriteEntries adds each entry to the files, or replaces the entry of the
// same sandbox of the same daemon. It fails with an *AliasInUseError, and
// changes nothing, when another sandbox has the alias of an entry.
func WriteEntries(f Files, add []Entry) error {
	return Update(f, func(entries []Entry) ([]Entry, error) {
		return mergeEntries(entries, add)
	})
}

// mergeEntries adds each entry of add to entries, or replaces the entry of
// the same sandbox of the same daemon.
func mergeEntries(entries, add []Entry) ([]Entry, error) {
	byAlias := map[string]int{}
	for i, e := range entries {
		byAlias[e.Alias] = i
	}
	for _, e := range add {
		if i, ok := byAlias[e.Alias]; ok {
			if !entries[i].same(e) {
				return nil, &AliasInUseError{Alias: e.Alias, Sandbox: entries[i].Sandbox, Host: entries[i].Host}
			}
			entries[i] = e
			continue
		}
		byAlias[e.Alias] = len(entries)
		entries = append(entries, e)
	}
	return entries, nil
}

// Prune removes each entry for which keep returns false.
func Prune(f Files, keep func(Entry) bool) error {
	return Update(f, func(entries []Entry) ([]Entry, error) {
		out := entries[:0]
		for _, e := range entries {
			if keep(e) {
				out = append(out, e)
			}
		}
		return out, nil
	})
}

// RemoveFiles removes the config file, the known_hosts file and the lock
// file, and then the folder when it is empty. Files that do not exist are
// not an error.
func RemoveFiles(f Files) error {
	if _, err := os.Stat(f.Dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	lockPath := filepath.Join(f.Dir, lockName)
	l, err := lockFile(lockPath)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range []string{f.Config, f.KnownHosts} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	l.unlock()
	if err := os.Remove(lockPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	// The folder can have other files: then it stays.
	_ = os.Remove(f.Dir)
	return errors.Join(errs...)
}

// writeFileAtomic writes data to path through a temporary file in the same
// folder and a rename. The file gets the mode perm whatever the umask is.
func writeFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	// CreateTemp makes the file with mode 0600. Set the final mode before
	// the data goes in, so that a wider mode never shows the data.
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
