package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/realpath"
)

// CompareOptions are the options of Compare.
type CompareOptions struct {
	// Root is the host workspace. Compare needs it.
	Root *os.Root
	// State is the review state of the sandbox. It can be nil.
	State *State
	// Skip holds paths that Compare ignores, with all entries under them:
	// the shadow folders and the mount points under the workspace. A path
	// is relative to the workspace; a leading or trailing "/" is removed.
	Skip []string
	// Paths selects the changes at these paths or under these folders.
	// With no paths, Compare gives all changes. Each path is relative to
	// the workspace and must pass guestproto.CleanReviewPath after the
	// removal of a trailing "/". The path "." selects all changes.
	Paths []string
	// MaxHostWalk is the largest number of host entries that Compare
	// reads under the host folders that the sandbox removed. Zero or less
	// means guestproto.MaxReviewEntries.
	MaxHostWalk int
	// Skew is the time skew of the conflict check. Zero or less means
	// DefaultSkew.
	Skew time.Duration
	// Truncated tells that the guest list stopped at
	// guestproto.MaxReviewEntries (guestproto.ReviewBatch.Truncated).
	Truncated bool
	// Started is the time of the last start of the sandbox. A change of a
	// file that the host changed after it gets NoteHostEdited. The zero time
	// gives no such note.
	Started time.Time
	// Git puts the changes in the .git folders in Diff.Changes. Without it,
	// Diff.Git only counts them, unless a path of Paths is in a .git folder.
	Git bool
	// Ignored puts the changes of the paths that .gitignore ignores in
	// Diff.Changes. Without it, Diff.Ignored only counts them, unless a path
	// of Paths is ignored.
	Ignored bool
	// Fetch reads the .gitignore files of the sandbox. With nil, Compare
	// uses only the .gitignore files of the host.
	Fetch Fetcher
	// Repo is the host Git repository of the workspace, or nil.
	Repo *GitRepo
}

// hostModes tells that the host keeps Unix permission bits. Windows does
// not, so Compare ignores the modes there.
var hostModes = runtime.GOOS != "windows"

// windowsNames tells that the host has the name rules of Windows. The host
// cannot have an entry with a name that these rules do not allow, so
// Compare does not look for one, and refuses the change.
var windowsNames = runtime.GOOS == "windows"

// maxWarnings is the largest number of warnings of one kind in a Diff.
const maxWarnings = 10

// readDirBatch is the number of names that Compare reads from a host folder
// at a time.
const readDirBatch = 1024

// maxReadDir is the largest number of names that Compare reads from one host
// folder. It is a variable for the tests.
var maxReadDir = guestproto.MaxReviewEntries

// maxIgnoredPaths is the largest number of paths in Diff.Ignored.
const maxIgnoredPaths = 10

// maxLinkHops is the largest number of symbolic links that the check of a
// link target follows.
const maxLinkHops = 40

// The conflict reasons.
const (
	conflictHostChanged = "the host file changed after the sandbox read it"
	conflictHostNew     = "the host has a new file at this path"
	conflictAfterApply  = "the host file changed after the last apply"
	conflictMerged      = "the host file has changes of the last merge that the sandbox file does not have"
	conflictHostGone    = "the host removed the file after the sandbox read it"
	conflictHostMaybe   = "the host file changed at about the same time, so Sandpit cannot tell if the sandbox read the new version"
)

// The refusal reasons.
const (
	refusedGit      = "apply never writes a path in .git"
	refusedRawName  = "the name is not valid UTF-8 or has a backslash"
	refusedRedirect = "the overlay keeps the data of this entry in another place"
	refusedInRedir  = "a parent folder has an overlay redirect"
	refusedOther    = "the sandbox entry is not a file, a folder or a symbolic link"
	refusedLinkAbs  = "the link target is an absolute path"
	refusedLinkDots = `the link target has ".." after a name`
	refusedLinkOut  = "the link points out of the workspace"
	refusedLinkHops = "the link target goes through too many symbolic links"
	refusedLinkVia  = "the link target goes through a symbolic link that points out of the workspace"
	refusedLinkRaw  = "the link target goes through a symbolic link with a name that is not valid UTF-8"
	refusedLinkCase = "the link target goes through a name that the host does not tell from another name, because it ignores case"
	refusedHostName = "the host cannot have a file with this name"
)

// Compare compares the upper entries of a sandbox in review mode with the
// host workspace o.Root. The entries come from the guest (OpReviewList) or
// from the upper layer of a stopped sandbox, in any order.
//
// Compare checks each entry with guestproto.CheckReviewEntry. It refuses
// more than guestproto.MaxReviewEntries entries, two entries with one path,
// and an entry whose parent folder is not in the list as a folder. A bad
// entry fails the whole diff.
//
// Compare reads the host through o.Root. It never follows a symbolic link
// in a parent folder: a path under a host link is not on the host. On a
// host that ignores case, "readme.md" is not on the host when the host has
// "README.md": the sandbox tells the two names apart. It
// hashes host files with SHA-256, at most MaxHostHashBytes for one call.
// It does not change the host, the entries or o.State.
//
// The package doc tells which changes are in conflict, which are refused, and
// which ones Compare only counts.
func Compare(ctx context.Context, entries []guestproto.ReviewEntry, o CompareOptions) (*Diff, error) {
	if o.Root == nil {
		return nil, errors.New("compare needs the host workspace")
	}
	if len(entries) > guestproto.MaxReviewEntries {
		return nil, fmt.Errorf("the sandbox listed %d entries, more than %d", len(entries), guestproto.MaxReviewEntries)
	}
	skip, err := cleanPaths(o.Skip, true)
	if err != nil {
		return nil, fmt.Errorf("skip path: %w", err)
	}
	paths, err := cleanPaths(o.Paths, false)
	if err != nil {
		return nil, fmt.Errorf("path: %w", err)
	}
	c := &comparer{
		ctx:      ctx,
		state:    o.State,
		skip:     skip,
		paths:    paths,
		maxWalk:  o.MaxHostWalk,
		skew:     o.Skew,
		started:  o.Started,
		ents:     make(map[string]*guestproto.ReviewEntry, len(entries)),
		info:     make(map[string]entryInfo, len(entries)),
		linkMemo: map[string]string{},
		h:        newHostFS(ctx, o.Root),
		d: &Diff{
			filtered:      len(paths) > 0,
			listTruncated: o.Truncated,
		},
	}
	if c.maxWalk <= 0 {
		c.maxWalk = guestproto.MaxReviewEntries
	}
	if c.skew <= 0 {
		c.skew = DefaultSkew
	}
	sorted, err := c.load(entries)
	if err != nil {
		return nil, err
	}
	if c.ign, err = newIgnorer(c, o.Repo, o.Fetch); err != nil {
		return nil, err
	}
	if err := c.loadShown(o.Git, o.Ignored); err != nil {
		return nil, err
	}
	for i, e := range sorted {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if err := c.entry(e); err != nil {
			return nil, err
		}
	}
	return c.finish(), nil
}

// cleanPaths checks and cleans the paths of CompareOptions.Skip or
// CompareOptions.Paths. A skip path loses a leading "/". Both lose a
// trailing "/". The path "." in Paths selects all changes, so cleanPaths
// then gives no paths.
func cleanPaths(in []string, skip bool) ([]string, error) {
	var out []string
	for i, p := range in {
		if skip {
			p = strings.TrimLeft(p, "/")
		}
		p = strings.TrimRight(p, "/")
		if !skip && p == "." {
			return nil, nil
		}
		if _, err := guestproto.CleanReviewPath(p); err != nil {
			return nil, fmt.Errorf("%d: %w", i, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// entryInfo holds what Compare knows about an upper entry from its parents.
type entryInfo struct {
	// raw tells that the entry or a parent has RawName.
	raw bool
	// badName tells that the host cannot have the entry, because its name
	// or the name of a parent is not valid on the host (windowsNames).
	badName bool
	// inRedirect tells that a parent folder has a redirect.
	inRedirect bool
	// hideLower tells that a folder hides all host entries under it that
	// the upper layer does not have: the folder or a parent is opaque.
	hideLower bool
	// skipped tells that the entry is under a skip path.
	skipped bool
}

// pending is a change with the data of the conflict check.
type pending struct {
	c Change
	// host is the host entry, or nil.
	host fs.FileInfo
	// since is the ReviewEntry.Since of the upper entry that makes the
	// change.
	since int64
	// info is the entryInfo of that upper entry.
	info entryInfo
	// class is the class of the path. hidden tells that the diff only counts
	// the change. An entry in a folder that the sandbox removed has the
	// class of that folder, because apply removes the folder only with all
	// its entries.
	class  class
	hidden bool
	// moved is removal.moved.
	moved int64
}

// class tells how Compare treats a path.
type class int

const (
	// classNormal is a path that the diff shows.
	classNormal class = iota
	// classGit is a path in a .git folder.
	classGit
	// classIgnored is a path that .gitignore ignores.
	classIgnored
)

// comparer is the state of one Compare call.
type comparer struct {
	ctx     context.Context
	state   *State
	skip    []string
	paths   []string
	maxWalk int
	skew    time.Duration
	started time.Time
	ign     *ignorer
	// showGit and showIgnored hold the paths where the diff shows the
	// changes of classGit and of classIgnored. "" is all paths.
	showGit, showIgnored []string
	// ignoredTop counts the hidden changes of classIgnored by the top
	// ignored path.
	ignoredTop map[string]int

	ents map[string]*guestproto.ReviewEntry
	info map[string]entryInfo
	h    *hostFS
	d    *Diff

	pending  []pending
	walked   int
	linkMemo map[string]string
	// folded holds the upper paths by foldKey, without whiteouts. linkStep
	// makes it.
	folded map[string][]string

	walkTruncated  bool
	dirTruncated   bool
	bigDirs        []string
	badHostNames   []string
	unreadable     []string
	unreadableDirs []string
}

// load checks the entries, and gives them sorted by path, with each folder
// before the entries under it. It fills c.ents and c.info.
func (c *comparer) load(entries []guestproto.ReviewEntry) ([]*guestproto.ReviewEntry, error) {
	entries = slices.Clone(entries)
	sorted := make([]*guestproto.ReviewEntry, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		if err := guestproto.CheckReviewEntry(*e); err != nil {
			return nil, fmt.Errorf("sandbox entry %d: %w", i, err)
		}
		if _, ok := c.ents[e.Path]; ok {
			return nil, fmt.Errorf("the sandbox listed the path %s two times (a name that is not valid UTF-8 can look like another name)", quote(e.Path))
		}
		c.ents[e.Path] = e
		sorted = append(sorted, e)
	}
	slices.SortFunc(sorted, func(a, b *guestproto.ReviewEntry) int {
		return strings.Compare(pathKey(a.Path), pathKey(b.Path))
	})
	c.d.entries = c.ents
	for _, e := range sorted {
		var pi entryInfo
		if parent := parentPath(e.Path); parent != "" {
			pe, ok := c.ents[parent]
			if !ok || pe.Type != guestproto.ReviewDirectory {
				return nil, fmt.Errorf("the sandbox listed %s, but not its parent folder", quote(e.Path))
			}
			pi = c.info[parent]
			pi.inRedirect = pi.inRedirect || pe.Redirect
		}
		in := entryInfo{
			raw:        pi.raw || e.RawName,
			badName:    pi.badName || windowsNames && badWindowsName(baseName(e.Path)),
			inRedirect: pi.inRedirect,
			skipped:    pi.skipped || c.isSkip(e.Path),
		}
		if e.Type == guestproto.ReviewDirectory {
			in.hideLower = pi.hideLower || e.Opaque
		}
		c.info[e.Path] = in
	}
	return sorted, nil
}

// isSkip tells if p is a skip path or under one.
func (c *comparer) isSkip(p string) bool {
	for _, s := range c.skip {
		if under(p, s) {
			return true
		}
	}
	return false
}

// selected tells if the change at p is in CompareOptions.Paths.
func (c *comparer) selected(p string) bool {
	if len(c.paths) == 0 {
		return true
	}
	for _, f := range c.paths {
		if under(p, f) {
			return true
		}
	}
	return false
}

// relevant tells if p or an entry under p can be in CompareOptions.Paths.
func (c *comparer) relevant(p string) bool {
	if c.selected(p) {
		return true
	}
	for _, f := range c.paths {
		if under(f, p) {
			return true
		}
	}
	return false
}

// add records a change.
func (c *comparer) add(p pending) {
	c.pending = append(c.pending, p)
}

// loadShown sets c.showGit and c.showIgnored: a path of CompareOptions.Paths
// that is in a .git folder or that is ignored shows the changes at it.
func (c *comparer) loadShown(git, ignored bool) error {
	if git {
		c.showGit = []string{""}
	}
	if ignored {
		c.showIgnored = []string{""}
	}
	for _, p := range c.paths {
		if gitInternal(p) {
			c.showGit = append(c.showGit, p)
			continue
		}
		e := c.ents[p]
		dir := e != nil && e.Type == guestproto.ReviewDirectory
		if !dir && !windowsNames {
			fi, err := c.h.lstat(p)
			if err != nil {
				return err
			}
			dir = fi != nil && fi.IsDir()
		}
		if c.ign.excluded(p, dir) {
			c.showIgnored = append(c.showIgnored, p)
		}
	}
	return nil
}

// classify gives the class of the path p, and tells if the diff only counts
// a change at p. isDir tells if p is a folder.
func (c *comparer) classify(p string, isDir bool) (cl class, hidden bool) {
	var shown []string
	switch {
	case gitInternal(p):
		cl, shown = classGit, c.showGit
	case c.ign.ignored(p, isDir):
		cl, shown = classIgnored, c.showIgnored
	default:
		return classNormal, false
	}
	return cl, !slices.ContainsFunc(shown, func(s string) bool { return s == "" || under(p, s) })
}

// entry compares one upper entry with the host.
func (c *comparer) entry(e *guestproto.ReviewEntry) error {
	in := c.info[e.Path]
	if in.skipped || !c.relevant(e.Path) {
		return nil
	}
	p := e.Path
	newSide := entrySide(e)
	if in.raw {
		// The path is not the real name, so the host entry at the path is
		// not the entry of the sandbox.
		kind := KindAdded
		if e.Type == guestproto.ReviewWhiteout {
			kind = KindDeleted
		}
		cl, hidden := c.classify(p, e.Type == guestproto.ReviewDirectory)
		c.add(pending{c: Change{Path: p, Kind: kind, New: newSide, entry: e, src: p}, since: e.Since, info: in, class: cl, hidden: hidden})
		return nil
	}
	if in.badName {
		// The host cannot have an entry at the path, and the host file
		// system refuses to look for one. A whiteout thus removes
		// nothing, and another entry is new.
		if e.Type == guestproto.ReviewWhiteout {
			c.hide(p)
			return nil
		}
		cl, hidden := c.classify(p, e.Type == guestproto.ReviewDirectory)
		c.add(pending{c: Change{Path: p, Kind: KindAdded, New: newSide, entry: e, src: p}, since: e.Since, info: in, class: cl, hidden: hidden})
		return nil
	}
	fi, err := c.h.lstat(p)
	if err != nil {
		return err
	}
	cl, hidden := c.classify(p, e.Type == guestproto.ReviewDirectory || e.Type == guestproto.ReviewWhiteout && fi != nil && fi.IsDir())
	var old *Side
	if fi != nil {
		// Do not read a host file only to count its change, when its size
		// tells that it is not the same.
		read := !hidden || e.Type == guestproto.ReviewFile && fi.Mode().IsRegular() && fi.Size() == e.Size
		if old, err = c.hostSide(p, fi, read); err != nil {
			return err
		}
	}
	if old != nil && c.state != nil && c.state.Base[p].taken(old, newSide) {
		c.hide(p)
		return nil
	}
	base := pending{c: Change{Path: p, Old: old, New: newSide, entry: e, src: p}, host: fi, since: e.Since, info: in, class: cl, hidden: hidden}
	switch {
	case e.Type == guestproto.ReviewWhiteout:
		if old == nil {
			c.same(p, nil, nil)
			return nil
		}
		base.c.Kind = KindDeleted
		c.add(base)
		if old.Type == TypeDir && !in.inRedirect {
			return c.deleteTree(p, removal{src: p, since: e.Since, info: in, class: cl, hidden: hidden, moved: c.movedAbove(p)})
		}
		return nil
	case old == nil:
		base.c.Kind = KindAdded
		c.add(base)
	case old.Type != newSide.Type:
		base.c.Kind = KindTypeChanged
		c.add(base)
		if old.Type == TypeDir && !in.inRedirect {
			return c.deleteTree(p, removal{src: p, since: e.Since, info: in, class: cl, hidden: hidden, moved: c.movedAbove(p)})
		}
		return nil
	case sameSide(old, newSide):
		c.same(p, fi, old)
	default:
		base.c.Kind = KindModified
		c.add(base)
	}
	if e.Type == guestproto.ReviewDirectory && in.hideLower && !in.inRedirect && !e.Redirect &&
		old != nil && old.Type == TypeDir {
		return c.deleteChildren(p, removal{src: p, since: e.Since, info: in, moved: c.movedAbove(p)})
	}
	return nil
}

// hide counts an upper entry that is the same as the host entry.
func (c *comparer) hide(p string) {
	if c.selected(p) {
		c.d.Hidden++
	}
}

// same is hide for an entry that exists on the host as fi with the side old,
// or that the host does not have and the sandbox removed. Its version is the
// new base of the path.
func (c *comparer) same(p string, fi fs.FileInfo, old *Side) {
	c.hide(p)
	if c.state == nil {
		return
	}
	b, ok := c.state.Base[p]
	if !ok {
		return
	}
	if n, ok := b.converge(fi, old, time.Time{}); ok {
		if c.d.converged == nil {
			c.d.converged = map[string]converged{}
		}
		c.d.converged[p] = converged{old: b, new: n}
	}
}

// sameSide tells if the host side and the sandbox side of one type are the
// same.
func sameSide(old, new *Side) bool {
	modes := !hostModes || sameMode(old, new)
	switch new.Type {
	case TypeFile:
		return modes && old.Size == new.Size && new.SHA256 != "" && old.SHA256 == new.SHA256
	case TypeDir:
		return modes
	case TypeSymlink:
		return old.Link == new.Link
	}
	return false
}

// sameMode tells if the host side and the sandbox side of one type have the
// same mode. An apply keeps the setgid bit of a host folder, so a sandbox
// folder without this bit is no change.
func sameMode(old, new *Side) bool {
	return old.Mode == new.Mode || new.Type == TypeDir && old.Mode == new.Mode|fs.ModeSetgid
}

// removal is what the removed host entries under a folder have from the upper
// entry src that removes them. class and hidden are for a removed folder with
// all its entries (see pending).
type removal struct {
	src    string
	since  int64
	info   entryInfo
	class  class
	hidden bool
	// moved is the newest time at which the host moved a folder above the
	// entry to its place (folderMovedAt), or 0.
	moved int64
}

// movedAbove gives the newest folderMovedAt of the host folder dir and of the
// folders above it, but not of the workspace.
func (c *comparer) movedAbove(dir string) int64 {
	at := int64(0)
	for q := dir; q != ""; q = parentPath(q) {
		if fi, err := c.h.lstat(q); err == nil && fi != nil && fi.IsDir() {
			at = max(at, folderMovedAt(fi))
		}
	}
	return at
}

// folderMovedAt gives the time at which the host moved the folder fi to its
// place, for example with "mv src.new src", or 0. A move changes the change time
// of a folder and not its modification time. The files in the folder keep their
// times. A change of the mode or of the owner also counts.
func folderMovedAt(fi fs.FileInfo) int64 {
	if at := changeTime(fi); hostChangeTime && at.After(fi.ModTime()) {
		return at.UnixNano()
	}
	return 0
}

// deleteChildren adds a deletion for each host entry under the folder dir
// that the upper layer does not have. The upper folder dir hides these
// entries. Each of them has its own class.
func (c *comparer) deleteChildren(dir string, r removal) error {
	names, err := c.readDir(dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		q := joinPath(dir, name)
		if _, ok := c.ents[q]; ok {
			continue
		}
		if err := c.deleteOne(q, r, true); err != nil {
			return err
		}
	}
	return nil
}

// deleteTree adds a deletion for each host entry under the host folder dir.
func (c *comparer) deleteTree(dir string, r removal) error {
	names, err := c.readDir(dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := c.deleteOne(joinPath(dir, name), r, false); err != nil {
			return err
		}
	}
	return nil
}

// readDir gives the names of the host folder dir, sorted. When the daemon
// cannot read the folder, readDir gives no names and records a warning, so
// one folder that the daemon cannot read does not stop the diff. When the
// folder has too many names, readDir gives a part of them and marks the
// diff as truncated.
func (c *comparer) readDir(dir string) ([]string, error) {
	names, truncated, err := c.h.readDir(dir)
	if errors.Is(err, fs.ErrPermission) {
		if len(c.unreadableDirs) < maxWarnings {
			c.unreadableDirs = append(c.unreadableDirs, quote(dir))
		}
		return nil, nil
	}
	if truncated {
		c.dirTruncated = true
		if len(c.bigDirs) < maxWarnings {
			c.bigDirs = append(c.bigDirs, quote(dir))
		}
	}
	return names, err
}

// deleteOne adds a deletion for the host entry q, and for each host entry
// under it. top tells that q is the top of what the sandbox removed, so its
// class counts for the entries under it.
func (c *comparer) deleteOne(q string, r removal, top bool) error {
	if c.isSkip(q) || !c.relevant(q) {
		return nil
	}
	if _, err := guestproto.CleanReviewPath(q); err != nil {
		if len(c.badHostNames) < maxWarnings {
			c.badHostNames = append(c.badHostNames, quote(q))
		}
		return nil
	}
	if c.walked >= c.maxWalk {
		c.walkTruncated = true
		return nil
	}
	c.walked++
	if c.walked%256 == 0 {
		if err := c.ctx.Err(); err != nil {
			return err
		}
	}
	fi, err := c.h.lstatIn(q)
	if err != nil || fi == nil {
		return err
	}
	if c.state.hostOnly(q) {
		// The sandbox never saw the entry, so it did not remove it. An
		// entry under it can come from an apply.
		if fi.IsDir() {
			return c.deleteTree(q, r)
		}
		return nil
	}
	if top {
		r.class, r.hidden = c.classify(q, fi.IsDir())
	}
	old, err := c.hostSide(q, fi, !r.hidden)
	if err != nil {
		return err
	}
	c.add(pending{c: Change{Path: q, Kind: KindDeleted, Old: old, src: r.src}, host: fi, since: r.since, info: r.info, class: r.class, hidden: r.hidden, moved: r.moved})
	if fi.IsDir() {
		r.moved = max(r.moved, folderMovedAt(fi))
		return c.deleteTree(q, r)
	}
	return nil
}

// joinPath joins a relative folder and a name.
func joinPath(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// hostSide gives the side of the host entry p with the information fi. With
// read, it hashes a file while the hash budget lasts.
func (c *comparer) hostSide(p string, fi fs.FileInfo, read bool) (*Side, error) {
	m := fi.Mode()
	switch {
	case m.IsRegular():
		s := &Side{Type: TypeFile, Mode: modeBits(m), Size: fi.Size()}
		if !read {
			return s, nil
		}
		sum, err := c.h.hash(p, fi)
		if errors.Is(err, fs.ErrPermission) {
			if len(c.unreadable) < maxWarnings {
				c.unreadable = append(c.unreadable, quote(p))
			}
			return s, nil
		}
		if err != nil {
			return nil, err
		}
		s.SHA256 = sum
		return s, nil
	case m.IsDir():
		return &Side{Type: TypeDir, Mode: modeBits(m)}, nil
	case m&fs.ModeSymlink != 0:
		link, err := c.h.readlink(p)
		if err != nil {
			return nil, err
		}
		return &Side{Type: TypeSymlink, Link: link}, nil
	}
	return &Side{Type: TypeOther, Mode: modeBits(m)}, nil
}

// finish computes the conflicts, the refusals, the notes and the digests,
// applies the path filter and State.Discarded, and gives the Diff.
func (c *comparer) finish() *Diff {
	d := c.d
	for i := range c.pending {
		p := &c.pending[i]
		ch := &p.c
		if !c.selected(ch.Path) {
			continue
		}
		if c.discarded(ch) {
			d.Discarded++
			continue
		}
		if p.class == classNormal {
			d.pending++
		} else {
			ch.extra = true
		}
		if p.hidden {
			c.count(p)
			continue
		}
		ch.OldDigest = sideDigest(ch.Old)
		ch.NewDigest = sideDigest(ch.New)
		ch.Refused = c.refusal(p)
		if !p.info.raw {
			ch.Conflict = c.conflict(p)
		}
		ch.Notes = notes(ch)
		if ch.Conflict == "" && c.hostEdited(ch) {
			ch.Notes = append(ch.Notes, NoteHostEdited)
		}
		ch.Binary = ch.New != nil && ch.New.Type == TypeFile && ch.New.Size > DefaultMaxFileBytes ||
			ch.Old != nil && ch.Old.Type == TypeFile && ch.Old.Size > DefaultMaxFileBytes
		d.Changes = append(d.Changes, *ch)
	}
	slices.SortStableFunc(d.Changes, func(a, b Change) int {
		return strings.Compare(pathKey(a.Path), pathKey(b.Path))
	})
	c.finishIgnored()
	d.Warnings = append(d.Warnings, c.ign.warn...)
	if d.listTruncated {
		d.Truncated = true
		d.Warnings = append(d.Warnings, fmt.Sprintf("The sandbox has more than %d entries, so the list of changes is not complete. Name the paths to see the other changes.", guestproto.MaxReviewEntries))
	}
	if c.walkTruncated {
		d.Truncated = true
		d.Warnings = append(d.Warnings, fmt.Sprintf("The sandbox removed more than %d host entries, so the list of changes is not complete. Name the paths to see the other changes.", c.maxWalk))
	}
	if c.dirTruncated {
		d.Truncated = true
		for _, q := range c.bigDirs {
			d.Warnings = append(d.Warnings, fmt.Sprintf("The host folder %s has more than %d entries, so the list of changes is not complete.", q, maxReadDir))
		}
	}
	if c.state != nil && !c.state.Unrecorded.IsZero() {
		d.Warnings = append(d.Warnings, "The sandbox changed so many paths that Sandpit does not know the host version of each one. "+
			"Some changes then have no merge, and Sandpit can show a conflict that is none. Apply or discard changes, then stop the sandbox and start it again.")
	}
	for _, q := range c.badHostNames {
		d.Warnings = append(d.Warnings, fmt.Sprintf("The host entry %s has a name that review mode cannot show, so the diff does not show its removal.", q))
	}
	for _, q := range c.unreadable {
		d.Warnings = append(d.Warnings, fmt.Sprintf("The daemon cannot read the host file %s.", q))
	}
	for _, q := range c.unreadableDirs {
		d.Warnings = append(d.Warnings, fmt.Sprintf("The daemon cannot read the host folder %s, so the diff does not show the removal of the entries in it.", q))
	}
	return d
}

// count counts a hidden change.
func (c *comparer) count(p *pending) {
	c.d.partial = true
	if p.class == classGit {
		c.d.Git.Changes++
		return
	}
	c.d.Ignored.Changes++
	if c.ignoredTop == nil {
		c.ignoredTop = map[string]int{}
	}
	c.ignoredTop[c.ign.top(p.c.Path)]++
}

// finishIgnored sets Diff.Ignored.Paths: the paths with the most changes.
func (c *comparer) finishIgnored() {
	ig := &c.d.Ignored
	for p, n := range c.ignoredTop {
		ig.Paths = append(ig.Paths, IgnoredPath{Path: p, Changes: n})
	}
	slices.SortFunc(ig.Paths, func(a, b IgnoredPath) int {
		if a.Changes != b.Changes {
			return b.Changes - a.Changes
		}
		return strings.Compare(a.Path, b.Path)
	})
	if n := len(ig.Paths) - maxIgnoredPaths; n > 0 {
		ig.Paths, ig.MorePaths = ig.Paths[:maxIgnoredPaths:maxIgnoredPaths], n
	}
}

// discarded tells if State.Discarded hides the change ch: it has a record
// of the upper entry that makes the change, and the entry is still the
// same.
func (c *comparer) discarded(ch *Change) bool {
	if c.state == nil {
		return false
	}
	r, ok := c.state.Discarded[ch.src]
	return ok && r.matches(c.ents[ch.src])
}

// conflict gives the conflict reason of a change, or "".
func (c *comparer) conflict(p *pending) string {
	if reason := c.state.conflictOf(&p.c, p.host, p.since, c.skew); reason != "" || p.moved == 0 {
		return reason
	}
	// The sandbox removed the folder, and the host put another one in its place.
	if b, own, ok := c.state.base(p.c.Path); ok && !own && !b.made() && p.moved >= b.After-int64(baseSlack) {
		return conflictHostChanged
	}
	return ""
}

// conflictOf gives the conflict reason of the change ch, or "". host is the
// host entry, or nil. since and skew are for a path with no record: the
// ReviewEntry.Since of the upper entry that makes the change, and the time
// skew.
func (s *State) conflictOf(ch *Change, host fs.FileInfo, since int64, skew time.Duration) string {
	if reason, ok := s.conflict(ch.Path, host, ch.Old, ch.New); ok {
		return reason
	}
	if r, ok := s.applied(ch.Path); ok {
		if ch.OldDigest == r.Host {
			return ""
		}
		if r.Host == DigestAbsent {
			return conflictHostNew
		}
		return conflictAfterApply
	}
	if s != nil && !s.Unrecorded.IsZero() {
		if host != nil && !host.IsDir() && !changeTime(host).Before(s.Unrecorded.Add(-baseSlack)) {
			return conflictHostMaybe
		}
		return ""
	}
	if host != nil && changeTime(host).After(time.Unix(0, since).Add(skew)) {
		return conflictHostChanged
	}
	return ""
}

// hostEdited tells if the host changed the file of the change ch after the
// last start of the sandbox, and before the sandbox wrote it.
func (c *comparer) hostEdited(ch *Change) bool {
	if c.state == nil || c.started.IsZero() || ch.Old == nil || ch.New == nil {
		return false
	}
	b, ok := c.state.Base[ch.Path]
	return ok && b.Type == TypeFile && b.Time > c.started.UnixNano()
}

// refusal gives the refusal reason of a change, or "".
func (c *comparer) refusal(p *pending) string {
	ch := &p.c
	switch {
	case gitPath(ch.Path):
		return refusedGit
	case p.info.raw:
		return refusedRawName
	case p.info.badName:
		return refusedHostName
	case p.info.inRedirect:
		return refusedInRedir
	case ch.entry != nil && ch.entry.Redirect:
		return refusedRedirect
	case ch.New == nil:
		return ""
	case ch.New.Type == TypeOther:
		return refusedOther
	case ch.New.Type == TypeSymlink:
		return c.linkRefusal(ch.Path, ch.New.Link)
	}
	return ""
}

// notes gives the notes of a change.
func notes(ch *Change) []string {
	n := ch.New
	if n == nil {
		return nil
	}
	var out []string
	o := ch.Old
	if hostModes && o != nil && o.Type == n.Type && (n.Type == TypeFile || n.Type == TypeDir) && !sameMode(o, n) {
		out = append(out, NoteMode)
	}
	if n.Type == TypeFile && n.Mode&0o111 != 0 {
		var oldX fs.FileMode
		known := true
		if o != nil && o.Type == TypeFile {
			oldX = o.Mode & 0o111
			known = hostModes
		}
		if known && n.Mode&0o111&^oldX != 0 {
			out = append(out, NoteExecutable)
		}
	}
	if n.Mode&(fs.ModeSetuid|fs.ModeSetgid) != 0 {
		out = append(out, NoteSetuidDropped)
	}
	if hostCode(ch.Path) {
		out = append(out, NoteHostCode)
	}
	if n.Type == TypeFile && n.Size > DefaultMaxFileBytes {
		out = append(out, NoteLarge)
	}
	return out
}

// hostCodeFiles are the names of files that host tools run or read as
// configuration. The match ignores case.
var hostCodeFiles = []string{".envrc", ".npmrc", "makefile", "gnumakefile", "package.json"}

// hostCodeDirs are the names of folders with files that host tools run.
// The match ignores case.
var hostCodeDirs = []string{".husky", ".githooks", ".vscode", ".idea", ".devcontainer"}

// hostCode tells if host tools can run the file at p, or read it as
// configuration.
func hostCode(p string) bool {
	els := strings.Split(p, "/")
	for i, el := range els {
		for _, d := range hostCodeDirs {
			if strings.EqualFold(el, d) {
				return true
			}
		}
		if i < len(els)-1 {
			continue
		}
		for _, f := range hostCodeFiles {
			if strings.EqualFold(el, f) {
				return true
			}
		}
		if len(el) >= len(".yarnrc") && strings.EqualFold(el[:len(".yarnrc")], ".yarnrc") {
			return true
		}
	}
	return false
}

// gitPath tells if a name of p is ".git", in any case, or a name that a
// host can read as ".git": "git~1" and other short names of Windows, a name
// with dots or spaces after it, or a name with an NTFS stream (":"). It
// also ignores the code points that HFS+ ignores in names. Git refuses the
// same names.
func gitPath(p string) bool {
	for _, el := range strings.Split(p, "/") {
		if gitName(el) {
			return true
		}
	}
	return false
}

// gitInternal tells if a name of p is ".git". Git keeps its own data there:
// the diff counts these changes, and does not show them. A name that only
// looks like ".git" to a host is not Git data (see gitPath), so the diff
// shows it as a refused change.
func gitInternal(p string) bool {
	return strings.Contains("/"+p+"/", "/"+GitDir+"/")
}

// gitName tells if one name is a name of a Git folder (see gitPath).
func gitName(el string) bool {
	el = strings.Map(func(r rune) rune {
		switch {
		case r >= 0x200c && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x206a && r <= 0x206f, r == 0xfeff:
			return -1
		}
		return r
	}, el)
	if i := strings.IndexByte(el, ':'); i >= 0 {
		el = el[:i]
	}
	el = strings.TrimRight(el, ". ")
	if strings.EqualFold(el, ".git") {
		return true
	}
	// Windows short names: "GIT~1", "GIT~2" and so on, and "GI7EBA~1" and
	// so on, which NTFS can give to ".git" when "GIT~1" is in use.
	for _, prefix := range []string{"git~", "gi7eba~"} {
		if len(el) > len(prefix) && strings.EqualFold(el[:len(prefix)], prefix) {
			return allDigits(el[len(prefix):])
		}
	}
	return false
}

// allDigits tells if s has only the digits 0 to 9.
func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// baseName gives the last name of a relative path.
func baseName(p string) string {
	return p[strings.LastIndexByte(p, '/')+1:]
}

// badWindowsPath tells if a name of the relative path p is a name that
// Windows does not allow (see badWindowsName).
func badWindowsPath(p string) bool {
	for _, el := range strings.Split(p, "/") {
		if badWindowsName(el) {
			return true
		}
	}
	return false
}

// badWindowsName tells if Windows does not allow the name el: it has a
// control character or one of < > : " | ? *, it ends with a dot or a space,
// or it is a device name such as "CON", "NUL", "COM1" or "LPT1". A device
// name with an extension (for example "NUL.txt") is a bad name too, because
// older versions of Windows open the device for it.
func badWindowsName(el string) bool {
	if el == "" || strings.ContainsAny(el, `<>:"|?*\`) || strings.HasSuffix(el, ".") || strings.HasSuffix(el, " ") {
		return true
	}
	for i := 0; i < len(el); i++ {
		if el[i] < 0x20 {
			return true
		}
	}
	base, _, _ := strings.Cut(el, ".")
	base = strings.TrimRight(base, " ")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(base) >= 4 {
		switch strings.ToUpper(base[:3]) {
		case "COM", "LPT":
			switch base[3:] {
			case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return true
			}
		}
	}
	return false
}

// linkRefusal gives the refusal reason of a symbolic link at p with the
// target t, or "". The target must be relative, can have ".." names only at
// its start, and must stay in the workspace. Then linkRefusal resolves the
// target in the view of the host after the apply (the upper entries over
// the host). The target must not go through a symbolic link that points
// out of the workspace.
func (c *comparer) linkRefusal(p, t string) string {
	if r, ok := c.linkMemo[p]; ok {
		return r
	}
	r := c.checkLink(p, t)
	c.linkMemo[p] = r
	return r
}

// checkLink does the work of linkRefusal.
func (c *comparer) checkLink(p, t string) string {
	if r := lexicalLink(p, t); r != "" {
		return r
	}
	cur := splitNames(parentPath(p))
	todo := splitNames(t)
	hops := 0
	for len(todo) > 0 {
		el := todo[0]
		todo = todo[1:]
		if el == ".." {
			if len(cur) == 0 {
				return refusedLinkOut
			}
			cur = cur[:len(cur)-1]
			continue
		}
		cur = append(cur, el)
		q := strings.Join(cur, "/")
		kind, link, raw, ok := c.linkStep(q)
		if !ok {
			return refusedLinkCase
		}
		switch kind {
		case TypeDir:
			continue
		case TypeSymlink:
			if raw {
				return refusedLinkRaw
			}
			hops++
			if hops > maxLinkHops {
				return refusedLinkHops
			}
			if lexicalAbs(link) {
				return refusedLinkVia
			}
			cur = cur[:len(cur)-1]
			todo = append(splitNames(link), todo...)
			continue
		}
		// No entry, or an entry that is not a folder: the target ends
		// here.
		return ""
	}
	return ""
}

// lexicalLink checks the form of a link target t of a link at p. It gives
// a refusal reason, or "".
func lexicalLink(p, t string) string {
	if lexicalAbs(t) {
		return refusedLinkAbs
	}
	els := splitNames(t)
	up := 0
	for up < len(els) && els[up] == ".." {
		up++
	}
	if slices.Contains(els[up:], "..") {
		return refusedLinkDots
	}
	resolved := path.Join(parentPath(p), path.Clean(t))
	if resolved == ".." || strings.HasPrefix(resolved, "../") || path.IsAbs(resolved) {
		return refusedLinkOut
	}
	return ""
}

// lexicalAbs tells if a link target is absolute on the guest or on the
// host, or has a backslash.
func lexicalAbs(t string) bool {
	return t == "" || strings.HasPrefix(t, "/") || strings.ContainsRune(t, '\\') ||
		filepath.IsAbs(t) || filepath.VolumeName(t) != ""
}

// splitNames splits a path into its names, without empty names and ".".
func splitNames(p string) []string {
	var out []string
	for _, el := range strings.Split(p, "/") {
		if el != "" && el != "." {
			out = append(out, el)
		}
	}
	return out
}

// linkStep gives merged(q) for the check of a link target. A host that
// ignores case can also find another entry at q: an upper entry or a host
// entry whose name differs only in case. The check then uses that entry.
// linkStep gives false when it cannot know which entry the host finds, and
// one of them is a symbolic link.
func (c *comparer) linkStep(q string) (kind, link string, raw, ok bool) {
	kind, link, raw = c.merged(q)
	if !caseFold {
		return kind, link, raw, true
	}
	if c.folded == nil {
		c.folded = make(map[string][]string, len(c.ents))
		for p, e := range c.ents {
			if e.Type != guestproto.ReviewWhiteout {
				k := foldKey(p)
				c.folded[k] = append(c.folded[k], p)
			}
		}
	}
	add := func(k, l string, r bool) bool {
		switch {
		case k == "" || k == kind && l == link && r == raw:
		case kind == "":
			kind, link, raw = k, l, r
		case k == TypeSymlink || kind == TypeSymlink:
			return false
		case k == TypeDir:
			kind = k
		}
		return true
	}
	for _, p := range c.folded[foldKey(q)] {
		if p != q && !add(c.merged(p)) {
			return "", "", false, false
		}
	}
	if k, l := c.h.foldedEntry(q); !add(k, l, false) {
		return "", "", false, false
	}
	return kind, link, raw, true
}

// merged gives the type of the entry q in the view of the host after an
// apply of all changes: the upper entry, else the host entry. It gives ""
// when there is no entry. For a symbolic link, it gives the target, and
// tells if the upper entry has RawName.
func (c *comparer) merged(q string) (kind, link string, raw bool) {
	if e, ok := c.ents[q]; ok && !c.info[q].skipped {
		switch e.Type {
		case guestproto.ReviewDirectory:
			return TypeDir, "", false
		case guestproto.ReviewSymlink:
			return TypeSymlink, e.Link, c.info[q].raw
		case guestproto.ReviewWhiteout:
			return "", "", false
		}
		return TypeFile, "", false
	}
	if windowsNames && badWindowsPath(q) {
		// The host cannot have the entry.
		return "", "", false
	}
	// A host entry under an opaque upper folder is not in the view.
	for a := parentPath(q); a != ""; a = parentPath(a) {
		if _, ok := c.ents[a]; ok {
			if c.info[a].hideLower {
				return "", "", false
			}
			break
		}
	}
	fi, err := c.h.lstat(q)
	if err != nil || fi == nil {
		return "", "", false
	}
	switch m := fi.Mode(); {
	case m.IsDir():
		return TypeDir, "", false
	case realpath.MayLink(m):
		link, err := c.h.readlink(q)
		if err != nil && m&fs.ModeSymlink == 0 {
			// An irregular entry of Windows that is not a junction.
			break
		}
		if err != nil {
			// The check cannot see the target, so it refuses the link.
			return TypeSymlink, "/", false
		}
		return TypeSymlink, link, false
	}
	return TypeFile, "", false
}

// hostFS reads the host workspace through an os.Root. It never follows a
// symbolic link in a parent folder. On a host that ignores case (caseFold),
// lstat and isDir find an entry only by the name that the host folder
// lists. Without this rule, Compare takes the host file "x" for the sandbox
// file "X". A rename of "x" to "X" in the sandbox then looks like only a
// removal of "x".
type hostFS struct {
	ctx    context.Context
	root   *os.Root
	dirs   map[string]bool
	names  map[string]map[string]bool
	budget int64
}

// newHostFS gives a hostFS for root.
func newHostFS(ctx context.Context, root *os.Root) *hostFS {
	return &hostFS{ctx: ctx, root: root, dirs: map[string]bool{"": true}, names: map[string]map[string]bool{}, budget: MaxHostHashBytes}
}

// osPath converts a relative path to the form of os.Root.
func osPath(p string) string {
	if p == "" {
		return "."
	}
	return filepath.FromSlash(p)
}

// isDir tells if the host has a real folder at p, with real folders as
// parents. A symbolic link is not a real folder.
func (h *hostFS) isDir(p string) (bool, error) {
	if ok, seen := h.dirs[p]; seen {
		return ok, nil
	}
	ok, err := h.isDir(parentPath(p))
	if err != nil || !ok {
		h.dirs[p] = false
		return false, err
	}
	fi, err := h.root.Lstat(osPath(p))
	switch {
	case notExist(err):
		ok = false
	case err != nil:
		return false, hostError("stat", p, err)
	default:
		if ok = fi.IsDir(); ok {
			if ok, err = h.exact(p); err != nil {
				return false, err
			}
		}
	}
	h.dirs[p] = ok
	return ok, nil
}

// exact tells if the host entry at p, which exists, has the name of p. It
// is always true on a host that does not ignore case. A name with another
// Unicode form is the same name, because HFS+ changes the form of a name.
// When the daemon cannot read the folder, or the folder has too many names,
// exact cannot know the name and gives true.
func (h *hostFS) exact(p string) (bool, error) {
	if !caseFold {
		return true, nil
	}
	parent := parentPath(p)
	names, ok := h.names[parent]
	if !ok {
		list, truncated, err := h.readDir(parent)
		if err != nil && !errors.Is(err, fs.ErrPermission) {
			return false, err
		}
		if err == nil && !truncated {
			names = make(map[string]bool, len(list))
			for _, n := range list {
				names[norm.NFC.String(n)] = true
			}
		}
		h.names[parent] = names
	}
	return names == nil || names[norm.NFC.String(baseName(p))], nil
}

// foldedEntry gives the type of a host entry that the host finds at p only
// because it ignores case, and the target of a symbolic link. It gives ""
// when there is no such entry. The check of a link target must see such an
// entry, because the host follows it.
func (h *hostFS) foldedEntry(p string) (kind, link string) {
	if !caseFold || windowsNames && badWindowsPath(p) {
		return "", ""
	}
	for i, r := range p {
		if r != '/' {
			continue
		}
		if fi, err := h.root.Lstat(osPath(p[:i])); err != nil || !fi.IsDir() {
			return "", ""
		}
	}
	fi, err := h.root.Lstat(osPath(p))
	if err != nil {
		return "", ""
	}
	if known, err := h.lstat(p); err != nil || known != nil {
		return "", ""
	}
	switch m := fi.Mode(); {
	case m.IsDir():
		return TypeDir, ""
	case realpath.MayLink(m):
		if link, err = h.readlink(p); err != nil && m&fs.ModeSymlink == 0 {
			// An irregular entry of Windows that is not a junction.
			break
		}
		if err != nil {
			// The check cannot see the target, so it refuses the link.
			link = "/"
		}
		return TypeSymlink, link
	}
	return TypeFile, ""
}

// lstat gives the host entry at p. It gives nil when the host has no entry
// at p, or a parent of p is not a real folder.
func (h *hostFS) lstat(p string) (fs.FileInfo, error) {
	ok, err := h.isDir(parentPath(p))
	if err != nil || !ok {
		return nil, err
	}
	fi, err := h.lstatIn(p)
	if err != nil || fi == nil {
		return nil, err
	}
	if ok, err := h.exact(p); err != nil || !ok {
		return nil, err
	}
	return fi, nil
}

// lstatIn gives the host entry at p, whose parent is a real folder. It
// gives nil when the host has no entry at p.
func (h *hostFS) lstatIn(p string) (fs.FileInfo, error) {
	fi, err := h.root.Lstat(osPath(p))
	if notExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, hostError("stat", p, err)
	}
	return fi, nil
}

// readlink gives the target of the host link p.
func (h *hostFS) readlink(p string) (string, error) {
	link, err := h.root.Readlink(osPath(p))
	if err != nil {
		return "", hostError("read the link", p, err)
	}
	return filepath.ToSlash(link), nil
}

// readDir gives the names of the host folder p, sorted. p must be a real
// folder. It gives at most maxReadDir names. When the folder has more
// names, readDir gives the first ones that it reads, and truncated is true.
func (h *hostFS) readDir(p string) (names []string, truncated bool, err error) {
	f, err := h.root.Open(osPath(p))
	if notExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, hostError("open", p, err)
	}
	defer f.Close()
	for {
		if err := h.ctx.Err(); err != nil {
			return nil, false, err
		}
		batch, err := f.ReadDir(readDirBatch)
		for _, de := range batch {
			if len(names) == maxReadDir {
				truncated = true
				break
			}
			names = append(names, de.Name())
		}
		if truncated || errors.Is(err, io.EOF) || len(batch) == 0 {
			break
		}
		if err != nil {
			return nil, false, hostError("read the folder", p, err)
		}
	}
	slices.Sort(names)
	return names, truncated, nil
}

// hash gives the hex SHA-256 of the host file p with the information fi.
// It gives "" when the hash budget has ended, or when the file changed
// while hash read it.
func (h *hostFS) hash(p string, fi fs.FileInfo) (string, error) {
	if fi.Size() > h.budget {
		return "", nil
	}
	h.budget -= fi.Size()
	f, err := h.root.OpenFile(osPath(p), os.O_RDONLY, 0)
	if notExist(err) {
		return "", nil
	}
	if err != nil {
		return "", hostError("open", p, err)
	}
	defer f.Close()
	cur, err := f.Stat()
	if err != nil {
		return "", hostError("stat", p, err)
	}
	if !os.SameFile(fi, cur) || !cur.Mode().IsRegular() {
		return "", nil
	}
	sum := sha256.New()
	n, err := copyCtx(h.ctx, sum, f, fi.Size()+1)
	if err != nil {
		return "", hostError("read", p, err)
	}
	if n != fi.Size() {
		return "", nil
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// readHost reads the host file p, at most max bytes. It gives the content,
// or nil and false when the file is larger than max, is not a regular file
// now, or the daemon cannot read it.
func (h *hostFS) readHost(p string, max int64) ([]byte, bool, error) {
	ok, err := h.isDir(parentPath(p))
	if err != nil || !ok {
		return nil, false, err
	}
	fi, err := h.lstatIn(p)
	if err != nil || fi == nil || !fi.Mode().IsRegular() || fi.Size() > max {
		return nil, false, err
	}
	f, err := h.root.OpenFile(osPath(p), os.O_RDONLY, 0)
	if errors.Is(err, fs.ErrPermission) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, hostError("open", p, err)
	}
	defer f.Close()
	cur, err := f.Stat()
	if err != nil {
		return nil, false, hostError("stat", p, err)
	}
	if !os.SameFile(fi, cur) || !cur.Mode().IsRegular() {
		return nil, false, nil
	}
	var b bytes.Buffer
	n, err := copyCtx(h.ctx, &b, f, max+1)
	if err != nil {
		return nil, false, hostError("read", p, err)
	}
	if n > max {
		return nil, false, nil
	}
	return b.Bytes(), true, nil
}

// copyChunk is the size of each read of copyCtx.
const copyChunk = 256 << 10

// copyCtx copies at most n bytes from r to w. It stops at the end of r, and
// when ctx ends. It gives the number of bytes that it copied.
func copyCtx(ctx context.Context, w io.Writer, r io.Reader, n int64) (int64, error) {
	var done int64
	for done < n {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		c, err := io.CopyN(w, r, min(n-done, copyChunk))
		done += c
		if errors.Is(err, io.EOF) {
			return done, nil
		}
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// notExist tells if err means that the entry does not exist.
func notExist(err error) bool {
	return err != nil && errors.Is(err, fs.ErrNotExist)
}

// hostError gives an error of a host operation on the path p. It does not
// quote the path of the workspace.
func hostError(op, p string, err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	return fmt.Errorf("%s %s in the host workspace: %w", op, quote(p), err)
}
