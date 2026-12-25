// Package atomicfile replaces a file in one step.
//
// A reader sees the old content or the new content, never a part of one.
// The same is true after the process ends in the middle of a write, and
// after a power cut.
package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// maxLinks is the number of links that Write follows at the end of a path.
// A longer chain is a loop.
const maxLinks = 40

// Write replaces the content of the file at path with data. The file gets
// the mode perm whatever the umask is. Write does not make the folder of
// the file.
//
// Write writes a temporary file in the same folder, flushes it to the
// disk, renames it to path, and flushes the folder. When path is a
// symbolic link, Write replaces the target of the link and keeps the link:
// some users keep their settings in another folder. The target does not
// have to exist, but its folder does.
func Write(path string, data []byte, perm fs.FileMode) error {
	return WriteIf(path, data, perm, nil)
}

// WriteIf is Write with a check. It calls check with the path of the file
// that it replaces, just before the rename. When check returns an error,
// WriteIf returns that error and changes nothing.
func WriteIf(path string, data []byte, perm fs.FileMode, check func(target string) error) (err error) {
	target, err := resolve(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(target)
	f, err := os.CreateTemp(dir, "."+filepath.Base(target)+".tmp-*")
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
	if check != nil {
		if err := check(target); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, target); err != nil {
		return err
	}
	SyncDir(dir)
	return nil
}

// SyncDir flushes the entries of a folder to the disk, so that a rename or
// a new file in it survives a power cut. It ignores errors, because some
// file systems do not support it.
func SyncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// resolve follows the links at the end of path, also when the last target
// does not exist.
func resolve(path string) (string, error) {
	p := path
	for range maxLinks {
		fi, err := os.Lstat(p)
		if err != nil || !realpath.MayLink(fi.Mode()) {
			return p, nil
		}
		to, err := os.Readlink(p)
		if err != nil {
			// On Windows, an irregular entry that is not a link.
			return p, nil
		}
		if !filepath.IsAbs(to) {
			// The folder of the link can be a link too. Then ".." in the
			// target starts from the real folder.
			dir, err := realpath.Eval(filepath.Dir(p))
			if err != nil {
				return "", err
			}
			to = filepath.Join(dir, to)
		}
		if _, err := os.Stat(filepath.Dir(to)); errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%s is a link to %s, and the folder of that file does not exist; make the folder, or remove the link", p, to)
		}
		p = to
	}
	return "", fmt.Errorf("%s has too many symbolic links", path)
}
