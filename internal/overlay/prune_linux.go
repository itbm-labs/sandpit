//go:build linux

package overlay

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// maxCoverEntries is the largest number of lower entries that Prune reads
// to decide if it can remove opaque attributes. After this limit, Prune
// keeps the attributes. It is a variable for the tests.
var maxCoverEntries = 100000

// Prune removes entries of the upper layer at upper before the overlay is
// mounted. The items of list come from the daemon: entries that apply
// copied to the host, and entries that the user discarded. After the prune,
// the sandbox sees the host version of these paths. lowerFD is an open file
// descriptor of the lower layer, the host workspace (O_PATH is enough).
// userXattr selects the attribute prefix, as for Walk.
//
// Prune never changes the merged view of an entry that the list does not
// name. It does these steps:
//
//  1. It removes the opaque attribute of a folder on the path of an item
//     when the attribute hides no lower entry: each lower entry has an upper
//     entry of the same name that also hides it. Then a removed item shows
//     the lower entry again.
//  2. It removes the upper entry of an item only when the entry is still
//     the same: the same type, and the same SHA-256 for a file or the same
//     target for a symbolic link. An item of a folder removes only an empty
//     folder that is not opaque. A file item with no SHA256 removes
//     nothing. Prune skips an item under a folder that is still opaque or
//     has a redirect, because the lower entry would not show.
//  3. It removes an upper folder that became empty in step 2 when it is not
//     opaque, has no redirect, and the lower layer has a folder at the same
//     path with the same permission bits. Then it does the same for the
//     parent folder.
//
// Prune never follows a symbolic link, never goes into another file system
// and never removes a folder that has entries. It hashes at most
// guestproto.MaxReviewHashBytes of file data. It checks all items with
// guestproto.CheckReviewPrune first, and it changes nothing when an item is
// not valid. It returns the number of entries that it removed. An empty
// list changes nothing.
func Prune(upper string, lowerFD int, list []guestproto.ReviewPrune, userXattr bool) (int, error) {
	if len(list) > guestproto.MaxReviewPrune {
		return 0, fmt.Errorf("the prune list has %d items, more than %d", len(list), guestproto.MaxReviewPrune)
	}
	for i, it := range list {
		if err := guestproto.CheckReviewPrune(it); err != nil {
			return 0, fmt.Errorf("prune item %d: %w", i, err)
		}
	}
	if len(list) == 0 {
		return 0, nil
	}
	if lowerFD < 0 {
		return 0, errors.New("prune needs an open file descriptor of the lower layer")
	}
	rootfd, err := openRoot(upper)
	if err != nil {
		return 0, err
	}
	defer unix.Close(rootfd)
	st, err := statAt(rootfd, "")
	if err != nil {
		return 0, &os.PathError{Op: "stat", Path: upper, Err: err}
	}
	lst, err := statAt(lowerFD, "")
	if err != nil {
		return 0, fmt.Errorf("stat the lower layer: %w", err)
	}
	p := &pruner{
		root:        rootfd,
		lower:       lowerFD,
		dev:         st.dev,
		lowerDev:    lst.dev,
		prefix:      xattrPrefix(userXattr),
		hashBudget:  guestproto.MaxReviewHashBytes,
		coverBudget: maxCoverEntries,
	}
	items := make(map[string][]guestproto.ReviewPrune, len(list))
	folders := map[string]bool{"": true}
	for _, it := range list {
		items[it.Path] = append(items[it.Path], it)
		for d, _ := splitPath(it.Path); d != ""; d, _ = splitPath(d) {
			folders[d] = true
		}
		if it.Type == guestproto.ReviewDirectory {
			folders[it.Path] = true
		}
	}
	// Step 1, shallowest folder first, so that a parent can go before its
	// opaque child is looked at.
	for _, d := range shallowFirst(folders) {
		if err := p.clearOpaque(d); err != nil {
			return p.removed, err
		}
	}
	// Steps 2 and 3, deepest path first, so that a folder comes after its
	// entries.
	byDepth := map[int][]string{}
	maxDepth := 0
	for path := range items {
		d := depth(path)
		byDepth[d] = append(byDepth[d], path)
		maxDepth = max(maxDepth, d)
	}
	touched := map[string]bool{}
	for d := maxDepth; d >= 1; d-- {
		level := byDepth[d]
		sort.Strings(level)
		for _, path := range level {
			removed, err := p.remove(path, items[path])
			if err != nil {
				return p.removed, err
			}
			if !removed {
				continue
			}
			p.removed++
			if parent, _ := splitPath(path); parent != "" && !touched[parent] {
				touched[parent] = true
				if _, ok := items[parent]; !ok {
					byDepth[d-1] = append(byDepth[d-1], parent)
				}
			}
		}
	}
	return p.removed, nil
}

// pruner is the state of one Prune call.
type pruner struct {
	root, lower   int
	dev, lowerDev devID
	prefix        string
	hashBudget    int64
	coverBudget   int
	removed       int
}

// remove removes the upper entry of path when one of the items matches it.
// With no items, it removes a folder that became empty (step 3).
func (p *pruner) remove(path string, items []guestproto.ReviewPrune) (bool, error) {
	pfd, name, ok, err := p.openParent(path)
	if err != nil || !ok {
		return false, err
	}
	defer unix.Close(pfd)
	st, err := statAt(pfd, name)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat %s in the upper layer: %w", quotePath(path), err)
	}
	if st.dev != p.dev {
		return false, nil
	}
	if len(items) == 0 {
		return p.removeEmptyDir(pfd, name, path, st, true)
	}
	for _, it := range items {
		var match bool
		switch it.Type {
		case guestproto.ReviewDirectory:
			removed, err := p.removeEmptyDir(pfd, name, path, st, false)
			if err != nil || removed {
				return removed, err
			}
			continue
		case guestproto.ReviewFile:
			match, err = p.sameFile(pfd, name, path, st, it.SHA256)
		case guestproto.ReviewSymlink:
			match, err = p.sameLink(pfd, name, path, st, it.Link)
		case guestproto.ReviewWhiteout:
			match, err = p.isWhiteout(pfd, name, path, st)
		case guestproto.ReviewOther:
			match = isOther(st)
		}
		if err != nil {
			return false, err
		}
		if match {
			if err := unix.Unlinkat(pfd, name, 0); err != nil {
				return false, fmt.Errorf("remove %s from the upper layer: %w", quotePath(path), err)
			}
			return true, nil
		}
	}
	return false, nil
}

// sameFile tells if the entry is a regular file with the SHA-256 sum. An
// empty sum never matches.
func (p *pruner) sameFile(pfd int, name, path string, st fileStat, sum string) (bool, error) {
	if st.mode&unix.S_IFMT != unix.S_IFREG || sum == "" {
		return false, nil
	}
	fd, err := openFileFD(pfd, name, path, st.ino, p.dev)
	if errors.Is(err, errGone) || errors.Is(err, errChanged) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	for _, attr := range []string{xattrWhiteout, xattrMetacopy, xattrRedirect} {
		if attr == xattrWhiteout && st.size != 0 {
			continue
		}
		has, err := hasXattr(fd, p.prefix+attr)
		if err != nil {
			return false, fmt.Errorf("read the attributes of %s: %w", quotePath(path), err)
		}
		if has {
			return false, nil
		}
	}
	if st.size > p.hashBudget {
		return false, nil
	}
	p.hashBudget -= st.size
	if err := unix.SetNonblock(fd, false); err != nil {
		return false, err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, st.size+1))
	if err != nil {
		return false, fmt.Errorf("read %s in the upper layer: %w", quotePath(path), err)
	}
	return n == st.size && hex.EncodeToString(h.Sum(nil)) == sum, nil
}

// sameLink tells if the entry is a symbolic link with the target link.
func (p *pruner) sameLink(pfd int, name, path string, st fileStat, link string) (bool, error) {
	if st.mode&unix.S_IFMT != unix.S_IFLNK {
		return false, nil
	}
	got, err := readlinkAt(pfd, name)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EINVAL) {
		return false, nil
	}
	if err != nil {
		return false, linkError(path, err)
	}
	return got == link, nil
}

// isWhiteout tells if the entry is a whiteout of either form.
func (p *pruner) isWhiteout(pfd int, name, path string, st fileStat) (bool, error) {
	switch st.mode & unix.S_IFMT {
	case unix.S_IFCHR:
		return st.rdev == (devID{}), nil
	case unix.S_IFREG:
		if st.size != 0 {
			return false, nil
		}
		fd, err := openFileFD(pfd, name, path, st.ino, p.dev)
		if errors.Is(err, errGone) || errors.Is(err, errChanged) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		defer unix.Close(fd)
		has, err := hasXattr(fd, p.prefix+xattrWhiteout)
		if err != nil {
			return false, fmt.Errorf("read the attributes of %s: %w", quotePath(path), err)
		}
		return has, nil
	}
	return false, nil
}

// isOther tells if the entry is a FIFO, a socket or a device other than a
// whiteout.
func isOther(st fileStat) bool {
	switch st.mode & unix.S_IFMT {
	case unix.S_IFIFO, unix.S_IFSOCK, unix.S_IFBLK:
		return true
	case unix.S_IFCHR:
		return st.rdev != (devID{})
	}
	return false
}

// removeEmptyDir removes the upper folder name of the folder pfd when it is
// empty, not opaque and has no redirect. With checkLower, the lower layer
// must also have a folder at path with the same permission bits.
func (p *pruner) removeEmptyDir(pfd int, name, path string, st fileStat, checkLower bool) (bool, error) {
	if st.mode&unix.S_IFMT != unix.S_IFDIR {
		return false, nil
	}
	fd, err := openDirAt(pfd, name)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open %s in the upper layer: %w", quotePath(path), err)
	}
	defer unix.Close(fd)
	keep, err := p.keepDir(fd)
	if err != nil {
		return false, fmt.Errorf("read the attributes of %s: %w", quotePath(path), err)
	}
	if keep {
		return false, nil
	}
	empty, err := dirEmpty(fd)
	if err != nil {
		return false, fmt.Errorf("read the folder %s of the upper layer: %w", quotePath(path), err)
	}
	if !empty {
		return false, nil
	}
	if checkLower {
		lfd, err := p.openLowerDir(path)
		if err != nil {
			return false, nil
		}
		lst, err := statAt(lfd, "")
		unix.Close(lfd)
		if err != nil || lst.mode&0o7777 != st.mode&0o7777 {
			return false, nil
		}
	}
	if err := unix.Unlinkat(pfd, name, unix.AT_REMOVEDIR); err != nil {
		return false, fmt.Errorf("remove the folder %s from the upper layer: %w", quotePath(path), err)
	}
	return true, nil
}

// keepDir tells if the upper folder fd is opaque or has a redirect. Prune
// does not remove such a folder, and does not remove entries under it.
func (p *pruner) keepDir(fd int) (bool, error) {
	opaque, err := isOpaque(fd, p.prefix)
	if err != nil || opaque {
		return opaque, err
	}
	return hasXattr(fd, p.prefix+xattrRedirect)
}

// openParent opens the upper parent folder of path, one name at a time
// with O_NOFOLLOW. It returns false when a parent is missing, is not a
// folder, is on another file system, is opaque or has a redirect. Then the
// lower entry of path does not show in the merged view, so Prune must keep
// the upper entry.
func (p *pruner) openParent(path string) (int, string, bool, error) {
	parent, name := splitPath(path)
	fd, err := unix.Openat(p.root, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", false, err
	}
	for rest := parent; ; {
		keep, err := p.keepDir(fd)
		if err != nil {
			unix.Close(fd)
			return -1, "", false, fmt.Errorf("read the attributes of a parent of %s: %w", quotePath(path), err)
		}
		if keep {
			unix.Close(fd)
			return -1, "", false, nil
		}
		if rest == "" {
			return fd, name, true, nil
		}
		var elem string
		elem, rest, _ = strings.Cut(rest, "/")
		next, err := openDirAt(fd, elem)
		unix.Close(fd)
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return -1, "", false, nil
		}
		if err != nil {
			return -1, "", false, fmt.Errorf("open a parent of %s in the upper layer: %w", quotePath(path), err)
		}
		fd = next
		st, err := statAt(fd, "")
		if err != nil || st.dev != p.dev {
			unix.Close(fd)
			return -1, "", false, err
		}
	}
}

// openLowerDir opens the lower folder rel, one name at a time with
// O_NOFOLLOW. It gives an error when the lower layer has no folder there,
// or when the path crosses into another file system.
func (p *pruner) openLowerDir(rel string) (int, error) {
	return resolveDir(p.lower, rel, p.lowerDev)
}

// clearOpaque removes the opaque attribute of the upper folder d when the
// attribute hides no lower entry (step 1).
func (p *pruner) clearOpaque(d string) error {
	fd, err := resolveDir(p.root, d, p.dev)
	if err != nil {
		// A missing folder, a link or a mount on the path: nothing to do.
		return nil
	}
	defer unix.Close(fd)
	opaque, err := isOpaque(fd, p.prefix)
	if err != nil {
		return fmt.Errorf("read the attributes of %s: %w", quotePath(d), err)
	}
	if !opaque {
		return nil
	}
	redirect, err := hasXattr(fd, p.prefix+xattrRedirect)
	if err != nil {
		return fmt.Errorf("read the attributes of %s: %w", quotePath(d), err)
	}
	if redirect {
		return nil
	}
	covered := false
	switch lfd, err := p.openLowerDir(d); {
	case err == nil:
		covered, err = p.covers(fd, lfd)
		unix.Close(lfd)
		if err != nil {
			return err
		}
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		covered = true // there is no lower folder
	}
	// With any other error, keep the attribute. For example, a Btrfs
	// subvolume gives errMount, but overlayfs shows its entries.
	if !covered {
		return nil
	}
	if err := unix.Fremovexattr(fd, p.prefix+xattrOpaque); err != nil && !errors.Is(err, unix.ENODATA) {
		return fmt.Errorf("remove the opaque attribute of %s: %w", quotePath(d), err)
	}
	return nil
}

// covers tells if the upper folder ufd hides each entry of the lower folder
// lfd also with no opaque attribute: each lower entry has an upper entry of
// the same name, and when both are folders, the upper folder is opaque or
// covers the lower folder in turn. It answers false when it reads more
// than maxCoverEntries lower entries in one Prune call.
func (p *pruner) covers(ufd, lfd int) (bool, error) {
	if p.coverBudget < 0 {
		return false, nil
	}
	// Keep at most one name more than the budget, so that a large lower
	// folder cannot use much memory.
	names, dropped, err := readNames(lfd, p.coverBudget+1, nil)
	if err != nil || dropped {
		return false, nil
	}
	for _, name := range names {
		p.coverBudget--
		if p.coverBudget < 0 {
			return false, nil
		}
		ust, err := statAt(ufd, name)
		if err != nil {
			// No upper entry: the lower entry would show.
			return false, nil
		}
		if ust.mode&unix.S_IFMT != unix.S_IFDIR {
			// A file, a link or a whiteout hides the lower entry.
			continue
		}
		lst, err := statAt(lfd, name)
		if err != nil || lst.mode&unix.S_IFMT != unix.S_IFDIR {
			// Overlayfs does not merge an upper folder with a lower
			// entry that is not a folder.
			continue
		}
		ok, err := p.coversChild(ufd, lfd, name)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// coversChild tells if the upper folder name of ufd hides the lower folder
// name of lfd.
func (p *pruner) coversChild(ufd, lfd int, name string) (bool, error) {
	cfd, err := openDirAt(ufd, name)
	if err != nil {
		return false, nil
	}
	defer unix.Close(cfd)
	if st, err := statAt(cfd, ""); err != nil || st.dev != p.dev {
		return false, nil
	}
	if redirect, err := hasXattr(cfd, p.prefix+xattrRedirect); err != nil || redirect {
		return false, nil
	}
	if opaque, err := isOpaque(cfd, p.prefix); err != nil || opaque {
		return opaque && err == nil, nil
	}
	lcfd, err := openDirAt(lfd, name)
	if err != nil {
		return false, nil
	}
	defer unix.Close(lcfd)
	if st, err := statAt(lcfd, ""); err != nil || st.dev != p.lowerDev {
		return false, nil
	}
	return p.covers(cfd, lcfd)
}

// depth gives the number of names in a relative path.
func depth(p string) int {
	if p == "" {
		return 0
	}
	return strings.Count(p, "/") + 1
}

// shallowFirst gives the paths of the set, the shallowest first. Paths of
// one depth come in byte order.
func shallowFirst(set map[string]bool) []string {
	list := make([]string, 0, len(set))
	for p := range set {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		if di, dj := depth(list[i]), depth(list[j]); di != dj {
			return di < dj
		}
		return list[i] < list[j]
	})
	return list
}
