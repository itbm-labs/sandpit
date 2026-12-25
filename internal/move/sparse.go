package move

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

// Extent is a range of a disk image that can hold data.
type Extent struct {
	// Offset is the start of the extent in the image.
	Offset int64
	// Size is the number of bytes of the extent.
	Size int64
}

// scanBuf is the size of the buffer of zeroRanges and WriteSparse. It is a
// multiple of ExtentAlign.
const scanBuf = 1 << 20

// zeroBlock is one block of zeros.
var zeroBlock [ExtentAlign]byte

// isZero tells if b has only zero bytes. b has at most ExtentAlign bytes.
func isZero(b []byte) bool { return bytes.Equal(b, zeroBlock[:len(b)]) }

// Extents calls fn for each extent of the regular file f that can hold
// data, in rising order. Each extent starts on a multiple of ExtentAlign,
// and it ends on a multiple of ExtentAlign or at the end of the file. The
// extents do not overlap and do not touch: Extents joins adjacent ranges.
// The ranges between the extents read as zeros.
//
// On Linux and FreeBSD, Extents asks the file system for the data ranges
// (SEEK_DATA and SEEK_HOLE). When the file system cannot tell, and on macOS
// and Windows, it reads the file and skips the blocks of ExtentAlign bytes
// that have only zeros. An extent can have zero blocks inside it.
//
// The file must not change while Extents reads it. An error of fn stops
// Extents and is returned as it is.
func Extents(f *os.File, fn func(Extent) error) error {
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("move: read the disk image: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return errors.New("move: the disk image is not a regular file")
	}
	j := &joiner{size: fi.Size(), fn: fn}
	if err := dataRanges(f, fi.Size(), j.add); err != nil {
		return err
	}
	return j.flush()
}

// joiner aligns ranges to ExtentAlign and joins the ranges that overlap
// or touch.
type joiner struct {
	size     int64
	fn       func(Extent) error
	off, end int64
	have     bool
}

// add takes the next range [off, end). The ranges come in rising order.
func (j *joiner) add(off, end int64) error {
	if off < 0 || end <= off || end > j.size || (j.have && off < j.off) {
		return fmt.Errorf("move: the file system gave a bad data range %d to %d", off, end)
	}
	off -= off % ExtentAlign
	if r := end % ExtentAlign; r != 0 {
		end = min(end+ExtentAlign-r, j.size)
	}
	if j.have && off <= j.end {
		j.end = max(j.end, end)
		return nil
	}
	if err := j.flush(); err != nil {
		return err
	}
	j.off, j.end, j.have = off, end, true
	return nil
}

// flush gives the pending extent to fn.
func (j *joiner) flush() error {
	if !j.have {
		return nil
	}
	j.have = false
	return j.fn(Extent{Offset: j.off, Size: j.end - j.off})
}

// zeroRanges reads the first size bytes of r and calls add for each run of
// blocks of ExtentAlign bytes that are not all zeros. The last block can
// be shorter.
func zeroRanges(r io.ReaderAt, size int64, add func(off, end int64) error) error {
	buf := make([]byte, scanBuf)
	start := int64(-1)
	for pos := int64(0); pos < size; {
		n := int(min(int64(len(buf)), size-pos))
		got, err := r.ReadAt(buf[:n], pos)
		if got < n {
			if err == nil || errors.Is(err, io.EOF) {
				err = errors.New("the file is shorter than its size")
			}
			return fmt.Errorf("move: read the disk image: %w", err)
		}
		for i := 0; i < n; i += ExtentAlign {
			b := buf[i:min(i+ExtentAlign, n)]
			off := pos + int64(i)
			switch zero := isZero(b); {
			case !zero && start < 0:
				start = off
			case zero && start >= 0:
				if err := add(start, off); err != nil {
					return err
				}
				start = -1
			}
		}
		pos += int64(n)
	}
	if start >= 0 {
		return add(start, size)
	}
	return nil
}

// WriteSparse copies exactly n bytes from r to dst at the offset off, but
// it does not write the blocks of ExtentAlign bytes that have only zeros.
// So the file stays sparse. The ranges that WriteSparse skips must already
// read as zeros: use a new file from CreateSparse, and write each range
// only one time. When r ends before n bytes, the error matches
// ErrTruncated.
func WriteSparse(dst io.WriterAt, off int64, r io.Reader, n int64) error {
	if off < 0 || n < 0 {
		return fmt.Errorf("move: bad range %d with %d bytes", off, n)
	}
	buf := make([]byte, min(int64(scanBuf), n))
	for pos := int64(0); pos < n; {
		want := int(min(int64(len(buf)), n-pos))
		got, err := io.ReadFull(r, buf[:want])
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return fmt.Errorf("%w: the disk data ends after %d of %d bytes", ErrTruncated, pos+int64(got), n)
		}
		if err != nil {
			return err
		}
		// Write each run of blocks that are not all zeros.
		write := func(from, to int) error {
			if _, err := dst.WriteAt(buf[from:to], off+pos+int64(from)); err != nil {
				return fmt.Errorf("move: write the disk image: %w", err)
			}
			return nil
		}
		start := -1
		for i := 0; i < want; i += ExtentAlign {
			switch zero := isZero(buf[i:min(i+ExtentAlign, want)]); {
			case !zero && start < 0:
				start = i
			case zero && start >= 0:
				if err := write(start, i); err != nil {
					return err
				}
				start = -1
			}
		}
		if start >= 0 {
			if err := write(start, want); err != nil {
				return err
			}
		}
		pos += int64(want)
	}
	return nil
}

// CreateSparse makes the new file p with mode 0600 and the length size,
// and returns it open for reading and writing. The file has no allocated
// blocks, so it reads as zeros. On Windows, the file gets the sparse mark
// of NTFS first. CreateSparse fails when p exists, also when p is a
// symbolic link. After an error, p does not exist.
func CreateSparse(p string, size int64) (*os.File, error) {
	if size < 0 {
		return nil, fmt.Errorf("move: bad disk image size %d", size)
	}
	f, err := createNoFollow(p)
	if err != nil {
		return nil, fmt.Errorf("move: create the disk image: %w", err)
	}
	if err := setSparse(f); err != nil {
		f.Close()
		os.Remove(p)
		return nil, fmt.Errorf("move: make the disk image a sparse file: %w", err)
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		os.Remove(p)
		return nil, fmt.Errorf("move: set the size of the disk image: %w", err)
	}
	return f, nil
}
