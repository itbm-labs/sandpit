package cover

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// Options are the options of a Keeper.
type Options struct {
	// Watch looks again when something changes in a folder of a path. It
	// uses inotify, so it does not see a change of the host in virtio-fs.
	Watch bool
	// Poll is the longest time between two looks. 0 means 30 s.
	Poll time.Duration
	// Revalidate makes the kernel ask the file system for each name. See
	// Cover.Ensure.
	Revalidate bool
	// Stop ends Run when it is readable or closed at its other end. -1 is
	// no stop.
	Stop int
	// Log gets a line about a mount that Run made again, and about an
	// error. An error that stays gives one line. Log must not be nil.
	Log func(format string, args ...any)
}

const (
	defaultPoll = 30 * time.Second
	// maxWatches is the number of inotify watches at which the Keeper
	// removes the watches of folders that are not on a path now.
	maxWatches = 1024
	// watchMask tells a new name in a folder. A name that goes away needs no
	// look, because then nothing is there to hide.
	watchMask = unix.IN_CREATE | unix.IN_MOVED_TO | unix.IN_ONLYDIR
)

// Keeper keeps shadows over their paths.
type Keeper struct {
	covers []*Cover
	o      Options
	// inotify and mounts are file descriptors, or -1.
	inotify, mounts int
	// watches are the watches of the last look at all paths, and seen
	// those of this look.
	watches, seen map[int]bool
	// errs has the last error of each path.
	errs map[*Cover]string
}

// NewKeeper returns a Keeper. It opens all files that Run needs, so that
// the caller can restrict itself after the call.
func NewKeeper(covers []*Cover, o Options) (*Keeper, error) {
	if o.Poll <= 0 {
		o.Poll = defaultPoll
	}
	k := &Keeper{covers: covers, o: o, inotify: -1, mounts: -1, watches: map[int]bool{}, errs: map[*Cover]string{}}
	if o.Watch {
		fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
		if err != nil {
			return nil, fmt.Errorf("inotify: %w", err)
		}
		k.inotify = fd
	}
	// The kernel tells a change of the mount tree on this file, also when it
	// removes a mount because its mount point is gone.
	fd, err := unix.Open("/proc/self/mountinfo", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		k.Close()
		return nil, fmt.Errorf("open /proc/self/mountinfo: %w", err)
	}
	k.mounts = fd
	return k, nil
}

// Close closes the files of the Keeper and of its covers. The mounts stay.
func (k *Keeper) Close() {
	for _, fd := range []int{k.inotify, k.mounts} {
		if fd >= 0 {
			unix.Close(fd)
		}
	}
	k.inotify, k.mounts = -1, -1
	for _, c := range k.covers {
		c.Close()
	}
}

// Look looks at each path one time and mounts the shadows that are not
// there. It returns the errors of all paths.
func (k *Keeper) Look() error {
	_, err := k.look()
	return err
}

// look is Look, and gives the paths at which it made a mount.
func (k *Keeper) look() (mounted []string, err error) {
	var visit func(int)
	if k.inotify >= 0 {
		k.seen = map[int]bool{}
		visit = k.watch
	}
	for _, c := range k.covers {
		st, cerr := c.Ensure(k.o.Revalidate, visit)
		if st == Mounted {
			mounted = append(mounted, c.Path())
		}
		text := ""
		if cerr != nil {
			cerr = fmt.Errorf("%q: %w", c.Path(), cerr)
			err = errors.Join(err, cerr)
			text = cerr.Error()
		}
		if text != "" && text != k.errs[c] {
			k.o.Log("cannot hide a path from the sandbox: %s", text)
		}
		k.errs[c] = text
	}
	if k.inotify >= 0 {
		k.trimWatches()
	}
	return mounted, err
}

// watch adds an inotify watch for the folder dir. A folder that has a watch
// keeps it. With no watch, the poll still finds a change.
func (k *Keeper) watch(dir int) {
	wd, err := unix.InotifyAddWatch(k.inotify, "/proc/self/fd/"+strconv.Itoa(dir), watchMask)
	if err == nil {
		k.watches[wd], k.seen[wd] = true, true
	}
}

// trimWatches removes the watches of the folders that are not on a path now,
// when there are many.
func (k *Keeper) trimWatches() {
	if len(k.watches) <= maxWatches {
		return
	}
	for wd := range k.watches {
		if !k.seen[wd] {
			_, _ = unix.InotifyRmWatch(k.inotify, uint32(wd))
			delete(k.watches, wd)
		}
	}
}

// Run looks at the paths again and again until the stop. It looks after a
// change in a folder of a path, after a change of the mount tree, and after
// the time Options.Poll.
func (k *Keeper) Run() error {
	buf := make([]byte, 16<<10)
	for {
		mounted, _ := k.look()
		for _, p := range mounted {
			k.o.Log("%q was replaced on the host; it is hidden from the sandbox again", p)
		}
		stop, err := k.wait(buf)
		if err != nil || stop {
			return err
		}
	}
}

// wait waits for a reason to look again.
func (k *Keeper) wait(buf []byte) (stop bool, err error) {
	fds := []unix.PollFd{
		{Fd: int32(k.o.Stop), Events: unix.POLLIN},
		{Fd: int32(k.inotify), Events: unix.POLLIN},
		{Fd: int32(k.mounts), Events: unix.POLLPRI},
	}
	// poll ignores an entry with a negative file descriptor.
	if _, err := unix.Poll(fds, int(k.o.Poll/time.Millisecond)); err != nil && !errors.Is(err, unix.EINTR) {
		return false, fmt.Errorf("poll: %w", err)
	}
	if fds[0].Revents != 0 {
		return true, nil
	}
	if fds[1].Revents != 0 {
		// The events only tell that something changed. The look finds what.
		for {
			n, err := unix.Read(k.inotify, buf)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil || n <= 0 {
				break
			}
		}
	}
	return false, nil
}
