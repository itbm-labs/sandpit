package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// The work of a sandbox as Git commits.
//
// The daemon makes a branch of the host repository from the work of a
// sandbox: the commits of a clone, or the changed files of review mode and
// of direct mode. A scratch store (OpenScratch) holds the new objects until
// all of them are checked, so that the host repository gets no object of a
// step that fails. A Tree makes a commit from changed files.
//
// All commands run with the private Git directory of an ObjectStore, so no
// hook, no filter and no other command of the repository configuration runs.
// A Tree also ignores the configuration of the user, because a filter of the
// user would write to the wrong Git directory. So a Tree cannot commit a file
// with a filter, for example a file of Git LFS (FilterError).

const (
	// maxWorkIndex is the largest index of the user that a Tree copies.
	maxWorkIndex = 512 << 20
	// maxExcludeFile is the largest info/exclude file that a Tree copies.
	maxExcludeFile = 1 << 20
	// maxCommitText is the longest subject or author that Log gives.
	maxCommitText = 1000
)

// OpenScratch is OpenObjects with a folder of its own for new objects. The
// store reads the objects of the repository, and Close removes the new
// objects.
func OpenScratch(ctx context.Context, repo string) (*ObjectStore, error) {
	s, err := OpenObjects(ctx, repo)
	if err != nil {
		return nil, err
	}
	objects := filepath.Join(s.common, "objects")
	if strings.ContainsAny(objects, "\r\n") {
		_ = s.Close()
		return nil, fmt.Errorf("the path of the repository %q has a line break", repo)
	}
	info := filepath.Join(s.priv, "objects", "info")
	err = os.MkdirAll(info, 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(info, "alternates"), []byte(filepath.ToSlash(objects)+"\n"), 0o600)
	}
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	// The last value of a variable wins.
	s.env = append(s.env, "GIT_OBJECT_DIRECTORY="+filepath.Join(s.priv, "objects"))
	return s, nil
}

// WritePack writes a pack with the objects that tips reach and not does not
// reach. ImportPack reads it.
func (s *ObjectStore) WritePack(ctx context.Context, w io.Writer, tips, not []string) error {
	for _, id := range append(slices.Clone(tips), not...) {
		if !ValidObjectID(id) {
			return errors.New("bad object ID")
		}
	}
	return s.run(ctx, revInput(tips, not), w, "pack-objects", "--revs", "--thin", "--stdout", "--delta-base-offset", "-q")
}

// IsAncestor tells if the commit to reaches the commit from. The object
// store must have both.
func (s *ObjectStore) IsAncestor(ctx context.Context, from, to string) (bool, error) {
	if !ValidObjectID(from) || !ValidObjectID(to) {
		return false, errors.New("bad object ID")
	}
	err := s.run(ctx, nil, io.Discard, "merge-base", "--is-ancestor", from, to)
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		return false, nil
	}
	return err == nil, err
}

// TreeOf returns the ID of the tree of a commit.
func (s *ObjectStore) TreeOf(ctx context.Context, commit string) (string, error) {
	if !ValidObjectID(commit) {
		return "", errors.New("bad object ID")
	}
	return s.oneID(ctx, nil, s.env, "", "rev-parse", "--verify", "--quiet", commit+"^{tree}")
}

// CommitTime returns the time when a commit was made, from its committer line.
func (s *ObjectStore) CommitTime(ctx context.Context, commit string) (time.Time, error) {
	if !ValidObjectID(commit) {
		return time.Time{}, errors.New("bad object ID")
	}
	var out limitBuffer
	if err := s.run(ctx, nil, &out, "rev-list", "--timestamp", "--max-count=1", commit); err != nil {
		return time.Time{}, err
	}
	text, _, _ := strings.Cut(out.String(), " ")
	sec, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return time.Time{}, errors.New("git rev-list gave no time")
	}
	return time.Unix(sec, 0).UTC(), nil
}

// HasFolder tells if a commit has the folder p. p is relative to the top
// folder of the repository, with "/".
func (s *ObjectStore) HasFolder(ctx context.Context, commit, p string) (bool, error) {
	if !ValidObjectID(commit) || strings.IndexByte(p, 0) >= 0 {
		return false, errors.New("bad object ID or path")
	}
	var out limitBuffer
	if err := s.run(ctx, nil, &out, "ls-tree", "-d", "-z", commit, "--", p); err != nil {
		return false, err
	}
	return strings.HasPrefix(out.String(), "040000 tree "), nil
}

// oneID runs a git command that prints one object ID.
func (s *ObjectStore) oneID(ctx context.Context, stdin io.Reader, env []string, dir string, args ...string) (string, error) {
	if dir == "" {
		dir = s.priv
	}
	var out limitBuffer
	if err := runGitStream(ctx, dir, env, stdin, &out, args...); err != nil {
		return "", err
	}
	id := strings.TrimSpace(out.String())
	if !ValidObjectID(id) {
		return "", fmt.Errorf("git %s gave no object ID", args[0])
	}
	return id, nil
}

// Commit is a commit for a list that a user reads. Subject and Author come
// from the commit, so they are untrusted.
type Commit struct {
	ID      string
	Author  string
	Time    time.Time
	Subject string
}

// Log returns the newest commits that tip reaches and not does not reach, at
// most max, the newest one first.
func (s *ObjectStore) Log(ctx context.Context, tip string, not []string, max int) ([]Commit, error) {
	var out limitBuffer
	args := []string{
		"-c", "log.showSignature=false", "-c", "i18n.logOutputEncoding=UTF-8",
		"log", "-z", "--no-color", "--no-decorate", "--no-notes", "--no-mailmap", "--no-patch",
		"--max-count=" + strconv.Itoa(max), "--format=%H%x1f%at%x1f%an%x1f%s", "--stdin",
	}
	if err := s.run(ctx, revInput([]string{tip}, not), &out, args...); err != nil {
		return nil, err
	}
	var list []Commit
	for rec := range strings.SplitSeq(strings.TrimSuffix(out.String(), "\x00"), "\x00") {
		f := strings.SplitN(rec, "\x1f", 4)
		if len(f) != 4 || !ValidObjectID(f[0]) {
			if rec == "" {
				continue
			}
			return nil, errors.New("git log gave a bad record")
		}
		sec, _ := strconv.ParseInt(f[1], 10, 64)
		list = append(list, Commit{ID: f[0], Time: time.Unix(sec, 0).UTC(), Author: cut(f[2], maxCommitText), Subject: cut(f[3], maxCommitText)})
	}
	return list, nil
}

// Identity is the author and committer of a commit that Sandpit makes.
type Identity struct{ Name, Email string }

// Env returns the variables of git commit-tree. Git needs a name and an
// address, so a host with no Git identity gets a neutral one.
func (i Identity) Env() []string {
	name, email := cleanIdentity(i.Name), cleanIdentity(i.Email)
	if name == "" {
		name = "Sandpit"
	}
	if email == "" {
		email = "sandpit@localhost"
	}
	return []string{
		"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email,
	}
}

func cleanIdentity(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '<' || r == '>' {
			return -1
		}
		return r
	}, s))
}

// CommitTree makes a commit with the tree and the parents.
func (s *ObjectStore) CommitTree(ctx context.Context, tree string, parents []string, by Identity, message string) (string, error) {
	args := []string{"commit-tree", tree}
	for _, p := range append([]string{tree}, parents...) {
		if !ValidObjectID(p) {
			return "", errors.New("bad object ID")
		}
	}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	env := append(slices.Clone(s.env), by.Env()...)
	return s.oneID(ctx, strings.NewReader(strings.TrimSpace(message)+"\n"), env, "", append(args, "-F", "-")...)
}

// FilterError tells that files have a Git filter, for example Git LFS, which
// Sandpit does not run.
type FilterError struct {
	// Filter is the name of the filter of the first path, and Paths are the
	// paths. They come from the repository, so they are untrusted.
	Filter string
	Paths  []string
}

func (e *FilterError) Error() string {
	return fmt.Sprintf("%d files use a Git filter, which Sandpit does not run", len(e.Paths))
}

// hostModes tells that the host keeps Unix permission bits. Windows does not.
var hostModes = runtime.GOOS != "windows"

// Tree makes a commit from changed files. It has a private work tree, which
// holds only the .gitignore and .gitattributes files of the base and the
// changed files. The caller writes the changed files (Write, Symlink) and
// names the removed ones (Remove). Then Commit makes the commit.
type Tree struct {
	s    *ObjectStore
	base string
	// dir is the private work tree, and root is dir, open.
	dir  string
	root *os.Root
	env  []string
	args []string
	// links are the submodules of the base: the commit for each path.
	links map[string]string

	// add are the changed files, exec the executable ones of them, and del
	// the removed files.
	add, exec, del []string
}

// NewTree starts a commit on top of the commit base. repo is the folder of
// the repository. Its info/exclude file and the exclude file of the user give
// the ignored paths, with the .gitignore files. The caller closes the Tree.
func (s *ObjectStore) NewTree(ctx context.Context, base string) (*Tree, error) {
	if !ValidObjectID(base) {
		return nil, errors.New("bad object ID")
	}
	t := &Tree{s: s, base: base, dir: filepath.Join(s.priv, "tree"), links: map[string]string{}}
	if err := os.Mkdir(t.dir, 0o700); err != nil {
		return nil, err
	}
	var err error
	if t.root, err = os.OpenRoot(t.dir); err != nil {
		return nil, err
	}
	if err := t.setup(ctx); err != nil {
		t.Close()
		return nil, err
	}
	return t, nil
}

// Close closes the Tree. The Close of the store removes its files.
func (t *Tree) Close() { _ = t.root.Close() }

// setup writes the index of the base and the files with the rules of Git.
func (t *Tree) setup(ctx context.Context) error {
	t.env = append(slices.Clone(t.s.env),
		"GIT_WORK_TREE="+t.dir, "GIT_INDEX_FILE="+filepath.Join(t.s.priv, "index"),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1",
	)
	t.args = append(slices.Clone(safeGitArgs), "-c", "core.protectHFS=true", "-c", "core.protectNTFS=true", "-c", "core.safecrlf=false")
	if f := UserExcludes(ctx); f != "" {
		t.args = append(t.args, "-c", "core.excludesFile="+f)
	}
	set := repoBool(filepath.Join(t.s.common, "config"), "core.filemode")
	if !hostModes {
		// The files of the private work tree have no modes.
		set = "false"
	}
	if set != "" {
		t.args = append(t.args, "-c", "core.fileMode="+set)
	}
	if b, err := readFile(filepath.Join(t.s.common, "info", "exclude"), maxExcludeFile); err == nil {
		info := filepath.Join(t.s.priv, "info")
		if err := os.MkdirAll(info, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(info, "exclude"), b, 0o600); err != nil {
			return err
		}
	}
	if err := t.run(ctx, nil, io.Discard, "read-tree", t.base); err != nil {
		return err
	}
	var rules strings.Builder
	list := &records{max: maxRefsOutput, fn: func(rec string) error {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			return errors.New("git ls-files gave a bad record")
		}
		switch mode, rest, _ := strings.Cut(meta, " "); {
		case mode == "160000":
			t.links[p], _, _ = strings.Cut(rest, " ")
		case mode != "120000" && isRuleFile(p):
			rules.WriteString(p + "\x00")
		}
		return nil
	}}
	if err := t.run(ctx, nil, list, "ls-files", "-s", "-z"); err != nil {
		return err
	}
	if err := list.end(); err != nil {
		return err
	}
	return t.run(ctx, strings.NewReader(rules.String()), io.Discard, "checkout-index", "-f", "-q", "-z", "--stdin")
}

// run runs a git command in the private work tree.
func (t *Tree) run(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	return runGitStream(ctx, t.dir, t.env, stdin, stdout, append(slices.Clone(t.args), args...)...)
}

// isRuleFile tells if Git reads the rules for other paths in the file p.
func isRuleFile(p string) bool {
	b := path.Base(p)
	return b == ".gitignore" || b == ".gitattributes"
}

// RulesFirst sorts paths, so that the files with the rules of Git come
// first. Write these before Ignored.
func RulesFirst(a, b string) int {
	if x, y := isRuleFile(a), isRuleFile(b); x != y {
		if x {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

// IsRuleFile tells if the file p has rules of Git for other paths:
// .gitignore or .gitattributes.
func IsRuleFile(p string) bool { return isRuleFile(p) }

// InSubmodule tells if p is a submodule of the base, or a path in one. A
// commit cannot have these files.
func (t *Tree) InSubmodule(p string) bool {
	for ; p != "." && p != "/" && p != ""; p = path.Dir(p) {
		if t.links[p] != "" {
			return true
		}
	}
	return false
}

// Ignored returns the paths that Git ignores and that the base does not
// have.
func (t *Tree) Ignored(ctx context.Context, paths []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(paths) == 0 {
		return out, nil
	}
	// Git reads a path that starts with ":" as an option of the path. The
	// output has the paths in the form of the input.
	const here = "./"
	named := make([]string, len(paths))
	for i, p := range paths {
		named[i] = here + p
	}
	in, err := pathInput(named)
	if err != nil {
		return nil, err
	}
	list := &records{max: maxRefsOutput, fn: func(p string) error { out[strings.TrimPrefix(p, here)] = true; return nil }}
	err = t.run(ctx, in, list, "check-ignore", "-z", "--stdin")
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	return out, list.end()
}

// pathInput is the stdin of a git command that reads paths with NUL bytes
// between them.
func pathInput(paths []string) (io.Reader, error) {
	for _, p := range paths {
		if p == "" || strings.IndexByte(p, 0) >= 0 || strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("bad path %q", cut(p, 200))
		}
	}
	return strings.NewReader(strings.Join(paths, "\x00") + "\x00"), nil
}

// Write sets the content of the file p. exec makes the file executable. On a
// host with no Unix modes, a file of the base keeps its mode, as in the patch
// of a review.
func (t *Tree) Write(p string, exec bool, r io.Reader) error {
	if err := t.makeDirs(p); err != nil {
		return err
	}
	perm := fs.FileMode(0o600)
	if exec {
		perm = 0o700
	}
	f, err := t.root.OpenFile(filepath.FromSlash(p), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		// The file of a rule can exist with another mode.
		err = t.root.Chmod(filepath.FromSlash(p), perm)
	}
	if err != nil {
		return err
	}
	t.add = append(t.add, p)
	if exec {
		t.exec = append(t.exec, p)
	}
	return nil
}

// Symlink sets the symbolic link p to target.
func (t *Tree) Symlink(p, target string) error {
	if err := t.makeDirs(p); err != nil {
		return err
	}
	if err := t.root.Symlink(target, filepath.FromSlash(p)); err != nil {
		return err
	}
	t.add = append(t.add, p)
	return nil
}

// makeDirs makes the parent folders of p, and removes a file at p. It refuses
// a path in a ".git" folder: git update-index leaves such a path out with no
// error. The caller knows more names that a host reads as ".git"
// (review.IsGitPath).
func (t *Tree) makeDirs(p string) error {
	for name := range strings.SplitSeq(p, "/") {
		if strings.EqualFold(name, ".git") {
			return errors.New("the path is in a .git folder")
		}
	}
	if d := path.Dir(p); d != "." {
		// A rule file of the base cannot be a parent folder, because the
		// caller removes it first.
		if err := t.root.MkdirAll(filepath.FromSlash(d), 0o700); err != nil {
			return err
		}
	}
	if err := t.root.Remove(filepath.FromSlash(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Remove removes the file p of the base.
func (t *Tree) Remove(p string) error {
	if isRuleFile(p) {
		if err := t.root.Remove(filepath.FromSlash(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	t.del = append(t.del, p)
	return nil
}

// Commit makes the commit and returns its ID. It returns the base when the
// files are the same as in the base. A file with a filter gives a
// *FilterError.
func (t *Tree) Commit(ctx context.Context, by Identity, message string) (string, error) {
	if err := t.checkFilters(ctx); err != nil {
		return "", err
	}
	exec, err := t.newExecutables(ctx)
	if err != nil {
		return "", err
	}
	// The removed paths go first: a removed file can be a folder now.
	for _, step := range []struct {
		paths []string
		args  []string
	}{
		{t.del, []string{"update-index", "--force-remove", "-z", "--stdin"}},
		{t.add, []string{"update-index", "--add", "--replace", "-z", "--stdin"}},
		{exec, []string{"update-index", "--chmod=+x", "-z", "--stdin"}},
	} {
		if len(step.paths) == 0 {
			continue
		}
		in, err := pathInput(step.paths)
		if err != nil {
			return "", err
		}
		if err := t.run(ctx, in, io.Discard, step.args...); err != nil {
			return "", err
		}
	}
	tree, err := t.s.oneID(ctx, nil, t.env, t.dir, append(slices.Clone(t.args), "write-tree")...)
	if err != nil {
		return "", err
	}
	old, err := t.s.TreeOf(ctx, t.base)
	if err != nil {
		return "", err
	}
	if tree == old {
		return t.base, nil
	}
	return t.s.CommitTree(ctx, tree, []string{t.base}, by, message)
}

// newExecutables returns the executable files that are not a file of the
// base, on a host with no Unix modes. Git cannot see their mode there.
func (t *Tree) newExecutables(ctx context.Context) ([]string, error) {
	if hostModes || len(t.exec) == 0 {
		return nil, nil
	}
	old := map[string]bool{}
	for _, p := range t.exec {
		old[p] = false
	}
	list := &records{max: maxRefsOutput, fn: func(rec string) error {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			return errors.New("git ls-files gave a bad record")
		}
		if _, ok := old[p]; ok && strings.HasPrefix(meta, "100") {
			old[p] = true
		}
		return nil
	}}
	if err := t.run(ctx, nil, list, "ls-files", "-s", "-z"); err != nil {
		return nil, err
	}
	if err := list.end(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(t.exec), func(p string) bool { return old[p] }), nil
}

// checkFilters refuses the files with a filter.
func (t *Tree) checkFilters(ctx context.Context) error {
	if len(t.add) == 0 {
		return nil
	}
	in, err := pathInput(t.add)
	if err != nil {
		return err
	}
	var f [3]string
	n := 0
	var bad FilterError
	list := &records{max: maxRefsOutput, fn: func(rec string) error {
		f[n%3] = rec
		if n++; n%3 != 0 {
			return nil
		}
		if v := f[2]; v != "unspecified" && v != "unset" {
			if bad.Filter == "" {
				bad.Filter = v
			}
			bad.Paths = append(bad.Paths, f[0])
		}
		return nil
	}}
	if err := t.run(ctx, in, list, "check-attr", "-z", "--stdin", "filter"); err != nil {
		return err
	}
	if err := list.end(); err != nil {
		return err
	}
	if len(bad.Paths) > 0 {
		return &bad
	}
	return nil
}

// WorkFile is a file of a work tree that is not the same as in the commit
// that the work tree has checked out.
type WorkFile struct {
	// Path is relative to the top folder of the work tree, with "/".
	Path    string
	Deleted bool
}

// WorkFiles returns the files of the work tree in the folder top that are
// not the same as in the base of t, new files included, but not the ignored
// files. sub selects a folder of the work tree, or is empty for all files.
// It returns the folders with other Git repositories too, which the list
// does not have. It does not look into submodules (ChangedRepos).
func (t *Tree) WorkFiles(ctx context.Context, top, gitDir, sub string) (files []WorkFile, repos []string, err error) {
	// A copy of the index of the user has the times of the files, so that
	// Git does not read each file. git status writes a new index file, so
	// the copy also protects the index of the user. The copy keeps the time
	// of the index: Git reads a file that is not older than the index, because
	// a change in the same second can have the same time and size.
	index := filepath.Join(t.s.priv, "index-user")
	switch b, at, err := readFileTime(filepath.Join(gitDir, "index"), maxWorkIndex); {
	case err == nil:
		if err := os.WriteFile(index, b, 0o600); err != nil {
			return nil, nil, err
		}
		if err := os.Chtimes(index, at, at); err != nil {
			return nil, nil, err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, nil, fmt.Errorf("read the Git index: %w", err)
	}
	if err := os.WriteFile(filepath.Join(t.s.priv, "HEAD"), []byte(t.base+"\n"), 0o600); err != nil {
		return nil, nil, err
	}
	env := append(slices.Clone(t.env), "GIT_WORK_TREE="+top, "GIT_INDEX_FILE="+index)
	list := &records{max: maxRefsOutput, fn: func(rec string) error {
		if len(rec) < 4 || rec[2] != ' ' {
			return errors.New("git status gave a bad record")
		}
		p := rec[3:]
		if strings.HasSuffix(p, "/") {
			repos = append(repos, strings.TrimSuffix(p, "/"))
			return nil
		}
		files = append(files, WorkFile{Path: p, Deleted: rec[1] == 'D' || rec[0] == 'D' && rec[1] == ' '})
		return nil
	}}
	args := append(slices.Clone(t.args), "--literal-pathspecs", "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=all", "--no-renames", "--")
	if sub != "" {
		args = append(args, sub)
	}
	if err := runGitStream(ctx, top, env, nil, list, args...); err != nil {
		return nil, nil, err
	}
	return files, repos, list.end()
}

// records is a writer that calls fn for each part of the output that ends
// with a NUL byte.
type records struct {
	fn   func(string) error
	max  int
	part []byte
	n    int
}

func (r *records) Write(p []byte) (int, error) {
	if r.n += len(p); r.n > r.max {
		return 0, errors.New("the output of git is too long")
	}
	n := len(p)
	for {
		i := bytes.IndexByte(p, 0)
		if i < 0 {
			r.part = append(r.part, p...)
			return n, nil
		}
		rec := string(append(r.part, p[:i]...))
		r.part = r.part[:0]
		if err := r.fn(rec); err != nil {
			return 0, err
		}
		p = p[i+1:]
	}
}

func (r *records) end() error {
	if len(r.part) > 0 {
		return errors.New("the output of git stopped in the middle of a record")
	}
	return nil
}

// readFile reads a regular file of at most max bytes.
func readFile(name string, max int64) ([]byte, error) {
	b, _, err := readFileTime(name, max)
	return b, err
}

// readFileTime is readFile, and returns the time of the last change too.
func readFileTime(name string, max int64) ([]byte, time.Time, error) {
	f, err := openNoBlock(name)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, time.Time{}, fmt.Errorf("%s is not a file", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(b)) > max {
		err = fmt.Errorf("%s has more than %d bytes", name, max)
	}
	return b, fi.ModTime(), err
}

// repoBool returns "true" or "false" for a boolean of the config file of a
// repository, or "".
func repoBool(file, key string) string {
	b, err := readFile(file, maxConfigFile)
	if err != nil {
		return ""
	}
	v := ""
	for _, e := range parseGitConfig(b) {
		if e.key == key {
			v = gitBool(e)
		}
	}
	return v
}

// UserExcludes returns the file with the ignore patterns of the user for all
// repositories (core.excludesFile), or "".
func UserExcludes(ctx context.Context) string {
	out, err := runGit(ctx, identTimeout, "", "config", "--includes", "--global", "--type=path", "--get", "core.excludesFile")
	f := strings.TrimRight(out, "\r\n")
	if err != nil || f == "" {
		dir := os.Getenv("XDG_CONFIG_HOME")
		if dir == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return ""
			}
			dir = filepath.Join(home, ".config")
		}
		f = filepath.Join(dir, "git", "ignore")
	}
	if !filepath.IsAbs(f) || !utf8.ValidString(f) || strings.ContainsAny(f, "\x00\r\n") {
		return ""
	}
	if fi, err := os.Stat(f); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return f
}

// Branch is a branch of a repository.
type Branch struct {
	// Commit is the commit of the branch, or "" for a branch that does not
	// exist.
	Commit string
	// CheckedOut is the folder of the work tree that has the branch, or "".
	CheckedOut string
}

// BranchOf returns the branch name of the repository that holds the folder
// repo.
func BranchOf(ctx context.Context, repo, name string) (Branch, error) {
	var b Branch
	if err := checkRemoteRepo(repo); err != nil {
		return b, err
	}
	if !ValidBranch(name) {
		return b, fmt.Errorf("invalid branch name %q", cut(name, 200))
	}
	ref := "refs/heads/" + name
	refs, err := forEachRef(ctx, repo, ref)
	if err != nil {
		return b, err
	}
	for _, r := range refs {
		// The pattern also matches the refs in a folder of this name.
		if r.Name == ref {
			b.Commit = r.Object
		}
	}
	wts, err := listWorktrees(ctx, repo)
	if err != nil {
		return b, err
	}
	for _, wt := range wts {
		if wt.branch == ref {
			b.CheckedOut = wt.path
		}
	}
	return b, nil
}

// SetBranch moves the branch name of the repository from the commit old to
// commit. An empty old makes the branch. It fails when another program
// changed the branch.
func SetBranch(ctx context.Context, repo, name, commit, old string) error {
	if !ValidBranch(name) || !ValidObjectID(commit) || old != "" && !ValidObjectID(old) {
		return errors.New("bad branch or object ID")
	}
	if old == "" {
		return updateRefs(ctx, repo, "create refs/heads/"+name+" "+commit+"\n")
	}
	return updateRefs(ctx, repo, "update refs/heads/"+name+" "+commit+" "+old+"\n")
}

// HeadOf returns the commit and the branch that the work tree with the
// folder repo has checked out. The branch is "" for a detached HEAD, and the
// commit is "" for a repository with no commit.
func HeadOf(ctx context.Context, repo string) (commit, branch string, err error) {
	if err := checkRemoteRepo(repo); err != nil {
		return "", "", err
	}
	var ge *gitError
	out, err := runGit(ctx, gitTimeout, repo, append(slices.Clone(safeGitArgs), "rev-parse", "--verify", "--quiet", "HEAD^{commit}")...)
	if err != nil && !(errors.As(err, &ge) && ge.code == 1) {
		return "", "", err
	}
	if id := strings.TrimSpace(out); ValidObjectID(id) {
		commit = id
	}
	out, err = runGit(ctx, gitTimeout, repo, append(slices.Clone(safeGitArgs), "symbolic-ref", "--quiet", "HEAD")...)
	if err != nil && !(errors.As(err, &ge) && ge.code == 1) {
		return "", "", err
	}
	branch, _ = strings.CutPrefix(strings.TrimSpace(out), "refs/heads/")
	return commit, branch, nil
}

// OpenRegular opens the file at name in root to read it. It does not wait for
// a FIFO, and it refuses all that is not a regular file. An agent can change
// the files of a workspace at any time.
func OpenRegular(root *os.Root, name string) (*os.File, error) {
	flag := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flag |= syscall.O_NONBLOCK
	}
	f, err := root.OpenFile(filepath.FromSlash(name), flag, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%q is not a regular file", name)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
