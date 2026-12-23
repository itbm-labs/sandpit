package sinks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// The JSON lines sink (type jsonl) writes one record on each line of a
// file. When the file would grow past maxJSONLFile bytes, the sink renames
// it to the path with ".1" at the end (in place of an older file of that
// name) and starts a new file. When another program renames or removes
// the file, for example logrotate, the sink sees it at the next batch and
// makes a new file.

// maxJSONLFile is the size at which the sink rotates the file.
const maxJSONLFile = 64 << 20

// jsonlSender is the Sender of a jsonl sink.
type jsonlSender struct {
	path string
	// max is the size at which the sender rotates the file.
	max int64

	f    *os.File
	size int64
	// newline tells that the file does not end with a line break, so
	// that the next write must start with one.
	newline bool
	buf     bytes.Buffer
}

// newJSONL makes the sender of a jsonl sink. It opens the file at the
// first send.
func newJSONL(s Spec) (Sender, error) {
	if !filepath.IsAbs(s.Path) {
		return nil, errors.New("the path of a jsonl sink must be absolute")
	}
	return &jsonlSender{path: filepath.Clean(s.Path), max: maxJSONLFile}, nil
}

// Send writes the records, one on each line. On an error, it closes the
// file, and the next send opens it again.
func (j *jsonlSender) Send(_ context.Context, batch []Record) (int, error) {
	if err := j.check(); err != nil {
		return 0, err
	}
	sent := 0
	rotated := false
	for sent < len(batch) {
		// Write as many records as fit before the size limit, in one
		// write. An empty file takes at least one record, and so does a
		// file that this send made with a rotation.
		j.buf.Reset()
		lead := j.newline
		if lead {
			j.buf.WriteByte('\n')
		}
		n := 0
		for _, r := range batch[sent:] {
			fits := j.size+int64(j.buf.Len()+len(r.JSON)+1) <= j.max
			if !fits && (n > 0 || j.size > 0 && !rotated) {
				break
			}
			j.buf.Write(r.JSON)
			j.buf.WriteByte('\n')
			n++
		}
		if n > 0 {
			w, err := j.f.Write(j.buf.Bytes())
			j.size += int64(w)
			if err != nil {
				// Count the records that the write completed, so that
				// the next send does not write them again.
				done, off := 0, 0
				if lead {
					off = 1
				}
				for _, r := range batch[sent : sent+n] {
					off += len(r.JSON) + 1
					if off > w {
						break
					}
					done++
				}
				j.drop()
				return sent + done, fmt.Errorf("write of the events file: %w", err)
			}
			j.newline = false
			sent += n
		}
		if sent < len(batch) {
			if err := j.rotate(); err != nil {
				return sent, err
			}
			rotated = true
		}
	}
	return sent, nil
}

// check opens the file when it is not open, or when another program moved
// or removed it.
func (j *jsonlSender) check() error {
	if j.f != nil {
		fi, err := os.Stat(j.path)
		cur, err2 := j.f.Stat()
		if err == nil && err2 == nil && os.SameFile(fi, cur) {
			return nil
		}
		j.drop()
	}
	return j.open()
}

// open opens the file for append, and makes it and its folder when they
// do not exist. A new file gets mode 0600, and a new folder 0700.
func (j *jsonlSender) open() error {
	if err := os.MkdirAll(filepath.Dir(j.path), 0o700); err != nil {
		return fmt.Errorf("make the folder of the events file: %w", err)
	}
	// Refuse a path that is not a regular file before the open: an open
	// for write of a named pipe with no reader waits for a reader, and
	// then the worker of the sink cannot stop.
	if fi, err := os.Stat(j.path); err == nil && !fi.Mode().IsRegular() {
		return errors.New("the path of the events file is not a regular file")
	}
	f, err := os.OpenFile(j.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open the events file: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return fmt.Errorf("open the events file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return errors.New("the path of the events file is not a regular file")
	}
	j.f, j.size, j.newline = f, fi.Size(), false
	if j.size > 0 {
		j.newline = !endsWithNewline(j.path, j.size)
	}
	return nil
}

// endsWithNewline tells if the last byte of the file at path is a line
// break. When it cannot read the file, it returns true, so that the sink
// does not add an empty line.
func endsWithNewline(path string, size int64) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	var b [1]byte
	if _, err := f.ReadAt(b[:], size-1); err != nil && !errors.Is(err, io.EOF) {
		return true
	}
	return b[0] == '\n'
}

// rotate renames the file to the path with ".1" at the end, and opens a
// new file with the mode of the old file.
func (j *jsonlSender) rotate() error {
	var mode os.FileMode = 0o600
	if fi, err := j.f.Stat(); err == nil {
		mode = fi.Mode().Perm() & 0o666
	}
	j.drop()
	if err := os.Rename(j.path, j.path+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("rotate the events file: %w", err)
	}
	if err := j.open(); err != nil {
		return err
	}
	if j.size == 0 && mode != 0o600 {
		// The file is new: give it the mode of the old file, so that a
		// program that reads the file can read the new file too.
		if err := j.f.Chmod(mode); err != nil {
			return fmt.Errorf("set the mode of the events file: %w", err)
		}
	}
	return nil
}

// drop closes the file.
func (j *jsonlSender) drop() {
	if j.f != nil {
		j.f.Close()
		j.f = nil
	}
}

// Close closes the file.
func (j *jsonlSender) Close() error {
	if j.f == nil {
		return nil
	}
	err := j.f.Close()
	j.f = nil
	return err
}
