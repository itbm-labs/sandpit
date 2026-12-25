//go:build unix || windows

package microvm

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// The disks of a microVM.
//
// The host never mounts, parses or reads a disk image. It makes the
// read-write disk of a sandbox as a sparse file, and it reads only the
// size and the allocated blocks of the files. A builder VM writes the base
// disk of a template.

// makeDisk makes the read-write disk p: a new sparse file of size bytes
// with mode 0600. The file has no allocated blocks, so it reads as zeros,
// and the guest makes its file system on the first boot. On Windows, the
// file gets the sparse mark of NTFS before it gets its size. When p
// exists, makeDisk never changes its data, so a start never removes the
// data of a sandbox. It only makes a file that is smaller than size
// larger: the new part has no allocated blocks, and stage 0 of the guest
// makes the file system larger. A symbolic link or another file type at p
// is an error.
func makeDisk(p string, size int64) error {
	if size <= 0 || size%512 != 0 {
		return fmt.Errorf("bad disk size %d", size)
	}
	f, err := createNoFollow(p)
	if errors.Is(err, fs.ErrExist) {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("the disk %s is not a regular file", p)
		}
		if fi.Size() >= size {
			return nil
		}
		return growDisk(p, size)
	}
	if err != nil {
		return err
	}
	if err := setSparse(f); err != nil {
		f.Close()
		os.Remove(p)
		return fmt.Errorf("make the disk %s a sparse file: %w", p, err)
	}
	// Truncate sets the length and allocates no blocks: the file is
	// sparse.
	if err := f.Truncate(size); err != nil {
		f.Close()
		os.Remove(p)
		return fmt.Errorf("set the size of the disk %s: %w", p, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(p)
		return err
	}
	return nil
}

// growDisk sets the size of the disk p, which is smaller than size.
func growDisk(p string, size int64) error {
	f, err := openWriteNoFollow(p)
	if err != nil {
		return err
	}
	err = f.Truncate(size)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("make the disk %s larger: %w", p, err)
	}
	return nil
}

// diskUsage returns the disk space that the file p uses on the host: its
// allocated blocks (see allocatedBytes). A missing file uses no space.
func diskUsage(p string) (int64, error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("the disk %s is not a regular file", p)
	}
	return allocatedBytes(p, fi)
}

// checkBuildTarget checks the target file of a disk build: an absolute,
// clean path of a regular file (not a link) with a size that is a
// multiple of 512 bytes. It returns the size.
func checkBuildTarget(dst string) (int64, error) {
	if !isAbsClean(dst) || dst == "/" {
		return 0, fmt.Errorf("bad disk file %q", dst)
	}
	fi, err := os.Lstat(dst)
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("the disk %s is not a regular file", dst)
	}
	if fi.Size() <= 0 || fi.Size()%512 != 0 {
		return 0, fmt.Errorf("the disk %s has %d bytes; a disk needs a size that is a multiple of 512 bytes", dst, fi.Size())
	}
	return fi.Size(), nil
}

// maxBuildLayers is the largest number of layers of a disk build. The
// guest agent has the same limit.
const maxBuildLayers = 256

// openLayers opens the layer blobs of a disk build for reading, and
// returns them with the layers of the OpDiskBuild request. Each blob must
// be a regular file with the size of its layer. The caller closes the
// files.
func openLayers(layers []templates.Layer) ([]*os.File, []guestproto.Layer, error) {
	if len(layers) == 0 {
		return nil, nil, errors.New("the image has no layers")
	}
	if len(layers) > maxBuildLayers {
		return nil, nil, fmt.Errorf("the image has %d layers; a disk build takes at most %d", len(layers), maxBuildLayers)
	}
	files := make([]*os.File, 0, len(layers))
	req := make([]guestproto.Layer, 0, len(layers))
	fail := func(err error) ([]*os.File, []guestproto.Layer, error) {
		closeFiles(files)
		return nil, nil, err
	}
	for i, l := range layers {
		if l.MediaType == "" {
			return fail(fmt.Errorf("layer %d has no media type", i+1))
		}
		if l.Size < 0 {
			return fail(fmt.Errorf("layer %d has a negative size", i+1))
		}
		f, err := openNoFollow(l.Path)
		if err != nil {
			return fail(fmt.Errorf("layer %d: %w", i+1, err))
		}
		files = append(files, f)
		fi, err := f.Stat()
		if err != nil {
			return fail(fmt.Errorf("layer %d: %w", i+1, err))
		}
		if !fi.Mode().IsRegular() || fi.Size() != l.Size {
			return fail(fmt.Errorf("layer %d (%s) is not a regular file of %d bytes", i+1, filepath.Base(l.Path), l.Size))
		}
		req = append(req, guestproto.Layer{MediaType: l.MediaType, Size: l.Size})
	}
	return files, req, nil
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		f.Close()
	}
}

// copyFileAtomic copies the regular file src to dst with mode perm. It
// writes a temporary file in the folder of dst and renames it, so that
// dst is never a partial file and a link at dst is replaced, not
// followed. It refuses a source larger than limit bytes.
func copyFileAtomic(src, dst string, perm os.FileMode, limit int64) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() > limit {
		return fmt.Errorf("%s is not a regular file of at most %d bytes", src, limit)
	}
	f, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	fail := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return err
	}
	n, err := io.Copy(f, io.LimitReader(in, limit+1))
	if err != nil {
		return fail(err)
	}
	if n > limit {
		return fail(fmt.Errorf("%s is larger than %d bytes", src, limit))
	}
	if err := f.Chmod(perm); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
