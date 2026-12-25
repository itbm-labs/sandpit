package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	// maxUnpacked and maxEntries limit what a tarball can write. A release
	// has about 400 MB in 80 files.
	maxUnpacked = 4 << 30
	maxEntries  = 10000
	// stagingPrefix is the start of the name of the temporary folder. It is
	// next to the folder of the install, so that a rename puts the new
	// files in place.
	stagingPrefix = ".sandpit-upgrade-"
	// versionTimeout limits the first run of the new program.
	versionTimeout = 30 * time.Second
)

// ErrNoRollback tells that there is no old version to go back to.
var ErrNoRollback = errors.New("there is no older version")

// ErrBusy tells that another update of the same install runs.
var ErrBusy = errors.New("another update of this install runs")

// PermissionError tells that this user cannot replace the install.
type PermissionError struct {
	Dir string
	// Owner is the name or the ID of the owner, when it is another user.
	Owner string
	Err   error
}

func (e *PermissionError) Error() string {
	if e.Owner != "" {
		return fmt.Sprintf("the folder %s belongs to the user %s", e.Dir, e.Owner)
	}
	return fmt.Sprintf("your user cannot write to %s: %v", filepath.Dir(e.Dir), e.Err)
}

func (e *PermissionError) Unwrap() error { return e.Err }

// OldDir is the folder that keeps the version before the last update.
// scripts/install.sh uses the same name.
func OldDir(dir string) string { return dir + ".old" }

// CheckTarball tells if this user can replace the install in dir, before
// the download.
func CheckTarball(dir string) error {
	if !isRelease(dir) {
		return fmt.Errorf("the folder %s does not have the files of a release", dir)
	}
	if err := checkOwner(dir); err != nil {
		return err
	}
	other, err := otherFiles(dir)
	if err != nil {
		return err
	}
	if len(other) > 0 {
		return fmt.Errorf("the folder %s also has files that are not from Sandpit, and an update would remove them: %s", dir, strings.Join(other, ", "))
	}
	return nil
}

// InstallTarball replaces the release in dir with the release v. The old
// version stays in OldDir(dir). dir always has a complete release, also when
// the update stops at any time (see swap).
//
// Processes that run keep their old files: they move with the old folder.
func (u *Updater) InstallTarball(ctx context.Context, dir string, v Version) error {
	if err := CheckTarball(dir); err != nil {
		return err
	}
	unlock, err := lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	staging, err := newStaging(dir)
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	name := TarballName(v)
	file, err := u.download(ctx, v, []string{name}, staging)
	if err != nil {
		return err
	}
	top := strings.TrimSuffix(name, ".tar.gz")
	if err := unpack(ctx, file, staging, top); err != nil {
		return fmt.Errorf("extract %s: %w", name, err)
	}
	// The space of the download is free before the rename.
	os.Remove(file)
	next := filepath.Join(staging, top)
	if !isRelease(next) {
		return fmt.Errorf("%s does not have the files of a release", name)
	}
	got, err := programVersion(ctx, filepath.Join(next, "sandpit"))
	if err != nil {
		return fmt.Errorf("the new version does not work on this computer: %w", err)
	}
	if got != v.String() {
		return fmt.Errorf("the programs of %s have the version %.80q", name, got)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return swap(dir, next, OldDir(dir), filepath.Join(staging, "old"))
}

// Rollback exchanges the release in dir and the release in OldDir(dir). A
// second rollback goes forward again. It returns the version that is now in
// dir.
func Rollback(ctx context.Context, dir string) (string, error) {
	old := OldDir(dir)
	if _, err := os.Lstat(old); errors.Is(err, fs.ErrNotExist) {
		return "", ErrNoRollback
	}
	for _, d := range []string{dir, old} {
		if err := CheckTarball(d); err != nil {
			return "", err
		}
	}
	unlock, err := lock(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	v, err := programVersion(ctx, filepath.Join(old, "sandpit"))
	if err != nil {
		return "", fmt.Errorf("the older version does not work: %w", err)
	}
	err = exchange(old, dir)
	if !errors.Is(err, errors.ErrUnsupported) {
		return v, err
	}
	staging, err := newStaging(dir)
	if err != nil {
		return "", err
	}
	defer os.Remove(staging)
	return v, renames([][2]string{{dir, filepath.Join(staging, "new")}, {old, dir}, {filepath.Join(staging, "new"), old}})
}

// OldVersion returns the version in OldDir(dir), or an empty string.
func OldVersion(ctx context.Context, dir string) string {
	if !isRelease(OldDir(dir)) {
		return ""
	}
	v, err := programVersion(ctx, filepath.Join(OldDir(dir), "sandpit"))
	if err != nil {
		return ""
	}
	return v
}

// newStaging makes the temporary folder, and removes the folder of an update
// that stopped, for example after a loss of power. The caller has the lock.
func newStaging(dir string) (string, error) {
	parent := filepath.Dir(dir)
	stale, _ := filepath.Glob(filepath.Join(globQuote(parent), stagingPrefix+"*"))
	for _, s := range stale {
		os.RemoveAll(s)
	}
	staging, err := os.MkdirTemp(parent, stagingPrefix)
	if err != nil {
		return "", &PermissionError{Dir: dir, Err: err}
	}
	return staging, nil
}

// globQuote makes a path a pattern that matches only this path.
func globQuote(p string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

// exchange exchanges two folders in one step. Tests replace it.
var exchange = renameExchange

// swap puts the folder next in the place of dir, and moves the old files to
// old. It moves the files that old had before to trash.
//
// On Linux and macOS, one system call exchanges next and dir, so dir is
// complete at each moment. Some file systems do not have this call. There,
// dir is missing for a very short time between two renames, and an error
// puts the old folder back.
func swap(dir, next, old, trash string) error {
	err := exchange(next, dir)
	if err == nil {
		// next now has the old version.
		if err := keepOld(next, old, trash); err != nil {
			return errors.Join(err, exchange(next, dir))
		}
		syncDir(filepath.Dir(dir))
		return nil
	}
	if !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	steps := [][2]string{{dir, old}, {next, dir}}
	if _, err := os.Lstat(old); err == nil {
		steps = append([][2]string{{old, trash}}, steps...)
	}
	if err := renames(steps); err != nil {
		return err
	}
	syncDir(filepath.Dir(dir))
	return nil
}

// keepOld moves the folder dir to old, in place of the folder that is there.
func keepOld(dir, old, trash string) error {
	steps := [][2]string{{dir, old}}
	if _, err := os.Lstat(old); err == nil {
		steps = append([][2]string{{old, trash}}, steps...)
	}
	return renames(steps)
}

// renames does each rename of steps. After an error, it undoes the renames
// before it.
func renames(steps [][2]string) error {
	for i, s := range steps {
		err := os.Rename(s[0], s[1])
		if err == nil {
			continue
		}
		for i--; i >= 0; i-- {
			err = errors.Join(err, os.Rename(steps[i][1], steps[i][0]))
		}
		return err
	}
	return nil
}

// syncDir writes the names of a folder to the disk. An error does not
// matter: the names are only on the disk a little later.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// programVersion runs "sandpit --version" and returns the version.
func programVersion(ctx context.Context, program string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, program, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", program, err)
	}
	f := strings.Fields(string(out))
	if len(f) < 3 || f[0] != "sandpit" || f[1] != "version" {
		return "", fmt.Errorf("%s --version gives %.80q", program, out)
	}
	return f[2], nil
}

// unpack extracts a release tarball into the folder dir. Each name must be
// in the folder top. It writes only folders, files and the link
// git-remote-sandpit, never outside dir, and it takes no owner from the
// tarball.
func unpack(ctx context.Context, file, dir, top string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	r := tar.NewReader(gz)
	left := int64(maxUnpacked)
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if n >= maxEntries {
			return errors.New("the tarball has too many files")
		}
		name := path.Clean(h.Name)
		if name != top && !strings.HasPrefix(name, top+"/") {
			return fmt.Errorf("the tarball has the unexpected name %.200q", h.Name)
		}
		local, err := filepath.Localize(name)
		if err != nil {
			return fmt.Errorf("the tarball has the unexpected name %.200q", h.Name)
		}
		if err := root.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(local, 0o755); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if name != top+"/git-remote-sandpit" || h.Linkname != "sandpit" {
				return fmt.Errorf("the tarball has the unexpected link %.200q", h.Name)
			}
			if err := root.Symlink(h.Linkname, local); err != nil {
				return err
			}
		case tar.TypeReg:
			if left -= h.Size; h.Size < 0 || left < 0 {
				return errors.New("the files of the tarball are too large")
			}
			if err := writeFile(root, local, r, h.FileInfo().Mode()&0o111 != 0); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the tarball has the entry %.200q of an unexpected type", h.Name)
		}
	}
}

// writeFile writes a new file, and waits until it is on the disk. Without
// this, a loss of power after the update could leave empty programs.
func writeFile(root *os.Root, name string, r io.Reader, program bool) (err error) {
	mode := fs.FileMode(0o644)
	if program {
		mode = 0o755
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	if _, err := io.Copy(f, r); err != nil {
		return err
	}
	// The umask of the user can take rights away from mode.
	if err := f.Chmod(mode); err != nil {
		return err
	}
	return f.Sync()
}
