//go:build linux

package main

import (
	"fmt"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// dropCache asks the kernel to drop the file at path from its page cache.
func dropCache(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}

// inotifyMask is the set of events that inotify-server watches.
const inotifyMask = unix.IN_CREATE | unix.IN_ATTRIB | unix.IN_CLOSE_WRITE | unix.IN_MODIFY | unix.IN_MOVED_TO

// inotifyEvent is one event of a file in the watched folder.
type inotifyEvent struct {
	name string
	mask uint32
}

// inotifyWaiter waits for an inotify event of the file.
type inotifyWaiter struct {
	events chan inotifyEvent
}

func newInotifyWaiter(dir string) (waiter, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("inotify_init1: %w", err)
	}
	if _, err := unix.InotifyAddWatch(fd, dir, inotifyMask|unix.IN_ONLYDIR); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("watch %s: %w", dir, err)
	}
	w := &inotifyWaiter{events: make(chan inotifyEvent, 4096)}
	go w.read(fd)
	return w, nil
}

// read sends the events of the inotify instance fd to w.events. When the
// channel is full, it drops events.
func (w *inotifyWaiter) read(fd int) {
	buf := make([]byte, 64<<10)
	for {
		n, err := unix.Read(fd, buf)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n <= 0 {
			close(w.events)
			return
		}
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
			end := off + unix.SizeofInotifyEvent + int(ev.Len)
			if end > n {
				break
			}
			name := buf[off+unix.SizeofInotifyEvent : end]
			for len(name) > 0 && name[len(name)-1] == 0 {
				name = name[:len(name)-1]
			}
			select {
			case w.events <- inotifyEvent{name: string(name), mask: ev.Mask}:
			default:
			}
			off = end
		}
	}
}

// prepare drops the events that came before, for other files.
func (w *inotifyWaiter) prepare(string) {
	for {
		select {
		case <-w.events:
		default:
			return
		}
	}
}

func (w *inotifyWaiter) wait(name string) (string, bool) {
	t := time.NewTimer(waitTimeout)
	defer t.Stop()
	for {
		select {
		case ev, ok := <-w.events:
			if !ok {
				return "", false
			}
			if ev.name == name {
				return fmt.Sprintf("%#x", ev.mask), true
			}
		case <-t.C:
			return "", false
		}
	}
}
