package workspace

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Files of a host work tree that a clone or a new worktree does not have: the
// changes that are not committed, and the files that Git does not track.
//
// The repository is untrusted, as for ObjectStore: the git commands run with
// a private Git directory that has only the plain keys of the configuration.
// The reads and the writes of the files go through an os.Root, so that a
// link cannot lead out of the folder.

const (
	// WorktreeInclude is the file at the top of a repository with the
	// patterns of the ignored files that a new clone or worktree gets.
	WorktreeInclude = ".worktreeinclude"
	// maxIncludeFile is the largest WorktreeInclude file.
	maxIncludeFile = 64 << 10
	// maxPattern is the longest pattern of CheckPattern.
	maxPattern = 1024
	// MaxHostFiles is the largest number of files that FileSet reads or
	// copies.
	MaxHostFiles = 50000
	// MaxHostBytes is the largest size of the files that FileSet reads or
	// copies.
	MaxHostBytes = 2 << 30
	// maxExclude is the largest info/exclude file.
	maxExclude = 1 << 20
	// hostFilesTimeout limits a git command on the work tree.
	hostFilesTimeout = 2 * time.Minute
)

// ErrTooManyFiles is the error for files above MaxHostFiles or MaxHostBytes.
var ErrTooManyFiles = fmt.Errorf("more than %d files, or more than %d GiB", MaxHostFiles, MaxHostBytes>>30)

// HostTree reads the files of a host work tree.
type HostTree struct {
	top  string
	priv string
	env  []string
}

// OpenHostTree opens the Git work tree whose top folder is top. The caller
// closes it. The error is ErrNoCommits when the repository has no commits.
func OpenHostTree(ctx context.Context, top string) (*HostTree, error) {
	if err := checkRemoteRepo(top); err != nil {
		return nil, err
	}
	out, err := runGit(ctx, gitTimeout, top, append(slices.Clone(safeGitArgs), "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")...)
	if err != nil {
		return nil, fmt.Errorf("find the Git directory of %s: %w", top, err)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 || !filepath.IsAbs(lines[0]) || !filepath.IsAbs(lines[1]) {
		return nil, fmt.Errorf("cannot find the Git directory of %s", top)
	}
	gitDir, common := filepath.Clean(lines[0]), filepath.Clean(lines[1])
	head, err := headCommit(ctx, top)
	if err != nil {
		return nil, fmt.Errorf("read the HEAD of %s: %w", top, err)
	}
	priv, err := privateGitDir(head, plainConfig(filepath.Join(common, "config")))
	if err != nil {
		return nil, err
	}
	t := &HostTree{top: top, priv: priv}
	if err := copyExclude(filepath.Join(common, "info", "exclude"), priv); err != nil {
		_ = t.Close()
		return nil, err
	}
	t.env = append(gitEnv(),
		"GIT_DIR="+priv,
		"GIT_WORK_TREE="+top,
		"GIT_INDEX_FILE="+filepath.Join(gitDir, "index"),
		"GIT_OBJECT_DIRECTORY="+filepath.Join(common, "objects"),
		// git status must not write the index of the user.
		"GIT_OPTIONAL_LOCKS=0",
	)
	return t, nil
}

// Close removes the private Git directory.
func (t *HostTree) Close() error { return os.RemoveAll(t.priv) }

// copyExclude copies the ignore patterns of the repository into the private
// Git directory.
func copyExclude(from, priv string) error {
	b, err := readRegular(from, maxExclude)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %s: %w", from, err)
	}
	if err := os.Mkdir(filepath.Join(priv, "info"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(priv, "info", "exclude"), b, 0o600)
}

// readRegular reads a regular file of at most max bytes.
func readRegular(name string, max int64) ([]byte, error) {
	f, err := openNoBlock(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(b)) > max {
		err = fmt.Errorf("larger than %d bytes", max)
	}
	return b, err
}

// pathList collects the paths of git, which end with a NUL byte. It is an
// io.Writer that fails above MaxHostFiles, so that git stops.
type pathList struct {
	paths []string
	part  []byte
}

func (l *pathList) Write(b []byte) (int, error) {
	n := len(b)
	for {
		i := bytes.IndexByte(b, 0)
		if i < 0 {
			break
		}
		if len(l.paths) >= MaxHostFiles {
			return 0, ErrTooManyFiles
		}
		l.paths = append(l.paths, string(append(l.part, b[:i]...)))
		l.part, b = l.part[:0], b[i+1:]
	}
	l.part = append(l.part, b...)
	return n, nil
}

func (t *HostTree) list(ctx context.Context, stdin io.Reader, args ...string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, hostFilesTimeout)
	defer cancel()
	var l pathList
	err := runGitStream(ctx, t.top, t.env, stdin, &l, append(slices.Clone(safeGitArgs), args...)...)
	if len(l.paths) >= MaxHostFiles {
		return nil, ErrTooManyFiles
	}
	return l.paths, err
}

// Uncommitted are the files of a work tree that differ from its HEAD.
type Uncommitted struct {
	// Changed are the files that are there: changed, added and untracked
	// files, but not ignored files. Deleted are the files that are not.
	Changed []string
	Deleted []string
}

// All returns all paths, sorted.
func (u *Uncommitted) All() []string {
	all := slices.Concat(u.Changed, u.Deleted)
	slices.Sort(all)
	return all
}

// status returns the paths that git status shows, with no submodules: a check
// of a submodule would use its configuration. A Git repository in the work
// tree has a "/" at the end.
// An untracked file with no content at one of places is not in the result.
func (t *HostTree) status(ctx context.Context, places ...string) ([]string, error) {
	list, err := t.list(ctx, nil, "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=all")
	if err != nil {
		return nil, fmt.Errorf("read the changes of %s: %w", t.top, err)
	}
	var out []string
	for _, e := range list {
		if len(e) < 4 || e[2] != ' ' {
			continue
		}
		if name := e[3:]; e[:2] != "??" || !slices.Contains(places, name) || !t.empty(name) {
			out = append(out, name)
		}
	}
	return out, nil
}

// empty tells if name, a path of git status, is a file with no content.
func (t *HostTree) empty(name string) bool {
	root, err := os.OpenRoot(t.top)
	if err != nil {
		return false
	}
	defer root.Close()
	fi, err := root.Lstat(filepath.FromSlash(name))
	return err == nil && fi.Mode().IsRegular() && fi.Size() == 0
}

// Uncommitted returns the files that git status shows. It leaves out
// submodules and the Git repositories in the work tree.
func (t *HostTree) Uncommitted(ctx context.Context) (*Uncommitted, error) {
	list, err := t.status(ctx)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(t.top)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	u := &Uncommitted{}
	for _, name := range list {
		if strings.HasSuffix(name, "/") {
			continue
		}
		if fi, err := root.Lstat(filepath.FromSlash(name)); err == nil && !fi.IsDir() {
			u.Changed = append(u.Changed, name)
		} else if errors.Is(err, fs.ErrNotExist) {
			u.Deleted = append(u.Deleted, name)
		}
	}
	// A file that left the index but not the folder has two entries.
	for _, l := range []*[]string{&u.Changed, &u.Deleted} {
		slices.Sort(*l)
		*l = slices.Compact(*l)
	}
	return u, nil
}

// CheckPattern checks a pattern for Match: one line in the syntax of
// .gitignore.
func CheckPattern(p string) error {
	switch {
	case strings.TrimSpace(p) == "":
		return errors.New("the pattern is empty")
	case len(p) > maxPattern:
		return fmt.Errorf("the pattern is longer than %d bytes", maxPattern)
	case !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl):
		return errors.New("the pattern has a control character")
	case strings.HasPrefix(p, "/") && strings.Trim(p, "/") == "", p == "!":
		return errors.New("the pattern names no file")
	}
	return nil
}

// Match returns the files that Git does not track and that a pattern
// matches. The patterns have the syntax of .gitignore. CheckPattern accepts
// each of them.
func (t *HostTree) Match(ctx context.Context, patterns []string) ([]string, error) {
	var b strings.Builder
	for _, p := range patterns {
		if strings.HasPrefix(p, "#") {
			// Not a comment.
			p = `\` + p
		}
		b.WriteString(p + "\n")
	}
	return t.match(ctx, []byte(b.String()))
}

func (t *HostTree) match(ctx context.Context, patterns []byte) ([]string, error) {
	f := filepath.Join(t.priv, "patterns")
	if err := os.WriteFile(f, patterns, 0o600); err != nil {
		return nil, err
	}
	list, err := t.list(ctx, nil, "ls-files", "-z", "--others", "--ignored", "--exclude-from="+f)
	if err != nil {
		return nil, fmt.Errorf("list the files of %s: %w", t.top, err)
	}
	// A path with a "/" at the end is another Git repository.
	return slices.DeleteFunc(list, func(p string) bool { return p == "" || strings.HasSuffix(p, "/") }), nil
}

// Included returns the files that the WorktreeInclude file of the work tree
// selects: the files that one of its patterns matches and that Git ignores.
// So it never returns a tracked file, or a new file that the user can commit.
// With no such file, it returns nil.
func (t *HostTree) Included(ctx context.Context) ([]string, error) {
	b, err := readRegular(filepath.Join(t.top, WorktreeInclude), maxIncludeFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", WorktreeInclude, err)
	}
	list, err := t.match(ctx, b)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	in := strings.NewReader(strings.Join(list, "\x00") + "\x00")
	ignored, err := t.list(ctx, in, "check-ignore", "-z", "--stdin")
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		// No path is ignored.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the ignored files of %s: %w", t.top, err)
	}
	return ignored, nil
}

// FileSet are files of a host folder for a copy.
type FileSet struct {
	root  *os.Root
	files []hostFile
	// Skipped are the paths that the set does not have: links that lead out
	// of the folder, and files that are not regular files.
	Skipped []string
}

type hostFile struct {
	name string // with "/"
	info fs.FileInfo
	link string
}

// NewFileSet makes the set of the files names of the folder top. The names are
// relative, with "/". A file that is gone is left out. The caller closes the
// set. The error is ErrTooManyFiles when the set is too large.
func NewFileSet(top string, names []string) (*FileSet, error) {
	names = slices.Clone(names)
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) > MaxHostFiles {
		return nil, ErrTooManyFiles
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		return nil, err
	}
	s := &FileSet{root: root}
	var size int64
	for _, n := range names {
		if !fs.ValidPath(n) || n == "." || hasGitDir(n) {
			s.Skipped = append(s.Skipped, n)
			continue
		}
		fi, err := root.Lstat(filepath.FromSlash(n))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			s.Skipped = append(s.Skipped, n)
			continue
		}
		f := hostFile{name: n, info: fi}
		switch {
		case fi.Mode().IsRegular():
			if size += fi.Size(); size > MaxHostBytes {
				root.Close()
				return nil, ErrTooManyFiles
			}
		case fi.Mode()&fs.ModeSymlink != 0:
			target, err := root.Readlink(filepath.FromSlash(n))
			if err != nil || !linkStays(n, target) {
				s.Skipped = append(s.Skipped, n)
				continue
			}
			f.link = target
		default:
			s.Skipped = append(s.Skipped, n)
			continue
		}
		s.files = append(s.files, f)
	}
	return s, nil
}

// hasGitDir tells if the path n has a part with the name .git.
func hasGitDir(n string) bool {
	return slices.ContainsFunc(strings.Split(n, "/"), func(p string) bool { return strings.EqualFold(p, ".git") })
}

// linkStays tells if the link at the path name with the given target stays in
// the folder.
func linkStays(name, target string) bool {
	target = filepath.ToSlash(target)
	if target == "" || path.IsAbs(target) || filepath.IsAbs(target) || strings.ContainsRune(target, 0) {
		return false
	}
	p := path.Join(path.Dir(name), target)
	return p != ".." && !strings.HasPrefix(p, "../") && !hasGitDir(p)
}

// Close closes the folder of the set.
func (s *FileSet) Close() error { return s.root.Close() }

// Names returns the paths of the files that a copy copies.
func (s *FileSet) Names() []string {
	out := make([]string, 0, len(s.files))
	for _, f := range s.files {
		out = append(out, f.name)
	}
	return out
}

// SkipExisting removes the files from the set that the folder dst has.
func (s *FileSet) SkipExisting(dst string) error {
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	s.files = slices.DeleteFunc(s.files, func(f hostFile) bool {
		_, err := root.Lstat(filepath.FromSlash(f.name))
		return err == nil
	})
	return nil
}

// open opens a regular file of the set. The caller reads exactly the size of
// the info.
func (s *FileSet) open(f hostFile) (*os.File, fs.FileInfo, error) {
	r, err := s.root.OpenFile(filepath.FromSlash(f.name), os.O_RDONLY|noBlock, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := r.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		r.Close()
		return nil, nil, fmt.Errorf("%s: %w", f.name, err)
	}
	return r, fi, nil
}

// WriteTar writes the files as a tar stream.
func (s *FileSet) WriteTar(w io.Writer) error {
	tw := tar.NewWriter(w)
	for _, f := range s.files {
		if f.link != "" {
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: f.name, Linkname: filepath.ToSlash(f.link), Mode: 0o777}); err != nil {
				return err
			}
			continue
		}
		if err := s.tarFile(tw, f); err != nil {
			return err
		}
	}
	return tw.Close()
}

func (s *FileSet) tarFile(tw *tar.Writer, f hostFile) error {
	r, fi, err := s.open(f)
	if err != nil {
		return err
	}
	defer r.Close()
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: f.name, Mode: int64(fi.Mode().Perm()), Size: fi.Size(), ModTime: fi.ModTime()}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := io.CopyN(tw, r, hdr.Size); err != nil {
		if errors.Is(err, io.EOF) {
			err = errors.New("the file changed during the copy")
		}
		return fmt.Errorf("%s: %w", f.name, err)
	}
	return nil
}

// CopyTo writes the files into the folder dst, over the files that are there.
func (s *FileSet) CopyTo(ctx context.Context, dst string) error {
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range s.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.copyFile(root, f); err != nil {
			return fmt.Errorf("copy %s: %w", f.name, err)
		}
	}
	return nil
}

func (s *FileSet) copyFile(root *os.Root, f hostFile) error {
	name := filepath.FromSlash(f.name)
	if d := filepath.Dir(name); d != "." {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if f.link != "" {
		return root.Symlink(f.link, name)
	}
	r, fi, err := s.open(f)
	if err != nil {
		return err
	}
	defer r.Close()
	// O_EXCL: the open fails when a link appeared at the name.
	w, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, io.LimitReader(r, fi.Size()))
	if err == nil {
		err = w.Chmod(fi.Mode().Perm())
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		_ = root.Chtimes(name, fi.ModTime(), fi.ModTime())
	}
	return err
}

// RemoveFiles deletes the files names in the folder top. A file that is gone
// is no error.
func RemoveFiles(top string, names []string) error {
	root, err := os.OpenRoot(top)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, n := range names {
		if !fs.ValidPath(n) || n == "." || hasGitDir(n) {
			continue
		}
		if err := root.Remove(filepath.FromSlash(n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
