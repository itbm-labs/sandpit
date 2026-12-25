package workspace

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Repo reads the files of the Git repository of a host work tree. Review
// mode uses it to compare the sandbox with the host as Git does. It runs no
// Git command and writes nothing.
type Repo struct {
	// git is the Git directory of the work tree, and common the Git
	// directory of the repository. They are the same, but not in a linked
	// worktree.
	git, common *os.Root
}

// OpenRepo opens the Git repository of the work tree dir. root is dir, open.
// The error wraps fs.ErrNotExist when dir is not the top folder of a work
// tree. The caller closes the Repo.
func OpenRepo(root *os.Root, dir string) (*Repo, error) {
	fi, err := root.Lstat(".git")
	if err != nil {
		return nil, err
	}
	target, ok := dotGitTarget(root, ".git", dir, fs.FileInfoToDirEntry(fi))
	if !ok {
		return nil, fmt.Errorf("the .git entry is not a Git directory: %w", fs.ErrNotExist)
	}
	r := &Repo{}
	if fi.IsDir() {
		r.git, err = root.OpenRoot(".git")
	} else {
		r.git, err = os.OpenRoot(target)
	}
	if err != nil {
		return nil, err
	}
	r.common = r.git
	if b, err := readRootFile(r.git, "commondir", maxGitFile); err == nil {
		c := strings.TrimRight(string(b), "\r\n")
		if !filepath.IsAbs(c) {
			c = filepath.Join(target, c)
		}
		if r.common, err = os.OpenRoot(c); err != nil {
			r.git.Close()
			return nil, err
		}
	}
	return r, nil
}

// Close closes the Git directories.
func (r *Repo) Close() {
	r.git.Close()
	if r.common != r.git {
		r.common.Close()
	}
}

// Index reads the index of the work tree, at most max bytes. With no index,
// it gives nil.
func (r *Repo) Index(max int64) ([]byte, error) {
	b, err := readRootFile(r.git, "index", max)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return b, err
}

// Config reads the configuration file of the repository.
func (r *Repo) Config() ([]byte, error) {
	return readRootFile(r.common, "config", maxConfigFile)
}

// Exclude reads info/exclude: patterns like those of a .gitignore file, at
// most max bytes.
func (r *Repo) Exclude(max int64) ([]byte, error) {
	return readRootFile(r.common, "info/exclude", max)
}

// readRootFile reads the regular file name in root. A file with more than
// max bytes gives an error.
func readRootFile(root *os.Root, name string, max int64) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|noBlock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s has more than %d bytes", name, max)
	}
	return b, nil
}
