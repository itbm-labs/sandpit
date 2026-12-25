package agentconfig

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// The links on the way to an item.
//
// The daemon reads the files with the rights of the user, and a sandbox gets
// the copy. So a program in a sandbox must not choose what the daemon reads.
// It can do so where it can make a link: in its workspace and in its writable
// mounts. A usual example is a link of the user from ~/.claude/skills to the
// folder ~/dotfiles/skills, when ~/dotfiles is the workspace of a sandbox. A
// program in that sandbox can put links to other folders of the user there,
// and those links stay when the user removes the sandbox.
//
// So resolve follows a link of the user, which is in the home folder or in a
// folder of the list in it, to each place. A link in another folder must stay
// in its own folder. Folders of the system, for example the store of a package
// manager, are not in this rule: the user, and so a sandbox, cannot change
// them.
//
// A program can also change a folder during the copy. open and openFile look
// again at what they opened (os.SameFile), and os.Root keeps each name in the
// folder.

// maxLinks is the number of links that resolve follows for one item.
const maxLinks = 40

// unsafeLinkError is the error for a link that a program in a sandbox can make
// and that leaves its folder.
type unsafeLinkError struct{ link string }

func (e *unsafeLinkError) Error() string { return "a link that a sandbox can make" }

// resolve returns the real path of the item rel of the home folder. It looks
// at each link on the way.
func (s *stage) resolve(rel string) (string, error) {
	todo := strings.Split(rel, "/")
	// The folders of the item in the home folder: the links in them belong to
	// the user.
	own := map[string]bool{s.realHome: true}
	for i := 1; i < len(todo); i++ {
		own[filepath.Join(s.realHome, filepath.Join(todo[:i]...))] = true
	}
	cur := s.realHome
	// fence is the folder that the way must not leave any more, and link is
	// the link that made it.
	fence, link := "", ""
	for n := 0; len(todo) > 0; {
		name := todo[0]
		todo = todo[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			if fence != "" && !within(fence, cur) {
				return "", &unsafeLinkError{link}
			}
			continue
		}
		p := filepath.Join(cur, name)
		fi, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		if !isLink(fi.Mode()) {
			// The target of a link can have a short name of Windows, and the
			// paths of the shared folders have long names.
			cur = realpath.Long(p)
			continue
		}
		if n++; n > maxLinks {
			return "", errors.New("too many links")
		}
		target, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		if s.isShared(cur) || !own[cur] && !systemFolder(cur) {
			fence, link = cur, p
		}
		if vol := filepath.VolumeName(target); vol != "" || os.IsPathSeparator(firstByte(target)) {
			if vol == "" {
				vol = filepath.VolumeName(cur)
			}
			top := vol + string(filepath.Separator)
			if fence != "" {
				in, err := filepath.Rel(fence, filepath.Join(top, target[len(filepath.VolumeName(target)):]))
				if err != nil || !filepath.IsLocal(in) {
					return "", &unsafeLinkError{link}
				}
				target = in
			} else {
				cur, target = top, target[len(filepath.VolumeName(target)):]
			}
		}
		todo = append(strings.FieldsFunc(target, func(r rune) bool { return r < 0x80 && os.IsPathSeparator(uint8(r)) }), todo...)
	}
	return cur, nil
}

func firstByte(s string) byte {
	if s == "" {
		return 0
	}
	return s[0]
}

// isShared tells if a sandbox can change the folder p.
func (s *stage) isShared(p string) bool {
	for _, d := range s.shared {
		if within(d, p) {
			return true
		}
	}
	return false
}

// open opens the folder real, a path from resolve. It looks at each folder
// that a sandbox can change: none of them can be a link now.
func (s *stage) open(real string) (*os.Root, error) {
	base := real
	for _, d := range s.shared {
		if within(d, real) && len(d) < len(base) {
			base = d
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(base, real)
	if err != nil || rel == "." {
		return root, err
	}
	for name := range strings.SplitSeq(rel, string(filepath.Separator)) {
		next, err := openFolder(root, name)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	return root, nil
}

// openFolder opens the folder name of root, which must not be a link.
func openFolder(root *os.Root, name string) (*os.Root, error) {
	want, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	next, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if got, err := next.Stat("."); err != nil || !want.IsDir() || !os.SameFile(want, got) {
		next.Close()
		return nil, errChanged
	}
	return next, nil
}

// openFile opens the regular file name of root, which must not be a link.
func openFile(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	want, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !want.Mode().IsRegular() {
		return nil, nil, errors.New("not a file")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|openNoBlock, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !os.SameFile(want, fi) {
		f.Close()
		return nil, nil, errChanged
	}
	return f, fi, nil
}

// follow returns the path in root and the information of the file or the
// folder that name leads to. It is an error when a link leaves root.
func follow(root *os.Root, name string) (string, fs.FileInfo, error) {
	for range maxLinks {
		fi, err := root.Lstat(name)
		if err != nil {
			return "", nil, err
		}
		if !isLink(fi.Mode()) {
			return name, fi, nil
		}
		target, err := root.Readlink(name)
		if err != nil {
			return "", nil, err
		}
		if filepath.IsAbs(target) {
			return "", nil, errLeaves
		}
		if name = filepath.Join(filepath.Dir(name), target); !filepath.IsLocal(name) {
			return "", nil, errLeaves
		}
	}
	return "", nil, errors.New("too many links")
}

// within tells if the path p is the folder dir or is in it. Both are real
// paths.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && filepath.IsLocal(rel)
}

// realPath returns the path of p with no links, or p when it does not exist.
func realPath(p string) string {
	if r, err := realpath.Eval(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// isTop tells if p is the top folder of a file system tree, for example "/".
func isTop(p string) bool { return filepath.Dir(p) == p }
