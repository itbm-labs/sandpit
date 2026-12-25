package fsevents

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Limits and times of a Watch.
const (
	// Window is the time that a Watch collects events before Next gives
	// them as one batch.
	Window = 50 * time.Millisecond
	// MaxWindow is this time in a burst of events, for example while a
	// program installs packages. The window doubles after each batch with
	// burstEvents or more. More events of one path then become one event,
	// and a batch changes a folder only one time.
	MaxWindow = time.Second
	// burstEvents is the number of waiting events that makes the next window
	// longer. burstFull is the number that ends the wait in a burst.
	burstEvents = 128
	burstFull   = 1024
	// MaxBatch is the largest number of events that Next returns. The guest
	// replays such a batch in less time than EchoWindow, so that the echo
	// comes while the Watch still knows its paths.
	MaxBatch = 256
	// MaxPending is the largest number of paths that wait in a Watch. One
	// more path replaces all waiting events with one FSOverflow event.
	MaxPending = 4096
	// EchoWindow is the time after Replayed, and then after Acked, in which
	// a host attrib event on a replayed path is an echo of the replay. The
	// Watch drops it.
	EchoWindow = 2 * time.Second
	// DefaultMaxWatches is the watch cap that a MaxWatches of zero gives.
	// It is the same as the default of the file_events.max_watches
	// setting.
	DefaultMaxWatches = 65536
	// MaxRoots is the largest number of roots of a Watch, because
	// guestproto.FSEvent.Root is a uint16.
	MaxRoots = 1 << 16
)

// ErrUnsupported is returned by New on an OS that has no file event
// source yet.
var ErrUnsupported = errors.New("host file events are not supported on this OS")

// ErrClosed is returned by Next after Close of the Watch or of its Source.
var ErrClosed = errors.New("the file event watch is closed")

// Source gives host file events. One Source serves all sandboxes of the
// daemon. On Linux it uses one inotify instance for all of them.
type Source interface {
	// Watch starts to watch the roots of one sandbox. It returns when the
	// watches of all folders are in place, so that a change after the
	// return gives an event.
	Watch(opts Options) (*Watch, error)
	// Close stops all watches of the Source. Next of each Watch then
	// returns ErrClosed.
	Close() error
}

// Options tell a Source what to watch for one sandbox.
type Options struct {
	// Roots are the host folders to watch. guestproto.FSEvent.Root is an
	// index in this list. Give the same list, as guest paths, in
	// guestproto.Request.Roots. Do not give read-only mounts: the guest
	// cannot replay an event in them.
	Roots []Root
	// MaxWatches is the largest number of folders that the Watch
	// watches. Zero gives DefaultMaxWatches. The Source also uses a
	// quarter of the host limit /proc/sys/fs/inotify/max_user_watches
	// when that is lower. When a folder is over the cap, the Watch does
	// not watch it, and Limited tells true.
	MaxWatches int
	// OnLimit is called one time, in its own goroutine, when the Watch
	// gets to its cap. It can be nil.
	OnLimit func()
}

// Root is one host folder of a Watch, usually the source of a mount.
type Root struct {
	// Path is the absolute host path of the folder.
	Path string
	// Exclude are the folders under Path that the Watch does not watch,
	// relative to Path with "/" between the names, for example
	// "node_modules". Give the shadow folders here, and the guest paths
	// of other mounts under this root. The Watch gives no event for an
	// excluded folder or for the files in it.
	Exclude []string
}

// rootSpec is a checked Root.
type rootSpec struct {
	path    string
	exclude map[string]bool
	// gitDir tells that the root itself is a ".git" folder.
	gitDir bool
}

// checkOptions checks opts and returns the roots and the watch cap.
// hostLimit is the host max_user_watches, or 0 when it is not known.
func checkOptions(opts Options, hostLimit int) ([]rootSpec, int, error) {
	if len(opts.Roots) == 0 {
		return nil, 0, errors.New("file events: no roots to watch")
	}
	if len(opts.Roots) > MaxRoots {
		return nil, 0, fmt.Errorf("file events: %d roots is more than the limit of %d", len(opts.Roots), MaxRoots)
	}
	if opts.MaxWatches < 0 {
		return nil, 0, fmt.Errorf("file events: the watch cap %d is less than zero", opts.MaxWatches)
	}
	limit := opts.MaxWatches
	if limit == 0 {
		limit = DefaultMaxWatches
	}
	if hostLimit > 0 {
		limit = min(limit, max(1, hostLimit/4))
	}
	roots := make([]rootSpec, len(opts.Roots))
	for i, r := range opts.Roots {
		if !filepath.IsAbs(r.Path) {
			return nil, 0, fmt.Errorf("file events: root %d is not an absolute path", i)
		}
		rs := rootSpec{
			path:    filepath.Clean(r.Path),
			exclude: map[string]bool{},
			gitDir:  filepath.Base(r.Path) == ".git",
		}
		for _, e := range r.Exclude {
			c := path.Clean(filepath.ToSlash(e))
			if e == "" || c == "." || !filepath.IsLocal(filepath.FromSlash(c)) {
				return nil, 0, fmt.Errorf("file events: the excluded folder %q of root %d is not a path under the root", e, i)
			}
			rs.exclude[c] = true
		}
		roots[i] = rs
	}
	return roots, limit, nil
}

// excluded tells if rel or a folder above it is excluded. rel is relative
// to the root, and "" is the root itself.
func (r *rootSpec) excluded(rel string) bool {
	if len(r.exclude) == 0 || rel == "" {
		return false
	}
	for i := 0; i < len(rel); i++ {
		if rel[i] == '/' && r.exclude[rel[:i]] {
			return true
		}
	}
	return r.exclude[rel]
}

// skipDir tells if the Watch must not watch the folder rel: an excluded
// folder, or the object store of a Git directory. Git writes many files in
// .git/objects, and file watchers do not need them.
func (r *rootSpec) skipDir(rel string) bool {
	if r.excluded(rel) {
		return true
	}
	parent, name := splitRel(rel)
	if name != "objects" {
		return false
	}
	if r.gitDir {
		return true
	}
	for _, c := range strings.Split(parent, "/") {
		if c == ".git" {
			return true
		}
	}
	return false
}

// joinRel joins a folder (relative to the root, "" for the root) and a
// name.
func joinRel(rel, name string) string {
	if rel == "" {
		return name
	}
	return rel + "/" + name
}

// splitRel splits rel into its folder ("" for the root) and its last name.
func splitRel(rel string) (string, string) {
	i := strings.LastIndexByte(rel, '/')
	if i < 0 {
		return "", rel
	}
	return rel[:i], rel[i+1:]
}

// eventPath returns the FSEvent.Path of rel. The root itself is ".".
func eventPath(rel string) string {
	if rel == "" {
		return "."
	}
	return rel
}

// childPath returns the path of the entry name in the folder rel. ok is
// false when the entry cannot have its own event: a name that is not
// valid UTF-8, a name with "/" or NUL, or a path longer than
// guestproto.MaxFSPath. The caller then gives an event for the folder
// rel.
func childPath(rel, name string) (p string, ok bool) {
	if name == "" || name == "." || name == ".." || !utf8.ValidString(name) || strings.ContainsAny(name, "/\x00") {
		return "", false
	}
	p = joinRel(rel, name)
	if len(p) > guestproto.MaxFSPath {
		return "", false
	}
	return p, true
}

// parentEvent is the event for the folder rel when an entry in it cannot
// have its own event.
func parentEvent(root uint16, rel string) guestproto.FSEvent {
	return guestproto.FSEvent{Root: root, Path: eventPath(rel), Kind: guestproto.FSWrite, Dir: true}
}
