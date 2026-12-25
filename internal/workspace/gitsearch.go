package workspace

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// Limits of the search for Git directories. A sandbox can write the
// folders that the guard searches, so each walk has a bound.
const (
	// maxSearchDirs limits the folders of one walk of the roots.
	maxSearchDirs = 50000
	// maxSearchEntries limits the folder entries that one walk reads.
	maxSearchEntries = 500000
	// maxGitDirs limits the Git directories of one guard.
	maxGitDirs = 256
	// maxModulesDepth limits the folder depth under modules/: a
	// submodule name can have slashes.
	maxModulesDepth = 8
	// maxSubEntries limits the entries that the guard reads in one
	// modules/ or worktrees/ folder.
	maxSubEntries = 1024
)

// errOutside is the error for a Git directory that the guard does not
// open because it is not in a root.
var errOutside = errors.New("the folder is not in a folder that the sandbox can write")

// searchRoot is a folder that the sandbox can write, opened once.
type searchRoot struct {
	path string
	root *os.Root
}

// openRoots opens the roots that exist. Each path must be clean and
// absolute.
func openRoots(paths []string) []searchRoot {
	var out []searchRoot
	for _, p := range paths {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		p = filepath.Clean(p)
		if slices.ContainsFunc(out, func(r searchRoot) bool { return r.path == p }) {
			continue
		}
		r, err := os.OpenRoot(p)
		if err != nil {
			continue
		}
		out = append(out, searchRoot{path: p, root: r})
	}
	return out
}

func closeRoots(rs []searchRoot) {
	for _, r := range rs {
		r.root.Close()
	}
}

// relIn returns p relative to base when p is base or a path in base. Both
// paths are clean and absolute.
func relIn(base, p string) (string, bool) {
	if p == base {
		return ".", true
	}
	rel, err := filepath.Rel(base, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func inRoots(rs []searchRoot, p string) bool {
	for _, r := range rs {
		if _, ok := relIn(r.path, p); ok {
			return true
		}
	}
	return false
}

// openGitDir opens the Git directory real. When real is in a root, it
// opens it through the root, so that a symbolic link that the sandbox
// puts in the path cannot lead out of the root. With inside, a folder that
// is not in a root is refused.
func openGitDir(rs []searchRoot, real string, inside bool) (*os.Root, error) {
	for _, r := range rs {
		if rel, ok := relIn(r.path, real); ok {
			return r.root.OpenRoot(rel)
		}
	}
	if inside {
		return nil, errOutside
	}
	return os.OpenRoot(real)
}

// OpenGitDir opens a Git directory for a check or a restore. When dir is
// in one of roots (the folders that a sandbox can write), it opens dir
// through that root, so that a symbolic link in the path cannot lead out
// of the root. Else it opens dir as it is. The caller closes the root.
func OpenGitDir(dir string, roots []string) (*os.Root, error) {
	rs := openRoots(roots)
	defer closeRoots(rs)
	return openGitDir(rs, filepath.Clean(dir), false)
}

// FindGitDirs returns the Git directories in roots that are not in known:
// each ".git" folder (also ".GIT" and so on, when the file system reads it as
// ".git"), the target of each ".git" file or link, each bare repository, and
// the submodule (modules/) and linked worktree (worktrees/) Git directories
// under these and under known. Each path is a real path in a root. skip are
// folders that the walk leaves out. The walk has a bound; complete is false
// when it stopped at the bound.
func FindGitDirs(known, roots, skip []string) (dirs []string, complete bool) {
	rs := openRoots(roots)
	defer closeRoots(rs)
	return findGitDirs(newWalker(rs, cleanPaths(skip)), known)
}

// findGitDirs is FindGitDirs with the walker w.
func findGitDirs(w *walker, known []string) (dirs []string, complete bool) {
	rs := w.roots
	have := map[string]bool{}
	for _, d := range known {
		if real, err := realpath.Eval(d); err == nil {
			have[real] = true
		}
		have[filepath.Clean(d)] = true
	}
	cands := w.walk()
	queue := slices.Clone(known)
	add := func(p string) {
		real, ok := resolveIn(rs, p)
		if !ok || have[real] || len(have) >= maxGitDirs {
			return
		}
		have[real] = true
		dirs = append(dirs, real)
		queue = append(queue, real)
	}
	for _, c := range cands {
		add(c)
	}
	for i := 0; i < len(queue); i++ {
		real, err := realpath.Eval(queue[i])
		if err != nil {
			continue
		}
		root, err := openGitDir(rs, real, false)
		if err != nil {
			continue
		}
		for _, f := range subGitDirs(root, real) {
			add(f.path)
		}
		root.Close()
	}
	return dirs, w.complete && len(have) < maxGitDirs
}

// resolveIn resolves p to a real path in a root.
func resolveIn(rs []searchRoot, p string) (string, bool) {
	real, err := realpath.Eval(p)
	if err != nil || !inRoots(rs, real) {
		return "", false
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return "", false
	}
	return real, true
}

func cleanPaths(in []string) []string {
	var out []string
	for _, p := range in {
		if p != "" && filepath.IsAbs(p) {
			out = append(out, filepath.Clean(p))
		}
	}
	return out
}

// foundDir is a Git directory that a search found.
type foundDir struct {
	path string
	// submodule is set for a Git directory under modules/.
	submodule bool
}

// subGitDirs returns the Git directories under modules/ (at any depth,
// because a submodule name can have slashes) and worktrees/ of the Git
// directory root, whose path is base. It never follows a symbolic link.
func subGitDirs(root *os.Root, base string) []foundDir {
	var out []foundDir
	var modules func(rel string, depth int)
	modules = func(rel string, depth int) {
		if depth > maxModulesDepth {
			return
		}
		for _, e := range readDirIn(root, rel, maxSubEntries) {
			if !e.IsDir() {
				continue
			}
			child := path.Join(rel, e.Name())
			if hasHead(root, child) {
				out = append(out, foundDir{path: filepath.Join(base, filepath.FromSlash(child)), submodule: true})
				continue
			}
			modules(child, depth+1)
		}
	}
	modules("modules", 1)
	for _, e := range readDirIn(root, "worktrees", maxSubEntries) {
		if e.IsDir() && hasHead(root, path.Join("worktrees", e.Name())) {
			out = append(out, foundDir{path: filepath.Join(base, "worktrees", e.Name())})
		}
	}
	return out
}

// readDirIn reads at most n entries of a folder in root.
func readDirIn(root *os.Root, rel string, n int) []fs.DirEntry {
	f, err := root.Open(rel)
	if err != nil {
		return nil
	}
	defer f.Close()
	ents, _ := f.ReadDir(n)
	return ents
}

// lstatIn is the Lstat of the search. Tests on a file system that keeps the
// letter case change it.
var lstatIn = func(root *os.Root, rel string) (fs.FileInfo, error) { return root.Lstat(rel) }

// gitEntry returns the entry of the folder rel that a program gets for name.
// ents are the entries of the folder. The file systems of macOS and Windows,
// and some folders on Linux, ignore the letter case, so Git opens ".GIT" for
// ".git". When no entry has the exact name and one can be the same name,
// gitEntry asks the file system. actual is the name of the entry on disk.
func gitEntry(root *os.Root, rel string, ents []fs.DirEntry, name string) (e fs.DirEntry, actual string) {
	var like []fs.DirEntry
	for _, e := range ents {
		n := e.Name()
		if n == name {
			return e, n
		}
		// A file system can also leave out or fold other characters.
		if strings.EqualFold(n, name) || strings.IndexFunc(n, func(r rune) bool { return r >= 0x80 }) >= 0 {
			like = append(like, e)
		}
	}
	if len(like) == 0 {
		return nil, ""
	}
	fi, err := lstatIn(root, path.Join(rel, name))
	if err != nil {
		return nil, ""
	}
	actual = name
	for _, e := range like {
		if li, err := root.Lstat(path.Join(rel, e.Name())); err == nil && os.SameFile(li, fi) {
			actual = e.Name()
		}
	}
	return fs.FileInfoToDirEntry(fi), actual
}

// hasHead tells if the folder rel in root has a HEAD file, as each Git
// directory has.
func hasHead(root *os.Root, rel string) bool {
	fi, err := lstatIn(root, path.Join(rel, "HEAD"))
	return err == nil && fi.Mode().IsRegular()
}

// walker walks the roots for Git directories.
type walker struct {
	roots []searchRoot
	skip  []string
	// maxDirs and maxEntries are the bounds, and an end of done stops the walk
	// too. done can be nil.
	maxDirs    int
	maxEntries int
	done       <-chan struct{}

	dirs     int
	entries  int
	complete bool
}

// newWalker returns a walker with the bounds of the guard.
func newWalker(roots []searchRoot, skip []string) *walker {
	return &walker{roots: roots, skip: skip, maxDirs: maxSearchDirs, maxEntries: maxSearchEntries}
}

// walk returns the candidate Git directories in the roots, as absolute
// paths. It never follows a symbolic link to a folder, and it opens each
// folder through its root.
func (w *walker) walk() []string {
	w.complete = true
	var out []string
	for _, r := range w.roots {
		out = append(out, w.walkRoot(r)...)
		if !w.complete {
			break
		}
	}
	return out
}

func (w *walker) walkRoot(r searchRoot) []string {
	var out []string
	stack := []string{"."}
	for len(stack) > 0 {
		rel := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		select {
		case <-w.done:
			w.complete = false
			return out
		default:
		}
		if w.dirs >= w.maxDirs || w.entries >= w.maxEntries {
			w.complete = false
			return out
		}
		w.dirs++
		left := w.maxEntries - w.entries
		ents := readDirIn(r.root, rel, left+1)
		if len(ents) > left {
			w.complete = false
			return out
		}
		w.entries += len(ents)
		abs := filepath.Join(r.path, filepath.FromSlash(rel))
		if isBare(r.root, rel, ents) {
			// A bare repository, or the main Git directory of a
			// worktree: its submodules and worktrees come from
			// subGitDirs.
			out = append(out, abs)
			continue
		}
		dotGit, dotGitName := gitEntry(r.root, rel, ents, ".git")
		if dotGit != nil {
			if p, ok := dotGitTarget(r.root, path.Join(rel, dotGitName), abs, dotGit); ok {
				out = append(out, p)
			}
		}
		for _, e := range ents {
			if !e.IsDir() || dotGit != nil && e.Name() == dotGitName {
				continue
			}
			child := path.Join(rel, e.Name())
			if w.skipped(filepath.Join(r.path, filepath.FromSlash(child))) {
				continue
			}
			stack = append(stack, child)
		}
	}
	return out
}

func (w *walker) skipped(p string) bool {
	for _, s := range w.skip {
		if _, ok := relIn(s, p); ok {
			return true
		}
	}
	return false
}

// isBare tells if the folder rel with the entries ents has HEAD, objects/ and
// refs/.
func isBare(root *os.Root, rel string, ents []fs.DirEntry) bool {
	head, _ := gitEntry(root, rel, ents, "HEAD")
	if head == nil || !head.Type().IsRegular() {
		return false
	}
	for _, name := range []string{"objects", "refs"} {
		if e, _ := gitEntry(root, rel, ents, name); e == nil || !e.IsDir() {
			return false
		}
	}
	return true
}

// dotGitTarget returns the Git directory that a ".git" entry names: the
// folder itself, the target of a link, or the "gitdir:" path of a file.
// dir is the absolute path of the folder that holds the entry.
func dotGitTarget(root *os.Root, rel, dir string, e fs.DirEntry) (string, bool) {
	switch {
	case e.IsDir():
		if hasHead(root, rel) {
			return filepath.Join(dir, ".git"), true
		}
	case realpath.MayLink(e.Type()):
		target, err := root.Readlink(rel)
		if err != nil || target == "" {
			return "", false
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		return filepath.Clean(target), true
	case e.Type().IsRegular():
		f, err := root.Open(rel)
		if err != nil {
			return "", false
		}
		defer f.Close()
		line, err := bufio.NewReader(io.LimitReader(f, maxGitFile)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", false
		}
		p, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "gitdir: ")
		if !ok || p == "" || strings.IndexByte(p, 0) >= 0 {
			return "", false
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		return filepath.Clean(p), true
	}
	return "", false
}
