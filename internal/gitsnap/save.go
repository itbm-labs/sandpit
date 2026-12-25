package gitsnap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The default limits of a Save.
const (
	DefaultMaxFiles     = 200_000
	DefaultMaxBytes     = 2 << 30
	DefaultMaxFileBytes = 256 << 20
)

const (
	// maxPath is the longest path that a Save reads.
	maxPath = 4096
	// maxIndex is the largest index of the user that a Save copies.
	maxIndex = 256 << 20
	// maxExclude is the largest info/exclude file that a Save copies.
	maxExclude = 1 << 20
	// maxMessage is the longest commit message of the store.
	maxMessage = 64 << 20
	// maxIgnored is the largest number of ignored paths that a Save reads.
	// A folder that Git ignores is one path.
	maxIgnored = 500_000
	// changeTries is the number of times that a Save reads a file that
	// changes.
	changeTries = 3
	// keySlack is the age that the change time of a file needs, so that the
	// next Save can trust it. A younger file can change again in the same
	// step of the clock of the file system.
	keySlack = 2 * time.Second
)

// Reasons of a path that a copy does not have.
const (
	SkipRepository = "another Git repository"
	SkipGitName    = "a name that Git reads as .git"
	SkipLarge      = "a file that is too large"
	SkipUnreadable = "a file that the daemon cannot read"
	SkipSpecial    = "not a file, a folder or a symbolic link"
	SkipChanging   = "a file that changed during the copy"
	SkipName       = "a name that this computer does not allow"
	SkipLimit      = "no more space in the copy"
	SkipIgnored    = "Git ignores it"
)

// SaveOptions are the options of Save.
type SaveOptions struct {
	// MaxFiles, MaxBytes and MaxFileBytes are the limits. Zero means the
	// default.
	MaxFiles     int
	MaxBytes     int64
	MaxFileBytes int64
	// Exclude are relative slash paths of folders that the copy leaves out.
	Exclude []string
	// Include are relative slash paths that the copy has also when Git
	// ignores them. A path with no file is only in the description, so that
	// a restore deletes a file that comes later. The limits never stop a
	// Save because of these paths: the copy leaves out the files that do
	// not fit.
	Include []string
	// With is the name of a copy that the caller compares with the new copy
	// or restores after it, or "". The new copy also has the files at the
	// Include paths of that copy. It does not have the files that Git
	// ignored at the time of that copy, because a restore does not touch
	// them.
	With string
	// Progress gets the number of files and bytes that Save read until now.
	Progress func(files int, bytes int64)
}

// Skipped is a path that a copy does not have.
type Skipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	// Raw is the path when it is not UTF-8 text.
	Raw []byte `json:"raw,omitempty"`
}

// Snapshot is a copy of a workspace.
type Snapshot struct {
	// Commit is the ID of the commit in the store.
	Commit string `json:"-"`
	// Files and Bytes are the number and the size of the files.
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
	// Head and Branch are the commit and the branch that the user had
	// checked out, or "".
	Head   string `json:"head,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Skipped are the paths that the copy does not have.
	Skipped []Skipped `json:"skipped,omitempty"`
	// NoIndex tells that Save could not read the index of the user, so a
	// file that Git tracks and also ignores is not in the copy.
	NoIndex bool `json:"no_index,omitempty"`
	// Ignored are the files and the folders that Git ignored. A folder ends
	// with "/". IgnoredMore tells that there were too many for the list.
	Ignored     []rawPath `json:"ignored,omitempty"`
	IgnoredMore bool      `json:"ignored_more,omitempty"`
	// Included are the paths of SaveOptions.Include that Git ignored or
	// that had no file.
	Included []rawPath `json:"included,omitempty"`
	// IncludedMore tells that there were too many for the list.
	IncludedMore bool `json:"included_more,omitempty"`
	// Modes are the permission bits, or nil on Windows.
	Modes *fileModes `json:"modes,omitempty"`

	// keys are the states of the files that Save read. Only the Snapshot of
	// Save has them.
	keys map[string]fileKey
	// left, ignored and included are the data of Missing.
	left              map[string]string
	ignored, included pathSet
}

// fileKey is the state of a file for a check of a later change.
type fileKey struct {
	mode  fs.FileMode
	size  int64
	mtime int64
	ctime int64
	ino   uint64
}

// Save copies the files of the folder dir to the store under name. dir is a
// real path with no symbolic link.
func (s *Store) Save(ctx context.Context, name, dir string, o SaveOptions) (*Snapshot, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	o.MaxFiles = defaultLimit(o.MaxFiles, DefaultMaxFiles)
	o.MaxBytes = defaultLimit(o.MaxBytes, DefaultMaxBytes)
	o.MaxFileBytes = defaultLimit(o.MaxFileBytes, DefaultMaxFileBytes)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	start := time.Now()
	snap := &Snapshot{keys: map[string]fileKey{}}
	paths, err := s.list(ctx, dir, snap, o)
	if err != nil {
		return nil, err
	}
	paths, include, err := s.selectPaths(ctx, snap, paths, o)
	if err != nil {
		return nil, err
	}
	sv := &saver{s: s, ctx: ctx, o: o, snap: snap, dirs: dirCache{root: root, modes: map[string]fs.FileMode{}}, old: s.readCache(ctx)}
	defer sv.dirs.close()
	if err := sv.start(); err != nil {
		return nil, err
	}
	defer sv.stop()
	for _, p := range paths {
		if err := sv.add(p); err != nil {
			return nil, sv.fail(err)
		}
	}
	sv.extra = true
	for _, p := range include {
		if snap.Files >= o.MaxFiles {
			snap.skip(p, SkipLimit)
			continue
		}
		if err := sv.add(p); errors.Is(err, ErrTooLarge) {
			snap.skip(p, SkipLimit)
		} else if err != nil {
			return nil, sv.fail(err)
		}
	}
	snap.Modes = newModes(snap.keys, sv.dirs.modes)
	if err := sv.commit(refPrefix + name); err != nil {
		return nil, err
	}
	s.writeCache(snap, start)
	return snap, nil
}

func defaultLimit[T int | int64](v, def T) T {
	if v <= 0 {
		return def
	}
	return v
}

func (n *Snapshot) skip(p, reason string) {
	sk := Skipped{Path: p, Reason: reason}
	if !utf8.ValidString(p) {
		sk.Raw = []byte(p)
	}
	n.Skipped = append(n.Skipped, sk)
}

// selectPaths takes the paths that the copy o.With ignored out of paths,
// and returns the paths of o.Include that are not in paths. It writes both to
// the description of the new copy.
func (s *Store) selectPaths(ctx context.Context, snap *Snapshot, paths []string, o SaveOptions) (list, include []string, err error) {
	include = o.Include
	if o.With != "" {
		with, err := s.Load(ctx, o.With)
		if err != nil {
			return nil, nil, err
		}
		ignored, included := newPathSet(with.Ignored), newPathSet(with.Included)
		used := pathSet{}
		paths = slices.DeleteFunc(paths, func(p string) bool {
			p = strings.TrimSuffix(p, "/")
			if included[p] {
				return false
			}
			q := ignored.find(p)
			if q != "" {
				used[q] = true
			}
			return q != ""
		})
		for _, p := range with.Ignored {
			if used[strings.TrimSuffix(string(p), "/")] {
				snap.Ignored = append(snap.Ignored, p)
			}
		}
		slices.Sort(snap.Ignored)
		snap.Ignored = slices.Compact(snap.Ignored)
		include = slices.Clone(include)
		for _, p := range with.Included {
			include = append(include, string(p))
		}
	}
	var more bool
	snap.Ignored, more = capPaths(snap.Ignored)
	snap.IgnoredMore = snap.IgnoredMore || more
	have := make(pathSet, len(paths))
	for _, p := range paths {
		have[strings.TrimSuffix(p, "/")] = true
	}
	var add []rawPath
	for _, p := range include {
		if validPath(p) && len(p) <= maxPath && !have[p] && !excluded(p, o.Exclude) {
			have[p] = true
			add = append(add, rawPath(p))
		}
	}
	slices.Sort(add)
	snap.Included, snap.IncludedMore = capPaths(add)
	include = make([]string, len(snap.Included))
	for i, p := range snap.Included {
		include[i] = string(p)
	}
	return paths, include, nil
}

// list returns the relative slash paths of the files to copy, sorted. It
// writes the ignored paths to snap.
func (s *Store) list(ctx context.Context, dir string, snap *Snapshot, o SaveOptions) ([]string, error) {
	top, index := dir, ""
	exclude := []byte{}
	if info, err := workspace.Inspect(dir); err == nil && info.GitDir != "" && info.WorkTree != "" {
		top = info.WorkTree
		common := info.CommonDir
		if common == "" {
			common = info.GitDir
		}
		snap.Head, snap.Branch = readHead(info.GitDir, common)
		exclude, _ = readIn(common, "info/exclude", maxExclude)
		if data, err := readIn(info.GitDir, "index", maxIndex); err == nil {
			f, err := os.CreateTemp(s.dir, "index-")
			if err != nil {
				return nil, err
			}
			index = f.Name()
			defer os.Remove(index)
			_, err = f.Write(data)
			if cerr := f.Close(); err != nil || cerr != nil {
				return nil, errors.Join(err, cerr)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			snap.NoIndex = true
		}
	}
	if err := os.WriteFile(filepath.Join(s.dir, "info", "exclude"), exclude, 0o600); err != nil {
		return nil, err
	}
	ls := lister{s: s, dir: dir, top: top, index: index, excludes: workspace.UserExcludes(ctx), limit: o.MaxFiles}
	paths, err := ls.files(ctx, "--cached", "--others")
	if err != nil && index != "" && ctx.Err() == nil && !errors.Is(err, ErrTooLarge) {
		// The private repository cannot read this index, for example a split
		// index or the index of a repository with SHA-256.
		snap.NoIndex = true
		ls.index = ""
		paths, err = ls.files(ctx, "--cached", "--others")
	}
	if err != nil {
		return nil, err
	}
	ls.limit = maxIgnored
	ignored, err := ls.files(ctx, "--others", "--ignored", "--directory")
	if errors.Is(err, ErrTooLarge) {
		snap.IgnoredMore = true
	} else if err != nil {
		return nil, err
	}
	snap.Ignored = ignoredPaths(ignored)
	return paths, nil
}

// lister lists files of the workspace with "git ls-files".
type lister struct {
	s *Store
	// dir is the workspace, top is the top folder of its work tree, and
	// index is a copy of the index of the user, or "".
	dir, top, index string
	// excludes is the file with the ignore patterns of the user for all
	// repositories, or "".
	excludes string
	// limit is the largest number of paths.
	limit int
}

// files lists the files of the kinds args.
func (l *lister) files(ctx context.Context, args ...string) ([]string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	index := l.index
	if index == "" {
		index = filepath.Join(l.s.dir, "index-none")
	}
	// An empty value turns off the file $XDG_CONFIG_HOME/git/ignore.
	cmd := l.s.command(ctx, append([]string{"-c", "core.excludesFile=" + l.excludes, "ls-files", "-z", "--exclude-standard"}, args...)...)
	cmd.Dir = l.dir
	cmd.Env = append(cmd.Env, "GIT_WORK_TREE="+l.top, "GIT_INDEX_FILE="+index)
	stderr := capBuffer{limit: 4 << 10}
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	paths, rerr := readPaths(out, l.limit)
	if rerr != nil {
		cancel()
	}
	if err := cmd.Wait(); rerr == nil && err != nil {
		return nil, gitError(ctx, "ls-files", err, stderr.String())
	}
	if rerr != nil && !errors.Is(rerr, ErrTooLarge) {
		return nil, rerr
	}
	slices.Sort(paths)
	return slices.Compact(paths), rerr
}

// readPaths reads paths that end with a zero byte. With the error
// ErrTooLarge, it also returns the first limit paths.
func readPaths(r io.Reader, limit int) ([]string, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var out []string
	for {
		p, err := readField(br)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if len(out) >= limit {
			return out, fmt.Errorf("%w: it has more than %d files", ErrTooLarge, limit)
		}
		if p != "" {
			out = append(out, p)
		}
	}
}

// readField reads the text up to a zero byte. The error is io.EOF only at
// the end of the stream, before the first byte.
func readField(br *bufio.Reader) (string, error) {
	b, err := br.ReadSlice(0)
	switch {
	case err == nil:
		return string(b[:len(b)-1]), nil
	case errors.Is(err, io.EOF) && len(b) == 0:
		return "", io.EOF
	case errors.Is(err, io.EOF):
		return "", io.ErrUnexpectedEOF
	case errors.Is(err, bufio.ErrBufferFull):
		return "", errors.New("a path is too long")
	}
	return "", err
}

// readIn reads the regular file name of the folder dir, and follows no
// symbolic link in name.
func readIn(dir, name string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dc := dirCache{root: root}
	defer dc.close()
	r, err := dc.open(parentOf(name))
	if err != nil {
		return nil, err
	}
	f, fi, err := openRegular(r, path.Base(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi.Size() > limit {
		return nil, fmt.Errorf("%s is too large", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = fmt.Errorf("%s is too large", name)
	}
	return data, err
}

// openRegular opens the regular file name of r. It refuses a symbolic link.
func openRegular(r *os.Root, name string) (*os.File, fs.FileInfo, error) {
	fi, err := r.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, errNotRegular
	}
	f, err := r.OpenFile(name, os.O_RDONLY|openNoBlock, 0)
	if err != nil {
		return nil, nil, err
	}
	cur, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !cur.Mode().IsRegular() || !os.SameFile(fi, cur) {
		f.Close()
		return nil, nil, errNotRegular
	}
	return f, cur, nil
}

var errNotRegular = errors.New("not a regular file")

// readHead returns the commit and the branch of HEAD, for information. An
// agent can write these files, so the results have a checked form.
func readHead(gitDir, common string) (commit, branch string) {
	data, err := readIn(gitDir, "HEAD", 4<<10)
	if err != nil {
		return "", ""
	}
	line := strings.TrimSpace(string(data))
	ref, ok := strings.CutPrefix(line, "ref: ")
	if !ok {
		return checkedID(line), ""
	}
	name, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || !fs.ValidPath(name) || len(name) > 255 || strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return "", ""
	}
	for _, d := range []string{gitDir, common} {
		if data, err := readIn(d, ref, 256); err == nil {
			return checkedID(strings.TrimSpace(string(data))), name
		}
	}
	packed, err := readIn(common, "packed-refs", 16<<20)
	if err != nil {
		return "", name
	}
	for l := range strings.Lines(string(packed)) {
		if id, r, ok := strings.Cut(strings.TrimSpace(l), " "); ok && r == ref {
			return checkedID(id), name
		}
	}
	return "", name
}

func checkedID(id string) string {
	if (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0123456789abcdef") == "" {
		return id
	}
	return ""
}

// saver writes the files of one copy to "git fast-import".
type saver struct {
	s    *Store
	ctx  context.Context
	o    SaveOptions
	snap *Snapshot
	dirs dirCache
	// old are the files of the last copy, by path.
	old map[string]cached

	cmd    *exec.Cmd
	in     io.WriteCloser
	w      *bufio.Writer
	out    *bufio.Reader
	stderr capBuffer
	done   bool
	marks  int
	buf    []byte
	// extra tells that the path is one of SaveOptions.Include.
	extra bool
	// files are the "M" lines of the commit.
	files bytes.Buffer
}

func (sv *saver) start() error {
	sv.cmd = sv.s.command(sv.ctx, "fast-import", "--quiet", "--done", "--force", "--depth=0", "--date-format=raw")
	sv.stderr.limit = 4 << 10
	sv.cmd.Stderr = &sv.stderr
	var err error
	if sv.in, err = sv.cmd.StdinPipe(); err != nil {
		return err
	}
	out, err := sv.cmd.StdoutPipe()
	if err != nil {
		return err
	}
	sv.out = bufio.NewReaderSize(out, 4<<10)
	sv.w = bufio.NewWriterSize(sv.in, 256<<10)
	sv.buf = make([]byte, 256<<10)
	return sv.cmd.Start()
}

// stop ends a fast-import that did not get to its end. Its pack goes.
func (sv *saver) stop() {
	if sv.done {
		return
	}
	sv.done = true
	sv.in.Close()
	_ = sv.cmd.Wait()
	sv.s.clean()
}

// fail returns the error of the command when the command stopped, else err.
func (sv *saver) fail(err error) error {
	if sv.ctx.Err() != nil {
		return sv.ctx.Err()
	}
	if !errors.Is(err, errPipe) {
		return err
	}
	sv.done = true
	sv.in.Close()
	if werr := sv.cmd.Wait(); werr != nil {
		err = gitError(sv.ctx, "fast-import", werr, sv.stderr.String())
	}
	sv.s.clean()
	return err
}

// errPipe marks an error of the pipe to fast-import.
var errPipe = errors.New("git fast-import stopped")

func (sv *saver) printf(format string, args ...any) error {
	if _, err := fmt.Fprintf(sv.w, format, args...); err != nil {
		return fmt.Errorf("%w: %w", errPipe, err)
	}
	return nil
}

// add copies the file or the symbolic link at the path p.
func (sv *saver) add(p string) error {
	if err := sv.ctx.Err(); err != nil {
		return err
	}
	if q, ok := strings.CutSuffix(p, "/"); ok {
		// Git lists another repository as a folder.
		if !excluded(q, sv.o.Exclude) {
			sv.snap.skip(q, SkipRepository)
		}
		return nil
	}
	switch {
	case excluded(p, sv.o.Exclude):
		return nil
	case !validPath(p) || len(p) > maxPath:
		sv.snap.skip(p, SkipName)
		return nil
	case review.IsGitPath(p):
		sv.snap.skip(p, SkipGitName)
		return nil
	}
	r, err := sv.dirs.open(parentOf(p))
	if errors.Is(err, errNoDir) {
		return nil // The index can have a file that the workspace does not.
	}
	if err != nil {
		sv.snap.skip(p, SkipUnreadable)
		return nil
	}
	name := path.Base(p)
	fi, err := r.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		sv.snap.skip(p, SkipUnreadable)
		return nil
	case fi.IsDir():
		// The index has a submodule at p, or a file that is now a folder.
		if sv.extra {
			return nil
		}
		if _, err := r.Lstat(name + "/.git"); err == nil {
			sv.snap.skip(p, SkipRepository)
		}
		return nil
	case fi.Mode().IsRegular():
		return sv.file(r, p, name, fi)
	case fi.Mode()&fs.ModeSymlink != 0:
		return sv.link(r, p, name, fi)
	}
	sv.snap.skip(p, SkipSpecial)
	return nil
}

func (sv *saver) link(r *os.Root, p, name string, fi fs.FileInfo) error {
	target, err := r.Readlink(name)
	if err != nil {
		sv.snap.skip(p, SkipUnreadable)
		return nil
	}
	if path.Base(p) == ".gitmodules" {
		sv.snap.skip(p, SkipSpecial) // Git refuses it.
		return nil
	}
	target = filepath.ToSlash(target)
	sv.marks++
	if err := sv.printf("blob\nmark :%d\ndata %d\n%s\n", sv.marks, len(target), target); err != nil {
		return err
	}
	return sv.keep(p, "120000", fmt.Sprintf(":%d", sv.marks), int64(len(target)), fi)
}

func (sv *saver) file(r *os.Root, p, name string, fi fs.FileInfo) error {
	if fi.Size() > sv.o.MaxFileBytes {
		sv.snap.skip(p, SkipLarge)
		return nil
	}
	if key, strong := keyOf(fi); strong {
		if c, ok := sv.old[p]; ok && c.key == key {
			return sv.keep(p, fileMode(fi), c.id, fi.Size(), fi)
		}
	}
	for range changeTries {
		f, cur, err := openRegular(r, name)
		if err != nil {
			sv.snap.skip(p, SkipUnreadable)
			return nil
		}
		if sv.snap.Bytes+cur.Size() > sv.o.MaxBytes || cur.Size() > sv.o.MaxFileBytes {
			f.Close()
			if cur.Size() > sv.o.MaxFileBytes {
				sv.snap.skip(p, SkipLarge)
				return nil
			}
			return tooManyBytes(sv.o.MaxBytes)
		}
		same, err := sv.blob(f, cur)
		f.Close()
		if err != nil {
			return err
		}
		if same {
			return sv.keep(p, fileMode(cur), fmt.Sprintf(":%d", sv.marks), cur.Size(), cur)
		}
	}
	sv.snap.skip(p, SkipChanging)
	return nil
}

func tooManyBytes(limit int64) error {
	return fmt.Errorf("%w: its files have more than %d MiB", ErrTooLarge, limit>>20)
}

// blob writes the file f as a new blob. same is false when the file changed
// during the read. The blob then has other data and no use.
func (sv *saver) blob(f *os.File, fi fs.FileInfo) (same bool, err error) {
	sv.marks++
	if err := sv.printf("blob\nmark :%d\ndata %d\n", sv.marks, fi.Size()); err != nil {
		return false, err
	}
	left, same := fi.Size(), true
	for left > 0 {
		b := sv.buf[:min(left, int64(len(sv.buf)))]
		if same {
			n, rerr := io.ReadFull(f, b)
			if rerr != nil {
				same = false
				clear(b[n:])
			}
		}
		if _, err := sv.w.Write(b); err != nil {
			return false, fmt.Errorf("%w: %w", errPipe, err)
		}
		if err := sv.ctx.Err(); err != nil {
			return false, err
		}
		left -= int64(len(b))
	}
	if err := sv.printf("\n"); err != nil {
		return false, err
	}
	if same {
		cur, err := f.Stat()
		a, _ := keyOf(fi)
		same = err == nil
		if same {
			b, _ := keyOf(cur)
			same = a == b
		}
	}
	return same, nil
}

func fileMode(fi fs.FileInfo) string {
	if runtime.GOOS != "windows" && fi.Mode()&0o100 != 0 {
		return "100755"
	}
	return "100644"
}

// keep adds the file to the commit. ref is a mark or an object ID.
func (sv *saver) keep(p, mode, ref string, size int64, fi fs.FileInfo) error {
	if sv.snap.Bytes+size > sv.o.MaxBytes {
		return tooManyBytes(sv.o.MaxBytes)
	}
	sv.snap.Files++
	sv.snap.Bytes += size
	sv.snap.keys[p], _ = keyOf(fi)
	fmt.Fprintf(&sv.files, "M %s %s %s\n", mode, ref, quotePath(p))
	if sv.o.Progress != nil && sv.snap.Files%256 == 0 {
		sv.o.Progress(sv.snap.Files, sv.snap.Bytes)
	}
	return nil
}

// quotePath returns a path in the quoted form of fast-import.
func quotePath(p string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// commit writes the commit and ends fast-import.
func (sv *saver) commit(ref string) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(sv.snap)
	if err != nil {
		return err
	}
	msg := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(msg) > maxMessage {
		return fmt.Errorf("%w: the copy cannot have %d of its paths", ErrTooLarge, len(sv.snap.Skipped))
	}
	err = func() error {
		sv.marks++
		if err := sv.printf("commit %s\nmark :%d\ncommitter Sandpit <> %d +0000\ndata %d\n%s\n",
			ref, sv.marks, time.Now().Unix(), len(msg), msg); err != nil {
			return err
		}
		if _, err := sv.files.WriteTo(sv.w); err != nil {
			return fmt.Errorf("%w: %w", errPipe, err)
		}
		if err := sv.printf("\nget-mark :%d\ndone\n", sv.marks); err != nil {
			return err
		}
		if err := sv.w.Flush(); err != nil {
			return fmt.Errorf("%w: %w", errPipe, err)
		}
		return nil
	}()
	if err != nil {
		return sv.fail(err)
	}
	line, rerr := sv.out.ReadString('\n')
	sv.done = true
	sv.in.Close()
	if err := sv.cmd.Wait(); err != nil {
		sv.s.clean()
		return gitError(sv.ctx, "fast-import", err, sv.stderr.String())
	}
	id := strings.TrimSpace(line)
	if rerr != nil || !validObjectID(id) {
		return errors.New("git fast-import gave no commit")
	}
	sv.snap.Commit = id
	return nil
}

// excluded tells if p is one of the folders list, or in one of them.
func excluded(p string, list []string) bool {
	for _, d := range list {
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// validPath tells if p is a relative slash path with no empty name and no
// "." or ".." name. Unlike fs.ValidPath, it accepts names that are not
// UTF-8 text.
func validPath(p string) bool {
	if strings.IndexByte(p, 0) >= 0 || runtime.GOOS == "windows" && strings.ContainsAny(p, `\:`) {
		return false
	}
	for el := range strings.SplitSeq(p, "/") {
		if el == "" || el == "." || el == ".." {
			return false
		}
	}
	return true
}

func parentOf(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

// errNoDir tells that a folder of a path is not there, or is not a real
// folder.
var errNoDir = errors.New("a folder of the path is not a folder")

// dirCache opens folders of the workspace, one name at a time. Each name
// must be a real folder and not a symbolic link. It keeps the last folder
// open, because the paths come in order.
type dirCache struct {
	root *os.Root
	path string
	r    *os.Root
	// modes gets the mode of each folder that open opened, when it is not
	// nil.
	modes map[string]fs.FileMode
}

func (dc *dirCache) open(dir string) (*os.Root, error) {
	if dir == "" {
		return dc.root, nil
	}
	if dc.r != nil && dc.path == dir {
		return dc.r, nil
	}
	dc.close()
	cur, n := dc.root, 0
	for el := range strings.SplitSeq(dir, "/") {
		next, mode, err := openDir(cur, el)
		if cur != dc.root {
			cur.Close()
		}
		if err != nil {
			return nil, err
		}
		cur = next
		if n += len(el); dc.modes != nil {
			dc.modes[dir[:n]] = mode
		}
		n++
	}
	dc.path, dc.r = dir, cur
	return cur, nil
}

func (dc *dirCache) close() {
	if dc.r != nil {
		dc.r.Close()
		dc.r, dc.path = nil, ""
	}
}

// openDir opens the folder name of r, and returns its mode too. The error is
// errNoDir when name is not a real folder, or changes while openDir opens it.
func openDir(r *os.Root, name string) (*os.Root, fs.FileMode, error) {
	fi, err := r.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, errNoDir
	}
	if err != nil {
		return nil, 0, err
	}
	if !fi.IsDir() {
		return nil, 0, errNoDir
	}
	sub, err := r.OpenRoot(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, errNoDir
	}
	if err != nil {
		return nil, 0, err
	}
	cur, err := sub.Stat(".")
	if err != nil {
		sub.Close()
		return nil, 0, err
	}
	if !os.SameFile(fi, cur) {
		sub.Close()
		return nil, 0, errNoDir
	}
	return sub, cur.Mode(), nil
}
