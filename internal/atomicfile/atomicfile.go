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
	"time"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// maxLinks is the number of links that Write follows at the end of a path.
// A longer chain is a loop.
const maxLinks = 40

// maxRenameWait is the longest pause between two tries of the rename. The
// pauses start at 1 millisecond and double, so all of them together take
// about half a second.
const maxRenameWait = 256 * time.Millisecond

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

// WriteIf is Write with a check. It calls check immediately before the
// rename, when the new content is on the disk. When check returns an error,
// WriteIf returns that error, and the old file stays. A nil check is no
// check.
//
// On Windows, the rename fails while another program has the file open, for
// example a virus scanner. WriteIf then tries again for a short time, and
// calls check again before each try.
func WriteIf(path string, data []byte, perm fs.FileMode, check func() error) (err error) {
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
	for wait := time.Millisecond; ; wait *= 2 {
		if check != nil {
			if err := check(); err != nil {
				return err
			}
		}
		err := os.Rename(tmp, target)
		if err == nil {
			break
		}
		if wait > maxRenameWait || !fileInUse(err) {
			return err
		}
		time.Sleep(wait)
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
