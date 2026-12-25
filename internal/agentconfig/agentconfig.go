// Package agentconfig copies the configuration of the user for an agent, for
// example the instructions and the skills, from the home folder of the host
// to a folder that a sandbox can read (agents.UserConfig).
//
// The copy is new at each start of a sandbox. A sandbox never sees the folder
// of the user itself: it sees the copy through a read-only mount, and the
// instruction file as a section of its own instruction file
// (guestproto.AgentConfig).
//
// The copy has only the files of the fixed list:
//
//   - A link that leads to another folder is common in these places: tools
//     for dotfiles and for skills make them. Stage follows a link to a file
//     or a folder of the list, and a link directly in a folder of the list,
//     and tells it in a note. It does not follow a link to private data
//     (workspace.CheckSensitive) or to a file of another type.
//   - A deeper link that leaves its skill or its folder is not followed, and
//     a note names it.
//   - A folder with no file SKILL.md is not a skill, and stays out.
//   - A file whose name is the usual name of a login or a key stays out.
//   - The limits below keep the copy small.
//
// An error with one item keeps that item out and gives a note. It does not
// stop the start of a sandbox.
package agentconfig

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The limits of one copy.
const (
	// maxFile is the largest file of a skill or a folder.
	maxFile = 16 << 20
	// maxBytes and maxFiles limit all files of the copy.
	maxBytes = 128 << 20
	maxFiles = 10000
	// maxPaths is the number of bytes of the paths of all items. The limit of
	// the guest agent also counts the folders.
	maxPaths = guestproto.MaxAgentConfigPaths - 16<<10
	// maxDepth is the depth of the folders in one item.
	maxDepth = 24
	// maxNamed is the number of names in one note.
	maxNamed = 5
	// skillDepth is the depth of the search for SKILL.md: some agents also
	// read the skills in a group folder. skillEntries limits the search.
	skillDepth   = 3
	skillEntries = 2000
)

// Found is the configuration that a user has for an agent.
type Found struct {
	// Instructions is the instruction file relative to the home folder, or
	// "".
	Instructions string
	// Folders are the folders with one item or more.
	Folders []FoundFolder
}

// FoundFolder is one folder of Found.
type FoundFolder struct {
	Path string
	// Items is the number of skills or files.
	Items int
}

// Empty tells that the user has no configuration for the agent.
func (f Found) Empty() bool { return f.Instructions == "" && len(f.Folders) == 0 }

// Text returns the configuration for a message, for example "~/.claude/CLAUDE.md,
// 3 items in ~/.claude/skills".
func (f Found) Text() string {
	var out []string
	if f.Instructions != "" {
		out = append(out, "~/"+f.Instructions)
	}
	for _, d := range f.Folders {
		items := "items"
		if d.Items == 1 {
			items = "item"
		}
		out = append(out, fmt.Sprintf("%d %s in ~/%s", d.Items, items, d.Path))
	}
	return strings.Join(out, ", ")
}

// Look tells which configuration the user has for an agent, and copies
// nothing. home is the home folder of the user.
func Look(home string, uc *agents.UserConfig) Found {
	var f Found
	if uc == nil {
		return f
	}
	for _, rel := range uc.Instructions {
		if fi, err := os.Stat(join(home, rel)); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			f.Instructions = rel
			break
		}
	}
	for _, d := range uc.Folders {
		if n := len(entries(join(home, d.Path), d)); n > 0 {
			f.Folders = append(f.Folders, FoundFolder{Path: d.Path, Items: n})
		}
	}
	return f
}

// Result is what Stage copied.
type Result struct {
	// Text is the text of the instruction file, or "".
	Text string
	// Links are the files and folders that the sandbox needs a link to,
	// relative to the home folder and to the folder of the copy: the items
	// of the folders, or the entries of a skill (UserFolder.NoDirLinks).
	Links []string
	// Notes are texts for the user: the links that Stage followed, and the
	// files that it left out.
	Notes []string
}

// Stage makes the folder dst with a copy of the configuration of the user for
// an agent. home is the home folder of the user. dst must not exist.
func Stage(home string, uc *agents.UserConfig, dst string) (Result, error) {
	s := &stage{home: home, dst: dst, realHome: home}
	if r, err := filepath.EvalSymlinks(home); err == nil {
		s.realHome = r
	}
	if err := makeDir(dst); err != nil {
		return Result{}, err
	}
	if uc != nil {
		s.instructions(uc.Instructions)
		for _, d := range uc.Folders {
			if err := s.folder(d); err != nil {
				return Result{}, err
			}
		}
	}
	return Result{Text: s.text, Links: s.links, Notes: s.notes()}, nil
}

// stage is one run of Stage.
type stage struct {
	home, realHome, dst string

	text  string
	links []string
	paths int
	bytes int64
	files int

	// The names for the notes.
	follows []string
	left    []string
	refused []string
	secrets []string
	large   []string
}

// Errors of an item. Each one has its own note.
var (
	errLeaves  = errors.New("a link that leaves its folder")
	errPrivate = errors.New("a link to private data")
	errOther   = errors.New("a link to a file of another type")
	errSecret  = errors.New("a name of a login or a key")
	errLarge   = errors.New("larger than the limit")
)

func join(home, rel string) string { return filepath.Join(home, filepath.FromSlash(rel)) }

// instructions reads the first instruction file that exists.
func (s *stage) instructions(list []string) {
	for _, rel := range list {
		file := join(s.home, rel)
		fi, err := os.Stat(file)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
			continue
		}
		if err := s.checkLink(rel, file, s.dirOf(rel)); err != nil {
			s.note(rel, err)
			return
		}
		b, err := readFile(file, guestproto.MaxAgentConfigText)
		if err != nil {
			s.note(rel, err)
			return
		}
		text := strings.TrimPrefix(string(b), "\ufeff")
		if err := guestproto.CheckAgentConfigText(text); err != nil {
			s.note(rel, err)
			return
		}
		s.text = text
		return
	}
}

// checkLink looks at the item rel of the home folder at the path p. dir is
// the real folder where the item belongs. When a link leads to another
// folder, checkLink keeps the name for the note. It refuses a link to private
// data.
func (s *stage) checkLink(rel, p, dir string) error {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(dir, real); err == nil && (rel == "." || filepath.IsLocal(rel)) {
		return nil
	}
	if workspace.CheckSensitive(real, []string{s.home}) != nil {
		return errPrivate
	}
	s.follows = append(s.follows, "~/"+rel+" -> "+s.short(real))
	return nil
}

// dirOf returns the folder of rel in the real home folder. It is not a real
// path when a folder of rel is a link, so checkLink tells about that link.
func (s *stage) dirOf(rel string) string { return filepath.Dir(join(s.realHome, rel)) }

// short returns a path for a note, with "~" for the home folder.
func (s *stage) short(p string) string {
	if rel, err := filepath.Rel(s.realHome, p); err == nil && filepath.IsLocal(rel) {
		return "~/" + filepath.ToSlash(rel)
	}
	return p
}

// entry is one item of a folder of the list.
type entry struct {
	name string
	// dir tells that the item, or the target of its link, is a folder.
	dir bool
	// link tells that the item is a link.
	link bool
}

// entries returns the items of the folder at p that Stage looks at, sorted.
func entries(p string, d agents.UserFolder) []entry {
	list, err := os.ReadDir(p)
	if err != nil {
		return nil
	}
	var out []entry
	for _, de := range list {
		name := de.Name()
		// Codex keeps its own skills in .system.
		if strings.HasPrefix(name, ".") || guestproto.CheckAgentConfigPath(path.Join(d.Path, name)) != nil {
			continue
		}
		fi, err := os.Stat(filepath.Join(p, name))
		if err != nil {
			continue
		}
		e := entry{name: name, dir: fi.IsDir(), link: de.Type()&fs.ModeSymlink != 0}
		switch {
		case d.Skills && e.dir && hasSkill(filepath.Join(p, name)):
		case !d.Skills && e.dir:
		case !d.Skills && fi.Mode().IsRegular() && hasExt(name, d.Ext):
		default:
			continue
		}
		out = append(out, e)
	}
	return out
}

// hasSkill tells if the folder p is a skill, or a group of skills.
func hasSkill(p string) bool {
	left := skillEntries
	var look func(p string, depth int) bool
	look = func(p string, depth int) bool {
		if fi, err := os.Stat(filepath.Join(p, "SKILL.md")); err == nil && fi.Mode().IsRegular() {
			return true
		}
		if depth == skillDepth {
			return false
		}
		f, err := os.Open(p)
		if err != nil {
			return false
		}
		list, _ := f.ReadDir(max(left, 1))
		f.Close()
		left -= len(list)
		for _, de := range list {
			// The type of a link is not a folder: the search follows none.
			if left > 0 && de.IsDir() && !skipName(de.Name()) && look(filepath.Join(p, de.Name()), depth+1) {
				return true
			}
		}
		return false
	}
	return look(p, 1)
}

func hasExt(name string, ext []string) bool {
	return slices.Contains(ext, strings.ToLower(path.Ext(name)))
}

// folder copies the items of a folder of the list. Only an error with the
// copy itself, for example a full disk, stops it.
func (s *stage) folder(d agents.UserFolder) error {
	src := join(s.home, d.Path)
	fi, err := os.Stat(src)
	if err != nil || !fi.IsDir() {
		return nil
	}
	real, err := filepath.EvalSymlinks(src)
	if err == nil {
		err = s.checkLink(d.Path, src, s.dirOf(d.Path))
	}
	if err != nil {
		s.note(d.Path, err)
		return nil
	}
	for _, e := range entries(src, d) {
		rel := path.Join(d.Path, e.name)
		files, bytes := s.files, s.bytes
		err := s.item(d, e, rel, real)
		if err != nil {
			var we *writeError
			if errors.As(err, &we) {
				return err
			}
			s.note(rel, err)
			// No half item: an agent must not work with a part of a skill.
			if err := os.RemoveAll(join(s.dst, rel)); err != nil {
				return err
			}
			s.files, s.bytes = files, bytes
			continue
		}
		// A folder of commands with no command makes no folder.
		if _, err := os.Lstat(join(s.dst, rel)); err != nil {
			continue
		}
		links := []string{rel}
		if d.NoDirLinks {
			links = nil
			list, err := os.ReadDir(join(s.dst, rel))
			if err != nil {
				return err
			}
			for _, de := range list {
				links = append(links, path.Join(rel, de.Name()))
			}
		}
		if !s.addLinks(links) {
			s.note(rel, errLarge)
			if err := os.RemoveAll(join(s.dst, rel)); err != nil {
				return err
			}
			s.files, s.bytes = files, bytes
		}
	}
	return nil
}

// addLinks adds the links of an item. It returns false when the guest agent
// does not take so many.
func (s *stage) addLinks(links []string) bool {
	n := 0
	for _, l := range links {
		n += len(l)
	}
	if len(s.links)+len(links) > guestproto.MaxAgentConfigLinks || s.paths+n > maxPaths {
		return false
	}
	s.links = append(s.links, links...)
	s.paths += n
	return true
}

// item copies one item. dir is the real path of its folder.
func (s *stage) item(d agents.UserFolder, e entry, rel, dir string) error {
	src := join(s.home, rel)
	if e.link {
		if !e.dir {
			if real, err := filepath.EvalSymlinks(src); err != nil || !hasExt(real, d.Ext) {
				return errOther
			}
		}
		if err := s.checkLink(rel, src, dir); err != nil {
			return err
		}
	}
	real, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	dst := join(s.dst, rel)
	if !e.dir {
		root, err := os.OpenRoot(filepath.Dir(real))
		if err != nil {
			return err
		}
		defer root.Close()
		return s.copyFile(root, filepath.Base(real), dst)
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		return err
	}
	defer root.Close()
	return s.copyDir(root, ".", rel, dst, d, 0)
}

// copyDir copies the folder dir of root to dst. rel is its path for a note.
func (s *stage) copyDir(root *os.Root, dir, rel, dst string, d agents.UserFolder, depth int) error {
	if depth > maxDepth {
		return errLarge
	}
	f, err := root.Open(dir)
	if err != nil {
		return err
	}
	list, err := f.ReadDir(maxFiles + 1)
	f.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(list) > maxFiles {
		return errLarge
	}
	slices.SortFunc(list, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, de := range list {
		name := de.Name()
		sub, subRel := filepath.Join(dir, name), path.Join(rel, name)
		if skipName(name) || guestproto.CheckAgentConfigPath(name) != nil {
			continue
		}
		if secretName(name) {
			s.note(subRel, errSecret)
			continue
		}
		// Stat follows a link, but not out of root.
		fi, err := root.Stat(sub)
		if err != nil {
			if de.Type()&fs.ModeSymlink != 0 {
				s.note(subRel, errLeaves)
			}
			continue
		}
		switch {
		case fi.IsDir():
			if de.Type()&fs.ModeSymlink != 0 {
				// A link to a folder of the same skill can make a loop.
				s.note(subRel, errors.New("a link to a folder"))
				continue
			}
			if err := s.copyDir(root, sub, subRel, filepath.Join(dst, name), d, depth+1); err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			if !d.Skills && !hasExt(name, d.Ext) {
				continue
			}
			if err := s.copyFile(root, sub, filepath.Join(dst, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyFile copies the regular file name of root to the new file dst.
func (s *stage) copyFile(root *os.Root, name, dst string) error {
	f, err := root.OpenFile(name, os.O_RDONLY|openNoBlock, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	switch {
	case !fi.Mode().IsRegular():
		return errors.New("not a file")
	case fi.Size() > maxFile, s.files >= maxFiles, s.bytes+fi.Size() > maxBytes:
		return errLarge
	}
	perm := fs.FileMode(0o644)
	if fi.Mode()&0o111 != 0 {
		perm = 0o755
	}
	if err := s.mkdir(filepath.Dir(dst)); err != nil {
		return &writeError{err}
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return &writeError{err}
	}
	// The file can grow during the copy.
	n, err := io.Copy(&copyWriter{out}, io.LimitReader(f, fi.Size()))
	if cerr := out.Close(); err == nil && cerr != nil {
		err = &writeError{cerr}
	}
	s.files++
	s.bytes += n
	if err != nil {
		return err
	}
	// The umask of the daemon must not hide the file from the agent.
	if err := os.Chmod(dst, perm); err != nil {
		return &writeError{err}
	}
	return nil
}

// mkdir makes the folder p of the copy and the folders above it. A folder with
// no file does not come in the copy.
func (s *stage) mkdir(p string) error {
	if p == s.dst {
		return nil
	}
	if _, err := os.Lstat(p); err == nil {
		return nil
	}
	if err := s.mkdir(filepath.Dir(p)); err != nil {
		return err
	}
	return makeDir(p)
}

// makeDir makes a folder that the agent can read, with each umask.
func makeDir(p string) error {
	if err := os.Mkdir(p, 0o755); err != nil {
		return err
	}
	return os.Chmod(p, 0o755)
}

// writeError is an error with the copy, and not with a file of the user.
type writeError struct{ err error }

func (e *writeError) Error() string { return e.err.Error() }
func (e *writeError) Unwrap() error { return e.err }

// copyWriter marks the write errors of io.Copy.
type copyWriter struct{ w io.Writer }

func (c *copyWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if err != nil {
		err = &writeError{err}
	}
	return n, err
}

// readFile reads the regular file at p, with at most limit bytes.
func readFile(p string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|openNoBlock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, errors.New("not a file")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errLarge
	}
	return b, nil
}

// skipName tells if a file or a folder of a skill is of no use for the agent.
// It stays out with no note.
func skipName(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", ".DS_Store", "__pycache__", "Thumbs.db":
		return true
	}
	return false
}

// secretNames are the usual names of files with logins and keys, in small
// letters.
var secretNames = []string{
	".netrc", "_netrc", ".npmrc", ".pypirc", ".git-credentials", ".htpasswd", ".pgpass", ".vault-token",
	"credentials", "credentials.json", ".credentials.json", "credentials.toml", "credentials.yaml", "credentials.yml",
	"auth.json", "oauth_creds.json", "service-account.json", "token.json", "secrets.json", "secrets.yaml", "secrets.yml", "secrets.toml",
	"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519",
}

// secretName tells if a file name is the usual name of a file with a login or
// a key.
func secretName(name string) bool {
	low := strings.ToLower(name)
	if slices.Contains(secretNames, low) {
		return true
	}
	if low == ".env" || strings.HasPrefix(low, ".env.") {
		// The examples have no values.
		return !slices.Contains([]string{".example", ".sample", ".template", ".dist"}, path.Ext(low))
	}
	return slices.Contains([]string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx", ".ppk"}, path.Ext(low))
}

// note keeps the name of an item that stays out.
func (s *stage) note(rel string, err error) {
	name := "~/" + rel
	switch {
	case errors.Is(err, errLeaves):
		s.left = append(s.left, name)
	case errors.Is(err, errSecret):
		s.secrets = append(s.secrets, name)
	case errors.Is(err, errLarge):
		s.large = append(s.large, name)
	default:
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		s.refused = append(s.refused, name+" ("+err.Error()+")")
	}
}

// notes returns the texts for the user.
func (s *stage) notes() []string {
	var out []string
	add := func(list []string, format string) {
		if len(list) > 0 {
			out = append(out, fmt.Sprintf(format, names(list)))
		}
	}
	add(s.follows, "these items are links to another folder, and the sandbox gets a copy of their targets: %s")
	add(s.left, "the sandbox does not get these links, because they leave their folder: %s")
	add(s.secrets, "the sandbox does not get these files, because they can hold a login or a key: %s")
	add(s.large, "the sandbox does not get these items, because they are too large: %s")
	add(s.refused, "the sandbox does not get these items: %s")
	return out
}

func names(list []string) string {
	more := ""
	if n := len(list) - maxNamed; n > 0 {
		more = fmt.Sprintf(" and %d more", n)
		list = list[:maxNamed]
	}
	return strings.Join(list, ", ") + more
}
