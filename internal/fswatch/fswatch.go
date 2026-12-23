// Package fswatch gives the names of changed files to a program that also
// adds and removes watches in the same goroutine.
//
// It wraps fsnotify, for one reason. On Windows, one thread of fsnotify
// sends the events and also does the work of Add and Remove. It has room
// for only a few events. A goroutine that reads the events and calls Add
// can thus wait for ever: Add waits for the thread, and the thread waits
// until the goroutine reads an event. A Watcher always reads the events,
// so its Add and Remove never wait for the caller.
package fswatch

import (
	"errors"
	"sync"

	"github.com/fsnotify/fsnotify"
)

// maxNames limits the names that a Watcher keeps between two calls of
// Take.
const maxNames = 4096

// ErrTooMany is the error of Take when more names changed than a Watcher
// keeps.
var ErrTooMany = errors.New("too many file events")

// Watcher watches folders. All methods work on a nil Watcher, which has no
// events.
type Watcher struct {
	fw   *fsnotify.Watcher
	wake chan struct{}
	done chan struct{}

	mu    sync.Mutex
	names map[string]struct{}
	err   error
}

// New makes a Watcher with no watches. Call Close to end it.
func New() (*Watcher, error) {
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &Watcher{fw: fw, wake: make(chan struct{}, 1), done: make(chan struct{}), names: map[string]struct{}{}}
	go w.read()
	return w, nil
}

// read keeps the events until fsnotify closes its channels.
func (w *Watcher) read() {
	defer close(w.done)
	evc, errc := w.fw.Events, w.fw.Errors
	for evc != nil || errc != nil {
		select {
		case ev, ok := <-evc:
			if !ok {
				evc = nil
				continue
			}
			w.add(ev.Name, nil)
		case err, ok := <-errc:
			if !ok {
				errc = nil
				continue
			}
			w.add("", err)
		}
	}
}

// add keeps one name or one error and wakes the reader.
func (w *Watcher) add(name string, err error) {
	w.mu.Lock()
	if err == nil {
		if _, ok := w.names[name]; !ok && len(w.names) >= maxNames {
			err = ErrTooMany
		} else {
			w.names[name] = struct{}{}
		}
	}
	if err != nil && w.err == nil {
		w.err = err
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Wake returns a channel that gets a value when Take has something new.
func (w *Watcher) Wake() <-chan struct{} {
	if w == nil {
		return nil
	}
	return w.wake
}

// Take returns the names that changed since the last call, in no order,
// and forgets them. An error tells that events are lost: the caller must
// check everything that it watches.
func (w *Watcher) Take() ([]string, error) {
	if w == nil {
		return nil, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	names := make([]string, 0, len(w.names))
	for n := range w.names {
		names = append(names, n)
	}
	clear(w.names)
	err := w.err
	w.err = nil
	return names, err
}

// Add watches the folder p, but not its subfolders. A second Add of a
// folder does nothing.
func (w *Watcher) Add(p string) error {
	if w == nil {
		return nil
	}
	return w.fw.Add(p)
}

// Remove ends the watch of p. When it returns with no error, the Watcher
// has no open handle on p.
func (w *Watcher) Remove(p string) error {
	if w == nil {
		return nil
	}
	return w.fw.Remove(p)
}

// List returns the watched paths, as Add got them.
func (w *Watcher) List() []string {
	if w == nil {
		return nil
	}
	return w.fw.WatchList()
}

// Close ends all watches.
func (w *Watcher) Close() error {
	if w == nil {
		return nil
	}
	err := w.fw.Close()
	<-w.done
	return err
}
