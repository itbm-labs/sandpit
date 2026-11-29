//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// sysRoot is the root folder of the guest file system for the boot steps.
// It is "/" in the guest. Tests use a temporary folder.
type sysRoot string

// path returns the real path of the guest path p.
func (s sysRoot) path(p string) string {
	if s == "" || s == "/" {
		return p
	}
	return filepath.Join(string(s), p)
}

func (s sysRoot) exists(p string) bool {
	_, err := os.Lstat(s.path(p))
	return err == nil
}

func (s sysRoot) isDir(p string) bool {
	fi, err := os.Stat(s.path(p))
	return err == nil && fi.IsDir()
}

func (s sysRoot) readFile(p string) ([]byte, error) { return os.ReadFile(s.path(p)) }

// ensureDir makes the folder p and the parents that do not exist, with
// mode 0755, and gives the new folders to uid and gid. It does not change
// a folder that exists. It returns the number of new folders.
func (s sysRoot) ensureDir(p string, uid, gid int) (int, error) {
	if !filepath.IsAbs(p) {
		return 0, fmt.Errorf("%q is not an absolute path", p)
	}
	var missing []string
	for d := filepath.Clean(p); ; d = filepath.Dir(d) {
		fi, err := os.Stat(s.path(d))
		if err == nil {
			if !fi.IsDir() {
				return 0, fmt.Errorf("%s is not a folder", d)
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || d == "/" {
			return 0, err
		}
		missing = append(missing, d)
	}
	n := 0
	for i := len(missing) - 1; i >= 0; i-- {
		rp := s.path(missing[i])
		if err := os.Mkdir(rp, 0o755); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return n, err
		}
		n++
		if err := os.Lchown(rp, uid, gid); err != nil {
			return n, err
		}
	}
	return n, nil
}

// writeFileKeep replaces the file at path with data. It keeps the mode and
// the owner of the old file, or uses mode and root for a new file. It
// writes a temporary file and renames it. If the rename is not possible,
// for example because the file is a bind mount, it writes the file in place.
func writeFileKeep(path string, data []byte, mode fs.FileMode) error {
	uid, gid := 0, 0
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			uid, gid = int(st.Uid), int(st.Gid)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp := path + ".sandpit-tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return writeInPlace(path, data, mode)
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if werr == nil && os.Geteuid() == 0 {
		werr = f.Chown(uid, gid)
	}
	if werr == nil {
		werr = f.Chmod(mode)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return writeInPlace(path, data, mode)
	}
	return nil
}

func writeInPlace(path string, data []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// defaultPath is the PATH for an image that has none.
const defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// lookPath finds an executable file in the folders of pathEnv. A name with
// a slash is used as it is. A relative name, and a relative folder of
// pathEnv, start at dir: the working folder of the new process, which
// changes to dir before it runs the file. The returned path is absolute
// when dir is, so that the check and the start use the same file.
func lookPath(file, pathEnv, dir string) (string, error) {
	if file == "" {
		return "", errors.New("the command is empty")
	}
	if strings.Contains(file, "/") {
		p := inDir(dir, file)
		if err := isExecutable(p); err != nil {
			return "", fmt.Errorf("exec %q: %w", file, err)
		}
		return p, nil
	}
	if pathEnv == "" {
		pathEnv = defaultPath
	}
	for _, d := range filepath.SplitList(pathEnv) {
		if d == "" {
			d = "."
		}
		p := inDir(dir, filepath.Join(d, file))
		if isExecutable(p) == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("exec %q: executable file not found in $PATH", file)
}

// inDir returns the path p as the kernel resolves it in the folder dir: p
// itself when it is absolute, else dir, a slash and p. It does not clean
// the path, because ".." after a symbolic link goes to the parent of the
// link target, not to the folder of the link.
func inDir(dir, p string) string {
	if dir == "" || filepath.IsAbs(p) {
		return p
	}
	if strings.HasSuffix(dir, "/") {
		return dir + p
	}
	return dir + "/" + p
}

func isExecutable(p string) error {
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return errors.New("is a folder")
	}
	if fi.Mode()&0o111 == 0 {
		return fs.ErrPermission
	}
	return nil
}

// findExecutable looks for name in the standard system folders of root.
// It returns the guest path.
func (s sysRoot) findExecutable(name string) string {
	for _, dir := range filepath.SplitList(defaultPath) {
		p := filepath.Join(dir, name)
		if isExecutable(s.path(p)) == nil {
			return p
		}
	}
	return ""
}

// syscallNoFollow makes an open fail on a symbolic link.
const syscallNoFollow = syscall.O_NOFOLLOW
