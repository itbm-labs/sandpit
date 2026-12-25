package overlay

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

// Stack reads folders as overlayfs shows them together, with no mount. The
// lowest folder comes first, and a folder hides what a whiteout or an
// opaque folder in it removes from the folders below it. The daemon uses it
// for the root file system of a template with several folders.
//
// The files come from an image. A Stack never follows a symbolic link of
// the image out of the folders: as in the guest, "/" is the root of the
// stack.
type Stack struct {
	// roots are the folders, the topmost first.
	roots []*os.Root
}

// maxStackLinks limits the symbolic links of one path, as the kernel does.
const maxStackLinks = 40

// OpenStack opens the folders dirs, the lowest first. Close the Stack after
// use.
func OpenStack(dirs []string) (*Stack, error) {
	s := &Stack{}
	for i := len(dirs) - 1; i >= 0; i-- {
		r, err := os.OpenRoot(dirs[i])
		if err != nil {
			s.Close()
			return nil, err
		}
		s.roots = append(s.roots, r)
	}
	return s, nil
}

// Close closes the folders.
func (s *Stack) Close() {
	for _, r := range s.roots {
		r.Close()
	}
}

// stackDir is a folder of the merged view: its path, and the roots that
// have a part of it, the topmost first.
type stackDir struct {
	path  string
	roots []*os.Root
}

// ReadDirNames returns the names of the entries of the folder p, at most
// limit. It follows symbolic links. The error is fs.ErrNotExist when p does
// not exist, and syscall.ENOTDIR when it is not a folder.
func (s *Stack) ReadDirNames(p string, limit int) ([]string, error) {
	d, err := s.dir(p)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range d.roots {
		names, err := stackNames(r, d.path, limit)
		if err != nil {
			return out, err
		}
		for _, n := range names {
			if seen[n] {
				continue
			}
			seen[n] = true
			if len(d.roots) > 1 {
				if fi, err := r.Lstat(path.Join(d.path, n)); err != nil || isWhiteoutFile(fi) {
					continue
				}
			}
			if len(out) == limit {
				return out, nil
			}
			out = append(out, n)
		}
	}
	return out, nil
}

// stackNames returns the names of the entries of the folder p of r, at most
// limit. The unpack of an image makes FIFOs and device nodes, and an open
// of them waits or has an effect on the host. So it opens p only when p is
// a folder. The folders do not change after the unpack.
func stackNames(r *os.Root, p string, limit int) ([]string, error) {
	if fi, err := r.Lstat(p); err != nil {
		return nil, err
	} else if !fi.IsDir() {
		return nil, syscall.ENOTDIR
	}
	f, err := r.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(limit)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return names, nil
}

// dir finds the folder p.
func (s *Stack) dir(p string) (stackDir, error) {
	root := stackDir{path: ".", roots: s.roots}
	// parents are the folders from the root to cur, for "..".
	cur, parents := root, []stackDir(nil)
	todo := strings.Split(p, "/")
	links := 0
	for len(todo) > 0 {
		name := todo[0]
		todo = todo[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if n := len(parents); n > 0 {
				cur, parents = parents[n-1], parents[:n-1]
			}
			continue
		}
		next, link, err := cur.child(name)
		if err != nil {
			return stackDir{}, err
		}
		if link == "" {
			cur, parents = next, append(parents, cur)
			continue
		}
		if links++; links > maxStackLinks {
			return stackDir{}, syscall.ELOOP
		}
		if strings.HasPrefix(link, "/") {
			cur, parents = root, nil
		}
		todo = append(strings.Split(link, "/"), todo...)
	}
	return cur, nil
}

// child finds the entry name in d. It returns the folder, or the target of
// a symbolic link.
func (d stackDir) child(name string) (stackDir, string, error) {
	out := stackDir{path: path.Join(d.path, name)}
	for _, r := range d.roots {
		fi, err := r.Lstat(out.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, "", err
		}
		if !fi.IsDir() {
			switch {
			case len(out.roots) > 0:
				// A folder above it hides it.
				return out, "", nil
			case isWhiteoutFile(fi):
				return out, "", fs.ErrNotExist
			case fi.Mode()&fs.ModeSymlink == 0:
				return out, "", syscall.ENOTDIR
			}
			link, err := r.Readlink(out.path)
			if err == nil && link == "" {
				err = fs.ErrNotExist
			}
			return out, link, err
		}
		out.roots = append(out.roots, r)
		if r == d.roots[len(d.roots)-1] {
			break
		}
		if opaque, err := isOpaqueFolder(r, out.path); err != nil {
			return out, "", err
		} else if opaque {
			break
		}
	}
	if len(out.roots) == 0 {
		return out, "", fs.ErrNotExist
	}
	return out, "", nil
}
