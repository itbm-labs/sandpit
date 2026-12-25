package diskcopy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/move"
)

// imageBlock is the size of the blocks that CopyImage compares.
const imageBlock = 1 << 20

// maxImage is the largest disk image: it limits the memory for the hashes.
const maxImage = 64 << 40

// CopyImage copies the disk image src to the new file dst. src must be a
// regular file. When the copy fails, it removes dst.
//
// With no clone and with o.Pause, the first pass keeps a hash of each block.
// In the pause, the second pass reads the blocks of src again and writes the
// ones that changed. So the pause has the time of one read of the data of
// src.
func CopyImage(ctx context.Context, src, dst string, o Options) (res Result, err error) {
	in, err := openImage(src)
	if err != nil {
		return res, err
	}
	defer in.Close()
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if _, err := os.Lstat(dst); err == nil {
		return res, fmt.Errorf("copy the disk image: %s exists", dst)
	}
	defer func() {
		if err != nil {
			os.Remove(dst)
		}
	}()
	res.Files = 1
	if !o.NoClone && CanClone(filepath.Dir(dst)) {
		done, err := cloneImagePaused(ctx, src, dst, o, &res)
		if err != nil || done {
			return res, err
		}
		// The source is on another file system than dst.
	}
	c := &imageCopy{ctx: ctx, in: in, buf: make([]byte, imageBlock), m: meter{fn: o.Progress}}
	if err := c.open(dst); err != nil {
		return res, err
	}
	defer func() {
		if cerr := c.out.Close(); err == nil {
			err = cerr
		}
	}()
	if o.Pause != nil {
		if err := c.pass(); err != nil {
			return res, err
		}
	}
	p, err := pause(ctx, o, &res)
	if err != nil {
		return res, err
	}
	defer p.end()
	if err := c.pass(); err != nil {
		return res, err
	}
	p.end()
	res.Bytes = c.m.n
	return res, c.out.Sync()
}

// cloneImagePaused clones src to dst in a pause. done is false when the
// file system cannot clone src to dst.
func cloneImagePaused(ctx context.Context, src, dst string, o Options, res *Result) (done bool, err error) {
	if o.Pause != nil {
		// Do not stop the sandbox for a clone that does not work.
		switch err := cloneImage(src, dst); {
		case errors.Is(err, errNoClone):
			return false, nil
		case err != nil:
			return false, err
		}
		if err := os.Remove(dst); err != nil {
			return false, err
		}
	}
	p, err := pause(ctx, o, res)
	if err != nil {
		return false, err
	}
	defer p.end()
	switch err := cloneImage(src, dst); {
	case errors.Is(err, errNoClone):
		return false, nil
	case err != nil:
		return false, err
	}
	p.end()
	f, err := openImage(dst)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if err := syncFile(f); err != nil {
		return false, err
	}
	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	res.Bytes, res.Cloned = fi.Size(), true
	return true, nil
}

// openImage opens the disk image p for reading. A symbolic link at p gives
// an error, as does each file that is not a regular file.
func openImage(p string) (*os.File, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	if fi.Size() > maxImage {
		return nil, fmt.Errorf("%s is too large", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	if now, err := f.Stat(); err != nil || !os.SameFile(fi, now) {
		f.Close()
		return nil, errors.Join(fmt.Errorf("%s changed", p), err)
	}
	return f, nil
}

// imageCopy is a copy of the data of a disk image.
type imageCopy struct {
	ctx  context.Context
	in   *os.File
	out  *os.File
	size int64
	seed maphash.Seed
	// sums has the hash of each block that the copy wrote. A block with no
	// data has the hash 0.
	sums []uint64
	buf  []byte
	m    meter
}

func (c *imageCopy) open(dst string) error {
	fi, err := c.in.Stat()
	if err != nil {
		return err
	}
	c.size = fi.Size()
	c.seed = maphash.MakeSeed()
	c.sums = make([]uint64, (c.size+imageBlock-1)/imageBlock)
	c.out, err = move.CreateSparse(dst, c.size)
	return err
}

// pass writes each block of the source that is not in the copy yet.
func (c *imageCopy) pass() error {
	next := int64(0) // the first block that this pass has not looked at
	err := move.Extents(c.in, func(e move.Extent) error {
		first, last := e.Offset/imageBlock, (e.Offset+e.Size-1)/imageBlock
		// The blocks before the extent have no data now.
		for b := next; b < first; b++ {
			if err := c.clear(b); err != nil {
				return err
			}
		}
		for b := max(first, next); b <= last; b++ {
			if err := c.ctx.Err(); err != nil {
				return err
			}
			if err := c.block(b); err != nil {
				return err
			}
		}
		next = max(next, last+1)
		return nil
	})
	if err != nil {
		return err
	}
	for b := next; b < int64(len(c.sums)); b++ {
		if err := c.clear(b); err != nil {
			return err
		}
	}
	return nil
}

// clear makes the block b of the copy empty.
func (c *imageCopy) clear(b int64) error {
	if c.sums[b] == 0 {
		return nil
	}
	buf := c.buf[:c.length(b)]
	clear(buf)
	c.sums[b] = 0
	_, err := c.out.WriteAt(buf, b*imageBlock)
	return err
}

func (c *imageCopy) length(b int64) int64 { return min(imageBlock, c.size-b*imageBlock) }

// block copies the block b when the copy has other data.
func (c *imageCopy) block(b int64) error {
	n := c.length(b)
	if n <= 0 {
		return nil // The source became longer during the copy.
	}
	buf := c.buf[:n]
	if _, err := io.ReadFull(io.NewSectionReader(c.in, b*imageBlock, n), buf); err != nil {
		return fmt.Errorf("read the disk image: %w", err)
	}
	c.m.add(n)
	sum := maphash.Bytes(c.seed, buf)
	if sum == 0 {
		sum = 1
	}
	if c.sums[b] == sum {
		return nil
	}
	if c.sums[b] == 0 {
		// The block of the copy is a hole: keep the holes of the source.
		c.sums[b] = sum
		return move.WriteSparse(c.out, b*imageBlock, bytes.NewReader(buf), n)
	}
	c.sums[b] = sum
	_, err := c.out.WriteAt(buf, b*imageBlock)
	return err
}
