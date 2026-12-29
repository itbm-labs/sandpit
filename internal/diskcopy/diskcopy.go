// Package diskcopy copies the disk of a sandbox for a checkpoint or a fork:
// a disk image (CopyImage), or the folders of an overlay (CopyTrees).
//
// A copy uses a clone of the file system where it can: FICLONE on Linux
// (Btrfs, XFS and others) and clonefile on macOS (APFS). A clone takes no
// time and no disk space, because the two files share their blocks until
// one of them changes. On another file system, the copy reads the data and
// keeps the holes of sparse files.
//
// The sandbox can run during the copy. Then the copy has two passes. The
// first pass copies the disk while the sandbox writes to it. After it, the
// caller stops the writes (Options.Pause), and the second pass copies only
// what changed. So the pause is short, also when the copy is long. The copy
// has the state of the disk at the pause.
//
// CopyTrees has only the second pass when the source is on a tmpfs or an
// overlay (see timesMappedWrites). The pause is then as long as the copy.
//
// The source has data of the guest, so it is not trusted: the copy never
// follows a symbolic link of it, and it opens each entry relative to its
// folder. The caller owns the destination, and nobody else writes to it.
package diskcopy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Options are the options of a copy.
type Options struct {
	// Pause stops all writes to the source, and returns the function that
	// lets them continue. The copy calls Pause at most one time, and calls
	// resume when it has the state of the source, before it writes its own
	// data to the disk. Nil means that nobody writes to the source.
	Pause func(ctx context.Context) (resume func(), err error)
	// Progress gets the bytes that the copy has read until now, at most
	// some times each second. Nil gives no reports.
	Progress func(done int64)
	// NoClone copies the data also where a clone works. For tests.
	NoClone bool
}

// Result tells what a copy did.
type Result struct {
	// Bytes are the bytes of data that the copy read or cloned.
	Bytes int64 `json:"bytes"`
	// Files is the number of entries of CopyTrees, or 1 for an image.
	Files int64 `json:"files"`
	// Cloned tells that the file system cloned all files, so the copy
	// shares its blocks with the source.
	Cloned bool `json:"cloned"`
	// Paused is the time between Pause and resume.
	Paused time.Duration `json:"paused"`
}

// errNoClone is the error of a clone that the file system cannot make.
var errNoClone = errors.New("the file system cannot clone files")

// CanClone tells if the file system of the folder dir can clone files. It
// makes and removes two small files in dir.
func CanClone(dir string) bool {
	d, err := os.MkdirTemp(dir, ".clone-test-*")
	if err != nil {
		return false
	}
	defer os.RemoveAll(d)
	a := filepath.Join(d, "a")
	// Some file systems store a small file in its inode, and cannot clone
	// it. A block of 64 KiB is more than the block size of each of them.
	if err := os.WriteFile(a, make([]byte, 64<<10), 0o600); err != nil {
		return false
	}
	return cloneImage(a, filepath.Join(d, "b")) == nil
}

// reportEvery is the shortest time between two progress reports.
const reportEvery = 250 * time.Millisecond

// meter counts the bytes of a copy and reports them.
type meter struct {
	n    int64
	last time.Time
	fn   func(int64)
}

func (m *meter) add(n int64) {
	m.n += n
	if m.fn == nil {
		return
	}
	if now := time.Now(); now.Sub(m.last) >= reportEvery {
		m.last = now
		m.fn(m.n)
	}
}

// pauser runs Options.Pause and measures the pause.
type pauser struct {
	res    *Result
	resume func()
	start  time.Time
}

// pause stops the writes to the source. The caller must call end.
func pause(ctx context.Context, o Options, res *Result) (*pauser, error) {
	p := &pauser{res: res}
	if o.Pause == nil {
		return p, nil
	}
	p.start = time.Now()
	resume, err := o.Pause(ctx)
	if err != nil {
		return nil, err
	}
	p.resume = sync.OnceFunc(func() {
		resume()
		res.Paused = time.Since(p.start)
	})
	return p, nil
}

// end lets the writes to the source continue. The second call does
// nothing.
func (p *pauser) end() {
	if p.resume != nil {
		p.resume()
	}
}
