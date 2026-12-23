//go:build linux

package agent

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

const (
	// maxPutBytes is the limit of the file data in one files.put stream.
	maxPutBytes = 64 << 30
	// maxPutEntries is the limit of the entries in one files.put stream.
	maxPutEntries = 1 << 24
	// maxNameLen is the longest entry name.
	maxNameLen = 4096
)

// filesGet writes a tar stream of a file or folder. The top entry has the
// base name of the path.
func (a *agent) filesGet(req guestproto.Request, st net.Conn) {
	p, err := cleanGuestPath(req.Path)
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	if p == "/" {
		_ = guestproto.WriteJSON(st, errResp("copy of the root folder is not supported"))
		return
	}
	src := p
	if req.FollowLinks {
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			_ = guestproto.WriteJSON(st, errResp("%s: %v", p, notExistText(err)))
			return
		}
		if real == "/" {
			_ = guestproto.WriteJSON(st, errResp("copy of the root folder is not supported"))
			return
		}
		src = real
	}
	fi, err := os.Lstat(src)
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%s: %v", p, notExistText(err)))
		return
	}
	if fi.Mode()&(fs.ModeSocket|fs.ModeIrregular) != 0 {
		_ = guestproto.WriteJSON(st, errResp("%s is a special file that a tar stream cannot hold", p))
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	w := &tarWriter{tw: tar.NewWriter(st), links: map[devIno]string{}}
	err = w.addTree(src, path.Base(p), fi)
	if err == nil {
		err = w.tw.Close()
	}
	if err != nil {
		a.log.printf("files.get %s: %v", p, err)
	}
	if w.skipped > 0 {
		a.log.printf("files.get %s: skipped %d sockets or unknown files", p, w.skipped)
	}
}

func notExistText(err error) string {
	if errors.Is(err, fs.ErrNotExist) {
		return "no such file or folder"
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func cleanGuestPath(p string) (string, error) {
	if p == "" {
		return "", errors.New("the path is empty")
	}
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("the path %q is not absolute", p)
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("the path has a NUL byte")
	}
	return path.Clean(p), nil
}

type devIno struct{ dev, ino uint64 }

type tarWriter struct {
	tw      *tar.Writer
	links   map[devIno]string
	skipped int
}

func (w *tarWriter) addTree(src, name string, fi fs.FileInfo) error {
	if err := w.add(src, name, fi); err != nil {
		return err
	}
	if !fi.IsDir() {
		return nil
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == src {
				return err
			}
			return nil // skip what cannot be read
		}
		if p == src {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return nil // removed while we walk
		}
		return w.add(p, path.Join(name, filepath.ToSlash(rel)), info)
	})
}

// add writes one entry. It does not follow symbolic links.
func (w *tarWriter) add(p, name string, fi fs.FileInfo) error {
	mode := fi.Mode()
	link := ""
	switch {
	case mode&(fs.ModeSocket|fs.ModeIrregular) != 0:
		w.skipped++
		return nil
	case mode&fs.ModeSymlink != 0:
		t, err := os.Readlink(p)
		if err != nil {
			w.skipped++
			return nil
		}
		link = t
	}
	hdr, err := tar.FileInfoHeader(fi, link)
	if err != nil {
		w.skipped++
		return nil
	}
	hdr.Name = name
	if fi.IsDir() {
		hdr.Name += "/"
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && mode.IsRegular() && st.Nlink > 1 {
		key := devIno{uint64(st.Dev), st.Ino}
		if first, ok := w.links[key]; ok {
			hdr.Typeflag = tar.TypeLink
			hdr.Linkname = first
			hdr.Size = 0
		} else {
			w.links[key] = name
		}
	}
	if err := w.tw.WriteHeader(hdr); err != nil {
		return err
	}
	if hdr.Typeflag == tar.TypeReg && hdr.Size > 0 {
		return w.copyFile(p, fi, hdr.Size)
	}
	return nil
}

// copyFile writes exactly size bytes of the file. If the file changed since
// the header was written, it pads with zero bytes, so that the stream stays
// a valid tar stream.
func (w *tarWriter) copyFile(p string, fi fs.FileInfo, size int64) error {
	var n int64
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err == nil {
		defer f.Close()
		if cur, err := f.Stat(); err == nil && cur.Mode().IsRegular() && os.SameFile(cur, fi) {
			n, err = io.CopyN(w.tw, f, size)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
		}
	}
	if n < size {
		if _, err := io.CopyN(w.tw, zeroReader{}, size-n); err != nil {
			return err
		}
	}
	return nil
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// filesPut extracts a tar stream into a folder.
func (a *agent) filesPut(req guestproto.Request, st net.Conn) {
	p, err := cleanGuestPath(req.Path)
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	fi, err := os.Stat(p)
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%s: %v", p, notExistText(err)))
		return
	}
	if !fi.IsDir() {
		_ = guestproto.WriteJSON(st, errResp("%s is not a folder", p))
		return
	}
	root, err := os.OpenRoot(p)
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("open %s: %v", p, notExistText(err)))
		return
	}
	defer root.Close()
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	uid, gid := a.agentIDs()
	x := newExtractor(root, uid, gid)
	err = x.extract(st)
	if x.skipped > 0 {
		a.log.printf("files.put %s: skipped %d device, FIFO or unknown entries", p, x.skipped)
	}
	if err != nil {
		a.log.printf("files.put %s: %v", p, err)
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		drain(st)
		return
	}
	// The tar stream can go on after its end marker, for example with the
	// padding of a large record size. As tar does, the guest ignores it,
	// but it reads it all before the answer: the daemon answers only when
	// it has written the whole stream, and it would block on a stream that
	// nobody reads.
	if n := drain(st); n > 0 {
		a.log.printf("files.put %s: ignored %d bytes that are not zero after the end of the tar stream", p, n)
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
}

// drain reads the rest of a stream, so that the sender does not block. It
// stops at the end of the stream, or when the sender is idle for 30
// seconds. It returns the number of bytes that are not zero.
func drain(st net.Conn) int64 {
	buf := make([]byte, 64<<10)
	var nonZero int64
	for {
		_ = st.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := st.Read(buf)
		for _, b := range buf[:n] {
			if b != 0 {
				nonZero++
			}
		}
		if err != nil {
			return nonZero
		}
	}
}

// agentIDs returns the UID and GID for new files: the agent user, or -1
// when sandpit-init cannot change owners (tests with no root).
func (a *agent) agentIDs() (int, int) {
	if os.Geteuid() != 0 {
		return -1, -1
	}
	if u, err := a.sys.lookupUser(a.cfg.AgentUser); err == nil {
		return u.UID, u.GID
	}
	return a.cfg.AgentUID, a.cfg.AgentGID
}

// extractor extracts tar entries into a folder safely. All file operations
// go through an os.Root, so that no path can leave the folder. It also
// never follows a symbolic link of the target folder: a parent that is a
// link is an error, and a link at the place of an entry is removed first.
type extractor struct {
	root    *os.Root
	uid     int // -1: do not change owners
	gid     int
	total   int64
	max     int64
	entries int
	skipped int
	dirs    []dirMeta
}

type dirMeta struct {
	name  string
	mode  fs.FileMode
	atime time.Time
	mtime time.Time
}

func newExtractor(root *os.Root, uid, gid int) *extractor {
	return &extractor{root: root, uid: uid, gid: gid, max: maxPutBytes}
}

func (x *extractor) extract(r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the tar stream: %w", err)
		}
		if err := x.entry(hdr, tr); err != nil {
			return err
		}
	}
	return x.finish()
}

// finish sets the modes and times of the new folders, the deepest first,
// because each new entry changes the time of its folder.
func (x *extractor) finish() error {
	for i := len(x.dirs) - 1; i >= 0; i-- {
		d := x.dirs[i]
		if err := x.root.Chmod(d.name, d.mode); err != nil {
			return fmt.Errorf("set the mode of %s: %w", d.name, err)
		}
		if !d.mtime.IsZero() {
			_ = x.root.Chtimes(d.name, d.atime, d.mtime)
		}
	}
	x.dirs = nil
	return nil
}

// cleanEntryName checks a tar entry name and returns it in clean form. It
// refuses absolute names and "..". The name of the target folder itself
// is ".".
func cleanEntryName(name string) (string, error) {
	switch {
	case name == "":
		return "", errors.New("the name is empty")
	case len(name) > maxNameLen:
		return "", errors.New("the name is too long")
	case strings.ContainsRune(name, 0):
		return "", errors.New("the name has a NUL byte")
	case strings.HasPrefix(name, "/"):
		return "", errors.New("the name is an absolute path")
	}
	parts := make([]string, 0, strings.Count(name, "/")+1)
	for _, p := range strings.Split(name, "/") {
		switch p {
		case "", ".":
			continue
		case "..":
			return "", errors.New(`the name has a ".." part`)
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return ".", nil
	}
	return strings.Join(parts, "/"), nil
}

// checkLinkTarget checks the target of a symbolic link entry. The target
// can point anywhere, also out of the target folder, as with tar and
// docker cp: the stream comes from the user on the host, and a link in the
// guest gives the guest nothing that it cannot make itself. The extractor
// never writes through a link: parents refuses a parent that is a link,
// checkNoLinkParents does the same for a hard link, replace and O_EXCL
// take the place of a link at the name, and the os.Root refuses each path
// out of the folder. (A stream from a sandbox is untrusted: the client
// refuses links that point out of the target folder.)
func checkLinkTarget(target string) error {
	switch {
	case target == "":
		return errors.New("the symbolic link target is empty")
	case len(target) > maxNameLen:
		return errors.New("the symbolic link target is too long")
	case strings.ContainsRune(target, 0):
		return errors.New("the symbolic link target has a NUL byte")
	}
	return nil
}

func fileMode(hdr *tar.Header) fs.FileMode {
	m := fs.FileMode(hdr.Mode & 0o777)
	if hdr.Mode&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	// The set-user-ID and set-group-ID bits are dropped: the owner of each
	// new file is the agent user, not the owner in the stream.
	return m
}

func (x *extractor) entry(hdr *tar.Header, r io.Reader) error {
	name, err := cleanEntryName(hdr.Name)
	if err != nil {
		return fmt.Errorf("tar entry %q: %w", hdr.Name, err)
	}
	x.entries++
	if x.entries > maxPutEntries {
		return fmt.Errorf("the tar stream has more than %d entries", maxPutEntries)
	}
	if name == "." {
		if hdr.Typeflag != tar.TypeDir {
			return fmt.Errorf("tar entry %q: the target folder can only be a folder", hdr.Name)
		}
		return nil // keep the target folder as it is
	}
	var eerr error
	switch hdr.Typeflag {
	case tar.TypeDir:
		eerr = x.dir(name, hdr)
	case tar.TypeReg, tar.TypeGNUSparse:
		eerr = x.file(name, hdr, r)
	case tar.TypeSymlink:
		eerr = x.symlink(name, hdr)
	case tar.TypeLink:
		eerr = x.hardlink(name, hdr)
	case tar.TypeXGlobalHeader:
	default:
		// Devices, FIFOs and unknown types.
		x.skipped++
	}
	if eerr != nil {
		return fmt.Errorf("tar entry %q: %w", hdr.Name, eerr)
	}
	return nil
}

func (x *extractor) chown(name string) error {
	if x.uid < 0 {
		return nil
	}
	return x.root.Lchown(name, x.uid, x.gid)
}

// parents makes the missing parent folders of name. It refuses a parent
// that is a symbolic link or not a folder.
func (x *extractor) parents(name string) error {
	dir := path.Dir(name)
	if dir == "." {
		return nil
	}
	cur := ""
	for _, p := range strings.Split(dir, "/") {
		cur = path.Join(cur, p)
		fi, err := x.root.Lstat(cur)
		switch {
		case err == nil && fi.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("the path goes through the symbolic link %s", cur)
		case err == nil && fi.IsDir():
		case err == nil:
			return fmt.Errorf("%s is not a folder", cur)
		case errors.Is(err, fs.ErrNotExist):
			if err := x.root.Mkdir(cur, 0o755); err != nil {
				return err
			}
			if err := x.chown(cur); err != nil {
				return err
			}
		default:
			return err
		}
	}
	return nil
}

// replace removes a file or a symbolic link at name, so that a new entry
// can take its place. It removes a folder only if it is empty.
func (x *extractor) replace(name string) error {
	fi, err := x.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := x.root.Remove(name); err != nil {
		if fi.IsDir() {
			return fmt.Errorf("cannot replace the folder %s, which is not empty", name)
		}
		return err
	}
	return nil
}

func (x *extractor) dir(name string, hdr *tar.Header) error {
	if err := x.parents(name); err != nil {
		return err
	}
	fi, err := x.root.Lstat(name)
	if err == nil && fi.IsDir() {
		return nil // keep a folder that exists
	}
	if err := x.replace(name); err != nil {
		return err
	}
	if err := x.root.Mkdir(name, 0o700); err != nil {
		return err
	}
	if err := x.chown(name); err != nil {
		return err
	}
	x.dirs = append(x.dirs, dirMeta{name: name, mode: fileMode(hdr) | fs.ModeDir, atime: accessTime(hdr), mtime: hdr.ModTime})
	return nil
}

func accessTime(hdr *tar.Header) time.Time {
	if !hdr.AccessTime.IsZero() {
		return hdr.AccessTime
	}
	return hdr.ModTime
}

func (x *extractor) file(name string, hdr *tar.Header, r io.Reader) error {
	if err := x.parents(name); err != nil {
		return err
	}
	if err := x.replace(name); err != nil {
		return err
	}
	// O_EXCL: the open fails if a link appeared at the name.
	f, err := x.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	left := x.max - x.total
	n, err := io.Copy(f, io.LimitReader(r, left+1))
	x.total += n
	if err == nil && n > left {
		err = fmt.Errorf("the tar stream has more than %d GiB of file data", x.max>>30)
	}
	if err == nil && x.uid >= 0 {
		err = f.Chown(x.uid, x.gid)
	}
	if err == nil {
		err = f.Chmod(fileMode(hdr))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if !hdr.ModTime.IsZero() {
		_ = x.root.Chtimes(name, accessTime(hdr), hdr.ModTime)
	}
	return nil
}

func (x *extractor) symlink(name string, hdr *tar.Header) error {
	if err := checkLinkTarget(hdr.Linkname); err != nil {
		return err
	}
	if err := x.parents(name); err != nil {
		return err
	}
	if err := x.replace(name); err != nil {
		return err
	}
	if err := x.root.Symlink(hdr.Linkname, name); err != nil {
		return err
	}
	return x.chown(name)
}

func (x *extractor) hardlink(name string, hdr *tar.Header) error {
	old, err := cleanEntryName(hdr.Linkname)
	if err != nil {
		return fmt.Errorf("hard link target %q: %w", hdr.Linkname, err)
	}
	if old == "." {
		return errors.New("a hard link cannot point to the target folder")
	}
	if old == name {
		return nil
	}
	// The path to the link target must not go through a symbolic link.
	if err := x.checkNoLinkParents(old); err != nil {
		return fmt.Errorf("hard link target %q: %w", hdr.Linkname, err)
	}
	fi, err := x.root.Lstat(old)
	if err != nil {
		return fmt.Errorf("hard link target %q: %v", hdr.Linkname, notExistText(err))
	}
	if fi.IsDir() {
		return fmt.Errorf("hard link target %q is a folder", hdr.Linkname)
	}
	if err := x.parents(name); err != nil {
		return err
	}
	if err := x.replace(name); err != nil {
		return err
	}
	return x.root.Link(old, name)
}

func (x *extractor) checkNoLinkParents(name string) error {
	dir := path.Dir(name)
	if dir == "." {
		return nil
	}
	cur := ""
	for _, p := range strings.Split(dir, "/") {
		cur = path.Join(cur, p)
		fi, err := x.root.Lstat(cur)
		if err != nil {
			return errors.New(notExistText(err))
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("the path goes through the symbolic link %s", cur)
		}
	}
	return nil
}
