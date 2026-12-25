// Package daemonlog holds the log file of sandpitd: the daemon writes it
// with File, which limits its size, and "sandpit daemon logs" reads it with
// Files and shows it with Formatter.
//
// The log has one JSON record on each line. A line that is not JSON comes
// from stderr of sandpitd: "sandpit daemon start" and launchd send stderr
// to the same file, for example for a panic.
package daemonlog

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
)

// StopError is the message of the record that sandpitd writes when it stops
// with an error. The attribute "error" has the error.
const StopError = "sandpitd stops with an error"

const (
	// DefaultMaxBytes is the size at which the log rotates.
	DefaultMaxBytes = 10 << 20
	// keep is the number of old files: <log>.1 is the newest one.
	keep = 2
)

// File is the open log file. It is safe for concurrent use.
//
// A rotation copies the log to <log>.1 and then empties the log. It does
// not rename the log, because other programs also have it open: stderr of
// sandpitd is this file when the CLI or launchd started it. All of them
// append, so they write to the empty file next. On Windows, a file that
// another handle has open cannot get another name.
type File struct {
	path string
	max  int64

	mu sync.Mutex
	f  *os.File
	// size is the size of the file, without what other programs write.
	size int64
	// limit is the size at which the next write rotates the log, or 0
	// before StartRotation.
	limit int64
}

// Open opens the log file at path for append, with mode 0600. The log does
// not rotate before StartRotation. maxBytes is the size at which it
// rotates; 0 means DefaultMaxBytes.
func Open(path string, maxBytes int64) (*File, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	l := &File{path: path, max: maxBytes}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

// open opens the file. The caller holds l.mu, or no other goroutine has l.
func (l *File) open() error {
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open the daemon log: %w", err)
	}
	// The file can be older, with a wider mode.
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return fmt.Errorf("set the mode of the daemon log: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return fmt.Errorf("open the daemon log: %w", err)
	}
	if l.f != nil {
		l.f.Close()
	}
	l.f, l.size = f, fi.Size()
	return nil
}

// StartRotation starts the rotation of the log, and rotates a log that is
// already too large. Call it only in the one daemon of the user: a second
// sandpitd also opens the log, to tell why it stops.
func (l *File) StartRotation() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return
	}
	l.limit = l.max
	if fi, err := l.f.Stat(); err == nil {
		l.size = fi.Size()
	}
	if l.size >= l.limit {
		l.rotate()
	}
}

// Write appends p, one or more full lines, to the log.
func (l *File) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return 0, os.ErrClosed
	}
	if l.limit > 0 && l.size > 0 && l.size+int64(len(p)) > l.limit {
		l.rotate()
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

// Close closes the log file.
func (l *File) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// rotate moves the content of the log to <log>.1. The caller holds l.mu.
// When it fails, for example with a full disk, the log grows, and a later
// write tries again. At two times the maximum size, the log starts again
// with no copy.
func (l *File) rotate() {
	// A user or a log tool can have moved the file away.
	if cur, err := os.Stat(l.path); err != nil || !l.same(cur) {
		if l.open() == nil {
			l.limit = l.max
			if l.size < l.limit {
				return
			}
		}
	}
	err := l.copyOld()
	if err == nil || l.size >= 2*l.max {
		err = os.Truncate(l.path, 0)
	}
	if err != nil {
		l.limit = l.size + l.max/8
		return
	}
	l.size, l.limit = 0, l.max
}

func (l *File) same(fi os.FileInfo) bool {
	own, err := l.f.Stat()
	return err == nil && os.SameFile(own, fi)
}

// copyOld copies the log to <log>.1, and moves the older files one number
// up.
func (l *File) copyOld() error {
	src, err := os.Open(l.path)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp := l.path + ".tmp"
	dst, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	for i := keep; i > 1; i-- {
		if err := os.Rename(oldName(l.path, i-1), oldName(l.path, i)); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(tmp)
			return err
		}
	}
	return os.Rename(tmp, oldName(l.path, 1))
}

func oldName(path string, i int) string { return path + "." + strconv.Itoa(i) }

// Files returns the files of the log at path that exist, the oldest one
// first.
func Files(path string) []string {
	var out []string
	for i := keep; i >= 0; i-- {
		name := path
		if i > 0 {
			name = oldName(path, i)
		}
		if fi, err := os.Stat(name); err == nil && fi.Mode().IsRegular() {
			out = append(out, name)
		}
	}
	return out
}
