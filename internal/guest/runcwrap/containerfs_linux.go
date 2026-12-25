package runcwrap

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// containerFS reads files of a container before it starts: from its root
// file system, and from the volumes over it. The files are data of the
// image. A symbolic link in them never leads out of the root file system
// or of the volume, because each access goes through an os.Root.
type containerFS struct {
	// mounts are the mounts of the container, with the deepest
	// destination first. The last one is the root file system.
	mounts []ociMount
	// roots are the open folders of the sources.
	roots map[string]*os.Root
}

// newContainerFS returns the file system of a container with the root file
// system rootfs and the mounts ms.
func newContainerFS(rootfs string, ms []ociMount) *containerFS {
	c := &containerFS{roots: map[string]*os.Root{}}
	for _, m := range ms {
		m.Destination = path.Clean("/" + m.Destination)
		c.mounts = append(c.mounts, m)
	}
	// A later mount covers an earlier one at the same place.
	slices.Reverse(c.mounts)
	slices.SortStableFunc(c.mounts, func(a, b ociMount) int { return len(b.Destination) - len(a.Destination) })
	c.mounts = append(c.mounts, ociMount{Destination: "/", Type: "bind", Source: rootfs})
	return c
}

func (c *containerFS) close() {
	for _, r := range c.roots {
		r.Close()
	}
}

// locate returns the open source folder of the container path p, and the
// path in it. p is absolute and clean.
func (c *containerFS) locate(p string) (*os.Root, string, error) {
	for _, m := range c.mounts {
		rel, ok := strings.CutPrefix(p, m.Destination)
		if !ok || rel != "" && m.Destination != "/" && rel[0] != '/' {
			continue
		}
		if !m.bind() {
			// A new file system, for example a tmpfs, has no files yet.
			return nil, "", fs.ErrNotExist
		}
		rel = strings.TrimPrefix(rel, "/")
		dir := m.Source
		if rel == "" {
			rel = "."
			if fi, err := os.Stat(dir); err != nil {
				return nil, "", err
			} else if !fi.IsDir() {
				// The mount is one file.
				dir, rel = filepath.Dir(dir), filepath.Base(dir)
			}
		}
		r := c.roots[dir]
		if r == nil {
			var err error
			if r, err = os.OpenRoot(dir); err != nil {
				return nil, "", err
			}
			c.roots[dir] = r
		}
		return r, rel, nil
	}
	return nil, "", fs.ErrNotExist
}

// resolve follows the symbolic links in the container path p, as a process
// in the container does. An os.Root refuses a link with an absolute
// target, which is usual in an image.
func (c *containerFS) resolve(p string) (string, error) {
	cur, rest := "/", strings.TrimPrefix(path.Clean("/"+p), "/")
	for links := 0; rest != ""; {
		var name string
		name, rest, _ = strings.Cut(rest, "/")
		switch name {
		case "", ".":
			continue
		case "..":
			cur = path.Dir(cur)
			continue
		}
		next := path.Join(cur, name)
		r, rel, err := c.locate(next)
		if err != nil {
			return "", err
		}
		fi, err := r.Lstat(rel)
		if err != nil {
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			cur = next
			continue
		}
		if links++; links > maxLinks {
			return "", syscall.ELOOP
		}
		target, err := r.Readlink(rel)
		if err != nil {
			return "", err
		}
		if path.IsAbs(target) {
			cur = "/"
		}
		rest = target + "/" + rest
	}
	return cur, nil
}

// readFile returns the content of the container file p, and its path with
// no links. It reads only a regular file of at most maxBundle bytes.
func (c *containerFS) readFile(p string) ([]byte, string, error) {
	where, err := c.resolve(p)
	if err != nil {
		return nil, "", err
	}
	r, rel, err := c.locate(where)
	if err != nil {
		return nil, "", err
	}
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	data, err := readAll(f, maxBundle)
	return data, where, err
}

// readDir returns the content of the files in the container folder p that
// have the name of a certificate file. It ignores the files that it cannot
// read.
func (c *containerFS) readDir(p string) [][]byte {
	where, err := c.resolve(p)
	if err != nil {
		return nil
	}
	r, rel, err := c.locate(where)
	if err != nil {
		return nil
	}
	d, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer d.Close()
	names, _ := d.Readdirnames(maxAnchors)
	slices.Sort(names)
	var out [][]byte
	for _, n := range names {
		switch path.Ext(n) {
		case ".crt", ".pem", ".cer":
			if data, _, err := c.readFile(path.Join(where, n)); err == nil {
				out = append(out, data)
			}
		}
	}
	return out
}
