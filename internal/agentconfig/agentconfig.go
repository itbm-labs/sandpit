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
//   - The folder that such a link leads to can be the workspace of a sandbox,
//     and then a program in that sandbox can put links there. So each other
//     link must stay in its own folder (stage.resolve in links.go).
//   - A deeper link that leaves its skill or its folder is not followed, and
//     a note names it.
//   - A folder with no file SKILL.md is not a skill, and stays out. A link
//     must lead to the folder of one skill, and not to a group of skills:
//     each folder with projects can have a skill somewhere.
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
		if n := countItems(join(home, d.Path), d); n > 0 {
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
// an agent. home is the home folder of the user. shared are the folders of the
// host that a sandbox can change, for example its workspace: Stage follows no
// link in them that leaves its folder. dst must not exist.
func Stage(home string, uc *agents.UserConfig, dst string, shared []string) (Result, error) {
	s := &stage{home: home, dst: dst, realHome: realPath(home)}
	for _, p := range shared {
		s.shared = append(s.shared, realPath(p))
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
	// shared are the real paths of the folders that a sandbox can change.
	shared []string

	text  string
	links []string
	paths int
	bytes int64
	files int

	// The names for the notes.
	follows []string
	unsafe  []string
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
	errChanged = errors.New("it changed during the copy")
)

func join(home, rel string) string { return filepath.Join(home, filepath.FromSlash(rel)) }

// instructions reads the first instruction file that exists.
func (s *stage) instructions(list []string) {
	for _, rel := range list {
		fi, err := os.Stat(join(s.home, rel))
		if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
			continue
		}
		text, err := s.instructionFile(rel)
		if err != nil {
			s.note(rel, err)
			return
		}
		s.text = text
		return
	}
}

// instructionFile returns the text of the instruction file rel.
func (s *stage) instructionFile(rel string) (string, error) {
	real, err := s.resolve(rel)
	if err != nil {
		return "", err
	}
	if err := s.checkTarget(rel, real, []string{path.Ext(rel)}); err != nil {
		return "", err
	}
	root, err := s.open(filepath.Dir(real))
	if err != nil {
		return "", err
	}
	defer root.Close()
	b, err := readFile(root, filepath.Base(real), guestproto.MaxAgentConfigText)
	if err != nil {
		return "", err
	}
	text := strings.TrimPrefix(string(b), "\ufeff")
	if err := guestproto.CheckAgentConfigText(text); err != nil {
		return "", err
	}
	if s.elsewhere(rel, real) {
		s.follow(rel, real)
	}
	return text, nil
}

// checkTarget looks at the real path of the item rel. A link must not lead to
// private data, to a file with a name of a login or a key, or to a file with
// another ending than ext. An empty ext means a folder.
func (s *stage) checkTarget(rel, real string, ext []string) error {
	if real == join(s.realHome, rel) {
		return nil
	}
	switch {
	case workspace.CheckSensitive(real, []string{s.home}) != nil:
		return errPrivate
	case secretName(filepath.Base(real)):
		return errSecret
	case len(ext) > 0 && !hasExt(filepath.Base(real), ext):
		return errOther
	}
	return nil
}

// follow keeps the name of the item rel, which leads to another folder, for
// the note.
func (s *stage) follow(rel, real string) {
	s.follows = append(s.follows, "~/"+rel+" -> "+s.short(real))
}

// elsewhere tells that the item rel of the home folder is a link to another
// folder, or that one of its folders is one.
func (s *stage) elsewhere(rel, real string) bool {
	return !within(filepath.Dir(join(s.realHome, rel)), real)
}

// short returns a path for a note, with "~" for the home folder.
func (s *stage) short(p string) string {
	if rel, err := filepath.Rel(s.realHome, p); err == nil && filepath.IsLocal(rel) {
		return "~/" + filepath.ToSlash(rel)
	}
	return p
}

// itemName tells if a file or a folder with this name can be an item.
func itemName(d agents.UserFolder, name string) bool {
	// Codex keeps its own skills in .system.
	return !strings.HasPrefix(name, ".") && guestproto.CheckAgentConfigPath(path.Join(d.Path, name)) == nil
}

// isItem tells if the file or the folder with the information fi is an item of
// the folder d. link tells that the item is a link to it, and dir gives the
// files of the folder.
func isItem(d agents.UserFolder, name string, fi fs.FileInfo, link bool, dir func() fs.FS) bool {
	switch {
	case fi.IsDir():
		return !d.Skills || hasSkill(dir(), link)
	default:
		return !d.Skills && fi.Mode().IsRegular() && hasExt(name, d.Ext)
	}
}

// countItems returns the number of the items of the folder at p, for Look.
func countItems(p string, d agents.UserFolder) int {
	list, err := os.ReadDir(p)
	if err != nil {
		return 0
	}
	n := 0
	for _, de := range list {
		if !itemName(d, de.Name()) {
			continue
		}
		at := filepath.Join(p, de.Name())
		fi, err := os.Stat(at)
		if err == nil && isItem(d, de.Name(), fi, isLink(de.Type()), func() fs.FS { return os.DirFS(at) }) {
			n++
		}
	}
	return n
}

// hasSkill tells if the folder is a skill, or a group of skills. With one, it
// must be a skill.
func hasSkill(dir fs.FS, one bool) bool {
	left := skillEntries
	var look func(p string, depth int) bool
	look = func(p string, depth int) bool {
		// A link that leaves the folder gets its own note later.
		if fi, err := fs.Lstat(dir, path.Join(p, "SKILL.md")); err == nil && (fi.Mode().IsRegular() || isLink(fi.Mode())) {
			return true
		}
		if one || depth == skillDepth {
			return false
		}
		f, err := dir.Open(p)
		if err != nil {
			return false
		}
		var list []fs.DirEntry
		if rd, ok := f.(fs.ReadDirFile); ok {
			list, _ = rd.ReadDir(max(left, 1))
		}
		f.Close()
		left -= len(list)
		for _, de := range list {
			// The type of a link is not a folder: the search follows none.
			if left > 0 && de.IsDir() && !skipName(de.Name()) && look(path.Join(p, de.Name()), depth+1) {
				return true
			}
		}
		return false
	}
	return look(".", 1)
}

func isLink(m fs.FileMode) bool { return m&fs.ModeSymlink != 0 }

func hasExt(name string, ext []string) bool {
	return slices.Contains(ext, strings.ToLower(path.Ext(name)))
}

// folder copies the items of a folder of the list. Only an error with the
// copy itself, for example a full disk, stops it.
func (s *stage) folder(d agents.UserFolder) error {
	if fi, err := os.Stat(join(s.home, d.Path)); err != nil || !fi.IsDir() {
		return nil
	}
	folder, list, err := s.list(d)
	if err != nil {
		s.note(d.Path, err)
		return nil
	}
	for _, name := range list {
		if !itemName(d, name) {
			continue
		}
		rel := path.Join(d.Path, name)
		files, bytes := s.files, s.bytes
		err := s.item(d, folder, rel)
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

// list returns the real path of the folder d and the sorted names in it.
func (s *stage) list(d agents.UserFolder) (string, []string, error) {
	real, err := s.resolve(d.Path)
	if err != nil {
		return "", nil, err
	}
	if err := s.checkTarget(d.Path, real, nil); err != nil {
		return "", nil, err
	}
	root, err := s.open(real)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(maxFiles + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", nil, err
	}
	if len(names) > maxFiles {
		return "", nil, errLarge
	}
	slices.Sort(names)
	if s.elsewhere(d.Path, real) {
		s.follow(d.Path, real)
	}
	return real, names, nil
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

// item copies the file or the folder rel, when it is an item of the folder d.
// folder is the real path of d.
func (s *stage) item(d agents.UserFolder, folder, rel string) error {
	real, err := s.resolve(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // A link to nothing.
	}
	if err != nil {
		return err
	}
	fi, err := os.Lstat(real)
	if err != nil {
		return err
	}
	dir, ext := real, []string(nil)
	if !fi.IsDir() {
		dir, ext = filepath.Dir(real), d.Ext
	}
	root, err := s.open(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	link := real != filepath.Join(folder, path.Base(rel))
	if !isItem(d, path.Base(rel), fi, link, root.FS) {
		return nil
	}
	if link {
		if err := s.checkTarget(rel, real, ext); err != nil {
			return err
		}
	}
	dst := join(s.dst, rel)
	if fi.IsDir() {
		err = s.copyDir(root, ".", rel, dst, d, 0)
	} else {
		err = s.copyFile(root, filepath.Base(real), dst)
	}
	if err == nil && link && !within(folder, real) {
		s.follow(rel, real)
	}
	return err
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
		// The name at the end of the links, which must stay in root.
		file, fi, err := follow(root, sub)
		if err != nil {
			if isLink(de.Type()) {
				s.note(subRel, errLeaves)
			}
			continue
		}
		switch {
		case file != sub && secretName(filepath.Base(file)):
			s.note(subRel, errSecret)
		case fi.IsDir():
			if file != sub {
				// A link to a folder of the same skill can make a loop.
				s.note(subRel, errors.New("a link to a folder"))
				continue
			}
			if err := s.copyDir(root, sub, subRel, filepath.Join(dst, name), d, depth+1); err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			if !d.Skills && !(hasExt(name, d.Ext) && hasExt(filepath.Base(file), d.Ext)) {
				continue
			}
			if err := s.copyFile(root, file, filepath.Join(dst, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyFile copies the regular file name of root to the new file dst.
func (s *stage) copyFile(root *os.Root, name, dst string) error {
	f, fi, err := openFile(root, name)
	if err != nil {
		return err
	}
	defer f.Close()
	switch {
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

// readFile reads the regular file name of root, with at most limit bytes.
func readFile(root *os.Root, name string, limit int64) ([]byte, error) {
	f, _, err := openFile(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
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
	var ue *unsafeLinkError
	switch {
	case errors.As(err, &ue):
		s.unsafe = append(s.unsafe, name+" (the link "+s.short(ue.link)+")")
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
	add(s.unsafe, "the sandbox does not get these items, because a program in a sandbox can make the links that lead to them: %s")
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
