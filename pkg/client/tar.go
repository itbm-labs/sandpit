package client

import (
	"archive/tar"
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
	"unicode/utf16"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// Default limits of ExtractTar.
const (
	// DefaultMaxBytes is the most file data that ExtractTar writes.
	DefaultMaxBytes int64 = 64 << 30
	// DefaultMaxEntries is the most entries that ExtractTar reads.
	DefaultMaxEntries = 1 << 20
	// maxNameLen is the longest entry name or link target.
	maxNameLen = 4096
)

// ExtractOptions configure ExtractTar.
type ExtractOptions struct {
	// Rename replaces the first element of each entry name. "." puts the
	// contents of the top folder directly in the target folder. With Rename
	// set, all entries must have the same first element, so the stream can
	// write only one name in the target folder.
	//
	// Empty keeps the names, and the stream can then write any name in the
	// target folder, for example .bashrc next to the folder that you expect.
	// For a stream from a sandbox, set Rename to the expected top name: the
	// base name of the path of CopyFrom, or "." for its contents.
	Rename string
	// MaxBytes limits the file data. 0 means DefaultMaxBytes. A negative
	// value means no limit.
	MaxBytes int64
	// MaxEntries limits the number of entries. 0 means DefaultMaxEntries. A
	// negative value means no limit.
	MaxEntries int
	// OnRefused, if set, is called for each entry that ExtractTar refuses.
	// If it returns nil, ExtractTar skips the entry and continues. Else
	// ExtractTar stops with that error. If OnRefused is nil, ExtractTar
	// stops at the first refused entry.
	OnRefused func(err *UnsafeEntryError) error
	// Cleanup removes the folder Rename when ExtractTar fails, but only when
	// the stream made that folder. It has no effect when Rename is empty or
	// ".".
	Cleanup bool
}

// UnsafeEntryError tells that ExtractTar refused a tar entry.
type UnsafeEntryError struct {
	Name   string
	Reason string
	// Kind tells what is not safe.
	Kind UnsafeKind
	// Link is the target of a refused symbolic or hard link. It is untrusted
	// text of the stream.
	Link string
}

// UnsafeKind is the kind of an UnsafeEntryError.
type UnsafeKind string

// The kinds of a refused entry.
const (
	// UnsafeName is an entry whose name or type is not valid. A good tar
	// program does not make such an entry.
	UnsafeName UnsafeKind = ""
	// UnsafeLink is a link that ExtractTar does not make because of its
	// target, for example a link to an absolute path. Usual folders have
	// such links, for example a Python venv, so a caller can skip the entry.
	UnsafeLink UnsafeKind = "link"
	// UnsafeSpecial is a device file or a FIFO. A caller can skip the entry.
	UnsafeSpecial UnsafeKind = "special"
)

func (e *UnsafeEntryError) Error() string {
	return fmt.Sprintf("refused tar entry %q: %s", e.Name, e.Reason)
}

// ExtractTar writes a tar stream into the folder dst, which must exist. The
// stream is untrusted, for example a stream from a sandbox. ExtractTar:
//
//   - refuses absolute names, names with "..", and names with a NUL byte;
//   - refuses symbolic links with an absolute target, or a target that
//     points out of dst; a target can have ".." only at its start;
//   - refuses hard links to anything but a regular file of the same stream;
//   - refuses writes through a symbolic link: each parent of an entry must be
//     a real folder;
//   - refuses device files, FIFOs and unknown entry types;
//   - removes setuid, setgid and sticky bits, and does not change owners;
//   - replaces a file or a link that exists, but never a folder with a file,
//     or a file with a folder;
//   - does not set the mode or the times of a folder that exists before
//     the stream;
//   - removes a file that it could not write to the end;
//   - stops at the size limits.
//
// On Windows, ExtractTar also refuses:
//
//   - names that Windows cannot keep (see checkWindowsName): names that
//     end with a dot or a space, device names such as CON, NUL and COM1,
//     names with a colon (an alternate data stream) or another character
//     that Windows does not allow, and names that are not valid UTF-8;
//   - a name that differs from an earlier name of the stream only in
//     case, because Windows would write both to one file;
//   - a link that this process or the file system cannot make, for
//     example a symbolic link with no Developer Mode. OnRefused can skip
//     such an entry.
//
// With an empty ExtractOptions.Rename, the stream can write any name in
// dst. For a stream from a sandbox, set Rename to the expected top name.
//
// ExtractTar does all file operations through os.Root, so that a parallel
// change of dst cannot move a write out of dst.
func ExtractTar(r io.Reader, dst string, opts ExtractOptions) error {
	if err := checkRename(opts.Rename); err != nil {
		return err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return fmt.Errorf("open target folder: %w", err)
	}
	defer root.Close()
	return ExtractTarRoot(r, root, opts)
}

// ExtractTarRoot is ExtractTar into a folder that is open as an os.Root. It
// does not close dst.
//
// Use it when a symbolic link in the path of the target folder could lead
// out of a parent folder, for example in a folder that a sandbox can write:
// open the parent with os.OpenRoot and the target folder with
// Root.OpenRoot, which does not follow a link out of the parent.
func ExtractTarRoot(r io.Reader, dst *os.Root, opts ExtractOptions) error {
	return extractTarRoot(r, dst, opts, setupOS)
}

// extractTarRoot is ExtractTarRoot. setup sets the rules of the OS on the
// extractor before the first entry (setupOS, or the rules of a test).
func extractTarRoot(r io.Reader, dst *os.Root, opts ExtractOptions, setup func(*extractor)) error {
	if err := checkRename(opts.Rename); err != nil {
		return err
	}
	x := &extractor{
		root:     dst,
		opts:     opts,
		maxBytes: opts.MaxBytes,
		maxEnt:   opts.MaxEntries,
		files:    map[string]bool{},
		links:    map[string]bool{},
		dirs:     map[string]bool{},
		made:     map[string]bool{},
		folded:   map[string]string{},
	}
	setup(x)
	if x.maxBytes == 0 {
		x.maxBytes = DefaultMaxBytes
	}
	if x.maxEnt == 0 {
		x.maxEnt = DefaultMaxEntries
	}
	err := x.run(tar.NewReader(r))
	if err == nil {
		err = x.finish()
	}
	if err != nil && opts.Cleanup {
		x.cleanup()
	}
	return err
}

func checkRename(rename string) error {
	if rename != "" && rename != "." && (strings.ContainsAny(rename, `/\`) || !filepath.IsLocal(rename)) {
		return fmt.Errorf("bad rename %q: use one file name", rename)
	}
	return nil
}

type dirMeta struct {
	name  string
	perm  fs.FileMode
	mtime time.Time
}

type extractor struct {
	root     *os.Root
	opts     ExtractOptions
	maxBytes int64
	maxEnt   int
	written  int64
	count    int
	top      string
	files    map[string]bool // regular files that this stream wrote
	links    map[string]bool // symbolic links that this stream made
	dirs     map[string]bool // folders that this stream made or used
	made     map[string]bool // folders that this stream made
	dirMeta  []dirMeta

	// winNames turns on the rules of Windows names: checkWindowsName, and
	// no two names that differ only in case. setupOS sets it on Windows.
	winNames bool
	folded   map[string]string // foldName of each name -> the name, with winNames
	// linkRefusal, when set, tells if the error of a link is a link that
	// this process or the file system cannot make, and gives the reason.
	// ExtractTar then refuses the entry.
	linkRefusal func(err error) (string, bool)
	// fixLinks, when set, runs after the last entry, before finish sets
	// the modes of the folders.
	fixLinks func() error
}

func (x *extractor) run(tr *tar.Reader) error {
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar stream: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		x.count++
		if x.maxEnt > 0 && x.count > x.maxEnt {
			return fmt.Errorf("tar stream has more than %d entries", x.maxEnt)
		}
		if err := x.entry(tr, hdr); err != nil {
			var ue *UnsafeEntryError
			if errors.As(err, &ue) && x.opts.OnRefused != nil {
				if herr := x.opts.OnRefused(ue); herr != nil {
					return herr
				}
				continue
			}
			return err
		}
	}
}

func refuse(name, format string, args ...any) error {
	return &UnsafeEntryError{Name: name, Reason: fmt.Sprintf(format, args...)}
}

// refuseLink is refuse for a link that ExtractTar does not make because of
// its target.
func refuseLink(hdr *tar.Header, format string, args ...any) error {
	return &UnsafeEntryError{Name: hdr.Name, Reason: fmt.Sprintf(format, args...), Kind: UnsafeLink, Link: hdr.Linkname}
}

// refuseSpecial is refuse for a device file or a FIFO.
func refuseSpecial(name, reason string) error {
	return &UnsafeEntryError{Name: name, Reason: reason, Kind: UnsafeSpecial}
}

// cleanup removes the top folder that the stream made
// (ExtractOptions.Cleanup). A folder that existed before the stream stays.
func (x *extractor) cleanup() {
	if top := x.opts.Rename; top != "" && top != "." && x.made[top] {
		_ = x.root.RemoveAll(top)
	}
}

// cleanName checks an archive name and returns it as a clean slash path
// relative to the archive root. It returns "." for the root itself.
func cleanName(name string) (string, error) {
	if name == "" {
		return "", errors.New("empty name")
	}
	if len(name) > maxNameLen {
		return "", errors.New("name is too long")
	}
	if strings.ContainsRune(name, 0) {
		return "", errors.New("name has a NUL byte")
	}
	if strings.HasPrefix(name, "/") {
		return "", errors.New("absolute path")
	}
	if strings.Contains(name, `\`) && filepath.Separator == '\\' {
		return "", errors.New("name has a backslash")
	}
	for _, el := range strings.Split(name, "/") {
		if el == ".." {
			return "", errors.New("name has a \"..\" element")
		}
	}
	c := path.Clean(name)
	if c == "." {
		return ".", nil
	}
	if !filepath.IsLocal(filepath.FromSlash(c)) {
		return "", errors.New("name is not a local path")
	}
	return c, nil
}

// target maps an archive name to a path in dst, with the rename applied.
func (x *extractor) target(name string) (string, error) {
	c, err := cleanName(name)
	if err != nil {
		return "", err
	}
	if x.opts.Rename == "" {
		return c, nil
	}
	if c == "." {
		return "", errors.New("the stream has no top entry to rename")
	}
	first, rest, _ := strings.Cut(c, "/")
	if x.top == "" {
		x.top = first
	} else if first != x.top {
		return "", errors.New("the stream has more than one top entry")
	}
	if x.opts.Rename == "." {
		if rest == "" {
			return ".", nil
		}
		return rest, nil
	}
	if rest == "" {
		return x.opts.Rename, nil
	}
	return x.opts.Rename + "/" + rest, nil
}

func (x *extractor) entry(tr *tar.Reader, hdr *tar.Header) error {
	rel, err := x.target(hdr.Name)
	if err != nil {
		return refuse(hdr.Name, "%v", err)
	}
	if x.winNames && rel != "." {
		// Check the path that the entry writes, after the rename. With
		// Rename set, the top name of the stream is not written, and the
		// name of Rename is.
		if err := checkWindowsName(rel); err != nil {
			return refuse(hdr.Name, "%v", err)
		}
		if err := x.checkCase(rel); err != nil {
			return refuse(hdr.Name, "%v", err)
		}
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		return x.dir(hdr, rel)
	case tar.TypeReg, tar.TypeRegA, tar.TypeGNUSparse:
		if rel == "." {
			return refuse(hdr.Name, "a file cannot replace the target folder")
		}
		return x.file(tr, hdr, rel)
	case tar.TypeSymlink:
		if rel == "." {
			return refuse(hdr.Name, "a link cannot replace the target folder")
		}
		return x.symlink(hdr, rel)
	case tar.TypeLink:
		if rel == "." {
			return refuse(hdr.Name, "a link cannot replace the target folder")
		}
		return x.hardlink(hdr, rel)
	case tar.TypeChar, tar.TypeBlock:
		return refuseSpecial(hdr.Name, "device files are not allowed")
	case tar.TypeFifo:
		return refuseSpecial(hdr.Name, "FIFOs are not allowed")
	default:
		return refuse(hdr.Name, "unsupported entry type %q", hdr.Typeflag)
	}
}

// parents makes sure that each parent folder of rel is a real folder in
// dst. It makes the parents that do not exist. It refuses a parent that is
// a symbolic link, so that no write goes through a link.
func (x *extractor) parents(name, rel string) error {
	dir := path.Dir(rel)
	if dir == "." {
		return nil
	}
	if x.dirs[dir] {
		// A folder that this stream made or checked. Check it again: a later
		// entry cannot replace a folder, but dst can change in parallel.
		if fi, err := x.root.Lstat(dir); err == nil && fi.IsDir() {
			return nil
		}
	}
	p := ""
	for _, el := range strings.Split(dir, "/") {
		if p == "" {
			p = el
		} else {
			p = p + "/" + el
		}
		fi, err := x.root.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			mkErr := x.root.Mkdir(p, 0o755)
			if mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
				return fmt.Errorf("make folder %s: %w", p, mkErr)
			}
			if fi, err := x.root.Lstat(p); err != nil || !fi.IsDir() {
				return refuse(name, "parent %s is not a folder", p)
			}
			if mkErr == nil {
				x.made[p] = true
			}
		case err != nil:
			return fmt.Errorf("check %s: %w", p, err)
		case fi.Mode()&fs.ModeSymlink != 0:
			return refuse(name, "parent %s is a symbolic link", p)
		case !fi.IsDir():
			return refuse(name, "parent %s is not a folder", p)
		}
		x.dirs[p] = true
	}
	return nil
}

// clear removes a file or a link at rel, so that a new entry never writes
// through a link or a hard link. It refuses to remove a folder.
func (x *extractor) clear(name, rel string) error {
	fi, err := x.root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check %s: %w", rel, err)
	}
	if fi.IsDir() {
		return refuse(name, "%s is a folder", rel)
	}
	if err := x.root.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("replace %s: %w", rel, err)
	}
	delete(x.files, rel)
	delete(x.links, rel)
	return nil
}

func perm(hdr *tar.Header) fs.FileMode { return fs.FileMode(hdr.Mode) & fs.ModePerm }

func (x *extractor) dir(hdr *tar.Header, rel string) error {
	if rel == "." {
		// The target folder itself. Do not change it.
		return nil
	}
	if err := x.parents(hdr.Name, rel); err != nil {
		return err
	}
	fi, err := x.root.Lstat(rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := x.root.Mkdir(rel, 0o700); err != nil {
			return fmt.Errorf("make folder %s: %w", rel, err)
		}
		x.made[rel] = true
	case err != nil:
		return fmt.Errorf("check %s: %w", rel, err)
	case !fi.IsDir():
		return refuse(hdr.Name, "%s exists and is not a folder", rel)
	}
	x.dirs[rel] = true
	// Set the mode and the times only of a folder that this stream made: a
	// stream must not change a folder of the host, for example make ~/.ssh
	// writable for all.
	if x.made[rel] {
		x.dirMeta = append(x.dirMeta, dirMeta{name: rel, perm: perm(hdr), mtime: hdr.ModTime})
	}
	return nil
}

func (x *extractor) file(tr *tar.Reader, hdr *tar.Header, rel string) error {
	if hdr.Size < 0 {
		return refuse(hdr.Name, "bad size")
	}
	if x.maxBytes > 0 && hdr.Size > x.maxBytes-x.written {
		return fmt.Errorf("tar stream has more than %d bytes of file data", x.maxBytes)
	}
	if err := x.parents(hdr.Name, rel); err != nil {
		return err
	}
	if err := x.clear(hdr.Name, rel); err != nil {
		return err
	}
	f, err := x.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("make file %s: %w", rel, err)
	}
	n, err := io.Copy(f, io.LimitReader(tr, hdr.Size))
	x.written += n
	if err == nil && n != hdr.Size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = f.Chmod(perm(hdr))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		// Leave no file with only a part of its data.
		_ = x.root.Remove(rel)
		return fmt.Errorf("write %s: %w", rel, err)
	}
	x.files[rel] = true
	if !hdr.ModTime.IsZero() {
		_ = x.root.Chtimes(rel, hdr.ModTime, hdr.ModTime)
	}
	return nil
}

// checkLinkTarget checks the target of a symbolic link at rel. The target
// must be relative, and can have ".." elements only at its start. With this
// form and real parent folders, the link cannot resolve to a place out of
// dst: the ".." elements go up through real folders, and the rest goes
// down. It returns the clean target.
func (x *extractor) checkLinkTarget(rel, target string) (string, error) {
	if target == "" {
		return "", errors.New("empty link target")
	}
	if len(target) > maxNameLen {
		return "", errors.New("link target is too long")
	}
	if strings.ContainsRune(target, 0) {
		return "", errors.New("link target has a NUL byte")
	}
	if strings.HasPrefix(target, "/") || filepath.IsAbs(target) || filepath.VolumeName(target) != "" {
		return "", errors.New("link target is an absolute path")
	}
	if filepath.Separator == '\\' && strings.Contains(target, `\`) {
		return "", errors.New("link target has a backslash")
	}
	// Check the raw elements, not the clean form: "a/x/../.." is clean as
	// ".", but the kernel resolves it through the link a/x.
	var els []string
	for _, el := range strings.Split(target, "/") {
		if el != "" && el != "." {
			els = append(els, el)
		}
	}
	up := 0
	for up < len(els) && els[up] == ".." {
		up++
	}
	if slices.Contains(els[up:], "..") {
		return "", errors.New("link target has \"..\" after a name")
	}
	clean := path.Clean(target)
	resolved := path.Join(path.Dir(rel), clean)
	if resolved == ".." || strings.HasPrefix(resolved, "../") || path.IsAbs(resolved) {
		return "", errors.New("link target points out of the target folder")
	}
	// A link that this stream did not make can point anywhere. Refuse a
	// target that goes through such a link.
	p := ""
	for _, el := range strings.Split(resolved, "/") {
		if el == "." {
			continue
		}
		if p == "" {
			p = el
		} else {
			p = p + "/" + el
		}
		fi, err := x.root.Lstat(p)
		if err != nil {
			break
		}
		if fi.Mode()&fs.ModeSymlink != 0 && !x.links[p] {
			return "", fmt.Errorf("link target goes through %s, a link that is not in the stream", p)
		}
		if !fi.IsDir() {
			break
		}
	}
	return clean, nil
}

func (x *extractor) symlink(hdr *tar.Header, rel string) error {
	target, err := x.checkLinkTarget(rel, hdr.Linkname)
	if err != nil {
		return refuseLink(hdr, "%v", err)
	}
	if x.winNames && checkWindowsName(target) != nil {
		// The reason does not give the target: an error never holds the
		// text of a link target.
		return refuseLink(hdr, "the link target has a name that Windows cannot keep, for example a device name, "+
			"a name with a colon or another character that Windows does not allow, or a name that ends with a dot or a space")
	}
	if err := x.parents(hdr.Name, rel); err != nil {
		return err
	}
	if err := x.clear(hdr.Name, rel); err != nil {
		return err
	}
	if err := x.root.Symlink(target, rel); err != nil {
		if reason, ok := x.refusedLink(err); ok {
			return refuseLink(hdr, "%s", reason)
		}
		return fmt.Errorf("make link %s: %w", rel, err)
	}
	x.links[rel] = true
	return nil
}

func (x *extractor) hardlink(hdr *tar.Header, rel string) error {
	if len(hdr.Linkname) > maxNameLen {
		return refuseLink(hdr, "link target is too long")
	}
	target, err := x.target(hdr.Linkname)
	if err != nil {
		return refuseLink(hdr, "hard link target: %v", err)
	}
	if target == rel {
		return refuseLink(hdr, "hard link to itself")
	}
	if !x.files[target] {
		return refuseLink(hdr, "hard link target %s is not a file of this stream", target)
	}
	fi, err := x.root.Lstat(target)
	if err != nil || !fi.Mode().IsRegular() {
		return refuseLink(hdr, "hard link target %s is not a regular file", target)
	}
	if err := x.parents(hdr.Name, rel); err != nil {
		return err
	}
	if err := x.clear(hdr.Name, rel); err != nil {
		return err
	}
	if err := x.root.Link(target, rel); err != nil {
		if reason, ok := x.refusedLink(err); ok {
			return refuseLink(hdr, "%s", reason)
		}
		return fmt.Errorf("make hard link %s: %w", rel, err)
	}
	x.files[rel] = true
	return nil
}

// finish sets the folder modes and times, deepest first, after all entries
// are written.
func (x *extractor) finish() error {
	if x.fixLinks != nil {
		if err := x.fixLinks(); err != nil {
			return err
		}
	}
	for i := len(x.dirMeta) - 1; i >= 0; i-- {
		d := x.dirMeta[i]
		fi, err := x.root.Lstat(d.name)
		if err != nil || !fi.IsDir() {
			continue
		}
		if err := x.root.Chmod(d.name, d.perm); err != nil {
			return fmt.Errorf("set mode of %s: %w", d.name, err)
		}
		if !d.mtime.IsZero() {
			_ = x.root.Chtimes(d.name, d.mtime, d.mtime)
		}
	}
	return nil
}

// refusedLink tells if err is a link that this process or the file system
// cannot make, and gives the reason.
func (x *extractor) refusedLink(err error) (string, bool) {
	if x.linkRefusal == nil {
		return "", false
	}
	return x.linkRefusal(err)
}

// maxWindowsName is the longest name element on Windows, in UTF-16 code
// units.
const maxWindowsName = 255

// windowsDevices are the device names of Windows. Windows opens the device
// for such a name in any folder, also with an extension.
var windowsDevices = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true,
	"COM0": true, "COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"COM\u00b9": true, "COM\u00b2": true, "COM\u00b3": true,
	"LPT0": true, "LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	"LPT\u00b9": true, "LPT\u00b2": true, "LPT\u00b3": true,
}

// checkWindowsName checks each element of the slash path name for the
// rules of Windows names. The elements "", "." and ".." are not checked.
// It refuses an element that:
//
//   - is not valid UTF-8, because Windows would keep another name;
//   - has a control character, or one of < > " | ? * \;
//   - has a colon, which names an alternate data stream on Windows;
//   - ends with a dot or a space, because Windows removes them;
//   - is a device name, such as CON, NUL, COM1 or LPT1, also with an
//     extension ("nul.txt") or with spaces before the extension;
//   - is longer than 255 UTF-16 code units.
//
// The rules are portable, so that the tests run on each system.
// ExtractTar uses them only on Windows.
func checkWindowsName(name string) error {
	for _, el := range strings.Split(name, "/") {
		if el == "" || el == "." || el == ".." {
			continue
		}
		if err := checkWindowsElem(el); err != nil {
			return err
		}
	}
	return nil
}

// checkWindowsElem checks one name element for checkWindowsName.
func checkWindowsElem(el string) error {
	if !utf8.ValidString(el) {
		return errors.New("a name is not valid UTF-8, so Windows cannot keep it")
	}
	units := 0
	for _, r := range el {
		switch {
		case r < 0x20 || r == 0x7f:
			return fmt.Errorf("the name %q has a control character, which Windows does not allow", el)
		case r == ':':
			return fmt.Errorf("the name %q has a colon, which names an alternate data stream on Windows", el)
		case strings.ContainsRune(`<>"|?*\`, r):
			return fmt.Errorf("the name %q has the character %q, which Windows does not allow", el, r)
		}
		units += utf16.RuneLen(r)
	}
	if last := el[len(el)-1]; last == '.' || last == ' ' {
		return fmt.Errorf("the name %q ends with a dot or a space, which Windows removes", el)
	}
	base, _, _ := strings.Cut(el, ".")
	if windowsDevices[strings.ToUpper(strings.TrimRight(base, " "))] {
		return fmt.Errorf("the name %q is a device name on Windows", el)
	}
	if units > maxWindowsName {
		return fmt.Errorf("the name %q is longer than %d characters, the limit of Windows", el, maxWindowsName)
	}
	return nil
}

// checkCase refuses the path rel, or a folder of it, when it differs from
// an earlier path of the stream only in case. Windows would write both
// paths to one file or folder.
func (x *extractor) checkCase(rel string) error {
	p := ""
	for _, el := range strings.Split(rel, "/") {
		if p == "" {
			p = el
		} else {
			p = p + "/" + el
		}
		k := foldName(p)
		if prev, ok := x.folded[k]; ok && prev != p {
			return fmt.Errorf("%q differs from the earlier name %q only in case, and Windows cannot keep both", p, prev)
		}
		x.folded[k] = p
	}
	return nil
}

// foldName returns a form of s in which two texts that differ only in case
// are the same: each character becomes the smallest character of its case
// folding orbit. Two texts have the same form when strings.EqualFold tells
// true for them. Windows folds fewer characters, so the rule can refuse
// more names than Windows needs, but never fewer.
func foldName(s string) string {
	return strings.Map(func(r rune) rune {
		m := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			m = min(m, f)
		}
		return m
	}, s)
}

// TarOptions configure WriteTar.
type TarOptions struct {
	// Name is the name of the top entry. Empty means the base name of src.
	// "." writes the contents of the folder src with no top entry.
	Name string
	// FollowLinks follows src when it is a symbolic link. Links inside a
	// folder stay links.
	FollowLinks bool
	// OnSkip, if set, is called for each file that a tar stream cannot hold,
	// for example a socket.
	OnSkip func(path, reason string)
}

// WriteTar writes the file or the folder src as a tar stream to w. It
// writes regular files, folders and symbolic links. It keeps the mode bits
// without setuid, setgid and sticky bits. The target of a link has slashes,
// also on Windows, where the file system keeps it with backslashes.
//
// A sandbox can change src while WriteTar reads it, for example when src is
// in a workspace. So WriteTar reads a folder through an os.Root, and a link
// that appears in it cannot lead out of it. It reads each file and folder
// through the entry that it checked: when an entry turns into another file
// or into a link during the read, WriteTar stops with an error.
func WriteTar(w io.Writer, src string, opts TarOptions) error {
	stat := os.Lstat
	if opts.FollowLinks {
		stat = os.Stat
	}
	fi, err := stat(src)
	if err != nil {
		return err
	}
	top := opts.Name
	if top == "" {
		top = filepath.Base(filepath.Clean(src))
	}
	if top != "." && (strings.ContainsAny(top, `/\`) || !filepath.IsLocal(top)) {
		return fmt.Errorf("bad top entry name %q", top)
	}
	if top == "." && !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", src)
	}
	tw := &tarWalker{tw: tar.NewWriter(w), opts: opts}
	if !fi.IsDir() {
		if err := tw.top(src, top, fi); err != nil {
			return err
		}
		return tw.tw.Close()
	}
	// Walk the real folder when src is a link that FollowLinks resolved.
	walkRoot := src
	if opts.FollowLinks {
		if r, err := realpath.Eval(src); err == nil {
			walkRoot = r
		}
	}
	root, err := os.OpenRoot(walkRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	rfi, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(fi, rfi) {
		return changedErr(src)
	}
	if err := tw.dir(root, walkRoot, top, rfi); err != nil {
		return err
	}
	return tw.tw.Close()
}

func changedErr(p string) error {
	return fmt.Errorf("%s changed while it was read", p)
}

// tarWalker writes the entries of WriteTar.
type tarWalker struct {
	tw   *tar.Writer
	opts TarOptions
}

func (w *tarWalker) skip(p string) {
	if w.opts.OnSkip != nil {
		w.opts.OnSkip(p, "not a regular file, folder or link")
	}
}

// top writes src when it is not a folder.
func (w *tarWalker) top(src, name string, fi fs.FileInfo) error {
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		l, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return w.header(name, fi, filepath.ToSlash(l))
	case fi.Mode().IsRegular():
		flag := os.O_RDONLY | openNonblock
		if !w.opts.FollowLinks {
			flag |= openNoFollow
		}
		f, err := os.OpenFile(src, flag, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		return w.file(f, src, name, fi)
	}
	w.skip(src)
	return nil
}

// dir writes the folder that root holds, with the tar name name ("." for
// no entry), and then its entries in name order. p is the host path, for
// messages. fi is the stat of the open folder.
func (w *tarWalker) dir(root *os.Root, p, name string, fi fs.FileInfo) error {
	if name != "." {
		if err := w.header(name, fi, ""); err != nil {
			return err
		}
	}
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	ents, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return err
	}
	slices.SortFunc(ents, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, e := range ents {
		n := e.Name()
		ep := filepath.Join(p, n)
		child := n
		if name != "." {
			child = name + "/" + n
		}
		li, err := root.Lstat(n)
		if err != nil {
			return err
		}
		switch {
		case li.Mode()&fs.ModeSymlink != 0:
			l, err := root.Readlink(n)
			if err != nil {
				return err
			}
			err = w.header(child, li, filepath.ToSlash(l))
			if err != nil {
				return err
			}
		case li.IsDir():
			// Root.OpenRoot does not follow a link out of root. The folder
			// that it opens must be the one that Lstat saw.
			sub, err := root.OpenRoot(n)
			if err != nil {
				return err
			}
			sfi, err := sub.Stat(".")
			if err == nil && !os.SameFile(li, sfi) {
				err = changedErr(ep)
			}
			if err == nil {
				err = w.dir(sub, ep, child, sfi)
			}
			sub.Close()
			if err != nil {
				return err
			}
		case li.Mode().IsRegular():
			f, err := root.OpenFile(n, os.O_RDONLY|openNonblock, 0)
			if err != nil {
				return err
			}
			err = w.file(f, ep, child, li)
			f.Close()
			if err != nil {
				return err
			}
		default:
			w.skip(ep)
		}
	}
	return nil
}

// file writes the open file f. li is the stat of the entry that the walk
// checked: f must be the same regular file.
func (w *tarWalker) file(f *os.File, p, name string, li fs.FileInfo) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(li, fi) {
		return changedErr(p)
	}
	if err := w.header(name, fi, ""); err != nil {
		return err
	}
	n, err := io.CopyN(w.tw, f, fi.Size())
	if err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%s changed while it was read (%d of %d bytes)", p, n, fi.Size())
		}
		return err
	}
	return nil
}

func (w *tarWalker) header(name string, fi fs.FileInfo, link string) error {
	hdr, err := tar.FileInfoHeader(fi, link)
	if err != nil {
		return err
	}
	hdr.Name = name
	if fi.IsDir() {
		hdr.Name += "/"
	}
	hdr.Mode &= int64(fs.ModePerm)
	hdr.Uname, hdr.Gname = "", ""
	return w.tw.WriteHeader(hdr)
}
